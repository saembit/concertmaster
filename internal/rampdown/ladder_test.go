package rampdown

import (
	"strings"
	"testing"
	"time"
)

var deadline = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func TestStageAtWalksTheLadder(t *testing.T) {
	ladder := DefaultLadder()
	cases := []struct {
		name   string
		before time.Duration
		want   Stage
	}{
		{"an hour out", time.Hour, StageNone},
		{"just before warn", 15*time.Minute + time.Second, StageNone},
		{"at warn", 15 * time.Minute, StageWarn},
		{"between warn and wind down", 12 * time.Minute, StageWarn},
		{"at wind down", 10 * time.Minute, StageWindDown},
		{"at checkpoint", 2 * time.Minute, StageCheckpoint},
		{"at the deadline", 0, StageTerm},
		{"just after the deadline", -29 * time.Second, StageTerm},
		{"at kill", -30 * time.Second, StageKill},
		{"long after", -time.Hour, StageKill},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ladder.StageAt(deadline.Add(-c.before), deadline)
			if got != c.want {
				t.Fatalf("StageAt %s before deadline = %s, want %s", c.before, got, c.want)
			}
		})
	}
}

func TestStageAtWithNoDeadline(t *testing.T) {
	if got := DefaultLadder().StageAt(deadline, time.Time{}); got != StageNone {
		t.Fatalf("no deadline gave %s", got)
	}
}

func TestNextChangeAt(t *testing.T) {
	ladder := DefaultLadder()
	cases := []struct {
		stage Stage
		want  time.Time
	}{
		{StageNone, deadline.Add(-15 * time.Minute)},
		{StageWarn, deadline.Add(-10 * time.Minute)},
		{StageWindDown, deadline.Add(-2 * time.Minute)},
		{StageCheckpoint, deadline},
		{StageTerm, deadline.Add(30 * time.Second)},
		{StageKill, time.Time{}},
	}
	for _, c := range cases {
		if got := ladder.NextChangeAt(c.stage, deadline); !got.Equal(c.want) {
			t.Fatalf("NextChangeAt(%s) = %v, want %v", c.stage, got, c.want)
		}
	}
}

func TestLadderValidate(t *testing.T) {
	bad := []Ladder{
		{Warn: 5 * time.Minute, WindDown: 10 * time.Minute, Checkpoint: time.Minute, Kill: time.Second},
		{Warn: 15 * time.Minute, WindDown: 10 * time.Minute, Checkpoint: 11 * time.Minute, Kill: time.Second},
		{Warn: 15 * time.Minute, WindDown: 10 * time.Minute, Checkpoint: -time.Minute, Kill: time.Second},
		{Warn: 15 * time.Minute, WindDown: 10 * time.Minute, Checkpoint: time.Minute, Kill: -time.Second},
		{Warn: 15 * time.Minute, WindDown: 10 * time.Minute, Checkpoint: time.Minute},
	}
	for i, l := range bad {
		if err := l.Validate(); err == nil {
			t.Fatalf("ladder %d should be invalid: %+v", i, l)
		}
	}
	if err := DefaultLadder().Validate(); err != nil {
		t.Fatalf("default ladder invalid: %v", err)
	}
}

func TestEarliestTriggerWins(t *testing.T) {
	triggers := []Trigger{
		{Kind: TriggerSessionCap, At: deadline.Add(time.Hour)},
		{Kind: TriggerQuota, At: deadline},
		{Kind: TriggerBooking},
		{Kind: TriggerAdmin, At: deadline.Add(2 * time.Hour)},
	}
	got, ok := Earliest(triggers)
	if !ok || got.Kind != TriggerQuota || !got.At.Equal(deadline) {
		t.Fatalf("Earliest = %+v %v", got, ok)
	}
	if _, ok := Earliest([]Trigger{{Kind: TriggerAdmin}}); ok {
		t.Fatal("zero time triggers should not count")
	}
}

func TestTightenNeverExtends(t *testing.T) {
	current := Trigger{Kind: TriggerSessionCap, At: deadline}
	later := Trigger{Kind: TriggerBooking, At: deadline.Add(time.Minute)}
	if got := Tighten(current, later); got != current {
		t.Fatalf("a later trigger moved the deadline: %+v", got)
	}
	sooner := Trigger{Kind: TriggerMemory, At: deadline.Add(-time.Minute)}
	if got := Tighten(current, sooner); got != sooner {
		t.Fatalf("a sooner trigger was ignored: %+v", got)
	}
	if got := Tighten(Trigger{}, later); got != later {
		t.Fatalf("an unset deadline should take any trigger: %+v", got)
	}
	if got := Tighten(current, Trigger{Kind: TriggerAdmin}); got != current {
		t.Fatalf("an unset trigger replaced the deadline: %+v", got)
	}
}

func TestParseStageRoundTrips(t *testing.T) {
	for s := StageNone; s <= StageKill; s++ {
		got, err := ParseStage(s.String())
		if err != nil || got != s {
			t.Fatalf("ParseStage(%q) = %s, %v", s.String(), got, err)
		}
	}
	if _, err := ParseStage("nap"); err == nil {
		t.Fatal("unknown stage parsed")
	}
}

func TestWindDownMessageNamesTheCause(t *testing.T) {
	cases := map[string]string{
		TriggerQuota:      "time quota",
		TriggerSessionCap: "session",
		TriggerBooking:    "booked",
		TriggerMemory:     "memory",
		TriggerAdmin:      "maintenance",
		TriggerModeSwitch: "maintenance",
	}
	for kind, want := range cases {
		msg := WindDownMessage(Trigger{Kind: kind, At: deadline}, deadline.Add(-10*time.Minute))
		if !strings.Contains(msg, want) {
			t.Fatalf("%s message missing %q: %s", kind, want, msg)
		}
		if !strings.Contains(msg, "10m") || !strings.Contains(msg, "handoff") {
			t.Fatalf("%s message missing time left or handoff: %s", kind, msg)
		}
	}
}

func TestStopReasonAsksForHandoff(t *testing.T) {
	msg := StopReason(Trigger{Kind: TriggerQuota, At: deadline})
	if !strings.Contains(msg, "handoff") {
		t.Fatalf("stop reason missing handoff: %s", msg)
	}
}
