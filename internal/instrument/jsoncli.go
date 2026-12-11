//go:build unix

package instrument

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// maxStreamLine caps one JSON line from an agent CLI; tool results can be large
const maxStreamLine = 16 << 20

// streamParser reads an agent CLI's JSON lines and keeps what matters for the result
type streamParser interface {
	// Line handles one stdout line; text worth showing goes to out
	Line(line []byte, out io.Writer)
	// Outcome reports usage, whether the agent said it failed, and the provider error text if any
	Outcome() (usage Usage, isError bool, errText string)
}

// CLIAgent runs an agent CLI in headless JSON streaming mode, prompt on stdin, one process per part
type CLIAgent struct {
	InstrumentName string
	// Args builds the command line for a request; the first element is the binary
	Args func(req RunRequest) []string
	// NewParser makes a fresh parser per run
	NewParser func() streamParser
	// TerminateWait is the grace between SIGTERM and SIGKILL; zero means 10s
	TerminateWait time.Duration
}

// Name returns the instrument name scores use
func (c CLIAgent) Name() string { return c.InstrumentName }

// Run starts the CLI, feeds it the prompt and parses its stream until it exits
func (c CLIAgent) Run(ctx context.Context, req RunRequest) (Result, error) {
	if req.Prompt == "" {
		return Result{}, errors.New(c.Name() + ": empty prompt")
	}
	runCtx, cancelTimeout := withOptionalTimeout(ctx, req.Timeout)
	defer cancelTimeout()

	args := c.Args(req)
	output := newTailBuffer(agentOutputMax)
	stderr := newTailBuffer(stderrMax)
	cmd := exec.CommandContext(runCtx, args[0], args[1:]...)
	cmd.Dir = req.Workdir
	cmd.Env = mergeEnv(req.Env)
	cmd.Stdin = strings.NewReader(req.Prompt)
	cmd.Stderr = io.MultiWriter(output, stderr)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = shellTerminateWait
	if c.TerminateWait > 0 {
		cmd.WaitDelay = c.TerminateWait
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, fmt.Errorf("%s: stdout: %w", c.Name(), err)
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("%s: start: %w", c.Name(), err)
	}
	parser := c.NewParser()
	scanErr := scanLines(stdout, parser, output)
	runErr := cmd.Wait()
	_ = signalGroup(cmd, syscall.SIGKILL)
	if scanErr != nil {
		_, _ = fmt.Fprintf(output, "\n[%s] reading stream: %v\n", c.Name(), scanErr)
	}
	result := Result{Output: output.String(), Duration: time.Since(started), ExitCode: exitCode(cmd)}
	usage, isError, errText := parser.Outcome()
	result.Usage = usage
	if result.Usage.Model == "" {
		result.Usage.Model = req.Model
	}
	// Only the agent's error event and stderr count; the model's own text may mention rate limits
	providerText := errText + "\n" + stderr.String()
	result.Reason = classifyAgent(classify(ctx, runCtx, cmd, runErr), isError, providerText)
	if result.Reason == ReasonRateLimited {
		result.RetryAfter = retryHint(providerText)
	}
	return result, nil
}

// classifyAgent refines the process outcome with what the agent itself reported
func classifyAgent(process Reason, isError bool, text string) Reason {
	if process == ReasonCancelled || process == ReasonTimeout {
		return process
	}
	if (process != ReasonOK || isError) && isRateLimited(text) {
		return ReasonRateLimited
	}
	if process == ReasonOK && isError {
		return ReasonFailed
	}
	return process
}

func scanLines(r io.Reader, parser streamParser, out io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxStreamLine)
	for scanner.Scan() {
		parser.Line(scanner.Bytes(), out)
	}
	if err := scanner.Err(); err != nil {
		// Drain the rest so the process never blocks on a full pipe
		_, _ = io.Copy(io.Discard, r)
		return err
	}
	return nil
}
