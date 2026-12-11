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

const performanceColumns = `id, project, score_name, score_hash, state, priority, cue_kind,
	idempotency_key, created_at, started_at, ended_at, params_json, workspace_repo, workspace_ref, base_sha, cue_ref,
	output_state, output_url, output_error, output_attempts, output_next_at`

func scanPerformance(row interface{ Scan(...any) error }) (store.Performance, error) {
	var (
		p                         store.Performance
		key                       sql.NullString
		created, started, stopped sql.NullInt64
		paramsJSON                string
		outputNextAt              int64
	)
	err := row.Scan(&p.ID, &p.Project, &p.ScoreName, &p.ScoreHash, &p.State, &p.Priority,
		&p.CueKind, &key, &created, &started, &stopped, &paramsJSON, &p.WorkspaceRepo, &p.WorkspaceRef, &p.BaseSHA, &p.CueRef,
		&p.Output.State, &p.Output.URL, &p.Output.Error, &p.Output.Attempts, &outputNextAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Performance{}, store.ErrNotFound
	}
	if err != nil {
		return store.Performance{}, fmt.Errorf("scan performance: %w", err)
	}
	if err := json.Unmarshal([]byte(paramsJSON), &p.Params); err != nil {
		return store.Performance{}, fmt.Errorf("decode params of performance %s: %w", p.ID, err)
	}
	p.IdempotencyKey = key.String
	p.CreatedAt, p.StartedAt, p.EndedAt = fromMillis(created), fromMillis(started), fromMillis(stopped)
	if outputNextAt > 0 {
		p.Output.NextAt = time.UnixMilli(outputNextAt).UTC()
	}
	return p, nil
}

func (t *tx) InsertPerformance(ctx context.Context, p store.Performance) error {
	paramsJSON, err := marshalJSON(nonNilEnv(p.Params))
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO performances (`+performanceColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Project, p.ScoreName, p.ScoreHash, p.State, p.Priority, p.CueKind,
		nullString(p.IdempotencyKey), toMillis(p.CreatedAt), toMillis(p.StartedAt), toMillis(p.EndedAt), paramsJSON,
		p.WorkspaceRepo, p.WorkspaceRef, p.BaseSHA, p.CueRef,
		p.Output.State, p.Output.URL, p.Output.Error, p.Output.Attempts, millisOrZero(p.Output.NextAt))
	if err != nil {
		return fmt.Errorf("insert performance %s: %w", p.ID, err)
	}
	return nil
}

func (t *tx) GetPerformance(ctx context.Context, id string) (store.Performance, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+performanceColumns+` FROM performances WHERE id = ?`, id)
	return scanPerformance(row)
}

func (t *tx) FindPerformanceByKey(ctx context.Context, key string) (store.Performance, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+performanceColumns+` FROM performances WHERE idempotency_key = ?`, key)
	return scanPerformance(row)
}

func (t *tx) ListPerformances(ctx context.Context, f store.ListFilter) (out []store.Performance, err error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	query := `SELECT ` + performanceColumns + ` FROM performances WHERE 1 = 1`
	var args []any
	if f.Project != "" {
		query += ` AND project = ?`
		args = append(args, f.Project)
	}
	if f.BeforeID != "" {
		query += ` AND id < ?`
		args = append(args, f.BeforeID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list performances: %w", err)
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

func (t *tx) ActivePerformanceIDs(ctx context.Context) (out []string, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT id FROM performances WHERE state IN (?, ?, ?) ORDER BY id`,
		store.PerformancePending, store.PerformanceRunning, store.PerformanceHeld)
	if err != nil {
		return nil, fmt.Errorf("active performances: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan performance id: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (t *tx) UpdatePerformance(ctx context.Context, p store.Performance, from store.PerformanceState) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE performances
		SET state = ?, priority = ?, started_at = ?, ended_at = ?, output_state = ?
		WHERE id = ? AND state = ?`,
		p.State, p.Priority, toMillis(p.StartedAt), toMillis(p.EndedAt), p.Output.State, p.ID, from)
	if err != nil {
		return fmt.Errorf("update performance %s: %w", p.ID, err)
	}
	return expectOneRow(res)
}

func expectOneRow(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n != 1 {
		return store.ErrConflict
	}
	return nil
}

func (t *tx) SetOutput(ctx context.Context, performanceID string, out store.Output) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE performances SET output_state = ?, output_url = ?, output_error = ?,
		output_attempts = ?, output_next_at = ? WHERE id = ?`,
		out.State, out.URL, out.Error, out.Attempts, millisOrZero(out.NextAt), performanceID)
	if err != nil {
		return fmt.Errorf("set output of %s: %w", performanceID, err)
	}
	return expectOneRow(res)
}

func (t *tx) PendingOutputs(ctx context.Context, now time.Time, limit int) (out []string, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT id FROM performances WHERE output_state = ? AND output_next_at <= ?
		ORDER BY ended_at, id LIMIT ?`, store.OutputPending, now.UnixMilli(), limit)
	if err != nil {
		return nil, fmt.Errorf("pending outputs: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan pending output: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// millisOrZero stores an unset time as 0 for NOT NULL columns
func millisOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
