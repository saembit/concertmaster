// Package instrument defines how a chair runs one part, and the registry of instruments a chair offers.
package instrument

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Reason says how a run ended
type Reason string

// Run outcomes
const (
	ReasonOK        Reason = "ok"
	ReasonFailed    Reason = "failed"
	ReasonTimeout   Reason = "timeout"
	ReasonCancelled Reason = "cancelled"
	ReasonCrashed   Reason = "crashed"
	// ReasonRateLimited means the provider refused for quota; the part waits and does not spend an attempt
	ReasonRateLimited Reason = "rate_limited"
)

// Permission policies for agent tools, matching score.Permissions*
const (
	PermissionsReadOnly = "read_only"
	PermissionsEdit     = "edit"
	PermissionsFull     = "full"
)

// RunRequest is everything an instrument needs to run one part
type RunRequest struct {
	PartID  string
	Attempt int
	// LeaseEpoch is unique per lease of the part, for names that must not collide across reruns
	LeaseEpoch int64
	Workdir    string
	Run        string
	// Prompt is the rendered section prompt, for agent instruments
	Prompt string
	Model  string
	// Permissions is read_only, edit or full; empty means edit
	Permissions string
	Env         map[string]string
	Timeout     time.Duration
	// Sandbox runs the part in a container; only the shell instrument supports it
	Sandbox *Sandbox
}

// Usage is what one run spent, as far as the instrument can tell
type Usage struct {
	Model            string
	TokensIn         int64
	TokensOut        int64
	TokensCacheRead  int64
	TokensCacheWrite int64
	CostMicros       int64
}

// Result is what an instrument reports back
type Result struct {
	Reason   Reason
	ExitCode int
	Output   string
	Duration time.Duration
	Usage    Usage
	// RetryAfter is the provider's hint when Reason is ReasonRateLimited, zero when it gave none
	RetryAfter time.Duration
}

// Instrument runs parts. Run must return when ctx is cancelled, reporting ReasonCancelled
type Instrument interface {
	Name() string
	Run(ctx context.Context, req RunRequest) (Result, error)
}

// Registry maps instrument names to implementations
type Registry struct {
	byName map[string]Instrument
}

// NewRegistry returns a registry holding instruments
func NewRegistry(instruments ...Instrument) (*Registry, error) {
	r := &Registry{byName: map[string]Instrument{}}
	for _, inst := range instruments {
		if _, isTaken := r.byName[inst.Name()]; isTaken {
			return nil, fmt.Errorf("instrument %q registered twice", inst.Name())
		}
		r.byName[inst.Name()] = inst
	}
	return r, nil
}

// Get returns the named instrument
func (r *Registry) Get(name string) (Instrument, bool) {
	inst, isFound := r.byName[name]
	return inst, isFound
}

// Names returns registered instrument names, sorted
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.byName))
	for name := range r.byName {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
