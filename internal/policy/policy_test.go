package policy

import (
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/sector"
)

var now = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func mustSector(t *testing.T, yaml string) sector.Sector {
	t.Helper()
	s, err := sector.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsBadPolicies(t *testing.T) {
	cases := map[string]func(p *Policy){
		"short session ttl":    func(p *Policy) { p.Auth.SessionTTL = time.Minute },
		"admin ttl over web":   func(p *Policy) { p.Auth.AdminSessionTTL = p.Auth.SessionTTL + time.Hour },
		"short passwords":      func(p *Policy) { p.Auth.MinPasswordLength = 6 },
		"no lockout":           func(p *Policy) { p.Auth.MaxFailedLogins = 0 },
		"bad org":              func(p *Policy) { p.Auth.GitHubOrg = "not an org" },
		"bad memory":           func(p *Policy) { p.Limits.MaxMemory = "lots" },
		"cap too long":         func(p *Policy) { p.Limits.MaxSessionCap = 48 * time.Hour },
		"bad quota window":     func(p *Policy) { p.Limits.MaxQuota = sector.TimeQuota{Hours: 3, Per: "month"} },
		"default over max":     func(p *Policy) { p.Limits.DefaultQuota = sector.TimeQuota{Hours: 100, Per: sector.PerWeek} },
		"unlimited max quota":  func(p *Policy) { p.Limits.MaxQuota = sector.TimeQuota{} },
		"default quota no max": func(p *Policy) { p.Limits.DefaultQuota = sector.TimeQuota{Hours: 1, Per: "fortnight"} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			p := Default()
			change(&p)
			if err := p.Validate(); err == nil {
				t.Fatalf("%s should be invalid", name)
			}
		})
	}
}

func TestEffectiveClampsToPolicy(t *testing.T) {
	p := Default()
	p.Limits.MaxMemory = "32g"
	p.Limits.MaxSessionCap = 3 * time.Hour
	p.Limits.MaxQuota = sector.TimeQuota{Hours: 20, Per: sector.PerWeek}
	s := mustSector(t, "name: x\nowner: a\nmemory: 64g\nsession_cap: 8h\ntime_quota: {hours: 8, per: day}\n")

	got := Effective(s, p.Limits, nil, now)
	if got.Memory != "32g" || got.SessionCap != 3*time.Hour {
		t.Fatalf("memory %s cap %s", got.Memory, got.SessionCap)
	}
	// 8 hours a day is 56 a week, over the 20 a week max, so the max applies
	if got.TimeQuota != p.Limits.MaxQuota {
		t.Fatalf("quota %+v", got.TimeQuota)
	}
	// The original is untouched
	if s.Memory != "64g" {
		t.Fatal("Effective mutated its input")
	}
}

func TestEffectiveKeepsValuesUnderTheMax(t *testing.T) {
	p := Default()
	s := mustSector(t, "name: x\nowner: a\nmemory: 4g\nsession_cap: 1h\ntime_quota: {hours: 1, per: day}\n")
	got := Effective(s, p.Limits, nil, now)
	if got.Memory != "4g" || got.SessionCap != time.Hour || got.TimeQuota != s.TimeQuota {
		t.Fatalf("effective %+v", got)
	}
}

func TestEffectiveGivesUnlimitedSectorsTheDefaultQuota(t *testing.T) {
	p := Default()
	got := Effective(mustSector(t, "name: x\nowner: a\n"), p.Limits, nil, now)
	if got.TimeQuota != p.Limits.DefaultQuota {
		t.Fatalf("quota %+v, want %+v", got.TimeQuota, p.Limits.DefaultQuota)
	}
}

func TestExemptionsLiftLimits(t *testing.T) {
	p := Default()
	p.Limits.MaxMemory = "16g"
	p.Limits.MaxSessionCap = 2 * time.Hour
	s := mustSector(t, "name: x\nowner: a\nmemory: 64g\nsession_cap: 8h\n")
	exemptions := []Exemption{
		{Login: "a", Kind: ExemptTimeQuota, ExpiresAt: now.Add(time.Hour)},
		{Login: "a", Kind: ExemptSessionCap},
		{Login: "a", Kind: ExemptMemoryCap, ExpiresAt: now.Add(-time.Minute)},
		{Login: "a", Kind: ExemptMemoryCap, RevokedAt: now.Add(-time.Hour)},
	}
	got := Effective(s, p.Limits, exemptions, now)
	if got.TimeQuota != (sector.TimeQuota{}) {
		t.Fatalf("exempt quota should be unlimited, got %+v", got.TimeQuota)
	}
	if got.SessionCap != 8*time.Hour {
		t.Fatalf("exempt cap %s", got.SessionCap)
	}
	// Both memory exemptions are dead: one expired, one revoked
	if got.Memory != "16g" {
		t.Fatalf("memory %s", got.Memory)
	}
	if !Has(exemptions, ExemptSessionCap, now) || Has(exemptions, ExemptBooking, now) {
		t.Fatal("Has is wrong")
	}
}

func TestExemptionValidate(t *testing.T) {
	good := Exemption{Login: "a", Kind: ExemptBooking, Reason: "research run", GrantedBy: "admin"}
	if err := good.Validate(now); err != nil {
		t.Fatal(err)
	}
	bad := []Exemption{
		{Login: "a", Kind: "everything", Reason: "x", GrantedBy: "admin"},
		{Login: "a", Kind: ExemptBooking, GrantedBy: "admin"},
		{Login: "-x", Kind: ExemptBooking, Reason: "x", GrantedBy: "admin"},
		{Login: "a", Kind: ExemptBooking, Reason: "x", GrantedBy: "admin", ExpiresAt: now.Add(-time.Hour)},
	}
	for i, e := range bad {
		if err := e.Validate(now); err == nil {
			t.Fatalf("exemption %d should be invalid: %+v", i, e)
		}
	}
}
