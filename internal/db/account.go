// Account deletion + data export (task 249 — compliance P0: 152-FZ
// consent withdrawal → processing ends; GDPR erasure/portability).
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// DeleteUserAccount removes the user's whole account: every owned
// agent through the EXISTING DeleteAgent cascade (one transaction per
// agent — the single source of truth for the agent subtree, slugs
// recorded into deleted_slugs), then the usage meter rows and the
// users row itself (the sessions cascade on the user delete). A user
// with no agents still loses sessions + usage + the row. ErrNotFound
// when the account is already gone.
func (d *DB) DeleteUserAccount(ctx context.Context, userID string) error {
	agentIDs, err := d.ListAgentIDsByOwner(ctx, userID)
	if err != nil {
		return fmt.Errorf("db: list owned agents: %w", err)
	}
	for _, id := range agentIDs {
		if err := d.DeleteAgent(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("db: delete owned agent: %w", err)
		}
	}
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("db: begin delete account: %w", err)
	}
	defer tx.Rollback()
	// The per-agent usage meter has no FK — cleared explicitly (the
	// legacy per-user meter table was dropped in 0006).
	for _, id := range agentIDs {
		if _, err := tx.Exec(`DELETE FROM agent_token_usage WHERE agent_id = ?`, id); err != nil {
			return fmt.Errorf("db: delete usage rows: %w", err)
		}
	}
	res, err := tx.Exec(`DELETE FROM users WHERE id = ?`, userID)
	if err != nil {
		return fmt.Errorf("db: delete user: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit delete account: %w", err)
	}
	return nil
}

// --- the export shapes (task 249): the account's own data, nothing
// else; token material NEVER leaves — only ids + created_at (hashes
// are not data, the plaintext was never stored). ---

type ExportAccount struct {
	ID                   string  `json:"id"`
	GitHubID             int64   `json:"github_id"`
	Login                string  `json:"login"`
	Name                 string  `json:"name"`
	AvatarURL            string  `json:"avatar_url"`
	Kind                 string  `json:"kind"`
	CreatedAt            string  `json:"created_at"`
	ConsentAt            *string `json:"consent_at"`
	ConsentPolicyVersion *string `json:"consent_policy_version"`
}

type ExportFile struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Language  string `json:"language"`
	Content   string `json:"content"`
	UpdatedAt string `json:"updated_at"`
}

type ExportProfile struct {
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	Tags      string `json:"tags"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type ExportContact struct {
	Kind      string `json:"kind"`
	Value     string `json:"value"`
	Privacy   string `json:"privacy"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type ExportConversation struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Title     string          `json:"title"`
	CreatedAt string          `json:"created_at"`
	Messages  []ExportMessage `json:"messages"`
}

type ExportMessage struct {
	Seq     int    `json:"seq"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ExportTask struct {
	ID        string          `json:"id"`
	SkillID   string          `json:"skill_id"`
	State     string          `json:"state"`
	StatusMsg string          `json:"status_msg"`
	CreatedAt string          `json:"created_at"`
	Messages  []ExportTaskMsg `json:"messages"`
}

type ExportTaskMsg struct {
	Role      string `json:"role"`
	Parts     string `json:"parts"`
	CreatedAt string `json:"created_at"`
}

type ExportAgent struct {
	ID            string               `json:"id"`
	Slug          string               `json:"slug"`
	Name          string               `json:"name"`
	Description   string               `json:"description"`
	Language      string               `json:"primary_language"`
	Status        string               `json:"status"`
	URLMode       string               `json:"url_mode"`
	CreatedAt     string               `json:"created_at"`
	Files         []ExportFile         `json:"files"`
	Profiles      []ExportProfile      `json:"profiles"`
	Contacts      []ExportContact      `json:"contacts"`
	Conversations []ExportConversation `json:"conversations"`
	Tasks         []ExportTask         `json:"tasks"`
	// Tokens: ids + created_at ONLY — no hashes, no plaintext (the
	// plaintext was never stored; hashes are not portable data).
	Tokens []ExportToken `json:"tokens"`
}

type ExportToken struct {
	ID        string `json:"id"`
	CreatedAt string `json:"created_at"`
}

// ExportUserAccount loads the session user's own data for the
// JSON-portability export (GET /api/me/export, task 249).
func (d *DB) ExportUserAccount(ctx context.Context, userID string) (*ExportAccount, []ExportAgent, error) {
	acc := &ExportAccount{}
	var consentAt, consentVersion sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT id, github_id, login, name, avatar_url, kind, created_at, consent_at, consent_policy_version
		 FROM users WHERE id = ?`, userID).
		Scan(&acc.ID, &acc.GitHubID, &acc.Login, &acc.Name, &acc.AvatarURL, &acc.Kind, &acc.CreatedAt,
			&consentAt, &consentVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("db: export account: %w", err)
	}
	if consentAt.Valid && consentAt.String != "" {
		t := parseTime(consentAt.String)
		v := t.UTC().Format(time.RFC3339)
		acc.ConsentAt = &v
		acc.ConsentPolicyVersion = &consentVersion.String
	}

	agents, err := d.ListAgentsByOwner(ctx, userID)
	if err != nil {
		return nil, nil, fmt.Errorf("db: export agents: %w", err)
	}
	out := make([]ExportAgent, 0, len(agents))
	for i := range agents {
		a := agents[i]
		ea := ExportAgent{
			ID: a.ID, Slug: a.Slug, Name: a.Name, Description: a.Description,
			Language: a.PrimaryLanguage, Status: a.Status, URLMode: a.URLMode,
			CreatedAt: a.CreatedAt.Format(time.RFC3339),
		}
		if ea.Files, err = d.exportFiles(ctx, a.ID); err != nil {
			return nil, nil, err
		}
		if ea.Profiles, err = d.exportProfiles(ctx, a.ID); err != nil {
			return nil, nil, err
		}
		if ea.Contacts, err = d.exportContacts(ctx, a.ID); err != nil {
			return nil, nil, err
		}
		if ea.Conversations, err = d.exportConversations(ctx, a.ID); err != nil {
			return nil, nil, err
		}
		if ea.Tasks, err = d.exportTasks(ctx, a.ID); err != nil {
			return nil, nil, err
		}
		if ea.Tokens, err = d.exportTokens(ctx, a.ID); err != nil {
			return nil, nil, err
		}
		out = append(out, ea)
	}
	return acc, out, nil
}

func (d *DB) exportFiles(ctx context.Context, agentID string) ([]ExportFile, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT path, kind, language, content, updated_at FROM agent_files WHERE agent_id = ? ORDER BY path`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: export files: %w", err)
	}
	defer rows.Close()
	var out []ExportFile
	for rows.Next() {
		var f ExportFile
		if err := rows.Scan(&f.Path, &f.Kind, &f.Language, &f.Content, &f.UpdatedAt); err != nil {
			return nil, fmt.Errorf("db: export files: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (d *DB) exportProfiles(ctx context.Context, agentID string) ([]ExportProfile, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT kind, text, tags, created_at, updated_at FROM profiles WHERE agent_id = ? ORDER BY created_at`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: export profiles: %w", err)
	}
	defer rows.Close()
	var out []ExportProfile
	for rows.Next() {
		var p ExportProfile
		if err := rows.Scan(&p.Kind, &p.Text, &p.Tags, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("db: export profiles: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) exportContacts(ctx context.Context, agentID string) ([]ExportContact, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT kind, value, privacy, created_at, updated_at FROM owner_contacts WHERE agent_id = ? ORDER BY created_at`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: export contacts: %w", err)
	}
	defer rows.Close()
	var out []ExportContact
	for rows.Next() {
		var c ExportContact
		if err := rows.Scan(&c.Kind, &c.Value, &c.Privacy, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("db: export contacts: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (d *DB) exportConversations(ctx context.Context, agentID string) ([]ExportConversation, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, kind, title, created_at FROM conversations WHERE agent_id = ? ORDER BY created_at`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: export conversations: %w", err)
	}
	// The connection pool may be size 1 — collect the parent rows FIRST
	// (close the result set) and only then fetch the messages.
	type convRow struct {
		id, kind, title, createdAt string
	}
	var convs []convRow
	for rows.Next() {
		var c convRow
		if err := rows.Scan(&c.id, &c.kind, &c.title, &c.createdAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("db: export conversations: %w", err)
		}
		convs = append(convs, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("db: export conversations: %w", err)
	}
	rows.Close()
	out := make([]ExportConversation, 0, len(convs))
	for _, c := range convs {
		msgs, err := d.exportConversationMessages(ctx, c.id)
		if err != nil {
			return nil, err
		}
		out = append(out, ExportConversation{
			ID: c.id, Kind: c.kind, Title: c.title, CreatedAt: c.createdAt, Messages: msgs,
		})
	}
	return out, nil
}

func (d *DB) exportConversationMessages(ctx context.Context, conversationID string) ([]ExportMessage, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT seq, role, content FROM conversation_messages WHERE conversation_id = ? ORDER BY seq`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("db: export conversation messages: %w", err)
	}
	defer rows.Close()
	out := []ExportMessage{}
	for rows.Next() {
		var m ExportMessage
		if err := rows.Scan(&m.Seq, &m.Role, &m.Content); err != nil {
			return nil, fmt.Errorf("db: export conversation messages: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (d *DB) exportTasks(ctx context.Context, agentID string) ([]ExportTask, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, skill_id, state, status_msg, created_at FROM tasks WHERE agent_id = ? ORDER BY created_at`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: export tasks: %w", err)
	}
	// Same pool discipline as exportConversations: parent rows first.
	type taskRow struct {
		id, skillID, state, statusMsg, createdAt string
	}
	var tasks []taskRow
	for rows.Next() {
		var t taskRow
		if err := rows.Scan(&t.id, &t.skillID, &t.state, &t.statusMsg, &t.createdAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("db: export tasks: %w", err)
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("db: export tasks: %w", err)
	}
	rows.Close()
	out := make([]ExportTask, 0, len(tasks))
	for _, t := range tasks {
		msgs, err := d.exportTaskMessages(ctx, t.id)
		if err != nil {
			return nil, err
		}
		out = append(out, ExportTask{
			ID: t.id, SkillID: t.skillID, State: t.state, StatusMsg: t.statusMsg,
			CreatedAt: t.createdAt, Messages: msgs,
		})
	}
	return out, nil
}

func (d *DB) exportTaskMessages(ctx context.Context, taskID string) ([]ExportTaskMsg, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT role, parts, created_at FROM task_messages WHERE task_id = ? ORDER BY created_at`, taskID)
	if err != nil {
		return nil, fmt.Errorf("db: export task messages: %w", err)
	}
	defer rows.Close()
	out := []ExportTaskMsg{}
	for rows.Next() {
		var m ExportTaskMsg
		if err := rows.Scan(&m.Role, &m.Parts, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("db: export task messages: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (d *DB) exportTokens(ctx context.Context, agentID string) ([]ExportToken, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, created_at FROM agent_tokens WHERE agent_id = ? ORDER BY created_at`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: export tokens: %w", err)
	}
	defer rows.Close()
	out := []ExportToken{}
	for rows.Next() {
		var t ExportToken
		if err := rows.Scan(&t.ID, &t.CreatedAt); err != nil {
			return nil, fmt.Errorf("db: export tokens: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
