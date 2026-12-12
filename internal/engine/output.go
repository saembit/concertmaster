package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// Output retry limits: attempts back off from the server's base wait, doubling up to OutputRetryCap,
// so the default 30s base rides out about three hours of GitHub trouble
const (
	MaxOutputAttempts = 10
	OutputRetryCap    = time.Hour
)

// OutputJob is a succeeded performance whose pull request still needs opening
type OutputJob struct {
	Performance store.Performance
	PR          score.GitHubPR
	// Checkpoint is the relay commit of the PR's from section
	Checkpoint string
	ScoreName  string
}

// PendingOutputs returns outputs still to deliver
func (e *Engine) PendingOutputs(ctx context.Context, limit int) ([]OutputJob, error) {
	var jobs []OutputJob
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		ids, err := tx.PendingOutputs(ctx, e.clock.Now(), limit)
		if err != nil {
			return err
		}
		for _, id := range ids {
			job, err := outputJob(ctx, tx, id)
			if err != nil {
				// One bad job must not hold up the rest, so it fails on its own
				if markErr := e.failOutput(ctx, tx, id, err); markErr != nil {
					return markErr
				}
				continue
			}
			jobs = append(jobs, job)
		}
		return nil
	})
	return jobs, err
}

func outputJob(ctx context.Context, tx store.Tx, id string) (OutputJob, error) {
	perf, err := tx.GetPerformance(ctx, id)
	if err != nil {
		return OutputJob{}, err
	}
	plan, err := planFor(ctx, tx, perf)
	if err != nil {
		return OutputJob{}, err
	}
	if plan.Score.Output == nil || plan.Score.Output.GitHubPR == nil {
		return OutputJob{}, fmt.Errorf("performance %s has no output to deliver", id)
	}
	pr := *plan.Score.Output.GitHubPR
	parts, err := tx.ListParts(ctx, perf.ID)
	if err != nil {
		return OutputJob{}, err
	}
	job := OutputJob{Performance: perf, PR: pr, ScoreName: plan.Score.Name}
	if latest, isFound := latestCheckpoints(parts)[pr.From]; isFound {
		job.Checkpoint = latest.Checkpoint
	}
	return job, nil
}

// ErrOutputFinal marks a delivery error that retrying cannot fix, like a template that fails to render
var ErrOutputFinal = errors.New("output cannot be delivered")

func (e *Engine) failOutput(ctx context.Context, tx store.Tx, id string, cause error) error {
	perf, err := tx.GetPerformance(ctx, id)
	if err != nil {
		return err
	}
	out := perf.Output
	out.State, out.Error = store.OutputFailed, cause.Error()
	if err := tx.SetOutput(ctx, id, out); err != nil {
		return err
	}
	return e.journal(ctx, tx, ActorSystem, "performance", id, "output.failed", map[string]any{"error": out.Error})
}

// RecordOutput stores how an output delivery went: done with its URL, or one more failed attempt
// retried after a backoff from retryBase, final after MaxOutputAttempts or for an ErrOutputFinal
func (e *Engine) RecordOutput(ctx context.Context, performanceID, url string, deliveryErr error, retryBase time.Duration) error {
	return e.store.WithTx(ctx, func(tx store.Tx) error {
		perf, err := tx.GetPerformance(ctx, performanceID)
		if err != nil {
			return err
		}
		out := perf.Output
		out.Attempts++
		event := "output.done"
		switch {
		case deliveryErr == nil:
			out.State, out.URL, out.Error = store.OutputDone, url, ""
		case out.Attempts >= MaxOutputAttempts, errors.Is(deliveryErr, ErrOutputFinal):
			out.State, out.Error, event = store.OutputFailed, deliveryErr.Error(), "output.failed"
		default:
			out.Error, event = deliveryErr.Error(), "output.retry"
			out.NextAt = e.clock.Now().Add(outputBackoff(retryBase, out.Attempts))
		}
		if err := tx.SetOutput(ctx, performanceID, out); err != nil {
			return err
		}
		return e.journal(ctx, tx, ActorSystem, "performance", performanceID, event, map[string]any{"url": out.URL, "error": out.Error})
	})
}

func outputBackoff(base time.Duration, attempts int) time.Duration {
	wait := base
	for i := 1; i < attempts && wait < OutputRetryCap; i++ {
		wait *= 2
	}
	return min(wait, OutputRetryCap)
}
