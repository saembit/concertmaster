package instrument

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
)

// Limits on what an agent may read through the client, and on kept stderr
const (
	maxReadFileBytes = 8 << 20
	stderrMax        = 16 * 1024
)

// acpClient is the chair's side of an ACP session: it answers permission requests from the
// section policy, serves file reads and writes inside the workdir only, and records output and cost
type acpClient struct {
	workdir string
	policy  string
	output  *tailBuffer
	// stderr keeps the agent's own error output apart, so rate limit checks never read the model's text
	stderr *tailBuffer

	mu         sync.Mutex
	costMicros int64
	denied     int
}

var _ acp.Client = (*acpClient)(nil)

func newACPClient(workdir, policy string, output *tailBuffer) (*acpClient, error) {
	resolvedRoot, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir: %w", err)
	}
	return &acpClient{workdir: resolvedRoot, policy: policyOrDefault(policy), output: output, stderr: newTailBuffer(stderrMax)}, nil
}

func (c *acpClient) RequestPermission(_ context.Context, params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	kind, _ := params.ToolCall.Kind.Value()
	title, _ := params.ToolCall.Title.Value()
	isAllowed := toolAllowed(c.policy, kind) && c.locationsInside(params.ToolCall)
	wanted := []acp.PermissionOptionKind{acp.PermissionOptionKindAllowOnce, acp.PermissionOptionKindAllowAlways}
	if !isAllowed {
		wanted = []acp.PermissionOptionKind{acp.PermissionOptionKindRejectOnce, acp.PermissionOptionKindRejectAlways}
		c.mu.Lock()
		c.denied++
		c.mu.Unlock()
	}
	c.logf("[permission] %s %q (%s): %s\n", decision(isAllowed), title, kind, c.policy)
	for _, want := range wanted {
		for _, opt := range params.Options {
			if opt.Kind == want {
				return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(opt.OptionId)}, nil
			}
		}
	}
	// No matching option offered; cancelling is the only safe answer
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
}

// locationsInside refuses a tool call that names any path outside the workdir, so an adapter that
// edits natively after approval still can't be pointed at ~/.ssh or ../..
func (c *acpClient) locationsInside(call acp.ToolCallUpdate) bool {
	locations, _ := call.Locations.Value()
	for _, loc := range locations {
		if _, err := c.inside(loc.Path); err != nil {
			return false
		}
	}
	return true
}

func (c *acpClient) stderrText() string {
	return c.stderr.String()
}

func decision(isAllowed bool) string {
	if isAllowed {
		return "allowed"
	}
	return "denied"
}

func (c *acpClient) SessionUpdate(_ context.Context, params acp.SessionNotification) error {
	u := params.Update
	switch {
	case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
		c.logf("%s", u.AgentMessageChunk.Content.Text.Text)
	case u.ToolCall != nil:
		c.logf("\n[tool] %s (%s)\n", u.ToolCall.Title, u.ToolCall.Kind)
	case u.UsageUpdate != nil && u.UsageUpdate.Cost != nil:
		c.recordCost(*u.UsageUpdate.Cost)
	}
	return nil
}

// recordCost keeps the session's cumulative cost; only US dollars become cost_micros
func (c *acpClient) recordCost(cost acp.Cost) {
	if !strings.EqualFold(cost.Currency, "USD") || cost.Amount < 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.costMicros = int64(cost.Amount * 1e6)
}

func (c *acpClient) cost() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.costMicros
}

func (c *acpClient) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(c.output, format, args...)
}

func (c *acpClient) ReadTextFile(_ context.Context, params acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	path, err := c.inside(params.Path)
	if err != nil {
		return acp.ReadTextFileResponse{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return acp.ReadTextFileResponse{}, fmt.Errorf("read %s: %w", params.Path, err)
	}
	if info.Size() > maxReadFileBytes {
		return acp.ReadTextFileResponse{}, fmt.Errorf("read %s: over %d bytes", params.Path, maxReadFileBytes)
	}
	// #nosec G304 -- inside() confined path to the workdir
	content, err := os.ReadFile(path)
	if err != nil {
		return acp.ReadTextFileResponse{}, fmt.Errorf("read %s: %w", params.Path, err)
	}
	return acp.ReadTextFileResponse{Content: sliceLines(string(content), params.Line, params.Limit)}, nil
}

// sliceLines applies ACP's optional 1 based line and limit
func sliceLines(content string, line, limit *int64) string {
	if line == nil && limit == nil {
		return content
	}
	lines := strings.Split(content, "\n")
	start := 0
	if line != nil && *line > 0 {
		start = int(min(*line-1, int64(len(lines))))
	}
	end := len(lines)
	if limit != nil && *limit > 0 {
		end = start + int(min(*limit, int64(end-start)))
	}
	return strings.Join(lines[start:end], "\n")
}

func (c *acpClient) WriteTextFile(_ context.Context, params acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	if !canWriteFiles(c.policy) {
		return acp.WriteTextFileResponse{}, errors.New("writes are not allowed: section permissions are read_only")
	}
	path, err := c.inside(params.Path)
	if err != nil {
		return acp.WriteTextFileResponse{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return acp.WriteTextFileResponse{}, fmt.Errorf("write %s: %w", params.Path, err)
	}
	if err := os.WriteFile(path, []byte(params.Content), 0o600); err != nil {
		return acp.WriteTextFileResponse{}, fmt.Errorf("write %s: %w", params.Path, err)
	}
	return acp.WriteTextFileResponse{}, nil
}

// inside resolves path and refuses anything outside the workdir, symlinks included
func (c *acpClient) inside(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path must be absolute: %s", path)
	}
	resolved, err := resolveExisting(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(c.workdir, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path is outside the workdir: %s", path)
	}
	return resolved, nil
}

// resolveExisting follows symlinks in the longest part of path that exists, then re-adds the rest
func resolveExisting(path string) (string, error) {
	existing, rest := path, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return path, nil
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	return filepath.Join(resolved, rest), nil
}

var errNoTerminal = errors.New("terminals are not offered by this client")

func (c *acpClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, errNoTerminal
}

func (c *acpClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, errNoTerminal
}

func (c *acpClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, errNoTerminal
}

func (c *acpClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, errNoTerminal
}

func (c *acpClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, errNoTerminal
}

// CreateElicitation declines: nobody is watching an unattended part to answer questions
func (c *acpClient) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	c.logf("\n[elicitation] declined, parts run unattended\n")
	return acp.CreateElicitationResponse{Decline: &acp.CreateElicitationDecline{Action: "decline"}}, nil
}

func (c *acpClient) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}
