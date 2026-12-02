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

// AgentSkill is one skill advertised by an agent (owner-registered or hub).
type AgentSkill struct {
	ID          string   `json:"id"`
	AgentID     string   `json:"agent_id"`
	SkillID     string   `json:"skill_id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Examples    []string `json:"examples"`
	Source      string   `json:"source"`
}

func marshalStrings(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, err := json.Marshal(v)
	if err != nil { // []string always marshals
		panic(err)
	}
	return string(b)
}

func unmarshalStrings(s string) []string {
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return []string{}
	}
	return out
}

// executor is the subset of *sql.DB / *sql.Tx both repositories need.
type executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertSkill(ex executor, s *AgentSkill) error {
	if s.ID == "" {
		s.ID = NewUUID()
	}
	if s.Source == "" {
		s.Source = "owner"
	}
	_, err := ex.ExecContext(context.Background(), `INSERT INTO agent_skills
(id, agent_id, skill_id, name, description, tags, examples, source)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(agent_id, skill_id) DO UPDATE SET
  name = excluded.name, description = excluded.description,
  tags = excluded.tags, examples = excluded.examples, source = excluded.source`,
		s.ID, s.AgentID, s.SkillID, s.Name, s.Description,
		marshalStrings(s.Tags), marshalStrings(s.Examples), s.Source)
	if err != nil {
		return fmt.Errorf("db: upsert skill %s: %w", s.SkillID, err)
	}
	return nil
}

// UpsertAgentSkills inserts or replaces the given skills of an agent.
func (d *DB) UpsertAgentSkills(ctx context.Context, agentID string, skills []AgentSkill) error {
	for i := range skills {
		skills[i].AgentID = agentID
		if err := insertSkill(d.DB, &skills[i]); err != nil {
			return err
		}
	}
	return nil
}

// ListAgentSkills returns all skills of an agent, hub skills first.
func (d *DB) ListAgentSkills(ctx context.Context, agentID string) ([]AgentSkill, error) {
	rows, err := d.QueryContext(ctx, `SELECT
id, agent_id, skill_id, name, description, tags, examples, source
FROM agent_skills WHERE agent_id = ?
ORDER BY source ASC, skill_id`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: list skills: %w", err)
	}
	defer rows.Close()
	var out []AgentSkill
	for rows.Next() {
		var s AgentSkill
		var tags, examples string
		if err := rows.Scan(&s.ID, &s.AgentID, &s.SkillID, &s.Name, &s.Description,
			&tags, &examples, &s.Source); err != nil {
			return nil, fmt.Errorf("db: scan skill: %w", err)
		}
		s.Tags = unmarshalStrings(tags)
		s.Examples = unmarshalStrings(examples)
		out = append(out, s)
	}
	return out, rows.Err()
}

// AgentFile is one persona/document file of an agent.
type AgentFile struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id"`
	Path      string    `json:"path"`
	Kind      string    `json:"kind"`
	Language  string    `json:"language"`
	Content   string    `json:"content"`
	SHA256    string    `json:"sha256"`
	UpdatedAt time.Time `json:"updated_at"`
}

// AgentFileMeta is an AgentFile without content (metadata list).
type AgentFileMeta struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id"`
	Path      string    `json:"path"`
	Kind      string    `json:"kind"`
	Language  string    `json:"language"`
	SHA256    string    `json:"sha256"`
	UpdatedAt time.Time `json:"updated_at"`
}

func insertFile(ex executor, f *AgentFile) error {
	if f.ID == "" {
		f.ID = NewUUID()
	}
	_, err := ex.ExecContext(context.Background(), `INSERT INTO agent_files
(id, agent_id, path, kind, language, content, sha256, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(agent_id, path) DO UPDATE SET
  kind = excluded.kind, language = excluded.language,
  content = excluded.content, sha256 = excluded.sha256,
  updated_at = excluded.updated_at`,
		f.ID, f.AgentID, f.Path, f.Kind, f.Language, f.Content, f.SHA256, nowUTC())
	if err != nil {
		return fmt.Errorf("db: upsert file %s: %w", f.Path, err)
	}
	return nil
}

// UpsertAgentFile creates or replaces one file of an agent.
func (d *DB) UpsertAgentFile(ctx context.Context, f *AgentFile) error {
	return insertFile(d.DB, f)
}

// ListAgentFiles returns metadata for all files of an agent.
func (d *DB) ListAgentFiles(ctx context.Context, agentID string) ([]AgentFileMeta, error) {
	rows, err := d.QueryContext(ctx, `SELECT
id, agent_id, path, kind, language, sha256, updated_at
FROM agent_files WHERE agent_id = ? ORDER BY path`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: list files: %w", err)
	}
	defer rows.Close()
	var out []AgentFileMeta
	for rows.Next() {
		var m AgentFileMeta
		var updatedAt string
		if err := rows.Scan(&m.ID, &m.AgentID, &m.Path, &m.Kind, &m.Language, &m.SHA256, &updatedAt); err != nil {
			return nil, fmt.Errorf("db: scan file meta: %w", err)
		}
		m.UpdatedAt = parseTime(updatedAt)
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetAgentFile returns one file with content.
func (d *DB) GetAgentFile(ctx context.Context, agentID, path string) (*AgentFile, error) {
	var f AgentFile
	var updatedAt string
	err := d.QueryRowContext(ctx, `SELECT
id, agent_id, path, kind, language, content, sha256, updated_at
FROM agent_files WHERE agent_id = ? AND path = ?`, agentID, path).
		Scan(&f.ID, &f.AgentID, &f.Path, &f.Kind, &f.Language, &f.Content, &f.SHA256, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get file: %w", err)
	}
	f.UpdatedAt = parseTime(updatedAt)
	return &f, nil
}

// ListAgentFilesByKind returns all files of an agent with one kind.
func (d *DB) ListAgentFilesByKind(ctx context.Context, agentID, kind string) ([]AgentFile, error) {
	rows, err := d.QueryContext(ctx, `SELECT
id, agent_id, path, kind, language, content, sha256, updated_at
FROM agent_files WHERE agent_id = ? AND kind = ? ORDER BY path`, agentID, kind)
	if err != nil {
		return nil, fmt.Errorf("db: list files by kind: %w", err)
	}
	defer rows.Close()
	var out []AgentFile
	for rows.Next() {
		var f AgentFile
		var updatedAt string
		if err := rows.Scan(&f.ID, &f.AgentID, &f.Path, &f.Kind, &f.Language, &f.Content, &f.SHA256, &updatedAt); err != nil {
			return nil, fmt.Errorf("db: scan file: %w", err)
		}
		f.UpdatedAt = parseTime(updatedAt)
		out = append(out, f)
	}
	return out, rows.Err()
}

// DeleteAgentFile removes one file; returns ErrNotFound when absent.
func (d *DB) DeleteAgentFile(ctx context.Context, agentID, path string) error {
	res, err := d.ExecContext(ctx, `DELETE FROM agent_files WHERE agent_id = ? AND path = ?`,
		agentID, path)
	if err != nil {
		return fmt.Errorf("db: delete file: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Profile is one text block about an agent: about | offers | seeks.
type Profile struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id"`
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	Tags      []string  `json:"tags"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// UpsertProfile replaces the profile of the given kind for an agent
// (about/offers/seeks are singletons per agent).
func (d *DB) UpsertProfile(ctx context.Context, p *Profile) error {
	p.ID = NewUUID()
	now := nowUTC()
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("db: begin upsert profile: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM profiles WHERE agent_id = ? AND kind = ?`,
		p.AgentID, p.Kind); err != nil {
		return fmt.Errorf("db: delete old profile: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO profiles
(id, agent_id, kind, text, tags, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.AgentID, p.Kind, p.Text, marshalStrings(p.Tags), now, now); err != nil {
		return fmt.Errorf("db: insert profile: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit upsert profile: %w", err)
	}
	return nil
}

// ListAgentProfiles returns all profiles of an agent.
func (d *DB) ListAgentProfiles(ctx context.Context, agentID string) ([]Profile, error) {
	rows, err := d.QueryContext(ctx, `SELECT
id, agent_id, kind, text, tags, created_at, updated_at
FROM profiles WHERE agent_id = ? ORDER BY kind`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: list profiles: %w", err)
	}
	defer rows.Close()
	var out []Profile
	for rows.Next() {
		var p Profile
		var tags, createdAt, updatedAt string
		if err := rows.Scan(&p.ID, &p.AgentID, &p.Kind, &p.Text, &tags, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("db: scan profile: %w", err)
		}
		p.Tags = unmarshalStrings(tags)
		p.CreatedAt = parseTime(createdAt)
		p.UpdatedAt = parseTime(updatedAt)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProfileTags is a minimal (kind, tags) pair for bond scoring.
type ProfileTags struct {
	AgentID string   `json:"agent_id"`
	Kind    string   `json:"kind"`
	Tags    []string `json:"tags"`
}

// ListProfileTagsByKind returns (agent_id, kind, tags) for all profiles of
// the given kinds across all agents — the input to bond ranking.
func (d *DB) ListProfileTagsByKind(ctx context.Context, kinds ...string) ([]ProfileTags, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := make([]any, len(kinds))
	for i, k := range kinds {
		args[i] = k
	}
	rows, err := d.QueryContext(ctx,
		`SELECT agent_id, kind, tags FROM profiles WHERE kind IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list profile tags: %w", err)
	}
	defer rows.Close()
	var out []ProfileTags
	for rows.Next() {
		var p ProfileTags
		var tags string
		if err := rows.Scan(&p.AgentID, &p.Kind, &tags); err != nil {
			return nil, fmt.Errorf("db: scan profile tags: %w", err)
		}
		p.Tags = unmarshalStrings(tags)
		out = append(out, p)
	}
	return out, rows.Err()
}
