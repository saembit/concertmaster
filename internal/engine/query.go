package engine

import (
	"context"

	"github.com/saembit/concertmaster/internal/store"
)

// PerformanceView is a performance with its parts, for reads
type PerformanceView struct {
	Performance store.Performance
	Parts       []store.Part
}

// Get returns one performance and its parts
func (e *Engine) Get(ctx context.Context, id string) (PerformanceView, error) {
	var view PerformanceView
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		perf, err := tx.GetPerformance(ctx, id)
		if err != nil {
			return mapNotFound(err)
		}
		parts, err := tx.ListParts(ctx, id)
		if err != nil {
			return err
		}
		view = PerformanceView{Performance: perf, Parts: parts}
		return nil
	})
	return view, err
}

// List returns performances newest first
func (e *Engine) List(ctx context.Context, f store.ListFilter) ([]store.Performance, error) {
	var out []store.Performance
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		out, err = tx.ListPerformances(ctx, f)
		return err
	})
	return out, err
}

// GetDiff returns the diff a part's attempt captured; attempt 0 means the latest
func (e *Engine) GetDiff(ctx context.Context, partID string, attempt int) (store.Diff, error) {
	var diff store.Diff
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		diff, err = tx.GetDiff(ctx, partID, attempt)
		return mapNotFound(err)
	})
	return diff, err
}

// ListChairs returns the chairs the server has seen, with how many parts each holds
func (e *Engine) ListChairs(ctx context.Context) ([]store.Chair, error) {
	var chairs []store.Chair
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		chairs, err = tx.ListChairs(ctx)
		return err
	})
	return chairs, err
}
