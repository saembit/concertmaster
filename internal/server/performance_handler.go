package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/convert"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/relay"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

const maxScoreBytes = 256 * 1024

type performanceHandler struct {
	eng   *engine.Engine
	log   *slog.Logger
	relay *relay.Relay
}

var _ cmv1connect.PerformanceServiceHandler = (*performanceHandler)(nil)

func (h *performanceHandler) Perform(ctx context.Context, req *connect.Request[cmv1.PerformRequest]) (*connect.Response[cmv1.PerformResponse], error) {
	msg := req.Msg
	if len(msg.ScoreYaml) == 0 || len(msg.ScoreYaml) > maxScoreBytes {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("score_yaml must be 1 byte to 256 KiB"))
	}
	start := engine.StartRequest{
		Project: msg.Project, ScoreYAML: []byte(msg.ScoreYaml), Priority: int(msg.Priority),
		IdempotencyKey: msg.IdempotencyKey, CueKind: "manual", Actor: "operator", Params: msg.Params,
		ID: engine.NewPerformanceID(),
	}
	if err := h.prepareWorkspace(ctx, &start); err != nil {
		return nil, err
	}
	perf, err := h.eng.Start(ctx, start)
	if err != nil {
		return nil, h.fail("perform", err)
	}
	view, err := h.eng.Get(ctx, perf.ID)
	if err != nil {
		return nil, h.fail("perform read back", err)
	}
	return connect.NewResponse(&cmv1.PerformResponse{Performance: toPerformance(view.Performance, view.Parts)}), nil
}

// prepareWorkspace makes the project's relay repo and fetches the score's upstream code into it
// before the performance exists, so its first sections can start right away
func (h *performanceHandler) prepareWorkspace(ctx context.Context, req *engine.StartRequest) error {
	if h.relay == nil {
		return nil
	}
	if req.Project == "" {
		req.Project = "default"
	}
	if !relay.ValidProject(req.Project) {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("project %q is not a valid name", req.Project))
	}
	plan, err := score.Compile(req.ScoreYAML)
	if err != nil {
		return h.fail("perform", err)
	}
	if plan.Score.Workspace == nil {
		if err := h.relay.Ensure(ctx, req.Project); err != nil {
			return h.fail("relay", err)
		}
		return nil
	}
	ws := plan.Score.Workspace
	sha, err := h.relay.FetchBase(ctx, req.Project, req.ID, ws.Repo, ws.Ref)
	if err != nil {
		h.log.Warn("workspace fetch failed", "repo", ws.Repo, "ref", ws.Ref, "err", err)
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("fetch workspace %s at %s: the server could not reach it", ws.Repo, ws.Ref))
	}
	req.BaseSHA = sha
	return nil
}

func (h *performanceHandler) Get(ctx context.Context, req *connect.Request[cmv1.GetPerformanceRequest]) (*connect.Response[cmv1.GetPerformanceResponse], error) {
	view, err := h.eng.Get(ctx, req.Msg.Id)
	if err != nil {
		return nil, h.fail("get", err)
	}
	return connect.NewResponse(&cmv1.GetPerformanceResponse{Performance: toPerformance(view.Performance, view.Parts)}), nil
}

func (h *performanceHandler) List(ctx context.Context, req *connect.Request[cmv1.ListPerformancesRequest]) (*connect.Response[cmv1.ListPerformancesResponse], error) {
	limit := int(req.Msg.Limit)
	perfs, err := h.eng.List(ctx, store.ListFilter{Project: req.Msg.Project, Limit: limit, BeforeID: req.Msg.Cursor})
	if err != nil {
		return nil, h.fail("list", err)
	}
	resp := &cmv1.ListPerformancesResponse{}
	for _, p := range perfs {
		resp.Performances = append(resp.Performances, toPerformance(p, nil))
	}
	if limit > 0 && len(perfs) == limit {
		resp.NextCursor = perfs[len(perfs)-1].ID
	}
	return connect.NewResponse(resp), nil
}

func (h *performanceHandler) Cancel(ctx context.Context, req *connect.Request[cmv1.CancelPerformanceRequest]) (*connect.Response[cmv1.CancelPerformanceResponse], error) {
	perf, err := h.eng.Cancel(ctx, req.Msg.Id, "operator")
	if err != nil {
		return nil, h.fail("cancel", err)
	}
	return connect.NewResponse(&cmv1.CancelPerformanceResponse{Performance: toPerformance(perf, nil)}), nil
}

func (h *performanceHandler) GetDiff(ctx context.Context, req *connect.Request[cmv1.GetDiffRequest]) (*connect.Response[cmv1.GetDiffResponse], error) {
	if req.Msg.PartId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("part_id is required"))
	}
	diff, err := h.eng.GetDiff(ctx, req.Msg.PartId, int(req.Msg.Attempt))
	if err != nil {
		return nil, h.fail("get diff", err)
	}
	return connect.NewResponse(&cmv1.GetDiffResponse{
		PartId: diff.PartID, Attempt: convert.Int32(diff.Attempt), Diff: diff.Content,
		IsTruncated: diff.IsTruncated, SizeBytes: diff.SizeBytes,
	}), nil
}

func (h *performanceHandler) fail(op string, err error) error {
	mapped := toConnectError(err)
	if connect.CodeOf(mapped) == connect.CodeInternal {
		h.log.Error("performance api failed", "op", op, "err", err)
	}
	return mapped
}
