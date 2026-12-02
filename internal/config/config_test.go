package config

import (
	"os"
	"path/filepath"
	"testing"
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
