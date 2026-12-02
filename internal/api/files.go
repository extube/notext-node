package api

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"a2ahub/internal/chat"
	"a2ahub/internal/db"
)

// fileRE is the allowed persona file path shape.
var fileRE = regexp.MustCompile(`^[A-Za-z0-9/_.-]+\.md$`)

// validFileKind is the set of file kinds.
var validFileKind = map[string]bool{
	"identity": true, "soul": true, "skill": true, "system": true, "custom": true,
}

// validFilePath checks shape and path-traversal safety.
func validFilePath(p string) bool {
	if !fileRE.MatchString(p) || strings.Contains(p, "..") || strings.Contains(p, "//") {
		return false
	}
	return true
}

// sha256Hex hashes content to its hex sha256.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// listFiles handles GET /api/agents/{id}/files — metadata list.
func (d *Deps) listFiles(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	metas, err := d.DB.ListAgentFiles(r.Context(), agent.ID)
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": metas})
}

// getFile handles GET /api/agents/{id}/files/{path}.
func (d *Deps) getFile(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	path := r.PathValue("path")
	if !validFilePath(path) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid file path")
		return
	}
	f, err := d.DB.GetAgentFile(r.Context(), agent.ID, path)
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// putFile handles PUT /api/agents/{id}/files/{path} — create or replace.
func (d *Deps) putFile(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	path := r.PathValue("path")
	if !validFilePath(path) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid file path (must match ^[A-Za-z0-9/_.-]+\\.md$)")
		return
	}
	var body struct {
		Content  string `json:"content"`
		Kind     string `json:"kind"`
		Language string `json:"language"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Kind == "" {
		body.Kind = "custom"
	}
	if !validFileKind[body.Kind] {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"kind must be one of identity|soul|skill|system|custom")
		return
	}
	if body.Language == "" && strings.HasPrefix(path, "prompts/system-") {
		body.Language = strings.TrimSuffix(strings.TrimPrefix(path, "prompts/system-"), ".md")
	}
	if strings.TrimSpace(body.Content) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "content must not be empty")
		return
	}
	f := &db.AgentFile{
		AgentID:  agent.ID,
		Path:     path,
		Kind:     body.Kind,
		Language: body.Language,
		Content:  body.Content,
		SHA256:   sha256Hex(body.Content),
	}
	if err := d.DB.UpsertAgentFile(r.Context(), f); err != nil {
		slog.Error("api: file upsert failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "file upsert failed")
		return
	}
	saved, err := d.DB.GetAgentFile(r.Context(), agent.ID, path)
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

// deleteFile handles DELETE /api/agents/{id}/files/{path} — custom kind
// only; persona files (identity/soul/skill/system) are protected.
func (d *Deps) deleteFile(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	path := r.PathValue("path")
	if !validFilePath(path) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid file path")
		return
	}
	f, err := d.DB.GetAgentFile(r.Context(), agent.ID, path)
	if d.notFoundOr(w, err) {
		return
	}
	if f.Kind != "custom" {
		writeErr(w, http.StatusBadRequest, "protected",
			"only files of kind 'custom' can be deleted")
		return
	}
	if err := d.DB.DeleteAgentFile(r.Context(), agent.ID, path); d.notFoundOr(w, err) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getPrompt handles GET /api/agents/{id}/prompt?lang= — the assembled
// system prompt preview.
func (d *Deps) getPrompt(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	prompt, err := d.Persona.Assemble(r.Context(), agent, r.URL.Query().Get("lang"))
	if err != nil {
		slog.Error("api: prompt assembly failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "prompt assembly failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agent_id": agent.ID,
		"lang":     effectiveLang(agent, r),
		"prompt":   prompt,
		"tokens":   chat.TokenEstimate(prompt),
	})
}

func effectiveLang(agent *db.Agent, r *http.Request) string {
	if lang := r.URL.Query().Get("lang"); lang != "" {
		return lang
	}
	return agent.PrimaryLanguage
}
