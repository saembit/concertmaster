package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/rampdown"
	"github.com/saembit/concertmaster/internal/sector"
	"github.com/saembit/concertmaster/internal/store"
)

const quotaSector = `
name: alpha
owner: choice404
session_cap: 2h
time_quota: {hours: 3, per: day}
`

func (h *harness) applySector(yaml string) store.Sector {
	h.t.Helper()
	s, err := h.eng.ApplySector(h.ctx, []byte(yaml), "test")
	if err != nil {
		h.t.Fatalf("apply sector: %v", err)
	}
	return s
}

func (h *harness) openSession(name string) store.Session {
	h.t.Helper()
	s, err := h.eng.OpenSession(h.ctx, name, "test")
	if err != nil {
		h.t.Fatalf("open session: %v", err)
	}
	return s
}

func (h *harness) sweep() {
	h.t.Helper()
	if _, err := h.eng.SweepRampdown(h.ctx); err != nil {
		h.t.Fatalf("sweep: %v", err)
	}
}

func (h *harness) session(id string) store.Session {
	h.t.Helper()
	s, err := h.eng.GetSession(h.ctx, id)
	if err != nil {
		h.t.Fatalf("get session: %v", err)
	}
	return s
}

func TestApplySectorValidatesAndStores(t *testing.T) {
	h := newHarness(t)
	s := h.applySector(quotaSector)
	if s.Name != "alpha" || s.Owner != "choice404" || s.ConfigHash == "" {
		t.Fatalf("applied %+v", s)
	}
	_, err := h.eng.ApplySector(h.ctx, []byte("name: Bad Name\n"), "test")
	if !sector.IsValidationError(err) {
		t.Fatalf("invalid sector gave %v", err)
	}
	got, err := h.eng.GetSector(h.ctx, "alpha")
	if err != nil || got.ConfigHash != s.ConfigHash {
		t.Fatalf("get %+v %v", got, err)
	}
	if _, err := h.eng.GetSector(h.ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing sector gave %v", err)
	}
}

func TestOpenSessionUsesSessionCap(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	s := h.openSession("alpha")
	if !s.DeadlineAt.Equal(h.clock.Now().Add(2*time.Hour)) || s.DeadlineReason != rampdown.TriggerSessionCap {
		t.Fatalf("deadline %v reason %s", s.DeadlineAt, s.DeadlineReason)
	}
	if s.Stage != "none" || s.State != store.SessionRunning {
		t.Fatalf("session %+v", s)
	}
	// Logging in again returns the same session instead of a second one
	again := h.openSession("alpha")
	if again.ID != s.ID {
		t.Fatalf("second open made %s, want %s", again.ID, s.ID)
	}
}

func TestOpenSessionRespectsQuotaAlreadyUsed(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	first := h.openSession("alpha")
	h.clock.Advance(2*time.Hour + time.Minute)
	h.sweep()
	if got := h.session(first.ID); got.State != store.SessionEnded {
		t.Fatalf("first session should have ended at its cap, got %+v", got)
	}
	// Two of three hours used, so the next session ends at the quota, not the 2h cap
	second := h.openSession("alpha")
	if second.DeadlineReason != rampdown.TriggerQuota {
		t.Fatalf("reason %s", second.DeadlineReason)
	}
	left := second.DeadlineAt.Sub(h.clock.Now())
	if left < 59*time.Minute || left > time.Hour {
		t.Fatalf("left %s, want about an hour", left)
	}
	h.clock.Advance(time.Hour + time.Minute)
	h.sweep()
	if _, err := h.eng.OpenSession(h.ctx, "alpha", "test"); !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("open past quota gave %v", err)
	}
	// A day later the window has rolled past both sessions
	h.clock.Advance(24 * time.Hour)
	h.openSession("alpha")
}

func TestOpenSessionNearDeadlineStartsMidLadder(t *testing.T) {
	h := newHarness(t)
	h.applySector("name: beta\nowner: a\ntime_quota: {hours: 0.1, per: day}\n")
	s := h.openSession("beta")
	if s.Stage != rampdown.StageWindDown.String() {
		t.Fatalf("a 6 minute session should start winding down, got %s", s.Stage)
	}
}

func TestSweepJournalsEachStageOnce(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	s := h.openSession("alpha")
	want := []struct {
		at    time.Duration
		stage rampdown.Stage
	}{
		{time.Hour, rampdown.StageNone},
		{105 * time.Minute, rampdown.StageWarn},
		{110 * time.Minute, rampdown.StageWindDown},
		{118 * time.Minute, rampdown.StageCheckpoint},
		{120 * time.Minute, rampdown.StageTerm},
		{120*time.Minute + 30*time.Second, rampdown.StageKill},
	}
	start := h.clock.Now()
	for _, w := range want {
		h.clock.Advance(start.Add(w.at).Sub(h.clock.Now()))
		h.sweep()
		h.sweep()
		if got := h.session(s.ID); got.Stage != w.stage.String() {
			t.Fatalf("at +%s stage %s, want %s", w.at, got.Stage, w.stage)
		}
	}
	got := h.session(s.ID)
	if got.State != store.SessionEnded || got.EndReason != rampdown.TriggerSessionCap {
		t.Fatalf("killed session %+v", got)
	}
	events := h.journalEvents("session", s.ID)
	wantEvents := []string{"session.opened", "session.warn", "session.wind_down", "session.checkpoint",
		"session.term", "session.kill", "session.ended"}
	if len(events) != len(wantEvents) {
		t.Fatalf("journal %v, want %v", events, wantEvents)
	}
	for i := range wantEvents {
		if events[i] != wantEvents[i] {
			t.Fatalf("journal %v, want %v", events, wantEvents)
		}
	}
}

func TestTightenOnlyMovesDeadlineEarlier(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	s := h.openSession("alpha")
	later := rampdown.Trigger{Kind: rampdown.TriggerBooking, At: s.DeadlineAt.Add(time.Hour)}
	got, err := h.eng.TightenDeadline(h.ctx, "alpha", later, "test")
	if err != nil || !got.DeadlineAt.Equal(s.DeadlineAt) {
		t.Fatalf("later trigger moved deadline: %+v %v", got, err)
	}
	soon := rampdown.Trigger{Kind: rampdown.TriggerAdmin, At: h.clock.Now().Add(5 * time.Minute)}
	got, err = h.eng.TightenDeadline(h.ctx, "alpha", soon, "test")
	if err != nil || !got.DeadlineAt.Equal(soon.At) || got.DeadlineReason != rampdown.TriggerAdmin {
		t.Fatalf("admin ramp down %+v %v", got, err)
	}
	if got.Stage != rampdown.StageWindDown.String() {
		t.Fatalf("5 minutes out should be winding down, got %s", got.Stage)
	}
	// Clearing puts the deadline back to what the cap and quota allow
	cleared, err := h.eng.ClearRampdown(h.ctx, "alpha", "test")
	if err != nil || !cleared.DeadlineAt.Equal(s.DeadlineAt) || cleared.Stage != "none" {
		t.Fatalf("cleared %+v %v", cleared, err)
	}
	if _, err := h.eng.TightenDeadline(h.ctx, "nope", soon, "test"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no open session gave %v", err)
	}
}

func TestHandoffsComeBackNextSession(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	first := h.openSession("alpha")
	if err := h.eng.RecordHandoff(h.ctx, first.ID, "helper", "done: parser. next: tests", "chair"); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.EndSession(h.ctx, first.ID, "logout", "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.RecordHandoff(h.ctx, first.ID, "helper", "late", "chair"); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("handoff after end gave %v", err)
	}
	h.clock.Advance(time.Hour)
	h.openSession("alpha")
	handoffs, err := h.eng.LatestHandoffs(h.ctx, "alpha")
	if err != nil || len(handoffs) != 1 || handoffs[0].Body != "done: parser. next: tests" {
		t.Fatalf("handoffs %+v %v", handoffs, err)
	}
}

func TestEndSessionIsIdempotentlyRefused(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	s := h.openSession("alpha")
	if err := h.eng.EndSession(h.ctx, s.ID, "logout", "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.EndSession(h.ctx, s.ID, "logout", "test"); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("second end gave %v", err)
	}
}

func (h *harness) journalEvents(kind, id string) []string {
	h.t.Helper()
	entries, err := h.eng.Journal(h.ctx, kind, id)
	if err != nil {
		h.t.Fatalf("journal: %v", err)
	}
	events := make([]string, 0, len(entries))
	for _, e := range entries {
		events = append(events, e.Event)
	}
	return events
}

func TestOpenSessionKeepsItsConfig(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	s := h.openSession("alpha")
	// Shrinking the cap mid session only affects the next one, even through a clear
	h.applySector("name: alpha\nowner: choice404\nsession_cap: 30m\n")
	cleared, err := h.eng.ClearRampdown(h.ctx, "alpha", "test")
	if err != nil || !cleared.DeadlineAt.Equal(s.DeadlineAt) {
		t.Fatalf("clear used the new config: %+v %v", cleared, err)
	}
	h.clock.Advance(time.Hour)
	h.sweep()
	if got := h.session(s.ID); got.State != store.SessionRunning || got.Stage != "none" {
		t.Fatalf("sweep used the new config: %+v", got)
	}
}

func TestClearPastKillEndsTheSession(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	s := h.openSession("alpha")
	// The sweeper lags: the cap passed long ago but nothing moved the session yet
	h.clock.Advance(3 * time.Hour)
	cleared, err := h.eng.ClearRampdown(h.ctx, "alpha", "test")
	if err != nil || cleared.State != store.SessionEnded {
		t.Fatalf("clear past kill %+v %v", cleared, err)
	}
	if _, err := h.eng.OpenSession(h.ctx, "alpha", "test"); !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("a new session should be refused on quota, got %v", err)
	}
	if got := h.session(s.ID); got.EndReason != rampdown.TriggerSessionCap {
		t.Fatalf("end reason %s", got.EndReason)
	}
}

func TestSweepEndsSessionStuckAtKill(t *testing.T) {
	h := newHarness(t)
	h.applySector(quotaSector)
	s := h.openSession("alpha")
	h.clock.Advance(3 * time.Hour)
	// Simulate a session left marked kill but still running
	err := h.eng.store.WithTx(h.ctx, func(tx store.Tx) error {
		stuck := s
		stuck.Stage = rampdown.StageKill.String()
		return tx.UpdateSession(h.ctx, stuck, store.SessionGuard{State: s.State, Stage: s.Stage})
	})
	if err != nil {
		t.Fatal(err)
	}
	h.sweep()
	if got := h.session(s.ID); got.State != store.SessionEnded {
		t.Fatalf("stuck session %+v", got)
	}
}
