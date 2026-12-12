//go:build unix

package instrument

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Shell tuning
const (
	ShellName          = "shell"
	shellOutputMax     = 64 * 1024
	shellTerminateWait = 10 * time.Second
)

// Shell runs a section's run string with /bin/sh -c in its own process group
type Shell struct {
	// TerminateWait is the grace between SIGTERM and SIGKILL, and how long to wait for output
	// pipes after the shell exits; zero means 10s
	TerminateWait time.Duration
	// Runtime is the docker or podman binary for sandboxed parts; empty refuses them
	Runtime string
	// Owner labels this chair's containers, so a chair clears only its own leftovers
	Owner string
}

// Name returns "shell"
func (Shell) Name() string { return ShellName }

// Run executes req.Run and maps the exit to a Result. Cancellation sends SIGTERM to the whole
// process group, then SIGKILL after a grace period
func (s Shell) Run(ctx context.Context, req RunRequest) (Result, error) {
	if req.Run == "" {
		return Result{}, errors.New("shell: empty run")
	}
	runCtx := ctx
	cancelTimeout := func() {}
	if req.Timeout > 0 {
		runCtx, cancelTimeout = context.WithTimeout(ctx, req.Timeout)
	}
	defer cancelTimeout()

	output := newTailBuffer(shellOutputMax)
	cidFile, cleanup, err := s.cidFile(req)
	if err != nil {
		return Result{}, err
	}
	defer cleanup()
	cmd, err := s.command(runCtx, req, cidFile)
	if err != nil {
		return Result{}, err
	}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = shellTerminateWait
	if s.TerminateWait > 0 {
		cmd.WaitDelay = s.TerminateWait
	}

	started := time.Now()
	runErr := cmd.Run()
	// Sweep up anything the command left running in its group
	_ = signalGroup(cmd, syscall.SIGKILL)
	if req.Sandbox != nil {
		removeContainer(s.Runtime, containerName(req))
	}
	result := Result{Output: output.String(), Duration: time.Since(started), ExitCode: exitCode(cmd)}
	result.Reason = classify(ctx, runCtx, cmd, runErr)
	if req.Sandbox != nil && result.ExitCode == runtimeExitCode && result.Reason == ReasonFailed && !wasCreated(cidFile) {
		// 125 with no container created is the runtime failing: no image, a bad flag, the daemon
		// down. A command that exits 125 itself ran in a container, so it stays an ordinary failure
		return result, fmt.Errorf("%w: %s", ErrRuntime, lastLine(result.Output))
	}
	if result.Reason == ReasonCrashed && cmd.ProcessState == nil {
		// The process never started, which is a setup error rather than a run outcome
		return result, runErr
	}
	return result, nil
}

// command is /bin/sh -c on the chair, or the same inside a container when the part is sandboxed
func (s Shell) command(ctx context.Context, req RunRequest, cidFile string) (*exec.Cmd, error) {
	if req.Sandbox == nil {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", req.Run)
		cmd.Dir = req.Workdir
		cmd.Env = mergeEnv(req.Env)
		return cmd, nil
	}
	if s.Runtime == "" {
		return nil, errors.New("shell: this part wants a sandbox and this chair has no container runtime")
	}
	if strings.ContainsAny(req.Workdir, ",\n") {
		return nil, fmt.Errorf("%w: work dir %q holds a comma or newline, which a bind mount cannot take", ErrRuntime, req.Workdir)
	}
	cmd := exec.CommandContext(ctx, s.Runtime, sandboxArgs(req, s.Owner, cidFile)...)
	cmd.Dir = req.Workdir
	// The runtime client itself gets the chair's env minus secrets; the container gets only the section's
	cmd.Env = mergeEnv(nil)
	return cmd, nil
}

func classify(parent, run context.Context, cmd *exec.Cmd, runErr error) Reason {
	// A clean exit wins even when cancellation raced it, so finished work is never re-run
	if runErr == nil {
		return ReasonOK
	}
	// The shell exited 0 but a background child kept the output pipe open past WaitDelay
	if errors.Is(runErr, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return ReasonOK
	}
	if parent.Err() != nil {
		return ReasonCancelled
	}
	if errors.Is(run.Err(), context.DeadlineExceeded) {
		return ReasonTimeout
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		if status, isWait := exitErr.Sys().(syscall.WaitStatus); isWait && status.Signaled() {
			return ReasonCrashed
		}
		return ReasonFailed
	}
	return ReasonCrashed
}

func signalGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func exitCode(cmd *exec.Cmd) int {
	if cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

// isSecretEnv covers every CM_ variable: chair and operator tokens, and in cm dev the server's
// GitHub token and webhook secret too. A part, and any agent in it, must never see them
func isSecretEnv(key string) bool {
	return strings.HasPrefix(strings.ToUpper(key), "CM_")
}

// mergeEnv is the chair's environment minus its secrets, plus the section's env
func mergeEnv(extra map[string]string) []string {
	env := make([]string, 0, len(extra)+32)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if !isSecretEnv(key) {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		if !isSecretEnv(k) {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// cidFile names where the runtime writes the container id once it creates the container, in a
// fresh temp dir since the runtime refuses an existing file; empty for unsandboxed parts
func (s Shell) cidFile(req RunRequest) (string, func(), error) {
	if req.Sandbox == nil {
		return "", func() {}, nil
	}
	dir, err := os.MkdirTemp("", "cm-cid-")
	if err != nil {
		return "", nil, fmt.Errorf("%w: cid dir: %w", ErrRuntime, err)
	}
	return filepath.Join(dir, "cid"), func() { _ = os.RemoveAll(dir) }, nil
}

func wasCreated(cidFile string) bool {
	info, err := os.Stat(cidFile)
	return err == nil && info.Size() > 0
}
