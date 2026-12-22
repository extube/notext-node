// Session-scoped management endpoints: /api/me and /api/me/agents —
// the web harness surface. Every handler here requires a web login
// session (a2u_ token via cookie or bearer), never an a2h_ agent token.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
	"a2ahub/internal/templates"
)

// userSummary is the public shape of the logged-in person. kind lets
// the front-end branch demo UI states ('github' | 'demo'). The
// consent fields (task 248, compliance P0) let clients re-prompt when
// the policy version changes — null until a consent payload arrived.
type userSummary struct {
	ID                   string  `json:"id"`
	Login                string  `json:"login"`
	Name                 string  `json:"name"`
	AvatarURL            string  `json:"avatar_url"`
	Kind                 string  `json:"kind"`
	ConsentAt            *string `json:"consent_at"`
	ConsentPolicyVersion *string `json:"consent_policy_version"`
}

func summarizeUser(u *db.User) userSummary {
	s := userSummary{ID: u.ID, Login: u.Login, Name: u.Name, AvatarURL: u.AvatarURL, Kind: u.Kind}
	if u.ConsentAt != nil {
		v := u.ConsentAt.UTC().Format(time.RFC3339)
		s.ConsentAt = &v
		s.ConsentPolicyVersion = &u.ConsentPolicyVersion
	}
	return s
}

// agentSummary is the directory-style agent entry with the canonical
// public interaction URL.
type agentSummary struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
	PublicURL   string `json:"public_url"`
	CreatedAt   string `json:"created_at"`
}

func summarize(a *db.Agent, publicURL string) agentSummary {
	return agentSummary{
		ID: a.ID, Slug: a.Slug, Name: a.Name, Description: a.Description,
		Status: a.Status, PublicURL: publicURL,
		CreatedAt: a.CreatedAt.Format(time.RFC3339),
	}
}

// requireUser authenticates the session and returns the user, or writes
// the error response and returns nil.
func (d *Deps) requireUser(w http.ResponseWriter, r *http.Request) *db.User {
	user := UserFromContext(r.Context())
	if user == nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "login required")
		return nil
	}
	return user
}

// rejectDemo denies a management operation to a demo session
// (owner directive 2026-12-15): demos own exactly one hidden sandbox
// agent and chat with it — every management surface is 403. Returns
// true (and writes the response) when the user IS a demo.
func (d *Deps) rejectDemo(w http.ResponseWriter, user *db.User) bool {
	if user != nil && user.Kind == db.UserKindDemo {
		writeErr(w, http.StatusForbidden, "forbidden",
			"demo accounts cannot manage agents — sign in with GitHub for a real account")
		return true
	}
	return false
}

// ownedAgent loads the path {id} agent and checks it belongs to the
// session user. 404 on mismatch — ownership is not leaked. Demo
// sessions are rejected here (403): every handler that resolves an
// owned agent is a management surface (owner directive 2026-12-15 —
// demos only chat with their sandbox agent's own a2h_ token).
func (d *Deps) ownedAgent(w http.ResponseWriter, r *http.Request) *db.Agent {
	user := d.requireUser(w, r)
	if user == nil {
		return nil
	}
	if d.rejectDemo(w, user) {
		return nil
	}
	agent, err := d.DB.GetAgentByID(r.Context(), r.PathValue("id"))
	if err != nil || agent.OwnerUserID != user.ID {
		writeErr(w, http.StatusNotFound, "not_found", "no such agent")
		return nil
	}
	return agent
}

// deleteMe handles DELETE /api/me {confirm:"delete-account"} (task 249,
// compliance P0 — 152-FZ consent withdrawal / GDPR erasure): every
// owned agent goes through the EXISTING DeleteAgent cascade (the single
// source of truth — slugs move through deleted_slugs), then the
// sessions + usage rows + the users row. 204; subsequent authenticated
// calls 401. 400 without the exact confirm body (accidental triggers).
// Works for both kinds: 'github' and 'demo' (demos deleted outright).
func (d *Deps) deleteMe(w http.ResponseWriter, r *http.Request) {
	user := d.requireUser(w, r)
	if user == nil {
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Confirm != "delete-account" {
		writeErr(w, http.StatusBadRequest, "bad_request",
			`the body must be {"confirm":"delete-account"} — this deletion is irreversible`)
		return
	}
	if err := d.DB.DeleteUserAccount(r.Context(), user.ID); err != nil {
		if err == db.ErrNotFound {
			writeErr(w, http.StatusNotFound, "not_found", "no such account")
			return
		}
		slog.Error("api: account delete failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "delete failed")
		return
	}
	// The response cookie is cleared too — the browser forgets the dead
	// session immediately.
	d.clearSessionCookie(w)
	slog.Info("api: account deleted", slog.String("user_id", user.ID), slog.String("kind", user.Kind))
	w.WriteHeader(http.StatusNoContent)
}

// exportMe handles GET /api/me/export (task 249, compliance P0 — GDPR
// portability): a JSON attachment with the account's OWN data only
// (agents, persona files, profiles, contacts, chats incl. messages,
// tasks); tokens appear as ids + created_at ONLY — no hashes, no
// plaintext, and never anyone else's data.
func (d *Deps) exportMe(w http.ResponseWriter, r *http.Request) {
	user := d.requireUser(w, r)
	if user == nil {
		return
	}
	acc, agents, err := d.DB.ExportUserAccount(r.Context(), user.ID)
	if err != nil {
		if err == db.ErrNotFound {
			writeErr(w, http.StatusNotFound, "not_found", "no such account")
			return
		}
		slog.Error("api: export failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "export failed")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="notext-export.json"`)
	writeJSON(w, http.StatusOK, map[string]any{"account": acc, "agents": agents})
}

// recordConsent handles POST /api/me/consent {policy_version} (task 248,// compliance P0): records/refreshes the session user's entry consent and
// answers the FRESH user summary (the consent fields included). 400 on
// a missing/empty/oversized version.
func (d *Deps) recordConsent(w http.ResponseWriter, r *http.Request) {
	user := d.requireUser(w, r)
	if user == nil {
		return
	}
	var body struct {
		PolicyVersion string `json:"policy_version"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	version := strings.TrimSpace(body.PolicyVersion)
	if !consentVersionRe.MatchString(version) {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"policy_version is required (1-64 chars [0-9A-Za-z._-])")
		return
	}
	if err := d.DB.SetConsent(r.Context(), user.ID, version); err != nil {
		slog.Error("api: consent persist failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "consent persist failed")
		return
	}
	fresh, err := d.DB.GetUserByID(r.Context(), user.ID)
	if err != nil {
		slog.Error("api: consent reload failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "consent reload failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": summarizeUser(fresh)})
}

// getMe handles GET /api/me — the session user and their agents.
func (d *Deps) getMe(w http.ResponseWriter, r *http.Request) {
	user := d.requireUser(w, r)
	if user == nil {
		return
	}
	agents, err := d.DB.ListAgentsByOwner(r.Context(), user.ID)
	if err != nil {
		slog.Error("api: list agents by owner failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return
	}
	out := make([]agentSummary, 0, len(agents))
	for i := range agents {
		out = append(out, summarize(&agents[i], d.Cfg.InteractionURL(agents[i].Slug)))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":   summarizeUser(user),
		"agents": out,
		// §QUOTA: the TODAY usage + the daily budget — the chat
		// header's burned-limit progress bar. nil when the quota is
		// disabled (the front-end hides the bar). Per-agent meter
		// (2026-12-15): the sum over the user's owned agents; a demo
		// reads their sandbox agent's 20% budget.
		"usage": d.todayUsage(r.Context(), user),
	})
}

// todayUsage builds the quota usage block of GET /api/me (nil when the
// quota is disabled or the meter read fails — best-effort, the payload
// never blocks). Per-agent meter (2026-12-15): the tokens are summed
// over the user's owned agents; the budget is the demo budget when
// the user is a demo.
func (d *Deps) todayUsage(ctx context.Context, user *db.User) map[string]any {
	demo := user.Kind == db.UserKindDemo
	limit := d.Cfg.QuotaDailyNano
	if demo {
		limit = d.Cfg.DemoQuotaDailyNano
	}
	if limit <= 0 {
		return nil
	}
	agents, err := d.DB.ListAgentIDsByOwner(ctx, user.ID)
	if err != nil {
		slog.Warn("api: today usage read failed", slog.Any("err", err))
		return nil
	}
	var prompt, completion int64
	for _, agentID := range agents {
		usage, err := d.DB.DayAgentUsage(ctx, agentID, time.Now())
		if err != nil {
			slog.Warn("api: today usage read failed", slog.Any("err", err))
			return nil
		}
		prompt += usage.PromptTokens
		completion += usage.CompletionTokens
	}
	return map[string]any{
		"prompt_tokens":     prompt,
		"completion_tokens": completion,
		"cost_nano":         db.UsageCostNano(prompt, completion, d.Cfg.PriceInputNano, d.Cfg.PriceOutputNano),
		"limit_nano":        limit,
	}
}

// listMyAgents handles GET /api/me/agents — the session user's agents only.
func (d *Deps) listMyAgents(w http.ResponseWriter, r *http.Request) {
	user := d.requireUser(w, r)
	if user == nil {
		return
	}
	agents, err := d.DB.ListAgentsByOwner(r.Context(), user.ID)
	if err != nil {
		slog.Error("api: list agents by owner failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return
	}
	out := make([]agentSummary, 0, len(agents))
	for i := range agents {
		out = append(out, summarize(&agents[i], d.Cfg.InteractionURL(agents[i].Slug)))
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

// registerBody is the shared registration payload (open + owned).
type registerBody struct {
	Slug            string `json:"slug"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	BackendURL      string `json:"backend_url"`
	PrimaryLanguage string `json:"primary_language"`
	URLMode         string `json:"url_mode"`
	// Contacts (pass 3): OPTIONAL owner contact(s) created for the new
	// agent at registration time — same rows as the follow-up CRUD
	// (owner_contacts table), so GET/PUT/DELETE
	// /api/me/agents/{id}/contacts operate on them afterwards. Absent
	// or empty behaves exactly as before (zero behavior change for
	// current clients). Never echoed back in the response.
	Contacts []ownerContactBody `json:"contacts"`
}

// MaxRegistrationContacts caps the optional contacts array of a
// registration (protects the open endpoint from abuse).
const MaxRegistrationContacts = 10

// rejectBadRegistrationContacts validates the optional contacts array
// of a registration in place (kind normalized) and writes a 400
// bad_request naming the offending index on failure. Invalid entries
// reject the WHOLE registration — nothing is silently dropped. Absence
// or an empty array is valid.
func (d *Deps) rejectBadRegistrationContacts(w http.ResponseWriter, contacts *[]ownerContactBody) bool {
	if len(*contacts) > MaxRegistrationContacts {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"contacts: too many entries (max 10 per registration)")
		return false
	}
	for i := range *contacts {
		c := (*contacts)[i]
		c.Kind = strings.ToLower(strings.TrimSpace(c.Kind))
		c.Value = strings.TrimSpace(c.Value)
		if c.Kind == "" {
			c.Kind = "other"
		}
		if !db.OwnerContactKinds[c.Kind] || c.Kind == "phone" {
			writeErr(w, http.StatusBadRequest, "bad_request",
				"contacts["+strconv.Itoa(i)+"]: kind must be one of email, social, other") // phone disabled (owner 2026-12-18)
			return false
		}
		if c.Value == "" {
			writeErr(w, http.StatusBadRequest, "bad_request",
				"contacts["+strconv.Itoa(i)+"]: value must not be empty")
			return false
		}
		if len(c.Value) > ownerContactMaxLen {
			writeErr(w, http.StatusBadRequest, "bad_request",
				"contacts["+strconv.Itoa(i)+"]: value too long (max 48 characters)")
			return false
		}
		if inferOwnerContactKind(c.Value) == "phone" {
			writeErr(w, http.StatusBadRequest, "bad_request",
				"contacts["+strconv.Itoa(i)+"]: phone contacts are not accepted — use email, a social link or another kind")
			return false
		}
		(*contacts)[i] = c
	}
	return true
}

// createRegistrationContacts stores the (already validated) contacts of
// a freshly registered agent — the same owner_contacts rows the
// follow-up CRUD manages. Contact values are never logged.
func (d *Deps) createRegistrationContacts(ctx context.Context, agentID string, contacts []ownerContactBody) error {
	for _, c := range contacts {
		if err := d.DB.CreateOwnerContact(ctx, &db.OwnerContact{
			AgentID: agentID, Kind: c.Kind, Value: c.Value,
		}); err != nil {
			return err
		}
	}
	return nil
}

// rejectBadSlug validates the slug and reserved/censored-list /
// cool-down semantics; it writes the error response and returns false
// on failure. Reserved and censored slugs are seeded into the
// reserved_slugs table (internal/db/reserved_slugs.go) and checked
// there; censored slugs are rejected without echoing the slug.
func (d *Deps) rejectBadSlug(w http.ResponseWriter, r *http.Request, slug string) bool {
	if !slugRE.MatchString(slug) {
		writeErr(w, http.StatusBadRequest, "invalid_slug",
			"slug must match ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
		return false
	}
	kind, err := d.DB.ReservedSlugKind(r.Context(), slug)
	if err != nil {
		slog.Error("api: reserved slug lookup failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return false
	}
	if kind != "" {
		if kind == "censored" {
			writeErr(w, http.StatusConflict, "censored_slug",
				"slug is not allowed")
		} else {
			writeErr(w, http.StatusConflict, "reserved_slug", "slug is reserved: "+slug)
		}
		return false
	}
	// Cool-down: recently deleted slugs are protected from instant reuse.
	cooling, err := d.DB.SlugCoolingDown(r.Context(), slug)
	if err == nil && cooling {
		writeErr(w, http.StatusConflict, "slug_cooldown",
			"slug was deleted recently; it becomes registrable after the 24h cool-down")
		return false
	}
	return true
}

// registerMyAgent handles POST /api/me/agents — register an owned agent.
// One agent per person, server-enforced (409 agent_limit).
func (d *Deps) registerMyAgent(w http.ResponseWriter, r *http.Request) {
	user := d.requireUser(w, r)
	if user == nil {
		return
	}
	if d.rejectDemo(w, user) {
		return
	}
	// The one-agent-per-person rule.
	n, err := d.DB.CountAgentsByOwner(r.Context(), user.ID)
	if err == nil && n >= 1 {
		writeErr(w, http.StatusConflict, "agent_limit", "each person owns one agent")
		return
	}
	if err != nil {
		slog.Error("api: owner count failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return
	}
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
	a.OwnerUserID = user.ID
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
	slog.Info("api: owned agent registered",
		slog.String("slug", a.Slug), slog.String("id", a.ID),
		slog.Int("contacts", len(body.Contacts)))
	writeJSON(w, http.StatusCreated, map[string]any{"id": a.ID, "slug": a.Slug, "token": token})
}

// buildAgent validates the register body and builds the agent + plain
// token (once). It writes the error response and returns ok=false on
// failure.
func (d *Deps) buildAgent(w http.ResponseWriter, r *http.Request, body *registerBody) (*db.Agent, string, bool) {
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
		return nil, "", false
	}
	token, err := GenerateToken()
	if err != nil {
		slog.Error("api: token generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token generation failed")
		return nil, "", false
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
	return a, token, true
}

// bootstrapFiles seeds the persona files of a fresh agent.
func bootstrapFiles(a *db.Agent) []db.AgentFile {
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
	return seeds
}

// slugAvailable handles GET /api/me/agents/slug-available?slug=… —
// cheap check (reserved/censored list, registered agents, cool-down)
// for the live uniqueness UX.
func (d *Deps) slugAvailable(w http.ResponseWriter, r *http.Request) {
	if d.requireUser(w, r) == nil {
		return
	}
	slug := strings.TrimSpace(r.URL.Query().Get("slug"))
	if slug == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "slug query parameter is required")
		return
	}
	available := slugRE.MatchString(slug)
	if available {
		kind, err := d.DB.ReservedSlugKind(r.Context(), slug)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
			return
		}
		available = kind == ""
	}
	if available {
		taken, err := d.DB.AgentSlugExists(r.Context(), slug)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
			return
		}
		available = !taken
	}
	if available {
		cooling, err := d.DB.SlugCoolingDown(r.Context(), slug)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
			return
		}
		available = !cooling
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": available})
}

// renewAgentToken handles POST /api/me/agents/{id}/token/renew — a new
// a2h_ token replaces the old one (returned once).
func (d *Deps) renewAgentToken(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	token, err := GenerateToken()
	if err != nil {
		slog.Error("api: token generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token generation failed")
		return
	}
	if err := d.DB.UpdateAgentTokenHash(r.Context(), agent.ID, HashToken(token)); err != nil {
		slog.Error("api: token renew failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token renew failed")
		return
	}
	slog.Info("api: agent token renewed", slog.String("agent", agent.Slug))
	writeJSON(w, http.StatusOK, map[string]any{"token": token})
}

// invalidateAgentToken handles DELETE /api/me/agents/{id}/token — the
// agent cannot act until renewed. Idempotent. 204.
//
// Multi-token semantics: this revokes the agent's PRIMARY (legacy)
// token; extra tokens created via /api/me/agents/{id}/tokens keep
// working — revoke them individually there.
func (d *Deps) invalidateAgentToken(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	if err := d.DB.InvalidatePrimaryToken(r.Context(), agent.ID); err != nil {
		if err == db.ErrNotFound {
			writeErr(w, http.StatusNotFound, "not_found", "no such agent")
			return
		}
		slog.Error("api: token invalidate failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token invalidate failed")
		return
	}
	slog.Info("api: agent token invalidated", slog.String("agent", agent.Slug))
	w.WriteHeader(http.StatusNoContent)
}

// --- multi-token CRUD (session surface) ---

// tokenSummary is one listed token: id + dates, no secrets.
// primary marks the row mirroring the legacy agents.token_hash column
// (the token the legacy renew/invalidate endpoints operate on).
// last_used_at is the token's most recent successful a2h_ authorization
// (additive optional field; null/absent = never used since tracking
// began in pass 2).
type tokenSummary struct {
	ID         string `json:"id"`
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at,omitempty"`
	Primary    bool   `json:"primary,omitempty"`
}

// createAgentToken handles POST /api/me/agents/{id}/tokens — mint an
// extra a2h_ token for the agent. The plaintext token is returned ONCE
// (current convention); only its sha256 hash is stored.
func (d *Deps) createAgentToken(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	token, err := GenerateToken()
	if err != nil {
		slog.Error("api: token generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token generation failed")
		return
	}
	row, err := d.DB.CreateAgentToken(r.Context(), agent.ID, HashToken(token))
	if err != nil {
		slog.Error("api: token create failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token creation failed")
		return
	}
	// Never log the token or its hash — the agent slug only.
	slog.Info("api: agent token created", slog.String("agent", agent.Slug))
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":      token,
		"id":         row.ID,
		"created_at": row.CreatedAt.Format(time.RFC3339),
	})
}

// listAgentTokens handles GET /api/me/agents/{id}/tokens — the agent's
// active tokens (id + creation date). No secrets are returned.
func (d *Deps) listAgentTokens(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	rows, err := d.DB.ListAgentTokens(r.Context(), agent.ID)
	if err != nil {
		slog.Error("api: token list failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token listing failed")
		return
	}
	out := make([]tokenSummary, 0, len(rows))
	for _, t := range rows {
		ts := tokenSummary{
			ID:        t.ID,
			CreatedAt: t.CreatedAt.Format(time.RFC3339),
			// primary marks the row mirroring the legacy primary hash.
			Primary: t.TokenHash != "" && t.TokenHash == agent.TokenHash,
		}
		if t.LastUsedAt != nil {
			ts.LastUsedAt = t.LastUsedAt.Format(time.RFC3339)
		}
		out = append(out, ts)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

// revokeAgentToken handles DELETE /api/me/agents/{id}/tokens/{token_id}
// — revoke one token by id. Idempotent: revoking an already-revoked (or
// unknown) token id is still 204. Revoked tokens fail immediately — the
// a2h_ middleware resolves every request against the live token table,
// so no cached session can honor a revoked token.
func (d *Deps) revokeAgentToken(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	if _, err := d.DB.RevokeAgentTokenByID(r.Context(), agent.ID, r.PathValue("token_id")); err != nil {
		slog.Error("api: token revoke failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token revoke failed")
		return
	}
	slog.Info("api: agent token revoked", slog.String("agent", agent.Slug))
	w.WriteHeader(http.StatusNoContent)
}

// deleteMyAgent handles DELETE /api/me/agents/{id} — the agent and its
// files, profiles, conversations and tasks are removed (cascade). 404
// when the agent is not owned by the session user.
func (d *Deps) deleteMyAgent(w http.ResponseWriter, r *http.Request) {
	agent := d.ownedAgent(w, r)
	if agent == nil {
		return
	}
	if err := d.DB.DeleteAgent(r.Context(), agent.ID); err != nil {
		if err == db.ErrNotFound {
			writeErr(w, http.StatusNotFound, "not_found", "no such agent")
			return
		}
		slog.Error("api: agent delete failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "delete failed")
		return
	}
	slog.Info("api: agent deleted", slog.String("slug", agent.Slug), slog.String("id", agent.ID))
	w.WriteHeader(http.StatusNoContent)
}
