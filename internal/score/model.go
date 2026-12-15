// Package score parses, validates and compiles score.yaml pipeline definitions.
package score

import "time"

// Defaults applied when a score leaves a field empty
const (
	DefaultTimeout     = 30 * time.Minute
	DefaultMaxAttempts = 1
	DefaultMaxLoops    = 3
	MaxMaxAttempts     = 10
	MaxMaxLoops        = 10
	MaxSections        = 64
	MaxPromptBytes     = 64 * 1024
	// DefaultSameFailure stops retries and loops once a section fails the same way this many times in a row
	DefaultSameFailure = 3
	MaxFallbacks       = 4
)

// Permission policies for agent tools
const (
	PermissionsReadOnly = "read_only"
	PermissionsEdit     = "edit"
	PermissionsFull     = "full"
	DefaultPermissions  = PermissionsEdit
)

// AgentInstruments take a prompt instead of a command
var AgentInstruments = map[string]bool{"claude-code": true, "codex": true, "openai": true}

// HarnessInstruments are agents with tools that can work in a sector's container; openai only
// answers a prompt
var HarnessInstruments = map[string]bool{"claude-code": true, "codex": true}

// Score is the YAML document as written
type Score struct {
	Name      string     `yaml:"name" json:"name"`
	Workspace *Workspace `yaml:"workspace,omitempty" json:"workspace,omitempty"`
	Budget    *Budget    `yaml:"budget,omitempty" json:"budget,omitempty"`
	Cues      []Cue      `yaml:"cues,omitempty" json:"cues,omitempty"`
	Output    *Output    `yaml:"output,omitempty" json:"output,omitempty"`
	Sections  []Section  `yaml:"sections" json:"sections"`
}

// Output delivers a succeeded performance's result
type Output struct {
	GitHubPR *GitHubPR `yaml:"github_pr,omitempty" json:"github_pr,omitempty"`
}

// GitHubPR pushes a section's checkpoint to a branch and opens a pull request for it
type GitHubPR struct {
	Repo string `yaml:"repo" json:"repo"`
	// Base is the branch the PR targets; the workspace ref when that is a branch, else main
	Base string `yaml:"base,omitempty" json:"base,omitempty"`
	// From is the section whose result goes in the PR; the last section when empty
	From string `yaml:"from,omitempty" json:"from,omitempty"`
	// Title and Body are templates over {{ .Params.name }} and {{ .Performance }}
	Title string `yaml:"title,omitempty" json:"title,omitempty"`
	Body  string `yaml:"body,omitempty" json:"body,omitempty"`
	Draft bool   `yaml:"draft,omitempty" json:"draft,omitempty"`
}

// Cue starts performances of a registered score on its own; exactly one kind is set
type Cue struct {
	// Cron is a standard five field schedule in UTC, like "0 3 * * *"
	Cron        string            `yaml:"cron,omitempty" json:"cron,omitempty"`
	Webhook     *WebhookCue       `yaml:"webhook,omitempty" json:"webhook,omitempty"`
	GitHubIssue *GitHubIssueCue   `yaml:"github_issue,omitempty" json:"github_issue,omitempty"`
	Params      map[string]string `yaml:"params,omitempty" json:"params,omitempty"`
}

// WebhookCue starts a performance on a signed POST to the score's hook URL
type WebhookCue struct{}

// GitHubIssueCue starts a performance when an issue in Repo is opened with, or given, Label
type GitHubIssueCue struct {
	Repo  string `yaml:"repo" json:"repo"`
	Label string `yaml:"label" json:"label"`
}

// Cue kinds, as recorded on the performances they start
const (
	CueCron        = "cron"
	CueWebhook     = "webhook"
	CueGitHubIssue = "github_issue"
	MaxCues        = 16
)

// Kind names which kind of cue this is
func (c Cue) Kind() string {
	switch {
	case c.Cron != "":
		return CueCron
	case c.Webhook != nil:
		return CueWebhook
	case c.GitHubIssue != nil:
		return CueGitHubIssue
	default:
		return ""
	}
}

// Budget caps what one performance may spend; crossing either cap fails it
type Budget struct {
	USD    float64 `yaml:"usd,omitempty" json:"usd,omitempty"`
	Tokens int64   `yaml:"tokens,omitempty" json:"tokens,omitempty"`
}

// Sandbox runs a shell section in a container on a chair with a container runtime
type Sandbox struct {
	Image string `yaml:"image" json:"image"`
	// Network is deny (no network, the default) or open
	Network string  `yaml:"network,omitempty" json:"network,omitempty"`
	Memory  string  `yaml:"memory,omitempty" json:"memory,omitempty"`
	CPUs    float64 `yaml:"cpus,omitempty" json:"cpus,omitempty"`
}

// SandboxLabel is the label chairs with a working container runtime advertise, and sandboxed sections require
const SandboxLabel = "docker"

// Guard tunes thrash detection for a section
type Guard struct {
	// SameFailure is how many failures in a row with the same signature end the section; 0 turns it
	// off. Left out, the default applies across loops only, so plain retries can still ride out flakes
	SameFailure *int `yaml:"same_failure,omitempty" json:"same_failure,omitempty"`
}

// Workspace names the code a performance starts from; the server fetches it into its git relay
type Workspace struct {
	Repo string `yaml:"repo" json:"repo"`
	// Ref is a branch, tag or commit; HEAD when empty
	Ref string `yaml:"ref,omitempty" json:"ref,omitempty"`
}

// DefaultWorkspaceRef is fetched when a workspace names no ref
const DefaultWorkspaceRef = "HEAD"

// Section is one stage of a score
type Section struct {
	Name        string            `yaml:"name" json:"name"`
	Instrument  string            `yaml:"instrument" json:"instrument"`
	Fallback    []string          `yaml:"fallback,omitempty" json:"fallback,omitempty"`
	Guard       *Guard            `yaml:"guard,omitempty" json:"guard,omitempty"`
	Sandbox     *Sandbox          `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	Run         string            `yaml:"run,omitempty" json:"run,omitempty"`
	Prompt      string            `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Model       string            `yaml:"model,omitempty" json:"model,omitempty"`
	Permissions string            `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Needs       []string          `yaml:"needs,omitempty" json:"needs,omitempty"`
	Chair       ChairSelector     `yaml:"chair,omitempty" json:"chair,omitempty"`
	Env         map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Timeout     string            `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	MaxAttempts int               `yaml:"max_attempts,omitempty" json:"max_attempts,omitempty"`
	OnFail      *OnFail           `yaml:"on_fail,omitempty" json:"on_fail,omitempty"`
}

// ChairSelector says which chairs may run a section
type ChairSelector struct {
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
}

// OnFail sends a failed section back to an earlier one a bounded number of times
type OnFail struct {
	Goto     string `yaml:"goto" json:"goto"`
	MaxLoops int    `yaml:"max_loops,omitempty" json:"max_loops,omitempty"`
}

// SameFailureLimit is the thrash threshold for a section, 0 meaning off, and whether the score set it
func SameFailureLimit(sec Section) (int, bool) {
	if sec.Guard == nil || sec.Guard.SameFailure == nil {
		return DefaultSameFailure, false
	}
	return *sec.Guard.SameFailure, true
}
