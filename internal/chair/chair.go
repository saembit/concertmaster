// Package chair is the worker agent: it leases parts from the server, runs them with local
// instruments, heartbeats while they run and reports results back
package chair

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/instrument"
)

// Defaults for the lease loop
const (
	DefaultSlots        = 2
	DefaultPollInterval = 2 * time.Second
	// DefaultLeaseWait is how long a lease call may wait on the server for work, and also the most a chair
	// asks for: it must stay well under the client's 30s timeout, or a part leased at the deadline is lost
	DefaultLeaseWait = 20 * time.Second
	maxPollBackoff   = 30 * time.Second
)

// Options configures a Chair
type Options struct {
	ID           string
	Client       cmv1connect.ChairServiceClient
	Instruments  *instrument.Registry
	Labels       []string
	Slots        int
	WorkRoot     string
	PollInterval time.Duration
	// LeaseWait is the long poll each lease call asks for; negative turns long polling off
	LeaseWait time.Duration
	// CaptureDiffs records what each part changed in its workdir, using git
	CaptureDiffs bool
	MaxDiffBytes int
	Logger       *slog.Logger
	// RelayURL, RelayToken and CACert let the chair fetch and push workspaces on the server's git relay
	RelayURL   string
	RelayToken string
	CACert     string
}

// Chair runs parts on this machine
type Chair struct {
	opts    Options
	snap    *snapshotter
	ws      *workspaces
	mu      sync.Mutex
	running int
	wg      sync.WaitGroup
	// slotFreed gets a value whenever a running part ends, so a full chair asks again right away
	slotFreed chan struct{}
}

// New validates options and returns a Chair
func New(opts Options) (*Chair, error) {
	if opts.ID == "" || opts.Client == nil || opts.Instruments == nil || opts.WorkRoot == "" {
		return nil, errors.New("chair: id, client, instruments and work root are required")
	}
	if opts.Slots <= 0 {
		opts.Slots = DefaultSlots
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultPollInterval
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.LeaseWait == 0 {
		opts.LeaseWait = DefaultLeaseWait
	}
	if opts.LeaseWait > DefaultLeaseWait {
		opts.Logger.Warn("lease wait capped", "asked", opts.LeaseWait, "using", DefaultLeaseWait)
		opts.LeaseWait = DefaultLeaseWait
	}
	if err := os.MkdirAll(opts.WorkRoot, 0o750); err != nil {
		return nil, fmt.Errorf("chair: create work root: %w", err)
	}
	c := &Chair{opts: opts, slotFreed: make(chan struct{}, 1)}
	if opts.CaptureDiffs {
		snap, err := newSnapshotter(opts.WorkRoot, opts.MaxDiffBytes)
		if err != nil {
			opts.Logger.Warn("diff capture off", "err", err)
		}
		c.snap = snap
	}
	if opts.CACert != "" {
		// Git runs from cache and worktree dirs, so a relative path would point somewhere else
		abs, err := filepath.Abs(opts.CACert)
		if err != nil {
			return nil, fmt.Errorf("chair: CA certificate path: %w", err)
		}
		opts.CACert = abs
	}
	if opts.RelayURL != "" {
		ws, err := newWorkspaces(opts.WorkRoot, opts.RelayURL, opts.RelayToken, opts.CACert, opts.ID, opts.MaxDiffBytes)
		if err != nil {
			opts.Logger.Warn("workspaces off, parts with one will fail", "err", err)
		}
		c.ws = ws
		if ws != nil {
			if err := ws.sweep(); err != nil {
				opts.Logger.Warn("could not clear old worktrees", "err", err)
			}
		}
	}
	return c, nil
}

// Run leases and runs parts until ctx ends, then interrupts running parts and waits for their reports
func (c *Chair) Run(ctx context.Context) error {
	log := c.opts.Logger.With("chair", c.opts.ID)
	log.Info("chair started", "slots", c.opts.Slots, "labels", c.opts.Labels, "instruments", c.opts.Instruments.Names())
	delay := c.opts.PollInterval
	for {
		if c.freeSlots() <= 0 {
			c.waitForSlot(ctx)
		}
		asked := time.Now()
		gotWork, err := c.leaseOnce(ctx)
		switch {
		case ctx.Err() != nil:
			c.wg.Wait()
			log.Info("chair stopped")
			return nil
		case err != nil:
			log.Warn("lease failed", "err", err, "retry_in", delay)
			delay = min(delay*2, maxPollBackoff)
		case gotWork:
			delay = c.opts.PollInterval
			continue
		case c.opts.LeaseWait > 0 && time.Since(asked) >= c.opts.LeaseWait/2:
			// The server held the call, so ask again right away
			delay = c.opts.PollInterval
			continue
		default:
			delay = c.opts.PollInterval
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
}

// waitForSlot blocks until a running part ends or the chair stops
func (c *Chair) waitForSlot(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-c.slotFreed:
	}
}

func (c *Chair) freeSlots() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts.Slots - c.running
}

func (c *Chair) adjustRunning(delta int) {
	c.mu.Lock()
	c.running += delta
	c.mu.Unlock()
	if delta < 0 {
		select {
		case c.slotFreed <- struct{}{}:
		default:
		}
	}
}

// workdirFor returns the per performance scratch dir; sections of one performance on this chair share it
func (c *Chair) workdirFor(performanceID string) (string, error) {
	dir := filepath.Join(c.opts.WorkRoot, filepath.Base(performanceID))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("create workdir: %w", err)
	}
	return dir, nil
}
