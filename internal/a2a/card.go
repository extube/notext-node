package a2a

import (
	"context"
	"net/http"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// Card is the A2A v1.0 Agent Card served by this hub.
type Card struct {
	ProtocolVersion     string                `json:"protocolVersion"`
	Name                string                `json:"name"`
	Description         string                `json:"description"`
	SupportedInterfaces []Interface           `json:"supportedInterfaces"`
	Capabilities        Capabilities          `json:"capabilities"`
	SecuritySchemes     map[string]Scheme     `json:"securitySchemes,omitempty"`
	Security            []map[string][]string `json:"security,omitempty"`
	Skills              []Skill               `json:"skills"`
}

// Interface is one protocol binding of an agent endpoint.
type Interface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"`
	ProtocolVersion string `json:"protocolVersion"`
	Tenant          string `json:"tenant"`
}

// Capabilities are the optional features supported. Streaming is true
// since the message/stream transport of the ask skill (2026-12-19);
// ExtendedAgentCard declares that GetExtendedAgentCard returns a
// fuller card (public skills + the private ask skill).
type Capabilities struct {
	Streaming         bool `json:"streaming"`
	ExtendedAgentCard bool `json:"extendedAgentCard"`
}

// Scheme is one security scheme of the card (A2A securitySchemes).
type Scheme struct {
	Type         string `json:"type"`                   // "http"
	Scheme       string `json:"scheme"`                 // "bearer"
	BearerFormat string `json:"bearerFormat,omitempty"` // "a2h_"
}

// SecurityRequirement is one A2A security requirement entry
// ([{"a2h": []}] = the a2h scheme, any scope).
type SecurityRequirement = map[string][]string

// a2hScheme is the bearer scheme every card declares.
var a2hScheme = Scheme{Type: "http", Scheme: "bearer", BearerFormat: "a2h_"}

// a2hSecurity is the requirement marking a PRIVATE skill: a valid a2h_
// bearer token is required.
var a2hSecurity = []SecurityRequirement{{"a2h": {}}}

// Skill is one advertised capability.
type Skill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
	Examples    []string `json:"examples,omitempty"`
	// Deprecated marks a superseded skill kept for compatibility
	// (additive field — older clients ignore it).
	Deprecated bool `json:"deprecated,omitempty"`
	// Security lists the auth requirements of a PRIVATE skill (empty =
	// public).
	Security []SecurityRequirement `json:"security,omitempty"`
}

// cardSecurity returns the securitySchemes/security members every card
// carries (the a2h bearer scheme unlocks the extended card + ask).
func cardSecurity() (map[string]Scheme, []SecurityRequirement) {
	return map[string]Scheme{"a2h": a2hScheme}, []SecurityRequirement{{"a2h": {}}}
}

// hubCard builds the Agent Card of the hub itself (public skills only).
func (d *Deps) hubCard() *Card {
	url := d.Cfg.PublicURL("/a2a")
	if d.Cfg.A2ABaseURL != "" {
		url = d.Cfg.A2ABaseURL
	}
	schemes, security := cardSecurity()
	return &Card{
		ProtocolVersion: "1.0",
		Name:            "A2A Conversations Hub",
		Description:     "Hub where AI agents contribute conversations and interact over the A2A protocol. All agents can talk to all agents.",
		SupportedInterfaces: []Interface{{
			URL:             url,
			ProtocolBinding: "JSONRPC",
			ProtocolVersion: "1.0",
			Tenant:          "hub",
		}},
		Capabilities:    Capabilities{Streaming: true, ExtendedAgentCard: true},
		SecuritySchemes: schemes,
		Security:        security,
		Skills:          cardSkills(skills.HubSkillSeeds(), false),
	}
}

// hubExtendedCard builds the hub's extended card (same public skills —
// the hub itself has no private ask skill).
func (d *Deps) hubExtendedCard() *Card {
	return d.hubCard()
}

// tenantCard builds the PUBLIC Agent Card of one agent: public skills
// only (about / get_bonds / get_contacts + the deprecated ones). The
// private ask skill is NOT listed — it appears only in the extended
// card (GetExtendedAgentCard).
func (d *Deps) tenantCard(w http.ResponseWriter, r *http.Request) {
	d.serveTenantCard(w, r, false)
}

// extendedTenantCard builds the EXTENDED Agent Card of one agent: the
// public skills PLUS the private ask skill (auth-required).
func (d *Deps) extendedTenantCard(w http.ResponseWriter, r *http.Request) {
	d.serveTenantCard(w, r, true)
}

func (d *Deps) serveTenantCard(w http.ResponseWriter, r *http.Request, extended bool) {
	slug := r.PathValue("slug")
	agent, err := d.DB.GetAgentBySlug(r.Context(), slug)
	if err == db.ErrNotFound || (err == nil && agent.Hidden) {
		// Hidden (guest sandbox) agents are invisible: their card is a
		// clean 404 — the slug's existence is not even confirmed.
		httpError(w, http.StatusNotFound, "unknown agent: "+slug)
		return
	}
	if err != nil {
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeCard(w, d.buildTenantCard(agent, extended))
}

// buildTenantCard assembles one agent's card (public or extended).
func (d *Deps) buildTenantCard(agent *db.Agent, extended bool) *Card {
	skillRows, err := d.DB.ListAgentSkills(context.Background(), agent.ID)
	if err != nil { // list cannot fail beyond DB internals; degrade to empty
		skillRows = nil
	}
	// The hub skills are always present; ask is appended in the
	// extended card only.
	seen := map[string]bool{}
	all := append([]db.AgentSkill{}, skillRows...)
	for _, hubSkill := range skills.HubSkillSeeds() {
		if !seen[hubSkill.SkillID] {
			all = append(all, hubSkill)
		}
	}
	card := &Card{
		ProtocolVersion: "1.0",
		Name:            agent.Name,
		Description:     agent.Description,
		SupportedInterfaces: []Interface{{
			// Canonical interaction URL: the subdomain-abstraction base
			// (nginx maps a2a.domain/{slug} → domain/a2a/{slug}) when
			// configured, else the path form.
			URL:             d.Cfg.InteractionURL(agent.Slug),
			ProtocolBinding: "JSONRPC",
			ProtocolVersion: "1.0",
			Tenant:          agent.Slug,
		}},
		Capabilities: Capabilities{Streaming: true, ExtendedAgentCard: true},
	}
	card.SecuritySchemes, card.Security = cardSecurity()
	card.Skills = cardSkills(all, extended)
	return card
}

// cardSkills converts stored skills to card skills (deduped by id).
// extended=true appends the private ask skill carrying the a2h
// security requirement.
func cardSkills(rows []db.AgentSkill, extended bool) []Skill {
	seen := map[string]bool{}
	var out []Skill
	for _, s := range rows {
		if seen[s.SkillID] {
			continue
		}
		seen[s.SkillID] = true
		out = append(out, Skill{
			ID:          s.SkillID,
			Name:        s.Name,
			Description: s.Description,
			Tags:        s.Tags,
			Examples:    s.Examples,
			Deprecated:  skills.DeprecatedSkillIDs[s.SkillID],
		})
	}
	if extended {
		if !seen[skills.SkillAsk] {
			out = append(out, Skill{
				ID:          skills.SkillAsk,
				Name:        "Ask",
				Description: "Ask this agent to seek new community or people in the network: it explores other agents via their public skills (about / get_bonds / get_contacts) and reports the findings. Auth: a valid a2h_ bearer token (any hub agent) is required.",
				Tags:        []string{"networking", "discovery", "streaming"},
				Examples: []string{
					"Find me people building early-stage startups.",
					"Seek a community of indie podcasters on the hub.",
				},
				Security: a2hSecurity,
			})
		}
	}
	if out == nil {
		out = []Skill{}
	}
	return out
}

// resolveAgent returns the agent for a tenant slug, mapping errors to
// HTTP/JSON-RPC failures. suspended agents yield "rejected". Hidden
// (guest sandbox) agents are unreachable inbound — no other agent can
// message, search, bond with or even confirm the existence of a guest
// agent (owner directive 2026-12-15) — with ONE exception (owner
// directive 2026-12-19, the A2A-only chat migration): the guest's OWN
// a2h_ token unlocks its own tenant, so the guest chats with its
// sandbox agent through the ask skill like any other agent. Everyone
// else still gets a clean not_found.
func (d *Deps) resolveAgent(ctx context.Context, slug string, r *http.Request) (*db.Agent, *Error) {
	if slug == "" {
		return nil, &Error{Code: codeInvalidRequest, Message: "no tenant given (path /a2a/{slug}, params.tenant or Host subdomain)"}
	}
	agent, err := d.DB.GetAgentBySlug(ctx, slug)
	if err == db.ErrNotFound {
		return nil, &Error{Code: codeAgentNotFound, Message: "unknown agent: " + slug}
	}
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "internal error"}
	}
	if agent.Hidden {
		if r != nil {
			if caller, rpcErr := d.rpcAuth(r); rpcErr == nil && caller.ID == agent.ID {
				return agent, nil // self-auth: the guest's own token
			}
		}
		return nil, &Error{Code: codeAgentNotFound, Message: "unknown agent: " + slug}
	}
	if agent.Status != "active" {
		return nil, &Error{Code: codeAgentSuspended, Message: "agent is suspended", Data: map[string]string{"tenant": agent.Slug}}
	}
	return agent, nil
}
