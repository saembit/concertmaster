package engine

import (
	"errors"
	"testing"

	"github.com/saembit/concertmaster/internal/store"
)

const diamond = `
name: d
sections:
  - {name: plan, instrument: shell, run: x}
  - {name: api, instrument: shell, run: x, needs: [plan]}
  - {name: ui, instrument: shell, run: x, needs: [plan]}
  - {name: test, instrument: shell, run: x, needs: [api, ui], on_fail: {goto: api}}
`

func (h *harness) leaseLeased(section string) Leased {
	h.t.Helper()
	leased, err := h.eng.Lease(h.ctx, h.offer)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, l := range leased {
		if l.Part.Section == section {
			return l
		}
	}
	h.t.Fatalf("no %s part in %d leased", section, len(leased))
	return Leased{}
}

func (h *harness) completeAt(p store.Part, reason ExitReason, checkpoint string) {
	h.t.Helper()
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: p.ChairID, PartID: p.ID, LeaseEpoch: p.LeaseEpoch,
		Reason: reason, Checkpoint: checkpoint, BaseSHA: "base"})
	if err != nil {
		h.t.Fatal(err)
	}
}

func sections(in []Input) []string {
	out := make([]string, 0, len(in))
	for _, i := range in {
		out = append(out, i.Section+"@"+i.SHA)
	}
	return out
}

func TestInputsFollowNeedsAndLoopsContinueOwnWork(t *testing.T) {
	h := newHarness(t)
	h.offer.FreeSlots = 1
	h.start(diamond)
	planPart := h.leaseLeased("plan")
	if len(planPart.Inputs) != 0 {
		t.Fatalf("root inputs %v", sections(planPart.Inputs))
	}
	h.completeAt(planPart.Part, ExitOK, "p1")
	api := h.leaseLeased("api")
	h.completeAt(api.Part, ExitOK, "a1")
	ui := h.leaseLeased("ui")
	h.completeAt(ui.Part, ExitOK, "u1")
	test := h.leaseLeased("test")
	if got := sections(test.Inputs); len(got) != 2 || got[0] != "api@a1" || got[1] != "ui@u1" {
		t.Fatalf("test inputs %v", got)
	}
	h.completeAt(test.Part, ExitFailed, "t1")
	// The loop back to api starts from api's own last result, then plan
	again := h.leaseLeased("api")
	if got := sections(again.Inputs); len(got) != 2 || got[0] != "api@a1" || got[1] != "plan@p1" {
		t.Fatalf("looped api inputs %v", got)
	}
}

func TestMergeConflictIsNotRetried(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: m\nsections:\n  - {name: a, instrument: shell, run: x, max_attempts: 3}\n")
	part := h.leaseOne("a")
	err := h.eng.CompletePart(h.ctx, Completion{ChairID: part.ChairID, PartID: part.ID, LeaseEpoch: part.LeaseEpoch,
		Reason: ExitFailed, FailureClass: "merge_conflict"})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.state(perf.ID); got != store.PerformanceFailed {
		t.Fatalf("state %s, want failed without retries", got)
	}
}

func TestWorkspaceScoreNeedsBase(t *testing.T) {
	h := newHarness(t)
	yaml := "name: w\nworkspace: {repo: https://example.com/x.git}\nsections:\n  - {name: a, instrument: shell, run: x}\n"
	if _, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(yaml)}); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("err %v", err)
	}
	id := NewPerformanceID()
	perf, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(yaml), ID: id, BaseSHA: "abc"})
	if err != nil || perf.ID != id || perf.BaseSHA != "abc" || perf.WorkspaceRef != "HEAD" {
		t.Fatalf("perf %+v err %v", perf, err)
	}
}

func TestWorkspaceFailureUsesInfraBudget(t *testing.T) {
	h := newHarness(t)
	perf := h.start("name: w\nsections:\n  - {name: a, instrument: shell, run: x}\n")
	for range MaxInfraFailures - 1 {
		part := h.leaseOne("a")
		err := h.eng.CompletePart(h.ctx, Completion{ChairID: part.ChairID, PartID: part.ID, LeaseEpoch: part.LeaseEpoch,
			Reason: ExitFailed, FailureClass: "workspace"})
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := h.state(perf.ID); got != store.PerformanceRunning {
		t.Fatalf("state %s, want still running on a single attempt section", got)
	}
}
