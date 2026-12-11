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
	out, err := c.execute(runCtx, a, log)
	stopRun()
	result := out.result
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
		out.failureClass = failureClassOf(err)
		if out.failureClass != "" {
			reason = cmv1.ExitReason_EXIT_REASON_FAILED
		}
	}
	out.result = result
	if chairCtx.Err() != nil && result.Reason == instrument.ReasonCancelled {
		reason = cmv1.ExitReason_EXIT_REASON_INTERRUPTED
	}
	reportCtx, cancelReport := reportContext(chairCtx)
	defer cancelReport()
	c.report(reportCtx, a, reason, out, log)
}

// outcome is everything a finished part reports
type outcome struct {
	result       instrument.Result
	diff         *diffResult
	checkpoint   checkpoint
	failureClass string
}

// failureClassOf names chair side failures the server treats differently from a crash
// classRuntime is a container runtime failure, the platform's like a workspace one
const classRuntime = "runtime"

func failureClassOf(err error) string {
	switch {
	case errors.Is(err, errMergeConflict):
		return classMergeConflict
	case errors.Is(err, errWorkspace):
		return classWorkspace
	case errors.Is(err, instrument.ErrRuntime):
		return classRuntime
	default:
		return ""
	}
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

func (c *Chair) execute(ctx context.Context, a *cmv1.Assignment, log *slog.Logger) (outcome, error) {
	inst, isFound := c.opts.Instruments.Get(a.Instrument)
	if !isFound {
		return outcome{}, errors.New("instrument not installed on this chair: " + a.Instrument)
	}
	if a.Workspace != nil {
		return c.executeInWorkspace(ctx, inst, a, log)
	}
	workdir, err := c.workdirFor(a.PerformanceId)
	if err != nil {
		return outcome{}, err
	}
	baseline, hasBaseline := c.beginSnapshot(ctx, workdir, a.PartId, int(a.Attempt), log)
	result, err := inst.Run(ctx, runRequest(a, workdir))
	out := outcome{result: result}
	if !hasBaseline {
		return out, err
	}
	// Snapshot even after a cancel; what the part changed is useful to see either way
	diff, diffErr := c.snap.finish(context.WithoutCancel(ctx), workdir, baseline, commitMessage(a))
	if diffErr != nil {
		log.Warn("diff capture failed", "err", diffErr)
		return out, err
	}
	if diff.content != "" {
		// Nothing changed means no diff, which keeps "has diff" meaningful
		out.diff = &diff
	}
	return out, err
}

// executeInWorkspace runs the part in a fresh checkout of its inputs and pushes the result to the relay
func (c *Chair) executeInWorkspace(ctx context.Context, inst instrument.Instrument, a *cmv1.Assignment, log *slog.Logger) (outcome, error) {
	if c.ws == nil {
		return outcome{}, fmt.Errorf("%w: this chair has no git, so it cannot check out workspaces", errWorkspace)
	}
	ws, err := c.ws.prepare(ctx, a.PartId, int(a.LeaseEpoch), a.Workspace)
	defer c.removeWorkspace(ws, log)
	if err != nil {
		if errors.Is(err, errMergeConflict) {
			return outcome{}, err
		}
		return outcome{}, fmt.Errorf("%w: %w", errWorkspace, err)
	}
	result, runErr := inst.Run(ctx, runRequest(a, ws.dir))
	out := outcome{result: result}
	// Push even after a failure, so the attempt can be looked at on the relay
	cp, err := c.ws.finish(context.WithoutCancel(ctx), ws, commitMessage(a))
	if err != nil {
		if result.Reason == instrument.ReasonOK && runErr == nil {
			return out, fmt.Errorf("%w: save result: %w", errWorkspace, err)
		}
		log.Warn("could not save failed attempt to the relay", "err", err)
		return out, runErr
	}
	out.checkpoint = cp
	if cp.diff.content != "" {
		out.diff = &cp.diff
	}
	return out, runErr
}

func (c *Chair) removeWorkspace(ws workspace, log *slog.Logger) {
	if err := c.ws.remove(ws); err != nil {
		log.Warn("could not remove worktree", "dir", ws.dir, "err", err)
	}
}

func runRequest(a *cmv1.Assignment, workdir string) instrument.RunRequest {
	req := instrument.RunRequest{
		PartID: a.PartId, Attempt: int(a.Attempt), LeaseEpoch: a.LeaseEpoch, Workdir: workdir, Run: a.Run,
		Prompt: a.Prompt, Model: a.Model, Permissions: a.Permissions, Env: a.Env,
		Timeout: time.Duration(a.TimeoutSeconds) * time.Second,
	}
	if sb := a.Sandbox; sb != nil {
		req.Sandbox = &instrument.Sandbox{Image: sb.Image, Network: sb.Network, Memory: sb.Memory, CPUs: sb.Cpus}
	}
	return req
}

func commitMessage(a *cmv1.Assignment) string {
	return fmt.Sprintf("%s %s attempt %d", a.Section, a.PartId, a.Attempt)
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
