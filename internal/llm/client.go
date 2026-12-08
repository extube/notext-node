// Package llm is a minimal OpenAI-compatible chat client: POST
// {LLM_URL}/chat/completions (Bearer auth when an API key is configured)
// and GET {LLM_URL}/models for health checks. Tool-calls in the OpenAI
// format are supported.
package llm

import (
	"bufio"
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
// ToolCallID identifies the call. Usage (non-streaming calls whose
// upstream reported it) rides back to the quota meter on the message.
type Message struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCalls  []ToolCall       `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Usage      *ChatUsageResult `json:"-"`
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
	// MaxTokens caps the completion length (max_tokens); 0/omitted = the
	// provider default. The engine sets it from the LLMMaxTokens config.
	MaxTokens int `json:"max_tokens,omitempty"`
	// Stream switches the request to the SSE streaming variant
	// (stream: true). Only ChatStream sets it; Chat always sends a
	// non-streaming request (omitempty keeps the field off the wire).
	Stream bool `json:"stream,omitempty"`
}

// ChatUsage is the token usage of one completion (OpenAI-compatible
// `usage`; the per-user quota meter). Some upstreams omit it — the
// callers fall back to the engine's estimator.
type ChatUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
}

// ChatResponse is the parsed chat/completions response (subset).
type ChatResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Usage *ChatUsage `json:"usage,omitempty"`
}

// Model is one entry of GET /models.
type Model struct {
	ID string `json:"id"`
}

// ChatUsageResult is what a completion call reports to the quota meter:
// the REAL usage when the upstream returned it, or nil (the caller then
// estimates). Chat fills it from the response's `usage` object;
// ChatStream returns nil (estimated by the caller — some upstreams
// reject stream_options, so it is not requested by default).
type ChatUsageResult struct {
	PromptTokens     int64
	CompletionTokens int64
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
	if parsed.Usage != nil {
		msg.Usage = &ChatUsageResult{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
		}
	}
	return &msg, nil
}

// streamChoice is one SSE choice of a streaming completion.
type streamChoice struct {
	Index int `json:"index"`
	Delta struct {
		Content   string          `json:"content"`
		ToolCalls []streamToolDlt `json:"tool_calls,omitempty"`
	} `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

// streamToolDlt is one incremental piece of a tool call in a delta
// (merged by Index into a complete ToolCall).
type streamToolDlt struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// ChatStream performs one streaming chat completion (stream: true) and
// parses the upstream OpenAI-compatible SSE: every content delta is
// delivered to onDelta AS IT ARRIVES (call onDelta(nil) safe — nil is
// allowed and just skips delivery), and the assembled assistant
// message (content + merged tool calls) is returned at the end. Same
// Bearer auth and error mapping as Chat: a non-2xx upstream answer is
// an error carrying the HTTP status (5xx keeps the 502 semantics of
// the callers). The non-streaming Chat is untouched — existing callers
// keep using it.
//
// Unlike Chat (whose http.Client carries a 60s total timeout), the
// streaming call has no total deadline of its own: generation is
// bounded by the caller's context (deltas keep the connection alive;
// the engine's callers set the deadline).
func (c *Client) ChatStream(ctx context.Context, req ChatRequest, onDelta func(string)) (*Message, error) {
	if req.Model == "" {
		req.Model = c.model
	}
	req.Stream = true
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("llm: marshal request: %w", err)
	}
	start := time.Now()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("llm: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	// Streaming must survive long generations: no total client timeout
	// here (the caller's context is the deadline) — Chat keeps its own
	// 60s cap, so this is strictly more capable, never a regression.
	resp, err := (&http.Client{}).Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("llm: request /chat/completions: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		head, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("llm: /chat/completions returned HTTP %d: %s", resp.StatusCode, truncate(string(head), 300))
	}
	dec := bufio.NewScanner(resp.Body)
	dec.Buffer(make([]byte, 0, 64*1024), 4<<20)
	var content strings.Builder
	var calls []ToolCall
	finish := ""
	var ttft time.Duration // first-token latency (request → first content delta)
	for dec.Scan() {
		line := dec.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[len("data:"):])
		if payload == "" || strings.HasPrefix(payload, "[DONE]") {
			if payload != "" {
				break
			}
			continue
		}
		var frame struct {
			Choices []streamChoice `json:"choices"`
			// Some upstreams report errors mid-stream as an error
			// object in the SSE payload.
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			return nil, fmt.Errorf("llm: parse stream delta: %w", err)
		}
		if frame.Error != nil {
			return nil, fmt.Errorf("llm: stream error: %s", frame.Error.Message)
		}
		for _, delta := range frame.Choices {
			if delta.Delta.Content != "" {
				if ttft == 0 {
					ttft = time.Since(start)
				}
				content.WriteString(delta.Delta.Content)
				if onDelta != nil {
					onDelta(delta.Delta.Content)
				}
			}
			for _, tc := range delta.Delta.ToolCalls {
				for calls == nil || tc.Index >= len(calls) {
					calls = append(calls, ToolCall{})
				}
				if tc.ID != "" {
					calls[tc.Index].ID = tc.ID
					calls[tc.Index].Type = "function"
				}
				if tc.Function.Name != "" {
					calls[tc.Index].Function.Name = tc.Function.Name
				}
				calls[tc.Index].Function.Arguments += tc.Function.Arguments
			}
			if delta.FinishReason != nil && *delta.FinishReason != "" {
				finish = *delta.FinishReason
			}
		}
	}
	if err := dec.Err(); err != nil {
		return nil, fmt.Errorf("llm: read stream: %w", err)
	}
	msg := &Message{Role: "assistant", Content: content.String(), ToolCalls: calls}
	slog.Info("llm chat stream",
		slog.String("model", req.Model),
		slog.String("finish", finish),
		slog.Int("tool_calls", len(msg.ToolCalls)),
		// First-token latency: separates the relay/network + prompt
		// processing time (TTFT) from the generation time (total − ttft)
		// — the number that decides whether the endpoint/model choice is
		// the bottleneck.
		slog.Duration("ttft", ttft),
		slog.Duration("latency", time.Since(start)),
	)
	return msg, nil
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
