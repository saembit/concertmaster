package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

func (t *tx) InsertUsage(ctx context.Context, e store.UsageEvent) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO usage_events (at, performance_id, part_id, section, attempt,
		instrument, model, chair_id, exit_reason, duration_ms, tokens_in, tokens_out, tokens_cache_read,
		tokens_cache_write, cost_micros) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.UnixMilli(), e.PerformanceID, e.PartID, e.Section, e.Attempt, e.Instrument, e.Usage.Model,
		e.ChairID, e.ExitReason, e.DurationMs, e.Usage.TokensIn, e.Usage.TokensOut, e.Usage.TokensCacheRead,
		e.Usage.TokensCacheWrite, e.Usage.CostMicros)
	if err != nil {
		return fmt.Errorf("insert usage for part %s: %w", e.PartID, err)
	}
	return nil
}

// PutDiff stores one attempt's diff; a repeated report for the same attempt replaces it
func (t *tx) PutDiff(ctx context.Context, d store.Diff) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO diffs (part_id, attempt, content, size_bytes, is_truncated, created_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(part_id, attempt) DO UPDATE SET content = excluded.content,
		size_bytes = excluded.size_bytes, is_truncated = excluded.is_truncated, created_at = excluded.created_at`,
		d.PartID, d.Attempt, d.Content, d.SizeBytes, boolToInt(d.IsTruncated), d.CreatedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("put diff for part %s: %w", d.PartID, err)
	}
	return nil
}

func (t *tx) GetDiff(ctx context.Context, partID string, attempt int) (store.Diff, error) {
	query := `SELECT part_id, attempt, content, size_bytes, is_truncated, created_at FROM diffs
		WHERE part_id = ? AND attempt = ?`
	args := []any{partID, attempt}
	if attempt <= 0 {
		query = `SELECT part_id, attempt, content, size_bytes, is_truncated, created_at FROM diffs
			WHERE part_id = ? ORDER BY attempt DESC LIMIT 1`
		args = []any{partID}
	}
	var (
		d           store.Diff
		isTruncated int
		created     sql.NullInt64
	)
	err := t.tx.QueryRowContext(ctx, query, args...).Scan(&d.PartID, &d.Attempt, &d.Content, &d.SizeBytes, &isTruncated, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Diff{}, store.ErrNotFound
	}
	if err != nil {
		return store.Diff{}, fmt.Errorf("get diff for part %s: %w", partID, err)
	}
	d.IsTruncated = isTruncated == 1
	d.CreatedAt = fromMillis(created)
	return d, nil
}

func (t *tx) SetQuota(ctx context.Context, chairID, instrument string, until time.Time) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO quota (chair_id, instrument, exhausted_until) VALUES (?, ?, ?)
		ON CONFLICT(chair_id, instrument) DO UPDATE SET exhausted_until = excluded.exhausted_until`,
		chairID, instrument, until.UnixMilli())
	if err != nil {
		return fmt.Errorf("set quota for %s on %s: %w", instrument, chairID, err)
	}
	return nil
}

func (t *tx) ExhaustedInstruments(ctx context.Context, chairID string, now time.Time) (out []string, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT instrument FROM quota WHERE chair_id = ? AND exhausted_until > ? ORDER BY instrument`,
		chairID, now.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("exhausted instruments: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan quota: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func (t *tx) SpendSince(ctx context.Context, since time.Time) (store.Usage, error) {
	var u store.Usage
	err := t.tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(tokens_in), 0), COALESCE(SUM(tokens_out), 0),
		COALESCE(SUM(tokens_cache_read), 0), COALESCE(SUM(tokens_cache_write), 0), COALESCE(SUM(cost_micros), 0)
		FROM usage_events WHERE at >= ?`, since.UnixMilli()).
		Scan(&u.TokensIn, &u.TokensOut, &u.TokensCacheRead, &u.TokensCacheWrite, &u.CostMicros)
	if err != nil {
		return store.Usage{}, fmt.Errorf("spend since %s: %w", since, err)
	}
	return u, nil
}
