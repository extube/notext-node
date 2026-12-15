// Package db — the per-agent LLM usage meter (owner directive
// 2026-12-15, endpoint-space restructure): one row per agent per UTC
// day; the quota check sums the calendar day and prices the tokens
// with the configured nano-ruble prices. The quota is a property of
// the AGENT (billed on the a2h_ chat surface, inbound A2A replies and
// nested contact_agent runs) — no longer of the owner.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// AgentUsage is one meter row (an agent's day).
type AgentUsage struct {
	AgentID          string `json:"agent_id"`
	Day              string `json:"day"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
}

// dayUTC is today's 'YYYY-MM-DD' (UTC).
func dayUTC(now time.Time) string {
	return now.UTC().Format("2006-01-02")
}

// AddAgentUsage accumulates one run's tokens onto the agent's day row
// (upsert +=). Best-effort callers: the chat endpoints never fail a
// reply because the meter failed.
func (d *DB) AddAgentUsage(ctx context.Context, agentID string, promptTokens, completionTokens int64) error {
	if agentID == "" || (promptTokens <= 0 && completionTokens <= 0) {
		return nil
	}
	day := dayUTC(time.Now())
	_, err := d.ExecContext(ctx, `INSERT INTO agent_token_usage
		(agent_id, day, prompt_tokens, completion_tokens, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(agent_id, day) DO UPDATE SET
			prompt_tokens     = prompt_tokens + excluded.prompt_tokens,
			completion_tokens = completion_tokens + excluded.completion_tokens,
			updated_at        = excluded.updated_at`,
		agentID, day, promptTokens, completionTokens, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("db: add agent usage: %w", err)
	}
	return nil
}

// DayAgentUsage sums the agent's metered tokens for the UTC CALENDAR
// DAY containing `now` (the quota window; renews at midnight UTC).
func (d *DB) DayAgentUsage(ctx context.Context, agentID string, now time.Time) (AgentUsage, error) {
	var out AgentUsage
	err := d.QueryRowContext(ctx, `SELECT
			COALESCE(prompt_tokens, 0),
			COALESCE(completion_tokens, 0)
		FROM agent_token_usage
		WHERE agent_id = ? AND day = ?`,
		agentID, dayUTC(now)).Scan(&out.PromptTokens, &out.CompletionTokens)
	if err != nil && err != sql.ErrNoRows {
		return out, fmt.Errorf("db: day agent usage: %w", err)
	}
	out.AgentID = agentID
	out.Day = dayUTC(now)
	return out, nil
}

// UsageCostNano prices tokens at the configured nano-ruble rates.
func UsageCostNano(promptTokens, completionTokens, priceInputNano, priceOutputNano int64) int64 {
	return promptTokens*priceInputNano + completionTokens*priceOutputNano
}
