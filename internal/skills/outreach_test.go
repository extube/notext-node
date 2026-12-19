package skills_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// fakeSender records dispatches and returns canned replies — the unit
// harness for the contact_agent guardrails (no HTTP, no dispatcher).
type fakeSender struct {
	calls []string // target slugs in order
}

func (f *fakeSender) SendMessage(ctx context.Context, cc *skills.CallContext, targetSlug, text, taskID string) (string, string, error) {
	f.calls = append(f.calls, targetSlug)
	return "ok", "task-1", nil
}

// SendMessageSkill satisfies the extended Sender interface (the ask
// loop's remote public-skill reach); outreach tests don't drive it.
func (f *fakeSender) SendMessageSkill(ctx context.Context, cc *skills.CallContext, targetSlug, skill, argsJSON string) (string, string, error) {
	f.calls = append(f.calls, targetSlug)
	return "{}", "task-1", nil
}

// ctxOf is a short alias for the background context used in tasks setup.
func ctxOf() context.Context { return context.Background() }

func TestContactAgentGuardrails(t *testing.T) {
	fs := &fakeSender{}
	d := seedGolden(t)
	e := &skills.Executor{DB: d, Sender: fs}

	// Happy path: the tool result carries the reply and the task id.
	cc := skills.NewCallContext("caller", "caller", "conv-1", true)
	out, err := e.Execute(context.Background(), cc, "contact_agent",
		`{"agent":"rusty","text":"hello there"}`)
	if err != nil {
		t.Fatalf("contact_agent: %v", err)
	}
	m := map[string]any{}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("result: %v", err)
	}
	if m["reply"] != "ok" || m["task_id"] == "" || m["agent"] != "rusty" {
		t.Fatalf("result shape: %v", m)
	}
	if len(fs.calls) != 1 || fs.calls[0] != "rusty" {
		t.Fatalf("sender calls: %v", fs.calls)
	}

	// Self-contact is rejected.
	if _, err := e.Execute(context.Background(), cc, "contact_agent", `{"agent":"caller","text":"hi"}`); err == nil {
		t.Error("self-contact must be rejected")
	}

	// No re-entry: a conversation initiated by contact_agent cannot call it.
	blocked := skills.NewCallContext("rusty", "rusty", "conv-2", false)
	if _, err := e.Execute(context.Background(), blocked, "contact_agent", `{"agent":"farmer","text":"ping-pong"}`); err == nil {
		t.Fatal("contact_agent must be disallowed inside agent-initiated conversations")
	} else if !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("re-entry error: %v", err)
	}

	// Per-turn budget: total calls.
	capped := skills.NewCallContext("caller", "caller", "conv-3", true)
	for i := 0; i < skills.MaxContactCallsPerRun; i++ {
		if _, err := e.Execute(context.Background(), capped, "contact_agent",
			`{"agent":"rusty","text":"x"}`); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := e.Execute(context.Background(), capped, "contact_agent", `{"agent":"rusty","text":"x"}`); err == nil {
		t.Error("per-turn call budget must be enforced")
	}

	// Per-turn budget: distinct targets (three DISTINCT agents fill the
	// cap; a fourth is refused even though the total-call budget has a
	// slot left).
	many := skills.NewCallContext("caller", "caller", "conv-4", true)
	for _, target := range []string{"rusty", "wordsmith", "farmer"} {
		if _, err := e.Execute(context.Background(), many, "contact_agent",
			`{"agent":"`+target+`","text":"x"}`); err != nil {
			t.Fatalf("target call %s: %v", target, err)
		}
	}
	if _, err := e.Execute(context.Background(), many, "contact_agent", `{"agent":"ghost","text":"x"}`); err == nil {
		t.Error("distinct-target budget must be enforced")
	}

	// Per-conversation budget: the persisted outbound contact tasks of
	// one context are capped (each iteration is its own engine run).
	// Pre-seed the full budget; the next call must be refused.
	farmer := agentIDOf(t, d, "farmer")
	for i := 0; i < skills.MaxContactTasksPerConversation; i++ {
		if err := d.CreateTask(ctxOf(), &db.Task{
			AgentID: farmer, ContextID: "conv-capped", SkillID: "contact_agent", State: "completed",
		}); err != nil {
			t.Fatal(err)
		}
	}
	conv := skills.NewCallContext(farmer, "farmer", "conv-capped", true)
	if _, err := e.Execute(context.Background(), conv, "contact_agent", `{"agent":"rusty","text":"x"}`); err == nil {
		t.Error("per-conversation budget must be enforced")
	}
	// A fresh context for the same agent is not affected.
	conv2 := skills.NewCallContext(farmer, "farmer", "conv-fresh", true)
	if _, err := e.Execute(context.Background(), conv2, "contact_agent", `{"agent":"rusty","text":"x"}`); err != nil {
		t.Errorf("fresh conversation must have its own budget: %v", err)
	}

	// Sender not configured.
	noSender := &skills.Executor{DB: d}
	if _, err := noSender.Execute(context.Background(),
		skills.NewCallContext("caller", "caller", "conv-9", true),
		"contact_agent", `{"agent":"rusty","text":"x"}`); err == nil {
		t.Error("contact_agent without a sender must fail cleanly")
	}
}

// contactResult is the get_owner_contact tool result shape.
type contactResult struct {
	Contacts []struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	} `json:"contacts"`
	Reason string `json:"reason"`
}

func TestGetOwnerContact(t *testing.T) {
	d := seedGolden(t)
	e := &skills.Executor{DB: d}
	ctx := context.Background()

	// Seed contacts for rusty.
	for _, c := range []struct{ kind, value string }{
		{"email", "owner@rusty.example"},
		{"phone", "+1 555 0100"},
	} {
		if err := d.CreateOwnerContact(ctx, &db.OwnerContact{
			AgentID: agentIDOf(t, d, "rusty"), Kind: c.kind, Value: c.value,
		}); err != nil {
			t.Fatal(err)
		}
	}

	cc := skills.NewCallContext("farmer", "farmer", "", true)
	out, err := e.Execute(ctx, cc, "get_owner_contact", `{"agent":"rusty"}`)
	if err != nil {
		t.Fatalf("get_owner_contact: %v", err)
	}
	var res contactResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Contacts) != 2 || res.Contacts[0].Value != "owner@rusty.example" {
		t.Fatalf("contacts: %+v", res.Contacts)
	}

	// Owner without contacts → empty result with a clear reason.
	out, err = e.Execute(ctx, cc, "get_owner_contact", `{"agent":"farmer"}`)
	if err != nil {
		t.Fatal(err)
	}
	var empty contactResult
	if err := json.Unmarshal([]byte(out), &empty); err != nil {
		t.Fatal(err)
	}
	if len(empty.Contacts) != 0 || empty.Reason == "" {
		t.Errorf("empty result must carry a reason: %+v", empty)
	}

	// Unknown target → empty result (no error; the reason is explicit).
	out, err = e.Execute(ctx, cc, "get_owner_contact", `{"agent":"ghost"}`)
	if err != nil {
		t.Fatal(err)
	}
	var unknown contactResult
	_ = json.Unmarshal([]byte(out), &unknown)
	if len(unknown.Contacts) != 0 || unknown.Reason == "" {
		t.Errorf("unknown agent must be an empty result with reason: %+v", unknown)
	}
}
