// Web login sessions: tokens look like `a2u_<43 base64url chars>` (same
// generator as the a2h_ agent tokens), only their sha256 hash is stored.
// A session authorizes the management endpoints under /api/me and
// /api/auth only — it never satisfies the a2h_ agent-token middleware.
package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"a2ahub/internal/db"
)

// SessionTokenPrefix prefixes every generated session token.
const SessionTokenPrefix = "a2u_"

// sessionCookie is the httpOnly login cookie of the web harness.
const sessionCookie = "notext_session"

// oauthStateCookie is the short-lived signed CSRF cookie of the GitHub
// OAuth round-trip.
const oauthStateCookie = "notext_oauth_state"

type userKey struct{}

// GenerateSessionToken returns a fresh `a2u_` token (same 32-byte
// base64url generator as the a2h_ agent tokens).
func GenerateSessionToken() (string, error) {
	raw, err := randomTokenRaw()
	if err != nil {
		return "", err
	}
	return SessionTokenPrefix + raw, nil
}

// UserFromContext returns the authenticated session user, or nil.
func UserFromContext(ctx context.Context) *db.User {
	if u, ok := ctx.Value(userKey{}).(*db.User); ok {
		return u
	}
	return nil
}

// sessionToken extracts the session token from the login cookie or from
// `Authorization: Bearer a2u_…`.
func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		return c.Value
	}
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		tok := strings.TrimSpace(h[len(prefix):])
		if strings.HasPrefix(tok, SessionTokenPrefix) {
			return tok
		}
	}
	return ""
}

// sessionMiddleware authenticates the web session (cookie or a2u_
// bearer). Everything it guards is management-only.
func (d *Deps) sessionMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := sessionToken(r)
		if !strings.HasPrefix(token, SessionTokenPrefix) {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		sess, err := d.DB.GetSession(r.Context(), HashToken(token))
		if err == db.ErrNotFound {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid or expired session")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "session lookup failed")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, sess.User)))
	}
}

// secureCookies reports whether login cookies get the Secure flag (any
// https login base).
func (d *Deps) secureCookies() bool {
	base := d.Cfg.LoginBase()
	return strings.HasPrefix(base, "https://")
}

// setSessionCookie writes the login cookie (httpOnly, SameSite=Lax,
// Secure on https) for the session TTL.
func (d *Deps) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(d.Cfg.SessionTTL / time.Second),
		HttpOnly: true,
		Secure:   d.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

// clearSessionCookie expires the login cookie.
func (d *Deps) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   d.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

// logout deletes the current session row and clears the cookie. 204.
func (d *Deps) logout(w http.ResponseWriter, r *http.Request) {
	if token := sessionToken(r); strings.HasPrefix(token, SessionTokenPrefix) {
		if err := d.DB.DeleteSession(r.Context(), HashToken(token)); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "logout failed")
			return
		}
	}
	d.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
