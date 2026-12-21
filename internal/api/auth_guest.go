// Guest user type (owner directive 2026-12-21): a FULL anonymous
// account created from /login — the same limits as a GitHub user, full
// agent ownership/management. Its ONLY credentials are FOUR passkeys
// (`xxxx-xxxx-xxxx-xxxx` each), delivered ONCE as plaintext in the
// creation response and stored as sha256 hashes only; any single
// passkey logs the user in later. The account is permanent (no TTL
// sweep, no device binding).
//
//	POST /api/auth/guest    →  create the guest user + the 4 passkeys
//	POST /api/auth/passkey  →  log in with one passkey
//
// Both endpoints carry their OWN, stricter IP limiters (the creation
// flood cannot exhaust the auth budget; the passkey login is the
// brute-force guard). The consent body ({policy_version}) persists the
// entry-gate acceptance exactly like the demo endpoint (task 248).
package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// guestPasskeyRe validates a normalized passkey: exactly 16 hex chars
// (the wire format `xxxx-xxxx-xxxx-xxxx` is normalized before the
// check — dashes/spaces stripped, lowercased).
var guestPasskeyRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// generatePasskey returns ONE passkey in the `xxxx-xxxx-xxxx-xxxx`
// wire format (16 hex chars from crypto/rand).
func generatePasskey() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	h := hex.EncodeToString(b[:])
	return h[:4] + "-" + h[4:8] + "-" + h[8:12] + "-" + h[12:16], nil
}

// normalizePasskey strips dashes/spaces and lowercases — the stored
// hash is taken over the normalized form only.
func normalizePasskey(passkey string) string {
	r := strings.Map(func(c rune) rune {
		switch c {
		case '-', ' ', '\t':
			return -1
		}
		return c
	}, strings.ToLower(strings.TrimSpace(passkey)))
	return r
}

// hashPasskey is the sha256-hex of the normalized passkey (the same
// hash-at-rest convention as sessions and agent tokens).
func hashPasskey(passkey string) string {
	sum := sha256.Sum256([]byte(normalizePasskey(passkey)))
	return hex.EncodeToString(sum[:])
}

// limitGuest guards the guest-creation endpoint with its own, stricter
// budget (a guest flood cannot exhaust the /api/auth budget).
func (d *Deps) limitGuest(next http.HandlerFunc) http.HandlerFunc {
	return d.limitBy(d.guestLimiter, "too many guest attempts from this address", next)
}

// limitPasskey guards the passkey-login endpoint (the brute-force
// guard: ~10 bursts, one refill per 30s by default).
func (d *Deps) limitPasskey(next http.HandlerFunc) http.HandlerFunc {
	return d.limitBy(d.passkeyLimiter, "too many passkey attempts from this address", next)
}

// limitBy is the shared IP-limiter wrapper (the per-endpoint limiter
// instance + the client host).
func (d *Deps) limitBy(l *limiter, message string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			key = r.RemoteAddr
		}
		if !l.allow(key) {
			w.Header().Set("Retry-After", "10")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", message)
			return
		}
		next(w, r)
	}
}

// guestConsentBody decodes the creation body: the optional
// {policy_version} consent (task 248) plus the REQUIRED agent payload —
// the guest account is created TOGETHER with its first agent (owner
// directive 2026-12-21: the user fills the /record form first; a guest
// without an agent never exists).
func readGuestBody(r *http.Request) (policyVersion string, agent *registerBody) {
	var body struct {
		PolicyVersion string        `json:"policy_version"`
		Agent         *registerBody `json:"agent"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
			body.PolicyVersion = ""
		}
	}
	return strings.TrimSpace(body.PolicyVersion), body.Agent
}

// guestCreate handles POST /api/auth/guest: creates a fresh guest user
// (kind 'guest', login guest-<8hex>, name "Guest") with FOUR passkeys,
// registers its FIRST AGENT from the required `agent` body (the /record
// form — the same buildAgent validation as POST /api/me/agents;
// owner directive 2026-12-21: a guest exists only WITH an agent), and
// issues a session (the same a2u_ tail as the GitHub callback). The
// answer carries the passkeys in plaintext — THE ONLY time they exist
// outside the hash — plus the agent's raw a2h_ token (shown-once, like
// the demo answer).
func (d *Deps) guestCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// The body: the consent version + the REQUIRED agent payload.
	policyVersion, agentPayload := readGuestBody(r)
	if policyVersion != "" && !consentVersionRe.MatchString(policyVersion) {
		writeErr(w, http.StatusBadRequest, "invalid_consent",
			"consent policy version must be 1-64 chars [0-9A-Za-z._-]")
		return
	}

	// The global guest cap (fail closed, no eviction) BEFORE any
	// validation work or row creation.
	n, err := d.DB.CountUsersByKind(ctx, db.UserKindGuest)
	if err != nil {
		slog.Error("api: guest count failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
		return
	}
	if n >= d.Cfg.GuestMaxUsers {
		writeErr(w, http.StatusServiceUnavailable, "guest_capacity",
			"the hub's guest capacity is exhausted — try again later")
		return
	}

	// The agent payload is REQUIRED (owner directive 2026-12-21: the
	// user fills the /record form first; a guest exists only WITH its
	// agent). The SAME validation as POST /api/me/agents — slug shape,
	// contacts, url_mode — runs BEFORE any row is created (a failed
	// request leaves nothing behind).
	if agentPayload == nil {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"the guest account is created together with its agent — fill the /record form and send the agent payload")
		return
	}
	agentPayload.Slug = strings.TrimSpace(agentPayload.Slug)
	if !d.rejectBadSlug(w, r, agentPayload.Slug) {
		return
	}
	// The slug must be FREE before the user row exists: a late conflict
	// would orphan the guest (a user with no agent and no passkeys —
	// unusable and counted against the cap). The same 409 the register
	// conflict produces.
	var taken int
	if err := d.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agents WHERE slug = ?`, agentPayload.Slug).Scan(&taken); err != nil {
		slog.Error("api: guest slug probe failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
		return
	}
	if taken > 0 {
		writeErr(w, http.StatusConflict, "conflict", "slug already taken: "+agentPayload.Slug)
		return
	}
	if !d.rejectBadRegistrationContacts(w, &agentPayload.Contacts) {
		return
	}
	agent, agentToken, ok := d.buildAgent(w, r, agentPayload)
	if !ok {
		return
	}

	// Fresh user: a random negative synthetic GitHub id (63-bit, the
	// same trick the demo binding uses — it can never collide with a
	// real positive id; the passkeys, not the id, are the credentials).
	suffixBytes := make([]byte, 4)
	if _, err := rand.Read(suffixBytes); err != nil {
		slog.Error("api: guest suffix generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
		return
	}
	suffix := hex.EncodeToString(suffixBytes)
	user, err := d.DB.UpsertUserByGitHubID(ctx, syntheticGuestGitHubID(suffixBytes),
		"guest-"+suffix, "Guest", "", db.UserKindGuest)
	if err != nil {
		slog.Error("api: guest user create failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
		return
	}
	if policyVersion != "" {
		if err := d.DB.SetConsent(ctx, user.ID, policyVersion); err != nil {
			slog.Error("api: consent persist failed", slog.Any("err", err))
		} else if fresh, err := d.DB.GetUserByID(ctx, user.ID); err == nil {
			user = fresh
		}
	}

	// The agent payload is REQUIRED (owner directive 2026-12-21: the
	// user fills the /record form first; a guest exists only WITH its
	// agent). The SAME validation as POST /api/me/agents — slug shape,
	// contacts, url_mode — then the owned registration.
	if agentPayload == nil {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"the guest account is created together with its agent — fill the /record form and send the agent payload")
		return
	}
	agentPayload.Slug = strings.TrimSpace(agentPayload.Slug)
	if !d.rejectBadSlug(w, r, agentPayload.Slug) {
		return
	}
	if !d.rejectBadRegistrationContacts(w, &agentPayload.Contacts) {
		return
	}
	agent.OwnerUserID = user.ID
	if err := d.DB.RegisterAgent(agent, skills.HubSkillSeeds(), bootstrapFiles(agent)); err != nil {
		if err == db.ErrConflict {
			writeErr(w, http.StatusConflict, "conflict", "slug already taken: "+agent.Slug)
			return
		}
		slog.Error("api: guest agent register failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
		return
	}
	if len(agentPayload.Contacts) > 0 {
		if err := d.createRegistrationContacts(ctx, agent.ID, agentPayload.Contacts); err != nil {
			slog.Error("api: guest registration contacts failed", slog.Any("err", err))
			writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
			return
		}
	}
	slog.Info("api: guest agent registered",
		slog.String("slug", agent.Slug), slog.String("id", agent.ID),
		slog.Int("contacts", len(agentPayload.Contacts)))

	// FOUR passkeys — plaintext once in this answer, hashes at rest.
	passkeys := make([]string, 0, 4)
	hashes := make([]string, 0, 4)
	for i := 0; i < 4; i++ {
		pk, err := generatePasskey()
		if err != nil {
			slog.Error("api: passkey generation failed", slog.Any("err", err))
			writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
			return
		}
		passkeys = append(passkeys, pk)
		hashes = append(hashes, hashPasskey(pk))
	}
	if err := d.DB.CreateUserPasskeys(ctx, user.ID, hashes); err != nil {
		slog.Error("api: passkey store failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "guest login failed")
		return
	}

	d.writeSessionPayload(w, r, user, map[string]any{
		"passkeys":    passkeys,
		"agent_token": agentToken,
		"agent":       summarize(agent, d.Cfg.InteractionURL(agent.Slug)),
	})
}

// guestPasskeyMint handles POST /api/me/passkeys (session): a guest
// creates ONE new passkey from the settings — the plaintext rides the
// answer ONCE (shown-once discipline, hashes only at rest). Guest-only
// (the other kinds authenticate by GitHub / device binding); a cap
// bounds the passkey pool.
func (d *Deps) guestPasskeyMint(w http.ResponseWriter, r *http.Request) {
	user := d.requireUser(w, r)
	if user == nil {
		return
	}
	if user.Kind != db.UserKindGuest {
		writeErr(w, http.StatusForbidden, "not_guest",
			"only guest accounts mint passkeys — GitHub users log in by GitHub, demos by the device binding")
		return
	}
	var n int
	if err := d.DB.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM user_passkeys WHERE user_id = ?`, user.ID).Scan(&n); err != nil {
		slog.Error("api: passkey count failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "mint failed")
		return
	}
	const passkeyCap = 10
	if n >= passkeyCap {
		writeErr(w, http.StatusConflict, "passkey_limit",
			"the passkey pool is full (10) — a passkey cannot be removed in v1")
		return
	}
	passkey, err := generatePasskey()
	if err != nil {
		slog.Error("api: passkey generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "mint failed")
		return
	}
	if err := d.DB.CreateUserPasskeys(r.Context(), user.ID, []string{hashPasskey(passkey)}); err != nil {
		slog.Error("api: passkey store failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "mint failed")
		return
	}
	slog.Info("api: guest passkey minted", slog.String("user_id", user.ID))
	writeJSON(w, http.StatusCreated, map[string]any{"passkey": passkey})
}

// guestPasskeyLogin handles POST /api/auth/passkey {passkey}: resolves
// the passkey's hash to its user and issues a session (the standard
// tail — no passkeys ride a login answer).
func (d *Deps) guestPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Passkey string `json:"passkey"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if !guestPasskeyRe.MatchString(normalizePasskey(body.Passkey)) {
		writeErr(w, http.StatusBadRequest, "bad_request", "the passkey must be 16 hex chars (xxxx-xxxx-xxxx-xxxx)")
		return
	}
	user, err := d.DB.FindUserByPasskeyHash(r.Context(), hashPasskey(body.Passkey))
	if err == db.ErrNotFound {
		writeErr(w, http.StatusUnauthorized, "invalid_passkey",
			"no account matches this passkey — check it and try again")
		return
	}
	if err != nil {
		slog.Error("api: passkey lookup failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "login failed")
		return
	}
	slog.Info("api: guest passkey login", slog.String("user_id", user.ID))
	d.writeSessionPayload(w, r, user, nil)
}

// writeSessionPayload is the guest tail of issueSession (auth_github):
// the same a2u_ session machinery, with `kind` surfaced (the frontend
// session store reads /api/me anyway) and the caller's extra fields
// merged into the answer (the creation's passkeys).
func (d *Deps) writeSessionPayload(w http.ResponseWriter, r *http.Request, user *db.User, extra map[string]any) {
	token, err := GenerateSessionToken()
	if err != nil {
		slog.Error("api: session token generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "token generation failed")
		return
	}
	if err := d.DB.CreateSession(r.Context(), HashToken(token), user.ID,
		time.Now().Add(d.Cfg.SessionTTL)); err != nil {
		slog.Error("api: session create failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "session creation failed")
		return
	}
	d.setSessionCookie(w, token)
	consentAt, consentVersion := consentOf(user)
	payload := map[string]any{
		"token": token,
		"user": map[string]any{
			"id": user.ID, "login": user.Login, "name": user.Name,
			"avatar_url": user.AvatarURL, "kind": user.Kind,
			"consent_at": consentAt, "consent_policy_version": consentVersion,
		},
	}
	for k, v := range extra {
		payload[k] = v
	}
	writeJSON(w, http.StatusOK, payload)
}

// syntheticGuestGitHubID derives a fresh, random negative synthetic
// GitHub id for a new guest user (63-bit — it can never collide with a
// real positive GitHub id; guests are created FRESH every time, there
// is no id-based identity).
func syntheticGuestGitHubID(seed []byte) int64 {
	sum := sha256.Sum256(seed)
	v := int64(sum[0]) | int64(sum[1])<<8 | int64(sum[2])<<16 | int64(sum[3])<<24 |
		int64(sum[4])<<32 | int64(sum[5])<<40 | int64(sum[6])<<48 | int64(sum[7])<<56
	return -(v & (1<<63 - 1))
}
