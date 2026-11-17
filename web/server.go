// Package web wires routing, templates and static assets together.
package web

import (
	"context"
	"database/sql"
	"io/fs"
	"log/slog"
	"net/http"

	"sharerepo/internal/config"
	"sharerepo/internal/gitstore"
	"sharerepo/internal/store"
)

type Server struct {
	cfg    config.Config
	db     *sql.DB
	st     *store.Store
	git    *gitstore.Store
	rn     *renderer
	static http.Handler
	// assetVersion 是内嵌静态资源的内容哈希，作为 URL 版本参数避免浏览器沿用旧缓存。
	assetVersion string
}

func New(cfg config.Config, database *sql.DB, git *gitstore.Store) (http.Handler, error) {
	rn, err := newRenderer()
	if err != nil {
		return nil, err
	}
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:          cfg,
		db:           database,
		st:           store.New(database),
		git:          git,
		rn:           rn,
		static:       http.FileServerFS(sub),
		assetVersion: staticVersion(),
	}
	// 合并旧版本留下的重复分享记录，避免控制台出现多个相同链接。
	if err := s.mergeDuplicateShares(context.Background()); err != nil {
		slog.Warn("merge duplicate shares", "err", err)
	}
	mux := http.NewServeMux()
	s.routes(mux)
	return s.withSession(mux), nil
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /", s.index)
	mux.HandleFunc("GET /healthz", s.health)

	mux.HandleFunc("GET /register", s.registerPage)
	mux.HandleFunc("POST /register", s.registerPost)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /auth/github", s.githubStart)
	mux.HandleFunc("GET /auth/github/callback", s.githubCallback)

	mux.HandleFunc("GET /dashboard", s.dashboard)
	mux.HandleFunc("POST /dashboard/repos", s.createRepo)
	mux.HandleFunc("POST /dashboard/repos/{id}/description", s.updateRepoDescription)
	mux.HandleFunc("POST /dashboard/repos/{id}/about", s.updateRepoAbout)
	mux.HandleFunc("POST /dashboard/shares", s.createShare)
	mux.HandleFunc("POST /dashboard/shares/{id}/revoke", s.revokeShare)
	mux.HandleFunc("POST /dashboard/shares/{id}/restore", s.restoreShare)
	mux.HandleFunc("POST /dashboard/shares/{id}/delete", s.deleteShare)

	mux.HandleFunc("GET /settings/tokens", s.settingsTokens)
	mux.HandleFunc("POST /settings/tokens", s.createPushToken)
	mux.HandleFunc("POST /settings/tokens/{id}/delete", s.revokePushToken)

	mux.HandleFunc("GET /git/{owner}/{repo}/info/refs", s.gitInfoRefs)
	mux.HandleFunc("POST /git/{owner}/{repo}/git-receive-pack", s.gitReceivePack)
	mux.HandleFunc("POST /git/{owner}/{repo}/git-upload-pack", s.gitUploadPack)

	// 分享地址就是仓库地址（/用户名/仓库名），和 GitHub 保持一致：
	// 所有者看到可管理视图，其他访问者按分享设置校验。早期随机 ID 链接会跳转到新地址。
	mux.HandleFunc("GET /s/{id}", s.legacyShare)
	mux.HandleFunc("POST /{owner}/{repo}/unlock", s.repoUnlock)
	mux.HandleFunc("POST /{owner}/{repo}/visit/ping", s.visitPing)
	mux.HandleFunc("GET /{owner}/{repo}", s.repoLanding)
	mux.HandleFunc("GET /{owner}/{repo}/tree/{ref}", s.repoTree)
	mux.HandleFunc("GET /{owner}/{repo}/raw/{ref}", s.repoRaw)
	mux.HandleFunc("GET /{owner}/{repo}/commits/{ref}", s.repoCommits)
	mux.HandleFunc("GET /{owner}/{repo}/commit/{sha}", s.repoCommit)

	// Exact asset routes: a "/static/" subtree pattern would conflict with the
	// two-segment repo route above, so assets are registered individually.
	static := http.StripPrefix("/static/", s.static)
	for _, name := range []string{"app.css", "app.js", "favicon.svg"} {
		name := name
		mux.Handle("GET /static/"+name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=600")
			static.ServeHTTP(w, r)
		}))
	}
}
