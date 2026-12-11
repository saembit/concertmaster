package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/convert"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/scheduler"
)

// Limits on chair calls
const (
	maxSlotsPerLease = 64
	// MaxLeaseWait caps a long poll; it stays under the 30s client timeout and common proxy idle timeouts
	MaxLeaseWait = 25 * time.Second
	maxDiffBytes = engine.MaxDiffBytes
)

type chairHandler struct {
	eng *engine.Engine
	log *slog.Logger
	// stopping closes when the server begins shutting down, which ends every long poll at once
	stopping <-chan struct{}
}

var _ cmv1connect.ChairServiceHandler = (*chairHandler)(nil)

func (h *chairHandler) Lease(ctx context.Context, req *connect.Request[cmv1.LeaseRequest]) (*connect.Response[cmv1.LeaseResponse], error) {
	msg := req.Msg
	if msg.ChairId == "" || msg.FreeSlots < 0 || msg.FreeSlots > maxSlotsPerLease {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("chair_id required and free_slots must be 0 to 64"))
	}
	offer := scheduler.ChairOffer{ChairID: msg.ChairId, FreeSlots: int(msg.FreeSlots), Labels: msg.Labels, Instruments: msg.Instruments}
	wait := min(time.Duration(max(msg.WaitSeconds, 0))*time.Second, MaxLeaseWait)
	leased, err := h.leaseWithWait(ctx, offer, wait)
	if err != nil {
		return nil, h.fail("lease", err)
	}
	ttl := int64(h.eng.LeaseTTL().Seconds())
	resp := &cmv1.LeaseResponse{}
	for _, l := range leased {
		p := l.Part
		resp.Assignments = append(resp.Assignments, &cmv1.Assignment{
			PartId: p.ID, PerformanceId: p.PerformanceID, Section: p.Section, LeaseEpoch: p.LeaseEpoch,
			Instrument: p.Instrument, Run: p.Run, Env: p.Env, TimeoutSeconds: p.TimeoutSeconds, LeaseTtlSeconds: ttl,
			Prompt: l.Prompt, Model: p.Model, Permissions: p.Permissions, Attempt: convert.Int32(p.Attempt),
		})
	}
	return connect.NewResponse(resp), nil
}

// leaseWithWait leases now, and when nothing is ready holds the call until the queue changes,
// the wait runs out, the caller goes away or the server stops
func (h *chairHandler) leaseWithWait(ctx context.Context, offer scheduler.ChairOffer, wait time.Duration) ([]engine.Leased, error) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		// Take the wake channel before looking, so a part queued mid lease still wakes us
		changed := h.eng.QueueChanged()
		leased, err := h.eng.Lease(ctx, offer)
		if err != nil || len(leased) > 0 || wait <= 0 || offer.FreeSlots == 0 {
			return leased, err
		}
		select {
		case <-changed:
		case <-deadline.C:
			return nil, nil
		case <-ctx.Done():
			return nil, nil
		case <-h.stopping:
			return nil, nil
		}
	}
}

func (h *chairHandler) Heartbeat(ctx context.Context, req *connect.Request[cmv1.HeartbeatRequest]) (*connect.Response[cmv1.HeartbeatResponse], error) {
	msg := req.Msg
	isCancel, err := h.eng.Heartbeat(ctx, msg.ChairId, msg.PartId, msg.LeaseEpoch)
	if err != nil {
		return nil, h.fail("heartbeat", err)
	}
	ttl := int64(h.eng.LeaseTTL().Seconds())
	return connect.NewResponse(&cmv1.HeartbeatResponse{IsCancelRequested: isCancel, LeaseTtlSeconds: ttl}), nil
}

func (h *chairHandler) Complete(ctx context.Context, req *connect.Request[cmv1.CompleteRequest]) (*connect.Response[cmv1.CompleteResponse], error) {
	msg := req.Msg
	reason, isKnown := exitReasons[msg.ExitReason]
	if !isKnown {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("exit_reason is required"))
	}
	if len(msg.Diff) > maxDiffBytes {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("diff is over the 4 MiB cap"))
	}
	err := h.eng.CompletePart(ctx, engine.Completion{
		ChairID: msg.ChairId, PartID: msg.PartId, LeaseEpoch: msg.LeaseEpoch, Reason: reason,
		ExitCode: int(msg.ExitCode), OutputTail: msg.OutputTail, Duration: time.Duration(max(msg.DurationMs, 0)) * time.Millisecond,
		Usage: fromUsage(msg.Usage), HasDiff: msg.HasDiff, Diff: msg.Diff, IsDiffTruncated: msg.IsDiffTruncated,
		RetryAfter: time.Duration(max(msg.RetryAfterSeconds, 0)) * time.Second,
	})
	if err != nil {
		return nil, h.fail("complete", err)
	}
	return connect.NewResponse(&cmv1.CompleteResponse{}), nil
}

func (h *chairHandler) fail(op string, err error) error {
	mapped := toConnectError(err)
	if connect.CodeOf(mapped) == connect.CodeInternal {
		h.log.Error("chair api failed", "op", op, "err", err)
	}
	return mapped
}
