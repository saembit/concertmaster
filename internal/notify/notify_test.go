package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	good := []Target{
		{Name: "discord", Discord: &DiscordConfig{URL: "https://discord.com/api/webhooks/123/abc-DEF_9"}, DigestAt: "09:00"},
		{Name: "ops", Webhook: &WebhookConfig{URL: "https://hooks.example.com/cm"}, Events: []string{EventSucceeded}},
	}
	if err := Validate(good); err != nil {
		t.Fatal(err)
	}
	bad := map[string]Target{
		"both":          {Name: "x", Discord: good[0].Discord, Webhook: good[1].Webhook},
		"neither":       {Name: "x"},
		"bad name":      {Name: "X Y", Webhook: good[1].Webhook},
		"http webhook":  {Name: "x", Webhook: &WebhookConfig{URL: "http://hooks.example.com"}},
		"not discord":   {Name: "x", Discord: &DiscordConfig{URL: "https://evil.example.com/api/webhooks/1/a"}},
		"unknown event": {Name: "x", Webhook: good[1].Webhook, Events: []string{"lunch"}},
		"bad digest":    {Name: "x", Webhook: good[1].Webhook, DigestAt: "9am"},
	}
	for name, target := range bad {
		if Validate([]Target{target}) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if Validate([]Target{good[1], good[1]}) == nil {
		t.Error("duplicate names accepted")
	}
}

func TestWantsAndDigestTime(t *testing.T) {
	plain := Target{Name: "x"}
	if !plain.Wants(EventFailed) || plain.Wants(EventSucceeded) || plain.Wants(EventDigest) {
		t.Fatal("default events wrong")
	}
	picky := Target{Name: "x", Events: []string{EventSucceeded}, DigestAt: "18:30"}
	if !picky.Wants(EventSucceeded) || picky.Wants(EventFailed) || !picky.Wants(EventDigest) {
		t.Fatal("explicit events wrong")
	}
	due, isSet := picky.DigestTime(time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC))
	if !isSet || !due.Equal(time.Date(2026, 12, 13, 18, 30, 0, 0, time.UTC)) {
		t.Fatalf("digest time %s", due)
	}
}

var failedMessage = Message{Event: EventFailed, At: time.Unix(0, 0), Detail: "test failed: @everyone look",
	Performance: &Performance{ID: "perf_1", Project: "web", Score: "fix", State: "failed", CostMicros: 1_500_000}}

func TestDiscordSendsEmbedWithoutMentions(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := (discord{url: srv.URL, client: srv.Client()}).Send(context.Background(), failedMessage); err != nil {
		t.Fatal(err)
	}
	embed := got["embeds"].([]any)[0].(map[string]any)
	if !strings.Contains(embed["title"].(string), "web/fix failed") || !strings.Contains(embed["description"].(string), "$1.50") {
		t.Fatalf("embed %v", embed)
	}
	if parse := got["allowed_mentions"].(map[string]any)["parse"].([]any); len(parse) != 0 {
		t.Fatalf("mentions allowed: %v", parse)
	}
}

func TestWebhookSignsAndMapsStatus(t *testing.T) {
	status := http.StatusOK
	var body []byte
	var header http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		header = r.Header
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(status)
	}))
	defer srv.Close()
	hook := webhook{url: srv.URL, secret: "s3cret", client: srv.Client(), now: func() time.Time { return time.Unix(1700000000, 0) }}
	if err := hook.Send(context.Background(), failedMessage); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte("1700000000."))
	mac.Write(body)
	if header.Get("X-CM-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("bad signature")
	}
	var decoded Message
	if json.Unmarshal(body, &decoded) != nil || decoded.Performance.ID != "perf_1" {
		t.Fatalf("body %s", body)
	}
	status = http.StatusTooManyRequests
	var retry *ErrRetryLater
	if err := hook.Send(context.Background(), failedMessage); !errors.As(err, &retry) || retry.RetryAfter != 2*time.Second {
		t.Fatalf("429 err %v", err)
	}
	status = http.StatusNotFound
	if err := hook.Send(context.Background(), failedMessage); err == nil || errors.As(err, &retry) {
		t.Fatalf("404 should be final, got %v", err)
	}
}

func TestNetworkErrorHidesURLToken(t *testing.T) {
	hook := webhook{url: "https://127.0.0.1:1/api/webhooks/1/SECRET", client: &http.Client{Timeout: time.Second}, now: time.Now}
	err := hook.Send(context.Background(), failedMessage)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err %v", err)
	}
}

func TestDigestSummary(t *testing.T) {
	title, lines := Summary(Message{Event: EventDigest, Digest: &Digest{Started: 5, Succeeded: 3, Failed: 2, PullRequests: 2,
		CostMicros: 4_200_000, TopFailure: "thrash", TopFailureCount: 2}})
	joined := strings.Join(lines, "\n")
	if !strings.Contains(title, "24 hours") || !strings.Contains(joined, "$4.20") || !strings.Contains(joined, "thrash (2)") {
		t.Fatalf("%s\n%s", title, joined)
	}
}
