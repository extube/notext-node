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
	"sync"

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
	// MaxTokens caps one LLM completion (max_tokens on every
	// chat/completions call); 0 = the provider default. Wired from the
	// LLMMaxTokens config (A2A_HUB_LLM_MAX_TOKENS).
	MaxTokens int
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
	// Guardrails enables the topic guardrails of RunGuarded (off-topic
	// messages are declined with a canned stub instead of an LLM call).
	Guardrails bool
	// Lang selects the guardrail stub language (the agent's primary
	// language; uncovered languages fall back to English).
	Lang string
	// Usage receives every LLM round's token usage (the per-user quota
	// meter, owner directive 2026-12-08). Real numbers when the upstream
	// reported `usage`, an estimate otherwise (the script-aware
	// estimator of budget.go). nil = not metered.
	Usage func(promptTokens, completionTokens int64)
}

// Run generates one reply (no topic guardrails). It returns the final
// assistant content.
func (e *Engine) Run(ctx context.Context, o Options) (string, error) {
	return e.runLLM(ctx, o)
}

// RunGuarded generates one reply under the topic guardrails. When the
// current user message is off-topic, the LLM is not called at all: the
// rejected exchange is answered with the canned polite stub, and
// guarded=true tells the caller to persist it as an agent reply marked
// "dangerous" (chat.DangerousMeta) so the guard persists in context and
// the stub is displayed in the client's chat. Guarding is active when
// o.Guardrails is set.
func (e *Engine) RunGuarded(ctx context.Context, o Options) (reply string, guarded bool, err error) {
	if o.Guardrails && IsOffTopic(lastUserMessage(o.History)) {
		return GuardrailStub(o.Lang), true, nil
	}
	reply, err = e.runLLM(ctx, o)
	return reply, false, err
}

// runLLM runs the tool-use loop against the LLM.
func (e *Engine) runLLM(ctx context.Context, o Options) (string, error) {
	msgs := make([]llm.Message, 0, len(o.History)+1)
	msgs = append(msgs, llm.Message{Role: "system", Content: o.System})
	msgs = append(msgs, TrimHistoryMessages(o.History, e.MaxCtxTokens)...)

	repaired := false
	for round := 0; ; round++ {
		req := llm.ChatRequest{Model: "", Messages: msgs, MaxTokens: e.MaxTokens}
		if o.Tools != nil && round < maxToolRounds {
			req.Tools = o.Tools
		}
		reply, err := e.LLM.Chat(ctx, req)
		if err != nil {
			return "", fmt.Errorf("chat: llm: %w", err)
		}
		e.reportUsage(o.Usage, msgs, reply.Content, reply.Usage)
		if len(reply.ToolCalls) == 0 || req.Tools == nil {
			// §CONTINUATION-REPAIR (owner bug report 2026-12-08): the
			// model sometimes announces an action and stops mid-plan
			// ("Сейчас спрошу «Кибер-Безопасность»:" — trailing colon,
			// no tool call, turn over; the user must ask again). ONE
			// repair round continues it: the announced turn is persisted
			// (the transcript shows it), and the instruction turn forces
			// either the tool call or the final answer.
			if !repaired && announcesAction(reply.Content) {
				repaired = true
				msgs = append(msgs, *reply)
				if o.Persist != nil {
					if err := o.Persist(*reply); err != nil {
						return "", fmt.Errorf("chat: persist announced turn: %w", err)
					}
				}
				msgs = append(msgs, llm.Message{Role: "user", Content: repairPrompt})
				continue
			}
			return reply.Content, nil
		}

		msgs = append(msgs, *reply)
		if o.Persist != nil {
			if err := o.Persist(*reply); err != nil {
				return "", fmt.Errorf("chat: persist tool call: %w", err)
			}
		}
		results := e.ExecTools(ctx, o.Exec, reply.ToolCalls)
		for i, tc := range reply.ToolCalls {
			toolMsg := llm.Message{Role: "tool", ToolCallID: tc.ID, Content: results[i]}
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

// ExecTools executes one round's tool calls CONCURRENTLY, preserving the
// call order of the results (results[i] = the result of tcs[i]). Most
// rounds carry a single call (one goroutine, negligible overhead); when
// the model batches several lookups, they run side by side instead of
// serially. Skill-side shared state (the outreach budget in
// skills.CallContext) is thread-safe — semantics are unchanged.
func (e *Engine) ExecTools(ctx context.Context, exec ToolExecutor, tcs []llm.ToolCall) []string {
	results := make([]string, len(tcs))
	var wg sync.WaitGroup
	for i, tc := range tcs {
		wg.Add(1)
		go func(i int, tc llm.ToolCall) {
			defer wg.Done()
			results[i] = e.execTool(ctx, exec, tc)
		}(i, tc)
	}
	wg.Wait()
	return results
}

// StreamHandler receives the events of a streaming run. Both fields
// are optional (nil skips delivery). Delta is called for every answer
// text delta AS IT ARRIVES, in order; Phase is called once per hub
// tool execution, right before the tool runs (tool executions are NOT
// streamed — they emit phase events).
type StreamHandler struct {
	Delta func(text string)
	Phase func(tool string)
}

func (h StreamHandler) emitDelta(text string) {
	if h.Delta != nil && text != "" {
		h.Delta(text)
	}
}

func (h StreamHandler) emitPhase(tool string) {
	if h.Phase != nil && tool != "" {
		h.Phase(tool)
	}
}

// RunStream is Run with a streaming final answer: the SAME tool loop,
// with the LLM called through the streaming client. Text deltas of
// every generated turn are delivered to h.Delta in order (tool-call
// turns carry no content deltas on the wire; if a model does emit
// content before requesting tools, those deltas are part of the
// persisted assistant tool-call turn — the stream stays a faithful
// view of what is stored). Tool executions are not streamed: h.Phase
// fires per tool start. Persist semantics are byte-identical to Run.
func (e *Engine) RunStream(ctx context.Context, o Options, h StreamHandler) (string, error) {
	return e.runLLMStream(ctx, o, h)
}

// RunGuardedStream is RunGuarded with a streaming reply. An off-topic
// message short-circuits with NO LLM call: the canned polite stub is
// delivered as ONE delta event and returned (guarded=true — the caller
// persists it marked "dangerous", exactly like the sync path).
func (e *Engine) RunGuardedStream(ctx context.Context, o Options, h StreamHandler) (reply string, guarded bool, err error) {
	if o.Guardrails && IsOffTopic(lastUserMessage(o.History)) {
		stub := GuardrailStub(o.Lang)
		h.emitDelta(stub)
		return stub, true, nil
	}
	reply, err = e.runLLMStream(ctx, o, h)
	return reply, false, err
}

// runLLMStream runs the tool-use loop against the LLM with streaming.
// The loop shape is byte-identical to runLLM; only the LLM call and the
// phase event differ.
func (e *Engine) runLLMStream(ctx context.Context, o Options, h StreamHandler) (string, error) {
	msgs := make([]llm.Message, 0, len(o.History)+1)
	msgs = append(msgs, llm.Message{Role: "system", Content: o.System})
	msgs = append(msgs, TrimHistoryMessages(o.History, e.MaxCtxTokens)...)

	repaired := false
	for round := 0; ; round++ {
		req := llm.ChatRequest{Model: "", Messages: msgs, MaxTokens: e.MaxTokens}
		if o.Tools != nil && round < maxToolRounds {
			req.Tools = o.Tools
		}
		reply, err := e.LLM.ChatStream(ctx, req, h.Delta)
		if err != nil {
			return "", fmt.Errorf("chat: llm: %w", err)
		}
		e.reportUsage(o.Usage, msgs, reply.Content, reply.Usage)
		if len(reply.ToolCalls) == 0 || req.Tools == nil {
			// §CONTINUATION-REPAIR: the same one-shot repair as the sync
			// runLLM — the repair round's deltas stream live (the user
			// watches the continuation), and the announced turn persists
			// exactly like a tool-call turn.
			if !repaired && announcesAction(reply.Content) {
				repaired = true
				msgs = append(msgs, *reply)
				if o.Persist != nil {
					if err := o.Persist(*reply); err != nil {
						return "", fmt.Errorf("chat: persist announced turn: %w", err)
					}
				}
				msgs = append(msgs, llm.Message{Role: "user", Content: repairPrompt})
				continue
			}
			return reply.Content, nil
		}

		msgs = append(msgs, *reply)
		if o.Persist != nil {
			if err := o.Persist(*reply); err != nil {
				return "", fmt.Errorf("chat: persist tool call: %w", err)
			}
		}
		for _, tc := range reply.ToolCalls {
			h.emitPhase(tc.Function.Name)
		}
		results := e.ExecTools(ctx, o.Exec, reply.ToolCalls)
		for i, tc := range reply.ToolCalls {
			toolMsg := llm.Message{Role: "tool", ToolCallID: tc.ID, Content: results[i]}
			msgs = append(msgs, toolMsg)
			if o.Persist != nil {
				if err := o.Persist(toolMsg); err != nil {
					return "", fmt.Errorf("chat: persist tool result: %w", err)
				}
			}
		}
	}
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

// repairPrompt is the ONE-shot continuation instruction of the
// §CONTINUATION-REPAIR: a reply that announces an action and stops
// mid-plan is continued immediately (call the tool, or give the final
// answer) instead of leaving the user to ask again.
const repairPrompt = "Your previous message announced an action but ended without performing it. Continue now: if a needed tool is offered, call it; otherwise give the final answer in words. Do not announce an action without performing it."

// announcesAction reports whether a reply ends mid-plan: an announced
// but unperformed action (the text trails off at a colon — "Сейчас
// спрошу «X»:" with nothing after). A final answer legitimately ends
// with a sentence, a list item or a question; a TRAILING COLON means
// the list/action it promised never arrived — an incomplete reply
// either way.
func announcesAction(content string) bool {
	return strings.HasSuffix(strings.TrimSpace(content), ":")
}

// reportUsage delivers one round's token usage to the quota meter: the
// REAL numbers when the upstream reported `usage` (non-streaming
// calls), the script-aware ESTIMATE otherwise (streaming calls — some
// upstreams reject stream_options, so it is not requested by default).
// The request size is estimated from the sent messages (content + the
// per-message overhead, the same math as the history budget).
func (e *Engine) reportUsage(sink func(promptTokens, completionTokens int64), sent []llm.Message, replyContent string, real *llm.ChatUsageResult) {
	if sink == nil {
		return
	}
	if real != nil && (real.PromptTokens > 0 || real.CompletionTokens > 0) {
		sink(real.PromptTokens, real.CompletionTokens)
		return
	}
	prompt := int64(0)
	for i := range sent {
		prompt += int64(messageTokens(sent[i]))
	}
	sink(prompt, int64(TokenEstimate(replyContent)))
}

// TrimContent truncates content to a maximum display length.
func TrimContent(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "…"
}
