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
	ID        string
	Project   string
	ScoreName string
	ScoreHash string
	State     PerformanceState
	Priority  int
	CueKind   string
	// CueRef names the cue that started it, like proj/score#0; empty when started by hand
	CueRef string
	// Output is what happened to the score's output (a pull request) after it succeeded
	Output         Output
	IdempotencyKey string
	// Params fill {{ .Params.name }} in section prompts
	Params map[string]string
	// Workspace upstream and the relay commit it resolved to; all empty for an empty workspace
	WorkspaceRepo string
	WorkspaceRef  string
	BaseSHA       string
	CreatedAt     time.Time
	StartedAt     time.Time
	EndedAt       time.Time
}

// Usage is what instrument runs spent; on a part it is the sum over every attempt
type Usage struct {
	Model            string
	TokensIn         int64
	TokensOut        int64
	TokensCacheRead  int64
	TokensCacheWrite int64
	CostMicros       int64
}

// Add returns the sum of u and other, keeping the latest model name seen
func (u Usage) Add(other Usage) Usage {
	model := u.Model
	if other.Model != "" {
		model = other.Model
	}
	return Usage{
		Model: model, TokensIn: u.TokensIn + other.TokensIn, TokensOut: u.TokensOut + other.TokensOut,
		TokensCacheRead:  u.TokensCacheRead + other.TokensCacheRead,
		TokensCacheWrite: u.TokensCacheWrite + other.TokensCacheWrite,
		CostMicros:       u.CostMicros + other.CostMicros,
	}
}

// IsZero reports whether nothing was spent or reported
func (u Usage) IsZero() bool {
	return u == Usage{}
}

// UsageEvent is one instrument run's spend, append only
type UsageEvent struct {
	At            time.Time
	PerformanceID string
	PartID        string
	Section       string
	Attempt       int
	Instrument    string
	ChairID       string
	ExitReason    string
	DurationMs    int64
	Usage         Usage
}

// Diff is the unified diff one attempt of a part left in its workdir
type Diff struct {
	PartID      string
	Attempt     int
	Content     string
	SizeBytes   int64
	IsTruncated bool
	CreatedAt   time.Time
}

// Part is one section executed for one performance, across its attempts
type Part struct {
	Seq           int64
	ID            string
	PerformanceID string
	Section       string
	Attempt       int
	InfraFailures int
	MaxAttempts   int
	State         PartState
	Instrument    string
	Run           string
	Prompt        string
	Model         string
	Permissions   string
	// Feedback carries the output of the failure that caused this attempt, for the prompt
	Feedback       string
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
	// NotBefore holds a queued part back until then, after a rate limit
	NotBefore time.Time
	// RateLimits counts quota waits, which have their own budget
	RateLimits int
	HasDiff    bool
	Usage      Usage
	// Checkpoint is the relay commit the part left; BaseSHA the one it started from
	Checkpoint string
	BaseSHA    string
	// Chain lists every instrument the part may use, primary first, when the section has fallbacks;
	// Instrument holds the one it was last leased with
	Chain []string
	// FailureSig fingerprints the latest failure; SigRepeats counts how many failures in a row shared it
	FailureSig string
	SigRepeats int
	// Sandbox runs the part in a container; nil runs it on the chair
	Sandbox   *Sandbox
	CreatedAt time.Time
	StartedAt time.Time
	EndedAt   time.Time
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
	// Running is how many parts it holds, filled by ListChairs
	Running int
}

// ListFilter narrows a performance listing
type ListFilter struct {
	Project string
	Limit   int
	// BeforeID pages backwards from this id (ids sort by creation time)
	BeforeID string
}

// Sandbox is the container a part runs in
type Sandbox struct {
	Image   string  `json:"image"`
	Network string  `json:"network"`
	Memory  string  `json:"memory,omitempty"`
	CPUs    float64 `json:"cpus,omitempty"`
}

// Registration is a score stored on the server under a project, so its cues can start it
type Registration struct {
	Project       string
	Name          string
	ScoreHash     string
	Source        string
	WebhookSecret string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Output states
const (
	OutputPending = "pending"
	OutputDone    = "done"
	OutputFailed  = "failed"
)

// Output tracks delivering a succeeded performance's result, like opening a pull request
type Output struct {
	// State is empty when the score has no output
	State    string
	URL      string
	Error    string
	Attempts int
	// NextAt holds a retry back until then
	NextAt time.Time
}

// Run is one recorded instrument run joined with what analytics groups it by
type Run struct {
	UsageEvent
	Project      string
	ScoreName    string
	FailureClass string
}

// OutboxMessage is one notification waiting to go, or gone, to a target
type OutboxMessage struct {
	ID            int64
	Target        string
	Event         string
	Payload       string
	DedupeKey     string
	Attempts      int
	NextAttemptAt time.Time
	LastError     string
	CreatedAt     time.Time
	DeliveredAt   time.Time
	DeadAt        time.Time
}
