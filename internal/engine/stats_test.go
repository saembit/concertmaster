package engine

import (
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/analytics"
	"github.com/saembit/concertmaster/internal/store"
)

func TestStatsCountRunsAndClassifyFailures(t *testing.T) {
	h := newHarness(t)
	h.start("name: t\nsections:\n  - {name: test, instrument: shell, run: x, max_attempts: 5, guard: {same_failure: 3}}\n")
	for range 3 {
		part := h.leaseOne("test")
		h.finish(part, Completion{Reason: ExitFailed, OutputTail: "FAIL TestX", Duration: time.Second,
			Usage: store.Usage{TokensIn: 5, CostMicros: 10}})
	}
	h.start("name: ok\nsections:\n  - {name: build, instrument: shell, run: x}\n")
	h.finish(h.leaseOne("build"), Completion{Reason: ExitOK, Duration: 3 * time.Second})

	report, err := h.eng.Stats(h.ctx, h.clock.Now().Add(-time.Hour), analytics.BySection)
	if err != nil {
		t.Fatal(err)
	}
	if report.Totals.Runs != 4 || report.Totals.OK != 1 || report.Totals.Failed != 3 || report.Totals.Usage.CostMicros != 30 {
		t.Fatalf("totals %+v", report.Totals)
	}
	classes := map[string]int{}
	for _, f := range report.Failures {
		classes[f.Class] = f.Count
	}
	// The first two are plain failures, the third tripped the guard
	if classes["failed"] != 2 || classes[ClassThrash] != 1 {
		t.Fatalf("failures %+v", report.Failures)
	}
	if p := report.Performances; p.Started != 2 || p.Succeeded != 1 || p.Failed != 1 {
		t.Fatalf("performances %+v", p)
	}
	if _, err := h.eng.Stats(h.ctx, time.Time{}, "colour"); err == nil {
		t.Fatal("unknown grouping accepted")
	}
}
