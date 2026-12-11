package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

const agentScore = `
name: fix
sections:
  - name: code
    instrument: claude-code
    prompt: "Fix issue {{ .Params.issue }} in {{ .Section }}"
    model: sonnet
    max_attempts: 2
  - name: test
    instrument: shell
    run: go test ./...
    needs: [code]
    on_fail: {goto: code}
`

func (h *harness) startWith(yaml string, params map[string]string) store.Performance {
	h.t.Helper()
	perf, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(yaml), Params: params, Actor: "test"})
	if err != nil {
		h.t.Fatalf("start: %v", err)
	}
	return perf
}

func (h *harness) leaseRendered(section string) Leased {
	h.t.Helper()
	leased, err := h.eng.Lease(h.ctx, h.offer)
	if err != nil || len(leased) != 1 || leased[0].Part.Section != section {
		h.t.Fatalf("leased %+v, %v; want one %s part", leased, err, section)
	}
	return leased[0]
}

func TestPromptRenderedWithParams(t *testing.T) {
	h := newHarness(t)
	h.offer.Instruments = []string{"shell", "claude-code"}
	h.startWith(agentScore, map[string]string{"issue": "#42"})
	got := h.leaseRendered("code")
	if got.Prompt != "Fix issue #42 in code" {
		t.Fatalf("prompt = %q", got.Prompt)
	}
	if got.Part.Model != "sonnet" || got.Part.Permissions != score.PermissionsEdit {
		t.Fatalf("model %q permissions %q", got.Part.Model, got.Part.Permissions)
	}
}

func TestRetryFeedsFailureBackIntoPrompt(t *testing.T) {
	h := newHarness(t)
	h.offer.Instruments = []string{"shell", "claude-code"}
	h.startWith(agentScore, map[string]string{"issue": "#1"})
	first := h.leaseRendered("code").Part
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: first.ChairID, PartID: first.ID, LeaseEpoch: first.LeaseEpoch,
		Reason: ExitFailed, OutputTail: "compile error: x undefined"})
	if err != nil {
		t.Fatal(err)
	}
	retry := h.leaseRendered("code")
	if retry.Part.Attempt != 2 || !strings.Contains(retry.Prompt, "compile error: x undefined") {
		t.Fatalf("attempt %d prompt %q", retry.Part.Attempt, retry.Prompt)
	}
}

func TestGotoCarriesFailingSectionOutput(t *testing.T) {
	h := newHarness(t)
	h.offer.Instruments = []string{"shell", "claude-code"}
	h.startWith(agentScore, map[string]string{"issue": "#1"})
	h.complete(h.leaseRendered("code").Part, ExitOK)
	test := h.leaseRendered("test").Part
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: test.ChairID, PartID: test.ID, LeaseEpoch: test.LeaseEpoch,
		Reason: ExitFailed, ExitCode: 1, OutputTail: "--- FAIL: TestAdd"})
	if err != nil {
		t.Fatal(err)
	}
	loop := h.leaseRendered("code")
	if !strings.Contains(loop.Prompt, "section test failed") || !strings.Contains(loop.Prompt, "--- FAIL: TestAdd") {
		t.Fatalf("loop prompt missing test output: %q", loop.Prompt)
	}
}

func TestUsageAndDiffRecorded(t *testing.T) {
	h := newHarness(t)
	h.offer.Instruments = []string{"shell", "claude-code"}
	perf := h.startWith(agentScore, nil)
	part := h.leaseRendered("code").Part
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: part.ChairID, PartID: part.ID, LeaseEpoch: part.LeaseEpoch,
		Reason: ExitOK, Duration: 3 * time.Second, HasDiff: true, Diff: "diff --git a/x b/x\n",
		Usage: store.Usage{Model: "sonnet", TokensIn: 100, TokensOut: 20, CostMicros: 1500}})
	if err != nil {
		t.Fatal(err)
	}
	view, err := h.eng.Get(h.ctx, perf.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := view.Parts[0]
	if !got.HasDiff || got.Usage.TokensIn != 100 || got.Usage.CostMicros != 1500 || got.Usage.Model != "sonnet" {
		t.Fatalf("part = %+v", got)
	}
	diff, err := h.eng.GetDiff(h.ctx, part.ID, 0)
	if err != nil || diff.Content != "diff --git a/x b/x\n" || diff.Attempt != 1 {
		t.Fatalf("diff = %+v, %v", diff, err)
	}
	if _, err := h.eng.GetDiff(h.ctx, "part_missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing diff err = %v", err)
	}
}

func TestRateLimitHoldsPartBackWithoutSpendingAttempts(t *testing.T) {
	h := newHarness(t)
	h.start("name: r\nsections:\n  - {name: build, instrument: shell, run: x}\n")
	part := h.leaseOne("build")
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: part.ChairID, PartID: part.ID, LeaseEpoch: part.LeaseEpoch,
		Reason: ExitRateLimited, RetryAfter: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if parts, _ := h.leaseParts(); len(parts) != 0 {
		t.Fatalf("leased %d parts before the rate limit cleared", len(parts))
	}
	h.clock.Advance(10*time.Minute + time.Second)
	again := h.leaseOne("build")
	if again.Attempt != 1 || again.RateLimits != 1 || again.InfraFailures != 0 {
		t.Fatalf("attempt %d rate limits %d infra %d", again.Attempt, again.RateLimits, again.InfraFailures)
	}
}

func TestRateLimitWaitBacksOffWithoutHint(t *testing.T) {
	cases := []struct {
		infra int
		hint  time.Duration
		want  time.Duration
	}{
		{0, 0, 5 * time.Minute},
		{1, 0, 15 * time.Minute},
		{2, 0, time.Hour},
		{9, 0, time.Hour},
		{0, 2 * time.Minute, 2 * time.Minute},
		{0, 48 * time.Hour, MaxRetryAfter},
	}
	for _, c := range cases {
		if got := rateLimitWait(store.Part{RateLimits: c.infra}, c.hint); got != c.want {
			t.Errorf("infra %d hint %s: got %s want %s", c.infra, c.hint, got, c.want)
		}
	}
}

func TestBadParamsRejected(t *testing.T) {
	h := newHarness(t)
	_, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(agentScore), Params: map[string]string{"bad-name": "x"}})
	if !score.IsValidationError(err) {
		t.Fatalf("err = %v, want validation error", err)
	}
}

func TestQueueChangedWakesOnStart(t *testing.T) {
	h := newHarness(t)
	woke := h.eng.QueueChanged()
	h.start("name: w\nsections:\n  - {name: a, instrument: shell, run: x}\n")
	select {
	case <-woke:
	case <-time.After(time.Second):
		t.Fatal("start did not wake lease waiters")
	}
}
