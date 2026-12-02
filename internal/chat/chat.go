// Package chat is the session engine: it builds the LLM request
// (persona system prompt + in-budget history + hub tools), runs the
// tool-use loop (max 3 tool rounds), and hands the final reply back to
// the caller (user chat or A2A task).
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"a2ahub/internal/db"
	"a2ahub/internal/llm"
	"a2ahub/internal/skills"
)

// maxToolRounds bounds the number of tool-use rounds per reply.
const maxToolRounds = 3

// Engine runs LLM-backed replies.
type Engine struct {
	LLM          *llm.Client
	Skills       *skills.Executor
	MaxCtxTokens int
}

// ToolExecutor executes one hub tool call.
type ToolExecutor func(ctx context.Context, name, argsJSON string) (string, error)

// Options describes one reply generation.
type Options struct {
	// System is the assembled persona prompt (already cached by persona).
	System string
	// History is the conversation so far (without the system prompt).
	History []llm.Message
	// Tools enables the hub tool-use loop when non-empty.
	Tools []llm.Tool
	// Exec executes tool calls; required when Tools is set.
	Exec ToolExecutor
	// Persist is called for every intermediate message (assistant tool
	// calls and tool results) so callers can store the full turn.
	Persist func(llm.Message) error
}

// Run generates one reply. It returns the final assistant content.
func (e *Engine) Run(ctx context.Context, o Options) (string, error) {
	msgs := make([]llm.Message, 0, len(o.History)+1)
	msgs = append(msgs, llm.Message{Role: "system", Content: o.System})
	msgs = append(msgs, TrimHistoryMessages(o.History, e.MaxCtxTokens)...)

	for round := 0; ; round++ {
		req := llm.ChatRequest{Model: "", Messages: msgs}
		if o.Tools != nil && round < maxToolRounds {
			req.Tools = o.Tools
		}
		reply, err := e.LLM.Chat(ctx, req)
		if err != nil {
			return "", fmt.Errorf("chat: llm: %w", err)
		}
		if len(reply.ToolCalls) == 0 || req.Tools == nil {
			return reply.Content, nil
		}

		msgs = append(msgs, *reply)
		if o.Persist != nil {
			if err := o.Persist(*reply); err != nil {
				return "", fmt.Errorf("chat: persist tool call: %w", err)
			}
		}
		for _, tc := range reply.ToolCalls {
			result := e.execTool(ctx, o.Exec, tc)
			toolMsg := llm.Message{Role: "tool", ToolCallID: tc.ID, Content: result}
			msgs = append(msgs, toolMsg)
			if o.Persist != nil {
				if err := o.Persist(toolMsg); err != nil {
					return "", fmt.Errorf("chat: persist tool result: %w", err)
				}
			}
		}
	}
}

func (e *Engine) execTool(ctx context.Context, exec ToolExecutor, tc llm.ToolCall) string {
	if exec == nil {
		return `{"error":"no tool executor"}`
	}
	defer func() {
		if r := recover(); r != nil {
			// Defensive: a panicking skill must not kill the server.
		}
	}()
	result, err := exec(ctx, tc.Function.Name, tc.Function.Arguments)
	if err != nil {
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		return string(b)
	}
	return result
}

// HistoryFromConversation converts stored chat messages to LLM history.
// role: user → user, agent → assistant (with tool_calls when stored),
// tool → tool (with tool_call_id from metadata).
func HistoryFromConversation(msgs []db.ConversationMessage) []llm.Message {
	out := make([]llm.Message, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "user":
			out = append(out, llm.Message{Role: "user", Content: m.Content})
		case "agent":
			assistant := llm.Message{Role: "assistant", Content: m.Content}
			if m.Metadata != "" {
				var meta struct {
					ToolCalls []llm.ToolCall `json:"tool_calls"`
				}
				if json.Unmarshal([]byte(m.Metadata), &meta) == nil && len(meta.ToolCalls) > 0 {
					assistant.ToolCalls = meta.ToolCalls
				}
			}
			out = append(out, assistant)
		case "tool":
			var meta struct {
				ToolCallID string `json:"tool_call_id"`
			}
			if m.Metadata != "" {
				_ = json.Unmarshal([]byte(m.Metadata), &meta)
			}
			out = append(out, llm.Message{Role: "tool", ToolCallID: meta.ToolCallID, Content: m.Content})
		}
	}
	return out
}

// MetadataForToolCalls serializes an assistant tool-call turn for storage.
func MetadataForToolCalls(tcs []llm.ToolCall) string {
	b, err := json.Marshal(map[string]any{"tool_calls": tcs})
	if err != nil {
		return ""
	}
	return string(b)
}

// MetadataForToolResult serializes a tool result for storage.
func MetadataForToolResult(toolCallID string) string {
	b, err := json.Marshal(map[string]string{"tool_call_id": toolCallID})
	if err != nil {
		return ""
	}
	return string(b)
}

// ErrNoReply is returned when the model produced an empty answer.
var ErrNoReply = errors.New("chat: model returned an empty reply")

// TrimContent truncates content to a maximum display length.
func TrimContent(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "…"
}
