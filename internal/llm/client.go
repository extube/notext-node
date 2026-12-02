// Package llm is a minimal OpenAI-compatible chat client: POST
// {LLM_URL}/chat/completions (Bearer auth when an API key is configured)
// and GET {LLM_URL}/models for health checks. Tool-calls in the OpenAI
// format are supported.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Client talks to one OpenAI-compatible endpoint.
type Client struct {
	baseURL string
	model   string
	apiKey  string
	hc      *http.Client
}

// NewClient returns a client for the given base URL (e.g.
// "http://localhost:8000/v1"). The Authorization header is omitted when
// apiKey is empty.
func NewClient(baseURL, model, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		model:   model,
		apiKey:  apiKey,
		hc:      &http.Client{Timeout: 60 * time.Second},
	}
}

// Message is one chat message. For assistant tool calls, ToolCalls is
// set and Content may be empty; for tool results, Role is "tool" and
// ToolCallID identifies the call.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolCall is one function call requested by the model.
type ToolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"` // "function"
	Function Function `json:"function"`
}

// Function is the name+arguments of a tool call.
type Function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON object as string
}

// ToolFunc is one tool's function definition.
type ToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// Tool is one tool definition.
type Tool struct {
	Type     string   `json:"type"` // "function"
	Function ToolFunc `json:"function"`
}

// ChatRequest is the chat/completions request body.
type ChatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []Tool    `json:"tools,omitempty"`
}

// ChatResponse is the parsed chat/completions response (subset).
type ChatResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
}

// Model is one entry of GET /models.
type Model struct {
	ID string `json:"id"`
}

// Chat performs one chat completion and returns the assistant message.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (*Message, error) {
	if req.Model == "" {
		req.Model = c.model
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("llm: marshal request: %w", err)
	}
	start := time.Now()
	respBody, err := c.post(ctx, "/chat/completions", body)
	if err != nil {
		return nil, err
	}
	var parsed ChatResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("llm: parse response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("llm: empty choices in response")
	}
	msg := parsed.Choices[0].Message
	model := parsed.Model
	if model == "" {
		model = req.Model
	}
	slog.Info("llm chat",
		slog.String("model", model),
		slog.String("finish", parsed.Choices[0].FinishReason),
		slog.Int("tool_calls", len(msg.ToolCalls)),
		slog.Duration("latency", time.Since(start)),
	)
	return &msg, nil
}

// Models lists the models of the endpoint — used for health checks.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	respBody, err := c.post(ctx, "/models", nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data []Model `json:"data"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("llm: parse models: %w", err)
	}
	ids := make([]string, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// Healthy reports whether the endpoint answers /models within a short
// deadline.
func (c *Client) Healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := c.Models(ctx)
	return err == nil
}

func (c *Client) post(ctx context.Context, path string, body []byte) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, rdr)
	if err != nil {
		return nil, fmt.Errorf("llm: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: request %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("llm: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("llm: %s returned HTTP %d: %s", path, resp.StatusCode, truncate(string(data), 300))
	}
	return data, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
