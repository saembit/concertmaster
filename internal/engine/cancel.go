package engine

import (
	"context"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

var zeroTime time.Time

// Cancel stops a performance: queued parts are cancelled now, held parts are told to stop at their next heartbeat
func (e *Engine) Cancel(ctx context.Context, performanceID, actor string) (store.Performance, error) {
	var perf store.Performance
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		perf, err = tx.GetPerformance(ctx, performanceID)
		if err != nil {
			return mapNotFound(err)
		}
		if perf.State.IsTerminal() {
			return ErrTerminal
		}
		if err := e.stopActiveParts(ctx, tx, perf.ID); err != nil {
			return err
		}
		if err := e.endPerformance(ctx, tx, perf, store.PerformanceCancelled, actor); err != nil {
			return err
		}
		perf, err = tx.GetPerformance(ctx, performanceID)
		return err
	})
	return perf, err
}

// stopActiveParts cancels waiting parts and flags held ones so their chair stops them
func (e *Engine) stopActiveParts(ctx context.Context, tx store.Tx, performanceID string) error {
	parts, err := tx.ListParts(ctx, performanceID)
	if err != nil {
		return err
	}
	now := e.clock.Now()
	for _, part := range parts {
		guard := store.PartGuard{State: part.State, LeaseEpoch: part.LeaseEpoch}
		switch part.State {
		case store.PartQueued, store.PartParked:
			part.State = store.PartCancelled
			part.EndedAt = now
		case store.PartLeased, store.PartRunning:
			part.IsCancelWanted = true
		default:
			continue
		}
		if err := tx.UpdatePart(ctx, part, guard); err != nil {
			return err
		}
	}
	return nil
}
