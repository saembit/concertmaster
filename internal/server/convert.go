package server

import (
	"errors"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/convert"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/sector"
	"github.com/saembit/concertmaster/internal/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var performanceStates = map[store.PerformanceState]cmv1.PerformanceState{
	store.PerformancePending:   cmv1.PerformanceState_PERFORMANCE_STATE_PENDING,
	store.PerformanceRunning:   cmv1.PerformanceState_PERFORMANCE_STATE_RUNNING,
	store.PerformanceHeld:      cmv1.PerformanceState_PERFORMANCE_STATE_HELD,
	store.PerformanceSucceeded: cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED,
	store.PerformanceFailed:    cmv1.PerformanceState_PERFORMANCE_STATE_FAILED,
	store.PerformanceCancelled: cmv1.PerformanceState_PERFORMANCE_STATE_CANCELLED,
}

var partStates = map[store.PartState]cmv1.PartState{
	store.PartQueued:    cmv1.PartState_PART_STATE_QUEUED,
	store.PartLeased:    cmv1.PartState_PART_STATE_LEASED,
	store.PartRunning:   cmv1.PartState_PART_STATE_RUNNING,
	store.PartParked:    cmv1.PartState_PART_STATE_PARKED,
	store.PartSucceeded: cmv1.PartState_PART_STATE_SUCCEEDED,
	store.PartFailed:    cmv1.PartState_PART_STATE_FAILED,
	store.PartCancelled: cmv1.PartState_PART_STATE_CANCELLED,
}

var exitReasons = map[cmv1.ExitReason]engine.ExitReason{
	cmv1.ExitReason_EXIT_REASON_OK:           engine.ExitOK,
	cmv1.ExitReason_EXIT_REASON_FAILED:       engine.ExitFailed,
	cmv1.ExitReason_EXIT_REASON_TIMEOUT:      engine.ExitTimeout,
	cmv1.ExitReason_EXIT_REASON_CANCELLED:    engine.ExitCancelled,
	cmv1.ExitReason_EXIT_REASON_CRASHED:      engine.ExitCrashed,
	cmv1.ExitReason_EXIT_REASON_RATE_LIMITED: engine.ExitRateLimited,
	cmv1.ExitReason_EXIT_REASON_INTERRUPTED:  engine.ExitInterrupted,
}

func timestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func toPerformance(p store.Performance, parts []store.Part) *cmv1.Performance {
	out := &cmv1.Performance{
		Id: p.ID, Project: p.Project, ScoreName: p.ScoreName, ScoreHash: p.ScoreHash,
		State: performanceStates[p.State], Priority: convert.Int32(p.Priority), CueKind: p.CueKind,
		CreatedAt: timestamp(p.CreatedAt), StartedAt: timestamp(p.StartedAt), EndedAt: timestamp(p.EndedAt),
		Params: p.Params, WorkspaceRepo: p.WorkspaceRepo, WorkspaceRef: p.WorkspaceRef, CueRef: p.CueRef,
		OutputState: p.Output.State, OutputUrl: p.Output.URL, OutputError: p.Output.Error,
	}
	var total store.Usage
	for _, part := range parts {
		out.Parts = append(out.Parts, toPart(part))
		total = total.Add(part.Usage)
	}
	if parts != nil {
		out.Usage = toUsage(total)
	}
	return out
}

func toUsage(u store.Usage) *cmv1.Usage {
	return &cmv1.Usage{
		Model: u.Model, TokensIn: u.TokensIn, TokensOut: u.TokensOut, TokensCacheRead: u.TokensCacheRead,
		TokensCacheWrite: u.TokensCacheWrite, CostMicros: u.CostMicros,
	}
}

// fromUsage reads chair reported usage; negative counts are clamped, never trusted
func fromUsage(u *cmv1.Usage) store.Usage {
	if u == nil {
		return store.Usage{}
	}
	return store.Usage{
		Model: truncate(u.Model, maxModelBytes), TokensIn: max(u.TokensIn, 0), TokensOut: max(u.TokensOut, 0),
		TokensCacheRead: max(u.TokensCacheRead, 0), TokensCacheWrite: max(u.TokensCacheWrite, 0),
		CostMicros: max(u.CostMicros, 0),
	}
}

const maxModelBytes = 128

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit]
}

func toPart(p store.Part) *cmv1.Part {
	return &cmv1.Part{
		Id: p.ID, PerformanceId: p.PerformanceID, Section: p.Section, Attempt: convert.Int32(p.Attempt),
		State: partStates[p.State], Instrument: p.Instrument, ChairId: p.ChairID, LeaseEpoch: p.LeaseEpoch,
		ExitCode: convert.Int32(p.ExitCode), FailureClass: p.FailureClass, OutputTail: p.OutputTail,
		CreatedAt: timestamp(p.CreatedAt), StartedAt: timestamp(p.StartedAt), EndedAt: timestamp(p.EndedAt),
		InfraFailures: convert.Int32(p.InfraFailures), MaxAttempts: convert.Int32(p.MaxAttempts),
		Usage: toUsage(p.Usage), HasDiff: p.HasDiff, NotBefore: timestamp(p.NotBefore), Checkpoint: p.Checkpoint,
	}
}

// toConnectError maps engine and score errors to Connect codes; anything unknown is Internal
func toConnectError(err error) error {
	var validation *score.ValidationError
	switch {
	case errors.As(err, &validation), sector.IsValidationError(err):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, engine.ErrQuotaExhausted):
		return connect.NewError(connect.CodeResourceExhausted, err)
	case errors.Is(err, engine.ErrSessionEnded):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, engine.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, errBadProject):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, errWorkspaceFetch), errors.Is(err, engine.ErrNoCues):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, engine.ErrStaleLease), errors.Is(err, engine.ErrTerminal), errors.Is(err, engine.ErrNoWorkspace):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrConflict):
		return connect.NewError(connect.CodeAborted, err)
	default:
		return connect.NewError(connect.CodeInternal, errors.New("internal error"))
	}
}
