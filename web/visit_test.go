package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"sharerepo/internal/config"
)

func TestClientIPUsesLastForwardedEntry(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/gala/demo", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 114.114.114.114")

	s := &Server{cfg: config.Config{TrustProxy: true}}
	if got := s.clientIP(r); got != "114.114.114.114" {
		t.Fatalf("trusted client ip = %q, want 114.114.114.114", got)
	}

	s.cfg.TrustProxy = false
	if got := s.clientIP(r); got != "127.0.0.1" {
		t.Fatalf("direct client ip = %q, want 127.0.0.1", got)
	}
}

func visitCookieFrom(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == visitCookieName {
			return c
		}
	}
	return nil
}

func TestShareVisitTracking(t *testing.T) {
	f := newShareFixture(t, "")
	ctx := context.Background()

	// 所有者浏览自己的仓库不计入访客记录。
	rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil, f.session)
	if c := visitCookieFrom(rec); c != nil {
		t.Fatal("owner view should not create a visit cookie")
	}
	if visits, err := f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false); err != nil {
		t.Fatalf("list visits: %v", err)
	} else if len(visits) != 0 {
		t.Fatalf("owner visits = %d, want 0", len(visits))
	}

	// 匿名访问分享页会写入访客 Cookie 并创建一条记录。
	rec = doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil)
	cookie := visitCookieFrom(rec)
	if cookie == nil {
		t.Fatal("visit cookie missing")
	}
	if cookie.Path != "/gala/demo" {
		t.Fatalf("visit cookie path = %q, want /gala/demo", cookie.Path)
	}
	if !cookie.HttpOnly {
		t.Fatal("visit cookie should be HttpOnly")
	}

	// 上报停留时长。
	req := httptest.NewRequest(http.MethodPost, "/gala/demo/visit/ping",
		strings.NewReader(`{"delta_ms":5000}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	pingRec := httptest.NewRecorder()
	f.handler.ServeHTTP(pingRec, req)
	if pingRec.Code != http.StatusNoContent {
		t.Fatalf("ping status = %d, want 204", pingRec.Code)
	}
	if renewed := visitCookieFrom(pingRec); renewed == nil {
		t.Fatal("ping should renew the visit cookie")
	}

	visits, err := f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false)
	if err != nil {
		t.Fatalf("list visits: %v", err)
	}
	if len(visits) != 1 {
		t.Fatalf("visit count = %d, want 1", len(visits))
	}
	if visits[0].DurationMS != 5000 {
		t.Fatalf("duration = %d, want 5000", visits[0].DurationMS)
	}
	if visits[0].PageViews != 1 {
		t.Fatalf("page views = %d, want 1", visits[0].PageViews)
	}
	if visits[0].RepoName != "demo" {
		t.Fatalf("repo name = %q, want demo", visits[0].RepoName)
	}
	if visits[0].IP == "" || visits[0].Province == "" {
		t.Fatalf("ip/province = %q/%q", visits[0].IP, visits[0].Province)
	}

	// 同一访客在统计窗口内再次浏览时复用同一条记录，停留时间续期但浏览次数不累加。
	rec = doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil, cookie)
	if renewed := visitCookieFrom(rec); renewed == nil {
		t.Fatal("visit cookie should be renewed on page view")
	} else {
		cookie = renewed
	}
	visits, err = f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false)
	if err != nil {
		t.Fatalf("list visits: %v", err)
	}
	if len(visits) != 1 {
		t.Fatalf("visit count after reload = %d, want 1", len(visits))
	}
	if visits[0].PageViews != 1 {
		t.Fatalf("page views after reload = %d, want 1", visits[0].PageViews)
	}

	// 同一 IP 在统计窗口内换浏览器（没有访客 Cookie）打开同一分享，仍算同一次访问。
	rec = doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil)
	if visitCookieFrom(rec) == nil {
		t.Fatal("same-ip visit should still return a visit cookie")
	}
	visits, err = f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false)
	if err != nil {
		t.Fatalf("list visits: %v", err)
	}
	if len(visits) != 1 {
		t.Fatalf("visit count after same-ip reopen = %d, want 1", len(visits))
	}
	if visits[0].PageViews != 1 {
		t.Fatalf("page views after same-ip reopen = %d, want 1", visits[0].PageViews)
	}

	// 分享链接板块的访问次数与访客记录一致，窗口内重复打开不会增加。
	shares, err := f.st.ListSharesByRepo(ctx, f.repo.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}
	if len(shares) != 1 || shares[0].VisitCount != 1 {
		t.Fatalf("share visit count = %+v, want 1", shares)
	}

	// 伪造 Cookie 不会写入时长。
	req = httptest.NewRequest(http.MethodPost, "/gala/demo/visit/ping",
		strings.NewReader(`{"delta_ms":60000}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: visitCookieName, Value: "forged|value|1|00"})
	forgedRec := httptest.NewRecorder()
	f.handler.ServeHTTP(forgedRec, req)
	if visits, err = f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false); err != nil {
		t.Fatalf("list visits: %v", err)
	} else if visits[0].DurationMS != 5000 {
		t.Fatalf("forged ping changed duration to %d", visits[0].DurationMS)
	}
}

func TestVisitsTrackPerShareLink(t *testing.T) {
	f := newShareFixture(t, "")
	ctx := context.Background()

	second, err := f.st.CreateShare(ctx, "second-share", f.repo.ID, "pass2", nil)
	if err != nil {
		t.Fatalf("create second share: %v", err)
	}

	// 同一访客先打开无密码链接，再解锁并打开带密码链接，两条分享各产生一条访客记录。
	rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil)
	firstVisit := visitCookieFrom(rec)
	if firstVisit == nil {
		t.Fatal("first visit cookie missing")
	}

	rec = doRequest(t, f.handler, http.MethodPost, "/gala/demo/unlock",
		url.Values{"password": {"pass2"}})
	var unlock *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == shareCookieName {
			unlock = c
		}
	}
	if unlock == nil {
		t.Fatal("unlock cookie missing")
	}
	doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil, firstVisit, unlock)

	visits, err := f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false)
	if err != nil {
		t.Fatalf("list visits: %v", err)
	}
	if len(visits) != 2 {
		t.Fatalf("visit count = %d, want 2", len(visits))
	}
	seen := map[string]bool{}
	for _, v := range visits {
		seen[v.ShareID] = true
	}
	if !seen[f.share.ID] || !seen[second.ID] {
		t.Fatalf("visit share ids = %v, want %q and %q", seen, f.share.ID, second.ID)
	}

	// 访客记录按分享链接展示，而不是只显示仓库名。
	rec = doRequest(t, f.handler, http.MethodGet, "/dashboard", nil, f.session)
	body := rec.Body.String()
	idx := strings.Index(body, `id="visits"`)
	if idx < 0 {
		t.Fatal("visits panel missing")
	}
	panel := body[idx:]
	if !strings.Contains(panel, "http://example.test/gala/demo") ||
		!strings.Contains(panel, "http://example.test/gala/demo#pass2") {
		t.Fatalf("visits panel lacks per-share links: %s", panel)
	}
}

func TestUnlockRebindsVisitToPasswordShare(t *testing.T) {
	f := newShareFixture(t, "")
	ctx := context.Background()

	passwordShare, err := f.st.CreateShare(ctx, "password-share", f.repo.ID, "teng", nil)
	if err != nil {
		t.Fatalf("create password share: %v", err)
	}

	// 仓库同时存在无密码分享，带 #密码 的链接会先直接落到代码页并记到无密码分享上。
	rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil)
	visitCookie := visitCookieFrom(rec)
	if visitCookie == nil {
		t.Fatal("visit cookie missing")
	}

	// 前端随后用链接里的密码补发解锁请求，同时带上已创建的访客 Cookie。
	rec = doRequest(t, f.handler, http.MethodPost, "/gala/demo/unlock",
		url.Values{"password": {"teng"}}, visitCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("unlock status = %d, want 303", rec.Code)
	}

	visits, err := f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false)
	if err != nil {
		t.Fatalf("list visits: %v", err)
	}
	if len(visits) != 1 {
		t.Fatalf("visit count = %d, want 1", len(visits))
	}
	if visits[0].ShareID != passwordShare.ID {
		t.Fatalf("visit share = %q, want %q", visits[0].ShareID, passwordShare.ID)
	}
}

func TestDescribeUserAgent(t *testing.T) {
	cases := []struct{ ua, want string }{
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36", "Chrome · Windows"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15", "Safari · macOS"},
		{"Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/120.0 Mobile Safari/537.36", "Chrome · Android"},
		{"curl/8.4.0", "curl"},
		{"", "未知"},
	}
	for _, tc := range cases {
		if got := describeUserAgent(tc.ua); got != tc.want {
			t.Errorf("describeUserAgent(%q) = %q, want %q", tc.ua, got, tc.want)
		}
	}
}

func TestDeleteVisitRemovesRecord(t *testing.T) {
	f := newShareFixture(t, "")
	ctx := context.Background()

	if err := f.st.CreateVisit(ctx, "visit-1", f.share.ID, f.repo.ID,
		"203.0.113.5", "浙江省", "ua", time.Now()); err != nil {
		t.Fatalf("create visit: %v", err)
	}
	rec := doRequest(t, f.handler, http.MethodPost, "/dashboard/visits/visit-1/delete",
		url.Values{"csrf": {f.csrf}}, f.session)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}

	visits, err := f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false)
	if err != nil {
		t.Fatalf("list visits: %v", err)
	}
	if len(visits) != 0 {
		t.Fatalf("visits after delete = %#v, want none", visits)
	}
}

func TestDashboardShowsVisitsAndSortToggle(t *testing.T) {
	f := newShareFixture(t, "")
	ctx := context.Background()

	// 写入两条时间不同的访客记录，用于校验排序与切换按钮。
	if err := f.st.CreateVisit(ctx, "visit-old", "share-1", f.repo.ID,
		"203.0.113.7", "浙江省", "Mozilla/5.0", time.Now().Add(-2*time.Minute)); err != nil {
		t.Fatalf("create visit: %v", err)
	}
	if err := f.st.AddVisitDuration(ctx, "visit-old", 65000, time.Now()); err != nil {
		t.Fatalf("add duration: %v", err)
	}
	if err := f.st.CreateVisit(ctx, "visit-new", "share-1", f.repo.ID,
		"203.0.113.8", "江苏省", "curl/8", time.Now()); err != nil {
		t.Fatalf("create visit: %v", err)
	}

	rec := doRequest(t, f.handler, http.MethodGet, "/dashboard", nil, f.session)
	body := rec.Body.String()
	for _, want := range []string{
		"访客记录", "203.0.113.7", "浙江省", "1 分 5 秒", "Mozilla/5.0",
		"2 次访问", "已按打开时间从旧到新顺序", `data-visits-url="/dashboard?visits=asc#visits"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard lacks %q", want)
		}
	}
	if strings.Index(body, "203.0.113.8") > strings.Index(body, "203.0.113.7") {
		t.Fatal("default order should be descending")
	}

	rec = doRequest(t, f.handler, http.MethodGet, "/dashboard?visits=asc", nil, f.session)
	body = rec.Body.String()
	if !strings.Contains(body, "已按打开时间从新到旧顺序") || !strings.Contains(body, `data-visits-url="/dashboard?visits=desc#visits"`) {
		t.Fatal("ascending dashboard lacks the sort toggle state")
	}
	if strings.Index(body, "203.0.113.7") > strings.Index(body, "203.0.113.8") {
		t.Fatal("ascending order should list the older visit first")
	}
}
