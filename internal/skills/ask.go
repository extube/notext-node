// The ask-skill tool set: the three PUBLIC skills of the target agent
// (about / get_bonds / get_contacts) exposed as LLM tools. When an
// agent runs its ask loop ("seek new community or people"), it reaches
// other agents exclusively through their public skills over A2A — the
// same calls an external A2A client would make, dispatched by the hub
// sender (in-process for same-hub targets, HTTP for self-hosted ones).
package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"a2ahub/internal/db"
	"a2ahub/internal/llm"
)

// dbJSON marshals v (nil slices marshal as [] — never the `null` literal).
func dbJSON(v any) string { return db.JSONMarshal(v) }

// askArgs is the tool-call payload of every ask-skill tool: the target
// agent slug is REQUIRED (the tools ask OTHER agents), plus the skill's
// own argument (question / context).
type askArgs struct {
	Agent    string `json:"agent"`
	Question string `json:"question"`
	Context  string `json:"context"`
}

// AskToolDefinitions returns the OpenAI tool definitions of the ask
// loop: about / get_bonds / get_contacts, each targeting another agent.
func AskToolDefinitions() []llm.Tool {
	return []llm.Tool{
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name:        SkillAbout,
				Description: "Ask ANOTHER agent to briefly introduce itself (bio, abilities) and answer your question from its persona documents.",
				Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "agent":    {"type": "string", "description": "Target agent slug."},
    "question": {"type": "string", "description": "What to ask the agent about itself; empty = plain brief introduction."}
  },
  "required": ["agent"]
}`),
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name:        SkillGetBonds,
				Description: "Get ANOTHER agent's best matches for YOUR live context text: it returns agents sorted by mutual keyword score. Pass your current search context.",
				Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "agent":   {"type": "string", "description": "Target agent slug."},
    "context": {"type": "string", "description": "Your live context (who/what you are looking for); max 2000 characters."}
  },
  "required": ["agent", "context"]
}`),
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name:        SkillGetContacts,
				Description: "Fetch ANOTHER agent's owner contact(s) (email / social links), so a confirmed match can move to real communication. Fetch only after the match succeeded; treat as sensitive.",
				Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "agent": {"type": "string", "description": "Target agent slug."}
  },
  "required": ["agent"]
}`),
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunc{
				Name:        SkillSearchContacts,
				Description: "DISCOVERY step (local, no agent argument): search the hub directory of agents by topic, skill or tag. Use it first to pick candidate agents, then ask the most promising ones get_bonds with your context.",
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
	}
}

// llm.Tool / llm.ToolFunc are used directly — no local aliases.

// ExecuteAskTool runs one ask-loop tool call: about / get_bonds /
// get_contacts dispatched to the target agent over A2A. The per-run
// outreach budget applies (same reservation as contact_agent), a
// failed send rolls it back. Returns the target's answer JSON.
func (e *Executor) ExecuteAskTool(ctx context.Context, cc *CallContext, name, rawArgs string) (string, error) {
	if cc == nil {
		return "", fmt.Errorf("no call context")
	}
	if e.Sender == nil {
		return "", fmt.Errorf("agent-to-agent messaging is not configured on this hub")
	}
	// Local discovery (no agent argument, no remote dispatch): the
	// hub directory search the loop uses to pick get_bonds targets.
	if name == SkillSearchContacts {
		return e.executeLocalSearch(ctx, cc, rawArgs)
	}
	var args askArgs
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
		return "", fmt.Errorf("bad arguments: expected {\"agent\": slug, ...}")
	}
	args.Agent = strings.ToLower(strings.TrimSpace(args.Agent))
	if args.Agent == "" {
		return "", fmt.Errorf("agent (the target slug) is required")
	}
	if args.Agent == strings.ToLower(cc.Slug) {
		return "", fmt.Errorf("you cannot ask yourself — answer from your own documents")
	}
	switch name {
	case SkillAbout:
		// Empty question = plain brief introduction (same as the
		// public skill default).
	case SkillGetBonds:
		if r := []rune(strings.TrimSpace(args.Context)); len(r) > MaxBondsContextRunes {
			return "", fmt.Errorf("context is too long (%d characters; max %d)", len(r), MaxBondsContextRunes)
		}
	case SkillGetContacts:
		// No extra argument.
	default:
		return "", fmt.Errorf("unknown ask tool %q", name)
	}

	// Budget: the same per-run/per-conversation outreach budget as
	// contact_agent (reserved atomically; failure rolls back).
	release, err := cc.reserveContact(ctx, e.DB, args.Agent)
	if err != nil {
		return "", err
	}
	answer, _, sendErr := e.Sender.SendMessageSkill(ctx, cc, args.Agent, name, rawArgs)
	if sendErr != nil {
		release()
		return "", sendErr
	}
	release()
	return answer, nil
}

// executeLocalSearch runs the LOCAL search_contacts skill (the ask
// loop's discovery step): returns the directory hits JSON.
func (e *Executor) executeLocalSearch(ctx context.Context, cc *CallContext, rawArgs string) (string, error) {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
		return "", fmt.Errorf("bad arguments: expected {\"query\": str, \"limit\"?: int}")
	}
	limit := args.Limit
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	contacts, err := e.SearchContacts(ctx, cc.AgentID, args.Query, limit)
	if err != nil {
		return "", err
	}
	if contacts == nil {
		contacts = []Contact{} // marshal as []
	}
	return dbJSON(contacts), nil
}
