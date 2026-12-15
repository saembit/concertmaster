package store

import (
	"context"
	"time"
)

// SessionState is where a sector session is in its life
type SessionState string

// Session states. A session is running from when it opens until it ends; whether it has a chair
// yet is its ChairID
const (
	SessionRunning SessionState = "running"
	SessionEnded   SessionState = "ended"
)

// Sector is a stored sector config; the parsed form lives in internal/sector
type Sector struct {
	Name       string
	Owner      string
	ConfigYAML string
	ConfigHash string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// SectorMember is someone besides the owner with access to a sector
type SectorMember struct {
	Login string
	Role  string
}

// Session is one loaded run of a sector, ramping down as its deadline nears
type Session struct {
	ID             string
	Sector         string
	ChairID        string
	State          SessionState
	Stage          string
	AgentState     string
	StartedAt      time.Time
	DeadlineAt     time.Time
	DeadlineReason string
	EndedAt        time.Time
	EndReason      string
	// ConfigYAML is the sector config the session opened with; it never changes after
	ConfigYAML string
}

// SessionGuard is the state and stage an update expects to find
type SessionGuard struct {
	State SessionState
	Stage string
}

// Handoff is a note an agent left while winding down
type Handoff struct {
	ID        int64
	Sector    string
	SessionID string
	Agent     string
	Body      string
	CreatedAt time.Time
}

// SectorTx is the sector and session part of a transaction
type SectorTx interface {
	// PutSector inserts or replaces a sector and rewrites its members
	PutSector(ctx context.Context, s Sector, members []SectorMember) error
	GetSector(ctx context.Context, name string) (Sector, error)
	// ListSectors lists sectors by name; a login limits it to sectors that login owns or is a member of
	ListSectors(ctx context.Context, login string) ([]Sector, error)

	// InsertSession fails with ErrConflict when the sector already has an open session
	InsertSession(ctx context.Context, s Session) error
	GetSession(ctx context.Context, id string) (Session, error)
	// OpenSession is the sector's session that has not ended, ErrNotFound when there is none
	OpenSession(ctx context.Context, sector string) (Session, error)
	// UpdateSession writes s when the stored state and stage equal guard, else ErrConflict
	UpdateSession(ctx context.Context, s Session, guard SessionGuard) error
	// ActiveSessions lists every session that has not ended, soonest deadline first
	ActiveSessions(ctx context.Context) ([]Session, error)
	// ListSessions lists a sector's sessions, newest first
	ListSessions(ctx context.Context, sector string, limit int) ([]Session, error)
	// SessionTimeSince sums how long the sector's sessions ran between since and now
	SessionTimeSince(ctx context.Context, sector string, since, now time.Time) (time.Duration, error)

	PutHandoff(ctx context.Context, h Handoff) error
	// LatestHandoffs returns the handoffs of the sector's most recent session that left any
	LatestHandoffs(ctx context.Context, sector string) ([]Handoff, error)
}
