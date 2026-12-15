package sector

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/saembit/concertmaster/internal/score"
)

const defaultPermissions = score.PermissionsEdit

var (
	namePattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
	loginPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	imagePattern = regexp.MustCompile(`^[a-z0-9][a-zA-Z0-9._/:@-]{0,254}$`)
	modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,127}$`)
	memPattern   = regexp.MustCompile(`^([1-9][0-9]{0,6})([kmg]?)$`)
)

var permissions = map[string]bool{
	score.PermissionsReadOnly: true,
	score.PermissionsEdit:     true,
	score.PermissionsFull:     true,
}

// ParseMemory reads a size like 512m or 16g into bytes
func ParseMemory(s string) (int64, error) {
	m := memPattern.FindStringSubmatch(strings.ToLower(s))
	if m == nil {
		return 0, fmt.Errorf("memory %q must look like 512m or 16g", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, err
	}
	shift := map[string]uint{"": 0, "k": 10, "m": 20, "g": 30}[m[2]]
	return n << shift, nil
}

func validate(s Sector) []string {
	var problems []string
	problems = append(problems, validateIdentity(s)...)
	problems = append(problems, validateLimits(s)...)
	problems = append(problems, validateAgents(s.Agents)...)
	return problems
}

func validateIdentity(s Sector) []string {
	var problems []string
	if !namePattern.MatchString(s.Name) {
		problems = append(problems, fmt.Sprintf("name %q must be lowercase letters, digits, - or _", s.Name))
	}
	if !loginPattern.MatchString(s.Owner) {
		problems = append(problems, fmt.Sprintf("owner %q is not a GitHub login", s.Owner))
	}
	// Map of logins already listed, owner included
	seen := map[string]bool{strings.ToLower(s.Owner): true}
	for _, m := range s.Members {
		key := strings.ToLower(m.Login)
		switch {
		case !loginPattern.MatchString(m.Login):
			problems = append(problems, fmt.Sprintf("member %q is not a GitHub login", m.Login))
		case seen[key]:
			problems = append(problems, fmt.Sprintf("member %q is listed twice or is the owner", m.Login))
		case m.Role != RoleOperator && m.Role != RoleViewer:
			problems = append(problems, fmt.Sprintf("member %q role must be operator or viewer", m.Login))
		}
		seen[key] = true
	}
	if s.Image != "" && !imagePattern.MatchString(s.Image) {
		problems = append(problems, fmt.Sprintf("image %q is not a container image reference", s.Image))
	}
	return problems
}

func validateLimits(s Sector) []string {
	var problems []string
	if _, err := ParseMemory(s.Memory); err != nil {
		problems = append(problems, err.Error())
	}
	if s.SessionCap < MinSessionCap || s.SessionCap > MaxSessionCap {
		problems = append(problems, fmt.Sprintf("session_cap must be between %s and %s", MinSessionCap, MaxSessionCap))
	}
	if err := s.Ladder.Validate(); err != nil {
		problems = append(problems, err.Error())
	} else if s.SessionCap <= s.Ladder.Warn {
		problems = append(problems, "session_cap must be longer than the ladder's warn offset")
	}
	return append(problems, validateQuota(s.TimeQuota)...)
}

// validateQuota compares hours as floats before converting, so a huge value cannot overflow into
// a negative allowance, and refuses an allowance too small to count, which would silently mean
// no quota at all
func validateQuota(q TimeQuota) []string {
	switch {
	case q.Per == "" && q.Hours == 0:
		return nil
	case q.Per != PerDay && q.Per != PerWeek:
		return []string{"time_quota per must be day or week"}
	case math.IsNaN(q.Hours) || math.IsInf(q.Hours, 0) || q.Hours <= 0:
		return []string{"time_quota hours must be a positive number"}
	case q.Hours > q.Window().Hours():
		return []string{"time_quota hours cannot exceed its window"}
	case q.Allowance() < time.Minute:
		return []string{"time_quota must allow at least a minute"}
	}
	return nil
}

func validateAgents(agents []Agent) []string {
	var problems []string
	seen := map[string]bool{}
	for _, a := range agents {
		where := fmt.Sprintf("agent %q", a.Name)
		if !namePattern.MatchString(a.Name) {
			problems = append(problems, where+": name must be lowercase letters, digits, - or _")
		}
		if seen[a.Name] {
			problems = append(problems, where+": listed twice")
		}
		seen[a.Name] = true
		if !score.HarnessInstruments[a.Instrument] {
			problems = append(problems, fmt.Sprintf("%s: instrument %q is not an agent harness", where, a.Instrument))
		}
		if !permissions[a.Permissions] {
			problems = append(problems, where+": permissions must be read_only, edit or full")
		}
		if a.Model != "" && !modelPattern.MatchString(a.Model) {
			problems = append(problems, fmt.Sprintf("%s: model %q is not a model name", where, a.Model))
		}
		if a.LoRA != "" && !modelPattern.MatchString(a.LoRA) {
			problems = append(problems, fmt.Sprintf("%s: lora %q is not an adapter name", where, a.LoRA))
		}
	}
	return problems
}
