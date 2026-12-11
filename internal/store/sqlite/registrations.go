package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

const registrationColumns = `r.project, r.name, r.score_hash, s.source_yaml, r.webhook_secret, r.created_at, r.updated_at`

func scanRegistration(row interface{ Scan(...any) error }) (store.Registration, error) {
	var (
		r                store.Registration
		created, updated int64
	)
	err := row.Scan(&r.Project, &r.Name, &r.ScoreHash, &r.Source, &r.WebhookSecret, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Registration{}, store.ErrNotFound
	}
	if err != nil {
		return store.Registration{}, fmt.Errorf("scan registration: %w", err)
	}
	r.CreatedAt, r.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return r, nil
}

func (t *tx) PutRegistration(ctx context.Context, r store.Registration) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO registrations (project, name, score_hash, webhook_secret, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(project, name) DO UPDATE SET score_hash = excluded.score_hash,
		webhook_secret = excluded.webhook_secret, updated_at = excluded.updated_at`,
		r.Project, r.Name, r.ScoreHash, r.WebhookSecret, r.CreatedAt.UnixMilli(), r.UpdatedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("put registration %s/%s: %w", r.Project, r.Name, err)
	}
	return nil
}

func (t *tx) GetRegistration(ctx context.Context, project, name string) (store.Registration, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+registrationColumns+` FROM registrations r
		JOIN scores s ON s.hash = r.score_hash WHERE r.project = ? AND r.name = ?`, project, name)
	return scanRegistration(row)
}

func (t *tx) ListRegistrations(ctx context.Context) (out []store.Registration, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT `+registrationColumns+` FROM registrations r
		JOIN scores s ON s.hash = r.score_hash ORDER BY r.project, r.name`)
	if err != nil {
		return nil, fmt.Errorf("list registrations: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		r, err := scanRegistration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (t *tx) DeleteRegistration(ctx context.Context, project, name string) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM registrations WHERE project = ? AND name = ?`, project, name)
	if err != nil {
		return fmt.Errorf("delete registration %s/%s: %w", project, name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete registration %s/%s: %w", project, name, err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *tx) CueFiredAt(ctx context.Context, cueRef string) (time.Time, error) {
	var at int64
	err := t.tx.QueryRowContext(ctx, `SELECT last_fired_at FROM cue_state WHERE cue_ref = ?`, cueRef).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("cue state %s: %w", cueRef, err)
	}
	return time.UnixMilli(at).UTC(), nil
}

func (t *tx) SetCueFiredAt(ctx context.Context, cueRef string, at time.Time) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO cue_state (cue_ref, last_fired_at) VALUES (?, ?)
		ON CONFLICT(cue_ref) DO UPDATE SET last_fired_at = excluded.last_fired_at`, cueRef, at.UnixMilli())
	if err != nil {
		return fmt.Errorf("set cue state %s: %w", cueRef, err)
	}
	return nil
}

func (t *tx) CountActiveByCue(ctx context.Context, cueRef string) (int, error) {
	var n int
	err := t.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM performances WHERE cue_ref = ? AND state NOT IN (?, ?, ?)`,
		cueRef, store.PerformanceSucceeded, store.PerformanceFailed, store.PerformanceCancelled).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count active for cue %s: %w", cueRef, err)
	}
	return n, nil
}
