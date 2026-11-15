package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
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

// ShareByID 按分享 ID 查询分享，并带出所属仓库名称、所有者与默认分支。
func (s *Store) ShareByID(ctx context.Context, id string) (*Share, error) {
	row := s.db.QueryRowContext(ctx, shareSelect+` WHERE s.id = ?`, id)
	share, err := scanShare(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return share, err
}

// UpdateShare 更新已有分享的密码与有效期并清除撤销状态；用于复用一个已存在的分享链接。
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
		 SET password_hash = ?, password_enc = ?, expires_at = ?, revoked_at = NULL
		 WHERE id = ?`,
		password, encrypted, expires, id,
	)
	return err
}

// ListSharesByRepo 返回仓库的全部分享记录（含已撤销与已过期），按创建时间倒序。
// 同一个仓库可以有多条分享链接，分别对应不同的访问密码。
func (s *Store) ListSharesByRepo(ctx context.Context, repoID int64) ([]Share, error) {
	return s.queryShares(ctx,
		shareSelect+` WHERE s.repo_id = ? ORDER BY s.created_at DESC, s.rowid DESC`, repoID)
}

// ListSharesByOwner 列出某个用户名下的全部分享，按创建时间倒序。
// 同一个仓库的多条分享链接都会展示，方便区分不同的访问密码。
func (s *Store) ListSharesByOwner(ctx context.Context, ownerID int64) ([]Share, error) {
	return s.queryShares(ctx,
		shareSelect+` WHERE r.owner_id = ? ORDER BY s.created_at DESC, s.rowid DESC`, ownerID)
}

// ListAllShares 返回全部分享记录，按创建时间倒序，用于启动时合并历史重复链接。
func (s *Store) ListAllShares(ctx context.Context) ([]Share, error) {
	return s.queryShares(ctx, shareSelect+` ORDER BY s.created_at DESC, s.rowid DESC`)
}

// MergeShares 把重复的分享合并到 keepID：访客记录改挂到保留记录，访问计数与最近访问时间
// 一并汇总，然后删除多余记录，保证同一仓库中相同密码只保留一条链接。
func (s *Store) MergeShares(ctx context.Context, keepID string, dropIDs []string) error {
	if len(dropIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	args := make([]any, 0, len(dropIDs))
	for _, id := range dropIDs {
		args = append(args, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(dropIDs)), ", ")

	var views int64
	var lastView sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(view_count), 0), MAX(last_view_at) FROM shares WHERE id IN (`+placeholders+`)`,
		args...).Scan(&views, &lastView); err != nil {
		return err
	}
	var update string
	var updateArgs []any
	if lastView.Valid {
		update = `UPDATE shares SET view_count = view_count + ?, last_view_at = MAX(COALESCE(last_view_at, 0), ?) WHERE id = ?`
		updateArgs = []any{views, lastView.Int64, keepID}
	} else {
		update = `UPDATE shares SET view_count = view_count + ? WHERE id = ?`
		updateArgs = []any{views, keepID}
	}
	if _, err := tx.ExecContext(ctx, update, updateArgs...); err != nil {
		return err
	}

	visitArgs := append([]any{keepID}, args...)
	if _, err := tx.ExecContext(ctx,
		`UPDATE visits SET share_id = ? WHERE share_id IN (`+placeholders+`)`, visitArgs...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM shares WHERE id IN (`+placeholders+`)`, args...); err != nil {
		return err
	}
	return tx.Commit()
}

// queryShares 执行分享查询并扫描为列表，供各列表方法复用。
func (s *Store) queryShares(ctx context.Context, query string, args ...any) ([]Share, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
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
