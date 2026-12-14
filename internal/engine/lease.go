package engine

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/saembit/concertmaster/internal/scheduler"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// Leased is one part handed to a chair, with its prompt rendered for this attempt
type Leased struct {
	Part   store.Part
	Prompt string
	// Model is the section's model for its primary instrument, empty on a fallback that would not know it
	Model       string
	Performance store.Performance
	// Inputs are the checkpoints the part starts from: its own last success first, then each need's
	Inputs []Input
}

// Input is one checkpoint a part builds on
type Input struct {
	Section string
	PartID  string
	SHA     string
	// LeaseEpoch is the lease whose result this is; together with PartID it names the relay ref
	LeaseEpoch int64
}

// Lease hands up to offer.FreeSlots queued parts to a chair. Each lease bumps the part's epoch,
// which fences off any earlier holder
func (e *Engine) Lease(ctx context.Context, offer scheduler.ChairOffer) ([]Leased, error) {
	var leased []Leased
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		now := e.clock.Now()
		chair := store.Chair{ID: offer.ChairID, Labels: offer.Labels, Instruments: offer.Instruments, LastSeenAt: now}
		if err := tx.UpsertChair(ctx, chair); err != nil {
			return err
		}
		offer, isOpen, err := e.effectiveOffer(ctx, tx, now, offer)
		if err != nil || !isOpen {
			return err
		}
		picked, err := pickCandidates(ctx, tx, now, offer)
		if err != nil {
			return err
		}
		for _, part := range picked {
			got, err := e.leaseOne(ctx, tx, part, offer.ChairID)
			if err != nil {
				return err
			}
			leased = append(leased, got)
		}
		return nil
	})
	return leased, err
}

// pickCandidates pages through the queue until the chair's slots are filled, so a wall of parts
// no connected chair can run doesn't hide runnable parts behind it
func pickCandidates(ctx context.Context, tx store.Tx, now time.Time, offer scheduler.ChairOffer) ([]store.Part, error) {
	var (
		picked  []store.Part
		cursor  store.QueueCursor
		scanned int
	)
	for len(picked) < offer.FreeSlots && scanned < maxCandidateScan {
		page, err := tx.QueuedParts(ctx, now, cursor, candidatePageSize)
		if err != nil {
			return nil, err
		}
		need := offer
		need.FreeSlots = offer.FreeSlots - len(picked)
		picked = append(picked, scheduler.Pick(page, need)...)
		scanned += len(page)
		if len(page) < candidatePageSize {
			break
		}
		cursor = store.CursorAfter(page[len(page)-1])
	}
	return picked, nil
}

func (e *Engine) leaseOne(ctx context.Context, tx store.Tx, part store.Part, chairID string) (Leased, error) {
	guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
	part.State = store.PartLeased
	part.ChairID = chairID
	part.LeaseEpoch++
	part.LeaseExpiresAt = e.clock.Now().Add(e.leaseTTL)
	part.NotBefore = zeroTime
	if err := tx.UpdatePart(ctx, part, guard); err != nil {
		return Leased{}, err
	}
	perf, err := tx.GetPerformance(ctx, part.PerformanceID)
	if err != nil {
		return Leased{}, err
	}
	if err := e.markPerformanceRunning(ctx, tx, perf); err != nil {
		return Leased{}, err
	}
	data := map[string]any{"chair": chairID, "epoch": part.LeaseEpoch, "attempt": part.Attempt}
	if err := e.journal(ctx, tx, ActorChair, "part", part.ID, "part.leased", data); err != nil {
		return Leased{}, err
	}
	inputs, err := inputsFor(ctx, tx, perf, part)
	if err != nil {
		return Leased{}, err
	}
	model := ""
	if scheduler.IsPrimary(part, part.Instrument) {
		model = part.Model
	}
	return Leased{Part: part, Prompt: e.renderPrompt(perf, part), Model: model, Performance: perf, Inputs: inputs}, nil
}

// SharedQuota keys quota every chair shares; per chair accounts can key by chair id later
const SharedQuota = ""

// effectiveOffer drops instruments that are out of quota, and closes the offer when
// the daily spend cap is reached
func (e *Engine) effectiveOffer(ctx context.Context, tx store.Tx, now time.Time, offer scheduler.ChairOffer) (scheduler.ChairOffer, bool, error) {
	if e.dailyCostMicros > 0 {
		spent, err := tx.SpendSince(ctx, startOfDay(now))
		if err != nil {
			return offer, false, err
		}
		if spent.CostMicros >= e.dailyCostMicros {
			e.log.Debug("daily spend cap reached, leasing nothing", "spent_micros", spent.CostMicros)
			return offer, false, nil
		}
	}
	exhausted, err := tx.ExhaustedInstruments(ctx, SharedQuota, now)
	if err != nil || len(exhausted) == 0 {
		return offer, err == nil, err
	}
	offer.Instruments = slices.DeleteFunc(slices.Clone(offer.Instruments), func(name string) bool {
		return slices.Contains(exhausted, name)
	})
	return offer, len(offer.Instruments) > 0, nil
}

// startOfDay is midnight UTC on now's day, when the daily cap resets
func startOfDay(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// inputsFor picks the checkpoints a part starts from. A section that already succeeded once builds on
// its own last result, so a fix loop continues the work instead of starting over; each need's latest
// success is merged on top
func inputsFor(ctx context.Context, tx store.Tx, perf store.Performance, part store.Part) ([]Input, error) {
	plan, err := planFor(ctx, tx, perf)
	if err != nil {
		return nil, err
	}
	sec, isKnown := plan.Section(part.Section)
	if !isKnown {
		return nil, nil
	}
	parts, err := tx.ListParts(ctx, perf.ID)
	if err != nil {
		return nil, err
	}
	succeeded := latestCheckpoints(parts)
	var inputs []Input
	seen := map[string]bool{}
	add := func(section string) {
		p, isFound := succeeded[section]
		if !isFound || p.ID == part.ID || seen[p.Checkpoint] {
			return
		}
		seen[p.Checkpoint] = true
		inputs = append(inputs, Input{Section: section, PartID: p.ID, SHA: p.Checkpoint, LeaseEpoch: p.LeaseEpoch})
	}
	add(sec.Name)
	for _, need := range sec.Needs {
		add(need)
	}
	return inputs, nil
}

// latestCheckpoints maps each section to its newest succeeded part that left a checkpoint
func latestCheckpoints(parts []store.Part) map[string]store.Part {
	out := map[string]store.Part{}
	for _, p := range parts {
		if p.State != store.PartSucceeded || p.Checkpoint == "" {
			continue
		}
		if prev, isFound := out[p.Section]; !isFound || p.Seq > prev.Seq {
			out[p.Section] = p
		}
	}
	return out
}

// renderPrompt fills the section's prompt template; scores are validated at start, so a failure
// here is logged and the raw template is sent rather than stalling the queue
func (e *Engine) renderPrompt(perf store.Performance, part store.Part) string {
	if part.Prompt == "" {
		return ""
	}
	rendered, err := score.RenderPrompt(part.Prompt, score.PromptData{
		Performance: perf.ID, Section: part.Section, Attempt: part.Attempt,
		Params: perf.Params, Feedback: part.Feedback,
	})
	if err != nil {
		e.log.Error("prompt render failed, sending template as is", "part", part.ID, "err", err)
		return part.Prompt
	}
	return rendered
}

func (e *Engine) markPerformanceRunning(ctx context.Context, tx store.Tx, perf store.Performance) error {
	if perf.State != store.PerformancePending {
		return nil
	}
	id := perf.ID
	perf.State = store.PerformanceRunning
	perf.StartedAt = e.clock.Now()
	if err := tx.UpdatePerformance(ctx, perf, store.PerformancePending); err != nil {
		return err
	}
	return e.journal(ctx, tx, ActorSystem, "performance", id, "performance.running", nil)
}

// Heartbeat confirms a chair still holds a part, extends the lease and reports whether to stop
func (e *Engine) Heartbeat(ctx context.Context, chairID, partID string, epoch int64) (bool, error) {
	var isCancelWanted bool
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		part, err := fencedPart(ctx, tx, chairID, partID, epoch)
		if err != nil {
			return err
		}
		guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
		now := e.clock.Now()
		if part.State == store.PartLeased {
			part.State = store.PartRunning
			part.StartedAt = now
		}
		part.LeaseExpiresAt = now.Add(e.leaseTTL)
		if err := tx.UpdatePart(ctx, part, guard); err != nil {
			return err
		}
		perf, err := tx.GetPerformance(ctx, part.PerformanceID)
		if err != nil {
			return err
		}
		isCancelWanted = part.IsCancelWanted || perf.State.IsTerminal()
		return nil
	})
	return isCancelWanted, err
}

// fencedPart loads a part and proves the caller is its current lease holder
func fencedPart(ctx context.Context, tx store.Tx, chairID, partID string, epoch int64) (store.Part, error) {
	part, err := tx.GetPart(ctx, partID)
	if err != nil {
		return store.Part{}, mapNotFound(err)
	}
	isHeld := part.State == store.PartLeased || part.State == store.PartRunning
	if !isHeld || part.ChairID != chairID || part.LeaseEpoch != epoch {
		return store.Part{}, ErrStaleLease
	}
	return part, nil
}

// ReapExpired requeues or fails every part whose lease ran out, and returns how many it handled
func (e *Engine) ReapExpired(ctx context.Context) (int, error) {
	var expired []store.Part
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		expired, err = tx.ExpiredLeases(ctx, e.clock.Now(), reapBatchLimit)
		return err
	})
	if err != nil {
		return 0, err
	}
	reaped := 0
	for _, scanned := range expired {
		err := e.store.WithTx(ctx, func(tx store.Tx) error {
			return e.reapOne(ctx, tx, scanned)
		})
		if errors.Is(err, errLeaseRenewed) || errors.Is(err, store.ErrConflict) {
			// The chair completed or heartbeated between the scan and this write
			continue
		}
		if err != nil {
			e.log.Error("reap failed", "part", scanned.ID, "err", err)
			continue
		}
		reaped++
		e.log.Warn("lease expired", "part", scanned.ID, "chair", scanned.ChairID, "epoch", scanned.LeaseEpoch)
	}
	if reaped > 0 {
		e.queue.notify()
	}
	return reaped, nil
}

var errLeaseRenewed = errors.New("lease renewed since scan")

// reapOne re-reads the part inside the write transaction and only fails it when the lease is still
// the one scanned and still expired, so a heartbeat that landed after the scan wins
func (e *Engine) reapOne(ctx context.Context, tx store.Tx, scanned store.Part) error {
	current, err := tx.GetPart(ctx, scanned.ID)
	if err != nil {
		return err
	}
	isHeld := current.State == store.PartLeased || current.State == store.PartRunning
	isSameLease := current.LeaseEpoch == scanned.LeaseEpoch
	isStillExpired := current.LeaseExpiresAt.Before(e.clock.Now())
	if !isHeld || !isSameLease || !isStillExpired {
		return errLeaseRenewed
	}
	// Record the lost run, so analytics counts it as a lease_lost failure rather than not at all
	lost := store.UsageEvent{
		At: e.clock.Now(), PerformanceID: current.PerformanceID, PartID: current.ID, Section: current.Section,
		Attempt: current.Attempt, Instrument: current.Instrument, ChairID: current.ChairID, ExitReason: ClassLeaseLost,
		DurationMs: e.clock.Now().Sub(current.StartedAt).Milliseconds(),
	}
	if err := tx.InsertUsage(ctx, lost); err != nil {
		return err
	}
	return e.failAttempt(ctx, tx, current, attemptFailure{class: ClassLeaseLost, isRetryable: true, isInfra: true})
}
