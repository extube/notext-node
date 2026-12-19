// Package a2a implements A2A v1.0 agent interactions: tenant routing
// under /a2a/{slug}, per-tenant Agent Cards, and the JSON-RPC 2.0
// dispatcher (message/send, tasks/get, tasks/list).
//
// Open messaging: every agent can talk to every agent — no rooms, no
// gating. No streaming/push in iteration 1.
package a2a

import (
	"encoding/json"
	"net/http"
	"strings"

	"a2ahub/internal/chat"
	"a2ahub/internal/config"
	"a2ahub/internal/db"
	"a2ahub/internal/llm"
	"a2ahub/internal/persona"
	"a2ahub/internal/skills"
)

// Deps wires the A2A endpoint to its engines.
type Deps struct {
	Cfg     *config.Config
	DB      *db.DB
	Persona *persona.Assembler
	Engine  *chat.Engine
	Skills  *skills.Executor
	LLM     *llm.Client
}

// ServeHubCard handles GET /.well-known/agent-card.json (the hub card).
func (d *Deps) ServeHubCard(w http.ResponseWriter, r *http.Request) {
	writeCard(w, d.hubCard())
}

// NewRouter returns the A2A mux (mount under /a2a with the prefix
// stripped; the hub card is served separately at /.well-known).
func NewRouter(d *Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", d.hubRoot) // mounted under /a2a/ (stripped)
	mux.HandleFunc("GET /{slug}/.well-known/agent-card.json", d.tenantCard)
	mux.HandleFunc("GET /{slug}/{$}", d.tenantPage) // the human-facing page
	// No-slash route serves the same page (owner directive pass 2; the
	// 405 of pass 1 is superseded).
	mux.HandleFunc("GET /{slug}", d.tenantPage)
	mux.HandleFunc("POST /{slug}", d.handleRPC)
	mux.HandleFunc("POST /{$}", d.handleRPCNoSlug)
	return mux
}

// hubRoot answers bare GET /a2a with the hub card.
func (d *Deps) hubRoot(w http.ResponseWriter, r *http.Request) {
	writeCard(w, d.hubCard())
}

// handleRPCNoSlug resolves the tenant from the body or the Host header.
func (d *Deps) handleRPCNoSlug(w http.ResponseWriter, r *http.Request) {
	d.dispatch(w, r, tenantFromRequest(r))
}

// handleRPC resolves the tenant from the path slug.
func (d *Deps) handleRPC(w http.ResponseWriter, r *http.Request) {
	d.dispatch(w, r, r.PathValue("slug"))
}

// tenantFromRequest extracts a tenant slug from the request body
// ("tenant" field in params) or the Host header (<slug>.example.com).
func tenantFromRequest(r *http.Request) string {
	// Host subdomain: first label when it is not an IP/localhost.
	host := r.Host
	if i := strings.Index(host, ":"); i >= 0 {
		host = host[:i]
	}
	labels := strings.Split(host, ".")
	if len(labels) > 1 || (len(labels) == 1 && host != "localhost") {
		candidate := strings.ToLower(labels[0])
		if candidate != "" && candidate != "www" && !isNumeric(candidate) {
			return candidate
		}
	}
	return ""
}

func isNumeric(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) > 0
}

// --- JSON-RPC types ---

// Request is an inbound JSON-RPC 2.0 request.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// Error is the error member of a JSON-RPC response.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`

	// Status is the HTTP status the error is served with (0 = 200).
	// It is set by the internal constructors and never serialized.
	Status int `json:"-"`
}

// Response is an outbound JSON-RPC 2.0 response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// JSON-RPC 2.0 and A2A error codes.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
	codeTaskNotFound   = -32001
	codeAgentSuspended = -32002
	codeAgentNotFound  = -32003
	// codeUnauthorized / codeForbidden accompany the HTTP 401/403 of
	// the a2h_-gated surface (GetExtendedAgentCard, the private ask
	// skill) — 2026-12-19.
	codeUnauthorized = -32004
	codeForbidden    = -32005
)

// Part is one A2A message/artifact part (text or data).
type Part struct {
	Kind string `json:"kind"` // "text" | "data"
	Text string `json:"text,omitempty"`
	Data any    `json:"data,omitempty"`
}

// Text extracts the concatenated text of text parts.
func (p Part) textParts() string { return p.Text }

// Message is an A2A v1.0 message.
type Message struct {
	Role      string         `json:"role"`
	Parts     []Part         `json:"parts"`
	TaskID    string         `json:"taskId,omitempty"`
	ContextID string         `json:"contextId,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// Text returns the joined text of all text parts.
func (m *Message) Text() string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Kind == "text" {
			b.WriteString(p.textParts())
		}
	}
	return b.String()
}

// TaskStatus is the status object of an A2A task.
type TaskStatus struct {
	State     string `json:"state"`
	Timestamp string `json:"timestamp,omitempty"`
	Message   string `json:"message,omitempty"`
}

// Artifact is one artifact attached to a task.
type Artifact struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parts       []Part `json:"parts"`
}

// Task is the A2A task object returned by the endpoint.
type Task struct {
	ID        string     `json:"id"`
	ContextID string     `json:"contextId"`
	Status    TaskStatus `json:"status"`
	// SkillID is the tenant-side provenance (db.Task.SkillID: 'ask' /
	// 'about' / 'get_bonds' / …; '' for plain persona messages). The
	// harness filters its dialogue list to the private ask skill — every
	// inbound skill call is a task too, and without the field the
	// machine traffic would surface as phantom dialogues.
	SkillID   string     `json:"skillId,omitempty"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
	History   []Message  `json:"history,omitempty"`
}

// writeJSON encodes body as JSON.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
}

func writeCard(w http.ResponseWriter, card *Card) { writeJSON(w, http.StatusOK, card) }

// jsonRPCError writes a JSON-RPC error response with HTTP 200.
func jsonRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string, data any) {
	jsonRPCErrorStatus(w, id, code, msg, data, http.StatusOK)
}

// jsonRPCErrorStatus writes a JSON-RPC error response with an explicit
// HTTP status — the auth gate (GetExtendedAgentCard / the private ask
// skill) returns 401/403 per the owner directive 2026-12-19, while the
// body stays a valid JSON-RPC error object.
func jsonRPCErrorStatus(w http.ResponseWriter, id json.RawMessage, code int, msg string, data any, status int) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeJSON(w, status, Response{JSONRPC: "2.0", ID: id, Error: &Error{Code: code, Message: msg, Data: data}})
}

// jsonRPCResult writes a JSON-RPC success response with HTTP 200.
func jsonRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeJSON(w, http.StatusOK, Response{JSONRPC: "2.0", ID: id, Result: result})
}

// httpError writes a plain JSON HTTP error (used for routing failures).
func httpError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
