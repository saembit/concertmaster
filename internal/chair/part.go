package chair

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/convert"
	"github.com/saembit/concertmaster/internal/instrument"
)

const (
	completeAttempts = 6
	completeBackoff  = time.Second
	reportTimeout    = 15 * time.Second
	// reportBudget caps all report retries during normal running
	reportBudget = 2 * time.Minute
	// shutdownReportGrace caps them once the chair is stopping, so a stop finishes well inside a service manager's timeout
	shutdownReportGrace = 15 * time.Second
)

var reasons = map[instrument.Reason]cmv1.ExitReason{
	instrument.ReasonOK:        cmv1.ExitReason_EXIT_REASON_OK,
	instrument.ReasonFailed:    cmv1.ExitReason_EXIT_REASON_FAILED,
	instrument.ReasonTimeout:   cmv1.ExitReason_EXIT_REASON_TIMEOUT,
	instrument.ReasonCancelled: cmv1.ExitReason_EXIT_REASON_CANCELLED,
	instrument.ReasonCrashed:   cmv1.ExitReason_EXIT_REASON_CRASHED,

	instrument.ReasonRateLimited: cmv1.ExitReason_EXIT_REASON_RATE_LIMITED,
}

// leaseOnce asks for work and starts a goroutine per assignment; reports whether it got any
func (c *Chair) leaseOnce(ctx context.Context) (bool, error) {
	free := c.freeSlots()
	if free <= 0 {
		return false, nil
	}
	req := connect.NewRequest(&cmv1.LeaseRequest{
		ChairId: c.opts.ID, FreeSlots: convert.Int32(free), Labels: c.opts.Labels, Instruments: c.opts.Instruments.Names(),
		WaitSeconds: convert.Int32(int(max(c.opts.LeaseWait, 0) / time.Second)),
	})
	resp, err := c.opts.Client.Lease(ctx, req)
	if err != nil {
		return false, err
	}
	for _, a := range resp.Msg.Assignments {
		c.adjustRunning(1)
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			defer c.adjustRunning(-1)
			c.runAssignment(ctx, a)
		}()
	}
	return len(resp.Msg.Assignments) > 0, nil
}

// runAssignment runs one part, heartbeating until it ends, then reports the result
func (c *Chair) runAssignment(chairCtx context.Context, a *cmv1.Assignment) {
	log := c.opts.Logger.With("part", a.PartId, "section", a.Section, "epoch", a.LeaseEpoch)
	runCtx, stopRun := context.WithCancel(context.WithoutCancel(chairCtx))
	defer stopRun()
	stopWatch := context.AfterFunc(chairCtx, stopRun)
	defer stopWatch()

	isLeaseLost := make(chan struct{})
	go c.heartbeat(runCtx, a, stopRun, isLeaseLost)

	log.Info("part started", "instrument", a.Instrument, "attempt", a.Attempt)
	result, diff, err := c.execute(runCtx, a, log)
	stopRun()
	select {
	case <-isLeaseLost:
		// Someone else owns the part now; reporting would be refused anyway
		log.Warn("lease lost, dropping result")
		return
	default:
	}
	reason := reasons[result.Reason]
	if err != nil {
		log.Error("part could not run", "err", err)
		reason = cmv1.ExitReason_EXIT_REASON_CRASHED
		result.Output = err.Error()
	}
	if chairCtx.Err() != nil && result.Reason == instrument.ReasonCancelled {
		reason = cmv1.ExitReason_EXIT_REASON_INTERRUPTED
	}
	reportCtx, cancelReport := reportContext(chairCtx)
	defer cancelReport()
	c.report(reportCtx, a, reason, result, diff, log)
}

// reportContext outlives chair shutdown long enough to deliver a result, but no longer than
// shutdownReportGrace after the chair starts stopping
func reportContext(chairCtx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(chairCtx), reportBudget)
	// Once the chair stops, the remaining budget shrinks to the shutdown grace
	stopWatch := context.AfterFunc(chairCtx, func() {
		graceCtx, graceCancel := context.WithTimeout(ctx, shutdownReportGrace)
		<-graceCtx.Done()
		graceCancel()
		cancel()
	})
	return ctx, func() {
		stopWatch()
		cancel()
	}
}

func (c *Chair) execute(ctx context.Context, a *cmv1.Assignment, log *slog.Logger) (instrument.Result, *diffResult, error) {
	inst, isFound := c.opts.Instruments.Get(a.Instrument)
	if !isFound {
		return instrument.Result{}, nil, errors.New("instrument not installed on this chair: " + a.Instrument)
	}
	workdir, err := c.workdirFor(a.PerformanceId)
	if err != nil {
		return instrument.Result{}, nil, err
	}
	baseline, hasBaseline := c.beginSnapshot(ctx, workdir, a.PartId, int(a.Attempt), log)
	result, err := inst.Run(ctx, instrument.RunRequest{
		PartID: a.PartId, Attempt: int(a.Attempt), Workdir: workdir, Run: a.Run, Prompt: a.Prompt,
		Model: a.Model, Permissions: a.Permissions, Env: a.Env,
		Timeout: time.Duration(a.TimeoutSeconds) * time.Second,
	})
	if !hasBaseline {
		return result, nil, err
	}
	// Snapshot even after a cancel; what the part changed is useful to see either way
	diff, diffErr := c.snap.finish(context.WithoutCancel(ctx), workdir, baseline,
		fmt.Sprintf("%s %s attempt %d", a.Section, a.PartId, a.Attempt))
	if diffErr != nil {
		log.Warn("diff capture failed", "err", diffErr)
		return result, nil, err
	}
	if diff.content == "" {
		// Nothing changed; reporting no diff keeps "has diff" meaningful
		return result, nil, err
	}
	return result, &diff, err
}

// beginSnapshot returns the part's baseline, and false when diffs are off or git failed
func (c *Chair) beginSnapshot(ctx context.Context, workdir, partID string, attempt int, log *slog.Logger) (baseline, bool) {
	if c.snap == nil {
		return baseline{}, false
	}
	b, err := c.snap.begin(ctx, workdir, partID, attempt)
	if err != nil {
		log.Warn("diff baseline failed, running without diff capture", "err", err)
		return baseline{}, false
	}
	return b, true
}
