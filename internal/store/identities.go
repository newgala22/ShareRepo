package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Identity struct {
	ID         int64
	UserID     int64
	Provider   string
	ProviderID string
}

// IdentityByProvider 按第三方提供方与外部 ID 查询已绑定的本地账号。
func (s *Store) IdentityByProvider(ctx context.Context, provider, providerID string) (*Identity, error) {
	var identity Identity
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, provider, provider_id
		 FROM identities WHERE provider = ? AND provider_id = ?`,
		provider, providerID,
	).Scan(&identity.ID, &identity.UserID, &identity.Provider, &identity.ProviderID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &identity, nil
}

// CreateIdentity 建立第三方账号与本地用户的绑定关系。
func (s *Store) CreateIdentity(ctx context.Context, userID int64, provider, providerID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO identities (user_id, provider, provider_id) VALUES (?, ?, ?)`,
		userID, provider, providerID,
	)
	return err
}

// CreateOAuthUser creates an account that has no local password.
func (s *Store) CreateOAuthUser(ctx context.Context, username, email, displayName, avatarURL string) (*User, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (username, email, display_name, password_hash, avatar_url, created_at)
		 VALUES (?, ?, ?, NULL, ?, ?)`,
		username, email, displayName, avatarURL, time.Now().Unix(),
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &User{
		ID:          id,
		Username:    username,
		Email:       email,
		DisplayName: displayName,
		AvatarURL:   avatarURL,
		CreatedAt:   time.Now(),
	}, nil
}
