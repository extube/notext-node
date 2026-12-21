// Users, sessions and hub statistics repositories.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// User is one authenticated person (GitHub identity, or a demo —
// kind 'demo', owner directive 2026-12-15; demos own exactly one
// hidden sandbox agent and cannot manage anything). Consent (task 248,
// compliance P0): the recorded entry consent — NULL until the client
// sent a consent payload (the web gate, task 247).
type User struct {
	ID        string    `json:"id"`
	GitHubID  int64     `json:"github_id"`
	Login     string    `json:"login"`
	Name      string    `json:"name"`
	AvatarURL string    `json:"avatar_url"`
	Kind      string    `json:"kind"` // 'github' | 'demo'
	CreatedAt time.Time `json:"created_at"`
	// ConsentAt is nil when the user never sent a consent payload.
	ConsentAt *time.Time `json:"consent_at,omitempty"`
	// ConsentPolicyVersion is "" when unset.
	ConsentPolicyVersion string `json:"consent_policy_version,omitempty"`
}

// Session is one web login session (sha256 token hash at rest).
type Session struct {
	TokenHash string
	User      *User
	ExpiresAt time.Time
}

// User kinds.
const (
	UserKindGithub = "github"
	UserKindDemo   = "demo"
	UserKindGuest  = "guest" // full anonymous account, 4 passkeys (2026-12-21)
)

const userCols = `id, github_id, login, name, avatar_url, kind, created_at, consent_at, consent_policy_version`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var createdAt string
	var consentAt, consentVersion sql.NullString
	if err := row.Scan(&u.ID, &u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &u.Kind, &createdAt,
		&consentAt, &consentVersion); err != nil {
		return nil, err
	}
	u.CreatedAt = parseTime(createdAt)
	if consentAt.Valid && consentAt.String != "" {
		t := parseTime(consentAt.String)
		u.ConsentAt = &t
	}
	u.ConsentPolicyVersion = consentVersion.String
	return &u, nil
}

// UpsertUserByGitHubID inserts or refreshes a user by their GitHub id
// (login/name/avatar_url are updated on every login) and returns the
// row. kind is written on INSERT only — an existing row never flips
// kind (a demo stays a demo across re-upserts).
func (d *DB) UpsertUserByGitHubID(ctx context.Context, githubID int64, login, name, avatarURL, kind string) (*User, error) {
	if _, err := d.ExecContext(ctx, `INSERT INTO users (id, github_id, login, name, avatar_url, kind, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(github_id) DO UPDATE SET login = excluded.login, name = excluded.name, avatar_url = excluded.avatar_url`,
		NewUUID(), githubID, login, name, avatarURL, kind, nowUTC()); err != nil {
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

// GetUserByGitHubID returns one user by their GitHub id (the demo
// endpoint uses it to tell a KNOWN device — its derived user row
// already exists — from a fresh one; the cap applies to fresh only).
func (d *DB) GetUserByGitHubID(ctx context.Context, githubID int64) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE github_id = ?`, githubID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get user by github id: %w", err)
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

// SetConsent records/refreshes the entry consent (task 248, compliance
// P0): consent_at = now (UTC RFC3339) + the policy version. The web
// gate (bleak-web task 247) sends the version with every
// account-creating request; an ABSENT payload never touches the row.
func (d *DB) SetConsent(ctx context.Context, userID, policyVersion string) error {
	if strings.TrimSpace(policyVersion) == "" {
		return fmt.Errorf("db: set consent: empty policy version")
	}
	_, err := d.ExecContext(ctx,
		`UPDATE users SET consent_at = ?, consent_policy_version = ? WHERE id = ?`,
		nowUTC(), policyVersion, userID)
	if err != nil {
		return fmt.Errorf("db: set consent: %w", err)
	}
	return nil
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

// CountUsersByKind counts the users of one kind ('github' | 'demo') —
// the global demo cap of the demo endpoint reads it with
// kind='demo'.
func (d *DB) CountUsersByKind(ctx context.Context, kind string) (int, error) {
	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE kind = ?`, kind).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count users by kind: %w", err)
	}
	return n, nil
}

// ListDemoUserIDs returns the ids of the demo users created before
// `cutoff` (the TTL sweep candidates).
func (d *DB) ListDemoUserIDs(ctx context.Context, cutoff time.Time) ([]string, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id FROM users WHERE kind = ? AND created_at < ?`,
		UserKindDemo, cutoff.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("db: list demo users: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("db: scan demo user: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListAgentIDsByOwner returns the ids of the agents owned by one user.
func (d *DB) ListAgentIDsByOwner(ctx context.Context, ownerUserID string) ([]string, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id FROM agents WHERE owner_user_id = ?`, ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("db: list agent ids by owner: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("db: scan agent id: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// --- hub statistics ---

// HubCounts are the public landing numbers (conversations dropped
// 2026-12-19 — interaction lives in the task store).
type HubCounts struct {
	Agents int `json:"agents"`
	Tasks  int `json:"tasks"`
}

// CountHub returns the agents / tasks counts.
func (d *DB) CountHub(ctx context.Context) (HubCounts, error) {
	var c HubCounts
	if err := d.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM agents),
		        (SELECT COUNT(*) FROM tasks)`).
		Scan(&c.Agents, &c.Tasks); err != nil {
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
// Hidden (demo sandbox) agents are excluded on both sides — they are
// invisible to the public interaction graph.
func (d *DB) ListInteractionEdges(ctx context.Context) ([]InteractionEdge, error) {
	rows, err := d.QueryContext(ctx, `SELECT
  s.slug, r.slug, COUNT(*), MAX(t.updated_at)
FROM tasks t
JOIN agents r ON r.id = t.agent_id
JOIN agents s ON s.id = t.sender_agent_id
WHERE t.sender_agent_id IS NOT NULL AND s.hidden = 0 AND r.hidden = 0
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
// owner's avatar when the agent is owned by a logged-in user. Hidden
// (demo sandbox) agents are excluded.
func (d *DB) ListInteractionNodes(ctx context.Context) ([]InteractionNode, error) {
	rows, err := d.QueryContext(ctx, `SELECT
  a.slug, a.name, COALESCE(u.avatar_url, '')
FROM agents a
LEFT JOIN users u ON u.id = a.owner_user_id
WHERE a.hidden = 0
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

// CreateUserPasskeys stores the sha256 hashes of a guest user's FOUR
// passkeys (owner directive 2026-12-21 — the guest's only credentials;
// plaintext is never at rest). One transaction — all four or none.
func (d *DB) CreateUserPasskeys(ctx context.Context, userID string, hashes []string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: passkeys tx: %w", err)
	}
	defer tx.Rollback()
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO user_passkeys (id, user_id, passkey_hash, created_at) VALUES (?, ?, ?, ?)`,
			NewUUID(), userID, h, nowUTC()); err != nil {
			return fmt.Errorf("db: passkey insert: %w", err)
		}
	}
	return tx.Commit()
}

// FindUserByPasskeyHash resolves ONE passkey's sha256 hash to its user —
// the passkey login (POST /api/auth/passkey). Any single passkey of the
// four logs the user in.
func (d *DB) FindUserByPasskeyHash(ctx context.Context, hash string) (*User, error) {
	row := d.QueryRowContext(ctx,
		`SELECT u.id, u.github_id, u.login, u.name, u.avatar_url, u.kind, u.created_at,
u.consent_at, u.consent_policy_version
FROM users u
JOIN user_passkeys p ON p.user_id = u.id
WHERE p.passkey_hash = ?`, hash)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: passkey lookup: %w", err)
	}
	return u, nil
}
