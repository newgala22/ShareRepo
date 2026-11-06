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

func Load() Config {
	base := strings.TrimRight(getenv("OPENHUB_BASE_URL", "http://localhost:8080"), "/")
	return Config{
		Addr:               getenv("OPENHUB_ADDR", ":8080"),
		DBPath:             getenv("OPENHUB_DB_PATH", "openhub.db"),
		RepoDir:            getenv("OPENHUB_REPO_DIR", "repos"),
		BaseURL:            base,
		Secret:             os.Getenv("OPENHUB_SECRET"),
		GitHubClientID:     os.Getenv("OPENHUB_GITHUB_CLIENT_ID"),
		GitHubClientSecret: os.Getenv("OPENHUB_GITHUB_CLIENT_SECRET"),
		SessionSecure:      strings.HasPrefix(base, "https://"),
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
