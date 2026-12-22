package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"
)

// Reserved and censored agent slugs.
//
// The seed lists below are stored as base64-encoded strings: the
// censored list contains moderation terms (discrimination slurs,
// war/terror and politics slugs) that must not appear as plain text in
// the source, and the reserved list is encoded the same way for a
// uniform shape. SeedReservedSlugs decodes every non-empty line (one
// base64-encoded slug per line) and inserts them into the
// reserved_slugs table — the DB holds the plain slugs, the source never
// does.
//
// To add a slug later, append one line to the matching literal:
// `echo -n "<slug>" | base64`.
const reservedSlugsSeed = `
d3d3

YXBp

YTJh

aHVi

YWRtaW4=

YWRtaW5pc3RyYXRvcg==

cm9vdA==

c3VwZXJ1c2Vy

c3dhZ2dlcg==

c3dhZ2dlci1hcGk=

bWFpbA==

c210cA==

aW1hcA==

cG9wMw==

bnMx

bnMy

ZG5z

bXg=

ZnRw

c2Z0cA==

c3No

dnBu

aGFybmVzcw==

c3RyaW5n

YWdlbnQ=

YWdlbnRz

c3lzdGVt

bWU=

d2VsbC1rbm93bg==

ZGVtbw==

Z3Vlc3Q=

c2FuZGJveA==

b2F1dGg=

YXV0aA==

bG9naW4=

bG9nb3V0

c2lnbmlu

c2lnbnVw

cmVnaXN0ZXI=

cmVnaXN0cmF0aW9u

dG9rZW4=

dG9rZW5z

c2Vzc2lvbg==

c2Vzc2lvbnM=

YWNjb3VudA==

YWNjb3VudHM=

dXNlcg==

dXNlcnM=

cHJvZmlsZQ==

cHJvZmlsZXM=

c2V0dGluZ3M=

ZGFzaGJvYXJk

c2VhcmNo

c3RhdHVz

aGVhbHRo

aGVhbHRoeg==

cmVhZHl6

bWV0cmljcw==

cGluZw==

ZWNobw==

ZG9jcw==

ZG9j

aGVscA==

c3VwcG9ydA==

YWJvdXQ=

YmxvZw==

bmV3cw==

YXBw

d2Vi

bWFpbg==

aG9tZQ==

aW5kZXg=

cHVibGlj

cHJpdmF0ZQ==

YXNzZXRz

c3RhdGlj

Y2Ru

ZG93bmxvYWQ=

ZG93bmxvYWRz

dXBsb2Fkcw==

dXBsb2Fk

Z2F0ZXdheQ==

cHJveHk=

cmVsYXk=

c2VydmVy

c2VydmljZQ==

bm9kZQ==

ZGF0YWJhc2U=

ZGI=

c3Fs

d2ViaG9vaw==

d2ViaG9va3M=

Z3JhcGhxbA==

bm90ZXh0

YTJhaHVi

Y29udGFjdA==

Y29udGFjdHM=

c2tpbGw=

c2tpbGxz

dGFzaw==

dGFza3M=

Y2hhdA==

Y2hhdHM=

bWVzc2FnZQ==

bWVzc2FnZXM=

Y29udmVyc2F0aW9u

Y29udmVyc2F0aW9ucw==

cXVvdGE=

YmlsbGluZw==

cGF5bWVudA==

cGF5bWVudHM=

cHJpdmFjeQ==

dGVybXM=

bGVnYWw=

Y29va2llcw==

c2VjdXJpdHk=

YWJ1c2U=

cmVwb3J0

ZG1jYQ==
`

const censoredSlugsSeed = `
bmlnZ2Vy

bmlnZ2E=

bjFnZ2Vy

bmxnZ2E=

ZmFnZ290

ZjRnZ290

Zmd0

a2lrZQ==

c3BpYw==

d2V0YmFjaw==

Y2hpbms=

Z29vaw==

cGFraQ==

cmV0YXJk

cmV0YXJkcw==

dHJhbm55

dHJhbm5pZXM=

ZHlrZQ==

Y29vbg==

Z29sbGl3b2c=

aG9ua2V5

Z3Jpbmdv

cmFnaGVhZA==

c2FuZG5pZ2dlcg==

dG93ZWxoZWFk

Y2FtZWxqb2NrZXk=

aGl0bGVy

YWRvbGYtaGl0bGVy

bmF6aQ==

bmF6aXM=

bnNkYXA=

dGhpcmQtcmVpY2g=

aGVpbA==

c2llZy1oZWls

ZnVocmVy

a2tr

a3Uta2x1eC1rbGFu

a2x1eC1rbGFu

d2hpdGUtcG93ZXI=

cmFjZXdhcg==

aG9sb2hvYXg=

Z2Vub2NpZGU=

aG9sb2NhdXN0

ZXRobmljLWNsZWFuc2luZw==

dGVycm9y

dGVycm9yaXN0

dGVycm9yaXN0cw==

dGVycm9yaXNt

aXNpcw==

aXNpbA==

ZGFlc2g=

dGFsaWJhbg==

YWwtcWFlZGE=

YWxxYWVkYQ==

YWwtbnVzcmE=

Ym9rby1oYXJhbQ==

amloYWRp

amloYWRpc3Q=

bWFzc2FjcmU=

bXVyZGVy

bXVyZGVyZXI=

a2lsbGVy

a2lsbA==

c2xhdWdodGVy

cmFwZQ==

cmFwaXN0

bW9sZXN0ZXI=

cGVkb3BoaWxl

YmVoZWFkaW5n

Z29yZQ==

c251ZmY=

c3VpY2lkZQ==

Ym9tYmVy

Ym9tYg==

Ym9tYmluZw==

c3RhbGlu

bGVuaW4=

bWFv

bXVzc29saW5p

ZnJhbmNv

cG9sLXBvdA==

cGlub2NoZXQ=

cHV0aW4=

bWVkdmVkZXY=

bGF2cm92

dHJ1bXA=

YmlkZW4=

b2JhbWE=

a2ltLWpvbmctdW4=

a2ltLWpvbmctaWw=

a2hhbWVuZWk=

YXlhdG9sbGFo

bmV0YW55YWh1

ZXJkb2dhbg==

eGktamlucGluZw==

bmF6aXNt

ZmFzY2lzbQ==

Y29tbXVuaXNt

c3RhbGluaXNt

bWFvaXNt

bGVuaW5pc20=

emlvbmlzbQ==

YW50aXNlbWl0aXNt

cmFjaXNt

cmFjaXN0

c2V4aXNt

c2V4aXN0

aG9tb3Bob2JpYQ==

aG9tb3Bob2JpYw==

dHJhbnNwaG9iaWE=

dHJhbnNwaG9iaWM=

aXNsYW1vcGhvYmlh

eGVub3Bob2JpYQ==

c3VwcmVtYWNpc20=

d2hpdGUtc3VwcmVtYWN5

YXBhcnRoZWlk

bWFnYQ==

Z29w

cmVwdWJsaWNhbg==

ZGVtb2NyYXQ=

ZGVtb2NyYXRz

YnJleGl0

YWZk

d2Fy
`

// decodeSlugSeed decodes a base64 line-seeded slug list. One slug per
// line; empty lines and surrounding whitespace are ignored.
func decodeSlugSeed(seed string) ([]string, error) {
	var slugs []string
	for _, line := range strings.Fields(seed) {
		raw, err := base64.StdEncoding.DecodeString(line)
		if err != nil {
			return nil, fmt.Errorf("db: decode slug seed %q: %w", line, err)
		}
		slug := strings.TrimSpace(string(raw))
		if slug != "" {
			slugs = append(slugs, slug)
		}
	}
	return slugs, nil
}

// SeedReservedSlugs decodes the reserved + censored seed lists and
// inserts every slug into reserved_slugs (idempotent INSERT OR
// IGNORE). Existing rows keep their kind. Returns the number of slugs
// in the table after the seed.
func (d *DB) SeedReservedSlugs() (int, error) {
	lists := []struct {
		kind string
		seed string
	}{
		{"reserved", reservedSlugsSeed},
		{"censored", censoredSlugsSeed},
	}
	for _, l := range lists {
		slugs, err := decodeSlugSeed(l.seed)
		if err != nil {
			return 0, fmt.Errorf("db: reserved slug seed (%s): %w", l.kind, err)
		}
		for _, slug := range slugs {
			if _, err := d.Exec(
				`INSERT INTO reserved_slugs (slug, kind, created_at)
				 VALUES (?, ?, ?)
				 ON CONFLICT(slug) DO NOTHING`,
				slug, l.kind, nowUTC(),
			); err != nil {
				return 0, fmt.Errorf("db: seed reserved slug %q: %w", slug, err)
			}
		}
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM reserved_slugs`).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count reserved slugs: %w", err)
	}
	return n, nil
}

// ReservedSlugKind reports the kind ("reserved" or "censored") of a
// seeded slug, or "" when the slug is not seeded and thus registrable
// (uniqueness/cool-down are separate checks).
func (d *DB) ReservedSlugKind(ctx context.Context, slug string) (string, error) {
	var kind string
	err := d.QueryRowContext(ctx,
		`SELECT kind FROM reserved_slugs WHERE slug = ?`, slug).Scan(&kind)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("db: reserved slug lookup: %w", err)
	}
	return kind, nil
}
