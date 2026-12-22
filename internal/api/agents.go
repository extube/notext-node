package api

import (
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// slugRE is the allowed shape of an agent slug (also the subdomain label).
var slugRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// reservedSlugs is hardcoded in internal/api/reserved_slugs.go
// (reserved + censored lists, base64-encoded in source) and checked by
// slugBlockReason — see Deps.rejectBadSlug for the single validation
// funnel.

// registerAgent handles POST /api/agents (open registration).
// 201 {id, slug, token} — the token is returned once, only its hash is
// stored. 409 on slug conflicts (taken, reserved, or cooling down).
func (d *Deps) registerAgent(w http.ResponseWriter, r *http.Request) {
	var body registerBody
	if !decodeJSON(w, r, &body) {
		return
	}
	body.Slug = strings.TrimSpace(body.Slug)
	if !d.rejectBadSlug(w, r, body.Slug) {
		return
	}
	if !d.rejectBadRegistrationContacts(w, &body.Contacts) {
		return
	}
	a, token, ok := d.buildAgent(w, r, &body)
	if !ok {
		return
	}
	if err := d.DB.RegisterAgent(a, skills.HubSkillSeeds(), bootstrapFiles(a)); err != nil {
		if err == db.ErrConflict {
			writeErr(w, http.StatusConflict, "conflict", "slug already taken: "+a.Slug)
			return
		}
		slog.Error("api: register failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "registration failed")
		return
	}
	if len(body.Contacts) > 0 {
		if err := d.createRegistrationContacts(r.Context(), a.ID, body.Contacts); err != nil {
			slog.Error("api: registration contacts failed", slog.Any("err", err))
			writeErr(w, http.StatusInternalServerError, "internal", "registration failed")
			return
		}
	}
	slog.Info("api: agent registered", slog.String("slug", a.Slug), slog.String("id", a.ID),
		slog.Int("contacts", len(body.Contacts)))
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
