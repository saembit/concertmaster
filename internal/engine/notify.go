package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/saembit/concertmaster/internal/analytics"
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/saembit/concertmaster/internal/store"
)

// enqueueNotifications writes an outbox row for every target that wants this event, in the
// transaction that made the event happen, so a notification is never lost nor sent for a rollback
func (e *Engine) enqueueNotifications(ctx context.Context, tx store.Tx, kind, id, event string, data map[string]any) error {
	if len(e.notify) == 0 || !slices.Contains(notify.Events, event) {
		return nil
	}
	m, err := e.notification(ctx, tx, kind, id, event, data)
	if err != nil {
		return err
	}
	for _, t := range e.notify {
		if !t.Wants(event) {
			continue
		}
		if err := e.enqueue(ctx, tx, t.Name, m, ""); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) enqueue(ctx context.Context, tx store.Tx, target string, m notify.Message, dedupeKey string) error {
	payload, err := json.Marshal(m)
	if err != nil {
		return err
	}
	now := e.clock.Now()
	return tx.Enqueue(ctx, store.OutboxMessage{
		Target: target, Event: m.Event, Payload: string(payload), DedupeKey: dedupeKey, NextAttemptAt: now, CreatedAt: now,
	})
}

// notification describes the event with the performance it is about
func (e *Engine) notification(ctx context.Context, tx store.Tx, kind, id, event string, data map[string]any) (notify.Message, error) {
	perfID := id
	detail := ""
	if kind == "part" {
		part, err := tx.GetPart(ctx, id)
		if err != nil {
			return notify.Message{}, err
		}
		perfID = part.PerformanceID
		detail = fmt.Sprintf("section %s kept failing the same way, so it stopped", part.Section)
	}
	perf, err := tx.GetPerformance(ctx, perfID)
	if err != nil {
		return notify.Message{}, err
	}
	parts, err := tx.ListParts(ctx, perfID)
	if err != nil {
		return notify.Message{}, err
	}
	var spent store.Usage
	for _, p := range parts {
		spent = spent.Add(p.Usage)
	}
	switch event {
	case notify.EventFailed:
		detail = failureDetail(parts)
	case notify.EventOutputFailed:
		detail, _ = data["error"].(string)
	}
	prURL, _ := data["url"].(string)
	return notify.Message{Event: event, At: e.clock.Now(), Detail: detail, Performance: &notify.Performance{
		ID: perf.ID, Project: perf.Project, Score: perf.ScoreName, State: string(perf.State), CostMicros: spent.CostMicros,
		PullRequestURL: cmpOr(prURL, perf.Output.URL),
	}}, nil
}

// failureDetail names the newest failed part and the last line it printed
func failureDetail(parts []store.Part) string {
	for i := len(parts) - 1; i >= 0; i-- {
		p := parts[i]
		if p.State != store.PartFailed {
			continue
		}
		lines := strings.Split(strings.TrimSpace(p.OutputTail), "\n")
		return fmt.Sprintf("section %s: %s, %s", p.Section, p.FailureClass, lines[len(lines)-1])
	}
	return ""
}

func cmpOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// QueueDigests queues today's digest for every target whose digest time has passed; a digest
// already queued for today is never queued twice
func (e *Engine) QueueDigests(ctx context.Context) error {
	now := e.clock.Now()
	for _, t := range e.notify {
		due, isSet := t.DigestTime(now)
		if !isSet || now.Before(due) {
			continue
		}
		if err := e.queueDigest(ctx, t.Name, now, "digest:"+t.Name+":"+due.Format(time.DateOnly)); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) queueDigest(ctx context.Context, target string, now time.Time, key string) error {
	var isQueued bool
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		isQueued, err = tx.HasOutboxKey(ctx, key)
		return err
	})
	if err != nil || isQueued {
		return err
	}
	since := now.Add(-24 * time.Hour)
	report, err := e.Stats(ctx, since, analytics.BySection)
	if err != nil {
		return err
	}
	m := notify.Message{Event: notify.EventDigest, At: now, Digest: digestOf(report)}
	return e.store.WithTx(ctx, func(tx store.Tx) error { return e.enqueue(ctx, tx, target, m, key) })
}

func digestOf(r analytics.Report) *notify.Digest {
	d := &notify.Digest{
		Since: r.Since, Started: r.Performances.Started, Succeeded: r.Performances.Succeeded, Failed: r.Performances.Failed,
		PullRequests: r.Performances.PullRequests, CostMicros: r.Totals.Usage.CostMicros,
	}
	if len(r.Failures) > 0 {
		d.TopFailure, d.TopFailureCount = r.Failures[0].Class, r.Failures[0].Count
	}
	return d
}

// Delivery limits: a message backs off from DeliveryRetryBase, doubling up to an hour, and is given
// up after MaxDeliveryAttempts, about eight hours of a target being down
const (
	MaxDeliveryAttempts = 12
	DeliveryRetryBase   = 10 * time.Second
	deliveryRetryCap    = time.Hour
)

// DueNotifications lists outbox messages ready to send
func (e *Engine) DueNotifications(ctx context.Context, limit int) ([]store.OutboxMessage, error) {
	var due []store.OutboxMessage
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		due, err = tx.DueOutbox(ctx, e.clock.Now(), limit)
		return err
	})
	return due, err
}

// RecordDelivery stores how sending m went. A nil err marks it delivered; a retryable err schedules
// another try after retryAfter or the backoff; anything else, or too many tries, gives it up
func (e *Engine) RecordDelivery(ctx context.Context, m store.OutboxMessage, sendErr error, isRetryable bool, retryAfter time.Duration) error {
	now := e.clock.Now()
	m.Attempts++
	switch {
	case sendErr == nil:
		m.DeliveredAt, m.LastError = now, ""
	case !isRetryable || m.Attempts >= MaxDeliveryAttempts:
		m.DeadAt, m.LastError = now, sendErr.Error()
	default:
		wait := DeliveryRetryBase << min(m.Attempts-1, 20)
		m.NextAttemptAt, m.LastError = now.Add(min(max(wait, retryAfter), deliveryRetryCap)), sendErr.Error()
	}
	return e.store.WithTx(ctx, func(tx store.Tx) error { return tx.UpdateOutbox(ctx, m) })
}
