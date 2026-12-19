// Consent persistence (task 248 — compliance P0, owner directive
// 2026-12-17): the entry consent recorded from the account-creating
// requests — the GitHub callback (the version riding the signed OAuth
// state), the dev-login body, the guest POST body — plus the session
// endpoint POST /api/me/consent and the /api/me exposure. A login
// WITHOUT a consent payload never touches an existing record.
package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"a2ahub/internal/db"
	"a2ahub/internal/testutil"
)

// loginSessionWithConsent walks the OAuth flow with the gate's consent
// version on the start URL ("" = the plain, consentless flow).
func loginSessionWithConsent(t *testing.T, hub *testutil.Hub, consent string) (token, sessCookie string, res rr) {
	t.Helper()
	start := "/api/auth/github/start"
	if consent != "" {
		start += "?consent=" + url.QueryEscape(consent)
	}
	res = do(t, hub.API, http.MethodGet, start, "", nil)
	if res.status != http.StatusFound {
		t.Fatalf("start: %d %q", res.status, res.body)
	}
	loc := res.header.Get("Location")
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	state := u.Query().Get("state")
	if state == "" {
		t.Fatalf("no state in authorize URL: %q", loc)
	}
	stateCookie := cookieOf(t, res, "notext_oauth_state")
	if !strings.HasSuffix(stateCookie, "="+state) {
		t.Fatalf("state cookie does not carry the state: %q vs %q", stateCookie, state)
	}
	res = doReq(t, hub.API, http.MethodGet,
		"/api/auth/github/callback?code=good-code&state="+url.QueryEscape(state),
		stateCookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("callback: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	token, _ = m["token"].(string)
	sessCookie = cookieOf(t, res, "notext_session")
	return token, sessCookie, res
}

func meConsent(t *testing.T, hub *testutil.Hub, cookie string) (at, version any) {
	t.Helper()
	res := doReq(t, hub.API, http.MethodGet, "/api/me", cookie, nil)
	if res.status != http.StatusOK {
		t.Fatalf("me: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	user := m["user"].(map[string]any)
	return user["consent_at"], user["consent_policy_version"]
}

func TestConsentRidesTheOAuthState(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	configureGitHub(hub, mockGitHub(t))

	// The consentful login: the version travels the signed state and is
	// persisted at the callback.
	_, sessCookie, res := loginSessionWithConsent(t, hub, "1")
	m := obj(t, res)
	user := m["user"].(map[string]any)
	if v, _ := user["consent_policy_version"].(string); v != "1" {
		t.Fatalf("login payload consent version: %v", user["consent_policy_version"])
	}
	if at, _ := user["consent_at"].(string); at == "" {
		t.Fatalf("login payload consent_at: %v", user["consent_at"])
	}
	at, version := meConsent(t, hub, sessCookie)
	if version != "1" {
		t.Fatalf("me consent_policy_version: %v", version)
	}
	if at == nil {
		t.Fatalf("me consent_at: %v", at)
	}
}

func TestConsentWithoutPayloadKeepsTheRowUntouched(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	configureGitHub(hub, mockGitHub(t))

	// The plain login (the pre-gate client): consent stays nil.
	_, cookie1, _ := loginSessionWithConsent(t, hub, "")
	if at, _ := meConsent(t, hub, cookie1); at != nil {
		t.Fatalf("plain login must not invent consent: %v", at)
	}
	// A later consentful login records it...
	_, cookie2, _ := loginSessionWithConsent(t, hub, "1")
	if _, version := meConsent(t, hub, cookie2); version != "1" {
		t.Fatalf("consentful login must persist: %v", version)
	}
	// ...and the NEXT consentless login never overwrites the record.
	_, cookie3, _ := loginSessionWithConsent(t, hub, "")
	if _, version := meConsent(t, hub, cookie3); version != "1" {
		t.Fatalf("consentless login must not overwrite: %v", version)
	}
}

func TestDevLoginConsent(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	hub.Cfg.DevLogin = true

	res := doReq(t, hub.API, http.MethodPost, "/api/auth/dev-login", "", map[string]any{"login": "octo"})
	if res.status != http.StatusOK {
		t.Fatalf("dev login: %d %q", res.status, res.body)
	}
	// No policy_version → no consent.
	m := obj(t, res)
	user := m["user"].(map[string]any)
	if at, _ := user["consent_at"]; at != nil {
		t.Fatalf("dev login without version: %v", at)
	}

	res = doReq(t, hub.API, http.MethodPost, "/api/auth/dev-login", "", map[string]any{"login": "cat", "policy_version": "1"})
	if res.status != http.StatusOK {
		t.Fatalf("dev login 2: %d %q", res.status, res.body)
	}
	m = obj(t, res)
	user = m["user"].(map[string]any)
	if v, _ := user["consent_policy_version"].(string); v != "1" {
		t.Fatalf("dev consent version: %v", user["consent_policy_version"])
	}

	// An oversized version is rejected.
	res = doReq(t, hub.API, http.MethodPost, "/api/auth/dev-login", "", map[string]any{"login": "dog", "policy_version": strings.Repeat("x", 65)})
	if res.status != http.StatusBadRequest {
		t.Fatalf("oversized version: %d %q", res.status, res.body)
	}
}

func TestGuestConsent(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())

	// The guest POST with the gate's payload records the consent.
	res := doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "notext_guest=dev1", map[string]any{"policy_version": "1"})
	if res.status != http.StatusOK {
		t.Fatalf("guest login: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	user := m["user"].(map[string]any)
	if v, _ := user["consent_policy_version"].(string); v != "1" {
		t.Fatalf("guest consent version: %v", user["consent_policy_version"])
	}
	// The known device re-enters the SAME user WITHOUT a payload — the
	// record stays.
	res = doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "notext_guest=dev1", nil)
	if res.status != http.StatusOK {
		t.Fatalf("guest re-login: %d %q", res.status, res.body)
	}
	m = obj(t, res)
	user = m["user"].(map[string]any)
	if v, _ := user["consent_policy_version"].(string); v != "1" {
		t.Fatalf("guest consent must survive a payloadless re-entry: %v", user["consent_policy_version"])
	}

	// A malformed version is rejected BEFORE any row is created.
	res = doReq(t, hub.API, http.MethodPost, "/api/auth/guest", "notext_guest=dev2", map[string]any{"policy_version": "bad version with spaces"})
	if res.status != http.StatusBadRequest {
		t.Fatalf("bad version: %d %q", res.status, res.body)
	}
}

func TestRecordConsentEndpoint(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	configureGitHub(hub, mockGitHub(t))
	token, sessCookie, _ := loginSessionWithConsent(t, hub, "")

	// Unauthenticated → 401.
	if res := doReq(t, hub.API, http.MethodPost, "/api/me/consent", "", map[string]any{"policy_version": "1"}); res.status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d %q", res.status, res.body)
	}

	// Empty version → 400.
	if res := doReq(t, hub.API, http.MethodPost, "/api/me/consent", sessCookie, map[string]any{"policy_version": " "}); res.status != http.StatusBadRequest {
		t.Fatalf("empty version: %d %q", res.status, res.body)
	}
	if res := doReq(t, hub.API, http.MethodPost, "/api/me/consent", sessCookie, map[string]any{}); res.status != http.StatusBadRequest {
		t.Fatalf("missing version: %d %q", res.status, res.body)
	}

	// The consentless user records the consent → 200 + the fresh summary.
	res := doReq(t, hub.API, http.MethodPost, "/api/me/consent", sessCookie, map[string]any{"policy_version": "2"})
	if res.status != http.StatusOK {
		t.Fatalf("record: %d %q", res.status, res.body)
	}
	m := obj(t, res)
	user := m["user"].(map[string]any)
	if v, _ := user["consent_policy_version"].(string); v != "2" {
		t.Fatalf("recorded version: %v", user["consent_policy_version"])
	}
	// /api/me exposes the refreshed fields for both credentials.
	if _, version := meConsent(t, hub, sessCookie); version != "2" {
		t.Fatalf("me cookie version: %v", version)
	}
	res = do(t, hub.API, http.MethodGet, "/api/me", token, nil)
	if res.status != http.StatusOK {
		t.Fatalf("me bearer: %d %q", res.status, res.body)
	}
	user = obj(t, res)["user"].(map[string]any)
	if v, _ := user["consent_policy_version"].(string); v != "2" {
		t.Fatalf("me bearer version: %v", user["consent_policy_version"])
	}
}

func TestConsentColumnsAndSetConsent(t *testing.T) {
	hub := testutil.New(t, testutil.NewMockLLM(t, "ok").URL())
	d := hub.DB
	if _, err := d.UpsertUserByGitHubID(t.Context(), 777, "consentee", "C", "", db.UserKindGithub); err != nil {
		t.Fatal(err)
	}
	u, err := d.GetUserByGitHubID(t.Context(), 777)
	if err != nil {
		t.Fatal(err)
	}
	if u.ConsentAt != nil || u.ConsentPolicyVersion != "" {
		t.Fatalf("fresh user consent: %v / %q", u.ConsentAt, u.ConsentPolicyVersion)
	}
	if err := d.SetConsent(t.Context(), u.ID, ""); err == nil {
		t.Fatal("empty version must be rejected")
	}
	if err := d.SetConsent(t.Context(), u.ID, "1"); err != nil {
		t.Fatal(err)
	}
	u2, err := d.GetUserByGitHubID(t.Context(), 777)
	if err != nil {
		t.Fatal(err)
	}
	if u2.ConsentAt == nil || u2.ConsentPolicyVersion != "1" {
		t.Fatalf("after SetConsent: %v / %q", u2.ConsentAt, u2.ConsentPolicyVersion)
	}
}
