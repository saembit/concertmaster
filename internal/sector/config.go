// Package sector parses and validates sector configs. A sector is one person's (or one small
// team's) unit on a shared fleet: who owns it, the agents it runs, the container it runs them in
// and how much time and memory it gets. Its name is the project every performance it starts uses
package sector

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/saembit/concertmaster/internal/rampdown"
)

// Member roles; the owner is not listed as a member
const (
	RoleOperator = "operator"
	RoleViewer   = "viewer"
)

// Time quota windows
const (
	PerDay  = "day"
	PerWeek = "week"
)

// Defaults and bounds
const (
	DefaultSessionCap = 2 * time.Hour
	DefaultMemory     = "8g"
	MinSessionCap     = 15 * time.Minute
	MaxSessionCap     = 24 * time.Hour
)

// Sector is a parsed, validated sector config
type Sector struct {
	Name       string          `yaml:"name" json:"name"`
	Owner      string          `yaml:"owner" json:"owner"`
	Members    []Member        `yaml:"members,omitempty" json:"members,omitempty"`
	Image      string          `yaml:"image,omitempty" json:"image,omitempty"`
	Memory     string          `yaml:"memory,omitempty" json:"memory,omitempty"`
	TimeQuota  TimeQuota       `yaml:"time_quota,omitempty" json:"time_quota,omitempty"`
	SessionCap time.Duration   `yaml:"session_cap,omitempty" json:"session_cap,omitempty"`
	Ladder     rampdown.Ladder `yaml:"ladder,omitempty" json:"ladder,omitempty"`
	Agents     []Agent         `yaml:"agents,omitempty" json:"agents,omitempty"`
}

// Member is someone besides the owner with access to a sector
type Member struct {
	Login string `yaml:"login" json:"login"`
	Role  string `yaml:"role" json:"role"`
}

// TimeQuota caps how long a sector's sessions may run in total per day or week; no Per means
// unlimited
type TimeQuota struct {
	Hours float64 `yaml:"hours,omitempty" json:"hours,omitempty"`
	Per   string  `yaml:"per,omitempty" json:"per,omitempty"`
}

// Agent is one agent harness a sector's session starts, pointed at the fleet's models
type Agent struct {
	Name         string `yaml:"name" json:"name"`
	Instrument   string `yaml:"instrument" json:"instrument"`
	Model        string `yaml:"model,omitempty" json:"model,omitempty"`
	LoRA         string `yaml:"lora,omitempty" json:"lora,omitempty"`
	Permissions  string `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Instructions string `yaml:"instructions,omitempty" json:"instructions,omitempty"`
}

// ValidationError lists every problem found in a sector, not just the first
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "sector invalid: " + strings.Join(e.Problems, "; ")
}

// IsValidationError reports whether err came from sector validation
func IsValidationError(err error) bool {
	var v *ValidationError
	return errors.As(err, &v)
}

// Parse decodes YAML strictly, applies defaults and validates the result
func Parse(source []byte) (Sector, error) {
	var s Sector
	decoder := yaml.NewDecoder(bytes.NewReader(source))
	decoder.KnownFields(true)
	if err := decoder.Decode(&s); err != nil {
		return Sector{}, &ValidationError{Problems: []string{"yaml: " + err.Error()}}
	}
	applyDefaults(&s)
	if problems := validate(s); len(problems) > 0 {
		return Sector{}, &ValidationError{Problems: problems}
	}
	return s, nil
}

func applyDefaults(s *Sector) {
	if s.SessionCap == 0 {
		s.SessionCap = DefaultSessionCap
	}
	if s.Memory == "" {
		s.Memory = DefaultMemory
	}
	if s.Ladder == (rampdown.Ladder{}) {
		s.Ladder = rampdown.DefaultLadder()
	}
	for i := range s.Agents {
		if s.Agents[i].Permissions == "" {
			s.Agents[i].Permissions = defaultPermissions
		}
	}
}

// Hash fingerprints the parsed config, so reformatting the YAML does not count as a change
func (s Sector) Hash() string {
	// Marshalling a struct of plain fields cannot fail
	data, _ := json.Marshal(s)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// MemoryBytes is the memory cap in bytes; validation guarantees it parses
func (s Sector) MemoryBytes() int64 {
	n, _ := ParseMemory(s.Memory)
	return n
}

// Window is how long the quota period lasts, zero for unlimited
func (q TimeQuota) Window() time.Duration {
	switch q.Per {
	case PerDay:
		return 24 * time.Hour
	case PerWeek:
		return 7 * 24 * time.Hour
	}
	return 0
}

// Allowance is how much session time the quota grants per window, zero for unlimited
func (q TimeQuota) Allowance() time.Duration {
	if q.Per == "" {
		return 0
	}
	return time.Duration(q.Hours * float64(time.Hour))
}

// ServedModel is the model name to ask the model server for; a LoRA adapter is served under its
// own name, so it wins over the base model
func (a Agent) ServedModel() string {
	if a.LoRA != "" {
		return a.LoRA
	}
	return a.Model
}

// CanView reports whether login may see the sector; logins are case insensitive like GitHub's
func (s Sector) CanView(login string) bool {
	return s.role(login) != ""
}

// CanOperate reports whether login may start, stop and change the sector's work
func (s Sector) CanOperate(login string) bool {
	role := s.role(login)
	return role == "owner" || role == RoleOperator
}

func (s Sector) role(login string) string {
	if strings.EqualFold(login, s.Owner) {
		return "owner"
	}
	for _, m := range s.Members {
		if strings.EqualFold(login, m.Login) {
			return m.Role
		}
	}
	return ""
}
