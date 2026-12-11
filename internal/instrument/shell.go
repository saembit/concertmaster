//go:build unix

package instrument

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	cmd, err := s.command(runCtx, req)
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
	if result.Reason == ReasonCrashed && cmd.ProcessState == nil {
		// The process never started, which is a setup error rather than a run outcome
		return result, runErr
	}
	return result, nil
}

// command is /bin/sh -c on the chair, or the same inside a container when the part is sandboxed
func (s Shell) command(ctx context.Context, req RunRequest) (*exec.Cmd, error) {
	if req.Sandbox == nil {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", req.Run)
		cmd.Dir = req.Workdir
		cmd.Env = mergeEnv(req.Env)
		return cmd, nil
	}
	if s.Runtime == "" {
		return nil, errors.New("shell: this part wants a sandbox and this chair has no container runtime")
	}
	cmd := exec.CommandContext(ctx, s.Runtime, sandboxArgs(req)...)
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

// secretEnv are the chair's own credentials; a part, and any agent in it, must never see them
var secretEnv = map[string]bool{"CM_CHAIR_TOKEN": true, "CM_OPERATOR_TOKEN": true, "CM_TOKEN": true}

// mergeEnv is the chair's environment minus its secrets, plus the section's env
func mergeEnv(extra map[string]string) []string {
	env := make([]string, 0, len(extra)+32)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if !secretEnv[key] {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		if !secretEnv[k] {
			env = append(env, k+"="+v)
		}
	}
	return env
}
