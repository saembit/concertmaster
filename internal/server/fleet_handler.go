package server

import (
	"context"
	"log/slog"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/convert"
	"github.com/saembit/concertmaster/internal/engine"
)

type fleetHandler struct {
	eng *engine.Engine
	log *slog.Logger
}

var _ cmv1connect.FleetServiceHandler = (*fleetHandler)(nil)

func (h *fleetHandler) ListChairs(ctx context.Context, _ *connect.Request[cmv1.ListChairsRequest]) (*connect.Response[cmv1.ListChairsResponse], error) {
	chairs, err := h.eng.ListChairs(ctx)
	if err != nil {
		mapped := toConnectError(err)
		h.log.Error("list chairs failed", "err", err)
		return nil, mapped
	}
	resp := &cmv1.ListChairsResponse{}
	for _, c := range chairs {
		resp.Chairs = append(resp.Chairs, &cmv1.ChairInfo{
			Id: c.ID, Labels: c.Labels, Instruments: c.Instruments, LastSeenAt: timestamp(c.LastSeenAt),
			Running: convert.Int32(c.Running),
		})
	}
	return connect.NewResponse(resp), nil
}
