package chair

import (
	"context"
	"errors"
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
}

// leaseOnce asks for work and starts a goroutine per assignment; reports whether it got any
func (c *Chair) leaseOnce(ctx context.Context) (bool, error) {
	free := c.freeSlots()
	if free <= 0 {
		return false, nil
	}
	req := connect.NewRequest(&cmv1.LeaseRequest{
		ChairId: c.opts.ID, FreeSlots: convert.Int32(free), Labels: c.opts.Labels, Instruments: c.opts.Instruments.Names(),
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

	log.Info("part started", "instrument", a.Instrument)
	result, err := c.execute(runCtx, a)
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
	c.report(reportCtx, a, reason, result, log)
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

func (c *Chair) execute(ctx context.Context, a *cmv1.Assignment) (instrument.Result, error) {
	inst, isFound := c.opts.Instruments.Get(a.Instrument)
	if !isFound {
		return instrument.Result{}, errors.New("instrument not installed on this chair: " + a.Instrument)
	}
	workdir, err := c.workdirFor(a.PerformanceId)
	if err != nil {
		return instrument.Result{}, err
	}
	return inst.Run(ctx, instrument.RunRequest{
		PartID: a.PartId, Workdir: workdir, Run: a.Run, Env: a.Env,
		Timeout: time.Duration(a.TimeoutSeconds) * time.Second,
	})
}
