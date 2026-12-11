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

// CanRun reports whether a chair with offer may run part: every required label present and the instrument installed
func CanRun(part store.Part, offer ChairOffer) bool {
	if !slices.Contains(offer.Instruments, part.Instrument) {
		return false
	}
	for _, label := range part.Labels {
		if !slices.Contains(offer.Labels, label) {
			return false
		}
	}
	return true
}

// Pick returns up to offer.FreeSlots parts from candidates the chair can run, keeping candidate order.
// Candidates arrive already ordered by priority then age
func Pick(candidates []store.Part, offer ChairOffer) []store.Part {
	if offer.FreeSlots <= 0 {
		return nil
	}
	picked := make([]store.Part, 0, offer.FreeSlots)
	for _, part := range candidates {
		if !CanRun(part, offer) {
			continue
		}
		picked = append(picked, part)
		if len(picked) == offer.FreeSlots {
			break
		}
	}
	return picked
}
