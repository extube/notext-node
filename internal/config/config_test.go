package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// chdirTemp moves the test into a temp dir so config.Load cannot walk up
// and load the repository's real .env file.
func chdirTemp(t *testing.T) {
	t.Helper()
	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(oldWd) })
}

func TestLoadDefaults(t *testing.T) {
	chdirTemp(t)
	t.Setenv("A2A_HUB_ADDR", "")
	t.Setenv("A2A_HUB_DB", "")
	t.Setenv("A2A_HUB_LLM_URL", "")
	t.Setenv("A2A_HUB_LLM_MODEL", "")
	t.Setenv("A2A_HUB_LLM_API_KEY", "")
	t.Setenv("A2A_HUB_MAX_CTX_TOKENS", "")
	t.Setenv("PUBLIC_BASE_URL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "0.0.0.0:8080" {
		t.Errorf("Addr = %q, want default 0.0.0.0:8080", cfg.Addr)
	}
	if cfg.DBPath != "tasks.db" {
		t.Errorf("DBPath = %q", cfg.DBPath)
	}
	if cfg.LLMURL != "http://localhost:8000/v1" {
		t.Errorf("LLMURL = %q", cfg.LLMURL)
	}
	if cfg.LLMModel != "qwen-agent" {
		t.Errorf("LLMModel = %q", cfg.LLMModel)
	}
	if cfg.LLMAPIKey != "" {
		t.Errorf("LLMAPIKey = %q, want empty", cfg.LLMAPIKey)
	}
	if cfg.MaxCtxTokens != 50000 {
		t.Errorf("MaxCtxTokens = %d, want 50000", cfg.MaxCtxTokens)
	}
	if cfg.PublicBaseURL != "http://0.0.0.0:8080" {
		t.Errorf("PublicBaseURL = %q", cfg.PublicBaseURL)
	}
}

func TestLoadEnvWins(t *testing.T) {
	chdirTemp(t)
	t.Setenv("A2A_HUB_ADDR", "127.0.0.1:9099")
	t.Setenv("A2A_HUB_DB", "/tmp/opencode/test.db")
	t.Setenv("A2A_HUB_LLM_URL", "http://llm.local/v1/")
	t.Setenv("A2A_HUB_LLM_MODEL", "test-model")
	t.Setenv("A2A_HUB_LLM_API_KEY", "sk-test")
	t.Setenv("A2A_HUB_MAX_CTX_TOKENS", "1234")
	t.Setenv("PUBLIC_BASE_URL", "https://hub.example.com")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9099" || cfg.DBPath != "/tmp/opencode/test.db" {
		t.Errorf("addr/db not picked from env: %q %q", cfg.Addr, cfg.DBPath)
	}
	if cfg.LLMURL != "http://llm.local/v1" {
		t.Errorf("LLMURL trailing slash not trimmed: %q", cfg.LLMURL)
	}
	if cfg.LLMModel != "test-model" || cfg.LLMAPIKey != "sk-test" {
		t.Errorf("LLM model/key not picked from env")
	}
	if cfg.MaxCtxTokens != 1234 {
		t.Errorf("MaxCtxTokens = %d, want 1234", cfg.MaxCtxTokens)
	}
	if cfg.PublicBaseURL != "https://hub.example.com" {
		t.Errorf("PublicBaseURL = %q", cfg.PublicBaseURL)
	}
}

func TestLoadInvalidBudget(t *testing.T) {
	chdirTemp(t)
	t.Setenv("A2A_HUB_MAX_CTX_TOKENS", "-5")
	if _, err := Load(); err == nil {
		t.Fatal("Load with negative budget should fail")
	}
}

func TestWebHarnessConfig(t *testing.T) {
	chdirTemp(t)
	t.Setenv("A2A_HUB_GH_CLIENT_ID", "cid")
	t.Setenv("A2A_HUB_GH_CLIENT_SECRET", "secret")
	t.Setenv("A2A_HUB_SESSION_TTL", "7d")
	t.Setenv("A2A_HUB_PUBLIC_URL", "https://notext.me/")
	t.Setenv("A2A_HUB_A2A_BASE_URL", "https://a2a.notext.me/")
	t.Setenv("A2A_HUB_GH_BASE_URL", "https://github.example/")
	t.Setenv("A2A_HUB_GH_API_URL", "https://api.github.example/")
	t.Setenv("PUBLIC_BASE_URL", "https://hub.example.com")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GHClientID != "cid" || cfg.GHClientSecret != "secret" {
		t.Errorf("GitHub OAuth app not loaded: %+v", cfg)
	}
	if cfg.SessionTTL != 7*24*time.Hour {
		t.Errorf("SessionTTL = %v, want 7d", cfg.SessionTTL)
	}
	// Trailing slashes are trimmed like PUBLIC_BASE_URL.
	if cfg.PublicURLBase != "https://notext.me" || cfg.A2ABaseURL != "https://a2a.notext.me" {
		t.Errorf("URL trimming: %q %q", cfg.PublicURLBase, cfg.A2ABaseURL)
	}
	if cfg.GHBaseURL != "https://github.example" || cfg.GHAPIURL != "https://api.github.example" {
		t.Errorf("GitHub base URLs: %q %q", cfg.GHBaseURL, cfg.GHAPIURL)
	}
	// InteractionURL prefers the A2A base; LoginBase prefers PUBLIC_URL.
	if got := cfg.InteractionURL("bob"); got != "https://a2a.notext.me/bob" {
		t.Errorf("InteractionURL = %q", got)
	}
	if got := cfg.LoginBase(); got != "https://notext.me" {
		t.Errorf("LoginBase = %q", got)
	}
}

func TestSessionTTLOverrides(t *testing.T) {
	chdirTemp(t)
	for _, tc := range []struct {
		env  string
		want time.Duration
	}{
		{"", 30 * 24 * time.Hour},   // default 30d
		{"720h", 720 * time.Hour},   // Go duration
		{"43200m", 720 * time.Hour}, // Go duration
		{"86164s", 86164 * time.Second},
	} {
		t.Setenv("A2A_HUB_SESSION_TTL", tc.env)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load(%q): %v", tc.env, err)
		}
		if cfg.SessionTTL != tc.want {
			t.Errorf("SessionTTL(%q) = %v, want %v", tc.env, cfg.SessionTTL, tc.want)
		}
	}
	t.Setenv("A2A_HUB_SESSION_TTL", "nonsense")
	if _, err := Load(); err == nil {
		t.Fatal("bad TTL must fail to load")
	}
}

// TestLoadDotEnv checks that a .env file in a parent directory is loaded
// and that real environment variables win over it.
func TestLoadDotEnv(t *testing.T) {
	// godotenv may set vars loaded from .env; unset them afterwards so
	// nothing leaks into other tests in this process.
	t.Cleanup(func() { os.Unsetenv("A2A_HUB_LLM_MODEL") })
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	content := "A2A_HUB_MODEL_PLACEHOLDER=1\nA2A_HUB_LLM_MODEL=envfile-model\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	oldWd, _ := os.Getwd()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(sub); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(oldWd) })

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLMModel != "envfile-model" {
		t.Errorf("LLMModel = %q, want value from .env", cfg.LLMModel)
	}

	t.Setenv("A2A_HUB_LLM_MODEL", "real-env-model")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLMModel != "real-env-model" {
		t.Errorf("real env must win over .env, got %q", cfg.LLMModel)
	}
}
