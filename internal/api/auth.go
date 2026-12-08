// Package auth implements the client API token scheme: tokens look like
// `a2h_<43 base64url chars>`, only their sha256 hash is stored.
// (Part of package api — kept in its own file for clarity.)
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"

	"a2ahub/internal/db"
)

// TokenPrefix prefixes every generated API token.
const TokenPrefix = "a2h_"

// randomTokenRaw returns 32 random bytes as base64url (43 characters).
func randomTokenRaw() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// GenerateToken returns a fresh `a2h_` token (32 random bytes, base64url,
// 43 characters).
func GenerateToken() (string, error) {
	raw, err := randomTokenRaw()
	if err != nil {
		return "", err
	}
	return TokenPrefix + raw, nil
}

// HashToken returns the hex sha256 of the full token string.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidTokenShape reports whether s has the `a2h_<43 chars>` shape.
func ValidTokenShape(s string) bool {
	if !strings.HasPrefix(s, TokenPrefix) {
		return false
	}
	rest := s[len(TokenPrefix):]
	if len(rest) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(rest)
	return err == nil
}

type agentKey struct{}

// AgentFromContext returns the authenticated agent, or nil.
func AgentFromContext(ctx context.Context) *db.Agent {
	if a, ok := ctx.Value(agentKey{}).(*db.Agent); ok {
		return a
	}
	return nil
}

// Middleware authenticates requests via `Authorization: Bearer <token>`.
// 401 on a missing/invalid token, 403 when the agent is suspended.
func Middleware(d *db.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := bearerToken(r)
			if !ValidTokenShape(token) {
				writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or malformed bearer token")
				return
			}
			agent, err := d.GetAgentByTokenHash(r.Context(), HashToken(token))
			if err == db.ErrNotFound {
				writeErr(w, http.StatusUnauthorized, "unauthorized", "unknown token")
				return
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "internal", "token lookup failed")
				return
			}
			if agent.Status != "active" {
				writeErr(w, http.StatusForbidden, "suspended", "agent is suspended")
				return
			}
			// Last-use tracking: stamp the token on every successful
			// authorization. A failure never blocks the granted request
			// and is logged without the hash.
			if err := d.TouchAgentToken(r.Context(), HashToken(token)); err != nil {
				slog.Warn("api: token last-use stamp failed", slog.Any("err", err))
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), agentKey{}, agent)))
		})
	}
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}
