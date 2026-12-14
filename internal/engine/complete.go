package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// ExitReason is how an instrument run ended, as reported by the chair
type ExitReason string

// Exit reasons
const (
	ExitOK          ExitReason = "ok"
	ExitFailed      ExitReason = "failed"
	ExitTimeout     ExitReason = "timeout"
	ExitCancelled   ExitReason = "cancelled"
	ExitCrashed     ExitReason = "crashed"
	ExitRateLimited ExitReason = "rate_limited"
	// ExitInterrupted means the chair stopped the part because the chair itself is shutting down
	ExitInterrupted ExitReason = "interrupted"
)

// MaxInfraFailures bounds retries caused by the platform (lost lease, chair shutdown) rather than the work,
// which don't consume the section's max_attempts
const MaxInfraFailures = 3

// Failure classes the engine assigns itself
const (
	ClassLeaseLost   = "lease_lost"
	ClassInterrupted = "interrupted"
)

// Rate limit backoff when the instrument gives no hint: 5m, then 15m, then hourly
var rateLimitBackoff = []time.Duration{5 * time.Minute, 15 * time.Minute, 60 * time.Minute}

// MaxRateLimitWaits bounds quota waits per part; with hourly steps that covers a multi hour provider window
const MaxRateLimitWaits = 8

// MaxRetryAfter caps how long an instrument's rate limit hint may hold a part back
const MaxRetryAfter = 6 * time.Hour

// MaxDiffBytes caps a stored diff; chairs cut theirs well below this
const MaxDiffBytes = 4 << 20

// Completion is a chair's report that it finished a part
type Completion struct {
	ChairID    string
	PartID     string
	LeaseEpoch int64
	Reason     ExitReason
	ExitCode   int
	OutputTail string
	Duration   time.Duration
	Usage      store.Usage
	// HasDiff is set when the chair captured a diff, even an empty one
	HasDiff         bool
	Diff            string
	IsDiffTruncated bool
	RetryAfter      time.Duration
	// Checkpoint and BaseSHA are the relay commits the part ended and started at
	Checkpoint string
	BaseSHA    string
	// FailureClass is the chair's own diagnosis, like merge_conflict
	FailureClass string
}

// Chair side failure classes the engine accepts
var chairFailureClasses = map[string]bool{"merge_conflict": true, "workspace": true, "runtime": true}

type attemptFailure struct {
	class       string
	isRetryable bool
	isInfra     bool
	isRateLimit bool
	exitCode    int
	outputTail  string
}

// CompletePart records a chair's result, fenced by epoch, then advances the performance
func (e *Engine) CompletePart(ctx context.Context, c Completion) error {
	return e.wakeIf(e.store.WithTx(ctx, func(tx store.Tx) error {
		part, err := fencedPart(ctx, tx, c.ChairID, c.PartID, c.LeaseEpoch)
		if err != nil {
			return err
		}
		part, err = e.recordRun(ctx, tx, part, c)
		if err != nil {
			return err
		}
		if err := e.completeWithinBudget(ctx, tx, part, c); err != nil {
			return err
		}
		return e.enforceBudget(ctx, tx, part.PerformanceID)
	}))
}

// completeWithinBudget fails a run that ends badly over budget outright, so it neither retries nor
// loops into work that would be cancelled at once
func (e *Engine) completeWithinBudget(ctx context.Context, tx store.Tx, part store.Part, c Completion) error {
	if c.Reason == ExitOK || c.Reason == ExitCancelled {
		return e.applyCompletion(ctx, tx, part, c)
	}
	perf, err := tx.GetPerformance(ctx, part.PerformanceID)
	if err != nil {
		return err
	}
	isOver, err := isOverBudget(ctx, tx, perf, part)
	if err != nil || !isOver {
		if err != nil {
			return err
		}
		return e.applyCompletion(ctx, tx, part, c)
	}
	failure := attemptFailure{class: ClassBudget, exitCode: c.ExitCode, outputTail: tail(c.OutputTail, MaxOutputTailBytes)}
	return e.failAttempt(ctx, tx, part, failure)
}

// applyCompletion moves the part on according to how its run ended
func (e *Engine) applyCompletion(ctx context.Context, tx store.Tx, part store.Part, c Completion) error {
	outputTail := tail(c.OutputTail, MaxOutputTailBytes)
	switch c.Reason {
	case ExitOK:
		return e.succeedPart(ctx, tx, part, c.ExitCode, outputTail)
	case ExitCancelled:
		return e.cancelHeldPart(ctx, tx, part, outputTail)
	case ExitInterrupted:
		failure := attemptFailure{class: ClassInterrupted, isRetryable: true, isInfra: true, exitCode: c.ExitCode, outputTail: outputTail}
		return e.failAttempt(ctx, tx, part, failure)
	case ExitRateLimited:
		// Quota is usually one account every chair shares, so the instrument is out everywhere until it
		// resets; a part with a fallback moves to it right away, one without waits for the reset
		until := e.clock.Now().Add(rateLimitWait(part, c.RetryAfter))
		if err := tx.SetQuota(ctx, SharedQuota, part.Instrument, until); err != nil {
			return err
		}
		failure := attemptFailure{class: string(c.Reason), isRetryable: true, isRateLimit: true, exitCode: c.ExitCode,
			outputTail: outputTail}
		return e.failAttempt(ctx, tx, part, failure)
	default:
		class := string(c.Reason)
		if chairFailureClasses[c.FailureClass] {
			class = c.FailureClass
		}
		// Merging the same inputs again conflicts the same way, so a conflict is not retried; a
		// workspace or container runtime failure is the platform's and uses the infra budget
		isRetryable := class != "merge_conflict"
		isInfra := class == "workspace" || class == "runtime"
		failure := attemptFailure{class: class, isRetryable: isRetryable, isInfra: isInfra, exitCode: c.ExitCode, outputTail: outputTail}
		return e.failAttempt(ctx, tx, part, failure)
	}
}

// recordRun appends the run's usage event, adds it to the part's running total and stores its diff.
// The returned part carries the new totals; the caller's guarded update writes them
func (e *Engine) recordRun(ctx context.Context, tx store.Tx, part store.Part, c Completion) (store.Part, error) {
	event := store.UsageEvent{
		At: e.clock.Now(), PerformanceID: part.PerformanceID, PartID: part.ID, Section: part.Section,
		Attempt: part.Attempt, Instrument: part.Instrument, ChairID: c.ChairID, ExitReason: string(c.Reason),
		DurationMs: c.Duration.Milliseconds(), Usage: c.Usage,
	}
	if err := tx.InsertUsage(ctx, event); err != nil {
		return store.Part{}, err
	}
	part.Usage = part.Usage.Add(c.Usage)
	if c.Checkpoint != "" {
		part.Checkpoint, part.BaseSHA = c.Checkpoint, c.BaseSHA
	}
	if !c.HasDiff {
		return part, nil
	}
	content, isTruncated := c.Diff, c.IsDiffTruncated
	if len(content) > MaxDiffBytes {
		content, isTruncated = content[:MaxDiffBytes], true
	}
	diff := store.Diff{
		PartID: part.ID, Attempt: part.Attempt, Content: content, SizeBytes: int64(len(content)),
		IsTruncated: isTruncated, CreatedAt: e.clock.Now(),
	}
	if err := tx.PutDiff(ctx, diff); err != nil {
		return store.Part{}, err
	}
	part.HasDiff = true
	return part, nil
}

// rateLimitWait trusts the instrument's hint up to MaxRetryAfter, else backs off by how often it already waited
func rateLimitWait(part store.Part, hint time.Duration) time.Duration {
	if hint > 0 {
		return min(hint, MaxRetryAfter)
	}
	step := min(part.RateLimits, len(rateLimitBackoff)-1)
	return rateLimitBackoff[step]
}

func (e *Engine) succeedPart(ctx context.Context, tx store.Tx, part store.Part, exitCode int, outputTail string) error {
	guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
	part.State = store.PartSucceeded
	// A pass ends any failure streak
	part.FailureSig, part.SigRepeats = "", 0
	part.ExitCode = exitCode
	part.OutputTail = outputTail
	part.EndedAt = e.clock.Now()
	part.LeaseExpiresAt = zeroTime
	if err := tx.UpdatePart(ctx, part, guard); err != nil {
		return err
	}
	if err := e.journal(ctx, tx, ActorChair, "part", part.ID, "part.succeeded", nil); err != nil {
		return err
	}
	return e.advanceByID(ctx, tx, part.PerformanceID)
}

func (e *Engine) cancelHeldPart(ctx context.Context, tx store.Tx, part store.Part, outputTail string) error {
	guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
	part.State = store.PartCancelled
	part.OutputTail = outputTail
	part.EndedAt = e.clock.Now()
	part.LeaseExpiresAt = zeroTime
	if err := tx.UpdatePart(ctx, part, guard); err != nil {
		return err
	}
	if err := e.journal(ctx, tx, ActorChair, "part", part.ID, "part.cancelled", nil); err != nil {
		return err
	}
	return e.advanceByID(ctx, tx, part.PerformanceID)
}

// failAttempt retries the part when attempts remain, otherwise fails it for good and applies on_fail
func (e *Engine) failAttempt(ctx context.Context, tx store.Tx, part store.Part, f attemptFailure) (err error) {
	guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
	part.ExitCode, part.OutputTail, part.FailureClass = f.exitCode, f.outputTail, f.class
	part.ChairID, part.LeaseExpiresAt = "", zeroTime
	perf, err := tx.GetPerformance(ctx, part.PerformanceID)
	if err != nil {
		return err
	}
	// Record the class on the run for analytics once the guard below has had its say
	defer func() {
		if classErr := tx.ClassifyLatestRun(ctx, part.ID, part.FailureClass); classErr != nil && err == nil {
			err = classErr
		}
	}()
	if !f.isInfra && !f.isRateLimit {
		isTripped, err := trackFailure(ctx, tx, perf, &part, f)
		if err != nil {
			return err
		}
		if isTripped {
			// The same failure keeps coming back, so more attempts or loops would only burn tokens
			f.isRetryable = false
			part.FailureClass = ClassThrash
			data := map[string]any{"signature": part.FailureSig, "repeats": part.SigRepeats, "class": f.class}
			if err := e.journal(ctx, tx, ActorSystem, "part", part.ID, "guard.tripped", data); err != nil {
				return err
			}
		}
	}
	if canRetry(part, perf, f) {
		switch {
		case f.isRateLimit:
			part.RateLimits++
		case f.isInfra:
			part.InfraFailures++
		default:
			part.Attempt++
			part.Feedback = feedbackFrom(part.Section, f.outputTail, f.class)
		}
		part.NotBefore = zeroTime
		part.State = store.PartQueued
		if err := tx.UpdatePart(ctx, part, guard); err != nil {
			return err
		}
		data := map[string]any{"class": f.class, "attempt": part.Attempt, "infra_failures": part.InfraFailures, "rate_limits": part.RateLimits}
		return e.journal(ctx, tx, ActorSystem, "part", part.ID, "part.retry", data)
	}
	part.State = store.PartFailed
	part.EndedAt = e.clock.Now()
	if err := tx.UpdatePart(ctx, part, guard); err != nil {
		return err
	}
	if err := e.journal(ctx, tx, ActorSystem, "part", part.ID, "part.failed", map[string]any{"class": f.class}); err != nil {
		return err
	}
	return e.afterTerminalFailure(ctx, tx, perf, part)
}

func canRetry(part store.Part, perf store.Performance, f attemptFailure) bool {
	if !f.isRetryable || perf.State.IsTerminal() || part.IsCancelWanted {
		return false
	}
	if f.isRateLimit {
		return part.RateLimits < MaxRateLimitWaits
	}
	if f.isInfra {
		return part.InfraFailures < MaxInfraFailures
	}
	return part.Attempt < part.MaxAttempts
}

// afterTerminalFailure loops back through on_fail.goto when allowed, else fails the performance
func (e *Engine) afterTerminalFailure(ctx context.Context, tx store.Tx, perf store.Performance, part store.Part) error {
	if perf.State.IsTerminal() {
		return nil
	}
	plan, err := planFor(ctx, tx, perf)
	if err != nil {
		return err
	}
	sec, isKnown := plan.Section(part.Section)
	isGuarded := part.FailureClass == ClassThrash || part.FailureClass == ClassBudget
	if isKnown && sec.OnFail != nil && !isGuarded {
		isLooped, err := e.tryGoto(ctx, tx, perf, plan, sec, part)
		if err != nil || isLooped {
			return err
		}
	}
	if err := e.stopActiveParts(ctx, tx, perf.ID); err != nil {
		return err
	}
	return e.endPerformance(ctx, tx, perf, store.PerformanceFailed, ActorSystem)
}

func (e *Engine) tryGoto(ctx context.Context, tx store.Tx, perf store.Performance, plan score.Plan, sec score.Section, failed store.Part) (bool, error) {
	trigger := "goto:" + sec.Name
	used, err := tx.CountTriggered(ctx, perf.ID, trigger)
	if err != nil {
		return false, err
	}
	if used >= sec.OnFail.MaxLoops {
		return false, nil
	}
	target, isKnown := plan.Section(sec.OnFail.Goto)
	if !isKnown {
		return false, fmt.Errorf("on_fail target %q missing from plan", sec.OnFail.Goto)
	}
	parts, err := tx.ListParts(ctx, perf.ID)
	if err != nil {
		return false, err
	}
	if latest, hasLatest := latestBySection(parts)[target.Name]; hasLatest && latest.State.IsActive() {
		// Another loop already re-queued the target; when it succeeds this section becomes ready again
		data := map[string]any{"from": sec.Name, "to": target.Name, "joined": latest.ID}
		return true, e.journal(ctx, tx, ActorSystem, "part", latest.ID, "part.loop_joined", data)
	}
	part := e.newPart(perf, target, trigger)
	part.Feedback = feedbackFrom(failed.Section, failed.OutputTail, failed.FailureClass)
	if err := tx.InsertPart(ctx, part); err != nil {
		return false, err
	}
	data := map[string]any{"from": sec.Name, "to": target.Name, "loop": used + 1}
	return true, e.journal(ctx, tx, ActorSystem, "part", part.ID, "part.looped", data)
}

func (e *Engine) advanceByID(ctx context.Context, tx store.Tx, performanceID string) error {
	perf, err := tx.GetPerformance(ctx, performanceID)
	if err != nil {
		return err
	}
	if perf.State.IsTerminal() {
		return nil
	}
	plan, err := planFor(ctx, tx, perf)
	if err != nil {
		return err
	}
	return e.advance(ctx, tx, perf, plan)
}
