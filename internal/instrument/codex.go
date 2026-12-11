package instrument

import (
	"encoding/json"
	"fmt"
	"io"
)

// codexSandboxArgs maps section policies to codex exec sandbox flags
var codexSandboxArgs = map[string][]string{
	PermissionsReadOnly: {"--sandbox", "read-only"},
	PermissionsEdit:     {"--sandbox", "workspace-write"},
	PermissionsFull:     {"--dangerously-bypass-approvals-and-sandbox"},
}

// CodexArgs builds `codex exec --json`; "-" makes it read the prompt from stdin
func CodexArgs(binary string) func(req RunRequest) []string {
	return func(req RunRequest) []string {
		args := []string{binary, "exec", "--json", "--skip-git-repo-check", "--ephemeral", "-C", req.Workdir}
		args = append(args, codexSandboxArgs[policyOrDefault(req.Permissions)]...)
		if req.Model != "" {
			args = append(args, "-m", req.Model)
		}
		return append(args, "-")
	}
}

// codexEvent is the subset of codex exec --json events Concertmaster reads
type codexEvent struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		InputTokens       int64 `json:"input_tokens"`
		CachedInputTokens int64 `json:"cached_input_tokens"`
		OutputTokens      int64 `json:"output_tokens"`
	} `json:"usage"`
	Item *struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Command string `json:"command"`
	} `json:"item"`
}

type codexParser struct {
	usage      Usage
	isError    bool
	errText    string
	completed  bool
	turnFailed bool
}

// NewCodexParser returns a parser for codex exec --json output
func NewCodexParser() streamParser { return &codexParser{} }

func (p *codexParser) Line(line []byte, out io.Writer) {
	var ev codexEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		_, _ = fmt.Fprintf(out, "%s\n", line)
		return
	}
	switch ev.Type {
	case "item.completed":
		p.item(ev, out)
	case "turn.completed":
		p.completed = true
		// Codex may report a transient error, like a stream reconnect, and still finish the turn
		if !p.turnFailed {
			p.isError = false
		}
		if ev.Usage != nil {
			// Codex counts cached tokens inside input tokens, so split them out
			p.usage.TokensIn += max(ev.Usage.InputTokens-ev.Usage.CachedInputTokens, 0)
			p.usage.TokensCacheRead += ev.Usage.CachedInputTokens
			p.usage.TokensOut += ev.Usage.OutputTokens
		}
	case "turn.failed", "error":
		p.isError = true
		p.turnFailed = p.turnFailed || ev.Type == "turn.failed"
		p.errText = ev.Message
		if ev.Error != nil {
			p.errText = ev.Error.Message
		}
		_, _ = fmt.Fprintf(out, "[%s] %s\n", ev.Type, p.errText)
	}
}

func (p *codexParser) item(ev codexEvent, out io.Writer) {
	if ev.Item == nil {
		return
	}
	switch ev.Item.Type {
	case "agent_message":
		_, _ = fmt.Fprintf(out, "%s\n", ev.Item.Text)
	case "command_execution":
		_, _ = fmt.Fprintf(out, "[command] %s\n", ev.Item.Command)
	}
}

func (p *codexParser) Outcome() (Usage, bool, string) {
	if !p.completed && !p.isError {
		return p.usage, true, "stream ended without turn.completed"
	}
	return p.usage, p.isError, p.errText
}
