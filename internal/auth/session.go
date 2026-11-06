package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"time"
)

const (
	CookieName = "oh_session"
	SessionTTL = 30 * 24 * time.Hour
)

var ErrNoSession = errors.New("no session")

type Session struct {
	Token     string
	UserID    int64
	CSRF      string
	ExpiresAt time.Time
}

func newToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// HashToken hashes a session or push token for storage lookup.
func HashToken(token string) string {
	return tokenHash(token)
}

func CreateSession(ctx context.Context, db *sql.DB, w http.ResponseWriter, userID int64, secure bool) (*Session, error) {
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	csrf, err := newToken()
	if err != nil {
		return nil, err
	}
	expires := time.Now().Add(SessionTTL)
	if _, err := db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, csrf_token, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
		tokenHash(token), userID, csrf, expires.Unix(), time.Now().Unix(),
	); err != nil {
		return nil, err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   int(SessionTTL.Seconds()),
	})
	return &Session{Token: token, UserID: userID, CSRF: csrf, ExpiresAt: expires}, nil
}

func LoadSession(ctx context.Context, db *sql.DB, r *http.Request) (*Session, error) {
	cookie, err := r.Cookie(CookieName)
	if err != nil || cookie.Value == "" {
		return nil, ErrNoSession
	}
	var (
		userID    int64
		csrf      string
		expiresAt int64
	)
	err = db.QueryRowContext(ctx,
		`SELECT user_id, csrf_token, expires_at FROM sessions WHERE token_hash = ?`,
		tokenHash(cookie.Value),
	).Scan(&userID, &csrf, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, err
	}
	if time.Now().Unix() > expiresAt {
		_, _ = db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash(cookie.Value))
		return nil, ErrNoSession
	}
	return &Session{
		Token:     cookie.Value,
		UserID:    userID,
		CSRF:      csrf,
		ExpiresAt: time.Unix(expiresAt, 0),
	}, nil
}

func DeleteSession(ctx context.Context, db *sql.DB, w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(CookieName)
	if err == nil && cookie.Value != "" {
		_, _ = db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
}
