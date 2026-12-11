package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/clock"
	"github.com/saembit/concertmaster/internal/scheduler"
	"github.com/saembit/concertmaster/internal/store"
	"github.com/saembit/concertmaster/internal/store/sqlite"
)

const twoSections = `
name: hello
sections:
  - name: build
    instrument: shell
    run: echo build
  - name: test
    instrument: shell
    run: echo test
    needs: [build]
`

type harness struct {
	t     *testing.T
	ctx   context.Context
	eng   *Engine
	clock *clock.Fake
	offer scheduler.ChairOffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "cm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fake := clock.NewFake(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	eng := New(Options{Store: db, Clock: fake, LeaseTTL: 30 * time.Second})
	offer := scheduler.ChairOffer{ChairID: "chair_a", FreeSlots: 4, Instruments: []string{"shell"}}
	return &harness{t: t, ctx: ctx, eng: eng, clock: fake, offer: offer}
}

func (h *harness) start(yaml string) store.Performance {
	h.t.Helper()
	perf, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(yaml), Actor: "test"})
	if err != nil {
		h.t.Fatalf("start: %v", err)
	}
	return perf
}

// leaseParts leases for the harness chair and drops the rendered prompts
func (h *harness) leaseParts() ([]store.Part, error) {
	leased, err := h.eng.Lease(h.ctx, h.offer)
	parts := make([]store.Part, 0, len(leased))
	for _, l := range leased {
		parts = append(parts, l.Part)
	}
	return parts, err
}

func (h *harness) leaseOne(section string) store.Part {
	h.t.Helper()
	parts, err := h.leaseParts()
	if err != nil {
		h.t.Fatalf("lease: %v", err)
	}
	if len(parts) != 1 || parts[0].Section != section {
		h.t.Fatalf("leased %+v, want one %s part", parts, section)
	}
	return parts[0]
}

func (h *harness) complete(part store.Part, reason ExitReason) {
	h.t.Helper()
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: part.ChairID, PartID: part.ID, LeaseEpoch: part.LeaseEpoch, Reason: reason})
	if err != nil {
		h.t.Fatalf("complete %s: %v", part.Section, err)
	}
}

func (h *harness) state(id string) store.PerformanceState {
	h.t.Helper()
	view, err := h.eng.Get(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return view.Performance.State
}

func TestTwoSectionsSucceed(t *testing.T) {
	h := newHarness(t)
	perf := h.start(twoSections)
	if got := h.state(perf.ID); got != store.PerformancePending {
		t.Fatalf("state = %s, want pending", got)
	}
	build := h.leaseOne("build")
	if got := h.state(perf.ID); got != store.PerformanceRunning {
		t.Fatalf("state = %s, want running", got)
	}
	h.complete(build, ExitOK)
	test := h.leaseOne("test")
	h.complete(test, ExitOK)
	if got := h.state(perf.ID); got != store.PerformanceSucceeded {
		t.Fatalf("state = %s, want succeeded", got)
	}
}

func TestRetryThenFail(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: r\nsections:\n  - {name: build, instrument: shell, run: x, max_attempts: 2}\n")
	first := h.leaseOne("build")
	h.complete(first, ExitFailed)
	second := h.leaseOne("build")
	if second.Attempt != 2 || second.LeaseEpoch != first.LeaseEpoch+1 {
		t.Fatalf("second attempt = %d epoch %d", second.Attempt, second.LeaseEpoch)
	}
	h.complete(second, ExitFailed)
	if got := h.state(perf.ID); got != store.PerformanceFailed {
		t.Fatalf("state = %s, want failed", got)
	}
}

func TestOnFailGotoLoopsThenFails(t *testing.T) {
	h := newHarness(t)
	yaml := twoSections + "    on_fail: { goto: build, max_loops: 1 }\n"
	perf := h.start(yaml)
	h.complete(h.leaseOne("build"), ExitOK)
	h.complete(h.leaseOne("test"), ExitFailed)
	// Loop 1: build runs again, then test runs again
	h.complete(h.leaseOne("build"), ExitOK)
	h.complete(h.leaseOne("test"), ExitFailed)
	if got := h.state(perf.ID); got != store.PerformanceFailed {
		t.Fatalf("state = %s, want failed after loops run out", got)
	}
}

func TestOnFailGotoRecovers(t *testing.T) {
	h := newHarness(t)
	perf := h.start(twoSections + "    on_fail: { goto: build }\n")
	h.complete(h.leaseOne("build"), ExitOK)
	h.complete(h.leaseOne("test"), ExitFailed)
	h.complete(h.leaseOne("build"), ExitOK)
	h.complete(h.leaseOne("test"), ExitOK)
	if got := h.state(perf.ID); got != store.PerformanceSucceeded {
		t.Fatalf("state = %s, want succeeded", got)
	}
}

func TestStaleEpochIsFenced(t *testing.T) {
	h := newHarness(t)
	h.start(twoSections)
	part := h.leaseOne("build")
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: part.ChairID, PartID: part.ID, LeaseEpoch: part.LeaseEpoch + 7, Reason: ExitOK})
	if !errors.Is(err, ErrStaleLease) {
		t.Fatalf("err = %v, want ErrStaleLease", err)
	}
	err = h.eng.CompletePart(h.ctx, Completion{ChairID: "chair_other", PartID: part.ID, LeaseEpoch: part.LeaseEpoch, Reason: ExitOK})
	if !errors.Is(err, ErrStaleLease) {
		t.Fatalf("wrong chair err = %v, want ErrStaleLease", err)
	}
}

func TestReaperRequeuesAndFencesOldHolder(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: r\nsections:\n  - {name: build, instrument: shell, run: x}\n")
	lost := h.leaseOne("build")
	h.clock.Advance(31 * time.Second)
	reaped, err := h.eng.ReapExpired(h.ctx)
	if err != nil || reaped != 1 {
		t.Fatalf("reaped %d, %v", reaped, err)
	}
	// The chair that lost its lease comes back and must be refused
	err = h.eng.CompletePart(h.ctx, Completion{ChairID: lost.ChairID, PartID: lost.ID, LeaseEpoch: lost.LeaseEpoch, Reason: ExitOK})
	if !errors.Is(err, ErrStaleLease) {
		t.Fatalf("err = %v, want ErrStaleLease", err)
	}
	h.complete(h.leaseOne("build"), ExitOK)
	if got := h.state(perf.ID); got != store.PerformanceSucceeded {
		t.Fatalf("state = %s, want succeeded", got)
	}
}

func TestHeartbeatKeepsLeaseAlive(t *testing.T) {
	h := newHarness(t)
	h.start(twoSections)
	part := h.leaseOne("build")
	for range 3 {
		h.clock.Advance(20 * time.Second)
		isCancel, err := h.eng.Heartbeat(h.ctx, part.ChairID, part.ID, part.LeaseEpoch)
		if err != nil || isCancel {
			t.Fatalf("heartbeat cancel=%v err=%v", isCancel, err)
		}
	}
	reaped, err := h.eng.ReapExpired(h.ctx)
	if err != nil || reaped != 0 {
		t.Fatalf("reaped %d, %v; heartbeats should keep the lease", reaped, err)
	}
}

func TestCancelStopsWork(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: c\nsections:\n  - {name: a, instrument: shell, run: x}\n  - {name: b, instrument: shell, run: x}\n")
	h.offer.FreeSlots = 1
	held := h.leaseOne("a")
	if _, err := h.eng.Cancel(h.ctx, perf.ID, "test"); err != nil {
		t.Fatal(err)
	}
	isCancel, err := h.eng.Heartbeat(h.ctx, held.ChairID, held.ID, held.LeaseEpoch)
	if err != nil || !isCancel {
		t.Fatalf("heartbeat cancel=%v err=%v, want cancel", isCancel, err)
	}
	h.complete(held, ExitCancelled)
	view, err := h.eng.Get(h.ctx, perf.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range view.Parts {
		if p.State != store.PartCancelled {
			t.Fatalf("part %s state %s, want cancelled", p.Section, p.State)
		}
	}
	if _, err := h.eng.Cancel(h.ctx, perf.ID, "test"); !errors.Is(err, ErrTerminal) {
		t.Fatalf("second cancel err = %v", err)
	}
}

func TestIdempotencyKey(t *testing.T) {
	h := newHarness(t)
	req := StartRequest{ScoreYAML: []byte(twoSections), IdempotencyKey: "issue-42"}
	a, err := h.eng.Start(h.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.eng.Start(h.ctx, req)
	if err != nil || a.ID != b.ID {
		t.Fatalf("second start = %s, %v; want %s", b.ID, err, a.ID)
	}
}

func TestLabelsGatePlacement(t *testing.T) {
	h := newHarness(t)
	h.start("name: l\nsections:\n  - {name: gpu, instrument: shell, run: x, chair: {labels: [gpu]}}\n")
	parts, err := h.leaseParts()
	if err != nil || len(parts) != 0 {
		t.Fatalf("chair without gpu leased %d parts, %v", len(parts), err)
	}
	h.offer.Labels = []string{"gpu"}
	h.leaseOne("gpu")
}

func TestInvalidScoreRejected(t *testing.T) {
	h := newHarness(t)
	_, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte("name: x\nsections: []\n")})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestInfraFailuresHaveTheirOwnBudget(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: r\nsections:\n  - {name: build, instrument: shell, run: x}\n")
	for i := range MaxInfraFailures {
		part := h.leaseOne("build")
		if part.Attempt != 1 || part.InfraFailures != i {
			t.Fatalf("round %d: attempt %d infra %d", i, part.Attempt, part.InfraFailures)
		}
		h.complete(part, ExitInterrupted)
	}
	h.complete(h.leaseOne("build"), ExitInterrupted)
	if got := h.state(perf.ID); got != store.PerformanceFailed {
		t.Fatalf("state = %s, want failed once the infra budget is spent", got)
	}
}

func TestGotoJoinsTargetAlreadyInFlight(t *testing.T) {
	h := newHarness(t)
	// Two branches need build and both loop back to it on failure
	perf := h.start(`
name: j
sections:
  - {name: build, instrument: shell, run: x}
  - {name: unit, instrument: shell, run: x, needs: [build], on_fail: {goto: build}}
  - {name: lint, instrument: shell, run: x, needs: [build], on_fail: {goto: build}}
`)
	h.complete(h.leaseOne("build"), ExitOK)
	parts, err := h.leaseParts()
	if err != nil || len(parts) != 2 {
		t.Fatalf("leased %d, %v", len(parts), err)
	}
	h.complete(parts[0], ExitFailed)
	h.complete(parts[1], ExitFailed)
	view, err := h.eng.Get(h.ctx, perf.ID)
	if err != nil {
		t.Fatal(err)
	}
	active := 0
	for _, p := range view.Parts {
		if p.Section == "build" && p.State.IsActive() {
			active++
		}
	}
	if active != 1 {
		t.Fatalf("%d active build parts, want exactly 1", active)
	}
	h.complete(h.leaseOne("build"), ExitOK)
	parts, err = h.leaseParts()
	if err != nil || len(parts) != 2 {
		t.Fatalf("after loop leased %d, %v; both branches should run again", len(parts), err)
	}
	h.complete(parts[0], ExitOK)
	h.complete(parts[1], ExitOK)
	if got := h.state(perf.ID); got != store.PerformanceSucceeded {
		t.Fatalf("state = %s", got)
	}
}

func TestReaperSkipsLeaseRenewedAfterScan(t *testing.T) {
	h := newHarness(t)
	h.start("name: r\nsections:\n  - {name: build, instrument: shell, run: x}\n")
	part := h.leaseOne("build")
	h.clock.Advance(31 * time.Second)
	var scanned []store.Part
	err := h.eng.store.WithTx(h.ctx, func(tx store.Tx) error {
		var err error
		scanned, err = tx.ExpiredLeases(h.ctx, h.clock.Now(), 10)
		return err
	})
	if err != nil || len(scanned) != 1 {
		t.Fatalf("scan = %d, %v", len(scanned), err)
	}
	// The heartbeat lands between the reaper's scan and its write
	if _, err := h.eng.Heartbeat(h.ctx, part.ChairID, part.ID, part.LeaseEpoch); err != nil {
		t.Fatal(err)
	}
	err = h.eng.store.WithTx(h.ctx, func(tx store.Tx) error { return h.eng.reapOne(h.ctx, tx, scanned[0]) })
	if !errors.Is(err, errLeaseRenewed) {
		t.Fatalf("reapOne err = %v, want errLeaseRenewed", err)
	}
	if _, err := h.eng.Heartbeat(h.ctx, part.ChairID, part.ID, part.LeaseEpoch); err != nil {
		t.Fatalf("original holder lost the part: %v", err)
	}
}

func TestLeasePagesPastUnrunnableParts(t *testing.T) {
	h := newHarness(t)
	gpuOnly := "name: g\nsections:\n  - {name: gpu, instrument: shell, run: x, chair: {labels: [gpu]}}\n"
	for range candidatePageSize + 5 {
		h.start(gpuOnly)
	}
	h.start("name: plain\nsections:\n  - {name: plain, instrument: shell, run: x}\n")
	h.offer.FreeSlots = 1
	h.leaseOne("plain")
}
