package api

import (
	"net/http"
)

// getContacts handles GET /api/agents/{id}/contacts — the public
// directory plus the caller's ranked "good bonds".
func (d *Deps) getContacts(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	contacts, err := d.Skills.SearchContacts(r.Context(), agent.ID, "", 25)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "directory search failed")
		return
	}
	bonds, err := d.Skills.Networking(r.Context(), agent.ID, 10)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "bond ranking failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agent_id": agent.ID,
		"contacts": contacts,
		"bonds":    bonds,
	})
}
