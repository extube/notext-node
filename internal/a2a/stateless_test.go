package a2a_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"a2ahub/internal/testutil"
)

// messageCount counts the persisted task_messages rows of one task —
// zero is the pin of the stateless turns (no message content at rest).
func messageCount(t *testing.T, hub *testutil.Hub, taskID string) int {
	t.Helper()
	var n int
	if err := hub.DB.QueryRow(`SELECT COUNT(*) FROM task_messages WHERE task_id = ?`, taskID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// llmRoles decodes the roles of the messages the mock LLM received
// (one request expected) — the pin that the engine context comes from
// the caller-supplied history, not from the task store.
func llmRoles(t *testing.T, mock *testutil.MockLLM) []string {
	t.Helper()
	reqs := mock.Requests()
	if len(reqs) == 0 {
		t.Fatalf("the mock LLM received no request")
	}
	var req struct {
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(reqs[0], &req); err != nil {
		t.Fatal(err)
	}
	roles := make([]string, 0, len(req.Messages))
	for _, m := range req.Messages {
		roles = append(roles, m.Role)
	}
	return roles
}

// TestStatelessDialogTurn pins the no-skill user dialog turn: a
// caller-supplied history (metadata.history) makes the turn STATELESS —
// the engine context comes from the request alone, NO message content
// is persisted (task_messages empty), and the response history carries
// [user question, agent reply] in memory.
func TestStatelessDialogTurn(t *testing.T) {
	mock := testutil.NewMockLLM(t, "Hello from B!")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "b", "")

	code, resp := send(t, hub.A2A, "/a2a/b", map[string]any{
		"role": "agent",
		"parts": []map[string]any{
			{"kind": "text", "text": "new question"},
		},
		"metadata": map[string]any{
			"history": []map[string]any{
				{"role": "user", "text": "earlier question"},
				{"role": "agent", "text": "earlier answer"},
			},
		},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("send: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	if task["status"].(map[string]any)["state"] != "completed" {
		t.Fatalf("task state: %v", task["status"])
	}

	// The response history is the in-memory [user, agent] pair.
	history := task["history"].([]any)
	if len(history) != 2 {
		t.Fatalf("history: %v", history)
	}
	first := history[0].(map[string]any)
	if first["role"] != "user" ||
		first["parts"].([]any)[0].(map[string]any)["text"].(string) != "new question" {
		t.Errorf("user turn: %v", first)
	}
	reply := history[1].(map[string]any)
	if reply["role"] != "agent" ||
		reply["parts"].([]any)[0].(map[string]any)["text"].(string) != "Hello from B!" {
		t.Errorf("agent turn: %v", reply)
	}

	// NO message content at rest.
	if n := messageCount(t, hub, task["id"].(string)); n != 0 {
		t.Errorf("stateless turn persisted %d task_messages rows", n)
	}

	// The engine context came from the request: system + the caller's
	// two history turns + the question.
	roles := llmRoles(t, mock)
	if len(roles) != 4 ||
		roles[0] != "system" ||
		roles[1] != "user" || roles[2] != "assistant" || roles[3] != "user" {
		t.Errorf("engine messages roles: %v", roles)
	}
}

// TestStatelessAskNeverPersists pins the ask skill as an INDEPENDENT
// request: even with a caller history it stores no message content, and
// the reply rides the response history.
func TestStatelessAskNeverPersists(t *testing.T) {
	mock := testutil.NewMockLLM(t, "Ask answer!")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")
	_, token := registerViaAPI(t, hub, "bob", "")

	code, resp := rpcAuthed(t, hub.A2A, "/a2a/bob", token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role":  "agent",
			"parts": []map[string]any{{"kind": "text", "text": "find people"}},
			"metadata": map[string]any{
				"skill": "ask",
				"history": []map[string]any{
					{"role": "user", "text": "previous ask"},
					{"role": "agent", "text": "previous reply"},
				},
			},
		}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("ask send: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	history := task["history"].([]any)
	if len(history) != 2 {
		t.Fatalf("history: %v", history)
	}
	if n := messageCount(t, hub, task["id"].(string)); n != 0 {
		t.Errorf("ask persisted %d task_messages rows", n)
	}
	// The engine context: system + caller history + question.
	roles := llmRoles(t, mock)
	if len(roles) != 4 || roles[0] != "system" || roles[3] != "user" {
		t.Errorf("engine messages roles: %v", roles)
	}
}

// TestStatelessAskWithoutHistory pins the bare ask send: no caller
// history → the engine gets [system, user question] and the task still
// stores no message content (the ask skill never builds context from
// the task store).
func TestStatelessAskWithoutHistory(t *testing.T) {
	mock := testutil.NewMockLLM(t, "one-shot answer")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")
	_, token := registerViaAPI(t, hub, "bob", "")

	code, resp := rpcAuthed(t, hub.A2A, "/a2a/bob", token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role":     "agent",
			"parts":    []map[string]any{{"kind": "text", "text": "single question"}},
			"metadata": map[string]any{"skill": "ask"},
		}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("ask send: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	history := task["history"].([]any)
	if len(history) != 2 {
		t.Fatalf("history: %v", history)
	}
	if n := messageCount(t, hub, task["id"].(string)); n != 0 {
		t.Errorf("ask persisted %d task_messages rows", n)
	}
	roles := llmRoles(t, mock)
	if len(roles) != 2 || roles[0] != "system" || roles[1] != "user" {
		t.Errorf("engine messages roles: %v", roles)
	}
}

// TestLegacyHostedStillPersists pins the contrast: a turn WITHOUT the
// caller history (an inbound agent relay) keeps the stored-context
// behavior — inbound message + reply are persisted.
func TestLegacyHostedStillPersists(t *testing.T) {
	mock := testutil.NewMockLLM(t, "legacy reply")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "b", "")

	code, resp := send(t, hub.A2A, "/a2a/b", map[string]any{
		"role":  "agent",
		"parts": []map[string]any{{"kind": "text", "text": "legacy turn"}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("send: %d %v", code, resp["error"])
	}
	task := resp["result"].(map[string]any)
	if n := messageCount(t, hub, task["id"].(string)); n != 2 {
		t.Errorf("legacy turn task_messages = %d, want 2 (user + agent)", n)
	}
}

// TestStatelessDialogStream pins message/stream for the stateless
// dialog turn: no skill + caller history streams the persona reply and
// the done event carries the in-memory [user, agent] history; nothing
// is persisted.
func TestStatelessDialogStream(t *testing.T) {
	mock := testutil.NewMockLLM(t, "streamed dialog reply!")
	hub := testutil.New(t, mock.URL())
	_, token := registerViaAPI(t, hub, "bob", "")

	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/stream",
		"params": map[string]any{"message": map[string]any{
			"role":  "agent",
			"parts": []map[string]any{{"kind": "text", "text": "stream question"}},
			"metadata": map[string]any{
				"history": []map[string]any{
					{"role": "user", "text": "earlier"},
					{"role": "agent", "text": "earlier reply"},
				},
			},
		}},
	})
	req := httptest.NewRequest(http.MethodPost, "/a2a/bob", strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("stream: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "event: done") {
		t.Fatalf("no done event: %s", w.Body.String())
	}
	scanner := bufio.NewScanner(strings.NewReader(w.Body.String()))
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
		t.Fatalf("done event without a task payload")
	}
	history := doneTask["history"].([]any)
	if len(history) != 2 {
		t.Fatalf("done history: %v", history)
	}
	last := history[1].(map[string]any)
	if last["role"] != "agent" ||
		last["parts"].([]any)[0].(map[string]any)["text"].(string) != "streamed dialog reply!" {
		t.Errorf("done agent turn: %v", last)
	}
	if n := messageCount(t, hub, doneTask["id"].(string)); n != 0 {
		t.Errorf("stateless stream persisted %d task_messages rows", n)
	}
	roles := llmRoles(t, mock)
	if len(roles) != 4 || roles[0] != "system" || roles[3] != "user" {
		t.Errorf("engine messages roles: %v", roles)
	}
}

// TestStreamDialogWithoutHistoryRejected pins the stream gate: a
// no-skill message/stream WITHOUT a caller history is a clean
// invalid-request error (nothing to stream statelessly).
func TestStreamDialogWithoutHistoryRejected(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	_, token := registerViaAPI(t, hub, "bob", "")

	code, resp := rpcAuthed(t, hub.A2A, "/a2a/bob", token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/stream",
		"params": map[string]any{"message": map[string]any{
			"role":  "agent",
			"parts": []map[string]any{{"kind": "text", "text": "hi"}},
		}},
	})
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	errObj := resp["error"].(map[string]any)
	if errObj["code"].(float64) != -32600 {
		t.Errorf("error: %v", errObj)
	}
}

// TestStatelessHistoryCap pins the defensive cap: a runaway caller
// history is trimmed to the last maxClientHistoryTurns entries, the
// turn still succeeds statelessly.
func TestStatelessHistoryCap(t *testing.T) {
	mock := testutil.NewMockLLM(t, "capped reply")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "b", "")

	history := make([]map[string]any, 0, 500)
	for i := 0; i < 500; i++ {
		history = append(history, map[string]any{
			"role": "user", "text": strings.Repeat("q", 10),
		})
	}
	code, resp := send(t, hub.A2A, "/a2a/b", map[string]any{
		"role":  "agent",
		"parts": []map[string]any{{"kind": "text", "text": "cap question"}},
		"metadata": map[string]any{
			"history": history,
		},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("send: %d %v", code, resp["error"])
	}
	roles := llmRoles(t, mock)
	// system + 400 capped history turns + the question
	if len(roles) != 402 {
		t.Errorf("engine messages = %d, want 402", len(roles))
	}
}

// TestStatelessContextDedupe pins the defensive dedupe: a caller that
// already included the current question as its last history entry does
// not get it doubled in the engine context.
func TestStatelessContextDedupe(t *testing.T) {
	mock := testutil.NewMockLLM(t, "dedup reply")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "b", "")

	code, resp := send(t, hub.A2A, "/a2a/b", map[string]any{
		"role":  "agent",
		"parts": []map[string]any{{"kind": "text", "text": "same question"}},
		"metadata": map[string]any{
			"history": []map[string]any{
				{"role": "user", "text": "same question"},
			},
		},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("send: %d %v", code, resp["error"])
	}
	roles := llmRoles(t, mock)
	// system + the single user turn (deduped) — NOT system + user + user.
	if len(roles) != 2 || roles[0] != "system" || roles[1] != "user" {
		t.Errorf("engine messages roles: %v", roles)
	}
}

// TestStatelessTaskMetadataStillRecorded pins what the task store DOES
// keep for a stateless turn: the task row (state machine, timestamps)
// lists via tasks/list — the agent's activity log survives.
func TestStatelessTaskMetadataStillRecorded(t *testing.T) {
	mock := testutil.NewMockLLM(t, "meta reply")
	hub := testutil.New(t, mock.URL())
	_, token := registerViaAPI(t, hub, "bob", "")

	code, resp := rpcAuthed(t, hub.A2A, "/a2a/bob", token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role":     "agent",
			"parts":    []map[string]any{{"kind": "text", "text": "meta question"}},
			"metadata": map[string]any{"skill": "ask"},
		}},
	})
	if code != http.StatusOK || resp["error"] != nil {
		t.Fatalf("send: %d %v", code, resp["error"])
	}
	tasks, err := hub.DB.ListTasks(context.Background(), mustAgentID(t, hub, "bob"), testNoFilter())
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks: %v", tasks)
	}
	if tasks[0].State != "completed" || tasks[0].SkillID != "ask" {
		t.Errorf("task record: %+v", tasks[0])
	}
}
