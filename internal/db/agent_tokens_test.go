package db

import (
	"context"
	"testing"
)

// TestAgentTokensMultiToken pins the multi-token lifecycle: the legacy
// primary token is pre-seeded as one of the agent's tokens, extra tokens
// can be created and listed (id + created date), revocation is
// idempotent and immediate, and the legacy rekey path stays in sync.
func TestAgentTokensMultiToken(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("bob")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Pre-seed: the legacy primary hash resolves via the token table.
	if got, err := d.GetAgentByTokenHash(ctx, "hash-bob"); err != nil || got.ID != a.ID {
		t.Fatalf("primary token lookup: %v %v", got, err)
	}
	rows, err := d.ListAgentTokens(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want exactly the pre-seeded token, got %d", len(rows))
	}
	if rows[0].TokenHash != "hash-bob" {
		t.Errorf("pre-seeded hash: %q", rows[0].TokenHash)
	}
	if rows[0].ID == "" || rows[0].CreatedAt.IsZero() {
		t.Errorf("token id/created_at missing: %+v", rows[0])
	}

	// Create two extra tokens.
	t1, err := d.CreateAgentToken(ctx, a.ID, "hash-extra-1")
	if err != nil {
		t.Fatal(err)
	}
	if t1.ID == "" || t1.CreatedAt.IsZero() {
		t.Fatalf("created token row incomplete: %+v", t1)
	}
	if _, err := d.CreateAgentToken(ctx, a.ID, "hash-extra-2"); err != nil {
		t.Fatal(err)
	}
	// Duplicate hash → conflict.
	if _, err := d.CreateAgentToken(ctx, a.ID, "hash-extra-1"); err != ErrConflict {
		t.Errorf("duplicate hash: want ErrConflict, got %v", err)
	}
	rows, _ = d.ListAgentTokens(ctx, a.ID)
	if len(rows) != 3 {
		t.Fatalf("want 3 tokens, got %d", len(rows))
	}
	// All three resolve to the agent.
	for _, h := range []string{"hash-bob", "hash-extra-1", "hash-extra-2"} {
		if got, err := d.GetAgentByTokenHash(ctx, h); err != nil || got.ID != a.ID {
			t.Errorf("token %q lookup: %v", h, err)
		}
	}

	// Revoke extra token #1: immediate (lookup fails at once).
	if ok, err := d.RevokeAgentTokenByID(ctx, a.ID, t1.ID); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if _, err := d.GetAgentByTokenHash(ctx, "hash-extra-1"); err != ErrNotFound {
		t.Errorf("revoked token still valid: %v", err)
	}
	// Idempotent: revoking again is not an error.
	if ok, err := d.RevokeAgentTokenByID(ctx, a.ID, t1.ID); err != nil || ok {
		t.Errorf("second revoke: %v %v", ok, err)
	}
	if _, err := d.RevokeAgentTokenByID(ctx, a.ID, "no-such-token-id"); err != nil {
		t.Errorf("unknown token id must be a no-op, got %v", err)
	}

	// Legacy rekey: UpdateAgentTokenHash replaces the primary row.
	if err := d.UpdateAgentTokenHash(ctx, a.ID, "hash-bob-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetAgentByTokenHash(ctx, "hash-bob"); err != ErrNotFound {
		t.Errorf("old primary still valid after rekey: %v", err)
	}
	if got, err := d.GetAgentByTokenHash(ctx, "hash-bob-2"); err != nil || got.ID != a.ID {
		t.Errorf("new primary lookup: %v", err)
	}
	rows, _ = d.ListAgentTokens(ctx, a.ID)
	if len(rows) != 2 { // primary + extra-2
		t.Fatalf("after rekey want 2 tokens, got %d", len(rows))
	}

	// Invalidate: the primary row is gone; extra tokens survive.
	if err := d.InvalidatePrimaryToken(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetAgentByTokenHash(ctx, "hash-bob-2"); err != ErrNotFound {
		t.Errorf("invalidated primary still valid: %v", err)
	}
	if got, err := d.GetAgentByTokenHash(ctx, "hash-extra-2"); err != nil || got.ID != a.ID {
		t.Errorf("extra token must survive invalidate: %v", err)
	}
	// Idempotent invalidate.
	if err := d.InvalidatePrimaryToken(ctx, a.ID); err != nil {
		t.Errorf("second invalidate: %v", err)
	}

	// Cascade: deleting the agent removes its tokens.
	if err := d.DeleteAgent(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM agent_tokens`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("cascade failed: %d token rows remain", n)
	}
	if err := d.UpdateAgentTokenHash(ctx, "missing", "x"); err != ErrNotFound {
		t.Errorf("missing id: want ErrNotFound, got %v", err)
	}
}
