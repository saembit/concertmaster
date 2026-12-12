//go:build unix

package instrument

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSandboxArgsAreLockedDown(t *testing.T) {
	req := RunRequest{
		PartID: "part_ABC", LeaseEpoch: 3, Workdir: "/w", Run: "make test",
		Env:     map[string]string{"GOFLAGS": "-mod=mod", "CM_CHAIR_TOKEN": "leak"},
		Sandbox: &Sandbox{Image: "golang:1.26", Network: NetworkDeny, Memory: "2g", CPUs: 1.5},
	}
	args := sandboxArgs(req, "chair_a", "/tmp/cid")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--network none", "--cap-drop ALL", "no-new-privileges", "--name cm-part_abc-3", "type=bind,src=/w,dst=/work", "--label cm.chair=chair_a",
		"--memory 2g", "--cpus 1.5", "--env GOFLAGS=-mod=mod", "-- golang:1.26 /bin/sh -c make test",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if strings.Contains(joined, "leak") {
		t.Fatal("chair token passed into the container")
	}
	req.Sandbox.Network = NetworkOpen
	if !slices.Contains(sandboxArgs(req, "chair_a", "/tmp/cid"), "bridge") {
		t.Fatal("open network not bridged")
	}
}

func TestSandboxWithoutRuntimeIsRefused(t *testing.T) {
	_, err := Shell{}.Run(context.Background(), RunRequest{Run: "true", Workdir: t.TempDir(), Sandbox: &Sandbox{Image: "x"}})
	if err == nil {
		t.Fatal("sandboxed part ran without a runtime")
	}
}

// testImage is any small local image with /bin/sh; the test skips when docker or the image is missing
const testImage = "debian:12-slim"

func dockerOrSkip(t *testing.T) string {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil || exec.Command(docker, "image", "inspect", testImage).Run() != nil {
		t.Skip("docker or " + testImage + " not available")
	}
	return docker
}

func TestSandboxRunsInContainer(t *testing.T) {
	docker := dockerOrSkip(t)
	dir := t.TempDir()
	shell := Shell{Runtime: docker}
	res, err := shell.Run(context.Background(), RunRequest{
		PartID: "part_sbx", LeaseEpoch: 1, Workdir: dir, Timeout: time.Minute,
		Env:     map[string]string{"GREETING": "hi"},
		Run:     `echo "$GREETING" > out.txt; test -z "$CM_CHAIR_TOKEN"; ! getent hosts example.com`,
		Sandbox: &Sandbox{Image: testImage, Network: NetworkDeny},
	})
	if err != nil || res.Reason != ReasonOK {
		t.Fatalf("reason %s err %v output %s", res.Reason, err, res.Output)
	}
	got, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil || strings.TrimSpace(string(got)) != "hi" {
		t.Fatalf("out.txt %q %v", got, err)
	}
	info, err := os.Stat(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if owner := fileOwner(info); owner != os.Getuid() {
		t.Fatalf("file owned by %d, want chair uid %d", owner, os.Getuid())
	}
}

func TestSandboxTimeoutRemovesContainer(t *testing.T) {
	docker := dockerOrSkip(t)
	req := RunRequest{
		PartID: "part_slow", LeaseEpoch: 1, Workdir: t.TempDir(), Timeout: 2 * time.Second, Run: "sleep 60",
		Sandbox: &Sandbox{Image: testImage, Network: NetworkDeny},
	}
	res, _ := Shell{Runtime: docker, TerminateWait: 2 * time.Second}.Run(context.Background(), req)
	if res.Reason != ReasonTimeout {
		t.Fatalf("reason %s", res.Reason)
	}
	out, _ := exec.Command(docker, "ps", "--all", "--quiet", "--filter", "name="+containerName(req)).Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Fatal("container left behind after timeout")
	}
}

func TestMissingImageIsARuntimeFailure(t *testing.T) {
	docker := dockerOrSkip(t)
	_, err := Shell{Runtime: docker, Owner: "chair_t"}.Run(context.Background(), RunRequest{
		PartID: "part_noimg", LeaseEpoch: 1, Workdir: t.TempDir(), Run: "true", Timeout: time.Minute,
		Sandbox: &Sandbox{Image: "cm-test-no-such-image:never", Network: NetworkDeny},
	})
	if !errors.Is(err, ErrRuntime) {
		t.Fatalf("err %v", err)
	}
}

func TestLeftoversAreOnlyOurOwn(t *testing.T) {
	docker := dockerOrSkip(t)
	start := func(name, owner string) {
		out, err := exec.Command(docker, "run", "-d", "--name", name, "--label", OwnerLabel+"="+owner, testImage, "sleep", "60").CombinedOutput()
		if err != nil {
			t.Fatalf("start %s: %v %s", name, err, out)
		}
		t.Cleanup(func() { _ = exec.Command(docker, "rm", "--force", name).Run() })
	}
	start("cm-part_mine-1", "chair_mine")
	start("cm-part_theirs-1", "chair_theirs")
	if err := RemoveLeftovers(context.Background(), docker, "chair_mine"); err != nil {
		t.Fatal(err)
	}
	if exec.Command(docker, "inspect", "cm-part_mine-1").Run() == nil {
		t.Error("own leftover survived")
	}
	if exec.Command(docker, "inspect", "cm-part_theirs-1").Run() != nil {
		t.Error("another chair's container was removed")
	}
}

func TestCommandExiting125IsAnOrdinaryFailure(t *testing.T) {
	docker := dockerOrSkip(t)
	res, err := Shell{Runtime: docker, Owner: "chair_t"}.Run(context.Background(), RunRequest{
		PartID: "part_125", LeaseEpoch: 1, Workdir: t.TempDir(), Run: "echo bisect skip; exit 125", Timeout: time.Minute,
		Sandbox: &Sandbox{Image: testImage, Network: NetworkDeny},
	})
	if err != nil || res.Reason != ReasonFailed || res.ExitCode != 125 {
		t.Fatalf("reason %s exit %d err %v", res.Reason, res.ExitCode, err)
	}
}
