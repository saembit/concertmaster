package chair

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func newTestSnapshotter(t *testing.T, maxBytes int) (*snapshotter, string) {
	t.Helper()
	root := t.TempDir()
	snap, err := newSnapshotter(root, maxBytes)
	if err != nil {
		t.Skip(err)
	}
	workdir := filepath.Join(root, "perf_1")
	if err := os.MkdirAll(workdir, 0o750); err != nil {
		t.Fatal(err)
	}
	return snap, workdir
}

func TestSnapshotCapturesPartChanges(t *testing.T) {
	ctx := context.Background()
	snap, workdir := newTestSnapshotter(t, 0)
	if err := os.WriteFile(filepath.Join(workdir, "keep.txt"), []byte("before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, err := snap.begin(ctx, workdir, "part_1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "keep.txt"), []byte("after\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "new.txt"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := snap.finish(ctx, workdir, base, "part_1 done")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-before", "+after", "new.txt", "+hi"} {
		if !strings.Contains(got.content, want) {
			t.Fatalf("diff missing %q:\n%s", want, got.content)
		}
	}
	// The next part starts from the committed state, so its diff is empty
	base2, err := snap.begin(ctx, workdir, "part_2", 1)
	if err != nil {
		t.Fatal(err)
	}
	got2, err := snap.finish(ctx, workdir, base2, "part_2 done")
	if err != nil || got2.content != "" {
		t.Fatalf("second diff %q err %v", got2.content, err)
	}
	if _, err := os.Stat(filepath.Join(workdir, ".git")); !os.IsNotExist(err) {
		t.Fatalf("snapshot repo leaked into the workdir: %v", err)
	}
}

func TestSnapshotLeavesWorkdirRepoAlone(t *testing.T) {
	ctx := context.Background()
	snap, workdir := newTestSnapshotter(t, 0)
	// A repo the section made in its workdir keeps its own history
	inner := filepath.Join(workdir, ".git")
	if err := os.MkdirAll(inner, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, err := snap.begin(ctx, workdir, "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snap.finish(ctx, workdir, base, "p"); err != nil {
		t.Fatal(err)
	}
	head, err := os.ReadFile(filepath.Join(inner, "HEAD"))
	if err != nil || string(head) != "ref: refs/heads/main\n" {
		t.Fatalf("workdir .git touched: %q %v", head, err)
	}
}

func TestSnapshotTruncatesLargeDiffs(t *testing.T) {
	ctx := context.Background()
	snap, workdir := newTestSnapshotter(t, 200)
	base, err := snap.begin(ctx, workdir, "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "big.txt"), []byte(strings.Repeat("line\n", 500)), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := snap.finish(ctx, workdir, base, "p")
	if err != nil {
		t.Fatal(err)
	}
	if !got.isTruncated || len(got.content) != 200 {
		t.Fatalf("truncated %v len %d", got.isTruncated, len(got.content))
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func TestSnapshotSeesEditsInsideNestedRepo(t *testing.T) {
	ctx := context.Background()
	snap, workdir := newTestSnapshotter(t, 0)
	repo := filepath.Join(workdir, "repo")
	if err := os.MkdirAll(repo, 0o750); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "f.go"), []byte("package f\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-qm", "init")

	base, err := snap.begin(ctx, workdir, "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "f.go"), []byte("package f\n\nfunc F() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The agent even commits its work in the nested repo
	gitIn(t, repo, "commit", "-qam", "agent")
	got, err := snap.finish(ctx, workdir, base, "p")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.content, "b/repo/f.go") || !strings.Contains(got.content, "+func F() {}") {
		t.Fatalf("nested edit missing from diff:\n%s", got.content)
	}
	if strings.Contains(got.content, "Subproject commit") {
		t.Fatalf("diff shows a gitlink instead of the change:\n%s", got.content)
	}
}

func TestSnapshotNotesNewNestedRepo(t *testing.T) {
	ctx := context.Background()
	snap, workdir := newTestSnapshotter(t, 0)
	base, err := snap.begin(ctx, workdir, "clone", 1)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(workdir, "cloned")
	if err := os.MkdirAll(repo, 0o750); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "big.txt"), []byte("lots of upstream code\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := snap.finish(ctx, workdir, base, "clone")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.content, "new repository at cloned") || strings.Contains(got.content, "upstream code") {
		t.Fatalf("diff = %q", got.content)
	}
	// The next part diffs the clone against what this part left
	base2, err := snap.begin(ctx, workdir, "edit", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "big.txt"), []byte("patched\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got2, err := snap.finish(ctx, workdir, base2, "edit")
	if err != nil || !strings.Contains(got2.content, "+patched") {
		t.Fatalf("diff = %q err %v", got2.content, err)
	}
}

func TestSnapshotRerunKeepsEarlierEdits(t *testing.T) {
	ctx := context.Background()
	snap, workdir := newTestSnapshotter(t, 0)
	first, err := snap.begin(ctx, workdir, "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "a.txt"), []byte("first run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := snap.finish(ctx, workdir, first, "p interrupted"); err != nil {
		t.Fatal(err)
	}
	// Same part, same attempt, after an interruption
	again, err := snap.begin(ctx, workdir, "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "b.txt"), []byte("second run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := snap.finish(ctx, workdir, again, "p")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.content, "+first run") || !strings.Contains(got.content, "+second run") {
		t.Fatalf("rerun diff lost earlier edits:\n%s", got.content)
	}
}
