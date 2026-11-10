package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"sharerepo/internal/auth"
	"sharerepo/internal/store"
)

const shareCookieName = "oh_share"

type shareGateData struct {
	pageData
	ShareID string
	TreeURL string
}

type shareRow struct {
	ID        string
	RepoName  string
	Link      string
	Status    string
	Expires   string
	Views     int64
	CanRevoke bool
}

// shareGate 处理分享入口：分享无效时展示失效页，需要密码且未解锁时渲染密码输入页，否则跳转到文件树。
func (s *Server) shareGate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	share, err := s.st.ShareByID(r.Context(), id)
	if err != nil || !shareActive(share) {
		s.shareGone(w, r)
		return
	}
	if !share.PasswordHash.Valid || s.shareCookieValid(r, share) {
		http.Redirect(w, r, shareTreeURL(share.ID, share.DefaultBranch), http.StatusSeeOther)
		return
	}

	d := shareGateData{
		pageData: s.newPage(r, "受保护的分享"),
		ShareID:  share.ID,
		TreeURL:  shareTreeURL(share.ID, share.DefaultBranch),
	}
	s.rn.render(w, http.StatusOK, "gate", d)
}

// shareUnlock 校验分享密码，成功后写入解锁 Cookie；fetch 请求返回 JSON，普通表单提交则重定向。
func (s *Server) shareUnlock(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	wantsJSON := r.Header.Get("X-Requested-With") == "fetch"

	share, err := s.st.ShareByID(r.Context(), id)
	if err != nil || !shareActive(share) {
		if wantsJSON {
			writeUnlockJSON(w, http.StatusNotFound, "分享不存在或已失效")
		} else {
			s.shareGone(w, r)
		}
		return
	}

	if !share.PasswordHash.Valid {
		if wantsJSON {
			writeUnlockJSON(w, http.StatusOK, "")
		} else {
			http.Redirect(w, r, shareTreeURL(share.ID, share.DefaultBranch), http.StatusSeeOther)
		}
		return
	}

	if err := r.ParseForm(); err != nil {
		writeUnlockJSON(w, http.StatusBadRequest, "请求格式不正确")
		return
	}
	password := r.PostFormValue("password")

	if !auth.VerifyPassword(share.PasswordHash.String, password) {
		if wantsJSON {
			writeUnlockJSON(w, http.StatusUnauthorized, "密码不正确")
			return
		}
		d := shareGateData{
			pageData: s.pageWithError(r, "受保护的分享", "密码不正确"),
			ShareID:  share.ID,
			TreeURL:  shareTreeURL(share.ID, share.DefaultBranch),
		}
		s.rn.render(w, http.StatusUnauthorized, "gate", d)
		return
	}

	s.setShareCookie(w, share)
	if wantsJSON {
		writeUnlockJSON(w, http.StatusOK, "")
		return
	}
	http.Redirect(w, r, shareTreeURL(share.ID, share.DefaultBranch), http.StatusSeeOther)
}

func (s *Server) shareTree(w http.ResponseWriter, r *http.Request) {
	v, ok := s.shareView(w, r)
	if !ok {
		return
	}
	s.renderTree(w, r, v, false)
}

func (s *Server) shareRaw(w http.ResponseWriter, r *http.Request) {
	v, ok := s.shareView(w, r)
	if !ok {
		return
	}
	s.renderRaw(w, r, v)
}

func (s *Server) shareCommits(w http.ResponseWriter, r *http.Request) {
	v, ok := s.shareView(w, r)
	if !ok {
		return
	}
	s.renderCommits(w, r, v)
}

func (s *Server) shareCommit(w http.ResponseWriter, r *http.Request) {
	v, ok := s.shareView(w, r)
	if !ok {
		return
	}
	s.renderCommit(w, r, v)
}

// shareView 是分享阅读页的统一入口：校验分享状态与解锁 Cookie，并构造只读视图。
func (s *Server) shareView(w http.ResponseWriter, r *http.Request) (*viewer, bool) {
	id := r.PathValue("id")
	share, err := s.st.ShareByID(r.Context(), id)
	if err != nil || !shareActive(share) {
		s.shareGone(w, r)
		return nil, false
	}
	if share.PasswordHash.Valid && !s.shareCookieValid(r, share) {
		http.Redirect(w, r, "/s/"+url.PathEscape(id), http.StatusSeeOther)
		return nil, false
	}

	repo, err := s.st.RepoByID(r.Context(), share.RepoID)
	if err != nil {
		s.shareGone(w, r)
		return nil, false
	}
	if err := s.st.TouchShareView(r.Context(), id); err != nil {
		slog.Warn("touch share view", "err", err)
	}

	repoPath := s.git.Path(repo.OwnerID, repo.ID)
	view := &repoView{
		BasePath:      "/s/" + url.PathEscape(id),
		RepoPath:      repoPath,
		DefaultBranch: s.effectiveBranch(repoPath, repo.DefaultBranch),
	}
	return &viewer{Repo: repo, View: view}, true
}

// createShare 为当前用户的仓库创建分享，可选密码与有效期；密码既存 argon2 哈希用于校验，也存可解密副本用于展示。
func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	repoID, err := strconv.ParseInt(r.PostFormValue("repo_id"), 10, 64)
	if err != nil {
		s.renderDashboard(w, r, cu, http.StatusBadRequest, "请选择一个仓库", "")
		return
	}
	repo, err := s.st.RepoByID(r.Context(), repoID)
	if err != nil || repo.OwnerID != cu.User.ID {
		s.renderDashboard(w, r, cu, http.StatusNotFound, "仓库不存在", "")
		return
	}

	password := strings.TrimSpace(r.PostFormValue("password"))
	if password != "" && (len([]rune(password)) < 4 || len([]rune(password)) > 64) {
		s.renderDashboard(w, r, cu, http.StatusBadRequest, "密码长度需在 4 到 64 个字符之间", "")
		return
	}

	days, err := strconv.Atoi(r.PostFormValue("days"))
	if err != nil {
		days = 0
	}
	switch days {
	case 0, 7, 30, 60, 90:
	default:
		s.renderDashboard(w, r, cu, http.StatusBadRequest, "有效期只能选择预设值", "")
		return
	}
	var expiresAt *time.Time
	if days > 0 {
		t := time.Now().Add(time.Duration(days) * 24 * time.Hour)
		expiresAt = &t
	}

	var hash, encrypted string
	if password != "" {
		hash, err = auth.HashPassword(password)
		if err != nil {
			slog.Error("hash share password", "err", err)
			s.renderDashboard(w, r, cu, http.StatusInternalServerError, "创建分享失败", "")
			return
		}
		encrypted, err = auth.EncryptSecret(s.cfg.Secret, password)
		if err != nil {
			slog.Error("encrypt share password", "err", err)
			s.renderDashboard(w, r, cu, http.StatusInternalServerError, "创建分享失败", "")
			return
		}
	}

	share, err := s.insertShare(r.Context(), repo.ID, hash, encrypted, expiresAt)
	if err != nil {
		slog.Error("create share", "err", err)
		s.renderDashboard(w, r, cu, http.StatusInternalServerError, "创建分享失败", "")
		return
	}

	link := s.shareLink(share.ID)
	full := link
	if password != "" {
		full += "#p=" + url.PathEscape(password)
	}
	s.renderDashboard(w, r, cu, http.StatusOK, "", full)
}

func (s *Server) revokeShare(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	if _, err := s.st.RevokeShare(r.Context(), cu.User.ID, r.PathValue("id")); err != nil {
		slog.Error("revoke share", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// insertShare 生成随机分享 ID 并写入数据库，ID 冲突（UNIQUE）时重新生成。
func (s *Server) insertShare(ctx context.Context, repoID int64, passwordHash, passwordEnc string, expiresAt *time.Time) (*store.Share, error) {
	for i := 0; i < 4; i++ {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return nil, err
		}
		id := base64.RawURLEncoding.EncodeToString(buf)
		share, err := s.st.CreateShare(ctx, id, repoID, passwordHash, passwordEnc, expiresAt)
		if err == nil {
			return share, nil
		}
		if !strings.Contains(err.Error(), "UNIQUE") {
			return nil, err
		}
	}
	return nil, errors.New("cannot allocate share id")
}

// setShareCookie 写入分享解锁 Cookie，有效期取 12 小时与分享剩余时间的较小值。
func (s *Server) setShareCookie(w http.ResponseWriter, share *store.Share) {
	ttl := 12 * time.Hour
	if share.ExpiresAt != nil {
		if remaining := time.Until(*share.ExpiresAt); remaining < ttl {
			ttl = remaining
		}
	}
	if ttl <= 0 {
		ttl = time.Minute
	}
	expires := time.Now().Add(ttl)
	http.SetCookie(w, &http.Cookie{
		Name:     shareCookieName,
		Value:    signShareCookie(s.cfg.Secret, share.ID, expires.Unix()),
		Path:     "/s/" + share.ID,
		HttpOnly: true,
		Secure:   s.cfg.SessionSecure,
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   int(ttl.Seconds()),
	})
}

// shareCookieValid 校验解锁 Cookie 的签名与过期时间，防止伪造或篡改。
func (s *Server) shareCookieValid(r *http.Request, share *store.Share) bool {
	cookie, err := r.Cookie(shareCookieName)
	if err != nil {
		return false
	}
	dot := strings.LastIndexByte(cookie.Value, '.')
	if dot < 0 {
		return false
	}
	exp, err := strconv.ParseInt(cookie.Value[:dot], 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return false
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.Secret))
	mac.Write([]byte(share.ID + "|" + cookie.Value[:dot]))
	expected := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(cookie.Value[dot+1:]), []byte(expected)) == 1
}

// signShareCookie 用服务端密钥对「分享 ID + 过期时间」做 HMAC-SHA256 签名。
func signShareCookie(secret, shareID string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(shareID + "|" + strconv.FormatInt(exp, 10)))
	return strconv.FormatInt(exp, 10) + "." + hex.EncodeToString(mac.Sum(nil))
}

// shareActive 判断分享是否仍可访问：未被撤销且未过期。
func shareActive(share *store.Share) bool {
	if share.RevokedAt != nil {
		return false
	}
	return share.ExpiresAt == nil || time.Now().Before(*share.ExpiresAt)
}

func shareTreeURL(id, branch string) string {
	return "/s/" + url.PathEscape(id) + "/tree/" + url.PathEscape(branch)
}

func (s *Server) shareLink(id string) string {
	return s.cfg.BaseURL + "/s/" + url.PathEscape(id)
}

// shareRows 把分享记录转换为控制台列表行，并拼出带密码的完整链接。
func (s *Server) shareRows(shares []store.Share) []shareRow {
	now := time.Now()
	rows := make([]shareRow, 0, len(shares))
	for _, sh := range shares {
		status := "有效"
		if sh.RevokedAt != nil {
			status = "已撤销"
		} else if sh.ExpiresAt != nil && now.After(*sh.ExpiresAt) {
			status = "已过期"
		}
		expires := "永久"
		if sh.ExpiresAt != nil {
			expires = sh.ExpiresAt.Format("2006-01-02")
		}
		row := shareRow{
			ID:        sh.ID,
			RepoName:  sh.RepoName,
			Link:      s.shareLink(sh.ID),
			Status:    status,
			Expires:   expires,
			Views:     sh.ViewCount,
			CanRevoke: status == "有效",
		}
		if sh.PasswordEnc.Valid {
			password, err := auth.DecryptSecret(s.cfg.Secret, sh.PasswordEnc.String)
			if err != nil {
				slog.Warn("decrypt share password", "share", sh.ID, "err", err)
			} else if password != "" {
				row.Link += "#p=" + url.PathEscape(password)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func (s *Server) shareGone(w http.ResponseWriter, r *http.Request) {
	d := s.pageWithError(r, "分享不可用", "分享不存在、已过期或已撤销")
	s.rn.render(w, http.StatusNotFound, "notfound", d)
}

func writeUnlockJSON(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if message == "" {
		fmt.Fprint(w, `{"ok":true}`)
		return
	}
	fmt.Fprintf(w, `{"ok":false,"error":%q}`, message)
}
