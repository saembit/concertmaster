package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

func (t *tx) Enqueue(ctx context.Context, m store.OutboxMessage) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO outbox (target, event, payload_json, dedupe_key, next_attempt_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(dedupe_key) DO NOTHING`,
		m.Target, m.Event, m.Payload, nullString(m.DedupeKey), m.NextAttemptAt.UnixMilli(), m.CreatedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", m.Event, m.Target, err)
	}
	return nil
}

func (t *tx) HasOutboxKey(ctx context.Context, key string) (bool, error) {
	var n int
	if err := t.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox WHERE dedupe_key = ?`, key).Scan(&n); err != nil {
		return false, fmt.Errorf("outbox key %s: %w", key, err)
	}
	return n > 0, nil
}

func (t *tx) DueOutbox(ctx context.Context, now time.Time, limit int) (out []store.OutboxMessage, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT id, target, event, payload_json, COALESCE(dedupe_key, ''), attempts,
		next_attempt_at, last_error, created_at FROM outbox
		WHERE delivered_at IS NULL AND dead_at IS NULL AND next_attempt_at <= ? ORDER BY id LIMIT ?`, now.UnixMilli(), limit)
	if err != nil {
		return nil, fmt.Errorf("due outbox: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var (
			m             store.OutboxMessage
			next, created int64
		)
		if err := rows.Scan(&m.ID, &m.Target, &m.Event, &m.Payload, &m.DedupeKey, &m.Attempts, &next, &m.LastError, &created); err != nil {
			return nil, fmt.Errorf("scan outbox: %w", err)
		}
		m.NextAttemptAt, m.CreatedAt = time.UnixMilli(next).UTC(), time.UnixMilli(created).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

func (t *tx) UpdateOutbox(ctx context.Context, m store.OutboxMessage) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE outbox SET attempts = ?, next_attempt_at = ?, last_error = ?,
		delivered_at = ?, dead_at = ? WHERE id = ?`,
		m.Attempts, m.NextAttemptAt.UnixMilli(), m.LastError, toMillis(m.DeliveredAt), toMillis(m.DeadAt), m.ID)
	if err != nil {
		return fmt.Errorf("update outbox %d: %w", m.ID, err)
	}
	return expectOneRow(res)
}
