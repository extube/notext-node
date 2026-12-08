package db_test

import (
	"context"
	"testing"
	"time"

	"a2ahub/internal/db"
)

// TestUserUsageMeter — the user_token_usage table (migration 0005):
// day-row accumulation, month-window summing, and the zero-sink no-op.
func TestUserUsageMeter(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/usage.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Three writes land on the SAME day row (accumulation, not rows).
	for _, run := range [][2]int64{{30_000, 1_000}, {300_000, 3_000}, {5, 7}} {
		if err := d.AddUserUsage(ctx, "u1", run[0], run[1]); err != nil {
			t.Fatal(err)
		}
	}
	usage, err := d.MonthUserUsage(ctx, "u1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if usage.PromptTokens != 330_005 || usage.CompletionTokens != 4_007 {
		t.Fatalf("month usage = %+v", usage)
	}

	// A second user is independent.
	if err := d.AddUserUsage(ctx, "u2", 10, 10); err != nil {
		t.Fatal(err)
	}
	usage2, err := d.MonthUserUsage(ctx, "u2", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if usage2.PromptTokens != 10 {
		t.Fatalf("user-2 usage = %+v", usage2)
	}

	// The previous-month window: a row dated last month is excluded from
	// this month's sum (the quota resets on the 1st).
	lastMonth := time.Now().UTC().AddDate(0, -1, 0).Format("2006-01") + "-15"
	if _, err := d.ExecContext(ctx, `INSERT INTO user_token_usage
		(user_id, day, prompt_tokens, completion_tokens, updated_at)
		VALUES ('u1', ?, 1000000, 0, ?)`, lastMonth, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	usage, err = d.MonthUserUsage(ctx, "u1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if usage.PromptTokens != 330_005 {
		t.Fatalf("last month leaked into the window: %+v", usage)
	}

	// Zero-token writes are no-ops (no rows).
	if err := d.AddUserUsage(ctx, "u3", 0, 0); err != nil {
		t.Fatal(err)
	}
	usage3, err := d.MonthUserUsage(ctx, "u3", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if usage3.PromptTokens != 0 || usage3.CompletionTokens != 0 {
		t.Fatalf("zero write created usage: %+v", usage3)
	}
}
