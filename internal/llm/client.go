// Package llm is forager's one door to a language model: an
// OpenAI-compatible chat-completions client pointed at a LiteLLM
// proxy and a single model ALIAS.
//
// The alias indirection is the whole point. Forager never names a
// concrete model; the operator maps the alias (default
// "research-utility") to gpt-4o-mini, a Claude Haiku, or an
// Ollama/Gemma-class local model in LiteLLM's config, and nothing
// here changes. Tests use the Client interface with a fake.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client is the minimal chat surface processors need.
type Client interface {
	// CompleteJSON sends system+user messages and asks the model for a
	// single JSON object (response_format=json_object), returning the
	// raw content string for the caller to unmarshal. temperature is
	// 0 — scoring must be repeatable.
	CompleteJSON(ctx context.Context, system, user string, maxTokens int) (string, error)
}

// LiteLLM is the production Client.
type LiteLLM struct {
	BaseURL string // e.g. http://litellm:4000
	APIKey  string // LiteLLM virtual key or master key
	Model   string // alias, e.g. research-utility
	HTTP    *http.Client
}

// NewLiteLLM builds a client. An empty model defaults to
// "research-utility". The HTTP client carries a 90s overall timeout —
// cheap-model calls on a few KB of text should take single-digit
// seconds; anything longer is a proxy or provider problem, not a
// reason to hold a worker.
func NewLiteLLM(baseURL, apiKey, model string) *LiteLLM {
	if model == "" {
		model = "research-utility"
	}
	return &LiteLLM{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		HTTP:    &http.Client{Timeout: 90 * time.Second},
	}
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model          string            `json:"model"`
	Messages       []chatMessage     `json:"messages"`
	Temperature    float64           `json:"temperature"`
	MaxTokens      int               `json:"max_tokens,omitempty"`
	ResponseFormat map[string]string `json:"response_format,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// CompleteJSON implements Client.
func (c *LiteLLM) CompleteJSON(ctx context.Context, system, user string, maxTokens int) (string, error) {
	if c.BaseURL == "" {
		return "", errors.New("llm: base URL not configured")
	}
	body, err := json.Marshal(chatRequest{
		Model: c.Model,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		Temperature:    0,
		MaxTokens:      maxTokens,
		ResponseFormat: map[string]string{"type": "json_object"},
	})
	if err != nil {
		return "", fmt.Errorf("llm: marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("llm: request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	// Usage labels, as headers: the gateway records them with the call.
	if l := LabelsFrom(ctx); len(l.Tags) > 0 {
		req.Header.Set("x-litellm-tags", strings.Join(l.Tags, ","))
	}
	if l := LabelsFrom(ctx); l.Session != "" {
		req.Header.Set("x-litellm-session-id", l.Session)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("llm: post: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", fmt.Errorf("llm: read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("llm: HTTP %d: %s", resp.StatusCode, truncate(string(raw), 300))
	}
	var parsed chatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("llm: decode: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return "", fmt.Errorf("llm: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("llm: empty choices")
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	// Models occasionally wrap JSON in a fence despite json_object mode.
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	return strings.TrimSpace(content), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
