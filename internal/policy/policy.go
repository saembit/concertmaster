// Package policy holds the fleet wide rules admins set from the admin sector: how people log in,
// the most any sector may ask for, and the exemptions that lift those limits for one person
package policy

import (
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/saembit/concertmaster/internal/sector"
)

// Bounds on the auth policy
const (
	MinSessionTTL       = 15 * time.Minute
	MaxSessionTTL       = 7 * 24 * time.Hour
	MinPasswordLength   = 12
	DefaultPasswordMin  = 14
	DefaultFailedLogins = 5
)

var orgPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// Policy is the whole fleet policy, stored as one document
type Policy struct {
	Auth   Auth   `json:"auth"`
	Limits Limits `json:"limits"`
}

// Auth is how people log in
type Auth struct {
	// GitHubOrg is the organization a GitHub login must belong to; empty refuses GitHub logins
	GitHubOrg string `json:"github_org"`
	// RequireGitHub2FA refuses GitHub accounts without two factor authentication turned on
	RequireGitHub2FA bool `json:"require_github_2fa"`
	// SessionTTL is how long a web login lasts
	SessionTTL time.Duration `json:"session_ttl"`
	// AdminSessionTTL is how long an admin's web login lasts, at most SessionTTL
	AdminSessionTTL time.Duration `json:"admin_session_ttl"`
	// LocalLogin allows the break glass local admin accounts; they always need TOTP
	LocalLogin        bool          `json:"local_login"`
	MinPasswordLength int           `json:"min_password_length"`
	MaxFailedLogins   int           `json:"max_failed_logins"`
	LockoutDuration   time.Duration `json:"lockout_duration"`
}

// Limits are the most any sector may ask for unless its owner holds an exemption
type Limits struct {
	MaxMemory     string        `json:"max_memory"`
	MaxSessionCap time.Duration `json:"max_session_cap"`
	// MaxQuota is the highest rate of session time a sector may have
	MaxQuota sector.TimeQuota `json:"max_quota"`
	// DefaultQuota applies to sectors that set no quota of their own
	DefaultQuota sector.TimeQuota `json:"default_quota"`
}

// Default is the policy a fresh server starts with: GitHub logins off until an org is set, and
// limits that keep one student from holding a box all week
func Default() Policy {
	return Policy{
		Auth: Auth{
			RequireGitHub2FA: true, SessionTTL: 12 * time.Hour, AdminSessionTTL: time.Hour,
			LocalLogin: true, MinPasswordLength: DefaultPasswordMin, MaxFailedLogins: DefaultFailedLogins,
			LockoutDuration: 15 * time.Minute,
		},
		Limits: Limits{
			MaxMemory: "32g", MaxSessionCap: 4 * time.Hour,
			MaxQuota:     sector.TimeQuota{Hours: 20, Per: sector.PerWeek},
			DefaultQuota: sector.TimeQuota{Hours: 10, Per: sector.PerWeek},
		},
	}
}

// Validate checks every field, returning all problems joined
func (p Policy) Validate() error {
	return errors.Join(append(p.Auth.validate(), p.Limits.validate()...)...)
}

func (a Auth) validate() []error {
	var problems []error
	if a.GitHubOrg != "" && !orgPattern.MatchString(a.GitHubOrg) {
		problems = append(problems, fmt.Errorf("github_org %q is not a GitHub organization name", a.GitHubOrg))
	}
	if a.SessionTTL < MinSessionTTL || a.SessionTTL > MaxSessionTTL {
		problems = append(problems, fmt.Errorf("session_ttl must be between %s and %s", MinSessionTTL, MaxSessionTTL))
	}
	if a.AdminSessionTTL < MinSessionTTL || a.AdminSessionTTL > a.SessionTTL {
		problems = append(problems, fmt.Errorf("admin_session_ttl must be between %s and session_ttl", MinSessionTTL))
	}
	if a.MinPasswordLength < MinPasswordLength {
		problems = append(problems, fmt.Errorf("min_password_length must be at least %d", MinPasswordLength))
	}
	if a.MaxFailedLogins < 1 || a.LockoutDuration < time.Minute {
		problems = append(problems, errors.New("max_failed_logins must be at least 1 and lockout_duration at least 1m"))
	}
	return problems
}

func (l Limits) validate() []error {
	var problems []error
	if _, err := sector.ParseMemory(l.MaxMemory); err != nil {
		problems = append(problems, fmt.Errorf("max_memory: %w", err))
	}
	if l.MaxSessionCap < sector.MinSessionCap || l.MaxSessionCap > sector.MaxSessionCap {
		problems = append(problems, fmt.Errorf("max_session_cap must be between %s and %s", sector.MinSessionCap, sector.MaxSessionCap))
	}
	if err := checkQuota("max_quota", l.MaxQuota); err != nil {
		problems = append(problems, err)
	}
	if err := checkQuota("default_quota", l.DefaultQuota); err != nil {
		problems = append(problems, err)
	} else if rate(l.DefaultQuota) > rate(l.MaxQuota) {
		problems = append(problems, errors.New("default_quota cannot be more than max_quota"))
	}
	return problems
}

// checkQuota requires a real, finite quota; policy quotas are never unlimited
func checkQuota(field string, q sector.TimeQuota) error {
	if q.Window() == 0 {
		return fmt.Errorf("%s per must be day or week", field)
	}
	if q.Allowance() < time.Minute || q.Allowance() > q.Window() {
		return fmt.Errorf("%s hours must be at least a minute and at most its window", field)
	}
	return nil
}

// rate is the share of time a quota allows, so day and week quotas compare
func rate(q sector.TimeQuota) float64 {
	if q.Window() == 0 {
		return 1
	}
	return float64(q.Allowance()) / float64(q.Window())
}
