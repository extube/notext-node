package db

import (
	"context"
	"strings"
	"testing"
)

// TestSeedReservedSlugs decodes the base64 seed lists and verifies the
// requested reserved slugs plus the censored moderation classes land
// in the table; registrable slugs must NOT be seeded.
func TestSeedReservedSlugs(t *testing.T) {
	d, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil { // Migrate runs SeedReservedSlugs
		t.Fatalf("migrate: %v", err)
	}

	// Seeding is idempotent: a second pass must not change the count.
	n, err := d.SeedReservedSlugs()
	if err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	var n2 int
	if err := d.QueryRow(`SELECT COUNT(*) FROM reserved_slugs`).Scan(&n2); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != n2 {
		t.Fatalf("seed not idempotent: %d then %d", n, n2)
	}

	// Decoding the seed literals yields exactly the table contents.
	reserved, err := decodeSlugSeed(reservedSlugsSeed)
	if err != nil {
		t.Fatalf("decode reserved: %v", err)
	}
	censored, err := decodeSlugSeed(censoredSlugsSeed)
	if err != nil {
		t.Fatalf("decode censored: %v", err)
	}
	if len(reserved) != 119 || len(censored) != 124 {
		t.Fatalf("decoded sizes: reserved=%d (want 119) censored=%d (want 124)",
			len(reserved), len(censored))
	}
	if n != len(reserved)+len(censored) {
		t.Fatalf("seeded %d, want %d", n, len(reserved)+len(censored))
	}

	for slug, want := range map[string]string{
		// requested reserved slugs
		"a2a": "reserved", "api": "reserved", "harness": "reserved",
		"string": "reserved", "agent": "reserved",
		// pre-existing infra slugs keep working
		"www": "reserved", "hub": "reserved", "admin": "reserved",
		"ns1": "reserved", "ns2": "reserved",
		// moderation classes
		"nigger": "censored", "faggot": "censored", // discrimination
		"nazi": "censored", "hitler": "censored", // hate symbols
		"isis": "censored", "genocide": "censored", // war/terror
		"putin": "censored", "trump": "censored", // politics
		// plain words stay registrable
		"alice": "", "warrior": "", "harmony": "",
	} {
		kind, err := d.ReservedSlugKind(context.Background(), slug)
		if err != nil {
			t.Fatalf("lookup %s: %v", slug, err)
		}
		if kind != want {
			t.Errorf("slug %q: kind %q, want %q", slug, kind, want)
		}
	}

	// All seeded slugs must be valid agent slugs (slugRE shape).
	for _, slug := range append(append([]string{}, reserved...), censored...) {
		if len(slug) > 63 || strings.ContainsAny(slug, " _/ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			t.Errorf("seeded slug %q is not slugRE-shaped", slug)
		}
	}
}
