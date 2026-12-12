//go:build unix

package instrument

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeACP returns an ACP instrument that runs this test binary as an agent in the given mode
func fakeACP(t *testing.T, mode string) (ACP, RunRequest) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// -test.run=^$ keeps a child that misses the fake agent switch from running every test again
	inst := ACP{InstrumentName: "fake", Command: []string{self, "-test.run=^$"}, CancelGrace: 2 * time.Second}
	req := RunRequest{PartID: "p1", Workdir: t.TempDir(), Prompt: "hello agent", Env: map[string]string{fakeACPEnv: mode}}
	return inst, req
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestACPWorkingTurn(t *testing.T) {
	inst, req := fakeACP(t, "work")
	req.Model = "smart"
	res, err := inst.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonOK {
		t.Fatalf("reason = %s, output %q", res.Reason, res.Output)
	}
	if got := readFile(t, filepath.Join(req.Workdir, "out.txt")); got != "hello agent" {
		t.Fatalf("agent wrote %q through the client", got)
	}
	// Default policy is edit, which denies running commands
	if got := readFile(t, filepath.Join(req.Workdir, "exec.txt")); got != "no" {
		t.Fatalf("execute permission = %q, want no", got)
	}
	if got := readFile(t, filepath.Join(req.Workdir, "model.txt")); got != "smart" {
		t.Fatalf("model set to %q", got)
	}
	u := res.Usage
	if u.TokensIn != 120 || u.TokensOut != 30 || u.TokensCacheRead != 7 || u.CostMicros != 250000 || u.Model != "smart" {
		t.Fatalf("usage = %+v", u)
	}
	if !strings.Contains(res.Output, "all done") || !strings.Contains(res.Output, "denied") {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestACPFullPolicyAllowsExecute(t *testing.T) {
	inst, req := fakeACP(t, "work")
	req.Permissions = PermissionsFull
	if res, err := inst.Run(context.Background(), req); err != nil || res.Reason != ReasonOK {
		t.Fatalf("res %+v err %v", res, err)
	}
	if got := readFile(t, filepath.Join(req.Workdir, "exec.txt")); got != "yes" {
		t.Fatalf("execute permission = %q, want yes", got)
	}
}

func TestACPReadOnlyRefusesWrites(t *testing.T) {
	inst, req := fakeACP(t, "work")
	req.Permissions = PermissionsReadOnly
	res, err := inst.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonFailed {
		t.Fatalf("reason = %s, want failed when the agent's write is refused", res.Reason)
	}
	if _, err := os.Stat(filepath.Join(req.Workdir, "out.txt")); !os.IsNotExist(err) {
		t.Fatalf("read_only agent wrote a file: %v", err)
	}
}

func TestACPWritesOutsideWorkdirRefused(t *testing.T) {
	inst, req := fakeACP(t, "escape")
	res, err := inst.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonOK {
		t.Fatalf("reason = %s; the fake agent ends with refusal when its escape write succeeds", res.Reason)
	}
}

func TestACPCancelEndsTurn(t *testing.T) {
	inst, req := fakeACP(t, "hang")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	started := time.Now()
	res, err := inst.Run(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonCancelled || time.Since(started) > 5*time.Second {
		t.Fatalf("reason %s after %s", res.Reason, time.Since(started))
	}
}

func TestACPTimeout(t *testing.T) {
	inst, req := fakeACP(t, "hang")
	req.Timeout = 500 * time.Millisecond
	res, err := inst.Run(context.Background(), req)
	if err != nil || res.Reason != ReasonTimeout {
		t.Fatalf("reason %s err %v", res.Reason, err)
	}
}

func TestACPAgentDeathIsCrash(t *testing.T) {
	inst, req := fakeACP(t, "die")
	res, err := inst.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonCrashed {
		t.Fatalf("reason = %s, output %q", res.Reason, res.Output)
	}
}

func TestACPRateLimit(t *testing.T) {
	inst, req := fakeACP(t, "ratelimit")
	res, err := inst.Run(context.Background(), req)
	if err != nil || res.Reason != ReasonRateLimited {
		t.Fatalf("reason %s err %v output %q", res.Reason, err, res.Output)
	}
}

func TestInsideWorkdir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	client, err := newACPClient(root, PermissionsEdit, newTailBuffer(1024))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{
		filepath.Join(root, "a.txt"):         true,
		filepath.Join(root, "new/dir/b.txt"): true,
		filepath.Join(root, "../escape"):     false,
		filepath.Join(root, "link", "x.txt"): false,
		"relative.txt":                       false,
		filepath.Join(outside, "direct.txt"): false,
	}
	for path, want := range cases {
		_, err := client.inside(path)
		if got := err == nil; got != want {
			t.Errorf("inside(%s) ok=%v want %v (err %v)", path, got, want, err)
		}
	}
}

func TestToolPolicy(t *testing.T) {
	if toolAllowed(PermissionsReadOnly, "edit") || !toolAllowed(PermissionsReadOnly, "read") {
		t.Fatal("read_only policy wrong")
	}
	if toolAllowed(PermissionsEdit, "execute") || !toolAllowed(PermissionsEdit, "edit") || toolAllowed(PermissionsEdit, "fetch") {
		t.Fatal("edit policy wrong")
	}
	if !toolAllowed(PermissionsFull, "execute") || !toolAllowed(PermissionsFull, "other") {
		t.Fatal("full policy wrong")
	}
	if toolAllowed("", "execute") {
		t.Fatal("empty policy must act like edit")
	}
}

func TestACPModelEnvFallback(t *testing.T) {
	inst, req := fakeACP(t, "work")
	inst.ModelEnv = "FAKE_TEST_MODEL"
	req.Model = "not-offered"
	res, err := inst.Run(context.Background(), req)
	if err != nil || res.Reason != ReasonOK {
		t.Fatalf("res %+v err %v", res, err)
	}
	if strings.Contains(res.Output, "not offered") {
		t.Fatalf("warned even though the model went through the env: %q", res.Output)
	}
	if _, isSet := req.Env["FAKE_TEST_MODEL"]; isSet {
		t.Fatal("Run changed the caller's env map")
	}
}

func TestACPAgentSelfCancelIsFailure(t *testing.T) {
	inst, req := fakeACP(t, "selfcancel")
	res, err := inst.Run(context.Background(), req)
	if err != nil || res.Reason != ReasonFailed {
		t.Fatalf("reason %s err %v; an agent stopping its own turn must retry, not cancel the part", res.Reason, err)
	}
}

func TestACPDeniesToolCallsOutsideWorkdir(t *testing.T) {
	inst, req := fakeACP(t, "location")
	res, err := inst.Run(context.Background(), req)
	if err != nil || res.Reason != ReasonOK {
		t.Fatalf("reason %s err %v; an edit naming /etc/passwd must be denied", res.Reason, err)
	}
}

func TestPartsNeverSeeChairTokens(t *testing.T) {
	t.Setenv("CM_CHAIR_TOKEN", "secret")
	inst, req := fakeACP(t, "env")
	res, err := inst.Run(context.Background(), req)
	if err != nil || res.Reason != ReasonOK {
		t.Fatalf("reason %s err %v; the agent saw CM_CHAIR_TOKEN", res.Reason, err)
	}
	t.Setenv("CM_GITHUB_TOKEN", "ghs_secret")
	t.Setenv("CM_GITHUB_WEBHOOK_SECRET", "hook")
	isKept := false
	for _, kv := range mergeEnv(map[string]string{"CM_OPERATOR_TOKEN": "x", "cm_lower": "y", "KEEP": "1"}) {
		if strings.HasPrefix(strings.ToUpper(kv), "CM_") {
			t.Fatalf("secret leaked into env: %s", kv)
		}
		isKept = isKept || kv == "KEEP=1"
	}
	if !isKept {
		t.Fatal("ordinary env dropped")
	}
}

func TestRetryHint(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cases := map[string]time.Duration{
		"Claude AI usage limit reached|1800003600":      time.Hour,
		"rate limited, try again in 2h 13m":             2*time.Hour + 13*time.Minute,
		"429 Too Many Requests: retry after 90 seconds": 90 * time.Second,
		"Usage limit hit. Resets in 45m.":               45 * time.Minute,
		"overloaded":                                    0,
	}
	for text, want := range cases {
		if got := retryHintAt(text, now); got != want {
			t.Errorf("%q: got %s want %s", text, got, want)
		}
	}
}
