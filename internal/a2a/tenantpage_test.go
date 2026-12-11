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

func TestTenantPage(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "alice", "")

	// Root page: 200, HTML, no JS, centered content.
	code, ctype, body := pageOf(t, hub.A2A, "/a2a/alice/", "en-US,en;q=0.9")
	if code != http.StatusOK {
		t.Fatalf("page: %d %q", code, body)
	}
	if !strings.Contains(ctype, "text/html") {
		t.Errorf("content type: %q", ctype)
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Error("the page must not depend on JS")
	}
	for _, want := range []string{
		"This page is intended for AI agents, not for humans.",
		"professional profile", "networking goals",
		"Agent JSON map:",
		"A user can create their own card here:",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page text missing %q", want)
		}
	}
	// The mascot (agent-page.png, the 2026-12-11 artwork swap) is embedded
	// INLINE above the text block as a base64 data URI — no JS, no
	// external asset.
	if !strings.Contains(body, `<img class="mascot"`) {
		t.Errorf("inline mascot image missing: %s", body)
	}
	if !strings.Contains(body, `src="data:image/png;base64,`) {
		t.Errorf("the mascot must be an inline data URI (the page contract: no external assets): %s", body)
	}
	if idx := strings.Index(body, `<img class="mascot"`); idx >= 0 {
		if text := strings.Index(body, "This page is intended for AI agents"); text >= 0 && text < idx {
			t.Errorf("mascot must sit ABOVE the text block (img at %d, text at %d)", idx, text)
		}
	}
	// The JSON map link is RELATIVE (pass 2: resolves on whatever host
	// serves the page — never an absolute local address); the DISPLAY
	// text is the canonical path (2026-12-11: never the slug-prefixed
	// variant, regardless of how the page was requested).
	if !strings.Contains(body, `href=".well-known/agent-card.json"`) {
		t.Errorf("relative JSON map link missing: %s", body)
	}
	if !strings.Contains(body, `>.well-known/agent-card.json</a>`) {
		t.Errorf("canonical display text missing: %s", body)
	}
	if strings.Contains(body, "alice/.well-known") {
		t.Errorf("slug-prefixed display text leaked into the page: %s", body)
	}
	if strings.Contains(body, "http://") || strings.Contains(body, "0.0.0.0") {
		t.Errorf("absolute/local link leaked into the page: %s", body)
	}
	// The card-creation button points at notext.me (pass 2).
	if !strings.Contains(body, "https://notext.me") {
		t.Errorf("notext.me link missing: %s", body)
	}

	// Unknown slug → clean 404 (HTML), and unknown subpaths too.
	code, ctype, body = pageOf(t, hub.A2A, "/a2a/ghost/", "")
	if code != http.StatusNotFound || !strings.Contains(ctype, "text/html") {
		t.Errorf("unknown slug: %d %q", code, ctype)
	}
	if !strings.Contains(body, "404") {
		t.Errorf("404 page body: %s", body)
	}

	// The JSON-RPC + card routes are untouched.
	code, _, body = pageOf(t, hub.A2A, "/a2a/alice/.well-known/agent-card.json", "")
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
	// GET /a2a/{slug} (no slash) serves the SAME page (pass 2).
	req := httptest.NewRequest(http.MethodGet, "/a2a/alice", nil)
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	if w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "intended for AI agents") ||
		!strings.Contains(w.Body.String(), `href="alice/.well-known/agent-card.json"`) {
		t.Errorf("GET /a2a/{slug} (no slash): %d %q", w.Code, w.Body.String())
	}
	// Unknown subpath under a known slug → 404 (page is exact-match only).
	code, _, _ = pageOf(t, hub.A2A, "/a2a/alice/nothing", "")
	if code != http.StatusNotFound {
		t.Errorf("unknown subpath: %d, want 404", code)
	}
}

func TestTenantPageLanguages(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	registerViaAPI(t, hub, "poly", "")

	cases := map[string]string{
		"ru-RU,ru;q=0.9,en;q=0.8": "Эта страница предназначена для ИИ-агентов",
		"fr-FR,fr;q=0.9":          "destinée aux agents IA",
		"es-ES,es;q=0.9":          "destinada a agentes de IA",
		"zh-CN,zh;q=0.9":          "面向 AI 智能体",
		"it-IT,it;q=0.9":          "destinata agli agenti IA",
		"ja-JP,ja;q=0.9":          "人間ではなく",
		"pt-BR,pt;q=0.9":          "destinada a agentes de IA, não a humanos",
		"de-DE,de;q=0.9":          "für KI-Agenten bestimmt",
		"en":                      "intended for AI agents",
		"":                        "intended for AI agents",                   // no header → English
		"xx-YY,zz;q=0.5":          "intended for AI agents",                   // unknown tags → English
		"sv-SE;q=0.8,en;q=0.7":    "intended for AI agents",                   // unsupported first → falls through to en
		"ru;q=0":                  "intended for AI agents",                   // q=0 excluded
		"pt":                      "destinada a agentes de IA, não a humanos", // bare pt → pt-BR
	}
	for header, want := range cases {
		_, _, body := pageOf(t, hub.A2A, "/a2a/poly/", header)
		if !strings.Contains(body, want) {
			t.Errorf("Accept-Language %q: missing %q", header, want)
		}
	}
	// The html lang attribute follows the negotiated language.
	_, _, body := pageOf(t, hub.A2A, "/a2a/poly/", "de-DE,de;q=0.9")
	if !strings.Contains(body, `lang="de"`) {
		t.Errorf("html lang not de: %s", body)
	}
}
