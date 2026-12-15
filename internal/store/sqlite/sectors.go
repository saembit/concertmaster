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

func scanSector(row interface{ Scan(...any) error }) (store.Sector, error) {
	var (
		s                store.Sector
		created, updated int64
	)
	err := row.Scan(&s.Name, &s.Owner, &s.ConfigYAML, &s.ConfigHash, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Sector{}, store.ErrNotFound
	}
	if err != nil {
		return store.Sector{}, fmt.Errorf("scan sector: %w", err)
	}
	s.CreatedAt, s.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return s, nil
}

const sectorColumns = `name, owner, config_yaml, config_hash, created_at, updated_at`

func (t *tx) PutSector(ctx context.Context, s store.Sector, members []store.SectorMember) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO sectors (`+sectorColumns+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET owner = excluded.owner, config_yaml = excluded.config_yaml,
		config_hash = excluded.config_hash, updated_at = excluded.updated_at`,
		s.Name, s.Owner, s.ConfigYAML, s.ConfigHash, s.CreatedAt.UnixMilli(), s.UpdatedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("put sector %s: %w", s.Name, err)
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM sector_members WHERE sector = ?`, s.Name); err != nil {
		return fmt.Errorf("clear members of %s: %w", s.Name, err)
	}
	for _, m := range members {
		_, err := t.tx.ExecContext(ctx, `INSERT INTO sector_members (sector, login, role) VALUES (?, ?, ?)`,
			s.Name, strings.ToLower(m.Login), m.Role)
		if err != nil {
			return fmt.Errorf("add member %s to %s: %w", m.Login, s.Name, err)
		}
	}
	return nil
}

func (t *tx) GetSector(ctx context.Context, name string) (store.Sector, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+sectorColumns+` FROM sectors WHERE name = ?`, name)
	return scanSector(row)
}

func (t *tx) ListSectors(ctx context.Context, login string) (out []store.Sector, err error) {
	query, args := `SELECT `+sectorColumns+` FROM sectors ORDER BY name`, []any{}
	if login != "" {
		query = `SELECT ` + sectorColumns + ` FROM sectors WHERE lower(owner) = ?1
			OR name IN (SELECT sector FROM sector_members WHERE login = ?1) ORDER BY name`
		args = append(args, strings.ToLower(login))
	}
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list sectors: %w", err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		s, err := scanSector(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (t *tx) PutHandoff(ctx context.Context, h store.Handoff) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO handoffs (sector, session_id, agent, body, created_at)
		VALUES (?, ?, ?, ?, ?)`, h.Sector, h.SessionID, h.Agent, h.Body, h.CreatedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("put handoff for %s: %w", h.SessionID, err)
	}
	return nil
}

func (t *tx) LatestHandoffs(ctx context.Context, sector string) (out []store.Handoff, err error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT id, sector, session_id, agent, body, created_at FROM handoffs
		WHERE session_id = (SELECT h.session_id FROM handoffs h JOIN sector_sessions s ON s.id = h.session_id
			WHERE h.sector = ? ORDER BY s.started_at DESC LIMIT 1)
		ORDER BY id`, sector)
	if err != nil {
		return nil, fmt.Errorf("latest handoffs of %s: %w", sector, err)
	}
	defer closeRows(rows, &err)
	for rows.Next() {
		var (
			h       store.Handoff
			created int64
		)
		if err := rows.Scan(&h.ID, &h.Sector, &h.SessionID, &h.Agent, &h.Body, &created); err != nil {
			return nil, fmt.Errorf("scan handoff: %w", err)
		}
		h.CreatedAt = time.UnixMilli(created).UTC()
		out = append(out, h)
	}
	return out, rows.Err()
}
