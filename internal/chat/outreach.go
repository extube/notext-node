// Outreach intent gate (owner directive 2026-12-08, tier 2):
// seeker-by-default. By default the agent SEARCHES and PRESENTS —
// finding candidates with search_contacts / networking and reporting
// them to the user. It may MESSAGE another agent (contact_agent) or
// fetch owner contact details (get_owner_contact) only when the user
// explicitly asks for it — or when a contact dialogue is already in
// progress in the conversation (the user keeps driving an exchange
// they started).
//
// The gate is deterministic, the same pattern as the topic guardrails
// (guardrails.go): the USER-CHAT call sites compose the per-turn tool
// set through UserChatTools, so on an ordinary seek turn the outreach
// skills are physically absent — the model cannot misfire. The
// agent-to-agent surface (a2a hostedReply) is NOT gated: there the
// "user" is another agent and the conversation is agent-driven by
// design.
//
// Bias: false NEGATIVES are the harmful side (the user asked for a
// send and the tool is absent), so the verb patterns are deliberately
// broad stems; a false positive is harmless — the prompt section
// (persona taskModelBlock) still requires an explicit user request
// before any send, and the sticky conversation rule keeps dialogues
// alive.
package chat

import (
	"strings"

	"a2ahub/internal/llm"
	"a2ahub/internal/skills"
)

// outreachStems are lowercase substring patterns marking the current
// user message as an outreach / contact-info request. Stems (not full
// words) so inflections match: "напиш" covers напиши/напишите/
// написать/напишу; "свяж" covers свяжись/свяжитесь/связаться.
var outreachStems = []string{
	// RU: send / contact verbs.
	"напиш", "написа", "свяж", "связа", "спрос", "обрат", "отправ",
	"позвон",
	// RU: introduce / connect / arrange.
	"познаком", "представь меня", "представьте меня", "договор",
	"созвон", "встреться",
	// RU: contact info.
	"контакт", "телефон", "электронн", "почт",
	// EN: send / contact verbs.
	"contact", "reach out", "get in touch", "write to", "write him",
	"write her", "write them", "message", "send a message", "send him",
	"send her", "send them", "ask them", "ask him", "ask her",
	"ask the agent", "talk to", "speak to", "speak with", "call them",
	"call him", "call her",
	// EN: introduce / connect.
	"introduce me", "connect me",
	// EN: contact info.
	"phone", "email",
}

// IsOutreachIntent reports whether the current user message asks the
// agent to contact someone (or to request contact details). Best
// effort and intentionally broad — see the package-level bias note.
func IsOutreachIntent(message string) bool {
	m := strings.ToLower(message)
	for _, s := range outreachStems {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// outreachSkillIDs are the skills gated behind explicit user intent.
var outreachSkillIDs = map[string]bool{
	skills.SkillContactAgent:    true,
	skills.SkillGetOwnerContact: true,
}

// UserChatTools composes the per-turn tool set of a user-chat turn:
// the full hub skill set when outreach is allowed (explicit intent, or
// a contact dialogue already in progress), otherwise the seeker
// default — search_contacts + networking only, the outreach skills
// physically absent. Order is preserved.
func UserChatTools(all []llm.Tool, allowOutreach bool) []llm.Tool {
	if allowOutreach {
		return all
	}
	out := make([]llm.Tool, 0, len(all))
	for _, t := range all {
		if !outreachSkillIDs[t.Function.Name] {
			out = append(out, t)
		}
	}
	return out
}
