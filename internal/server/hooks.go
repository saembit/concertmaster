package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

// Hook limits
const (
	hookPrefix        = "/hooks/"
	webhookMaxBody    = 64 * 1024
	githubMaxBody     = 1 << 20
	webhookTolerance  = 5 * time.Minute
	issueBodyMaxBytes = 16 * 1024
	// backgroundStartTimeout bounds a start that runs after its hook already answered
	backgroundStartTimeout = 15 * time.Minute
	// maxBackgroundStarts caps starts running after their hook answered
	maxBackgroundStarts = 16
	cronRetryBase       = time.Minute
	cronRetryCap        = 30 * time.Minute
)

func hookPath(project, name string) string {
	return hookPrefix + project + "/" + name
}

// hooks turns signed HTTP calls into performances of registered scores
type hooks struct {
	eng          *engine.Engine
	starter      *starter
	log          *slog.Logger
	githubSecret string
	now          func() time.Time
	// background tracks starts that run after the response, so shutdown can wait for them
	background sync.WaitGroup
	baseCtx    context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	inFlight   map[string]bool
	isClosed   bool
	// cronHolds backs off cron cues whose starts keep failing
	cronHolds map[string]cronHold
}

func (h *hooks) routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /hooks/github", h.github)
	mux.HandleFunc("POST /hooks/{project}/{name}", h.webhook)
}

// webhook starts a score that has a webhook cue. The caller signs "<unix seconds>.<body>" with
// HMAC-SHA256 under the score's secret and sends X-CM-Timestamp and X-CM-Signature: sha256=<hex>
func (h *hooks) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, webhookMaxBody))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	reg, cueIndex, err := h.webhookTarget(r.Context(), r.PathValue("project"), r.PathValue("name"))
	if err != nil {
		// Same answer as a bad signature, so unsigned calls cannot list scores
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	signed, err := h.checkSignature(r.Header, body, reg.WebhookSecret)
	if err != nil {
		h.log.Warn("webhook refused", "project", reg.Project, "score", reg.Name, "err", err)
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var payload struct {
		Params map[string]string `json:"params"`
		Key    string            `json:"key"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			http.Error(w, "body must be JSON like {\"params\": {}, \"key\": \"\"}", http.StatusBadRequest)
			return
		}
	}
	req := h.cueRequest(reg, cueIndex, score.CueWebhook, payload.Params)
	// Without a key the verified signature is the key, so replaying a captured call, however its
	// headers are respelled, starts nothing new
	key := payload.Key
	if key == "" {
		key = signed
	}
	req.IdempotencyKey = "webhook:" + engine.CueRef(reg, cueIndex) + ":" + key
	perf, err := h.starter.start(r.Context(), req)
	if err != nil {
		h.log.Warn("webhook start failed", "project", reg.Project, "score", reg.Name, "err", err)
		http.Error(w, "could not start: "+toConnectError(err).Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"performance_id": perf.ID})
}

// webhookTarget finds a registered score with a webhook cue
func (h *hooks) webhookTarget(ctx context.Context, project, name string) (store.Registration, int, error) {
	reg, err := h.eng.Registration(ctx, project, name)
	if err != nil {
		return reg, 0, err
	}
	plan, err := score.Compile([]byte(reg.Source))
	if err != nil {
		return reg, 0, err
	}
	for i, c := range plan.Score.Cues {
		if c.Kind() == score.CueWebhook {
			return reg, i, nil
		}
	}
	return reg, 0, errors.New("score has no webhook cue")
}

// checkSignature verifies a webhook call and returns its canonical form, the timestamp and MAC as
// the server computes them, for deduping replays
func (h *hooks) checkSignature(header http.Header, body []byte, secret string) (string, error) {
	ts, err := strconv.ParseInt(header.Get("X-CM-Timestamp"), 10, 64)
	if err != nil {
		return "", errors.New("missing or bad X-CM-Timestamp")
	}
	sent := time.Unix(ts, 0)
	if d := h.now().Sub(sent); d > webhookTolerance || d < -webhookTolerance {
		return "", errors.New("timestamp outside the 5 minute window")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "."))
	mac.Write(body)
	sum := mac.Sum(nil)
	if err := compareSignature(header.Get("X-CM-Signature"), sum); err != nil {
		return "", err
	}
	return strconv.FormatInt(ts, 10) + ":" + hex.EncodeToString(sum), nil
}

func compareSignature(header string, want []byte) error {
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil || !hmac.Equal(got, want) {
		return errors.New("signature does not match")
	}
	return nil
}

// cueRequest builds the start for cue i of a registered score, with the cue's params under the call's
func (h *hooks) cueRequest(reg store.Registration, i int, kind string, extra map[string]string) engine.StartRequest {
	plan, err := score.Compile([]byte(reg.Source))
	params := map[string]string{}
	if err == nil && i < len(plan.Score.Cues) {
		maps.Copy(params, plan.Score.Cues[i].Params)
	}
	maps.Copy(params, extra)
	return engine.StartRequest{
		Project: reg.Project, ScoreYAML: []byte(reg.Source), CueKind: kind, CueRef: engine.CueRef(reg, i),
		Actor: kind, Params: params,
	}
}

type githubIssueEvent struct {
	Action string `json:"action"`
	Label  *struct {
		Name string `json:"name"`
	} `json:"label"`
	Issue struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		Labels  []struct {
			Name string `json:"name"`
		} `json:"labels"`
	} `json:"issue"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// github takes GitHub's issues webhook, signed with the server's GitHub webhook secret. Starts run
// after the answer, since GitHub gives a hook ten seconds and a workspace fetch can take longer
func (h *hooks) github(w http.ResponseWriter, r *http.Request) {
	if h.githubSecret == "" {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, githubMaxBody))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	mac := hmac.New(sha256.New, []byte(h.githubSecret))
	mac.Write(body)
	if err := compareSignature(r.Header.Get("X-Hub-Signature-256"), mac.Sum(nil)); err != nil {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	if r.Header.Get("X-GitHub-Event") != "issues" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
		return
	}
	var event githubIssueEvent
	if err := json.Unmarshal(body, &event); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	starts, err := h.issueStarts(r.Context(), event)
	if err != nil {
		h.log.Error("github hook failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	for _, req := range starts {
		if h.isInFlight(req.IdempotencyKey) {
			// An opened and a labeled event for the same issue: the first start covers both
			continue
		}
		if !h.startInBackground(req.IdempotencyKey, req, nil) {
			// GitHub can redeliver, and a redelivery starts only what is missing
			http.Error(w, "busy, redeliver later", http.StatusServiceUnavailable)
			return
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"starting": len(starts)})
}

// issueStarts matches an issue event to every registered github_issue cue it fires
func (h *hooks) issueStarts(ctx context.Context, event githubIssueEvent) ([]engine.StartRequest, error) {
	if event.Action != "opened" && event.Action != "labeled" {
		return nil, nil
	}
	regs, err := h.eng.Registrations(ctx)
	if err != nil {
		return nil, err
	}
	var starts []engine.StartRequest
	for _, reg := range regs {
		plan, err := score.Compile([]byte(reg.Source))
		if err != nil {
			continue
		}
		for i, c := range plan.Score.Cues {
			if c.GitHubIssue == nil || !issueMatches(event, *c.GitHubIssue) {
				continue
			}
			req := h.cueRequest(reg, i, score.CueGitHubIssue, issueParams(event))
			req.IdempotencyKey = fmt.Sprintf("github:%s#%d:%s", event.Repository.FullName, event.Issue.Number, engine.CueRef(reg, i))
			starts = append(starts, req)
		}
	}
	return starts, nil
}

func issueMatches(event githubIssueEvent, cue score.GitHubIssueCue) bool {
	if !strings.EqualFold(event.Repository.FullName, cue.Repo) {
		return false
	}
	if event.Action == "labeled" {
		return event.Label != nil && event.Label.Name == cue.Label
	}
	for _, l := range event.Issue.Labels {
		if l.Name == cue.Label {
			return true
		}
	}
	return false
}

// issueParams hands the issue to the score. Its title and body are written by whoever opened the
// issue, so prompts must treat them as untrusted input
func issueParams(event githubIssueEvent) map[string]string {
	body := event.Issue.Body
	if len(body) > issueBodyMaxBytes {
		body = body[:issueBodyMaxBytes]
	}
	return map[string]string{
		"issue_number": strconv.Itoa(event.Issue.Number), "issue_title": event.Issue.Title, "issue_body": body,
		"issue_url": event.Issue.HTMLURL, "repo": event.Repository.FullName,
	}
}

// startInBackground starts req after the caller returns, calling onFail when it does not start. It
// refuses when the server is stopping, too many starts are running, or one holds the same slot
func (h *hooks) startInBackground(slot string, req engine.StartRequest, onFail func()) bool {
	if !h.reserve(slot) {
		return false
	}
	go func() {
		defer h.release(slot)
		ctx, cancel := context.WithTimeout(h.baseCtx, backgroundStartTimeout)
		defer cancel()
		perf, err := h.starter.start(ctx, req)
		if err == nil {
			h.log.Info("cue started performance", "cue", req.CueRef, "performance", perf.ID)
			h.mu.Lock()
			delete(h.cronHolds, slot)
			h.mu.Unlock()
			return
		}
		h.log.Warn("cue start failed", "cue", req.CueRef, "err", err)
		if onFail != nil {
			onFail()
		}
	}()
	return true
}

func (h *hooks) reserve(slot string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isClosed || len(h.inFlight) >= maxBackgroundStarts || h.inFlight[slot] {
		return false
	}
	h.inFlight[slot] = true
	h.background.Add(1)
	return true
}

func (h *hooks) release(slot string) {
	h.mu.Lock()
	delete(h.inFlight, slot)
	h.mu.Unlock()
	h.background.Done()
}

func (h *hooks) isInFlight(slot string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inFlight[slot]
}

// close stops new background starts, cancels running ones and waits for them
func (h *hooks) close() {
	h.mu.Lock()
	h.isClosed = true
	h.mu.Unlock()
	h.cancel()
	h.background.Wait()
}

// fireCrons starts every cron cue that came due
func (h *hooks) fireCrons(ctx context.Context) {
	fires, err := h.eng.DueCrons(ctx)
	if err != nil {
		h.log.Error("cron check failed", "err", err)
		return
	}
	for _, f := range fires {
		if h.isCronHeld(f.Ref) {
			h.releaseCron(f)
			continue
		}
		req := h.cueRequest(f.Registration, cueIndexOf(f.Ref), score.CueCron, nil)
		req.IdempotencyKey = fmt.Sprintf("cron:%s@%d", f.Ref, f.ScheduledAt.Unix())
		onFail := func() {
			h.holdCron(f.Ref)
			h.releaseCron(f)
		}
		if !h.startInBackground(f.Ref, req, onFail) {
			h.releaseCron(f)
		}
	}
}

// holdCron backs a cron cue off after a failed start, doubling up to cronRetryCap, so a broken
// workspace is not fetched every check
func (h *hooks) holdCron(ref string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	wait := cronRetryBase
	if prev, isHeld := h.cronHolds[ref]; isHeld {
		wait = min(prev.wait*2, cronRetryCap)
	}
	h.cronHolds[ref] = cronHold{until: h.now().Add(wait), wait: wait}
}

func (h *hooks) isCronHeld(ref string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	hold, isHeld := h.cronHolds[ref]
	return isHeld && h.now().Before(hold.until)
}

type cronHold struct {
	until time.Time
	wait  time.Duration
}

// releaseCron hands an unstarted tick back so a later check fires it
func (h *hooks) releaseCron(f engine.CronFire) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.eng.ReleaseCron(ctx, f); err != nil {
		h.log.Error("could not give back cron tick", "cue", f.Ref, "err", err)
	}
}

// cueIndexOf reads i back out of a ref like project/name#i
func cueIndexOf(ref string) int {
	_, after, _ := strings.Cut(ref, "#")
	i, err := strconv.Atoi(after)
	if err != nil {
		return 0
	}
	return i
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
