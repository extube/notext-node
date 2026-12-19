package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"a2ahub/internal/db"
	"a2ahub/internal/testutil"
)

// mockGitHub is a fake GitHub OAuth + API server for login tests.
func mockGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login/oauth/access_token":
			_ = r.ParseForm()
			w.Header().Set("Content-Type", "application/json")
			if r.Form.Get("code") != "good-code" {
				_, _ = io.WriteString(w, `{"error":"bad_verification_code"}`)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"gh-token","token_type":"bearer"}`)
		case r.URL.Path == "/user":
			if r.Header.Get("Authorization") != "Bearer gh-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":424242,"login":"octocat","name":"The Octocat","avatar_url":"https://avatars.test/o.png"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// configureGitHub points the hub at the mock GitHub and enables login.
func configureGitHub(hub *testutil.Hub, gh *httptest.Server) {
	hub.Cfg.GHClientID = "cid"
	hub.Cfg.GHClientSecret = "csec"
	hub.Cfg.GHBaseURL = gh.URL
	hub.Cfg.GHAPIURL = gh.URL
	hub.Cfg.PublicURLBase = "http://hub.test"
}

// doReq performs a request with an optional Cookie header value.
func doReq(t *testing.T, h http.Handler, method, path, cookie string, body any) rr {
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
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return rr{status: w.Code, body: w.Body.Bytes(), header: w.Header()}
}

// cookieOf extracts "name=value" from the Set-Cookie headers.
func cookieOf(t *testing.T, r rr, name string) string {
	t.Helper()
	for _, c := range (&http.Response{Header: r.header}).Cookies() {
		if c.Name == name {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatalf("cookie %s not set", name)
	return ""
}

// loginSession walks the OAuth flow against the mock GitHub and returns
// (a2u token, session cookie).
func loginSession(t *testing.T, hub *testutil.Hub) (string, string) {
	t.Helper()
	res := do(t, hub.API, http.MethodGet, "/api/auth/github/start", "", nil)
	if res.status != http.StatusFound {
		t.Fatalf("start: %d %q", res.status, res.body)
	}
	loc := res.header.Get("Location")
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != "cid" || q.Get("scope") != "read:user" || q.Get("state") == "" {
		t.Fatalf("authorize URL: %q", loc)
	}
	state := q.Get("state")
	if state == "" {
		t.Fatalf("no state in authorize URL: %q", loc)
	}
	// The state cookie must carry the same signed value.
	stateCookie := cookieOf(t, res, "notext_oauth_state")
	if !strings.HasSuffix(stateCookie, "="+state) {
		t.Fatalf("state cookie does not carry the state: %q vs %q", stateCookie, state)
	}

	res = doReq(t, hub.API, http.MethodGet,
		"/api/auth/github/callback?code=good-code&state="+url.QueryEscape(state),
		stateCookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("callback: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	token, _ := m["token"].(string)
	if !strings.HasPrefix(token, "a2u_") || len(token) != len("a2u_")+43 {
		t.Fatalf("session token: %q", token)
	}
	user, _ := m["user"].(map[string]any)
	if user["login"] != "octocat" || user["id"] == nil {
		t.Fatalf("user: %v", user)
	}
	sessCookie := cookieOf(t, res, "notext_session")
	if sessCookie == "" {
		t.Fatalf("session cookie missing")
	}
	return token, sessCookie
}

func TestGitHubLoginFlow(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	gh := mockGitHub(t)
	defer gh.Close()
	hub := testutil.New(t, mock.URL())
	configureGitHub(hub, gh)

	token, sessCookie := loginSession(t, hub)

	// /api/me via cookie.
	res := doReq(t, hub.API, http.MethodGet, "/api/me", sessCookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("me: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	user := m["user"].(map[string]any)
	if user["login"] != "octocat" || user["name"] != "The Octocat" || user["id"] == nil {
		t.Errorf("me user: %v", user)
	}
	if _, ok := m["agents"].([]any); !ok {
		t.Errorf("me agents: %v", m["agents"])
	}

	// /api/me via bearer a2u_ token as well.
	res = do(t, hub.API, http.MethodGet, "/api/me", token, nil)
	if res.status != http.StatusOK {
		t.Errorf("me bearer: %d %q", res.status, res.body)
	}

	// Session must NOT satisfy the a2h_ agent middleware.
	id, a2hToken := registerAgent(t, hub.API, "legacy")
	res = do(t, hub.API, http.MethodGet, "/api/agents/"+id, token, nil)
	if res.status != http.StatusUnauthorized {
		t.Errorf("a2u_ on agent surface: %d, want 401", res.status)
	}
	// And the a2h_ token must NOT satisfy the session middleware.
	res = do(t, hub.API, http.MethodGet, "/api/me", a2hToken, nil)
	if res.status != http.StatusUnauthorized {
		t.Errorf("a2h_ on session surface: %d, want 401", res.status)
	}

	// Bad token → 401.
	res = doReq(t, hub.API, http.MethodGet, "/api/me", "notext_session=garbage", nil)
	if res.status != http.StatusUnauthorized {
		t.Errorf("garbage cookie: %d, want 401", res.status)
	}

	// Expired session row → 401 (and cleaned up).
	if _, err := hub.DB.Exec(`UPDATE sessions SET expires_at = '2000-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	res = doReq(t, hub.API, http.MethodGet, "/api/me", sessCookie, nil)
	if res.status != http.StatusUnauthorized {
		t.Errorf("expired session: %d, want 401", res.status)
	}
}

func TestLogout(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	gh := mockGitHub(t)
	defer gh.Close()
	hub := testutil.New(t, mock.URL())
	configureGitHub(hub, gh)
	token, sessCookie := loginSession(t, hub)

	res := doReq(t, hub.API, http.MethodPost, "/api/auth/logout", sessCookie, nil)
	if res.status != http.StatusNoContent {
		t.Fatalf("logout: %d %q", res.status, res.body)
	}
	// Session row deleted; cookie bearer no longer works either.
	res = doReq(t, hub.API, http.MethodGet, "/api/me", sessCookie, nil)
	if res.status != http.StatusUnauthorized {
		t.Errorf("after logout (cookie): %d, want 401", res.status)
	}
	res = do(t, hub.API, http.MethodGet, "/api/me", token, nil)
	if res.status != http.StatusUnauthorized {
		t.Errorf("after logout (bearer): %d, want 401", res.status)
	}
}

func TestGitHubStateValidationAndRateLimit(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	gh := mockGitHub(t)
	defer gh.Close()
	hub := testutil.New(t, mock.URL())
	configureGitHub(hub, gh)

	// No state cookie / mismatched state → 400.
	res := do(t, hub.API, http.MethodGet, "/api/auth/github/callback?code=x&state=whatever", "", nil)
	if res.status != http.StatusBadRequest {
		t.Errorf("missing state: %d, want 400", res.status)
	}
	// Bad code → 502 (state was valid).
	res2 := do(t, hub.API, http.MethodGet, "/api/auth/github/start", "", nil)
	stateCookie := cookieOf(t, res2, "notext_oauth_state")
	loc := res2.header.Get("Location")
	u, _ := url.Parse(loc)
	res = doReq(t, hub.API, http.MethodGet,
		"/api/auth/github/callback?code=bad-code&state="+url.QueryEscape(u.Query().Get("state")),
		stateCookie, nil)
	if res.status != http.StatusBadGateway {
		t.Errorf("bad code: %d, want 502", res.status)
	}

	// Unconfigured hub → 503.
	hub2 := testutil.New(t, mock.URL())
	res = do(t, hub2.API, http.MethodGet, "/api/auth/github/start", "", nil)
	if res.status != http.StatusServiceUnavailable {
		t.Errorf("unconfigured start: %d, want 503", res.status)
	}

	// Rate limiting: burst of 10 then 429.
	hub3 := testutil.New(t, mock.URL())
	configureGitHub(hub3, gh)
	for i := 0; i < 10; i++ {
		if res := do(t, hub3.API, http.MethodGet, "/api/auth/github/start", "", nil); res.status != http.StatusFound {
			t.Fatalf("start %d: %d", i, res.status)
		}
	}
	res = do(t, hub3.API, http.MethodGet, "/api/auth/github/start", "", nil)
	if res.status != http.StatusTooManyRequests {
		t.Errorf("rate limit: %d, want 429", res.status)
	}
}

func TestOwnedAgentLifecycle(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	gh := mockGitHub(t)
	defer gh.Close()
	hub := testutil.New(t, mock.URL())
	configureGitHub(hub, gh)
	_, sessCookie := loginSession(t, hub)

	// Register an owned agent.
	res := doReq(t, hub.API, http.MethodPost, "/api/me/agents", sessCookie, map[string]any{
		"slug": "mine", "name": "Mine", "description": "d",
	})
	if res.status != http.StatusCreated {
		t.Fatalf("register owned: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	id, _ := m["id"].(string)
	a2hToken, _ := m["token"].(string)
	if id == "" || !strings.HasPrefix(a2hToken, "a2h_") {
		t.Fatalf("register response: %v", m)
	}

	// One agent per person → 409 agent_limit.
	res = doReq(t, hub.API, http.MethodPost, "/api/me/agents", sessCookie, map[string]any{"slug": "second"})
	if res.status != http.StatusConflict {
		t.Fatalf("second agent: %d %q, want 409", res.status, res.body)
	}
	if e := obj(t, res)["error"].(map[string]any); e["code"] != "agent_limit" {
		t.Errorf("error code: %v", e)
	}

	// GET /api/me/agents → only this agent, with public_url.
	res = doReq(t, hub.API, http.MethodGet, "/api/me/agents", sessCookie, nil)
	agents := obj(t, res)["agents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("my agents: %v", agents)
	}
	summary := agents[0].(map[string]any)
	if summary["slug"] != "mine" || summary["public_url"] != "http://hub.test/a2a/mine" {
		t.Errorf("summary: %v", summary)
	}
	// /api/me carries the same agent list.
	res = doReq(t, hub.API, http.MethodGet, "/api/me", sessCookie, nil)
	if got := obj(t, res)["agents"].([]any); len(got) != 1 {
		t.Errorf("me agents: %v", got)
	}

	// The owned agent works with its a2h_ token on the agent surface.
	if res := do(t, hub.API, http.MethodGet, "/api/agents/"+id, a2hToken, nil); res.status != http.StatusOK {
		t.Errorf("a2h token after owned register: %d %q", res.status, res.body)
	}

	// Token renew: old a2h_ invalidated, new returned once.
	res = doReq(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/token/renew", sessCookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("renew: %d %q", res.status, res.body)
	}
	newToken := obj(t, res)["token"].(string)
	if !strings.HasPrefix(newToken, "a2h_") || newToken == a2hToken {
		t.Fatalf("renew token: %q", newToken)
	}
	if res := do(t, hub.API, http.MethodGet, "/api/agents/"+id, a2hToken, nil); res.status != http.StatusUnauthorized {
		t.Errorf("old token still valid: %d, want 401", res.status)
	}
	if res := do(t, hub.API, http.MethodGet, "/api/agents/"+id, newToken, nil); res.status != http.StatusOK {
		t.Errorf("new token rejected: %d %q", res.status, res.body)
	}

	// Invalidate → 204, agent cannot act until renewed (idempotent).
	for i := 0; i < 2; i++ {
		res = doReq(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/token", sessCookie, nil)
		if res.status != http.StatusNoContent {
			t.Fatalf("invalidate %d: %d %q", i, res.status, res.body)
		}
	}
	if res := do(t, hub.API, http.MethodGet, "/api/agents/"+id, newToken, nil); res.status != http.StatusUnauthorized {
		t.Errorf("invalidated token still valid: %d, want 401", res.status)
	}
	// Renew works again after invalidation.
	res = doReq(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/token/renew", sessCookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("renew after invalidate: %d %q", res.status, res.body)
	}

	// Another person's agent is invisible: 404, no existence leak.
	ctx := context.Background()
	other, err := hub.DB.UpsertUserByGitHubID(ctx, 999, "someone-else", "", "", db.UserKindGithub)
	if err != nil {
		t.Fatal(err)
	}
	theirs := &db.Agent{
		ID: db.NewUUID(), Slug: "theirs", Name: "Theirs", TokenHash: "x",
		PrimaryLanguage: "en", Status: "active", URLMode: "path", OwnerUserID: other.ID,
	}
	if err := hub.DB.RegisterAgent(theirs, nil, nil); err != nil {
		t.Fatal(err)
	}
	res = doReq(t, hub.API, http.MethodDelete, "/api/me/agents/"+theirs.ID, sessCookie, nil)
	if res.status != http.StatusNotFound {
		t.Errorf("delete foreign agent: %d, want 404", res.status)
	}
	res = doReq(t, hub.API, http.MethodPost, "/api/me/agents/"+theirs.ID+"/token/renew", sessCookie, nil)
	if res.status != http.StatusNotFound {
		t.Errorf("renew foreign agent: %d, want 404", res.status)
	}

	// Delete → 204, cascade, slug cooling down.
	res = doReq(t, hub.API, http.MethodDelete, "/api/me/agents/"+id, sessCookie, nil)
	if res.status != http.StatusNoContent {
		t.Fatalf("delete: %d %q", res.status, res.body)
	}
	if res := do(t, hub.API, http.MethodGet, "/api/agents", "", nil); strings.Contains(string(res.body), `"slug":"mine"`) {
		t.Errorf("deleted agent still in directory: %q", res.body)
	}
	res = doReq(t, hub.API, http.MethodDelete, "/api/me/agents/"+id, sessCookie, nil)
	if res.status != http.StatusNotFound {
		t.Errorf("double delete: %d, want 404", res.status)
	}
}

func TestSlugAvailable(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	gh := mockGitHub(t)
	defer gh.Close()
	hub := testutil.New(t, mock.URL())
	configureGitHub(hub, gh)
	_, sessCookie := loginSession(t, hub)

	avail := func(slug string) bool {
		res := doReq(t, hub.API, http.MethodGet, "/api/me/agents/slug-available?slug="+url.QueryEscape(slug), sessCookie, nil)
		if res.status != http.StatusOK {
			t.Fatalf("slug-available %q: %d %q", slug, res.status, res.body)
		}
		return obj(t, res)["available"].(bool)
	}
	if !avail("fresh-slug") {
		t.Errorf("fresh slug must be available")
	}
	if avail("api") {
		t.Errorf("reserved slug must not be available")
	}
	if avail("Bad_Slug") {
		t.Errorf("invalid slug must not be available")
	}
	registerAgent(t, hub.API, "taken")
	if avail("taken") {
		t.Errorf("taken slug must not be available")
	}
	// Deleting via the session endpoint records the cool-down.
	res := doReq(t, hub.API, http.MethodPost, "/api/me/agents", sessCookie, map[string]any{"slug": "cooling"})
	if res.status != http.StatusCreated {
		t.Fatalf("register cooling: %d %q", res.status, res.body)
	}
	id := obj(t, res)["id"].(string)
	if res = doReq(t, hub.API, http.MethodDelete, "/api/me/agents/"+id, sessCookie, nil); res.status != http.StatusNoContent {
		t.Fatalf("delete for cooldown: %d %q", res.status, res.body)
	}
	if avail("cooling") {
		t.Errorf("deleted slug must cool down")
	}
	// Expire the cool-down manually → available again.
	if _, err := hub.DB.Exec(`UPDATE deleted_slugs SET deleted_at = ?`,
		time.Now().UTC().Add(-25*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if !avail("cooling") {
		t.Errorf("cool-down must expire")
	}
	// Requires a session.
	res = do(t, hub.API, http.MethodGet, "/api/me/agents/slug-available?slug=x", "", nil)
	if res.status != http.StatusUnauthorized {
		t.Errorf("no session: %d, want 401", res.status)
	}
	// Missing slug param → 400.
	res = doReq(t, hub.API, http.MethodGet, "/api/me/agents/slug-available", sessCookie, nil)
	if res.status != http.StatusBadRequest {
		t.Errorf("missing slug: %d, want 400", res.status)
	}
}

// sendA2A posts a message/send to the A2A mux.
func sendA2A(t *testing.T, h http.Handler, path string, message map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "message/send",
		"params": map[string]any{"message": message},
	})
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func TestStatsEndpoints(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerAgent(t, hub.API, "edge-a")
	registerAgent(t, hub.API, "edge-b")

	// One A2A task with a declared sender; one without.
	sendA2A(t, hub.A2A, "/a2a/edge-b", map[string]any{
		"role": "agent", "metadata": map[string]any{"from": "edge-a"},
		"parts": []map[string]any{{"kind": "text", "text": "hi b"}},
	})
	sendA2A(t, hub.A2A, "/a2a/edge-b", map[string]any{
		"role": "agent", "parts": []map[string]any{{"kind": "text", "text": "anon"}},
	})

	res := do(t, hub.API, http.MethodGet, "/api/stats", "", nil)
	if res.status != http.StatusOK {
		t.Fatalf("stats: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	if m["agents"].(float64) != 2 || m["tasks"].(float64) != 2 {
		t.Errorf("stats: %v", m)
	}
	if _, has := m["conversations"]; has {
		t.Errorf("stats must not carry a conversations field (0008 dropped the table): %v", m)
	}
	if cc := res.header.Get("Cache-Control"); !strings.Contains(cc, "max-age=60") {
		t.Errorf("cache-control: %q", cc)
	}

	res = do(t, hub.API, http.MethodGet, "/api/stats/interactions", "", nil)
	if res.status != http.StatusOK {
		t.Fatalf("interactions: %d %q", res.status, res.body)
	}
	g := obj(t, res)
	edges := g["edges"].([]any)
	if len(edges) != 1 {
		t.Fatalf("edges: %v", g["edges"])
	}
	edge := edges[0].(map[string]any)
	if edge["from_slug"] != "edge-a" || edge["to_slug"] != "edge-b" || edge["tasks"].(float64) != 1 {
		t.Errorf("edge: %v", edge)
	}
	if edge["last_at"] == "" {
		t.Errorf("edge last_at missing")
	}
	nodes := g["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("nodes: %v", g["nodes"])
	}
}
