package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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
