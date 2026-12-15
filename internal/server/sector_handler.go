package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/rampdown"
	"github.com/saembit/concertmaster/internal/store"
)

// Request bounds for sector calls
const (
	maxSectorBytes   = 64 << 10
	maxHandoffBytes  = 16 << 10
	defaultSessions  = 20
	maxSessions      = 200
	maxRampDownDelay = 24 * 60 * 60
)

type sectorHandler struct {
	eng *engine.Engine
	log *slog.Logger
}

var _ cmv1connect.SectorServiceHandler = (*sectorHandler)(nil)

// TODO: once phase 2 lands, every call checks the caller's role on the sector
func (h *sectorHandler) Apply(ctx context.Context, req *connect.Request[cmv1.ApplySectorRequest]) (*connect.Response[cmv1.ApplySectorResponse], error) {
	if len(req.Msg.SectorYaml) == 0 || len(req.Msg.SectorYaml) > maxSectorBytes {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("sector_yaml must be 1 byte to 64 KiB"))
	}
	s, err := h.eng.ApplySector(ctx, []byte(req.Msg.SectorYaml), engine.ActorOperator)
	if err != nil {
		return nil, h.fail("apply sector", err)
	}
	return connect.NewResponse(&cmv1.ApplySectorResponse{Sector: toSector(s)}), nil
}

func (h *sectorHandler) Get(ctx context.Context, req *connect.Request[cmv1.GetSectorRequest]) (*connect.Response[cmv1.GetSectorResponse], error) {
	s, err := h.eng.GetSector(ctx, req.Msg.Name)
	if err != nil {
		return nil, h.fail("get sector", err)
	}
	resp := &cmv1.GetSectorResponse{Sector: toSector(s)}
	sessions, err := h.eng.ListSessions(ctx, s.Name, 1)
	if err != nil {
		return nil, h.fail("get sector", err)
	}
	if len(sessions) == 1 && sessions[0].State != store.SessionEnded {
		resp.Session = toSession(sessions[0])
	}
	handoffs, err := h.eng.LatestHandoffs(ctx, s.Name)
	if err != nil {
		return nil, h.fail("get sector", err)
	}
	resp.Handoffs = toHandoffs(handoffs)
	return connect.NewResponse(resp), nil
}

func (h *sectorHandler) List(ctx context.Context, req *connect.Request[cmv1.ListSectorsRequest]) (*connect.Response[cmv1.ListSectorsResponse], error) {
	sectors, err := h.eng.ListSectors(ctx, req.Msg.Login)
	if err != nil {
		return nil, h.fail("list sectors", err)
	}
	resp := &cmv1.ListSectorsResponse{}
	for _, s := range sectors {
		resp.Sectors = append(resp.Sectors, toSector(s))
	}
	return connect.NewResponse(resp), nil
}

func (h *sectorHandler) Open(ctx context.Context, req *connect.Request[cmv1.OpenSessionRequest]) (*connect.Response[cmv1.OpenSessionResponse], error) {
	// Handoffs are read first, since the new session has none of its own yet
	handoffs, err := h.eng.LatestHandoffs(ctx, req.Msg.Sector)
	if err != nil {
		return nil, h.fail("open session", err)
	}
	s, err := h.eng.OpenSession(ctx, req.Msg.Sector, engine.ActorOperator)
	if err != nil {
		return nil, h.fail("open session", err)
	}
	return connect.NewResponse(&cmv1.OpenSessionResponse{Session: toSession(s), Handoffs: toHandoffs(handoffs)}), nil
}

func (h *sectorHandler) End(ctx context.Context, req *connect.Request[cmv1.EndSessionRequest]) (*connect.Response[cmv1.EndSessionResponse], error) {
	reason := req.Msg.Reason
	if reason == "" {
		reason = "logout"
	}
	if err := h.eng.EndSession(ctx, req.Msg.SessionId, reason, engine.ActorOperator); err != nil {
		return nil, h.fail("end session", err)
	}
	return connect.NewResponse(&cmv1.EndSessionResponse{}), nil
}

func (h *sectorHandler) RampDown(ctx context.Context, req *connect.Request[cmv1.RampDownRequest]) (*connect.Response[cmv1.RampDownResponse], error) {
	if req.Msg.Clear {
		s, err := h.eng.ClearRampdown(ctx, req.Msg.Sector, engine.ActorOperator)
		if err != nil {
			return nil, h.fail("clear ramp down", err)
		}
		return connect.NewResponse(&cmv1.RampDownResponse{Session: toSession(s)}), nil
	}
	kind := req.Msg.Reason
	if kind == "" {
		kind = rampdown.TriggerAdmin
	}
	if kind != rampdown.TriggerAdmin && kind != rampdown.TriggerModeSwitch {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("reason must be admin or mode_switch"))
	}
	if req.Msg.InSeconds < 0 || req.Msg.InSeconds > maxRampDownDelay {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("in_seconds must be 0 to 86400"))
	}
	at := h.eng.Now().Add(time.Duration(req.Msg.InSeconds) * time.Second)
	s, err := h.eng.TightenDeadline(ctx, req.Msg.Sector, rampdown.Trigger{Kind: kind, At: at}, engine.ActorOperator)
	if err != nil {
		return nil, h.fail("ramp down", err)
	}
	return connect.NewResponse(&cmv1.RampDownResponse{Session: toSession(s)}), nil
}

func (h *sectorHandler) ListSessions(ctx context.Context, req *connect.Request[cmv1.ListSessionsRequest]) (*connect.Response[cmv1.ListSessionsResponse], error) {
	limit := int(req.Msg.Limit)
	if limit == 0 {
		limit = defaultSessions
	}
	if limit < 1 || limit > maxSessions {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("limit must be 1 to 200"))
	}
	sessions, err := h.eng.ListSessions(ctx, req.Msg.Sector, limit)
	if err != nil {
		return nil, h.fail("list sessions", err)
	}
	resp := &cmv1.ListSessionsResponse{}
	for _, s := range sessions {
		resp.Sessions = append(resp.Sessions, toSession(s))
	}
	return connect.NewResponse(resp), nil
}

func (h *sectorHandler) Handoff(ctx context.Context, req *connect.Request[cmv1.HandoffRequest]) (*connect.Response[cmv1.HandoffResponse], error) {
	if req.Msg.Agent == "" || len(req.Msg.Body) == 0 || len(req.Msg.Body) > maxHandoffBytes {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("agent is required and body must be 1 byte to 16 KiB"))
	}
	if err := h.eng.RecordHandoff(ctx, req.Msg.SessionId, req.Msg.Agent, req.Msg.Body, engine.ActorOperator); err != nil {
		return nil, h.fail("record handoff", err)
	}
	return connect.NewResponse(&cmv1.HandoffResponse{}), nil
}

func (h *sectorHandler) fail(op string, err error) error {
	mapped := toConnectError(err)
	if connect.CodeOf(mapped) == connect.CodeInternal {
		h.log.Error(op+" failed", "err", err)
	}
	return mapped
}

func toSector(s store.Sector) *cmv1.Sector {
	return &cmv1.Sector{Name: s.Name, Owner: s.Owner, ConfigYaml: s.ConfigYAML, ConfigHash: s.ConfigHash,
		UpdatedAt: timestamp(s.UpdatedAt)}
}

func toSession(s store.Session) *cmv1.Session {
	return &cmv1.Session{
		Id: s.ID, Sector: s.Sector, ChairId: s.ChairID, State: string(s.State), Stage: s.Stage,
		AgentState: s.AgentState, StartedAt: timestamp(s.StartedAt), DeadlineAt: timestamp(s.DeadlineAt),
		DeadlineReason: s.DeadlineReason, EndedAt: timestamp(s.EndedAt), EndReason: s.EndReason,
	}
}

func toHandoffs(handoffs []store.Handoff) []*cmv1.Handoff {
	out := make([]*cmv1.Handoff, 0, len(handoffs))
	for _, h := range handoffs {
		out = append(out, &cmv1.Handoff{SessionId: h.SessionID, Agent: h.Agent, Body: h.Body, CreatedAt: timestamp(h.CreatedAt)})
	}
	return out
}
