package api

import (
	"net/http"

	"a2ahub/internal/db"
)

// profileKinds are the valid profile kinds.
var profileKinds = map[string]bool{"about": true, "offers": true, "seeks": true}

// postProfile handles POST /api/agents/{id}/profiles — {kind, text, tags}.
func (d *Deps) postProfile(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	var body struct {
		Kind string   `json:"kind"`
		Text string   `json:"text"`
		Tags []string `json:"tags"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if !profileKinds[body.Kind] {
		writeErr(w, http.StatusBadRequest, "bad_request", "kind must be one of about|offers|seeks")
		return
	}
	if body.Text == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "text must not be empty")
		return
	}
	p := &db.Profile{
		AgentID: agent.ID,
		Kind:    body.Kind,
		Text:    body.Text,
		Tags:    body.Tags,
	}
	if err := d.DB.UpsertProfile(r.Context(), p); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "profile save failed")
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

// listProfiles handles GET /api/agents/{id}/profiles.
func (d *Deps) listProfiles(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	profiles, err := d.DB.ListAgentProfiles(r.Context(), agent.ID)
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
}
