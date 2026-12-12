package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/client"
)

const cuedScore = `
name: triage
cues:
  - webhook: {}
  - github_issue: {repo: saembit/demo, label: agent}
    params: {mode: fix}
sections:
  - {name: a, instrument: shell, run: "echo {{ .Params.mode }}"}
`

const githubSecret = "gh-secret"

func applyCued(t *testing.T, c client.Clients) *cmv1.Registration {
	t.Helper()
	resp, err := c.Scores.Apply(context.Background(), connect.NewRequest(&cmv1.ApplyScoreRequest{Project: "demo", ScoreYaml: cuedScore}))
	if err != nil {
		t.Fatal(err)
	}
	return resp.Msg.Registration
}

func sign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func postHook(t *testing.T, url string, body []byte, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestApplyListRemove(t *testing.T) {
	c := clientsFor(t, newTestServer(t, Tokens{}), "")
	reg := applyCued(t, c)
	if reg.WebhookPath != "/hooks/demo/triage" || len(reg.WebhookSecret) != 64 || len(reg.Cues) != 2 {
		t.Fatalf("registration %+v", reg)
	}
	list, err := c.Scores.List(context.Background(), connect.NewRequest(&cmv1.ListScoresRequest{}))
	if err != nil || len(list.Msg.Registrations) != 1 || list.Msg.Registrations[0].WebhookSecret != "" {
		t.Fatalf("list %+v %v", list, err)
	}
	perf, err := c.Performances.Perform(context.Background(), connect.NewRequest(&cmv1.PerformRequest{Project: "demo", ScoreName: "triage"}))
	if err != nil || perf.Msg.Performance.ScoreName != "triage" {
		t.Fatalf("perform by name: %v", err)
	}
	_, err = c.Scores.Remove(context.Background(), connect.NewRequest(&cmv1.RemoveScoreRequest{Project: "demo", Name: "triage"}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestWebhookSignatureAndIdempotency(t *testing.T) {
	url := newTestServer(t, Tokens{})
	c := clientsFor(t, url, "")
	reg := applyCued(t, c)
	body := []byte(`{"params": {"mode": "deploy"}, "key": "build-42"}`)
	now := time.Now().Unix()
	good := map[string]string{"X-CM-Timestamp": strconv.FormatInt(now, 10), "X-CM-Signature": sign(reg.WebhookSecret, now, body)}

	first := postHook(t, url+reg.WebhookPath, body, good)
	second := postHook(t, url+reg.WebhookPath, body, good)
	var a, b map[string]string
	_ = json.NewDecoder(first.Body).Decode(&a)
	_ = json.NewDecoder(second.Body).Decode(&b)
	if first.StatusCode != http.StatusAccepted || a["performance_id"] == "" || a["performance_id"] != b["performance_id"] {
		t.Fatalf("status %d ids %v %v", first.StatusCode, a, b)
	}
	got, err := c.Performances.Get(context.Background(), connect.NewRequest(&cmv1.GetPerformanceRequest{Id: a["performance_id"]}))
	if err != nil || got.Msg.Performance.Params["mode"] != "deploy" {
		t.Fatalf("params %v err %v", got.Msg.Performance.GetParams(), err)
	}

	// Without a key, replaying the same signed call starts nothing new
	bare := []byte(`{}`)
	bareHeader := map[string]string{"X-CM-Timestamp": strconv.FormatInt(now, 10), "X-CM-Signature": sign(reg.WebhookSecret, now, bare)}
	var r1, r2 map[string]string
	_ = json.NewDecoder(postHook(t, url+reg.WebhookPath, bare, bareHeader).Body).Decode(&r1)
	_ = json.NewDecoder(postHook(t, url+reg.WebhookPath, bare, bareHeader).Body).Decode(&r2)
	if r1["performance_id"] == "" || r1["performance_id"] != r2["performance_id"] || r1["performance_id"] == a["performance_id"] {
		t.Fatalf("replay ids %v %v", r1, r2)
	}

	// Respelling the headers of a captured call still matches the first start
	respelled := map[string]string{"X-CM-Timestamp": "+" + strconv.FormatInt(now, 10),
		"X-CM-Signature": strings.ToUpper(strings.TrimPrefix(bareHeader["X-CM-Signature"], "sha256="))}
	var r3 map[string]string
	_ = json.NewDecoder(postHook(t, url+reg.WebhookPath, bare, respelled).Body).Decode(&r3)
	if r3["performance_id"] != r1["performance_id"] {
		t.Fatalf("respelled replay started %v, first was %v", r3, r1)
	}

	stale := now - 3600
	cases := map[string]map[string]string{
		"bad signature": {"X-CM-Timestamp": strconv.FormatInt(now, 10), "X-CM-Signature": sign("wrong", now, body)},
		"stale":         {"X-CM-Timestamp": strconv.FormatInt(stale, 10), "X-CM-Signature": sign(reg.WebhookSecret, stale, body)},
		"missing":       {},
	}
	for name, header := range cases {
		if resp := postHook(t, url+reg.WebhookPath, body, header); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d", name, resp.StatusCode)
		}
	}
	if resp := postHook(t, url+"/hooks/demo/nope", body, good); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unknown score: status %d", resp.StatusCode)
	}
}

func githubHeaders(body []byte, event string) map[string]string {
	mac := hmac.New(sha256.New, []byte(githubSecret))
	mac.Write(body)
	return map[string]string{"X-GitHub-Event": event, "X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil))}
}

func issueEvent(repo, label string) []byte {
	body, _ := json.Marshal(map[string]any{
		"action": "labeled", "label": map[string]string{"name": label},
		"issue":      map[string]any{"number": 7, "title": "Crash on start", "body": "steps...", "html_url": "https://x"},
		"repository": map[string]string{"full_name": repo},
	})
	return body
}

func TestGitHubIssueCue(t *testing.T) {
	url := newTestServerWith(t, func(o *Options) { o.GitHubWebhookSecret = githubSecret })
	c := clientsFor(t, url, "")
	applyCued(t, c)

	ignored := issueEvent("saembit/other", "agent")
	postHook(t, url+"/hooks/github", ignored, githubHeaders(ignored, "issues"))
	body := issueEvent("saembit/demo", "agent")
	if resp := postHook(t, url+"/hooks/github", body, githubHeaders(body, "issues")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// A redelivery of the same event starts nothing new
	postHook(t, url+"/hooks/github", body, githubHeaders(body, "issues"))
	forged := githubHeaders(body, "issues")
	forged["X-Hub-Signature-256"] = "sha256=00"
	if resp := postHook(t, url+"/hooks/github", body, forged); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged status %d", resp.StatusCode)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, err := c.Performances.List(context.Background(), connect.NewRequest(&cmv1.ListPerformancesRequest{}))
		if err == nil && len(list.Msg.Performances) == 1 {
			p := list.Msg.Performances[0]
			if p.Params["issue_title"] != "Crash on start" || p.Params["mode"] != "fix" {
				t.Fatalf("params %v", p.Params)
			}
			time.Sleep(200 * time.Millisecond)
			again, _ := c.Performances.List(context.Background(), connect.NewRequest(&cmv1.ListPerformancesRequest{}))
			if len(again.Msg.Performances) != 1 {
				t.Fatalf("%d performances after a redelivery", len(again.Msg.Performances))
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("issue never started a performance")
}

func TestGitHubHookOffWithoutSecret(t *testing.T) {
	url := newTestServer(t, Tokens{})
	body := issueEvent("saembit/demo", "agent")
	if resp := postHook(t, url+"/hooks/github", body, githubHeaders(body, "issues")); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
