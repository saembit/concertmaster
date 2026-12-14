// Package notify tells people what happened: performances ending, pull requests opening, guards
// tripping and a daily digest, sent to Discord or any webhook
package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"time"
)

// Events a target can subscribe to
const (
	EventSucceeded    = "performance.succeeded"
	EventFailed       = "performance.failed"
	EventCancelled    = "performance.cancelled"
	EventOutputDone   = "output.done"
	EventOutputFailed = "output.failed"
	EventGuardTripped = "guard.tripped"
	EventDigest       = "digest"
)

// Events lists every event a target may name
var Events = []string{EventSucceeded, EventFailed, EventCancelled, EventOutputDone, EventOutputFailed, EventGuardTripped}

// DefaultEvents is what a target gets when it names none: things that need a person
var DefaultEvents = []string{EventFailed, EventOutputDone, EventOutputFailed, EventGuardTripped}

// Target is one place notifications go, from the notify block of the server config
type Target struct {
	Name    string         `yaml:"name"`
	Discord *DiscordConfig `yaml:"discord,omitempty"`
	Webhook *WebhookConfig `yaml:"webhook,omitempty"`
	Events  []string       `yaml:"events,omitempty"`
	// DigestAt sends a summary of the last 24 hours every day at this UTC time, like "09:00"
	DigestAt string `yaml:"digest_at,omitempty"`
}

// DiscordConfig is a Discord channel webhook
type DiscordConfig struct {
	URL string `yaml:"url"`
}

// WebhookConfig is any HTTPS endpoint taking JSON; with a secret each call is signed like cue webhooks
type WebhookConfig struct {
	URL    string `yaml:"url"`
	Secret string `yaml:"secret,omitempty"`
}

// Wants reports whether the target subscribes to event
func (t Target) Wants(event string) bool {
	if event == EventDigest {
		return t.DigestAt != ""
	}
	if len(t.Events) == 0 {
		return slices.Contains(DefaultEvents, event)
	}
	return slices.Contains(t.Events, event)
}

// DigestTime is when today's digest is due, for a target with DigestAt
func (t Target) DigestTime(now time.Time) (time.Time, bool) {
	at, err := time.Parse("15:04", t.DigestAt)
	if t.DigestAt == "" || err != nil {
		return time.Time{}, false
	}
	day := now.UTC()
	return time.Date(day.Year(), day.Month(), day.Day(), at.Hour(), at.Minute(), 0, 0, time.UTC), true
}

var targetNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// Validate checks every target and that names are unique
func Validate(targets []Target) error {
	seen := map[string]bool{}
	var problems []error
	for i, t := range targets {
		if seen[t.Name] {
			problems = append(problems, fmt.Errorf("notify[%d]: name %q used twice", i, t.Name))
		}
		seen[t.Name] = true
		if err := t.validate(); err != nil {
			problems = append(problems, fmt.Errorf("notify[%d] %q: %w", i, t.Name, err))
		}
	}
	return errors.Join(problems...)
}

func (t Target) validate() error {
	if !targetNamePattern.MatchString(t.Name) {
		return fmt.Errorf("name must match %s", targetNamePattern)
	}
	if (t.Discord == nil) == (t.Webhook == nil) {
		return errors.New("set exactly one of discord or webhook")
	}
	for _, e := range t.Events {
		if !slices.Contains(Events, e) {
			return fmt.Errorf("unknown event %q, want one of %v", e, Events)
		}
	}
	if _, isSet := t.DigestTime(time.Now()); t.DigestAt != "" && !isSet {
		return fmt.Errorf("digest_at %q must look like 09:00 (UTC)", t.DigestAt)
	}
	if t.Discord != nil {
		return checkDiscordURL(t.Discord.URL)
	}
	return checkHTTPS(t.Webhook.URL)
}

func checkHTTPS(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("url must be https, got %q", raw)
	}
	return nil
}

func checkDiscordURL(raw string) error {
	u, err := url.Parse(raw)
	isDiscord := err == nil && u.Scheme == "https" && (u.Host == "discord.com" || u.Host == "discordapp.com")
	if !isDiscord || !regexp.MustCompile(`^/api/webhooks/\d+/[\w-]+$`).MatchString(u.Path) {
		return errors.New("discord url must be a channel webhook like https://discord.com/api/webhooks/<id>/<token>")
	}
	return nil
}

// Message is one notification, kept in the outbox as JSON until it is delivered
type Message struct {
	Event string    `json:"event"`
	At    time.Time `json:"at"`
	// Performance is set for every event but digest
	Performance *Performance `json:"performance,omitempty"`
	// Detail says what went wrong, or which section a guard stopped
	Detail string  `json:"detail,omitempty"`
	Digest *Digest `json:"digest,omitempty"`
}

// Performance is what a message says about the run it is about
type Performance struct {
	ID         string `json:"id"`
	Project    string `json:"project"`
	Score      string `json:"score"`
	State      string `json:"state"`
	CostMicros int64  `json:"cost_micros"`
	// PullRequestURL is set once a github_pr output is delivered
	PullRequestURL string `json:"pull_request_url,omitempty"`
}

// Digest sums up the last day
type Digest struct {
	Since        time.Time `json:"since"`
	Started      int       `json:"started"`
	Succeeded    int       `json:"succeeded"`
	Failed       int       `json:"failed"`
	PullRequests int       `json:"pull_requests"`
	CostMicros   int64     `json:"cost_micros"`
	// TopFailure is the most common failure class, empty without failures
	TopFailure      string `json:"top_failure,omitempty"`
	TopFailureCount int    `json:"top_failure_count,omitempty"`
}

// Sender delivers a message to one target
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// ErrRetryLater means the target refused for now, like a rate limit; RetryAfter says how long when known
type ErrRetryLater struct {
	RetryAfter time.Duration
	Reason     string
}

func (e *ErrRetryLater) Error() string {
	return "retry later: " + e.Reason
}
