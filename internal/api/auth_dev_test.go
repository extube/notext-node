package api_test

import (
	"net/http"
	"strings"
	"testing"

	"a2ahub/internal/testutil"
)

// devLogin posts to /api/auth/dev-login and returns the response.
func devLogin(t *testing.T, h http.Handler, login string) rr {
	t.Helper()
	return do(t, h, http.MethodPost, "/api/auth/dev-login", "", map[string]any{"login": login})
}

// parseCookie parses one Set-Cookie header value (the session cookie
// asserts need name/value + the HttpOnly flag).
func parseCookie(t *testing.T, raw string) *http.Cookie {
	t.Helper()
	kv := strings.SplitN(strings.TrimSpace(strings.Split(raw, ";")[0]), "=", 2)
	if len(kv) != 2 {
		t.Fatalf("bad Set-Cookie: %q", raw)
	}
	return &http.Cookie{Name: kv[0], Value: kv[1], HttpOnly: strings.Contains(raw, "HttpOnly")}
}

// TestDevLoginDisabled pins the gate: without A2A_HUB_DEV_LOGIN the
// endpoint answers 403 forbidden — stage/prod hubs never expose it.
func TestDevLoginDisabled(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	r := devLogin(t, hub.API, "devuser")
	if r.status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body %s", r.status, r.body)
	}
	if got := obj(t, r)["error"].(map[string]any)["code"]; got != "forbidden" {
		t.Fatalf("error code = %v, want forbidden", got)
	}
}

// TestDevLoginIssuesRealSession pins the happy path: 200 {token, user},
// the httpOnly cookie, and the minted a2u_ token authorizes the REAL
// session surface (GET /api/me) — no mock anywhere downstream.
func TestDevLoginIssuesRealSession(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	hub.Cfg.DevLogin = true

	r := devLogin(t, hub.API, "devuser")
	if r.status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", r.status, r.body)
	}
	m := obj(t, r)
	token, _ := m["token"].(string)
	if !strings.HasPrefix(token, "a2u_") {
		t.Fatalf("token = %q, want a2u_ prefix", token)
	}
	user, _ := m["user"].(map[string]any)
	if user["login"] != "devuser" || user["name"] != "Devuser" || user["avatar_url"] != "https://github.com/devuser.png" {
		t.Fatalf("user = %v", user)
	}
	// The login cookie is set and httpOnly.
	var cookie *http.Cookie
	for _, c := range r.header.Values("Set-Cookie") {
		if strings.Contains(c, "notext_session=a2u_") {
			cookie = parseCookie(t, c)
		}
	}
	if cookie == nil || !cookie.HttpOnly {
		t.Fatalf("session cookie missing or not httpOnly: %v", r.header.Values("Set-Cookie"))
	}
	// The token authorizes the real /api/me (empty agents list).
	me := do(t, hub.API, http.MethodGet, "/api/me", token, nil)
	if me.status != http.StatusOK {
		t.Fatalf("/api/me status = %d; body %s", me.status, me.body)
	}
	if got := obj(t, me)["user"].(map[string]any)["login"]; got != "devuser" {
		t.Fatalf("/api/me login = %v", got)
	}
}

// TestDevLoginUpsertStable pins the deterministic identity: the same
// login logs into the SAME user row twice (synthetic id upsert); two
// different logins are different users.
func TestDevLoginUpsertStable(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	hub.Cfg.DevLogin = true

	r1 := devLogin(t, hub.API, "devuser")
	r2 := devLogin(t, hub.API, "devuser")
	r3 := devLogin(t, hub.API, "otheruser")
	id1 := obj(t, r1)["user"].(map[string]any)["id"]
	id2 := obj(t, r2)["user"].(map[string]any)["id"]
	id3 := obj(t, r3)["user"].(map[string]any)["id"]
	if id1 != id2 {
		t.Fatalf("same login produced different users: %v vs %v", id1, id2)
	}
	if id1 == id3 {
		t.Fatalf("different logins share a user row: %v", id1)
	}
}

// TestDevLoginValidation pins the login bounds: whitespace-trimmed, but
// garbage rejected with 400 invalid_login.
func TestDevLoginValidation(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	hub.Cfg.DevLogin = true

	for _, bad := range []string{"", "  ", "bad user", "has.dots", strings.Repeat("x", 40)} {
		if r := devLogin(t, hub.API, bad); r.status != http.StatusBadRequest {
			t.Fatalf("login %q: status = %d, want 400; body %s", bad, r.status, r.body)
		}
	}
	// Trimmed → accepted.
	if r := devLogin(t, hub.API, " devuser "); r.status != http.StatusOK {
		t.Fatalf("trimmed login: status = %d; body %s", r.status, r.body)
	}
}
