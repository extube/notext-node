// The message/stream transport of the A2A surface (2026-12-19): the
// PRIVATE ask skill streams its reply token-by-token over SSE,
// mirroring the /api chat stream (delta / phase / done / error events,
// `: ping` heartbeats). The sync message/send stays as the fallback —
// the persisted task/history are byte-identical for the same input:
// the user message is persisted BEFORE the first delta, the reply is
// persisted EXACTLY ONCE when generation completes, and a client
// disconnect mid-stream never aborts generation (the stream is a view,
// not the source of truth).
package a2a

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"a2ahub/internal/chat"
	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// a2aStreamHeartbeat is the SSE heartbeat cadence (same rationale as
// the /api stream: keep proxies from cutting the connection during
// quiet phases — remote skill waits are bounded by ContactTaskTimeout).
const a2aStreamHeartbeat = 15 * time.Second

// a2aStreamGenTimeout bounds one streaming ask generation (up to the
// engine's tool rounds + remote skill waits). The generation context is
// DETACHED from the request — this deadline is the only cap.
const a2aStreamGenTimeout = 5 * time.Minute

// messageStream handles the JSON-RPC method message/stream for a
// tenant. Only the private ask skill streams today: a message/stream
// without skill → a clean invalid-request error. Auth (a2h_ bearer of
// any registered agent) is enforced BEFORE the stream opens — the
// failure is a plain JSON-RPC error with HTTP 401/403.
func (d *Deps) messageStream(w http.ResponseWriter, r *http.Request, agent *db.Agent, req Request) {
	if _, rpcErr := d.rpcAuth(r); rpcErr != nil {
		jsonRPCErrorStatus(w, req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data, rpcErr.Status)
		return
	}
	var params sendParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		jsonRPCError(w, req.ID, codeInvalidParams, "invalid params: expected {\"message\": {...}}", nil)
		return
	}
	msg := params.Message
	if strings.TrimSpace(msg.Text()) == "" && !hasDataPart(msg) {
		jsonRPCError(w, req.ID, codeInvalidParams, "message must carry text or data parts", nil)
		return
	}
	skill := skillRequested(msg)
	if skill != skills.SkillAsk {
		jsonRPCError(w, req.ID, codeInvalidRequest,
			"message/stream currently streams only the ask skill (a2h_ token required)", nil)
		return
	}

	question := strings.TrimSpace(msg.Text())
	if question == "" {
		if args, err := skillArgs(msg); err == nil && args != "" && args != "{}" {
			var probe struct {
				Question string `json:"question"`
			}
			if json.Unmarshal([]byte(args), &probe) == nil {
				question = strings.TrimSpace(probe.Question)
			}
		}
	}
	if question == "" {
		question = "Seek new community or people relevant to this agent's profile."
	}

	// Task + user message persisted BEFORE the stream opens (a
	// disconnect never loses them).
	task := &db.Task{
		AgentID:   agent.ID,
		ContextID: msg.ContextID,
		SkillID:   skills.SkillAsk,
		State:     stateSubmitted,
	}
	if task.ContextID == "" {
		task.ContextID = db.NewUUID()
	}
	if err := d.DB.CreateTask(r.Context(), task); err != nil {
		slog.Error("a2a: create task failed", slog.Any("err", err))
		jsonRPCError(w, req.ID, codeInternalError, "task persistence failed", nil)
		return
	}
	_ = d.DB.UpdateTaskState(r.Context(), task.ID, stateWorking, "")
	if err := d.DB.AppendTaskMessage(r.Context(), &db.TaskMessage{
		TaskID: task.ID, Role: "user",
		Parts: db.JSONMarshal(msgPartsForStorage(msg.Parts)),
	}); err != nil {
		slog.Error("a2a: append task message failed", slog.Any("err", err))
	}

	d.streamAsk(w, r, agent, task, question, req.ID)
}

// sseEvent is one queued stream event.
type sseEvent struct {
	name string
	data any
}

// streamAsk runs the ask generation detached from the request context
// and drains the event queue into the SSE writer. The pattern mirrors
// the /api chat stream: the producer never blocks on a dead client
// (its sends select on the detached generation context), and after a
// client disconnect the writer keeps DRAINING the queue until the
// generation completes and persists.
func (d *Deps) streamAsk(w http.ResponseWriter, r *http.Request, agent *db.Agent, task *db.Task, question string, id json.RawMessage) {
	fl, ok := w.(http.Flusher)
	if !ok {
		jsonRPCError(w, id, codeInternalError, "streaming unsupported", nil)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fl.Flush()

	// The generation context is DETACHED from the request: a client
	// disconnect mid-stream must NOT abort generation — the run
	// finishes server-side and the reply is persisted anyway.
	genCtx, cancelGen := context.WithTimeout(context.WithoutCancel(r.Context()), a2aStreamGenTimeout)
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
		handler := chat.StreamHandler{
			Delta: func(text string) { send("delta", map[string]any{"text": text}) },
			Phase: func(tool string) { send("phase", map[string]any{"tool": tool}) },
		}
		if rpcErr := d.runAskLoop(genCtx, agent, task, question, &handler); rpcErr != nil {
			send("error", map[string]any{"error": map[string]string{
				"code": "internal", "message": rpcErr.Message}})
			return
		}
		// The reply and the completed state are already persisted by
		// runAskLoop — the done event carries the full task (history
		// incl. the reply, artifacts).
		result, bErr := d.buildTaskResult(genCtx, agent, task, stateCompleted)
		if bErr != nil {
			send("error", map[string]any{"error": map[string]string{
				"code": "internal", "message": bErr.Message}})
			return
		}
		send("done", result)
	}()

	// The writer loop: SSE events as they arrive, `: ping` heartbeats
	// whenever a phase stays quiet past the heartbeat cadence.
	ticker := time.NewTicker(a2aStreamHeartbeat)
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
				if _, err := w.Write([]byte(": ping\n\n")); err != nil {
					dead = true
					continue
				}
				fl.Flush()
			}
		case ev, ok := <-events:
			if !ok {
				return
			}
			if dead {
				continue
			}
			data, err := json.Marshal(ev.data)
			if err != nil {
				continue
			}
			if _, err := w.Write([]byte("event: " + ev.name + "\ndata: " + string(data) + "\n\n")); err != nil {
				dead = true
				continue
			}
			fl.Flush()
		}
	}
}
