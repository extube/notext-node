package api

import (
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
	"a2ahub/internal/templates"
)

// slugRE is the allowed shape of an agent slug (also the subdomain label).
var slugRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// reservedSlugs cannot be registered.
var reservedSlugs = map[string]bool{
	"www": true, "api": true, "a2a": true, "hub": true, "admin": true,
	"swagger-api": true, "mail": true, "ns1": true, "ns2": true,
}

// registerAgent handles POST /api/agents (open registration).
// 201 {id, slug, token} — the token is returned once, only its hash is
// stored. 409 on slug conflicts.
func (d *Deps) registerAgent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slug            string `json:"slug"`
		Name            string `json:"name"`
		Description     string `json:"description"`
		BackendURL      string `json:"backend_url"`
		PrimaryLanguage string `json:"primary_language"`
		URLMode         string `json:"url_mode"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	body.Slug = strings.TrimSpace(body.Slug)
	if !slugRE.MatchString(body.Slug) {
		writeErr(w, http.StatusBadRequest, "invalid_slug",
			"slug must match ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
		return
	}
	if reservedSlugs[body.Slug] {
		writeErr(w, http.StatusConflict, "reserved_slug", "slug is reserved: "+body.Slug)
		return
	}
	if body.Name == "" {
		body.Name = body.Slug
	}
	if body.PrimaryLanguage == "" {
		body.PrimaryLanguage = "en"
	}
	if body.URLMode == "" {
		body.URLMode = "path"
	}
	if body.URLMode != "path" && body.URLMode != "subdomain" {
		writeErr(w, http.StatusBadRequest, "bad_request", "url_mode must be 'path' or 'subdomain'")
		return
	}

	token, err := GenerateToken()
	if err != nil {
		slog.Error("api: token generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token generation failed")
		return
	}

	a := &db.Agent{
		ID:              db.NewUUID(),
		Slug:            body.Slug,
		Name:            body.Name,
		Description:     body.Description,
		BackendURL:      body.BackendURL,
		TokenHash:       HashToken(token),
		PrimaryLanguage: body.PrimaryLanguage,
		Status:          "active",
		URLMode:         body.URLMode,
	}
	// Bootstrap persona files and the always-present hub skills.
	var seeds []db.AgentFile
	for _, s := range templates.Bootstrap(a.Name, a.Slug, a.Description) {
		seeds = append(seeds, db.AgentFile{
			AgentID:  a.ID,
			Path:     s.Path,
			Kind:     s.Kind,
			Language: s.Language,
			Content:  s.Content,
			SHA256:   sha256Hex(s.Content),
		})
	}
	if err := d.DB.RegisterAgent(a, skills.HubSkillSeeds(), seeds); err != nil {
		if err == db.ErrConflict {
			writeErr(w, http.StatusConflict, "conflict", "slug already taken: "+a.Slug)
			return
		}
		slog.Error("api: register failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "registration failed")
		return
	}
	slog.Info("api: agent registered", slog.String("slug", a.Slug), slog.String("id", a.ID))
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":    a.ID,
		"slug":  a.Slug,
		"token": token,
	})
}

// listAgents handles GET /api/agents — the public directory summary.
func (d *Deps) listAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := d.DB.ListAgents(r.Context())
	if d.notFoundOr(w, err) {
		return
	}
	type summary struct {
		ID          string `json:"id"`
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Status      string `json:"status"`
		CreatedAt   string `json:"created_at"`
	}
	out := make([]summary, 0, len(agents))
	for _, a := range agents {
		out = append(out, summary{
			ID: a.ID, Slug: a.Slug, Name: a.Name,
			Description: a.Description, Status: a.Status,
			CreatedAt: a.CreatedAt.Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

// getAgent handles GET /api/agents/{id}.
func (d *Deps) getAgent(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	writeJSON(w, http.StatusOK, agent)
}

// putAgent handles PUT /api/agents/{id} — name, description, backend_url,
// primary_language, url_mode.
func (d *Deps) putAgent(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	var body struct {
		Name            *string `json:"name"`
		Description     *string `json:"description"`
		BackendURL      *string `json:"backend_url"`
		PrimaryLanguage *string `json:"primary_language"`
		URLMode         *string `json:"url_mode"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.URLMode != nil && *body.URLMode != "path" && *body.URLMode != "subdomain" {
		writeErr(w, http.StatusBadRequest, "bad_request", "url_mode must be 'path' or 'subdomain'")
		return
	}
	if body.Name != nil && *body.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name must not be empty")
		return
	}
	patch := db.UpdateAgentPatch{
		Name:            body.Name,
		Description:     body.Description,
		BackendURL:      body.BackendURL,
		PrimaryLanguage: body.PrimaryLanguage,
		URLMode:         body.URLMode,
	}
	if err := d.DB.UpdateAgent(r.Context(), agent.ID, patch); d.notFoundOr(w, err) {
		return
	}
	updated, err := d.DB.GetAgentByID(r.Context(), agent.ID)
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, updated)
}
