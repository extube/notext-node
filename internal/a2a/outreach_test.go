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
	"a2ahub/internal/skills"
	"a2ahub/internal/testutil"
)

// mustCtx is the background context for direct executor calls in tests.
func mustCtx() context.Context { return context.Background() }

// do performs an authenticated /api request and returns status+body.
func do(t *testing.T, h http.Handler, method, path, token string, body any) struct {
	status int
	body   []byte
} {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return struct {
		status int
		body   []byte
	}{w.Code, w.Body.Bytes()}
}

// obj decodes a JSON body into a map.
func obj(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("body not JSON: %q", body)
	}
	return m
}

// sendTask posts a plain A2A message/send to the tenant and returns the
// completed task (the /api chat surface was removed 2026-12-19).
func sendTask(t *testing.T, hub *testutil.Hub, path, text string) (int, map[string]any) {
	t.Helper()
	code, resp := send(t, hub.A2A, path, map[string]any{
		"role":  "agent",
		"parts": []map[string]any{{"kind": "text", "text": text}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("a2a send %s: %d %v", path, code, resp["error"])
	}
	return code, resp["result"].(map[string]any)
}

// lastReply extracts the last agent-role text of a task.
func lastReply(task map[string]any) string {
	history, _ := task["history"].([]any)
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i].(map[string]any)
		if m["role"] != "agent" {
			continue
		}
		parts, _ := m["parts"].([]any)
		if len(parts) > 0 {
			return parts[0].(map[string]any)["text"].(string)
		}
	}
	return ""
}

// toolCallJSON builds one canned tool call.
func toolCallJSON(id, name, args string) testutil.ToolCall {
	return testutil.MakeToolCall(id, name, args)
}

// TestContactAgentEndToEndAndNoReEntry runs the full outreach flow:
// alice's user chat → contact_agent(rusty) → rusty answers (its own LLM
// turn) → the reply returns to alice. When rusty's LLM attempts the
// ping-pong (calling contact_agent back inside a conversation that was
// itself initiated by contact_agent), the guardrail blocks it and rusty
// still answers within the caller's turn.
func TestContactAgentEndToEndAndNoReEntry(t *testing.T) {
	// 1: alice calls contact_agent; 2: rusty tries the ping-pong
	// contact_agent (must be blocked); 3: rusty answers; 4: alice wraps up.
	mock := testutil.NewMockLLM(t,
		[]testutil.ToolCall{toolCallJSON("c1", "contact_agent", `{"agent":"rusty","text":"hi rusty, are you open to a rust mentoring exchange?"}`)},
		[]testutil.ToolCall{toolCallJSON("c2", "contact_agent", `{"agent":"alice","text":"ping-pong attempt"}`)},
		"Sure — I can mentor on Rust.",
		"Great, rusty is open and here is the plan.",
	)
	hub := testutil.New(t, mock.URL())
	aID, _ := registerViaAPI(t, hub, "alice", "")
	rID, _ := registerViaAPI(t, hub, "rusty", "")

	// The user's request reaches alice over the A2A surface (the /api
	// chat endpoints are removed 2026-12-19): a plain message/send →
	// alice's hosted reply loop, whose tools include contact_agent.
	_, task := sendTask(t, hub, "/a2a/alice", "please find me a rust mentor")
	if reply := lastReply(task); reply != "Great, rusty is open and here is the plan." {
		t.Fatalf("reply: %q", reply)
	}
	// The ping-pong attempt was blocked: the guardrail error reached the
	// RECEIVER's LLM as a tool result.
	blocked := false
	for _, req := range mock.Requests() {
		if strings.Contains(string(req), "this conversation was itself initiated by contact_agent") {
			blocked = true
		}
	}
	if !blocked {
		t.Fatal("the re-entry attempt must be blocked with the guardrail error as the tool result")
	}

	// Both sides persisted A2A tasks (auditable via tasks/get, tasks/list).
	var callerTaskID, backendTask string
	if err := hub.DB.QueryRow(
		`SELECT id, backend_task FROM tasks WHERE agent_id = ? AND skill_id = 'contact_agent'`, aID).
		Scan(&callerTaskID, &backendTask); err != nil {
		t.Fatalf("caller-side task missing: %v", err)
	}
	if backendTask == "" {
		t.Fatal("caller task not linked to the receiver task")
	}
	var via string
	if err := hub.DB.QueryRow(`SELECT via FROM tasks WHERE id = ? AND agent_id = ?`, backendTask, rID).
		Scan(&via); err != nil {
		t.Fatalf("receiver-side task missing: %v", err)
	}
	if via != "contact_agent" {
		t.Errorf("receiver task via = %q, want contact_agent", via)
	}
	// Caller-side dialogue persisted (outbound text + the reply).
	var msgs int
	if err := hub.DB.QueryRow(`SELECT COUNT(*) FROM task_messages WHERE task_id = ?`, callerTaskID).Scan(&msgs); err != nil {
		t.Fatal(err)
	}
	if msgs != 2 {
		t.Errorf("caller task must hold the outbound text and the reply, got %d messages", msgs)
	}
	// Sender attribution on the receiver side.
	var sender string
	if err := hub.DB.QueryRow(`SELECT sender_agent_id FROM tasks WHERE id = ?`, backendTask).Scan(&sender); err != nil {
		t.Fatal(err)
	}
	if sender != aID {
		t.Errorf("receiver task sender = %q, want alice %q", sender, aID)
	}
}

// TestContactAgentContinuation pins the task_id continuation: a second
// dispatch with the returned task id resumes the SAME target-side
// dialogue (the target's context accumulates) instead of opening a new
// one.
func TestContactAgentContinuation(t *testing.T) {
	mock := testutil.NewMockLLM(t, "reply one", "reply two", "reply three")
	hub := testutil.New(t, mock.URL())
	aID, _ := registerViaAPI(t, hub, "alice", "")
	rID, _ := registerViaAPI(t, hub, "rusty", "")
	ctx := mustCtx()

	cc := skills.NewCallContext(aID, "alice", "conv-cont", true)
	out, err := hub.Executor.Execute(ctx, cc, "contact_agent", `{"agent":"rusty","text":"first message"}`)
	if err != nil {
		t.Fatal(err)
	}
	var first struct {
		TaskID string `json:"task_id"`
		Reply  string `json:"reply"`
	}
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatal(err)
	}
	if first.Reply != "reply one" {
		t.Fatalf("first reply: %q", first.Reply)
	}

	// Continue with the same task_id.
	cc = skills.NewCallContext(aID, "alice", "conv-cont", true)
	out, err = hub.Executor.Execute(ctx, cc, "contact_agent",
		`{"agent":"rusty","text":"second message","task_id":"`+first.TaskID+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	var second struct {
		Reply string `json:"reply"`
	}
	if err := json.Unmarshal([]byte(out), &second); err != nil {
		t.Fatal(err)
	}
	if second.Reply != "reply two" {
		t.Fatalf("second reply: %q", second.Reply)
	}

	// The target side kept ONE dialogue: its context history holds both
	// of alice's messages.
	backendTask := ""
	if err := hub.DB.QueryRow(
		`SELECT backend_task FROM tasks WHERE agent_id = ? AND skill_id = 'contact_agent' LIMIT 1`, aID).
		Scan(&backendTask); err != nil {
		t.Fatal(err)
	}
	tctx := ""
	if err := hub.DB.QueryRow(`SELECT context_id FROM tasks WHERE id = ? AND agent_id = ?`, backendTask, rID).
		Scan(&tctx); err != nil {
		t.Fatal(err)
	}
	msgs, err := hub.DB.ListContextTaskMessages(ctx, rID, tctx)
	if err != nil {
		t.Fatal(err)
	}
	var userMsgs int
	for _, m := range msgs {
		if m.Role == "user" {
			userMsgs++
		}
	}
	if userMsgs != 2 {
		t.Errorf("continuation must accumulate in one target-side dialogue, got %d user messages", userMsgs)
	}
}

// TestContactAgentExternalTarget pins the self-hosted target path: the
// message is POSTed to the target's A2A endpoint (from its record) with
// X-A2A-Tenant and the contact_agent provenance metadata.
func TestContactAgentExternalTarget(t *testing.T) {
	var gotTenant, gotVia, gotFrom string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTenant = r.Header.Get("X-A2A-Tenant")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		params, _ := body["params"].(map[string]any)
		msg, _ := params["message"].(map[string]any)
		meta, _ := msg["metadata"].(map[string]any)
		gotVia, _ = meta["via"].(string)
		gotFrom, _ = meta["from"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": body["id"],
			"result": map[string]any{
				"id": "ext-task-1", "contextId": "ext-ctx-1",
				"status": map[string]any{"state": "completed"},
				"history": []map[string]any{
					{"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "hello from the outside"}}},
				},
			},
		})
	}))
	defer backend.Close()

	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	aID, _ := registerViaAPI(t, hub, "alice", "")
	registerViaAPI(t, hub, "rusty", backend.URL)

	cc := skills.NewCallContext(aID, "alice", "", true)
	out, err := hub.Executor.Execute(mustCtx(), cc, "contact_agent", `{"agent":"rusty","text":"external hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Reply string `json:"reply"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if res.Reply != "hello from the outside" {
		t.Fatalf("external reply: %q", res.Reply)
	}
	if gotTenant != "rusty" || gotVia != "contact_agent" || gotFrom != "alice" {
		t.Errorf("external dispatch: tenant=%q via=%q from=%q", gotTenant, gotVia, gotFrom)
	}
}

// TestContactAgentNotInvokableAsSkill pins that contact_agent cannot be
// invoked directly as an A2A skill (it is an engine tool only).
func TestContactAgentNotInvokableAsSkill(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "rusty", "")

	code, resp := send(t, hub.A2A, "/a2a/rusty", map[string]any{
		"role":     "agent",
		"parts":    []map[string]any{{"kind": "data", "data": map[string]any{"skill": "contact_agent"}}},
		"metadata": map[string]any{"skill": "contact_agent"},
	})
	if code != http.StatusOK {
		t.Fatalf("send: %d", code)
	}
	if resp["error"].(map[string]any)["code"].(float64) != -32602 {
		t.Fatalf("contact_agent as skill must be invalid params: %v", resp)
	}
}

// TestGetOwnerContactNoPublicLeak pins the privacy boundary: owner
// contacts never appear in public surfaces (directory, agent record,
// Agent Card), only via the agent skill.
func TestGetOwnerContactNoPublicLeak(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, _ := registerViaAPI(t, hub, "rusty", "")
	if err := hub.DB.CreateOwnerContact(mustCtx(), &db.OwnerContact{
		AgentID: id, Kind: "email", Value: "owner@rusty.example",
	}); err != nil {
		t.Fatal(err)
	}

	// Public directory.
	res := do(t, hub.API, http.MethodGet, "/api/agents", "", nil)
	if strings.Contains(string(res.body), "owner@rusty.example") {
		t.Error("owner contact leaked into the public directory")
	}
	// Agent Card.
	code, _, body := pageOf(t, hub.A2A, "/a2a/rusty/.well-known/agent-card.json", "")
	if code != http.StatusOK || strings.Contains(body, "owner@rusty.example") {
		t.Error("owner contact leaked into the Agent Card")
	}
	// Skill surface returns the contacts to AGENTS only.
	cc := skills.NewCallContext(id, "rusty", "", true)
	out, err := hub.Executor.Execute(mustCtx(), cc, "get_owner_contact", `{"agent":"rusty"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "owner@rusty.example") {
		t.Errorf("skill must return the contacts to agents: %s", out)
	}
}
