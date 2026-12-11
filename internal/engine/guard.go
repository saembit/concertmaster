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
	// Runs of hex and digits change between runs (hashes, durations, ports, line numbers in temp paths)
	volatileHex    = regexp.MustCompile(`\b[0-9a-f]{7,}\b`)
	volatileDigits = regexp.MustCompile(`[0-9]+`)
	whitespace     = regexp.MustCompile(`\s+`)
)

// failureSignature fingerprints a failure so the same failure on another run hashes the same
func failureSignature(class, output string) string {
	text := strings.ToLower(output)
	if len(text) > sigTailBytes {
		text = text[len(text)-sigTailBytes:]
	}
	text = volatileHex.ReplaceAllString(text, "#")
	text = volatileDigits.ReplaceAllString(text, "#")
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
	part.FailureSig, part.SigRepeats = sig, 1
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
	limit := score.SameFailureLimit(sec)
	return limit > 0 && part.SigRepeats >= limit, nil
}

// priorFailure is the section's newest earlier part that recorded a failure, or a zero part
func priorFailure(ctx context.Context, tx store.Tx, part store.Part) (store.Part, error) {
	parts, err := tx.ListParts(ctx, part.PerformanceID)
	if err != nil {
		return store.Part{}, err
	}
	var prior store.Part
	for _, p := range parts {
		if p.Section == part.Section && p.ID != part.ID && p.FailureSig != "" && p.Seq > prior.Seq && p.Seq < part.Seq {
			prior = p
		}
	}
	return prior, nil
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
	budget := plan.Score.Budget
	isOverCost := budget.USD > 0 && spent.CostMicros >= int64(budget.USD*1e6)
	isOverTokens := budget.Tokens > 0 && spent.TokensIn+spent.TokensOut >= budget.Tokens
	if !isOverCost && !isOverTokens {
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
