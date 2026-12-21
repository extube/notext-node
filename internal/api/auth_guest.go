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

// readConsentBody decodes the optional {policy_version} consent body
// (task 248 — old clients send none; a malformed NON-empty body is not
// a consent).
func readConsentBody(r *http.Request) (policyVersion string) {
	var body struct {
		PolicyVersion string `json:"policy_version"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
			body.PolicyVersion = ""
		}
	}
	return strings.TrimSpace(body.PolicyVersion)
}

// guestCreate handles POST /api/auth/guest: creates a fresh guest user
// (kind 'guest', login guest-<8hex>, name "Guest") with FOUR passkeys,
// issues a session (the same a2u_ tail as the GitHub callback) and
// answers the passkeys in plaintext — THE ONLY time they exist outside
// the hash. No agent is provisioned: the guest creates and manages its
// own agents like any registered user.
func (d *Deps) guestCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// The entry consent (task 248): persist BEFORE the passkey tail so
	// the acceptance is never lost to a later failure.
	policyVersion := readConsentBody(r)
	if policyVersion != "" && !consentVersionRe.MatchString(policyVersion) {
		writeErr(w, http.StatusBadRequest, "invalid_consent",
			"consent policy version must be 1-64 chars [0-9A-Za-z._-]")
		return
	}

	// The global guest cap (fail closed, no eviction).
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

	d.writeSessionPayload(w, r, user, map[string]any{"passkeys": passkeys})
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
