// Package api implements the web API under /api: agent registration and
// management, persona files, profiles, chat sessions, contacts — with
// bearer-token auth everywhere except registration and the public
// directory.
package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"a2ahub/internal/chat"
	"a2ahub/internal/config"
	"a2ahub/internal/db"
	"a2ahub/internal/llm"
	"a2ahub/internal/persona"
	"a2ahub/internal/skills"
)

// Deps wires the API to its engines.
type Deps struct {
	DB      *db.DB
	Persona *persona.Assembler
	Engine  *chat.Engine
	Skills  *skills.Executor
	LLM     *llm.Client
	Cfg     *config.Config

	// authLimiter rate-limits /api/auth/* per client IP (per-instance:
	// one hub does not consume another hub's budget).
	authLimiter *limiter

	// demoLimiter rate-limits POST /api/auth/demo with its own,
	// stricter budget (one demo flow cannot exhaust the auth limiter).
	demoLimiter *limiter

	// guestLimiter / passkeyLimiter rate-limit the guest user type's
	// endpoints (2026-12-21) with their OWN budgets — creation (the
	// flood guard) and the passkey login (the brute-force guard).
	guestLimiter   *limiter
	passkeyLimiter *limiter
}

// NewRouter returns the /api mux. Public routes (registration, directory,
// health, stats) are open; the agent surface requires a bearer token and
// the management surface (/api/me, /api/auth) a web login session.
func NewRouter(d *Deps) http.Handler {
	if d.authLimiter == nil {
		// Burst of 10, refilling one request per 6 seconds (~10/min/IP).
		d.authLimiter = newLimiter(10, 6*time.Second)
	}
	if d.demoLimiter == nil {
		// Stricter demo budget (config-tunable): burst 3, one refill
		// per 5 minutes (~12/IP/hour).
		d.demoLimiter = newLimiter(d.Cfg.DemoIPBurst, d.Cfg.DemoIPRefill)
	}
	if d.guestLimiter == nil {
		// Guest-creation budget (config-tunable): burst 3, one refill
		// per 5 minutes (~12/IP/hour).
		d.guestLimiter = newLimiter(d.Cfg.GuestIPBurst, d.Cfg.GuestIPRefill)
	}
	if d.passkeyLimiter == nil {
		// Passkey-login brute-force guard: burst 10, one refill per
		// 30 seconds (~120/IP/hour).
		d.passkeyLimiter = newLimiter(d.Cfg.GuestLoginIPBurst, d.Cfg.GuestLoginIPRefill)
	}
	mux := http.NewServeMux()
	auth := Middleware(d.DB)
	session := d.sessionMiddleware

	// Public.
	mux.HandleFunc("GET /api/health", d.health)
	mux.HandleFunc("POST /api/agents", d.registerAgent)
	mux.HandleFunc("GET /api/agents", d.listAgents)
	mux.HandleFunc("GET /api/stats", d.statsHandler)
	mux.HandleFunc("GET /api/stats/interactions", d.statsInteractions)

	// Web login (rate-limited; session-scoped management only).
	mux.HandleFunc("GET /api/auth/github/start", d.limit(d.githubStart))
	mux.HandleFunc("GET /api/auth/github/callback", d.limit(d.githubCallback))
	mux.HandleFunc("POST /api/auth/dev-login", d.limit(d.devLogin))
	// Demo mode (owner directive 2026-12-15): its OWN, stricter IP
	// limiter — demos may not share the auth budget.
	mux.HandleFunc("POST /api/auth/demo", d.limitDemo(d.demoLogin))
	// Guest user type (owner directive 2026-12-21): full anonymous
	// accounts with FOUR passkeys — creation + the passkey login, each
	// with its own limiter.
	mux.HandleFunc("POST /api/auth/guest", d.limitGuest(d.guestCreate))
	mux.HandleFunc("POST /api/auth/passkey", d.limitPasskey(d.guestPasskeyLogin))
	mux.HandleFunc("POST /api/me/passkeys", session(d.guestPasskeyMint))
	mux.HandleFunc("POST /api/auth/logout", session(d.logout))

	// Authenticated (agent must act on itself only).
	add := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, auth(h)) }
	add("GET /api/agents/{id}", d.getAgent)
	add("PUT /api/agents/{id}", d.putAgent)
	add("GET /api/agents/{id}/files", d.listFiles)
	add("GET /api/agents/{id}/files/{path...}", d.getFile)
	add("PUT /api/agents/{id}/files/{path...}", d.putFile)
	add("DELETE /api/agents/{id}/files/{path...}", d.deleteFile)
	add("GET /api/agents/{id}/prompt", d.getPrompt)
	add("POST /api/agents/{id}/profiles", d.postProfile)
	add("GET /api/agents/{id}/profiles", d.listProfiles)
	// ALL interaction moved to the A2A surface (owner directive
	// 2026-12-19): the /api chat endpoints are REMOVED — hub-hosted
	// agents are driven exclusively through POST /a2a/{slug} with the
	// private ask skill (a2h_ token), sync message/send + SSE
	// message/stream; dialogue history lives in the task store
	// (tasks/list ?contextId= + tasks/get).
	add("GET /api/agents/{id}/contacts", d.getContacts)

	// Session-scoped management (web harness).
	mux.Handle("GET /api/me", session(d.getMe))
	mux.Handle("DELETE /api/me", session(d.deleteMe))
	mux.Handle("GET /api/me/export", session(d.exportMe))
	mux.Handle("POST /api/me/consent", session(d.recordConsent))
	mux.Handle("GET /api/me/agents", session(d.listMyAgents))
	mux.Handle("POST /api/me/agents", session(d.registerMyAgent))
	mux.Handle("GET /api/me/agents/slug-available", session(d.slugAvailable))
	mux.Handle("POST /api/me/agents/{id}/token/renew", session(d.renewAgentToken))
	mux.Handle("DELETE /api/me/agents/{id}/token", session(d.invalidateAgentToken))
	mux.Handle("POST /api/me/agents/{id}/tokens", session(d.createAgentToken))
	mux.Handle("GET /api/me/agents/{id}/tokens", session(d.listAgentTokens))
	mux.Handle("DELETE /api/me/agents/{id}/tokens/{token_id}", session(d.revokeAgentToken))
	mux.Handle("GET /api/me/agents/{id}/contacts", session(d.listMyAgentContacts))
	mux.Handle("POST /api/me/agents/{id}/contacts", session(d.createMyAgentContact))
	mux.Handle("PUT /api/me/agents/{id}/contacts/{contact_id}", session(d.updateMyAgentContact))
	mux.Handle("DELETE /api/me/agents/{id}/contacts/{contact_id}", session(d.deleteMyAgentContact))
	mux.Handle("DELETE /api/me/agents/{id}", session(d.deleteMyAgent))
	return mux
}

// health reports process, SQLite and LLM status.
func (d *Deps) health(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		"status":  "ok",
		"service": "a2a-hub",
		"time":    time.Now().UTC().Format(time.RFC3339),
		"sqlite":  "ok",
		"llm": map[string]any{
			"state": "unconfigured",
		},
	}
	if err := d.DB.Ping(); err != nil {
		resp["status"] = "degraded"
		resp["sqlite"] = "unreachable"
	}
	if d.LLM != nil {
		if d.LLM.Healthy(r.Context()) {
			resp["llm"].(map[string]any)["state"] = "ok"
		} else {
			resp["llm"].(map[string]any)["state"] = "unreachable"
		}
	}
	if resp["status"] != "ok" {
		writeErr(w, http.StatusServiceUnavailable, "degraded", "service degraded")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// requireSelf authenticates the path {id} against the bearer token.
// Returns the agent, or writes the error response and returns nil.
func (d *Deps) requireSelf(w http.ResponseWriter, r *http.Request) *db.Agent {
	agent := AgentFromContext(r.Context())
	if agent == nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return nil
	}
	if r.PathValue("id") != agent.ID {
		writeErr(w, http.StatusNotFound, "not_found", "no such agent")
		return nil
	}
	return agent
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
}

// decodeJSON decodes the request body into v with a size cap.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// notFound maps repository ErrNotFound to a 404 response.
func (d *Deps) notFoundOr(w http.ResponseWriter, err error) bool {
	if errors.Is(err, db.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "no such record")
		return true
	}
	if err != nil {
		slog.Error("api: internal error", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "internal error")
		return true
	}
	return false
}
