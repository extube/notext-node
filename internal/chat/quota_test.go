package chat_test

import (
	"context"
	"testing"
	"time"

	"a2ahub/internal/chat"
	"a2ahub/internal/db"
)

// TestQuotaGate — the per-user DAILY budget (owner directive
// 2026-12-08): pre-check over/under the cost budget, the meter sink
// accumulating onto the user's day row, and the midnight-UTC renewal.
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
	// (= 4e9 nano-₽).
	q := &chat.Quota{DB: d, DailyNano: 4_000_000_000, PriceInputNano: 8400, PriceOutputNano: 36000}
	if !q.Enabled() {
		t.Fatal("the quota must be enabled with a positive budget")
	}

	// Meter a typical turn: 30k prompt + 1k completion.
	blocked, sink := q.Gate(ctx, "user-1")
	if blocked {
		t.Fatal("a fresh user is not over the budget")
	}
	if sink == nil {
		t.Fatal("the meter sink must exist for an owned user")
	}
	sink(30_000, 1_000) // ≈ (30k×8400 + 1k×36000) / 1e9 = 0.288 ₽

	usage, err := d.DayUserUsage(ctx, "user-1", time.Now())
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
	blocked, sink2 := q.Gate(ctx, "user-1")
	if blocked {
		t.Fatal("0.288 ₽ is under the 4 ₽ daily budget")
	}
	sink2(300_000, 3_000) // ≈ 2.88 ₽ more

	// Cross the budget: the two writes sum to 2.916 ₽ (330k×8400 +
	// 4k×36000); one more turn (100k input = 0.84 ₽) crosses 4 ₽.
	if err := d.AddUserUsage(ctx, "user-1", 100_000, 2_000); err != nil {
		t.Fatal(err)
	}
	if err := d.AddUserUsage(ctx, "user-1", 100_000, 0); err != nil {
		t.Fatal(err)
	}
	blocked, sinkAfter := q.Gate(ctx, "user-1")
	if !blocked {
		t.Fatal("the user crossed the daily budget — must be blocked")
	}
	if sinkAfter != nil {
		t.Fatal("a blocked user gets no meter sink")
	}

	// RENEWAL: the next UTC day resets the window (the per-day rows —
	// Gate re-reads TODAY's row only).
	tomorrow := time.Now().UTC().AddDate(0, 0, 1)
	usageTomorrow, err := d.DayUserUsage(ctx, "user-1", tomorrow)
	if err != nil {
		t.Fatal(err)
	}
	if usageTomorrow.PromptTokens != 0 || usageTomorrow.CompletionTokens != 0 {
		t.Fatalf("tomorrow's window is not fresh: %+v", usageTomorrow)
	}

	// Another user is independent.
	blocked, _ = q.Gate(ctx, "user-2")
	if blocked {
		t.Fatal("user-2 has no usage — must be allowed")
	}

	// No owner (legacy unowned agent) → not metered, never blocked.
	blocked, sink3 := q.Gate(ctx, "")
	if blocked || sink3 != nil {
		t.Fatal("an empty owner must be allowed and unmetered")
	}

	// A zero Quota disables everything (the deployed default).
	off := &chat.Quota{}
	blocked, sink4 := off.Gate(ctx, "user-1")
	if blocked || sink4 != nil {
		t.Fatal("a disabled quota gates nothing")
	}
}
