package web

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"sharerepo/internal/auth"
	"sharerepo/internal/config"
	"sharerepo/internal/db"
	"sharerepo/internal/gitstore"
	"sharerepo/internal/store"
)

func newOAuthTestServer(t *testing.T) (http.Handler, *sql.DB) {
	t.Helper()

	dir := t.TempDir()
	database, err := db.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { database.Close() })

	cfg := config.Config{
		BaseURL:            "http://example.test",
		GitHubClientID:     "client-id",
		GitHubClientSecret: "client-secret",
		Secret:             "test-secret",
	}
	handler, err := New(cfg, database, gitstore.New(filepath.Join(dir, "repos")))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return handler, database
}

func fakeGithub(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"test-token","token_type":"bearer"}`)
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":42,"login":"Octo-Cat","name":"Octo Cat","avatar_url":"https://example.test/a.png"}`)
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[
			{"email":"octo@example.com","primary":true,"verified":true},
			{"email":"old@example.com","primary":false,"verified":false}
		]`)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	oldToken, oldAPI := githubTokenURL, githubAPIBase
	githubTokenURL = server.URL + "/token"
	githubAPIBase = server.URL
	t.Cleanup(func() {
		githubTokenURL = oldToken
		githubAPIBase = oldAPI
	})
	return server
}

func doOAuthCallback(t *testing.T, handler http.Handler, state string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet,
		"/auth/github/callback?state="+state+"&code=good", nil)
	req.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: state})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func hasSessionCookie(rec *httptest.ResponseRecorder) bool {
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			return true
		}
	}
	return false
}

func TestGithubOAuthCreatesUser(t *testing.T) {
	fakeGithub(t)
	handler, database := newOAuthTestServer(t)

	rec := doOAuthCallback(t, handler, "state-1")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/dashboard" {
		t.Fatalf("location = %q", loc)
	}
	if !hasSessionCookie(rec) {
		t.Fatal("session cookie missing")
	}

	var (
		id       int64
		username string
		email    string
		display  string
	)
	err := database.QueryRow(
		`SELECT id, username, email, display_name FROM users`,
	).Scan(&id, &username, &email, &display)
	if err != nil {
		t.Fatalf("query user: %v", err)
	}
	if username != "octo-cat" || email != "octo@example.com" || display != "Octo Cat" {
		t.Fatalf("user = %d/%q/%q/%q", id, username, email, display)
	}

	var linkedID int64
	err = database.QueryRow(
		`SELECT user_id FROM identities WHERE provider = 'github' AND provider_id = '42'`,
	).Scan(&linkedID)
	if err != nil {
		t.Fatalf("query identity: %v", err)
	}
	if linkedID != id {
		t.Fatalf("identity user = %d, want %d", linkedID, id)
	}
}

func TestGithubOAuthLinksExistingAccount(t *testing.T) {
	fakeGithub(t)
	handler, database := newOAuthTestServer(t)

	hash, err := auth.HashPassword("password123")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	local, err := store.New(database).CreateUser(context.Background(),
		"octo", "octo@example.com", "Local Octo", hash)
	if err != nil {
		t.Fatalf("create local user: %v", err)
	}

	rec := doOAuthCallback(t, handler, "state-2")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 1 {
		t.Fatalf("user count = %d, want 1", count)
	}

	var linkedID int64
	err = database.QueryRow(
		`SELECT user_id FROM identities WHERE provider = 'github' AND provider_id = '42'`,
	).Scan(&linkedID)
	if err != nil {
		t.Fatalf("query identity: %v", err)
	}
	if linkedID != local.ID {
		t.Fatalf("linked user = %d, want %d", linkedID, local.ID)
	}
}

func TestGithubOAuthRejectsStateMismatch(t *testing.T) {
	fakeGithub(t)
	handler, database := newOAuthTestServer(t)

	req := httptest.NewRequest(http.MethodGet,
		"/auth/github/callback?state=wrong&code=good", nil)
	req.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: "expected"})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 0 {
		t.Fatalf("user count = %d, want 0", count)
	}
}

func TestGithubOAuthIsIdempotent(t *testing.T) {
	fakeGithub(t)
	handler, database := newOAuthTestServer(t)

	if rec := doOAuthCallback(t, handler, "state-a"); rec.Code != http.StatusSeeOther {
		t.Fatalf("first login status = %d", rec.Code)
	}
	if rec := doOAuthCallback(t, handler, "state-b"); rec.Code != http.StatusSeeOther {
		t.Fatalf("second login status = %d", rec.Code)
	}

	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 1 {
		t.Fatalf("user count = %d, want 1", count)
	}
	if err := database.QueryRow(`SELECT COUNT(*) FROM identities`).Scan(&count); err != nil {
		t.Fatalf("count identities: %v", err)
	}
	if count != 1 {
		t.Fatalf("identity count = %d, want 1", count)
	}
}
