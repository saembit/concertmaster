package e2e

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
)

func TestSandboxedSectionRunsOnDockerChair(t *testing.T) {
	docker, err := exec.LookPath("docker")
	if err != nil || exec.Command(docker, "image", "inspect", "debian:12-slim").Run() != nil {
		t.Skip("docker or debian:12-slim not available")
	}
	srv := startServerWith(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second, withRelay(t))
	startChairWith(t, srv.addr, chairSpec{id: "chair_plain", isRelay: true})
	startChairWith(t, srv.addr, chairSpec{id: "chair_docker", labels: []string{"docker"}, isRelay: true, runtime: docker})
	score := `
name: boxed
sections:
  - {name: write, instrument: shell, run: "echo hello > in.txt"}
  - name: check
    instrument: shell
    needs: [write]
    run: "test -f /.dockerenv && grep -q hello in.txt && echo boxed > out.txt"
    sandbox: {image: "debian:12-slim"}
`
	id := perform(t, operator(t, srv.addr), score)
	perf := waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 60*time.Second)
	for _, p := range perf.Parts {
		if p.Section == "check" && p.ChairId != "chair_docker" {
			t.Fatalf("sandboxed section ran on %s", p.ChairId)
		}
	}
	if diff := partDiff(t, srv.addr, perf, "check"); !strings.Contains(diff, "out.txt") {
		t.Fatalf("sandbox output missing from diff:\n%s", diff)
	}
}
