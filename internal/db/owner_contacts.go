// Owner contacts: the agent owner's follow-up contact information
// (phone / email / social links — several per agent). CRUD happens on
// the a2u_ session surface; the data is sensitive and is only ever
// fetched by other AGENTS through the get_owner_contact skill on a
// successful match. It is never exposed publicly: no public directory
// or profile surfacing, nothing in the Agent Card, nothing in /api
// public responses.
//
// FUTURE (structure ready, not implemented): a per-contact privacy
// level chosen by the owner — green = public, orange = default (the
// current behavior), red = rare, only for good bonds, black = only by
// explicit owner approval. The `privacy` column is reserved now so the
// levels can be adopted without a schema rewrite.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// OwnerContact is one follow-up contact of an agent's owner.
type OwnerContact struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id"`
	Kind      string    `json:"kind"`    // phone | email | social | other
	Value     string    `json:"value"`   // the contact itself (never a secret of the hub)
	Privacy   string    `json:"privacy"` // reserved: green | orange | red | black (default orange)
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// OwnerContactKinds are the accepted contact kinds.
var OwnerContactKinds = map[string]bool{
	"phone": true, "email": true, "social": true, "other": true,
}

func scanOwnerContact(row interface{ Scan(...any) error }) (*OwnerContact, error) {
	var c OwnerContact
	var createdAt, updatedAt string
	if err := row.Scan(&c.ID, &c.AgentID, &c.Kind, &c.Value, &c.Privacy, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	c.CreatedAt = parseTime(createdAt)
	c.UpdatedAt = parseTime(updatedAt)
	return &c, nil
}

const ownerContactCols = `id, agent_id, kind, value, privacy, created_at, updated_at`

// CreateOwnerContact adds one owner contact to the agent and stamps
// the returned struct with its timestamps.
func (d *DB) CreateOwnerContact(ctx context.Context, c *OwnerContact) error {
	c.ID = NewUUID()
	now := nowUTC()
	if c.Kind == "" {
		c.Kind = "other"
	}
	if c.Privacy == "" {
		c.Privacy = "orange"
	}
	_, err := d.ExecContext(ctx, `INSERT INTO owner_contacts
(id, agent_id, kind, value, privacy, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.AgentID, c.Kind, c.Value, c.Privacy, now, now)
	if err != nil {
		return fmt.Errorf("db: create owner contact: %w", err)
	}
	c.CreatedAt = parseTime(now)
	c.UpdatedAt = c.CreatedAt
	return nil
}

// ListOwnerContacts returns the agent's owner contacts, oldest first.
func (d *DB) ListOwnerContacts(ctx context.Context, agentID string) ([]OwnerContact, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT `+ownerContactCols+` FROM owner_contacts WHERE agent_id = ? ORDER BY created_at, rowid`, agentID)
	if err != nil {
		return nil, fmt.Errorf("db: list owner contacts: %w", err)
	}
	defer rows.Close()
	// make() — not `var out []OwnerContact`: a nil slice marshals as
	// `"contacts":null`, breaking the {contacts: array} contract for
	// consumers (the web client crashed on the null — bug 2026-12-18)
	out := make([]OwnerContact, 0)
	for rows.Next() {
		c, err := scanOwnerContact(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scan owner contact: %w", err)
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// GetOwnerContact returns one contact by id (scoped to the agent).
func (d *DB) GetOwnerContact(ctx context.Context, agentID, id string) (*OwnerContact, error) {
	c, err := scanOwnerContact(d.QueryRowContext(ctx,
		`SELECT `+ownerContactCols+` FROM owner_contacts WHERE agent_id = ? AND id = ?`, agentID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get owner contact: %w", err)
	}
	return c, nil
}

// UpdateOwnerContactPatch carries the mutable fields of one contact.
type UpdateOwnerContactPatch struct {
	Kind  *string
	Value *string
}

// UpdateOwnerContact applies a partial update (the privacy attribute is
// reserved for a future pass and not mutable yet).
func (d *DB) UpdateOwnerContact(ctx context.Context, agentID, id string, p UpdateOwnerContactPatch) error {
	sets, args := []string{}, []any{}
	apply := func(col string, v *string) {
		if v != nil && *v != "" {
			sets = append(sets, col+" = ?")
			args = append(args, *v)
		}
	}
	apply("kind", p.Kind)
	apply("value", p.Value)
	if len(sets) == 0 {
		return nil
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, nowUTC(), id, agentID)
	res, err := d.ExecContext(ctx,
		`UPDATE owner_contacts SET `+strings.Join(sets, ", ")+` WHERE id = ? AND agent_id = ?`, args...)
	if err != nil {
		return fmt.Errorf("db: update owner contact: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteOwnerContact removes one contact by id (scoped to the agent).
// A missing id is not an error (delete is idempotent).
func (d *DB) DeleteOwnerContact(ctx context.Context, agentID, id string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM owner_contacts WHERE agent_id = ? AND id = ?`, agentID, id)
	if err != nil {
		return fmt.Errorf("db: delete owner contact: %w", err)
	}
	return nil
}

// CountContactTasks counts the caller's outbound contact_agent tasks in
// one context — the per-conversation budget of the contact_agent skill.
func (d *DB) CountContactTasks(ctx context.Context, agentID, contextID string) (int, error) {
	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tasks WHERE agent_id = ? AND context_id = ? AND skill_id = 'contact_agent'`,
		agentID, contextID).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count contact tasks: %w", err)
	}
	return n, nil
}
