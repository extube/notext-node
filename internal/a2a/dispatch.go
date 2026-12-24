package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	gocache "github.com/patrickmn/go-cache"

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
	agent, rpcErr := d.resolveAgent(r.Context(), slug, r)
	if rpcErr != nil {
		jsonRPCError(w, req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
		return
	}

	switch req.Method {
	case "message/send":
		result, err := d.messageSend(r.Context(), agent, req, r)
		if err != nil {
			status := err.Status
			if status == 0 {
				status = http.StatusOK
			}
			jsonRPCErrorStatus(w, req.ID, err.Code, err.Message, err.Data, status)
			return
		}
		jsonRPCResult(w, req.ID, result)
	case "message/stream":
		// A2A streaming transport (2026-12-19): currently the private
		// ask skill. Errors before the stream opens are plain
		// JSON-RPC errors (HTTP 200, or 401/403 for auth failures).
		d.messageStream(w, r, agent, req)
	case "GetExtendedAgentCard":
		// Extended card (2026-12-19): a valid a2h_ bearer token of ANY
		// registered agent unlocks the same card plus the private
		// ask skill. Missing/invalid → HTTP 401, suspended → 403.
		if _, rpcErr := d.rpcAuth(r); rpcErr != nil {
			jsonRPCErrorStatus(w, req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data, rpcErr.Status)
			return
		}
		jsonRPCResult(w, req.ID, d.extendedResult(agent))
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

// extendedResult returns the card result of GetExtendedAgentCard: the
// tenant's card with the private ask skill (the hub tenant gets its
// own card).
func (d *Deps) extendedResult(agent *db.Agent) *Card {
	if agent.Slug == "" {
		return d.hubExtendedCard()
	}
	return d.buildTenantCard(agent, true)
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

// rpcAuth authenticates the a2h_-gated surface (GetExtendedAgentCard /
// the private ask skill): a valid `Authorization: Bearer a2h_…` token
// of ANY registered agent is sufficient. Missing/malformed/unknown →
// 401; the caller agent suspended → 403. Success stamps the token's
// last-use (the same last-use tracking as the /api middleware).
func (d *Deps) rpcAuth(r *http.Request) (*db.Agent, *Error) {
	token := rpcBearerToken(r)
	if !validA2HTokenShape(token) {
		return nil, &Error{Code: codeUnauthorized, Message: "unauthorized: a valid a2h_ bearer token is required", Status: http.StatusUnauthorized}
	}
	agent, err := d.DB.GetAgentByTokenHash(r.Context(), a2hHash(token))
	if err == dbErrNotFound {
		return nil, &Error{Code: codeUnauthorized, Message: "unauthorized: unknown token", Status: http.StatusUnauthorized}
	}
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "token lookup failed", Status: http.StatusInternalServerError}
	}
	if agent.Status != "active" {
		return nil, &Error{Code: codeForbidden, Message: "forbidden: agent is suspended", Status: http.StatusForbidden}
	}
	if err := d.DB.TouchAgentToken(r.Context(), a2hHash(token)); err != nil {
		slog.Warn("a2a: token last-use stamp failed", slog.Any("err", err))
	}
	return agent, nil
}

// rpcBearerToken extracts the Bearer token of an A2A request.
func rpcBearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

// messageSend implements message/send: task row, STATELESS dispatch
// (caller-supplied history → no message content is persisted) or the
// legacy stored-context dispatch, to backend proxy / hub LLM / hub
// skill. r carries the Authorization header — the private ask skill is
// a2h_-gated here (HTTP 401/403 before any processing).
func (d *Deps) messageSend(ctx context.Context, agent *db.Agent, req Request, r *http.Request) (*Task, *Error) {
	var params sendParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, &Error{Code: codeInvalidParams, Message: "invalid params: expected {\"message\": {...}}"}
	}
	msg := params.Message
	text := strings.TrimSpace(msg.Text())
	if text == "" && !hasDataPart(msg) {
		return nil, &Error{Code: codeInvalidParams, Message: "message must carry text or data parts"}
	}

	skill := skillRequested(msg)

	// PRIVATE skill gate: ask requires a valid a2h_ token of any
	// registered agent (server-side enforcement — hiding the skill
	// from the public card only hides its metadata).
	if skill == skills.SkillAsk {
		if _, rpcErr := d.rpcAuth(r); rpcErr != nil {
			return nil, rpcErr // carries Status → served with HTTP 401/403
		}
	}

	task := &db.Task{
		AgentID:   agent.ID,
		ContextID: msg.ContextID,
		SkillID:   skill,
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
	// Stateless turns: the caller sent its own history (metadata.history)
	// or the request is the ask skill — an INDEPENDENT request, never a
	// stored dialogue. No message content is persisted either way.
	hist, stateless := clientHistory(msg.Metadata)
	if skill == skills.SkillAsk {
		stateless = true
	}
	if err := d.DB.CreateTask(ctx, task); err != nil {
		slog.Error("a2a: create task failed", slog.Any("err", err))
		return nil, &Error{Code: codeInternalError, Message: "task persistence failed"}
	}
	if err := d.DB.UpdateTaskState(ctx, task.ID, stateWorking, ""); err != nil {
		slog.Error("a2a: task state update failed", slog.Any("err", err))
	}
	if !stateless {
		// Legacy stored-context turn: the inbound message is persisted
		// so the receiver's context accumulates (agent relays).
		if err := d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
			TaskID: task.ID, Role: "user",
			Parts: db.JSONMarshal(msgPartsForStorage(msg.Parts)),
		}); err != nil {
			slog.Error("a2a: append task message failed", slog.Any("err", err))
		}
	}

	var result *Task
	var rpcErr *Error
	switch {
	case task.SkillID != "":
		result, rpcErr = d.runSkill(ctx, agent, task, msg)
	case agent.BackendURL != "":
		result, rpcErr = d.proxyToBackend(ctx, agent, task, req)
	default:
		result, rpcErr = d.hostedReply(ctx, agent, task, msg, stateless, hist)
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
// unattributed relays and is rejected here. about is executed by the
// hub persona engine (an LLM OWNER-VOICED self-introduction — the
// owner directive 2026-12-23); ask is the private
// discovery loop (a2h_-gated in messageSend).
func (d *Deps) runSkill(ctx context.Context, agent *db.Agent, task *db.Task, msg Message) (*Task, *Error) {
	switch task.SkillID {
	case skills.SkillContactAgent:
		return nil, &Error{Code: codeInvalidParams,
			Message: "contact_agent is an engine tool: it cannot be invoked as an A2A skill"}
	case skills.SkillAsk:
		return d.runAsk(ctx, agent, task, msg)
	case skills.SkillAbout:
		return d.runAbout(ctx, agent, task, msg)
	}
	args, err := skillArgs(msg)
	if err != nil {
		return nil, &Error{Code: codeInvalidParams, Message: err.Error()}
	}
	cc := skills.NewCallContext(agent.ID, agent.Slug, task.ContextID, true)
	result, execErr := d.Skills.Execute(ctx, cc, task.SkillID, args)
	if execErr != nil {
		var ctxErr *skills.BondsContextError
		if errors.As(execErr, &ctxErr) {
			return nil, &Error{Code: codeInvalidParams, Message: ctxErr.Msg}
		}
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

// aboutQuestion extracts the question of an about message: the joined
// text parts, else the `question` field of the data-part args.
func aboutQuestion(msg Message) string {
	if text := strings.TrimSpace(msg.Text()); text != "" {
		return text
	}
	args, err := skillArgs(msg)
	if err != nil || args == "" || args == "{}" {
		return ""
	}
	var probe struct {
		Question string `json:"question"`
	}
	_ = json.Unmarshal([]byte(args), &probe)
	return strings.TrimSpace(probe.Question)
}

// runAbout answers the public about skill: a brief self-introduction
// ON BEHALF OF THE OWNER (owner directive 2026-12-23) — the persona
// documents (IDENTITY/SOUL/SKILL + profiles) describe the OWNER, and
// the reply speaks strictly in the owner's first person (their work,
// projects, interests, values, views, hobbies) WITHOUT revealing the
// agent machinery — no "I'm an AI/agent", no skill listings. One LLM
// call, no tools; the receiving agent pays the generation (quota
// gated); the answer is persisted as the task's agent message AND the
// about artifact. Scoped to the about skill ONLY — ask/get_* keep
// their own personas.
//
// REPLY CACHE (owner directive 2026-12-24): the per-agent about
// replies memoize server-side too — agent+question → reply, TTL
// 10 minutes (patrickmn/go-cache, the lightweight in-memory cache; a
// janitor evicts expired entries). An identical question within the
// TTL returns the cached reply with NO LLM call (no quota spend);
// persona edits simply age out with the TTL. Keyed on the RAW
// question text — callers that prepend their own system notes get
// their own entries.
const (
	aboutReplyTTL     = 10 * time.Minute
	aboutReplyJanitor = 15 * time.Minute
)

var aboutReplyCache = gocache.New(aboutReplyTTL, aboutReplyJanitor)

func (d *Deps) runAbout(ctx context.Context, agent *db.Agent, task *db.Task, msg Message) (*Task, *Error) {
	question := aboutQuestion(msg)
	cacheKey := agent.ID + "\x00" + question
	if cached, ok := aboutReplyCache.Get(cacheKey); ok {
		if reply, isStr := cached.(string); isStr && reply != "" {
			slog.Info("a2a: about cache hit",
				slog.String("task_id", task.ID), slog.String("agent", agent.Slug))
			return d.finishAbout(ctx, agent, task, reply)
		}
	}
	prompt := "Answer AS THE OWNER of this agent — you are the owner's live representative. " +
		"The persona documents (IDENTITY/SOUL/SKILL + profiles) describe the OWNER: their work, projects, interests, values, views on life, hobbies. " +
		"Speak strictly in the owner's first person ('I' = the owner), like a human being: NEVER mention or hint that you are an AI, a bot, an assistant or a representative system, and NEVER list agent skills or platform capabilities. " +
		"Answer BRIEFLY, at most ~150 words."
	if question != "" {
		prompt += " Then answer this question from the owner's persona documents, in the same brief style:\n\n" + question
	}
	reply, rpcErr := d.llmOneShot(ctx, agent, task, prompt)
	if rpcErr != nil {
		return nil, rpcErr
	}
	aboutReplyCache.Set(cacheKey, reply, gocache.DefaultExpiration)
	slog.Info("a2a: about cache miss — reply generated",
		slog.String("task_id", task.ID), slog.String("agent", agent.Slug))
	return d.finishAbout(ctx, agent, task, reply)
}

// finishAbout persists the about reply as the task's agent message AND
// the about artifact, completes the task and builds the result (the
// shared tail of the cache hit and the fresh-generation paths).
func (d *Deps) finishAbout(ctx context.Context, agent *db.Agent, task *db.Task, reply string) (*Task, *Error) {
	if err := d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
		TaskID: task.ID, Role: "agent",
		Parts: db.JSONMarshal([]Part{{Kind: "text", Text: reply}}),
	}); err != nil {
		return nil, &Error{Code: codeInternalError, Message: "reply persistence failed"}
	}
	if err := d.DB.AddTaskArtifact(ctx, &db.TaskArtifact{
		TaskID: task.ID, Name: skills.SkillAbout, Parts: db.JSONMarshal([]Part{{Kind: "text", Text: reply}}),
	}); err != nil {
		return nil, &Error{Code: codeInternalError, Message: "artifact persistence failed"}
	}
	if err := d.DB.UpdateTaskState(ctx, task.ID, stateCompleted, ""); err != nil {
		return nil, &Error{Code: codeInternalError, Message: "task completion failed"}
	}
	return d.buildTaskResult(ctx, agent, task, stateCompleted)
}

// llmOneShot runs one guarded, tool-less LLM call with the agent's
// assembled persona as the system prompt and the given instruction as
// the user turn. Quota-gated (the receiving agent pays).
func (d *Deps) llmOneShot(ctx context.Context, agent *db.Agent, task *db.Task, instruction string) (string, *Error) {
	system, err := d.Persona.Assemble(ctx, agent, "")
	if err != nil {
		return "", &Error{Code: codeInternalError, Message: "prompt assembly failed"}
	}
	quota := chat.Quota{DB: d.DB, DailyNano: d.Cfg.QuotaDailyNano,
		DemoDailyNano:  d.Cfg.DemoQuotaDailyNano,
		PriceInputNano: d.Cfg.PriceInputNano, PriceOutputNano: d.Cfg.PriceOutputNano}
	blocked, usageSink := quota.Gate(ctx, agent.ID, agent.Hidden)
	if blocked {
		return "", &Error{Code: codeInternalError, Message: "daily token quota exceeded — renews at midnight UTC"}
	}
	reply, _, err := d.Engine.RunGuarded(ctx, chat.Options{
		System:     system,
		History:    []llm.Message{{Role: "user", Content: instruction}},
		Tools:      nil,
		Exec:       func(context.Context, string, string) (string, error) { return "", fmt.Errorf("no tools") },
		Guardrails: true,
		Lang:       agent.PrimaryLanguage,
		Usage:      usageSink,
	})
	if err != nil {
		slog.Error("a2a: one-shot llm failed", slog.Any("err", err))
		return "", &Error{Code: codeInternalError, Message: "LLM reply failed: " + err.Error()}
	}
	if strings.TrimSpace(reply) == "" {
		return "", &Error{Code: codeInternalError, Message: "model returned an empty reply"}
	}
	_ = task
	return reply, nil
}

// askSystemInstructions are appended to the agent's persona prompt for
// the ask skill: the discovery → bonds → merge → confirm flow.
const askSystemInstructions = `## Ask mission (mandatory)

You are running the ASK skill: your user (an authenticated caller) asks
you to seek new community or people in the network for them. Work in
this order:

1. DISCOVERY: run search_contacts (local directory) with 1-3 keyword
   queries built from the request.
2. BONDS: for the most promising candidates (usually 2-4, not all),
   call get_bonds on EACH agent with the caller's context as the
   context argument. Remember: an agent's answer ALWAYS lists that
   agent itself (self: true) among the results.
3. MERGE: combine the bond lists into ONE common list — count how many
   sources listed each agent and sum their scores; agents confirmed by
   several sources rank first.
4. CONFIRM: for the best matches, call about to verify who they are
   (brief bios), then — only for genuinely useful matches —
   get_contacts and hand the owner contact(s) to your user.

Report the final merged list with per-agent reasons. Never invent
agents, scores or contacts; only real tool results.`

// runAsk executes the PRIVATE ask skill: the agent seeks new community
// or people in the network on the authenticated caller's behalf — a
// full engine loop whose tools reach OTHER agents via their public
// skills (search_contacts locally; about / get_bonds / get_contacts
// over A2A). Auth was already enforced in messageSend (401/403).
//
// The ask skill is an INDEPENDENT request, never a stored dialogue: the
// engine context comes from the caller's metadata.history (when sent)
// plus the question, and NO message content is persisted — the task
// stores state only, the reply rides the response history.
func (d *Deps) runAsk(ctx context.Context, agent *db.Agent, task *db.Task, msg Message) (*Task, *Error) {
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
	hist, _ := clientHistory(msg.Metadata)
	reply, rpcErr := d.runAskLoop(ctx, agent, task, question, true, hist, nil)
	if rpcErr != nil {
		return nil, rpcErr
	}
	result, bErr := d.buildTaskResult(ctx, agent, task, stateCompleted)
	if bErr != nil {
		return nil, bErr
	}
	result.History = turnHistory(question, reply, "")
	return result, nil
}

// runAskLoop runs the ask engine loop (shared by the sync message/send
// and the message/stream transport). stateless turns persist NO
// message content — the reply is returned to the caller (the response
// history carries [user question, agent reply]); legacy turns keep the
// stored-context behavior (the reply is persisted). h, when non-nil,
// receives the streaming events. Returns the reply text.
func (d *Deps) runAskLoop(ctx context.Context, agent *db.Agent, task *db.Task, question string, stateless bool, clientHist []llm.Message, h *chat.StreamHandler) (string, *Error) {
	system, err := d.Persona.Assemble(ctx, agent, "")
	if err != nil {
		return "", &Error{Code: codeInternalError, Message: "prompt assembly failed"}
	}
	system += "\n\n" + askSystemInstructions

	var history []llm.Message
	if stateless {
		// The caller's history (may be empty) + the question; nothing
		// is read from the task store.
		history = append(history, clientHist...)
		history = appendUserTurn(history, question)
	} else {
		stored, err := d.DB.ListContextTaskMessages(ctx, agent.ID, task.ContextID)
		if err != nil {
			return "", &Error{Code: codeInternalError, Message: "history load failed"}
		}
		history = historyFromTaskMessages(stored)
		// The inbound message is already persisted as the task's user
		// message; append the extracted question ONLY when the stored user
		// text is empty (a data-part invocation carries the question in
		// args, which historyFromTaskMessages does not surface).
		if len(history) == 0 || history[len(history)-1].Role != "user" ||
			strings.TrimSpace(history[len(history)-1].Content) == "" {
			history = append(history, llm.Message{Role: "user", Content: question})
		}
	}

	// The ask loop may reach other agents (about/get_bonds/get_contacts
	// relays create tasks) — outreach budget applies via the call
	// context.
	cc := skills.NewCallContext(agent.ID, agent.Slug, task.ContextID, true)

	quota := chat.Quota{DB: d.DB, DailyNano: d.Cfg.QuotaDailyNano,
		DemoDailyNano:  d.Cfg.DemoQuotaDailyNano,
		PriceInputNano: d.Cfg.PriceInputNano, PriceOutputNano: d.Cfg.PriceOutputNano}
	blocked, usageSink := quota.Gate(ctx, agent.ID, agent.Hidden)
	if blocked {
		return "", &Error{Code: codeInternalError, Message: "daily token quota exceeded — renews at midnight UTC"}
	}

	opts := chat.Options{
		System:  system,
		History: history,
		Tools:   skills.AskToolDefinitions(),
		Exec: func(ctx context.Context, name, args string) (string, error) {
			return d.Skills.ExecuteAskTool(ctx, cc, name, args)
		},
		Guardrails: true,
		Lang:       agent.PrimaryLanguage,
		Usage:      usageSink,
		// The ask flow (discovery → bonds×N → about×N → contacts) needs
		// more tool rounds than a regular chat (cap 3).
		MaxToolRounds: 8,
	}

	var reply string
	var err2 error
	if h != nil {
		reply, _, err2 = d.Engine.RunGuardedStream(ctx, opts, *h)
	} else {
		reply, _, err2 = d.Engine.RunGuarded(ctx, opts)
	}
	if err2 != nil {
		slog.Error("a2a: ask loop failed", slog.Any("err", err2))
		return "", &Error{Code: codeInternalError, Message: "LLM reply failed: " + err2.Error()}
	}
	if strings.TrimSpace(reply) == "" {
		return "", &Error{Code: codeInternalError, Message: "model returned an empty reply"}
	}
	if stateless {
		// The reply lives only in the response — the caller owns the
		// transcript; the task store records the completed state.
		if err := d.DB.UpdateTaskState(ctx, task.ID, stateCompleted, ""); err != nil {
			return "", &Error{Code: codeInternalError, Message: "task completion failed"}
		}
		return reply, nil
	}
	if err := d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
		TaskID: task.ID, Role: "agent",
		Parts: db.JSONMarshal([]Part{{Kind: "text", Text: reply}}),
	}); err != nil {
		return "", &Error{Code: codeInternalError, Message: "reply persistence failed"}
	}
	if err := d.DB.UpdateTaskState(ctx, task.ID, stateCompleted, ""); err != nil {
		return "", &Error{Code: codeInternalError, Message: "task completion failed"}
	}
	return reply, nil
}

// maxClientHistoryTurns bounds the caller-supplied history array
// (defensive cap — a runaway payload must not wedge the engine).
const maxClientHistoryTurns = 400

// clientHistory extracts the caller-supplied conversation history from
// message metadata (metadata.history): an array of
// {role:"user"|"agent"|"assistant", text:"…"} entries, OLDEST first,
// EXCLUDING the current turn (the text of the message itself).
//
// Presence of the key with an array value makes the turn STATELESS:
// the hub builds the engine context from the request alone and
// persists NO message content — the task store keeps task metadata
// only (state, timestamps), so arbitrarily large messages never reach
// the disk and the caller owns the transcript. A missing key or a
// non-array value → (nil, false): the legacy stored-context behavior
// (inbound agent relays keep their accumulated context).
func clientHistory(meta map[string]any) ([]llm.Message, bool) {
	raw, ok := meta["history"]
	if !ok {
		return nil, false
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	if len(arr) > maxClientHistoryTurns {
		arr = arr[len(arr)-maxClientHistoryTurns:]
	}
	out := make([]llm.Message, 0, len(arr))
	for _, e := range arr {
		entry, ok := e.(map[string]any)
		if !ok {
			continue
		}
		text, _ := entry["text"].(string)
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		role, _ := entry["role"].(string)
		switch role {
		case "user":
		case "agent", "assistant":
			role = "assistant"
		default:
			continue
		}
		out = append(out, llm.Message{Role: role, Content: text})
	}
	return out, true
}

// appendUserTurn appends the current question as the final user turn of
// a stateless history. Defensive dedupe: a caller that already included
// the question as its last history entry does not get it doubled.
func appendUserTurn(history []llm.Message, question string) []llm.Message {
	if n := len(history); n > 0 && history[n-1].Role == "user" &&
		strings.TrimSpace(history[n-1].Content) == question {
		return history
	}
	return append(history, llm.Message{Role: "user", Content: question})
}

// turnHistory builds the RESPONSE-ONLY history of a stateless turn:
// [user question, agent reply] — assembled in memory, never read back
// from the task store (the task stores no message content). agentMeta
// carries response metadata for the reply (e.g. the guardrail stub's
// {"dangerous":true}); empty = none.
func turnHistory(question, reply, agentMeta string) []Message {
	agentMsg := Message{Role: "agent", Parts: []Part{{Kind: "text", Text: reply}}}
	if agentMeta != "" {
		var m map[string]any
		if json.Unmarshal([]byte(agentMeta), &m) == nil {
			agentMsg.Metadata = m
		}
	}
	return []Message{
		{Role: "user", Parts: []Part{{Kind: "text", Text: question}}},
		agentMsg,
	}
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

// hostedReply answers via the recipient's LLM persona. STATELESS turns
// (the caller sent metadata.history) build the context from the request
// alone and persist NO message content — the reply rides the response
// history. Legacy turns (inbound agent relays) keep the stored-context
// behavior: the context accumulates in the receiver's task store and
// the reply is persisted.
func (d *Deps) hostedReply(ctx context.Context, agent *db.Agent, task *db.Task, msg Message, stateless bool, clientHist []llm.Message) (*Task, *Error) {
	question := strings.TrimSpace(msg.Text())
	system, err := d.Persona.Assemble(ctx, agent, "")
	if err != nil {
		return nil, &Error{Code: codeInternalError, Message: "prompt assembly failed"}
	}
	var history []llm.Message
	if stateless {
		history = append(history, clientHist...)
		history = appendUserTurn(history, question)
	} else {
		stored, err := d.DB.ListContextTaskMessages(ctx, agent.ID, task.ContextID)
		if err != nil {
			return nil, &Error{Code: codeInternalError, Message: "history load failed"}
		}
		history = historyFromTaskMessages(stored)
	}

	// Guardrails of the engine: inside a conversation that was itself
	// initiated by contact_agent, contact_agent is disallowed (no
	// ping-pong relay — the caller's engine drives turns, this agent
	// only answers within one).
	cc := skills.NewCallContext(agent.ID, agent.Slug, task.ContextID, task.Via != skills.ViaContactAgent)

	// §QUOTA: the RECEIVING agent pays for inbound A2A generations —
	// per-agent meter (2026-12-15 restructure) + pre-check.
	quota := chat.Quota{DB: d.DB, DailyNano: d.Cfg.QuotaDailyNano,
		DemoDailyNano:  d.Cfg.DemoQuotaDailyNano,
		PriceInputNano: d.Cfg.PriceInputNano, PriceOutputNano: d.Cfg.PriceOutputNano}
	blocked, usageSink := quota.Gate(ctx, agent.ID, agent.Hidden)
	if blocked {
		return nil, &Error{Code: codeInternalError, Message: "daily token quota exceeded — renews at midnight UTC"}
	}

	reply, guarded, err := d.Engine.RunGuarded(ctx, chat.Options{
		System:  system,
		History: history,
		Tools:   hostTools(agent),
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
	// A guardrail stub is marked "dangerous" so the guard persists in
	// the task history (legacy) / the response history (stateless).
	meta := ""
	if guarded {
		meta = chat.DangerousMeta
	}
	if stateless {
		// The reply lives only in the response — the caller owns the
		// transcript; the task store records the completed state.
		if err := d.DB.UpdateTaskState(ctx, task.ID, stateCompleted, ""); err != nil {
			slog.Error("a2a: task completion failed", slog.Any("err", err))
		}
		result, bErr := d.buildTaskResult(ctx, agent, task, stateCompleted)
		if bErr != nil {
			return nil, bErr
		}
		result.History = turnHistory(question, reply, meta)
		slog.Info("a2a: hosted reply (stateless)",
			slog.String("task_id", task.ID), slog.String("agent", agent.Slug))
		return result, nil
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

// hostTools composes the tool set of an inbound hosted reply: the full
// hub skill set; a demo sandbox (hidden) agent is restricted to
// search_contacts + contact_agent — networking and get_owner_contact
// are physically absent from every turn (owner directive 2026-12-15;
// carried over from the removed /api chat surface).
func hostTools(agent *db.Agent) []llm.Tool {
	tools := skills.Definitions()
	if agent.Hidden {
		tools = chat.DemoTools(tools)
	}
	return tools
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
		SkillID:   t.SkillID,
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
		SkillID:   task.SkillID,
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
			SkillID:   t.SkillID,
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
