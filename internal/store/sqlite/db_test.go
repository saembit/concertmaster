package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

func openTest(t *testing.T) *DB {
	t.Helper()
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "cm.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seed(t *testing.T, db *DB, now time.Time) (store.Performance, store.Part) {
	t.Helper()
	perf := store.Performance{ID: "perf_1", Project: "p", ScoreName: "s", ScoreHash: "h",
		State: store.PerformanceRunning, CueKind: "cli", IdempotencyKey: "k1", CreatedAt: now}
	part := store.Part{ID: "part_1", PerformanceID: perf.ID, Section: "build", Attempt: 1, MaxAttempts: 2,
		State: store.PartQueued, Instrument: "shell", Run: "true", Env: map[string]string{"A": "1"},
		Labels: []string{"docker"}, TimeoutSeconds: 60, CreatedAt: now}
	err := db.WithTx(context.Background(), func(tx store.Tx) error {
		if err := tx.PutScore(context.Background(), "h", "s", "name: s", now); err != nil {
			return err
		}
		if err := tx.InsertPerformance(context.Background(), perf); err != nil {
			return err
		}
		return tx.InsertPart(context.Background(), part)
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return perf, part
}

func TestRoundTripAndGuards(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	now := time.UnixMilli(1_700_000_000_000).UTC()
	perf, part := seed(t, db, now)

	err := db.WithTx(ctx, func(tx store.Tx) error {
		got, err := tx.FindPerformanceByKey(ctx, "k1")
		if err != nil || got.ID != perf.ID || !got.CreatedAt.Equal(now) {
			t.Fatalf("find by key = %+v, %v", got, err)
		}
		p, err := tx.GetPart(ctx, part.ID)
		if err != nil || p.Env["A"] != "1" || p.Labels[0] != "docker" || p.Seq == 0 {
			t.Fatalf("get part = %+v, %v", p, err)
		}
		leased := p
		leased.State, leased.LeaseEpoch, leased.LeaseExpiresAt = store.PartLeased, 1, now.Add(time.Second)
		if err := tx.UpdatePart(ctx, leased, store.PartGuard{State: store.PartQueued}); err != nil {
			t.Fatalf("lease update: %v", err)
		}
		// A second writer holding the old guard must lose
		if err := tx.UpdatePart(ctx, leased, store.PartGuard{State: store.PartQueued}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale guard err = %v, want ErrConflict", err)
		}
		expired, err := tx.ExpiredLeases(ctx, now.Add(2*time.Second), 10)
		if err != nil || len(expired) != 1 {
			t.Fatalf("expired = %d, %v", len(expired), err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMissingRowsAreNotFound(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	err := db.WithTx(ctx, func(tx store.Tx) error {
		if _, err := tx.GetPerformance(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("performance err = %v", err)
		}
		if _, err := tx.GetPart(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("part err = %v", err)
		}
		if _, err := tx.GetScoreSource(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("score err = %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRollbackOnError(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	boom := errors.New("boom")
	err := db.WithTx(ctx, func(tx store.Tx) error {
		if err := tx.PutScore(ctx, "h2", "s", "x", time.Now()); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	_ = db.WithTx(ctx, func(tx store.Tx) error {
		if _, err := tx.GetScoreSource(ctx, "h2"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("rolled back score still present: %v", err)
		}
		return nil
	})
}
