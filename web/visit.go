package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"sharerepo/internal/geoip"
	"sharerepo/internal/store"
)

const (
	visitCookieName = "sr_visit"
	// visitIdleTTL 是一次访客会话的闲置有效期，页面每次打开或上报都会续期。
	visitIdleTTL = 30 * time.Minute
	// visitCountGap 是判定新一次浏览的最小间隔：同一 IP 在该间隔内的重复访问只计一次，
	// 间隔超过后才算作新的一次浏览。
	visitCountGap = 3 * time.Minute
	// maxVisitDelta 单次上报允许的最大活跃时长，防止异常数据把停留时间撑大。
	maxVisitDelta = 30 * time.Minute
	maxUserAgent  = 300
)

// beginVisit 为分享访问者创建或复用访客会话：同一浏览器在有效期内连续浏览同一个分享时复用同一条记录；
// 拿不到有效 Cookie 时，同一 IP 在统计窗口内重复打开同一分享也视为同一次访问。
func (s *Server) beginVisit(w http.ResponseWriter, r *http.Request, repo *store.Repo, share *store.Share) bool {
	now := time.Now()
	if id, shareID, ok := s.visitCookieValue(r); ok && shareID == share.ID {
		if err := s.st.TouchVisit(r.Context(), id, now, visitCountGap); err == nil {
			s.setVisitCookie(w, repo, id, shareID, now)
			return true
		}
	}

	ip := s.clientIP(r)
	if id, err := s.st.RecentVisitByIP(r.Context(), share.ID, ip, now.Add(-visitCountGap)); err != nil {
		slog.Warn("find recent visit", "err", err)
	} else if id != "" {
		if err := s.st.TouchVisit(r.Context(), id, now, visitCountGap); err == nil {
			s.setVisitCookie(w, repo, id, share.ID, now)
			return true
		}
	}

	id, err := randomToken()
	if err != nil {
		slog.Error("generate visit id", "err", err)
		return false
	}
	province := geoip.Lookup(ip)
	ua := truncateText(r.UserAgent(), maxUserAgent)
	if err := s.st.CreateVisit(r.Context(), id, share.ID, repo.ID, ip, province, ua, now); err != nil {
		slog.Error("create visit", "err", err)
		return false
	}
	s.setVisitCookie(w, repo, id, share.ID, now)
	return true
}

// rebindVisitShare 把当前浏览器已创建的访客记录改挂到刚解锁的分享。
// 带 #密码 的链接可能先落在同仓库的无密码分享上，解锁后需要修正归属，
// 否则控制台会把它显示成另一条无密码链接。
func (s *Server) rebindVisitShare(w http.ResponseWriter, r *http.Request, repo *store.Repo, share *store.Share) {
	visitID, oldShareID, ok := s.visitCookieValue(r)
	if !ok || oldShareID == share.ID {
		return
	}
	moved, err := s.st.MoveVisitShare(r.Context(), visitID, oldShareID, share.ID, repo.OwnerID)
	if err != nil {
		slog.Warn("move visit share", "err", err)
		return
	}
	if moved {
		s.setVisitCookie(w, repo, visitID, share.ID, time.Now())
	}
}

// setVisitCookie 写入访客会话 Cookie，Path 限定在仓库路径下，随页面浏览续期。
func (s *Server) setVisitCookie(w http.ResponseWriter, repo *store.Repo, visitID, shareID string, now time.Time) {
	expires := now.Add(visitIdleTTL)
	http.SetCookie(w, &http.Cookie{
		Name:     visitCookieName,
		Value:    signVisitCookie(s.cfg.Secret, visitID, shareID, expires.Unix()),
		Path:     repoBase(repo.OwnerUsername, repo.Name),
		HttpOnly: true,
		Secure:   s.cfg.SessionSecure,
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   int(visitIdleTTL.Seconds()),
	})
}

// visitCookieValue 校验访客 Cookie 的签名与过期时间，返回访客 ID 与分享 ID。
func (s *Server) visitCookieValue(r *http.Request) (visitID, shareID string, ok bool) {
	cookie, err := r.Cookie(visitCookieName)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(cookie.Value, "|")
	if len(parts) != 4 {
		return "", "", false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return "", "", false
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.Secret))
	mac.Write([]byte(parts[0] + "|" + parts[1] + "|" + parts[2]))
	expected := hex.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(parts[3]), []byte(expected)) != 1 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func signVisitCookie(secret, visitID, shareID string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(visitID + "|" + shareID + "|" + strconv.FormatInt(exp, 10)))
	return visitID + "|" + shareID + "|" + strconv.FormatInt(exp, 10) + "|" + hex.EncodeToString(mac.Sum(nil))
}

// visitPing 接收前端上报的当前页面活跃时长，并累积到对应访客记录。
func (s *Server) visitPing(w http.ResponseWriter, r *http.Request) {
	repo, shares, err := s.repoContext(r.Context(), r)
	if repo == nil || err != nil || len(shares) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	visitID, shareID, ok := s.visitCookieValue(r)
	if !ok || !hasShare(shares, shareID) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	var payload struct {
		DeltaMS int64 `json:"delta_ms"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&payload); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	delta := payload.DeltaMS
	if delta < 0 {
		delta = 0
	}
	if limit := int64(maxVisitDelta / time.Millisecond); delta > limit {
		delta = limit
	}

	now := time.Now()
	if err := s.st.AddVisitDuration(r.Context(), visitID, delta, now); err != nil {
		slog.Warn("add visit duration", "err", err)
	}
	s.setVisitCookie(w, repo, visitID, shareID, now)
	w.WriteHeader(http.StatusNoContent)
}

// clientIP 返回访客 IP：位于反向代理之后时优先读取代理写入的转发头。
// Caddy 会把直连客户端 IP 追加到 X-Forwarded-For 末尾，取最后一项可避免客户端伪造。
func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			last := strings.TrimSpace(parts[len(parts)-1])
			if ip := net.ParseIP(last); ip != nil {
				return ip.String()
			}
		}
		if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); xr != "" {
			if ip := net.ParseIP(xr); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// visitRow 是控制台访客列表中的一行，时间与时长已格式化为可读文本。
// ShareLink 是访客实际打开的分享链接，同一仓库的多条分享据此区分。
type visitRow struct {
	ID            string
	When          string
	Duration      string
	IP            string
	Province      string
	RepoName      string
	ShareLink     string
	PageViews     int64
	UserAgent     string
	UserAgentFull string
}

func (s *Server) visitRows(visits []store.Visit) []visitRow {
	rows := make([]visitRow, 0, len(visits))
	for _, v := range visits {
		rows = append(rows, visitRow{
			ID:            v.ID,
			When:          v.StartedAt.Format("2006-01-02 15:04:05"),
			Duration:      formatVisitDuration(v.DurationMS),
			IP:            v.IP,
			Province:      v.Province,
			RepoName:      v.RepoName,
			ShareLink:     s.visitShareLink(v),
			PageViews:     v.PageViews,
			UserAgent:     describeUserAgent(v.UserAgent),
			UserAgentFull: v.UserAgent,
		})
	}
	return rows
}

// deleteVisit 删除一条访客记录；控制台通过 fetch 局部刷新，普通提交则跳回访客列表。
func (s *Server) deleteVisit(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	if _, err := s.st.DeleteVisit(r.Context(), cu.User.ID, r.PathValue("id")); err != nil {
		slog.Error("delete visit", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/dashboard#visits", http.StatusSeeOther)
}

// describeUserAgent 把完整 UA 精简为「浏览器 · 系统」，识别不了的保留原始文本。
func describeUserAgent(ua string) string {
	if ua == "" {
		return "未知"
	}
	browser := ""
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "OPR/"), strings.Contains(ua, "Opera"):
		browser = "Opera"
	case strings.Contains(ua, "Firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "Chrome/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	case strings.Contains(ua, "curl/"):
		browser = "curl"
	case strings.Contains(ua, "Wget/"):
		browser = "Wget"
	case strings.Contains(ua, "PostmanRuntime/"):
		browser = "Postman"
	}
	osName := ""
	switch {
	case strings.Contains(ua, "Windows"):
		osName = "Windows"
	case strings.Contains(ua, "Android"):
		osName = "Android"
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"), strings.Contains(ua, "CPU OS"):
		osName = "iOS"
	case strings.Contains(ua, "Mac OS X"), strings.Contains(ua, "Macintosh"):
		osName = "macOS"
	case strings.Contains(ua, "Linux"):
		osName = "Linux"
	}

	parts := make([]string, 0, 2)
	if browser != "" {
		parts = append(parts, browser)
	}
	if osName != "" {
		parts = append(parts, osName)
	}
	if len(parts) == 0 {
		return truncateText(ua, 100)
	}
	return strings.Join(parts, " · ")
}

// visitShareLink 拼出访客对应的分享链接：带密码的分享会附加 #密码 片段。
func (s *Server) visitShareLink(v store.Visit) string {
	link := s.shareLink(v.OwnerName, v.RepoName)
	if v.Password.Valid {
		link += "#" + url.PathEscape(v.Password.String)
	}
	return link
}

// formatVisitDuration 把毫秒时长转换为「N 秒 / N 分 N 秒 / N 小时 N 分」。
func formatVisitDuration(ms int64) string {
	if ms < 1000 {
		return "不足 1 秒"
	}
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + " 秒"
	case d < time.Hour:
		return fmt.Sprintf("%d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%d 小时 %d 分", int(d.Hours()), int(d.Minutes())%60)
	}
}

// truncateText 按字符截断过长文本，超长时追加省略号。
func truncateText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

func randomToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
