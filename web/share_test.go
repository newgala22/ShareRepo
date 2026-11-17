package web

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"sharerepo/internal/auth"
	"sharerepo/internal/config"
	"sharerepo/internal/store"
)

type shareFixture struct {
	handler http.Handler
	db      *sql.DB
	st      *store.Store
	user    *store.User
	repo    *store.Repo
	share   *store.Share
	session *http.Cookie
	csrf    string
}

// newSessionCookie 为指定用户建一个登录会话，返回会话 Cookie 与该会话的 CSRF Token。
func newSessionCookie(t *testing.T, database *sql.DB, userID int64) (*http.Cookie, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	sess, err := auth.CreateSession(context.Background(), database, rec, userID, false)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("session cookie missing")
	}
	return cookies[0], sess.CSRF
}

// newShareFixture 建一个带分享记录的仓库，并准备一个已登录会话用于创建分享。
func newShareFixture(t *testing.T, password string) *shareFixture {
	t.Helper()
	handler, database := newOAuthTestServer(t)
	st := store.New(database)
	ctx := context.Background()

	user, err := st.CreateUser(ctx, "gala", "gala@example.com", "Gala", "unused")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	repo, err := st.CreateRepo(ctx, user.ID, "demo")
	if err != nil {
		t.Fatalf("create repo: %v", err)
	}

	var hash, encrypted string
	if password != "" {
		if hash, err = auth.HashPassword(password); err != nil {
			t.Fatalf("hash password: %v", err)
		}
		if encrypted, err = auth.EncryptSecret("test-secret", password); err != nil {
			t.Fatalf("encrypt password: %v", err)
		}
	}
	share, err := st.CreateShare(ctx, "legacy-id", repo.ID, hash, encrypted, nil)
	if err != nil {
		t.Fatalf("create share: %v", err)
	}

	session, csrf := newSessionCookie(t, database, user.ID)
	return &shareFixture{
		handler: handler,
		db:      database,
		st:      st,
		user:    user,
		repo:    repo,
		share:   share,
		session: session,
		csrf:    csrf,
	}
}

func doRequest(t *testing.T, handler http.Handler, method, target string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var body *strings.Reader
	if form == nil {
		body = strings.NewReader("")
	} else {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestShareLinkUsesRepoPath(t *testing.T) {
	f := newShareFixture(t, "")
	rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo", nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/gala/demo/tree/main" {
		t.Fatalf("location = %q, want /gala/demo/tree/main", loc)
	}
}

func TestLegacyShareRedirectsToRepoLink(t *testing.T) {
	f := newShareFixture(t, "")
	rec := doRequest(t, f.handler, http.MethodGet, "/s/legacy-id", nil)
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/gala/demo" {
		t.Fatalf("location = %q, want /gala/demo", loc)
	}
}

func TestShareGateRequiresPassword(t *testing.T) {
	f := newShareFixture(t, "secret1")

	rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("gate status = %d, want 200", rec.Code)
	}
	page := rec.Body.String()
	if !strings.Contains(page, `action="/gala/demo/unlock"`) {
		t.Fatalf("gate page lacks unlock action: %s", page)
	}
	if strings.Contains(page, "legacy-id") {
		t.Fatalf("gate page leaks the internal share id")
	}

	rec = doRequest(t, f.handler, http.MethodPost, "/gala/demo/unlock",
		url.Values{"password": {"wrong"}})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d, want 401", rec.Code)
	}

	rec = doRequest(t, f.handler, http.MethodPost, "/gala/demo/unlock",
		url.Values{"password": {"secret1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("unlock status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/gala/demo/tree/main" {
		t.Fatalf("unlock location = %q", loc)
	}
	var unlockCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == shareCookieName {
			unlockCookie = c
		}
	}
	if unlockCookie == nil {
		t.Fatal("unlock cookie missing")
	}
	if unlockCookie.Path != "/gala/demo" {
		t.Fatalf("cookie path = %q, want /gala/demo", unlockCookie.Path)
	}

	rec = doRequest(t, f.handler, http.MethodGet, "/gala/demo", nil, unlockCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("unlocked status = %d, want 303", rec.Code)
	}
}

func TestShareGoneForUnknownOrRevokedRepo(t *testing.T) {
	f := newShareFixture(t, "")

	if rec := doRequest(t, f.handler, http.MethodGet, "/gala/missing", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown repo status = %d, want 404", rec.Code)
	}

	if _, err := f.st.RevokeShare(context.Background(), f.user.ID, f.share.ID); err != nil {
		t.Fatalf("revoke share: %v", err)
	}

	if rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("revoked repo status = %d, want 404", rec.Code)
	}
	if rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo/tree/main", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("revoked tree status = %d, want 404", rec.Code)
	}
	if rec := doRequest(t, f.handler, http.MethodGet, "/s/legacy-id", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("revoked legacy status = %d, want 404", rec.Code)
	}
}

func TestOwnerAndStrangerAccess(t *testing.T) {
	f := newShareFixture(t, "secret1")
	ctx := context.Background()

	// 所有者即使分享带密码，也直接进入自己的仓库。
	rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo", nil, f.session)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("owner status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/gala/demo/tree/main" {
		t.Fatalf("owner location = %q", loc)
	}

	stranger, err := f.st.CreateUser(ctx, "other", "other@example.com", "Other", "unused")
	if err != nil {
		t.Fatalf("create stranger: %v", err)
	}
	strangerCookie, _ := newSessionCookie(t, f.db, stranger.ID)

	// 其他登录用户按分享规则访问：未解锁时看到密码页。
	if rec := doRequest(t, f.handler, http.MethodGet, "/gala/demo", nil, strangerCookie); rec.Code != http.StatusOK {
		t.Fatalf("stranger gate status = %d, want 200", rec.Code)
	}

	// 从未分享过的仓库：匿名访问引导登录，其他登录用户视为不存在，所有者照常进入。
	if _, err := f.st.CreateRepo(ctx, f.user.ID, "private"); err != nil {
		t.Fatalf("create private repo: %v", err)
	}
	rec = doRequest(t, f.handler, http.MethodGet, "/gala/private", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous unshared = %d %q, want 303 /login", rec.Code, rec.Header().Get("Location"))
	}
	if rec := doRequest(t, f.handler, http.MethodGet, "/gala/private", nil, strangerCookie); rec.Code != http.StatusNotFound {
		t.Fatalf("stranger unshared status = %d, want 404", rec.Code)
	}
	if rec := doRequest(t, f.handler, http.MethodGet, "/gala/private", nil, f.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("owner private status = %d, want 303", rec.Code)
	}
}

func TestCreateShareAddsAnotherLink(t *testing.T) {
	f := newShareFixture(t, "secret1")

	rec := doRequest(t, f.handler, http.MethodPost, "/dashboard/shares", url.Values{
		"csrf":     {f.csrf},
		"repo_id":  {strconv.FormatInt(f.repo.ID, 10)},
		"password": {"newpass"},
		"days":     {"30"},
	}, f.session)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "http://example.test/gala/demo#p=secret1") ||
		!strings.Contains(body, "http://example.test/gala/demo#p=newpass") {
		t.Fatalf("dashboard should list both share links: %s", body)
	}

	shares, err := f.st.ListSharesByOwner(context.Background(), f.user.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}
	if len(shares) != 2 {
		t.Fatalf("share count = %d, want 2", len(shares))
	}
	newID := ""
	for i := range shares {
		if shares[i].ID != f.share.ID {
			newID = shares[i].ID
		}
	}
	if newID == "" {
		t.Fatal("new share record missing")
	}

	// 两个密码各自解锁对应的分享记录，原有分享不受影响。
	if got := unlockShareID(t, f.handler, "secret1"); got != f.share.ID {
		t.Fatalf("old password unlocked share %q, want %q", got, f.share.ID)
	}
	if got := unlockShareID(t, f.handler, "newpass"); got != newID {
		t.Fatalf("new password unlocked share %q, want %q", got, newID)
	}

	if rec := doRequest(t, f.handler, http.MethodPost, "/gala/demo/unlock",
		url.Values{"password": {"wrong"}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d, want 401", rec.Code)
	}
}

func TestCreateShareReusesSamePassword(t *testing.T) {
	f := newShareFixture(t, "secret1")
	ctx := context.Background()

	create := func() *httptest.ResponseRecorder {
		return doRequest(t, f.handler, http.MethodPost, "/dashboard/shares", url.Values{
			"csrf":     {f.csrf},
			"repo_id":  {strconv.FormatInt(f.repo.ID, 10)},
			"password": {"secret1"},
			"days":     {"90"},
		}, f.session)
	}

	rec := create()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "已有分享链接") || !strings.Contains(body, "无需重复创建") {
		t.Fatalf("reused share notice missing: %s", body)
	}
	idx := strings.Index(body, "<h2>分享链接</h2>")
	if idx < 0 {
		t.Fatal("share list panel missing")
	}
	if n := strings.Count(body[idx:], `<div class="share-row">`); n != 1 {
		t.Fatalf("share list shows %d rows, want 1", n)
	}

	shares, err := f.st.ListSharesByRepo(ctx, f.repo.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}
	if len(shares) != 1 || shares[0].ID != f.share.ID {
		t.Fatalf("shares = %#v, want the existing record", shares)
	}
	if shares[0].ExpiresAt == nil || time.Until(*shares[0].ExpiresAt) < 80*24*time.Hour {
		t.Fatalf("expires = %v, want a renewed expiry", shares[0].ExpiresAt)
	}

	// 撤销后用相同密码重新创建，会恢复原记录而不是新增链接。
	if _, err := f.st.RevokeShare(ctx, f.user.ID, f.share.ID); err != nil {
		t.Fatalf("revoke share: %v", err)
	}
	if rec := create(); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	shares, err = f.st.ListSharesByRepo(ctx, f.repo.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}
	if len(shares) != 1 || shares[0].ID != f.share.ID || shares[0].RevokedAt != nil {
		t.Fatalf("revived shares = %#v", shares)
	}
	if got := unlockShareID(t, f.handler, "secret1"); got != f.share.ID {
		t.Fatalf("unlocked share %q, want %q", got, f.share.ID)
	}
}

func TestMergeDuplicateShares(t *testing.T) {
	f := newShareFixture(t, "")
	ctx := context.Background()

	dup, err := f.st.CreateShare(ctx, "dup-share", f.repo.ID, "", "", nil)
	if err != nil {
		t.Fatalf("create duplicate share: %v", err)
	}
	if err := f.st.CreateVisit(ctx, "visit-old", f.share.ID, f.repo.ID,
		"203.0.113.9", "浙江省", "ua", time.Now()); err != nil {
		t.Fatalf("create visit: %v", err)
	}

	server := &Server{cfg: config.Config{Secret: "test-secret"}, st: f.st}
	if err := server.mergeDuplicateShares(ctx); err != nil {
		t.Fatalf("merge duplicate shares: %v", err)
	}

	shares, err := f.st.ListSharesByRepo(ctx, f.repo.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}
	if len(shares) != 1 {
		t.Fatalf("share count = %d, want 1", len(shares))
	}
	if shares[0].ID != dup.ID {
		t.Fatalf("kept share = %q, want the newest %q", shares[0].ID, dup.ID)
	}
	if shares[0].VisitCount != 1 {
		t.Fatalf("visit count = %d, want 1", shares[0].VisitCount)
	}

	visits, err := f.st.ListVisitsByOwner(ctx, f.user.ID, 10, false)
	if err != nil {
		t.Fatalf("list visits: %v", err)
	}
	if len(visits) != 1 || visits[0].ShareID != dup.ID {
		t.Fatalf("visits after merge = %#v", visits)
	}
}

// unlockShareID 用指定密码解锁仓库，并返回解锁 Cookie 中记录的分享 ID。
func unlockShareID(t *testing.T, handler http.Handler, password string) string {
	t.Helper()
	rec := doRequest(t, handler, http.MethodPost, "/gala/demo/unlock",
		url.Values{"password": {password}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("unlock with %q status = %d, want 303", password, rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == shareCookieName {
			parts := strings.Split(c.Value, "|")
			if len(parts) != 3 {
				t.Fatalf("share cookie = %q", c.Value)
			}
			return parts[0]
		}
	}
	t.Fatal("unlock cookie missing")
	return ""
}

// TestShareRowsIncludesPasswordFragment 确认能解密的分享仍把密码拼进链接。
func TestShareRowsIncludesPasswordFragment(t *testing.T) {
	f := newShareFixture(t, "s3cret")
	shares, err := f.st.ListSharesByRepo(context.Background(), f.repo.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}

	server := &Server{cfg: config.Config{Secret: "test-secret", BaseURL: "http://example.test"}, st: f.st}
	rows := server.shareRows(shares)
	if len(rows) != 1 {
		t.Fatalf("share rows = %d, want 1", len(rows))
	}
	if want := "http://example.test/gala/demo#p=s3cret"; rows[0].Link != want {
		t.Fatalf("share link = %q, want %q", rows[0].Link, want)
	}
}

// TestMergeDuplicateSharesSkipsUnreadablePasswords 保证密码解不开的分享不会被误合并删除。
func TestMergeDuplicateSharesSkipsUnreadablePasswords(t *testing.T) {
	f := newShareFixture(t, "")
	ctx := context.Background()

	hash, err := auth.HashPassword("pw")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	enc, err := auth.EncryptSecret("another-secret", "pw")
	if err != nil {
		t.Fatalf("encrypt password: %v", err)
	}
	for _, id := range []string{"unreadable-1", "unreadable-2"} {
		if _, err := f.st.CreateShare(ctx, id, f.repo.ID, hash, enc, nil); err != nil {
			t.Fatalf("create share %s: %v", id, err)
		}
	}

	server := &Server{cfg: config.Config{Secret: "test-secret"}, st: f.st}
	if err := server.mergeDuplicateShares(ctx); err != nil {
		t.Fatalf("merge duplicate shares: %v", err)
	}

	shares, err := f.st.ListSharesByRepo(ctx, f.repo.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}
	if len(shares) != 3 {
		t.Fatalf("share count = %d, want 3 (fixture + 2 unreadable)", len(shares))
	}
}
