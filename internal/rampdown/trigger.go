package rampdown

import "time"

// Trigger kinds, each a reason a session has to end by some time
const (
	TriggerSessionCap = "session_cap"
	TriggerQuota      = "time_quota"
	TriggerAdmin      = "admin"
	TriggerModeSwitch = "mode_switch"
	TriggerMemory     = "memory_pressure"
	TriggerBooking    = "booking"
)

// Agent states, as cman reports them
const (
	AgentBusy    = "busy"
	AgentIdle    = "idle"
	AgentParked  = "parked"
	AgentUnknown = "unknown"
)

// Trigger is one reason a session must end, and when
type Trigger struct {
	Kind string
	At   time.Time
}

// Earliest picks the trigger that ends the session first; triggers with no time are ignored
func Earliest(triggers []Trigger) (Trigger, bool) {
	var best Trigger
	for _, t := range triggers {
		if t.At.IsZero() {
			continue
		}
		if best.At.IsZero() || t.At.Before(best.At) {
			best = t
		}
	}
	return best, !best.At.IsZero()
}

// Tighten applies a new trigger to the current deadline. Deadlines only ever move earlier, so a
// student is never told they have more time than they were already warned about; clearing a
// ramp down by hand is the only way to push one back, and that goes around this
func Tighten(current, candidate Trigger) Trigger {
	if candidate.At.IsZero() {
		return current
	}
	if current.At.IsZero() || candidate.At.Before(current.At) {
		return candidate
	}
	return current
}
