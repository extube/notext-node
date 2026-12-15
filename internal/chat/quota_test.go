package chat_test

import (
	"context"
	"testing"
	"time"

	"a2ahub/internal/chat"
	"a2ahub/internal/db"
)

// TestQuotaGate — the per-AGENT daily budget (owner directive
// 2026-12-15, was per-user per 2026-12-08): pre-check over/under the
// cost budget, the meter sink accumulating onto the agent's day row,
// the midnight-UTC renewal, and the lower guest budget.
func TestQuotaGate(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/quota.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 8.4 ₽/1M input, 36 ₽/1M output, the daily budget 4 ₽
	// (= 4e9 nano-₽); the guest budget 20% (0.8 ₽).
	q := &chat.Quota{DB: d, DailyNano: 4_000_000_000, GuestDailyNano: 800_000_000,
		PriceInputNano: 8400, PriceOutputNano: 36000}

	// Meter a typical turn: 30k prompt + 1k completion.
	blocked, sink := q.Gate(ctx, "agent-1", false)
	if blocked {
		t.Fatal("a fresh agent is not over the budget")
	}
	if sink == nil {
		t.Fatal("the meter sink must exist for a quota'd agent")
	}
	sink(30_000, 1_000) // ≈ (30k×8400 + 1k×36000) / 1e9 = 0.288 ₽

	usage, err := d.DayAgentUsage(ctx, "agent-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if usage.PromptTokens != 30_000 || usage.CompletionTokens != 1_000 {
		t.Fatalf("usage = %+v", usage)
	}
	// The cost math: 252_000_000 + 36_000_000 = 288_000_000 nano-₽ (0.288 ₽).
	if got := db.UsageCostNano(usage.PromptTokens, usage.CompletionTokens, 8400, 36000); got != 288_000_000 {
		t.Errorf("cost = %d nano-₽, want 288_000_000", got)
	}

	// Still under → allowed; the sink keeps accumulating.
	blocked, sink2 := q.Gate(ctx, "agent-1", false)
	if blocked {
		t.Fatal("0.288 ₽ is under the 4 ₽ daily budget")
	}
	sink2(300_000, 3_000) // ≈ 2.88 ₽ more

	// Cross the budget: the two writes sum to 2.916 ₽ (330k×8400 +
	// 4k×36000); one more turn (100k input = 0.84 ₽) crosses 4 ₽.
	if err := d.AddAgentUsage(ctx, "agent-1", 100_000, 2_000); err != nil {
		t.Fatal(err)
	}
	if err := d.AddAgentUsage(ctx, "agent-1", 100_000, 0); err != nil {
		t.Fatal(err)
	}
	blocked, sinkAfter := q.Gate(ctx, "agent-1", false)
	if !blocked {
		t.Fatal("the agent crossed the daily budget — must be blocked")
	}
	if sinkAfter != nil {
		t.Fatal("a blocked agent gets no meter sink")
	}

	// RENEWAL: the next UTC day resets the window (the per-day rows —
	// Gate re-reads TODAY's row only).
	tomorrow := time.Now().UTC().AddDate(0, 0, 1)
	usageTomorrow, err := d.DayAgentUsage(ctx, "agent-1", tomorrow)
	if err != nil {
		t.Fatal(err)
	}
	if usageTomorrow.PromptTokens != 0 || usageTomorrow.CompletionTokens != 0 {
		t.Fatalf("tomorrow's window is not fresh: %+v", usageTomorrow)
	}

	// Another agent is independent.
	blocked, _ = q.Gate(ctx, "agent-2", false)
	if blocked {
		t.Fatal("agent-2 has no usage — must be allowed")
	}

	// GUEST budget: the same meter rows are priced against the lower
	// (20%) budget — a guest agent crosses it far sooner. agent-3 gets
	// 0.288 ₽ of the same turn shape and is already close to 0.8 ₽;
	// one more push crosses it.
	blocked, sinkGuest := q.Gate(ctx, "agent-3", true)
	if blocked || sinkGuest == nil {
		t.Fatal("a fresh guest agent is under its 0.8 ₽ budget")
	}
	sinkGuest(30_000, 1_000) // 0.288 ₽
	if err := d.AddAgentUsage(ctx, "agent-3", 100_000, 2_000); err != nil {
		t.Fatal(err)
	}
	blocked, _ = q.Gate(ctx, "agent-3", true)
	if !blocked {
		t.Fatal("the guest agent crossed its 20% budget — must be blocked")
	}
	// The SAME spend is fine for a normal agent on a fresh id.
	blocked, _ = q.Gate(ctx, "agent-4", false)
	if blocked {
		t.Fatal("agent-4 (normal budget) must be allowed")
	}

	// An empty agent id → not metered, never blocked.
	blocked, sink3 := q.Gate(ctx, "", false)
	if blocked || sink3 != nil {
		t.Fatal("an empty agent id must be allowed and unmetered")
	}

	// A zero Quota disables everything for normal agents...
	off := &chat.Quota{}
	blocked, sink4 := off.Gate(ctx, "agent-1", false)
	if blocked || sink4 != nil {
		t.Fatal("a disabled quota gates nothing for a normal agent")
	}
	// ...but a configured quota with a ZERO guest budget blocks every
	// guest from chatting (owner decision: 0 on both = guests can't
	// chat) while normal agents stay unmetered.
	offDB := &chat.Quota{DB: d}
	blocked, _ = offDB.Gate(ctx, "agent-1", false)
	if blocked {
		t.Fatal("a quota without budgets gates nothing for a normal agent")
	}
	blocked, sink5 := offDB.Gate(ctx, "agent-1", true)
	if !blocked || sink5 != nil {
		t.Fatal("a guest with a zero guest budget is blocked")
	}
}
