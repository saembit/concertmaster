package engine

import (
	"context"
	"errors"

	"github.com/saembit/concertmaster/internal/sector"
	"github.com/saembit/concertmaster/internal/store"
)

// Session errors callers can match on
var (
	// ErrQuotaExhausted means the sector has used its whole time quota for the current window
	ErrQuotaExhausted = errors.New("engine: sector time quota used up")
	// ErrSessionEnded means the session already ended
	ErrSessionEnded = errors.New("engine: session already ended")
)

// Journal entity kinds for sectors
const (
	kindSector  = "sector"
	kindSession = "session"
	// journalPageLimit caps how many journal entries one read returns
	journalPageLimit = 500
)

// ApplySector validates a sector config and stores it, replacing any earlier version. An open
// session keeps the config it opened with until it ends
func (e *Engine) ApplySector(ctx context.Context, source []byte, actor string) (store.Sector, error) {
	parsed, err := sector.Parse(source)
	if err != nil {
		return store.Sector{}, err
	}
	members := make([]store.SectorMember, 0, len(parsed.Members))
	for _, m := range parsed.Members {
		members = append(members, store.SectorMember{Login: m.Login, Role: m.Role})
	}
	now := e.clock.Now()
	stored := store.Sector{Name: parsed.Name, Owner: parsed.Owner, ConfigYAML: string(source),
		ConfigHash: parsed.Hash(), CreatedAt: now, UpdatedAt: now}
	err = e.store.WithTx(ctx, func(tx store.Tx) error {
		existing, err := tx.GetSector(ctx, parsed.Name)
		switch {
		case err == nil:
			stored.CreatedAt = existing.CreatedAt
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		if err := tx.PutSector(ctx, stored, members); err != nil {
			return err
		}
		return e.journal(ctx, tx, actor, kindSector, parsed.Name, "sector.applied",
			map[string]any{"hash": stored.ConfigHash, "owner": parsed.Owner})
	})
	return stored, err
}

// GetSector reads one stored sector
func (e *Engine) GetSector(ctx context.Context, name string) (store.Sector, error) {
	var s store.Sector
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		s, err = tx.GetSector(ctx, name)
		return err
	})
	return s, mapNotFound(err)
}

// ListSectors lists sectors; a login limits it to the ones that login owns or is a member of
func (e *Engine) ListSectors(ctx context.Context, login string) ([]store.Sector, error) {
	var out []store.Sector
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		out, err = tx.ListSectors(ctx, login)
		return err
	})
	return out, err
}

// Journal lists an entity's journal entries, oldest first
func (e *Engine) Journal(ctx context.Context, kind, id string) ([]store.JournalEntry, error) {
	var out []store.JournalEntry
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		out, err = tx.ListJournal(ctx, kind, id, journalPageLimit)
		return err
	})
	return out, err
}

// loadSector reads and parses a stored sector inside a transaction, returning the raw config too
func loadSector(ctx context.Context, tx store.Tx, name string) (sector.Sector, string, error) {
	stored, err := tx.GetSector(ctx, name)
	if err != nil {
		return sector.Sector{}, "", err
	}
	parsed, err := sector.Parse([]byte(stored.ConfigYAML))
	return parsed, stored.ConfigYAML, err
}

// sessionConfig parses the config a session opened with
func sessionConfig(s store.Session) (sector.Sector, error) {
	return sector.Parse([]byte(s.ConfigYAML))
}
