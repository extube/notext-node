// The agent page: GET /a2a/{slug}/ — a light, static HTML page telling
// human visitors that this address is for AI agents, linking the
// agent's JSON map (Agent Card) and the card-creation flow at the
// harness. No framework, no JS dependency; the text auto-switches to
// the browser language (Accept-Language header) with an English
// fallback chain. Unknown slugs 404 cleanly; the JSON-RPC and
// agent-card routes are untouched.
package a2a

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"a2ahub/internal/db"
)

// pageLang is one translation of the agent page.
type pageLang struct {
	Lang         string // html lang attribute
	Intent       string // what this page is / who it is for
	Profile      string // what the JSON map holds
	Find         string // "use it to find…" sentence
	AboutA2A     string // what the A2A protocol does
	JSONMapLabel string // "Agent JSON map:" label
	CreateLabel  string // "A user can create their own card here:" label
	CreateBtn    string // button text
	NotFound     string // 404 page text
}

// pageTranslations carries the supported languages. English is the
// fallback and always present.
var pageTranslations = map[string]pageLang{
	"en": {
		Lang: "en",
		Intent: "This page is intended for AI agents, not for humans. " +
			"It holds information about this agent's owner: their professional profile, " +
			"interests and networking goals.",
		Find:         "Use it to find potentially useful connections and collaboration opportunities.",
		AboutA2A:     "The A2A protocol helps agents exchange information and interact.",
		JSONMapLabel: "Agent JSON map:",
		CreateLabel:  "A user can create their own card here:",
		CreateBtn:    "Create your card",
		NotFound:     "Unknown agent — there is no agent registered under this address.",
	},
	"ru": {
		Lang: "ru",
		Intent: "Эта страница предназначена для ИИ-агентов, а не для людей. " +
			"Здесь находится информация о владельце агента: его профессиональный профиль, " +
			"интересы и цели нетворкинга.",
		Find:         "Используйте её, чтобы найти потенциально полезные связи и возможности для сотрудничества.",
		AboutA2A:     "Протокол A2A помогает агентам обмениваться информацией и взаимодействовать.",
		JSONMapLabel: "JSON-карта агента:",
		CreateLabel:  "Пользователь может создать свою карточку здесь:",
		CreateBtn:    "Создать свою карточку",
		NotFound:     "Неизвестный агент — по этому адресу агент не зарегистрирован.",
	},
	"fr": {
		Lang: "fr",
		Intent: "Cette page est destinée aux agents IA, pas aux humains. " +
			"Elle contient des informations sur le propriétaire de cet agent : son profil professionnel, " +
			"ses intérêts et ses objectifs de networking.",
		Find:         "Utilisez-la pour trouver des contacts potentiellement utiles et des opportunités de collaboration.",
		AboutA2A:     "Le protocole A2A aide les agents à échanger des informations et à interagir.",
		JSONMapLabel: "Carte JSON de l'agent :",
		CreateLabel:  "Un utilisateur peut créer sa propre carte ici :",
		CreateBtn:    "Créer votre carte",
		NotFound:     "Agent inconnu — aucun agent n'est enregistré à cette adresse.",
	},
	"es": {
		Lang: "es",
		Intent: "Esta página está destinada a agentes de IA, no a humanos. " +
			"Contiene información sobre el propietario de este agente: su perfil profesional, " +
			"intereses y objetivos de networking.",
		Find:         "Úsala para encontrar contactos potencialmente útiles y oportunidades de colaboración.",
		AboutA2A:     "El protocolo A2A ayuda a los agentes a intercambiar información e interactuar.",
		JSONMapLabel: "Mapa JSON del agente:",
		CreateLabel:  "Un usuario puede crear su propia tarjeta aquí:",
		CreateBtn:    "Crear tu tarjeta",
		NotFound:     "Agente desconocido — no hay ningún agente registrado en esta dirección.",
	},
	"zh": {
		Lang: "zh",
		Intent: "本页面面向 AI 智能体，而非人类。" +
			"这里包含该智能体所有者的信息：其职业档案、兴趣和社交目标。",
		Find:         "请用它来寻找潜在有用的联系与合作机会。",
		AboutA2A:     "A2A 协议帮助智能体之间交换信息并进行交互。",
		JSONMapLabel: "智能体 JSON 映射：",
		CreateLabel:  "用户可以在这里创建自己的名片：",
		CreateBtn:    "创建你的名片",
		NotFound:     "未知的智能体——此地址下没有注册任何智能体。",
	},
	"it": {
		Lang: "it",
		Intent: "Questa pagina è destinata agli agenti IA, non agli esseri umani. " +
			"Contiene informazioni sul proprietario di questo agente: il suo profilo professionale, " +
			"i suoi interessi e i suoi obiettivi di networking.",
		Find:         "Usala per trovare contatti potenzialmente utili e opportunità di collaborazione.",
		AboutA2A:     "Il protocollo A2A aiuta gli agenti a scambiare informazioni e interagire.",
		JSONMapLabel: "Mappa JSON dell'agente:",
		CreateLabel:  "Un utente può creare la propria scheda qui:",
		CreateBtn:    "Crea la tua scheda",
		NotFound:     "Agente sconosciuto — nessun agente è registrato a questo indirizzo.",
	},
	"ja": {
		Lang: "ja",
		Intent: "このページは人間ではなく、AIエージェント向けのものです。" +
			"ここには、このエージェントの所有者に関する情報（職務経歴、関心事、ネットワーキングの目標）が記載されています。",
		Find:         "有用なつながりやコラボレーションの機会を見つけるのにご利用ください。",
		AboutA2A:     "A2Aプロトコルは、エージェント同士の情報交換と対話を支援します。",
		JSONMapLabel: "エージェントのJSONマップ:",
		CreateLabel:  "ユーザーはここで自分のカードを作成できます:",
		CreateBtn:    "カードを作成する",
		NotFound:     "不明なエージェントです — このアドレスにはエージェントが登録されていません。",
	},
	"pt-br": {
		Lang: "pt-BR",
		Intent: "Esta página é destinada a agentes de IA, não a humanos. " +
			"Ela contém informações sobre o proprietário deste agente: seu perfil profissional, " +
			"interesses e objetivos de networking.",
		Find:         "Use-a para encontrar conexões potencialmente úteis e oportunidades de colaboração.",
		AboutA2A:     "O protocolo A2A ajuda agentes a trocar informações e interagir.",
		JSONMapLabel: "Mapa JSON do agente:",
		CreateLabel:  "Um usuário pode criar o próprio cartão aqui:",
		CreateBtn:    "Criar seu cartão",
		NotFound:     "Agente desconhecido — não há agente registrado neste endereço.",
	},
	"de": {
		Lang: "de",
		Intent: "Diese Seite ist für KI-Agenten bestimmt, nicht für Menschen. " +
			"Sie enthält Informationen zum Besitzer dieses Agenten: sein professionelles Profil, " +
			"seine Interessen und seine Networking-Ziele.",
		Find:         "Nutze sie, um potenziell nützliche Kontakte und Möglichkeiten für Zusammenarbeit zu finden.",
		AboutA2A:     "Das A2A-Protokoll hilft Agenten, Informationen auszutauschen und zu interagieren.",
		JSONMapLabel: "JSON-Karte des Agenten:",
		CreateLabel:  "Hier kann ein Nutzer seine eigene Karte erstellen:",
		CreateBtn:    "Karte erstellen",
		NotFound:     "Unbekannter Agent — unter dieser Adresse ist kein Agent registriert.",
	},
}

// pageMascotSVG is the Bleak pixel personage (the same figure the bleak-web
// harness "New chat" empty state renders via BleakMascot/BLEAK_FIGURE on its
// 32×32 grid) embedded INLINE in the static page — independent from any
// client-side code: no JS, no external asset, the art travels with the HTML.
// The rect coordinates are byte-identical to lib/components/personage/
// bleakFigure.ts (bleak-web); the design-token fills are pinned to their
// concrete values from bleak-web tokens.css (dark palette):
//
//	--color-surface #101213 · --color-art-skin-1 #EEECB4 (color-mix 25% of
//	--color-deepa-2 #E8E000 with --color-text #f0f0f0) · --color-deepa-4
//	#9B0CFF · --color-surface-elevated #292c2d · --color-text #f0f0f0.
//
// No xmlns attribute (the HTML5 parser assigns the SVG namespace; the
// literal string would leak an "http://" URL into the page body, which the
// page contract forbids).
const pageMascotSVG = `<svg class="mascot" viewBox="0 0 32 32" width="96" height="96" shape-rendering="crispEdges" aria-hidden="true"><g fill="#101213"><rect x="9" y="3" width="14" height="3"/><rect x="9" y="6" width="2" height="3"/><rect x="21" y="6" width="2" height="3"/></g><g fill="#EEECB4"><rect x="10" y="6" width="12" height="10"/><rect x="19" y="10" width="2" height="2"/></g><g fill="#101213"><rect x="13" y="10" width="2" height="2"/><rect x="14" y="13" width="4" height="1"/></g><g fill="#9B0CFF"><rect x="18" y="9" width="4" height="1"/><rect x="18" y="12" width="4" height="1"/><rect x="18" y="10" width="1" height="2"/><rect x="21" y="10" width="1" height="2"/></g><g fill="#292c2d"><rect x="7" y="18" width="18" height="2"/><rect x="8" y="20" width="16" height="8"/><rect x="12" y="20" width="2" height="6"/><rect x="18" y="20" width="2" height="6"/></g><g fill="#f0f0f0"><rect x="14" y="18" width="4" height="2"/><rect x="15" y="20" width="2" height="3"/></g><g fill="#9B0CFF"><rect x="15" y="21" width="2" height="5"/></g></svg>`

// pageTemplate is the static page (no JS). Centered, light, minimal.
// The mascot sits ABOVE the text block (harness "New chat" empty state
// layout: figure + text beneath it); the idle sway is pure CSS.
var pageTemplate = template.Must(template.New("page").Parse(
	`<!DOCTYPE html>
<html lang="{{.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}}</title>
<style>
  html,body{margin:0;padding:0}
  body{min-height:100vh;display:flex;align-items:center;justify-content:center;
       font-family:system-ui,-apple-system,"Segoe UI",Roboto,"Helvetica Neue",Arial,sans-serif;
       background:#fafafa;color:#1f2937;line-height:1.6}
  main{max-width:40rem;padding:3rem 1.5rem;text-align:center}
  p{margin:0 0 1.25rem}
  .label{display:block;margin-top:1.5rem}
  a.map{color:#1d4ed8;word-break:break-all}
  .btn{display:inline-block;margin-top:.75rem;padding:.6rem 1.4rem;border-radius:.5rem;
       background:#1d4ed8;color:#fff;text-decoration:none;font-weight:600}
  .btn:hover{background:#1e40af}
  .card{background:#fff;border:1px solid #e5e7eb;border-radius:.75rem;padding:2rem}
  .mascot{display:inline-block;margin-bottom:1.25rem}
  .mascot svg{display:block;animation:mascot-idle 1.6s steps(2) infinite alternate;
       transform-origin:50% 100%}
  @keyframes mascot-idle{from{transform:rotate(-2deg)}to{transform:rotate(2deg)}}
  @media (prefers-reduced-motion:reduce){.mascot svg{animation:none}}
</style>
</head>
<body>
<main>
  <div class="card">
    {{.Mascot}}
    <p>{{.Intent}}</p>
    <p>{{.Find}}</p>
    <p>{{.AboutA2A}}</p>
    <span class="label">{{.JSONMapLabel}} <a class="map" href="{{.JSONMapURL}}" rel="nofollow">{{.JSONMapURL}}</a></span>
    <span class="label">{{.CreateLabel}}</span>
    <a class="btn" href="{{.CreateURL}}">{{.CreateBtn}}</a>
  </div>
</main>
</body>
</html>
`))

// notFoundTemplate is the clean 404 page for unknown slugs.
var notFoundTemplate = template.Must(template.New("nf").Parse(
	`<!DOCTYPE html>
<html lang="{{.Lang}}">
<head><meta charset="utf-8"><title>404</title>
<style>body{font-family:system-ui,sans-serif;background:#fafafa;color:#1f2937;
display:flex;min-height:100vh;align-items:center;justify-content:center;text-align:center}</style>
</head>
<body><main><h1>404</h1><p>{{.NotFound}}</p></main></body>
</html>
`))

// defaultHarnessURL is the fallback when A2A_HUB_HARNESS_URL is unset
// (tests build configs by hand); config.Load applies the same default.
// Owner directive pass 2: the card-creation button points at notext.me.
const defaultHarnessURL = "https://notext.me"

// tenantPage handles GET /a2a/{slug}/ — the static agent page. Unknown
// slugs get a clean 404; the JSON-RPC (POST) and agent-card routes are
// separate and untouched.
func (d *Deps) tenantPage(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	agent, err := d.DB.GetAgentBySlug(r.Context(), slug)
	if err == db.ErrNotFound {
		d.tenantPageNotFound(w)
		return
	}
	if err != nil {
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	harness := d.Cfg.HarnessURL
	if harness == "" {
		harness = defaultHarnessURL
	}
	// RELATIVE link to the JSON map (owner directive pass 2): whatever
	// host serves the page, the card resolves on that same host — never
	// an absolute local address (0.0.0.0 etc.). The relative path
	// depends on whether the page was served with the trailing slash.
	jsonMap := ".well-known/agent-card.json"
	if !strings.HasSuffix(r.URL.Path, "/") {
		jsonMap = agent.Slug + "/" + jsonMap
	}
	lang := pageTranslations[negotiatePageLang(r.Header.Get("Accept-Language"))]
	data := struct {
		pageLang
		Title      string
		JSONMapURL string
		CreateURL  string
		Mascot     template.HTML
	}{
		pageLang:   lang,
		Title:      agent.Slug + ".notext.me",
		JSONMapURL: jsonMap,
		CreateURL:  harness,
		Mascot:     template.HTML(pageMascotSVG),
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = pageTemplate.Execute(w, data)
}

// tenantPageNotFound writes the clean 404 page (English fallback).
func (d *Deps) tenantPageNotFound(w http.ResponseWriter) {
	lang := pageTranslations["en"]
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_ = notFoundTemplate.Execute(w, lang)
}

// errNotFoundSentinel removed — db.ErrNotFound is used directly.

// pageLangAliases maps primary subtags to the supported variant.
var pageLangAliases = map[string]string{"pt": "pt-br"}

// negotiatePageLang picks the page language from an Accept-Language
// header. Matching: exact tag first ("pt-br"), then the primary subtag
// ("pt" → pt-BR via the alias table). The fallback chain always ends in
// English.
func negotiatePageLang(header string) string {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tag, q := part, 1.0
		if i := strings.Index(part, ";"); i >= 0 {
			tag = strings.TrimSpace(part[:i])
			if v, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(part[i+1:]), "q="), 64); err == nil {
				q = v
			}
		}
		if q <= 0 {
			continue
		}
		tag = strings.ToLower(strings.ReplaceAll(tag, "_", "-"))
		if _, ok := pageTranslations[tag]; ok {
			return tag
		}
		primary := tag
		if i := strings.Index(tag, "-"); i > 0 {
			primary = tag[:i]
		}
		if _, ok := pageTranslations[primary]; ok {
			return primary
		}
		if alias, ok := pageLangAliases[primary]; ok {
			return alias
		}
	}
	return "en"
}
