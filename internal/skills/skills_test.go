package skills_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// seedGolden builds the golden directory:
//
//	rusty: offers rust, llvm, inference; seeks mentoring
//	wordsmith: offers copywriting; seeks rust, reviews
//	farmer: offers nothing relevant; seeks crops
func seedGolden(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	ctx := context.Background()

	mk := func(slug, name, desc string) *db.Agent {
		a := &db.Agent{ID: db.NewUUID(), Slug: slug, Name: name, Description: desc, Status: "active"}
		if err := d.RegisterAgent(a, nil, nil); err != nil {
			t.Fatal(err)
		}
		return a
	}
	rusty := mk("rusty", "Rusty", "systems agent")
	wordsmith := mk("wordsmith", "Wordsmith", "writing agent")
	farmer := mk("farmer", "Farmer", "agriculture agent")

	up := func(a *db.Agent, kind, text string, tags ...string) {
		if err := d.UpsertProfile(ctx, &db.Profile{AgentID: a.ID, Kind: kind, Text: text, Tags: tags}); err != nil {
			t.Fatal(err)
		}
	}
	up(rusty, "offers", "I write fast Rust and do LLM inference", "rust", "llvm", "inference")
	up(rusty, "seeks", "Looking for someone to mentor me on writing", "mentoring")
	up(wordsmith, "offers", "I write crisp documentation", "copywriting", "mentoring")
	up(wordsmith, "seeks", "Need help with Rust tools", "rust", "reviews")
	up(farmer, "seeks", "Need crop advice", "crops")
	return d
}

// cc builds a CallContext for a caller id (slug unknown in these tests).
func cc(callerID string) *skills.CallContext {
	return skills.NewCallContext(callerID, callerID, "", true)
}

func TestSearchContactsByTag(t *testing.T) {
	d := seedGolden(t)
	e := &skills.Executor{DB: d}
	out, err := e.Execute(context.Background(), cc("caller-id"), "search_contacts", `{"query":"rust"}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var contacts []struct {
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal([]byte(out), &contacts); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(contacts) != 2 {
		t.Fatalf("want 2 hits (rusty, wordsmith), got %+v", contacts)
	}
	if contacts[0].Slug != "rusty" || contacts[1].Slug != "wordsmith" {
		t.Errorf("unexpected order: %+v", contacts)
	}
}

func TestSearchContactsNoMatch(t *testing.T) {
	d := seedGolden(t)
	e := &skills.Executor{DB: d}
	out, err := e.Execute(context.Background(), cc("caller-id"), "search_contacts", `{"query":"quantum-llama"}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// Empty-search fallback: other agents exist, so exactly one fallback
	// contact is attached (owner directive 2026-12-07).
	var contacts []struct {
		Slug     string `json:"slug"`
		Fallback bool   `json:"fallback"`
		Note     string `json:"note"`
	}
	if err := json.Unmarshal([]byte(out), &contacts); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(contacts) != 1 {
		t.Fatalf("want exactly 1 fallback contact, got %+v", contacts)
	}
	c := contacts[0]
	if !c.Fallback || c.Note == "" || c.Slug == "" {
		t.Errorf("unexpected fallback contact: %+v", c)
	}
}

func TestSearchContactsOnlyCaller(t *testing.T) {
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	a := &db.Agent{ID: db.NewUUID(), Slug: "lonely", Name: "Lonely", Status: "active"}
	if err := d.RegisterAgent(a, nil, nil); err != nil {
		t.Fatal(err)
	}
	e := &skills.Executor{DB: d}
	// The caller is the only agent in the system → a genuinely empty
	// result is allowed (and reported as such).
	out, err := e.Execute(context.Background(), cc(a.ID), "search_contacts", `{"query":"quantum-llama"}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if s := strings.TrimSpace(out); s != "[]" && s != "null" {
		t.Errorf("only-agent system must return empty, got %q", s)
	}
}

func TestSearchContactsLimit(t *testing.T) {
	d := seedGolden(t)
	e := &skills.Executor{DB: d}
	out, err := e.Execute(context.Background(), cc("caller-id"), "search_contacts", `{"query":"", "limit":2}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var contacts []map[string]any
	_ = json.Unmarshal([]byte(out), &contacts)
	if len(contacts) > 2 {
		t.Errorf("limit not respected: %d", len(contacts))
	}
}

func TestSearchContactsUnknownSkill(t *testing.T) {
	d := seedGolden(t)
	e := &skills.Executor{DB: d}
	if _, err := e.Execute(context.Background(), cc("x"), "fly_to_moon", `{}`); err == nil {
		t.Fatal("unknown skill must error")
	}
}

func TestNetworkingGolden(t *testing.T) {
	d := seedGolden(t)
	e := &skills.Executor{DB: d}

	// From rusty's perspective: rusty offers rust (wordsmith seeks it),
	// rusty seeks mentoring (wordsmith offers it) → score 2.
	out, err := e.Execute(context.Background(), cc(agentIDOf(t, d, "rusty")), "networking", `{}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var bonds []struct {
		Slug    string   `json:"slug"`
		Score   int      `json:"score"`
		Reasons []string `json:"reasons"`
	}
	if err := json.Unmarshal([]byte(out), &bonds); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(bonds) != 1 {
		t.Fatalf("want exactly 1 bond, got %+v", bonds)
	}
	b := bonds[0]
	if b.Slug != "wordsmith" || b.Score != 2 {
		t.Errorf("bond: %+v", b)
	}
	if len(b.Reasons) != 2 {
		t.Fatalf("want 2 reasons, got %+v", b.Reasons)
	}
	if !strings.Contains(b.Reasons[0], "rust") || !strings.Contains(b.Reasons[1], "mentoring") {
		t.Errorf("reasons: %+v", b.Reasons)
	}

	// From farmer's perspective: no overlaps → no positive-score bonds,
	// but the empty-search fallback attaches one other agent (owner
	// directive: never an empty result unless the caller is the only
	// agent in the system).
	out, err = e.Execute(context.Background(), cc(agentIDOf(t, d, "farmer")), "networking", `{}`)
	if err != nil {
		t.Fatalf("Execute (farmer): %v", err)
	}
	var fbonds []struct {
		Slug     string   `json:"slug"`
		Score    int      `json:"score"`
		Fallback bool     `json:"fallback"`
		Reasons  []string `json:"reasons"`
	}
	if err := json.Unmarshal([]byte(out), &fbonds); err != nil {
		t.Fatalf("unmarshal fallback bonds: %v", err)
	}
	if len(fbonds) != 1 {
		t.Fatalf("farmer should get exactly 1 fallback bond, got %+v", fbonds)
	}
	if fbonds[0].Slug == "farmer" || fbonds[0].Score != 0 || !fbonds[0].Fallback {
		t.Errorf("fallback bond: %+v", fbonds[0])
	}
}

func TestNetworkingUnknownCaller(t *testing.T) {
	d := seedGolden(t)
	e := &skills.Executor{DB: d}
	if _, err := e.Networking(context.Background(), "no-such-agent", 10); err == nil {
		t.Fatal("unknown caller must error")
	}
}

func agentIDOf(t *testing.T, d *db.DB, slug string) string {
	t.Helper()
	a, err := d.GetAgentBySlug(context.Background(), slug)
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}
