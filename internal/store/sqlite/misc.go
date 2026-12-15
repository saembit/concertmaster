package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

func (t *tx) PutScore(ctx context.Context, hash, name, source string, at time.Time) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO scores (hash, name, source_yaml, created_at)
		VALUES (?, ?, ?, ?) ON CONFLICT(hash) DO NOTHING`, hash, name, source, at.UnixMilli())
	if err != nil {
		return fmt.Errorf("put score %s: %w", hash, err)
	}
	return nil
}

func (t *tx) GetScoreSource(ctx context.Context, hash string) (string, error) {
	var source string
	err := t.tx.QueryRowContext(ctx, `SELECT source_yaml FROM scores WHERE hash = ?`, hash).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get score %s: %w", hash, err)
	}
	return source, nil
}

func (t *tx) AppendJournal(ctx context.Context, e store.JournalEntry) error {
	data := e.Data
	if data == "" {
		data = "{}"
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO journal (at, actor, entity_kind, entity_id, event, data_json)
		VALUES (?, ?, ?, ?, ?, ?)`, e.At.UnixMilli(), e.Actor, e.EntityKind, e.EntityID, e.Event, data)
	if err != nil {
		return fmt.Errorf("append journal %s %s: %w", e.EntityKind, e.Event, err)
	}
	return nil
}

func (t *tx) UpsertChair(ctx context.Context, c store.Chair) error {
	labelsJSON, err := marshalJSON(nonNilLabels(c.Labels))
	if err != nil {
		return err
	}
	instrumentsJSON, err := marshalJSON(nonNilLabels(c.Instruments))
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO chairs (id, labels_json, instruments_json, last_seen_at)
		VALUES (?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET labels_json = excluded.labels_json,
		instruments_json = excluded.instruments_json, last_seen_at = excluded.last_seen_at`,
		c.ID, labelsJSON, instrumentsJSON, c.LastSeenAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("upsert chair %s: %w", c.ID, err)
	}
	return nil
}

func (t *tx) ListChairs(ctx context.Context) (out []store.Chair, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT c.id, c.labels_json, c.instruments_json, c.last_seen_at,
		(SELECT COUNT(*) FROM parts p WHERE p.chair_id = c.id AND p.state IN (?, ?))
		FROM chairs c ORDER BY c.last_seen_at DESC, c.id`, store.PartLeased, store.PartRunning)
	if err != nil {
		return nil, fmt.Errorf("list chairs: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var (
			c                       store.Chair
			labelsJSON, instruments string
			seen                    int64
		)
		if err := rows.Scan(&c.ID, &labelsJSON, &instruments, &seen, &c.Running); err != nil {
			return nil, fmt.Errorf("scan chair: %w", err)
		}
		if err := json.Unmarshal([]byte(labelsJSON), &c.Labels); err != nil {
			return nil, fmt.Errorf("decode labels of chair %s: %w", c.ID, err)
		}
		if err := json.Unmarshal([]byte(instruments), &c.Instruments); err != nil {
			return nil, fmt.Errorf("decode instruments of chair %s: %w", c.ID, err)
		}
		c.LastSeenAt = time.UnixMilli(seen).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

func (t *tx) ListJournal(ctx context.Context, entityKind, entityID string, limit int) (out []store.JournalEntry, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT seq, at, actor, entity_kind, entity_id, event, data_json
		FROM journal WHERE entity_kind = ? AND entity_id = ? ORDER BY seq LIMIT ?`, entityKind, entityID, limit)
	if err != nil {
		return nil, fmt.Errorf("list journal of %s %s: %w", entityKind, entityID, err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var (
			e  store.JournalEntry
			at int64
		)
		if err := rows.Scan(&e.Seq, &at, &e.Actor, &e.EntityKind, &e.EntityID, &e.Event, &e.Data); err != nil {
			return nil, fmt.Errorf("scan journal: %w", err)
		}
		e.At = time.UnixMilli(at).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
