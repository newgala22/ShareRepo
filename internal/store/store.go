// Package store holds the SQL queries used by the web handlers.
package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrNotFound = errors.New("not found")

type User struct {
	ID           int64
	Username     string
	Email        string
	DisplayName  string
	PasswordHash sql.NullString
	AvatarURL    string
	CreatedAt    time.Time
}

type Repo struct {
	ID            int64
	OwnerID       int64
	Name          string
	Description   string
	Website       string
	DefaultBranch string
	SizeBytes     int64
	CreatedAt     time.Time
	OwnerUsername string
}

type Store struct {
	db *sql.DB
}

func New(db *sql.DB) *Store {
	return &Store{db: db}
}

// CreateUser 写入邮箱注册用户并返回带自增 ID 的完整记录。
func (s *Store) CreateUser(ctx context.Context, username, email, displayName, passwordHash string) (*User, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (username, email, display_name, password_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
		username, email, displayName, passwordHash, time.Now().Unix(),
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &User{
		ID:           id,
		Username:     username,
		Email:        email,
		DisplayName:  displayName,
		PasswordHash: sql.NullString{String: passwordHash, Valid: true},
		CreatedAt:    time.Now(),
	}, nil
}

// UserByEmail 按邮箱查询用户，不存在时返回 ErrNotFound。
func (s *Store) UserByEmail(ctx context.Context, email string) (*User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, username, email, display_name, password_hash, avatar_url, created_at
		 FROM users WHERE email = ?`, email)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// UserByID 按主键查询用户，不存在时返回 ErrNotFound。
func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, username, email, display_name, password_hash, avatar_url, created_at
		 FROM users WHERE id = ?`, id)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// UsernameTaken 判断用户名是否已被占用，用于注册时分配唯一用户名。
func (s *Store) UsernameTaken(ctx context.Context, username string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE username = ?)`, username).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists == 1, nil
}

// CreateRepo 创建仓库记录，默认分支固定为 main；磁盘上的裸仓库由 gitstore 初始化。
func (s *Store) CreateRepo(ctx context.Context, ownerID int64, name, description string) (*Repo, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO repos (owner_id, name, description, default_branch, created_at) VALUES (?, ?, ?, 'main', ?)`,
		ownerID, name, description, time.Now().Unix(),
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &Repo{
		ID:            id,
		OwnerID:       ownerID,
		Name:          name,
		Description:   description,
		DefaultBranch: "main",
		CreatedAt:     time.Now(),
	}, nil
}

func (s *Store) DeleteRepo(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM repos WHERE id = ?`, id)
	return err
}

// RenameRepo 更新仓库名，并在 SQL 中校验仓库归属。
// 磁盘上的裸仓库按 ID 存放，改名不需要移动文件。
func (s *Store) RenameRepo(ctx context.Context, ownerID, repoID int64, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE repos SET name = ? WHERE id = ? AND owner_id = ?`,
		name, repoID, ownerID,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// UpdateRepoAbout 更新仓库描述与官网地址，同样在 SQL 中校验仓库归属。
func (s *Store) UpdateRepoAbout(ctx context.Context, ownerID, repoID int64, description, website string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE repos SET description = ?, website = ? WHERE id = ? AND owner_id = ?`,
		description, website, repoID, ownerID,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ListRepos 列出某个用户拥有的仓库，按创建时间倒序。
func (s *Store) ListRepos(ctx context.Context, ownerID int64) ([]Repo, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.id, r.owner_id, r.name, r.description, r.website, r.default_branch, r.size_bytes, r.created_at, u.username
		 FROM repos r JOIN users u ON u.id = r.owner_id
		 WHERE r.owner_id = ? ORDER BY r.created_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var repos []Repo
	for rows.Next() {
		var r Repo
		var created int64
		if err := rows.Scan(&r.ID, &r.OwnerID, &r.Name, &r.Description, &r.Website, &r.DefaultBranch, &r.SizeBytes, &created, &r.OwnerUsername); err != nil {
			return nil, err
		}
		r.CreatedAt = time.Unix(created, 0)
		repos = append(repos, r)
	}
	return repos, rows.Err()
}

// RepoByOwnerAndName 按用户名与仓库名查询仓库，不存在时返回 ErrNotFound。
func (s *Store) RepoByOwnerAndName(ctx context.Context, owner, name string) (*Repo, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT r.id, r.owner_id, r.name, r.description, r.website, r.default_branch, r.size_bytes, r.created_at, u.username
		 FROM repos r JOIN users u ON u.id = r.owner_id
		 WHERE u.username = ? AND r.name = ?`, owner, name)
	r, err := scanRepo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created int64
	if err := sc.Scan(&u.ID, &u.Username, &u.Email, &u.DisplayName, &u.PasswordHash, &u.AvatarURL, &created); err != nil {
		return nil, err
	}
	u.CreatedAt = time.Unix(created, 0)
	return &u, nil
}

func scanRepo(sc interface{ Scan(...any) error }) (*Repo, error) {
	var r Repo
	var created int64
	if err := sc.Scan(&r.ID, &r.OwnerID, &r.Name, &r.Description, &r.Website, &r.DefaultBranch, &r.SizeBytes, &created, &r.OwnerUsername); err != nil {
		return nil, err
	}
	r.CreatedAt = time.Unix(created, 0)
	return &r, nil
}
