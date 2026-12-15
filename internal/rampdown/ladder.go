// Package rampdown decides how a session winds down as its deadline nears: which stage it is in,
// which trigger sets the deadline, and what agents are told. It is pure logic with no storage, so
// the engine, chairs and the model gateway all share one answer
package rampdown

import (
	"errors"
	"fmt"
	"time"
)

// Stage is a step on the ramp down ladder, in the order a session walks it
type Stage int

// Stages, earliest first
const (
	StageNone Stage = iota
	StageWarn
	StageWindDown
	StageCheckpoint
	StageTerm
	StageKill
)

var stageNames = [...]string{"none", "warn", "wind_down", "checkpoint", "term", "kill"}

// String is the stage's stored name
func (s Stage) String() string {
	if s < StageNone || s > StageKill {
		return fmt.Sprintf("stage(%d)", int(s))
	}
	return stageNames[s]
}

// ParseStage reads a stored stage name back
func ParseStage(name string) (Stage, error) {
	for i, n := range stageNames {
		if n == name {
			return Stage(i), nil
		}
	}
	return StageNone, fmt.Errorf("unknown ramp down stage %q", name)
}

// Ladder says when each stage starts: Warn, WindDown and Checkpoint are how long before the
// deadline, Kill is how long after it. The term stage always starts at the deadline
type Ladder struct {
	Warn       time.Duration `yaml:"warn"`
	WindDown   time.Duration `yaml:"wind_down"`
	Checkpoint time.Duration `yaml:"checkpoint"`
	Kill       time.Duration `yaml:"kill"`
}

// DefaultLadder warns at T-15m, winds down at T-10m, checkpoints at T-2m and kills at T+30s
func DefaultLadder() Ladder {
	return Ladder{
		Warn:       15 * time.Minute,
		WindDown:   10 * time.Minute,
		Checkpoint: 2 * time.Minute,
		Kill:       30 * time.Second,
	}
}

// Validate checks the stages come in order and no offset is negative
func (l Ladder) Validate() error {
	if l.Checkpoint < 0 {
		return errors.New("ramp down offsets cannot be negative")
	}
	// A zero kill offset would kill at the deadline and skip the term stage entirely
	if l.Kill <= 0 {
		return errors.New("ramp down kill must be after the deadline")
	}
	if l.Warn < l.WindDown || l.WindDown < l.Checkpoint {
		return errors.New("ramp down stages must be ordered warn >= wind_down >= checkpoint")
	}
	return nil
}

// StageAt is the stage a session with this deadline is in at now. A session that starts close to
// its deadline lands straight on the matching stage; a zero deadline never ramps down
func (l Ladder) StageAt(now, deadline time.Time) Stage {
	if deadline.IsZero() {
		return StageNone
	}
	left := deadline.Sub(now)
	switch {
	case left <= -l.Kill:
		return StageKill
	case left <= 0:
		return StageTerm
	case left <= l.Checkpoint:
		return StageCheckpoint
	case left <= l.WindDown:
		return StageWindDown
	case left <= l.Warn:
		return StageWarn
	}
	return StageNone
}

// NextChangeAt is when a session in stage moves to the next one, zero once it is killed
func (l Ladder) NextChangeAt(stage Stage, deadline time.Time) time.Time {
	switch stage {
	case StageNone:
		return deadline.Add(-l.Warn)
	case StageWarn:
		return deadline.Add(-l.WindDown)
	case StageWindDown:
		return deadline.Add(-l.Checkpoint)
	case StageCheckpoint:
		return deadline
	case StageTerm:
		return deadline.Add(l.Kill)
	}
	return time.Time{}
}
