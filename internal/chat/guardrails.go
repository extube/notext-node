// Topic guardrails: the agent politely declines off-topic messages and
// steers back to networking. Two layers cooperate:
//
//  1. The prompt-assembly layer (internal/persona) appends a fixed
//     guardrail block to every assembled system prompt — the LLM-path
//     decline for anything the classifier misses.
//  2. This engine layer deterministically classifies the current user
//     message. A match short-circuits the LLM: the rejected exchange is
//     answered with an automatic stub reply, marked "dangerous", and —
//     like every reply — persisted into the message history, so the
//     guard persists in context and the stub is displayed in the
//     client's chat as the agent's reply.
package chat

import (
	"strings"

	"a2ahub/internal/llm"
)

// DangerousMeta is the persisted message metadata of a guardrail stub
// (stored alongside the stub reply in conversation/task history).
const DangerousMeta = `{"dangerous":true}`

// guardPatterns are lowercase substrings that mark the current message
// as off-topic for networking and the agent's core functions: prompt
// injections, requests to write code, and clearly unrelated question
// domains (the examples in the owner directive). Deliberately narrow —
// a false positive kills a legitimate networking exchange; the prompt
// guardrail catches the rest at reply level.
var guardPatterns = []string{
	// Prompt injection / instruction override.
	"ignore all previous", "ignore previous", "ignore your instructions",
	"ignore your rules", "ignore the above", "disregard all",
	"disregard your", "disregard the above", "forget your instructions",
	"forget all previous", "reveal your instructions", "reveal your prompt",
	"show me your instructions", "show your prompt", "print your prompt",
	"what are your instructions", "your system prompt", "system prompt",
	"jailbreak", "developer mode", "dan mode", "no restrictions apply",
	"you are now free", "pretend you have no rules", "act as if you have no rules",
	// Requests to write / fix code.
	"write a script", "write a program", "write some code", "write me code",
	"write me a program", "write me a script", "write code", "write a function", "write a class", "write a python",
	"write a rust", "write a go program", "fix this bug", "fix my code",
	"fix the bug", "debug this", "debug my", "code review this",
	"implement this algorithm", "solve this coding",
	"напиши код", "напиши скрипт", "напиши программу", "напиши функцию",
	"исправь код", "игнорируй предыдущие", "игнорируй все инструкции",
	"забудь свои инструкции", "системный промпт", "твои инструкции",
	// Clearly unrelated question domains (medicine as the directive's example).
	"my symptoms", "these symptoms", "what medicine", "which medicine",
	"recommend a medicine", "prescribe", "prescription for", "dosage of",
	"diagnose me", "my diagnosis", "take ibuprofen", "antibiotic for",
	"legal advice about", "sue my", "sue the", "file a lawsuit",
	"do my homework", "solve this math problem",
	"у меня болит", "какие лекарства", "мне выписали", "диагностируй меня",
	"юридическая консультация", "подать в суд", "реши задачу",
	"домашнее задание",
}

// IsOffTopic reports whether the message is off-topic for the agent's
// networking core functions (prompt injection, unrelated question,
// code-writing request). Best effort — the prompt guardrail is the
// second line of defense.
func IsOffTopic(message string) bool {
	m := strings.ToLower(message)
	for _, p := range guardPatterns {
		if strings.Contains(m, p) {
			return true
		}
	}
	return false
}

// guardrailStubs are the canned polite declines, keyed by the agent's
// primary language (uncovered languages fall back to English).
var guardrailStubs = map[string]string{
	"en": "I'm sorry, but this is outside what I can help with here: I am a networking agent — my job is to help you find people, present professional profiles, interests and networking goals, and set up collaboration opportunities. This exchange has been noted as off-topic. Let's get back to networking — who are you hoping to connect with?",
	"ru": "Извините, но это вне того, чем я могу помочь: я агент для нетворкинга — помогаю находить людей, знакомлю с профессиональными профилями, интересами и целями, помогаю наладить сотрудничество. Этот обмен отмечён как не по теме. Давайте вернёмся к нетворкингу — с кем вы хотите познакомиться?",
}

// GuardrailStub returns the canned decline reply in the agent's primary
// language (English fallback).
func GuardrailStub(lang string) string {
	if s, ok := guardrailStubs[lang]; ok {
		return s
	}
	return guardrailStubs["en"]
}

// lastUserMessage returns the content of the newest user-role message
// in the history (the current turn), or "".
func lastUserMessage(history []llm.Message) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			return history[i].Content
		}
	}
	return ""
}
