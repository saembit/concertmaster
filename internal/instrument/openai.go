package instrument

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// OpenAIName is the instrument name sections use
const OpenAIName = "openai"

// maxReplyBytes caps how much of a reply is read, so a runaway server cannot exhaust memory
const maxReplyBytes = 8 << 20

// DefaultOpenAITimeout bounds a run that came without a timeout, so a hung model server cannot
// hold a chair slot forever
const DefaultOpenAITimeout = 30 * time.Minute

// OpenAI sends a section's prompt to an OpenAI compatible chat completions endpoint, such as vLLM,
// and reports the reply. It has no tools: it is for triage, summary and judge sections, and agents
// that edit code stay on their own harnesses. A LoRA adapter is picked by passing its name as the model
type OpenAI struct {
	// BaseURL is the API root, like http://gpu-a:8000/v1
	BaseURL      string
	APIKey       string
	DefaultModel string
	// System is an optional system message sent before every prompt
	System string
	Client *http.Client
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
}

type chatReply struct {
	Model   string `json:"model"`
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
}

// Name implements Instrument
func (OpenAI) Name() string { return OpenAIName }

// Run implements Instrument
func (o OpenAI) Run(ctx context.Context, req RunRequest) (Result, error) {
	model := req.Model
	if model == "" {
		model = o.DefaultModel
	}
	if model == "" {
		return Result{}, errors.New("openai: no model in the section and no default model on the chair")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return Result{}, errors.New("openai: empty prompt")
	}
	httpReq, err := o.buildRequest(ctx, model, req.Prompt)
	if err != nil {
		return Result{}, err
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultOpenAITimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	resp, err := o.client().Do(httpReq.WithContext(runCtx))
	if err != nil {
		return failedRequest(ctx, runCtx, err, time.Since(start)), nil
	}
	defer func() { _ = resp.Body.Close() }()
	res := readReply(resp)
	// A cancel or timeout that lands while the body is being read shows up as a read failure
	if res.Reason == ReasonFailed && runCtx.Err() != nil {
		res = failedRequest(ctx, runCtx, runCtx.Err(), 0)
	}
	res.Duration = time.Since(start)
	return res, nil
}

func (o OpenAI) buildRequest(ctx context.Context, model, prompt string) (*http.Request, error) {
	messages := []chatMessage{}
	if o.System != "" {
		messages = append(messages, chatMessage{Role: "system", Content: o.System})
	}
	messages = append(messages, chatMessage{Role: "user", Content: prompt})
	body, err := json.Marshal(chatRequest{Model: model, Messages: messages})
	if err != nil {
		return nil, fmt.Errorf("openai: encode request: %w", err)
	}
	url := strings.TrimRight(o.BaseURL, "/") + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if o.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+o.APIKey)
	}
	return httpReq, nil
}

func (o OpenAI) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return http.DefaultClient
}

// failedRequest tells a cancel, a timeout and a network failure apart
func failedRequest(parent, runCtx context.Context, err error, took time.Duration) Result {
	switch {
	case parent.Err() != nil:
		return Result{Reason: ReasonCancelled, Duration: took}
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return Result{Reason: ReasonTimeout, Duration: took}
	}
	return Result{Reason: ReasonFailed, Output: "openai: " + err.Error(), Duration: took}
}

func readReply(resp *http.Response) Result {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes))
	if err != nil {
		return Result{Reason: ReasonFailed, Output: "openai: read reply: " + err.Error()}
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		return Result{Reason: ReasonRateLimited, ExitCode: resp.StatusCode, RetryAfter: retryAfter(resp.Header)}
	}
	if resp.StatusCode/100 != 2 {
		return Result{Reason: ReasonFailed, ExitCode: resp.StatusCode,
			Output: fmt.Sprintf("openai: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))}
	}
	var reply chatReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return Result{Reason: ReasonFailed, Output: "openai: decode reply: " + err.Error()}
	}
	if len(reply.Choices) == 0 {
		return Result{Reason: ReasonFailed, Output: "openai: reply has no choices"}
	}
	return Result{
		Reason: ReasonOK,
		Output: reply.Choices[0].Message.Content,
		Usage: Usage{Model: reply.Model, TokensIn: reply.Usage.PromptTokens,
			TokensOut: reply.Usage.CompletionTokens},
	}
}

// retryAfter reads a Retry-After header given in seconds; an HTTP date or nothing gives zero
func retryAfter(h http.Header) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// OpenAIConfig is the chair config file's openai block
type OpenAIConfig struct {
	BaseURL string `yaml:"base_url"`
	// APIKeyEnv names the environment variable holding the key, so the key never sits in the file
	APIKeyEnv string `yaml:"api_key_env,omitempty"`
	Model     string `yaml:"model,omitempty"`
	System    string `yaml:"system,omitempty"`
}

// Build checks the block and returns the instrument, reading the key through getenv
func (c OpenAIConfig) Build(getenv func(string) string) (OpenAI, error) {
	if !strings.HasPrefix(c.BaseURL, "http://") && !strings.HasPrefix(c.BaseURL, "https://") {
		return OpenAI{}, fmt.Errorf("openai: base_url %q must be an http or https URL", c.BaseURL)
	}
	key := ""
	if c.APIKeyEnv != "" {
		key = getenv(c.APIKeyEnv)
		if key == "" {
			return OpenAI{}, fmt.Errorf("openai: %s is not set", c.APIKeyEnv)
		}
	}
	return OpenAI{BaseURL: c.BaseURL, APIKey: key, DefaultModel: c.Model, System: c.System}, nil
}
