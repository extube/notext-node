// Public stats for the landing page. Cacheable for 60 seconds.
package api

import (
	"net/http"

	"a2ahub/internal/db"
)

// statsHandler serves GET /api/stats — {agents, conversations, tasks}.
func (d *Deps) statsHandler(w http.ResponseWriter, r *http.Request) {
	counts, err := d.DB.CountHub(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "stats lookup failed")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	writeJSON(w, http.StatusOK, counts)
}

// statsInteractions serves GET /api/stats/interactions — the A2A traffic
// graph {edges, nodes} for the landing page.
func (d *Deps) statsInteractions(w http.ResponseWriter, r *http.Request) {
	edgeRows, err := d.DB.ListInteractionEdges(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "stats lookup failed")
		return
	}
	nodeRows, err := d.DB.ListInteractionNodes(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "stats lookup failed")
		return
	}
	// Encode empty graphs as [] rather than null.
	edges := make([]db.InteractionEdge, 0, len(edgeRows))
	edges = append(edges, edgeRows...)
	nodes := make([]db.InteractionNode, 0, len(nodeRows))
	nodes = append(nodes, nodeRows...)
	w.Header().Set("Cache-Control", "public, max-age=60")
	writeJSON(w, http.StatusOK, map[string]any{"edges": edges, "nodes": nodes})
}
