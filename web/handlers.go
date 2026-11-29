package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"sharerepo/internal/auth"
	"sharerepo/internal/store"
)

type pageData struct {
	Title string
	User  *store.User
	CSRF  string
	Err   string
	// VisitPing 非空时页面会加载访客停留时长上报脚本。
	VisitPing string
	// AssetVersion 是静态资源的版本号，用于避免浏览器沿用旧缓存。
	AssetVersion string
	// BodyClass 是附加到 body 的页面级样式类，用于调整页面宽度等布局。
	BodyClass string
}

type dashboardData struct {
	pageData
	Repos       []store.Repo
	Shares      []shareRow
	NewShare    string
	ShareReused bool
	// Today 用于截止日期选择器的 min 值，避免选到过去的日期。
	Today           string
	Visits          []visitRow
	VisitsAsc       bool
	VisitToggleURL  string
	VisitRefreshURL string
}

var repoNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func (s *Server) newPage(r *http.Request, title string) pageData {
	d := pageData{Title: title, AssetVersion: s.assetVersion}
	if cu := currentUserFrom(r.Context()); cu != nil {
		d.User = cu.User
		d.CSRF = cu.Session.CSRF
	}
	return d
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	s.rn.render(w, http.StatusOK, "index", s.newPage(r, "私有代码分享"))
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok"))
}

// robots 明确禁止所有爬虫抓取，作为 noindex 响应头之外的兜底。
func (s *Server) robots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n"))
}

func (s *Server) registerPage(w http.ResponseWriter, r *http.Request) {
	if currentUserFrom(r.Context()) != nil {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	s.rn.render(w, http.StatusOK, "register", s.newPage(r, "注册"))
}

// registerPost 处理邮箱注册：校验输入、分配唯一用户名、写入用户并直接建立登录会话。
func (s *Server) registerPost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.rn.render(w, http.StatusBadRequest, "register", s.pageWithError(r, "注册", "请求格式不正确"))
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	password := r.PostFormValue("password")
	display := strings.TrimSpace(r.PostFormValue("name"))

	var errMsg string
	switch {
	case !validEmail(email):
		errMsg = "请输入有效的邮箱地址"
	case len(password) < 8 || len(password) > 128:
		errMsg = "密码长度需在 8 到 128 个字符之间"
	case len([]rune(display)) > 40:
		errMsg = "昵称不能超过 40 个字符"
	}
	if errMsg != "" {
		s.rn.render(w, http.StatusBadRequest, "register", s.pageWithError(r, "注册", errMsg))
		return
	}

	ctx := r.Context()
	if _, err := s.st.UserByEmail(ctx, email); err == nil {
		s.rn.render(w, http.StatusConflict, "register", s.pageWithError(r, "注册", "该邮箱已被注册"))
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		slog.Error("lookup email", "err", err)
		s.rn.render(w, http.StatusInternalServerError, "register", s.pageWithError(r, "注册", "注册失败，请稍后重试"))
		return
	}

	username, err := s.allocateUsername(ctx, email)
	if err != nil {
		slog.Error("allocate username", "err", err)
		s.rn.render(w, http.StatusInternalServerError, "register", s.pageWithError(r, "注册", "注册失败，请稍后重试"))
		return
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		slog.Error("hash password", "err", err)
		s.rn.render(w, http.StatusInternalServerError, "register", s.pageWithError(r, "注册", "注册失败，请稍后重试"))
		return
	}

	user, err := s.st.CreateUser(ctx, username, email, display, hash)
	if err != nil {
		slog.Error("create user", "err", err)
		s.rn.render(w, http.StatusInternalServerError, "register", s.pageWithError(r, "注册", "注册失败，请稍后重试"))
		return
	}

	if _, err := auth.CreateSession(ctx, s.db, w, user.ID, s.cfg.SessionSecure); err != nil {
		slog.Error("create session", "err", err)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if currentUserFrom(r.Context()) != nil {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	s.rn.render(w, http.StatusOK, "login", s.newPage(r, "登录"))
}

// loginPost 校验邮箱与密码，成功后在响应中写入会话 Cookie。
func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.rn.render(w, http.StatusBadRequest, "login", s.pageWithError(r, "登录", "请求格式不正确"))
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	password := r.PostFormValue("password")
	ctx := r.Context()

	user, err := s.st.UserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			slog.Info("login failed", "email", email, "reason", "user not found")
		} else {
			slog.Error("login lookup user", "email", email, "err", err)
		}
		s.rn.render(w, http.StatusUnauthorized, "login", s.pageWithError(r, "登录", "邮箱或密码不正确"))
		return
	}
	if !user.PasswordHash.Valid {
		slog.Info("login failed", "email", email, "user_id", user.ID, "reason", "no password hash")
		s.rn.render(w, http.StatusUnauthorized, "login", s.pageWithError(r, "登录", "邮箱或密码不正确"))
		return
	}
	if !auth.VerifyPassword(user.PasswordHash.String, password) {
		slog.Info("login failed", "email", email, "user_id", user.ID, "reason", "wrong password")
		s.rn.render(w, http.StatusUnauthorized, "login", s.pageWithError(r, "登录", "邮箱或密码不正确"))
		return
	}

	if _, err := auth.CreateSession(ctx, s.db, w, user.ID, s.cfg.SessionSecure); err != nil {
		slog.Error("create session", "err", err)
		s.rn.render(w, http.StatusInternalServerError, "login", s.pageWithError(r, "登录", "登录失败，请稍后重试"))
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	auth.DeleteSession(r.Context(), s.db, w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	s.renderDashboard(w, r, cu, http.StatusOK, "", "", false)
}

// createRepo 先写入仓库记录再初始化裸仓库，初始化失败时回滚数据库记录。
func (s *Server) createRepo(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	if !repoNamePattern.MatchString(name) {
		s.dashboardWithError(w, r, cu, "仓库名只能包含小写字母、数字、点、下划线和连字符，且以字母或数字开头", http.StatusBadRequest)
		return
	}

	description := strings.TrimSpace(r.PostFormValue("description"))
	if utf8.RuneCountInString(description) > 350 {
		s.dashboardWithError(w, r, cu, "仓库描述不能超过 350 个字符", http.StatusBadRequest)
		return
	}

	repo, err := s.st.CreateRepo(r.Context(), cu.User.ID, name, description)
	if err != nil {
		slog.Error("create repo row", "err", err)
		s.dashboardWithError(w, r, cu, "仓库名已存在或创建失败", http.StatusConflict)
		return
	}

	if _, err := s.git.Create(cu.User.ID, repo.ID); err != nil {
		slog.Error("init bare repo", "err", err)
		if delErr := s.st.DeleteRepo(r.Context(), repo.ID); delErr != nil {
			slog.Error("rollback repo row", "err", delErr)
		}
		s.dashboardWithError(w, r, cu, "初始化仓库失败，请检查服务器上的 git 是否可用", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/"+cu.User.Username+"/"+name, http.StatusSeeOther)
}

// updateRepoAbout 保存代码页 About 中的描述与官网地址，保存后回到仓库首页。
func (s *Server) updateRepoAbout(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	repoID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.dashboardWithError(w, r, cu, "仓库不存在", http.StatusNotFound)
		return
	}
	repo, err := s.st.RepoByID(r.Context(), repoID)
	if err != nil || repo.OwnerID != cu.User.ID {
		s.dashboardWithError(w, r, cu, "仓库不存在", http.StatusNotFound)
		return
	}

	description := truncateRunes(strings.TrimSpace(r.PostFormValue("description")), 350)
	website := truncateRunes(normalizeWebsite(r.PostFormValue("website")), 200)

	if _, err := s.st.UpdateRepoAbout(r.Context(), cu.User.ID, repoID, description, website); err != nil {
		slog.Error("update repo about", "err", err)
		s.dashboardWithError(w, r, cu, "保存仓库信息失败", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, repoBase(repo.OwnerUsername, repo.Name), http.StatusSeeOther)
}

// renameRepo 修改仓库名；磁盘上的裸仓库按 ID 存放，改名不需要移动文件。
func (s *Server) renameRepo(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	repoID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.dashboardWithError(w, r, cu, "仓库不存在", http.StatusNotFound)
		return
	}
	repo, err := s.st.RepoByID(r.Context(), repoID)
	if err != nil || repo.OwnerID != cu.User.ID {
		s.dashboardWithError(w, r, cu, "仓库不存在", http.StatusNotFound)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	if !repoNamePattern.MatchString(name) {
		s.dashboardWithError(w, r, cu, "仓库名只能包含小写字母、数字、点、下划线和连字符，且以字母或数字开头", http.StatusBadRequest)
		return
	}
	if name == repo.Name {
		http.Redirect(w, r, "/dashboard#repos", http.StatusSeeOther)
		return
	}

	if ok, err := s.st.RenameRepo(r.Context(), cu.User.ID, repoID, name); err != nil || !ok {
		slog.Error("rename repo", "err", err, "repo_id", repoID)
		s.dashboardWithError(w, r, cu, "仓库名已存在或修改失败", http.StatusConflict)
		return
	}
	// 页面内提交时由前端刷新当前页面（刷新会保留滚动位置），避免跳转锚点导致视口跳动。
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/dashboard#repos", http.StatusSeeOther)
}

// deleteRepo 删除仓库记录（分享与访客记录随外键级联删除）以及磁盘上的裸仓库。
func (s *Server) deleteRepo(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	repoID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.dashboardWithError(w, r, cu, "仓库不存在", http.StatusNotFound)
		return
	}
	repo, err := s.st.RepoByID(r.Context(), repoID)
	if err != nil || repo.OwnerID != cu.User.ID {
		s.dashboardWithError(w, r, cu, "仓库不存在", http.StatusNotFound)
		return
	}

	if err := s.st.DeleteRepo(r.Context(), repo.ID); err != nil {
		slog.Error("delete repo row", "err", err, "repo_id", repo.ID)
		s.dashboardWithError(w, r, cu, "删除仓库失败，请稍后重试", http.StatusInternalServerError)
		return
	}
	// 数据库记录已删除，磁盘清理失败只记录日志，避免向用户返回误导性错误。
	if err := s.git.Delete(repo.OwnerID, repo.ID); err != nil {
		slog.Error("delete bare repo", "err", err, "repo_id", repo.ID)
	}
	http.Redirect(w, r, "/dashboard#repos", http.StatusSeeOther)
}

// normalizeWebsite 去掉首尾空白；缺少协议时补 https://，方便直接输入域名。
func normalizeWebsite(raw string) string {
	website := strings.TrimSpace(raw)
	if website == "" {
		return ""
	}
	if !strings.Contains(website, "://") {
		website = "https://" + website
	}
	return website
}

// truncateRunes 按字符数截断，避免超长输入写入数据库。
func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	s.rn.render(w, http.StatusNotFound, "notfound", s.newPage(r, "页面不存在"))
}

// requireUser 返回当前登录用户；未登录时重定向到登录页并返回 nil。
func (s *Server) requireUser(w http.ResponseWriter, r *http.Request) *currentUser {
	cu := currentUserFrom(r.Context())
	if cu == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return nil
	}
	return cu
}

// checkCSRF 以常量时间比较表单中的 csrf 字段与会话中的 CSRF Token。
func (s *Server) checkCSRF(r *http.Request) bool {
	cu := currentUserFrom(r.Context())
	if cu == nil {
		return false
	}
	if err := r.ParseForm(); err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(
		[]byte(r.PostFormValue("csrf")),
		[]byte(cu.Session.CSRF),
	) == 1
}

func (s *Server) pageWithError(r *http.Request, title, msg string) pageData {
	d := s.newPage(r, title)
	d.Err = msg
	return d
}

func (s *Server) dashboardWithError(w http.ResponseWriter, r *http.Request, cu *currentUser, msg string, status int) {
	s.renderDashboard(w, r, cu, status, msg, "", false)
}

func (s *Server) renderDashboard(w http.ResponseWriter, r *http.Request, cu *currentUser, status int, errMsg, newShare string, shareReused bool) {
	repos, err := s.st.ListRepos(r.Context(), cu.User.ID)
	if err != nil {
		slog.Error("list repos", "err", err)
	}
	shares, err := s.st.ListSharesByOwner(r.Context(), cu.User.ID)
	if err != nil {
		slog.Error("list shares", "err", err)
	}
	ascending := r.URL.Query().Get("visits") == "asc"
	visits, err := s.st.ListVisitsByOwner(r.Context(), cu.User.ID, 100, ascending)
	if err != nil {
		slog.Error("list visits", "err", err)
	}
	d := dashboardData{
		pageData:    s.pageWithError(r, "控制台", errMsg),
		Repos:       repos,
		Shares:      s.shareRows(shares),
		NewShare:    newShare,
		ShareReused: shareReused,
		Today:       time.Now().Format("2006-01-02"),
		Visits:      s.visitRows(visits),
		VisitsAsc:   ascending,
	}
	if ascending {
		d.VisitToggleURL = "/dashboard?visits=desc#visits"
		d.VisitRefreshURL = "/dashboard?visits=asc#visits"
	} else {
		d.VisitToggleURL = "/dashboard?visits=asc#visits"
		d.VisitRefreshURL = "/dashboard#visits"
	}
	s.rn.render(w, status, "dashboard", d)
}

func (s *Server) allocateUsername(ctx context.Context, email string) (string, error) {
	return s.allocateUsernameBase(ctx, normalizeUsername(email))
}

// allocateUsernameBase 清洗候选用户名，必要时追加数字后缀，直到找到未被占用的名字。
func (s *Server) allocateUsernameBase(ctx context.Context, base string) (string, error) {
	base = sanitizeUsername(base)
	for i := 0; i < 50; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", base, i+1)
		}
		taken, err := s.st.UsernameTaken(ctx, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	return "", errors.New("cannot allocate username")
}

func normalizeUsername(email string) string {
	base := email
	if i := strings.Index(base, "@"); i >= 0 {
		base = base[:i]
	}
	return sanitizeUsername(base)
}

// sanitizeUsername 把任意字符串规整为合法用户名：仅保留小写字母与数字，点/下划线/连字符统一为连字符。
func sanitizeUsername(base string) string {
	base = strings.ToLower(base)
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.', r == '_', r == '-':
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "user"
	}
	if len(out) > 24 {
		out = out[:24]
	}
	return out
}

// validEmail 校验邮箱格式，并拒绝包含空白字符或超长地址。
func validEmail(email string) bool {
	if len(email) > 254 || strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}
