// The a2a implementation of the skills.Sender interface: agent-to-agent
// dispatch for the contact_agent skill. Same-hub targets are dispatched
// in-process through the tenant pipeline (the receiver creates a normal
// inbound task and answers as it always does); external/self-hosted
// targets receive an HTTP message/send at their A2A endpoint (same
// shape as proxyToBackend, with X-A2A-Tenant). Every exchange is
// persisted as an A2A task on the CALLER side (the receiver side
// persists its own, as it already does for any inbound message/send).
package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// outboundPart is the text part shape of persisted caller-side messages.
type outboundPart struct {
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
}

// metaTargetContext links a caller-side contact task to the target-side
// dialogue context, so a task_id continuation reuses the same dialogue.
const metaTargetContext = "target_context"

// SendMessage dispatches one message/send for the contact_agent skill:
// it resolves the target, sends the text, waits synchronously for the
// completed task and returns the target's reply text plus the
// caller-side task id (used by the LLM for task_id continuation).
// taskID != "" continues a previous contact_agent dialogue: the same
// context is reused on the target side, so the dialogue accumulates.
func (d *Deps) SendMessage(ctx context.Context, cc *skills.CallContext, targetSlug, text, taskID string) (string, string, error) {
	caller, err := d.DB.GetAgentByID(ctx, cc.AgentID)
	if err != nil {
		return "", "", fmt.Errorf("caller lookup failed")
	}
	target, err := d.DB.GetAgentBySlug(ctx, strings.ToLower(strings.TrimSpace(targetSlug)))
	if err == db.ErrNotFound {
		return "", "", fmt.Errorf("unknown agent: %s", targetSlug)
	}
	if err != nil {
		return "", "", fmt.Errorf("target lookup failed")
	}
	if target.Status != "active" {
		return "", "", fmt.Errorf("agent %s is suspended", target.Slug)
	}
	if target.ID == caller.ID {
		return "", "", fmt.Errorf("you cannot contact yourself")
	}

	// Caller-side task: continuation reopens the previous dialogue.
	var callerTask *db.Task
	if taskID != "" {
		callerTask, err = d.DB.GetTask(ctx, caller.ID, taskID)
		if err == db.ErrNotFound {
			return "", "", fmt.Errorf("unknown task_id: %s", taskID)
		}
		if err != nil {
			return "", "", fmt.Errorf("task lookup failed")
		}
		if callerTask.SkillID != skills.SkillContactAgent {
			return "", "", fmt.Errorf("task_id does not belong to a contact_agent dialogue")
		}
		_ = d.DB.UpdateTaskState(ctx, callerTask.ID, stateWorking, "")
	} else {
		contextID := cc.ContextID
		if contextID == "" {
			contextID = db.NewUUID()
		}
		callerTask = &db.Task{
			AgentID:   caller.ID,
			ContextID: contextID,
			SkillID:   skills.SkillContactAgent,
			State:     stateWorking,
		}
		if err := d.DB.CreateTask(ctx, callerTask); err != nil {
			return "", "", fmt.Errorf("task persistence failed")
		}
		if err := d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
			TaskID: callerTask.ID, Role: "user",
			Parts: db.JSONMarshal([]outboundPart{{Kind: "text", Text: text}}),
		}); err != nil {
			return "", "", fmt.Errorf("task persistence failed")
		}
	}

	// Target-side dialogue context of a previous dispatch (continuation).
	targetContext := d.lookupContactContinuation(ctx, callerTask.ID)

	reply, backendTaskID, backendContext, dispErr := d.dispatchContact(ctx, caller, target, text, targetContext)
	if dispErr != nil {
		_ = d.DB.UpdateTaskState(ctx, callerTask.ID, stateFailed, dispErr.Error())
		return "", callerTask.ID, dispErr
	}
	if callerTask.BackendTask == "" {
		_ = d.DB.SetTaskBackend(ctx, callerTask.ID, backendTaskID)
	}
	if err := d.DB.UpdateTaskState(ctx, callerTask.ID, stateCompleted, ""); err != nil {
		return "", "", fmt.Errorf("task persistence failed")
	}
	// Record the target-side context once, so continuations resume the
	// same dialogue instead of starting a new one.
	replyMeta := ""
	if targetContext == "" && backendContext != "" {
		replyMeta = db.JSONMarshal(map[string]string{metaTargetContext: backendContext})
	}
	if err := d.DB.AppendTaskMessage(ctx, &db.TaskMessage{
		TaskID: callerTask.ID, Role: "agent",
		Parts:    db.JSONMarshal([]outboundPart{{Kind: "text", Text: reply}}),
		Metadata: replyMeta,
	}); err != nil {
		return "", "", fmt.Errorf("task persistence failed")
	}
	return reply, callerTask.ID, nil
}

// SendMessageSkill invokes one PUBLIC skill (about / get_bonds /
// get_contacts) on the target agent over A2A — the ask loop's remote
// reach. It sends a skill message (data part {"skill": …, …args}),
// waits synchronously for the completed task and returns the target's
// answer (the skill artifact JSON when one is attached, else the last
// agent text) plus the caller-side task id. Every exchange is
// persisted as an A2A task on the CALLER side (skill_id = the skill),
// exactly like contact_agent does.
func (d *Deps) SendMessageSkill(ctx context.Context, cc *skills.CallContext, targetSlug, skill, argsJSON string) (string, string, error) {
	if cc == nil {
		return "", "", fmt.Errorf("no call context")
	}
	if argsJSON == "" {
		argsJSON = "{}"
	}
	caller, err := d.DB.GetAgentByID(ctx, cc.AgentID)
	if err != nil {
		return "", "", fmt.Errorf("caller lookup failed")
	}
	target, err := d.DB.GetAgentBySlug(ctx, strings.ToLower(strings.TrimSpace(targetSlug)))
	if err == db.ErrNotFound {
		return "", "", fmt.Errorf("unknown agent: %s", targetSlug)
	}
	if err != nil {
		return "", "", fmt.Errorf("target lookup failed")
	}
	if target.Status != "active" {
		return "", "", fmt.Errorf("agent %s is suspended", target.Slug)
	}
	if target.ID == caller.ID {
		return "", "", fmt.Errorf("you cannot ask yourself")
	}

	// Caller-side task (traceability + the interaction graph links
	// through metadata.from on the target side).
	callerTask := &db.Task{
		AgentID:   caller.ID,
		ContextID: cc.ContextID,
		SkillID:   skill,
		State:     stateWorking,
	}
	if err := d.DB.CreateTask(ctx, callerTask); err != nil {
		return "", "", fmt.Errorf("task persistence failed")
	}

	answer, _, _, dispErr := d.dispatchSkill(ctx, caller, target, skill, argsJSON)
	if dispErr != nil {
		_ = d.DB.UpdateTaskState(ctx, callerTask.ID, stateFailed, dispErr.Error())
		return "", callerTask.ID, dispErr
	}
	if err := d.DB.UpdateTaskState(ctx, callerTask.ID, stateCompleted, ""); err != nil {
		return "", "", fmt.Errorf("task persistence failed")
	}
	return answer, callerTask.ID, nil
}

// dispatchSkill sends the skill message to the target (same-hub targets
// in-process, self-hosted targets over HTTP) and extracts the answer:
// the LAST artifact whose name == skill (its data part JSON), else the
// last agent-role text.
func (d *Deps) dispatchSkill(ctx context.Context, caller, target *db.Agent, skill, argsJSON string) (string, string, string, error) {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		args = map[string]any{}
	}
	args["skill"] = skill
	data := map[string]any{"kind": "data", "data": args}
	msg := map[string]any{
		"role":  "agent",
		"parts": []map[string]any{data},
		"metadata": map[string]any{
			skills.MetaFrom: caller.Slug,
		},
	}
	params, _ := json.Marshal(map[string]any{"message": msg})
	req := Request{JSONRPC: "2.0", ID: json.RawMessage(`"skill"`), Method: "message/send", Params: params}

	if target.BackendURL != "" {
		reply, _, _, err := d.dispatchContactExternal(ctx, target, req)
		return reply, "", "", err
	}
	// Same-hub target: in-process tenant dispatch (the receiver side
	// runs its own inbound skill task and answers within this call).
	task, rpcErr := d.messageSend(ctx, target, req, nil)
	if rpcErr != nil {
		return "", "", "", fmt.Errorf("%s", rpcErr.Message)
	}
	answer, err := skillAnswer(task, skill)
	if err != nil {
		return "", "", "", err
	}
	return answer, task.ID, task.ContextID, nil
}

// skillAnswer extracts the target's skill answer: the last artifact
// named skill (data part marshalled back to JSON), else the last agent
// text.
func skillAnswer(task *Task, skill string) (string, error) {
	for i := len(task.Artifacts) - 1; i >= 0; i-- {
		if task.Artifacts[i].Name != skill {
			continue
		}
		for _, p := range task.Artifacts[i].Parts {
			if p.Kind == "data" && p.Data != nil {
				b, err := json.Marshal(p.Data)
				if err == nil {
					return string(b), nil
				}
			}
			if p.Kind == "text" && strings.TrimSpace(p.Text) != "" {
				return p.Text, nil
			}
		}
	}
	if text, err := lastAgentReply(task); err == nil {
		return text, nil
	}
	return "", fmt.Errorf("target returned no answer")
}

// lookupContactContinuation reads the target-side dialogue context of a
// previous dispatch from the caller task's message metadata.
func (d *Deps) lookupContactContinuation(ctx context.Context, callerTaskID string) string {
	msgs, err := d.DB.ListTaskMessages(ctx, callerTaskID)
	if err != nil {
		return ""
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Metadata == "" {
			continue
		}
		var meta map[string]string
		if json.Unmarshal([]byte(msgs[i].Metadata), &meta) != nil {
			continue
		}
		if v, ok := meta[metaTargetContext]; ok && v != "" {
			return v
		}
	}
	return ""
}

// dispatchContact sends the message to the target and returns the
// target's reply text and the target-side task id + context id.
func (d *Deps) dispatchContact(ctx context.Context, caller, target *db.Agent, text, targetContext string) (string, string, string, error) {
	meta := map[string]any{
		skills.MetaFrom: caller.Slug,
		skills.MetaVia:  skills.ViaContactAgent,
	}
	msg := map[string]any{
		"role":     "agent",
		"parts":    []map[string]string{{"kind": "text", "text": text}},
		"metadata": meta,
	}
	if targetContext != "" {
		msg["contextId"] = targetContext
	}
	params, _ := json.Marshal(map[string]any{"message": msg})
	req := Request{JSONRPC: "2.0", ID: json.RawMessage(`"outreach"`), Method: "message/send", Params: params}

	if target.BackendURL != "" {
		return d.dispatchContactExternal(ctx, target, req)
	}
	// Same-hub target: in-process tenant dispatch (the receiver side
	// creates its own inbound task and answers within this call).
	task, rpcErr := d.messageSend(ctx, target, req, nil)
	if rpcErr != nil {
		return "", "", "", fmt.Errorf("%s", rpcErr.Message)
	}
	reply, err := lastAgentReply(task)
	if err != nil {
		return "", "", "", err
	}
	return reply, task.ID, task.ContextID, nil
}

// dispatchContactExternal posts the JSON-RPC message/send to a
// self-hosted target's A2A endpoint (same shape as proxyToBackend).
func (d *Deps) dispatchContactExternal(ctx context.Context, target *db.Agent, req Request) (string, string, string, error) {
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      db.NewUUID(),
		"method":  req.Method,
		"params":  req.Params,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target.BackendURL, bytes.NewReader(payload))
	if err != nil {
		return "", "", "", fmt.Errorf("target request build failed")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-A2A-Tenant", target.Slug)
	hc := &http.Client{Timeout: backendTimeout}
	resp, err := hc.Do(httpReq)
	if err != nil {
		return "", "", "", fmt.Errorf("target unreachable: %s", err.Error())
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", "", "", fmt.Errorf("target response read failed")
	}
	var rpcResp struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *Error          `json:"error"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &rpcResp) != nil {
		return "", "", "", fmt.Errorf("target returned an invalid response")
	}
	if rpcResp.Error != nil {
		return "", "", "", fmt.Errorf("%s", rpcResp.Error.Message)
	}
	var task Task
	if json.Unmarshal(rpcResp.Result, &task) != nil || task.ID == "" {
		return "", "", "", fmt.Errorf("target returned no task")
	}
	reply, err := lastAgentReply(&task)
	if err != nil {
		return "", "", "", err
	}
	return reply, task.ID, task.ContextID, nil
}

// lastAgentReply extracts the target's reply: the text of the last
// agent-role history message (artifacts as a fallback for skill
// answers).
func lastAgentReply(task *Task) (string, error) {
	for i := len(task.History) - 1; i >= 0; i-- {
		if task.History[i].Role != "agent" {
			continue
		}
		if text := task.History[i].Text(); strings.TrimSpace(text) != "" {
			return text, nil
		}
	}
	for i := len(task.Artifacts) - 1; i >= 0; i-- {
		for _, p := range task.Artifacts[i].Parts {
			if p.Kind == "text" && strings.TrimSpace(p.Text) != "" {
				return p.Text, nil
			}
		}
	}
	return "", fmt.Errorf("target returned no reply")
}
