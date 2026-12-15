package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

const sessionColumns = `id, sector, chair_id, state, stage, agent_state, started_at, deadline_at,
	deadline_reason, ended_at, end_reason, config_yaml`

func scanSession(row interface{ Scan(...any) error }) (store.Session, error) {
	var (
		s                 store.Session
		started, deadline int64
		ended             sql.NullInt64
	)
	err := row.Scan(&s.ID, &s.Sector, &s.ChairID, &s.State, &s.Stage, &s.AgentState, &started, &deadline,
		&s.DeadlineReason, &ended, &s.EndReason, &s.ConfigYAML)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Session{}, store.ErrNotFound
	}
	if err != nil {
		return store.Session{}, fmt.Errorf("scan session: %w", err)
	}
	s.StartedAt, s.DeadlineAt = time.UnixMilli(started).UTC(), time.UnixMilli(deadline).UTC()
	s.EndedAt = fromMillis(ended)
	return s, nil
}

func (t *tx) InsertSession(ctx context.Context, s store.Session) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO sector_sessions (`+sessionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, s.Sector, s.ChairID, s.State, s.Stage, s.AgentState, s.StartedAt.UnixMilli(),
		s.DeadlineAt.UnixMilli(), s.DeadlineReason, toMillis(s.EndedAt), s.EndReason, s.ConfigYAML)
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: sector_sessions.sector") {
		return store.ErrConflict
	}
	if err != nil {
		return fmt.Errorf("insert session %s: %w", s.ID, err)
	}
	return nil
}

func (t *tx) GetSession(ctx context.Context, id string) (store.Session, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM sector_sessions WHERE id = ?`, id)
	return scanSession(row)
}

func (t *tx) OpenSession(ctx context.Context, sector string) (store.Session, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM sector_sessions
		WHERE sector = ? AND state != ?`, sector, store.SessionEnded)
	return scanSession(row)
}

func (t *tx) UpdateSession(ctx context.Context, s store.Session, guard store.SessionGuard) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE sector_sessions SET chair_id = ?, state = ?, stage = ?,
		agent_state = ?, deadline_at = ?, deadline_reason = ?, ended_at = ?, end_reason = ?
		WHERE id = ? AND state = ? AND stage = ?`,
		s.ChairID, s.State, s.Stage, s.AgentState, s.DeadlineAt.UnixMilli(), s.DeadlineReason,
		toMillis(s.EndedAt), s.EndReason, s.ID, guard.State, guard.Stage)
	if err != nil {
		return fmt.Errorf("update session %s: %w", s.ID, err)
	}
	return expectOneRow(res)
}

func (t *tx) ActiveSessions(ctx context.Context) ([]store.Session, error) {
	return t.querySessions(ctx, `SELECT `+sessionColumns+` FROM sector_sessions WHERE state != ?
		ORDER BY deadline_at, id`, store.SessionEnded)
}

func (t *tx) ListSessions(ctx context.Context, sector string, limit int) ([]store.Session, error) {
	return t.querySessions(ctx, `SELECT `+sessionColumns+` FROM sector_sessions WHERE sector = ?
		ORDER BY started_at DESC, id DESC LIMIT ?`, sector, limit)
}

func (t *tx) querySessions(ctx context.Context, query string, args ...any) (out []store.Session, err error) {
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query sessions: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SessionTimeSince clips every session to [since, now] and sums what is left; a session still
// running counts up to now
func (t *tx) SessionTimeSince(ctx context.Context, sector string, since, now time.Time) (time.Duration, error) {
	var millis sql.NullInt64
	err := t.tx.QueryRowContext(ctx, `SELECT SUM(MAX(0, MIN(COALESCE(ended_at, ?2), ?2) - MAX(started_at, ?3)))
		FROM sector_sessions WHERE sector = ?1 AND started_at < ?2`,
		sector, now.UnixMilli(), since.UnixMilli()).Scan(&millis)
	if err != nil {
		return 0, fmt.Errorf("session time of %s: %w", sector, err)
	}
	return time.Duration(millis.Int64) * time.Millisecond, nil
}
