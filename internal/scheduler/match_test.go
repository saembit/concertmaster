package scheduler

import (
	"testing"

	"github.com/saembit/concertmaster/internal/store"
)

func TestPick(t *testing.T) {
	parts := []store.Part{
		{ID: "a", Instrument: "shell", Labels: []string{"gpu"}},
		{ID: "b", Instrument: "codex"},
		{ID: "c", Instrument: "shell"},
		{ID: "d", Instrument: "shell", Labels: []string{"docker"}},
		{ID: "e", Instrument: "shell"},
	}
	offer := ChairOffer{FreeSlots: 2, Labels: []string{"docker"}, Instruments: []string{"shell"}}
	got := Pick(parts, offer)
	if len(got) != 2 || got[0].ID != "c" || got[1].ID != "d" {
		t.Fatalf("picked %+v", got)
	}
	if got := Pick(parts, ChairOffer{FreeSlots: 0, Instruments: []string{"shell"}}); got != nil {
		t.Fatalf("zero slots picked %+v", got)
	}
}
