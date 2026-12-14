package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/saembit/concertmaster/internal/store"
)

// Dispatch tuning
const (
	DefaultNotifyInterval = 2 * time.Second
	notifyBatch           = 20
)

// dispatcher sends outbox messages to their targets
type dispatcher struct {
	eng     *engine.Engine
	log     *slog.Logger
	senders map[string]notify.Sender
}

func newDispatcher(eng *engine.Engine, log *slog.Logger, targets []notify.Target) *dispatcher {
	client := &http.Client{Timeout: 20 * time.Second}
	senders := make(map[string]notify.Sender, len(targets))
	for _, t := range targets {
		senders[t.Name] = notify.NewSender(t, client)
	}
	return &dispatcher{eng: eng, log: log, senders: senders}
}

// tick queues any digest that came due, then sends what is due
func (d *dispatcher) tick(ctx context.Context) {
	if len(d.senders) == 0 {
		return
	}
	if err := d.eng.QueueDigests(ctx); err != nil {
		d.log.Error("queue digests failed", "err", err)
	}
	due, err := d.eng.DueNotifications(ctx, notifyBatch)
	if err != nil {
		d.log.Error("read outbox failed", "err", err)
		return
	}
	for _, m := range due {
		if ctx.Err() != nil {
			return
		}
		d.deliver(ctx, m)
	}
}

func (d *dispatcher) deliver(ctx context.Context, m store.OutboxMessage) {
	attempt := d.send(ctx, m)
	sendErr, isRetryable, retryAfter := attempt.err, attempt.isRetryable, attempt.retryAfter
	if sendErr != nil {
		d.log.Warn("notification not delivered", "target", m.Target, "event", m.Event, "attempt", m.Attempts+1, "err", sendErr)
	}
	if err := d.eng.RecordDelivery(ctx, m, sendErr, isRetryable, retryAfter); err != nil {
		d.log.Error("record delivery failed", "target", m.Target, "err", err)
	}
}

// sendAttempt is how one send went
type sendAttempt struct {
	err         error
	isRetryable bool
	retryAfter  time.Duration
}

func (d *dispatcher) send(ctx context.Context, m store.OutboxMessage) sendAttempt {
	sender, isKnown := d.senders[m.Target]
	if !isKnown {
		// The target was taken out of the config since the message was queued
		return sendAttempt{err: fmt.Errorf("no notify target named %q", m.Target)}
	}
	var message notify.Message
	if err := json.Unmarshal([]byte(m.Payload), &message); err != nil {
		return sendAttempt{err: fmt.Errorf("bad outbox payload: %w", err)}
	}
	err := sender.Send(ctx, message)
	var retry *notify.ErrRetryLater
	if errors.As(err, &retry) {
		return sendAttempt{err: err, isRetryable: true, retryAfter: retry.RetryAfter}
	}
	return sendAttempt{err: err}
}
