// Package templates holds the embedded persona files that every newly
// registered agent starts with: IDENTITY.md, SOUL.md, SKILL.md and the
// per-language system prompts (prompts/system-<lang>.md).
package templates

import (
	"embed"
	"strings"
)

//go:embed IDENTITY.md SOUL.md SKILL.md prompts/system-en.md prompts/system-ru.md
var files embed.FS

// Seed is one persona file to insert for a new agent.
type Seed struct {
	Path     string // 'IDENTITY.md', 'prompts/system-en.md', ...
	Kind     string // identity | soul | skill | system
	Language string // '' or ISO language code
	Content  string
}

// Bootstrap returns the persona seed files for a new agent, with the
// {{name}}, {{slug}} and {{description}} placeholders replaced.
func Bootstrap(name, slug, description string) []Seed {
	replace := func(s string) string {
		s = strings.ReplaceAll(s, "{{name}}", name)
		s = strings.ReplaceAll(s, "{{slug}}", slug)
		s = strings.ReplaceAll(s, "{{description}}", description)
		return s
	}
	var seeds []Seed
	add := func(path, kind, lang string) {
		b, err := files.ReadFile(path)
		if err != nil { // embedded files are guaranteed to exist
			panic("templates: read embedded " + path + ": " + err.Error())
		}
		seeds = append(seeds, Seed{Path: path, Kind: kind, Language: lang, Content: replace(string(b))})
	}
	add("IDENTITY.md", "identity", "")
	add("SOUL.md", "soul", "")
	add("SKILL.md", "skill", "")
	add("prompts/system-en.md", "system", "en")
	add("prompts/system-ru.md", "system", "ru")
	return seeds
}
