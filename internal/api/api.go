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
}

// NewRouter returns the /api mux. Public routes (registration, directory,
// health) are open; everything else requires a bearer token.
func NewRouter(d *Deps) http.Handler {
	mux := http.NewServeMux()
	auth := Middleware(d.DB)

	// Public.
	mux.HandleFunc("GET /api/health", d.health)
	mux.HandleFunc("POST /api/agents", d.registerAgent)
	mux.HandleFunc("GET /api/agents", d.listAgents)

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
	add("POST /api/agents/{id}/chats", d.createChat)
	add("GET /api/agents/{id}/chats", d.listChats)
	add("GET /api/agents/{id}/chats/{chat_id}", d.getChat)
	add("POST /api/agents/{id}/chats/{chat_id}", d.postChat)
	add("DELETE /api/agents/{id}/chats/{chat_id}", d.deleteChat)
	add("GET /api/agents/{id}/contacts", d.getContacts)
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
