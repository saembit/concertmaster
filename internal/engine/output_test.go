package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

const prScore = `
name: pr
workspace: {repo: https://github.com/saembit/demo.git, ref: main}
output: {github_pr: {repo: saembit/demo}}
sections:
  - {name: code, instrument: shell, run: ls}
`

func TestSuccessQueuesOutputWithBackoff(t *testing.T) {
	h := newHarness(t)
	perf, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(prScore), Actor: "test", BaseSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	if err != nil {
		t.Fatal(err)
	}
	part := h.leaseOne("code")
	h.finish(part, Completion{Reason: ExitOK, Checkpoint: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
	jobs, err := h.eng.PendingOutputs(h.ctx, 10)
	if err != nil || len(jobs) != 1 || jobs[0].Checkpoint != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || jobs[0].PR.From != "code" {
		t.Fatalf("jobs %+v err %v", jobs, err)
	}
	if err := h.eng.RecordOutput(h.ctx, perf.ID, "", errors.New("github down"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := h.eng.PendingOutputs(h.ctx, 10); len(jobs) != 0 {
		t.Fatal("retried before the backoff")
	}
	h.clock.Advance(61 * time.Second)
	if jobs, _ := h.eng.PendingOutputs(h.ctx, 10); len(jobs) != 1 {
		t.Fatal("not retried after the backoff")
	}
	if err := h.eng.RecordOutput(h.ctx, perf.ID, "https://gh/pr/1", nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := h.eng.PendingOutputs(h.ctx, 10); len(jobs) != 0 {
		t.Fatal("still pending once done")
	}
}

func TestOutputFailsAfterMaxAttempts(t *testing.T) {
	h := newHarness(t)
	perf, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(prScore), Actor: "test", BaseSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	if err != nil {
		t.Fatal(err)
	}
	h.finish(h.leaseOne("code"), Completion{Reason: ExitOK, Checkpoint: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
	for range MaxOutputAttempts {
		if err := h.eng.RecordOutput(h.ctx, perf.ID, "", errors.New("nope"), time.Second); err != nil {
			t.Fatal(err)
		}
	}
	var got store.Performance
	err = h.eng.store.WithTx(h.ctx, func(tx store.Tx) error {
		got, err = tx.GetPerformance(h.ctx, perf.ID)
		return err
	})
	if err != nil || got.Output.State != store.OutputFailed || got.Output.Error != "nope" {
		t.Fatalf("output %+v err %v", got.Output, err)
	}
}

func TestOutputBackoffDoublesToCap(t *testing.T) {
	if outputBackoff(time.Minute, 1) != time.Minute || outputBackoff(time.Minute, 3) != 4*time.Minute || outputBackoff(time.Minute, 30) != OutputRetryCap {
		t.Fatal("backoff schedule")
	}
}
