// Package web wires routing, templates and static assets together.
package web

import (
	"database/sql"
	"io/fs"
	"net/http"

	"openhub/internal/config"
	"openhub/internal/gitstore"
	"openhub/internal/store"
)

type Server struct {
	cfg    config.Config
	db     *sql.DB
	st     *store.Store
	git    *gitstore.Store
	rn     *renderer
	static http.Handler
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
		cfg:    cfg,
		db:     database,
		st:     store.New(database),
		git:    git,
		rn:     rn,
		static: http.FileServerFS(sub),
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
	mux.HandleFunc("GET /auth/github", s.githubUnavailable)
	mux.HandleFunc("GET /auth/github/callback", s.githubUnavailable)

	mux.HandleFunc("GET /dashboard", s.dashboard)
	mux.HandleFunc("POST /dashboard/repos", s.createRepo)
	mux.HandleFunc("POST /dashboard/shares", s.createShare)
	mux.HandleFunc("POST /dashboard/shares/{id}/revoke", s.revokeShare)

	mux.HandleFunc("GET /settings/tokens", s.settingsTokens)
	mux.HandleFunc("POST /settings/tokens", s.createPushToken)
	mux.HandleFunc("POST /settings/tokens/{id}/delete", s.revokePushToken)

	mux.HandleFunc("GET /git/{owner}/{repo}/info/refs", s.gitInfoRefs)
	mux.HandleFunc("POST /git/{owner}/{repo}/git-receive-pack", s.gitReceivePack)
	mux.HandleFunc("POST /git/{owner}/{repo}/git-upload-pack", s.gitUploadPack)

	mux.HandleFunc("GET /s/{id}", s.shareGate)
	mux.HandleFunc("POST /s/{id}/unlock", s.shareUnlock)
	mux.HandleFunc("GET /s/{id}/tree/{ref}", s.shareTree)
	mux.HandleFunc("GET /s/{id}/raw/{ref}", s.shareRaw)
	mux.HandleFunc("GET /s/{id}/commits/{ref}", s.shareCommits)
	mux.HandleFunc("GET /s/{id}/commit/{sha}", s.shareCommit)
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
