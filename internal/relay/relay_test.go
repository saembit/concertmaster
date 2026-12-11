package relay

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func newRelay(t *testing.T) (*Relay, string) {
	t.Helper()
	r, err := New(t.TempDir(), Options{AllowLocal: true})
	if err != nil {
		t.Skip(err)
	}
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	return r, srv.URL
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitFails(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("git %v succeeded, want failure", args)
	}
	return string(out)
}

// upstream makes a local repo with one commit, standing in for GitHub
func upstream(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("upstream\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-qm", "init")
	return dir, git(t, dir, "rev-parse", "HEAD")
}

func TestFetchBaseThenPushAndFetchOverHTTP(t *testing.T) {
	ctx := context.Background()
	r, url := newRelay(t)
	src, sha := upstream(t)
	got, err := r.FetchBase(ctx, "default", "perf_1", src, "main")
	if err != nil || got != sha {
		t.Fatalf("base %s err %v, want %s", got, err, sha)
	}
	remote := url + RepoPath("default")
	work := t.TempDir()
	git(t, work, "init", "-q")
	git(t, work, "fetch", "-q", remote, BaseRef("perf_1"))
	git(t, work, "checkout", "-q", "--detach", "FETCH_HEAD")
	if err := os.WriteFile(filepath.Join(work, "new.txt"), []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", ".")
	git(t, work, "commit", "-qm", "part")
	head := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", remote, "HEAD:"+PartRef("perf_1", "part_a", 1))

	other := t.TempDir()
	git(t, other, "init", "-q")
	git(t, other, "fetch", "-q", remote, PartRef("perf_1", "part_a", 1))
	if got := git(t, other, "rev-parse", "FETCH_HEAD"); got != head {
		t.Fatalf("fetched %s want %s", got, head)
	}
}

func TestPushOutsidePerfNamespaceRejected(t *testing.T) {
	ctx := context.Background()
	r, url := newRelay(t)
	if err := r.Ensure(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	src, _ := upstream(t)
	out := gitFails(t, src, "push", url+RepoPath("default"), "HEAD:refs/heads/main")
	if !strings.Contains(out, "only refs/cm/perf/") {
		t.Fatalf("push output: %s", out)
	}
}

func TestBadProjectsAndUpstreams(t *testing.T) {
	ctx := context.Background()
	r, _ := newRelay(t)
	if err := r.Ensure(ctx, "../etc"); err == nil {
		t.Fatal("path traversal project accepted")
	}
	if _, err := r.FetchBase(ctx, "default", "perf_x", filepath.Join(t.TempDir(), "missing"), "main"); err == nil {
		t.Fatal("missing upstream accepted")
	}
	for path, want := range map[string]bool{
		"/git/default.git/info/refs": true,
		"/git/../x.git/info/refs":    false,
		"/git/default/info/refs":     false,
		"/api/x":                     false,
	} {
		if _, ok := ProjectOf(path); ok != want {
			t.Errorf("ProjectOf(%s) = %v", path, ok)
		}
	}
}

func TestCheckpointRefsNeverMove(t *testing.T) {
	ctx := context.Background()
	r, url := newRelay(t)
	src, _ := upstream(t)
	if _, err := r.FetchBase(ctx, "default", "perf_1", src, "main"); err != nil {
		t.Fatal(err)
	}
	remote := url + RepoPath("default")
	ref := PartRef("perf_1", "part_a", 1)
	git(t, src, "push", "-q", remote, "HEAD:"+ref)
	git(t, src, "commit", "-q", "--allow-empty", "-m", "stale")
	out := gitFails(t, src, "push", "--force", remote, "HEAD:"+ref)
	if !strings.Contains(out, "never move") {
		t.Fatalf("push output: %s", out)
	}
}

func TestLocalUpstreamsNeedOptIn(t *testing.T) {
	r, err := New(t.TempDir(), Options{})
	if err != nil {
		t.Skip(err)
	}
	src, _ := upstream(t)
	if _, err := r.FetchBase(context.Background(), "default", "perf_1", src, "main"); err == nil {
		t.Fatal("local upstream fetched without AllowLocal")
	}
}

func TestEnsureRepairsHalfMadeRepo(t *testing.T) {
	ctx := context.Background()
	r, url := newRelay(t)
	dir := filepath.Join(r.root, "default.git")
	git(t, t.TempDir(), "init", "-q", "--bare", dir)
	if err := r.Ensure(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	src, _ := upstream(t)
	out := gitFails(t, src, "push", url+RepoPath("default"), "HEAD:refs/heads/main")
	if !strings.Contains(out, "only refs/cm/perf/") {
		t.Fatalf("push guard missing after repair: %s", out)
	}
}
