package web

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"sharerepo/internal/auth"
	"sharerepo/internal/store"
)

func (s *Server) gitInfoRefs(w http.ResponseWriter, r *http.Request) {
	s.serveGit(w, r, "/info/refs")
}

func (s *Server) gitReceivePack(w http.ResponseWriter, r *http.Request) {
	s.serveGit(w, r, "/git-receive-pack")
}

func (s *Server) gitUploadPack(w http.ResponseWriter, r *http.Request) {
	s.serveGit(w, r, "/git-upload-pack")
}

// serveGit authenticates the push request and proxies it to git-http-backend.
func (s *Server) serveGit(w http.ResponseWriter, r *http.Request, suffix string) {
	owner := r.PathValue("owner")
	name := strings.TrimSuffix(r.PathValue("repo"), ".git")

	repo, err := s.st.RepoByOwnerAndName(r.Context(), owner, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	user, ok := s.gitUser(r)
	if !ok || user.ID != repo.OwnerID {
		w.Header().Set("WWW-Authenticate", `Basic realm="ShareRepo"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}

	pathInfo := fmt.Sprintf("/%d/%d.git%s", repo.OwnerID, repo.ID, suffix)

	env := append(os.Environ(),
		"GIT_PROJECT_ROOT="+s.git.Root(),
		"GIT_HTTP_EXPORT_ALL=1",
		"GATEWAY_INTERFACE=CGI/1.1",
		"SERVER_PROTOCOL=HTTP/1.1",
		"REQUEST_METHOD="+r.Method,
		"PATH_INFO="+pathInfo,
		"QUERY_STRING="+r.URL.RawQuery,
		"REMOTE_USER="+user.Username,
		"REMOTE_ADDR="+r.RemoteAddr,
	)
	if ct := r.Header.Get("Content-Type"); ct != "" {
		env = append(env, "CONTENT_TYPE="+ct)
	}
	if r.ContentLength >= 0 {
		env = append(env, "CONTENT_LENGTH="+strconv.FormatInt(r.ContentLength, 10))
	}
	if enc := r.Header.Get("Content-Encoding"); enc != "" {
		env = append(env, "HTTP_CONTENT_ENCODING="+enc)
	}
	if proto := r.Header.Get("Git-Protocol"); proto != "" {
		env = append(env, "HTTP_GIT_PROTOCOL="+proto)
	}

	cmd := exec.CommandContext(r.Context(), "git", "http-backend")
	cmd.Env = env
	cmd.Stdin = r.Body
	cmd.Stderr = os.Stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		slog.Error("git stdout pipe", "err", err)
		http.Error(w, "git backend unavailable", http.StatusInternalServerError)
		return
	}
	if err := cmd.Start(); err != nil {
		slog.Error("start git http-backend", "err", err)
		http.Error(w, "git backend unavailable", http.StatusInternalServerError)
		return
	}

	reader := bufio.NewReader(stdout)
	status := http.StatusOK
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if strings.EqualFold(key, "Status") {
			code, _, _ := strings.Cut(value, " ")
			if n, err := strconv.Atoi(code); err == nil {
				status = n
			}
			continue
		}
		w.Header().Add(key, value)
	}

	w.WriteHeader(status)
	if _, err := io.Copy(w, reader); err != nil {
		slog.Warn("copy git response", "err", err)
	}
	if err := cmd.Wait(); err != nil {
		slog.Warn("git http-backend exited", "err", err, "path", pathInfo)
	}
}

// gitUser 从 HTTP Basic Auth 中解析用户名与推送令牌，令牌归属校验通过后返回用户。
func (s *Server) gitUser(r *http.Request) (*store.User, bool) {
	username, secret, ok := r.BasicAuth()
	if !ok || username == "" || secret == "" {
		return nil, false
	}
	user, err := s.st.UserByUsername(r.Context(), username)
	if err != nil {
		return nil, false
	}
	token, err := s.st.PushTokenByHash(r.Context(), auth.HashToken(secret))
	if err != nil || token.UserID != user.ID {
		return nil, false
	}
	if err := s.st.TouchPushToken(r.Context(), token.ID); err != nil {
		slog.Warn("touch push token", "err", err)
	}
	return user, true
}
