package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/relay"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// Errors a start can end with before the engine sees it
var (
	errBadProject     = errors.New("invalid project name")
	errWorkspaceFetch = errors.New("the server could not fetch the workspace")
)

// starter begins performances for every way one can start: the API, cron and hooks. It fetches the
// score's workspace into the relay first, so the first sections can run at once
type starter struct {
	eng   *engine.Engine
	relay *relay.Relay
	log   *slog.Logger
}

func (s *starter) start(ctx context.Context, req engine.StartRequest) (store.Performance, error) {
	if req.ID == "" {
		req.ID = engine.NewPerformanceID()
	}
	// A repeat start returns the first one before fetching anything
	if req.IdempotencyKey != "" {
		existing, isFound, err := s.eng.PerformanceByKey(ctx, req.IdempotencyKey)
		if err != nil || isFound {
			return existing, err
		}
	}
	if err := s.prepareWorkspace(ctx, &req); err != nil {
		return store.Performance{}, err
	}
	return s.eng.Start(ctx, req)
}

func (s *starter) prepareWorkspace(ctx context.Context, req *engine.StartRequest) error {
	if s.relay == nil {
		return nil
	}
	if req.Project == "" {
		req.Project = "default"
	}
	if !relay.ValidProject(req.Project) {
		return fmt.Errorf("%w: %q", errBadProject, req.Project)
	}
	plan, err := score.Compile(req.ScoreYAML)
	if err != nil {
		return err
	}
	if plan.Score.Workspace == nil {
		return s.relay.Ensure(ctx, req.Project)
	}
	ws := plan.Score.Workspace
	sha, err := s.relay.FetchBase(ctx, req.Project, req.ID, ws.Repo, ws.Ref)
	if err != nil {
		s.log.Warn("workspace fetch failed", "repo", ws.Repo, "ref", ws.Ref, "err", err)
		return fmt.Errorf("%w: %s at %s", errWorkspaceFetch, ws.Repo, ws.Ref)
	}
	req.BaseSHA = sha
	return nil
}
