package web

import (
	"context"
	"net/http"
	"strings"

	"sharerepo/internal/auth"
	"sharerepo/internal/store"
)

type ctxKey int

const userCtxKey ctxKey = iota

type currentUser struct {
	Session *auth.Session
	User    *store.User
}

func currentUserFrom(ctx context.Context) *currentUser {
	cu, _ := ctx.Value(userCtxKey).(*currentUser)
	return cu
}

// withSession 注入安全响应头、限制请求体大小，并把当前登录用户写入请求上下文供后续 handler 使用。
func (s *Server) withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data: https: http:; style-src 'self'; script-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")

		if r.Method == http.MethodPost {
			limit := int64(1 << 20)
			if strings.HasPrefix(r.URL.Path, "/git/") {
				limit = 512 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}

		if sess, err := auth.LoadSession(r.Context(), s.db, r); err == nil {
			if u, err := s.st.UserByID(r.Context(), sess.UserID); err == nil {
				ctx := context.WithValue(r.Context(), userCtxKey, &currentUser{Session: sess, User: u})
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
}
