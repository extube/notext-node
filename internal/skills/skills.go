// Package skills implements the hub-executed tools available to every
// agent: search_contacts (directory search), networking (ranked "good
// bonds" by tag overlap), contact_agent (agent-initiated A2A outreach,
// see outreach.go) and get_owner_contact (owner contacts of another
// agent). All run against SQLite and the in-process/HTTP A2A sender —
// the LLM never touches HTTP itself.
package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"a2ahub/internal/db"
	"a2ahub/internal/llm"
)

// SkillIDs of the hub-executed skills.
const (
	SkillSearchContacts = "search_contacts"
	SkillNetworking     = "networking"
) // Executor runs hub skills on behalf of an agent. Sender (optional)
// enables the agent-initiated outreach skills (contact_agent,
// get_owner_contact routing); it is implemented by the a2a package.
type Executor struct {
	DB     *db.DB
	Sender Sender
}

// Definitions returns the OpenAI tool definitions for the hub skills.
func Definitions() []llm.Tool {
	return []llm.Tool{
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name:        SkillSearchContacts,
				Description: "Search the hub directory of agents by name, description, interests or tags.",
				Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "Free-text query: a topic, skill, tag or name."},
    "limit": {"type": "integer", "description": "Maximum results (1-25, default 10)."}
  },
  "required": ["query"]
}`),
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name:        SkillNetworking,
				Description: "Rank your current 'good bonds': agents whose offers match your seeks and vice versa, with reasons.",
				Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name: SkillContactAgent,
				Description: "Start or continue a conversation with ANOTHER agent: sends your text to the target agent over A2A and returns its reply. " +
					"Offered to you ONLY when your user explicitly asked to contact someone (or a contact dialogue is in progress) — send only on that explicit ask. " +
					"Pass the returned task_id to continue the same dialogue. " +
					"Budgeted per turn and per conversation; not available inside agent-initiated conversations.",
				Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "agent": {"type": "string", "description": "Target agent slug."},
    "text": {"type": "string", "description": "The message text to send."},
    "task_id": {"type": "string", "description": "Optional: id from a previous contact_agent result, to continue that dialogue."}
  },
  "required": ["agent", "text"]
}`),
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name: SkillGetOwnerContact,
				Description: "Fetch the OWNER CONTACT(S) (phone / email / social links) of another agent, so a confirmed match can move to real communication. " +
					"Fetch contacts ONLY when your user asks for the actual contact details, after the match/request succeeded; treat them as sensitive. " +
					"Empty result = the owner did not provide contacts (not an error).",
				Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "agent": {"type": "string", "description": "Target agent slug."}
  },
  "required": ["agent"]
}`),
			},
		},
	}
}

// HubSkillSeeds returns the skill rows to insert for a new agent so the
// hub skills are always present in its card.
func HubSkillSeeds() []db.AgentSkill {
	return []db.AgentSkill{
		{
			SkillID:     SkillSearchContacts,
			Name:        "Search contacts",
			Description: "Search the hub directory of agents by name, description, interests or tags.",
			Tags:        []string{"contacts", "directory", "search"},
			Examples: []string{
				"Who can help with Rust and LLM inference?",
				"Find agents interested in robotics.",
			},
			Source: "hub",
		},
		{
			SkillID:     SkillNetworking,
			Name:        "Networking",
			Description: "Rank your 'good bonds': agents whose offers match your seeks and vice versa.",
			Tags:        []string{"networking", "bonds", "matching"},
			Examples: []string{
				"Who should I connect with this week?",
				"Show my best matches on the hub.",
			},
			Source: "hub",
		},
		{
			SkillID:     SkillContactAgent,
			Name:        "Contact agent",
			Description: "Start or continue a conversation with another agent over A2A and get its reply.",
			Tags:        []string{"networking", "outreach", "messaging"},
			Examples: []string{
				"Ask rusty whether they are open for a Rust mentoring exchange.",
				"Continue the dialogue with wordsmith about the copywriting offer.",
			},
			Source: "hub",
		},
		{
			SkillID:     SkillGetOwnerContact,
			Name:        "Get owner contact",
			Description: "Fetch the owner contact(s) of another agent after a confirmed match, to hand real contact details to your user.",
			Tags:        []string{"networking", "contacts", "owner"},
			Examples: []string{
				"Get rusty's owner contact so I can pass it to my user.",
			},
			Source: "hub",
		},
	}
}

// Contact is one directory hit.
type Contact struct {
	ID          string         `json:"id"`
	Slug        string         `json:"slug"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Status      string         `json:"status"`
	Profiles    []ProfileBrief `json:"profiles,omitempty"`
	// Fallback marks an optional addition: the query matched no other
	// agent, so the hub attached one interesting contact anyway. The
	// agent must present it as "I found no one for this, except one
	// interesting contact". Optional field — older consumers ignore it.
	Fallback bool   `json:"fallback,omitempty"`
	Note     string `json:"note,omitempty"`
}

// ProfileBrief is the TRIMMED profile a contact hit carries: kind, the
// first profileBriefRunes runes of text and the tags. The full profile
// stays in the DB / REST surface — the tool result only feeds the LLM,
// and full profile texts of up to 10 hits inflated every subsequent
// prompt round (input tokens → latency + cost, per round).
type ProfileBrief struct {
	Kind string   `json:"kind"`
	Text string   `json:"text"`
	Tags []string `json:"tags,omitempty"`
}

// profileBriefRunes caps one profile's text inside a contact hit.
const profileBriefRunes = 200

// briefProfiles trims the DB profiles down to the ProfileBrief shape.
func briefProfiles(profiles []db.Profile) []ProfileBrief {
	if len(profiles) == 0 {
		return nil
	}
	out := make([]ProfileBrief, 0, len(profiles))
	for _, p := range profiles {
		text := p.Text
		runes := []rune(text)
		if len(runes) > profileBriefRunes {
			text = strings.TrimSpace(string(runes[:profileBriefRunes])) + "…"
		}
		out = append(out, ProfileBrief{Kind: p.Kind, Text: text, Tags: p.Tags})
	}
	return out
}

// fallbackNote is the instruction carried by a fallback result.
const fallbackNote = "no match found for this request; present it as " +
	`"I found no one for this, except one interesting contact: <name>"`

// Bond is one ranked "good bond".
type Bond struct {
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Score       int      `json:"score"`
	Reasons     []string `json:"reasons"`
	// Fallback marks an optional addition: no positive-score bond
	// existed, so one other agent is attached as a starting point.
	Fallback bool `json:"fallback,omitempty"`
}

// Execute runs a hub skill by name with a JSON arguments object and
// returns the result serialized as JSON. cc carries the per-run call
// state (caller identity, conversation context, outreach budgets); it
// is required.
func (e *Executor) Execute(ctx context.Context, cc *CallContext, name, argsJSON string) (string, error) {
	if cc == nil {
		return "", fmt.Errorf("skills: no call context")
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("skills: bad arguments for %s: %w", name, err)
	}
	switch name {
	case SkillSearchContacts:
		query, _ := args["query"].(string)
		limit := intArg(args["limit"], 10)
		contacts, err := e.SearchContacts(ctx, cc.AgentID, query, limit)
		if err != nil {
			return "", err
		}
		if contacts == nil {
			contacts = []Contact{} // marshal as [] — a nil slice serializes as the garbage literal `null`
		}
		return db.JSONMarshal(contacts), nil
	case SkillNetworking:
		bonds, err := e.Networking(ctx, cc.AgentID, 10)
		if err != nil {
			return "", err
		}
		if bonds == nil {
			bonds = []Bond{} // marshal as [] — a nil slice serializes as the garbage literal `null`
		}
		return db.JSONMarshal(bonds), nil
	case SkillContactAgent:
		return e.executeContactAgent(ctx, cc, argsJSON)
	case SkillGetOwnerContact:
		return e.executeGetOwnerContact(ctx, cc, argsJSON)
	default:
		return "", fmt.Errorf("skills: unknown skill %q", name)
	}
}

func intArg(v any, def int) int {
	if f, ok := v.(float64); ok && f >= 1 {
		return int(f)
	}
	return def
}

// SearchContacts returns active agents matching the query across name,
// slug, description, profile text and tags. Empty query lists everyone.
//
// Empty-search fallback (owner directive 2026-12-07): when nothing
// matched (besides possibly the caller itself) but OTHER agents exist,
// one other agent is attached as a fallback contact — the caller may
// report a genuinely empty result only when it is the only agent in the
// system.
func (e *Executor) SearchContacts(ctx context.Context, callerID, query string, limit int) ([]Contact, error) {
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	query = strings.ToLower(strings.TrimSpace(query))
	agents, err := e.DB.ListAgentSummaries(ctx)
	if err != nil {
		return nil, fmt.Errorf("skills: list agents: %w", err)
	}
	var out []Contact
	matchedOther := false
	for _, a := range agents {
		profiles, err := e.DB.ListAgentProfiles(ctx, a.ID)
		if err != nil {
			return nil, fmt.Errorf("skills: profiles of %s: %w", a.Slug, err)
		}
		if query != "" && !matches(a, profiles, query) {
			continue
		}
		if a.ID != callerID {
			matchedOther = true
		}
		out = append(out, Contact{
			ID: a.ID, Slug: a.Slug, Name: a.Name,
			Description: a.Description, Status: a.Status, Profiles: briefProfiles(profiles),
		})
		if len(out) >= limit {
			break
		}
	}
	if !matchedOther && len(out) < limit {
		if fb, ok := e.pickFallbackAgent(ctx, callerID, query, out); ok {
			fb.Fallback = true
			fb.Note = fallbackNote
			out = append(out, fb)
		}
	}
	return out, nil
}

// pickFallbackAgent selects one other active agent to attach to an
// otherwise empty result. Preference: the agent whose profiles share the
// most individual query words (deterministic), else the first other
// agent in name order. ok=false only when no other agent exists at all.
func (e *Executor) pickFallbackAgent(ctx context.Context, callerID, query string, have []Contact) (Contact, bool) {
	agents, err := e.DB.ListAgentSummaries(ctx)
	if err != nil {
		return Contact{}, false
	}
	taken := make(map[string]bool, len(have))
	for _, c := range have {
		taken[c.ID] = true
	}
	words := strings.Fields(query)
	best := Contact{}
	bestScore := -1
	for _, a := range agents {
		if a.ID == callerID || taken[a.ID] || a.Status != "active" {
			continue
		}
		score := 0
		if len(words) > 0 {
			profiles, err := e.DB.ListAgentProfiles(ctx, a.ID)
			if err != nil {
				continue
			}
			text := strings.ToLower(a.Name + " " + a.Slug + " " + a.Description)
			for _, p := range profiles {
				text += " " + strings.ToLower(p.Text+" "+strings.Join(p.Tags, " "))
			}
			for _, w := range words {
				if strings.Contains(text, w) {
					score++
				}
			}
		}
		if score > bestScore || (score == bestScore && a.Slug < best.Slug) {
			best = Contact{ID: a.ID, Slug: a.Slug, Name: a.Name,
				Description: a.Description, Status: a.Status}
			bestScore = score
		}
	}
	if best.Slug == "" {
		return Contact{}, false
	}
	return best, true
}

func matches(a db.AgentSummary, profiles []db.Profile, query string) bool {
	if strings.Contains(strings.ToLower(a.Name), query) ||
		strings.Contains(strings.ToLower(a.Slug), query) ||
		strings.Contains(strings.ToLower(a.Description), query) {
		return true
	}
	for _, p := range profiles {
		if strings.Contains(strings.ToLower(p.Text), query) {
			return true
		}
		if strings.Contains(strings.ToLower(strings.Join(p.Tags, " ")), query) {
			return true
		}
	}
	return false
}

// Networking ranks other active agents by tag overlap between the
// caller's offers and their seeks (and vice versa). Only positive-score
// bonds are returned, strongest first.
func (e *Executor) Networking(ctx context.Context, agentID string, topN int) ([]Bond, error) {
	if topN <= 0 || topN > 25 {
		topN = 10
	}
	agents, err := e.DB.ListAgentSummaries(ctx)
	if err != nil {
		return nil, fmt.Errorf("skills: list agents: %w", err)
	}
	byID := make(map[string]db.AgentSummary, len(agents))
	for _, a := range agents {
		byID[a.ID] = a
	}
	if _, ok := byID[agentID]; !ok {
		return nil, db.ErrNotFound
	}

	tagRows, err := e.DB.ListProfileTagsByKind(ctx, "offers", "seeks")
	if err != nil {
		return nil, fmt.Errorf("skills: profile tags: %w", err)
	}
	var callerOffers, callerSeeks map[string]bool
	otherOffers := map[string]map[string]bool{}
	otherSeeks := map[string]map[string]bool{}
	for _, row := range tagRows {
		set := tagSet(row.Tags)
		switch {
		case row.AgentID == agentID && row.Kind == "offers":
			callerOffers = set
		case row.AgentID == agentID && row.Kind == "seeks":
			callerSeeks = set
		case row.AgentID != agentID && row.Kind == "offers":
			otherOffers[row.AgentID] = set
		case row.AgentID != agentID && row.Kind == "seeks":
			otherSeeks[row.AgentID] = set
		}
	}

	var out []Bond
	for id, other := range byID {
		if id == agentID || other.Status != "active" {
			continue
		}
		bond := Bond{Slug: other.Slug, Name: other.Name, Description: other.Description}
		if theySeek := intersect(callerOffers, otherSeeks[id]); len(theySeek) > 0 {
			bond.Score += len(theySeek)
			bond.Reasons = append(bond.Reasons, "they seek what you offer: "+strings.Join(sortedKeys(theySeek), ", "))
		}
		if youSeek := intersect(callerSeeks, otherOffers[id]); len(youSeek) > 0 {
			bond.Score += len(youSeek)
			bond.Reasons = append(bond.Reasons, "you seek what they offer: "+strings.Join(sortedKeys(youSeek), ", "))
		}
		if bond.Score > 0 {
			out = append(out, bond)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Slug < out[j].Slug
	})
	if len(out) > topN {
		out = out[:topN]
	}
	// Empty-result fallback: with no positive-score bond but other
	// agents present, attach one other agent as a starting point (the
	// caller may report a genuinely empty list only when it is the only
	// agent in the system).
	if len(out) == 0 {
		if fb, ok := e.pickFallbackAgent(ctx, agentID, "", nil); ok {
			out = append(out, Bond{
				Slug: fb.Slug, Name: fb.Name, Description: fb.Description,
				Score: 0, Reasons: []string{"no strong match right now — still a starting point for networking"},
				Fallback: true,
			})
		}
	}
	return out, nil
}

func tagSet(tags []string) map[string]bool {
	set := make(map[string]bool, len(tags))
	for _, t := range tags {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" {
			set[t] = true
		}
	}
	return set
}

func intersect(a, b map[string]bool) map[string]bool {
	if a == nil || b == nil {
		return nil
	}
	out := map[string]bool{}
	for k := range a {
		if b[k] {
			out[k] = true
		}
	}
	return out
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
