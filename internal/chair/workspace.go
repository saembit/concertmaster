package chair

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
)

// Workspace failure classes the server understands
const (
	classMergeConflict = "merge_conflict"
	classWorkspace     = "workspace"
	// worktreesDir and gitDirsDir sit under the work root; parts only ever see their own worktree
	worktreesDir = "ws"
	gitDirsDir   = ".cm-git"
	// fetchTimeout bounds one fetch from the relay, which may move a whole repository the first time
	fetchTimeout = 10 * time.Minute
)

// Chair side failures the server classifies: a conflict is final, a workspace failure is retried
var (
	errMergeConflict = errors.New("inputs conflict")
	errWorkspace     = errors.New("workspace")
)

// workspaces checks parts out of the server's git relay and pushes their results back. Every
// project gets one bare cache per chair, and every part a fresh worktree borrowing its objects
type workspaces struct {
	git      string
	root     string
	relayURL string
	token    string
	caCert   string
	identity string
	maxBytes int

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// workspace is one part's checkout. Its git dir lives outside the directory the agent works in,
// so nothing the agent writes can become git config that the chair later runs
type workspace struct {
	dir     string
	gitDir  string
	baseSHA string
	spec    *cmv1.Workspace
}

// inTree runs a command against this checkout without credentials
func (w *workspaces) inTree(ctx context.Context, ws workspace, timeout time.Duration, args ...string) (string, error) {
	full := append([]string{"--git-dir", ws.gitDir, "--work-tree", ws.dir}, args...)
	return w.run(ctx, ws.dir, timeout, false, full...)
}

// checkpoint is what a part left on the relay
type checkpoint struct {
	sha     string
	baseSHA string
	diff    diffResult
}

func newWorkspaces(root, relayURL, token, caCert, chairID string, maxBytes int) (*workspaces, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("git not found on PATH")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxDiffBytes
	}
	return &workspaces{
		git: git, root: root, relayURL: strings.TrimRight(relayURL, "/"), token: token, caCert: caCert,
		identity: chairID, maxBytes: maxBytes, locks: map[string]*sync.Mutex{},
	}, nil
}

// prepare fetches the part's inputs into the cache and checks them out in a fresh directory
func (w *workspaces) prepare(ctx context.Context, partID string, attempt int, spec *cmv1.Workspace) (workspace, error) {
	cache, err := w.syncCache(ctx, spec)
	if err != nil {
		return workspace{}, err
	}
	name := fmt.Sprintf("%s-%d", filepath.Base(partID), attempt)
	ws := workspace{dir: filepath.Join(w.root, worktreesDir, name), gitDir: filepath.Join(w.root, gitDirsDir, name+".git"), spec: spec}
	if err := w.remove(ws); err != nil {
		return workspace{}, fmt.Errorf("clear old worktree: %w", err)
	}
	if err := w.initWorktree(ctx, ws, cache); err != nil {
		return ws, err
	}
	start, err := w.startCommit(ctx, cache, spec)
	if err != nil {
		return ws, err
	}
	if start == "" {
		return ws, nil
	}
	if _, err := w.inTree(ctx, ws, gitTimeout, "checkout", "--quiet", "--detach", start); err != nil {
		return ws, err
	}
	if err := w.mergeInputs(ctx, ws, spec.Inputs); err != nil {
		return ws, err
	}
	ws.baseSHA, err = w.revParse(ctx, ws, "HEAD")
	return ws, err
}

// syncCache brings the base and every input into the project's cache. Parts of one project on this
// chair share the cache, so fetches into it take turns
func (w *workspaces) syncCache(ctx context.Context, spec *cmv1.Workspace) (string, error) {
	cache := filepath.Join(w.root, ".cm-cache", cacheName(spec.RepoPath))
	lock := w.lockFor(cache)
	lock.Lock()
	defer lock.Unlock()
	if _, err := os.Stat(filepath.Join(cache, "HEAD")); err != nil {
		if _, err := w.run(ctx, "", gitTimeout, false, "init", "--quiet", "--bare", cache); err != nil {
			return "", err
		}
		if _, err := w.run(ctx, cache, gitTimeout, false, "config", "gc.auto", "0"); err != nil {
			return "", err
		}
	}
	refspecs := []string{}
	if spec.BaseRef != "" {
		refspecs = append(refspecs, "+"+spec.BaseRef+":"+spec.BaseRef)
	}
	for _, in := range spec.Inputs {
		refspecs = append(refspecs, "+"+in.Ref+":"+in.Ref)
	}
	if len(refspecs) == 0 {
		return cache, nil
	}
	args := append([]string{"fetch", "--quiet", "--no-tags", "--", w.relayURL + spec.RepoPath}, refspecs...)
	if _, err := w.run(ctx, cache, fetchTimeout, true, args...); err != nil {
		return "", err
	}
	return cache, nil
}

// initWorktree makes an empty repository that reads objects from the cache instead of copying them
func (w *workspaces) initWorktree(ctx context.Context, ws workspace, cache string) error {
	if err := os.MkdirAll(ws.dir, 0o750); err != nil {
		return fmt.Errorf("create worktree: %w", err)
	}
	if _, err := w.run(ctx, "", gitTimeout, false, "init", "--quiet", "--bare", ws.gitDir); err != nil {
		return err
	}
	// A bare init leaves core.bare on, which would refuse a work tree
	if _, err := w.run(ctx, "", gitTimeout, false, "--git-dir", ws.gitDir, "config", "core.bare", "false"); err != nil {
		return err
	}
	alternates := filepath.Join(ws.gitDir, "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(filepath.Join(cache, "objects")+"\n"), 0o600); err != nil {
		return fmt.Errorf("link worktree to cache: %w", err)
	}
	return nil
}

// startCommit is the first input when there is one, else the workspace base, else nothing
func (w *workspaces) startCommit(ctx context.Context, cache string, spec *cmv1.Workspace) (string, error) {
	for _, in := range spec.Inputs {
		if _, err := w.run(ctx, cache, gitTimeout, false, "cat-file", "-e", in.Sha+"^{commit}"); err != nil {
			return "", fmt.Errorf("checkpoint of %s is not on the relay: %w", in.Section, err)
		}
	}
	if len(spec.Inputs) > 0 {
		return spec.Inputs[0].Sha, nil
	}
	if spec.BaseRef == "" {
		return "", nil
	}
	out, err := w.run(ctx, cache, gitTimeout, false, "rev-parse", "--verify", "--quiet", spec.BaseRef+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve base: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// mergeInputs merges every input after the first; histories from separate root sections are unrelated
func (w *workspaces) mergeInputs(ctx context.Context, ws workspace, inputs []*cmv1.WorkspaceInput) error {
	for _, in := range inputs[min(1, len(inputs)):] {
		out, err := w.inTree(ctx, ws, gitTimeout, "merge", "--quiet", "--no-edit", "--allow-unrelated-histories",
			"-m", "merge "+in.Section, in.Sha)
		if err == nil {
			continue
		}
		conflicts, _ := w.inTree(ctx, ws, gitTimeout, "diff", "--name-only", "--diff-filter=U")
		if _, abortErr := w.inTree(ctx, ws, gitTimeout, "merge", "--abort"); abortErr != nil {
			return fmt.Errorf("merge %s failed and could not be aborted: %w", in.Section, abortErr)
		}
		if strings.TrimSpace(conflicts) == "" {
			return fmt.Errorf("merge %s: %w %s", in.Section, err, out)
		}
		return fmt.Errorf("%w: merging %s touched the same lines in:\n%s", errMergeConflict, in.Section, conflicts)
	}
	return nil
}

// finish commits whatever the part left, diffs it against where it started and pushes it to the relay
func (w *workspaces) finish(ctx context.Context, ws workspace, message string) (checkpoint, error) {
	if _, err := w.inTree(ctx, ws, gitTimeout, "add", "--all"); err != nil {
		return checkpoint{}, err
	}
	if _, err := w.inTree(ctx, ws, gitTimeout, "commit", "--quiet", "--allow-empty", "--no-verify", "-m", message); err != nil {
		return checkpoint{}, err
	}
	sha, err := w.revParse(ctx, ws, "HEAD")
	if err != nil {
		return checkpoint{}, err
	}
	diff, err := w.diff(ctx, ws)
	if err != nil {
		return checkpoint{}, err
	}
	push := []string{"--git-dir", ws.gitDir, "push", "--quiet", "--", w.relayURL + ws.spec.RepoPath, "HEAD:" + ws.spec.PushRef}
	if _, err := w.run(ctx, "", fetchTimeout, true, push...); err != nil {
		return checkpoint{}, err
	}
	return checkpoint{sha: sha, baseSHA: ws.baseSHA, diff: diff}, nil
}

func (w *workspaces) diff(ctx context.Context, ws workspace) (diffResult, error) {
	args := []string{"diff", "--binary", "--no-color", "--no-ext-diff", "--no-textconv", ws.baseSHA, "HEAD"}
	if ws.baseSHA == "" {
		args = []string{"show", "--binary", "--no-color", "--no-ext-diff", "--no-textconv", "--format=", "HEAD"}
	}
	out, err := w.inTree(ctx, ws, gitTimeout, args...)
	if err != nil {
		return diffResult{}, err
	}
	if len(out) <= w.maxBytes {
		return diffResult{content: out}, nil
	}
	return diffResult{content: out[:w.maxBytes], isTruncated: true}, nil
}

// remove deletes a part's worktree and git dir; its commits live on in the relay
func (w *workspaces) remove(ws workspace) error {
	if ws.dir == "" {
		return nil
	}
	return errors.Join(os.RemoveAll(ws.dir), os.RemoveAll(ws.gitDir))
}

// sweep clears worktrees a crashed chair left behind; call it before any part runs
func (w *workspaces) sweep() error {
	return errors.Join(os.RemoveAll(filepath.Join(w.root, worktreesDir)), os.RemoveAll(filepath.Join(w.root, gitDirsDir)))
}

func (w *workspaces) revParse(ctx context.Context, ws workspace, rev string) (string, error) {
	out, err := w.inTree(ctx, ws, gitTimeout, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", rev, err)
	}
	return strings.TrimSpace(out), nil
}

func (w *workspaces) lockFor(key string) *sync.Mutex {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.locks[key] == nil {
		w.locks[key] = &sync.Mutex{}
	}
	return w.locks[key]
}

// run calls git with hooks off, no prompts and no global or system config. Only fetch and push get
// the relay token, through config env so it never shows up in a process listing
func (w *workspaces) run(ctx context.Context, dir string, timeout time.Duration, hasCreds bool, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, w.git, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), w.gitEnv(hasCreds)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func (w *workspaces) gitEnv(hasCreds bool) []string {
	config := [][2]string{
		{"core.hooksPath", os.DevNull},
		{"core.fsmonitor", "false"},
		{"commit.gpgsign", "false"},
		{"user.name", w.identity},
		{"user.email", w.identity + "@concertmaster.invalid"},
		{"protocol.ext.allow", "never"},
	}
	if hasCreds && w.token != "" {
		config = append(config, [2]string{"http.extraHeader", "Authorization: Bearer " + w.token})
	}
	if w.caCert != "" {
		config = append(config, [2]string{"http.sslCAInfo", w.caCert})
	}
	env := []string{
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(len(config)),
	}
	for i, kv := range config {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
	}
	return env
}

// cacheName turns a relay path into a stable directory name
func cacheName(repoPath string) string {
	sum := sha256.Sum256([]byte(repoPath))
	base := strings.TrimSuffix(filepath.Base(repoPath), ".git")
	return base + "-" + hex.EncodeToString(sum[:4]) + ".git"
}
