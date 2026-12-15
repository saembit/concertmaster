package instrument

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type chatCall struct {
	auth string
	body chatRequest
}

func chatServer(t *testing.T, handler func(w http.ResponseWriter, call chatCall)) (*httptest.Server, *[]chatCall) {
	t.Helper()
	calls := &[]chatCall{}
	// Handlers run on their own goroutines, and the cancel test leaves two in flight at once
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body chatRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		call := chatCall{auth: r.Header.Get("Authorization"), body: body}
		mu.Lock()
		*calls = append(*calls, call)
		mu.Unlock()
		handler(w, call)
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}

func okReply(w http.ResponseWriter, _ chatCall) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"model":"served-model","choices":[{"message":{"role":"assistant","content":"looks fine"}}],` +
		`"usage":{"prompt_tokens":12,"completion_tokens":5}}`))
}

func TestOpenAIRunsAPrompt(t *testing.T) {
	srv, calls := chatServer(t, okReply)
	inst := OpenAI{BaseURL: srv.URL + "/v1/", APIKey: "k", DefaultModel: "base", System: "be brief"}
	res, err := inst.Run(context.Background(), RunRequest{Prompt: "review this", Model: "ctf-lora", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonOK || res.Output != "looks fine" {
		t.Fatalf("result %+v", res)
	}
	if res.Usage.TokensIn != 12 || res.Usage.TokensOut != 5 || res.Usage.Model != "served-model" {
		t.Fatalf("usage %+v", res.Usage)
	}
	call := (*calls)[0]
	if call.auth != "Bearer k" || call.body.Model != "ctf-lora" {
		t.Fatalf("call %+v", call)
	}
	if len(call.body.Messages) != 2 || call.body.Messages[0].Role != "system" || call.body.Messages[1].Content != "review this" {
		t.Fatalf("messages %+v", call.body.Messages)
	}
}

func TestOpenAIDefaultModelAndNoKey(t *testing.T) {
	srv, calls := chatServer(t, okReply)
	inst := OpenAI{BaseURL: srv.URL + "/v1", DefaultModel: "base"}
	if _, err := inst.Run(context.Background(), RunRequest{Prompt: "hi"}); err != nil {
		t.Fatal(err)
	}
	call := (*calls)[0]
	if call.body.Model != "base" || call.auth != "" || len(call.body.Messages) != 1 {
		t.Fatalf("call %+v", call)
	}
}

func TestOpenAIRateLimited(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		srv, _ := chatServer(t, func(w http.ResponseWriter, _ chatCall) {
			w.Header().Set("Retry-After", "42")
			w.WriteHeader(status)
		})
		res, err := OpenAI{BaseURL: srv.URL + "/v1", DefaultModel: "m"}.Run(context.Background(), RunRequest{Prompt: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Reason != ReasonRateLimited || res.RetryAfter != 42*time.Second {
			t.Fatalf("status %d gave %+v", status, res)
		}
	}
}

func TestOpenAIServerError(t *testing.T) {
	srv, _ := chatServer(t, func(w http.ResponseWriter, _ chatCall) {
		http.Error(w, "model not found: nope", http.StatusNotFound)
	})
	res, err := OpenAI{BaseURL: srv.URL + "/v1", DefaultModel: "m"}.Run(context.Background(), RunRequest{Prompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonFailed || !strings.Contains(res.Output, "model not found") || res.ExitCode != 404 {
		t.Fatalf("result %+v", res)
	}
}

func TestOpenAIMalformedReply(t *testing.T) {
	for _, body := range []string{`not json`, `{"choices":[]}`} {
		srv, _ := chatServer(t, func(w http.ResponseWriter, _ chatCall) { _, _ = w.Write([]byte(body)) })
		res, err := OpenAI{BaseURL: srv.URL + "/v1", DefaultModel: "m"}.Run(context.Background(), RunRequest{Prompt: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Reason != ReasonFailed {
			t.Fatalf("body %q gave %+v", body, res)
		}
	}
}

func TestOpenAICancelAndTimeout(t *testing.T) {
	release := make(chan struct{})
	srv, _ := chatServer(t, func(_ http.ResponseWriter, _ chatCall) { <-release })
	defer close(release)
	inst := OpenAI{BaseURL: srv.URL + "/v1", DefaultModel: "m"}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	res, err := inst.Run(ctx, RunRequest{Prompt: "x"})
	if err != nil || res.Reason != ReasonCancelled {
		t.Fatalf("cancel gave %+v %v", res, err)
	}
	res, err = inst.Run(context.Background(), RunRequest{Prompt: "x", Timeout: 50 * time.Millisecond})
	if err != nil || res.Reason != ReasonTimeout {
		t.Fatalf("timeout gave %+v %v", res, err)
	}
}

func TestOpenAINeedsModelAndPrompt(t *testing.T) {
	inst := OpenAI{BaseURL: "http://127.0.0.1:1/v1"}
	if _, err := inst.Run(context.Background(), RunRequest{Prompt: "x"}); err == nil {
		t.Fatal("no model should be an error")
	}
	inst.DefaultModel = "m"
	if _, err := inst.Run(context.Background(), RunRequest{}); err == nil {
		t.Fatal("no prompt should be an error")
	}
	if inst.Name() != "openai" {
		t.Fatal(inst.Name())
	}
}

func TestOpenAIConfigBuild(t *testing.T) {
	env := map[string]string{"VLLM_KEY": "secret"}
	getenv := func(k string) string { return env[k] }
	inst, err := OpenAIConfig{BaseURL: "http://gpu-a:8000/v1", APIKeyEnv: "VLLM_KEY", Model: "m"}.Build(getenv)
	if err != nil || inst.APIKey != "secret" || inst.DefaultModel != "m" {
		t.Fatalf("built %+v %v", inst, err)
	}
	if _, err := (OpenAIConfig{BaseURL: "gpu-a:8000"}).Build(getenv); err == nil {
		t.Fatal("a base url without a scheme should fail")
	}
	if _, err := (OpenAIConfig{BaseURL: "http://x", APIKeyEnv: "MISSING"}).Build(getenv); err == nil {
		t.Fatal("a missing key variable should fail")
	}
}

func TestOpenAITimeoutWhileReadingBody(t *testing.T) {
	release := make(chan struct{})
	srv, _ := chatServer(t, func(w http.ResponseWriter, _ chatCall) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[`))
		w.(http.Flusher).Flush()
		<-release
	})
	defer close(release)
	res, err := OpenAI{BaseURL: srv.URL + "/v1", DefaultModel: "m"}.Run(context.Background(),
		RunRequest{Prompt: "x", Timeout: 100 * time.Millisecond})
	if err != nil || res.Reason != ReasonTimeout {
		t.Fatalf("timeout mid body gave %+v %v", res, err)
	}
}
