package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"a2ahub/internal/db"
	"a2ahub/internal/testutil"
)

type rr struct {
	status int
	body   []byte
	header http.Header
}

func do(t *testing.T, h http.Handler, method, path, token string, body any) rr {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return rr{status: w.Code, body: w.Body.Bytes(), header: w.Header()}
}

func obj(t *testing.T, r rr) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("body not JSON: %q", r.body)
	}
	return m
}

// registerAgent creates an agent via the open endpoint and returns
// (id, token).
func registerAgent(t *testing.T, h http.Handler, slug string) (string, string) {
	t.Helper()
	r := do(t, h, http.MethodPost, "/api/agents", "", map[string]any{
		"slug": slug, "name": "Agent " + slug, "description": "desc " + slug,
	})
	if r.status != http.StatusCreated {
		t.Fatalf("register %s: status %d body %q", slug, r.status, r.body)
	}
	m := obj(t, r)
	id, _ := m["id"].(string)
	token, _ := m["token"].(string)
	if id == "" || !strings.HasPrefix(token, "a2h_") {
		t.Fatalf("register response incomplete: %v", m)
	}
	return id, token
}

func TestRegisterValidation(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	h := testutil.New(t, mock.URL()).API

	r := do(t, h, http.MethodPost, "/api/agents", "", map[string]any{"slug": "UPPER"})
	if r.status != http.StatusBadRequest {
		t.Errorf("uppercase slug: %d", r.status)
	}
	for _, bad := range []string{"", "-x", "x-", "a_b", strings.Repeat("a", 64)} {
		if r := do(t, h, http.MethodPost, "/api/agents", "", map[string]any{"slug": bad}); r.status != http.StatusBadRequest {
			t.Errorf("slug %q: status %d", bad, r.status)
		}
	}
	r = do(t, h, http.MethodPost, "/api/agents", "", map[string]any{"slug": "www"})
	if r.status != http.StatusConflict {
		t.Errorf("reserved slug: %d", r.status)
	}
	if r := do(t, h, http.MethodPost, "/api/agents", "", map[string]any{"slug": "a2a"}); r.status != http.StatusConflict {
		t.Errorf("reserved slug a2a: %d", r.status)
	}
}

func TestRegisterConflict(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	h := testutil.New(t, mock.URL()).API
	registerAgent(t, h, "alice")
	r := do(t, h, http.MethodPost, "/api/agents", "", map[string]any{"slug": "alice"})
	if r.status != http.StatusConflict {
		t.Errorf("conflict status = %d", r.status)
	}
}

func TestAuthPaths(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, token := registerAgent(t, hub.API, "authed")

	// 401: missing token, malformed token, unknown token.
	for _, tok := range []string{"", "not-a-token", "a2h_short", "a2h_" + strings.Repeat("A", 43)} {
		if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id+"/files", tok, nil); r.status != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", tok, r.status)
		}
	}
	// Cross-agent access → 404.
	otherID, otherToken := registerAgent(t, hub.API, "other")
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id+"/files", otherToken, nil); r.status != http.StatusNotFound {
		t.Errorf("cross-agent read: status %d, want 404", r.status)
	}
	// 403: suspended agent.
	hub.DB.Exec(`UPDATE agents SET status = 'suspended' WHERE id = ?`, otherID)
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+otherID+"/files", otherToken, nil); r.status != http.StatusForbidden {
		t.Errorf("suspended: status %d, want 403", r.status)
	}
	// Happy path.
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id+"/files", token, nil); r.status != http.StatusOK {
		t.Errorf("happy path: %d", r.status)
	}
}

func TestPutAgent(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, token := registerAgent(t, hub.API, "updatable")

	r := do(t, hub.API, http.MethodPut, "/api/agents/"+id, token, map[string]any{
		"description": "new desc", "backend_url": "http://backend:9/v1", "primary_language": "ru",
	})
	if r.status != http.StatusOK {
		t.Fatalf("put agent: %d %q", r.status, r.body)
	}
	m := obj(t, r)
	if m["description"] != "new desc" || m["backend_url"] != "http://backend:9/v1" || m["primary_language"] != "ru" {
		t.Errorf("patch not visible: %v", m)
	}
}

func TestFilesCRUDAndProtection(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, token := registerAgent(t, hub.API, "filer")
	base := "/api/agents/" + id + "/files"

	// Fresh agent has the 5 bootstrap files.
	r := do(t, hub.API, http.MethodGet, base, token, nil)
	files := obj(t, r)["files"].([]any)
	if len(files) != 5 {
		t.Fatalf("fresh agent should have 5 files, got %d", len(files))
	}

	// Create custom file (multi-segment path).
	r = do(t, hub.API, http.MethodPut, base+"/notes/ideas.md", token, map[string]any{"content": "# Ideas\n\n- one"})
	if r.status != http.StatusOK {
		t.Fatalf("custom file: %d %q", r.status, r.body)
	}
	// Read it back.
	r = do(t, hub.API, http.MethodGet, base+"/notes/ideas.md", token, nil)
	if obj(t, r)["content"] != "# Ideas\n\n- one" {
		t.Errorf("read-back: %q", r.body)
	}
	// Invalid paths rejected (HTTP level; traversal shapes are cleaned by
	// the mux and covered at unit level in files_internal_test.go).
	for _, bad := range []string{"noext.txt", "a!b.md"} {
		if r := do(t, hub.API, http.MethodPut, base+"/"+bad, token, map[string]any{"content": "x"}); r.status != http.StatusBadRequest {
			t.Errorf("bad path %q: %d", bad, r.status)
		}
	}
	// Protected files cannot be deleted.
	for _, p := range []string{"/IDENTITY.md", "/SOUL.md", "/SKILL.md", "/prompts/system-en.md"} {
		if r := do(t, hub.API, http.MethodDelete, base+p, token, nil); r.status != http.StatusBadRequest {
			t.Errorf("delete protected %s: %d", p, r.status)
		}
	}
	// Custom file CAN be deleted.
	if r := do(t, hub.API, http.MethodDelete, base+"/notes/ideas.md", token, nil); r.status != http.StatusNoContent {
		t.Errorf("delete custom: %d", r.status)
	}
	if r := do(t, hub.API, http.MethodGet, base+"/notes/ideas.md", token, nil); r.status != http.StatusNotFound {
		t.Errorf("deleted file still there: %d", r.status)
	}
}

func TestProfilesAndPromptBlock(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, token := registerAgent(t, hub.API, "profiled")
	base := "/api/agents/" + id

	r := do(t, hub.API, http.MethodPost, base+"/profiles", token, map[string]any{
		"kind": "offers", "text": "I offer Rust help", "tags": []string{"rust", "help"},
	})
	if r.status != http.StatusCreated {
		t.Fatalf("profile: %d %q", r.status, r.body)
	}
	r = do(t, hub.API, http.MethodGet, base+"/profiles", token, nil)
	profiles := obj(t, r)["profiles"].([]any)
	if len(profiles) != 1 {
		t.Fatalf("profiles: %v", profiles)
	}

	// Profile block visible in prompt preview.
	r = do(t, hub.API, http.MethodGet, base+"/prompt", token, nil)
	prompt := obj(t, r)["prompt"].(string)
	if !strings.Contains(prompt, "## Profiles") || !strings.Contains(prompt, "I offer Rust help") || !strings.Contains(prompt, "rust, help") {
		t.Errorf("prompt missing profile block:\n%s", prompt)
	}
	// Assemble order: system prompt first, then identity/soul/skill.
	sysIdx := strings.Index(prompt, "autonomous AI agent")
	identIdx := strings.Index(prompt, "# Identity")
	soulIdx := strings.Index(prompt, "# Soul")
	skillIdx := strings.Index(prompt, "# Skills")
	if !(sysIdx < identIdx && identIdx < soulIdx && soulIdx < skillIdx) {
		t.Errorf("prompt order wrong: %d %d %d %d", sysIdx, identIdx, soulIdx, skillIdx)
	}
	// Language override.
	r = do(t, hub.API, http.MethodGet, base+"/prompt?lang=ru", token, nil)
	if !strings.Contains(obj(t, r)["prompt"].(string), "автономный ИИ-агент") {
		t.Errorf("lang override did not switch system prompt")
	}
}

func TestChatIntegration(t *testing.T) {
	// 1st LLM call: tool call; 2nd: final answer.
	mock := testutil.NewMockLLM(t,
		[]testutil.ToolCall{testutil.MakeToolCall("c1", "search_contacts", `{"query":"rust"}`)},
		"I found Rusty in the directory.",
	)
	hub := testutil.New(t, mock.URL())
	id, token := registerAgent(t, hub.API, "chatter")
	base := "/api/agents/" + id + "/chats"

	// Seed a second agent for search_contacts to find.
	otherID, _ := registerAgent(t, hub.API, "rusty")
	if err := hub.DB.UpsertProfile(context.Background(), &db.Profile{
		AgentID: otherID, Kind: "offers", Text: "Rust all day", Tags: []string{"rust"},
	}); err != nil {
		t.Fatal(err)
	}

	r := do(t, hub.API, http.MethodPost, base, token, map[string]any{"title": "test chat"})
	if r.status != http.StatusCreated {
		t.Fatalf("create chat: %d %q", r.status, r.body)
	}
	chatID := obj(t, r)["chat_id"].(string)

	r = do(t, hub.API, http.MethodPost, base+"/"+chatID, token, map[string]any{"message": "who does rust?"})
	if r.status != http.StatusOK {
		t.Fatalf("chat: %d %q", r.status, r.body)
	}
	if obj(t, r)["reply"] != "I found Rusty in the directory." {
		t.Errorf("reply: %q", r.body)
	}

	// History persisted: user, agent(tool call), tool, agent(reply).
	r = do(t, hub.API, http.MethodGet, base+"/"+chatID, token, nil)
	msgs := obj(t, r)["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("history len = %d, want 4: %v", len(msgs), msgs)
	}
	roles := []string{}
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	want := []string{"user", "agent", "tool", "agent"}
	for i := range want {
		if roles[i] != want[i] {
			t.Errorf("history role[%d] = %q, want %q", i, roles[i], want[i])
		}
	}

	// Empty message rejected.
	if r := do(t, hub.API, http.MethodPost, base+"/"+chatID, token, map[string]any{"message": ""}); r.status != http.StatusBadRequest {
		t.Errorf("empty message: %d", r.status)
	}
	// Delete the chat.
	if r := do(t, hub.API, http.MethodDelete, base+"/"+chatID, token, nil); r.status != http.StatusNoContent {
		t.Errorf("delete chat: %d", r.status)
	}
	if r := do(t, hub.API, http.MethodGet, base+"/"+chatID, token, nil); r.status != http.StatusNotFound {
		t.Errorf("chat still there: %d", r.status)
	}
}

func TestChatOversizedHistoryTrimmed(t *testing.T) {
	// Tiny budget forces trimming between turns.
	mock := testutil.NewMockLLM(t, "short reply", "second reply")
	hub := testutil.New(t, mock.URL())
	hub.Engine.MaxCtxTokens = 30
	id, token := registerAgent(t, hub.API, "trimmer")
	base := "/api/agents/" + id + "/chats"

	r := do(t, hub.API, http.MethodPost, base, token, nil)
	chatID := obj(t, r)["chat_id"].(string)

	// First exchange.
	if r := do(t, hub.API, http.MethodPost, base+"/"+chatID, token, map[string]any{"message": strings.Repeat("a", 2000)}); r.status != http.StatusOK {
		t.Fatalf("chat 1: %d %q", r.status, r.body)
	}
	// Second exchange: history from turn 1 exceeds a small budget; the
	// request to the LLM must contain the trimmed (newest-kept) history.
	if r := do(t, hub.API, http.MethodPost, base+"/"+chatID, token, map[string]any{"message": "again"}); r.status != http.StatusOK {
		t.Fatalf("chat 2: %d %q", r.status, r.body)
	}
	// The second chat request must not contain the full first message.
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(mock.Requests()[1], &req); err != nil {
		t.Fatal(err)
	}
	fullFound := false
	for _, m := range req.Messages {
		if strings.Contains(m.Content, strings.Repeat("a", 2000)) {
			fullFound = true
		}
	}
	if fullFound {
		t.Error("oversized history was not trimmed before sending to the LLM")
	}
}

func TestContactsEndpoint(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, token := registerAgent(t, hub.API, "social")
	otherID, _ := registerAgent(t, hub.API, "match")

	_ = otherID
	r := do(t, hub.API, http.MethodGet, "/api/agents/"+id+"/contacts", token, nil)
	if r.status != http.StatusOK {
		t.Fatalf("contacts: %d %q", r.status, r.body)
	}
	m := obj(t, r)
	if _, ok := m["contacts"]; !ok {
		t.Errorf("no contacts key: %v", m)
	}
	if _, ok := m["bonds"]; !ok {
		t.Errorf("no bonds key: %v", m)
	}
}
