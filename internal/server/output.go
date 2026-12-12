package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/relay"
	"github.com/saembit/concertmaster/internal/score"
)

// GitHub defaults; tests point these elsewhere
const (
	DefaultGitHubAPI     = "https://api.github.com"
	DefaultOutputPeriod  = 10 * time.Second
	outputBatch          = 10
	githubRequestTimeout = 30 * time.Second
	// branchPrefix names the branches pull requests come from
	branchPrefix = "cm/"
)

// DefaultGitHubGitURL is where a repo is pushed to
func DefaultGitHubGitURL(repo string) string {
	return "https://github.com/" + repo + ".git"
}

// outputs delivers succeeded performances' pull requests
type outputs struct {
	eng    *engine.Engine
	relay  *relay.Relay
	log    *slog.Logger
	token  string
	api    string
	gitURL func(repo string) string
	http   *http.Client
	// retryBase is the first wait after a failed delivery
	retryBase time.Duration
}

// deliverPending works through outputs waiting to be delivered
func (o *outputs) deliverPending(ctx context.Context) {
	jobs, err := o.eng.PendingOutputs(ctx, outputBatch)
	if err != nil {
		o.log.Error("list pending outputs failed", "err", err)
		return
	}
	for _, job := range jobs {
		prURL, err := o.deliver(ctx, job)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			o.log.Warn("pull request not opened", "performance", job.Performance.ID, "err", err)
		}
		if err := o.eng.RecordOutput(ctx, job.Performance.ID, prURL, err, o.retryBase); err != nil {
			o.log.Error("record output failed", "performance", job.Performance.ID, "err", err)
		}
	}
}

// deliver pushes the checkpoint to a branch and opens a pull request for it, or finds the one a
// previous attempt opened
func (o *outputs) deliver(ctx context.Context, job engine.OutputJob) (string, error) {
	switch {
	case o.token == "":
		return "", errors.New("the server has no --github-token")
	case o.relay == nil:
		return "", errors.New("the server runs without a git relay, so it holds no checkpoints to push")
	case job.Checkpoint == "":
		return "", fmt.Errorf("%w: section %s left no checkpoint", engine.ErrOutputFinal, job.PR.From)
	}
	// Render first, so a bad template never leaves a pushed branch behind
	title, body, err := prText(job)
	if err != nil {
		return "", fmt.Errorf("%w: %w", engine.ErrOutputFinal, err)
	}
	branch := branchPrefix + job.Performance.ID
	if err := o.relay.PushOut(ctx, job.Performance.Project, job.Checkpoint, o.gitURL(job.PR.Repo), branch, o.token); err != nil {
		return "", fmt.Errorf("push branch %s: %w", branch, err)
	}
	return o.openPR(ctx, job.PR, branch, title, body)
}

func prText(job engine.OutputJob) (string, string, error) {
	perf := job.Performance
	title, err := score.PRText(job.PR.Title, job.ScoreName, perf.ID, perf.Params)
	if err != nil {
		return "", "", fmt.Errorf("render title: %w", err)
	}
	body, err := score.PRText(job.PR.Body, job.ScoreName, perf.ID, perf.Params)
	if err != nil {
		return "", "", fmt.Errorf("render body: %w", err)
	}
	footer := fmt.Sprintf("Performance `%s` of score `%s`.", perf.ID, job.ScoreName)
	return strings.TrimSpace(title), strings.TrimSpace(body + "\n\n" + footer), nil
}

// openPR creates the pull request; when one already exists for the branch it returns that one
func (o *outputs) openPR(ctx context.Context, pr score.GitHubPR, branch, title, body string) (string, error) {
	payload := map[string]any{"title": title, "head": branch, "base": pr.Base, "body": body, "draft": pr.Draft}
	var created struct {
		HTMLURL string `json:"html_url"`
	}
	status, message, err := o.call(ctx, http.MethodPost, "/repos/"+pr.Repo+"/pulls", payload, &created)
	switch {
	case err != nil:
		return "", err
	case status == http.StatusCreated:
		return created.HTMLURL, nil
	case status == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(message), "already exists"):
		return o.existingPR(ctx, pr.Repo, branch)
	case status == http.StatusUnprocessableEntity:
		// A missing base or a branch with nothing to merge stays that way on retry
		return "", fmt.Errorf("%w: github refused the pull request: %s", engine.ErrOutputFinal, message)
	default:
		return "", fmt.Errorf("github answered %d when opening the pull request: %s", status, message)
	}
}

func (o *outputs) existingPR(ctx context.Context, repo, branch string) (string, error) {
	owner, _, _ := strings.Cut(repo, "/")
	query := url.Values{"head": {owner + ":" + branch}, "state": {"all"}}
	var found []struct {
		HTMLURL string `json:"html_url"`
	}
	status, message, err := o.call(ctx, http.MethodGet, "/repos/"+repo+"/pulls?"+query.Encode(), nil, &found)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK || len(found) == 0 {
		return "", fmt.Errorf("github says a pull request exists for %s but listing found none (%d %s)", branch, status, message)
	}
	return found[0].HTMLURL, nil
}

// call does one GitHub API request and returns its status, and GitHub's message when it refused
func (o *outputs) call(ctx context.Context, method, path string, payload, into any) (int, string, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, "", err
		}
		body = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, githubRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(o.api, "/")+path, body)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+o.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := o.http.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("github %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	limited := io.LimitReader(resp.Body, 1<<20)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, githubMessage(limited), nil
	}
	if into != nil {
		if err := json.NewDecoder(limited).Decode(into); err != nil {
			return resp.StatusCode, "", fmt.Errorf("decode github answer: %w", err)
		}
	}
	return resp.StatusCode, "", nil
}

// githubMessage pulls the reason out of a GitHub error body, like
// {"message": "Validation Failed", "errors": [{"message": "A pull request already exists for x:y."}]}
func githubMessage(body io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(body, 16*1024))
	if err != nil {
		return ""
	}
	var parsed struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return strings.TrimSpace(string(raw))
	}
	parts := []string{parsed.Message}
	for _, e := range parsed.Errors {
		parts = append(parts, e.Message)
	}
	return strings.TrimSpace(strings.Join(parts, ": "))
}
