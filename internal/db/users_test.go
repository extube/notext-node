package db

import (
	"context"
	"testing"
	"time"
)

func TestUpsertUserByGitHubID(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	u1, err := d.UpsertUserByGitHubID(ctx, 424242, "octocat", "The Octocat", "https://avatars/1.png", UserKindGithub)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if u1.GitHubID != 424242 || u1.Login != "octocat" || u1.ID == "" {
		t.Fatalf("user: %+v", u1)
	}
	// Second login with changed profile updates in place (same row).
	u2, err := d.UpsertUserByGitHubID(ctx, 424242, "octocat", "Renamed", "https://avatars/2.png", UserKindGithub)
	if err != nil {
		t.Fatalf("upsert 2: %v", err)
	}
	if u2.ID != u1.ID || u2.Name != "Renamed" || u2.AvatarURL != "https://avatars/2.png" {
		t.Fatalf("upsert must refresh, got %+v vs %+v", u2, u1)
	}
	// Distinct GitHub id → distinct row.
	u3, _ := d.UpsertUserByGitHubID(ctx, 7, "other", "", "", UserKindGithub)
	if u3.ID == u1.ID {
		t.Fatalf("distinct users share an id")
	}
}

func TestSessions(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	u, _ := d.UpsertUserByGitHubID(ctx, 1, "alice", "", "", UserKindGithub)

	if err := d.CreateSession(ctx, "hash-1", u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("create session: %v", err)
	}
	s, err := d.GetSession(ctx, "hash-1")
	if err != nil || s.User.ID != u.ID {
		t.Fatalf("get session: %v %+v", err, s)
	}
	// Unknown hash.
	if _, err := d.GetSession(ctx, "hash-x"); err != ErrNotFound {
		t.Errorf("unknown session: %v", err)
	}
	// Expired sessions are removed and report ErrNotFound.
	if err := d.CreateSession(ctx, "hash-2", u.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetSession(ctx, "hash-2"); err != ErrNotFound {
		t.Errorf("expired session: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash = 'hash-2'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("expired session not deleted: %d %v", n, err)
	}
	if err := d.DeleteSession(ctx, "hash-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetSession(ctx, "hash-1"); err != ErrNotFound {
		t.Errorf("deleted session: %v", err)
	}
}

func TestAgentOwnership(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	u, _ := d.UpsertUserByGitHubID(ctx, 5, "owner", "", "", UserKindGithub)

	a := newAgent("owned")
	a.OwnerUserID = u.ID
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatalf("register owned: %v", err)
	}
	got, _ := d.GetAgentByID(ctx, a.ID)
	if got.OwnerUserID != u.ID {
		t.Fatalf("owner not stored: %+v", got)
	}
	// Legacy agent: NULL owner.
	legacy := newAgent("legacy")
	if err := d.RegisterAgent(legacy, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = d.GetAgentByID(ctx, legacy.ID); got.OwnerUserID != "" {
		t.Errorf("legacy owner = %q, want empty", got.OwnerUserID)
	}
	mine, err := d.ListAgentsByOwner(ctx, u.ID)
	if err != nil || len(mine) != 1 || mine[0].ID != a.ID {
		t.Fatalf("list by owner: %v %+v", err, mine)
	}
	if n, _ := d.CountAgentsByOwner(ctx, u.ID); n != 1 {
		t.Errorf("count by owner = %d", n)
	}
	if n, _ := d.CountAgentsByOwner(ctx, "nobody"); n != 0 {
		t.Errorf("unknown owner count = %d", n)
	}
}

func TestDeleteAgentCascadeAndSlugCooldown(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("doomed")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTask(ctx, &Task{AgentID: a.ID, ContextID: "c", State: "submitted"}); err != nil {
		t.Fatal(err)
	}
	c := &Conversation{AgentID: a.ID, Title: "chat"}
	if err := d.CreateConversation(ctx, c); err != nil {
		t.Fatal(err)
	}

	if err := d.DeleteAgent(ctx, a.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Cascade: agent, tasks, conversations gone.
	if _, err := d.GetAgentByID(ctx, a.ID); err != ErrNotFound {
		t.Errorf("agent still there: %v", err)
	}
	var tasks, convs int
	d.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&tasks)
	d.QueryRow(`SELECT COUNT(*) FROM conversations`).Scan(&convs)
	if tasks != 0 || convs != 0 {
		t.Errorf("cascade failed: tasks=%d convs=%d", tasks, convs)
	}
	// Double delete → ErrNotFound.
	if err := d.DeleteAgent(ctx, a.ID); err != ErrNotFound {
		t.Errorf("double delete: %v", err)
	}
	// Slug cooling down right after deletion.
	if ok, _ := d.AgentSlugExists(ctx, "doomed"); ok {
		t.Errorf("slug still registered")
	}
	if cooling, _ := d.SlugCoolingDown(ctx, "doomed"); !cooling {
		t.Errorf("deleted slug must be cooling down")
	}
	// After the cool-down it is free again.
	if _, err := d.Exec(`UPDATE deleted_slugs SET deleted_at = ? WHERE slug = 'doomed'`,
		time.Now().UTC().Add(-25*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if cooling, _ := d.SlugCoolingDown(ctx, "doomed"); cooling {
		t.Errorf("cool-down must expire after 24h")
	}
}

func TestUpdateAgentTokenHash(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("rekey")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateAgentTokenHash(ctx, a.ID, "new-hash"); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := d.GetAgentByTokenHash(ctx, "hash-rekey"); err != ErrNotFound {
		t.Errorf("old hash still valid: %v", err)
	}
	if _, err := d.GetAgentByTokenHash(ctx, "new-hash"); err != nil {
		t.Errorf("new hash not found: %v", err)
	}
	if err := d.UpdateAgentTokenHash(ctx, "missing", "x"); err != ErrNotFound {
		t.Errorf("missing id: %v", err)
	}
}
