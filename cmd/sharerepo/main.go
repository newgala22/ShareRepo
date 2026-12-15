package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sharerepo/internal/config"
	"sharerepo/internal/db"
	"sharerepo/internal/gitstore"
	"sharerepo/web"
)

// main 加载配置、打开数据库与仓库存储，启动 HTTP 服务，并在收到 SIGINT/SIGTERM 时优雅退出。
func main() {
	cfg := config.Load()
	// 容器内默认时区是 UTC，这里统一改成配置的时区，保证访客时间、分享有效期等按本地时间展示与计算。
	time.Local = cfg.Location

	if cfg.EnvFile != "" {
		slog.Info("loaded env file", "path", cfg.EnvFile)
	}
	if cfg.Secret == "" {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			slog.Error("generate secret", "err", err)
			os.Exit(1)
		}
		cfg.Secret = hex.EncodeToString(buf)
		slog.Warn("SHAREREPO_SECRET 未设置，已生成临时密钥；重启后登录会话与分享解锁 Cookie 将失效",
			"fix", "在项目根目录 .env 或环境变量中固定 SHAREREPO_SECRET（用 openssl rand -hex 32 生成）")
	}

	if err := os.MkdirAll(cfg.RepoDir, 0o755); err != nil {
		slog.Error("create repo dir", "err", err)
		os.Exit(1)
	}

	database, err := db.Open(cfg.DBPath)
	if err != nil {
		slog.Error("open database", "err", err)
		os.Exit(1)
	}
	defer database.Close()

	handler, err := web.New(cfg, database, gitstore.New(cfg.RepoDir))
	if err != nil {
		slog.Error("build handler", "err", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Error("shutdown", "err", err)
		}
	}()

	slog.Info("sharerepo listening", "addr", cfg.Addr, "db", cfg.DBPath, "repos", cfg.RepoDir, "base", cfg.BaseURL)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("serve", "err", err)
		os.Exit(1)
	}
}
