package notify

import (
	"fmt"
	"strings"
)

// Summary is a message as a title and a few short lines, shared by the senders that show text
func Summary(m Message) (string, []string) {
	if m.Digest != nil {
		return digestSummary(*m.Digest)
	}
	p := m.Performance
	if p == nil {
		return m.Event, nil
	}
	name := fmt.Sprintf("%s/%s", p.Project, p.Score)
	titles := map[string]string{
		EventSucceeded: "✅ " + name + " succeeded", EventFailed: "❌ " + name + " failed",
		EventCancelled: "⏹ " + name + " cancelled", EventOutputDone: "🔀 " + name + " opened a pull request",
		EventOutputFailed: "⚠️ " + name + " could not open its pull request", EventGuardTripped: "🛑 " + name + " stopped repeating a failure",
	}
	title, isKnown := titles[m.Event]
	if !isKnown {
		title = name + " " + m.Event
	}
	lines := []string{"performance `" + p.ID + "`"}
	if p.PullRequestURL != "" {
		lines = append(lines, p.PullRequestURL)
	}
	if m.Detail != "" {
		lines = append(lines, clip(m.Detail, 300))
	}
	if p.CostMicros > 0 {
		lines = append(lines, fmt.Sprintf("spent $%.2f", float64(p.CostMicros)/1e6))
	}
	return title, lines
}

func digestSummary(d Digest) (string, []string) {
	lines := []string{
		fmt.Sprintf("%d started · %d succeeded · %d failed", d.Started, d.Succeeded, d.Failed),
		fmt.Sprintf("%d pull requests · $%.2f spent", d.PullRequests, float64(d.CostMicros)/1e6),
	}
	if d.TopFailure != "" {
		lines = append(lines, fmt.Sprintf("top failure: %s (%d)", d.TopFailure, d.TopFailureCount))
	}
	return "📋 Last 24 hours", lines
}

func clip(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}
