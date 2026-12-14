package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const sendTimeout = 15 * time.Second

// Discord colors by event, as embed side bars
var discordColors = map[string]int{
	EventSucceeded: 0x2ecc71, EventFailed: 0xe74c3c, EventCancelled: 0x95a5a6, EventOutputDone: 0x3498db,
	EventOutputFailed: 0xe67e22, EventGuardTripped: 0xe67e22, EventDigest: 0x9b59b6,
}

// NewSender builds the sender for a validated target
func NewSender(t Target, client *http.Client) Sender {
	if t.Discord != nil {
		return discord{url: t.Discord.URL, client: client}
	}
	return webhook{url: t.Webhook.URL, secret: t.Webhook.Secret, client: client, now: time.Now}
}

type discord struct {
	url    string
	client *http.Client
}

func (d discord) Send(ctx context.Context, m Message) error {
	title, lines := Summary(m)
	embed := map[string]any{"title": clip(title, 250), "description": clip(strings.Join(lines, "\n"), 4000), "color": discordColors[m.Event]}
	if m.Performance != nil && m.Performance.PullRequestURL != "" {
		embed["url"] = m.Performance.PullRequestURL
	}
	// No mentions at all, so text from an issue or a branch name can never ping anyone
	body := map[string]any{"embeds": []any{embed}, "allowed_mentions": map[string]any{"parse": []string{}}}
	return post(ctx, d.client, d.url, body, nil)
}

type webhook struct {
	url    string
	secret string
	client *http.Client
	now    func() time.Time
}

// Send posts the message as JSON; with a secret it signs "<unix seconds>.<body>" like cue webhooks
func (w webhook) Send(ctx context.Context, m Message) error {
	return post(ctx, w.client, w.url, m, func(req *http.Request, body []byte) {
		if w.secret == "" {
			return
		}
		ts := strconv.FormatInt(w.now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(w.secret))
		mac.Write([]byte(ts + "."))
		mac.Write(body)
		req.Header.Set("X-CM-Timestamp", ts)
		req.Header.Set("X-CM-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	})
}

func post(ctx context.Context, client *http.Client, url string, payload any, sign func(*http.Request, []byte)) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "concertmaster")
	if sign != nil {
		sign(req, body)
	}
	resp, err := client.Do(req)
	if err != nil {
		// The URL holds the webhook token, so only the host goes in the error
		return &ErrRetryLater{Reason: "send to " + req.URL.Host + " failed"}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return statusError(resp)
}

// statusError maps an answer to nil, a retry, or a final failure
func statusError(resp *http.Response) error {
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		wait, _ := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64)
		return &ErrRetryLater{RetryAfter: time.Duration(wait * float64(time.Second)), Reason: resp.Status}
	default:
		// A 4xx means a bad URL or a deleted webhook, which retrying will not fix
		return fmt.Errorf("%s answered %s", resp.Request.URL.Host, resp.Status)
	}
}
