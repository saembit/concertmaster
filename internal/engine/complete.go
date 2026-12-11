package engine

import (
	"context"
	"fmt"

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

// Completion is a chair's report that it finished a part
type Completion struct {
	ChairID    string
	PartID     string
	LeaseEpoch int64
	Reason     ExitReason
	ExitCode   int
	OutputTail string
}

type attemptFailure struct {
	class       string
	isRetryable bool
	isInfra     bool
	exitCode    int
	outputTail  string
}

// CompletePart records a chair's result, fenced by epoch, then advances the performance
func (e *Engine) CompletePart(ctx context.Context, c Completion) error {
	return e.store.WithTx(ctx, func(tx store.Tx) error {
		part, err := fencedPart(ctx, tx, c.ChairID, c.PartID, c.LeaseEpoch)
		if err != nil {
			return err
		}
		outputTail := tail(c.OutputTail, MaxOutputTailBytes)
		switch c.Reason {
		case ExitOK:
			return e.succeedPart(ctx, tx, part, c.ExitCode, outputTail)
		case ExitCancelled:
			return e.cancelHeldPart(ctx, tx, part, outputTail)
		case ExitInterrupted:
			failure := attemptFailure{class: ClassInterrupted, isRetryable: true, isInfra: true, exitCode: c.ExitCode, outputTail: outputTail}
			return e.failAttempt(ctx, tx, part, failure)
		default:
			failure := attemptFailure{class: string(c.Reason), isRetryable: true, exitCode: c.ExitCode, outputTail: outputTail}
			return e.failAttempt(ctx, tx, part, failure)
		}
	})
}

func (e *Engine) succeedPart(ctx context.Context, tx store.Tx, part store.Part, exitCode int, outputTail string) error {
	guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
	part.State = store.PartSucceeded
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
func (e *Engine) failAttempt(ctx context.Context, tx store.Tx, part store.Part, f attemptFailure) error {
	guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
	part.ExitCode, part.OutputTail, part.FailureClass = f.exitCode, f.outputTail, f.class
	part.ChairID, part.LeaseExpiresAt = "", zeroTime
	perf, err := tx.GetPerformance(ctx, part.PerformanceID)
	if err != nil {
		return err
	}
	if canRetry(part, perf, f) {
		if f.isInfra {
			part.InfraFailures++
		} else {
			part.Attempt++
		}
		part.State = store.PartQueued
		if err := tx.UpdatePart(ctx, part, guard); err != nil {
			return err
		}
		data := map[string]any{"class": f.class, "attempt": part.Attempt, "infra_failures": part.InfraFailures}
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
	if isKnown && sec.OnFail != nil {
		isLooped, err := e.tryGoto(ctx, tx, perf, plan, sec)
		if err != nil || isLooped {
			return err
		}
	}
	if err := e.stopActiveParts(ctx, tx, perf.ID); err != nil {
		return err
	}
	return e.endPerformance(ctx, tx, perf, store.PerformanceFailed, ActorSystem)
}

func (e *Engine) tryGoto(ctx context.Context, tx store.Tx, perf store.Performance, plan score.Plan, sec score.Section) (bool, error) {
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
