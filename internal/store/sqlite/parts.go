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

const partColumns = `seq, id, performance_id, section, attempt, infra_failures, max_attempts, state, instrument, run,
	env_json, labels_json, timeout_seconds, priority, trigger, chair_id, lease_epoch, lease_expires_at,
	cancel_wanted, exit_code, failure_class, output_tail, created_at, started_at, ended_at,
	prompt, model, permissions, feedback, not_before, has_diff, usage_model, tokens_in, tokens_out,
	tokens_cache_read, tokens_cache_write, cost_micros, rate_limits, checkpoint, base_sha, chain_json,
	failure_sig, sig_repeats, sandbox_json`

func scanPart(row interface{ Scan(...any) error }) (store.Part, error) {
	var (
		p                                store.Part
		envJSON, labelsJSON, fallbacks   string
		sandboxJSON                      string
		cancelWanted, hasDiff            int
		expires, created, started, ended sql.NullInt64
		notBefore                        sql.NullInt64
	)
	err := row.Scan(&p.Seq, &p.ID, &p.PerformanceID, &p.Section, &p.Attempt, &p.InfraFailures, &p.MaxAttempts, &p.State,
		&p.Instrument, &p.Run, &envJSON, &labelsJSON, &p.TimeoutSeconds, &p.Priority, &p.Trigger,
		&p.ChairID, &p.LeaseEpoch, &expires, &cancelWanted, &p.ExitCode, &p.FailureClass, &p.OutputTail,
		&created, &started, &ended,
		&p.Prompt, &p.Model, &p.Permissions, &p.Feedback, &notBefore, &hasDiff, &p.Usage.Model,
		&p.Usage.TokensIn, &p.Usage.TokensOut, &p.Usage.TokensCacheRead, &p.Usage.TokensCacheWrite,
		&p.Usage.CostMicros, &p.RateLimits, &p.Checkpoint, &p.BaseSHA, &fallbacks, &p.FailureSig, &p.SigRepeats, &sandboxJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Part{}, store.ErrNotFound
	}
	if err != nil {
		return store.Part{}, fmt.Errorf("scan part: %w", err)
	}
	if err := json.Unmarshal([]byte(envJSON), &p.Env); err != nil {
		return store.Part{}, fmt.Errorf("decode env of part %s: %w", p.ID, err)
	}
	if err := json.Unmarshal([]byte(labelsJSON), &p.Labels); err != nil {
		return store.Part{}, fmt.Errorf("decode labels of part %s: %w", p.ID, err)
	}
	if err := json.Unmarshal([]byte(fallbacks), &p.Chain); err != nil {
		return store.Part{}, fmt.Errorf("decode chain of part %s: %w", p.ID, err)
	}
	if sandboxJSON != "" {
		p.Sandbox = &store.Sandbox{}
		if err := json.Unmarshal([]byte(sandboxJSON), p.Sandbox); err != nil {
			return store.Part{}, fmt.Errorf("decode sandbox of part %s: %w", p.ID, err)
		}
	}
	p.IsCancelWanted = cancelWanted == 1
	p.HasDiff = hasDiff == 1
	p.NotBefore = fromMillis(notBefore)
	p.LeaseExpiresAt = fromMillis(expires)
	p.CreatedAt, p.StartedAt, p.EndedAt = fromMillis(created), fromMillis(started), fromMillis(ended)
	return p, nil
}

func (t *tx) InsertPart(ctx context.Context, p store.Part) error {
	envJSON, err := marshalJSON(nonNilEnv(p.Env))
	if err != nil {
		return err
	}
	labelsJSON, err := marshalJSON(nonNilLabels(p.Labels))
	if err != nil {
		return err
	}
	fallbacks, err := marshalJSON(nonNilLabels(p.Chain))
	if err != nil {
		return err
	}
	sandboxJSON := ""
	if p.Sandbox != nil {
		if sandboxJSON, err = marshalJSON(p.Sandbox); err != nil {
			return err
		}
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO parts (id, performance_id, section, attempt, infra_failures, max_attempts,
		state, instrument, run, env_json, labels_json, timeout_seconds, priority, trigger, chair_id,
		lease_epoch, lease_expires_at, cancel_wanted, exit_code, failure_class, output_tail,
		created_at, started_at, ended_at, prompt, model, permissions, feedback, not_before, chain_json, sandbox_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.PerformanceID, p.Section, p.Attempt, p.InfraFailures, p.MaxAttempts, p.State, p.Instrument, p.Run,
		envJSON, labelsJSON, p.TimeoutSeconds, p.Priority, p.Trigger, p.ChairID, p.LeaseEpoch,
		toMillis(p.LeaseExpiresAt), boolToInt(p.IsCancelWanted), p.ExitCode, p.FailureClass,
		p.OutputTail, toMillis(p.CreatedAt), toMillis(p.StartedAt), toMillis(p.EndedAt),
		p.Prompt, p.Model, p.Permissions, p.Feedback, toMillis(p.NotBefore), fallbacks, sandboxJSON)
	if err != nil {
		return fmt.Errorf("insert part %s: %w", p.ID, err)
	}
	return nil
}

func (t *tx) GetPart(ctx context.Context, id string) (store.Part, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+partColumns+` FROM parts WHERE id = ?`, id)
	return scanPart(row)
}

func (t *tx) ListParts(ctx context.Context, performanceID string) ([]store.Part, error) {
	return t.queryParts(ctx, `SELECT `+partColumns+` FROM parts WHERE performance_id = ? ORDER BY seq`, performanceID)
}

func (t *tx) QueuedParts(ctx context.Context, now time.Time, after store.QueueCursor, limit int) ([]store.Part, error) {
	const due = ` AND (not_before IS NULL OR not_before <= ?)`
	if !after.IsSet {
		return t.queryParts(ctx, `SELECT `+partColumns+` FROM parts WHERE state = ?`+due+`
			ORDER BY priority DESC, seq ASC LIMIT ?`, store.PartQueued, now.UnixMilli(), limit)
	}
	return t.queryParts(ctx, `SELECT `+partColumns+` FROM parts WHERE state = ?`+due+`
		AND (priority < ? OR (priority = ? AND seq > ?))
		ORDER BY priority DESC, seq ASC LIMIT ?`, store.PartQueued, now.UnixMilli(),
		after.Priority, after.Priority, after.Seq, limit)
}

func (t *tx) ExpiredLeases(ctx context.Context, now time.Time, limit int) ([]store.Part, error) {
	return t.queryParts(ctx, `SELECT `+partColumns+` FROM parts WHERE state IN (?, ?)
		AND lease_expires_at IS NOT NULL AND lease_expires_at < ? ORDER BY seq LIMIT ?`,
		store.PartLeased, store.PartRunning, now.UnixMilli(), limit)
}

func (t *tx) CountTriggered(ctx context.Context, performanceID, trigger string) (int, error) {
	var n int
	err := t.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM parts WHERE performance_id = ? AND trigger = ?`,
		performanceID, trigger).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count triggered parts: %w", err)
	}
	return n, nil
}

func (t *tx) UpdatePart(ctx context.Context, p store.Part, guard store.PartGuard) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE parts SET attempt = ?, infra_failures = ?, state = ?, instrument = ?, chair_id = ?,
		lease_epoch = ?, lease_expires_at = ?, cancel_wanted = ?, exit_code = ?, failure_class = ?,
		output_tail = ?, started_at = ?, ended_at = ?, feedback = ?, not_before = ?, has_diff = ?,
		usage_model = ?, tokens_in = ?, tokens_out = ?, tokens_cache_read = ?, tokens_cache_write = ?,
		cost_micros = ?, rate_limits = ?, checkpoint = ?, base_sha = ?, failure_sig = ?, sig_repeats = ?
		WHERE id = ? AND state = ? AND lease_epoch = ?`,
		p.Attempt, p.InfraFailures, p.State, p.Instrument, p.ChairID, p.LeaseEpoch, toMillis(p.LeaseExpiresAt),
		boolToInt(p.IsCancelWanted), p.ExitCode, p.FailureClass, p.OutputTail, toMillis(p.StartedAt),
		toMillis(p.EndedAt), p.Feedback, toMillis(p.NotBefore), boolToInt(p.HasDiff), p.Usage.Model,
		p.Usage.TokensIn, p.Usage.TokensOut, p.Usage.TokensCacheRead, p.Usage.TokensCacheWrite,
		p.Usage.CostMicros, p.RateLimits, p.Checkpoint, p.BaseSHA, p.FailureSig, p.SigRepeats,
		p.ID, guard.State, guard.LeaseEpoch)
	if err != nil {
		return fmt.Errorf("update part %s: %w", p.ID, err)
	}
	return expectOneRow(res)
}

func (t *tx) queryParts(ctx context.Context, query string, args ...any) (out []store.Part, err error) {
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query parts: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		p, err := scanPart(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func nonNilEnv(env map[string]string) map[string]string {
	if env == nil {
		return map[string]string{}
	}
	return env
}

func nonNilLabels(labels []string) []string {
	if labels == nil {
		return []string{}
	}
	return labels
}
