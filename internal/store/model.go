// Package store defines persistence models and the transactional store contract.
package store

import (
	"errors"
	"time"
)

// Sentinel errors every Store implementation returns
var (
	ErrNotFound = errors.New("store: not found")
	// ErrConflict means a guarded update matched no row because state or epoch moved
	ErrConflict = errors.New("store: conflict")
)

// PerformanceState mirrors concertmaster.v1.PerformanceState as stored text
type PerformanceState string

// Performance states
const (
	PerformancePending   PerformanceState = "pending"
	PerformanceRunning   PerformanceState = "running"
	PerformanceHeld      PerformanceState = "held"
	PerformanceSucceeded PerformanceState = "succeeded"
	PerformanceFailed    PerformanceState = "failed"
	PerformanceCancelled PerformanceState = "cancelled"
)

// IsTerminal reports whether no further transitions are allowed
func (s PerformanceState) IsTerminal() bool {
	return s == PerformanceSucceeded || s == PerformanceFailed || s == PerformanceCancelled
}

// PartState mirrors concertmaster.v1.PartState as stored text
type PartState string

// Part states
const (
	PartQueued    PartState = "queued"
	PartLeased    PartState = "leased"
	PartRunning   PartState = "running"
	PartParked    PartState = "parked"
	PartSucceeded PartState = "succeeded"
	PartFailed    PartState = "failed"
	PartCancelled PartState = "cancelled"
)

// IsTerminal reports whether the part is finished for good
func (s PartState) IsTerminal() bool {
	return s == PartSucceeded || s == PartFailed || s == PartCancelled
}

// IsActive reports whether the part is waiting for or holding a chair
func (s PartState) IsActive() bool {
	return s == PartQueued || s == PartLeased || s == PartRunning || s == PartParked
}

// Performance is one run of a score
type Performance struct {
	ID             string
	Project        string
	ScoreName      string
	ScoreHash      string
	State          PerformanceState
	Priority       int
	CueKind        string
	IdempotencyKey string
	CreatedAt      time.Time
	StartedAt      time.Time
	EndedAt        time.Time
}

// Part is one section executed for one performance, across its attempts
type Part struct {
	Seq            int64
	ID             string
	PerformanceID  string
	Section        string
	Attempt        int
	InfraFailures  int
	MaxAttempts    int
	State          PartState
	Instrument     string
	Run            string
	Env            map[string]string
	Labels         []string
	TimeoutSeconds int64
	Priority       int
	Trigger        string
	ChairID        string
	LeaseEpoch     int64
	LeaseExpiresAt time.Time
	IsCancelWanted bool
	ExitCode       int
	FailureClass   string
	OutputTail     string
	CreatedAt      time.Time
	StartedAt      time.Time
	EndedAt        time.Time
}

// PartGuard is the state and epoch a guarded part update expects to find
type PartGuard struct {
	State      PartState
	LeaseEpoch int64
}

// QueueCursor marks a position in the queue order (priority DESC, seq ASC); zero value starts at the front
type QueueCursor struct {
	IsSet    bool
	Priority int
	Seq      int64
}

// CursorAfter returns the cursor just past p
func CursorAfter(p Part) QueueCursor {
	return QueueCursor{IsSet: true, Priority: p.Priority, Seq: p.Seq}
}

// JournalEntry is one append only record of something that happened
type JournalEntry struct {
	Seq        int64
	At         time.Time
	Actor      string
	EntityKind string
	EntityID   string
	Event      string
	Data       string
}

// Chair is a runner as last seen by the server
type Chair struct {
	ID          string
	Labels      []string
	Instruments []string
	LastSeenAt  time.Time
}

// ListFilter narrows a performance listing
type ListFilter struct {
	Project string
	Limit   int
	// BeforeID pages backwards from this id (ids sort by creation time)
	BeforeID string
}
