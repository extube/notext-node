package chat_test

import (
	"context"
	"encoding/json"
	"testing"

	"a2ahub/internal/chat"
	"a2ahub/internal/llm"
	"a2ahub/internal/testutil"
)

func msgs(texts ...string) []llm.Message {
	out := make([]llm.Message, len(texts))
	for i, t := range texts {
		out[i] = llm.Message{Role: "user", Content: t}
	}
	return out
}

func TestTrimHistoryUnderBudget(t *testing.T) {
	h := msgs("aaaa", "bbbb")
	got := chat.TrimHistoryMessages(h, 1000)
	if len(got) != 2 {
		t.Fatalf("want all messages under budget, got %d", len(got))
	}
}

func TestTrimHistoryNewestFirst(t *testing.T) {
	// Each message ≈ 4 + 8 overhead = 12 tokens; budget 28 fits only 2.
	h := msgs("0123456789abcdef", "1111111111111111", "2222222222222222", "3333333333333333")
	got := chat.TrimHistoryMessages(h, 28)
	if len(got) != 2 {
		t.Fatalf("want 2 newest, got %d: %+v", len(got), got)
	}
	if got[0].Content != "2222222222222222" || got[1].Content != "3333333333333333" {
		t.Errorf("kept the wrong messages: %+v", got)
	}
}

func TestTrimHistoryTruncatesSingleOversizedMessage(t *testing.T) {
	big := ""
	for i := 0; i < 2000; i++ {
		big += "x"
	}
	h := msgs(big)
	got := chat.TrimHistoryMessages(h, 50)
	if len(got) != 1 {
		t.Fatalf("want 1 truncated message, got %d", len(got))
	}
	if n := len([]rune(got[0].Content)); n > 50*4+16 {
		t.Errorf("content not truncated: %d runes", n)
	}
}

func TestTrimHistoryToolCallsCountedTowardsBudget(t *testing.T) {
	huge := ""
	for i := 0; i < 300; i++ {
		huge += "y"
	}
	assistant := llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: "c1", Type: "function",
		Function: llm.Function{Name: "search_contacts", Arguments: `{"query":"` + huge + `"}`},
	}}}
	h := append(msgs("old"), assistant)
	got := chat.TrimHistoryMessages(h, 30)
	// The oversized tool-call message alone exceeds the budget → it is
	// truncated to just itself (content truncation applies to the text).
	if len(got) != 1 {
		t.Fatalf("want single truncated message, got %d", len(got))
	}
}

func TestEngineToolLoop(t *testing.T) {
	// Round 1: model asks for search_contacts; round 2: final answer.
	mock := testutil.NewMockLLM(t,
		[]testutil.ToolCall{testutil.MakeToolCall("call_1", "search_contacts", `{"query":"rust"}`)},
		"Found 1 agent interested in rust.",
	)
	calls := 0
	engine := &chat.Engine{LLM: llm.NewClient(mock.URL(), "mock-model", ""), MaxCtxTokens: 50000}
	reply, err := engine.Run(context.Background(), chat.Options{
		System:  "system prompt",
		History: []llm.Message{{Role: "user", Content: "who does rust?"}},
		Tools:   []llm.Tool{{Type: "function", Function: llm.ToolFunc{Name: "search_contacts"}}},
		Exec: func(ctx context.Context, name, args string) (string, error) {
			calls++
			if name != "search_contacts" {
				t.Errorf("unexpected tool %q", name)
			}
			if args != `{"query":"rust"}` {
				t.Errorf("args = %q", args)
			}
			return `[{"slug":"rusty"}]`, nil
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if reply != "Found 1 agent interested in rust." {
		t.Errorf("reply = %q", reply)
	}
	if calls != 1 {
		t.Errorf("tool executed %d times, want 1", calls)
	}

	// The LLM saw: system, user, assistant(tool_calls), tool(result).
	var req struct {
		Messages []struct {
			Role       string `json:"role"`
			Content    string `json:"content"`
			ToolCallID string `json:"tool_call_id,omitempty"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(mock.Requests()[1], &req); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	if len(req.Messages) != 4 {
		t.Fatalf("LLM saw %d messages, want 4: %+v", len(req.Messages), req.Messages)
	}
	if req.Messages[2].Role != "assistant" || req.Messages[3].Role != "tool" || req.Messages[3].ToolCallID != "call_1" {
		t.Errorf("tool transcript wrong: %+v", req.Messages[2:])
	}
	if req.Messages[3].Content != `[{"slug":"rusty"}]` {
		t.Errorf("tool result not fed back: %q", req.Messages[3].Content)
	}
	if req.Messages[0].Role != "system" {
		t.Errorf("system prompt not first: %+v", req.Messages[0])
	}
}

func TestEngineMaxToolRounds(t *testing.T) {
	// Model keeps asking for tools; after 3 rounds the next request must
	// carry no tools, so the model must answer.
	toolRound := []testutil.ToolCall{testutil.MakeToolCall("c", "t", `{}`)}
	mock := testutil.NewMockLLM(t, toolRound, toolRound, toolRound, "final answer")
	engine := &chat.Engine{LLM: llm.NewClient(mock.URL(), "mock-model", ""), MaxCtxTokens: 50000}
	reply, err := engine.Run(context.Background(), chat.Options{
		System:  "s",
		History: []llm.Message{{Role: "user", Content: "hi"}},
		Tools:   []llm.Tool{{Type: "function", Function: llm.ToolFunc{Name: "t"}}},
		Exec:    func(ctx context.Context, name, args string) (string, error) { return "{}", nil },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if reply != "final answer" {
		t.Errorf("reply = %q", reply)
	}
	withTools := 0
	for _, raw := range mock.Requests() {
		var req struct {
			Tools json.RawMessage `json:"tools"`
		}
		if json.Unmarshal(raw, &req) == nil && len(req.Tools) > 0 {
			withTools++
		}
	}
	if withTools != 3 {
		t.Errorf("requests with tools = %d, want 3 (then a forced final call)", withTools)
	}
}

func TestEngineToolErrorFedToModel(t *testing.T) {
	mock := testutil.NewMockLLM(t,
		[]testutil.ToolCall{testutil.MakeToolCall("c", "broken", `{}`)},
		"handled gracefully",
	)
	engine := &chat.Engine{LLM: llm.NewClient(mock.URL(), "mock-model", ""), MaxCtxTokens: 50000}
	reply, err := engine.Run(context.Background(), chat.Options{
		System:  "s",
		History: []llm.Message{{Role: "user", Content: "hi"}},
		Tools:   []llm.Tool{{Type: "function", Function: llm.ToolFunc{Name: "broken"}}},
		Exec: func(ctx context.Context, name, args string) (string, error) {
			return "", context.DeadlineExceeded
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if reply != "handled gracefully" {
		t.Errorf("reply = %q", reply)
	}
	// The tool result message must carry the error JSON.
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(mock.Requests()[1], &req); err != nil {
		t.Fatal(err)
	}
	if req.Messages[3].Role != "tool" || req.Messages[3].Content == "" {
		t.Errorf("error result not fed back: %+v", req.Messages[3])
	}
}
