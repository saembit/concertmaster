// Package relay is the server's git relay: one bare repository per project that chairs fetch
// checkpoints from and push results to, served over smart HTTP by git http-backend
package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi" // #nosec G504 -- Go has stripped the Proxy header from CGI env since 1.6.3
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Timeouts for git work the server does itself
const (
	fetchTimeout = 10 * time.Minute
	localTimeout = time.Minute
	// URLPrefix is where the relay is mounted on the server
	URLPrefix = "/git/"
)

// projectPattern keeps project names usable as one path component
var projectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// preReceive only lets pushes create new refs under the performance namespace, so a chair token
// can never move anything but fresh checkpoints, and never rewrite one
const preReceive = `#!/bin/sh
zero=0000000000000000000000000000000000000000
while read old new ref; do
  case "$ref" in
    refs/cm/perf/*) ;;
    *) echo "concertmaster relay: only refs/cm/perf/ may be pushed, not $ref" >&2; exit 1 ;;
  esac
  case "$old" in
    *[!0]*) echo "concertmaster relay: $ref already exists and checkpoints never move" >&2; exit 1 ;;
  esac
done
`

// Relay owns the bare repositories under root
type Relay struct {
	root       string
	git        string
	backend    string
	allowLocal bool

	mu      sync.Mutex
	ensured map[string]bool
}

// Options tunes a relay
type Options struct {
	// AllowLocal lets a score's workspace be a path or file:// URL on the server; off, only https and
	// ssh upstreams are fetched, so a score cannot read other repositories on the server's disk
	AllowLocal bool
}

// New finds git and git http-backend; a server without git runs without a relay
func New(root string, opts Options) (*Relay, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("git not found on PATH")
	}
	execPath, err := exec.Command(git, "--exec-path").Output()
	if err != nil {
		return nil, fmt.Errorf("git --exec-path: %w", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		return nil, fmt.Errorf("git http-backend not found: %w", err)
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("create relay root: %w", err)
	}
	return &Relay{root: root, git: git, backend: backend, allowLocal: opts.AllowLocal, ensured: map[string]bool{}}, nil
}

// ValidProject reports whether name can be a relay repository
func ValidProject(name string) bool {
	return projectPattern.MatchString(name)
}

// RepoPath is the URL path of a project's repository on the server
func RepoPath(project string) string {
	return URLPrefix + project + ".git"
}

// BaseRef holds the upstream code a performance started from
func BaseRef(performanceID string) string {
	return "refs/cm/perf/" + performanceID + "/base"
}

// PartRef holds what one lease of a part left behind. Every lease gets its own ref and the relay
// refuses to move an existing one, so a chair that lost its lease can never overwrite the winner
func PartRef(performanceID, partID string, leaseEpoch int64) string {
	return fmt.Sprintf("refs/cm/perf/%s/parts/%s/%d", performanceID, partID, leaseEpoch)
}

func (r *Relay) repoDir(project string) string {
	return filepath.Join(r.root, project+".git")
}

// Ensure creates the project's repository and (re)applies its settings and push guard. It runs in
// full once per project per process, so a repo left half made, or made by an older server, is repaired
func (r *Relay) Ensure(ctx context.Context, project string) error {
	if !ValidProject(project) {
		return fmt.Errorf("relay: invalid project name %q", project)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ensured[project] {
		return nil
	}
	if err := r.setup(ctx, r.repoDir(project)); err != nil {
		return err
	}
	r.ensured[project] = true
	return nil
}

func (r *Relay) setup(ctx context.Context, dir string) error {
	if _, err := r.run(ctx, localTimeout, "init", "--quiet", "--bare", dir); err != nil {
		return err
	}
	settings := [][2]string{
		{"http.receivepack", "true"},
		{"uploadpack.allowReachableSHA1InWant", "true"},
		{"receive.denyDeletes", "true"},
	}
	for _, kv := range settings {
		if _, err := r.run(ctx, localTimeout, "--git-dir", dir, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	hook := filepath.Join(dir, "hooks", "pre-receive")
	// The hook must be executable for git to run it
	if err := os.WriteFile(hook, []byte(preReceive), 0o700); err != nil { // #nosec G306
		return fmt.Errorf("relay: write push guard: %w", err)
	}
	return nil
}

// FetchBase copies repo at ref from upstream into the performance's base ref and returns its commit.
// The server's own git credentials reach private upstreams; chairs never need them
func (r *Relay) FetchBase(ctx context.Context, project, performanceID, repo, ref string) (string, error) {
	if err := r.Ensure(ctx, project); err != nil {
		return "", err
	}
	dir := r.repoDir(project)
	target := BaseRef(performanceID)
	args := append([]string{"--git-dir", dir}, r.protocolConfig()...)
	args = append(args, "fetch", "--quiet", "--no-tags", "--", repo, "+"+ref+":"+target)
	_, err := r.run(ctx, fetchTimeout, args...)
	if err != nil {
		return "", fmt.Errorf("fetch %s %s: %w", repo, ref, err)
	}
	sha, err := r.run(ctx, localTimeout, "--git-dir", dir, "rev-parse", "--verify", target+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(sha), nil
}

// protocolConfig limits which transports an upstream may use
func (r *Relay) protocolConfig() []string {
	config := []string{"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "protocol.ssh.allow=always"}
	if r.allowLocal {
		config = append(config, "-c", "protocol.file.allow=always")
	}
	return config
}

// Handler serves the repositories to git clients. Callers put authentication in front of it
func (r *Relay) Handler() http.Handler {
	backend := &cgi.Handler{
		Path: r.backend,
		Root: strings.TrimSuffix(URLPrefix, "/"),
		Env:  []string{"GIT_PROJECT_ROOT=" + r.root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		project, isRepo := ProjectOf(req.URL.Path)
		if !isRepo {
			http.NotFound(w, req)
			return
		}
		if _, err := os.Stat(r.repoDir(project)); err != nil {
			http.NotFound(w, req)
			return
		}
		backend.ServeHTTP(w, req)
	})
}

// ProjectOf reads the project from a relay URL path like /git/default.git/info/refs
func ProjectOf(path string) (string, bool) {
	rest, isRelay := strings.CutPrefix(path, URLPrefix)
	if !isRelay {
		return "", false
	}
	repo, _, _ := strings.Cut(rest, "/")
	project, isGit := strings.CutSuffix(repo, ".git")
	if !isGit || !ValidProject(project) {
		return "", false
	}
	return project, true
}

// IsPush reports whether a relay request writes, which only chairs may do
func IsPush(req *http.Request) bool {
	return strings.HasSuffix(req.URL.Path, "/git-receive-pack") || req.URL.Query().Get("service") == "git-receive-pack"
}

// PushOut pushes a checkpoint from the project's relay repo to a branch on an upstream, like GitHub.
// The token travels in config env as a Basic header, never on the command line
func (r *Relay) PushOut(ctx context.Context, project, sha, remote, branch, token string) error {
	if !ValidProject(project) {
		return fmt.Errorf("relay: invalid project name %q", project)
	}
	args := append([]string{"--git-dir", r.repoDir(project)}, r.protocolConfig()...)
	args = append(args, "push", "--quiet", "--", remote, sha+":refs/heads/"+branch)
	var env []string
	if token != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		env = []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + basic}
	}
	_, err := r.runEnv(ctx, fetchTimeout, env, args...)
	return err
}

func (r *Relay) run(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	return r.runEnv(ctx, timeout, nil, args...)
}

func (r *Relay) runEnv(ctx context.Context, timeout time.Duration, extraEnv []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.git, args...)
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
