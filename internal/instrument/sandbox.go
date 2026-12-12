//go:build unix

package instrument

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Sandbox network policies
const (
	NetworkDeny = "deny"
	NetworkOpen = "open"
	// sandboxPidsLimit stops a fork bomb inside the container from taking the chair down
	sandboxPidsLimit = 1024
	sandboxWorkdir   = "/work"
	removeTimeout    = 30 * time.Second
	// ContainerPrefix starts every sandbox container's name
	ContainerPrefix = "cm-"
)

// Sandbox asks for a part to run inside a container
type Sandbox struct {
	Image   string
	Network string
	// Memory is a Docker size like 2g; empty means no limit
	Memory string
	// CPUs caps CPU time in cores; 0 means no limit
	CPUs float64
}

// containerName is unique per lease of a part, so a rerun never collides with a container still going away
func containerName(req RunRequest) string {
	return fmt.Sprintf("%s%s-%d", ContainerPrefix, strings.ToLower(req.PartID), req.LeaseEpoch)
}

// sandboxArgs builds the docker run line. The container sees the workdir at /work and the section's
// env, nothing else from the chair: no chair env, no network unless asked, no capabilities, and the
// chair's own uid so files it writes stay the chair's
func sandboxArgs(req RunRequest, owner, cidFile string) []string {
	sb := req.Sandbox
	network := "none"
	if sb.Network == NetworkOpen {
		network = "bridge"
	}
	args := []string{
		"run", "--rm", "--init", "--name", containerName(req), "--label", OwnerLabel + "=" + owner, "--cidfile", cidFile,
		"--network", network,
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", strconv.Itoa(sandboxPidsLimit),
		"--mount", "type=bind,src=" + req.Workdir + ",dst=" + sandboxWorkdir, "--workdir", sandboxWorkdir,
		"--env", "HOME=/tmp",
	}
	if sb.Memory != "" {
		args = append(args, "--memory", sb.Memory)
	}
	if sb.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(sb.CPUs, 'f', -1, 64))
	}
	for k, v := range req.Env {
		if !isSecretEnv(k) {
			args = append(args, "--env", k+"="+v)
		}
	}
	return append(args, "--", sb.Image, "/bin/sh", "-c", req.Run)
}

// removeContainer makes sure a cancelled or timed out part leaves no container behind; killing the
// docker client does not stop the container on its own
func removeContainer(runtime, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	// A container already gone is the normal case after --rm, so the error says nothing useful
	_ = exec.CommandContext(ctx, runtime, "rm", "--force", name).Run()
}

// RuntimeWorks reports whether a container runtime answers, for chairs deciding to advertise it
func RuntimeWorks(ctx context.Context, runtime string) bool {
	if runtime == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, runtime, "version").Run() == nil
}

// RemoveLeftovers force removes sandbox containers a crashed chair left running; call it before
// any part starts
func RemoveLeftovers(ctx context.Context, runtime, owner string) error {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	filter := "label=" + OwnerLabel + "=" + owner
	out, err := exec.CommandContext(ctx, runtime, "ps", "--all", "--quiet", "--filter", filter).Output()
	if err != nil {
		return fmt.Errorf("list leftover containers: %w", err)
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil
	}
	rm := append([]string{"rm", "--force"}, ids...)
	if err := exec.CommandContext(ctx, runtime, rm...).Run(); err != nil {
		return fmt.Errorf("remove leftover containers: %w", err)
	}
	return nil
}

// OwnerLabel marks which chair started a sandbox container
const OwnerLabel = "cm.chair"

// runtimeExitCode is what docker and podman exit with when they fail before running the command
const runtimeExitCode = 125

// ErrRuntime is the container runtime failing, not the section's command
var ErrRuntime = errors.New("container runtime failed")

func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return lines[len(lines)-1]
}
