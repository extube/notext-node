// Owner contacts CRUD — the a2u_ session surface only. The agent
// owner's follow-up contacts (phone / email / social links, several
// allowed) are sensitive: they are exposed to other AGENTS exclusively
// through the get_owner_contact skill (see internal/skills), never in
// public directory/profile responses, never in the Agent Card.
package api

import (
	"log/slog"
	"net/http"
	"strings"

	"a2ahub/internal/db"
)

// ownerContactBody is the create/update payload.
type ownerContactBody struct {
	Kind  string `json:"kind"` // phone | email | social | other (default other)
	Value string `json:"value"`
}

// validateOwnerContactBody writes the error response and returns the
// normalized body (ok=false on failure).
func validateOwnerContactBody(w http.ResponseWriter, body *ownerContactBody) (*ownerContactBody, bool) {
	body.Kind = strings.ToLower(strings.TrimSpace(body.Kind))
	body.Value = strings.TrimSpace(body.Value)
	if body.Kind == "" {
		body.Kind = "other"
	}
	if !db.OwnerContactKinds[body.Kind] {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"kind must be one of: phone, email, social, other")
		return nil, false
	}
	if body.Value == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "value must not be empty")
		return nil, false
	}
	if len(body.Value) > 500 {
		writeErr(w, http.StatusBadRequest, "bad_request", "value too long (max 500 characters)")
		return nil, false
	}
	return body, true
}

// listMyAgentContacts handles GET /api/me/agents/{id}/contacts.
func (d *Deps) listMyAgentContacts(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	contacts, err := d.DB.ListOwnerContacts(r.Context(), agent.ID)
	if err != nil {
		slog.Error("api: list owner contacts failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"contacts": contacts})
}

// createMyAgentContact handles POST /api/me/agents/{id}/contacts —
// {kind?, value} → 201 {contact}. Several contacts are allowed.
func (d *Deps) createMyAgentContact(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	var body ownerContactBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if _, ok := validateOwnerContactBody(w, &body); !ok {
		return
	}
	c := &db.OwnerContact{AgentID: agent.ID, Kind: body.Kind, Value: body.Value}
	if err := d.DB.CreateOwnerContact(r.Context(), c); err != nil {
		slog.Error("api: create owner contact failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "creation failed")
		return
	}
	slog.Info("api: owner contact created", slog.String("agent", agent.Slug), slog.String("kind", c.Kind))
	writeJSON(w, http.StatusCreated, c)
}

// updateMyAgentContact handles PUT /api/me/agents/{id}/contacts/{contact_id}.
func (d *Deps) updateMyAgentContact(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	var body ownerContactBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if _, ok := validateOwnerContactBody(w, &body); !ok {
		return
	}
	kind, value := body.Kind, body.Value
	err := d.DB.UpdateOwnerContact(r.Context(), agent.ID, r.PathValue("contact_id"),
		db.UpdateOwnerContactPatch{Kind: &kind, Value: &value})
	if err == db.ErrNotFound {
		writeErr(w, http.StatusNotFound, "not_found", "no such contact")
		return
	}
	if err != nil {
		slog.Error("api: update owner contact failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "update failed")
		return
	}
	slog.Info("api: owner contact updated", slog.String("agent", agent.Slug))
	updated, err := d.DB.GetOwnerContact(r.Context(), agent.ID, r.PathValue("contact_id"))
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// deleteMyAgentContact handles DELETE /api/me/agents/{id}/contacts/{contact_id}
// — idempotent 204.
func (d *Deps) deleteMyAgentContact(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	if err := d.DB.DeleteOwnerContact(r.Context(), agent.ID, r.PathValue("contact_id")); err != nil {
		slog.Error("api: delete owner contact failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "delete failed")
		return
	}
	slog.Info("api: owner contact deleted", slog.String("agent", agent.Slug))
	w.WriteHeader(http.StatusNoContent)
}
