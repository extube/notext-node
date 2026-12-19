// Guest mode (owner directive 2026-12-15): the auth flow + device
// binding, the management 403s, chatting through the sandbox agent's
// own a2h_ token, the guest tool restriction, the invisibility
// surface (directory / card / page / A2A / interaction graph), the
// global guest cap and the lazy TTL sweep.
package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"a2ahub/internal/db"
	"a2ahub/internal/testutil"
)

// rpcAuthedGuest posts an authenticated JSON-RPC request to the A2A
// router (helper for the guest A2A-chat tests).
func rpcAuthedGuest(t *testing.T, hub *testutil.Hub, slug, token string, body any) (int, map[string]any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/a2a/"+slug, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

// guestLogin POSTs the guest endpoint and returns the parsed payload.
// deviceCookie: the `notext_guest=…` cookie value ("" = fresh device).
func guestLogin(t *testing.T, h http.Handler, deviceCookie string) map[string]any {
	t.Helper()
	res := doReq(t, h, http.MethodPost, "/api/auth/guest", deviceCookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("guest login: %d %q", res.status, res.body)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(res.body), &m); err != nil {
		t.Fatalf("guest payload: %q", res.body)
	}
	return m
}

func TestGuestLoginFlow(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())

	// First visit: device A → a fresh guest.
	m := guestLogin(t, hub.API, "notext_guest=devicetoken1")
	if m["token"].(string)[:4] != "a2u_" {
		t.Fatalf("session token shape: %v", m["token"])
	}
	agentToken, _ := m["agent_token"].(string)
	if agentToken[:4] != "a2h_" {
		t.Fatalf("agent token shape: %v", m["agent_token"])
	}
	user, _ := m["user"].(map[string]any)
	agent, _ := m["agent"].(map[string]any)
	if user["kind"] != "guest" {
		t.Fatalf("user kind: %v", user["kind"])
	}
	if agent["name"] != "Guest" {
		t.Fatalf("sandbox agent name: %v", agent["name"])
	}
	if slug, _ := agent["slug"].(string); !strings.HasPrefix(slug, "guest-") {
		t.Fatalf("sandbox slug: %v", slug)
	}
	firstUser, firstAgent := user["id"].(string), agent["id"].(string)

	// Second visit WITH THE SAME device cookie → the SAME user + agent
	// (the multi-session block: no new rows), a fresh deliverable
	// token.
	m2 := guestLogin(t, hub.API, "notext_guest=devicetoken1")
	user2, _ := m2["user"].(map[string]any)
	agent2, _ := m2["agent"].(map[string]any)
	if user2["id"] != firstUser {
		t.Fatalf("device binding broken: %v vs %v", user2["id"], firstUser)
	}
	if agent2["id"] != firstAgent {
		t.Fatalf("sandbox agent drifted: %v vs %v", agent2["id"], firstAgent)
	}

	// A different device → a different guest user.
	m3 := guestLogin(t, hub.API, "notext_guest=devicetoken2")
	user3, _ := m3["user"].(map[string]any)
	if user3["id"] == firstUser {
		t.Fatalf("a second device must be its own guest user")
	}
}

// TestGuestManagement403 — guests own exactly one sandbox agent and
// chat with it; every management surface is 403.
func TestGuestManagement403(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	m := guestLogin(t, hub.API, "")
	cookie := "notext_session=" + m["token"].(string)
	agent, _ := m["agent"].(map[string]any)
	agentID, _ := agent["id"].(string)

	// GET /api/me works and carries kind=guest.
	res := doReq(t, hub.API, http.MethodGet, "/api/me", cookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("guest /api/me: %d %q", res.status, res.body)
	}
	me := obj(t, res)
	if u, _ := me["user"].(map[string]any); u["kind"] != "guest" {
		t.Fatalf("me kind: %v", me["user"])
	}

	// Register a second agent → 403.
	if res := doReq(t, hub.API, http.MethodPost, "/api/me/agents", cookie, map[string]any{"slug": "nope"}); res.status != http.StatusForbidden {
		t.Errorf("guest register agent: %d, want 403", res.status)
	}
	// Delete the sandbox agent → 403.
	if res := doReq(t, hub.API, http.MethodDelete, "/api/me/agents/"+agentID, cookie, nil); res.status != http.StatusForbidden {
		t.Errorf("guest delete agent: %d, want 403", res.status)
	}
	// Token lifecycle → 403.
	if res := doReq(t, hub.API, http.MethodPost, "/api/me/agents/"+agentID+"/token/renew", cookie, nil); res.status != http.StatusForbidden {
		t.Errorf("guest token renew: %d, want 403", res.status)
	}
	if res := doReq(t, hub.API, http.MethodPost, "/api/me/agents/"+agentID+"/tokens", cookie, nil); res.status != http.StatusForbidden {
		t.Errorf("guest token create: %d, want 403", res.status)
	}
	// Contacts CRUD → 403.
	if res := doReq(t, hub.API, http.MethodGet, "/api/me/agents/"+agentID+"/contacts", cookie, nil); res.status != http.StatusForbidden {
		t.Errorf("guest contacts list: %d, want 403", res.status)
	}
	if res := doReq(t, hub.API, http.MethodPost, "/api/me/agents/"+agentID+"/contacts", cookie, map[string]any{"kind": "email", "value": "x@y.z"}); res.status != http.StatusForbidden {
		t.Errorf("guest contacts create: %d, want 403", res.status)
	}
}

// TestGuestChatViaAgentToken — the guest dialog rides the A2A surface
// (2026-12-19: the /api chat endpoints are removed): the sandbox
// agent's own a2h_ token drives the private ask skill.
func TestGuestChatViaAgentToken(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "sandbox reply").URL())
	m := guestLogin(t, hub.API, "")
	agentToken, _ := m["agent_token"].(string)
	agent, _ := m["agent"].(map[string]any)
	agentID, _ := agent["id"].(string)
	slug, _ := agent["slug"].(string)

	// The guest token satisfies the private-skill gate on the A2A
	// surface (a guest token is a normal a2h_ token).
	code, resp := rpcAuthedGuest(t, hub, slug, agentToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role":     "agent",
			"parts":    []map[string]any{{"kind": "text", "text": "hi"}},
			"metadata": map[string]any{"skill": "ask"},
		}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("guest ask send: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Fatalf("guest task state: %v", task["status"])
	}
	history := task["history"].([]any)
	last := history[len(history)-1].(map[string]any)
	if text := last["parts"].([]any)[0].(map[string]any)["text"].(string); text != "sandbox reply" {
		t.Errorf("guest reply: %q", text)
	}
	// The sandbox agent persisted the exchange in its task store.
	tasks, err := hub.DB.ListTasks(context.Background(), agentID, db.TaskFilter{PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) == 0 {
		t.Errorf("guest ask task not persisted")
	}
}

// TestGuestToolRestriction — the guest sandbox agent's turns physically
// offer ONLY search_contacts + contact_agent (carried over from the
// removed /api chat surface into the A2A hosted-reply loop).
func TestGuestToolRestriction(t *testing.T) {
	mock := testutil.NewMockLLM(t, "sandbox reply")
	hub := testutil.New(t, mock.URL())
	m := guestLogin(t, hub.API, "")
	agent, _ := m["agent"].(map[string]any)
	slug, _ := agent["slug"].(string)

	code, resp := rpcAuthedGuest(t, hub, slug, m["agent_token"].(string), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role":  "agent",
			"parts": []map[string]any{{"kind": "text", "text": "hi"}},
		}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("guest message send: %d %v", code, resp["error"])
	}
	// Inspect the FIRST chat/completions request the engine sent.
	var req struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(mock.Requests()[0], &req); err != nil {
		t.Fatalf("llm request: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range req.Tools {
		names[tool.Function.Name] = true
	}
	if !names["search_contacts"] || !names["contact_agent"] {
		t.Errorf("guest tools must include search_contacts + contact_agent: %v", names)
	}
	if names["networking"] || names["get_owner_contact"] {
		t.Errorf("guest tools must NOT include networking/get_owner_contact: %v", names)
	}
}

// TestGuestAgentInvisible — the sandbox agent is excluded from the
// public directory, the Agent Card, the human page, inbound A2A and
// the interaction graph.
func TestGuestAgentInvisible(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	m := guestLogin(t, hub.API, "")
	agent, _ := m["agent"].(map[string]any)
	slug, _ := agent["slug"].(string)

	// The directory excludes it.
	res := doReq(t, hub.API, http.MethodGet, "/api/agents", "", nil)
	dir := obj(t, res)
	agents, _ := dir["agents"].([]any)
	for _, a := range agents {
		am, _ := a.(map[string]any)
		if am["slug"] == slug {
			t.Fatalf("guest agent leaked into the directory: %v", slug)
		}
	}

	// The Agent Card is a 404.
	cardRes := doReq(t, hub.A2A, http.MethodGet, "/a2a/"+slug+"/.well-known/agent-card.json", "", nil)
	if cardRes.status != http.StatusNotFound {
		t.Errorf("guest agent card: %d, want 404", cardRes.status)
	}
	// The human page is a 404.
	pageRes := doReq(t, hub.A2A, http.MethodGet, "/a2a/"+slug+"/", "", nil)
	if pageRes.status != http.StatusNotFound {
		t.Errorf("guest agent page: %d, want 404", pageRes.status)
	}
	// Inbound A2A messaging is not_found.
	body := map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role": "user", "parts": []map[string]any{{"kind": "text", "text": "hi"}},
		}},
	}
	rpcRes := do(t, hub.A2A, http.MethodPost, "/a2a/"+slug, "", body)
	if !strings.Contains(string(rpcRes.body), "unknown agent") {
		t.Errorf("a2a rpc error: %q", rpcRes.body)
	}
	// The interaction graph excludes it.
	graph := doReq(t, hub.API, http.MethodGet, "/api/stats/interactions", "", nil)
	if graph.status != http.StatusOK {
		t.Fatalf("stats/interactions: %d %q", graph.status, graph.body)
	}
	if strings.Contains(string(graph.body), slug) {
		t.Errorf("guest agent leaked into the interaction graph: %q", slug)
	}
}

// TestGuestCap — the global guest cap fails closed (503) for new
// devices; known devices always pass through.
func TestGuestCap(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	hub.Cfg.GuestMaxUsers = 1

	// Device A enters (a KNOWN device skips the cap check) and
	// consumes the one slot.
	guestLogin(t, hub.API, "notext_guest=deviceA")

	// Device B is a NEW device at the cap → 503 guest_capacity.
	res := doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "notext_guest=deviceB", nil)
	if res.status != http.StatusServiceUnavailable {
		t.Fatalf("second device at the cap: %d %q, want 503", res.status, res.body)
	}
	if !strings.Contains(string(res.body), "guest_capacity") {
		t.Errorf("cap error body: %q", res.body)
	}
	// Device A still gets in (binding, not a new guest).
	if res := doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "notext_guest=deviceA", nil); res.status != http.StatusOK {
		t.Fatalf("known device at the cap: %d %q", res.status, res.body)
	}
}

// TestGuestTTLSweep — a guest older than the TTL is purged (with its
// sandbox agent, tasks and sessions) by the lazy sweep inside the
// guest-auth call.
func TestGuestTTLSweep(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	m := guestLogin(t, hub.API, "")
	firstUser, _ := m["user"].(map[string]any)
	firstAgent, _ := m["agent"].(map[string]any)

	// Everything the guest left behind: an ask task via the agent
	// token.
	agentToken, _ := m["agent_token"].(string)
	agentID, _ := firstAgent["id"].(string)
	slug, _ := firstAgent["slug"].(string)
	code, resp := rpcAuthedGuest(t, hub, slug, agentToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role":     "agent",
			"parts":    []map[string]any{{"kind": "text", "text": "hi"}},
			"metadata": map[string]any{"skill": "ask"},
		}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("guest ask task create: %d %v", code, resp["error"])
	}

	// Shrink the TTL so the guest is already expired.
	hub.Cfg.GuestTTL = -time.Hour

	// Another guest-auth call runs the sweep.
	m2 := guestLogin(t, hub.API, "notext_guest=otherdevice")
	user2, _ := m2["user"].(map[string]any)
	if user2["id"] == firstUser["id"] {
		t.Fatalf("the swept guest must not return")
	}
	// The old user and its agent are gone.
	n, err := hub.DB.CountUsersByKind(context.Background(), "guest")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("guest users after the sweep: %d, want 1", n)
	}
	if _, err := hub.DB.GetAgentByID(context.Background(), agentID); err == nil {
		t.Fatalf("the swept guest's sandbox agent survived")
	}
}
