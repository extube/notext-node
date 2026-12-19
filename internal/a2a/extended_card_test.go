// The 2026-12-19 extended-card feature set: public/extended card
// split, the a2h_-gated GetExtendedAgentCard method, the private ask
// skill (server-side enforcement + streaming transport) and the new
// public skills about / get_bonds / get_contacts.
package a2a_test

import (
	"bufio"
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

// rpcAuthed posts a JSON-RPC request with a bearer token.
func rpcAuthed(t *testing.T, h http.Handler, path, token string, body any) (int, map[string]any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

// skillMessage builds a skill-invocation message (data part).
func skillMessage(skill string, args map[string]any) map[string]any {
	data := map[string]any{"skill": skill}
	for k, v := range args {
		data[k] = v
	}
	return map[string]any{
		"role":  "agent",
		"parts": []map[string]any{{"kind": "data", "data": data}},
	}
}

// skillTask sends a skill message and returns the completed task map.
func skillTask(t *testing.T, h http.Handler, path string, msg map[string]any) (int, map[string]any) {
	t.Helper()
	code, resp := send(t, h, path, msg)
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("skill send: %d %v", code, resp["error"])
	}
	return code, resp["result"].(map[string]any)
}

// artifactData extracts the data part of the named artifact (raw any).
func artifactData(t *testing.T, task map[string]any, name string) any {
	t.Helper()
	for _, a := range task["artifacts"].([]any) {
		art := a.(map[string]any)
		if art["name"] != name {
			continue
		}
		for _, p := range art["parts"].([]any) {
			part := p.(map[string]any)
			if part["kind"] == "data" {
				return part["data"]
			}
		}
	}
	t.Fatalf("artifact %q with data not found in %v", name, task["artifacts"])
	return nil
}

func TestPublicCardHidesAskAndExtendedCardUnlocks(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")
	_, tokenB := registerViaAPI(t, hub, "bob", "")

	// PUBLIC card: no ask skill, extendedAgentCard declared.
	code, card := get(t, hub.A2A, "/a2a/bob/.well-known/agent-card.json")
	if code != http.StatusOK {
		t.Fatalf("public card: %d", code)
	}
	caps := card["capabilities"].(map[string]any)
	if caps["extendedAgentCard"] != true {
		t.Errorf("extendedAgentCard: %v", caps)
	}
	if _, ok := card["securitySchemes"].(map[string]any)["a2h"]; !ok {
		t.Errorf("securitySchemes must declare a2h: %v", card["securitySchemes"])
	}
	for _, s := range card["skills"].([]any) {
		if s.(map[string]any)["id"] == "ask" {
			t.Errorf("ask must not appear in the public card")
		}
	}

	// GetExtendedAgentCard WITHOUT a token → HTTP 401 + JSON-RPC error.
	code, resp := rpc(t, hub.A2A, "/a2a/bob", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "GetExtendedAgentCard",
	})
	errObj := resp["error"].(map[string]any)
	if code != http.StatusUnauthorized || errObj["code"].(float64) != -32004 {
		t.Errorf("unauthenticated extended card: %d %v", code, errObj)
	}

	// Malformed token → 401.
	code, _ = rpcAuthed(t, hub.A2A, "/a2a/bob", "not-a-token", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "GetExtendedAgentCard",
	})
	if code != http.StatusUnauthorized {
		t.Errorf("malformed token: %d, want 401", code)
	}

	// ANY registered agent's valid a2h_ token unlocks the extended
	// card: alice's token reads bob's extended card.
	code, resp = rpcAuthed(t, hub.A2A, "/a2a/bob", tokenB, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "GetExtendedAgentCard",
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("extended card: %d %v", code, resp["error"])
	}
	ext := resp["result"].(map[string]any)
	var ask map[string]any
	for _, s := range ext["skills"].([]any) {
		if s.(map[string]any)["id"] == "ask" {
			ask = s.(map[string]any)
		}
	}
	if ask == nil {
		t.Fatalf("extended card must list ask: %v", ext["skills"])
	}
	sec := ask["security"].([]any)
	if len(sec) == 0 {
		t.Errorf("ask must carry the a2h security requirement")
	}
}

func TestAskSkillAuthEnforcement(t *testing.T) {
	mock := testutil.NewMockLLM(t,
		[]testutil.ToolCall{testutil.MakeToolCall("c1", "get_bonds", `{"agent":"alice","context":"startup founders"}`)},
		"Merged: alice and bob are your best matches.",
	)
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")
	_, tokenB := registerViaAPI(t, hub, "bob", "")

	msg := map[string]any{
		"role":     "agent",
		"parts":    []map[string]any{{"kind": "text", "text": "Find startup people"}},
		"metadata": map[string]any{"skill": "ask"},
	}

	// WITHOUT a token → HTTP 401 (server-side enforcement — hiding the
	// skill from the public card only hides its metadata).
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": msg},
	})
	req := httptest.NewRequest(http.MethodPost, "/a2a/bob", strings.NewReader(string(b)))
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	if w.Code != http.StatusUnauthorized || m["error"].(map[string]any)["code"].(float64) != -32004 {
		t.Fatalf("unauthenticated ask: %d %v", w.Code, m["error"])
	}

	// WITH a valid token of ANY agent → the ask loop runs.
	code, resp := rpcAuthed(t, hub.A2A, "/a2a/bob", tokenB, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "message/send",
		"params": map[string]any{"message": msg},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("authenticated ask: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Fatalf("task state: %v", task["status"])
	}
	// The get_bonds relay reached alice: a caller-side task exists.
	reply := ""
	for _, h := range task["history"].([]any) {
		hm := h.(map[string]any)
		if hm["role"] == "agent" {
			reply = hm["parts"].([]any)[0].(map[string]any)["text"].(string)
		}
	}
	if !strings.Contains(reply, "Merged") {
		t.Errorf("reply: %q", reply)
	}
	// The bond relay was recorded as a get_bonds task of bob.
	tasks, err := hub.DB.ListTasks(context.Background(), mustAgentID(t, hub, "bob"), testNoFilter())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tk := range tasks {
		if tk.SkillID == "get_bonds" {
			found = true
		}
	}
	if !found {
		t.Errorf("no caller-side get_bonds relay task recorded")
	}
}

func TestGetBondsSelfIncludedAndContextCap(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")
	registerViaAPI(t, hub, "bob", "") // description mentions nothing

	_, task := skillTask(t, hub.A2A, "/a2a/bob", skillMessage("get_bonds",
		map[string]any{"context": "podcast launch and promotion"}))
	bonds := artifactData(t, task, "get_bonds").([]any)
	// The requested agent (bob) is ALWAYS in its own answer.
	var self map[string]any
	for _, b := range bonds {
		bond := b.(map[string]any)
		if bond["slug"] == "bob" {
			self = bond
		}
	}
	if self == nil {
		t.Fatalf("get_bonds answer must include the requested agent: %v", bonds)
	}
	if self["self"] != true {
		t.Errorf("bob entry must carry self:true: %v", self)
	}
	if len(self["reasons"].([]any)) == 0 {
		t.Errorf("self entry must carry reasons even at score 0")
	}

	// Strict size cap: an oversized context → invalid params.
	big := strings.Repeat("x", 2001)
	code, resp := send(t, hub.A2A, "/a2a/bob", skillMessage("get_bonds", map[string]any{"context": big}))
	errObj := resp["error"].(map[string]any)
	if code != http.StatusOK || errObj["code"].(float64) != -32602 {
		t.Errorf("oversized context: %d %v", code, errObj)
	}
	if !strings.Contains(errObj["message"].(string), "too long") {
		t.Errorf("error message: %v", errObj["message"])
	}
}

func TestGetBondsScoresAndSorts(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	// pod has both profiles; growth matches "marketing growth startup".
	registerViaAPI(t, hub, "podcast-studio", "")
	registerViaAPI(t, hub, "growth-marketing", "")
	registerViaAPI(t, hub, "ai-lab", "")

	_, task := skillTask(t, hub.A2A, "/a2a/podcast-studio", skillMessage("get_bonds",
		map[string]any{"context": "I seek marketing growth help for my startup podcast"}))
	bonds := artifactData(t, task, "get_bonds").([]any)
	if len(bonds) < 2 {
		t.Fatalf("bonds: %v", bonds)
	}
	// Sorted by score desc: growth-marketing should rank first.
	first := bonds[0].(map[string]any)
	if first["slug"] != "growth-marketing" {
		t.Errorf("ranking: %v", bonds)
	}
}

func TestAboutSkillPublic(t *testing.T) {
	mock := testutil.NewMockLLM(t, "Brief intro from Bob.")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")
	registerViaAPI(t, hub, "bob", "")

	// about is PUBLIC — no token needed.
	_, task := skillTask(t, hub.A2A, "/a2a/bob", map[string]any{
		"role":     "agent",
		"parts":    []map[string]any{{"kind": "text", "text": "Who are you?"}},
		"metadata": map[string]any{"skill": "about"},
	})
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Fatalf("state: %v", task["status"])
	}
	var about string
	for _, a := range task["artifacts"].([]any) {
		art := a.(map[string]any)
		if art["name"] == "about" {
			about = art["parts"].([]any)[0].(map[string]any)["text"].(string)
		}
	}
	if !strings.Contains(about, "Brief intro") {
		t.Errorf("about artifact: %q", about)
	}
	// The answer is also the task's agent message.
	var reply string
	for _, h := range task["history"].([]any) {
		hm := h.(map[string]any)
		if hm["role"] == "agent" {
			reply = hm["parts"].([]any)[0].(map[string]any)["text"].(string)
		}
	}
	if reply != about {
		t.Errorf("history reply %q != artifact %q", reply, about)
	}
}

func TestGetContactsAlias(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	_, _ = registerViaAPI(t, hub, "bob", "")

	// No contacts provided → soft empty answer, not an error.
	_, task := skillTask(t, hub.A2A, "/a2a/bob", skillMessage("get_contacts", nil))
	raw, err := json.Marshal(artifactData(t, task, "get_contacts"))
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if json.Unmarshal(raw, &res) != nil {
		t.Fatalf("get_contacts answer: %s", raw)
	}
	if contacts, has := res["contacts"]; has && contacts != nil {
		t.Errorf("no contacts expected: %s", raw)
	}
	if res["reason"] == nil {
		t.Errorf("empty answer must carry a reason: %s", raw)
	}
}

// --- streaming ---

func TestAskMessageStreamSSE(t *testing.T) {
	mock := testutil.NewMockLLM(t,
		[]testutil.ToolCall{testutil.MakeToolCall("c1", "get_bonds", `{"agent":"alice","context":"podcast"}`)},
		"Found your match: alice!",
	)
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")
	_, tokenB := registerViaAPI(t, hub, "bob", "")

	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/stream",
		"params": map[string]any{"message": map[string]any{
			"role":     "agent",
			"parts":    []map[string]any{{"kind": "text", "text": "Find podcast people"}},
			"metadata": map[string]any{"skill": "ask"},
		}},
	})
	req := httptest.NewRequest(http.MethodPost, "/a2a/bob", strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+tokenB)
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("stream: %d %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content type: %q", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, "event: delta") {
		t.Errorf("no delta events: %s", body)
	}
	if !strings.Contains(body, "event: phase") || !strings.Contains(body, "get_bonds") {
		t.Errorf("no phase event for the get_bonds tool: %s", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Errorf("no done event: %s", body)
	}
	// The done event carries the completed task (history incl. reply).
	scanner := bufio.NewScanner(strings.NewReader(body))
	var doneTask map[string]any
	event := ""
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			event = strings.TrimPrefix(line, "event: ")
			continue
		}
		if event == "done" && strings.HasPrefix(line, "data: ") {
			var m map[string]any
			if json.Unmarshal([]byte(line[6:]), &m) == nil && m["status"] != nil {
				doneTask = m
			}
		}
	}
	if doneTask == nil {
		t.Errorf("done event without a task payload")
	}
}

// TestAskStreamAuthEnforcedBeforeStream: the 401 arrives as a plain
// JSON-RPC error, never as an opened event stream.
func TestAskStreamAuthEnforcedBeforeStream(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "bob", "")

	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/stream",
		"params": map[string]any{"message": map[string]any{
			"role":     "agent",
			"parts":    []map[string]any{{"kind": "text", "text": "hi"}},
			"metadata": map[string]any{"skill": "ask"},
		}},
	})
	req := httptest.NewRequest(http.MethodPost, "/a2a/bob", strings.NewReader(string(b)))
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", w.Code)
	}
	if w.Header().Get("Content-Type") == "text/event-stream" {
		t.Errorf("auth failures must not open an event stream")
	}
}

// TestAskMessageStreamRequiresAsk: message/stream without the ask
// skill is a clean invalid-request error.
func TestAskMessageStreamRequiresAsk(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	_, token := registerViaAPI(t, hub, "bob", "")

	code, resp := rpcAuthed(t, hub.A2A, "/a2a/bob", token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/stream",
		"params": map[string]any{"message": map[string]any{
			"role":  "agent",
			"parts": []map[string]any{{"kind": "text", "text": "plain message"}},
		}},
	})
	errObj := resp["error"].(map[string]any)
	if code != http.StatusOK || errObj["code"].(float64) != -32600 {
		t.Errorf("message/stream without ask: %d %v", code, errObj)
	}
}

// --- helpers for direct DB checks ---

func mustAgentID(t *testing.T, hub *testutil.Hub, slug string) string {
	t.Helper()
	agent, err := hub.DB.GetAgentBySlug(context.Background(), slug)
	if err != nil {
		t.Fatal(err)
	}
	return agent.ID
}

func testNoFilter() db.TaskFilter { return db.TaskFilter{PageSize: 50} }

var _ = io.Discard
