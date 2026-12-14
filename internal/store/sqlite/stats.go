package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

// maxStatsRows bounds one analytics read, so a wide window cannot pull the whole history into memory
const maxStatsRows = 200_000

func (t *tx) ClassifyLatestRun(ctx context.Context, partID, class string) error {
	_, err := t.tx.ExecContext(ctx, `UPDATE usage_events SET failure_class = ?
		WHERE seq = (SELECT MAX(seq) FROM usage_events WHERE part_id = ?) AND exit_reason != 'ok' AND failure_class = ''`,
		class, partID)
	if err != nil {
		return fmt.Errorf("classify latest run of %s: %w", partID, err)
	}
	return nil
}

func (t *tx) RunsSince(ctx context.Context, since time.Time) (out []store.Run, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT u.at, u.performance_id, u.part_id, u.section, u.attempt, u.instrument,
		u.model, u.chair_id, u.exit_reason, u.duration_ms, u.tokens_in, u.tokens_out, u.tokens_cache_read,
		u.tokens_cache_write, u.cost_micros, u.failure_class, p.project, p.score_name
		FROM usage_events u JOIN performances p ON p.id = u.performance_id
		WHERE u.at >= ? ORDER BY u.seq LIMIT ?`, since.UnixMilli(), maxStatsRows)
	if err != nil {
		return nil, fmt.Errorf("runs since %s: %w", since, err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var (
			r  store.Run
			at int64
		)
		err := rows.Scan(&at, &r.PerformanceID, &r.PartID, &r.Section, &r.Attempt, &r.Instrument, &r.Usage.Model,
			&r.ChairID, &r.ExitReason, &r.DurationMs, &r.Usage.TokensIn, &r.Usage.TokensOut, &r.Usage.TokensCacheRead,
			&r.Usage.TokensCacheWrite, &r.Usage.CostMicros, &r.FailureClass, &r.Project, &r.ScoreName)
		if err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		r.At = time.UnixMilli(at).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

func (t *tx) PerformancesSince(ctx context.Context, since time.Time) (out []store.Performance, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT `+performanceColumns+` FROM performances WHERE created_at >= ?
		ORDER BY created_at LIMIT ?`, since.UnixMilli(), maxStatsRows)
	if err != nil {
		return nil, fmt.Errorf("performances since %s: %w", since, err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		p, err := scanPerformance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
