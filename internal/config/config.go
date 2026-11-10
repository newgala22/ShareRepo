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
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
