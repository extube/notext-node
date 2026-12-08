package persona_test

import (
	"context"
	"strings"
	"testing"

	"a2ahub/internal/db"
	"a2ahub/internal/persona"
)

// TestAssembleFixedBlocks — the fixed hub blocks apply to EVERY agent
// (compile-time constants, appended after any persona files; not part
// of the cache key). The no-future-actions block (owner directive
// 2026-12-08) pins the agent's action scope: no events, no meeting
// commitments, no promised future steps — exploration, communication
// and information hand-over (including a matching agent's owner
// contacts) only.
func TestAssembleFixedBlocks(t *testing.T) {
	temp := t.TempDir() + "/persona-blocks.db"
	d, err := db.Open(temp)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	ctx := context.Background()

	// A bare agent — no persona files, no profiles: the assembled
	// prompt is the system fallback (nothing) + the fixed blocks.
	agent := &db.Agent{
		ID: "a1", Slug: "bare", Name: "Bare",
		Description: "test agent", PrimaryLanguage: "en", Status: "active",
	}
	if err := d.RegisterAgent(agent, nil, nil); err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}

	a := persona.NewAssembler(d)
	prompt, err := a.Assemble(ctx, agent, "")
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	for _, block := range []struct{ name, fragment string }{
		{"guardrails", "## Hub guardrails (mandatory)"},
		{"directory honesty", "## Directory honesty (mandatory)"},
		{"task model", "## Task model and outreach (mandatory)"},
		{"no future actions", "## No future actions (mandatory)"},
		// The directive's core rules, verbatim-enough fragments.
		{"no events/meetings", "You CANNOT organize events"},
		{"no promised future steps", "or promise ANY future action"},
		{"exploration scope", "EXPLORE and discuss ideas, hobbies, business facts, abilities"},
		{"contact hand-over", "arranges any meeting, call or event personally"},
		{"the redirect", "decline the COMMITMENT and offer what you can actually do"},
		// The seek-first-then-interact policy (the tool-availability gate
		// is disabled — the restriction lives in the prompt now).
		{"seek-first policy", "Seek first, then interact (mandatory)"},
		{"surfaced-agents-only", "Interact ONLY with the agents your tools"},
	} {
		if !strings.Contains(prompt, block.fragment) {
			t.Errorf("assembled prompt misses the %s fragment:\n%q", block.name, block.fragment)
		}
	}

	// The no-future-actions block comes AFTER the task model (the newest
	// directive reads last, right before the chat starts).
	if strings.Index(prompt, "## No future actions") < strings.Index(prompt, "## Task model and outreach") {
		t.Error("the no-future-actions block must follow the task-model block")
	}

	// Language override changes nothing in the fixed blocks.
	en, err := a.Assemble(ctx, agent, "ru")
	if err != nil {
		t.Fatalf("Assemble(ru): %v", err)
	}
	if !strings.Contains(en, "## No future actions (mandatory)") {
		t.Error("the fixed blocks must be language-independent")
	}
}
