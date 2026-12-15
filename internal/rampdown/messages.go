package rampdown

import (
	"fmt"
	"time"
)

// describeCause says in plain words why the session is ending
func describeCause(kind string) string {
	switch kind {
	case TriggerQuota:
		return "Your time quota on this machine is almost used up"
	case TriggerSessionCap:
		return "This session has reached its time limit"
	case TriggerBooking:
		return "Someone has this machine booked"
	case TriggerMemory:
		return "This machine is running out of memory"
	}
	return "This machine is going down for maintenance"
}

// timeLeft rounds the time to the deadline to whole minutes for people to read
func timeLeft(t Trigger, now time.Time) string {
	left := t.At.Sub(now).Round(time.Minute)
	if left <= 0 {
		return "no time"
	}
	return fmt.Sprintf("%dm", int(left.Minutes()))
}

// WindDownMessage is what a working agent is told once its session reaches the wind down stage,
// by a hook or by the model gateway, ported from cman's battery message
func WindDownMessage(t Trigger, now time.Time) string {
	return fmt.Sprintf("[concertmaster] %s and the session ends in %s. Ramp down now: finish only the "+
		"edit you are in the middle of so no file is left half written, do not start new tasks, long "+
		"builds, test runs, installs or subagents, and do not commit or push unless that was already "+
		"the step in progress. Then end your turn with a short handoff: what is done, what is in "+
		"progress, and the exact next step. The workspace is saved and restored at the next login.",
		describeCause(t.Kind), timeLeft(t, now))
}

// StopReason is handed back to an agent that stopped without ever seeing the wind down message,
// so it goes back once to write its handoff
func StopReason(t Trigger) string {
	return fmt.Sprintf("[concertmaster] %s and this session is ending. Before stopping, write a short "+
		"handoff: what is done, what is in progress, and the exact next step. Do not start anything new.",
		describeCause(t.Kind))
}
