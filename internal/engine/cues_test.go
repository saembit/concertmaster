package engine

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const cronScore = `
name: nightly
cues:
  - cron: "0 3 * * *"
    params: {task: sweep}
  - webhook: {}
sections:
  - {name: a, instrument: shell, run: x}
`

func TestRegisterKeepsSecretAndNeedsCues(t *testing.T) {
	h := newHarness(t)
	first, err := h.eng.Register(h.ctx, "default", []byte(cronScore))
	if err != nil || len(first.WebhookSecret) != 64 {
		t.Fatalf("register: %+v %v", first, err)
	}
	again, err := h.eng.Register(h.ctx, "default", []byte(strings.Replace(cronScore, "sweep", "tidy", 1)))
	if err != nil || again.WebhookSecret != first.WebhookSecret || again.ScoreHash == first.ScoreHash {
		t.Fatalf("re-register: %+v %v", again, err)
	}
	if _, err := h.eng.Register(h.ctx, "default", []byte("name: x\nsections:\n  - {name: a, instrument: shell, run: x}\n")); !errors.Is(err, ErrNoCues) {
		t.Fatalf("no cues err %v", err)
	}
	if _, err := h.eng.Register(h.ctx, "../etc", []byte(cronScore)); err == nil {
		t.Fatal("bad project accepted")
	}
	if err := h.eng.Unregister(h.ctx, "default", "nightly"); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.Unregister(h.ctx, "default", "nightly"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second unregister err %v", err)
	}
}

func (h *harness) dueCrons() []CronFire {
	h.t.Helper()
	fires, err := h.eng.DueCrons(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	return fires
}

func TestCronFiresOnceWhenDue(t *testing.T) {
	h := newHarness(t)
	if _, err := h.eng.Register(h.ctx, "default", []byte(cronScore)); err != nil {
		t.Fatal(err)
	}
	// Registered at noon, so 03:00 is fifteen hours away
	if fires := h.dueCrons(); len(fires) != 0 {
		t.Fatalf("fired at registration: %d", len(fires))
	}
	h.clock.Advance(15*time.Hour + time.Minute)
	fires := h.dueCrons()
	if len(fires) != 1 || fires[0].ScheduledAt.Hour() != 3 || fires[0].Cue.Params["task"] != "sweep" {
		t.Fatalf("fires %+v", fires)
	}
	if again := h.dueCrons(); len(again) != 0 {
		t.Fatal("fired twice for one time")
	}
}

func TestCronCatchesUpOnceAndSkipsOverlap(t *testing.T) {
	h := newHarness(t)
	if _, err := h.eng.Register(h.ctx, "default", []byte(cronScore)); err != nil {
		t.Fatal(err)
	}
	// Three days down: one fire, for the newest due time
	h.clock.Advance(72 * time.Hour)
	fires := h.dueCrons()
	if len(fires) != 1 {
		t.Fatalf("catch up fired %d", len(fires))
	}
	_, err := h.eng.Start(h.ctx, StartRequest{ScoreYAML: []byte(fires[0].Registration.Source), CueKind: "cron", CueRef: fires[0].Ref})
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(24 * time.Hour)
	if fires := h.dueCrons(); len(fires) != 0 {
		t.Fatal("fired while the previous run was still going")
	}
}

func TestReRegisterAfterRemoveFiresNoBacklog(t *testing.T) {
	h := newHarness(t)
	if _, err := h.eng.Register(h.ctx, "default", []byte(cronScore)); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.Unregister(h.ctx, "default", "nightly"); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(7 * 24 * time.Hour)
	if _, err := h.eng.Register(h.ctx, "default", []byte(cronScore)); err != nil {
		t.Fatal(err)
	}
	if fires := h.dueCrons(); len(fires) != 0 {
		t.Fatalf("re-register fired a backlog: %d", len(fires))
	}
	// A changed spec counts from the change too
	h.clock.Advance(20 * time.Hour)
	if _, err := h.eng.Register(h.ctx, "default", []byte(strings.Replace(cronScore, "0 3 * * *", "0 4 * * *", 1))); err != nil {
		t.Fatal(err)
	}
	if fires := h.dueCrons(); len(fires) != 0 {
		t.Fatalf("changed spec fired a backlog: %d", len(fires))
	}
}

func TestReleasedCronFiresAgain(t *testing.T) {
	h := newHarness(t)
	if _, err := h.eng.Register(h.ctx, "default", []byte(cronScore)); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(16 * time.Hour)
	fires := h.dueCrons()
	if len(fires) != 1 {
		t.Fatalf("fires %d", len(fires))
	}
	if err := h.eng.ReleaseCron(h.ctx, fires[0]); err != nil {
		t.Fatal(err)
	}
	again := h.dueCrons()
	if len(again) != 1 || !again[0].ScheduledAt.Equal(fires[0].ScheduledAt) {
		t.Fatalf("after release %+v", again)
	}
}
