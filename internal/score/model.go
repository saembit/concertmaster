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
var AgentInstruments = map[string]bool{"claude-code": true, "codex": true}

// Score is the YAML document as written
type Score struct {
	Name      string     `yaml:"name" json:"name"`
	Workspace *Workspace `yaml:"workspace,omitempty" json:"workspace,omitempty"`
	Budget    *Budget    `yaml:"budget,omitempty" json:"budget,omitempty"`
	Sections  []Section  `yaml:"sections" json:"sections"`
}

// Budget caps what one performance may spend; crossing either cap fails it
type Budget struct {
	USD    float64 `yaml:"usd,omitempty" json:"usd,omitempty"`
	Tokens int64   `yaml:"tokens,omitempty" json:"tokens,omitempty"`
}

// Guard tunes thrash detection for a section
type Guard struct {
	// SameFailure is how many failures in a row with the same signature end the section; 0 turns it off
	SameFailure int `yaml:"same_failure" json:"same_failure"`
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

// SameFailureLimit is the thrash threshold for a section, 0 meaning off
func SameFailureLimit(sec Section) int {
	if sec.Guard == nil {
		return DefaultSameFailure
	}
	return sec.Guard.SameFailure
}
