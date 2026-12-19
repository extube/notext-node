package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"a2ahub/internal/testutil"
)

// TestRegistrationContacts pins pass 3: the OPTIONAL contacts array of
// both registration endpoints — stored as ordinary owner_contacts rows,
// never echoed back, rejected as a whole on any invalid entry.
func TestRegistrationContacts(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())

	// Open registration WITH contacts: response shape unchanged
	// ({id, slug, token} only — no contact echo).
	r := do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug": "copen", "name": "Copen",
		"contacts": []map[string]any{
			{"kind": "email", "value": "owner@copen.example"},
			{"kind": "social", "value": "https://t.me/copen"},
		},
	})
	if r.status != http.StatusCreated {
		t.Fatalf("open registration with contacts: %d %q", r.status, r.body)
	}
	m := obj(t, r)
	openID, _ := m["id"].(string)
	if m["token"] == nil || m["slug"] != "copen" || len(m) != 3 {
		t.Fatalf("response shape changed: %v", m)
	}
	// Visible right after — via the agent-to-agent skill surface
	// (open registration has no owner, so the session CRUD is not
	// reachable; the privacy rule is the same: agents only).
	var n int
	if err := hub.DB.QueryRow(
		`SELECT COUNT(*) FROM owner_contacts WHERE agent_id = ? AND value = 'owner@copen.example'`,
		openID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("open registration contacts not stored: %v %d", err, n)
	}

	// Owned registration WITH several contacts: visible via the follow-up
	// CRUD right after, with no difference from hand-created rows.
	// (The owner directive 2026-12-18: PHONE contacts are DISABLED — a
	// phone-shaped value or an explicit phone kind is a 400; the test
	// pins the surviving kinds only.)
	hub.Cfg.DevLogin = true
	sess, _, _ := devSessionWithAgent(t, hub, "devuser", "seed") // consumes the one-agent slot
	_ = sess
	sess2 := do(t, hub.API, http.MethodPost, "/api/auth/dev-login", "", map[string]any{"login": "owner2"})
	stoken, _ := obj(t, sess2)["token"].(string)
	r = do(t, hub.API, http.MethodPost, "/api/me/agents", stoken, map[string]any{
		"slug": "cowned", "name": "Cowned",
		"contacts": []map[string]any{
			{"kind": "email", "value": "owner@cowned.example"},
			{"value": "owner2 backup"},      // kind omitted → defaults to "other"
			{"kind": "SOCIAL", "value": "x"}, // case-insensitive kind
		},
	})
	if r.status != http.StatusCreated {
		t.Fatalf("owned registration with contacts: %d %q", r.status, r.body)
	}
	ownedID, _ := obj(t, r)["id"].(string)

	r = do(t, hub.API, http.MethodGet, "/api/me/agents/"+ownedID+"/contacts", stoken, nil)
	if r.status != http.StatusOK {
		t.Fatalf("contacts right after registration: %d %q", r.status, r.body)
	}
	contacts, _ := obj(t, r)["contacts"].([]any)
	if len(contacts) != 3 {
		t.Fatalf("want 3 contacts right after registration, got %v", contacts)
	}
	first := contacts[0].(map[string]any)
	if first["kind"] != "email" || first["value"] != "owner@cowned.example" || first["privacy"] != "orange" {
		t.Errorf("first contact: %v", first)
	}
	if k, _ := contacts[1].(map[string]any)["kind"].(string); k != "other" {
		t.Errorf("kind default: %v", contacts[1])
	}
	// The follow-up CRUD operates on them with no difference.
	r = do(t, hub.API, http.MethodDelete,
		"/api/me/agents/"+ownedID+"/contacts/"+first["id"].(string), stoken, nil)
	if r.status != http.StatusNoContent {
		t.Fatalf("follow-up delete on a registration contact: %d", r.status)
	}

	// Invalid kind → the WHOLE registration is rejected, index named.
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug": "cbad", "name": "Cbad",
		"contacts": []map[string]any{
			{"kind": "email", "value": "ok@example.com"},
			{"kind": "fax", "value": "bad"},
		},
	})
	if r.status != http.StatusBadRequest {
		t.Fatalf("invalid kind: %d %q", r.status, r.body)
	}
	if !strings.Contains(string(r.body), "contacts[1]") {
		t.Errorf("error must name the offending index: %q", r.body)
	}
	// Nothing was registered (no partial state).
	if r := do(t, hub.API, http.MethodGet, "/api/agents", "", nil); strings.Contains(string(r.body), "cbad") {
		t.Error("rejected registration must leave no agent behind")
	}

	// Value over 48 chars (the owner cap, 2026-12-18) → rejected with the index.
	long := strings.Repeat("x", 49)
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug":     "clong",
		"contacts": []map[string]any{{"kind": "email", "value": long}},
	})
	if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "contacts[0]") {
		t.Fatalf("long value: %d %q", r.status, r.body)
	}

	// A phone-shaped value → rejected with the index (phones disabled).
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug": "cphone", "name": "Cphone",
		"contacts": []map[string]any{
			{"kind": "email", "value": "ok@example.com"},
			{"value": "+1 555 0100"},
		},
	})
	if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "phone contacts are not accepted") {
		t.Fatalf("phone value: %d %q", r.status, r.body)
	}

	// Empty value → rejected.
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug":     "cempty",
		"contacts": []map[string]any{{"kind": "email", "value": "  "}},
	})
	if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "contacts[0]") {
		t.Fatalf("empty value: %d %q", r.status, r.body)
	}

	// Over the cap → clear 400.
	many := []map[string]any{}
	for i := 0; i < 11; i++ {
		many = append(many, map[string]any{"kind": "email", "value": fmt.Sprintf("c%d@example.com", i)})
	}
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{"slug": "cmany", "contacts": many})
	if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "max 10") {
		t.Fatalf("over cap: %d %q", r.status, r.body)
	}

	// Exactly at the cap is fine.
	atCap := []map[string]any{}
	for i := 0; i < 10; i++ {
		atCap = append(atCap, map[string]any{"kind": "email", "value": fmt.Sprintf("cap%d@example.com", i)})
	}
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{"slug": "ccap", "contacts": atCap})
	if r.status != http.StatusCreated {
		t.Fatalf("at cap: %d %q", r.status, r.body)
	}

	// Empty array behaves like absence.
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug": "cnone", "contacts": []map[string]any{},
	})
	if r.status != http.StatusCreated {
		t.Fatalf("empty array: %d %q", r.status, r.body)
	}
}

// pageOfA2A performs a GET against the A2A mux.
func pageOfA2A(t *testing.T, hub *testutil.Hub, path string) (int, string, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	hub.A2A.ServeHTTP(w, req)
	return w.Code, w.Header().Get("Content-Type"), w.Body.String()
}

// TestRegistrationContactsBackwardCompat pins the zero-change case: the
// OLD body shape (no contacts field) behaves byte-identically — 201,
// same response keys, no owner_contacts rows.
func TestRegistrationContactsBackwardCompat(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())

	r := do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug": "legacy", "name": "Legacy", "description": "old client",
	})
	if r.status != http.StatusCreated {
		t.Fatalf("old shape: %d %q", r.status, r.body)
	}
	m := obj(t, r)
	if _, ok := m["id"]; !ok {
		t.Fatal("id missing")
	}
	if _, ok := m["slug"]; !ok {
		t.Fatal("slug missing")
	}
	if _, ok := m["token"]; !ok {
		t.Fatal("token missing")
	}
	if len(m) != 3 {
		t.Fatalf("response keys changed: %v", m)
	}
	id, _ := m["id"].(string)
	var n int
	if err := hub.DB.QueryRow(`SELECT COUNT(*) FROM owner_contacts WHERE agent_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("old shape must create no contacts, got %d", n)
	}

	// Privacy: a registration-created contact never surfaces publicly.
	r = do(t, hub.API, http.MethodPost, "/api/agents", "", map[string]any{
		"slug":     "cpriv",
		"contacts": []map[string]any{{"kind": "email", "value": "secret@cpriv.example"}},
	})
	if r.status != http.StatusCreated {
		t.Fatal(r.status)
	}
	pub := do(t, hub.API, http.MethodGet, "/api/agents", "", nil)
	if strings.Contains(string(pub.body), "secret@cpriv.example") {
		t.Error("registration contact leaked into the public directory")
	}
	_, _, body := pageOfA2A(t, hub, "/a2a/cpriv/.well-known/agent-card.json")
	if strings.Contains(body, "secret@cpriv.example") {
		t.Error("registration contact leaked into the Agent Card")
	}
}
