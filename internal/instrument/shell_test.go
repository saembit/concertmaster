//go:build unix

package instrument

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestShellOutcomes(t *testing.T) {
	cases := []struct {
		name   string
		run    string
		limit  time.Duration
		reason Reason
		code   int
	}{
		{"ok", "echo hello", 0, ReasonOK, 0},
		{"failed", "exit 3", 0, ReasonFailed, 3},
		{"timeout", "sleep 5", 100 * time.Millisecond, ReasonTimeout, -1},
		{"signaled", "kill -9 $$", 0, ReasonCrashed, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Shell{}.Run(context.Background(), RunRequest{Run: tc.run, Workdir: t.TempDir(), Timeout: tc.limit})
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if res.Reason != tc.reason || res.ExitCode != tc.code {
				t.Fatalf("got %s/%d, want %s/%d (output %q)", res.Reason, res.ExitCode, tc.reason, tc.code, res.Output)
			}
		})
	}
}

func TestShellEnvWorkdirAndOutput(t *testing.T) {
	dir := t.TempDir()
	res, err := Shell{}.Run(context.Background(), RunRequest{Run: "echo $GREETING; pwd", Workdir: dir, Env: map[string]string{"GREETING": "hi"}})
	if err != nil || res.Reason != ReasonOK {
		t.Fatalf("res %+v err %v", res, err)
	}
	if !strings.Contains(res.Output, "hi") || !strings.Contains(res.Output, dir) {
		t.Fatalf("output %q", res.Output)
	}
}

func TestShellCancelStopsProcessGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	res, err := Shell{}.Run(ctx, RunRequest{Run: "sleep 30 & sleep 30", Workdir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonCancelled || time.Since(started) > 5*time.Second {
		t.Fatalf("reason %s after %s", res.Reason, time.Since(started))
	}
}

func TestTailBufferKeepsEnd(t *testing.T) {
	b := newTailBuffer(5)
	_, _ = b.Write([]byte("hello world"))
	if got := b.String(); got != "[output trimmed]\nworld" {
		t.Fatalf("got %q", got)
	}
}

func TestShellBackgroundChildHoldingOutputStillSucceeds(t *testing.T) {
	sh := Shell{TerminateWait: 200 * time.Millisecond}
	res, err := sh.Run(context.Background(), RunRequest{Run: "sleep 5 & echo ready", Workdir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonOK || !strings.Contains(res.Output, "ready") {
		t.Fatalf("reason %s output %q, want ok", res.Reason, res.Output)
	}
}
