// Package db — the per-user LLM usage meter (owner directive
// 2026-12-08): one row per user per UTC day; the monthly quota check
// sums the calendar month and prices the tokens with the configured
// nano-ruble prices.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// UserUsage is one meter row (a user's day).
type UserUsage struct {
	UserID           string `json:"user_id"`
	Day              string `json:"day"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
}

// dayUTC is today's 'YYYY-MM-DD' (UTC).
func dayUTC(now time.Time) string {
	return now.UTC().Format("2006-01-02")
}

// AddUserUsage accumulates one run's tokens onto the user's day row
// (upsert +=). Best-effort callers: the chat endpoints never fail a
// reply because the meter failed.
func (d *DB) AddUserUsage(ctx context.Context, userID string, promptTokens, completionTokens int64) error {
	if userID == "" || (promptTokens <= 0 && completionTokens <= 0) {
		return nil
	}
	day := dayUTC(time.Now())
	_, err := d.ExecContext(ctx, `INSERT INTO user_token_usage
		(user_id, day, prompt_tokens, completion_tokens, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id, day) DO UPDATE SET
			prompt_tokens     = prompt_tokens + excluded.prompt_tokens,
			completion_tokens = completion_tokens + excluded.completion_tokens,
			updated_at        = excluded.updated_at`,
		userID, day, promptTokens, completionTokens, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("db: add user usage: %w", err)
	}
	return nil
}

// DayUserUsage sums the user's metered tokens for the UTC CALENDAR DAY
// containing `now` (the quota window; renews at midnight UTC).
func (d *DB) DayUserUsage(ctx context.Context, userID string, now time.Time) (UserUsage, error) {
	var out UserUsage
	err := d.QueryRowContext(ctx, `SELECT
			COALESCE(prompt_tokens, 0),
			COALESCE(completion_tokens, 0)
		FROM user_token_usage
		WHERE user_id = ? AND day = ?`,
		userID, dayUTC(now)).Scan(&out.PromptTokens, &out.CompletionTokens)
	if err != nil && err != sql.ErrNoRows {
		return out, fmt.Errorf("db: day user usage: %w", err)
	}
	out.UserID = userID
	out.Day = dayUTC(now)
	return out, nil
}

// UsageCostNano prices tokens at the configured nano-ruble rates.
func UsageCostNano(promptTokens, completionTokens, priceInputNano, priceOutputNano int64) int64 {
	return promptTokens*priceInputNano + completionTokens*priceOutputNano
}
