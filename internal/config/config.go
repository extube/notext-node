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
	// (A2A_HUB_MAX_CTX_TOKENS, default 50000; ~4 chars per token).
	MaxCtxTokens int
	// PublicBaseURL is the externally reachable base URL of the service,
	// used in Agent Card URLs (PUBLIC_BASE_URL). When empty,
	// "http://<host:addr-host>:<port>" is derived from Addr.
	PublicBaseURL string
}

// Load reads configuration: it first loads .env (walking up from the
// working directory when not found), then applies defaults and lets real
// environment variables override.
func Load() (*Config, error) {
	if err := loadDotEnv(); err != nil {
		return nil, err
	}

	cfg := &Config{
		Addr:          envOr("A2A_HUB_ADDR", "0.0.0.0:8080"),
		DBPath:        envOr("A2A_HUB_DB", "tasks.db"),
		LLMURL:        strings.TrimRight(envOr("A2A_HUB_LLM_URL", "http://localhost:8000/v1"), "/"),
		LLMModel:      envOr("A2A_HUB_LLM_MODEL", "qwen-agent"),
		LLMAPIKey:     envOr("A2A_HUB_LLM_API_KEY", ""),
		MaxCtxTokens:  envIntOr("A2A_HUB_MAX_CTX_TOKENS", 50000),
		PublicBaseURL: strings.TrimRight(envOr("PUBLIC_BASE_URL", ""), "/"),
	}
	if cfg.PublicBaseURL == "" {
		cfg.PublicBaseURL = "http://" + cfg.Addr
	}
	if cfg.MaxCtxTokens <= 0 {
		return nil, fmt.Errorf("config: A2A_HUB_MAX_CTX_TOKENS must be positive, got %d", cfg.MaxCtxTokens)
	}
	return cfg, nil
}

// PublicURL returns the public URL of the given path, e.g. PublicURL("/a2a/bob").
func (c *Config) PublicURL(path string) string { return c.PublicBaseURL + path }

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
