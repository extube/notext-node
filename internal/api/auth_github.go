// GitHub OAuth login for the web harness (A2A_HUB_GH_CLIENT_ID/SECRET).
//
//	GET /api/auth/github/start    → 302 to the GitHub authorize URL
//	                               (+ signed short-lived state cookie)
//	GET /api/auth/github/callback → code exchange, user upsert,
//	                               session cookie + JSON fallback
//
// /api/auth/* is rate-limited per client IP.
package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"a2ahub/internal/db"
)

// oauthStateTTL bounds the CSRF state cookie lifetime.
const oauthStateTTL = 10 * time.Minute

// githubConfigured reports whether the GitHub OAuth app is set up.
func (d *Deps) githubConfigured() bool {
	return d.Cfg != nil && d.Cfg.GHClientID != "" && d.Cfg.GHClientSecret != ""
}

// stateHMAC signs CSRF state values (key derived from the client secret).
func (d *Deps) stateHMAC(payload string) string {
	key := sha256.Sum256([]byte("a2a-hub-oauth-state|" + d.Cfg.GHClientSecret))
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// signState returns "<nonce>.<exp>.<sig>" — or, when an entry consent
// rides the start URL (task 248, compliance P0), the 4-part
// "<nonce>.<exp>.<consent>.<sig>": the consent version travels INSIDE
// the signed state to survive the GitHub roundtrip unmodified.
func (d *Deps) signState(consent string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	nonce := hex.EncodeToString(b[:])
	payload := nonce + "." + strconv.FormatInt(time.Now().Add(oauthStateTTL).Unix(), 10)
	if consent != "" {
		payload += "." + consent
	}
	return payload + "." + d.stateHMAC(payload), nil
}

// consentVersionRe bounds an accepted consent policy version (task 248):
// 1–64 chars of the safe state alphabet (it rides the signed state).
var consentVersionRe = regexp.MustCompile(`^[0-9A-Za-z._-]{1,64}$`)

// checkState validates the signed state (HMAC + expiry) and that the
// query value matches the cookie value.
// checkState validates the signed state (HMAC + expiry) and that the
// query value matches the cookie value. It returns the consent version
// embedded in the state ("" for the plain 3-part format).
func (d *Deps) checkState(cookie, query string) (string, bool) {
	if cookie == "" || subtle.ConstantTimeCompare([]byte(cookie), []byte(query)) != 1 {
		return "", false
	}
	parts := strings.Split(cookie, ".")
	if len(parts) != 3 && len(parts) != 4 {
		return "", false
	}
	consent := ""
	if len(parts) == 4 {
		consent = parts[2]
		if !consentVersionRe.MatchString(consent) {
			return "", false
		}
	}
	payload := strings.Join(parts[:len(parts)-1], ".")
	if subtle.ConstantTimeCompare([]byte(d.stateHMAC(payload)), []byte(parts[len(parts)-1])) != 1 {
		return "", false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	return consent, err == nil && exp > time.Now().Unix()
}

// githubStart handles GET /api/auth/github/start: 302 to GitHub with a
// signed state cookie. The optional `?consent=` query param (task 248,
// compliance P0 — the web gate's policy version) travels INSIDE the
// signed state.
func (d *Deps) githubStart(w http.ResponseWriter, r *http.Request) {
	if !d.githubConfigured() {
		writeErr(w, http.StatusServiceUnavailable, "not_configured",
			"GitHub login is not configured (A2A_HUB_GH_CLIENT_ID/SECRET)")
		return
	}
	consent := r.URL.Query().Get("consent")
	if consent != "" && !consentVersionRe.MatchString(consent) {
		writeErr(w, http.StatusBadRequest, "invalid_consent",
			"consent policy version must be 1-64 chars [0-9A-Za-z._-]")
		return
	}
	state, err := d.signState(consent)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "state generation failed")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    state,
		Path:     "/",
		MaxAge:   int(oauthStateTTL / time.Second),
		HttpOnly: true,
		Secure:   d.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
	q := url.Values{}
	q.Set("client_id", d.Cfg.GHClientID)
	q.Set("scope", "read:user")
	q.Set("state", state)
	http.Redirect(w, r, d.Cfg.GHBaseURL+"/login/oauth/authorize?"+q.Encode(), http.StatusFound)
}

// githubCallback handles GET /api/auth/github/callback?code&state.
func (d *Deps) githubCallback(w http.ResponseWriter, r *http.Request) {
	if !d.githubConfigured() {
		writeErr(w, http.StatusServiceUnavailable, "not_configured",
			"GitHub login is not configured (A2A_HUB_GH_CLIENT_ID/SECRET)")
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	cookieState := ""
	if c, err := r.Cookie(oauthStateCookie); err == nil {
		cookieState = c.Value
	}
	consent, ok := d.checkState(cookieState, state)
	if code == "" || !ok {
		writeErr(w, http.StatusBadRequest, "invalid_state", "missing or invalid OAuth state")
		return
	}

	// Exchange the one-time code for an access token.
	ghToken, err := d.exchangeCode(r, code)
	if err != nil {
		slog.Error("api: github token exchange failed", slog.Any("err", err))
		writeErr(w, http.StatusBadGateway, "github_exchange_failed", "GitHub token exchange failed")
		return
	}

	// Fetch the GitHub user profile.
	var ghUser struct {
		ID        int64  `json:"id"`
		Login     string `json:"login"`
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := d.githubGetJSON(r, "/user", ghToken, &ghUser); err != nil || ghUser.ID == 0 {
		slog.Error("api: github user fetch failed", slog.Any("err", err))
		writeErr(w, http.StatusBadGateway, "github_profile_failed", "GitHub profile fetch failed")
		return
	}

	// Upsert the user, mint the session, set the cookie, answer JSON.
	user, err := d.DB.UpsertUserByGitHubID(r.Context(), ghUser.ID, ghUser.Login, ghUser.Name, ghUser.AvatarURL, db.UserKindGithub)
	if err != nil {
		slog.Error("api: user upsert failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "login failed")
		return
	}
	// The entry consent (task 248, compliance P0): the version riding
	// the signed state is persisted; WITHOUT it the row stays untouched.
	// The response carries the FRESH record (a reload — the upserted
	// struct predates the consent write).
	if consent != "" {
		if err := d.DB.SetConsent(r.Context(), user.ID, consent); err != nil {
			slog.Error("api: consent persist failed", slog.Any("err", err))
		} else if fresh, err := d.DB.GetUserByID(r.Context(), user.ID); err == nil {
			user = fresh
		}
	}
	d.issueSession(w, r, user)
}

// issueSession mints the session for an upserted user, sets the login
// cookie and answers `{token, user}` — the shared tail of every web
// login path (the GitHub OAuth callback and the dev-login simulation).
func (d *Deps) issueSession(w http.ResponseWriter, r *http.Request, user *db.User) {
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
	// The access token is used once and discarded; it is never stored.
	// The user payload carries the consent fields too (task 248) — the
	// gate re-prompts on a version change without a second /api/me.
	consentAt, consentVersion := consentOf(user)
	writeJSON(w, http.StatusOK, map[string]any{
		"token": token,
		"user": map[string]any{
			"id": user.ID, "login": user.Login, "name": user.Name,
			"avatar_url": user.AvatarURL,
			"consent_at": consentAt, "consent_policy_version": consentVersion,
		},
	})
}

// consentOf extracts the nullable consent fields of a user for the
// login/summary payloads (nil when never consented).
func consentOf(user *db.User) (at, version any) {
	if user.ConsentAt == nil {
		return nil, nil
	}
	v := user.ConsentAt.UTC().Format(time.RFC3339)
	return v, user.ConsentPolicyVersion
}

// exchangeCode trades the one-time OAuth code for a GitHub access token.
func (d *Deps) exchangeCode(r *http.Request, code string) (string, error) {
	form := url.Values{}
	form.Set("client_id", d.Cfg.GHClientID)
	form.Set("client_secret", d.Cfg.GHClientSecret)
	form.Set("code", code)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		d.Cfg.GHBaseURL+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// The body must be replayable for doGitHub's one transient retry.
	bodyStr := form.Encode()
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(bodyStr)), nil
	}
	resp, err := doGitHub(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &out) != nil {
		return "", fmt.Errorf("github: status %d body %.200s", resp.StatusCode, body)
	}
	if out.Error != "" || out.AccessToken == "" {
		return "", fmt.Errorf("github: %s: %s", out.Error, out.Description)
	}
	return out.AccessToken, nil
}

// githubGetJSON fetches one GitHub API path with the user token.
func (d *Deps) githubGetJSON(r *http.Request, path, token string, out any) error {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, d.Cfg.GHAPIURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := doGitHub(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github api: status %d body %.200s", resp.StatusCode, body)
	}
	return json.Unmarshal(body, out)
}

// githubHTTPClient bounds GitHub round-trips.
var githubHTTPClient = &http.Client{Timeout: 15 * time.Second}

// doGitHub performs one GitHub round-trip with ONE automatic retry on
// transient network failures (the login flow must survive a single
// stale/dropped connection — the owner report 2026-12-22: the first
// attempt hangs ~15s and fails, an immediate manual retry succeeds).
// Deterministic HTTP responses (bad_verification_code, 401, …) are NOT
// retried — only transport-level errors, and only when the request body
// is replayable (GetBody set, or no body at all).
func doGitHub(req *http.Request) (*http.Response, error) {
	resp, err := githubHTTPClient.Do(req)
	if err == nil || !transientNetErr(err) ||
		(req.Body != nil && req.GetBody == nil) {
		return resp, err
	}
	slog.Warn("api: github call failed, retrying once", slog.Any("err", err))
	body, berr := req.GetBody()
	if berr != nil {
		return resp, err
	}
	defer body.Close()
	retry := req.Clone(req.Context())
	retry.Body = body
	retry.GetBody = req.GetBody
	return githubHTTPClient.Do(retry)
}

// transientNetErr reports whether err is a transport-level failure worth
// one retry: net errors (timeouts, temporary) plus the classic dropped-
// connection symptoms (reset / broken pipe / EOF / refused).
func transientNetErr(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "EOF") ||
		strings.Contains(msg, "connection refused")
}

// --- per-IP rate limiting for /api/auth/* ---

type visitor struct {
	tokens float64
	last   time.Time
}

type limiter struct {
	mu       sync.Mutex
	buckets  map[string]*visitor
	capacity float64
	refill   time.Duration
}

func newLimiter(capacity float64, refill time.Duration) *limiter {
	return &limiter{buckets: map[string]*visitor{}, capacity: capacity, refill: refill}
}

// allow consumes one token for key; false = rate limited.
func (l *limiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	// Periodic pruning keeps the map bounded.
	if len(l.buckets) > 4096 {
		for k, v := range l.buckets {
			if now.Sub(v.last) > time.Hour {
				delete(l.buckets, k)
			}
		}
	}
	v, ok := l.buckets[key]
	if !ok {
		v = &visitor{tokens: l.capacity, last: now}
		l.buckets[key] = v
	}
	v.tokens += now.Sub(v.last).Seconds() / l.refill.Seconds()
	if v.tokens > l.capacity {
		v.tokens = l.capacity
	}
	v.last = now
	if v.tokens < 1 {
		return false
	}
	v.tokens--
	return true
}

// authLimiter allows bursts of 10, refilling one request per 6 seconds
// (~10 requests per minute per IP).

// limit guards a /api/auth/* handler per client IP.
func (d *Deps) limit(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			key = r.RemoteAddr
		}
		if !d.authLimiter.allow(key) {
			w.Header().Set("Retry-After", "10")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many auth requests")
			return
		}
		next(w, r)
	}
}
