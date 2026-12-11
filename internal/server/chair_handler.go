package server

import (
	"context"
	"errors"
	"log/slog"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/scheduler"
)

const maxSlotsPerLease = 64

type chairHandler struct {
	eng *engine.Engine
	log *slog.Logger
}

var _ cmv1connect.ChairServiceHandler = (*chairHandler)(nil)

func (h *chairHandler) Lease(ctx context.Context, req *connect.Request[cmv1.LeaseRequest]) (*connect.Response[cmv1.LeaseResponse], error) {
	msg := req.Msg
	if msg.ChairId == "" || msg.FreeSlots < 0 || msg.FreeSlots > maxSlotsPerLease {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("chair_id required and free_slots must be 0 to 64"))
	}
	offer := scheduler.ChairOffer{ChairID: msg.ChairId, FreeSlots: int(msg.FreeSlots), Labels: msg.Labels, Instruments: msg.Instruments}
	parts, err := h.eng.Lease(ctx, offer)
	if err != nil {
		return nil, h.fail("lease", err)
	}
	ttl := int64(h.eng.LeaseTTL().Seconds())
	resp := &cmv1.LeaseResponse{}
	for _, p := range parts {
		resp.Assignments = append(resp.Assignments, &cmv1.Assignment{
			PartId: p.ID, PerformanceId: p.PerformanceID, Section: p.Section, LeaseEpoch: p.LeaseEpoch,
			Instrument: p.Instrument, Run: p.Run, Env: p.Env, TimeoutSeconds: p.TimeoutSeconds, LeaseTtlSeconds: ttl,
		})
	}
	return connect.NewResponse(resp), nil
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
	err := h.eng.CompletePart(ctx, engine.Completion{
		ChairID: msg.ChairId, PartID: msg.PartId, LeaseEpoch: msg.LeaseEpoch, Reason: reason,
		ExitCode: int(msg.ExitCode), OutputTail: msg.OutputTail,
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
