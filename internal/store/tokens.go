package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type PushToken struct {
	ID         int64
	UserID     int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

func (s *Store) UserByUsername(ctx context.Context, username string) (*User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, username, email, display_name, password_hash, avatar_url, created_at
		 FROM users WHERE username = ?`, username)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) CreatePushToken(ctx context.Context, userID int64, name, hash string) (*PushToken, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO push_tokens (user_id, token_hash, name, created_at) VALUES (?, ?, ?, ?)`,
		userID, hash, name, time.Now().Unix(),
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &PushToken{ID: id, UserID: userID, Name: name, CreatedAt: time.Now()}, nil
}

func (s *Store) ListPushTokens(ctx context.Context, userID int64) ([]PushToken, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, name, created_at, last_used_at
		 FROM push_tokens WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tokens []PushToken
	for rows.Next() {
		t, err := scanPushToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, *t)
	}
	return tokens, rows.Err()
}

func (s *Store) DeletePushToken(ctx context.Context, userID, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM push_tokens WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) PushTokenByHash(ctx context.Context, hash string) (*PushToken, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, name, created_at, last_used_at
		 FROM push_tokens WHERE token_hash = ?`, hash)
	t, err := scanPushToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

func (s *Store) TouchPushToken(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE push_tokens SET last_used_at = ? WHERE id = ?`, time.Now().Unix(), id)
	return err
}

func scanPushToken(sc interface{ Scan(...any) error }) (*PushToken, error) {
	var t PushToken
	var created int64
	var lastUsed sql.NullInt64
	if err := sc.Scan(&t.ID, &t.UserID, &t.Name, &created, &lastUsed); err != nil {
		return nil, err
	}
	t.CreatedAt = time.Unix(created, 0)
	if lastUsed.Valid {
		v := time.Unix(lastUsed.Int64, 0)
		t.LastUsedAt = &v
	}
	return &t, nil
}
