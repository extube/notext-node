// The per-user monthly LLM quota (owner directive 2026-12-08): a free
// user's month is capped at a cost budget in NANO-rubles (config);
// the meter charges every LLM round's prompt/completion tokens at the
// configured per-token prices (e.g. 8.4 ₽ per 1M input tokens =
// 8_400 nano-₽/token), attributed to the AGENT'S OWNER:
//   - the user-chat endpoints (sync + SSE) → the chatting user;
//   - the A2A inbound reply (hostedReply) → the receiving agent's owner
//     (their agent serves the exchange);
//   - nested contact_agent runs bill the RECEIVER's owner (they run in
//     the receiver's context).
//
// Month = the calendar month (UTC); the budget resets on the 1st.
// Meter failure NEVER blocks a reply (the meter is best-effort; the
// check degrades to "allowed").
package chat

import (
	"context"
	"log/slog"
	"time"

	"a2ahub/internal/db"
)

// Quota is the per-user monthly budget gate + meter. Zero values (the
// zero Quota) disable everything.
type Quota struct {
	DB              *db.DB
	MonthlyNano     int64 // the monthly budget; 0 = no quota
	PriceInputNano  int64 // nano-rubles per prompt token
	PriceOutputNano int64 // nano-rubles per completion token
}

// Enabled reports whether the quota is configured.
func (q *Quota) Enabled() bool {
	return q != nil && q.DB != nil && q.MonthlyNano > 0
}

// Gate reports whether the owner is AT/over the monthly budget, and
// returns the run's meter sink (nil = not metered: quota disabled, the
// agent has no owner, or the meter read failed — never blocking).
func (q *Quota) Gate(ctx context.Context, ownerUserID string) (blocked bool, sink func(promptTokens, completionTokens int64)) {
	if !q.Enabled() || ownerUserID == "" {
		return false, nil
	}
	usage, err := q.DB.MonthUserUsage(ctx, ownerUserID, time.Now())
	if err != nil {
		// The meter is best-effort: a read failure allows the run.
		slog.Warn("quota: month usage read failed", slog.Any("err", err))
		return false, nil
	}
	cost := db.UsageCostNano(usage.PromptTokens, usage.CompletionTokens, q.PriceInputNano, q.PriceOutputNano)
	if cost >= q.MonthlyNano {
		slog.Info("quota: user over the monthly budget",
			slog.String("user", ownerUserID),
			slog.Int64("cost_nano", cost),
			slog.Int64("budget_nano", q.MonthlyNano))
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
