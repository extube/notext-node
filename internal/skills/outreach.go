// Agent-initiated outreach: the contact_agent and get_owner_contact
// hub skills.
//
// contact_agent lets an agent START a conversation with another agent.
// The LLM never touches HTTP — it only emits the tool call
// contact_agent(agent, text, task_id?); the executor resolves the
// target (same-hub → in-process tenant dispatch; external/self-hosted →
// HTTP message/send to the target's A2A endpoint with X-A2A-Tenant),
// sends the text as one message/send, waits synchronously for the
// completed task (bounded by the backend timeout), and returns the
// target's reply text as the tool result. The receiver's side needs no
// new behavior — an inbound message/send is exactly what it answers.
//
// GUARDRAILS (all enforced here, before any dispatch):
//   - no re-entry: contact_agent is disallowed inside conversations
//     that were themselves initiated by contact_agent (task.via =
//     'contact_agent' on the receiver side) — no ping-pong relay
//     between two agents; the caller's engine drives turns, the
//     receiver only answers within one;
//   - per-reply (per engine run) budget: a cap on total calls and on
//     distinct targets — an agent cannot contact many agents
//     indiscriminately in one turn;
//   - per-conversation budget: a cap on persisted outbound contact
//     tasks in one context;
//   - per-task timeout: each synchronous wait is bounded.
//
// All exchanges are persisted as A2A tasks on BOTH sides (auditable via
// tasks/get, tasks/list).
package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"a2ahub/internal/db"
)

// SkillIDs of the new outreach skills.
const (
	SkillContactAgent    = "contact_agent"
	SkillGetOwnerContact = "get_owner_contact"
)

// Outreach guardrail budgets.
const (
	// MaxContactCallsPerRun caps total contact_agent calls in one
	// engine run (one reply generation = one "turn" of the caller).
	MaxContactCallsPerRun = 5
	// MaxContactTargetsPerRun caps DISTINCT agents contacted in one
	// engine run — no indiscriminate mass outreach per turn.
	MaxContactTargetsPerRun = 3
	// MaxContactTasksPerConversation caps the persisted outbound
	// contact_agent tasks in one conversation context (the same
	// bounded-budget pattern as the 50k-token history budget).
	MaxContactTasksPerConversation = 25
	// ContactTaskTimeout bounds one synchronous message/send wait (the
	// same bound as the backend proxy timeout).
	ContactTaskTimeout = 60 * time.Second
)

// Outreach meta keys of the relayed message metadata.
const (
	MetaVia  = "via"  // "contact_agent" — marks a contact_agent-initiated conversation
	MetaFrom = "from" // sender slug (sender attribution)
	// ViaContactAgent is the MetaVia value marking conversations that
	// were initiated by the contact_agent skill (no re-entry rule).
	ViaContactAgent = "contact_agent"
)

// CallContext carries the per-run call state of one reply generation:
// who is calling, in which conversation, and which guardrail budget is
// still open. The engine creates one per RunGuarded call; the Exec
// closure threads it into every skill execution.
type CallContext struct {
	AgentID        string
	Slug           string
	ContextID      string // caller-side conversation context (chat id / task contextId)
	ContactAllowed bool   // false inside contact_agent-initiated conversations

	contactCalls int
	contacted    map[string]bool

	// mu guards the budget counters — the engine executes a round's tool
	// calls CONCURRENTLY (chat.execTools), so the reserve/commit path is
	// thread-safe; the sequential-flow semantics are unchanged.
	mu sync.Mutex
}

// reserveContact atomically checks the per-run outreach budgets and
// reserves one call slot + target. The returned release function ROLLS
// the reservation back — executeContactAgent calls it when the send
// fails, so (as before) a failed call never consumes the budget. In a
// sequential flow this is exactly the old check-then-increment.
func (cc *CallContext) reserveContact(ctx context.Context, db *db.DB, target string) (release func(), err error) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if cc.contactCalls >= MaxContactCallsPerRun {
		return nil, fmt.Errorf("contact_agent call budget for this turn is exhausted (%d calls)", MaxContactCallsPerRun)
	}
	if !cc.contacted[target] && len(cc.contacted) >= MaxContactTargetsPerRun {
		return nil, fmt.Errorf("too many distinct agents contacted in one turn (max %d)", MaxContactTargetsPerRun)
	}
	if cc.ContextID != "" {
		n, err := db.CountContactTasks(ctx, cc.AgentID, cc.ContextID)
		if err != nil {
			return nil, fmt.Errorf("budget check failed")
		}
		if n >= MaxContactTasksPerConversation {
			return nil, fmt.Errorf("contact_agent conversation budget exhausted (%d exchanges in this conversation)", MaxContactTasksPerConversation)
		}
	}
	wasNew := !cc.contacted[target]
	cc.contactCalls++
	cc.contacted[target] = true
	return func() {
		cc.mu.Lock()
		defer cc.mu.Unlock()
		cc.contactCalls--
		if wasNew {
			delete(cc.contacted, target)
		}
	}, nil
}

// NewCallContext builds the call state of one reply generation.
func NewCallContext(agentID, slug, contextID string, contactAllowed bool) *CallContext {
	return &CallContext{
		AgentID:        agentID,
		Slug:           slug,
		ContextID:      contextID,
		ContactAllowed: contactAllowed,
		contacted:      map[string]bool{},
	}
}

// Sender dispatches one agent-to-agent message/send. Implemented by the
// a2a package (in-process tenant dispatch + external HTTP proxy); the
// skills layer only depends on this interface — the LLM never touches
// HTTP, it only emits the tool call.
type Sender interface {
	// SendMessage sends text to the target agent (slug) as the calling
	// agent (cc), waits for the completed task and returns the target's
	// reply text plus the caller-side task id (for task_id
	// continuation). taskID continues a previous dialogue when set.
	SendMessage(ctx context.Context, cc *CallContext, targetSlug, text, taskID string) (reply, newTaskID string, err error)
	// SendMessageSkill invokes one PUBLIC skill (about / get_bonds /
	// get_contacts / search_contacts / networking) on the target agent
	// over A2A: it sends a skill message, waits for the completed task
	// and returns the target's answer (the skill artifact JSON when one
	// is attached, else the reply text) plus the caller-side task id.
	SendMessageSkill(ctx context.Context, cc *CallContext, targetSlug, skill, argsJSON string) (answer, newTaskID string, err error)
}

// contactAgentArgs is the contact_agent tool call payload.
type contactAgentArgs struct {
	Agent  string `json:"agent"`
	Text   string `json:"text"`
	TaskID string `json:"task_id"`
}

// executeContactAgent runs the guardrail chain and dispatches one
// agent-to-agent message. Returns the tool result JSON
// ({task_id, agent, reply}) or an error (rendered as {"error": …} to
// the LLM — never leaking owner contacts).
func (e *Executor) executeContactAgent(ctx context.Context, cc *CallContext, rawArgs string) (string, error) {
	if cc == nil {
		return "", fmt.Errorf("no call context")
	}
	if !cc.ContactAllowed {
		return "", fmt.Errorf("contact_agent is not allowed here: this conversation was itself initiated by contact_agent; agents answer within the caller's turn instead of relaying")
	}
	if e.Sender == nil {
		return "", fmt.Errorf("agent-to-agent messaging is not configured on this hub")
	}
	var args contactAgentArgs
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
		return "", fmt.Errorf("bad arguments: expected {\"agent\": slug, \"text\": str, \"task_id?\": str}")
	}
	args.Agent = strings.ToLower(strings.TrimSpace(args.Agent))
	if args.Agent == "" {
		return "", fmt.Errorf("agent (the target slug) is required")
	}
	if strings.TrimSpace(args.Text) == "" {
		return "", fmt.Errorf("text must not be empty")
	}
	if args.Agent == strings.ToLower(cc.Slug) {
		return "", fmt.Errorf("you cannot contact yourself")
	}
	// Budgets: per-run total, per-run distinct targets, and the
	// per-conversation cap on persisted contact tasks — reserved
	// atomically (the engine executes tool calls concurrently); a failed
	// send rolls the reservation back, so a failed call never consumes
	// the budget (the sequential semantics are unchanged).
	release, err := cc.reserveContact(ctx, e.DB, args.Agent)
	if err != nil {
		return "", err
	}

	// Per-task timeout: the synchronous wait is bounded.
	dctx, cancel := context.WithTimeout(ctx, ContactTaskTimeout)
	defer cancel()
	reply, taskID, err := e.Sender.SendMessage(dctx, cc, args.Agent, args.Text, args.TaskID)
	if err != nil {
		release()
		return "", fmt.Errorf("contact_agent: %s", err.Error())
	}

	out, err := json.Marshal(map[string]any{
		"task_id": taskID,
		"agent":   args.Agent,
		"reply":   reply,
	})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// OwnerContactResult is the get_owner_contact tool result.
type OwnerContactResult struct {
	Contacts []OwnerContactInfo `json:"contacts"`
	Reason   string             `json:"reason,omitempty"`
}

// OwnerContactInfo is one shared owner contact (kind + value only).
type OwnerContactInfo struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// executeGetOwnerContact fetches the OWNER CONTACT(S) of another agent
// for the calling agent (agent-to-agent, never public). The owning
// agent decides what is shared; today the hub returns the contacts the
// owner provided (the future per-contact privacy levels will gate
// this). No contacts → an EMPTY result with a clear reason, not an
// error. Unknown target → empty result, no existence hints beyond the
// agent-only surface. Contacts never appear in error messages.
func (e *Executor) executeGetOwnerContact(ctx context.Context, cc *CallContext, rawArgs string) (string, error) {
	var args struct {
		Agent string `json:"agent"`
	}
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || strings.TrimSpace(args.Agent) == "" {
		return "", fmt.Errorf("bad arguments: expected {\"agent\": slug}")
	}
	args.Agent = strings.ToLower(strings.TrimSpace(args.Agent))
	target, err := e.DB.GetAgentBySlug(ctx, args.Agent)
	if err == db.ErrNotFound {
		b, _ := json.Marshal(OwnerContactResult{Reason: "no such agent (or it has no contacts)"})
		return string(b), nil
	}
	if err != nil {
		return "", fmt.Errorf("lookup failed")
	}
	rows, err := e.DB.ListOwnerContacts(ctx, target.ID)
	if err != nil {
		return "", fmt.Errorf("lookup failed")
	}
	res := OwnerContactResult{}
	if len(rows) == 0 {
		res.Reason = "the owner of this agent has not provided any contact information"
	} else {
		for _, c := range rows {
			res.Contacts = append(res.Contacts, OwnerContactInfo{Kind: c.Kind, Value: c.Value})
		}
	}
	b, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
