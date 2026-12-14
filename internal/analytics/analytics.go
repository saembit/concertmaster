// Package analytics turns recorded runs and performances into the numbers the review surfaces show:
// cost, tokens, pass rates, durations and failures, grouped by whatever the caller asks
package analytics

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/saembit/concertmaster/internal/store"
)

// Dimensions a report can group runs by
const (
	BySection    = "section"
	ByInstrument = "instrument"
	ByModel      = "model"
	ByProject    = "project"
	ByChair      = "chair"
	ByScore      = "score"
	ByDay        = "day"
)

// Dimensions lists every grouping, for help text and validation
var Dimensions = []string{BySection, ByInstrument, ByModel, ByProject, ByChair, ByScore, ByDay}

// ErrDimension is a grouping that is not one of Dimensions
var ErrDimension = errors.New("unknown grouping")

// Group is the runs that share one value of the grouping
type Group struct {
	Key    string
	Runs   int
	OK     int
	Failed int
	Usage  store.Usage
	// DurationP50 and DurationP95 are over every run in the group
	DurationP50 time.Duration
	DurationP95 time.Duration
}

// PassRate is the share of judged runs that ended ok: runs cancelled, interrupted or rate limited
// say nothing of the work, so they count in neither OK nor Failed. 0 with nothing judged
func (g Group) PassRate() float64 {
	if g.OK+g.Failed == 0 {
		return 0
	}
	return float64(g.OK) / float64(g.OK+g.Failed)
}

// Failure counts runs that ended in one failure class, with the newest as an example to open
type Failure struct {
	Class              string
	Count              int
	ExamplePart        string
	ExamplePerformance string
}

// Performances counts performances by how they ended
type Performances struct {
	Started   int
	Succeeded int
	Failed    int
	Cancelled int
	Active    int
	// PullRequests counts outputs delivered as a pull request
	PullRequests int
	// CostPerSuccessMicros is what the performances that succeeded in the window spent, on average
	CostPerSuccessMicros int64
}

// MaxRows caps the runs and the performances one report reads; past it the oldest are left out
const MaxRows = 200_000

// Report is everything one stats call answers
type Report struct {
	Since time.Time
	By    string
	// IsTruncated means the window held more than MaxRows and its oldest rows were left out
	IsTruncated  bool
	Totals       Group
	Groups       []Group
	Failures     []Failure
	Performances Performances
}

// Build aggregates runs and performances from one window, grouping runs by the given dimension
func Build(since time.Time, by string, runs []store.Run, perfs []store.Performance) (Report, error) {
	if !slices.Contains(Dimensions, by) {
		return Report{}, fmt.Errorf("%w %q: want one of %v", ErrDimension, by, Dimensions)
	}
	report := Report{Since: since, By: by, Totals: summarize("all", runs), Failures: failures(runs)}
	report.Groups = groups(by, runs)
	report.Performances = performances(perfs, runs)
	return report, nil
}

func groups(by string, runs []store.Run) []Group {
	byKey := map[string][]store.Run{}
	for _, r := range runs {
		key := keyOf(by, r)
		byKey[key] = append(byKey[key], r)
	}
	out := make([]Group, 0, len(byKey))
	for key, members := range byKey {
		out = append(out, summarize(key, members))
	}
	// Days read in order; everything else leads with what cost the most
	slices.SortFunc(out, func(a, b Group) int {
		if by == ByDay {
			return cmp.Compare(a.Key, b.Key)
		}
		return cmp.Or(cmp.Compare(b.Usage.CostMicros, a.Usage.CostMicros), cmp.Compare(b.Runs, a.Runs), cmp.Compare(a.Key, b.Key))
	})
	return out
}

func keyOf(by string, r store.Run) string {
	key := map[string]string{
		BySection: r.Section, ByInstrument: r.Instrument, ByModel: r.Usage.Model, ByProject: r.Project,
		ByChair: r.ChairID, ByScore: r.ScoreName, ByDay: r.At.UTC().Format(time.DateOnly),
	}[by]
	if key == "" {
		return "-"
	}
	return key
}

func summarize(key string, runs []store.Run) Group {
	g := Group{Key: key, Runs: len(runs)}
	durations := make([]time.Duration, 0, len(runs))
	for _, r := range runs {
		g.Usage = g.Usage.Add(r.Usage)
		durations = append(durations, time.Duration(r.DurationMs)*time.Millisecond)
		switch {
		case r.ExitReason == "ok":
			g.OK++
		case isFailure(r):
			g.Failed++
		}
	}
	slices.Sort(durations)
	g.DurationP50, g.DurationP95 = percentile(durations, 50), percentile(durations, 95)
	return g
}

// isFailure leaves out runs that ended by cancel, by the chair stopping or by a provider's rate limit,
// which say nothing of the work
func isFailure(r store.Run) bool {
	switch r.ExitReason {
	case "ok", "cancelled", "interrupted", "rate_limited":
		return false
	default:
		return true
	}
}

// percentile reads the nearest rank from sorted durations
func percentile(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := (p*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}

func failures(runs []store.Run) []Failure {
	byClass := map[string]*Failure{}
	for _, r := range runs {
		if !isFailure(r) {
			continue
		}
		class := cmp.Or(r.FailureClass, r.ExitReason)
		f, isSeen := byClass[class]
		if !isSeen {
			f = &Failure{Class: class}
			byClass[class] = f
		}
		// Runs come oldest first, so the last one seen is the newest example
		f.Count++
		f.ExamplePart, f.ExamplePerformance = r.PartID, r.PerformanceID
	}
	out := make([]Failure, 0, len(byClass))
	for _, f := range byClass {
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b Failure) int { return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Class, b.Class)) })
	return out
}

func performances(perfs []store.Performance, runs []store.Run) Performances {
	var out Performances
	succeeded := map[string]bool{}
	for _, p := range perfs {
		out.Started++
		switch p.State {
		case store.PerformanceSucceeded:
			out.Succeeded++
			succeeded[p.ID] = true
		case store.PerformanceFailed:
			out.Failed++
		case store.PerformanceCancelled:
			out.Cancelled++
		default:
			out.Active++
		}
		if p.Output.State == store.OutputDone {
			out.PullRequests++
		}
	}
	var spentMicros int64
	for _, r := range runs {
		if succeeded[r.PerformanceID] {
			spentMicros += r.Usage.CostMicros
		}
	}
	if out.Succeeded > 0 {
		out.CostPerSuccessMicros = spentMicros / int64(out.Succeeded)
	}
	return out
}
