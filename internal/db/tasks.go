package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Task is one A2A task of an agent.
type Task struct {
	ID            string    `json:"id"`
	AgentID       string    `json:"agent_id"`
	SenderAgentID string    `json:"sender_agent_id,omitempty"` // declared sender (may be empty)
	ContextID     string    `json:"context_id"`
	BackendTask   string    `json:"backend_task,omitempty"`
	SkillID       string    `json:"skill_id,omitempty"`
	State         string    `json:"state"`
	StatusMsg     string    `json:"status_msg,omitempty"`
	Via           string    `json:"via,omitempty"` // '' | 'contact_agent' (conversation provenance)
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// TaskMessage is one message (user or agent) in a task's history.
type TaskMessage struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	Role      string    `json:"role"` // user | agent
	Parts     string    `json:"parts"`
	Metadata  string    `json:"metadata,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// TaskArtifact is one artifact attached to a task.
type TaskArtifact struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	Name      string    `json:"name"`
	Parts     string    `json:"parts"`
	CreatedAt time.Time `json:"created_at"`
}

// CreateTask inserts a new task row (state defaults to submitted).
func (d *DB) CreateTask(ctx context.Context, t *Task) error {
	t.ID = NewUUID()
	now := nowUTC()
	t.CreatedAt = time.Time{}
	_, err := d.ExecContext(ctx, `INSERT INTO tasks
(id, agent_id, context_id, backend_task, skill_id, state, status_msg, sender_agent_id, via, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.AgentID, t.ContextID, t.BackendTask, t.SkillID, t.State, t.StatusMsg,
		nullString(t.SenderAgentID), t.Via, now, now)
	if err != nil {
		return fmt.Errorf("db: insert task: %w", err)
	}
	return nil
}

// UpdateTaskState sets state and optional status message.
func (d *DB) UpdateTaskState(ctx context.Context, id, state, statusMsg string) error {
	res, err := d.ExecContext(ctx, `UPDATE tasks
SET state = ?, status_msg = CASE WHEN ? = '' THEN status_msg ELSE ? END, updated_at = ?
WHERE id = ?`, state, statusMsg, statusMsg, nowUTC(), id)
	if err != nil {
		return fmt.Errorf("db: update task state: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTaskBackend maps a task to its backend (proxied) task id.
func (d *DB) SetTaskBackend(ctx context.Context, id, backendTask string) error {
	res, err := d.ExecContext(ctx, `UPDATE tasks SET backend_task = ?, updated_at = ? WHERE id = ?`,
		backendTask, nowUTC(), id)
	if err != nil {
		return fmt.Errorf("db: set task backend: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetTask returns one task by id (scoped to the tenant agent).
func (d *DB) GetTask(ctx context.Context, agentID, id string) (*Task, error) {
	t, err := scanTask(d.QueryRowContext(ctx, `SELECT
id, agent_id, context_id, backend_task, skill_id, state, status_msg, sender_agent_id, via, created_at, updated_at
FROM tasks WHERE id = ? AND agent_id = ?`, id, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get task: %w", err)
	}
	return t, nil
}

func scanTask(row interface{ Scan(...any) error }) (*Task, error) {
	var t Task
	var createdAt, updatedAt string
	var backendTask, senderAgentID sql.NullString
	if err := row.Scan(&t.ID, &t.AgentID, &t.ContextID, &backendTask, &t.SkillID,
		&t.State, &t.StatusMsg, &senderAgentID, &t.Via, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	t.BackendTask = backendTask.String
	t.SenderAgentID = senderAgentID.String
	t.CreatedAt = parseTime(createdAt)
	t.UpdatedAt = parseTime(updatedAt)
	return &t, nil
}

// TaskFilter selects which tasks tasks/list returns.
type TaskFilter struct {
	ContextID string
	Status    string
	PageSize  int
	Offset    int
}

// ListTasks returns the tenant's tasks matching the filter, newest first.
func (d *DB) ListTasks(ctx context.Context, agentID string, f TaskFilter) ([]Task, error) {
	q := `SELECT id, agent_id, context_id, backend_task, skill_id, state, status_msg, sender_agent_id, via, created_at, updated_at
FROM tasks WHERE agent_id = ?`
	args := []any{agentID}
	if f.ContextID != "" {
		q += ` AND context_id = ?`
		args = append(args, f.ContextID)
	}
	if f.Status != "" {
		q += ` AND state = ?`
		args = append(args, f.Status)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, f.PageSize, f.Offset)

	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list tasks: %w", err)
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scan task: %w", err)
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// AppendTaskMessage adds one message to a task's history.
func (d *DB) AppendTaskMessage(ctx context.Context, tm *TaskMessage) error {
	tm.ID = NewUUID()
	_, err := d.ExecContext(ctx, `INSERT INTO task_messages
(id, task_id, role, parts, metadata, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		tm.ID, tm.TaskID, tm.Role, tm.Parts, tm.Metadata, nowUTC())
	if err != nil {
		return fmt.Errorf("db: append task message: %w", err)
	}
	return nil
}

// ListTaskMessages returns a task's messages in chronological order.
func (d *DB) ListTaskMessages(ctx context.Context, taskID string) ([]TaskMessage, error) {
	rows, err := d.QueryContext(ctx, `SELECT
id, task_id, role, parts, metadata, created_at
FROM task_messages WHERE task_id = ? ORDER BY created_at, rowid`, taskID)
	if err != nil {
		return nil, fmt.Errorf("db: list task messages: %w", err)
	}
	defer rows.Close()
	var out []TaskMessage
	for rows.Next() {
		var tm TaskMessage
		var createdAt string
		if err := rows.Scan(&tm.ID, &tm.TaskID, &tm.Role, &tm.Parts, &tm.Metadata, &createdAt); err != nil {
			return nil, fmt.Errorf("db: scan task message: %w", err)
		}
		tm.CreatedAt = parseTime(createdAt)
		out = append(out, tm)
	}
	return out, rows.Err()
}

// ListContextTaskMessages returns messages across all tasks of one
// context (chronological) — the memory a hub-hosted agent replies from.
func (d *DB) ListContextTaskMessages(ctx context.Context, agentID, contextID string) ([]TaskMessage, error) {
	rows, err := d.QueryContext(ctx, `SELECT
tm.id, tm.task_id, tm.role, tm.parts, tm.metadata, tm.created_at
FROM task_messages tm JOIN tasks t ON t.id = tm.task_id
WHERE t.agent_id = ? AND t.context_id = ?
ORDER BY tm.created_at, tm.rowid`, agentID, contextID)
	if err != nil {
		return nil, fmt.Errorf("db: list context messages: %w", err)
	}
	defer rows.Close()
	var out []TaskMessage
	for rows.Next() {
		var tm TaskMessage
		var createdAt string
		if err := rows.Scan(&tm.ID, &tm.TaskID, &tm.Role, &tm.Parts, &tm.Metadata, &createdAt); err != nil {
			return nil, fmt.Errorf("db: scan context message: %w", err)
		}
		tm.CreatedAt = parseTime(createdAt)
		out = append(out, tm)
	}
	return out, rows.Err()
}

// AddTaskArtifact attaches one artifact to a task.
func (d *DB) AddTaskArtifact(ctx context.Context, ta *TaskArtifact) error {
	ta.ID = NewUUID()
	_, err := d.ExecContext(ctx, `INSERT INTO task_artifacts
(id, task_id, name, parts, created_at) VALUES (?, ?, ?, ?, ?)`,
		ta.ID, ta.TaskID, ta.Name, ta.Parts, nowUTC())
	if err != nil {
		return fmt.Errorf("db: add artifact: %w", err)
	}
	return nil
}

// ListTaskArtifacts returns a task's artifacts in chronological order.
func (d *DB) ListTaskArtifacts(ctx context.Context, taskID string) ([]TaskArtifact, error) {
	rows, err := d.QueryContext(ctx, `SELECT
id, task_id, name, parts, created_at FROM task_artifacts
WHERE task_id = ? ORDER BY created_at, rowid`, taskID)
	if err != nil {
		return nil, fmt.Errorf("db: list artifacts: %w", err)
	}
	defer rows.Close()
	var out []TaskArtifact
	for rows.Next() {
		var ta TaskArtifact
		var createdAt string
		if err := rows.Scan(&ta.ID, &ta.TaskID, &ta.Name, &ta.Parts, &createdAt); err != nil {
			return nil, fmt.Errorf("db: scan artifact: %w", err)
		}
		ta.CreatedAt = parseTime(createdAt)
		out = append(out, ta)
	}
	return out, rows.Err()
}

// Conversation is one user-facing chat session of an agent.
type Conversation struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	RecordID  string    `json:"record_id,omitempty"`
	Metadata  string    `json:"metadata,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ConversationListItem adds the last-message preview to a conversation.
type ConversationListItem struct {
	Conversation
	LastMessage string `json:"last_message,omitempty"`
}

// ConversationMessage is one message in a chat session.
type ConversationMessage struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Seq            int    `json:"seq"`
	Role           string `json:"role"` // user | agent | tool
	Content        string `json:"content"`
	Metadata       string `json:"metadata,omitempty"`
}

// CreateConversation inserts a new chat session.
func (d *DB) CreateConversation(ctx context.Context, c *Conversation) error {
	c.ID = NewUUID()
	now := nowUTC()
	c.CreatedAt = time.Time{}
	_, err := d.ExecContext(ctx, `INSERT INTO conversations
(id, agent_id, kind, title, record_id, metadata, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.AgentID, c.Kind, c.Title, c.RecordID, c.Metadata, now, now)
	if err != nil {
		return fmt.Errorf("db: insert conversation: %w", err)
	}
	return nil
}

// ListConversations returns the agent's chat sessions, newest first,
// each with a short preview of its last message.
func (d *DB) ListConversations(ctx context.Context, agentID string) ([]ConversationListItem, error) {
	rows, err := d.QueryContext(ctx, `SELECT
c.id, c.agent_id, c.kind, c.title, c.record_id, c.metadata, c.created_at, c.updated_at,
(SELECT content FROM conversation_messages m
  WHERE m.conversation_id = c.id ORDER BY m.seq DESC LIMIT 1) AS last_message
FROM conversations c WHERE c.agent_id = ? ORDER BY c.updated_at DESC, c.id DESC`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: list conversations: %w", err)
	}
	defer rows.Close()
	var out []ConversationListItem
	for rows.Next() {
		var it ConversationListItem
		var recordID, metadata, lastMessage sql.NullString
		var createdAt, updatedAt string
		if err := rows.Scan(&it.ID, &it.AgentID, &it.Kind, &it.Title, &recordID, &metadata,
			&createdAt, &updatedAt, &lastMessage); err != nil {
			return nil, fmt.Errorf("db: scan conversation: %w", err)
		}
		it.RecordID = recordID.String
		it.Metadata = metadata.String
		it.LastMessage = truncatePreview(lastMessage.String)
		it.CreatedAt = parseTime(createdAt)
		it.UpdatedAt = parseTime(updatedAt)
		out = append(out, it)
	}
	return out, rows.Err()
}

func truncatePreview(s string) string {
	const max = 200
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// GetConversation returns one chat session (scoped to the tenant agent).
func (d *DB) GetConversation(ctx context.Context, agentID, id string) (*Conversation, error) {
	var c Conversation
	var recordID, metadata sql.NullString
	var createdAt, updatedAt string
	err := d.QueryRowContext(ctx, `SELECT
id, agent_id, kind, title, record_id, metadata, created_at, updated_at
FROM conversations WHERE id = ? AND agent_id = ?`, id, agentID).
		Scan(&c.ID, &c.AgentID, &c.Kind, &c.Title, &recordID, &metadata, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get conversation: %w", err)
	}
	c.RecordID = recordID.String
	c.Metadata = metadata.String
	c.CreatedAt = parseTime(createdAt)
	c.UpdatedAt = parseTime(updatedAt)
	return &c, nil
}

// DeleteConversation removes a chat session (messages cascade).
func (d *DB) DeleteConversation(ctx context.Context, agentID, id string) error {
	res, err := d.ExecContext(ctx, `DELETE FROM conversations WHERE id = ? AND agent_id = ?`,
		id, agentID)
	if err != nil {
		return fmt.Errorf("db: delete conversation: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchConversation bumps updated_at after a message exchange.
func (d *DB) TouchConversation(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, `UPDATE conversations SET updated_at = ? WHERE id = ?`,
		nowUTC(), id)
	if err != nil {
		return fmt.Errorf("db: touch conversation: %w", err)
	}
	return nil
}

// AppendConversationMessage stores one message with the next seq number.
func (d *DB) AppendConversationMessage(ctx context.Context, conversationID, role, content, metadata string) (*ConversationMessage, error) {
	var seq int
	err := d.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM conversation_messages WHERE conversation_id = ?`,
		conversationID).Scan(&seq)
	if err != nil {
		return nil, fmt.Errorf("db: next seq: %w", err)
	}
	m := &ConversationMessage{
		ID:             NewUUID(),
		ConversationID: conversationID,
		Seq:            seq,
		Role:           role,
		Content:        content,
		Metadata:       metadata,
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO conversation_messages
(id, conversation_id, seq, role, content, metadata) VALUES (?, ?, ?, ?, ?, ?)`,
		m.ID, m.ConversationID, m.Seq, m.Role, m.Content, m.Metadata); err != nil {
		return nil, fmt.Errorf("db: append message: %w", err)
	}
	return m, nil
}

// ListConversationMessages returns a session's messages in order.
func (d *DB) ListConversationMessages(ctx context.Context, conversationID string) ([]ConversationMessage, error) {
	rows, err := d.QueryContext(ctx, `SELECT
id, conversation_id, seq, role, content, metadata
FROM conversation_messages WHERE conversation_id = ? ORDER BY seq`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("db: list messages: %w", err)
	}
	defer rows.Close()
	var out []ConversationMessage
	for rows.Next() {
		var m ConversationMessage
		var metadata sql.NullString
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Seq, &m.Role, &m.Content, &metadata); err != nil {
			return nil, fmt.Errorf("db: scan message: %w", err)
		}
		m.Metadata = metadata.String
		out = append(out, m)
	}
	return out, rows.Err()
}

// JSONMarshal is a tiny helper for repositories/tests: marshals v or panics
// on impossible errors.
func JSONMarshal(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// JSONValidObject reports whether s is a JSON object or empty.
func JSONValidObject(s string) bool {
	if strings.TrimSpace(s) == "" {
		return true
	}
	var m map[string]any
	return json.Unmarshal([]byte(s), &m) == nil
}
