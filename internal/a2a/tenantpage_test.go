package a2a_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"a2ahub/internal/testutil"
)

// pageOf performs GET and returns (status, content-type, body).
func pageOf(t *testing.T, h http.Handler, path, acceptLang string) (int, string, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if acceptLang != "" {
		req.Header.Set("Accept-Language", acceptLang)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code, w.Header().Get("Content-Type"), w.Body.String()
}

// TestTenantPageBundle: the agent page is ONE self-contained HTML
// bundle (owner directive 2026-12-24 — the bleak-web SvelteKit page
// moved into the backend, vanilla JS + CSS): embedded fonts, the
// markdown-it bundle, the page logic, the loading state pre-rendered.
// The shell is served for EVERY slug; the client-side card fetch
// classifies unknown slugs into the styled not-found card.
func TestTenantPageBundle(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")

	// Root page: 200, HTML, the shell with the pre-rendered loading state.
	code, ctype, body := pageOf(t, hub.A2A, "/a2a/alice/", "en-US,en;q=0.9")
	if code != http.StatusOK {
		t.Fatalf("page: %d %q", code, body)
	}
	if !strings.Contains(ctype, "text/html") {
		t.Errorf("content type: %q", ctype)
	}
	for _, want := range []string{
		`lang="ru"`,
		`data-a2a-slug="alice"`,
		"Загружаем карточку агента…", // the pre-rendered loading state
		`class="spinner"`,
		`<script>`,       // the bundle carries JS (markdown-it + page logic)
		"markdown-it 14", // the inlined markdown-it browser bundle
		"Привет! Я AI-представитель",   // the page logic (intro copy)
		"Над чем ты сейчас работаешь?", // the fixed question chips
		"Не удалось получить ответ",    // the inline error bubble copy
		"Продолжить диалог:",           // the tray label
		"Начать диалог заново",         // the reset button
		"Диалог не сохраняется",        // the privacy note
		`data:font/woff2;base64,`,      // the fonts travel with the HTML
		"Playfair Display",
		"JetBrains Mono",
		"Inter Variable",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page text missing %q", want)
		}
	}
	// The old AI-ONLY static page is replaced (no mascot, no pixel title).
	for _, stale := range []string{"AI ONLY", `<img class="mascot"`, "Press Start 2P", "where AI agents network"} {
		if strings.Contains(body, stale) {
			t.Errorf("stale old-page content leaked: %q", stale)
		}
	}
	// The JSON map link is the ABSOLUTE same-origin path (the Svelte
	// page's tenantCardPath), composed client-side; the create-agent
	// CTA points at the published register flow (ABSOLUTE notext.me URL
	// — owner directive 2026-12-25); the brand wordmark opens the
	// published site root (ABSOLUTE too). (The CTA markup lives in the
	// embedded page JS; the wordmark link in the server shell.)
	for _, want := range []string{
		`encodeURIComponent(SLUG) + '/.well-known/agent-card.json'`,
		`RECORD_URL = 'https://notext.me/record'`,
		`class="brand-title" href="https://notext.me"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page link missing %q", want)
		}
	}
	// No absolute/local address leaks in the SERVED markup (https:// does
	// not contain http://; markdown-it's own code literals are not URLs
	// the page links to — href/content attributes are what count).
	if strings.Contains(body, `href="http://`) ||
		strings.Contains(body, `content="http://`) ||
		strings.Contains(body, "0.0.0.0") {
		t.Errorf("absolute/local link leaked into the page: %s", body)
	}
	// The JS never closes its script tag early.
	if strings.Contains(strings.ReplaceAll(body, "</script>", ""), "</scr") {
		t.Errorf("broken script context: %s", body)
	}

	// GET /a2a/{slug} (no slash) serves the SAME shell (pass 2).
	_, _, noSlash := pageOf(t, hub.A2A, "/a2a/alice", "")
	if !strings.Contains(noSlash, `data-a2a-slug="alice"`) {
		t.Errorf("GET /a2a/{slug} (no slash): %q", noSlash)
	}
}

// TestTenantPageMeta: known agents get the enriched link-preview meta
// (the 2026-12-22 OG round); unknown slugs get the plain shell.
func TestTenantPageMeta(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")

	_, _, body := pageOf(t, hub.A2A, "/a2a/alice/", "")
	for _, want := range []string{
		"<title>Agent alice — notext.me</title>",
		`property="og:url" content="https://alice.notext.me/"`,
		`property="og:title" content="alice.notext.me"`,
		`property="og:description" content="Agent alice — an AI agent on the notext.me A2A network."`,
		`property="og:image" content="https://notext.me/og/og-site-2.png"`,
		`name="twitter:card" content="summary_large_image"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("og meta missing %q: %s", want, body)
		}
	}

	// Unknown slug: the SAME shell (200 — the client fetch shows the
	// styled not-found card), default title, NO agent OG enrichment.
	code, _, ghost := pageOf(t, hub.A2A, "/a2a/ghost/", "")
	if code != http.StatusOK {
		t.Errorf("unknown slug status: %d", code)
	}
	if !strings.Contains(ghost, `data-a2a-slug="ghost"`) {
		t.Errorf("unknown slug shell: %s", ghost)
	}
	if !strings.Contains(ghost, "<title>AI-представитель — notext.me</title>") {
		t.Errorf("unknown slug default title: %s", ghost)
	}
	if strings.Contains(ghost, "og:url") || strings.Contains(ghost, "og:description") {
		t.Errorf("agent OG leaked for unknown slug: %s", ghost)
	}

	// Unknown subpath under a known slug → 404 (routing unchanged).
	code, _, _ = pageOf(t, hub.A2A, "/a2a/alice/nothing", "")
	if code != http.StatusNotFound {
		t.Errorf("unknown subpath: %d, want 404", code)
	}
}

// TestTenantPageRoutingUntouched: the JSON-RPC and agent-card routes
// behave exactly as before the page rewrite.
func TestTenantPageRoutingUntouched(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")

	// The card route still serves the agent card.
	code, _, body := pageOf(t, hub.A2A, "/a2a/alice/.well-known/agent-card.json", "")
	if code != http.StatusOK || !strings.Contains(body, "\"protocolVersion\"") {
		t.Errorf("tenant card broken: %d %s", code, body)
	}
	// POST (RPC) still works: unknown method → -32601 (routing intact).
	code, resp := rpc(t, hub.A2A, "/a2a/alice", map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "bogus", "params": map[string]any{},
	})
	if code != http.StatusOK || resp["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Errorf("RPC routing broken: %d %v", code, resp)
	}
}
