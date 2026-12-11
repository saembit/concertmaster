//go:build unix

package instrument

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeCLI writes an executable script that echoes canned JSON lines and records its stdin
func fakeCLI(t *testing.T, lines string, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	stream := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(stream, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncat > " + filepath.Join(dir, "stdin.txt") + "\ncat " + stream + "\nexit " + string(rune('0'+exitCode)) + "\n"
	path := filepath.Join(dir, "agent")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCLI(t *testing.T, inst CLIAgent) Result {
	t.Helper()
	res, err := inst.Run(context.Background(), RunRequest{PartID: "p", Workdir: t.TempDir(), Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const claudeSuccess = `{"type":"system","subtype":"init","model":"claude-sonnet-x"}
{"type":"assistant","message":{"model":"claude-sonnet-x","content":[{"type":"text","text":"Editing now"},{"type":"tool_use","name":"Edit"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"done","total_cost_usd":0.0123,"usage":{"input_tokens":50,"output_tokens":9,"cache_read_input_tokens":400,"cache_creation_input_tokens":12}}
`

func TestClaudeCLISuccess(t *testing.T) {
	bin := fakeCLI(t, claudeSuccess, 0)
	res := runCLI(t, CLIAgent{InstrumentName: "claude-code", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewClaudeParser})
	if res.Reason != ReasonOK {
		t.Fatalf("reason %s output %q", res.Reason, res.Output)
	}
	want := Usage{Model: "claude-sonnet-x", TokensIn: 50, TokensOut: 9, TokensCacheRead: 400, TokensCacheWrite: 12, CostMicros: 12300}
	if res.Usage != want {
		t.Fatalf("usage %+v want %+v", res.Usage, want)
	}
	if !strings.Contains(res.Output, "Editing now") || !strings.Contains(res.Output, "[tool] Edit") {
		t.Fatalf("output %q", res.Output)
	}
	stdin := readFile(t, filepath.Join(filepath.Dir(bin), "stdin.txt"))
	if stdin != "do it" {
		t.Fatalf("prompt on stdin = %q", stdin)
	}
}

func TestClaudeCLIErrorResultFails(t *testing.T) {
	bin := fakeCLI(t, `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"too many turns"}`+"\n", 0)
	res := runCLI(t, CLIAgent{InstrumentName: "c", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewClaudeParser})
	if res.Reason != ReasonFailed {
		t.Fatalf("reason %s", res.Reason)
	}
}

func TestClaudeCLIMissingResultFails(t *testing.T) {
	bin := fakeCLI(t, `{"type":"system","model":"m"}`+"\n", 0)
	res := runCLI(t, CLIAgent{InstrumentName: "c", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewClaudeParser})
	if res.Reason != ReasonFailed {
		t.Fatalf("reason %s", res.Reason)
	}
}

func TestClaudeCLIRateLimit(t *testing.T) {
	bin := fakeCLI(t, `{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached"}`+"\n", 1)
	res := runCLI(t, CLIAgent{InstrumentName: "c", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewClaudeParser})
	if res.Reason != ReasonRateLimited {
		t.Fatalf("reason %s", res.Reason)
	}
}

const codexSuccess = `{"type":"thread.started","thread_id":"t"}
{"type":"item.completed","item":{"type":"command_execution","command":"go test ./..."}}
{"type":"item.completed","item":{"type":"agent_message","text":"Fixed it"}}
{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":60}}
`

func TestCodexCLISuccess(t *testing.T) {
	bin := fakeCLI(t, codexSuccess, 0)
	inst := CLIAgent{InstrumentName: "codex", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewCodexParser}
	res, err := inst.Run(context.Background(), RunRequest{PartID: "p", Workdir: t.TempDir(), Prompt: "x", Model: "gpt-x"})
	if err != nil || res.Reason != ReasonOK {
		t.Fatalf("reason %s err %v", res.Reason, err)
	}
	want := Usage{Model: "gpt-x", TokensIn: 200, TokensCacheRead: 800, TokensOut: 60}
	if res.Usage != want {
		t.Fatalf("usage %+v want %+v", res.Usage, want)
	}
	if !strings.Contains(res.Output, "[command] go test ./...") || !strings.Contains(res.Output, "Fixed it") {
		t.Fatalf("output %q", res.Output)
	}
}

func TestCodexCLITurnFailed(t *testing.T) {
	bin := fakeCLI(t, `{"type":"turn.failed","error":{"message":"stream disconnected"}}`+"\n", 1)
	res := runCLI(t, CLIAgent{InstrumentName: "codex", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewCodexParser})
	if res.Reason != ReasonFailed {
		t.Fatalf("reason %s", res.Reason)
	}
}

func TestAgentArgsFollowPolicy(t *testing.T) {
	claude := ClaudeArgs("claude")(RunRequest{Permissions: PermissionsFull, Model: "opus"})
	if !slices.Contains(claude, "bypassPermissions") || !slices.Contains(claude, "opus") {
		t.Fatalf("claude args %v", claude)
	}
	if args := ClaudeArgs("claude")(RunRequest{}); !slices.Contains(args, "acceptEdits") {
		t.Fatalf("claude default args %v", args)
	}
	codex := CodexArgs("codex")(RunRequest{Workdir: "/w", Permissions: PermissionsReadOnly})
	if !slices.Contains(codex, "read-only") || codex[len(codex)-1] != "-" || !slices.Contains(codex, "/w") {
		t.Fatalf("codex args %v", codex)
	}
}

func lookIn(found ...string) LookPath {
	return func(file string) (string, error) {
		if slices.Contains(found, file) {
			return "/bin/" + file, nil
		}
		return "", errors.New("not found")
	}
}

func TestAgentsPicksACPThenCLI(t *testing.T) {
	insts, choices, err := Agents(nil, lookIn("claude-agent-acp", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	if len(insts) != 2 {
		t.Fatalf("instruments %d", len(insts))
	}
	if _, isACP := insts[0].(ACP); !isACP || choices[0].Mode != ModeACP {
		t.Fatalf("claude-code should use ACP: %+v", choices[0])
	}
	if _, isCLI := insts[1].(CLIAgent); !isCLI || choices[1].Mode != ModeCLI {
		t.Fatalf("codex should use the CLI: %+v", choices[1])
	}
}

func TestAgentsSkipsMissingAndHonorsModes(t *testing.T) {
	insts, _, err := Agents(map[string]AgentConfig{CodexName: {Mode: ModeOff}}, lookIn("codex"))
	if err != nil || len(insts) != 0 {
		t.Fatalf("insts %d err %v", len(insts), err)
	}
	if _, _, err := Agents(map[string]AgentConfig{ClaudeCodeName: {Mode: ModeACP}}, lookIn()); err == nil {
		t.Fatal("acp mode without an adapter must fail at startup")
	}
	if _, _, err := Agents(map[string]AgentConfig{"gemini": {}}, lookIn()); err == nil {
		t.Fatal("unknown agent must fail")
	}
	insts, _, err = Agents(map[string]AgentConfig{ClaudeCodeName: {ACPCommand: []string{"npx", "-y", "adapter"}}}, lookIn("npx"))
	if err != nil || len(insts) != 1 || !slices.Equal(insts[0].(ACP).Command, []string{"/bin/npx", "-y", "adapter"}) {
		t.Fatalf("custom acp command: %+v %v", insts, err)
	}
}

func TestAssistantTextMentioningRateLimitsIsAFailure(t *testing.T) {
	lines := `{"type":"assistant","message":{"content":[{"type":"text","text":"Adding a rate limiter that returns 429 when overloaded"}]}}
{"type":"result","subtype":"error_max_turns","is_error":true,"result":"max turns"}
`
	bin := fakeCLI(t, lines, 1)
	res := runCLI(t, CLIAgent{InstrumentName: "c", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewClaudeParser})
	if res.Reason != ReasonFailed {
		t.Fatalf("reason %s; the model talking about rate limits is not a provider rate limit", res.Reason)
	}
}

func TestClaudeRateLimitCarriesResetHint(t *testing.T) {
	reset := time.Now().Add(90 * time.Minute).Unix()
	line := fmt.Sprintf(`{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|%d"}`+"\n", reset)
	bin := fakeCLI(t, line, 1)
	res := runCLI(t, CLIAgent{InstrumentName: "c", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewClaudeParser})
	if res.Reason != ReasonRateLimited || res.RetryAfter < 85*time.Minute || res.RetryAfter > 90*time.Minute {
		t.Fatalf("reason %s retry after %s", res.Reason, res.RetryAfter)
	}
}

func TestCodexRecoversFromTransientError(t *testing.T) {
	lines := `{"type":"error","message":"stream disconnected, reconnecting"}
{"type":"item.completed","item":{"type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":2}}
`
	bin := fakeCLI(t, lines, 0)
	res := runCLI(t, CLIAgent{InstrumentName: "codex", Args: func(RunRequest) []string { return []string{bin} }, NewParser: NewCodexParser})
	if res.Reason != ReasonOK {
		t.Fatalf("reason %s", res.Reason)
	}
}
