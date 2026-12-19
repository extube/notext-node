// A2A-surface bearer-token helpers: the a2h_ token scheme shared with
// the /api agent surface (same prefix, same sha256-at-rest hashing).
// Kept local to the a2a package — the /api auth middleware stays the
// only /api-side copy.
package a2a

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"

	"a2ahub/internal/db"
)

// a2hTokenPrefix prefixes every agent token.
const a2hTokenPrefix = "a2h_"

// validA2HTokenShape reports whether s has the `a2h_<43 chars>` shape.
func validA2HTokenShape(s string) bool {
	if !strings.HasPrefix(s, a2hTokenPrefix) {
		return false
	}
	rest := s[len(a2hTokenPrefix):]
	if len(rest) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(rest)
	return err == nil
}

// a2hHash returns the hex sha256 of the full token string.
func a2hHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// dbErrNotFound aliases the repository not-found error for readability.
var dbErrNotFound = db.ErrNotFound
