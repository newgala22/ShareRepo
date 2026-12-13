// Package web wires routing, templates and static assets together.
package web

import (
	"database/sql"
	"io/fs"
	"log/slog"
	"net/http"
	"os"

	"sharerepo/internal/config"
	"sharerepo/internal/gitstore"
	"sharerepo/internal/store"
)

// webDir 是开发模式下读取模板与静态资源的目录，相对于进程工作目录（项目根目录）。
const webDir = "web"

type Server struct {
	cfg    config.Config
	db     *sql.DB
	st     *store.Store
	git    *gitstore.Store
	rn     *renderer
	static http.Handler
	// assetVersion 是静态资源的内容哈希，作为 URL 版本参数避免浏览器沿用旧缓存。
	assetVersion string
}

func New(cfg config.Config, database *sql.DB, git *gitstore.Store) (http.Handler, error) {
	var (
		root       fs.FS // 包含 templates/ 与 static/ 的资源根
		staticRoot fs.FS // 仅含静态文件的根
		err        error
	)
	if cfg.Dev {
		// 开发模式：直接读 web/ 目录，改模板与静态资源后刷新浏览器即可，无需重新编译。
		root = os.DirFS(webDir)
		staticRoot = os.DirFS(webDir + "/static")
		slog.Warn("frontend dev mode enabled, serving templates and assets from disk", "dir", webDir)
	} else {
		root = templateFS
		if staticRoot, err = fs.Sub(staticFS, "static"); err != nil {
			return nil, err
		}
	}
	rn, err := newRenderer(root, cfg.Dev)
	if err != nil {
		return nil, err
	}
	// 生产模式下 root 只内嵌了模板，计算静态资源哈希需要用含 static/ 的 staticFS。
	versionRoot := root
	if !cfg.Dev {
		versionRoot = staticFS
	}
	s := &Server{
		cfg:          cfg,
		db:           database,
		st:           store.New(database),
		git:          git,
		rn:           rn,
		static:       http.FileServerFS(staticRoot),
		assetVersion: staticVersion(versionRoot),
	}
	mux := http.NewServeMux()
	s.routes(mux)
	return s.withSession(mux), nil
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /", s.index)
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /robots.txt", s.robots)

	mux.HandleFunc("GET /register", s.registerPage)
	mux.HandleFunc("POST /register", s.registerPost)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /auth/github", s.githubStart)
	mux.HandleFunc("GET /auth/github/callback", s.githubCallback)

	mux.HandleFunc("GET /dashboard", s.dashboard)
	mux.HandleFunc("POST /dashboard/repos", s.createRepo)
	mux.HandleFunc("POST /dashboard/repos/{id}/about", s.updateRepoAbout)
	mux.HandleFunc("POST /dashboard/repos/{id}/rename", s.renameRepo)
	mux.HandleFunc("POST /dashboard/repos/{id}/delete", s.deleteRepo)
	mux.HandleFunc("POST /dashboard/shares", s.createShare)
	mux.HandleFunc("POST /dashboard/shares/{id}/revoke", s.revokeShare)
	mux.HandleFunc("POST /dashboard/shares/{id}/restore", s.restoreShare)
	mux.HandleFunc("POST /dashboard/shares/{id}/expiry", s.updateShareExpiry)
	mux.HandleFunc("POST /dashboard/shares/{id}/delete", s.deleteShare)
	mux.HandleFunc("POST /dashboard/visits/{id}/delete", s.deleteVisit)

	mux.HandleFunc("GET /settings/tokens", s.settingsTokens)
	mux.HandleFunc("POST /settings/tokens", s.createPushToken)
	mux.HandleFunc("POST /settings/tokens/{id}/delete", s.revokePushToken)

	mux.HandleFunc("GET /git/{owner}/{repo}/info/refs", s.gitInfoRefs)
	mux.HandleFunc("POST /git/{owner}/{repo}/git-receive-pack", s.gitReceivePack)
	mux.HandleFunc("POST /git/{owner}/{repo}/git-upload-pack", s.gitUploadPack)

	// 分享地址就是仓库地址（/用户名/仓库名），和 GitHub 保持一致：
	// 所有者看到可管理视图，其他访问者按分享设置校验。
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
	cacheControl := "public, max-age=600"
	if s.cfg.Dev {
		cacheControl = "no-store"
	}
	for _, name := range []string{"app.css", "app.js", "favicon.png", "logo.png"} {
		name := name
		mux.Handle("GET /static/"+name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", cacheControl)
			static.ServeHTTP(w, r)
		}))
	}
}
