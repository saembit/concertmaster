package server

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/convert"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/relay"
	"github.com/saembit/concertmaster/internal/scheduler"
	"github.com/saembit/concertmaster/internal/store"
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
	relay    *relay.Relay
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
			Prompt: l.Prompt, Model: l.Model, Permissions: p.Permissions, Attempt: convert.Int32(p.Attempt),
			Workspace: h.workspaceFor(l), Sandbox: toSandbox(p.Sandbox),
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

// workspaceFor tells the chair where the part's code lives on the relay, or nil without a relay
func (h *chairHandler) workspaceFor(l engine.Leased) *cmv1.Workspace {
	if h.relay == nil {
		return nil
	}
	perf := l.Performance
	ws := &cmv1.Workspace{RepoPath: relay.RepoPath(perf.Project), PushRef: relay.PartRef(perf.ID, l.Part.ID, l.Part.LeaseEpoch)}
	if perf.BaseSHA != "" {
		ws.BaseRef = relay.BaseRef(perf.ID)
	}
	for _, in := range l.Inputs {
		ws.Inputs = append(ws.Inputs, &cmv1.WorkspaceInput{Section: in.Section, Ref: relay.PartRef(perf.ID, in.PartID, in.LeaseEpoch), Sha: in.SHA})
	}
	return ws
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
	if !isSHA(msg.Checkpoint) || !isSHA(msg.BaseSha) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("checkpoint and base_sha must be hex commit ids"))
	}
	err := h.eng.CompletePart(ctx, engine.Completion{
		ChairID: msg.ChairId, PartID: msg.PartId, LeaseEpoch: msg.LeaseEpoch, Reason: reason,
		ExitCode: int(msg.ExitCode), OutputTail: msg.OutputTail, Duration: time.Duration(max(msg.DurationMs, 0)) * time.Millisecond,
		Usage: fromUsage(msg.Usage), HasDiff: msg.HasDiff, Diff: msg.Diff, IsDiffTruncated: msg.IsDiffTruncated,
		RetryAfter: time.Duration(max(msg.RetryAfterSeconds, 0)) * time.Second,
		Checkpoint: msg.Checkpoint, BaseSHA: msg.BaseSha, FailureClass: msg.FailureClass,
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

// isSHA accepts an empty value or a 40 or 64 character hex commit id
func isSHA(s string) bool {
	if s == "" {
		return true
	}
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func toSandbox(sb *store.Sandbox) *cmv1.Sandbox {
	if sb == nil {
		return nil
	}
	return &cmv1.Sandbox{Image: sb.Image, Network: sb.Network, Memory: sb.Memory, Cpus: sb.CPUs}
}
