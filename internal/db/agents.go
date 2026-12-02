package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SlugCooldown is how long a deleted slug stays unregistrable.
const SlugCooldown = 24 * time.Hour

// Agent is one registered agent (an A2A tenant).
type Agent struct {
	ID              string    `json:"id"`
	Slug            string    `json:"slug"`
	Name            string    `json:"name"`
	Description     string    `json:"description"`
	BackendURL      string    `json:"backend_url"`
	TokenHash       string    `json:"-"`
	PrimaryLanguage string    `json:"primary_language"`
	Status          string    `json:"status"`
	URLMode         string    `json:"url_mode"`
	OwnerUserID     string    `json:"-"` // users.id; "" = legacy unowned agent
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ErrNotFound is returned by lookups when the record does not exist.
var ErrNotFound = errors.New("db: record not found")

// ErrConflict is returned when a uniqueness constraint fails (e.g. slug).
var ErrConflict = errors.New("db: conflict")

// RegisterAgent inserts a new agent with its initial skills and persona
// files in one transaction.
func (d *DB) RegisterAgent(a *Agent, skills []AgentSkill, files []AgentFile) error {
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("db: begin register agent: %w", err)
	}
	defer tx.Rollback()

	now := nowUTC()
	if _, err := tx.Exec(`INSERT INTO agents
(id, slug, name, description, backend_url, token_hash, primary_language, status, url_mode, owner_user_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Slug, a.Name, a.Description, a.BackendURL, a.TokenHash,
		a.PrimaryLanguage, a.Status, a.URLMode, nullOwner(a.OwnerUserID), now, now); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrConflict
		}
		return fmt.Errorf("db: insert agent: %w", err)
	}
	for i := range skills {
		skills[i].AgentID = a.ID
		if err := insertSkill(tx, &skills[i]); err != nil {
			return err
		}
	}
	for i := range files {
		files[i].AgentID = a.ID
		if err := insertFile(tx, &files[i]); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit register agent: %w", err)
	}
	return nil
}

const agentCols = `id, slug, name, description, backend_url, token_hash,
primary_language, status, url_mode, owner_user_id, created_at, updated_at`

func nullOwner(id string) any {
	if id == "" {
		return nil
	}
	return id
}

func scanAgent(row interface{ Scan(...any) error }) (*Agent, error) {
	var a Agent
	var createdAt, updatedAt string
	var owner sql.NullString
	if err := row.Scan(&a.ID, &a.Slug, &a.Name, &a.Description, &a.BackendURL,
		&a.TokenHash, &a.PrimaryLanguage, &a.Status, &a.URLMode, &owner, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	a.OwnerUserID = owner.String
	a.CreatedAt = parseTime(createdAt)
	a.UpdatedAt = parseTime(updatedAt)
	return &a, nil
}

func (d *DB) queryAgent(ctx context.Context, q string, args ...any) (*Agent, error) {
	a, err := scanAgent(d.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: query agent: %w", err)
	}
	return a, nil
}

// GetAgentByID returns one agent by id.
func (d *DB) GetAgentByID(ctx context.Context, id string) (*Agent, error) {
	return d.queryAgent(ctx, `SELECT `+agentCols+` FROM agents WHERE id = ?`, id)
}

// GetAgentBySlug returns one agent by slug (A2A tenant key).
func (d *DB) GetAgentBySlug(ctx context.Context, slug string) (*Agent, error) {
	return d.queryAgent(ctx, `SELECT `+agentCols+` FROM agents WHERE slug = ?`, slug)
}

// GetAgentByTokenHash returns the agent owning the given bearer token hash.
func (d *DB) GetAgentByTokenHash(ctx context.Context, tokenHash string) (*Agent, error) {
	return d.queryAgent(ctx, `SELECT `+agentCols+` FROM agents WHERE token_hash = ?`, tokenHash)
}

// ListAgents returns all agents, newest first (public directory).
func (d *DB) ListAgents(ctx context.Context) ([]Agent, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT `+agentCols+` FROM agents ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("db: list agents: %w", err)
	}
	defer rows.Close()
	var out []Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scan agent: %w", err)
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// UpdateAgentPatch carries the mutable fields of an agent.
type UpdateAgentPatch struct {
	Name            *string
	Description     *string
	BackendURL      *string
	PrimaryLanguage *string
	URLMode         *string
}

// UpdateAgent applies a partial update to an agent record.
func (d *DB) UpdateAgent(ctx context.Context, id string, p UpdateAgentPatch) error {
	sets := []string{}
	args := []any{}
	apply := func(col string, v *string) {
		if v != nil {
			sets = append(sets, col+" = ?")
			args = append(args, *v)
		}
	}
	apply("name", p.Name)
	apply("description", p.Description)
	apply("backend_url", p.BackendURL)
	apply("primary_language", p.PrimaryLanguage)
	apply("url_mode", p.URLMode)
	if len(sets) == 0 {
		return nil
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, nowUTC(), id)
	res, err := d.ExecContext(ctx,
		`UPDATE agents SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return fmt.Errorf("db: update agent: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AgentSummary is the compact directory entry (id, slug, name, description).
type AgentSummary struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
} // ListAgentSummaries returns all active agents for directory lookups.
func (d *DB) ListAgentSummaries(ctx context.Context) ([]AgentSummary, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, slug, name, description, status FROM agents ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list agent summaries: %w", err)
	}
	defer rows.Close()
	var out []AgentSummary
	for rows.Next() {
		var s AgentSummary
		if err := rows.Scan(&s.ID, &s.Slug, &s.Name, &s.Description, &s.Status); err != nil {
			return nil, fmt.Errorf("db: scan agent summary: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// --- ownership + lifecycle (web harness) ---

// ListAgentsByOwner returns the agents owned by one user, newest first.
func (d *DB) ListAgentsByOwner(ctx context.Context, ownerUserID string) ([]Agent, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT `+agentCols+` FROM agents WHERE owner_user_id = ? ORDER BY created_at DESC, id DESC`, ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("db: list agents by owner: %w", err)
	}
	defer rows.Close()
	var out []Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scan agent: %w", err)
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// CountAgentsByOwner returns how many agents one user owns.
func (d *DB) CountAgentsByOwner(ctx context.Context, ownerUserID string) (int, error) {
	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agents WHERE owner_user_id = ?`, ownerUserID).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count agents by owner: %w", err)
	}
	return n, nil
}

// DeleteAgent removes an agent and everything cascading from it
// (skills, files, profiles, tasks, conversations), recording the slug
// for the re-registration cool-down.
func (d *DB) DeleteAgent(ctx context.Context, id string) error {
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("db: begin delete agent: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO deleted_slugs (slug, deleted_at)
SELECT slug, ? FROM agents WHERE id = ?`, nowUTC(), id); err != nil {
		return fmt.Errorf("db: record deleted slug: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM agents WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: delete agent: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit delete agent: %w", err)
	}
	return nil
}

// UpdateAgentTokenHash replaces an agent's API token hash (renew /
// invalidate). The plain token is never stored.
func (d *DB) UpdateAgentTokenHash(ctx context.Context, id, tokenHash string) error {
	res, err := d.ExecContext(ctx,
		`UPDATE agents SET token_hash = ?, updated_at = ? WHERE id = ?`, tokenHash, nowUTC(), id)
	if err != nil {
		return fmt.Errorf("db: update agent token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AgentSlugExists reports whether an agent with the slug is registered.
func (d *DB) AgentSlugExists(ctx context.Context, slug string) (bool, error) {
	var one int
	err := d.QueryRowContext(ctx, `SELECT 1 FROM agents WHERE slug = ?`, slug).Scan(&one)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, fmt.Errorf("db: agent slug exists: %w", err)
	}
}

// SlugCoolingDown reports whether the slug was deleted within the
// cool-down window and may not be re-registered yet.
func (d *DB) SlugCoolingDown(ctx context.Context, slug string) (bool, error) {
	cutoff := time.Now().UTC().Add(-SlugCooldown).Format(time.RFC3339)
	var one int
	err := d.QueryRowContext(ctx, `SELECT 1 FROM deleted_slugs
WHERE slug = ? AND deleted_at > ?`, slug, cutoff).Scan(&one)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, fmt.Errorf("db: slug cooling down: %w", err)
	}
}
