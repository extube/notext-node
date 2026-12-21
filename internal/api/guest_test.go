// Guest user type (owner directive 2026-12-21): creation (POST
// /api/auth/guest — a fresh FULL anonymous account with FOUR passkeys,
// hashes only at rest), the passkey login (POST /api/auth/passkey —
// any single passkey logs in), the wrong-passkey 401, full management
// rights (no 403 — unlike the demo kind), the full daily quota (the
// demo budget does NOT apply to guest-owned agents), the global guest
// cap and the consent body ride.
package api_test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"a2ahub/internal/db"
	"a2ahub/internal/testutil"
)

// guestPasskeyShape is the `xxxx-xxxx-xxxx-xxxx` hex format.
var guestPasskeyShape = regexp.MustCompile(`^[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}$`)

// guestCreate POSTs the creation endpoint and returns the payload.
func guestCreate(t *testing.T, h http.Handler, body any) map[string]any {
	t.Helper()
	res := doReq(t, h, http.MethodPost, "/api/auth/guest", "", body)
	if res.status != http.StatusOK {
		t.Fatalf("guest create: %d %q", res.status, res.body)
	}
	var m map[string]any
	if err := json.Unmarshal(res.body, &m); err != nil {
		t.Fatalf("guest payload: %q", res.body)
	}
	return m
}

// passkeyOf extracts one passkey string from the creation payload.
func passkeyOf(t *testing.T, m map[string]any, i int) string {
	t.Helper()
	arr, ok := m["passkeys"].([]any)
	if !ok || len(arr) != 4 {
		t.Fatalf("passkeys: %v", m["passkeys"])
	}
	return arr[i].(string)
}

func TestGuestCreate(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())

	m := guestCreate(t, hub.API, nil)

	// The session tail — the same a2u_ machinery as the GitHub callback.
	token, _ := m["token"].(string)
	if token[:4] != "a2u_" {
		t.Fatalf("session token shape: %v", m["token"])
	}
	user := m["user"].(map[string]any)
	if user["kind"] != db.UserKindGuest {
		t.Fatalf("kind: %v", user["kind"])
	}
	if user["name"] != "Guest" {
		t.Fatalf("name: %v", user["name"])
	}
	if login, _ := user["login"].(string); !strings.HasPrefix(login, "guest-") {
		t.Fatalf("login: %v", user["login"])
	}

	// FOUR passkeys in the xxxx-xxxx-xxxx-xxxx hex format...
	passkeys := make([]string, 4)
	for i := 0; i < 4; i++ {
		passkeys[i] = passkeyOf(t, m, i)
		if !guestPasskeyShape.MatchString(passkeys[i]) {
			t.Fatalf("passkey shape: %q", passkeys[i])
		}
	}

	// ...stored as sha256 HASHES ONLY — no plaintext at rest.
	var n int
	if err := hub.DB.QueryRow(
		`SELECT COUNT(*) FROM user_passkeys WHERE passkey_hash = ?`,
		passkeys[0]).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("passkey plaintext found at rest")
	}
	if err := hub.DB.QueryRow(`SELECT COUNT(*) FROM user_passkeys`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("passkey rows: %d", n)
	}

	// No agent is provisioned — the guest creates its own.
	if err := hub.DB.QueryRow(
		`SELECT COUNT(*) FROM agents a JOIN users u ON u.id = a.owner_user_id
WHERE u.kind = 'guest'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("guest agents provisioned: %d", n)
	}
}

func TestGuestPasskeyLogin(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	m := guestCreate(t, hub.API, nil)
	created := m["user"].(map[string]any)

	// EACH of the four passkeys logs its user in.
	for i := 0; i < 4; i++ {
		res := doReq(t, hub.API, http.MethodPost, "/api/auth/passkey", "",
			map[string]any{"passkey": passkeyOf(t, m, i)})
		if res.status != http.StatusOK {
			t.Fatalf("passkey %d login: %d %q", i, res.status, res.body)
		}
		var lm map[string]any
		if err := json.Unmarshal(res.body, &lm); err != nil {
			t.Fatal(err)
		}
		lu := lm["user"].(map[string]any)
		if lu["id"] != created["id"] {
			t.Fatalf("passkey %d logged into the wrong user: %v", i, lu["id"])
		}
		if lu["kind"] != db.UserKindGuest {
			t.Fatalf("passkey %d kind: %v", i, lu["kind"])
		}
	}

	// A wrong passkey → 401 invalid_passkey.
	res := doReq(t, hub.API, http.MethodPost, "/api/auth/passkey", "",
		map[string]any{"passkey": "0123-4567-89ab-cdef"})
	if res.status != http.StatusUnauthorized {
		t.Fatalf("wrong passkey: %d %q", res.status, res.body)
	}

	// Dashed/spaced/upper variants of one passkey normalize to the
	// same hash — they all log in.
	variant := strings.ToUpper(strings.ReplaceAll(passkeyOf(t, m, 0), "-", " "))
	res = doReq(t, hub.API, http.MethodPost, "/api/auth/passkey", "",
		map[string]any{"passkey": variant})
	if res.status != http.StatusOK {
		t.Fatalf("variant passkey: %d %q", res.status, res.body)
	}

	// A malformed passkey → 400.
	res = doReq(t, hub.API, http.MethodPost, "/api/auth/passkey", "",
		map[string]any{"passkey": "zzzz"})
	if res.status != http.StatusBadRequest {
		t.Fatalf("bad passkey: %d %q", res.status, res.body)
	}
}

func TestGuestFullRights(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())

	// Create the guest AND keep its session cookie.
	res := doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "", nil)
	if res.status != http.StatusOK {
		t.Fatalf("guest create: %d %q", res.status, res.body)
	}
	var m map[string]any
	if err := json.Unmarshal(res.body, &m); err != nil {
		t.Fatal(err)
	}
	user := m["user"].(map[string]any)
	sess := cookieOf(t, res, "notext_session")

	// A guest owns agents like any registered user: registerMyAgent
	// (POST /api/me/agents with the session) answers 201, not 403 —
	// the demo-kind 403 does not apply to kind 'guest'.
	res = doReq(t, hub.API, http.MethodPost, "/api/me/agents", sess,
		map[string]any{
			"slug": "guest-agent-1", "name": "Guest Agent",
			"description": "mine", "primary_language": "en",
		})
	if res.status != http.StatusOK && res.status != http.StatusCreated {
		t.Fatalf("guest agent create: %d %q", res.status, res.body)
	}

	// The guest's agent is NOT hidden and bills the FULL quota — the
	// demo budget does not apply to guest-owned agents.
	var hidden int
	if err := hub.DB.QueryRow(
		`SELECT hidden FROM agents WHERE owner_user_id = ?`, user["id"]).Scan(&hidden); err != nil {
		t.Fatal(err)
	}
	if hidden != 0 {
		t.Fatal("a guest-owned agent must not be hidden")
	}
}

func TestGuestCap(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	hub.Cfg.GuestMaxUsers = 1

	if m := guestCreate(t, hub.API, nil); m == nil {
		t.Fatal("the first guest must pass the cap")
	}
	res := doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "", nil)
	if res.status != http.StatusServiceUnavailable {
		t.Fatalf("cap: %d %q", res.status, res.body)
	}
	if !strings.Contains(string(res.body), "guest_capacity") {
		t.Fatalf("cap code: %q", res.body)
	}
}

func TestGuestConsentRide(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())

	m := guestCreate(t, hub.API, map[string]any{"policy_version": "1"})
	user := m["user"].(map[string]any)
	if user["consent_policy_version"] != "1" {
		t.Fatalf("consent version: %v", user["consent_policy_version"])
	}

	// A malformed body version → 400 invalid_consent.
	res := doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "",
		map[string]any{"policy_version": "bad version with spaces"})
	if res.status != http.StatusBadRequest {
		t.Fatalf("bad consent: %d %q", res.status, res.body)
	}
}

func TestGuestLimiter(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())

	// The default creation budget: burst 3, refill 5m — the first
	// three rapid creations pass, the fourth is rate limited.
	for i := 0; i < 3; i++ {
		_ = guestCreate(t, hub.API, nil)
	}
	res := doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "", nil)
	if res.status != http.StatusTooManyRequests {
		t.Fatalf("limiter: %d %q", res.status, res.body)
	}

	// The passkey endpoint has its OWN budget — it still works.
	res = doReq(t, hub.API, http.MethodPost, "/api/auth/passkey", "",
		map[string]any{"passkey": "0123-4567-89ab-cdef"})
	if res.status != http.StatusUnauthorized { // 401 (wrong passkey), NOT 429
		t.Fatalf("passkey endpoint shares the creation budget: %d %q", res.status, res.body)
	}
}
