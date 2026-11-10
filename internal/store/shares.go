package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Share struct {
	ID            string
	RepoID        int64
	PasswordHash  sql.NullString
	PasswordEnc   sql.NullString
	ExpiresAt     *time.Time
	RevokedAt     *time.Time
	ViewCount     int64
	LastViewAt    *time.Time
	CreatedAt     time.Time
	RepoName      string
	DefaultBranch string
}

func (s *Store) RepoByID(ctx context.Context, id int64) (*Repo, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT r.id, r.owner_id, r.name, r.default_branch, r.size_bytes, r.created_at, u.username
		 FROM repos r JOIN users u ON u.id = r.owner_id
		 WHERE r.id = ?`, id)
	r, err := scanRepo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Store) CreateShare(ctx context.Context, id string, repoID int64, passwordHash, passwordEnc string, expiresAt *time.Time) (*Share, error) {
	var password sql.NullString
	if passwordHash != "" {
		password = sql.NullString{String: passwordHash, Valid: true}
	}
	var encrypted sql.NullString
	if passwordEnc != "" {
		encrypted = sql.NullString{String: passwordEnc, Valid: true}
	}
	var expires sql.NullInt64
	if expiresAt != nil {
		expires = sql.NullInt64{Int64: expiresAt.Unix(), Valid: true}
	}
	now := time.Now()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO shares (id, repo_id, password_hash, password_enc, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, repoID, password, encrypted, expires, now.Unix(),
	)
	if err != nil {
		return nil, err
	}
	return &Share{
		ID:           id,
		RepoID:       repoID,
		PasswordHash: password,
		PasswordEnc:  encrypted,
		ExpiresAt:    expiresAt,
		CreatedAt:    now,
	}, nil
}

func (s *Store) ShareByID(ctx context.Context, id string) (*Share, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT s.id, s.repo_id, s.password_hash, s.password_enc, s.expires_at, s.revoked_at,
		        s.view_count, s.last_view_at, s.created_at, r.name, r.default_branch
		 FROM shares s JOIN repos r ON r.id = s.repo_id
		 WHERE s.id = ?`, id)
	share, err := scanShare(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return share, err
}

func (s *Store) ListSharesByOwner(ctx context.Context, ownerID int64) ([]Share, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.id, s.repo_id, s.password_hash, s.password_enc, s.expires_at, s.revoked_at,
		        s.view_count, s.last_view_at, s.created_at, r.name, r.default_branch
		 FROM shares s JOIN repos r ON r.id = s.repo_id
		 WHERE r.owner_id = ? ORDER BY s.created_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var shares []Share
	for rows.Next() {
		share, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		shares = append(shares, *share)
	}
	return shares, rows.Err()
}

func (s *Store) RevokeShare(ctx context.Context, ownerID int64, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE shares SET revoked_at = ?
		 WHERE id = ? AND repo_id IN (SELECT id FROM repos WHERE owner_id = ?)`,
		time.Now().Unix(), id, ownerID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) TouchShareView(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE shares SET view_count = view_count + 1, last_view_at = ? WHERE id = ?`,
		time.Now().Unix(), id)
	return err
}

func scanShare(sc interface{ Scan(...any) error }) (*Share, error) {
	var sh Share
	var password, encrypted sql.NullString
	var expires, revoked, lastView sql.NullInt64
	var created int64
	if err := sc.Scan(
		&sh.ID, &sh.RepoID, &password, &encrypted, &expires, &revoked,
		&sh.ViewCount, &lastView, &created, &sh.RepoName, &sh.DefaultBranch,
	); err != nil {
		return nil, err
	}
	sh.PasswordHash = password
	sh.PasswordEnc = encrypted
	sh.CreatedAt = time.Unix(created, 0)
	if expires.Valid {
		v := time.Unix(expires.Int64, 0)
		sh.ExpiresAt = &v
	}
	if revoked.Valid {
		v := time.Unix(revoked.Int64, 0)
		sh.RevokedAt = &v
	}
	if lastView.Valid {
		v := time.Unix(lastView.Int64, 0)
		sh.LastViewAt = &v
	}
	return &sh, nil
}
