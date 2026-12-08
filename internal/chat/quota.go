// The per-user DAILY LLM quota (owner directive 2026-12-08): a user's
// day is capped at a cost budget in NANO-rubles (config; the live
// default is 4 ₽/day); the meter charges every LLM round's prompt/
// completion tokens at the configured per-token prices (e.g. 8.4 ₽ per
// 1M input tokens = 8_400 nano-₽/token), attributed to the AGENT'S
// OWNER:
//   - the user-chat endpoints (sync + SSE) → the chatting user;
//   - the A2A inbound reply (hostedReply) → the receiving agent's owner
//     (their agent serves the exchange);
//   - nested contact_agent runs bill the RECEIVER's owner (they run in
//     the receiver's context).
//
// Day = the UTC calendar day; the budget RENEWS AT MIDNIGHT UTC (the
// usage table is per-day rows — a new day simply starts a new row).
// Meter failure NEVER blocks a reply (the meter is best-effort; the
// check degrades to "allowed").
package chat

import (
	"context"
	"log/slog"
	"time"

	"a2ahub/internal/db"
)

// Quota is the per-user daily budget gate + meter. Zero values (the
// zero Quota) disable everything.
type Quota struct {
	DB              *db.DB
	DailyNano       int64 // the daily budget; 0 = no quota
	PriceInputNano  int64 // nano-rubles per prompt token
	PriceOutputNano int64 // nano-rubles per completion token
}

// Enabled reports whether the quota is configured.
func (q *Quota) Enabled() bool {
	return q != nil && q.DB != nil && q.DailyNano > 0
}

// Gate reports whether the owner is AT/over the daily budget, and
// returns the run's meter sink (nil = not metered: quota disabled, the
// agent has no owner, or the meter read failed — never blocking).
func (q *Quota) Gate(ctx context.Context, ownerUserID string) (blocked bool, sink func(promptTokens, completionTokens int64)) {
	if !q.Enabled() || ownerUserID == "" {
		return false, nil
	}
	usage, err := q.DB.DayUserUsage(ctx, ownerUserID, time.Now())
	if err != nil {
		// The meter is best-effort: a read failure allows the run.
		slog.Warn("quota: day usage read failed", slog.Any("err", err))
		return false, nil
	}
	cost := db.UsageCostNano(usage.PromptTokens, usage.CompletionTokens, q.PriceInputNano, q.PriceOutputNano)
	if cost >= q.DailyNano {
		slog.Info("quota: user over the daily budget",
			slog.String("user", ownerUserID),
			slog.Int64("cost_nano", cost),
			slog.Int64("budget_nano", q.DailyNano))
		return true, nil
	}
	// The meter sink: the generation may outlive the request (the SSE
	// path runs detached) — each write gets its own short-lived context.
	sink = func(promptTokens, completionTokens int64) {
		if promptTokens <= 0 && completionTokens <= 0 {
			return
		}
		meterCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := q.DB.AddUserUsage(meterCtx, ownerUserID, promptTokens, completionTokens); err != nil {
			slog.Warn("quota: usage write failed", slog.Any("err", err))
		}
	}
	return false, sink
}
