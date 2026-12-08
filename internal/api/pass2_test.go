package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"a2ahub/internal/testutil"
)

// TestTokenLastUsedShown pins pass 2 item 1: tokens track and expose
// last_used_at; the listing works purely on the session surface.
func TestTokenLastUsedShown(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	sess, id, primary := devSessionWithAgent(t, hub, "devuser", "tokuse")

	// A successful a2h_ authorization stamps last_used_at.
	if r := do(t, hub.API, http.MethodGet, "/api/agents/"+id, primary, nil); r.status != http.StatusOK {
		t.Fatalf("agent surface with primary token: %d", r.status)
	}
	r := do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/tokens", sess, nil)
	if r.status != http.StatusOK {
		t.Fatalf("token list: %d %q", r.status, r.body)
	}
	tokens, _ := obj(t, r)["tokens"].([]any)
	var stamped int
	var lastUsed string
	for _, tki := range tokens {
		tk := tki.(map[string]any)
		if v, ok := tk["last_used_at"].(string); ok && v != "" {
			stamped++
			lastUsed = v
		}
	}
	if stamped != 1 || len(tokens) != 1 {
		t.Fatalf("want exactly the used token stamped, got %d of %v", stamped, tokens)
	}
	if _, err := time.Parse(time.RFC3339, lastUsed); err != nil {
		t.Errorf("last_used_at not RFC3339: %q", lastUsed)
	}

	// Purely session-authorized: the a2h_ token itself must NOT be able
	// to list tokens (session surface only).
	if r := do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/tokens", primary, nil); r.status != http.StatusUnauthorized {
		t.Errorf("a2h_ on token list: %d, want 401", r.status)
	}
}

// TestOwnerContactsSessionCRUD pins pass 2 item 4: full CRUD on the
// session surface, several contacts, session-only authorization,
// nothing public.
func TestOwnerContactsSessionCRUD(t *testing.T) {
	mock := testutil.NewMockLLM(t, "ok")
	hub := testutil.New(t, mock.URL())
	sess, id, a2h := devSessionWithAgent(t, hub, "devuser", "contactbox")

	// Create two contacts.
	r := do(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/contacts", sess,
		map[string]any{"kind": "email", "value": "owner@example.com"})
	if r.status != http.StatusCreated {
		t.Fatalf("create email: %d %q", r.status, r.body)
	}
	first := obj(t, r)
	contact1, _ := first["id"].(string)
	if contact1 == "" {
		t.Fatalf("create response: %q", r.body)
	}
	if p, _ := first["privacy"].(string); p != "orange" {
		t.Errorf("privacy default: %v", first)
	}
	r = do(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/contacts", sess,
		map[string]any{"kind": "social", "value": "https://t.me/owner"})
	contact2, _ := obj(t, r)["id"].(string)
	if contact2 == "" {
		t.Fatalf("create social: %q", r.body)
	}

	// List.
	r = do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/contacts", sess, nil)
	contacts, _ := obj(t, r)["contacts"].([]any)
	if len(contacts) != 2 {
		t.Fatalf("list: %v", contacts)
	}

	// Validation: bad kind / empty value.
	if r := do(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/contacts", sess,
		map[string]any{"kind": "fax", "value": "x"}); r.status != http.StatusBadRequest {
		t.Errorf("bad kind: %d", r.status)
	}
	if r := do(t, hub.API, http.MethodPost, "/api/me/agents/"+id+"/contacts", sess,
		map[string]any{"kind": "email", "value": ""}); r.status != http.StatusBadRequest {
		t.Errorf("empty value: %d", r.status)
	}

	// Update.
	r = do(t, hub.API, http.MethodPut, "/api/me/agents/"+id+"/contacts/"+contact1, sess,
		map[string]any{"kind": "email", "value": "new@example.com"})
	if r.status != http.StatusOK {
		t.Fatalf("update: %d %q", r.status, r.body)
	}
	if v, _ := obj(t, r)["value"].(string); v != "new@example.com" {
		t.Errorf("update: %q", r.body)
	}

	// a2h_ tokens cannot manage contacts (session surface only).
	if r := do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/contacts", a2h, nil); r.status != http.StatusUnauthorized {
		t.Errorf("a2h_ on contacts: %d, want 401", r.status)
	}

	// Delete (idempotent).
	if r := do(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/contacts/"+contact2, sess, nil); r.status != http.StatusNoContent {
		t.Errorf("delete: %d", r.status)
	}
	if r := do(t, hub.API, http.MethodDelete, "/api/me/agents/"+id+"/contacts/"+contact2, sess, nil); r.status != http.StatusNoContent {
		t.Errorf("idempotent delete: %d", r.status)
	}
	r = do(t, hub.API, http.MethodGet, "/api/me/agents/"+id+"/contacts", sess, nil)
	contacts, _ = obj(t, r)["contacts"].([]any)
	if len(contacts) != 1 {
		t.Fatalf("after delete: %v", contacts)
	}

	// Privacy: the contacts never surface in public API responses.
	pub := do(t, hub.API, http.MethodGet, "/api/agents", "", nil)
	if strings.Contains(string(pub.body), "new@example.com") {
		t.Error("owner contact leaked into the public directory")
	}
	getAgent := do(t, hub.API, http.MethodGet, "/api/agents/"+id, a2h, nil)
	if strings.Contains(string(getAgent.body), "new@example.com") {
		t.Error("owner contact leaked into the agent record")
	}
}
