// Package gitread provides read-only access to bare repositories.
package gitread

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	enry "github.com/go-enry/go-enry/v2"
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

// TagInfo 是仓库中的一个标签及其指向提交的时间。
type TagInfo struct {
	Name string
	When time.Time
}

// Contributor 是按提交数排序的贡献者。
type Contributor struct {
	Name    string
	Email   string
	Commits int
}

// Open 打开磁盘上的裸仓库。
func Open(dir string) (*git.Repository, error) {
	return git.PlainOpen(dir)
}

// ResolveCommit 把 ref（分支、标签或 SHA）解析为提交对象，ref 为空时使用 HEAD。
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

// DefaultBranch 返回仓库中实际可用的默认分支：优先返回 want，
// want 不存在时回退到 HEAD 指向的分支，最后取第一个本地分支；仓库为空时原样返回 want。
func DefaultBranch(repo *git.Repository, want string) string {
	if want != "" {
		if _, err := repo.ResolveRevision(plumbing.Revision(want)); err == nil {
			return want
		}
	}
	if head, err := repo.Head(); err == nil && head.Name().IsBranch() {
		return head.Name().Short()
	}
	if branches, err := repo.Branches(); err == nil {
		first := ""
		_ = branches.ForEach(func(ref *plumbing.Reference) error {
			if first == "" && ref.Name().IsBranch() {
				first = ref.Name().Short()
			}
			return nil
		})
		if first != "" {
			return first
		}
	}
	return want
}

// Branches 返回仓库的本地分支名，按名称不区分大小写排序。
func Branches(repo *git.Repository) []string {
	branches, err := repo.Branches()
	if err != nil {
		return nil
	}
	var names []string
	_ = branches.ForEach(func(ref *plumbing.Reference) error {
		if ref.Name().IsBranch() {
			names = append(names, ref.Name().Short())
		}
		return nil
	})
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names
}

// DirEntries 列出指定目录下的条目，目录优先并按名称不区分大小写排序。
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
	sortEntries(entries)
	return entries, nil
}

// WalkTree 深度优先遍历提交的完整文件树，父目录排在子条目之前，
// 同一层保持「目录优先、名称不区分大小写」的顺序，供侧栏文件树一次性构建。
func WalkTree(commit *object.Commit) ([]Entry, error) {
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	var (
		out  []Entry
		walk func(dir string, t *object.Tree) error
	)
	walk = func(dir string, t *object.Tree) error {
		entries := make([]Entry, 0, len(t.Entries))
		for _, e := range t.Entries {
			entries = append(entries, Entry{
				Name:  e.Name,
				Path:  joinPath(dir, e.Name),
				IsDir: e.Mode == filemode.Dir,
			})
		}
		sortEntries(entries)
		for _, e := range entries {
			out = append(out, e)
			if !e.IsDir {
				continue
			}
			sub, err := t.Tree(e.Name)
			if err != nil {
				return err
			}
			if err := walk(e.Path, sub); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk("", tree); err != nil {
		return nil, err
	}
	return out, nil
}

// sortEntries 按目录优先、名称不区分大小写排序。
func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

// languageSniffBytes 限制语言检测读取的文件头部大小，避免大文件被整体读入。
const languageSniffBytes = 128 << 10

// LanguageBytes 用 GitHub Linguist 的 Go 实现（go-enry）统计提交中各语言的字节数，
// 跳过 vendored、generated、documentation、二进制以及 prose/data 文件。
func LanguageBytes(commit *object.Commit) (map[string]int64, error) {
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	iter := tree.Files()
	defer iter.Close()

	bytesByLang := make(map[string]int64)
	err = iter.ForEach(func(f *object.File) error {
		path := f.Name
		// 先做纯路径判断，避免读取 third_party 等目录里的大量内容。
		if enry.IsVendor(path) || enry.IsDocumentation(path) || enry.IsDotFile(path) {
			return nil
		}
		content, err := readHead(f, languageSniffBytes)
		if err != nil {
			// 单个文件读取失败不应影响整体统计。
			return nil
		}
		if enry.IsBinary(content) || enry.IsGenerated(path, content) {
			return nil
		}
		lang := enry.GetLanguage(path, content)
		if lang == "" || lang == enry.OtherLanguage {
			return nil
		}
		switch enry.GetLanguageType(lang) {
		case enry.Prose, enry.Data:
			return nil
		}
		bytesByLang[lang] += f.Blob.Size
		return nil
	})
	if err != nil {
		return nil, err
	}
	return bytesByLang, nil
}

// readHead 读取文件开头最多 limit 字节，供语言识别使用。
func readHead(f *object.File, limit int64) ([]byte, error) {
	reader, err := f.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, limit))
}

// Tags 返回仓库的标签，按标签指向提交的时间从新到旧排序。
func Tags(repo *git.Repository) []TagInfo {
	refs, err := repo.Tags()
	if err != nil {
		return nil
	}
	var tags []TagInfo
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().Short()
		c, err := ResolveCommit(repo, name)
		if err != nil {
			return nil
		}
		tags = append(tags, TagInfo{Name: name, When: c.Committer.When})
		return nil
	})
	sort.Slice(tags, func(i, j int) bool { return tags[i].When.After(tags[j].When) })
	return tags
}

// Contributors 用 git shortlog 统计各作者的提交数（不含合并提交），按提交数倒序。
func Contributors(ctx context.Context, repoDir, ref string) ([]Contributor, error) {
	if ref == "" {
		ref = "HEAD"
	}
	cmd := exec.CommandContext(ctx, "git", "--git-dir", repoDir, "shortlog", "-sne", "--no-merges", ref)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var list []Contributor
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// 每行形如 "  12\tAlice <alice@example.com>"。
		countStr, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(countStr))
		if err != nil {
			continue
		}
		email := ""
		if i := strings.LastIndex(rest, " <"); i >= 0 && strings.HasSuffix(rest, ">") {
			email = rest[i+2 : len(rest)-1]
			rest = rest[:i]
		}
		list = append(list, Contributor{Name: strings.TrimSpace(rest), Email: email, Commits: n})
	}
	return list, nil
}

// ReadFile 读取提交中指定路径的文件内容。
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

// IsBinary 根据扩展名或内容中的 NUL 字节判断文件是否为二进制。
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

// Log 按提交时间倒序分页读取提交，返回当前页数据以及是否还有下一页。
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

// Commit 解析 ref 并返回单个提交的摘要信息。
func Commit(repo *git.Repository, ref string) (*CommitInfo, error) {
	c, err := ResolveCommit(repo, ref)
	if err != nil {
		return nil, err
	}
	info := commitInfo(c)
	return &info, nil
}

// commitInfo 把 go-git 的提交对象转换为页面展示所需的摘要结构。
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

// 日志输出的字段分隔符（ASCII 单元分隔符），避免与提交信息中的常规字符冲突。
const logFieldSep = "\x1f"

// LastCommits 返回目录内各路径最近一次被改动的提交，key 为传入的路径。
// 只遍历到所有路径都有结果为止，避免扫描完整历史。
func LastCommits(ctx context.Context, repoDir, commitHash string, paths []string) (map[string]CommitInfo, error) {
	found := make(map[string]CommitInfo, len(paths))
	if len(paths) == 0 {
		return found, nil
	}

	args := []string{
		"-c", "core.quotePath=false",
		"--git-dir", repoDir,
		"log", "--format=%x01%H%x1f%at%x1f%an%x1f%s", "--name-only",
		commitHash, "--",
	}
	args = append(args, paths...)

	cmd := exec.CommandContext(ctx, "git", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		// 提前结束读取时关闭管道，让 git 尽快退出并被回收。
		_ = stdout.Close()
		_ = cmd.Wait()
	}()

	var cur CommitInfo
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, "\x01"); ok {
			cur = parseLogLine(rest)
			continue
		}
		if line == "" {
			continue
		}
		for _, p := range paths {
			if _, ok := found[p]; ok {
				continue
			}
			if line == p || strings.HasPrefix(line, p+"/") {
				found[p] = cur
			}
		}
		if len(found) == len(paths) {
			break
		}
	}
	return found, scanner.Err()
}

// LatestCommitInPath 返回指定路径（目录或文件）最近一次改动的提交；
// path 为空表示仓库根目录，直接返回当前 commit。
func LatestCommitInPath(ctx context.Context, repoDir string, commit *object.Commit, path string) (CommitInfo, error) {
	if path == "" {
		return commitInfo(commit), nil
	}
	found, err := LastCommits(ctx, repoDir, commit.Hash.String(), []string{path})
	if err != nil {
		return CommitInfo{}, err
	}
	if info, ok := found[path]; ok {
		return info, nil
	}
	return CommitInfo{}, ErrNotFound
}

// parseLogLine 解析 "%H%x1f%at%x1f%an%x1f%s" 格式的一行日志。
func parseLogLine(line string) CommitInfo {
	parts := strings.SplitN(line, logFieldSep, 4)
	if len(parts) < 4 {
		return CommitInfo{}
	}
	sec, _ := strconv.ParseInt(parts[1], 10, 64)
	short := parts[0]
	if len(short) > 7 {
		short = short[:7]
	}
	return CommitInfo{
		Hash:    parts[0],
		Short:   short,
		Subject: parts[3],
		Author:  parts[2],
		When:    time.Unix(sec, 0),
	}
}

// CommitCount 统计从指定提交可达的提交总数。
func CommitCount(ctx context.Context, repoDir, commitHash string) (int, error) {
	cmd := exec.CommandContext(ctx, "git", "--git-dir", repoDir, "rev-list", "--count", commitHash)
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Diff 用 git CLI 生成一次提交的 unified diff。contextLines 为变更行前后保留的上下文行数，
// 页面可据此折叠并逐步展开。合并提交不产生 diff，由调用方单独处理。
func Diff(ctx context.Context, repoDir, sha string, contextLines int) (string, error) {
	cmd := exec.CommandContext(ctx, "git",
		"--git-dir", repoDir,
		"show", "--no-color", "--format=", "--patch", "--find-renames", "--no-ext-diff",
		"--unified="+strconv.Itoa(contextLines), sha,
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
