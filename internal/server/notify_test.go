package server

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"

	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/saembit/concertmaster/internal/scheduler"
	"github.com/saembit/concertmaster/internal/store/sqlite"
)

type fakeSender struct {
	mu   sync.Mutex
	got  []notify.Message
	errs []error
}

func (f *fakeSender) Send(_ context.Context, m notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, m)
	if len(f.errs) == 0 {
		return nil
	}
	err := f.errs[0]
	f.errs = f.errs[1:]
	return err
}

func TestDispatcherDeliversAndDropsUnknownTargets(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "cm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	targets := []notify.Target{
		{Name: "ops", Webhook: &notify.WebhookConfig{URL: "https://hooks.example.com"}},
		{Name: "gone", Webhook: &notify.WebhookConfig{URL: "https://hooks.example.com"}},
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(engine.Options{Store: db, Logger: quiet, Notify: targets})
	if _, err := eng.Start(ctx, engine.StartRequest{ScoreYAML: []byte("name: t\nsections:\n  - {name: a, instrument: shell, run: x}\n"), Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	leased, err := eng.Lease(ctx, scheduler.ChairOffer{ChairID: "c", FreeSlots: 1, Instruments: []string{"shell"}})
	if err != nil || len(leased) != 1 {
		t.Fatalf("lease %v", err)
	}
	part := leased[0].Part
	if err := eng.CompletePart(ctx, engine.Completion{ChairID: "c", PartID: part.ID, LeaseEpoch: part.LeaseEpoch, Reason: engine.ExitFailed}); err != nil {
		t.Fatal(err)
	}
	ops := &fakeSender{errs: []error{&notify.ErrRetryLater{Reason: "429"}}}
	// "gone" was dropped from the config after its message was queued
	d := &dispatcher{eng: eng, log: quiet, senders: map[string]notify.Sender{"ops": ops}}
	d.tick(ctx)
	if len(ops.got) != 1 {
		t.Fatalf("first tick sent %d", len(ops.got))
	}
	// The retry waits out its backoff, and the message for the dropped target is given up
	if due, _ := eng.DueNotifications(ctx, 10); len(due) != 0 {
		t.Fatalf("still due right after: %+v", due)
	}
	if ops.got[0].Event != notify.EventFailed {
		t.Fatalf("event %s", ops.got[0].Event)
	}
}
