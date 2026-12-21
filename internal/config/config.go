// Package config loads service configuration from the environment and
// the optional .env file (github.com/joho/godotenv). Real environment
// variables always win over .env values.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config is the runtime configuration of the A2A hub service.
type Config struct {
	// Addr is the HTTP listen address, "host:port"
	// (A2A_HUB_ADDR, default "0.0.0.0:8080").
	Addr string
	// DBPath is the SQLite database file (A2A_HUB_DB, default "tasks.db").
	DBPath string
	// LLMURL is the OpenAI-compatible base URL, without trailing slash
	// (A2A_HUB_LLM_URL, default "http://localhost:8000/v1").
	LLMURL string
	// LLMModel is the chat model id (A2A_HUB_LLM_MODEL, default "qwen-agent").
	LLMModel string
	// LLMAPIKey is optional (A2A_HUB_LLM_API_KEY); the Authorization
	// header is omitted when empty.
	LLMAPIKey string
	// MaxCtxTokens is the token budget for chat history sent to the LLM
	// (A2A_HUB_MAX_CTX_TOKENS, default 50000; cyrillic-aware estimate).
	MaxCtxTokens int
	// LLMMaxTokens caps one LLM reply (A2A_HUB_LLM_MAX_TOKENS; 0 =
	// uncapped). When > 0 the engine sends max_tokens on every
	// chat/completions call — bounded generation time.
	LLMMaxTokens int
	// QuotaDailyNano is a user's DAILY LLM budget in NANO-rubles
	// (A2A_HUB_QUOTA_DAILY_NANO; 0 = no quota). The meter charges
	// prompt/completion tokens at the configured prices; a user whose
	// day-to-date (UTC calendar day) cost is at/over the budget gets
	// quota_exceeded until the next UTC day. 4 ₽ = 4_000_000_000.
	QuotaDailyNano int64
	// DemoQuotaDailyNano is the DAILY LLM budget of a demo sandbox
	// agent (A2A_HUB_DEMO_QUOTA_DAILY_NANO; owner decision 2026-12-15:
	// the DEFAULT is 20% of QuotaDailyNano, computed at load when the
	// knob is unset; an explicit 0 means demos cannot chat at all).
	DemoQuotaDailyNano int64
	// DemoMaxUsers caps the number of live demo accounts
	// (A2A_HUB_DEMO_MAX_USERS; the demo endpoint fails closed at the
	// cap — no eviction; the TTL sweeper frees slots).
	DemoMaxUsers int
	// DemoTTL is the demo-account lifetime (A2A_HUB_DEMO_TTL,
	// default 7d): demo users older than this are swept (with their
	// sandbox agents, chats, sessions) by the lazy sweep inside
	// POST /api/auth/demo.
	DemoTTL time.Duration
	// DemoIPBurst / DemoIPRefill tune the demo endpoint's dedicated,
	// stricter IP limiter (A2A_HUB_DEMO_IP_BURST default 3 /
	// A2A_HUB_DEMO_IP_REFILL default 5m → ~12/IP/hour).
	DemoIPBurst  float64
	DemoIPRefill time.Duration
	// GuestMaxUsers caps the number of live guest accounts (kind
	// 'guest', A2A_HUB_GUEST_MAX_USERS, default 10000) — the FULL
	// anonymous accounts of the passkey login (2026-12-21). The
	// creation endpoint fails closed at the cap (503 guest_capacity).
	GuestMaxUsers int
	// GuestIPBurst / GuestIPRefill tune the guest-creation endpoint's
	// dedicated IP limiter (A2A_HUB_GUEST_IP_BURST default 3 /
	// A2A_HUB_GUEST_IP_REFILL default 5m → ~12/IP/hour).
	GuestIPBurst  float64
	GuestIPRefill time.Duration
	// GuestLoginIPBurst / GuestLoginIPRefill tune the passkey-login
	// endpoint's dedicated, stricter IP limiter — the brute-force
	// guard (A2A_HUB_GUEST_LOGIN_IP_BURST default 10 /
	// A2A_HUB_GUEST_LOGIN_IP_REFILL default 30s).
	GuestLoginIPBurst  float64
	GuestLoginIPRefill time.Duration
	// PriceInputNano / PriceOutputNano are the LLM prices per token in
	// nano-rubles (A2A_HUB_PRICE_INPUT_NANO / _OUTPUT_NANO; 8.4 ₽ per 1M
	// tokens = 8_400 nano-₽/token). Change provider = change these two.
	PriceInputNano  int64
	PriceOutputNano int64
	// PublicBaseURL is the externally reachable base URL of the service,
	// used in Agent Card URLs (PUBLIC_BASE_URL). When empty,
	// "http://<host:addr-host>:<port>" is derived from Addr.
	PublicBaseURL string
	// A2ABaseURL is the canonical A2A interaction base URL
	// (A2A_HUB_A2A_BASE_URL, e.g. "https://a2a.notext.me"). When set,
	// agent card URLs are composed as A2ABaseURL + "/" + slug (the
	// subdomain-abstraction URL nginx maps to /a2a/{slug}); when empty
	// the path form PublicBaseURL + "/a2a/" + slug is used.
	A2ABaseURL string
	// GHClientID / GHClientSecret are the GitHub OAuth app credentials
	// (A2A_HUB_GH_CLIENT_ID / A2A_HUB_GH_CLIENT_SECRET). When empty,
	// the GitHub login endpoints answer 503 not_configured.
	GHClientID     string
	GHClientSecret string
	// GHBaseURL / GHAPIURL are the GitHub OAuth / API base URLs
	// (A2A_HUB_GH_BASE_URL, A2A_HUB_GH_API_URL). Defaults are
	// https://github.com and https://api.github.com; they exist so
	// tests (and GitHub Enterprise) can point elsewhere.
	GHBaseURL string
	GHAPIURL  string
	// SessionTTL is the lifetime of a web login session
	// (A2A_HUB_SESSION_TTL, default 30d; accepts Go durations and "Nd").
	SessionTTL time.Duration
	// PublicURLBase is the externally reachable base URL used for the
	// OAuth callback and session cookies (A2A_HUB_PUBLIC_URL); when
	// empty PublicBaseURL is used.
	PublicURLBase string
	// DevLogin enables the DEV-only session minting endpoint
	// POST /api/auth/dev-login (A2A_HUB_DEV_LOGIN, default off). When on,
	// the endpoint issues a REAL session for a login string — the
	// simulated GitHub auth of local development. Stage/prod hubs never
	// set it (the endpoint answers 403 forbidden).
	DevLogin bool
	// HarnessURL is the client base linked from the agent page's
	// card-creation button (A2A_HUB_HARNESS_URL, default
	// "https://notext.me" — owner directive pass 2).
	HarnessURL string
}

// Load reads configuration: it first loads .env (walking up from the
// working directory when not found), then applies defaults and lets real
// environment variables override.
func Load() (*Config, error) {
	if err := loadDotEnv(); err != nil {
		return nil, err
	}

	cfg := &Config{
		Addr:                envOr("A2A_HUB_ADDR", "0.0.0.0:8080"),
		DBPath:              envOr("A2A_HUB_DB", "tasks.db"),
		LLMURL:              strings.TrimRight(envOr("A2A_HUB_LLM_URL", "http://localhost:8000/v1"), "/"),
		LLMModel:            envOr("A2A_HUB_LLM_MODEL", "qwen-agent"),
		LLMAPIKey:           envOr("A2A_HUB_LLM_API_KEY", ""),
		MaxCtxTokens:        envIntOr("A2A_HUB_MAX_CTX_TOKENS", 50000),
		LLMMaxTokens:        envIntOr("A2A_HUB_LLM_MAX_TOKENS", 0),
		QuotaDailyNano:      envInt64Or("A2A_HUB_QUOTA_DAILY_NANO", 0),
		PriceInputNano:      envInt64Or("A2A_HUB_PRICE_INPUT_NANO", 8400),
		PriceOutputNano:     envInt64Or("A2A_HUB_PRICE_OUTPUT_NANO", 36000),
		DemoQuotaDailyNano: envInt64Or("A2A_HUB_DEMO_QUOTA_DAILY_NANO", -1), // <0 = compute (20% of the user quota, resolved below)
		DemoMaxUsers:       envIntOr("A2A_HUB_DEMO_MAX_USERS", 1000),
		DemoIPBurst:        float64(envIntOr("A2A_HUB_DEMO_IP_BURST", 3)),
		GuestMaxUsers:      envIntOr("A2A_HUB_GUEST_MAX_USERS", 10000),
		GuestIPBurst:       float64(envIntOr("A2A_HUB_GUEST_IP_BURST", 3)),
		GuestLoginIPBurst:  float64(envIntOr("A2A_HUB_GUEST_LOGIN_IP_BURST", 10)),
		PublicBaseURL:       strings.TrimRight(envOr("PUBLIC_BASE_URL", ""), "/"),
		A2ABaseURL:          strings.TrimRight(envOr("A2A_HUB_A2A_BASE_URL", ""), "/"),
		GHClientID:          envOr("A2A_HUB_GH_CLIENT_ID", ""),
		GHClientSecret:      envOr("A2A_HUB_GH_CLIENT_SECRET", ""),
		GHBaseURL:           strings.TrimRight(envOr("A2A_HUB_GH_BASE_URL", "https://github.com"), "/"),
		GHAPIURL:            strings.TrimRight(envOr("A2A_HUB_GH_API_URL", "https://api.github.com"), "/"),
		PublicURLBase:       strings.TrimRight(envOr("A2A_HUB_PUBLIC_URL", ""), "/"),
		DevLogin:            envBoolOr("A2A_HUB_DEV_LOGIN", false),
		HarnessURL:          strings.TrimRight(envOr("A2A_HUB_HARNESS_URL", "https://notext.me"), "/"),
	}
	ttl, err := parseTTL(envOr("A2A_HUB_SESSION_TTL", "30d"))
	if err != nil {
		return nil, err
	}
	cfg.SessionTTL = ttl
	demoTTL, err := parseTTL(envOr("A2A_HUB_DEMO_TTL", "7d"))
	if err != nil {
		return nil, err
	}
	cfg.DemoTTL = demoTTL
	demoRefill, err := parseTTL(envOr("A2A_HUB_DEMO_IP_REFILL", "5m"))
	if err != nil {
		return nil, err
	}
	cfg.DemoIPRefill = demoRefill
	guestRefill, err := parseTTL(envOr("A2A_HUB_GUEST_IP_REFILL", "5m"))
	if err != nil {
		return nil, err
	}
	cfg.GuestIPRefill = guestRefill
	guestLoginRefill, err := parseTTL(envOr("A2A_HUB_GUEST_LOGIN_IP_REFILL", "30s"))
	if err != nil {
		return nil, err
	}
	cfg.GuestLoginIPRefill = guestLoginRefill
	// Owner decision 2026-12-15: the demo budget is 20% of the
	// registered user's daily limit unless explicitly overridden
	// (a -1 sentinel means "not configured" → compute; an explicit 0
	// means demos cannot chat at all).
	if cfg.DemoQuotaDailyNano < 0 {
		cfg.DemoQuotaDailyNano = cfg.QuotaDailyNano * 20 / 100
	}
	if cfg.PublicBaseURL == "" {
		cfg.PublicBaseURL = "http://" + cfg.Addr
	}
	if cfg.MaxCtxTokens <= 0 {
		return nil, fmt.Errorf("config: A2A_HUB_MAX_CTX_TOKENS must be positive, got %d", cfg.MaxCtxTokens)
	}
	if cfg.LLMMaxTokens < 0 {
		return nil, fmt.Errorf("config: A2A_HUB_LLM_MAX_TOKENS must not be negative, got %d", cfg.LLMMaxTokens)
	}
	if cfg.QuotaDailyNano < 0 || cfg.PriceInputNano < 0 || cfg.PriceOutputNano < 0 {
		return nil, fmt.Errorf("config: quota/prices must not be negative (quota=%d in=%d out=%d)", cfg.QuotaDailyNano, cfg.PriceInputNano, cfg.PriceOutputNano)
	}
	if cfg.DemoQuotaDailyNano < 0 || cfg.DemoMaxUsers < 0 || cfg.DemoTTL <= 0 || cfg.DemoIPRefill <= 0 || cfg.DemoIPBurst < 1 {
		return nil, fmt.Errorf("config: demo knobs must be sane (quota=%d users=%d ttl=%v burst=%v refill=%v)",
			cfg.DemoQuotaDailyNano, cfg.DemoMaxUsers, cfg.DemoTTL, cfg.DemoIPBurst, cfg.DemoIPRefill)
	}
	return cfg, nil
}

// PublicURL returns the public URL of the given path, e.g. PublicURL("/a2a/bob").
func (c *Config) PublicURL(path string) string { return c.PublicBaseURL + path }

// LoginBase returns the base URL used for the OAuth callback and session
// cookies: A2A_HUB_PUBLIC_URL when set, PublicBaseURL otherwise.
func (c *Config) LoginBase() string {
	if c.PublicURLBase != "" {
		return c.PublicURLBase
	}
	return c.PublicBaseURL
}

// InteractionURL returns the canonical A2A interaction URL of one agent
// slug: A2ABaseURL + "/" + slug when A2A_HUB_A2A_BASE_URL is set (the
// nginx subdomain abstraction), else the path form
// PublicBaseURL + "/a2a/" + slug.
func (c *Config) InteractionURL(slug string) string {
	if c.A2ABaseURL != "" {
		return c.A2ABaseURL + "/" + slug
	}
	return c.PublicBaseURL + "/a2a/" + slug
}

// parseTTL parses a TTL value: Go duration syntax ("720h", "12h30m")
// or "<n>d" / "<n>h" / "<n>m" / "<n>s" (plain integers are seconds).
func parseTTL(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, fmt.Errorf("config: empty TTL value")
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d, nil
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second, nil
	}
	unit := v[len(v)-1]
	if n, err := strconv.Atoi(v[:len(v)-1]); err == nil {
		switch unit {
		case 'd':
			return time.Duration(n) * 24 * time.Hour, nil
		case 'h', 'm', 's':
			return time.ParseDuration(strconv.Itoa(n) + string(unit))
		}
	}
	return 0, fmt.Errorf("config: bad TTL value %q (use e.g. 30d, 720h)", v)
}

// loadDotEnv looks for a .env file in the working directory (and its
// parents, up to the filesystem root) and loads it if present. A missing
// .env is not an error.
func loadDotEnv() error {
	dir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("config: get working directory: %w", err)
	}
	for {
		candidate := filepath.Join(dir, ".env")
		if st, statErr := os.Stat(candidate); statErr == nil && !st.IsDir() {
			if loadErr := godotenv.Load(candidate); loadErr != nil {
				return fmt.Errorf("config: load %s: %w", candidate, loadErr)
			}
			return nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil // reached the root; no .env found
		}
		dir = parent
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// envInt64Or reads an int64 env value (the nano-ruble quota/prices).
func envInt64Or(key string, fallback int64) int64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return fallback
}

// envBoolOr reads a boolean env var ("1"/"true"/"yes"/"on"; real
// environment wins over .env like every other value).
func envBoolOr(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}
