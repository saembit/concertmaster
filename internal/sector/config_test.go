package sector

import (
	"strings"
	"testing"
	"time"

	"github.com/saembit/concertmaster/internal/rampdown"
)

const fullSector = `
name: ctf-hints
owner: choice404
members:
  - {login: Some-Member, role: operator}
  - {login: viewer1, role: viewer}
image: ghcr.io/layerzerounlv/sector-base:2026.12
memory: 16g
time_quota: {hours: 10, per: week}
session_cap: 2h
ladder: {warn: 20m, wind_down: 10m, checkpoint: 3m, kill: 1m}
agents:
  - name: helper
    instrument: codex
    model: gpt-oss-120b
    lora: ctf-hints-v1
    permissions: edit
    instructions: Give hints, never full flags.
  - name: reviewer
    instrument: claude-code
    permissions: read_only
`

func TestParseFullSector(t *testing.T) {
	s, err := Parse([]byte(fullSector))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "ctf-hints" || s.Owner != "choice404" || len(s.Members) != 2 {
		t.Fatalf("parsed %+v", s)
	}
	if s.MemoryBytes() != 16<<30 {
		t.Fatalf("memory bytes %d", s.MemoryBytes())
	}
	if s.SessionCap != 2*time.Hour || s.TimeQuota.Window() != 7*24*time.Hour || s.TimeQuota.Allowance() != 10*time.Hour {
		t.Fatalf("time limits %+v %+v", s.SessionCap, s.TimeQuota)
	}
	if s.Ladder.Warn != 20*time.Minute || s.Ladder.Kill != time.Minute {
		t.Fatalf("ladder %+v", s.Ladder)
	}
	if s.Agents[1].Model != "" || s.Agents[0].ServedModel() != "ctf-hints-v1" {
		t.Fatalf("agents %+v", s.Agents)
	}
	if !s.CanOperate("some-member") || s.CanOperate("viewer1") || !s.CanView("viewer1") || s.CanView("stranger") {
		t.Fatal("member roles wrong")
	}
	if !s.CanOperate("CHOICE404") {
		t.Fatal("owner should operate, logins are case insensitive")
	}
}

func TestDefaults(t *testing.T) {
	s, err := Parse([]byte("name: tiny\nowner: choice404\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Ladder != rampdown.DefaultLadder() {
		t.Fatalf("ladder default %+v", s.Ladder)
	}
	if s.SessionCap != DefaultSessionCap || s.Memory != DefaultMemory {
		t.Fatalf("defaults %+v", s)
	}
	if s.TimeQuota.Per != "" || s.TimeQuota.Allowance() != 0 {
		t.Fatalf("no quota should mean unlimited, got %+v", s.TimeQuota)
	}
}

func TestServedModelFallsBackToModel(t *testing.T) {
	a := Agent{Model: "gpt-oss-120b"}
	if a.ServedModel() != "gpt-oss-120b" {
		t.Fatal(a.ServedModel())
	}
}

func TestInvalidSectors(t *testing.T) {
	cases := map[string]string{
		"missing owner":       "name: x\n",
		"bad name":            "name: X Y\nowner: a\n",
		"bad owner":           "name: x\nowner: -bad\n",
		"unknown field":       "name: x\nowner: a\nsudo: true\n",
		"bad member role":     "name: x\nowner: a\nmembers: [{login: b, role: owner}]\n",
		"owner as member":     "name: x\nowner: a\nmembers: [{login: A, role: viewer}]\n",
		"duplicate member":    "name: x\nowner: a\nmembers: [{login: b, role: viewer}, {login: B, role: operator}]\n",
		"bad memory":          "name: x\nowner: a\nmemory: lots\n",
		"bad quota window":    "name: x\nowner: a\ntime_quota: {hours: 3, per: month}\n",
		"quota over window":   "name: x\nowner: a\ntime_quota: {hours: 25, per: day}\n",
		"quota overflow":      "name: x\nowner: a\ntime_quota: {hours: 3000000, per: day}\n",
		"quota nan":           "name: x\nowner: a\ntime_quota: {hours: .nan, per: day}\n",
		"quota too small":     "name: x\nowner: a\ntime_quota: {hours: 0.0000000000001, per: day}\n",
		"ladder without kill": "name: x\nowner: a\nladder: {warn: 15m, wind_down: 10m, checkpoint: 2m}\n",
		"quota no hours":      "name: x\nowner: a\ntime_quota: {per: day}\n",
		"cap too long":        "name: x\nowner: a\nsession_cap: 48h\n",
		"cap too short":       "name: x\nowner: a\nsession_cap: 5m\n",
		"ladder out of order": "name: x\nowner: a\nladder: {warn: 1m, wind_down: 10m, checkpoint: 0s, kill: 0s}\n",
		"cap under ladder":    "name: x\nowner: a\nsession_cap: 10m\nladder: {warn: 15m, wind_down: 10m, checkpoint: 2m, kill: 30s}\n",
		"bad instrument":      "name: x\nowner: a\nagents: [{name: a, instrument: bash}]\n",
		"tool-less agent":     "name: x\nowner: a\nagents: [{name: a, instrument: openai}]\n",
		"bad permissions":     "name: x\nowner: a\nagents: [{name: a, instrument: codex, permissions: root}]\n",
		"duplicate agent":     "name: x\nowner: a\nagents: [{name: a, instrument: codex}, {name: a, instrument: codex}]\n",
		"bad lora":            "name: x\nowner: a\nagents: [{name: a, instrument: codex, lora: 'has space'}]\n",
		"bad image":           "name: x\nowner: a\nimage: 'UPPER CASE'\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(src))
			if err == nil {
				t.Fatalf("expected an error for %q", src)
			}
			if !IsValidationError(err) {
				t.Fatalf("not a validation error: %v", err)
			}
		})
	}
}

func TestValidationListsEveryProblem(t *testing.T) {
	_, err := Parse([]byte("name: X\nowner: -bad\nmemory: lots\n"))
	if err == nil || strings.Count(err.Error(), ";") < 2 {
		t.Fatalf("want three problems, got %v", err)
	}
}

func TestHashIsStableAcrossFormatting(t *testing.T) {
	a, err := Parse([]byte("name: x\nowner: a\nmemory: 8g\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse([]byte("# comment\nowner: a\nname: x\nmemory: 8g\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() != b.Hash() {
		t.Fatal("hash depends on formatting")
	}
	c, _ := Parse([]byte("name: x\nowner: a\nmemory: 9g\n"))
	if a.Hash() == c.Hash() {
		t.Fatal("hash ignores memory")
	}
}
