// Backend revision pass 4 — the SSE chat send endpoint:
// POST /api/agents/{id}/chats/{chat_id}/messages/stream (moved to the
// a2h_ agent surface per the 2026-12-15 endpoint-space restructure).
//
// Streams the agent's reply to the harness token-by-token. The
// synchronous postChat (chats.go) stays EXACTLY as is — it is the
// fallback for clients that do not use streaming; everything here is
// additive. The reply row and chat history are byte-identical to the
// sync path for the same input: the user message is persisted BEFORE
// the first delta, the reply is persisted EXACTLY ONCE when generation
// completes, and a client disconnect mid-stream never aborts
// generation (the message must always appear in history — the stream
// is a view, not the source of truth).
package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"a2ahub/internal/chat"
	"a2ahub/internal/llm"
	"a2ahub/internal/skills"
)

// defaultStreamHeartbeat is the SSE heartbeat cadence: during any phase
// that may exceed ~15s without deltas (especially contact_agent waits,
// bounded by the 60s outreach timeout) the writer emits `: ping`
// comments so proxies do not cut the connection.
const defaultStreamHeartbeat = 15 * time.Second

// streamGenTimeout bounds one streaming generation: up to maxToolRounds
// LLM turns + tool executions (contact_agent waits ≤60s each). The
// generation context is DETACHED from the request (a client disconnect
// must not abort it) — this deadline is the only cap.
const streamGenTimeout = 5 * time.Minute

// sseEvent is one queued stream event.
type sseEvent struct {
	name string
	data any
}

// postChatStream handles POST /api/agents/{id}/chats/{chat_id}/
// messages/stream — the a2h_ AGENT surface (owner directive
// 2026-12-15: ALL chatting moved to the agent token so the chat
// credential is UI-independent; 401/404 semantics identical to the
// other agent routes). Response: text/event-stream with events
//
//	event: delta  data: {"text": "..."}              ← answer tokens
//	event: phase  data: {"tool": "search_contacts"}  ← tool started
//	event: done   data: {"message": { ...full row... }}
//	event: error  data: {"error": {"code","message"}}
//
// All validation (empty message, unknown chat, prompt assembly) happens
// BEFORE the SSE headers — a failure there is a plain JSON error with
// the same status the sync endpoint would produce. Everything after the
// headers surfaces through `error` events.
func (d *Deps) postChatStream(w http.ResponseWriter, r *http.Request) {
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
	// — checked BEFORE the user message is persisted (the same
	// no-duplicate-turn rule as the sync endpoint). A 429 here is a
	// plain JSON START failure → the client's fallback (quota-blocked
	// too) → the honest inline error, no generation at all.
	quota := d.chatQuota(agent)
	blocked, usageSink := quota.Gate(r.Context(), agent.ID, agent.Hidden)
	if blocked {
		writeErr(w, http.StatusTooManyRequests, "quota_exceeded",
			"daily token quota exceeded — renews at midnight UTC")
		return
	}
	if blocked {
		writeErr(w, http.StatusTooManyRequests, "quota_exceeded",
			"daily token quota exceeded — renews at midnight UTC")
		return
	}

	// The user's message is persisted BEFORE the first delta (same as
	// the sync endpoint) so a disconnect never loses it.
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

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	// nginx layers must not buffer the stream.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Per-run call state: who is calling, in which conversation, with
	// the outreach guardrail budgets open — identical to the sync path.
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

	// The generation context is DETACHED from the request context: a
	// client disconnect mid-stream must NOT abort generation — the run
	// finishes server-side and the reply is persisted anyway.
	genCtx, cancelGen := context.WithTimeout(context.WithoutCancel(r.Context()), streamGenTimeout)
	defer cancelGen()

	events := make(chan sseEvent, 256)
	go func() {
		defer close(events)
		send := func(name string, data any) {
			select {
			case events <- sseEvent{name: name, data: data}:
			case <-genCtx.Done():
			}
		}
		reply, guarded, err := d.Engine.RunGuardedStream(genCtx, chat.Options{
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
		}, chat.StreamHandler{
			Delta: func(text string) { send("delta", map[string]string{"text": text}) },
			Phase: func(tool string) { send("phase", map[string]string{"tool": tool}) },
		})
		if err != nil {
			// Same mapping as the sync endpoint's 502: every engine
			// error is llm_unavailable.
			slog.Error("api: chat stream engine failed", slog.Any("err", err))
			send("error", sseError("llm_unavailable", "LLM is unavailable: "+err.Error()))
			return
		}
		if reply == "" {
			send("error", sseError("llm_error", "model returned an empty reply"))
			return
		}
		// The reply is persisted EXACTLY ONCE, when generation
		// completes — one conversation row, unchanged history
		// semantics, unchanged "dangerous" metadata.
		metadata := ""
		if guarded {
			metadata = chat.DangerousMeta
		}
		row, err := d.DB.AppendConversationMessage(genCtx, conv.ID, "agent", reply, metadata)
		if err != nil {
			slog.Error("api: persist stream reply failed", slog.Any("err", err))
			send("error", sseError("internal", "reply persistence failed"))
			return
		}
		if err := d.DB.TouchConversation(genCtx, conv.ID); err != nil {
			slog.Error("api: touch conversation failed", slog.Any("err", err))
		}
		send("done", map[string]any{"message": row})
	}()

	// The writer loop: SSE events as they arrive, `: ping` heartbeats
	// whenever a phase stays quiet past the heartbeat cadence. After a
	// client disconnect the loop keeps DRAINING the queue (discarding)
	// until generation finishes — the producer never blocks on a dead
	// client.
	ticker := time.NewTicker(d.streamHeartbeat())
	defer ticker.Stop()
	dead := false
	for {
		select {
		case <-r.Context().Done():
			// Client gone mid-stream: drain to the end so the detached
			// generation completes and persists (the done/error event
			// of a dead consumer is discarded).
			for range events {
			}
			return
		case <-ticker.C:
			if !dead {
				if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
					dead = true
					continue
				}
				flusher.Flush()
			}
		case ev, ok := <-events:
			if !ok {
				return
			}
			if !dead {
				if err := writeSSE(w, ev.name, ev.data); err != nil {
					dead = true
				} else {
					flusher.Flush()
				}
			}
		}
	}
}

// sseError builds the error-event payload ({"error": {code, message}}).
func sseError(code, msg string) map[string]any {
	return map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	}
}

// writeSSE writes one `event: <name>` / `data: <json>` frame.
func writeSSE(w io.Writer, name string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, "event: "+name+"\ndata: "+string(b)+"\n\n")
	return err
}

// streamHeartbeat returns the configured heartbeat cadence (tests may
// shorten it; zero → the ~15s default).
func (d *Deps) streamHeartbeat() time.Duration {
	if d.StreamHeartbeat > 0 {
		return d.StreamHeartbeat
	}
	return defaultStreamHeartbeat
}
