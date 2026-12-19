// The per-agent DAILY LLM quota (owner directive 2026-12-15, was
// per-user per 2026-12-08): a user's day is capped at a cost budget in
// NANO-rubles (config; the live default is 4 ₽/day); the meter charges
// every LLM round's prompt/completion tokens at the configured
// per-token prices (e.g. 8.4 ₽ per 1M input tokens = 8_400 nano-₽/token),
// attributed to the ACTING/RECEIVING AGENT (the quota is an a2h_ per-
// agent feature; guest sandbox agents carry the lower guest budget):
//   - the chat send endpoints (sync + SSE, both a2h_) → the chatting agent;
//   - the A2A inbound reply (hostedReply) → the receiving agent;
//   - nested contact_agent runs bill the RECEIVER's agent (they run in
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

// Quota is the per-agent daily budget gate + meter (owner directive
// 2026-12-15, endpoint-space restructure: the quota is a property of
// the AGENT). Zero values (the zero Quota) disable everything.
type Quota struct {
	DB              *db.DB
	DailyNano       int64 // the daily budget; 0 = no quota
	GuestDailyNano  int64 // the budget of guest sandbox agents; 0 = guests blocked from chatting
	PriceInputNano  int64 // nano-rubles per prompt token
	PriceOutputNano int64 // nano-rubles per completion token
}

// Enabled reports whether the quota is configured.
func (q *Quota) Enabled() bool {
	return q != nil && q.DB != nil && q.DailyNano > 0
}

// budgetFor picks the effective daily budget for one agent: the guest
// sandbox budget when the agent is hidden (guest flag), the normal
// budget otherwise. guest=true with a zero guest budget means guests
// cannot chat at all — reported as over-budget.
func (q *Quota) budgetFor(guest bool) int64 {
	if guest {
		return q.GuestDailyNano
	}
	return q.DailyNano
}

// Gate reports whether the agent is AT/over the daily budget, and
// returns the run's meter sink (nil = not metered: quota disabled, the
// meter read failed — never blocking). Metering is keyed by the AGENT
// id; the `guest` flag selects the (lower) guest budget.
func (q *Quota) Gate(ctx context.Context, agentID string, guest bool) (blocked bool, sink func(promptTokens, completionTokens int64)) {
	if q == nil || q.DB == nil {
		return false, nil
	}
	budget := q.budgetFor(guest)
	if agentID == "" || budget <= 0 {
		return guest && q.GuestDailyNano <= 0, nil // guest with no budget = blocked; nobody else unblocked when quota is off
	}
	usage, err := q.DB.DayAgentUsage(ctx, agentID, time.Now())
	if err != nil {
		// The meter is best-effort: a read failure allows the run.
		slog.Warn("quota: day usage read failed", slog.Any("err", err))
		return false, nil
	}
	cost := db.UsageCostNano(usage.PromptTokens, usage.CompletionTokens, q.PriceInputNano, q.PriceOutputNano)
	if cost >= budget {
		slog.Info("quota: agent over the daily budget",
			slog.String("agent", agentID),
			slog.Bool("guest", guest),
			slog.Int64("cost_nano", cost),
			slog.Int64("budget_nano", budget))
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
		if err := q.DB.AddAgentUsage(meterCtx, agentID, promptTokens, completionTokens); err != nil {
			slog.Warn("quota: usage write failed", slog.Any("err", err))
		}
	}
	return false, sink
}
