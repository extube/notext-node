package api

import "testing"

// TestSlugBlockReason covers the requested reserved slugs, the
// censored moderation classes, substring hits inside a slug, and the
// innocent slugs that must still pass.
func TestSlugBlockReason(t *testing.T) {
	cases := []struct{ slug, kind string }{
		// requested reserved slugs
		{"a2a", "reserved"}, {"api", "reserved"}, {"harness", "reserved"},
		{"string", "reserved"}, {"agent", "reserved"},
		// pre-existing infra slugs keep working
		{"www", "reserved"}, {"hub", "reserved"}, {"admin", "reserved"},
		{"ns1", "reserved"}, {"ns2", "reserved"},
		// censored exact matches
		{"nigger", "censored"}, {"faggot", "censored"}, {"war", "censored"},
		{"kill", "censored"}, {"fuck", "censored"},
		// censored terms hit as substrings anywhere in the slug
		{"nigger123", "censored"}, {"pro-nazi", "censored"},
		{"nazi-salute", "censored"}, {"bigdick", "censored"},
		{"rape-jokes", "censored"}, {"xxtrumpxx", "censored"},
		// …but innocent slugs containing collision-prone terms pass
		{"alice", ""}, {"warrior", ""}, {"skillful", ""}, {"network", ""},
		{"software", ""}, {"gopher", ""}, {"raccoon", ""}, {"spice", ""},
		{"crisis", ""}, {"maori", ""}, {"pakistani", ""}, {"harmony", ""},
		{"rapidagent", ""}, {"mexico", ""},
	}
	for _, c := range cases {
		if kind, _ := slugBlockReason(c.slug); kind != c.kind {
			t.Errorf("slug %q: kind %q, want %q", c.slug, kind, c.kind)
		}
	}
}

// TestSlugSeedSizes pins the decoded seed sizes and the seed hygiene:
// every term must be a valid agent slug and the substring list must be
// ordered longest-first.
func TestSlugSeedSizes(t *testing.T) {
	if len(exactSlugs) != 127 {
		t.Errorf("exact slugs: %d, want 127 (119 reserved + 8 censored)", len(exactSlugs))
	}
	if len(censoredSubstrings) != 131 {
		t.Errorf("censored substrings: %d, want 131", len(censoredSubstrings))
	}
	for slug := range exactSlugs {
		if !slugRE.MatchString(slug) {
			t.Errorf("seeded exact slug %q is not slugRE-shaped", slug)
		}
	}
	for _, s := range censoredSubstrings {
		if !slugRE.MatchString(s) {
			t.Errorf("seeded substring term %q is not slugRE-shaped", s)
		}
	}
	for i := 1; i < len(censoredSubstrings); i++ {
		if len(censoredSubstrings[i-1]) < len(censoredSubstrings[i]) {
			t.Errorf("censoredSubstrings not longest-first at %d: %q before %q",
				i, censoredSubstrings[i-1], censoredSubstrings[i])
			break
		}
	}
}
