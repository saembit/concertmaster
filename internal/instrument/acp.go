//go:build unix

package instrument

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// ACP tuning
const (
	agentOutputMax = 64 * 1024
	// acpCancelGrace is how long an agent gets to wind down after session/cancel before its group is killed
	acpCancelGrace  = 10 * time.Second
	acpSetupTimeout = 2 * time.Minute
)

// ACP runs an agent that speaks the Agent Client Protocol over stdio, one session per part
type ACP struct {
	// InstrumentName is what scores call it, like claude-code
	InstrumentName string
	// Command is the agent binary and its arguments
	Command []string
	// CancelGrace overrides acpCancelGrace, for tests
	CancelGrace time.Duration
	// ModelEnv names an environment variable that picks the model, for adapters that offer no model option
	ModelEnv string
}

// Name returns the instrument name scores use
func (a ACP) Name() string { return a.InstrumentName }

// Run starts the agent in the workdir, opens a session, sends the prompt and waits for the turn to end
func (a ACP) Run(ctx context.Context, req RunRequest) (Result, error) {
	if len(a.Command) == 0 {
		return Result{}, errors.New(a.InstrumentName + ": no agent command configured")
	}
	if req.Prompt == "" {
		return Result{}, errors.New(a.InstrumentName + ": empty prompt")
	}
	runCtx, cancelTimeout := withOptionalTimeout(ctx, req.Timeout)
	defer cancelTimeout()

	output := newTailBuffer(agentOutputMax)
	client, err := newACPClient(req.Workdir, req.Permissions, output)
	if err != nil {
		return Result{}, err
	}
	if req.Model != "" && a.ModelEnv != "" {
		req.Env = withEnv(req.Env, a.ModelEnv, req.Model)
	}
	cmd := agentCommand(a.Command, req, io.MultiWriter(output, client.stderr))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, fmt.Errorf("%s: stdin: %w", a.Name(), err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, fmt.Errorf("%s: stdout: %w", a.Name(), err)
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("%s: start agent: %w", a.Name(), err)
	}
	conn := acp.NewClientSideConnection(client, stdin, stdout)
	conn.SetLogger(quietLogger)
	turn := a.session(ctx, runCtx, conn, client, req)

	// End the agent: close its input, then make sure nothing in its group survives
	_ = stdin.Close()
	_ = signalGroup(cmd, syscall.SIGTERM)
	waitErr := waitWithin(cmd, a.cancelGrace())
	_ = signalGroup(cmd, syscall.SIGKILL)

	result := Result{
		Reason: turn.reason, Output: output.String(), Duration: time.Since(started), ExitCode: exitCode(cmd),
		Usage: turn.usage, RetryAfter: turn.retryAfter,
	}
	result.Usage.CostMicros = client.cost()
	if result.Usage.Model == "" {
		result.Usage.Model = req.Model
	}
	if turn.err != nil {
		result.Output += "\n[" + a.Name() + "] " + turn.err.Error()
		if waitErr != nil {
			result.Output += " (agent exit: " + waitErr.Error() + ")"
		}
	}
	return result, nil
}

func (a ACP) cancelGrace() time.Duration {
	if a.CancelGrace > 0 {
		return a.CancelGrace
	}
	return acpCancelGrace
}

type turnOutcome struct {
	reason     Reason
	usage      Usage
	err        error
	retryAfter time.Duration
}

// session runs initialize, session/new and one prompt turn, cancelling politely when runCtx ends
func (a ACP) session(parent, runCtx context.Context, conn *acp.ClientSideConnection, client *acpClient, req RunRequest) turnOutcome {
	setupCtx, cancelSetup := context.WithTimeout(runCtx, acpSetupTimeout)
	defer cancelSetup()
	_, err := conn.Initialize(setupCtx, acp.InitializeRequest{
		ProtocolVersion:    acp.ProtocolVersionNumber,
		ClientCapabilities: acp.ClientCapabilities{Fs: acp.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true}},
	})
	if err != nil {
		return a.failed(parent, runCtx, conn, client, fmt.Errorf("initialize: %w", err))
	}
	session, err := conn.NewSession(setupCtx, acp.NewSessionRequest{Cwd: client.workdir, McpServers: []acp.McpServer{}})
	if err != nil {
		return a.failed(parent, runCtx, conn, client, fmt.Errorf("new session: %w", err))
	}
	if err := selectModel(setupCtx, conn, session, req.Model); err != nil && a.ModelEnv == "" {
		client.logf("[%s] %v\n", a.Name(), err)
	}
	return a.prompt(parent, runCtx, conn, client, session.SessionId, req.Prompt)
}

// prompt sends the turn. When runCtx ends it sends session/cancel and gives the agent a grace
// period to answer with stopReason cancelled before the call is abandoned
func (a ACP) prompt(parent, runCtx context.Context, conn *acp.ClientSideConnection, client *acpClient, sessionID acp.SessionId, text string) turnOutcome {
	promptCtx, abandon := context.WithCancel(context.WithoutCancel(runCtx))
	defer abandon()
	stopWatch := context.AfterFunc(runCtx, func() {
		notifyCtx, cancel := context.WithTimeout(promptCtx, 5*time.Second)
		_ = conn.Cancel(notifyCtx, acp.CancelNotification{SessionId: sessionID})
		cancel()
		select {
		case <-promptCtx.Done():
		case <-time.After(a.cancelGrace()):
			abandon()
		}
	})
	defer stopWatch()
	resp, err := conn.Prompt(promptCtx, acp.PromptRequest{SessionId: sessionID, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
	if err != nil {
		return a.failed(parent, runCtx, conn, client, fmt.Errorf("prompt: %w", err))
	}
	outcome := turnOutcome{reason: stopReason(resp.StopReason), usage: usageFromACP(resp.Usage)}
	if outcome.reason == ReasonCancelled {
		outcome.reason = interruptedReason(parent, runCtx)
	}
	if outcome.reason == ReasonFailed && isRateLimited(client.stderrText()) {
		outcome.reason = ReasonRateLimited
	}
	if outcome.reason != ReasonOK {
		outcome.err = fmt.Errorf("turn ended with %s", resp.StopReason)
	}
	return outcome
}

// failed classifies an error that ended the session
func (a ACP) failed(parent, runCtx context.Context, conn *acp.ClientSideConnection, client *acpClient, err error) turnOutcome {
	if runCtx.Err() != nil {
		return turnOutcome{reason: interruptedReason(parent, runCtx), err: err}
	}
	if isRateLimited(err.Error()) || isRateLimited(client.stderrText()) {
		return turnOutcome{reason: ReasonRateLimited, err: err, retryAfter: retryHint(err.Error() + "\n" + client.stderrText())}
	}
	// The connection broke under the call, so the agent died rather than answered
	if isClosed(conn.Done()) || strings.Contains(err.Error(), "peer disconnected") {
		return turnOutcome{reason: ReasonCrashed, err: err}
	}
	return turnOutcome{reason: ReasonFailed, err: err}
}

func isClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// quietLogger drops the SDK's connection chatter; outcomes are reported through Result instead
var quietLogger = slog.New(slog.DiscardHandler)

// interruptedReason names why a turn stopped early. Only a cancel from above is a cancel; an agent
// that stopped its own turn failed, so the part retries instead of being cancelled for good
func interruptedReason(parent, runCtx context.Context) Reason {
	switch {
	case parent.Err() != nil:
		return ReasonCancelled
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return ReasonTimeout
	default:
		return ReasonFailed
	}
}

func stopReason(r acp.StopReason) Reason {
	switch r {
	case acp.StopReasonEndTurn:
		return ReasonOK
	case acp.StopReasonCancelled:
		return ReasonCancelled
	default:
		return ReasonFailed
	}
}

func usageFromACP(u *acp.Usage) Usage {
	if u == nil {
		return Usage{}
	}
	out := Usage{TokensIn: u.InputTokens, TokensOut: u.OutputTokens}
	if u.CachedReadTokens != nil {
		out.TokensCacheRead = *u.CachedReadTokens
	}
	if u.CachedWriteTokens != nil {
		out.TokensCacheWrite = *u.CachedWriteTokens
	}
	return out
}

// selectModel sets the session's model config option when the agent offers one and the value is listed
func selectModel(ctx context.Context, conn *acp.ClientSideConnection, session acp.NewSessionResponse, model string) error {
	if model == "" {
		return nil
	}
	for _, opt := range session.ConfigOptions {
		sel := opt.Select
		if sel == nil || sel.Category == nil || *sel.Category != acp.SessionConfigOptionCategoryModel {
			continue
		}
		if !hasSelectValue(sel.Options, model) {
			return fmt.Errorf("model %q is not offered by the agent; keeping %s", model, sel.CurrentValue)
		}
		_, err := conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{
			SessionId: session.SessionId, ConfigId: sel.Id, Value: acp.SessionConfigValueId(model),
		}})
		if err != nil {
			return fmt.Errorf("set model %q: %w", model, err)
		}
		return nil
	}
	return fmt.Errorf("agent offers no model option; model %q ignored", model)
}

func hasSelectValue(options acp.SessionConfigSelectOptions, value string) bool {
	if options.Ungrouped != nil {
		for _, o := range *options.Ungrouped {
			if string(o.Value) == value {
				return true
			}
		}
	}
	if options.Grouped != nil {
		for _, g := range *options.Grouped {
			for _, o := range g.Options {
				if string(o.Value) == value {
					return true
				}
			}
		}
	}
	return false
}

// agentCommand builds the agent process in its own group, with output going to the tail buffer
func agentCommand(command []string, req RunRequest, stderr io.Writer) *exec.Cmd {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = req.Workdir
	cmd.Env = mergeEnv(req.Env)
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A child that left the group can hold stderr open; WaitDelay stops Wait from blocking on it
	cmd.WaitDelay = acpCancelGrace
	return cmd
}

// waitWithin waits for the process, giving up after grace so a wedged agent can't hang the chair
func waitWithin(cmd *exec.Cmd, grace time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(grace):
		_ = signalGroup(cmd, syscall.SIGKILL)
		return <-done
	}
}

// withEnv returns a copy of env with key set, leaving the caller's map alone
func withEnv(env map[string]string, key, value string) map[string]string {
	out := make(map[string]string, len(env)+1)
	for k, v := range env {
		out[k] = v
	}
	out[key] = value
	return out
}

func withOptionalTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}
