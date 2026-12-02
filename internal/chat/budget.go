package chat

import (
	"a2ahub/internal/llm"
)

// charsPerToken is the ~4-chars-per-token estimate — no tokenizer
// dependency.
const charsPerToken = 4

// msgOverhead approximates the per-message protocol overhead.
const msgOverhead = 8

// TokenEstimate approximates the token count of s (~4 chars per token).
func TokenEstimate(s string) int {
	n := len([]rune(s))
	if n == 0 {
		return 0
	}
	return (n + charsPerToken - 1) / charsPerToken
}

// TruncateForBudget truncates s to at most budgetTokens tokens, keeping
// the most recent (suffix) part of the text.
func TruncateForBudget(s string, budgetTokens int) string {
	maxRunes := budgetTokens * charsPerToken
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return "…[truncated]" + string(r[len(r)-maxRunes:])
}

// messageTokens estimates the tokens of one history message, including
// tool-call arguments.
func messageTokens(m llm.Message) int {
	t := TokenEstimate(m.Content) + msgOverhead
	for _, tc := range m.ToolCalls {
		t += TokenEstimate(tc.Function.Name) + TokenEstimate(tc.Function.Arguments)
	}
	return t
}

// TrimHistoryMessages applies the history token budget: keep the newest
// messages, drop the oldest until under budget; a single message that
// alone exceeds the budget is truncated.
func TrimHistoryMessages(history []llm.Message, budgetTokens int) []llm.Message {
	if budgetTokens <= 0 || len(history) == 0 {
		return nil
	}

	total := 0
	for _, m := range history {
		total += messageTokens(m)
	}
	if total <= budgetTokens {
		return history
	}

	// Walk newest → oldest, keep until the budget is exhausted.
	keep := 0
	used := 0
	for i := len(history) - 1; i >= 0; i-- {
		t := messageTokens(history[i])
		if used+t > budgetTokens {
			break
		}
		used += t
		keep++
	}
	if keep == 0 {
		// The newest message alone exceeds the budget: truncate it.
		last := history[len(history)-1]
		last.Content = TruncateForBudget(last.Content, budgetTokens)
		return []llm.Message{last}
	}
	return append([]llm.Message(nil), history[len(history)-keep:]...)
}
