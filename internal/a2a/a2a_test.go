package a2a_test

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

// rpc posts a JSON-RPC request to the A2A mux and decodes the response.
func rpc(t *testing.T, h http.Handler, path string, body any) (int, map[string]any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func get(t *testing.T, h http.Handler, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func send(t *testing.T, h http.Handler, path string, message map[string]any) (int, map[string]any) {
	t.Helper()
	return rpc(t, h, path, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": message},
	})
}

// registerViaAPI creates an agent through the /api router.
func registerViaAPI(t *testing.T, hub *testutil.Hub, slug, backendURL string) (string, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"slug": slug, "name": "Agent " + slug, "backend_url": backendURL,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewReader(b))
	w := httptest.NewRecorder()
	hub.API.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("register %s: %d %q", slug, w.Code, w.Body.String())
	}
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return m["id"].(string), m["token"].(string)
}

func TestHubCardShape(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())

	code, card := get(t, hub.HubCard, "/.well-known/agent-card.json")
	if code != http.StatusOK {
		t.Fatalf("hub card: %d", code)
	}
	if card["protocolVersion"] != "1.0" {
		t.Errorf("protocolVersion = %v", card["protocolVersion"])
	}
	ifaces := card["supportedInterfaces"].([]any)
	iface := ifaces[0].(map[string]any)
	if iface["protocolBinding"] != "JSONRPC" || iface["protocolVersion"] != "1.0" || iface["tenant"] != "hub" {
		t.Errorf("interface: %+v", iface)
	}
	if !strings.HasPrefix(iface["url"].(string), "http://hub.test/a2a") {
		t.Errorf("url uses PUBLIC_BASE_URL: %v", iface["url"])
	}
	if card["capabilities"].(map[string]any)["streaming"] != true {
		t.Errorf("streaming must be true (message/stream ask)")
	}
	if card["capabilities"].(map[string]any)["extendedAgentCard"] != true {
		t.Errorf("extendedAgentCard must be true")
	}
	if _, ok := card["securitySchemes"].(map[string]any)["a2h"]; !ok {
		t.Errorf("card must declare the a2h security scheme: %v", card["securitySchemes"])
	}
	skillsList := card["skills"].([]any)
	// Public card: 7 hub skills (about/get_bonds/get_contacts +
	// search_contacts/networking/contact_agent/get_owner_contact) — the
	// private ask skill is NOT listed.
	if len(skillsList) != 7 {
		t.Errorf("hub card must advertise the 7 public skills, got %d", len(skillsList))
	}
	for _, s := range skillsList {
		skill := s.(map[string]any)
		if skill["id"] == "ask" {
			t.Errorf("ask must not appear in the public card")
		}
		if skill["id"] == "networking" || skill["id"] == "search_contacts" || skill["id"] == "get_owner_contact" {
			if skill["deprecated"] != true {
				t.Errorf("superseded skill %v must be marked deprecated", skill["id"])
			}
		}
	}
}

func TestTenantCardShape(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, _ := registerViaAPI(t, hub, "bob", "")
	// Add an owner skill.
	if err := hub.DB.UpsertAgentSkills(context.Background(), id, []db.AgentSkill{{
		SkillID: "custom", Name: "Custom", Tags: []string{"x"}, Source: "owner",
	}}); err != nil {
		t.Fatal(err)
	}

	code, card := get(t, hub.A2A, "/a2a/bob/.well-known/agent-card.json")
	if code != http.StatusOK {
		t.Fatalf("tenant card: %d", code)
	}
	if card["protocolVersion"] != "1.0" || card["name"] != "Agent bob" {
		t.Errorf("card: %v", card)
	}
	iface := card["supportedInterfaces"].([]any)[0].(map[string]any)
	if iface["tenant"] != "bob" || iface["url"] != "http://hub.test/a2a/bob" {
		t.Errorf("interface: %+v", iface)
	}
	skillsList := card["skills"].([]any)
	if len(skillsList) != 8 {
		t.Errorf("want 8 skills (custom + 7 public hub), got %d", len(skillsList))
	}
	// Unknown slug → 404 JSON.
	if code, _ := get(t, hub.A2A, "/a2a/nobody/.well-known/agent-card.json"); code != http.StatusNotFound {
		t.Errorf("unknown slug: %d, want 404", code)
	}
}

func TestTenantCardUsesA2ABaseURL(t *testing.T) {
	// A2A_HUB_A2A_BASE_URL set → the card advertises the canonical
	// interaction URL a2a.domain/{slug}, not the path form.
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	hub.Cfg.A2ABaseURL = "https://a2a.hub.test"
	registerViaAPI(t, hub, "bob", "")

	code, card := get(t, hub.A2A, "/a2a/bob/.well-known/agent-card.json")
	if code != http.StatusOK {
		t.Fatalf("tenant card: %d", code)
	}
	iface := card["supportedInterfaces"].([]any)[0].(map[string]any)
	if iface["url"] != "https://a2a.hub.test/bob" {
		t.Errorf("tenant card url: %v", iface["url"])
	}

	// The hub card uses the A2A base as-is.
	code, card = get(t, hub.HubCard, "/.well-known/agent-card.json")
	if code != http.StatusOK {
		t.Fatalf("hub card: %d", code)
	}
	iface = card["supportedInterfaces"].([]any)[0].(map[string]any)
	if iface["url"] != "https://a2a.hub.test" {
		t.Errorf("hub card url: %v", iface["url"])
	}

	// Without the override the path form is used (compatibility).
	hub.Cfg.A2ABaseURL = ""
	code, card = get(t, hub.A2A, "/a2a/bob/.well-known/agent-card.json")
	iface = card["supportedInterfaces"].([]any)[0].(map[string]any)
	if code != http.StatusOK || iface["url"] != "http://hub.test/a2a/bob" {
		t.Errorf("path-form fallback: %d %v", code, iface["url"])
	}
}

func TestMessageSendHostHeaderTenant(t *testing.T) {
	// POST /a2a with no path slug: the tenant is resolved from the Host
	// header (nginx proxy preserving Host).
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "hosty", "")

	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{
			"message": map[string]any{"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "via host"}}},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/a2a/", bytes.NewReader(b))
	req.Host = "hosty.hub.test"
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if w.Code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("host-tenant rpc: %d %v", w.Code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Errorf("task: %v", task["status"])
	}

	// Unknown host label → -32003.
	req = httptest.NewRequest(http.MethodPost, "/a2a/", bytes.NewReader(b))
	req.Host = "ghost.hub.test"
	w = httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["error"].(map[string]any)["code"].(float64) != -32003 {
		t.Errorf("ghost host: %v", resp)
	}

	// localhost Host → no tenant from Host; body tenant wins.
	bodyTenant, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "message/send",
		"params": map[string]any{
			"tenant":  "hosty",
			"message": map[string]any{"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "via body"}}},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/a2a/", bytes.NewReader(bodyTenant))
	req.Host = "localhost:8080"
	w = httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	resp = nil
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["error"] != nil {
		t.Errorf("body tenant: %v", resp["error"])
	}
}

func TestDeclaredSenderRecorded(t *testing.T) {
	// metadata.from (sender slug) is attributed to the task for the
	// public interaction graph.
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "sender", "")
	registerViaAPI(t, hub, "receiver", "")

	code, resp := send(t, hub.A2A, "/a2a/receiver", map[string]any{
		"role": "agent", "metadata": map[string]any{"from": "sender"},
		"parts": []map[string]any{{"kind": "text", "text": "hello"}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("send: %d %v", code, resp["error"])
	}
	taskID := resp["result"].(map[string]any)["id"].(string)

	var senderAgent string
	if err := hub.DB.QueryRow(`SELECT sender_agent_id FROM tasks WHERE id = ?`, taskID).Scan(&senderAgent); err != nil {
		t.Fatal(err)
	}
	var senderSlug string
	if err := hub.DB.QueryRow(`SELECT slug FROM agents WHERE id = ?`, senderAgent).Scan(&senderSlug); err != nil {
		t.Fatalf("sender not attributed: %v", err)
	}
	if senderSlug != "sender" {
		t.Errorf("sender slug = %q", senderSlug)
	}

	// Unknown sender slugs are not attributed.
	code, resp = send(t, hub.A2A, "/a2a/receiver", map[string]any{
		"role": "agent", "metadata": map[string]any{"from": "nobody"},
		"parts": []map[string]any{{"kind": "text", "text": "x"}},
	})
	taskID = resp["result"].(map[string]any)["id"].(string)
	var sender any
	if err := hub.DB.QueryRow(`SELECT sender_agent_id FROM tasks WHERE id = ?`, taskID).Scan(&sender); err != nil {
		t.Fatal(err)
	}
	if sender != nil {
		t.Errorf("unknown sender attributed: %v", sender)
	}
}

func TestMessageSendHostedReplyAndTasksGet(t *testing.T) {
	// B is hub-hosted: reply via mock LLM.
	mock := testutil.NewMockLLM(t,
		[]testutil.ToolCall{testutil.MakeToolCall("c1", "networking", `{}`)},
		"Hello from B!",
	)
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "a", "")
	registerViaAPI(t, hub, "b", "")

	// A sends a message to B over A2A (open messaging: no gating).
	code, resp := send(t, hub.A2A, "/a2a/b", map[string]any{
		"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "hi B"}},
	})
	if code != http.StatusOK {
		t.Fatalf("status %d: %v", code, resp)
	}
	if resp["error"] != nil {
		t.Fatalf("rpc error: %v", resp["error"])
	}
	task := resp["result"].(map[string]any)
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Fatalf("task state: %v", task["status"])
	}
	// The reply is persisted as the agent's message in the task history.
	history := task["history"].([]any)
	if len(history) != 2 {
		t.Fatalf("history: %v", history)
	}
	agentMsg := history[1].(map[string]any)
	agentText := agentMsg["parts"].([]any)[0].(map[string]any)["text"].(string)
	if agentText != "Hello from B!" {
		t.Errorf("agent reply: %q", agentText)
	}

	// tasks/get returns the task with its history.
	taskID := task["id"].(string)
	code, resp = rpc(t, hub.A2A, "/a2a/b", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tasks/get",
		"params": map[string]any{"id": taskID},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("tasks/get: %d %v", code, resp["error"])
	}
	got := resp["result"].(map[string]any)
	if len(got["history"].([]any)) != 2 {
		t.Errorf("history: %v", got["history"])
	}
	// historyLength respected.
	code, resp = rpc(t, hub.A2A, "/a2a/b", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tasks/get",
		"params": map[string]any{"id": taskID, "historyLength": 1},
	})
	got = resp["result"].(map[string]any)
	if n := len(got["history"].([]any)); n != 1 {
		t.Errorf("historyLength=1 → %d messages", n)
	}

	// tasks/get for a foreign tenant must not leak B's task.
	code, resp = rpc(t, hub.A2A, "/a2a/a", map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tasks/get",
		"params": map[string]any{"id": taskID},
	})
	errObj := resp["error"].(map[string]any)
	if code != http.StatusOK || errObj["code"].(float64) != -32001 {
		t.Errorf("cross-tenant tasks/get: %d %v", code, errObj)
	}
}

func TestMessageSendValidationAndUnknownMethods(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "v", "")

	// Empty message → invalid params.
	code, resp := send(t, hub.A2A, "/a2a/v", map[string]any{"role": "agent", "parts": []any{}})
	if code != http.StatusOK || resp["error"].(map[string]any)["code"].(float64) != -32602 {
		t.Errorf("empty message: %d %v", code, resp)
	}
	// Unknown method.
	code, resp = rpc(t, hub.A2A, "/a2a/v", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "bogus", "params": map[string]any{},
	})
	if resp["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Errorf("unknown method: %v", resp)
	}
	// Unknown slug.
	code, resp = send(t, hub.A2A, "/a2a/ghost", map[string]any{
		"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "x"}},
	})
	if resp["error"].(map[string]any)["code"].(float64) != -32003 {
		t.Errorf("unknown slug: %v", resp)
	}
	// GET on the RPC endpoint → the human-facing page shell (pass 2:
	// served on both the slash and no-slash routes; the 2026-12-24
	// bundle replaced the static AI-ONLY page).
	req := httptest.NewRequest(http.MethodGet, "/a2a/v", nil)
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Загружаем карточку агента") {
		t.Errorf("GET on /a2a/v: %d %q", w.Code, w.Body.String())
	}
}

func TestSuspendedAgentRejected(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, _ := registerViaAPI(t, hub, "sleeper", "")
	if _, err := hub.DB.Exec(`UPDATE agents SET status = 'suspended' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	// Card still served but marked suspended → messages rejected.
	code, resp := send(t, hub.A2A, "/a2a/sleeper", map[string]any{
		"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "x"}},
	})
	errObj := resp["error"].(map[string]any)
	if code != http.StatusOK || errObj["code"].(float64) != -32002 {
		t.Errorf("suspended: %d %v", code, errObj)
	}
}

func TestSkillMessageExecutes(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "skilled", "")
	// Seed a second agent so search has a hit.
	other, _ := registerViaAPI(t, hub, "target", "")
	_ = hub.DB.UpsertProfile(context.Background(), &db.Profile{
		AgentID: other, Kind: "offers", Text: "Music", Tags: []string{"music"},
	})

	code, resp := send(t, hub.A2A, "/a2a/skilled", map[string]any{
		"role":     "agent",
		"metadata": map[string]any{"skill": "search_contacts"},
		"parts":    []map[string]any{{"kind": "data", "data": map[string]any{"skill": "search_contacts", "query": "music"}}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("skill message: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Errorf("skill task state: %v", task["status"])
	}
	art := task["artifacts"].([]any)[0].(map[string]any)
	if art["name"] != "search_contacts" {
		t.Errorf("artifact name: %v", art["name"])
	}
	// No LLM call was made.
	if got := len(mock.Requests()); got != 0 {
		t.Errorf("skill path must not call the LLM, got %d calls", got)
	}
}

func TestTasksListPagination(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "lister", "")

	// Create 3 tasks via message/send.
	for i := 0; i < 3; i++ {
		send(t, hub.A2A, "/a2a/lister", map[string]any{
			"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "m"}},
		})
	}
	// Hosted replies need the LLM; it replies "ok".
	code, resp := rpc(t, hub.A2A, "/a2a/lister", map[string]any{
		"jsonrpc": "2.0", "id": 9, "method": "tasks/list",
		"params": map[string]any{"pageSize": 2},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("tasks/list: %d %v", code, resp["error"])
	}
	result := resp["result"].(map[string]any)
	if len(result["tasks"].([]any)) != 2 {
		t.Errorf("page size: %v", result)
	}
	if result["nextCursor"] == nil {
		t.Errorf("nextCursor missing")
	}
	// Page 2.
	code, resp = rpc(t, hub.A2A, "/a2a/lister", map[string]any{
		"jsonrpc": "2.0", "id": 10, "method": "tasks/list",
		"params": map[string]any{"pageSize": 2, "cursor": result["nextCursor"]},
	})
	result = resp["result"].(map[string]any)
	if n := len(result["tasks"].([]any)); n != 1 {
		t.Errorf("page 2: %d tasks", n)
	}
	// pageSize > 100 → invalid params.
	code, resp = rpc(t, hub.A2A, "/a2a/lister", map[string]any{
		"jsonrpc": "2.0", "id": 11, "method": "tasks/list",
		"params": map[string]any{"pageSize": 101},
	})
	if resp["error"].(map[string]any)["code"].(float64) != -32602 {
		t.Errorf("pageSize 101: %v", resp)
	}
}

func TestProxiedMessageSend(t *testing.T) {
	// A mock backend answering message/send.
	var backendReq []byte
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendReq, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":"be-1","result":{
			"id":"backend-task-1","contextId":"be-ctx",
			"status":{"state":"completed"},
			"artifacts":[{"name":"reply","parts":[{"kind":"text","text":"from backend"}]}]}}`)
	}))
	defer backend.Close()

	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "proxied", backend.URL)

	code, resp := send(t, hub.A2A, "/a2a/proxied", map[string]any{
		"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "relay me"}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("proxied send: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Errorf("proxied state: %v", task["status"])
	}
	// Our task id (not the backend's) is in the response.
	taskID := task["id"].(string)
	if strings.HasPrefix(taskID, "backend-") {
		t.Errorf("backend id leaked: %v", taskID)
	}
	// The backend received the forwarded message.
	var fwd struct {
		Method string `json:"method"`
		Params struct {
			Message map[string]any `json:"message"`
		} `json:"params"`
	}
	if err := json.Unmarshal(backendReq, &fwd); err != nil {
		t.Fatalf("backend payload: %q", backendReq)
	}
	if fwd.Method != "message/send" {
		t.Errorf("forwarded method: %q", fwd.Method)
	}
	// The backend task id is mapped in the DB.
	var backendTask string
	if err := hub.DB.QueryRow(`SELECT backend_task FROM tasks WHERE id = ?`, taskID).Scan(&backendTask); err != nil {
		t.Fatal(err)
	}
	if backendTask != "backend-task-1" {
		t.Errorf("backend_task mapping = %q", backendTask)
	}

	// tasks/get afterwards must show the full dialog: user message, the
	// persisted backend reply, and the relayed artifact.
	code, resp = rpc(t, hub.A2A, "/a2a/proxied", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tasks/get",
		"params": map[string]any{"id": taskID},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("tasks/get after proxy: %d %v", code, resp["error"])
	}
	got := resp["result"].(map[string]any)
	if roles := rolesOf(got["history"]); !equal(roles, []string{"user", "agent"}) {
		t.Errorf("proxied history = %v, want [user agent]", roles)
	}
	if arts := got["artifacts"].([]any); len(arts) != 1 {
		t.Errorf("proxied artifacts = %v", arts)
	}
}

// rolesOf extracts the role list of a decoded A2A history.
func rolesOf(v any) []string {
	if v == nil {
		return nil
	}
	msgs, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if mm, ok := m.(map[string]any); ok {
			out = append(out, mm["role"].(string))
		}
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestHostedReplyUsesContextMemory(t *testing.T) {
	// Two consecutive messages to the same context: the second LLM call
	// must include the first exchange in its history.
	mock := testutil.NewMockLLM(t, "first reply", "second reply")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "memo", "")

	_, r1 := send(t, hub.A2A, "/a2a/memo", map[string]any{
		"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "one"}},
	})
	ctx1 := r1["result"].(map[string]any)["contextId"].(string)

	_, r2 := send(t, hub.A2A, "/a2a/memo", map[string]any{
		"role": "agent", "contextId": ctx1,
		"parts": []map[string]any{{"kind": "text", "text": "two"}},
	})
	if r2["result"].(map[string]any)["contextId"].(string) != ctx1 {
		t.Errorf("contextId not preserved")
	}

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(mock.Requests()[1], &req); err != nil {
		t.Fatal(err)
	}
	// Expected: system, user("one"), assistant("first reply"), user("two").
	if len(req.Messages) != 4 {
		t.Fatalf("second call saw %d messages: %+v", len(req.Messages), req.Messages)
	}
	if req.Messages[1].Content != "one" || req.Messages[2].Content != "first reply" || req.Messages[3].Content != "two" {
		t.Errorf("context memory broken: %+v", req.Messages)
	}
}
