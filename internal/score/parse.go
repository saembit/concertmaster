package score

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/robfig/cron/v3"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"text/template/parse"
	"time"

	"go.yaml.in/yaml/v3"
)

var (
	namePattern       = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
	instrumentPattern = regexp.MustCompile(`^[a-z][a-z0-9:_-]{0,62}$`)
	labelPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	imagePattern      = regexp.MustCompile(`^[a-z0-9][a-zA-Z0-9._/:@-]{0,254}$`)
	memoryPattern     = regexp.MustCompile(`^[1-9][0-9]{0,6}[kmg]?$`)
	refPattern        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,254}$`)
	modelPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,127}$`)
)

// ValidationError lists every problem found in a score, not just the first
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "score invalid: " + strings.Join(e.Problems, "; ")
}

// Parse decodes YAML strictly, applies defaults and validates the result
func Parse(source []byte) (Score, error) {
	var s Score
	decoder := yaml.NewDecoder(bytes.NewReader(source))
	decoder.KnownFields(true)
	if err := decoder.Decode(&s); err != nil {
		return Score{}, &ValidationError{Problems: []string{"yaml: " + err.Error()}}
	}
	applyDefaults(&s)
	if problems := validate(s); len(problems) > 0 {
		return Score{}, &ValidationError{Problems: problems}
	}
	return s, nil
}

// IsValidationError reports whether err came from score validation
func IsValidationError(err error) bool {
	var v *ValidationError
	return errors.As(err, &v)
}

// Hash returns a stable sha256 of the normalized score, so formatting changes don't change it
func Hash(s Score) (string, error) {
	normalized, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("hash score: %w", err)
	}
	sum := sha256.Sum256(normalized)
	return hex.EncodeToString(sum[:]), nil
}

// TimeoutOf returns the section's timeout, which validate already proved parses
func TimeoutOf(sec Section) time.Duration {
	d, err := time.ParseDuration(sec.Timeout)
	if err != nil {
		return DefaultTimeout
	}
	return d
}

func applyDefaults(s *Score) {
	if s.Workspace != nil && s.Workspace.Ref == "" {
		s.Workspace.Ref = DefaultWorkspaceRef
	}
	if s.Output != nil && s.Output.GitHubPR != nil {
		applyPRDefaults(s, s.Output.GitHubPR)
	}
	for i := range s.Sections {
		sec := &s.Sections[i]
		if sec.Timeout == "" {
			sec.Timeout = DefaultTimeout.String()
		}
		if sec.Sandbox != nil && sec.Sandbox.Network == "" {
			sec.Sandbox.Network = "deny"
		}
		if sec.Permissions == "" {
			sec.Permissions = DefaultPermissions
		}
		if sec.MaxAttempts == 0 {
			sec.MaxAttempts = DefaultMaxAttempts
		}
		if sec.OnFail != nil && sec.OnFail.MaxLoops == 0 {
			sec.OnFail.MaxLoops = DefaultMaxLoops
		}
	}
}

func validate(s Score) []string {
	var problems []string
	if !namePattern.MatchString(s.Name) {
		problems = append(problems, fmt.Sprintf("name %q must match %s", s.Name, namePattern))
	}
	problems = append(problems, validateWorkspace(s.Workspace)...)
	problems = append(problems, validateBudget(s.Budget)...)
	problems = append(problems, validateCues(s.Cues)...)
	problems = append(problems, validateOutput(s)...)
	if len(s.Sections) == 0 {
		return append(problems, "sections: at least one section is required")
	}
	if len(s.Sections) > MaxSections {
		problems = append(problems, fmt.Sprintf("sections: at most %d allowed", MaxSections))
	}
	index := map[string]int{}
	for i, sec := range s.Sections {
		if _, isDuplicate := index[sec.Name]; isDuplicate {
			problems = append(problems, fmt.Sprintf("sections[%d].name: duplicate %q", i, sec.Name))
			continue
		}
		index[sec.Name] = i
	}
	for i, sec := range s.Sections {
		problems = append(problems, validateSection(i, sec, index)...)
	}
	if len(problems) > 0 {
		return problems
	}
	if cycle := findCycle(s); cycle != "" {
		return append(problems, "sections: needs form a cycle: "+cycle)
	}
	return checkGotoUpstream(s)
}

// checkGotoUpstream requires on_fail.goto to name the section itself or one it depends on,
// so the failing section is guaranteed to run again after the target succeeds
func checkGotoUpstream(s Score) []string {
	needs := map[string][]string{}
	for _, sec := range s.Sections {
		needs[sec.Name] = sec.Needs
	}
	var problems []string
	for i, sec := range s.Sections {
		if sec.OnFail == nil || sec.OnFail.Goto == sec.Name {
			continue
		}
		if !isUpstream(needs, sec.Name, sec.OnFail.Goto) {
			problems = append(problems, fmt.Sprintf("sections[%d].on_fail.goto: %q is not upstream of %q; goto must name the section itself or one it needs, directly or indirectly", i, sec.OnFail.Goto, sec.Name))
		}
	}
	return problems
}

// isUpstream reports whether target is reachable from name by following needs
func isUpstream(needs map[string][]string, name, target string) bool {
	seen := map[string]bool{}
	stack := append([]string(nil), needs[name]...)
	for len(stack) > 0 {
		next := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if next == target {
			return true
		}
		if seen[next] {
			continue
		}
		seen[next] = true
		stack = append(stack, needs[next]...)
	}
	return false
}

func validateSection(i int, sec Section, index map[string]int) []string {
	var problems []string
	at := fmt.Sprintf("sections[%d]", i)
	if !namePattern.MatchString(sec.Name) {
		problems = append(problems, fmt.Sprintf("%s.name %q must match %s", at, sec.Name, namePattern))
	}
	if !instrumentPattern.MatchString(sec.Instrument) {
		problems = append(problems, fmt.Sprintf("%s.instrument %q must match %s", at, sec.Instrument, instrumentPattern))
	}
	problems = append(problems, validateWork(at, sec)...)
	problems = append(problems, validateFallback(at, sec)...)
	problems = append(problems, validateSandbox(at, sec)...)
	for key := range sec.Env {
		if !envKeyPattern.MatchString(key) {
			problems = append(problems, fmt.Sprintf("%s.env key %q must match %s", at, key, envKeyPattern))
		}
	}
	if limit, isSet := SameFailureLimit(sec); isSet && (limit < 0 || limit == 1) {
		problems = append(problems, at+".guard.same_failure must be 0 (off) or at least 2")
	}
	if d, err := time.ParseDuration(sec.Timeout); err != nil || d <= 0 {
		problems = append(problems, fmt.Sprintf("%s.timeout %q must be a positive duration like 10m", at, sec.Timeout))
	}
	if sec.MaxAttempts < 1 || sec.MaxAttempts > MaxMaxAttempts {
		problems = append(problems, fmt.Sprintf("%s.max_attempts must be between 1 and %d", at, MaxMaxAttempts))
	}
	for _, label := range sec.Chair.Labels {
		if !labelPattern.MatchString(label) {
			problems = append(problems, fmt.Sprintf("%s.chair.labels: %q must match %s", at, label, labelPattern))
		}
	}
	for _, need := range sec.Needs {
		if _, exists := index[need]; !exists {
			problems = append(problems, fmt.Sprintf("%s.needs: unknown section %q", at, need))
		}
		if need == sec.Name {
			problems = append(problems, at+".needs: a section cannot need itself")
		}
	}
	return append(problems, validateOnFail(at, sec, index)...)
}

// validateWork checks what the section asks its instrument to do: a command, a prompt, or both
func validateWork(at string, sec Section) []string {
	var problems []string
	hasRun, hasPrompt := strings.TrimSpace(sec.Run) != "", strings.TrimSpace(sec.Prompt) != ""
	switch {
	case sec.Instrument == "shell" && !hasRun:
		problems = append(problems, at+".run: required for the shell instrument")
	case AgentInstruments[sec.Instrument] && !hasPrompt:
		problems = append(problems, fmt.Sprintf("%s.prompt: required for the %s instrument", at, sec.Instrument))
	case !hasRun && !hasPrompt:
		problems = append(problems, at+": set run or prompt")
	}
	if len(sec.Prompt) > MaxPromptBytes {
		problems = append(problems, fmt.Sprintf("%s.prompt: at most %d bytes", at, MaxPromptBytes))
	}
	if err := checkPromptTemplate(sec.Prompt); err != nil {
		problems = append(problems, fmt.Sprintf("%s.prompt: %v", at, err))
	}
	if sec.Model != "" && !modelPattern.MatchString(sec.Model) {
		problems = append(problems, fmt.Sprintf("%s.model %q must match %s", at, sec.Model, modelPattern))
	}
	switch sec.Permissions {
	case PermissionsReadOnly, PermissionsEdit, PermissionsFull:
	default:
		problems = append(problems, fmt.Sprintf("%s.permissions %q must be read_only, edit or full", at, sec.Permissions))
	}
	return problems
}

func validateOnFail(at string, sec Section, index map[string]int) []string {
	if sec.OnFail == nil {
		return nil
	}
	var problems []string
	if _, exists := index[sec.OnFail.Goto]; !exists {
		problems = append(problems, fmt.Sprintf("%s.on_fail.goto: unknown section %q", at, sec.OnFail.Goto))
	}
	if sec.OnFail.MaxLoops < 1 || sec.OnFail.MaxLoops > MaxMaxLoops {
		problems = append(problems, fmt.Sprintf("%s.on_fail.max_loops must be between 1 and %d", at, MaxMaxLoops))
	}
	return problems
}

// findCycle returns a readable cycle path through needs, or "" when the graph is acyclic
func findCycle(s Score) string {
	needs := map[string][]string{}
	for _, sec := range s.Sections {
		needs[sec.Name] = sec.Needs
	}
	const (
		unvisited = 0
		visiting  = 1
		done      = 2
	)
	state := map[string]int{}
	var stack []string
	var visit func(name string) string
	visit = func(name string) string {
		state[name] = visiting
		stack = append(stack, name)
		for _, next := range needs[name] {
			if state[next] == visiting {
				return strings.Join(append(stack, next), " -> ")
			}
			if state[next] == unvisited {
				if cycle := visit(next); cycle != "" {
					return cycle
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = done
		return ""
	}
	for _, sec := range s.Sections {
		if state[sec.Name] == unvisited {
			if cycle := visit(sec.Name); cycle != "" {
				return cycle
			}
		}
	}
	return ""
}

// validateWorkspace keeps the repo and ref from ever reading as git options
func validateWorkspace(w *Workspace) []string {
	if w == nil {
		return nil
	}
	var problems []string
	repo := strings.TrimSpace(w.Repo)
	switch {
	case repo == "":
		problems = append(problems, "workspace.repo: required when workspace is set")
	case strings.HasPrefix(repo, "-") || strings.ContainsAny(repo, " \t\n"):
		problems = append(problems, fmt.Sprintf("workspace.repo %q must be a URL or path without spaces or a leading dash", w.Repo))
	case strings.HasPrefix(repo, "ext::") || strings.HasPrefix(repo, "fd::"):
		problems = append(problems, "workspace.repo: ext:: and fd:: transports are not allowed")
	}
	if !refPattern.MatchString(w.Ref) || strings.Contains(w.Ref, "..") {
		problems = append(problems, fmt.Sprintf("workspace.ref %q must be a branch, tag or commit", w.Ref))
	}
	return problems
}

// validateFallback allows fallbacks only between prompt driven instruments, since a fallback runs
// the same prompt; a shell command has nothing to fall back to
func validateFallback(at string, sec Section) []string {
	if len(sec.Fallback) == 0 {
		return nil
	}
	if sec.Instrument == "shell" {
		return []string{at + ".fallback: shell sections cannot fall back to another instrument"}
	}
	var problems []string
	if len(sec.Fallback) > MaxFallbacks {
		problems = append(problems, fmt.Sprintf("%s.fallback: at most %d instruments", at, MaxFallbacks))
	}
	seen := map[string]bool{sec.Instrument: true}
	for _, name := range sec.Fallback {
		switch {
		case !instrumentPattern.MatchString(name):
			problems = append(problems, fmt.Sprintf("%s.fallback: %q must match %s", at, name, instrumentPattern))
		case name == "shell":
			problems = append(problems, at+".fallback: shell cannot run a prompt")
		case seen[name]:
			problems = append(problems, fmt.Sprintf("%s.fallback: %q is listed twice", at, name))
		}
		seen[name] = true
	}
	return problems
}

func validateBudget(b *Budget) []string {
	if b == nil {
		return nil
	}
	if b.USD < 0 || b.Tokens < 0 || (b.USD == 0 && b.Tokens == 0) {
		return []string{"budget: set usd, tokens or both, as positive numbers"}
	}
	return nil
}

// validateSandbox keeps sandboxes to shell sections and their values to forms Docker reads as values
func validateSandbox(at string, sec Section) []string {
	sb := sec.Sandbox
	if sb == nil {
		return nil
	}
	var problems []string
	if sec.Instrument != "shell" {
		problems = append(problems, at+".sandbox: only shell sections can run in a sandbox for now")
	}
	if !imagePattern.MatchString(sb.Image) {
		problems = append(problems, fmt.Sprintf("%s.sandbox.image %q must be an image reference like golang:1.26", at, sb.Image))
	}
	if sb.Network != "deny" && sb.Network != "open" {
		problems = append(problems, at+".sandbox.network must be deny or open")
	}
	if sb.Memory != "" && !memoryPattern.MatchString(sb.Memory) {
		problems = append(problems, fmt.Sprintf("%s.sandbox.memory %q must look like 512m or 2g", at, sb.Memory))
	}
	if sb.CPUs < 0 || sb.CPUs > 256 {
		problems = append(problems, at+".sandbox.cpus must be between 0 and 256")
	}
	return problems
}

var (
	// repoPattern is a GitHub owner/name
	repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)
	// paramPattern is a name usable as {{ .Params.name }}
	paramPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
)

func validateCues(cues []Cue) []string {
	var problems []string
	if len(cues) > MaxCues {
		problems = append(problems, fmt.Sprintf("cues: at most %d", MaxCues))
	}
	webhooks := 0
	for i, c := range cues {
		at := fmt.Sprintf("cues[%d]", i)
		set := 0
		for _, isSet := range []bool{c.Cron != "", c.Webhook != nil, c.GitHubIssue != nil} {
			if isSet {
				set++
			}
		}
		if set != 1 {
			problems = append(problems, at+": set exactly one of cron, webhook or github_issue")
			continue
		}
		problems = append(problems, validateCue(at, c)...)
		if c.Webhook != nil {
			webhooks++
		}
	}
	if webhooks > 1 {
		problems = append(problems, "cues: one webhook per score; it takes params in the request")
	}
	return problems
}

func validateCue(at string, c Cue) []string {
	var problems []string
	if c.Cron != "" {
		if _, err := ParseCron(c.Cron); err != nil {
			problems = append(problems, fmt.Sprintf("%s.cron %q: %v", at, c.Cron, err))
		}
	}
	if gh := c.GitHubIssue; gh != nil {
		if !repoPattern.MatchString(gh.Repo) {
			problems = append(problems, fmt.Sprintf("%s.github_issue.repo %q must look like owner/name", at, gh.Repo))
		}
		if strings.TrimSpace(gh.Label) == "" || len(gh.Label) > 50 {
			problems = append(problems, at+".github_issue.label is required (at most 50 characters)")
		}
	}
	for k := range c.Params {
		if !paramPattern.MatchString(k) {
			problems = append(problems, fmt.Sprintf("%s.params: %q must match %s", at, k, paramPattern))
		}
	}
	return problems
}

// ParseCron reads a standard five field schedule
func ParseCron(spec string) (cron.Schedule, error) {
	if strings.Contains(spec, "TZ=") {
		return nil, errors.New("cron cues run in UTC; drop the TZ= prefix")
	}
	schedule, err := cronParser.Parse(spec)
	if err != nil {
		return nil, err
	}
	// A spec like "0 0 30 2 *" parses but never comes due
	if schedule.Next(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).IsZero() {
		return nil, errors.New("this schedule never comes due")
	}
	return schedule, nil
}

// cronParser takes plain five field specs only, no @every or other descriptors
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// DefaultPRTitle is used when a github_pr output names no title
const DefaultPRTitle = "{{ .Score }}: {{ .Performance }}"

func applyPRDefaults(s *Score, pr *GitHubPR) {
	if pr.From == "" && len(s.Sections) > 0 {
		pr.From = s.Sections[len(s.Sections)-1].Name
	}
	if pr.Base == "" {
		pr.Base = "main"
		if s.Workspace != nil && looksLikeBranch(s.Workspace.Ref) {
			pr.Base = strings.TrimPrefix(s.Workspace.Ref, "refs/heads/")
		}
	}
	if pr.Title == "" {
		pr.Title = DefaultPRTitle
	}
}

func validateOutput(s Score) []string {
	if s.Output == nil {
		return nil
	}
	pr := s.Output.GitHubPR
	if pr == nil {
		return []string{"output: set github_pr"}
	}
	var problems []string
	if s.Workspace == nil {
		problems = append(problems, "output.github_pr needs a workspace, so the PR shares history with its base")
	}
	if !repoPattern.MatchString(pr.Repo) {
		problems = append(problems, fmt.Sprintf("output.github_pr.repo %q must look like owner/name", pr.Repo))
	}
	if s.Workspace != nil && !strings.EqualFold(GitHubRepoOf(s.Workspace.Repo), pr.Repo) {
		// Otherwise a private workspace's whole history could be pushed into another repo
		problems = append(problems, fmt.Sprintf("output.github_pr.repo %q must be the workspace's own GitHub repo", pr.Repo))
	}
	if !refPattern.MatchString(pr.Base) || strings.Contains(pr.Base, "..") {
		problems = append(problems, fmt.Sprintf("output.github_pr.base %q must be a branch name", pr.Base))
	}
	if !slices.ContainsFunc(s.Sections, func(sec Section) bool { return sec.Name == pr.From }) {
		problems = append(problems, fmt.Sprintf("output.github_pr.from: unknown section %q", pr.From))
	}
	for name, text := range map[string]string{"title": pr.Title, "body": pr.Body} {
		if err := checkPlainTemplate(text); err != nil {
			problems = append(problems, fmt.Sprintf("output.github_pr.%s: %v", name, err))
		}
	}
	return problems
}

// PRTextMax caps a rendered PR title or body; GitHub takes 65536 characters
const PRTextMax = 60 * 1024

// PRText fills a github_pr title or body template, cut at PRTextMax bytes
func PRText(text, scoreName, performanceID string, params map[string]string) (string, error) {
	if err := checkPlainTemplate(text); err != nil {
		return "", err
	}
	tmpl, err := template.New("pr").Option("missingkey=zero").Parse(text)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	data := map[string]any{"Score": scoreName, "Performance": performanceID, "Params": params}
	if err := tmpl.Execute(&out, data); err != nil {
		return "", err
	}
	rendered := out.String()
	if len(rendered) > PRTextMax {
		rendered = strings.ToValidUTF8(rendered[:PRTextMax], "")
	}
	return rendered, nil
}

// checkPlainTemplate allows text and {{ .Score }}, {{ .Performance }}, {{ .Params.name }} only: no
// range, if, functions or pipelines, so rendering is bounded by the params' size
func checkPlainTemplate(text string) error {
	trees, err := parse.Parse("t", text, "", "")
	if err != nil {
		return err
	}
	for _, node := range trees["t"].Root.Nodes {
		if err := checkPlainNode(node); err != nil {
			return err
		}
	}
	return nil
}

func checkPlainNode(node parse.Node) error {
	switch n := node.(type) {
	case *parse.TextNode:
		return nil
	case *parse.ActionNode:
		if len(n.Pipe.Decl) == 0 && len(n.Pipe.Cmds) == 1 && len(n.Pipe.Cmds[0].Args) == 1 {
			if field, isField := n.Pipe.Cmds[0].Args[0].(*parse.FieldNode); isField && isPlainField(field.Ident) {
				return nil
			}
		}
	}
	return fmt.Errorf("only {{ .Score }}, {{ .Performance }} and {{ .Params.name }} are allowed, not %q", node.String())
}

func isPlainField(ident []string) bool {
	switch {
	case len(ident) == 1:
		return ident[0] == "Score" || ident[0] == "Performance"
	case len(ident) == 2:
		return ident[0] == "Params"
	default:
		return false
	}
}

// looksLikeBranch tells a branch from a commit, a tag ref or a version tag, which cannot be a PR base
func looksLikeBranch(ref string) bool {
	switch {
	case ref == DefaultWorkspaceRef, shaPattern.MatchString(ref), versionPattern.MatchString(ref):
		return false
	case strings.HasPrefix(ref, "refs/"):
		return strings.HasPrefix(ref, "refs/heads/")
	default:
		return true
	}
}

var (
	shaPattern     = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
	versionPattern = regexp.MustCompile(`^v?\d+(\.\d+)*([-+].*)?$`)
	// gitHubURLPattern reads owner/name out of https, ssh and scp style GitHub URLs
	gitHubURLPattern = regexp.MustCompile(`^(?:https://(?:[^@/]+@)?github\.com/|ssh://git@github\.com/|git@github\.com:)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
)

// GitHubRepoOf returns owner/name for a GitHub clone URL, empty for anything else
func GitHubRepoOf(url string) string {
	m := gitHubURLPattern.FindStringSubmatch(url)
	if m == nil {
		return ""
	}
	return m[1]
}

// envKeyPattern is a portable environment variable name
var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// IsName reports whether s is a valid score or section name
func IsName(s string) bool {
	return namePattern.MatchString(s)
}
