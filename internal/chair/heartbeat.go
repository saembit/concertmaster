package chair

import (
	"context"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/convert"
)

const minHeartbeatInterval = time.Second

// heartbeat keeps the lease alive at a third of its TTL. It stops the run when the server asks,
// and closes isLeaseLost when the server says another holder owns the part
func (c *Chair) heartbeat(ctx context.Context, a *cmv1.Assignment, stopRun context.CancelFunc, isLeaseLost chan<- struct{}) {
	interval := max(time.Duration(a.LeaseTtlSeconds)*time.Second/3, minHeartbeatInterval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	log := c.opts.Logger.With("part", a.PartId)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		req := connect.NewRequest(&cmv1.HeartbeatRequest{ChairId: c.opts.ID, PartId: a.PartId, LeaseEpoch: a.LeaseEpoch})
		resp, err := c.opts.Client.Heartbeat(ctx, req)
		if connect.CodeOf(err) == connect.CodeFailedPrecondition {
			close(isLeaseLost)
			stopRun()
			return
		}
		if err != nil {
			// Keep running; the lease survives a missed beat or two and the reaper handles the rest
			if ctx.Err() == nil {
				log.Warn("heartbeat failed", "err", err)
			}
			continue
		}
		if resp.Msg.IsCancelRequested {
			log.Info("server asked to stop part")
			stopRun()
			return
		}
	}
}

// report sends the result, retrying transient failures until ctx ends; a stale lease ends it quietly
func (c *Chair) report(ctx context.Context, a *cmv1.Assignment, reason cmv1.ExitReason, out outcome, log *slog.Logger) {
	result, diff := out.result, out.diff
	u := result.Usage
	msg := &cmv1.CompleteRequest{
		ChairId: c.opts.ID, PartId: a.PartId, LeaseEpoch: a.LeaseEpoch, ExitReason: reason,
		ExitCode: convert.Int32(result.ExitCode), OutputTail: result.Output, DurationMs: result.Duration.Milliseconds(),
		Usage: &cmv1.Usage{
			Model: u.Model, TokensIn: u.TokensIn, TokensOut: u.TokensOut, TokensCacheRead: u.TokensCacheRead,
			TokensCacheWrite: u.TokensCacheWrite, CostMicros: u.CostMicros,
		},
		RetryAfterSeconds: int64(result.RetryAfter / time.Second),
		Checkpoint:        out.checkpoint.sha, BaseSha: out.checkpoint.baseSHA, FailureClass: out.failureClass,
	}
	if diff != nil {
		msg.HasDiff, msg.Diff, msg.IsDiffTruncated = true, diff.content, diff.isTruncated
	}
	backoff := completeBackoff
	for attempt := 1; attempt <= completeAttempts; attempt++ {
		callCtx, cancel := context.WithTimeout(ctx, reportTimeout)
		_, err := c.opts.Client.Complete(callCtx, connect.NewRequest(msg))
		cancel()
		if err == nil {
			log.Info("part finished", "reason", reason.String(), "exit_code", result.ExitCode, "duration", result.Duration)
			return
		}
		if connect.CodeOf(err) == connect.CodeFailedPrecondition {
			log.Warn("server refused result, lease is no longer ours", "err", err)
			return
		}
		log.Warn("report failed", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			log.Error("report deadline passed; the lease will expire and the part will be retried")
			return
		case <-time.After(backoff):
		}
		backoff *= 2
	}
	log.Error("giving up on report; the lease will expire and the part will be retried")
}
