package config

import (
	"os"
	"strings"
	"testing"
)

// clearShareRepoEnv 清空 SHAREREPO_* 环境变量，避免宿主机环境影响用例。
func clearShareRepoEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(key, "SHAREREPO_") {
			continue
		}
		old, ok := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
		name := key
		t.Cleanup(func() {
			if ok {
				_ = os.Setenv(name, old)
			}
		})
	}
}

func TestParseEnvLine(t *testing.T) {
	cases := []struct {
		line  string
		key   string
		value string
		ok    bool
	}{
		{`SHAREREPO_SECRET=abc123`, "SHAREREPO_SECRET", "abc123", true},
		{`  SHAREREPO_ADDR = :8080  `, "SHAREREPO_ADDR", ":8080", true},
		{`export SHAREREPO_DB_PATH=/data/db.sqlite`, "SHAREREPO_DB_PATH", "/data/db.sqlite", true},
		{`SHAREREPO_BASE_URL="https://example.com"`, "SHAREREPO_BASE_URL", "https://example.com", true},
		{`SHAREREPO_BASE_URL='http://localhost'`, "SHAREREPO_BASE_URL", "http://localhost", true},
		{`SHAREREPO_TRUST_PROXY=true`, "SHAREREPO_TRUST_PROXY", "true", true},
		{`SHAREREPO_EMPTY=`, "SHAREREPO_EMPTY", "", true},
		{`# 注释`, "", "", false},
		{``, "", "", false},
		{`没有等号`, "", "", false},
		{`=novalue`, "", "", false},
		{`1BADKEY=v`, "", "", false},
	}
	for _, tc := range cases {
		key, value, ok := parseEnvLine(tc.line)
		if ok != tc.ok || key != tc.key || value != tc.value {
			t.Fatalf("parseEnvLine(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.line, key, value, ok, tc.key, tc.value, tc.ok)
		}
	}
}

func TestParseEnvFileKeepsExistingEnv(t *testing.T) {
	clearShareRepoEnv(t)
	t.Setenv("SHAREREPO_SECRET", "from-process-env")

	content := strings.Join([]string{
		"# 加载 .env",
		"SHAREREPO_SECRET=from-file",
		"SHAREREPO_DB_PATH=from-file.db",
		"",
	}, "\n")
	if err := parseEnvFile(strings.NewReader(content)); err != nil {
		t.Fatalf("parseEnvFile: %v", err)
	}
	if got := os.Getenv("SHAREREPO_SECRET"); got != "from-process-env" {
		t.Fatalf("secret = %q, want process env to win", got)
	}
	if got := os.Getenv("SHAREREPO_DB_PATH"); got != "from-file.db" {
		t.Fatalf("db path = %q, want value from .env", got)
	}
}

func TestLoadReadsDotEnvFile(t *testing.T) {
	clearShareRepoEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)

	env := strings.Join([]string{
		"SHAREREPO_SECRET=fixed-secret",
		"SHAREREPO_BASE_URL=https://share.example.com/",
		"SHAREREPO_TRUST_PROXY=false",
	}, "\n")
	if err := os.WriteFile(".env", []byte(env), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	cfg := Load()
	if cfg.EnvFile == "" {
		t.Fatal("EnvFile is empty, want .env to be loaded")
	}
	if cfg.Secret != "fixed-secret" {
		t.Fatalf("secret = %q, want fixed-secret", cfg.Secret)
	}
	if cfg.BaseURL != "https://share.example.com" {
		t.Fatalf("base url = %q, want trailing slash trimmed", cfg.BaseURL)
	}
	if !cfg.SessionSecure {
		t.Fatal("SessionSecure = false, want true for https base url")
	}
	if cfg.TrustProxy {
		t.Fatal("TrustProxy = true, want false from .env")
	}
}
