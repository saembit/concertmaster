package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/saembit/concertmaster/internal/ids"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// AnyLabel in a score means no label requirement
const AnyLabel = "any"

// StartRequest asks for a new performance of a score
type StartRequest struct {
	Project        string
	ScoreYAML      []byte
	Priority       int
	IdempotencyKey string
	CueKind        string
	// CueRef names the cue that started it, so overlapping runs of one cue can be skipped
	CueRef string
	Actor  string
	// Params fill {{ .Params.name }} in section prompts
	Params map[string]string
	// ID is used for the new performance when set, so a workspace can be fetched under it first
	ID string
	// BaseSHA is the relay commit the score's workspace resolved to
	BaseSHA string
}

// NewPerformanceID returns an id for StartRequest.ID
func NewPerformanceID() string {
	return ids.New(ids.PerformancePrefix)
}

// Start validates the score, pins it, creates the performance and enqueues its root sections.
// A repeated idempotency key returns the existing performance
func (e *Engine) Start(ctx context.Context, req StartRequest) (store.Performance, error) {
	plan, err := score.Compile(req.ScoreYAML)
	if err != nil {
		return store.Performance{}, err
	}
	if err := validateParams(req.Params); err != nil {
		return store.Performance{}, err
	}
	if req.Project == "" {
		req.Project = "default"
	}
	if plan.Score.Workspace != nil && req.BaseSHA == "" {
		return store.Performance{}, ErrNoWorkspace
	}
	if req.CueKind == "" {
		req.CueKind = "manual"
	}
	var perf store.Performance
	err = e.store.WithTx(ctx, func(tx store.Tx) error {
		existing, isExisting, err := findByKey(ctx, tx, req.IdempotencyKey)
		if err != nil {
			return err
		}
		if isExisting {
			perf = existing
			return nil
		}
		perf, err = e.createPerformance(ctx, tx, plan, req)
		return err
	})
	return perf, e.wakeIf(err)
}

func findByKey(ctx context.Context, tx store.Tx, key string) (store.Performance, bool, error) {
	if key == "" {
		return store.Performance{}, false, nil
	}
	existing, err := tx.FindPerformanceByKey(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return store.Performance{}, false, nil
	}
	if err != nil {
		return store.Performance{}, false, err
	}
	return existing, true, nil
}

func (e *Engine) createPerformance(ctx context.Context, tx store.Tx, plan score.Plan, req StartRequest) (store.Performance, error) {
	now := e.clock.Now()
	if err := tx.PutScore(ctx, plan.Hash, plan.Score.Name, string(req.ScoreYAML), now); err != nil {
		return store.Performance{}, err
	}
	id := req.ID
	if id == "" {
		id = NewPerformanceID()
	}
	perf := store.Performance{
		ID: id, Project: req.Project, BaseSHA: req.BaseSHA, ScoreName: plan.Score.Name,
		ScoreHash: plan.Hash, State: store.PerformancePending, Priority: req.Priority,
		CueKind: req.CueKind, CueRef: req.CueRef, IdempotencyKey: req.IdempotencyKey, Params: req.Params, CreatedAt: now,
	}
	if ws := plan.Score.Workspace; ws != nil {
		perf.WorkspaceRepo, perf.WorkspaceRef = ws.Repo, ws.Ref
	}
	if err := tx.InsertPerformance(ctx, perf); err != nil {
		return store.Performance{}, err
	}
	data := map[string]any{"score": plan.Score.Name, "score_hash": plan.Hash, "cue": req.CueKind}
	if err := e.journal(ctx, tx, req.Actor, "performance", perf.ID, "performance.created", data); err != nil {
		return store.Performance{}, err
	}
	if err := e.advance(ctx, tx, perf, plan); err != nil {
		return store.Performance{}, fmt.Errorf("enqueue roots: %w", err)
	}
	return perf, nil
}

// newPart builds the queued part for one section of a performance
func (e *Engine) newPart(perf store.Performance, sec score.Section, trigger string) store.Part {
	labels := slices.DeleteFunc(slices.Clone(sec.Chair.Labels), func(l string) bool { return l == AnyLabel })
	var chain []string
	if len(sec.Fallback) > 0 {
		chain = append([]string{sec.Instrument}, sec.Fallback...)
	}
	var sandbox *store.Sandbox
	if sb := sec.Sandbox; sb != nil {
		sandbox = &store.Sandbox{Image: sb.Image, Network: sb.Network, Memory: sb.Memory, CPUs: sb.CPUs}
		// Only chairs with a working container runtime can take it
		if !slices.Contains(labels, score.SandboxLabel) {
			labels = append(labels, score.SandboxLabel)
		}
	}
	return store.Part{
		Chain: chain, Sandbox: sandbox,
		ID: ids.New(ids.PartPrefix), PerformanceID: perf.ID, Section: sec.Name, Attempt: 1,
		MaxAttempts: sec.MaxAttempts, State: store.PartQueued, Instrument: sec.Instrument, Run: sec.Run,
		Prompt: sec.Prompt, Model: sec.Model, Permissions: sec.Permissions, Env: sec.Env, Labels: labels, TimeoutSeconds: int64(score.TimeoutOf(sec).Seconds()),
		Priority: perf.Priority, Trigger: trigger, CreatedAt: e.clock.Now(),
	}
}

// planFor loads and compiles the score a performance pinned
func planFor(ctx context.Context, tx store.Tx, perf store.Performance) (score.Plan, error) {
	source, err := tx.GetScoreSource(ctx, perf.ScoreHash)
	if err != nil {
		return score.Plan{}, fmt.Errorf("load score %s: %w", perf.ScoreHash, err)
	}
	return score.Compile([]byte(source))
}

// PerformanceByKey finds the performance an idempotency key already started
func (e *Engine) PerformanceByKey(ctx context.Context, key string) (store.Performance, bool, error) {
	var (
		perf    store.Performance
		isFound bool
	)
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		perf, isFound, err = findByKey(ctx, tx, key)
		return err
	})
	return perf, isFound, err
}
