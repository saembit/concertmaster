package analytics

import (
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

func run(section, instrument, exit, class string, ms, cost int64, day int) store.Run {
	r := store.Run{FailureClass: class, Project: "web", ScoreName: "fix"}
	r.At = time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC)
	r.Section, r.Instrument, r.ExitReason, r.DurationMs = section, instrument, exit, ms
	r.PerformanceID, r.PartID = "perf_"+section, "part_"+section+exit
	r.Usage = store.Usage{Model: "m", TokensIn: 10, CostMicros: cost}
	return r
}

func TestBuildGroupsAndFailures(t *testing.T) {
	runs := []store.Run{
		run("code", "claude-code", "ok", "", 1000, 500, 1),
		run("code", "claude-code", "failed", "", 3000, 300, 1),
		run("code", "codex", "failed", "thrash", 2000, 200, 2),
		run("test", "shell", "ok", "", 100, 0, 2),
		run("test", "shell", "cancelled", "", 50, 0, 2),
		run("test", "shell", "timeout", "", 9000, 0, 3),
	}
	perfs := []store.Performance{
		{ID: "perf_code", State: store.PerformanceSucceeded, Output: store.Output{State: store.OutputDone}},
		{ID: "perf_test", State: store.PerformanceSucceeded},
		{State: store.PerformanceFailed},
		{State: store.PerformanceRunning},
	}
	report, err := Build(time.Time{}, BySection, runs, perfs)
	if err != nil {
		t.Fatal(err)
	}
	if report.Totals.Runs != 6 || report.Totals.OK != 2 || report.Totals.Failed != 3 || report.Totals.Usage.CostMicros != 1000 {
		t.Fatalf("totals %+v", report.Totals)
	}
	code := report.Groups[0]
	if code.Key != "code" || code.Runs != 3 || code.DurationP50 != 2*time.Second || code.DurationP95 != 3*time.Second {
		t.Fatalf("code group %+v", code)
	}
	if rate := code.PassRate(); rate < 0.33 || rate > 0.34 {
		t.Fatalf("pass rate %v", rate)
	}
	if len(report.Failures) != 3 || report.Failures[0].Count != 1 {
		t.Fatalf("failures %+v", report.Failures)
	}
	p := report.Performances
	if p.Started != 4 || p.Succeeded != 2 || p.Failed != 1 || p.Active != 1 || p.PullRequests != 1 || p.CostPerSuccessMicros != 500 {
		t.Fatalf("performances %+v", p)
	}
}

func TestDaysSortInOrder(t *testing.T) {
	runs := []store.Run{run("a", "x", "ok", "", 1, 900, 3), run("a", "x", "ok", "", 1, 1, 1)}
	report, err := Build(time.Time{}, ByDay, runs, nil)
	if err != nil || report.Groups[0].Key != "2026-12-01" || report.Groups[1].Key != "2026-12-03" {
		t.Fatalf("groups %+v err %v", report.Groups, err)
	}
	if _, err := Build(time.Time{}, "colour", nil, nil); err == nil {
		t.Fatal("unknown dimension accepted")
	}
	empty, _ := Build(time.Time{}, ByModel, nil, nil)
	if empty.Totals.PassRate() != 0 || empty.Totals.DurationP95 != 0 {
		t.Fatalf("empty %+v", empty.Totals)
	}
}

func TestPassRateIgnoresRunsThatJudgeNothing(t *testing.T) {
	runs := []store.Run{
		run("a", "x", "ok", "", 1, 0, 1), run("a", "x", "failed", "", 1, 0, 1),
		run("a", "x", "interrupted", "", 1, 0, 1), run("a", "x", "rate_limited", "", 1, 0, 1),
	}
	report, err := Build(time.Time{}, BySection, runs, nil)
	if err != nil || report.Totals.PassRate() != 0.5 || report.Totals.Failed != 1 || len(report.Failures) != 1 {
		t.Fatalf("totals %+v failures %+v err %v", report.Totals, report.Failures, err)
	}
}
