package store

import (
	"context"
	"time"
)

// Store opens transactions; every write in Concertmaster happens inside one
type Store interface {
	WithTx(ctx context.Context, fn func(tx Tx) error) error
	Close() error
}

// Tx is the set of operations available inside a transaction
type Tx interface {
	SectorTx

	PutScore(ctx context.Context, hash, name, source string, at time.Time) error
	GetScoreSource(ctx context.Context, hash string) (string, error)

	InsertPerformance(ctx context.Context, p Performance) error
	GetPerformance(ctx context.Context, id string) (Performance, error)
	FindPerformanceByKey(ctx context.Context, idempotencyKey string) (Performance, error)
	ListPerformances(ctx context.Context, f ListFilter) ([]Performance, error)
	ActivePerformanceIDs(ctx context.Context) ([]string, error)
	// UpdatePerformance writes p when the stored state equals from, else ErrConflict
	UpdatePerformance(ctx context.Context, p Performance, from PerformanceState) error
	// SetOutput records how delivering a performance's output went
	SetOutput(ctx context.Context, performanceID string, out Output) error
	// PendingOutputs lists ids of performances whose output is due for delivery at now, oldest first
	PendingOutputs(ctx context.Context, now time.Time, limit int) ([]string, error)

	InsertPart(ctx context.Context, p Part) error
	GetPart(ctx context.Context, id string) (Part, error)
	ListParts(ctx context.Context, performanceID string) ([]Part, error)
	// UpdatePart writes p when stored state and epoch equal guard, else ErrConflict
	UpdatePart(ctx context.Context, p Part, guard PartGuard) error
	// QueuedParts pages through queued parts due by now, by priority then age, starting after cursor
	QueuedParts(ctx context.Context, now time.Time, after QueueCursor, limit int) ([]Part, error)
	ExpiredLeases(ctx context.Context, now time.Time, limit int) ([]Part, error)
	CountTriggered(ctx context.Context, performanceID, trigger string) (int, error)

	InsertUsage(ctx context.Context, e UsageEvent) error
	// ClassifyLatestRun sets the failure class on a part's latest run when that run failed and has none
	ClassifyLatestRun(ctx context.Context, partID, class string) error
	// RunsSince lists up to limit runs recorded at or after since, newest first, with each run's
	// performance project and score
	RunsSince(ctx context.Context, since time.Time, limit int) ([]Run, error)
	// PerformancesSince lists up to limit performances created at or after since, newest first
	PerformancesSince(ctx context.Context, since time.Time, limit int) ([]Performance, error)
	// Enqueue adds a message to the outbox; a dedupe key already present makes it a no-op
	Enqueue(ctx context.Context, m OutboxMessage) error
	// HasOutboxKey reports whether a message with this dedupe key was ever queued
	HasOutboxKey(ctx context.Context, key string) (bool, error)
	// DueOutbox lists undelivered, live messages due at now, oldest first
	DueOutbox(ctx context.Context, now time.Time, limit int) ([]OutboxMessage, error)
	// UpdateOutbox stores a delivery attempt's outcome
	UpdateOutbox(ctx context.Context, m OutboxMessage) error
	PutDiff(ctx context.Context, d Diff) error
	// GetDiff reads one attempt's diff; attempt 0 reads the latest
	GetDiff(ctx context.Context, partID string, attempt int) (Diff, error)

	AppendJournal(ctx context.Context, e JournalEntry) error
	// ListJournal lists an entity's journal entries, oldest first
	ListJournal(ctx context.Context, entityKind, entityID string, limit int) ([]JournalEntry, error)
	UpsertChair(ctx context.Context, c Chair) error
	// SetQuota marks an instrument on a chair as out of quota until the given time
	SetQuota(ctx context.Context, chairID, instrument string, until time.Time) error
	// ExhaustedInstruments lists the instruments on a chair still out of quota at now
	ExhaustedInstruments(ctx context.Context, chairID string, now time.Time) ([]string, error)
	// SpendSince sums usage recorded at or after since
	SpendSince(ctx context.Context, since time.Time) (Usage, error)
	// PutRegistration inserts or replaces a registered score; the caller decides the webhook secret
	PutRegistration(ctx context.Context, r Registration) error
	// GetRegistration returns ErrNotFound when the project has no score by that name
	GetRegistration(ctx context.Context, project, name string) (Registration, error)
	ListRegistrations(ctx context.Context) ([]Registration, error)
	DeleteRegistration(ctx context.Context, project, name string) error
	// CueFiredAt is when a cue last fired, zero when never
	CueFiredAt(ctx context.Context, cueRef string) (time.Time, error)
	SetCueFiredAt(ctx context.Context, cueRef string, at time.Time) error
	// CountActiveByCue counts unfinished performances a cue started
	CountActiveByCue(ctx context.Context, cueRef string) (int, error)
	// ListChairs returns every chair with its held part count, most recently seen first
	ListChairs(ctx context.Context) ([]Chair, error)
}
