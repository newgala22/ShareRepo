// Package gitstore manages the bare repositories on disk.
package gitstore

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

type Store struct {
	root string
}

// New 创建仓储存储，并把根目录规范化为绝对路径。
func New(root string) *Store {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return &Store{root: root}
}

func (s *Store) Root() string {
	return s.root
}

// Path 返回裸仓库的磁盘路径：<root>/<ownerID>/<repoID>.git。
func (s *Store) Path(ownerID, repoID int64) string {
	return filepath.Join(s.root, fmt.Sprint(ownerID), fmt.Sprintf("%d.git", repoID))
}

// Delete 删除磁盘上的裸仓库目录。
func (s *Store) Delete(ownerID, repoID int64) error {
	return os.RemoveAll(s.Path(ownerID, repoID))
}

// Create initialises a bare repository with a single default branch.
func (s *Store) Create(ownerID, repoID int64) (string, error) {
	path := s.Path(ownerID, repoID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", path).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git init --bare: %w: %s", err, out)
	}
	// The HTTP backend denies receive-pack unless it is explicitly enabled.
	if out, err := exec.Command("git", "--git-dir", path, "config", "http.receivepack", "true").CombinedOutput(); err != nil {
		return "", fmt.Errorf("enable receive-pack: %w: %s", err, out)
	}
	return path, nil
}
