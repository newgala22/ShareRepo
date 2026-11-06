// Package gitread provides read-only access to bare repositories.
package gitread

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

var ErrNotFound = errors.New("not found")

type Entry struct {
	Name  string
	Path  string
	IsDir bool
}

type CommitInfo struct {
	Hash    string
	Short   string
	Subject string
	Message string
	Author  string
	Email   string
	When    time.Time
	Parents int
	IsMerge bool
}

func Open(dir string) (*git.Repository, error) {
	return git.PlainOpen(dir)
}

func ResolveCommit(repo *git.Repository, ref string) (*object.Commit, error) {
	if ref == "" {
		ref = "HEAD"
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, err
	}
	return repo.CommitObject(*hash)
}

func DirEntries(repo *git.Repository, commit *object.Commit, dir string) ([]Entry, error) {
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	if dir != "" {
		tree, err = tree.Tree(dir)
		if err != nil {
			return nil, ErrNotFound
		}
	}
	entries := make([]Entry, 0, len(tree.Entries))
	for _, e := range tree.Entries {
		entries = append(entries, Entry{
			Name:  e.Name,
			Path:  joinPath(dir, e.Name),
			IsDir: e.Mode == filemode.Dir,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

func ReadFile(repo *git.Repository, commit *object.Commit, path string) ([]byte, error) {
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	file, err := tree.File(path)
	if err != nil {
		return nil, ErrNotFound
	}
	content, err := file.Contents()
	if err != nil {
		return nil, err
	}
	return []byte(content), nil
}

func IsBinary(name string, content []byte) bool {
	switch strings.ToLower(name) {
	case "png", "jpg", "jpeg", "gif", "webp", "ico", "pdf", "zip", "gz", "tar", "woff", "woff2", "ttf", "otf":
		return true
	}
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".pdf", ".zip", ".gz", ".tar", ".woff", ".woff2", ".ttf", ".otf"} {
		if strings.HasSuffix(strings.ToLower(name), ext) {
			return true
		}
	}
	return bytes.ContainsRune(content, 0)
}

func Log(repo *git.Repository, ref string, page, size int) ([]CommitInfo, bool, error) {
	commit, err := ResolveCommit(repo, ref)
	if err != nil {
		return nil, false, err
	}
	iter, err := repo.Log(&git.LogOptions{From: commit.Hash, Order: git.LogOrderCommitterTime})
	if err != nil {
		return nil, false, err
	}
	defer iter.Close()

	if page < 0 {
		page = 0
	}
	for i := 0; i < page*size; i++ {
		if _, err := iter.Next(); err != nil {
			return nil, false, nil
		}
	}

	var commits []CommitInfo
	for len(commits) < size {
		c, err := iter.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		commits = append(commits, commitInfo(c))
	}

	hasMore := false
	if _, err := iter.Next(); err == nil {
		hasMore = true
	}
	return commits, hasMore, nil
}

func Commit(repo *git.Repository, ref string) (*CommitInfo, error) {
	c, err := ResolveCommit(repo, ref)
	if err != nil {
		return nil, err
	}
	info := commitInfo(c)
	return &info, nil
}

func commitInfo(c *object.Commit) CommitInfo {
	subject := strings.TrimSpace(strings.SplitN(c.Message, "\n", 2)[0])
	parents := c.Parents()
	n := 0
	_ = parents.ForEach(func(*object.Commit) error {
		n++
		return nil
	})
	return CommitInfo{
		Hash:    c.Hash.String(),
		Short:   c.Hash.String()[:7],
		Subject: subject,
		Message: strings.TrimRight(c.Message, "\n"),
		Author:  c.Author.Name,
		Email:   c.Author.Email,
		When:    c.Author.When,
		Parents: n,
		IsMerge: n > 1,
	}
}

// Diff returns a unified diff for one commit using the git CLI. Merge commits
// produce an empty diff, which callers should handle separately.
func Diff(ctx context.Context, repoDir, sha string) (string, error) {
	cmd := exec.CommandContext(ctx, "git",
		"--git-dir", repoDir,
		"show", "--no-color", "--format=", "--patch", "--find-renames", "--no-ext-diff", sha,
	)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}
