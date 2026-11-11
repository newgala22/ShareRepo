// Package config loads runtime configuration from environment variables.
package config

import (
	"os"
	"strings"
)

type Config struct {
	Addr               string
	DBPath             string
	RepoDir            string
	BaseURL            string
	Secret             string
	GitHubClientID     string
	GitHubClientSecret string
	SessionSecure      bool
	TrustProxy         bool
}

// Load 从环境变量读取配置，未设置的项使用默认值；BaseURL 为 https 时自动启用安全 Cookie。
func Load() Config {
	base := strings.TrimRight(getenv("SHAREREPO_BASE_URL", "http://localhost:8080"), "/")
	return Config{
		Addr:               getenv("SHAREREPO_ADDR", ":8080"),
		DBPath:             getenv("SHAREREPO_DB_PATH", "sharerepo.db"),
		RepoDir:            getenv("SHAREREPO_REPO_DIR", "repos"),
		BaseURL:            base,
		Secret:             os.Getenv("SHAREREPO_SECRET"),
		GitHubClientID:     os.Getenv("SHAREREPO_GITHUB_CLIENT_ID"),
		GitHubClientSecret: os.Getenv("SHAREREPO_GITHUB_CLIENT_SECRET"),
		SessionSecure:      strings.HasPrefix(base, "https://"),
		TrustProxy:         getenvBool("SHAREREPO_TRUST_PROXY", true),
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// getenvBool 解析布尔型环境变量；留空或无法识别时使用默认值。
func getenvBool(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}
