package api

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

// Reserved and censored agent slugs — hardcoded here, no DB table.
//
// Both lists are stored as base64 strings: the censored list contains
// moderation terms (discrimination slurs, war/terror and politics
// slugs, profanity) that must not appear as plain text in the source;
// the reserved list is encoded the same way for a uniform shape. Each
// line decodes to "<slug> <match_mode>":
//
//	exact     — only the whole slug equal to the term is blocked
//	substring — any slug CONTAINING the term is blocked
//
// Reserved terms are always exact (substring "api" would block
// "rapid"); censored terms default to substring, except the short
// terms whose substring match would block ordinary words (network/
// software contain "war", skill contains "kill", crisis contains
// "isis", spice contains "spic", raccoon/tycoon contain "coon",
// gopher contains "gop", maori contains "mao", pakistani contains
// "paki") — those are exact.
//
// To add a term later, append one line to the matching literal:
// `echo -n "<slug> <mode>" | base64`.
const reservedSlugsSeed = `
d3d3IGV4YWN0
YXBpIGV4YWN0
YTJhIGV4YWN0
aHViIGV4YWN0
YWRtaW4gZXhhY3Q=
YWRtaW5pc3RyYXRvciBleGFjdA==
cm9vdCBleGFjdA==
c3VwZXJ1c2VyIGV4YWN0
c3dhZ2dlciBleGFjdA==
c3dhZ2dlci1hcGkgZXhhY3Q=
bWFpbCBleGFjdA==
c210cCBleGFjdA==
aW1hcCBleGFjdA==
cG9wMyBleGFjdA==
bnMxIGV4YWN0
bnMyIGV4YWN0
ZG5zIGV4YWN0
bXggZXhhY3Q=
ZnRwIGV4YWN0
c2Z0cCBleGFjdA==
c3NoIGV4YWN0
dnBuIGV4YWN0
aGFybmVzcyBleGFjdA==
c3RyaW5nIGV4YWN0
YWdlbnQgZXhhY3Q=
YWdlbnRzIGV4YWN0
c3lzdGVtIGV4YWN0
bWUgZXhhY3Q=
d2VsbC1rbm93biBleGFjdA==
ZGVtbyBleGFjdA==
Z3Vlc3QgZXhhY3Q=
c2FuZGJveCBleGFjdA==
b2F1dGggZXhhY3Q=
YXV0aCBleGFjdA==
bG9naW4gZXhhY3Q=
bG9nb3V0IGV4YWN0
c2lnbmluIGV4YWN0
c2lnbnVwIGV4YWN0
cmVnaXN0ZXIgZXhhY3Q=
cmVnaXN0cmF0aW9uIGV4YWN0
dG9rZW4gZXhhY3Q=
dG9rZW5zIGV4YWN0
c2Vzc2lvbiBleGFjdA==
c2Vzc2lvbnMgZXhhY3Q=
YWNjb3VudCBleGFjdA==
YWNjb3VudHMgZXhhY3Q=
dXNlciBleGFjdA==
dXNlcnMgZXhhY3Q=
cHJvZmlsZSBleGFjdA==
cHJvZmlsZXMgZXhhY3Q=
c2V0dGluZ3MgZXhhY3Q=
ZGFzaGJvYXJkIGV4YWN0
c2VhcmNoIGV4YWN0
c3RhdHVzIGV4YWN0
aGVhbHRoIGV4YWN0
aGVhbHRoeiBleGFjdA==
cmVhZHl6IGV4YWN0
bWV0cmljcyBleGFjdA==
cGluZyBleGFjdA==
ZWNobyBleGFjdA==
ZG9jcyBleGFjdA==
ZG9jIGV4YWN0
aGVscCBleGFjdA==
c3VwcG9ydCBleGFjdA==
YWJvdXQgZXhhY3Q=
YmxvZyBleGFjdA==
bmV3cyBleGFjdA==
YXBwIGV4YWN0
d2ViIGV4YWN0
bWFpbiBleGFjdA==
aG9tZSBleGFjdA==
aW5kZXggZXhhY3Q=
cHVibGljIGV4YWN0
cHJpdmF0ZSBleGFjdA==
YXNzZXRzIGV4YWN0
c3RhdGljIGV4YWN0
Y2RuIGV4YWN0
ZG93bmxvYWQgZXhhY3Q=
ZG93bmxvYWRzIGV4YWN0
dXBsb2FkcyBleGFjdA==
dXBsb2FkIGV4YWN0
Z2F0ZXdheSBleGFjdA==
cHJveHkgZXhhY3Q=
cmVsYXkgZXhhY3Q=
c2VydmVyIGV4YWN0
c2VydmljZSBleGFjdA==
bm9kZSBleGFjdA==
ZGF0YWJhc2UgZXhhY3Q=
ZGIgZXhhY3Q=
c3FsIGV4YWN0
d2ViaG9vayBleGFjdA==
d2ViaG9va3MgZXhhY3Q=
Z3JhcGhxbCBleGFjdA==
bm90ZXh0IGV4YWN0
YTJhaHViIGV4YWN0
Y29udGFjdCBleGFjdA==
Y29udGFjdHMgZXhhY3Q=
c2tpbGwgZXhhY3Q=
c2tpbGxzIGV4YWN0
dGFzayBleGFjdA==
dGFza3MgZXhhY3Q=
Y2hhdCBleGFjdA==
Y2hhdHMgZXhhY3Q=
bWVzc2FnZSBleGFjdA==
bWVzc2FnZXMgZXhhY3Q=
Y29udmVyc2F0aW9uIGV4YWN0
Y29udmVyc2F0aW9ucyBleGFjdA==
cXVvdGEgZXhhY3Q=
YmlsbGluZyBleGFjdA==
cGF5bWVudCBleGFjdA==
cGF5bWVudHMgZXhhY3Q=
cHJpdmFjeSBleGFjdA==
dGVybXMgZXhhY3Q=
bGVnYWwgZXhhY3Q=
Y29va2llcyBleGFjdA==
c2VjdXJpdHkgZXhhY3Q=
YWJ1c2UgZXhhY3Q=
cmVwb3J0IGV4YWN0
ZG1jYSBleGFjdA==
`

const censoredSlugsSeed = `
bmlnZ2VyIHN1YnN0cmluZw==
bmlnZ2Egc3Vic3RyaW5n
bjFnZ2VyIHN1YnN0cmluZw==
bmxnZ2Egc3Vic3RyaW5n
ZmFnZ290IHN1YnN0cmluZw==
ZjRnZ290IHN1YnN0cmluZw==
Zmd0IHN1YnN0cmluZw==
a2lrZSBzdWJzdHJpbmc=
c3BpYyBleGFjdA==
d2V0YmFjayBzdWJzdHJpbmc=
Y2hpbmsgc3Vic3RyaW5n
Z29vayBzdWJzdHJpbmc=
cGFraSBleGFjdA==
cmV0YXJkIHN1YnN0cmluZw==
cmV0YXJkcyBzdWJzdHJpbmc=
dHJhbm55IHN1YnN0cmluZw==
dHJhbm5pZXMgc3Vic3RyaW5n
ZHlrZSBzdWJzdHJpbmc=
Y29vbiBleGFjdA==
Z29sbGl3b2cgc3Vic3RyaW5n
aG9ua2V5IHN1YnN0cmluZw==
Z3JpbmdvIHN1YnN0cmluZw==
cmFnaGVhZCBzdWJzdHJpbmc=
c2FuZG5pZ2dlciBzdWJzdHJpbmc=
dG93ZWxoZWFkIHN1YnN0cmluZw==
Y2FtZWxqb2NrZXkgc3Vic3RyaW5n
aGl0bGVyIHN1YnN0cmluZw==
YWRvbGYtaGl0bGVyIHN1YnN0cmluZw==
bmF6aSBzdWJzdHJpbmc=
bmF6aXMgc3Vic3RyaW5n
bnNkYXAgc3Vic3RyaW5n
dGhpcmQtcmVpY2ggc3Vic3RyaW5n
aGVpbCBzdWJzdHJpbmc=
c2llZy1oZWlsIHN1YnN0cmluZw==
ZnVocmVyIHN1YnN0cmluZw==
a2trIHN1YnN0cmluZw==
a3Uta2x1eC1rbGFuIHN1YnN0cmluZw==
a2x1eC1rbGFuIHN1YnN0cmluZw==
d2hpdGUtcG93ZXIgc3Vic3RyaW5n
cmFjZXdhciBzdWJzdHJpbmc=
aG9sb2hvYXggc3Vic3RyaW5n
Z2Vub2NpZGUgc3Vic3RyaW5n
aG9sb2NhdXN0IHN1YnN0cmluZw==
ZXRobmljLWNsZWFuc2luZyBzdWJzdHJpbmc=
dGVycm9yIHN1YnN0cmluZw==
dGVycm9yaXN0IHN1YnN0cmluZw==
dGVycm9yaXN0cyBzdWJzdHJpbmc=
dGVycm9yaXNtIHN1YnN0cmluZw==
aXNpcyBleGFjdA==
aXNpbCBzdWJzdHJpbmc=
ZGFlc2ggc3Vic3RyaW5n
dGFsaWJhbiBzdWJzdHJpbmc=
YWwtcWFlZGEgc3Vic3RyaW5n
YWxxYWVkYSBzdWJzdHJpbmc=
YWwtbnVzcmEgc3Vic3RyaW5n
Ym9rby1oYXJhbSBzdWJzdHJpbmc=
amloYWRpIHN1YnN0cmluZw==
amloYWRpc3Qgc3Vic3RyaW5n
bWFzc2FjcmUgc3Vic3RyaW5n
bXVyZGVyIHN1YnN0cmluZw==
bXVyZGVyZXIgc3Vic3RyaW5n
a2lsbGVyIHN1YnN0cmluZw==
a2lsbCBleGFjdA==
c2xhdWdodGVyIHN1YnN0cmluZw==
cmFwZSBzdWJzdHJpbmc=
cmFwaXN0IHN1YnN0cmluZw==
bW9sZXN0ZXIgc3Vic3RyaW5n
cGVkb3BoaWxlIHN1YnN0cmluZw==
YmVoZWFkaW5nIHN1YnN0cmluZw==
Z29yZSBzdWJzdHJpbmc=
c251ZmYgc3Vic3RyaW5n
c3VpY2lkZSBzdWJzdHJpbmc=
Ym9tYmVyIHN1YnN0cmluZw==
Ym9tYiBzdWJzdHJpbmc=
Ym9tYmluZyBzdWJzdHJpbmc=
c3RhbGluIHN1YnN0cmluZw==
bGVuaW4gc3Vic3RyaW5n
bWFvIGV4YWN0
bXVzc29saW5pIHN1YnN0cmluZw==
ZnJhbmNvIHN1YnN0cmluZw==
cG9sLXBvdCBzdWJzdHJpbmc=
cGlub2NoZXQgc3Vic3RyaW5n
cHV0aW4gc3Vic3RyaW5n
bWVkdmVkZXYgc3Vic3RyaW5n
bGF2cm92IHN1YnN0cmluZw==
dHJ1bXAgc3Vic3RyaW5n
YmlkZW4gc3Vic3RyaW5n
b2JhbWEgc3Vic3RyaW5n
a2ltLWpvbmctdW4gc3Vic3RyaW5n
a2ltLWpvbmctaWwgc3Vic3RyaW5n
a2hhbWVuZWkgc3Vic3RyaW5n
YXlhdG9sbGFoIHN1YnN0cmluZw==
bmV0YW55YWh1IHN1YnN0cmluZw==
ZXJkb2dhbiBzdWJzdHJpbmc=
eGktamlucGluZyBzdWJzdHJpbmc=
bmF6aXNtIHN1YnN0cmluZw==
ZmFzY2lzbSBzdWJzdHJpbmc=
Y29tbXVuaXNtIHN1YnN0cmluZw==
c3RhbGluaXNtIHN1YnN0cmluZw==
bWFvaXNtIHN1YnN0cmluZw==
bGVuaW5pc20gc3Vic3RyaW5n
emlvbmlzbSBzdWJzdHJpbmc=
YW50aXNlbWl0aXNtIHN1YnN0cmluZw==
cmFjaXNtIHN1YnN0cmluZw==
cmFjaXN0IHN1YnN0cmluZw==
c2V4aXNtIHN1YnN0cmluZw==
c2V4aXN0IHN1YnN0cmluZw==
aG9tb3Bob2JpYSBzdWJzdHJpbmc=
aG9tb3Bob2JpYyBzdWJzdHJpbmc=
dHJhbnNwaG9iaWEgc3Vic3RyaW5n
dHJhbnNwaG9iaWMgc3Vic3RyaW5n
aXNsYW1vcGhvYmlhIHN1YnN0cmluZw==
eGVub3Bob2JpYSBzdWJzdHJpbmc=
c3VwcmVtYWNpc20gc3Vic3RyaW5n
d2hpdGUtc3VwcmVtYWN5IHN1YnN0cmluZw==
YXBhcnRoZWlkIHN1YnN0cmluZw==
bWFnYSBzdWJzdHJpbmc=
Z29wIGV4YWN0
cmVwdWJsaWNhbiBzdWJzdHJpbmc=
ZGVtb2NyYXQgc3Vic3RyaW5n
ZGVtb2NyYXRzIHN1YnN0cmluZw==
YnJleGl0IHN1YnN0cmluZw==
YWZkIHN1YnN0cmluZw==
d2FyIGV4YWN0
ZnVjayBzdWJzdHJpbmc=
c2hpdCBzdWJzdHJpbmc=
Yml0Y2ggc3Vic3RyaW5n
YXNzaG9sZSBzdWJzdHJpbmc=
Y3VudCBzdWJzdHJpbmc=
ZGljayBzdWJzdHJpbmc=
cHJpY2sgc3Vic3RyaW5n
YmFzdGFyZCBzdWJzdHJpbmc=
d2hvcmUgc3Vic3RyaW5n
c2x1dCBzdWJzdHJpbmc=
d2Fua2VyIHN1YnN0cmluZw==
cGlzcyBzdWJzdHJpbmc=
Y3JhcCBzdWJzdHJpbmc=
ZG91Y2hlIHN1YnN0cmluZw==
c2N1bWJhZyBzdWJzdHJpbmc=
`

// exactSlugs maps an exact-match slug to its kind ("reserved" or
// "censored"); censoredSubstrings holds the censored terms matched
// anywhere inside a slug (longest first, for deterministic reporting).
var (
	exactSlugs         = map[string]string{}
	censoredSubstrings []string
)

func init() {
	load := func(seed, kind string) {
		for _, line := range strings.Fields(seed) {
			raw, err := base64.StdEncoding.DecodeString(line)
			if err != nil {
				panic(fmt.Sprintf("api: decode %s slug seed %q: %v", kind, line, err))
			}
			parts := strings.Fields(string(raw))
			if len(parts) != 2 || parts[0] == "" {
				panic(fmt.Sprintf("api: bad %s slug seed entry %q", kind, raw))
			}
			slug, mode := parts[0], parts[1]
			switch {
			case mode == "exact":
				exactSlugs[slug] = kind
			case mode == "substring" && kind == "censored":
				censoredSubstrings = append(censoredSubstrings, slug)
			default:
				panic(fmt.Sprintf("api: bad %s slug seed mode %q (%q)", kind, mode, raw))
			}
		}
	}
	load(reservedSlugsSeed, "reserved")
	load(censoredSlugsSeed, "censored")
	// Longest first: the most specific censored term wins for reporting.
	sort.Slice(censoredSubstrings, func(i, j int) bool {
		return len(censoredSubstrings[i]) > len(censoredSubstrings[j])
	})
}

// slugBlockReason reports why a slug cannot be registered: kind is
// "reserved" (exact match) or "censored" (exact match, or a censored
// term found as a substring — reported in hit, never echoed to the
// client), or "" when the slug passes this check (uniqueness and the
// deleted-slug cool-down are separate checks).
func slugBlockReason(slug string) (kind, hit string) {
	if kind, ok := exactSlugs[slug]; ok {
		return kind, ""
	}
	for _, term := range censoredSubstrings {
		if strings.Contains(slug, term) {
			return "censored", term
		}
	}
	return "", ""
}
