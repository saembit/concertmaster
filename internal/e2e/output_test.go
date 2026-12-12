package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/server"
)

// fakeGitHub answers the pulls API the way GitHub does, refusing a second PR for the same branch
type fakeGitHub struct {
	mu      sync.Mutex
	opened  map[string]map[string]any
	isDown  bool
	auths   []string
	creates int
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	if f.isDown {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodGet {
		head := r.URL.Query().Get("head")
		_, branch, _ := strings.Cut(head, ":")
		if _, isOpen := f.opened[branch]; isOpen {
			_ = json.NewEncoder(w).Encode([]map[string]string{{"html_url": "https://gh/pr/" + branch}})
			return
		}
		_ = json.NewEncoder(w).Encode([]any{})
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.creates++
	branch, _ := body["head"].(string)
	if _, isOpen := f.opened[branch]; isOpen {
		http.Error(w, `{"message":"A pull request already exists"}`, http.StatusUnprocessableEntity)
		return
	}
	f.opened[branch] = body
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"html_url": "https://gh/pr/" + branch})
}

// fakeGitHubRepo maps https://github.com/saembit/demo.git to a local repo through git's insteadOf,
// since a PR must come from the workspace's own GitHub repo
func fakeGitHubRepo(t *testing.T) (string, string) {
	t.Helper()
	upstream := upstreamRepo(t)
	const remote = "https://github.com/saembit/demo.git"
	config := filepath.Join(t.TempDir(), "gitconfig")
	body := "[url \"" + upstream + "\"]\n\tinsteadOf = " + remote + "\n"
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	return upstream, remote
}

func TestSucceededScoreOpensPullRequest(t *testing.T) {
	upstream, remote := fakeGitHubRepo(t)
	github := &fakeGitHub{opened: map[string]map[string]any{}}
	api := httptest.NewServer(github)
	t.Cleanup(api.Close)
	relayOpt := withRelay(t)
	srv := startServerWith(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second, func(o *server.Options) {
		relayOpt(o)
		o.GitHubToken = "ghs_test"
		o.GitHubAPI = api.URL
		o.GitHubGitURL = func(string) string { return upstream }
		o.OutputInterval = 100 * time.Millisecond
	})
	startChairWith(t, srv.addr, chairSpec{id: "chair_pr", isRelay: true})
	score := `
name: pr
workspace: {repo: ` + remote + `, ref: main}
output:
  github_pr: {repo: saembit/demo, title: "fix: {{ .Params.what }}", body: "Closes #{{ .Params.issue }}", draft: true}
sections:
  - {name: code, instrument: shell, run: "echo fixed > fix.txt"}
`
	c := operator(t, srv.addr)
	id := performWith(t, c, score, map[string]string{"what": "the crash", "issue": "7"})
	perf := waitOutput(t, srv.addr, id)
	branch := "cm/" + id
	if perf.OutputState != "done" || perf.OutputUrl != "https://gh/pr/"+branch {
		t.Fatalf("output %q %q %q", perf.OutputState, perf.OutputUrl, perf.OutputError)
	}
	got := github.opened[branch]
	if got["title"] != "fix: the crash" || got["base"] != "main" || got["draft"] != true || !strings.HasPrefix(got["body"].(string), "Closes #7") {
		t.Fatalf("pull request %v", got)
	}
	if github.auths[0] != "Bearer ghs_test" {
		t.Fatalf("auth %q", github.auths[0])
	}
	out, err := exec.Command("git", "-C", upstream, "show", branch+":fix.txt").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "fixed" {
		t.Fatalf("branch on upstream: %v %s", err, out)
	}
}

func TestPullRequestRetriesAndFindsExisting(t *testing.T) {
	upstream, remote := fakeGitHubRepo(t)
	github := &fakeGitHub{opened: map[string]map[string]any{}, isDown: true}
	api := httptest.NewServer(github)
	t.Cleanup(api.Close)
	relayOpt := withRelay(t)
	srv := startServerWith(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second, func(o *server.Options) {
		relayOpt(o)
		o.GitHubToken = "ghs_test"
		o.GitHubAPI = api.URL
		o.GitHubGitURL = func(string) string { return upstream }
		o.OutputInterval = 100 * time.Millisecond
	})
	startChairWith(t, srv.addr, chairSpec{id: "chair_pr", isRelay: true})
	score := "name: pr\nworkspace: {repo: " + remote + ", ref: main}\noutput: {github_pr: {repo: saembit/demo}}\n" +
		"sections:\n  - {name: code, instrument: shell, run: \"echo x > x.txt\"}\n"
	id := perform(t, operator(t, srv.addr), score)
	waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 20*time.Second)
	time.Sleep(300 * time.Millisecond)
	// GitHub comes back with the PR already there, as if an earlier attempt opened it and the answer got lost
	github.mu.Lock()
	github.isDown = false
	github.opened["cm/"+id] = map[string]any{}
	github.mu.Unlock()
	perf := waitOutput(t, srv.addr, id)
	if perf.OutputState != "done" || perf.OutputUrl != "https://gh/pr/cm/"+id {
		t.Fatalf("output %q %q %q", perf.OutputState, perf.OutputUrl, perf.OutputError)
	}
}

func waitOutput(t *testing.T, addr, id string) *cmv1.Performance {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		perf := waitState(t, addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 20*time.Second)
		if perf.OutputState == "done" || perf.OutputState == "failed" {
			return perf
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("output never delivered")
	return nil
}
