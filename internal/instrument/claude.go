package instrument

import (
	"encoding/json"
	"fmt"
	"io"
)

// claudePermissionModes maps section policies to claude --permission-mode values
var claudePermissionModes = map[string]string{
	PermissionsReadOnly: "plan",
	PermissionsEdit:     "acceptEdits",
	PermissionsFull:     "bypassPermissions",
}

// ClaudeArgs builds `claude -p` in stream-json mode; the prompt arrives on stdin
func ClaudeArgs(binary string) func(req RunRequest) []string {
	return func(req RunRequest) []string {
		args := []string{binary, "-p", "--output-format", "stream-json", "--verbose",
			"--permission-mode", claudePermissionModes[policyOrDefault(req.Permissions)]}
		if req.Model != "" {
			args = append(args, "--model", req.Model)
		}
		return args
	}
}

// claudeEvent is the subset of claude's stream-json events Concertmaster reads
type claudeEvent struct {
	Type    string  `json:"type"`
	Subtype string  `json:"subtype"`
	Model   string  `json:"model"`
	IsError bool    `json:"is_error"`
	Result  string  `json:"result"`
	CostUSD float64 `json:"total_cost_usd"`
	Usage   *struct {
		InputTokens      int64 `json:"input_tokens"`
		OutputTokens     int64 `json:"output_tokens"`
		CacheReadTokens  int64 `json:"cache_read_input_tokens"`
		CacheWriteTokens int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	Message *struct {
		Model   string `json:"model"`
		Content []struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Name  string `json:"name"`
			Input any    `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

type claudeParser struct {
	usage    Usage
	isError  bool
	errText  string
	sawFinal bool
}

// NewClaudeParser returns a parser for claude stream-json output
func NewClaudeParser() streamParser { return &claudeParser{} }

func (p *claudeParser) Line(line []byte, out io.Writer) {
	var ev claudeEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		_, _ = fmt.Fprintf(out, "%s\n", line)
		return
	}
	switch ev.Type {
	case "system":
		if ev.Model != "" {
			p.usage.Model = ev.Model
		}
	case "assistant":
		p.assistant(ev, out)
	case "result":
		p.result(ev, out)
	}
}

func (p *claudeParser) assistant(ev claudeEvent, out io.Writer) {
	if ev.Message == nil {
		return
	}
	if ev.Message.Model != "" {
		p.usage.Model = ev.Message.Model
	}
	for _, block := range ev.Message.Content {
		switch block.Type {
		case "text":
			_, _ = fmt.Fprintf(out, "%s\n", block.Text)
		case "tool_use":
			_, _ = fmt.Fprintf(out, "[tool] %s\n", block.Name)
		}
	}
}

func (p *claudeParser) result(ev claudeEvent, out io.Writer) {
	p.sawFinal = true
	p.isError = ev.IsError || (ev.Subtype != "" && ev.Subtype != "success")
	if p.isError {
		p.errText = ev.Subtype + ": " + ev.Result
		_, _ = fmt.Fprintf(out, "[result] %s\n", p.errText)
	}
	if ev.Usage != nil {
		p.usage.TokensIn = ev.Usage.InputTokens
		p.usage.TokensOut = ev.Usage.OutputTokens
		p.usage.TokensCacheRead = ev.Usage.CacheReadTokens
		p.usage.TokensCacheWrite = ev.Usage.CacheWriteTokens
	}
	if ev.CostUSD > 0 {
		p.usage.CostMicros = int64(ev.CostUSD * 1e6)
	}
}

func (p *claudeParser) Outcome() (Usage, bool, string) {
	if !p.sawFinal {
		return p.usage, true, "stream ended without a result event"
	}
	return p.usage, p.isError, p.errText
}
