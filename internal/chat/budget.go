package chat

import (
	"a2ahub/internal/llm"
)

// Package-wide token estimate constants. Latin/digits-heavy text runs
// ~4 chars per token; Cyrillic runs ~2.5 chars per token in GLM-family
// tokenizers — using the latin constant on Russian chat UNDERCOUNTED
// real tokens ~2x (the "50k budget" shipped ~100k real tokens). The
// estimator is per-message script-aware: ≥30% Cyrillic runes → the
// cyrillic constant.
const (
	// charsPerToken is the ~4-chars-per-token estimate — no tokenizer
	// dependency (latin/digits-heavy text).
	charsPerToken = 4
	// cyrNum / cyrDen express 2.5 chars per token in integer math:
	// tokens = ceil(runes * cyrNum / cyrDen).
	cyrNum = 2
	cyrDen = 5
	// cyrillicShareNum / ShareDen is the heavy-Cyrillic threshold: the
	// message counts as Cyrillic when ≥ 30% of its runes are Cyrillic
	// (cyrillicRunes*10 ≥ totalRunes*3).
	cyrillicShareNum = 3
	cyrillicShareDen = 10
)

// msgOverhead approximates the per-message protocol overhead.
const msgOverhead = 8

// isCyrillicHeavy reports whether s is mostly Cyrillic (the share of
// Cyrillic runes is at least ~30%).
func isCyrillicHeavy(s string) bool {
	total := 0
	cyr := 0
	for _, r := range s {
		total++
		if (r >= 0x0400 && r <= 0x04FF) || (r >= 0x2DE0 && r <= 0x2DFF) || (r >= 0xA640 && r <= 0xA69F) {
			cyr++
		}
	}
	return total > 0 && cyr*cyrillicShareDen >= total*cyrillicShareNum
}

// TokenEstimate approximates the token count of s (script-aware: the
// ~4-chars-per-token latin estimate, ~2.5 for Cyrillic-heavy text).
func TokenEstimate(s string) int {
	n := len([]rune(s))
	if n == 0 {
		return 0
	}
	if isCyrillicHeavy(s) {
		return (n*cyrNum + cyrDen - 1) / cyrDen
	}
	return (n + charsPerToken - 1) / charsPerToken
}

// TruncateForBudget truncates s to at most budgetTokens tokens, keeping
// the most recent (suffix) part of the text (the same script-aware
// estimate as TokenEstimate).
func TruncateForBudget(s string, budgetTokens int) string {
	var maxRunes int
	if isCyrillicHeavy(s) {
		maxRunes = budgetTokens * cyrDen / cyrNum
	} else {
		maxRunes = budgetTokens * charsPerToken
	}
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
