// Package scheduler holds the pure placement rules that decide which chair may take which part.
package scheduler

import (
	"slices"

	"github.com/saembit/concertmaster/internal/store"
)

// ChairOffer describes what a chair can take right now
type ChairOffer struct {
	ChairID     string
	FreeSlots   int
	Labels      []string
	Instruments []string
}

// CanRun reports whether a chair with offer may run part: every required label present and one of
// its instruments installed (with quota left, since exhausted ones are kept out of the offer)
func CanRun(part store.Part, offer ChairOffer) bool {
	_, isAvailable := Choose(part, offer)
	return isAvailable
}

// Choose returns the first instrument of the part's chain the chair can run, if labels allow
func Choose(part store.Part, offer ChairOffer) (string, bool) {
	for _, label := range part.Labels {
		if !slices.Contains(offer.Labels, label) {
			return "", false
		}
	}
	for _, name := range InstrumentsOf(part) {
		if slices.Contains(offer.Instruments, name) {
			return name, true
		}
	}
	return "", false
}

// InstrumentsOf lists what a part may run with, primary first
func InstrumentsOf(part store.Part) []string {
	if len(part.Chain) > 0 {
		return part.Chain
	}
	return []string{part.Instrument}
}

// IsPrimary reports whether name is the part's first choice
func IsPrimary(part store.Part, name string) bool {
	return InstrumentsOf(part)[0] == name
}

// Pick returns up to offer.FreeSlots parts from candidates the chair can run, keeping candidate order,
// each with Instrument set to the one this chair will use. Candidates arrive ordered by priority then age
func Pick(candidates []store.Part, offer ChairOffer) []store.Part {
	if offer.FreeSlots <= 0 {
		return nil
	}
	picked := make([]store.Part, 0, offer.FreeSlots)
	for _, part := range candidates {
		chosen, isAvailable := Choose(part, offer)
		if !isAvailable {
			continue
		}
		part.Instrument = chosen
		picked = append(picked, part)
		if len(picked) == offer.FreeSlots {
			break
		}
	}
	return picked
}
