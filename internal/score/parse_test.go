package score

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

const validScore = `
name: hello
sections:
  - name: build
    instrument: shell
    run: echo build
  - name: test
    instrument: shell
    run: echo test
    needs: [build]
    max_attempts: 2
    on_fail: { goto: build }
`

func TestParseValidAppliesDefaults(t *testing.T) {
	s, err := Parse([]byte(validScore))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	build := s.Sections[0]
	if build.Timeout != DefaultTimeout.String() || build.MaxAttempts != DefaultMaxAttempts {
		t.Fatalf("defaults not applied: %+v", build)
	}
	test := s.Sections[1]
	if test.OnFail.MaxLoops != DefaultMaxLoops {
		t.Fatalf("on_fail default not applied: %+v", test.OnFail)
	}
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"unknown field", "name: a\nsections:\n  - name: x\n    instrument: shell\n    run: ls\n    bogus: 1\n", "field bogus not found"},
		{"bad name", "name: Bad Name\nsections:\n  - name: x\n    instrument: shell\n    run: ls\n", "name \"Bad Name\""},
		{"no sections", "name: a\nsections: []\n", "at least one section"},
		{"duplicate", "name: a\nsections:\n  - {name: x, instrument: shell, run: ls}\n  - {name: x, instrument: shell, run: ls}\n", "duplicate"},
		{"unknown need", "name: a\nsections:\n  - {name: x, instrument: shell, run: ls, needs: [y]}\n", "unknown section \"y\""},
		{"shell without run", "name: a\nsections:\n  - {name: x, instrument: shell}\n", "run: required"},
		{"bad timeout", "name: a\nsections:\n  - {name: x, instrument: shell, run: ls, timeout: soon}\n", "timeout"},
		{"too many attempts", "name: a\nsections:\n  - {name: x, instrument: shell, run: ls, max_attempts: 99}\n", "max_attempts"},
		{"bad goto", "name: a\nsections:\n  - {name: x, instrument: shell, run: ls, on_fail: {goto: nope}}\n", "on_fail.goto"},
		{"cycle", "name: a\nsections:\n  - {name: x, instrument: shell, run: ls, needs: [y]}\n  - {name: y, instrument: shell, run: ls, needs: [x]}\n", "cycle"},
		{"goto not upstream", "name: a\nsections:\n  - {name: lint, instrument: shell, run: ls}\n  - {name: build, instrument: shell, run: ls}\n  - {name: test, instrument: shell, run: ls, needs: [build], on_fail: {goto: lint}}\n", "not upstream"},
		{"bad label", "name: a\nsections:\n  - {name: x, instrument: shell, run: ls, chair: {labels: [\"BAD LABEL\"]}}\n", "chair.labels"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatal("expected an error")
			}
			if !IsValidationError(err) {
				t.Fatalf("expected a validation error, got %T", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestHashIgnoresFormatting(t *testing.T) {
	a, err := Compile([]byte(validScore))
	if err != nil {
		t.Fatal(err)
	}
	reformatted := strings.ReplaceAll(validScore, "needs: [build]", "needs:\n      - build")
	b, err := Compile([]byte(reformatted))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash != b.Hash {
		t.Fatalf("hash changed with formatting: %s vs %s", a.Hash, b.Hash)
	}
}

func TestPlanLookups(t *testing.T) {
	p, err := Compile([]byte(validScore))
	if err != nil {
		t.Fatal(err)
	}
	roots := p.Roots()
	if len(roots) != 1 || roots[0].Name != "build" {
		t.Fatalf("roots = %+v", roots)
	}
	if _, isFound := p.Section("test"); !isFound {
		t.Fatal("section test not found")
	}
	if _, isFound := p.Section("missing"); isFound {
		t.Fatal("missing section reported found")
	}
}

func TestGotoUpstreamAccepted(t *testing.T) {
	yaml := "name: a\nsections:\n  - {name: plan, instrument: shell, run: ls}\n  - {name: code, instrument: shell, run: ls, needs: [plan]}\n  - {name: test, instrument: shell, run: ls, needs: [code], on_fail: {goto: plan}}\n  - {name: self, instrument: shell, run: ls, on_fail: {goto: self}}\n"
	if _, err := Parse([]byte(yaml)); err != nil {
		t.Fatalf("indirect upstream and self goto rejected: %v", err)
	}
}

func TestAgentSectionValidation(t *testing.T) {
	cases := []struct {
		name, yaml, want string
	}{
		{"agent without prompt", "name: a\nsections:\n  - {name: x, instrument: claude-code}\n", "prompt: required"},
		{"bad permissions", "name: a\nsections:\n  - {name: x, instrument: codex, prompt: hi, permissions: root}\n", "permissions"},
		{"bad template", "name: a\nsections:\n  - {name: x, instrument: codex, prompt: '{{ .Params.x'}\n", "template"},
		{"bad model", "name: a\nsections:\n  - {name: x, instrument: codex, prompt: hi, model: 'a b'}\n", "model"},
		{"custom without work", "name: a\nsections:\n  - {name: x, instrument: mine}\n", "set run or prompt"},
	}
	for _, c := range cases {
		_, err := Parse([]byte(c.yaml))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	s, err := Parse([]byte("name: a\nsections:\n  - {name: x, instrument: claude-code, prompt: 'Fix {{ .Params.issue }}', model: claude-sonnet-4-5}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Sections[0].Permissions != PermissionsEdit {
		t.Fatalf("default permissions %q", s.Sections[0].Permissions)
	}
}

func TestRenderPrompt(t *testing.T) {
	got, err := RenderPrompt("Fix {{ .Params.issue }} ({{ .Params.missing }})", PromptData{Params: map[string]string{"issue": "#7"}})
	if err != nil || got != "Fix #7 ()" {
		t.Fatalf("got %q err %v", got, err)
	}
	got, err = RenderPrompt("Fix it", PromptData{Feedback: "tests failed"})
	if err != nil || !strings.Contains(got, "tests failed") || !strings.HasPrefix(got, "Fix it") {
		t.Fatalf("feedback not appended: %q", got)
	}
	got, err = RenderPrompt("Fix it. Last time: {{ .Feedback }}", PromptData{Feedback: "boom"})
	if err != nil || got != "Fix it. Last time: boom" {
		t.Fatalf("explicit feedback: %q", got)
	}
}

func TestWorkspaceValidation(t *testing.T) {
	base := "\nsections:\n  - {name: x, instrument: shell, run: ls}\n"
	good, err := Parse([]byte("name: a\nworkspace: {repo: https://github.com/saembit/x}" + base))
	if err != nil || good.Workspace.Ref != DefaultWorkspaceRef {
		t.Fatalf("good workspace: %+v %v", good.Workspace, err)
	}
	bad := map[string]string{
		"option injection": "workspace: {repo: --upload-pack=evil}",
		"ext transport":    "workspace: {repo: 'ext::sh -c evil'}",
		"bad ref":          "workspace: {repo: x, ref: '-x'}",
		"dotdot ref":       "workspace: {repo: x, ref: 'a..b'}",
		"missing repo":     "workspace: {ref: main}",
	}
	for name, ws := range bad {
		if _, err := Parse([]byte("name: a\n" + ws + base)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFallbackGuardBudgetValidation(t *testing.T) {
	good := `
name: a
budget: {usd: 2.5}
sections:
  - {name: code, instrument: codex, prompt: x, fallback: [claude-code], guard: {same_failure: 0}}
`
	s, err := Parse([]byte(good))
	if limit, isSet := SameFailureLimit(s.Sections[0]); err != nil || limit != 0 || !isSet || s.Budget.USD != 2.5 {
		t.Fatalf("good: %+v %v", s, err)
	}
	bad := map[string]string{
		"shell fallback":  "sections:\n  - {name: x, instrument: shell, run: ls, fallback: [codex]}",
		"fallback shell":  "sections:\n  - {name: x, instrument: codex, prompt: p, fallback: [shell]}",
		"duplicate":       "sections:\n  - {name: x, instrument: codex, prompt: p, fallback: [codex]}",
		"guard one":       "sections:\n  - {name: x, instrument: shell, run: ls, guard: {same_failure: 1}}",
		"empty budget":    "budget: {}\nsections:\n  - {name: x, instrument: shell, run: ls}",
		"negative budget": "budget: {usd: -1}\nsections:\n  - {name: x, instrument: shell, run: ls}",
	}
	for name, body := range bad {
		if _, err := Parse([]byte("name: a\n" + body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSandboxValidation(t *testing.T) {
	s, err := Parse([]byte("name: a\nsections:\n  - {name: t, instrument: shell, run: ls, sandbox: {image: 'golang:1.26', memory: 2g}}\n"))
	if err != nil || s.Sections[0].Sandbox.Network != "deny" {
		t.Fatalf("good sandbox: %+v %v", s.Sections[0].Sandbox, err)
	}
	bad := map[string]string{
		"agent":   "{name: t, instrument: codex, prompt: p, sandbox: {image: x}}",
		"flag":    "{name: t, instrument: shell, run: ls, sandbox: {image: '--privileged'}}",
		"network": "{name: t, instrument: shell, run: ls, sandbox: {image: x, network: host}}",
		"memory":  "{name: t, instrument: shell, run: ls, sandbox: {image: x, memory: '1g --privileged'}}",
	}
	for name, sec := range bad {
		if _, err := Parse([]byte("name: a\nsections:\n  - " + sec + "\n")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCueValidation(t *testing.T) {
	good := `
name: a
cues:
  - cron: "0 3 * * *"
    params: {task: nightly}
  - webhook: {}
  - github_issue: {repo: saembit/concertmaster, label: agent}
sections:
  - {name: x, instrument: shell, run: ls}
`
	s, err := Parse([]byte(good))
	if err != nil || len(s.Cues) != 3 || s.Cues[2].Kind() != CueGitHubIssue {
		t.Fatalf("good cues: %+v %v", s.Cues, err)
	}
	bad := map[string]string{
		"two kinds":   "cues:\n  - {cron: '* * * * *', webhook: {}}",
		"none":        "cues:\n  - {params: {a: b}}",
		"bad cron":    "cues:\n  - cron: 'every day'",
		"bad repo":    "cues:\n  - github_issue: {repo: 'nope', label: x}",
		"no label":    "cues:\n  - github_issue: {repo: a/b}",
		"two hooks":   "cues:\n  - webhook: {}\n  - webhook: {}",
		"param names": "cues:\n  - {cron: '* * * * *', params: {'bad-name': x}}",
	}
	for name, cues := range bad {
		if _, err := Parse([]byte("name: a\n" + cues + "\nsections:\n  - {name: x, instrument: shell, run: ls}\n")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOutputValidation(t *testing.T) {
	good := `
name: fix
workspace: {repo: https://github.com/saembit/x.git, ref: develop}
output:
  github_pr: {repo: saembit/x, title: "fix: {{ .Params.issue_title }}"}
sections:
  - {name: code, instrument: shell, run: ls}
  - {name: test, instrument: shell, run: ls, needs: [code]}
`
	s, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	pr := s.Output.GitHubPR
	if pr.From != "test" || pr.Base != "develop" {
		t.Fatalf("defaults %+v", pr)
	}
	title, err := PRText(pr.Title, s.Name, "perf_1", map[string]string{"issue_title": "crash"})
	if err != nil || title != "fix: crash" {
		t.Fatalf("title %q %v", title, err)
	}
	bad := map[string]string{
		"no workspace": "output: {github_pr: {repo: a/b}}",
		"bad repo":     "workspace: {repo: x}\noutput: {github_pr: {repo: nope}}",
		"bad from":     "workspace: {repo: x}\noutput: {github_pr: {repo: a/b, from: ghost}}",
		"bad base":     "workspace: {repo: x}\noutput: {github_pr: {repo: a/b, base: '-x'}}",
		"bad title":    "workspace: {repo: x}\noutput: {github_pr: {repo: a/b, title: '{{ .Nope '}}",
		"empty":        "workspace: {repo: x}\noutput: {}",
	}
	for name, body := range bad {
		if _, err := Parse([]byte("name: a\n" + body + "\nsections:\n  - {name: x, instrument: shell, run: ls}\n")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCronSpecsAreStrict(t *testing.T) {
	for _, spec := range []string{"0 0 30 2 *", "@every 1s", "TZ=Asia/Tokyo 0 3 * * *", "CRON_TZ=UTC 0 3 * * *", "* * * * * *"} {
		if _, err := ParseCron(spec); err == nil {
			t.Errorf("%q accepted", spec)
		}
	}
	if _, err := ParseCron("*/15 9-17 * * 1-5"); err != nil {
		t.Fatal(err)
	}
}

func TestOutputGuards(t *testing.T) {
	base := "name: a\nworkspace: {repo: %s, ref: %s}\noutput: {github_pr: {repo: saembit/x%s}}\nsections:\n  - {name: x, instrument: shell, run: ls}\n"
	parseWith := func(repo, ref, extra string) (Score, error) {
		return Parse([]byte(fmt.Sprintf(base, repo, ref, extra)))
	}
	for _, repo := range []string{"https://github.com/saembit/x.git", "git@github.com:saembit/x.git", "https://github.com/Saembit/X"} {
		if _, err := parseWith(repo, "main", ""); err != nil {
			t.Errorf("%s refused: %v", repo, err)
		}
	}
	if _, err := parseWith("https://github.com/saembit/private.git", "main", ""); err == nil {
		t.Error("PR into a repo other than the workspace accepted")
	}
	for ref, want := range map[string]string{"develop": "develop", "refs/heads/rel": "rel", "v1.2.3": "main", "refs/tags/v1": "main",
		"0123456789abcdef0123456789abcdef01234567": "main"} {
		s, err := parseWith("https://github.com/saembit/x.git", ref, "")
		if err != nil || s.Output.GitHubPR.Base != want {
			t.Errorf("ref %s base %q err %v", ref, s.Output.GitHubPR.Base, err)
		}
	}
	for _, body := range []string{"'{{range 30000000}}x{{end}}'", "'{{.Params.a.b}}'", "'{{printf \"%s\" .Score}}'", "'{{ .Nope }}'"} {
		if _, err := parseWith("https://github.com/saembit/x.git", "main", ", body: "+body); err == nil {
			t.Errorf("body %s accepted", body)
		}
	}
	long, err := PRText("{{ .Params.big }}", "s", "p", map[string]string{"big": strings.Repeat("é", PRTextMax)})
	if err != nil || len(long) > PRTextMax || !utf8.ValidString(long) {
		t.Fatalf("long text %d %v", len(long), err)
	}
}
