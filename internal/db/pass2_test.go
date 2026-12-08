package db

import (
	"context"
	"testing"
)

// TestTokenLastUsed pins the last-use tracking: a token starts with no
// last-used stamp; every successful a2h_ authorization stamps it; the
// list carries last_used_at.
func TestTokenLastUsed(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("bob")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}

	rows, err := d.ListAgentTokens(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].LastUsedAt != nil {
		t.Errorf("fresh token must have no last_used_at: %+v", rows[0])
	}

	// Two authorizations → the stamp advances (monotonic).
	if err := d.TouchAgentToken(ctx, "hash-bob"); err != nil {
		t.Fatal(err)
	}
	first, err := d.ListAgentTokens(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first[0].LastUsedAt == nil {
		t.Fatal("last_used_at not stamped")
	}
	if err := d.TouchAgentToken(ctx, "hash-bob"); err != nil {
		t.Fatal(err)
	}
	second, _ := d.ListAgentTokens(ctx, a.ID)
	if second[0].LastUsedAt.Before(*first[0].LastUsedAt) {
		t.Errorf("last_used_at must not move backwards: %v < %v", second[0].LastUsedAt, first[0].LastUsedAt)
	}

	// Unknown hashes: no-op, no error.
	if err := d.TouchAgentToken(ctx, "hash-nobody"); err != nil {
		t.Errorf("touch of unknown hash: %v", err)
	}
}

// TestOwnerContactsCRUD pins the owner-contact lifecycle: create
// (several per agent), list, update, delete (idempotent), cascade.
func TestOwnerContactsCRUD(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("bob")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}

	c1 := &OwnerContact{AgentID: a.ID, Kind: "email", Value: "owner@example.com"}
	c2 := &OwnerContact{AgentID: a.ID, Kind: "phone", Value: "+1 555 0100"}
	if err := d.CreateOwnerContact(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateOwnerContact(ctx, c2); err != nil {
		t.Fatal(err)
	}
	if c1.Privacy != "orange" {
		t.Errorf("default privacy must be 'orange' (future levels reserved), got %q", c1.Privacy)
	}
	if c1.CreatedAt.IsZero() || c1.UpdatedAt.IsZero() {
		t.Errorf("timestamps missing: %+v", c1)
	}

	rows, err := d.ListOwnerContacts(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Value != "owner@example.com" || rows[1].Value != "+1 555 0100" {
		t.Fatalf("list: %+v", rows)
	}

	// Update.
	kind, value := "social", "https://t.me/owner"
	if err := d.UpdateOwnerContact(ctx, a.ID, c1.ID, UpdateOwnerContactPatch{Kind: &kind, Value: &value}); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetOwnerContact(ctx, a.ID, c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != "social" || got.Value != "https://t.me/owner" {
		t.Errorf("update not applied: %+v", got)
	}

	// Scoped: another agent's contact id is not reachable.
	b := newAgent("alice")
	if err := d.RegisterAgent(b, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetOwnerContact(ctx, b.ID, c1.ID); err != ErrNotFound {
		t.Errorf("cross-agent contact read: %v", err)
	}
	if err := d.UpdateOwnerContact(ctx, b.ID, c1.ID, UpdateOwnerContactPatch{Value: &value}); err != ErrNotFound {
		t.Errorf("cross-agent contact update: %v", err)
	}

	// Delete: idempotent, scoped.
	if err := d.DeleteOwnerContact(ctx, a.ID, c1.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteOwnerContact(ctx, a.ID, c1.ID); err != nil {
		t.Errorf("double delete must be a no-op: %v", err)
	}
	rows, _ = d.ListOwnerContacts(ctx, a.ID)
	if len(rows) != 1 {
		t.Fatalf("after delete: %+v", rows)
	}

	// Cascade with the agent.
	if err := d.DeleteAgent(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM owner_contacts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("cascade failed: %d owner contacts remain", n)
	}
}
