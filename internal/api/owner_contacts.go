// Owner contacts CRUD — the a2u_ session surface only. The agent
// owner's follow-up contacts (phone / email / social links, several
// allowed) are sensitive: they are exposed to other AGENTS exclusively
// through the get_owner_contact skill (see internal/skills), never in
// public directory/profile responses, never in the Agent Card.
package api

import (
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"a2ahub/internal/db"
)

// ownerContactBody is the create/update payload.
type ownerContactBody struct {
	Kind  string `json:"kind"` // phone | email | social | other (default other)
	Value string `json:"value"`
}

// ownerContactMaxLen is the value cap for an OWNER contact (the owner
// directive 2026-12-18: tightened from 500 to 48).
const ownerContactMaxLen = 48

// socialHostSuffixes mirrors the web client's pinned §25.2 list — a
// URL-shaped value whose host ends with one of these infers `social`.
var socialHostSuffixes = []string{
	"t.me", "telegram.me", "x.com", "twitter.com", "instagram.com",
	"facebook.com", "tiktok.com", "youtube.com", "reddit.com", "linkedin.com",
	"vk.com", "github.com", "discord.com", "discord.gg", "wa.me",
	"whatsapp.com", "threads.net",
}

var (
	ownerMailtoRe   = regexp.MustCompile(`^mailto:`)
	ownerEmailRe    = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	ownerPhoneRe    = regexp.MustCompile(`^\(?[+\d][\d\s().-]*$`)
	ownerURLRe      = regexp.MustCompile(`^(https?://|www\.)`)
	ownerBareHostRe = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+([/?#]|$)`)
)

// inferOwnerContactKind mirrors the web client's pinned §25.2 inference
// (FIRST MATCH WINS): mailto:/email shape → email; the phone shape with
// at least one digit → phone; a URL whose host ends with a pinned social
// suffix → social; everything else → other. The SERVER decision keeps the
// two surfaces in lockstep (the owner directive 2026-12-18: PHONE contacts
// are disabled — rejected with 400 on every write path).
func inferOwnerContactKind(value string) string {
	if ownerMailtoRe.MatchString(value) || ownerEmailRe.MatchString(value) {
		return "email"
	}
	if ownerPhoneRe.MatchString(value) && strings.ContainsAny(value, "0123456789") {
		return "phone"
	}
	if ownerURLRe.MatchString(value) || ownerBareHostRe.MatchString(value) {
		host := ownerURLRe.ReplaceAllString(value, "")
		host = strings.SplitN(strings.SplitN(host, "/", 2)[0], "?", 2)[0]
		host = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(strings.SplitN(host, "#", 2)[0], "/"), ""))
		for _, suffix := range socialHostSuffixes {
			if strings.HasSuffix(host, suffix) {
				return "social"
			}
		}
	}
	return "other"
}

// rejectPhoneOwnerContact writes the 400 when the value infers as a phone
// number (the owner directive 2026-12-18: phone contacts are disabled).
func rejectPhoneOwnerContact(w http.ResponseWriter, kind string) bool {
	if kind != "phone" {
		return false
	}
	writeErr(w, http.StatusBadRequest, "bad_request",
		"phone contacts are not accepted — use email, a social link or another kind")
	return true
}

// validateOwnerContactBody writes the error response and returns the
// normalized body (ok=false on failure).
func validateOwnerContactBody(w http.ResponseWriter, body *ownerContactBody) (*ownerContactBody, bool) {
	body.Kind = strings.ToLower(strings.TrimSpace(body.Kind))
	body.Value = strings.TrimSpace(body.Value)
	if body.Kind == "" {
		body.Kind = "other"
	}
	if !db.OwnerContactKinds[body.Kind] || body.Kind == "phone" {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"kind must be one of: email, social, other") // phone kind disabled (owner 2026-12-18)
		return nil, false
	}
	if body.Value == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "value must not be empty")
		return nil, false
	}
	if len(body.Value) > ownerContactMaxLen {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"value too long (max 48 characters)")
		return nil, false
	}
	if rejectPhoneOwnerContact(w, inferOwnerContactKind(body.Value)) {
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
