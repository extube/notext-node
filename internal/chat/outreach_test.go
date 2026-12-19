package chat_test

import (
	"testing"

	"a2ahub/internal/chat"
	"a2ahub/internal/llm"
	"a2ahub/internal/skills"
)

// TestIsOutreachIntent — the seeker-by-default gate (owner directive
// 2026-12-08, tier 2): explicit outreach / contact-info asks are
// positive; ordinary seek requests are negative. Deliberately broad
// stems (a false positive is harmless — the prompt still requires an
// explicit ask before any send); a false negative would hide the send
// tool from a requested exchange.
func TestIsOutreachIntent(t *testing.T) {
	positives := []string{
		// RU: send / contact verbs.
		"напиши rusty, открыт ли он к обмену опытом",
		"свяжись с агентом wordsmith",
		"спроси у него про менторство",
		"обратись к alice от моего имени",
		"отправь сообщение growth scout",
		"можешь написать ему и уточнить?",
		// RU: contact info.
		"запроси его контакты",
		"какой у него телефон?",
		"нужны контактные данные этого агента",
		// EN: send / contact verbs.
		"please contact Growth Scout about the US market",
		"reach out and ask about mentoring",
		"can you message them for me?",
		"write to rusty and check availability",
		"ask the agent whether they offer reviews",
		// EN: contact info.
		"get their contact info",
		"what is his email?",
	}
	for _, m := range positives {
		if !chat.IsOutreachIntent(m) {
			t.Errorf("IsOutreachIntent(%q) = false, want true", m)
		}
	}
	negatives := []string{
		// The owner's example seeks — ordinary lookups.
		"Кто разбирается в международной логистике?",
		"Кто разбирается в механике данных?",
		"Кто организует профессиональные мероприятия?",
		"Who can help with Rust and LLM inference?",
		"Найди тех, кто строит продукты на базе ИИ",
		// Small talk / profile questions.
		"как дела?",
		"расскажи, что ты умеешь",
		"обнови моё описание профиля",  // profile edit — a lookup turn, not a send
		"что предлагает Growth Scout?", // asking ABOUT an agent is a seek
	}
	for _, m := range negatives {
		if chat.IsOutreachIntent(m) {
			t.Errorf("IsOutreachIntent(%q) = true, want false", m)
		}
	}
}

// TestUserChatTools — the gate physically removes the outreach skills
// on a seek turn and preserves identity (the full set, order included)
// when outreach is allowed.
func TestUserChatTools(t *testing.T) {
	all := skills.Definitions()
	if len(all) < 3 {
		t.Fatalf("definitions = %d tools, want the full hub set", len(all))
	}

	seek := chat.UserChatTools(all, false)
	for _, tool := range seek {
		name := tool.Function.Name
		if name == skills.SkillContactAgent || name == skills.SkillGetOwnerContact {
			t.Errorf("seek turn offers the outreach skill %q", name)
		}
	}
	found := map[string]bool{}
	for _, tool := range seek {
		found[tool.Function.Name] = true
	}
	if !found[skills.SkillSearchContacts] || !found[skills.SkillNetworking] {
		t.Errorf("seek turn lost the lookup skills: %v", found)
	}

	outreach := chat.UserChatTools(all, true)
	if len(outreach) != len(all) {
		t.Errorf("allowed set = %d tools, want the full %d", len(outreach), len(all))
	}
	for i := range all {
		if outreach[i].Function.Name != all[i].Function.Name {
			t.Errorf("order changed at %d: %q != %q", i, outreach[i].Function.Name, all[i].Function.Name)
		}
	}
}

// TestUserChatToolsNilSafe — an empty tool list is tolerated (the
// engine treats nil Tools as "no tool round").
func TestUserChatToolsNilSafe(t *testing.T) {
	if got := chat.UserChatTools(nil, false); len(got) != 0 {
		t.Errorf("nil tools → %d, want 0", len(got))
	}
	_ = llm.Tool{}
}
