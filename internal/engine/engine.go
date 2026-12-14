// Package engine owns the performance and part lifecycles: starting, leasing, completing,
// retrying, looping, cancelling and recovering after a crash. Every change is one transaction
// that updates state and appends to the journal
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/saembit/concertmaster/internal/clock"
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/saembit/concertmaster/internal/store"
)

// Engine errors callers can match on
var (
	ErrNotFound   = errors.New("engine: not found")
	ErrStaleLease = errors.New("engine: stale lease")
	ErrTerminal   = errors.New("engine: performance already finished")
	// ErrNoWorkspace means a score asks for a workspace but no relay fetched one
	ErrNoWorkspace = errors.New("engine: score has a workspace but the server has no git relay to fetch it")
)

// Defaults for engine tuning
const (
	DefaultLeaseTTL    = 30 * time.Second
	MaxOutputTailBytes = 16 * 1024
	candidatePageSize  = 200
	maxCandidateScan   = 5000
	reapBatchLimit     = 100
)

// Actors written to the journal
const (
	ActorSystem   = "system"
	ActorChair    = "chair"
	ActorOperator = "operator"
)

// Options configures an Engine
type Options struct {
	Store    store.Store
	Clock    clock.Clock
	Logger   *slog.Logger
	LeaseTTL time.Duration
	// DailyUSD stops all leasing once the day's recorded spend (UTC) reaches it; 0 means no cap
	DailyUSD float64
	// Notify are the validated targets notifications are queued for
	Notify []notify.Target
}

// Engine runs performances over a store
type Engine struct {
	store    store.Store
	clock    clock.Clock
	log      *slog.Logger
	leaseTTL time.Duration
	queue    *broadcast
	// dailyCostMicros is DailyUSD in the micro dollars usage is recorded in
	dailyCostMicros int64
	notify          []notify.Target
}

// New returns an Engine with defaults filled in
func New(opts Options) *Engine {
	e := &Engine{
		store: opts.Store, clock: opts.Clock, log: opts.Logger, leaseTTL: opts.LeaseTTL, queue: newBroadcast(),
		dailyCostMicros: int64(max(opts.DailyUSD, 0) * 1e6), notify: opts.Notify,
	}
	if e.clock == nil {
		e.clock = clock.Real{}
	}
	if e.log == nil {
		e.log = slog.Default()
	}
	if e.leaseTTL <= 0 {
		e.leaseTTL = DefaultLeaseTTL
	}
	return e
}

// LeaseTTL is how long a lease lives without a heartbeat
func (e *Engine) LeaseTTL() time.Duration { return e.leaseTTL }

// journal appends one entry; data is encoded as JSON
func (e *Engine) journal(ctx context.Context, tx store.Tx, actor, kind, id, event string, data map[string]any) error {
	encoded := "{}"
	if len(data) > 0 {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		encoded = string(b)
	}
	err := tx.AppendJournal(ctx, store.JournalEntry{
		At: e.clock.Now(), Actor: actor, EntityKind: kind, EntityID: id, Event: event, Data: encoded,
	})
	if err != nil {
		return err
	}
	return e.enqueueNotifications(ctx, tx, kind, id, event, data)
}

func mapNotFound(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

func tail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[len(s)-limit:]
}
