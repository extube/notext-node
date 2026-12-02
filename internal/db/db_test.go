package db

import (
	"context"
	"testing"
)

// openTestDB returns a fresh migrated in-memory database with a single
// connection (required for ":memory:").
func openTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func newAgent(slug string) *Agent {
	return &Agent{
		ID:              NewUUID(),
		Slug:            slug,
		Name:            "Agent " + slug,
		Description:     "test agent " + slug,
		TokenHash:       "hash-" + slug,
		PrimaryLanguage: "en",
		Status:          "active",
		URLMode:         "path",
	}
}

func TestMigrateIdempotent(t *testing.T) {
	d := openTestDB(t)
	if err := d.Migrate(); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM agents`).Scan(&n); err != nil {
		t.Fatalf("agents table missing: %v", err)
	}
}

func TestRegisterAndGetAgent(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	a := newAgent("bob")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatalf("register: %v", err)
	}

	got, err := d.GetAgentBySlug(ctx, "bob")
	if err != nil {
		t.Fatalf("by slug: %v", err)
	}
	if got.ID != a.ID || got.Name != "Agent bob" || got.Status != "active" {
		t.Errorf("unexpected agent: %+v", got)
	}
	if _, err := d.GetAgentByID(ctx, a.ID); err != nil {
		t.Fatalf("by id: %v", err)
	}
	if _, err := d.GetAgentByTokenHash(ctx, "hash-bob"); err != nil {
		t.Fatalf("by token hash: %v", err)
	}
	if _, err := d.GetAgentBySlug(ctx, "nope"); err != ErrNotFound {
		t.Errorf("missing slug: want ErrNotFound, got %v", err)
	}
}

func TestRegisterAgentSlugConflict(t *testing.T) {
	d := openTestDB(t)
	if err := d.RegisterAgent(newAgent("alice"), nil, nil); err != nil {
		t.Fatalf("first register: %v", err)
	}
	err := d.RegisterAgent(newAgent("alice"), nil, nil)
	if err != ErrConflict {
		t.Fatalf("want ErrConflict, got %v", err)
	}
}

func TestUpdateAgent(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("carol")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	name := "Carol Prime"
	lang := "ru"
	if err := d.UpdateAgent(ctx, a.ID, UpdateAgentPatch{Name: &name, PrimaryLanguage: &lang}); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, _ := d.GetAgentByID(ctx, a.ID)
	if got.Name != "Carol Prime" || got.PrimaryLanguage != "ru" {
		t.Errorf("patch not applied: %+v", got)
	}
	if err := d.UpdateAgent(ctx, "missing", UpdateAgentPatch{Name: &name}); err != ErrNotFound {
		t.Errorf("missing id: want ErrNotFound, got %v", err)
	}
}

func TestSkills(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("skillful")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}
	skills := []AgentSkill{
		{SkillID: "search_contacts", Name: "Search", Source: "hub"},
		{SkillID: "summarize", Name: "Summarize", Tags: []string{"text"}, Examples: []string{"Summarize this"}},
	}
	if err := d.UpsertAgentSkills(ctx, a.ID, skills); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	// Upsert again with changed description — must replace, not duplicate.
	skills[0].Description = "hub search"
	if err := d.UpsertAgentSkills(ctx, a.ID, skills[:1]); err != nil {
		t.Fatal(err)
	}
	got, err := d.ListAgentSkills(ctx, a.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 skills, got %d: %+v", len(got), got)
	}
	// hub skills ordered first
	if got[0].SkillID != "search_contacts" || got[0].Description != "hub search" {
		t.Errorf("unexpected first skill: %+v", got[0])
	}
	if len(got[1].Tags) != 1 || got[1].Tags[0] != "text" {
		t.Errorf("tags not round-tripped: %+v", got[1])
	}
}

func TestFiles(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("writer")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}
	f := &AgentFile{AgentID: a.ID, Path: "IDENTITY.md", Kind: "identity", Content: "hello", SHA256: "x1"}
	if err := d.UpsertAgentFile(ctx, f); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	// replace
	f.Content = "hello v2"
	if err := d.UpsertAgentFile(ctx, f); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetAgentFile(ctx, a.ID, "IDENTITY.md")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Content != "hello v2" {
		t.Errorf("replace failed: %q", got.Content)
	}
	metas, err := d.ListAgentFiles(ctx, a.ID)
	if err != nil || len(metas) != 1 {
		t.Fatalf("list: %v (%d)", err, len(metas))
	}
	if metas[0].Path != "IDENTITY.md" || metas[0].SHA256 != "x1" {
		t.Errorf("meta mismatch: %+v", metas[0])
	}
	if _, err := d.GetAgentFile(ctx, a.ID, "nope.md"); err != ErrNotFound {
		t.Errorf("missing file: want ErrNotFound, got %v", err)
	}
	if err := d.DeleteAgentFile(ctx, a.ID, "IDENTITY.md"); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := d.DeleteAgentFile(ctx, a.ID, "IDENTITY.md"); err != ErrNotFound {
		t.Errorf("double delete: want ErrNotFound, got %v", err)
	}
}

func TestProfiles(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("prof")
	b := newAgent("other")
	for _, x := range []*Agent{a, b} {
		if err := d.RegisterAgent(x, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.UpsertProfile(ctx, &Profile{AgentID: a.ID, Kind: "offers", Text: "I do X", Tags: []string{"x", "y"}}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	// Same kind again replaces.
	if err := d.UpsertProfile(ctx, &Profile{AgentID: a.ID, Kind: "offers", Text: "I do X and Z", Tags: []string{"x", "z"}}); err != nil {
		t.Fatal(err)
	}
	// Seeks for the other agent.
	if err := d.UpsertProfile(ctx, &Profile{AgentID: b.ID, Kind: "seeks", Text: "Looking for X", Tags: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	profs, err := d.ListAgentProfiles(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(profs) != 1 || profs[0].Text != "I do X and Z" {
		t.Fatalf("profiles: %+v", profs)
	}
	tags, err := d.ListProfileTagsByKind(ctx, "offers", "seeks")
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 2 {
		t.Fatalf("want 2 tag rows, got %d", len(tags))
	}
}

func TestTasksAndMessages(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("tasky")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}
	tk := &Task{AgentID: a.ID, ContextID: "ctx-1", State: "submitted"}
	if err := d.CreateTask(ctx, tk); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := d.UpdateTaskState(ctx, tk.ID, "working", ""); err != nil {
		t.Fatalf("state: %v", err)
	}
	if err := d.SetTaskBackend(ctx, tk.ID, "backend-42"); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetTask(ctx, a.ID, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "working" || got.BackendTask != "backend-42" {
		t.Errorf("task: %+v", got)
	}
	if _, err := d.GetTask(ctx, "someone-else", tk.ID); err != ErrNotFound {
		t.Errorf("cross-tenant task read must fail, got %v", err)
	}

	for _, role := range []string{"user", "agent", "user"} {
		if err := d.AppendTaskMessage(ctx, &TaskMessage{TaskID: tk.ID, Role: role, Parts: `[{"kind":"text","text":"hi"}]`}); err != nil {
			t.Fatal(err)
		}
	}
	msgs, err := d.ListTaskMessages(ctx, tk.ID)
	if err != nil || len(msgs) != 3 {
		t.Fatalf("messages: %v (%d)", err, len(msgs))
	}
	if msgs[0].Role != "user" || msgs[2].Role != "user" {
		t.Errorf("message order wrong: %+v", msgs)
	}
	ctxMsgs, err := d.ListContextTaskMessages(ctx, a.ID, "ctx-1")
	if err != nil || len(ctxMsgs) != 3 {
		t.Fatalf("context messages: %v (%d)", err, len(ctxMsgs))
	}

	if err := d.AddTaskArtifact(ctx, &TaskArtifact{TaskID: tk.ID, Name: "reply", Parts: `[{"kind":"text","text":"answer"}]`}); err != nil {
		t.Fatal(err)
	}
	arts, _ := d.ListTaskArtifacts(ctx, tk.ID)
	if len(arts) != 1 || arts[0].Name != "reply" {
		t.Errorf("artifacts: %+v", arts)
	}

	// List + filters + pagination.
	for i := 0; i < 3; i++ {
		if err := d.CreateTask(ctx, &Task{AgentID: a.ID, ContextID: "ctx-2", State: "completed"}); err != nil {
			t.Fatal(err)
		}
	}
	page1, err := d.ListTasks(ctx, a.ID, TaskFilter{ContextID: "ctx-2", Status: "completed", PageSize: 2, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 {
		t.Errorf("filtered page: want 2, got %d", len(page1))
	}
	page2, err := d.ListTasks(ctx, a.ID, TaskFilter{ContextID: "ctx-2", Status: "completed", PageSize: 2, Offset: 2})
	if err != nil || len(page2) != 1 {
		t.Fatalf("second page: %v (%d)", err, len(page2))
	}
}

func TestConversations(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	a := newAgent("chatty")
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}
	c := &Conversation{AgentID: a.ID, Title: "first chat"}
	if err := d.CreateConversation(ctx, c); err != nil {
		t.Fatalf("create: %v", err)
	}
	for i, role := range []string{"user", "agent", "user"} {
		content := []string{"hello", "hi there", "and more"}[i]
		if _, err := d.AppendConversationMessage(ctx, c.ID, role, content, ""); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	msgs, err := d.ListConversationMessages(ctx, c.ID)
	if err != nil || len(msgs) != 3 {
		t.Fatalf("messages: %v (%d)", err, len(msgs))
	}
	for i, m := range msgs {
		if m.Seq != i+1 {
			t.Errorf("seq[%d] = %d", i, m.Seq)
		}
	}
	got, err := d.GetConversation(ctx, a.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "first chat" {
		t.Errorf("conversation: %+v", got)
	}
	if _, err := d.GetConversation(ctx, "other-agent", c.ID); err != ErrNotFound {
		t.Errorf("cross-tenant conversation read must fail, got %v", err)
	}
	items, err := d.ListConversations(ctx, a.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %v (%d)", err, len(items))
	}
	if items[0].LastMessage != "and more" {
		t.Errorf("preview = %q", items[0].LastMessage)
	}
	if err := d.TouchConversation(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteConversation(ctx, a.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ListConversationMessages(ctx, c.ID); err != nil {
		t.Errorf("messages should cascade away, got %v", err)
	}
	if err := d.DeleteConversation(ctx, a.ID, c.ID); err != ErrNotFound {
		t.Errorf("double delete: want ErrNotFound, got %v", err)
	}
}
