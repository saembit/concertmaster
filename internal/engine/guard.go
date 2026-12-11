package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// Classes the guards assign
const (
	ClassThrash = "thrash"
	ClassBudget = "budget"
	// sigTailBytes is how much of the output end a signature looks at
	sigTailBytes = 2048
)

var (
	// Hashes, durations and long numbers (ports, pids, timestamps) change between runs of the same
	// failure; short numbers stay, so "12 failed" and "3 failed" read as different
	volatileHex      = regexp.MustCompile(`\b[0-9a-f]{7,}\b`)
	volatileDuration = regexp.MustCompile(`\b[0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h)\b`)
	volatileLong     = regexp.MustCompile(`[0-9]{5,}`)
	whitespace       = regexp.MustCompile(`\s+`)
)

// failureSignature fingerprints a failure so the same failure on another run hashes the same. A
// failure with no output has nothing to compare, so it gets no signature and never counts as a repeat
func failureSignature(class, output string) string {
	if strings.TrimSpace(output) == "" {
		return ""
	}
	text := strings.ToLower(output)
	if len(text) > sigTailBytes {
		text = text[len(text)-sigTailBytes:]
	}
	text = volatileHex.ReplaceAllString(text, "#")
	text = volatileDuration.ReplaceAllString(text, "#")
	text = volatileLong.ReplaceAllString(text, "#")
	text = whitespace.ReplaceAllString(strings.TrimSpace(text), " ")
	sum := sha256.Sum256([]byte(class + "\x00" + text))
	return hex.EncodeToString(sum[:8])
}

// trackFailure sets the part's signature and streak. The streak carries over from the section's
// previous part, so a test failing the same way on every loop back is caught too. It reports
// whether the section's same failure guard tripped
func trackFailure(ctx context.Context, tx store.Tx, perf store.Performance, part *store.Part, f attemptFailure) (bool, error) {
	sig := failureSignature(f.class, f.outputTail)
	prevSig, prevRepeats := part.FailureSig, part.SigRepeats
	if prevSig == "" {
		prior, err := priorFailure(ctx, tx, *part)
		if err != nil {
			return false, err
		}
		prevSig, prevRepeats = prior.FailureSig, prior.SigRepeats
	}
	part.FailureSig, part.SigRepeats = sig, 0
	if sig == "" {
		return false, nil
	}
	part.SigRepeats = 1
	if sig == prevSig {
		part.SigRepeats = prevRepeats + 1
	}
	plan, err := planFor(ctx, tx, perf)
	if err != nil {
		return false, err
	}
	sec, isKnown := plan.Section(part.Section)
	if !isKnown {
		return false, nil
	}
	limit, isSet := score.SameFailureLimit(sec)
	if limit <= 0 || part.SigRepeats < limit {
		return false, nil
	}
	// Left at the default, the guard only stops a streak that spans loops; retries inside one part
	// were asked for, to ride out flakes
	isAcrossParts := part.SigRepeats > part.Attempt
	return isSet || isAcrossParts, nil
}

// priorFailure is the section's part right before this one when that part failed, else a zero
// part: a success in between breaks the streak
func priorFailure(ctx context.Context, tx store.Tx, part store.Part) (store.Part, error) {
	parts, err := tx.ListParts(ctx, part.PerformanceID)
	if err != nil {
		return store.Part{}, err
	}
	var prior store.Part
	for _, p := range parts {
		if p.Section == part.Section && p.Seq < part.Seq && p.Seq > prior.Seq {
			prior = p
		}
	}
	if prior.State != store.PartFailed {
		return store.Part{}, nil
	}
	return prior, nil
}

// isOverBudget reports whether the performance's parts, with part's new totals, have spent past the budget
func isOverBudget(ctx context.Context, tx store.Tx, perf store.Performance, part store.Part) (bool, error) {
	plan, err := planFor(ctx, tx, perf)
	if err != nil || plan.Score.Budget == nil {
		return false, err
	}
	parts, err := tx.ListParts(ctx, perf.ID)
	if err != nil {
		return false, err
	}
	spent := part.Usage
	for _, p := range parts {
		if p.ID != part.ID {
			spent = spent.Add(p.Usage)
		}
	}
	return overBudget(plan.Score.Budget, spent), nil
}

func overBudget(budget *score.Budget, spent store.Usage) bool {
	isOverCost := budget.USD > 0 && spent.CostMicros >= int64(budget.USD*1e6)
	isOverTokens := budget.Tokens > 0 && spent.TokensIn+spent.TokensOut >= budget.Tokens
	return isOverCost || isOverTokens
}

// enforceBudget fails the performance once its parts have spent past the score's budget
func (e *Engine) enforceBudget(ctx context.Context, tx store.Tx, performanceID string) error {
	perf, err := tx.GetPerformance(ctx, performanceID)
	if err != nil || perf.State.IsTerminal() {
		return err
	}
	plan, err := planFor(ctx, tx, perf)
	if err != nil || plan.Score.Budget == nil {
		return err
	}
	parts, err := tx.ListParts(ctx, perf.ID)
	if err != nil {
		return err
	}
	var spent store.Usage
	for _, p := range parts {
		spent = spent.Add(p.Usage)
	}
	if !overBudget(plan.Score.Budget, spent) {
		return nil
	}
	data := map[string]any{"cost_micros": spent.CostMicros, "tokens": spent.TokensIn + spent.TokensOut}
	if err := e.journal(ctx, tx, ActorSystem, "performance", perf.ID, "budget.exceeded", data); err != nil {
		return err
	}
	if err := e.stopActiveParts(ctx, tx, perf.ID); err != nil {
		return err
	}
	return e.endPerformance(ctx, tx, perf, store.PerformanceFailed, ActorSystem)
}
