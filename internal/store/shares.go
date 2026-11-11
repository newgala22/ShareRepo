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
	OwnerName     string
	RepoName      string
	DefaultBranch string
}

// shareSelect 是分享查询共用的字段与关联，调用方在末尾追加 WHERE 子句。
const shareSelect = `SELECT s.id, s.repo_id, s.password_hash, s.password_enc, s.expires_at, s.revoked_at,
        s.view_count, s.last_view_at, s.created_at, u.username, r.name, r.default_branch
 FROM shares s
 JOIN repos r ON r.id = s.repo_id
 JOIN users u ON u.id = r.owner_id`

// RepoByID 按主键查询仓库，不存在时返回 ErrNotFound。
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

// CreateShare 写入分享记录；密码哈希用于校验，加密明文用于回显，空字符串表示无密码。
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

// UpdateShare 复用仓库已有的分享记录：换成本次的密码与有效期，并清除撤销状态与访问计数。
// 分享地址由仓库名决定，因此同一个仓库始终只有一条对外的分享链接。
func (s *Store) UpdateShare(ctx context.Context, id string, passwordHash, passwordEnc string, expiresAt *time.Time) error {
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
	_, err := s.db.ExecContext(ctx,
		`UPDATE shares
		 SET password_hash = ?, password_enc = ?, expires_at = ?, revoked_at = NULL,
		     view_count = 0, last_view_at = NULL, created_at = ?
		 WHERE id = ?`,
		password, encrypted, expires, time.Now().Unix(), id,
	)
	return err
}

// ShareByID 按分享 ID 查询分享，并带出所属仓库名称、所有者与默认分支。
func (s *Store) ShareByID(ctx context.Context, id string) (*Share, error) {
	row := s.db.QueryRowContext(ctx, shareSelect+` WHERE s.id = ?`, id)
	share, err := scanShare(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return share, err
}

// ShareByRepo 返回仓库最近的一条分享记录（无论是否撤销或过期），用于判断新建还是复用。
func (s *Store) ShareByRepo(ctx context.Context, repoID int64) (*Share, error) {
	row := s.db.QueryRowContext(ctx,
		shareSelect+` WHERE s.repo_id = ? ORDER BY s.created_at DESC, s.rowid DESC LIMIT 1`, repoID)
	share, err := scanShare(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return share, err
}

// ListSharesByOwner 列出某个用户名下每个仓库最近的一条分享，按创建时间倒序。
// 分享地址由仓库名决定，历史记录不应重复展示同一个链接。
func (s *Store) ListSharesByOwner(ctx context.Context, ownerID int64) ([]Share, error) {
	rows, err := s.db.QueryContext(ctx,
		shareSelect+` WHERE r.owner_id = ? AND s.id = (
		 SELECT s2.id FROM shares s2 WHERE s2.repo_id = s.repo_id
		 ORDER BY s2.created_at DESC, s2.rowid DESC LIMIT 1
		 ) ORDER BY s.created_at DESC`, ownerID)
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

// RevokeShare 撤销分享，并在 SQL 中校验该分享属于指定用户，避免越权撤销。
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

// TouchShareView 累加分享访问计数并记录最近访问时间。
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
		&sh.ViewCount, &lastView, &created, &sh.OwnerName, &sh.RepoName, &sh.DefaultBranch,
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
