package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/clock"
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/saembit/concertmaster/internal/scheduler"
	"github.com/saembit/concertmaster/internal/store"
	"github.com/saembit/concertmaster/internal/store/sqlite"
)

var testTargets = []notify.Target{
	{Name: "ops", Webhook: &notify.WebhookConfig{URL: "https://hooks.example.com"}, DigestAt: "13:00"},
	{Name: "wins", Webhook: &notify.WebhookConfig{URL: "https://hooks.example.com"}, Events: []string{notify.EventSucceeded}},
}

func notifyHarness(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "cm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fake := clock.NewFake(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	eng := New(Options{Store: db, Clock: fake, LeaseTTL: 30 * time.Second, Notify: testTargets})
	offer := scheduler.ChairOffer{ChairID: "chair_a", FreeSlots: 4, Instruments: []string{"shell"}}
	return &harness{t: t, ctx: ctx, eng: eng, clock: fake, offer: offer}
}

func (h *harness) due() []store.OutboxMessage {
	h.t.Helper()
	due, err := h.eng.DueNotifications(h.ctx, 50)
	if err != nil {
		h.t.Fatal(err)
	}
	return due
}

func TestFailureQueuesNotificationForSubscribers(t *testing.T) {
	h := notifyHarness(t)
	h.start("name: t\nsections:\n  - {name: test, instrument: shell, run: x}\n")
	h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed, OutputTail: "ok so far\nFAIL TestLogin", Usage: store.Usage{CostMicros: 7}})
	due := h.due()
	if len(due) != 1 || due[0].Target != "ops" || due[0].Event != notify.EventFailed {
		t.Fatalf("due %+v", due)
	}
	var m notify.Message
	if err := json.Unmarshal([]byte(due[0].Payload), &m); err != nil {
		t.Fatal(err)
	}
	if m.Performance.Score != "t" || m.Performance.CostMicros != 7 || m.Detail != "section test: failed, FAIL TestLogin" {
		t.Fatalf("message %+v %+v", m, m.Performance)
	}
	h.start("name: ok\nsections:\n  - {name: a, instrument: shell, run: x}\n")
	h.finish(h.leaseOne("a"), Completion{Reason: ExitOK})
	if due := h.due(); len(due) != 2 || due[1].Target != "wins" {
		t.Fatalf("success went to %+v", due)
	}
}

func TestDeliveryRetriesThenGivesUp(t *testing.T) {
	h := notifyHarness(t)
	h.start("name: t\nsections:\n  - {name: test, instrument: shell, run: x}\n")
	h.finish(h.leaseOne("test"), Completion{Reason: ExitFailed})
	m := h.due()[0]
	if err := h.eng.RecordDelivery(h.ctx, m, errors.New("503"), true, 0); err != nil {
		t.Fatal(err)
	}
	if len(h.due()) != 0 {
		t.Fatal("retried before the backoff")
	}
	h.clock.Advance(DeliveryRetryBase + time.Second)
	m = h.due()[0]
	if err := h.eng.RecordDelivery(h.ctx, m, errors.New("404"), false, 0); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(time.Hour)
	if len(h.due()) != 0 {
		t.Fatal("a final failure was retried")
	}
}

func TestDigestQueuedOncePerDay(t *testing.T) {
	h := notifyHarness(t)
	if err := h.eng.QueueDigests(h.ctx); err != nil || len(h.due()) != 0 {
		t.Fatalf("queued before 13:00: %v", err)
	}
	h.clock.Advance(90 * time.Minute)
	for range 3 {
		if err := h.eng.QueueDigests(h.ctx); err != nil {
			t.Fatal(err)
		}
	}
	due := h.due()
	if len(due) != 1 || due[0].Event != notify.EventDigest || due[0].Target != "ops" {
		t.Fatalf("due %+v", due)
	}
	h.clock.Advance(24 * time.Hour)
	if err := h.eng.QueueDigests(h.ctx); err != nil || len(h.due()) != 2 {
		t.Fatalf("next day's digest: %v %d", err, len(h.due()))
	}
}
