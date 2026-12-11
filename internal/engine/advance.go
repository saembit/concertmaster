package engine

import (
	"context"
	"fmt"

	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// Advance re-evaluates one performance: enqueue ready sections or finish it.
// Safe to call any time; used by the recovery sweep
func (e *Engine) Advance(ctx context.Context, performanceID string) error {
	return e.wakeIf(e.store.WithTx(ctx, func(tx store.Tx) error {
		perf, err := tx.GetPerformance(ctx, performanceID)
		if err != nil {
			return mapNotFound(err)
		}
		if perf.State.IsTerminal() {
			return nil
		}
		plan, err := planFor(ctx, tx, perf)
		if err != nil {
			return err
		}
		return e.advance(ctx, tx, perf, plan)
	}))
}

// SweepActive advances every unfinished performance, which repairs anything a crash left half done
func (e *Engine) SweepActive(ctx context.Context) error {
	var active []string
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		active, err = tx.ActivePerformanceIDs(ctx)
		return err
	})
	if err != nil {
		return err
	}
	for _, id := range active {
		if err := e.Advance(ctx, id); err != nil {
			e.log.Error("sweep advance failed", "performance", id, "err", err)
		}
	}
	return nil
}

func (e *Engine) advance(ctx context.Context, tx store.Tx, perf store.Performance, plan score.Plan) error {
	parts, err := tx.ListParts(ctx, perf.ID)
	if err != nil {
		return err
	}
	latest := latestBySection(parts)
	isAnyActive := hasActive(parts)
	for _, sec := range plan.Score.Sections {
		if !isReady(sec, latest) {
			continue
		}
		part := e.newPart(perf, sec, "")
		if err := tx.InsertPart(ctx, part); err != nil {
			return err
		}
		if err := e.journal(ctx, tx, ActorSystem, "part", part.ID, "part.queued", map[string]any{"section": sec.Name}); err != nil {
			return err
		}
		isAnyActive = true
	}
	if isAnyActive {
		return nil
	}
	return e.finish(ctx, tx, perf, plan, latest)
}

// isReady says whether sec should get a new part now. A section is ready when every need's
// latest part succeeded after the section's own latest part was created and the section has nothing in flight
func isReady(sec score.Section, latest map[string]store.Part) bool {
	own, hasOwn := latest[sec.Name]
	if hasOwn && own.State.IsActive() {
		return false
	}
	if len(sec.Needs) == 0 {
		return !hasOwn
	}
	var newestNeed int64
	for _, need := range sec.Needs {
		dep, hasDep := latest[need]
		if !hasDep || dep.State != store.PartSucceeded {
			return false
		}
		newestNeed = max(newestNeed, dep.Seq)
	}
	return !hasOwn || own.Seq < newestNeed
}

func (e *Engine) finish(ctx context.Context, tx store.Tx, perf store.Performance, plan score.Plan, latest map[string]store.Part) error {
	next := store.PerformanceSucceeded
	for _, name := range plan.SectionNames() {
		part, hasPart := latest[name]
		if !hasPart || part.State != store.PartSucceeded {
			next = store.PerformanceFailed
			break
		}
	}
	return e.endPerformance(ctx, tx, perf, next, ActorSystem)
}

func (e *Engine) endPerformance(ctx context.Context, tx store.Tx, perf store.Performance, next store.PerformanceState, actor string) error {
	from := perf.State
	perf.State = next
	perf.EndedAt = e.clock.Now()
	if next == store.PerformanceSucceeded {
		plan, err := planFor(ctx, tx, perf)
		if err != nil {
			return err
		}
		if plan.Score.Output != nil {
			// The server's output loop picks it up and opens the pull request
			perf.Output.State = store.OutputPending
		}
	}
	if err := tx.UpdatePerformance(ctx, perf, from); err != nil {
		return fmt.Errorf("end performance %s: %w", perf.ID, err)
	}
	return e.journal(ctx, tx, actor, "performance", perf.ID, "performance."+string(next), nil)
}

func latestBySection(parts []store.Part) map[string]store.Part {
	latest := make(map[string]store.Part, len(parts))
	for _, p := range parts {
		if prev, hasPrev := latest[p.Section]; !hasPrev || p.Seq > prev.Seq {
			latest[p.Section] = p
		}
	}
	return latest
}

func hasActive(parts []store.Part) bool {
	for _, p := range parts {
		if p.State.IsActive() {
			return true
		}
	}
	return false
}
