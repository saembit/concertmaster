package sqlite

import (
	"context"
	"database/sql"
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
