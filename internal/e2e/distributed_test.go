package e2e

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/relay"
	"github.com/saembit/concertmaster/internal/server"
)

// withRelay gives the server a git relay in a temp dir, skipping when git is missing
func withRelay(t *testing.T) func(*server.Options) {
	t.Helper()
	r, err := relay.New(t.TempDir(), relay.Options{AllowLocal: true})
	if err != nil {
		t.Skip(err)
	}
	return func(o *server.Options) { o.Relay = r }
}

// upstreamRepo stands in for GitHub: a local repo with one commit on main
func upstreamRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "root"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		if args[0] == "init" {
			if err := os.WriteFile(filepath.Join(dir, "README"), []byte("upstream\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("git", "-C", dir, "add", ".").CombinedOutput(); err != nil {
				t.Fatalf("git add: %v %s", err, out)
			}
		}
	}
	return dir
}

func TestWorkspaceMovesBetweenChairsByLabel(t *testing.T) {
	srv := startServerWith(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second, withRelay(t))
	startChairWith(t, srv.addr, chairSpec{id: "chair_alpha", labels: []string{"alpha"}, isRelay: true})
	startChairWith(t, srv.addr, chairSpec{id: "chair_beta", labels: []string{"beta"}, isRelay: true})
	score := `
name: handoff
workspace: {repo: ` + upstreamRepo(t) + `, ref: main}
sections:
  - {name: write, instrument: shell, chair: {labels: [alpha]}, run: "test ! -e .git && grep -q upstream README && echo written > out.txt"}
  - {name: check, instrument: shell, chair: {labels: [beta]}, needs: [write], run: "grep -q written out.txt && echo checked > check.txt"}
`
	id := perform(t, operator(t, srv.addr), score)
	perf := waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 20*time.Second)
	chairs := map[string]string{}
	for _, p := range perf.Parts {
		chairs[p.Section] = p.ChairId
		if p.Checkpoint == "" {
			t.Errorf("%s left no checkpoint", p.Section)
		}
	}
	if chairs["write"] != "chair_alpha" || chairs["check"] != "chair_beta" {
		t.Fatalf("placement %v", chairs)
	}
	diff := partDiff(t, srv.addr, perf, "check")
	if !strings.Contains(diff, "check.txt") || strings.Contains(diff, "out.txt") {
		t.Fatalf("check diff should hold only its own change:\n%s", diff)
	}
}

func TestMergeConflictFailsWithoutRetry(t *testing.T) {
	srv := startServerWith(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second, withRelay(t))
	startChairWith(t, srv.addr, chairSpec{id: "chair_one", isRelay: true})
	score := `
name: clash
sections:
  - {name: left, instrument: shell, run: "echo left > same.txt"}
  - {name: right, instrument: shell, run: "echo right > same.txt"}
  - {name: join, instrument: shell, needs: [left, right], run: "true", max_attempts: 3}
`
	id := perform(t, operator(t, srv.addr), score)
	perf := waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_FAILED, 20*time.Second)
	for _, p := range perf.Parts {
		if p.Section == "join" && (p.Attempt != 1 || !strings.Contains(p.OutputTail, "same.txt")) {
			t.Fatalf("join attempt %d output %q", p.Attempt, p.OutputTail)
		}
	}
}

// partition fails every call while cut is set, like a chair whose network went away
type partition struct {
	cmv1connect.ChairServiceClient
	cut *atomic.Bool
}

var errCut = connect.NewError(connect.CodeUnavailable, errors.New("network down"))

func (p partition) Lease(ctx context.Context, r *connect.Request[cmv1.LeaseRequest]) (*connect.Response[cmv1.LeaseResponse], error) {
	if p.cut.Load() {
		return nil, errCut
	}
	return p.ChairServiceClient.Lease(ctx, r)
}

func (p partition) Heartbeat(ctx context.Context, r *connect.Request[cmv1.HeartbeatRequest]) (*connect.Response[cmv1.HeartbeatResponse], error) {
	if p.cut.Load() {
		return nil, errCut
	}
	return p.ChairServiceClient.Heartbeat(ctx, r)
}

func (p partition) Complete(ctx context.Context, r *connect.Request[cmv1.CompleteRequest]) (*connect.Response[cmv1.CompleteResponse], error) {
	if p.cut.Load() {
		return nil, errCut
	}
	return p.ChairServiceClient.Complete(ctx, r)
}

func TestCutOffChairLosesPartToAnother(t *testing.T) {
	srv := startServer(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", time.Second)
	cut := &atomic.Bool{}
	startChairWith(t, srv.addr, chairSpec{id: "chair_lost", wrap: func(c cmv1connect.ChairServiceClient) cmv1connect.ChairServiceClient {
		return partition{ChairServiceClient: c, cut: cut}
	}})
	id := perform(t, operator(t, srv.addr), "name: slow\nsections:\n  - {name: work, instrument: shell, run: sleep 2}\n")
	waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_RUNNING, 5*time.Second)

	// The chair drops off the network mid part; its lease runs out and a healthy chair takes over
	cut.Store(true)
	startChair(t, srv.addr, "chair_ok")
	perf := waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 20*time.Second)
	if p := perf.Parts[0]; p.ChairId != "chair_ok" || p.InfraFailures < 1 {
		t.Fatalf("part on %s with %d infra failures", p.ChairId, p.InfraFailures)
	}

	// The lost chair comes back with its stale result, which the lease epoch fences off
	cut.Store(false)
	time.Sleep(3 * time.Second)
	perf = waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, time.Second)
	if p := perf.Parts[0]; p.ChairId != "chair_ok" {
		t.Fatalf("stale chair overwrote the result: %s", p.ChairId)
	}
}

func TestChairsAreListed(t *testing.T) {
	srv := startServer(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second)
	startChairWith(t, srv.addr, chairSpec{id: "chair_gpu", labels: []string{"gpu"}})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := operator(t, srv.addr).Fleet.ListChairs(context.Background(), connect.NewRequest(&cmv1.ListChairsRequest{}))
		if err == nil && len(resp.Msg.Chairs) == 1 && resp.Msg.Chairs[0].Labels[0] == "gpu" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("chair never listed")
}

func partDiff(t *testing.T, addr string, perf *cmv1.Performance, section string) string {
	t.Helper()
	for _, p := range perf.Parts {
		if p.Section != section {
			continue
		}
		resp, err := operator(t, addr).Performances.GetDiff(context.Background(), connect.NewRequest(&cmv1.GetDiffRequest{PartId: p.Id}))
		if err != nil {
			t.Fatalf("diff of %s: %v", section, err)
		}
		return resp.Msg.Diff
	}
	t.Fatalf("no %s part", section)
	return ""
}
