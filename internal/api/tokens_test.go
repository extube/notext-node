package api_test

import (
	"net/http"
	"strings"
	"testing"

	"a2ahub/internal/testutil"
)

// devSession mints a session via the DEV login and registers an owned
// agent for it. Returns (a2u token, owned agent id, primary a2h token).
func devSessionWithAgent(t *testing.T, hub *testutil.Hub, login, slug string) (string, string, string) {
	t.Helper()
	hub.Cfg.DevLogin = true
	r := do(t, hub.API, http.MethodPost, "/api/auth/dev-login", "", map[string]any{"login": login})
	if r.status != http.StatusOK {
		t.Fatalf("dev-login: %d %q", r.status, r.body)
	}
	sess, _ := obj(t, r)["token"].(string)
	r = do(t, hub.API, http.MethodPost, "/api/me/agents", sess, map[string]any{
		"slug": slug, "name": "Agent " + slug,
	})
	if r.status != http.StatusCreated {
		t.Fatalf("register owned agent: %d %q", r.status, r.body)
	}
	m := obj(t, r)
	id, _ := m["id"].(string)
	token, _ := m["token"].(string)
	return sess, id, token
}

func TestAgentTokensLifecycle(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	sess, id, primary := devSessionWithAgent(t, hub, "devuser", "tokbox")

	// Legacy primary token works on the agent surface (pre-seed).
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, primary, nil); r.status != http.StatusOK {
		t.Fatalf("primary token: %d %q", r.status, r.body)
	}

	// Create an extra token: plaintext returned ONCE.
	r := do(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/tokens", sess, nil)
	if r.status != http.StatusCreated {
		t.Fatalf("create token: %d %q", r.status, r.body)
	}
	m := obj(t, r)
	extra, _ := m["token"].(string)
	extraID, _ := m["id"].(string)
	if !strings.HasPrefix(extra, "a2h_") || extraID == "" {
		t.Fatalf("create response: %v", m)
	}
	if extra == primary {
		t.Fatal("extra token equals primary")
	}
	// The extra token authorizes the agent surface too.
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, extra, nil); r.status != http.StatusOK {
		t.Fatalf("extra token: %d %q", r.status, r.body)
	}

	// List: 2 tokens, no secrets, primary flagged.
	r = do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/tokens", sess, nil)
	if r.status != http.StatusOK {
		t.Fatalf("list tokens: %d %q", r.status, r.body)
	}
	tokens, _ := obj(t, r)["tokens"].([]any)
	if len(tokens) != 2 {
		t.Fatalf("want 2 tokens, got %v", tokens)
	}
	primaries, secrets := 0, false
	for _, tki := range tokens {
		tk := tki.(map[string]any)
		if tk["id"] == "" || tk["created_at"] == "" {
			t.Errorf("token row incomplete: %v", tk)
		}
		for k := range tk {
			if k == "token" || k == "token_hash" || k == "hash" {
				secrets = true
			}
		}
		if v, _ := tk["primary"].(bool); v {
			primaries++
		}
	}
	if primaries != 1 || secrets {
		t.Errorf("primary flags=%d secrets=%v tokens=%v", primaries, secrets, tokens)
	}

	// An a2h_ token must not authorize the token CRUD surface.
	if r := do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/tokens", primary, nil); r.status != http.StatusUnauthorized {
		t.Errorf("a2h_ on token CRUD: %d, want 401", r.status)
	}

	// Revoke the extra token by id: immediate failure on the agent
	// surface, idempotent 204 afterwards.
	r = do(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/tokens/"+extraID, sess, nil)
	if r.status != http.StatusNoContent {
		t.Fatalf("revoke: %d %q", r.status, r.body)
	}
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, extra, nil); r.status != http.StatusUnauthorized {
		t.Errorf("revoked token still works: %d, want 401", r.status)
	}
	if r := do(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/tokens/"+extraID, sess, nil); r.status != http.StatusNoContent {
		t.Errorf("revoke must be idempotent: %d", r.status)
	}
	if r := do(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/tokens/no-such-id", sess, nil); r.status != http.StatusNoContent {
		t.Errorf("unknown token id must be a 204 no-op: %d", r.status)
	}
	// Primary still works.
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, primary, nil); r.status != http.StatusOK {
		t.Errorf("primary broken by extra-token revoke: %d", r.status)
	}

	// Legacy renew: replaces the primary; extra tokens are untouched.
	extra2ID := ""
	r = do(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/tokens", sess, nil)
	extra2, _ := obj(t, r)["token"].(string)
	r = do(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/token/renew", sess, nil)
	if r.status != http.StatusOK {
		t.Fatalf("renew: %d %q", r.status, r.body)
	}
	renewed, _ := obj(t, r)["token"].(string)
	if !strings.HasPrefix(renewed, "a2h_") || renewed == primary {
		t.Fatalf("renew response: %q", renewed)
	}
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, primary, nil); r.status != http.StatusUnauthorized {
		t.Errorf("old primary works after renew: %d, want 401", r.status)
	}
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, renewed, nil); r.status != http.StatusOK {
		t.Errorf("renewed token: %d", r.status)
	}
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, extra2, nil); r.status != http.StatusOK {
		t.Errorf("extra token broken by primary renew: %d", r.status)
	}
	r = do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/tokens", sess, nil)
	for _, tki := range obj(t, r)["tokens"].([]any) {
		tk := tki.(map[string]any)
		if v, _ := tk["primary"].(bool); v && tk["id"] == "" {
			t.Errorf("bad primary row: %v", tk)
		}
		if tk["id"] == extra2ID {
			t.Errorf("unexpected id")
		}
	}

	// Legacy invalidate: primary dead, extras alive, idempotent 204.
	r = do(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/token", sess, nil)
	if r.status != http.StatusNoContent {
		t.Fatalf("invalidate: %d %q", r.status, r.body)
	}
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, renewed, nil); r.status != http.StatusUnauthorized {
		t.Errorf("invalidated primary works: %d, want 401", r.status)
	}
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, extra2, nil); r.status != http.StatusOK {
		t.Errorf("extra token broken by invalidate: %d", r.status)
	}
	if r := do(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/token", sess, nil); r.status != http.StatusNoContent {
		t.Errorf("invalidate must be idempotent: %d", r.status)
	}
}

func TestAgentTokensOwnershipBoundary(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	id, _, _ := devSessionWithAgent(t, hub, "devuser", "mine")

	// Another user's session sees 404 (no ownership leak).
	hub.Cfg.DevLogin = true
	r := do(t, hub.API, http.MethodPost, "/api/auth/dev-login", "", map[string]any{"login": "stranger"})
	other, _ := obj(t, r)["token"].(string)
	for _, req := range []struct{ m, p string }{
		{http.MethodPost, "/api/me/agents/" + id + "/tokens"},
		{http.MethodGet, "/api/me/agents/" + id + "/tokens"},
		{http.MethodDelete, "/api/me/agents/" + id + "/tokens/any"},
	} {
		if r := do(t, hub.API, req.m, req.p, other, nil); r.status != http.StatusNotFound {
			t.Errorf("%s %s as stranger: %d, want 404", req.m, req.p, r.status)
		}
	}
	// No session → 401.
	if r := do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/tokens", "", nil); r.status != http.StatusUnauthorized {
		t.Errorf("anonymous list: %d, want 401", r.status)
	}
}
