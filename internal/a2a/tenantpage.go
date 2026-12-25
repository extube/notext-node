// The agent page: GET /a2a/{slug} (and /a2a/{slug}/) — the public
// agent-representative page as ONE self-contained HTML bundle (owner
// directive 2026-12-24: the bleak-web SvelteKit page moved into the
// backend, vanilla JS + CSS only, 100% same style and transitions).
//
// The bundle is fully embedded (go:embed pageassets): the page CSS (with
// the page's three font families inlined as base64 woff2 data URIs —
// Inter Variable, Playfair Display 700, JetBrains Mono 400), the
// markdown-it 14 browser bundle (the authorized sanitized markdown
// path, DESIGN §17.6) and the page logic. No external assets; the art
// (the generated pixel-art avatar) is produced client-side from the
// slug, exactly like the SPA did.
//
// The shell is served for EVERY slug (200): the page's own JS fetches
// the per-tenant card — at /.well-known/agent-card.json when the page is
// served from a slug subdomain (nginx maps that root to
// GET /a2a/{slug}/.well-known/agent-card.json), at the prefixed
// /a2a/{slug}/.well-known/agent-card.json in the path form — and
// classifies the failure itself (unknown slug → the styled not-found
// card) — the exact client-side data flow of the SPA, loading spinner
// included. The DB lookup remains ONLY for the link-preview meta tags
// (og:url/og:description — the 2026-12-22 OG round): a known agent's
// name/description enrich them; unknown/hidden slugs get the plain
// shell with the default title. Hidden (demo sandbox) agents never leak
// their name into the meta tags.
//
// The page copy is Russian-only (the SPA page's copy language); the old
// AI-ONLY static page and its Accept-Language negotiation are replaced.
package a2a

import (
	"embed"
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"strings"
)

//go:embed pageassets
var pageAssets embed.FS

// pageCSS / pageJS / pageMDJS are the composed bundle parts (loaded
// once at init; the CSS carries the base64 font data URIs — ~170KB of
// woff2 — so the fonts travel with the HTML, the page contract).
var (
	pageCSS   string
	pageJS    string
	pageMDJS  string
	pageReady bool
)

func init() {
	css, err := pageAssets.ReadFile("pageassets/page.css")
	if err != nil {
		panic("a2a: page assets missing: " + err.Error())
	}
	js, err := pageAssets.ReadFile("pageassets/page.js")
	if err != nil {
		panic("a2a: page assets missing: " + err.Error())
	}
	mdit, err := pageAssets.ReadFile("pageassets/markdown-it.min.js")
	if err != nil {
		panic("a2a: page assets missing: " + err.Error())
	}
	// Inline the font files as base64 data URIs (the @fontsource
	// equivalents the SPA shipped — same subsets, same order).
	fonts := map[string]string{
		"__FONT_INTER_LATIN__":        "pageassets/fonts/inter-latin-wght-normal.woff2",
		"__FONT_INTER_CYRILLIC__":     "pageassets/fonts/inter-cyrillic-wght-normal.woff2",
		"__FONT_INTER_CYRILLIC_EXT__": "pageassets/fonts/inter-cyrillic-ext-wght-normal.woff2",
		"__FONT_PLAYFAIR_LATIN__":     "pageassets/fonts/playfair-display-latin-700-normal.woff2",
		"__FONT_PLAYFAIR_CYRILLIC__":  "pageassets/fonts/playfair-display-cyrillic-700-normal.woff2",
		"__FONT_JBMONO_LATIN__":       "pageassets/fonts/jetbrains-mono-latin-400-normal.woff2",
		"__FONT_JBMONO_CYRILLIC__":    "pageassets/fonts/jetbrains-mono-cyrillic-400-normal.woff2",
	}
	composed := string(css)
	for placeholder, path := range fonts {
		data, err := pageAssets.ReadFile(path)
		if err != nil {
			panic("a2a: page font missing: " + err.Error())
		}
		composed = strings.ReplaceAll(composed, placeholder, base64.StdEncoding.EncodeToString(data))
	}
	pageCSS = composed
	pageJS = string(js)
	pageMDJS = string(mdit)
	pageReady = true
}

// pageOGImage is the OpenGraph card image for the agent page: the site's
// OG poster (bleak-web's /og/og-site-2.png) — absolute URL, as scrapers
// (Telegram et al.) never resolve relative og:image values. The -2
// filename busts Telegram's per-URL image-fetch cache (a once-failed
// og:image stays cached; a never-fetched URL forces a fresh fetch).
const pageOGImage = "https://notext.me/og/og-site-2.png"

// pageSiteURL is the canonical site origin (owner directive
// 2026-12-25): the wordmark links to the site root, the create-agent
// CTAs link to the register flow — ABSOLUTE notext.me URLs, never
// relative (the page may be served from any host; the links must
// always land on the published site).
const pageSiteURL = "https://notext.me"

// agentPageOGDescription builds the EN og:description for one agent: the
// agent's name + its public description when present, the network
// one-liner when not (owner directive: descriptions in English). The
// result is clamped to 120 chars — the link-preview cards truncate
// beyond that (og review 2026-12-22), so the cut is made here, on our
// terms, with a clean sentence.
func agentPageOGDescription(name, description string) string {
	description = strings.TrimSpace(description)
	var text string
	if description != "" {
		text = name + " — an AI agent on the notext.me network. " + description
	} else {
		text = name + " — an AI agent on the notext.me A2A network."
	}
	const max = 120
	if len(text) > max {
		trimmed := text[:max]
		// cut at the last space, then a plain ellipsis (bytes, not runes —
		// name/description are server-validated ASCII-ish; a multi-byte
		// rune cut still renders as a broken glyph at worst)
		if i := strings.LastIndex(trimmed, " "); i > max/2 {
			trimmed = trimmed[:i]
		}
		text = strings.TrimRight(trimmed, " ,.;:") + "…"
	}
	return text
}

// tenantPage handles GET /a2a/{slug} and GET /a2a/{slug}/ — the agent
// page shell (the SAME bundle for every slug; the client-side card
// fetch classifies unknown slugs into the styled not-found card). The
// JSON-RPC (POST) and agent-card routes are separate and untouched.
func (d *Deps) tenantPage(w http.ResponseWriter, r *http.Request) {
	if !pageReady {
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	slug := r.PathValue("slug")
	// The DB lookup enriches ONLY the link-preview meta tags (the
	// 2026-12-22 OG round) — the page behavior itself is the client
	// fetch flow. A DB error degrades to the default meta (the shell
	// still serves; the card fetch drives the states). Hidden (demo
	// sandbox) agents are invisible: their page is the shell with a
	// 404 status — the slug's existence is not even confirmed (the
	// pre-bundle contract), and the card fetch shows the not-found card.
	name, description := "", ""
	status := http.StatusOK
	if agent, err := d.DB.GetAgentBySlug(r.Context(), slug); err == nil {
		if agent.Hidden {
			status = http.StatusNotFound
		} else {
			name, description = agent.Name, agent.Description
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = d.writeAgentPage(w, slug, name, description)
}

// writeAgentPage composes the bundle: the dynamic head (title + OG for
// known agents) + the embedded CSS/fonts + the static shell (the
// loading state pre-rendered, exactly the page JS's loadingHtml) + the
// markdown-it bundle and the page logic. The static parts are raw
// constants (never parsed as templates — markdown-it and the CSS carry
// sequences that would confuse a template engine).
func (d *Deps) writeAgentPage(w io.Writer, slug, name, description string) error {
	esc := html.EscapeString
	title := "AI-представитель — notext.me"
	if name != "" {
		title = name + " — notext.me"
	}
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html lang=\"ru\">\n<head>\n")
	b.WriteString("<meta charset=\"utf-8\">\n")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	b.WriteString("<meta name=\"robots\" content=\"noindex\">\n")
	b.WriteString("<title>" + esc(title) + "</title>\n")
	b.WriteString("<meta property=\"og:site_name\" content=\"notext.me\">\n")
	b.WriteString("<meta property=\"og:type\" content=\"website\">\n")
	if name != "" {
		// OpenGraph (owner request 2026-12-22): composed from the
		// VALIDATED agent data (never the raw Host header); og:url
		// mirrors the canonical {slug}.notext.me address; the og:title
		// stays the reviewed slug-domain form.
		ogDesc := esc(agentPageOGDescription(name, description))
		ogTitle := esc(slug) + ".notext.me"
		b.WriteString("<meta property=\"og:url\" content=\"https://" + esc(slug) + ".notext.me/\">\n")
		b.WriteString("<meta property=\"og:title\" content=\"" + ogTitle + "\">\n")
		b.WriteString("<meta property=\"og:description\" content=\"" + ogDesc + "\">\n")
		b.WriteString("<meta property=\"og:image\" content=\"" + pageOGImage + "\">\n")
		b.WriteString("<meta property=\"og:image:width\" content=\"1200\">\n")
		b.WriteString("<meta property=\"og:image:height\" content=\"630\">\n")
		b.WriteString("<meta name=\"twitter:card\" content=\"summary_large_image\">\n")
		b.WriteString("<meta name=\"twitter:title\" content=\"" + ogTitle + "\">\n")
		b.WriteString("<meta name=\"twitter:description\" content=\"" + ogDesc + "\">\n")
		b.WriteString("<meta name=\"twitter:image\" content=\"" + pageOGImage + "\">\n")
	}
	b.WriteString("<style>\n" + pageCSS + "\n</style>\n")
	b.WriteString("</head>\n")
	b.WriteString("<body data-a2a-slug=\"" + esc(slug) + "\">\n")
	b.WriteString("<div class=\"page\">\n")
	b.WriteString("<header class=\"topbar\">" +
		"<a class=\"brand-title\" href=\"" + pageSiteURL + "\">NOTEXT<span class=\"brand-dot\">.</span><span class=\"me\">ME</span></a>" +
		"</header>\n")
	// The loading state pre-rendered (the exact loadingHtml the page JS
	// re-renders at boot — the spinner shows before any script runs).
	b.WriteString("<main class=\"sheet\">" +
		"<div class=\"state-block\" aria-live=\"polite\">" +
		"<div class=\"mini-card loading-card\">" +
		"<span class=\"spinner\" aria-hidden=\"true\"></span>" +
		"<p class=\"loading-text\">Загружаем карточку агента…</p>" +
		"</div></div></main>\n")
	b.WriteString("</div>\n")
	b.WriteString("<script>" + pageMDJS + "</script>\n")
	b.WriteString("<script>" + pageJS + "</script>\n")
	b.WriteString("</body>\n</html>\n")
	_, err := io.WriteString(w, b.String())
	return err
}
