// Package testutil builds an in-memory, fully-wired hub for tests:
// SQLite (":memory:"), a mock-LLM-backed chat engine, and ready-made
// /api and /a2a routers.
package testutil

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"a2ahub/internal/a2a"
	"a2ahub/internal/api"
	"a2ahub/internal/chat"
	"a2ahub/internal/config"
	"a2ahub/internal/db"
	"a2ahub/internal/llm"
	"a2ahub/internal/persona"
	"a2ahub/internal/skills"
)

// Hub is a wired test instance of the service.
type Hub struct {
	DB       *db.DB
	Cfg      *config.Config
	Engine   *chat.Engine
	Executor *skills.Executor
	API      http.Handler
	A2A      http.Handler
	HubCard  http.Handler

	// APIDeps is the Deps the API router was built from — tests tweak
	// tunables through it before serving.
	APIDeps *api.Deps
}

// New returns a fresh Hub wired to the mock LLM at llmURL.
func New(t *testing.T, llmURL string) *Hub {
	t.Helper()
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	cfg := &config.Config{
		Addr: "127.0.0.1:0", DBPath: ":memory:",
		LLMURL: llmURL, LLMModel: "mock-model",
		PublicBaseURL: "http://hub.test",
		MaxCtxTokens:  50000,
		SessionTTL:    24 * time.Hour,
		// Demo knobs: production-like defaults (tests override the
		// fields they exercise).
		DemoQuotaDailyNano: 800_000_000,
		DemoMaxUsers:       1000,
		DemoTTL:            7 * 24 * time.Hour,
		DemoIPBurst:        3,
		DemoIPRefill:       5 * time.Minute,
		// Guest knobs: production-like defaults (tests override).
		GuestMaxUsers:      1000,
		GuestIPBurst:       3,
		GuestIPRefill:      5 * time.Minute,
		GuestLoginIPBurst:  10,
		GuestLoginIPRefill: 30 * time.Second,
	}
	client := llm.NewClient(llmURL, cfg.LLMModel, "")
	executor := &skills.Executor{DB: d}
	assembler := persona.NewAssembler(d)
	engine := &chat.Engine{LLM: client, Skills: executor, MaxCtxTokens: cfg.MaxCtxTokens}
	a2aDeps := &a2a.Deps{Cfg: cfg, DB: d, Persona: assembler, Engine: engine, Skills: executor, LLM: client}
	executor.Sender = a2aDeps
	// Mirror production mounting: /a2a prefix stripped before the router.
	a2aMux := http.NewServeMux()
	a2aMux.Handle("/", http.StripPrefix("/a2a", a2a.NewRouter(a2aDeps)))
	apiDeps := &api.Deps{DB: d, Persona: assembler, Engine: engine, Skills: executor, LLM: client, Cfg: cfg}
	return &Hub{
		DB:       d,
		Cfg:      cfg,
		Engine:   engine,
		Executor: executor,
		API:      api.NewRouter(apiDeps),
		APIDeps:  apiDeps,
		A2A:      a2aMux,
		HubCard:  http.HandlerFunc(a2aDeps.ServeHubCard),
	}
}

// ToolCall is a canned assistant tool call.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// MakeToolCall is a convenience constructor for ToolCall.
func MakeToolCall(id, name, args string) ToolCall {
	tc := ToolCall{ID: id, Type: "function"}
	tc.Function.Name = name
	tc.Function.Arguments = args
	return tc
}

// MockLLM is a canned OpenAI-compatible chat/completions server. Each
// chat request consumes the next response (the last one repeats);
// /models always answers healthy. It records request bodies.
//
// Streaming (pass 4): a request with "stream": true is answered with
// the SAME canned reply encoded as OpenAI-compatible SSE — content
// replies are split into StreamChunkSize-rune chunks (one `delta`
// event each), tool-call replies stream one delta carrying the call.
// Tuneables for tests: StreamDelay pauses before the stream opens,
// StreamChunkDelay between chunks, StreamStatus forces a non-2xx
// status (upstream failure — the 502 semantics of the callers).
type MockLLM struct {
	srv  *httptest.Server
	mu   sync.Mutex
	idx  int
	reqs []json.RawMessage

	// Streaming tuneables (set before the requests fly).
	StreamChunkSize  int           // runes per content chunk (default 5)
	StreamDelay      time.Duration // before the stream opens
	StreamChunkDelay time.Duration // between content chunks
	StreamStatus     int           // non-2xx → upstream failure
}

// URL returns the mock server base URL.
func (m *MockLLM) URL() string { return m.srv.URL }

// Requests returns the chat request bodies received so far.
func (m *MockLLM) Requests() []json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]json.RawMessage(nil), m.reqs...)
}

// NewMockLLM builds a MockLLM with the given canned replies.
// Each reply is one of: a content string (assistant text), or a list of
// tool calls the assistant wants to make.
func NewMockLLM(t *testing.T, replies ...any) *MockLLM {
	t.Helper()
	if len(replies) == 0 {
		replies = []any{"ok"}
	}
	m := &MockLLM{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "mock-model"}}})
			return
		}
		m.mu.Lock()
		m.reqs = append(m.reqs, body)
		i := m.idx
		if i < len(replies)-1 {
			m.idx = i + 1
		}
		chunk := m.StreamChunkSize
		delay := m.StreamDelay
		chunkDelay := m.StreamChunkDelay
		status := m.StreamStatus
		m.mu.Unlock()

		var probe struct {
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(body, &probe)
		if probe.Stream {
			m.streamReply(t, w, r, replies[i], chunk, delay, chunkDelay, status)
			return
		}

		msg := map[string]any{"role": "assistant"}
		switch v := replies[i].(type) {
		case string:
			msg["content"] = v
		case []ToolCall:
			msg["tool_calls"] = v
		default:
			t.Errorf("mock LLM: unsupported reply type %T", v)
		}
		resp := map[string]any{
			"id": "chatcmpl-mock", "model": "mock-model",
			"choices": []map[string]any{{"message": msg, "finish_reason": "stop"}},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

// streamReply serves one canned reply as OpenAI-compatible SSE.
func (m *MockLLM) streamReply(t *testing.T, w http.ResponseWriter, r *http.Request, reply any, chunkSize int, delay, chunkDelay time.Duration, status int) {
	t.Helper()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 && (status < 200 || status > 299) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream exploded"}}`)
		return
	}
	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	frame := func(delta map[string]any, finish any) {
		resp := map[string]any{
			"id": "chatcmpl-mock", "model": "mock-model",
			"choices": []map[string]any{{"delta": delta, "finish_reason": finish}},
		}
		b, _ := json.Marshal(resp)
		_, _ = io.WriteString(w, "data: "+string(b)+"\n\n")
		fl.Flush()
	}
	switch v := reply.(type) {
	case string:
		if chunkSize <= 0 {
			chunkSize = 5
		}
		runes := []rune(v)
		for off := 0; off < len(runes); off += chunkSize {
			end := off + chunkSize
			if end > len(runes) {
				end = len(runes)
			}
			frame(map[string]any{"content": string(runes[off:end])}, nil)
			if chunkDelay > 0 {
				select {
				case <-time.After(chunkDelay):
				case <-r.Context().Done():
					return
				}
			}
		}
	case []ToolCall:
		for i, tc := range v {
			b, err := json.Marshal(tc)
			if err != nil {
				t.Errorf("mock LLM stream: marshal tool call: %v", err)
				return
			}
			// The delta carries the tool call with its stream index.
			var raw map[string]any
			_ = json.Unmarshal(b, &raw)
			raw["index"] = i
			frame(map[string]any{"tool_calls": []any{raw}}, nil)
		}
	default:
		t.Errorf("mock LLM stream: unsupported reply type %T", v)
	}
	frame(map[string]any{}, "stop")
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	fl.Flush()
}
