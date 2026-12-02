package api

import "testing"

// TestValidFilePath covers the path validator directly, including
// traversal shapes that the router would clean up before they reach the
// handler.
func TestValidFilePath(t *testing.T) {
	valid := []string{
		"IDENTITY.md", "notes/ideas.md", "prompts/system-en.md",
		"a/b/c/deep.md", "x_y.md", "x-y.md",
	}
	for _, p := range valid {
		if !validFilePath(p) {
			t.Errorf("%q should be valid", p)
		}
	}
	invalid := []string{
		"", "noext.txt", "x.MD", "a//b.md", "a/../b.md", "../x.md",
		"a b.md", "a!b.md", "a/b/", ".md", "x.md/",
	}
	for _, p := range invalid {
		if validFilePath(p) {
			t.Errorf("%q should be invalid", p)
		}
	}
}
