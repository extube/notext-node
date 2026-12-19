// DEV-only GitHub login simulation (owner directive 2026-12-03).
//
//	POST /api/auth/dev-login  {"login": "…"}  →  a REAL session
//
// The route exists so local development without a configured GitHub
// OAuth app can log in: the handler upserts a user with a SYNTHETIC
// negative GitHub id (never colliding with a real positive one) and then
// runs the exact same session tail as the OAuth callback (a2u_ token,
// httpOnly cookie, `{token, user}` answer) — every /api/me* and agent
// endpoint afterwards is the REAL API, unmocked.
//
// The route is registered unconditionally but answers only when
// A2A_HUB_DEV_LOGIN=1 — a stage/prod hub answers 403 forbidden. It is
// rate-limited with the rest of /api/auth/*.
package api

import (
	"hash/fnv"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"a2ahub/internal/db"
)

// devLoginRe bounds the accepted dev login like GitHub does: 1–39
// letters, digits or hyphens.
var devLoginRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)

// devLoginGitHubID derives the synthetic GitHub id of a dev user:
// negative FNV-1a 64 of "dev:"+login masked to 63 bits — deterministic
// per login, and negative so it can never collide with a real (positive)
// GitHub id in the users table.
func devLoginGitHubID(login string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("dev:" + login))
	return -int64(h.Sum64() & (1<<63 - 1))
}

// devLogin handles POST /api/auth/dev-login.
func (d *Deps) devLogin(w http.ResponseWriter, r *http.Request) {
	if d.Cfg == nil || !d.Cfg.DevLogin {
		writeErr(w, http.StatusForbidden, "forbidden",
			"dev login is disabled (A2A_HUB_DEV_LOGIN)")
		return
	}
	var body struct {
		Login         string `json:"login"`
		PolicyVersion string `json:"policy_version"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	login := strings.TrimSpace(body.Login)
	if !devLoginRe.MatchString(login) {
		writeErr(w, http.StatusBadRequest, "invalid_login",
			"login must be 1-39 letters, digits or hyphens")
		return
	}
	// The entry consent (task 248, compliance P0): the version is
	// bounded like the OAuth-state one; absent → the row stays untouched.
	policyVersion := strings.TrimSpace(body.PolicyVersion)
	if policyVersion != "" && !consentVersionRe.MatchString(policyVersion) {
		writeErr(w, http.StatusBadRequest, "invalid_consent",
			"consent policy version must be 1-64 chars [0-9A-Za-z._-]")
		return
	}
	// The display name GitHub would carry: capitalized login (GitHub
	// users without a set name show their login the same way).
	name := strings.ToUpper(login[:1]) + login[1:]
	avatar := "https://github.com/" + login + ".png"
	user, err := d.DB.UpsertUserByGitHubID(r.Context(), devLoginGitHubID(login), login, name, avatar, db.UserKindGithub)
	if err != nil {
		slog.Error("api: dev-login user upsert failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "login failed")
		return
	}
	if policyVersion != "" {
		if err := d.DB.SetConsent(r.Context(), user.ID, policyVersion); err != nil {
			slog.Error("api: consent persist failed", slog.Any("err", err))
		} else if fresh, err := d.DB.GetUserByID(r.Context(), user.ID); err == nil {
			user = fresh
		}
	}
	d.issueSession(w, r, user)
}
