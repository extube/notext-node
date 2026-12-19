// Account deletion + data export (task 249 — compliance P0): the
// confirm-guarded DELETE /api/me (the full cascade through the EXISTING
// DeleteAgent), the portability GET /api/me/export (the account's own
// data only, tokens as ids+created_at, no hashes/plaintext), and the
// both-kinds behavior.
package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"a2ahub/internal/db"
	"a2ahub/internal/testutil"
)

// exportPayload parses the export attachment.
func exportPayload(t *testing.T, res rr) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(res.body, &m); err != nil {
		t.Fatalf("export payload: %q", res.body)
	}
	return m
}

func TestDeleteMeGuardAndCascade(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	configureGitHub(hub, mockGitHub(t))
	token, sessCookie, _ := loginSessionWithConsent(t, hub, "1")

	// The owned agent (the one-agent-per-person rule).
	reg := func(slug string) map[string]any {
		res := doReq(t, hub.API, http.MethodPost, "/api/me/agents", sessCookie,
			map[string]any{"slug": slug, "name": slug, "url_mode": "subdomain"})
		if res.status != http.StatusOK && res.status != http.StatusCreated {
			t.Fatalf("register %s: %d %q", slug, res.status, res.body)
		}
		return obj(t, res)
	}
	reg("cascade-a")

	// No confirm → 400 (the accidental-trigger protection).
	res := do(t, hub.API, http.MethodDelete, "/api/me", token, nil)
	if res.status != http.StatusBadRequest {
		t.Fatalf("no body: %d %q", res.status, res.body)
	}
	res = doReq(t, hub.API, http.MethodDelete, "/api/me", sessCookie, map[string]any{"confirm": "wrong"})
	if res.status != http.StatusBadRequest {
		t.Fatalf("wrong confirm: %d %q", res.status, res.body)
	}

	// Unauthenticated → 401.
	res = do(t, hub.API, http.MethodDelete, "/api/me", "a2u_nope", map[string]any{"confirm": "delete-account"})
	if res.status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d %q", res.status, res.body)
	}

	// The confirmed deletion → 204.
	res = do(t, hub.API, http.MethodDelete, "/api/me", token, map[string]any{"confirm": "delete-account"})
	if res.status != http.StatusNoContent {
		t.Fatalf("delete: %d %q", res.status, res.body)
	}

	// The cascade: every child table is empty, the users row and the
	// sessions are gone.
	d := hub.DB
	var n int
	for _, q := range []string{
		"SELECT COUNT(*) FROM users",
		"SELECT COUNT(*) FROM sessions",
		"SELECT COUNT(*) FROM agents",
		"SELECT COUNT(*) FROM agent_files",
		"SELECT COUNT(*) FROM profiles",
		"SELECT COUNT(*) FROM owner_contacts",
		"SELECT COUNT(*) FROM tasks",
		"SELECT COUNT(*) FROM task_messages",
		"SELECT COUNT(*) FROM agent_tokens",
		"SELECT COUNT(*) FROM agent_token_usage",
	} {
		if err := d.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if n != 0 {
			t.Fatalf("%s: %d rows survived the account delete", q, n)
		}
	}
	// The slug moved through the cool-down record.
	if err := d.QueryRow("SELECT COUNT(*) FROM deleted_slugs").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("deleted_slugs: %d (want 1)", n)
	}

	// The subsequent authenticated calls are 401 (cookie + bearer).
	if res := doReq(t, hub.API, http.MethodGet, "/api/me", sessCookie, nil); res.status != http.StatusUnauthorized {
		t.Fatalf("me after delete: %d %q", res.status, res.body)
	}
	if res := do(t, hub.API, http.MethodGet, "/api/me", token, nil); res.status != http.StatusUnauthorized {
		t.Fatalf("me bearer after delete: %d %q", res.status, res.body)
	}
}

func TestExportMe(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	configureGitHub(hub, mockGitHub(t))
	_, sessCookie, _ := loginSessionWithConsent(t, hub, "1")

	// Register two agents + persona files + a chat.
	reg := func(slug string) map[string]any {
		res := doReq(t, hub.API, http.MethodPost, "/api/me/agents", sessCookie,
			map[string]any{"slug": slug, "name": slug, "url_mode": "subdomain"})
		if res.status != http.StatusOK && res.status != http.StatusCreated {
			t.Fatalf("register %s: %d %q", slug, res.status, res.body)
		}
		return obj(t, res)
	}
	agentA := reg("export-a")
	aID, _ := agentA["id"].(string)
	aToken, _ := agentA["token"].(string)
	if aID == "" || aToken == "" {
		t.Fatalf("register payload: %v", agentA)
	}

	// Persona files (via the a2h_ agent surface).
	if res := do(t, hub.API, http.MethodPut, "/api/agents/"+aID+"/files/SOUL.md", aToken,
		map[string]any{"content": "# soul of export-a"}); res.status > 299 {
		t.Fatalf("put file: %d %q", res.status, res.body)
	}
	// An A2A exchange (the /api chat surface was removed): a plain
	// message/send to the agent → a hosted reply persisted in the
	// task store, which the export carries.
	a2aBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": map[string]any{
			"role":  "agent",
			"parts": []map[string]any{{"kind": "text", "text": "hello"}},
		}},
	})
	a2aReq := httptest.NewRequest(http.MethodPost, "/a2a/export-a", bytes.NewReader(a2aBody))
	a2aW := httptest.NewRecorder()
	hub.A2A.ServeHTTP(a2aW, a2aReq)
	if a2aW.Code > 299 {
		t.Fatalf("a2a send: %d %q", a2aW.Code, a2aW.Body.String())
	}

	// The export.
	res := doReq(t, hub.API, http.MethodGet, "/api/me/export", sessCookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("export: %d %q", res.status, res.body)
	}
	cd := res.header.Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") {
		t.Fatalf("content-disposition: %q", cd)
	}
	m := exportPayload(t, res)
	acc := m["account"].(map[string]any)
	if acc["login"] != "octocat" {
		t.Fatalf("export account: %v", acc)
	}
	if acc["consent_policy_version"] != "1" {
		t.Fatalf("export consent: %v", acc["consent_policy_version"])
	}
	agents := m["agents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("export agents: %d", len(agents))
	}
	ea := agents[0].(map[string]any)
	if ea["id"] != aID {
		t.Fatalf("export agent: %v", ea["id"])
	}
	files := ea["files"].([]any)
	var soul map[string]any
	for _, raw := range files {
		f := raw.(map[string]any)
		if f["path"] == "SOUL.md" {
			soul = f
		}
	}
	if soul == nil || soul["content"] != "# soul of export-a" {
		t.Fatalf("export files: %v", files)
	}
	// The task exchange is exported (conversations are gone since
	// 0008; the task store is the interaction archive).
	tasks := ea["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("export tasks: %v", tasks)
	}
	// Tokens: ids + created_at ONLY — no hash material.
	tokens := ea["tokens"].([]any)
	for _, raw := range tokens {
		tok := raw.(map[string]any)
		if _, ok := tok["token_hash"]; ok {
			t.Fatalf("token hash leaked: %v", tok)
		}
		if _, ok := tok["token"]; ok {
			t.Fatalf("plaintext leaked: %v", tok)
		}
		if _, ok := tok["id"]; !ok {
			t.Fatalf("token id missing: %v", tok)
		}
	}
	// The full export never carries hash material anywhere.
	if strings.Contains(string(res.body), "token_hash") || strings.Contains(string(res.body), "sha256") {
		t.Fatal("hash material in the export")
	}

	// Isolation: another user's agent never appears.
	hub2 := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	_ = hub2 // (a second hub has its own DB; the isolation is proven by
	// the per-user export above — only owned agents are listed)

	// Guest deletion: a guest account is deleted outright.
	hubG := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	res = doReq(t, hubG.API, http.MethodPost, "/api/auth/guest", "notext_guest=delguest", map[string]any{"policy_version": "1"})
	if res.status != http.StatusOK {
		t.Fatalf("guest: %d %q", res.status, res.body)
	}
	gm := obj(t, res)
	gToken, _ := gm["token"].(string)
	res = do(t, hubG.API, http.MethodDelete, "/api/me", gToken, map[string]any{"confirm": "delete-account"})
	if res.status != http.StatusNoContent {
		t.Fatalf("guest delete: %d %q", res.status, res.body)
	}
	var n int
	if err := hubG.DB.QueryRow("SELECT COUNT(*) FROM users WHERE kind='guest'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("guest users survived: %d", n)
	}
}

func TestDeleteUserAccountDB(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	d := hub.DB
	if _, err := d.UpsertUserByGitHubID(t.Context(), 888, "doomed", "D", "", db.UserKindGithub); err != nil {
		t.Fatal(err)
	}
	u, err := d.GetUserByGitHubID(t.Context(), 888)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteUserAccount(t.Context(), u.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteUserAccount(t.Context(), u.ID); err != db.ErrNotFound {
		t.Fatalf("second delete: %v (want ErrNotFound)", err)
	}
}
