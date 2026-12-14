package engine

import (
	"context"
	"slices"
	"time"

	"github.com/saembit/concertmaster/internal/analytics"
	"github.com/saembit/concertmaster/internal/store"
)

// Stats builds the analytics report for everything recorded at or after since
func (e *Engine) Stats(ctx context.Context, since time.Time, by string) (analytics.Report, error) {
	var (
		runs  []store.Run
		perfs []store.Performance
	)
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		if runs, err = tx.RunsSince(ctx, since, analytics.MaxRows+1); err != nil {
			return err
		}
		perfs, err = tx.PerformancesSince(ctx, since, analytics.MaxRows+1)
		return err
	})
	if err != nil {
		return analytics.Report{}, err
	}
	// Past the cap the oldest rows are dropped, and the report says so
	isTruncated := len(runs) > analytics.MaxRows || len(perfs) > analytics.MaxRows
	runs, perfs = runs[:min(len(runs), analytics.MaxRows)], perfs[:min(len(perfs), analytics.MaxRows)]
	slices.Reverse(runs)
	report, err := analytics.Build(since, by, runs, perfs)
	report.IsTruncated = isTruncated
	return report, err
}

// Now is the engine's clock, for callers that turn a relative window into a time
func (e *Engine) Now() time.Time {
	return e.clock.Now()
}
