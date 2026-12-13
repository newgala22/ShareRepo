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

	"sharerepo/internal/store"
)

const shareCookieName = "sr_share"

// errShareInactive 表示分享已撤销或已过期，用来和「仓库从未分享」区分开。
var errShareInactive = errors.New("share inactive")

type shareGateData struct {
	pageData
	// ShareURL 是分享地址（/用户名/仓库名），用于拼接解锁表单与跳转地址。
	ShareURL string
	TreeURL  string
}

type shareRow struct {
	ID           string
	RepoName     string
	Link         string
	Status       string
	Start        string
	Expires      string
	ExpiresValue string
	Days         int
	HasExpiry    bool
	Views        int64
	CanRevoke    bool
	CanRestore   bool
}

// repoBase 返回仓库页面的路径，形如 /owner/repo，与 GitHub 的仓库地址一致。
func repoBase(owner, name string) string {
	return "/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// repoUnlock 校验分享密码，成功后写入解锁 Cookie；fetch 请求返回 JSON，普通表单提交则重定向。
// 同一个仓库可能有多条分享，密码与哪一条匹配就解锁哪一条。
func (s *Server) repoUnlock(w http.ResponseWriter, r *http.Request) {
	wantsJSON := r.Header.Get("X-Requested-With") == "fetch"

	repo, shares, err := s.repoContext(r.Context(), r)
	if repo == nil || err != nil || len(shares) == 0 {
		if wantsJSON {
			writeUnlockJSON(w, http.StatusNotFound, "分享不存在或已失效")
		} else {
			s.shareGone(w, r)
		}
		return
	}
	base := repoBase(repo.OwnerUsername, repo.Name)

	if err := r.ParseForm(); err != nil {
		writeUnlockJSON(w, http.StatusBadRequest, "请求格式不正确")
		return
	}
	password := r.PostFormValue("password")

	share := matchShare(shares, password)
	if share == nil {
		if wantsJSON {
			writeUnlockJSON(w, http.StatusUnauthorized, "密码不正确")
			return
		}
		d := shareGateData{
			pageData: s.pageWithError(r, "受保护的分享", "密码不正确"),
			ShareURL: base,
			TreeURL:  base + "/tree/" + url.PathEscape(shares[0].DefaultBranch),
		}
		s.rn.render(w, http.StatusUnauthorized, "gate", d)
		return
	}

	s.setShareCookie(w, repo, share)
	// 如果访问者此前已被计入同仓库的无密码分享，解锁后把这条访客记录改挂到当前分享。
	s.rebindVisitShare(w, r, repo, share)
	treeURL := base + "/tree/" + url.PathEscape(share.DefaultBranch)
	if wantsJSON {
		writeUnlockJSON(w, http.StatusOK, "")
		return
	}
	http.Redirect(w, r, treeURL, http.StatusSeeOther)
}

// createShare 为当前用户的仓库创建分享，可选密码与有效期；访问密码以明文存储，用于校验与展示。
// 同一个仓库可以有多条链接，靠访问密码区分；相同密码只会保留一条记录。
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
		s.renderDashboard(w, r, cu, http.StatusBadRequest, "请选择一个仓库", "", false)
		return
	}
	repo, err := s.st.RepoByID(r.Context(), repoID)
	if err != nil || repo.OwnerID != cu.User.ID {
		s.renderDashboard(w, r, cu, http.StatusNotFound, "仓库不存在", "", false)
		return
	}

	password := strings.TrimSpace(r.PostFormValue("password"))
	if len([]rune(password)) > 64 {
		s.renderDashboard(w, r, cu, http.StatusBadRequest, "访问密码不能超过 64 个字符", "", false)
		return
	}

	daysValue := r.PostFormValue("days")
	var days int
	if daysValue == "custom" {
		days, err = strconv.Atoi(strings.TrimSpace(r.PostFormValue("custom_days")))
		if err != nil || days < 1 || days > 3650 {
			s.renderDashboard(w, r, cu, http.StatusBadRequest, "自定义有效期需在 1 到 3650 天之间", "", false)
			return
		}
	} else {
		days, err = strconv.Atoi(daysValue)
		if err != nil {
			days = 0
		}
		switch days {
		case 0, 7, 30, 60, 90:
		default:
			s.renderDashboard(w, r, cu, http.StatusBadRequest, "有效期只能选择预设值", "", false)
			return
		}
	}
	var expiresAt *time.Time
	if days > 0 {
		t := time.Now().Add(time.Duration(days) * 24 * time.Hour)
		expiresAt = &t
	}

	reused, err := s.saveShare(r.Context(), repo.ID, password, expiresAt)
	if err != nil {
		slog.Error("create share", "err", err)
		s.renderDashboard(w, r, cu, http.StatusInternalServerError, "创建分享失败", "", false)
		return
	}

	full := s.shareLink(repo.OwnerUsername, repo.Name)
	if password != "" {
		full += "#" + url.PathEscape(password)
	}
	s.renderDashboard(w, r, cu, http.StatusOK, "", full, reused)
}

// saveShare 写入分享设置：同一个仓库中相同密码只保留一条记录，
// 命中已有链接时更新有效期并恢复有效，避免产生多个相同链接。
// 返回值 reused 表示复用了已有链接，调用方据此提示「链接已存在」。
func (s *Server) saveShare(ctx context.Context, repoID int64, password string, expiresAt *time.Time) (reused bool, err error) {
	shares, err := s.st.ListSharesByRepo(ctx, repoID)
	if err != nil {
		return false, err
	}

	var keep *store.Share
	var drops []string
	for i := range shares {
		share := &shares[i]
		if !shareMatchesPassword(share, password) {
			continue
		}
		if keep == nil {
			keep = share
			continue
		}
		drops = append(drops, share.ID)
	}
	if keep == nil {
		_, err = s.insertShare(ctx, repoID, password, expiresAt)
		return false, err
	}
	if err := s.st.UpdateShare(ctx, keep.ID, password, expiresAt); err != nil {
		return true, err
	}
	return true, s.st.MergeShares(ctx, keep.ID, drops)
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
	// 控制台的撤销请求改为局部更新，不再重定向整页刷新。
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// restoreShare 恢复已撤销的分享链接，使其重新可按原密码和有效期访问。
func (s *Server) restoreShare(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	if _, err := s.st.RestoreShare(r.Context(), cu.User.ID, r.PathValue("id")); err != nil {
		slog.Error("restore share", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// updateShareExpiry 按用户在日历中选择的日期更新截止时间，到期时刻取当天 23:59:59，
// 避免选中的日期刚过零点就失效。
func (s *Server) updateShareExpiry(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	day, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(r.PostFormValue("expires")), time.Local)
	if err != nil {
		http.Error(w, "invalid expiry date", http.StatusBadRequest)
		return
	}
	expiresAt := time.Date(day.Year(), day.Month(), day.Day(), 23, 59, 59, 0, time.Local)
	if _, err := s.st.SetShareExpiry(r.Context(), cu.User.ID, r.PathValue("id"), expiresAt); err != nil {
		slog.Error("update share expiry", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// deleteShare 永久删除分享链接及其访客记录，删除后无法恢复。
func (s *Server) deleteShare(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	if _, err := s.st.DeleteShare(r.Context(), cu.User.ID, r.PathValue("id")); err != nil {
		slog.Error("delete share", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// insertShare 生成随机分享 ID 并写入数据库，ID 冲突（UNIQUE）时重新生成。
func (s *Server) insertShare(ctx context.Context, repoID int64, password string, expiresAt *time.Time) (*store.Share, error) {
	for i := 0; i < 4; i++ {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return nil, err
		}
		id := base64.RawURLEncoding.EncodeToString(buf)
		share, err := s.st.CreateShare(ctx, id, repoID, password, expiresAt)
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
func (s *Server) setShareCookie(w http.ResponseWriter, repo *store.Repo, share *store.Share) {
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
		Path:     repoBase(repo.OwnerUsername, repo.Name),
		HttpOnly: true,
		Secure:   s.cfg.SessionSecure,
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   int(ttl.Seconds()),
	})
}

// shareCookieID 校验解锁 Cookie 的签名与过期时间，返回访问者解锁的分享 ID。
// 同一个仓库可能有多条分享，Cookie 必须记录具体分享，才能区分访问统计与失效状态。
func (s *Server) shareCookieID(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(shareCookieName)
	if err != nil {
		return "", false
	}
	parts := strings.Split(cookie.Value, "|")
	if len(parts) != 3 {
		return "", false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return "", false
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.Secret))
	mac.Write([]byte(parts[0] + "|" + parts[1]))
	expected := hex.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(parts[2]), []byte(expected)) != 1 {
		return "", false
	}
	return parts[0], true
}

// signShareCookie 用服务端密钥对「分享 ID + 过期时间」做 HMAC-SHA256 签名。
func signShareCookie(secret, shareID string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(shareID + "|" + strconv.FormatInt(exp, 10)))
	return shareID + "|" + strconv.FormatInt(exp, 10) + "|" + hex.EncodeToString(mac.Sum(nil))
}

// resolveShare 根据解锁 Cookie 找到访问者已解锁的分享；Cookie 无效或对应分享已失效时返回 nil。
func (s *Server) resolveShare(r *http.Request, shares []store.Share) *store.Share {
	id, ok := s.shareCookieID(r)
	if !ok {
		return nil
	}
	for i := range shares {
		if shares[i].ID == id {
			return &shares[i]
		}
	}
	return nil
}

// landingShare 返回访问者可以直接使用的分享：优先使用已解锁 Cookie 对应的分享，
// 其次是无需密码的分享；都没有时返回 nil，由调用方展示密码页。
func (s *Server) landingShare(r *http.Request, shares []store.Share) *store.Share {
	if share := s.resolveShare(r, shares); share != nil {
		return share
	}
	return passwordlessShare(shares)
}

// passwordlessShare 返回最新的无密码分享；多条无密码链接效果相同，取最近创建的一条。
func passwordlessShare(shares []store.Share) *store.Share {
	for i := range shares {
		if !shares[i].Password.Valid {
			return &shares[i]
		}
	}
	return nil
}

// repoIsPublic 判断仓库是否存在有效的无密码分享：未被撤销、未过期且无需密码即可访问。
func (s *Server) repoIsPublic(ctx context.Context, repoID int64) bool {
	shares, err := s.st.ListSharesByRepo(ctx, repoID)
	if err != nil {
		slog.Error("list shares", "repo_id", repoID, "err", err)
		return false
	}
	for i := range shares {
		if !shares[i].Password.Valid && shareActive(&shares[i]) {
			return true
		}
	}
	return false
}

// matchShare 在分享列表中按密码匹配，返回第一条命中的记录（列表按创建时间倒序）。
func matchShare(shares []store.Share, password string) *store.Share {
	for i := range shares {
		if shareMatchesPassword(&shares[i], password) {
			return &shares[i]
		}
	}
	return nil
}

// shareMatchesPassword 判断既有分享是否使用同一个访问密码；空密码对应无密码分享。
func shareMatchesPassword(share *store.Share, password string) bool {
	if password == "" {
		return !share.Password.Valid
	}
	return share.Password.Valid &&
		subtle.ConstantTimeCompare([]byte(share.Password.String), []byte(password)) == 1
}

// hasShare 判断分享 ID 是否在给定列表中，用于校验访客 Cookie 对应的分享是否仍有效。
func hasShare(shares []store.Share, id string) bool {
	for i := range shares {
		if shares[i].ID == id {
			return true
		}
	}
	return false
}

// shareActive 判断分享是否仍可访问：未被撤销且未过期。
func shareActive(share *store.Share) bool {
	if share.RevokedAt != nil {
		return false
	}
	return share.ExpiresAt == nil || time.Now().Before(*share.ExpiresAt)
}

// shareLink 返回分享的完整地址，形如 http://host/owner/repo。
func (s *Server) shareLink(owner, name string) string {
	return s.cfg.BaseURL + repoBase(owner, name)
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
		// 起始与截止日期分成两列展示，只有截止日期可点击修改，天数按自然日计算。
		start := sh.CreatedAt.Format("2006-01-02")
		expires := "永久"
		expiresValue := ""
		days := 0
		if sh.ExpiresAt != nil {
			begin := time.Date(sh.CreatedAt.Year(), sh.CreatedAt.Month(), sh.CreatedAt.Day(), 0, 0, 0, 0, time.UTC)
			end := time.Date(sh.ExpiresAt.Year(), sh.ExpiresAt.Month(), sh.ExpiresAt.Day(), 0, 0, 0, 0, time.UTC)
			days = int(end.Sub(begin).Hours() / 24)
			expiresValue = sh.ExpiresAt.Format("2006-01-02")
			expires = expiresValue
		}
		row := shareRow{
			ID:           sh.ID,
			RepoName:     sh.RepoName,
			Link:         s.shareLink(sh.OwnerName, sh.RepoName),
			Status:       status,
			Start:        start,
			Expires:      expires,
			ExpiresValue: expiresValue,
			Days:         days,
			HasExpiry:    sh.ExpiresAt != nil,
			Views:        sh.VisitCount,
			CanRevoke:    status == "有效",
			CanRestore:   status == "已撤销",
		}
		if sh.Password.Valid {
			row.Link += "#" + url.PathEscape(sh.Password.String)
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
