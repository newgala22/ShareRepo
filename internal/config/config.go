// Package config loads runtime configuration from environment variables.
package config

import (
	"log/slog"
	"os"
	"strings"
	"time"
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
	// Location 是展示时间使用的时区。容器默认是 UTC，不显式指定会让访客时间比本地时间少 8 小时。
	Location *time.Location
	// Dev 为前端开发模式：模板与静态资源从 web/ 目录实时读取，改 HTML/CSS 无需重新编译。
	Dev bool
	// EnvFile 是本次启动实际加载的 .env 路径，未加载时为空。
	EnvFile string
}

// Load 从环境变量读取配置，未设置的项使用默认值；BaseURL 为 https 时自动启用安全 Cookie。
// 读取环境变量前会先加载 .env（已存在的环境变量优先），这样直接 `./bin/sharerepo`
// 启动也能拿到与 docker compose 相同的 SHAREREPO_SECRET，避免每次重启换密钥。
func Load() Config {
	envFile := loadEnvFile()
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
		Location:           loadLocation(getenv("SHAREREPO_TIMEZONE", "Asia/Shanghai")),
		Dev:                getenvBool("SHAREREPO_DEV", false),
		EnvFile:            envFile,
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// loadLocation 解析 IANA 时区名；无法解析时退回系统本地时区，避免因配置错误导致启动失败。
func loadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(strings.TrimSpace(name))
	if err != nil {
		slog.Warn("invalid timezone, fallback to system local", "timezone", name, "err", err)
		return time.Local
	}
	return loc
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
