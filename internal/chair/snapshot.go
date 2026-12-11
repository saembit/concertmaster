package chair

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Snapshot tuning
const (
	DefaultMaxDiffBytes = 1 << 20
	gitTimeout          = 2 * time.Minute
)

// snapshotter records what each part changed in its workdir. It keeps its own git dir outside
// the workdir, so a repository the section checked out is never touched
type snapshotter struct {
	git      string
	root     string
	maxBytes int

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// newSnapshotter returns nil when git is not installed, which turns diff capture off
func newSnapshotter(root string, maxBytes int) (*snapshotter, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("git not found on PATH")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxDiffBytes
	}
	return &snapshotter{git: git, root: root, maxBytes: maxBytes, locks: map[string]*sync.Mutex{}}, nil
}

// diffResult is the captured diff of one part
type diffResult struct {
	content     string
	isTruncated bool
}

// baseline is where a part started: the workdir's commit and one per nested repository, keyed by
// path relative to the workdir
type baseline struct {
	root   string
	nested map[string]string
}

// Limits on nested repository discovery, which walks the workdir every part
const (
	maxNestedDepth = 4
	maxNestedRepos = 32
)

// lockFor serializes git calls per workdir; parts of one performance share it
func (s *snapshotter) lockFor(workdir string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, isFound := s.locks[workdir]
	if !isFound {
		lock = &sync.Mutex{}
		s.locks[workdir] = lock
	}
	return lock
}

// tree is one work tree with the snapshot git dir that tracks it
type tree struct {
	gitDir string
	dir    string
	// rel is the path inside the workdir, "" for the workdir itself
	rel string
}

func (s *snapshotter) rootTree(workdir string) tree {
	return tree{gitDir: filepath.Join(s.root, ".cm-snapshots", filepath.Base(workdir)+".git"), dir: workdir}
}

func (s *snapshotter) nestedTree(workdir, rel string) tree {
	sum := sha256.Sum256([]byte(rel))
	name := hex.EncodeToString(sum[:8]) + ".git"
	return tree{gitDir: filepath.Join(s.root, ".cm-snapshots", filepath.Base(workdir)+".nested", name), dir: filepath.Join(workdir, rel), rel: rel}
}

// begin snapshots the workdir and every repository nested in it. A rerun of the same attempt, after
// an interruption or rate limit, reuses the attempt's first baseline so its earlier edits stay in the diff
func (s *snapshotter) begin(ctx context.Context, workdir, partID string, attempt int) (baseline, error) {
	lock := s.lockFor(workdir)
	lock.Lock()
	defer lock.Unlock()
	ref := fmt.Sprintf("refs/cm/%s-%d", partID, attempt)
	nested := discoverRepos(workdir)
	root := s.rootTree(workdir)
	rootSHA, err := s.baselineOf(ctx, root, ref, "baseline "+partID, nested)
	if err != nil {
		return baseline{}, err
	}
	b := baseline{root: rootSHA, nested: map[string]string{}}
	for _, rel := range nested {
		sha, err := s.baselineOf(ctx, s.nestedTree(workdir, rel), ref, "baseline "+partID, nil)
		if err != nil {
			return baseline{}, err
		}
		b.nested[rel] = sha
	}
	return b, nil
}

// baselineOf returns the commit ref already names, or commits the tree now and points ref at it
func (s *snapshotter) baselineOf(ctx context.Context, t tree, ref, message string, exclude []string) (string, error) {
	if err := s.ensureRepo(ctx, t); err != nil {
		return "", err
	}
	if sha, err := s.run(ctx, t, nil, "rev-parse", "--verify", "--quiet", ref); err == nil {
		return strings.TrimSpace(sha), nil
	}
	sha, err := s.commit(ctx, t, message, exclude)
	if err != nil {
		return "", err
	}
	_, err = s.run(ctx, t, nil, "update-ref", ref, sha)
	return sha, err
}

// finish diffs every tree against the part's baseline, then commits, so the next part starts clean.
// Parts running at once in the same workdir see each other's edits in their diffs
func (s *snapshotter) finish(ctx context.Context, workdir string, b baseline, message string) (diffResult, error) {
	lock := s.lockFor(workdir)
	lock.Lock()
	defer lock.Unlock()
	nested := discoverRepos(workdir)
	out := &cappedBuffer{limit: s.maxBytes}
	if err := s.diffTree(ctx, s.rootTree(workdir), b.root, message, nested, out); err != nil {
		return diffResult{}, err
	}
	for _, rel := range nested {
		t := s.nestedTree(workdir, rel)
		sha, isKnown := b.nested[rel]
		if !isKnown {
			// Cloned or created during this part; its contents are the starting point, not a change
			_, _ = fmt.Fprintf(out, "# new repository at %s; later parts diff against it\n", rel)
			if err := s.ensureRepo(ctx, t); err != nil {
				return diffResult{}, err
			}
			if _, err := s.commit(ctx, t, message, nil); err != nil {
				return diffResult{}, err
			}
			continue
		}
		if err := s.diffTree(ctx, t, sha, message, nil, out); err != nil {
			return diffResult{}, err
		}
	}
	return diffResult{content: out.String(), isTruncated: out.isTruncated}, nil
}

func (s *snapshotter) diffTree(ctx context.Context, t tree, base, message string, exclude []string, out io.Writer) error {
	if _, err := s.run(ctx, t, nil, append([]string{"add", "-A", "--", "."}, excludeSpecs(exclude)...)...); err != nil {
		return err
	}
	args := []string{"diff", "--cached", "--no-color", "--no-ext-diff", "--ignore-submodules=all"}
	if t.rel != "" {
		args = append(args, "--src-prefix=a/"+t.rel+"/", "--dst-prefix=b/"+t.rel+"/")
	}
	if _, err := s.run(ctx, t, out, append(args, base)...); err != nil {
		return err
	}
	_, err := s.commit(ctx, t, message, exclude)
	return err
}

func (s *snapshotter) ensureRepo(ctx context.Context, t tree) error {
	if _, err := os.Stat(t.gitDir); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(t.gitDir), 0o750); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	_, err := s.run(ctx, t, nil, "init", "-q")
	return err
}

// commit records the tree, leaving nested repositories to their own snapshots
func (s *snapshotter) commit(ctx context.Context, t tree, message string, exclude []string) (string, error) {
	if _, err := s.run(ctx, t, nil, append([]string{"add", "-A", "--", "."}, excludeSpecs(exclude)...)...); err != nil {
		return "", err
	}
	if _, err := s.run(ctx, t, nil, "commit", "-q", "--allow-empty", "--no-verify", "-m", message); err != nil {
		return "", err
	}
	sha, err := s.run(ctx, t, nil, "rev-parse", "HEAD")
	return strings.TrimSpace(sha), err
}

func excludeSpecs(paths []string) []string {
	specs := make([]string, 0, len(paths))
	for _, p := range paths {
		specs = append(specs, ":(exclude,literal)"+p)
	}
	return specs
}

// discoverRepos lists directories under workdir that hold their own .git, shallowest first
func discoverRepos(workdir string) []string {
	var found []string
	_ = filepath.WalkDir(workdir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || len(found) >= maxNestedRepos {
			return filepath.SkipDir
		}
		if !d.IsDir() || path == workdir {
			return nil
		}
		rel, relErr := filepath.Rel(workdir, path)
		if relErr != nil || d.Name() == ".git" {
			return filepath.SkipDir
		}
		if strings.Count(rel, string(filepath.Separator)) >= maxNestedDepth {
			return filepath.SkipDir
		}
		if _, statErr := os.Lstat(filepath.Join(path, ".git")); statErr == nil {
			found = append(found, filepath.ToSlash(rel))
			// Its insides belong to its own snapshot
			return filepath.SkipDir
		}
		return nil
	})
	sort.Strings(found)
	return found
}

// run calls git on a snapshot repo with t as its work tree; stdout goes to out when given
func (s *snapshotter) run(ctx context.Context, t tree, out io.Writer, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	full := append([]string{"--git-dir", t.gitDir, "--work-tree", t.dir,
		"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	cmd := exec.CommandContext(ctx, s.git, full...)
	cmd.Dir = t.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=concertmaster", "GIT_AUTHOR_EMAIL=chair@concertmaster.invalid",
		"GIT_COMMITTER_NAME=concertmaster", "GIT_COMMITTER_EMAIL=chair@concertmaster.invalid", "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if out != nil {
		cmd.Stdout = out
	}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// cappedBuffer keeps the first limit bytes and notes that it dropped the rest
type cappedBuffer struct {
	limit       int
	buf         bytes.Buffer
	isTruncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.limit - c.buf.Len()
	if room <= 0 {
		c.isTruncated = c.isTruncated || len(p) > 0
		return len(p), nil
	}
	if len(p) > room {
		c.buf.Write(p[:room])
		c.isTruncated = true
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}

func (c *cappedBuffer) String() string { return c.buf.String() }
