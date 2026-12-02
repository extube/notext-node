package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"a2ahub/internal/llm"
)

func TestChatParsesContentAndSendsModel(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var body struct {
			Model    string          `json:"model"`
			Messages []llm.Message   `json:"messages"`
			Tools    json.RawMessage `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel = body.Model
		if len(body.Messages) == 0 {
			t.Errorf("messages missing")
		}
		if len(body.Tools) == 0 {
			t.Errorf("tools missing")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"1","model":"m","choices":[{"message":{"role":"assistant","content":"hello"}}]}`)
	}))
	defer srv.Close()

	c := llm.NewClient(srv.URL+"/v1", "m", "sk-secret")
	msg, err := c.Chat(context.Background(), llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
		Tools:    []llm.Tool{{Type: "function", Function: llm.ToolFunc{Name: "t"}}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if msg.Content != "hello" || msg.Role != "assistant" {
		t.Errorf("unexpected message: %+v", msg)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer sk-secret" {
		t.Errorf("auth header = %q", gotAuth)
	}
	if gotModel != "m" {
		t.Errorf("model = %q", gotModel)
	}
}

func TestChatParsesToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[
			{"id":"call_1","type":"function","function":{"name":"search_contacts","arguments":"{\"query\":\"rust\"}"}}
		]}}]}`)
	}))
	defer srv.Close()

	c := llm.NewClient(srv.URL, "m", "")
	msg, err := c.Chat(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("tool calls = %+v", msg.ToolCalls)
	}
	tc := msg.ToolCalls[0]
	if tc.ID != "call_1" || tc.Function.Name != "search_contacts" {
		t.Errorf("tool call: %+v", tc)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		t.Fatalf("arguments not JSON: %v", err)
	}
	if args["query"] != "rust" {
		t.Errorf("args: %+v", args)
	}
}

func TestAuthHeaderOmittedWhenKeyEmpty(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"x"}}]}`)
	}))
	defer srv.Close()
	c := llm.NewClient(srv.URL, "m", "")
	if _, err := c.Chat(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("Authorization header must be omitted, got %q", gotAuth)
	}
}

func TestHTTPErrorSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, `{"error":"upstream"}`)
	}))
	defer srv.Close()
	c := llm.NewClient(srv.URL, "m", "")
	_, err := c.Chat(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if err == nil {
		t.Fatal("want error")
	}
	if got := err.Error(); !contains(got, "502") || !contains(got, "upstream") {
		t.Errorf("error should mention status and body, got %q", got)
	}
}

func TestModelsHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %q", r.URL.Path)
		}
		io.WriteString(w, `{"data":[{"id":"a"},{"id":"b"}]}`)
	}))
	defer srv.Close()
	c := llm.NewClient(srv.URL+"/v1", "m", "")
	ids, err := c.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(ids) != 2 || ids[0] != "a" {
		t.Errorf("ids = %v", ids)
	}
	if !c.Healthy(context.Background()) {
		t.Error("Healthy should be true")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
