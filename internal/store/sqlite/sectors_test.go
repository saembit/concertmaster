package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

var t0 = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func inTx(t *testing.T, db *DB, fn func(ctx context.Context, tx store.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithTx(ctx, func(tx store.Tx) error { return fn(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
}

func putSector(t *testing.T, db *DB, name, owner string, members ...store.SectorMember) {
	t.Helper()
	inTx(t, db, func(ctx context.Context, tx store.Tx) error {
		return tx.PutSector(ctx, store.Sector{Name: name, Owner: owner, ConfigYAML: "name: " + name,
			ConfigHash: "h-" + name, CreatedAt: t0, UpdatedAt: t0}, members)
	})
}

func TestSectorsAndMembership(t *testing.T) {
	db := openTest(t)
	putSector(t, db, "alpha", "Choice404", store.SectorMember{Login: "Friend", Role: "viewer"})
	putSector(t, db, "beta", "someone")
	// Reapplying rewrites members, so a removed member loses access
	putSector(t, db, "beta", "someone", store.SectorMember{Login: "friend", Role: "operator"})
	putSector(t, db, "beta", "someone")

	inTx(t, db, func(ctx context.Context, tx store.Tx) error {
		all, err := tx.ListSectors(ctx, "")
		if err != nil || len(all) != 2 || all[0].Name != "alpha" {
			t.Fatalf("all sectors %+v %v", all, err)
		}
		mine, err := tx.ListSectors(ctx, "choice404")
		if err != nil || len(mine) != 1 || mine[0].Name != "alpha" {
			t.Fatalf("owner sectors %+v %v", mine, err)
		}
		theirs, err := tx.ListSectors(ctx, "FRIEND")
		if err != nil || len(theirs) != 1 || theirs[0].Name != "alpha" {
			t.Fatalf("member sectors %+v %v", theirs, err)
		}
		got, err := tx.GetSector(ctx, "alpha")
		if err != nil || got.Owner != "Choice404" || !got.UpdatedAt.Equal(t0) {
			t.Fatalf("get %+v %v", got, err)
		}
		if _, err := tx.GetSector(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("missing sector gave %v", err)
		}
		return nil
	})
}

func session(id string, started time.Time, deadline time.Duration) store.Session {
	return store.Session{ID: id, Sector: "alpha", State: store.SessionRunning, Stage: "none", AgentState: "unknown",
		StartedAt: started, DeadlineAt: started.Add(deadline), DeadlineReason: "session_cap", ConfigYAML: "name: alpha"}
}

func TestOneOpenSessionPerSector(t *testing.T) {
	db := openTest(t)
	putSector(t, db, "alpha", "a")
	inTx(t, db, func(ctx context.Context, tx store.Tx) error {
		if err := tx.InsertSession(ctx, session("sess_1", t0, time.Hour)); err != nil {
			return err
		}
		if err := tx.InsertSession(ctx, session("sess_2", t0, time.Hour)); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("second open session gave %v", err)
		}
		open, err := tx.OpenSession(ctx, "alpha")
		if err != nil || open.ID != "sess_1" {
			t.Fatalf("open %+v %v", open, err)
		}
		return nil
	})
}

func TestSessionGuardsAndLists(t *testing.T) {
	db := openTest(t)
	putSector(t, db, "alpha", "a")
	s := session("sess_1", t0, time.Hour)
	inTx(t, db, func(ctx context.Context, tx store.Tx) error {
		if err := tx.InsertSession(ctx, s); err != nil {
			return err
		}
		next := s
		next.Stage, next.AgentState, next.ChairID = "warn", "busy", "chair_a"
		if err := tx.UpdateSession(ctx, next, store.SessionGuard{State: s.State, Stage: "none"}); err != nil {
			return err
		}
		// A second writer still expecting stage none loses
		if err := tx.UpdateSession(ctx, next, store.SessionGuard{State: s.State, Stage: "none"}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale guard gave %v", err)
		}
		active, err := tx.ActiveSessions(ctx)
		if err != nil || len(active) != 1 || active[0].Stage != "warn" || active[0].ChairID != "chair_a" {
			t.Fatalf("active %+v %v", active, err)
		}
		ended := active[0]
		ended.State, ended.EndedAt, ended.EndReason = store.SessionEnded, t0.Add(30*time.Minute), "logout"
		if err := tx.UpdateSession(ctx, ended, store.SessionGuard{State: store.SessionRunning, Stage: "warn"}); err != nil {
			return err
		}
		if _, err := tx.OpenSession(ctx, "alpha"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("ended session still open: %v", err)
		}
		got, err := tx.GetSession(ctx, "sess_1")
		if err != nil || got.EndReason != "logout" || got.ConfigYAML != "name: alpha" || !got.EndedAt.Equal(t0.Add(30*time.Minute)) {
			t.Fatalf("get %+v %v", got, err)
		}
		return nil
	})
}

func TestSessionTimeSince(t *testing.T) {
	db := openTest(t)
	putSector(t, db, "alpha", "a")
	now := t0.Add(10 * time.Hour)
	inTx(t, db, func(ctx context.Context, tx store.Tx) error {
		// Ran 1h, all before the window
		old := session("sess_old", t0, time.Hour)
		old.State, old.EndedAt = store.SessionEnded, t0.Add(time.Hour)
		// Ran 2h, straddling the window start by 1h
		straddle := session("sess_mid", t0.Add(4*time.Hour), time.Hour)
		straddle.State, straddle.EndedAt = store.SessionEnded, t0.Add(6*time.Hour)
		// Still running, 30m so far
		running := session("sess_now", now.Add(-30*time.Minute), time.Hour)
		for _, s := range []store.Session{old, straddle, running} {
			if err := tx.InsertSession(ctx, s); err != nil {
				return err
			}
		}
		used, err := tx.SessionTimeSince(ctx, "alpha", t0.Add(5*time.Hour), now)
		if err != nil || used != 90*time.Minute {
			t.Fatalf("used %s %v", used, err)
		}
		sessions, err := tx.ListSessions(ctx, "alpha", 2)
		if err != nil || len(sessions) != 2 || sessions[0].ID != "sess_now" {
			t.Fatalf("list %+v %v", sessions, err)
		}
		return nil
	})
}

func TestLatestHandoffs(t *testing.T) {
	db := openTest(t)
	putSector(t, db, "alpha", "a")
	inTx(t, db, func(ctx context.Context, tx store.Tx) error {
		first := session("sess_1", t0, time.Hour)
		first.State, first.EndedAt = store.SessionEnded, t0.Add(time.Hour)
		second := session("sess_2", t0.Add(2*time.Hour), time.Hour)
		second.State, second.EndedAt = store.SessionEnded, t0.Add(3*time.Hour)
		third := session("sess_3", t0.Add(4*time.Hour), time.Hour)
		for _, s := range []store.Session{first, second, third} {
			if err := tx.InsertSession(ctx, s); err != nil {
				return err
			}
		}
		handoffs := []store.Handoff{
			{Sector: "alpha", SessionID: "sess_1", Agent: "helper", Body: "old", CreatedAt: t0},
			{Sector: "alpha", SessionID: "sess_2", Agent: "helper", Body: "done a, next b", CreatedAt: t0.Add(3 * time.Hour)},
			{Sector: "alpha", SessionID: "sess_2", Agent: "reviewer", Body: "nothing", CreatedAt: t0.Add(3 * time.Hour)},
		}
		for _, h := range handoffs {
			if err := tx.PutHandoff(ctx, h); err != nil {
				return err
			}
		}
		// The running third session left none, so the second's come back
		got, err := tx.LatestHandoffs(ctx, "alpha")
		if err != nil || len(got) != 2 || got[0].Body != "done a, next b" || got[1].Agent != "reviewer" {
			t.Fatalf("latest %+v %v", got, err)
		}
		return nil
	})
}
