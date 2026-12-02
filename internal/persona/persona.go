// Package persona assembles the system prompt of an agent from its
// persona files and profiles.
//
// Assembly order (fresh per request, sha256-cached):
//
//  1. prompts/system-<primary_language>.md  (fallback: en → lowest sorted)
//  2. IDENTITY.md
//  3. SOUL.md
//  4. SKILL.md
//  5. profiles (about / offers / seeks as a context block)
package persona

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"

	"a2ahub/internal/db"
)

// maxCacheEntries bounds the sha256 prompt cache.
const maxCacheEntries = 256

// Assembler builds and caches assembled system prompts.
type Assembler struct {
	db *db.DB

	mu    sync.Mutex
	cache map[string]string
}

// NewAssembler returns an Assembler for the given database.
func NewAssembler(d *db.DB) *Assembler {
	return &Assembler{db: d, cache: make(map[string]string)}
}

// Assemble returns the full system prompt of the agent. langOverride
// (e.g. from ?lang=) replaces the agent's primary language.
func (a *Assembler) Assemble(ctx context.Context, agent *db.Agent, langOverride string) (string, error) {
	lang := agent.PrimaryLanguage
	if langOverride != "" {
		lang = langOverride
	}

	// System prompt file: prompts/system-<lang>.md, fallback en, then
	// lowest sorted prompts/system-*.md.
	sysFile, err := a.db.GetAgentFile(ctx, agent.ID, "prompts/system-"+lang+".md")
	if err == db.ErrNotFound {
		sysFile, err = a.db.GetAgentFile(ctx, agent.ID, "prompts/system-en.md")
	}
	if err == db.ErrNotFound {
		sysFile, err = a.lowestSystemFile(ctx, agent.ID)
	}
	if err != nil && err != db.ErrNotFound {
		return "", fmt.Errorf("persona: system file: %w", err)
	}

	files, err := a.db.ListAgentFilesByKind(ctx, agent.ID, "identity")
	if err != nil {
		return "", fmt.Errorf("persona: identity files: %w", err)
	}
	identity := fileContents(files, "IDENTITY.md")
	files, err = a.db.ListAgentFilesByKind(ctx, agent.ID, "soul")
	if err != nil {
		return "", fmt.Errorf("persona: soul files: %w", err)
	}
	soul := fileContents(files, "SOUL.md")
	files, err = a.db.ListAgentFilesByKind(ctx, agent.ID, "skill")
	if err != nil {
		return "", fmt.Errorf("persona: skill files: %w", err)
	}
	skill := fileContents(files, "SKILL.md")

	profiles, err := a.db.ListAgentProfiles(ctx, agent.ID)
	if err != nil {
		return "", fmt.Errorf("persona: profiles: %w", err)
	}

	// Cache key: sha256 over every input that can change the output.
	var keyInput strings.Builder
	if sysFile != nil {
		keyInput.WriteString(sysFile.Path + "\x00" + sysFile.SHA256 + "\x00")
	}
	keyInput.WriteString(identity + "\x00" + soul + "\x00" + skill + "\x00")
	for _, p := range profiles {
		keyInput.WriteString(p.Kind + "\x00" + p.Text + "\x00" + strings.Join(p.Tags, ",") + "\x00")
	}
	key := sha256.Sum256([]byte(keyInput.String()))
	keyHex := hex.EncodeToString(key[:])

	a.mu.Lock()
	prompt, ok := a.cache[keyHex]
	a.mu.Unlock()
	if ok {
		return prompt, nil
	}

	var b strings.Builder
	if sysFile != nil {
		b.WriteString(strings.TrimSpace(sysFile.Content))
		b.WriteString("\n\n")
	}
	for _, part := range []string{identity, soul, skill} {
		if part != "" {
			b.WriteString(part)
			b.WriteString("\n\n")
		}
	}
	if block := profilesBlock(profiles); block != "" {
		b.WriteString(block)
	}
	prompt = strings.TrimSpace(b.String())

	a.mu.Lock()
	if len(a.cache) >= maxCacheEntries {
		a.cache = make(map[string]string) // simple reset eviction
	}
	a.cache[keyHex] = prompt
	a.mu.Unlock()
	return prompt, nil
}

// lowestSystemFile returns the prompts/system-*.md file with the lowest
// sorted path.
func (a *Assembler) lowestSystemFile(ctx context.Context, agentID string) (*db.AgentFile, error) {
	files, err := a.db.ListAgentFilesByKind(ctx, agentID, "system")
	if err != nil {
		return nil, err
	}
	var best *db.AgentFile
	for i := range files {
		if !strings.HasPrefix(files[i].Path, "prompts/system-") {
			continue
		}
		if best == nil || files[i].Path < best.Path {
			best = &files[i]
		}
	}
	if best == nil {
		return nil, db.ErrNotFound
	}
	return best, nil
}

// fileContents joins the given kind's files, preferring the canonical
// path when present.
func fileContents(files []db.AgentFile, canonical string) string {
	var parts []string
	for _, f := range files {
		if f.Path == canonical {
			return strings.TrimSpace(f.Content)
		}
		parts = append(parts, strings.TrimSpace(f.Content))
	}
	return strings.Join(parts, "\n\n")
}

// profilesBlock renders about/offers/seeks as a prompt context block.
func profilesBlock(profiles []db.Profile) string {
	if len(profiles) == 0 {
		return ""
	}
	kindTitle := map[string]string{"about": "About", "offers": "Offers", "seeks": "Seeks"}
	byKind := make(map[string]db.Profile, len(profiles))
	kinds := make([]string, 0, len(profiles))
	for _, p := range profiles {
		if _, seen := byKind[p.Kind]; !seen {
			kinds = append(kinds, p.Kind)
		}
		byKind[p.Kind] = p
	}
	sort.Strings(kinds)

	var b strings.Builder
	b.WriteString("## Profiles\n\n")
	for i, kind := range kinds {
		if i > 0 {
			b.WriteString("\n")
		}
		p := byKind[kind]
		b.WriteString("### " + kindTitle[kind] + "\n")
		b.WriteString(strings.TrimSpace(p.Text))
		b.WriteString("\n")
		if len(p.Tags) > 0 {
			b.WriteString("Tags: " + strings.Join(p.Tags, ", ") + "\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// TokenEstimate approximates the token count of s (~4 chars per token).
// (Estimation itself lives in internal/chat — see budget.go.)
