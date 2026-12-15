package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"a2ahub/internal/chat"
	"a2ahub/internal/db"
	"a2ahub/internal/llm"
	"a2ahub/internal/skills"
)

// chatQuota builds the PER-AGENT quota gate of one agent's chat turns
// (owner directive 2026-12-15: the quota is an a2h_ per-agent feature;
// guest sandbox agents carry the lower guest budget).
func (d *Deps) chatQuota(agent *db.Agent) chat.Quota {
	return chat.Quota{DB: d.DB, DailyNano: d.Cfg.QuotaDailyNano,
		GuestDailyNano: d.Cfg.GuestQuotaDailyNano,
		PriceInputNano: d.Cfg.PriceInputNano, PriceOutputNano: d.Cfg.PriceOutputNano}
}

// chatTools composes the per-turn tool set of a chat turn: the full
// hub skill set; a guest sandbox (hidden) agent is restricted to
// search_contacts + contact_agent — networking and get_owner_contact
// are physically absent from every turn (owner directive 2026-12-15).
func (d *Deps) chatTools(agent *db.Agent) []llm.Tool {
	tools := skills.Definitions()
	if agent.Hidden {
		tools = chat.GuestTools(tools)
	}
	return tools
}

// createChat handles POST /api/agents/{id}/chats — new session {title?}
// → {chat_id}.
func (d *Deps) createChat(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	var body struct {
		Title string `json:"title"`
	}
	if r.ContentLength != 0 {
		if !decodeJSON(w, r, &body) {
			return
		}
	}
	c := &db.Conversation{AgentID: agent.ID, Kind: "user_chat", Title: body.Title}
	if err := d.DB.CreateConversation(r.Context(), c); err != nil {
		slog.Error("api: create chat failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "chat creation failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"chat_id":    c.ID,
		"title":      c.Title,
		"created_at": c.CreatedAt.Format(time.RFC3339),
	})
}

// listChats handles GET /api/agents/{id}/chats — list with last-message
// preview.
func (d *Deps) listChats(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	items, err := d.DB.ListConversations(r.Context(), agent.ID)
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"chats": items})
}

// getChat handles GET /api/agents/{id}/chats/{chat_id} — history.
func (d *Deps) getChat(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	conv, err := d.DB.GetConversation(r.Context(), agent.ID, r.PathValue("chat_id"))
	if d.notFoundOr(w, err) {
		return
	}
	msgs, err := d.DB.ListConversationMessages(r.Context(), conv.ID)
	if d.notFoundOr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         conv.ID,
		"title":      conv.Title,
		"created_at": conv.CreatedAt,
		"updated_at": conv.UpdatedAt,
		"messages":   msgs,
	})
}

// postChat handles POST /api/agents/{id}/chats/{chat_id} — {message} →
// {reply}. Runs the chat engine: persist user message → LLM with
// persona + in-budget history + hub tools → persist agent reply.
func (d *Deps) postChat(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Message == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "message must not be empty")
		return
	}
	conv, err := d.DB.GetConversation(r.Context(), agent.ID, r.PathValue("chat_id"))
	if d.notFoundOr(w, err) {
		return
	}

	// §QUOTA: the PER-AGENT daily LLM budget (2026-12-15 restructure)
	// — checked BEFORE the user message is persisted (a 429 here
	// must not lead to a duplicate turn via the sync fallback). The
	// meter sink rides the engine run below (every round → the
	// agent's day row).
	quota := d.chatQuota(agent)
	blocked, usageSink := quota.Gate(r.Context(), agent.ID, agent.Hidden)
	if blocked {
		writeErr(w, http.StatusTooManyRequests, "quota_exceeded",
			"daily token quota exceeded — renews at midnight UTC")
		return
	}

	if _, err := d.DB.AppendConversationMessage(r.Context(), conv.ID, "user", body.Message, ""); err != nil {
		slog.Error("api: persist user message failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "message persistence failed")
		return
	}

	stored, err := d.DB.ListConversationMessages(r.Context(), conv.ID)
	if d.notFoundOr(w, err) {
		return
	}
	history := chat.HistoryFromConversation(stored)

	system, err := d.Persona.Assemble(r.Context(), agent, "")
	if err != nil {
		slog.Error("api: prompt assembly failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "prompt assembly failed")
		return
	}

	// Per-run call state: who is calling, in which conversation, with
	// the outreach guardrail budgets open.
	cc := skills.NewCallContext(agent.ID, agent.Slug, conv.ID, true)

	toolPersist := func(m llm.Message) error {
		role := m.Role
		metadata := ""
		switch m.Role {
		case "assistant":
			role = "agent"
			metadata = chat.MetadataForToolCalls(m.ToolCalls)
		case "tool":
			metadata = chat.MetadataForToolResult(m.ToolCallID)
		}
		_, err := d.DB.AppendConversationMessage(r.Context(), conv.ID, role, m.Content, metadata)
		return err
	}

	reply, guarded, err := d.Engine.RunGuarded(r.Context(), chat.Options{
		System:  system,
		History: history,
		Tools:   d.chatTools(agent),
		Exec: func(ctx context.Context, name, args string) (string, error) {
			return d.Skills.Execute(ctx, cc, name, args)
		},
		Persist:    toolPersist,
		Guardrails: true,
		Lang:       agent.PrimaryLanguage,
		Usage:      usageSink,
	})
	if err != nil {
		slog.Error("api: chat engine failed", slog.Any("err", err))
		writeErr(w, http.StatusBadGateway, "llm_unavailable", "LLM is unavailable: "+err.Error())
		return
	}
	if reply == "" {
		writeErr(w, http.StatusBadGateway, "llm_error", "model returned an empty reply")
		return
	}

	// Intermediate tool turns were persisted via the callback; the final
	// reply is stored here. A guardrail stub is stored marked "dangerous"
	// so the guard persists in the message history; the client displays
	// it as the agent's reply like any other.
	metadata := ""
	if guarded {
		metadata = chat.DangerousMeta
	}
	if _, err := d.DB.AppendConversationMessage(r.Context(), conv.ID, "agent", reply, metadata); err != nil {
		slog.Error("api: persist reply failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "reply persistence failed")
		return
	}
	if err := d.DB.TouchConversation(r.Context(), conv.ID); err != nil {
		slog.Error("api: touch conversation failed", slog.Any("err", err))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"chat_id": conv.ID,
		"reply":   reply,
	})
}

// deleteChat handles DELETE /api/agents/{id}/chats/{chat_id} — close and
// remove the session.
func (d *Deps) deleteChat(w http.ResponseWriter, r *http.Request) {
	agent := d.requireSelf(w, r)
	if agent == nil {
		return
	}
	if err := d.DB.DeleteConversation(r.Context(), agent.ID, r.PathValue("chat_id")); d.notFoundOr(w, err) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
