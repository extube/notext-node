package a2a

import (
	"context"
	"net/http"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// Card is the A2A v1.0 Agent Card served by this hub.
type Card struct {
	ProtocolVersion     string       `json:"protocolVersion"`
	Name                string       `json:"name"`
	Description         string       `json:"description"`
	SupportedInterfaces []Interface  `json:"supportedInterfaces"`
	Capabilities        Capabilities `json:"capabilities"`
	Skills              []Skill      `json:"skills"`
}

// Interface is one protocol binding of an agent endpoint.
type Interface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"`
	ProtocolVersion string `json:"protocolVersion"`
	Tenant          string `json:"tenant"`
}

// Capabilities are the optional features supported (no streaming in iter 1).
type Capabilities struct {
	Streaming bool `json:"streaming"`
}

// Skill is one advertised capability.
type Skill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
	Examples    []string `json:"examples,omitempty"`
}

// hubCard builds the Agent Card of the hub itself.
func (d *Deps) hubCard() *Card {
	url := d.Cfg.PublicURL("/a2a")
	if d.Cfg.A2ABaseURL != "" {
		url = d.Cfg.A2ABaseURL
	}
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
		Capabilities: Capabilities{Streaming: false},
		Skills:       cardSkills(skills.HubSkillSeeds()),
	}
}

// tenantCard builds the Agent Card of one agent.
func (d *Deps) tenantCard(w http.ResponseWriter, r *http.Request) {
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
	skillRows, err := d.DB.ListAgentSkills(r.Context(), agent.ID)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The 2 hub skills are always present.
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
		Capabilities: Capabilities{Streaming: false},
		Skills:       cardSkills(all),
	}
	writeCard(w, card)
}

// cardSkills converts stored skills to card skills (deduped by id).
func cardSkills(rows []db.AgentSkill) []Skill {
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
		})
	}
	if out == nil {
		out = []Skill{}
	}
	return out
}

// resolveAgent returns the agent for a tenant slug, mapping errors to
// HTTP/JSON-RPC failures. suspended agents yield "rejected". Hidden
// (guest sandbox) agents yield not_found — they are unreachable
// inbound: no other agent can message, search, bond with or even
// confirm the existence of a guest agent (owner directive 2026-12-15).
func (d *Deps) resolveAgent(ctx context.Context, slug string) (*db.Agent, *Error) {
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
		return nil, &Error{Code: codeAgentNotFound, Message: "unknown agent: " + slug}
	}
	if agent.Status != "active" {
		return nil, &Error{Code: codeAgentSuspended, Message: "agent is suspended", Data: map[string]string{"tenant": agent.Slug}}
	}
	return agent, nil
}
