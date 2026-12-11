package engine

import (
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

func (h *harness) finish(part store.Part, c Completion) {
	h.t.Helper()
	c.ChairID, c.PartID, c.LeaseEpoch = part.ChairID, part.ID, part.LeaseEpoch
	if err := h.eng.CompletePart(h.ctx, c); err != nil {
		h.t.Fatal(err)
	}
}

const failoverScore = `
name: f
sections:
  - {name: code, instrument: codex, model: gpt-5, prompt: fix it, fallback: [claude-code]}
`

func TestRateLimitFailsOverToNextInstrument(t *testing.T) {
	h := newHarness(t)
	h.offer.Instruments = []string{"codex", "claude-code"}
	h.startWith(failoverScore, nil)
	first := h.leaseRendered("code")
	if first.Part.Instrument != "codex" || first.Model != "gpt-5" {
		t.Fatalf("first lease %s model %q", first.Part.Instrument, first.Model)
	}
	h.finish(first.Part, Completion{Reason: ExitRateLimited, RetryAfter: time.Hour})
	second := h.leaseRendered("code")
	if second.Part.Instrument != "claude-code" || second.Model != "" {
		t.Fatalf("fallback lease %s model %q", second.Part.Instrument, second.Model)
	}
	// With both out of quota the part waits, on every chair, until the first one resets
	h.finish(second.Part, Completion{Reason: ExitRateLimited, RetryAfter: 30 * time.Minute})
	h.offer.ChairID = "chair_b"
	if parts, _ := h.leaseParts(); len(parts) != 0 {
		t.Fatal("leased with every instrument out of quota")
	}
	h.clock.Advance(31 * time.Minute)
	if third := h.leaseRendered("code"); third.Part.Instrument != "claude-code" {
		t.Fatalf("after the reset leased %s", third.Part.Instrument)
	}
}

func TestQuotaResetsAfterWait(t *testing.T) {
	h := newHarness(t)
	h.offer.Instruments = []string{"codex"}
	h.startWith(failoverScore, nil)
	part := h.leaseRendered("code").Part
	h.finish(part, Completion{Reason: ExitRateLimited, RetryAfter: 10 * time.Minute})
	if parts, _ := h.leaseParts(); len(parts) != 0 {
		t.Fatal("leased while out of quota")
	}
	h.clock.Advance(11 * time.Minute)
	h.leaseRendered("code")
}

func TestSameFailureStopsRetries(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: t\nsections:\n  - {name: test, instrument: shell, run: x, max_attempts: 5, guard: {same_failure: 3}}\n")
	for i := range 3 {
		part := h.leaseOne("test")
		h.finish(part, Completion{Reason: ExitFailed, OutputTail: "FAIL TestX (0." + string(rune('1'+i)) + "s) at 0xdeadbeef1"})
	}
	if got := h.state(perf.ID); got != store.PerformanceFailed {
		t.Fatalf("state %s after 3 identical failures", got)
	}
	view, _ := h.eng.Get(h.ctx, perf.ID)
	if p := view.Parts[0]; p.FailureClass != ClassThrash || p.Attempt != 3 {
		t.Fatalf("class %s attempt %d", p.FailureClass, p.Attempt)
	}
}

func TestSameFailureAcrossLoopsStopsLooping(t *testing.T) {
	h := newHarness(t)
	perf := h.start(`
name: l
sections:
  - {name: code, instrument: shell, run: x}
  - {name: test, instrument: shell, run: y, needs: [code], on_fail: {goto: code, max_loops: 10}}
`)
	loops := 0
	for !h.state(perf.ID).IsTerminal() {
		h.complete(h.leaseOne("code"), ExitOK)
		h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: "expected 2 got 3"})
		loops++
		if loops > 5 {
			t.Fatal("guard never tripped")
		}
	}
	if loops != 3 || h.state(perf.ID) != store.PerformanceFailed {
		t.Fatalf("loops %d state %s", loops, h.state(perf.ID))
	}
}

func TestDifferentFailuresKeepGoing(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: t\nsections:\n  - {name: test, instrument: shell, run: x, max_attempts: 4}\n")
	for _, out := range []string{"error a", "error a", "error b"} {
		h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: out})
	}
	if got := h.state(perf.ID); got.IsTerminal() {
		t.Fatalf("state %s, want still going", got)
	}
}

func TestBudgetFailsPerformance(t *testing.T) {
	h := newHarness(t)
	perf := h.start(`
name: b
budget: {usd: 1.00}
sections:
  - {name: a, instrument: shell, run: x}
  - {name: b, instrument: shell, run: x, needs: [a]}
`)
	h.finish(h.leaseOne("a"), Completion{Reason: ExitOK, Usage: store.Usage{CostMicros: 1_200_000}})
	if got := h.state(perf.ID); got != store.PerformanceFailed {
		t.Fatalf("state %s after overspending", got)
	}
	if parts, _ := h.leaseParts(); len(parts) != 0 {
		t.Fatal("work leased after the budget ran out")
	}
}

func TestDailyCapStopsLeasing(t *testing.T) {
	h := newHarness(t)
	h.eng.dailyCostMicros = 1_000_000
	h.start("name: d\nsections:\n  - {name: a, instrument: shell, run: x}\n  - {name: b, instrument: shell, run: x}\n")
	h.offer.FreeSlots = 1
	parts, _ := h.leaseParts()
	h.finish(parts[0], Completion{Reason: ExitOK, Usage: store.Usage{CostMicros: 1_000_000}})
	if parts, _ := h.leaseParts(); len(parts) != 0 {
		t.Fatal("leased past the daily cap")
	}
	h.clock.Advance(13 * time.Hour)
	if parts, _ := h.leaseParts(); len(parts) != 1 {
		t.Fatal("cap did not reset the next day")
	}
}

func TestFailureSignatureIgnoresNoise(t *testing.T) {
	a := failureSignature("failed", "FAIL TestX (0.12s) port 41234 sha 3f2a9c1d")
	b := failureSignature("failed", "fail TestX (3.40s) port 50011 sha 9b8e7d6c")
	c := failureSignature("failed", "FAIL TestY (0.12s)")
	if a != b || a == c {
		t.Fatalf("a %s b %s c %s", a, b, c)
	}
}

func TestDefaultGuardLetsRetriesRideOutFlakes(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: t\nsections:\n  - {name: test, instrument: shell, run: x, max_attempts: 5}\n")
	for range 4 {
		h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: "connection refused"})
	}
	h.complete(h.leaseOne("test"), ExitOK)
	if got := h.state(perf.ID); got != store.PerformanceSucceeded {
		t.Fatalf("state %s", got)
	}
}

func TestSuccessBreaksTheStreak(t *testing.T) {
	h := newHarness(t)
	perf := h.start(`
name: s
sections:
  - {name: code, instrument: shell, run: x}
  - {name: test, instrument: shell, run: y, needs: [code], max_attempts: 3}
  - {name: lint, instrument: shell, run: z, needs: [test], on_fail: {goto: code, max_loops: 3}}
`)
	h.complete(h.leaseOne("code"), ExitOK)
	h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: "X"})
	h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: "X"})
	h.complete(h.leaseOne("test"), ExitOK)
	h.finish(h.leaseOne("lint"), Completion{Reason: ExitFailed, OutputTail: "style"})
	h.complete(h.leaseOne("code"), ExitOK)
	h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: "X"})
	if got := h.state(perf.ID); got.IsTerminal() {
		t.Fatalf("state %s: a pass in between should have reset the streak", got)
	}
}

func TestEmptyOutputNeverTrips(t *testing.T) {
	if failureSignature("failed", "  \n") != "" {
		t.Fatal("empty output got a signature")
	}
	if failureSignature("failed", "12 of 40 failed") == failureSignature("failed", "3 of 40 failed") {
		t.Fatal("progress read as the same failure")
	}
}

func TestRateLimitHoldsEveryChair(t *testing.T) {
	h := newHarness(t)
	h.offer.Instruments = []string{"codex"}
	h.startWith(failoverScore, nil)
	part := h.leaseRendered("code").Part
	h.finish(part, Completion{Reason: ExitRateLimited, RetryAfter: time.Hour})
	// Every other codex chair is held back too, instead of burning the wait budget in seconds
	for _, id := range []string{"chair_b", "chair_c"} {
		h.offer.ChairID = id
		if parts, _ := h.leaseParts(); len(parts) != 0 {
			t.Fatalf("%s leased a part waiting on quota", id)
		}
	}
}

func TestBudgetFailureDoesNotLoop(t *testing.T) {
	h := newHarness(t)
	perf := h.start(`
name: b
budget: {usd: 1}
sections:
  - {name: code, instrument: shell, run: x}
  - {name: test, instrument: shell, run: y, needs: [code], on_fail: {goto: code}}
`)
	h.complete(h.leaseOne("code"), ExitOK)
	h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: "boom", Usage: store.Usage{CostMicros: 2_000_000}})
	view, _ := h.eng.Get(h.ctx, perf.ID)
	if view.Performance.State != store.PerformanceFailed || len(view.Parts) != 2 || view.Parts[1].FailureClass != ClassBudget {
		t.Fatalf("state %s parts %d", view.Performance.State, len(view.Parts))
	}
}
