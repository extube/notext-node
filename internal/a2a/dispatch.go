package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"a2ahub/internal/chat"
	"a2ahub/internal/db"
	"a2ahub/internal/llm"
	"a2ahub/internal/skills"
)

// Task states (A2A spec vocabulary).
const (
	stateSubmitted     = "submitted"
	stateWorking       = "working"
	stateInputRequired = "input-required"
	stateCompleted     = "completed"
	stateFailed        = "failed"
	stateCanceled      = "canceled"
	stateRejected      = "rejected"
)

// rpcTimeouts bound outbound calls (backend proxy and LLM is bounded by
// the llm client itself).
const backendTimeout = 60 * time.Second

// dispatch handles one JSON-RPC request for a tenant. slug may be empty
// (resolved from body/Host).
func (d *Deps) dispatch(w http.ResponseWriter, r *http.Request, slug string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		jsonRPCError(w, nil, codeParseError, "invalid request body", nil)
		return
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		jsonRPCError(w, nil, codeParseError, "invalid JSON", nil)
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		jsonRPCError(w, req.ID, codeInvalidRequest, `request must carry "jsonrpc":"2.0" and a "method"`, nil)
		return
	}
	// Body-level tenant wins only when the path gave none.
	if slug == "" {
		slug = bodyTenant(req.Params)
	}
	agent, rpcErr := d.resolveAgent(r.Context(), slug)
	if rpcErr != nil {
		jsonRPCError(w, req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
		return
	}

	switch req.Method {
	case "message/send":
		result, err := d.messageSend(r.Context(), agent, req)
		if err != nil {
			jsonRPCError(w, req.ID, err.Code, err.Message, err.Data)
			return
		}
		jsonRPCResult(w, req.ID, result)
	case "tasks/get":
		result, rpcErr := d.tasksGet(r.Context(), agent, req.Params)
		if rpcErr != nil {
			jsonRPCError(w, req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
			return
		}
		jsonRPCResult(w, req.ID, result)
	case "tasks/list":
		result, rpcErr := d.tasksList(r.Context(), agent, req.Params)
		if rpcErr != nil {
			jsonRPCError(w, req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
			return
		}
		jsonRPCResult(w, req.ID, result)
	default:
		jsonRPCError(w, req.ID, codeMethodNotFound, fmt.Sprintf("method %q is not supported", req.Method), nil)
	}
}

// bodyTenant reads params.tenant ("body tenant field accepted").
func bodyTenant(params json.RawMessage) string {
	if len(params) == 0 {
		return ""
	}
	var p struct {
		Tenant string `json:"tenant"`
	}
	if json.Unmarshal(params, &p) == nil {
		return strings.ToLower(strings.TrimSpace(p.Tenant))
	}
	return ""
}

// sendParams is the params object of message/send.
type sendParams struct {
	Message  Message        `json:"message"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// messageSend implements message/send: task row, inbound message,
// dispatch to backend proxy / hub LLM / hub skill.
func (d *Deps) messageSend(ctx context.Context, agent *db.Agent, req Request) (*Task, *Error) {
	var params sendParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, &Error{Code: codeInvalidParams, Message: "invalid params: expected {\"message\": {...}}"}
	}
	msg := params.Message
	text := strings.TrimSpace(msg.Text())
	if text == "" && !hasDataPart(msg) {
		return nil, &Error{Code: codeInvalidParams, Message: "message must carry text or data parts"}
	}

	task := &db.Task{
		AgentID:   agent.ID,
		ContextID: msg.ContextID,
		SkillID:   skillRequested(msg),
		State:     stateSubmitted,
	}
	// Conversation provenance: a message relayed by the contact_agent
	// skill marks the task so the receiver's engine disallows
	// contact_agent inside it (no ping-pong relay between two agents).
	if via, ok := msg.Metadata[skills.MetaVia].(string); ok && via == skills.ViaContactAgent {
		task.Via = skills.ViaContactAgent
	}
	// Declared sender (message metadata "from" = sender slug): recorded
	// for the public interaction graph when it resolves to an agent.
	if from, ok := msg.Metadata["from"].(string); ok && from != "" {
		if sender, err := d.DB.GetAgentBySlug(ctx, strings.ToLower(strings.TrimSpace(from))); err == nil {
			task.SenderAgentID = sender.ID
		}
	}
	if task.ContextID == "" {
		task.ContextID = db.NewUUID()
	}
	if err := d.DB.CreateTask(ctx, task); err != nil {
		slog.Error("a2a: create task failed", slog.Any("err", err))
		return nil, &Error{Code: codeInternalError, Message: "task persistence failed"}
	}
	if err := d.DB.UpdateTaskState(ctx, task.ID, stateWorking, ""); err != nil {
		slog.Error("a2a: task state update failed", slog.Any("err", err))
	}
	if err := d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
		TaskID: task.ID, Role: "user",
		Parts: db.JSONMarshal(msgPartsForStorage(msg.Parts)),
	}); err != nil {
		slog.Error("a2a: append task message failed", slog.Any("err", err))
	}

	var result *Task
	var rpcErr *Error
	switch {
	case task.SkillID != "":
		result, rpcErr = d.runSkill(ctx, agent, task, msg)
	case agent.BackendURL != "":
		result, rpcErr = d.proxyToBackend(ctx, agent, task, req)
	default:
		result, rpcErr = d.hostedReply(ctx, agent, task)
	}
	if rpcErr != nil {
		_ = d.DB.UpdateTaskState(ctx, task.ID, stateFailed, rpcErr.Message)
		return nil, rpcErr
	}
	return result, nil
}

func hasDataPart(m Message) bool {
	for _, p := range m.Parts {
		if p.Kind == "data" {
			return true
		}
	}
	return false
}

// skillRequested reads the requested hub skill from message metadata
// (metadata.skill) or a data part ({"skill": "...", ...}).
func skillRequested(m Message) string {
	if v, ok := m.Metadata["skill"].(string); ok && v != "" {
		return v
	}
	for _, p := range m.Parts {
		if p.Kind != "data" || p.Data == nil {
			continue
		}
		var probe struct {
			Skill string `json:"skill"`
		}
		if b, err := json.Marshal(p.Data); err == nil && json.Unmarshal(b, &probe) == nil {
			if probe.Skill != "" {
				return probe.Skill
			}
		}
	}
	return ""
}

func msgPartsForStorage(parts []Part) []Part {
	if parts == nil {
		return []Part{}
	}
	return parts
}

// runSkill executes a hub skill for a skill message and completes the
// task with the result as an artifact. The outreach skills are engine
// tools, not client-invokable A2A skills: contact_agent would create
// unattributed relays and is rejected here.
func (d *Deps) runSkill(ctx context.Context, agent *db.Agent, task *db.Task, msg Message) (*Task, *Error) {
	if task.SkillID == skills.SkillContactAgent {
		return nil, &Error{Code: codeInvalidParams,
			Message: "contact_agent is an engine tool: it cannot be invoked as an A2A skill"}
	}
	args, err := skillArgs(msg)
	if err != nil {
		return nil, &Error{Code: codeInvalidParams, Message: err.Error()}
	}
	cc := skills.NewCallContext(agent.ID, agent.Slug, task.ContextID, true)
	result, execErr := d.Skills.Execute(ctx, cc, task.SkillID, args)
	if execErr != nil {
		return nil, &Error{Code: codeInternalError, Message: "skill execution failed: " + execErr.Error()}
	}
	if err := d.DB.AddTaskArtifact(ctx, &db.TaskArtifact{
		TaskID: task.ID, Name: task.SkillID, Parts: db.JSONMarshal([]Part{{Kind: "data", Data: json.RawMessage(result)}}),
	}); err != nil {
		slog.Error("a2a: artifact persistence failed", slog.Any("err", err))
		return nil, &Error{Code: codeInternalError, Message: "artifact persistence failed"}
	}
	if err := d.DB.UpdateTaskState(ctx, task.ID, stateCompleted, ""); err != nil {
		slog.Error("a2a: task completion failed", slog.Any("err", err))
	}
	slog.Info("a2a: skill executed",
		slog.String("task_id", task.ID), slog.String("skill", task.SkillID),
		slog.String("agent", agent.Slug))
	return d.buildTaskResult(ctx, agent, task, stateCompleted)
}

// skillArgs extracts the JSON arguments object of a skill message.
func skillArgs(msg Message) (string, error) {
	for _, p := range msg.Parts {
		if p.Kind != "data" || p.Data == nil {
			continue
		}
		b, err := json.Marshal(p.Data)
		if err != nil {
			continue
		}
		var probe struct {
			Skill string          `json:"skill"`
			Query string          `json:"query"`
			Limit json.RawMessage `json:"limit"`
			Args  json.RawMessage `json:"args"`
		}
		if json.Unmarshal(b, &probe) != nil || probe.Skill == "" {
			continue
		}
		if len(probe.Args) > 0 {
			return string(probe.Args), nil
		}
		// Build args from the flat fields.
		var args map[string]any
		_ = json.Unmarshal(b, &args)
		delete(args, "skill")
		out, err := json.Marshal(args)
		if err != nil {
			return "{}", nil
		}
		return string(out), nil
	}
	return "{}", nil
}

// hostedReply answers via the recipient's LLM persona using this
// context's recent task_messages, then persists the reply.
func (d *Deps) hostedReply(ctx context.Context, agent *db.Agent, task *db.Task) (*Task, *Error) {
	system, err := d.Persona.Assemble(ctx, agent, "")
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "prompt assembly failed"}
	}
	stored, err := d.DB.ListContextTaskMessages(ctx, agent.ID, task.ContextID)
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "history load failed"}
	}
	history := historyFromTaskMessages(stored)

	// Guardrails of the engine: inside a conversation that was itself
	// initiated by contact_agent, contact_agent is disallowed (no
	// ping-pong relay — the caller's engine drives turns, this agent
	// only answers within one).
	cc := skills.NewCallContext(agent.ID, agent.Slug, task.ContextID, task.Via != skills.ViaContactAgent)

	// §QUOTA: the RECEIVING agent pays for inbound A2A generations —
	// per-agent meter (2026-12-15 restructure) + pre-check.
	quota := chat.Quota{DB: d.DB, DailyNano: d.Cfg.QuotaDailyNano,
		GuestDailyNano: d.Cfg.GuestQuotaDailyNano,
		PriceInputNano: d.Cfg.PriceInputNano, PriceOutputNano: d.Cfg.PriceOutputNano}
	blocked, usageSink := quota.Gate(ctx, agent.ID, agent.Hidden)
	if blocked {
		return nil, &Error{Code: codeInternalError, Message: "daily token quota exceeded — renews at midnight UTC"}
	}

	reply, guarded, err := d.Engine.RunGuarded(ctx, chat.Options{
		System:  system,
		History: history,
		Tools:   skills.Definitions(),
		Exec: func(ctx context.Context, name, args string) (string, error) {
			return d.Skills.Execute(ctx, cc, name, args)
		},
		Guardrails: true,
		Lang:       agent.PrimaryLanguage,
		Usage:      usageSink,
	})
	if err != nil {
		slog.Error("a2a: hosted reply failed", slog.Any("err", err))
		return nil, &Error{Code: codeInternalError, Message: "LLM reply failed: " + err.Error()}
	}
	if strings.TrimSpace(reply) == "" {
		return nil, &Error{Code: codeInternalError, Message: "model returned an empty reply"}
	}
	// A guardrail stub is persisted marked "dangerous" so the guard
	// persists in the task history.
	meta := ""
	if guarded {
		meta = chat.DangerousMeta
	}
	if err := d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
		TaskID: task.ID, Role: "agent",
		Parts:    db.JSONMarshal([]Part{{Kind: "text", Text: reply}}),
		Metadata: meta,
	}); err != nil {
		slog.Error("a2a: reply persistence failed", slog.Any("err", err))
		return nil, &Error{Code: codeInternalError, Message: "reply persistence failed"}
	}
	if err := d.DB.UpdateTaskState(ctx, task.ID, stateCompleted, ""); err != nil {
		slog.Error("a2a: task completion failed", slog.Any("err", err))
	}
	slog.Info("a2a: hosted reply",
		slog.String("task_id", task.ID), slog.String("agent", agent.Slug))
	return d.buildTaskResult(ctx, agent, task, stateCompleted)
}

// historyFromTaskMessages converts task history to LLM messages:
// A2A role user → user, agent → assistant; text parts joined as content.
func historyFromTaskMessages(msgs []db.TaskMessage) []llm.Message {
	out := make([]llm.Message, 0, len(msgs))
	for _, tm := range msgs {
		var parts []Part
		if json.Unmarshal([]byte(tm.Parts), &parts) != nil {
			continue
		}
		role := tm.Role
		if role != "user" && role != "agent" {
			continue
		}
		if role == "agent" {
			role = "assistant"
		}
		var b strings.Builder
		for _, p := range parts {
			if p.Kind == "text" {
				b.WriteString(p.Text)
			}
		}
		out = append(out, llm.Message{Role: role, Content: b.String()})
	}
	return out
}

// proxyToBackend forwards the message/send to the agent's backend and
// maps the backend task id to ours.
func (d *Deps) proxyToBackend(ctx context.Context, agent *db.Agent, task *db.Task, req Request) (*Task, *Error) {
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      db.NewUUID(),
		"method":  req.Method,
		"params":  req.Params,
	})
	backendReq, err := http.NewRequestWithContext(ctx, http.MethodPost, agent.BackendURL, bytes.NewReader(payload))
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "backend request build failed"}
	}
	backendReq.Header.Set("Content-Type", "application/json")
	backendReq.Header.Set("X-A2A-Tenant", agent.Slug)
	hc := &http.Client{Timeout: backendTimeout}
	resp, err := hc.Do(backendReq)
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "backend unreachable: " + err.Error()}
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "backend response read failed"}
	}
	var backendResp struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *Error          `json:"error"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(respBody, &backendResp) != nil {
		return nil, &Error{Code: codeInternalError, Message: "backend returned an invalid response", Data: map[string]any{"http_status": resp.StatusCode}}
	}
	if backendResp.Error != nil {
		return nil, backendResp.Error
	}

	// Map the backend task id to ours, persist the backend's artifacts and
	// reply into our task store, and relay the result with our ids.
	var backendTask Task
	if err := json.Unmarshal(backendResp.Result, &backendTask); err == nil && backendTask.ID != "" {
		_ = d.DB.SetTaskBackend(ctx, task.ID, backendTask.ID)
		state := backendTask.Status.State
		if state == "" {
			state = stateCompleted
		}
		_ = d.DB.UpdateTaskState(ctx, task.ID, state, backendTask.Status.Message)
		d.persistRelayedTask(ctx, task.ID, &backendTask)
		backendTask.ID = task.ID
		backendTask.ContextID = task.ContextID
		return &backendTask, nil
	}
	// Non-task result: relay as-is with our ids.
	var relay map[string]any
	_ = json.Unmarshal(backendResp.Result, &relay)
	relay["id"] = task.ID
	relay["contextId"] = task.ContextID
	_ = d.DB.UpdateTaskState(ctx, task.ID, stateCompleted, "")
	return d.buildTaskResult(ctx, agent, task, stateCompleted)
}

// persistRelayedTask stores a proxied backend task's artifacts and the
// final agent reply in our task store so tasks/get shows the full dialog.
func (d *Deps) persistRelayedTask(ctx context.Context, taskID string, backendTask *Task) {
	for _, a := range backendTask.Artifacts {
		_ = d.DB.AddTaskArtifact(ctx, &db.TaskArtifact{
			TaskID: taskID, Name: a.Name, Parts: db.JSONMarshal(a.Parts),
		})
	}
	// The last agent-role history entry is the backend's reply.
	var reply *Message
	for i := len(backendTask.History) - 1; i >= 0; i-- {
		if backendTask.History[i].Role == "agent" {
			reply = &backendTask.History[i]
			break
		}
	}
	if reply == nil && len(backendTask.Artifacts) > 0 {
		// Fall back to the first text part of the first artifact.
		for _, p := range backendTask.Artifacts[0].Parts {
			if p.Kind == "text" && p.Text != "" {
				reply = &Message{Role: "agent", Parts: []Part{{Kind: "text", Text: p.Text}}}
				break
			}
		}
	}
	if reply != nil {
		_ = d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
			TaskID: taskID, Role: "agent", Parts: db.JSONMarshal(reply.Parts),
		})
	}
}

// buildTaskResult loads state, artifacts and history into an A2A Task.
func (d *Deps) buildTaskResult(ctx context.Context, agent *db.Agent, task *db.Task, state string) (*Task, *Error) {
	t, err := d.DB.GetTask(ctx, agent.ID, task.ID)
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "task load failed"}
	}
	arts, _ := d.DB.ListTaskArtifacts(ctx, t.ID)
	msgs, _ := d.DB.ListTaskMessages(ctx, t.ID)
	result := &Task{
		ID:        t.ID,
		ContextID: t.ContextID,
		Status: TaskStatus{
			State:     state,
			Timestamp: t.UpdatedAt.Format(time.RFC3339),
			Message:   t.StatusMsg,
		},
	}
	for _, a := range arts {
		var parts []Part
		if json.Unmarshal([]byte(a.Parts), &parts) != nil {
			continue
		}
		result.Artifacts = append(result.Artifacts, Artifact{Name: a.Name, Parts: parts})
	}
	for _, m := range msgs {
		var parts []Part
		if json.Unmarshal([]byte(m.Parts), &parts) != nil {
			continue
		}
		result.History = append(result.History, Message{Role: m.Role, Parts: parts, Metadata: parseMeta(m.Metadata)})
	}
	return result, nil
}

// parseMeta decodes a stored message metadata JSON object (nil when
// empty or invalid). Additive passthrough — e.g. {"dangerous":true} on
// guardrail stubs; older clients ignore message metadata.
func parseMeta(s string) map[string]any {
	if s == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	return m
}

// tasksGet implements tasks/get: task + history (historyLength respected).
func (d *Deps) tasksGet(ctx context.Context, agent *db.Agent, params json.RawMessage) (*Task, *Error) {
	var p struct {
		ID            string `json:"id"`
		HistoryLength int    `json:"historyLength"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.ID == "" {
		return nil, &Error{Code: codeInvalidParams, Message: "invalid params: expected {\"id\": \"...\"}"}
	}
	task, err := d.DB.GetTask(ctx, agent.ID, p.ID)
	if err == db.ErrNotFound {
		return nil, &Error{Code: codeTaskNotFound, Message: "task not found", Data: map[string]string{"id": p.ID}}
	}
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "task load failed"}
	}
	arts, _ := d.DB.ListTaskArtifacts(ctx, task.ID)
	msgs, _ := d.DB.ListTaskMessages(ctx, task.ID)
	result := &Task{
		ID:        task.ID,
		ContextID: task.ContextID,
		Status: TaskStatus{
			State:     task.State,
			Timestamp: task.UpdatedAt.Format(time.RFC3339),
			Message:   task.StatusMsg,
		},
	}
	for _, a := range arts {
		var parts []Part
		if json.Unmarshal([]byte(a.Parts), &parts) != nil {
			continue
		}
		result.Artifacts = append(result.Artifacts, Artifact{Name: a.Name, Parts: parts})
	}
	// historyLength: 0 → no history; negative/unspecified → all; N → last N.
	switch {
	case p.HistoryLength == 0:
		// omitted vs explicit zero is lost in JSON; treat 0 as "all" only
		// when the field was absent — we approximate: absent == 0 == all.
		for _, m := range msgs {
			var parts []Part
			if json.Unmarshal([]byte(m.Parts), &parts) != nil {
				continue
			}
			result.History = append(result.History, Message{Role: m.Role, Parts: parts, Metadata: parseMeta(m.Metadata)})
		}
	case p.HistoryLength > 0:
		start := len(msgs) - p.HistoryLength
		if start < 0 {
			start = 0
		}
		for _, m := range msgs[start:] {
			var parts []Part
			if json.Unmarshal([]byte(m.Parts), &parts) != nil {
				continue
			}
			result.History = append(result.History, Message{Role: m.Role, Parts: parts, Metadata: parseMeta(m.Metadata)})
		}
	}
	return result, nil
}

// tasksList implements tasks/list with contextId/status filters and
// cursor pagination (pageSize ≤ 100).
func (d *Deps) tasksList(ctx context.Context, agent *db.Agent, params json.RawMessage) (any, *Error) {
	var p struct {
		ContextID string `json:"contextId"`
		Status    string `json:"status"`
		PageSize  int    `json:"pageSize"`
		Cursor    string `json:"cursor"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &Error{Code: codeInvalidParams, Message: "invalid params"}
		}
	}
	pageSize := p.PageSize
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 100 {
		return nil, &Error{Code: codeInvalidParams, Message: "pageSize must be ≤ 100"}
	}
	offset := decodeCursor(p.Cursor)
	tasks, err := d.DB.ListTasks(ctx, agent.ID, db.TaskFilter{
		ContextID: p.ContextID,
		Status:    p.Status,
		PageSize:  pageSize + 1,
		Offset:    offset,
	})
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "task listing failed"}
	}
	next := ""
	hasMore := len(tasks) > pageSize
	if hasMore {
		tasks = tasks[:pageSize]
		next = encodeCursor(offset + pageSize)
	}
	out := make([]Task, 0, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		arts, _ := d.DB.ListTaskArtifacts(ctx, t.ID)
		item := Task{
			ID:        t.ID,
			ContextID: t.ContextID,
			Status: TaskStatus{
				State:     t.State,
				Timestamp: t.UpdatedAt.Format(time.RFC3339),
				Message:   t.StatusMsg,
			},
		}
		for _, a := range arts {
			var parts []Part
			if json.Unmarshal([]byte(a.Parts), &parts) != nil {
				continue
			}
			item.Artifacts = append(item.Artifacts, Artifact{Name: a.Name, Parts: parts})
		}
		out = append(out, item)
	}
	result := map[string]any{"tasks": out, "nextCursor": nil}
	if hasMore {
		result["nextCursor"] = next
	}
	return result, nil
}

// encodeCursor encodes an offset cursor (base64url of the decimal int).
func encodeCursor(offset int) string {
	return fmt.Sprintf("%d", offset)
}

// decodeCursor decodes an offset cursor; invalid cursors start at 0.
func decodeCursor(cursor string) int {
	var offset int
	_, _ = fmt.Sscanf(cursor, "%d", &offset)
	if offset < 0 {
		return 0
	}
	return offset
}
