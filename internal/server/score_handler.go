package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

type scoreHandler struct {
	eng *engine.Engine
	log *slog.Logger
}

var _ cmv1connect.ScoreServiceHandler = (*scoreHandler)(nil)

func (*scoreHandler) Validate(_ context.Context, req *connect.Request[cmv1.ValidateScoreRequest]) (*connect.Response[cmv1.ValidateScoreResponse], error) {
	plan, err := score.Compile([]byte(req.Msg.ScoreYaml))
	var validation *score.ValidationError
	if errors.As(err, &validation) {
		return connect.NewResponse(&cmv1.ValidateScoreResponse{IsValid: false, Problems: validation.Problems}), nil
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&cmv1.ValidateScoreResponse{IsValid: true, ScoreHash: plan.Hash, Sections: plan.SectionNames()}), nil
}

func (h *scoreHandler) Apply(ctx context.Context, req *connect.Request[cmv1.ApplyScoreRequest]) (*connect.Response[cmv1.ApplyScoreResponse], error) {
	project := req.Msg.Project
	if project == "" {
		project = "default"
	}
	if len(req.Msg.ScoreYaml) == 0 || len(req.Msg.ScoreYaml) > maxScoreBytes {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("score_yaml must be 1 byte to 256 KiB"))
	}
	reg, err := h.eng.Register(ctx, project, []byte(req.Msg.ScoreYaml))
	if err != nil {
		return nil, h.fail("apply", err)
	}
	out := toRegistration(reg)
	if out.WebhookPath != "" {
		out.WebhookSecret = reg.WebhookSecret
	}
	return connect.NewResponse(&cmv1.ApplyScoreResponse{Registration: out}), nil
}

func (h *scoreHandler) List(ctx context.Context, _ *connect.Request[cmv1.ListScoresRequest]) (*connect.Response[cmv1.ListScoresResponse], error) {
	regs, err := h.eng.Registrations(ctx)
	if err != nil {
		return nil, h.fail("list scores", err)
	}
	resp := &cmv1.ListScoresResponse{}
	for _, r := range regs {
		resp.Registrations = append(resp.Registrations, toRegistration(r))
	}
	return connect.NewResponse(resp), nil
}

func (h *scoreHandler) Remove(ctx context.Context, req *connect.Request[cmv1.RemoveScoreRequest]) (*connect.Response[cmv1.RemoveScoreResponse], error) {
	project := req.Msg.Project
	if project == "" {
		project = "default"
	}
	if err := h.eng.Unregister(ctx, project, req.Msg.Name); err != nil {
		return nil, h.fail("remove score", err)
	}
	return connect.NewResponse(&cmv1.RemoveScoreResponse{}), nil
}

func (h *scoreHandler) fail(op string, err error) error {
	mapped := toConnectError(err)
	if connect.CodeOf(mapped) == connect.CodeInternal {
		h.log.Error(op+" failed", "err", err)
	}
	return mapped
}

// toRegistration describes a registered score without its secret
func toRegistration(r store.Registration) *cmv1.Registration {
	out := &cmv1.Registration{Project: r.Project, Name: r.Name, ScoreHash: r.ScoreHash, UpdatedAt: timestamp(r.UpdatedAt)}
	plan, err := score.Compile([]byte(r.Source))
	if err != nil {
		return out
	}
	for _, c := range plan.Score.Cues {
		out.Cues = append(out.Cues, describeCue(c))
		if c.Kind() == score.CueWebhook {
			out.WebhookPath = hookPath(r.Project, r.Name)
		}
	}
	return out
}

func describeCue(c score.Cue) string {
	switch c.Kind() {
	case score.CueCron:
		return "cron " + c.Cron
	case score.CueGitHubIssue:
		return fmt.Sprintf("github_issue %s label %s", c.GitHubIssue.Repo, c.GitHubIssue.Label)
	default:
		return c.Kind()
	}
}
