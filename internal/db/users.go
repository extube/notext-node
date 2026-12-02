// Users, sessions and hub statistics repositories.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// User is one authenticated person (GitHub identity).
type User struct {
	ID        string    `json:"id"`
	GitHubID  int64     `json:"github_id"`
	Login     string    `json:"login"`
	Name      string    `json:"name"`
	AvatarURL string    `json:"avatar_url"`
	CreatedAt time.Time `json:"created_at"`
}

// Session is one web login session (sha256 token hash at rest).
type Session struct {
	TokenHash string
	User      *User
	ExpiresAt time.Time
}

const userCols = `id, github_id, login, name, avatar_url, created_at`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var createdAt string
	if err := row.Scan(&u.ID, &u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &createdAt); err != nil {
		return nil, err
	}
	u.CreatedAt = parseTime(createdAt)
	return &u, nil
}

// UpsertUserByGitHubID inserts or refreshes a user by their GitHub id
// (login/name/avatar_url are updated on every login) and returns the row.
func (d *DB) UpsertUserByGitHubID(ctx context.Context, githubID int64, login, name, avatarURL string) (*User, error) {
	if _, err := d.ExecContext(ctx, `INSERT INTO users (id, github_id, login, name, avatar_url, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(github_id) DO UPDATE SET login = excluded.login, name = excluded.name, avatar_url = excluded.avatar_url`,
		NewUUID(), githubID, login, name, avatarURL, nowUTC()); err != nil {
		return nil, fmt.Errorf("db: upsert user: %w", err)
	}
	u, err := scanUser(d.QueryRowContext(ctx,
		`SELECT `+userCols+` FROM users WHERE github_id = ?`, githubID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: load user: %w", err)
	}
	return u, nil
}

// GetUserByID returns one user by id.
func (d *DB) GetUserByID(ctx context.Context, id string) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get user: %w", err)
	}
	return u, nil
}

// CreateSession stores a session (token hashed at rest).
func (d *DB) CreateSession(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error {
	_, err := d.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, created_at, expires_at)
VALUES (?, ?, ?, ?)`, tokenHash, userID, nowUTC(), expiresAt.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("db: create session: %w", err)
	}
	return nil
}

// GetSession resolves a session token hash to the session + user.
// Expired sessions are deleted and reported as ErrNotFound.
func (d *DB) GetSession(ctx context.Context, tokenHash string) (*Session, error) {
	var s Session
	var userID, expiresAt string
	err := d.QueryRowContext(ctx, `SELECT token_hash, user_id, expires_at FROM sessions WHERE token_hash = ?`, tokenHash).
		Scan(&s.TokenHash, &userID, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get session: %w", err)
	}
	s.ExpiresAt = parseTime(expiresAt)
	if !s.ExpiresAt.After(time.Now()) {
		_ = d.DeleteSession(ctx, tokenHash)
		return nil, ErrNotFound
	}
	u, err := d.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	s.User = u
	return &s, nil
}

// DeleteSession removes one session (logout).
func (d *DB) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	if err != nil {
		return fmt.Errorf("db: delete session: %w", err)
	}
	return nil
}

// DeleteExpiredSessions removes all expired session rows (maintenance).
func (d *DB) DeleteExpiredSessions(ctx context.Context) error {
	_, err := d.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, nowUTC())
	if err != nil {
		return fmt.Errorf("db: delete expired sessions: %w", err)
	}
	return nil
}

// --- hub statistics ---

// HubCounts are the public landing numbers.
type HubCounts struct {
	Agents        int `json:"agents"`
	Conversations int `json:"conversations"`
	Tasks         int `json:"tasks"`
}

// CountHub returns the agents / conversations / tasks counts.
func (d *DB) CountHub(ctx context.Context) (HubCounts, error) {
	var c HubCounts
	if err := d.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM agents),
		        (SELECT COUNT(*) FROM conversations),
		        (SELECT COUNT(*) FROM tasks)`).
		Scan(&c.Agents, &c.Conversations, &c.Tasks); err != nil {
		return c, fmt.Errorf("db: count hub: %w", err)
	}
	return c, nil
}

// InteractionEdge is one directed A2A traffic edge (sender → recipient).
type InteractionEdge struct {
	FromSlug string `json:"from_slug"`
	ToSlug   string `json:"to_slug"`
	Tasks    int    `json:"tasks"`
	LastAt   string `json:"last_at"`
}

// InteractionNode is one node of the public interaction graph.
type InteractionNode struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
}

// ListInteractionEdges aggregates A2A tasks by (declared sender, recipient).
// Tasks without a known sender are not attributed to any edge.
func (d *DB) ListInteractionEdges(ctx context.Context) ([]InteractionEdge, error) {
	rows, err := d.QueryContext(ctx, `SELECT
  s.slug, r.slug, COUNT(*), MAX(t.updated_at)
FROM tasks t
JOIN agents r ON r.id = t.agent_id
JOIN agents s ON s.id = t.sender_agent_id
WHERE t.sender_agent_id IS NOT NULL
GROUP BY s.id, r.id
ORDER BY COUNT(*) DESC`)
	if err != nil {
		return nil, fmt.Errorf("db: interaction edges: %w", err)
	}
	defer rows.Close()
	var out []InteractionEdge
	for rows.Next() {
		var e InteractionEdge
		if err := rows.Scan(&e.FromSlug, &e.ToSlug, &e.Tasks, &e.LastAt); err != nil {
			return nil, fmt.Errorf("db: scan interaction edge: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListInteractionNodes returns every agent as a graph node, with the
// owner's avatar when the agent is owned by a logged-in user.
func (d *DB) ListInteractionNodes(ctx context.Context) ([]InteractionNode, error) {
	rows, err := d.QueryContext(ctx, `SELECT
  a.slug, a.name, COALESCE(u.avatar_url, '')
FROM agents a
LEFT JOIN users u ON u.id = a.owner_user_id
ORDER BY a.slug`)
	if err != nil {
		return nil, fmt.Errorf("db: interaction nodes: %w", err)
	}
	defer rows.Close()
	var out []InteractionNode
	for rows.Next() {
		var n InteractionNode
		if err := rows.Scan(&n.Slug, &n.Name, &n.Avatar); err != nil {
			return nil, fmt.Errorf("db: scan interaction node: %w", err)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
