package policy

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/saembit/concertmaster/internal/sector"
)

// Exemption kinds, each lifting one limit for one person
const (
	ExemptTimeQuota  = "time_quota"
	ExemptSessionCap = "session_cap"
	ExemptMemoryCap  = "memory_cap"
	// ExemptBooking lets someone book or preempt the exclusive box outside the normal rules
	ExemptBooking = "booking"
	// ExemptMemoryPressure keeps someone's sessions out of the first wave when memory runs low
	ExemptMemoryPressure = "memory_pressure"
	maxReasonBytes       = 500
)

// ExemptionKinds lists every kind, in the order the admin app shows them
var ExemptionKinds = []string{ExemptTimeQuota, ExemptSessionCap, ExemptMemoryCap, ExemptBooking, ExemptMemoryPressure}

var loginPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// Exemption lifts one limit for one person, with a reason, until it expires or is revoked
type Exemption struct {
	ID        int64
	Login     string
	Kind      string
	Reason    string
	GrantedBy string
	CreatedAt time.Time
	// ExpiresAt zero means it never expires
	ExpiresAt time.Time
	RevokedAt time.Time
}

// IsActive reports whether the exemption applies at now
func (e Exemption) IsActive(now time.Time) bool {
	if !e.RevokedAt.IsZero() && !e.RevokedAt.After(now) {
		return false
	}
	return e.ExpiresAt.IsZero() || e.ExpiresAt.After(now)
}

// Validate checks a new exemption before it is granted
func (e Exemption) Validate(now time.Time) error {
	var problems []error
	if !loginPattern.MatchString(e.Login) {
		problems = append(problems, fmt.Errorf("login %q is not a GitHub login", e.Login))
	}
	if !isKind(e.Kind) {
		problems = append(problems, fmt.Errorf("kind must be one of %s", strings.Join(ExemptionKinds, ", ")))
	}
	if strings.TrimSpace(e.Reason) == "" || len(e.Reason) > maxReasonBytes {
		problems = append(problems, errors.New("a reason of at most 500 bytes is required"))
	}
	if e.GrantedBy == "" {
		problems = append(problems, errors.New("granted_by is required"))
	}
	if !e.ExpiresAt.IsZero() && !e.ExpiresAt.After(now) {
		problems = append(problems, errors.New("expires_at must be in the future"))
	}
	return errors.Join(problems...)
}

func isKind(kind string) bool {
	for _, k := range ExemptionKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// Has reports whether any active exemption of kind is in the list
func Has(exemptions []Exemption, kind string, now time.Time) bool {
	for _, e := range exemptions {
		if e.Kind == kind && e.IsActive(now) {
			return true
		}
	}
	return false
}

// Effective is the sector as it actually runs: its own config clamped to the policy limits, with
// the owner's active exemptions lifting the matching limits. It returns a copy
func Effective(s sector.Sector, limits Limits, exemptions []Exemption, now time.Time) sector.Sector {
	out := s
	if !Has(exemptions, ExemptMemoryCap, now) {
		capBytes, err := sector.ParseMemory(limits.MaxMemory)
		if err == nil && s.MemoryBytes() > capBytes {
			out.Memory = limits.MaxMemory
		}
	}
	if !Has(exemptions, ExemptSessionCap, now) && s.SessionCap > limits.MaxSessionCap {
		out.SessionCap = limits.MaxSessionCap
	}
	switch {
	case Has(exemptions, ExemptTimeQuota, now):
		out.TimeQuota = sector.TimeQuota{}
	case s.TimeQuota.Window() == 0:
		out.TimeQuota = limits.DefaultQuota
	case rate(s.TimeQuota) > rate(limits.MaxQuota):
		out.TimeQuota = limits.MaxQuota
	}
	return out
}
