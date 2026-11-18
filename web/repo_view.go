package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	enry "github.com/go-enry/go-enry/v2"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	highlighting "github.com/yuin/goldmark-highlighting/v2"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"sharerepo/internal/gitread"
	"sharerepo/internal/store"
)

var (
	markdown = goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
			highlighting.NewHighlighting(
				highlighting.WithFormatOptions(chromahtml.WithClasses(true)),
			),
		),
		// 允许 README 内嵌原始 HTML（如 <img>），输出仍会经过 bluemonday 清洗。
		goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
	)
	mdSanitizer = newMarkdownSanitizer()
)

func newMarkdownSanitizer() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	// Keep chroma's token classes so fenced code blocks stay highlighted.
	p.AllowAttrs("class").Matching(regexp.MustCompile(`^[a-z0-9 ]{1,40}$`)).OnElements("pre", "code", "span")
	return p
}

const (
	maxRenderSize = 1 << 20  // 1 MB for inline preview
	maxRawSize    = 50 << 20 // 50 MB for raw download
	commitPerPage = 25

	// diff 首屏保留的上下文行数、额外抓取用于折叠展开的上下文行数，
	// 以及每次点击展开按钮显示的上下文行数。
	diffKeepContext  = 3
	diffFetchContext = 100
	diffExpandStep   = 20
	diffMaxSize      = 2 << 20 // diff 超过 2MB 时退回默认上下文，避免页面过大
)

type repoView struct {
	BasePath      string
	PushURL       string
	RepoPath      string
	DefaultBranch string
	OwnerOnly     bool
	// VisitPing 非空时表示当前页面需要上报访客停留时长。
	VisitPing string
}

type viewer struct {
	Repo *store.Repo
	View *repoView
}

type repoHeader struct {
	Owner     string
	OwnerLink string
	Name      string
	BasePath  string
	Ref       string
	// Title 非空时按 GitHub 的仓库页样式渲染面包屑与大标题。
	Title string
	// Public 表示仓库存在有效的无密码分享链接，用于展示 Public/Private 标签。
	Public   bool
	Branches []branchSelectItem
}

// branchSelectItem 是分支选择器中的一项，Link 指向该分支在当前页签下的地址。
type branchSelectItem struct {
	Name   string
	Link   string
	Active bool
}

// crumb 是文件路径面包屑的一段；Repo 标记仓库名，Current 标记当前所在路径。
type crumb struct {
	Name    string
	Link    string
	Repo    bool
	Current bool
}

type treeEntryView struct {
	Name       string
	Link       string
	IsDir      bool
	Message    string
	CommitLink string
	When       string
	WhenISO    string
}

// fileTreeNode 是代码页左侧文件树的节点，目录节点附带展开后的子节点。
type fileTreeNode struct {
	Name     string
	Link     string
	IsDir    bool
	Active   bool
	Open     bool
	Children []fileTreeNode
}

// repoAside 是代码页右侧 GitHub 风格侧栏的数据。
type repoAside struct {
	Description      string
	Website          string
	WebsiteText      string
	HasReadme        bool
	License          string
	LicenseLink      string
	ActivityLink     string
	Releases         []releaseItem
	Contributors     []contributorItem
	ContributorCount int
	Languages        []languageItem
	// RepoID、CSRF 与 CanEdit 供所有者就地编辑 About。
	RepoID  int64
	CSRF    string
	CanEdit bool
}

// releaseItem 是侧栏 Releases 中的一个标签。
type releaseItem struct {
	Name   string
	Link   string
	When   string
	Latest bool
}

// contributorItem 是侧栏 Contributors 中的一个头像占位。
type contributorItem struct {
	Name    string
	Initial string
}

// languageItem 是侧栏 Languages 中的一种语言及其占比。
type languageItem struct {
	Name        string
	Color       string
	Percent     float64
	Offset      float64
	PercentText string
}

// latestCommitView 展示代码页顶部的最新提交摘要与提交总数。
type latestCommitView struct {
	Subject       string
	Author        string
	AuthorInitial string
	When          string
	WhenISO       string
	Short         string
	Link          string
	CommitCount   int
	CommitsLink   string
}

type fileViewData struct {
	HTML     template.HTML
	Binary   bool
	Markdown bool
	TooLarge bool
	SizeText string
	RawLink  string
	BackLink string
}

type treePageData struct {
	pageData
	Header     repoHeader
	Crumbs     []crumb
	ParentLink string
	Entries    []treeEntryView
	Latest     *latestCommitView
	File       *fileViewData
	Readme     template.HTML
	FileTree   []fileTreeNode
	Aside      *repoAside
	Empty      bool
	IsOwner    bool
	PushURL    string
}

type commitRow struct {
	Subject string
	Author  string
	When    string
	WhenRel string
	WhenISO string
	Short   string
	Link    string
}

// commitDay 是按提交日期分组后的一组提交。
type commitDay struct {
	Label   string
	Commits []commitRow
}

type commitsPageData struct {
	pageData
	Header   repoHeader
	Days     []commitDay
	PrevLink string
	NextLink string
	Empty    bool
}

// diffCell 是双栏 diff 中单侧的单元格；Kind 为 ctx / add / del / empty。
type diffCell struct {
	Kind   string
	LineNo int
	Text   string
}

// diffRow 是一行双栏 diff：左侧对应旧文件，右侧对应新文件。
type diffRow struct {
	Left  diffCell
	Right diffCell
	// Meta 非空时表示需横跨两栏展示的提示行（如 "\ No newline at end of file"）。
	Meta string
}

// diffChunk 是被折叠的一段上下文，点击展开按钮时整段显示。
type diffChunk struct {
	Rows []diffRow
	Gap  string
}

// diffGap 描述本块上方被折叠的上下文，以及头部展开按钮的形态。
type diffGap struct {
	// Merged 为 true 时间隙较窄，用一个上下双向箭头一次性展开全部；
	// 否则上下各一个按钮，每次展开 diffExpandStep 行。
	Merged  bool
	Lines   int
	UpGap   string
	DownGap string
	HasDown bool
}

type diffHunk struct {
	Header string
	Rows   []diffRow
	// Gap 非空表示本块头部之前存在隐藏上下文。
	Gap *diffGap
	// BeforeChunks 是本块头部之前的隐藏上下文（间隙靠近本块的一段）。
	BeforeChunks []diffChunk
	// AfterChunks 是本块末尾的隐藏上下文（间隙靠近本块的一段，或文件末尾）。
	AfterChunks []diffChunk
	// BottomGap 非空表示在块底部显示向下展开按钮（文件末尾或跨原始 hunk 的间隙）。
	BottomGap string
}

// diffStatBlocks 是文件头变更占比条的格数，与 GitHub 保持一致。
const diffStatBlocks = 5

type diffFile struct {
	Path    string
	OldPath string
	NewPath string
	// Status：""（普通改动）/ added / deleted / renamed / binary
	Status string
	Hunks  []diffHunk
	// Additions/Deletions 是本文件新增、删除的行数。
	Additions int
	Deletions int
	// StatBlocks 是文件头右上角的 5 格变更占比条：add / del / ""（中性）。
	StatBlocks [diffStatBlocks]string
	// Link 是文件头部路径跳转到本次提交中该文件内容的链接；删除的文件为空。
	Link string
}

type commitPageData struct {
	pageData
	Header  repoHeader
	Commit  commitRow
	Message string
	Diff    []diffFile
	// DiffTree 是变更文件组成的目录树，用于提交页左侧的文件导航。
	DiffTree []fileTreeNode
	IsMerge  bool
}

// repoLanding 是仓库地址的入口：所有者直接进入文件树，其他访问者按分享规则校验后进入只读文件树。
// 同一个仓库可以有多条分享，访问者通过解锁 Cookie 或链接中的密码匹配到具体的分享。
func (s *Server) repoLanding(w http.ResponseWriter, r *http.Request) {
	repo, shares, err := s.repoContext(r.Context(), r)
	switch {
	case repo == nil:
		s.notFound(w, r)
		return
	case s.isRepoOwner(r, repo):
		v := s.ownerViewer(repo)
		http.Redirect(w, r, v.View.treeLink(v.View.DefaultBranch, ""), http.StatusSeeOther)
		return
	case errors.Is(err, errShareInactive):
		s.shareGone(w, r)
		return
	case len(shares) == 0:
		s.repoNeedsLogin(w, r)
		return
	}

	base := repoBase(repo.OwnerUsername, repo.Name)
	if share := s.landingShare(r, shares); share != nil {
		http.Redirect(w, r, base+"/tree/"+url.PathEscape(share.DefaultBranch), http.StatusSeeOther)
		return
	}
	treeURL := base + "/tree/" + url.PathEscape(shares[0].DefaultBranch)
	d := shareGateData{
		pageData: s.newPage(r, "受保护的分享"),
		ShareURL: base,
		TreeURL:  treeURL,
	}
	s.rn.render(w, http.StatusOK, "gate", d)
}

func (s *Server) repoTree(w http.ResponseWriter, r *http.Request) {
	v, ok := s.repoViewer(w, r, true)
	if !ok {
		return
	}
	s.renderTree(w, r, v, v.View.OwnerOnly)
}

// renderTree 渲染仓库文件树；路径指向文件时改为渲染文件内容，仓库根目录还会附加 README。
func (s *Server) renderTree(w http.ResponseWriter, r *http.Request, v *viewer, isOwner bool) {
	repo, view := v.Repo, v.View
	ref := r.PathValue("ref")
	path := cleanRepoPath(r.URL.Query().Get("path"))

	d := treePageData{
		PushURL: view.PushURL,
		IsOwner: isOwner,
	}

	gr, err := gitread.Open(view.RepoPath)
	if err != nil {
		slog.Error("open repo", "err", err)
		s.notFound(w, r)
		return
	}
	commit, err := gitread.ResolveCommit(gr, ref)
	if err != nil {
		// 默认分支可能不存在（例如仓库只推送了 master），回退到实际存在的分支。
		want := ref
		if want == "" {
			want = view.DefaultBranch
		}
		if alt := gitread.DefaultBranch(gr, want); alt != ref {
			if c, altErr := gitread.ResolveCommit(gr, alt); altErr == nil {
				ref, commit, err = alt, c, nil
			}
		}
	}

	d.pageData = s.newPage(r, repo.Name)
	d.BodyClass = "repo-page"
	d.VisitPing = view.VisitPing
	d.Header = view.header(repo, ref, "code", s.repoIsPublic(r.Context(), repo.ID))
	if err != nil {
		// An empty repository has no commits yet.
		d.Empty = true
		s.rn.render(w, http.StatusOK, "tree", d)
		return
	}

	// 顶部提交栏展示当前浏览路径最近的一次提交，而不是整个分支的最新提交。
	if info, err := gitread.LatestCommitInPath(r.Context(), view.RepoPath, commit, path); err == nil {
		count, _ := gitread.CommitCount(r.Context(), view.RepoPath, commit.Hash.String())
		d.Latest = &latestCommitView{
			Subject:       info.Subject,
			Author:        info.Author,
			AuthorInitial: authorInitial(info.Author),
			When:          relativeTime(info.When),
			WhenISO:       info.When.Format(time.RFC3339),
			Short:         info.Short,
			Link:          view.commitLink(info.Hash),
			CommitCount:   count,
			CommitsLink:   view.commitsLink(ref, 0),
		}
	}

	// 进入目录或打开文件后，左侧展示完整文件树并展开当前路径所在分支。
	if path != "" {
		if tree, err := gitread.WalkTree(commit); err == nil {
			d.FileTree = buildFileTree(tree, view, ref, path)
			// 出现左侧文件树时内容区铺满屏幕，仓库首页仍保持原来的宽度上限。
			d.BodyClass = "repo-page repo-wide"
		}
	}

	entries, err := gitread.DirEntries(gr, commit, path)
	if err == nil {
		paths := make([]string, 0, len(entries))
		for _, e := range entries {
			paths = append(paths, e.Path)
		}
		lastCommits, _ := gitread.LastCommits(r.Context(), view.RepoPath, commit.Hash.String(), paths)
		for _, e := range entries {
			entry := treeEntryView{
				Name:  e.Name,
				Link:  view.treeLink(ref, e.Path),
				IsDir: e.IsDir,
			}
			if c, ok := lastCommits[e.Path]; ok {
				entry.Message = c.Subject
				entry.CommitLink = view.commitLink(c.Hash)
				entry.When = relativeTime(c.When)
				entry.WhenISO = c.When.Format(time.RFC3339)
			}
			d.Entries = append(d.Entries, entry)
		}
		d.Crumbs = buildCrumbs(repo, view, ref, path)
		if path != "" {
			// 在目录列表顶部提供「上一级目录」入口。
			d.ParentLink = view.treeLink(ref, parentPath(path))
		}
		if path == "" {
			if content, ok := readmeContent(gr, commit, entries); ok {
				d.Readme = renderMarkdown(content, view, ref)
			}
			// 仓库首页右侧展示 GitHub 风格的仓库概览。
			d.Aside = buildRepoAside(r.Context(), repo, view, ref, gr, commit, entries)
			d.Aside.CanEdit = isOwner
			d.Aside.CSRF = d.CSRF
		}
	} else {
		content, ferr := gitread.ReadFile(gr, commit, path)
		if ferr != nil {
			s.notFound(w, r)
			return
		}
		d.Crumbs = buildCrumbs(repo, view, ref, path)
		fv := buildFileView(content, baseName(path), view.treeLink(ref, parentPath(path)), view.rawLink(ref, path))
		// Markdown 文件与 README 一样渲染为 HTML，而不是以源码形式做语法高亮。
		if isMarkdownFile(path) && !fv.Binary && !fv.TooLarge {
			fv.HTML = renderMarkdown(content, view, ref)
			fv.Markdown = true
		}
		d.File = fv
	}

	s.rn.render(w, http.StatusOK, "tree", d)
}

func (s *Server) repoRaw(w http.ResponseWriter, r *http.Request) {
	v, ok := s.repoViewer(w, r, false)
	if !ok {
		return
	}
	s.renderRaw(w, r, v)
}

// renderRaw 输出原始文件内容：文本以内联形式预览，二进制以附件流形式下载。
func (s *Server) renderRaw(w http.ResponseWriter, r *http.Request, v *viewer) {
	view := v.View
	ref := r.PathValue("ref")
	path := cleanRepoPath(r.URL.Query().Get("path"))
	if path == "" {
		s.notFound(w, r)
		return
	}

	gr, err := gitread.Open(view.RepoPath)
	if err != nil {
		s.notFound(w, r)
		return
	}
	commit, err := gitread.ResolveCommit(gr, ref)
	if err != nil {
		s.notFound(w, r)
		return
	}
	content, err := gitread.ReadFile(gr, commit, path)
	if err != nil {
		s.notFound(w, r)
		return
	}
	if len(content) > maxRawSize {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}

	name := baseName(path)
	ctype := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	switch {
	case strings.HasPrefix(ctype, "image/"):
		// README 中的图片需要真实的图片 MIME 才能被 <img> 渲染；
		// SVG 被直接访问时可执行脚本，附加 sandbox CSP 防止存储型 XSS。
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	case gitread.IsBinary(name, content):
		w.Header().Set("Content-Type", "application/octet-stream")
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	w.Header().Set("Content-Disposition", "inline; filename=\""+name+"\"")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
}

func (s *Server) repoCommits(w http.ResponseWriter, r *http.Request) {
	v, ok := s.repoViewer(w, r, true)
	if !ok {
		return
	}
	s.renderCommits(w, r, v)
}

// renderCommits 分页展示某个 ref 的提交列表。
func (s *Server) renderCommits(w http.ResponseWriter, r *http.Request, v *viewer) {
	repo, view := v.Repo, v.View
	ref := r.PathValue("ref")
	page := parsePage(r.URL.Query().Get("page"))

	d := commitsPageData{
		pageData: s.newPage(r, repo.Name+" 提交"),
		Header:   view.header(repo, ref, "commits", s.repoIsPublic(r.Context(), repo.ID)),
	}
	d.Header.Title = "Commits"
	d.VisitPing = view.VisitPing

	gr, err := gitread.Open(view.RepoPath)
	if err != nil {
		s.notFound(w, r)
		return
	}
	commits, hasMore, err := gitread.Log(gr, ref, page, commitPerPage)
	if err != nil {
		d.Empty = true
		s.rn.render(w, http.StatusOK, "commits", d)
		return
	}

	// 按提交日期分组，同一天的提交合并到同一组；日期键使用提交自带的时区。
	var days []commitDay
	dayIndex := make(map[string]int)
	for _, c := range commits {
		row := commitRow{
			Subject: c.Subject,
			Author:  c.Author,
			When:    c.When.Format("2006-01-02 15:04"),
			WhenRel: relativeTime(c.When),
			WhenISO: c.When.Format(time.RFC3339),
			Short:   c.Short,
			Link:    view.commitLink(c.Hash),
		}
		key := c.When.Format("2006-01-02")
		if i, ok := dayIndex[key]; ok {
			days[i].Commits = append(days[i].Commits, row)
			continue
		}
		dayIndex[key] = len(days)
		days = append(days, commitDay{
			Label:   c.When.Format("2006年1月2日"),
			Commits: []commitRow{row},
		})
	}
	d.Days = days
	if page > 0 {
		d.PrevLink = view.commitsLink(ref, page-1)
	}
	if hasMore {
		d.NextLink = view.commitsLink(ref, page+1)
	}
	s.rn.render(w, http.StatusOK, "commits", d)
}

func (s *Server) repoCommit(w http.ResponseWriter, r *http.Request) {
	v, ok := s.repoViewer(w, r, true)
	if !ok {
		return
	}
	s.renderCommit(w, r, v)
}

// renderCommit 展示单次提交详情，并通过 git CLI 生成 diff（合并提交不生成）。
func (s *Server) renderCommit(w http.ResponseWriter, r *http.Request, v *viewer) {
	repo, view := v.Repo, v.View
	sha := r.PathValue("sha")

	gr, err := gitread.Open(view.RepoPath)
	if err != nil {
		s.notFound(w, r)
		return
	}
	commit, err := gitread.Commit(gr, sha)
	if err != nil {
		s.notFound(w, r)
		return
	}

	d := commitPageData{
		pageData: s.newPage(r, commit.Subject),
		Header:   view.header(repo, "", "commits", s.repoIsPublic(r.Context(), repo.ID)),
		Commit: commitRow{
			Subject: commit.Subject,
			Author:  commit.Author,
			When:    commit.When.Format("2006-01-02 15:04"),
			Short:   commit.Short,
			Link:    view.commitLink(commit.Hash),
		},
		Message: commit.Message,
		IsMerge: commit.IsMerge,
	}
	d.BodyClass = "repo-page repo-wide"
	d.VisitPing = view.VisitPing
	if !commit.IsMerge {
		text, err := gitread.Diff(r.Context(), view.RepoPath, commit.Hash, diffFetchContext)
		if err == nil && len(text) > diffMaxSize {
			// 超大 diff 退回默认上下文，避免响应体过大。
			text, err = gitread.Diff(r.Context(), view.RepoPath, commit.Hash, diffKeepContext)
		}
		if err != nil {
			slog.Error("commit diff", "err", err)
			d.Err = "无法生成这次提交的 diff"
		} else {
			d.Diff = parseDiff(text)
			// 文件头部的路径指向本次提交里的对应文件；删除的文件已不存在，保持纯文本。
			for i := range d.Diff {
				f := &d.Diff[i]
				if f.Status != "deleted" && f.NewPath != "" {
					f.Link = view.treeLink(commit.Hash, f.NewPath)
				}
			}
			d.DiffTree = buildDiffTree(d.Diff)
		}
	}
	s.rn.render(w, http.StatusOK, "commit", d)
}

// repoContext 解析路径中的仓库与仍有效的分享记录：repo 为 nil 表示仓库不存在，
// shares 为空且 err 为 nil 表示仓库从未分享，errShareInactive 表示分享已全部撤销或过期。
func (s *Server) repoContext(ctx context.Context, r *http.Request) (*store.Repo, []store.Share, error) {
	owner := r.PathValue("owner")
	name := strings.TrimSuffix(r.PathValue("repo"), ".git")

	repo, err := s.st.RepoByOwnerAndName(ctx, owner, name)
	if err != nil {
		return nil, nil, err
	}
	all, err := s.st.ListSharesByRepo(ctx, repo.ID)
	if err != nil {
		return repo, nil, err
	}
	shares := make([]store.Share, 0, len(all))
	for i := range all {
		if shareActive(&all[i]) {
			shares = append(shares, all[i])
		}
	}
	if len(all) > 0 && len(shares) == 0 {
		return repo, nil, errShareInactive
	}
	return repo, shares, nil
}

// isRepoOwner 判断当前登录用户是否是该仓库的所有者。
func (s *Server) isRepoOwner(r *http.Request, repo *store.Repo) bool {
	cu := currentUserFrom(r.Context())
	return cu != nil && repo.OwnerID == cu.User.ID
}

// ownerViewer 构造所有者的可管理视图，带推送地址与空仓库提示。
func (s *Server) ownerViewer(repo *store.Repo) *viewer {
	repoPath := s.git.Path(repo.OwnerID, repo.ID)
	view := &repoView{
		BasePath:      repoBase(repo.OwnerUsername, repo.Name),
		PushURL:       s.cfg.BaseURL + "/git/" + repo.OwnerUsername + "/" + repo.Name,
		RepoPath:      repoPath,
		DefaultBranch: s.effectiveBranch(repoPath, repo.DefaultBranch),
		OwnerOnly:     true,
	}
	return &viewer{Repo: repo, View: view}
}

// shareViewer 构造分享访问者的只读视图。
func (s *Server) shareViewer(repo *store.Repo) *viewer {
	repoPath := s.git.Path(repo.OwnerID, repo.ID)
	view := &repoView{
		BasePath:      repoBase(repo.OwnerUsername, repo.Name),
		RepoPath:      repoPath,
		DefaultBranch: s.effectiveBranch(repoPath, repo.DefaultBranch),
	}
	return &viewer{Repo: repo, View: view}
}

// repoViewer 返回仓库页面可用的视图：所有者拿到可管理视图，其他访问者需通过分享校验。
// track 为 true 时（HTML 页面）会创建或续期访客会话，原始文件下载不计入访客记录。
func (s *Server) repoViewer(w http.ResponseWriter, r *http.Request, track bool) (*viewer, bool) {
	repo, shares, err := s.repoContext(r.Context(), r)
	switch {
	case repo == nil:
		s.notFound(w, r)
		return nil, false
	case s.isRepoOwner(r, repo):
		return s.ownerViewer(repo), true
	case errors.Is(err, errShareInactive):
		s.shareGone(w, r)
		return nil, false
	case len(shares) == 0:
		s.repoNeedsLogin(w, r)
		return nil, false
	}

	share := s.landingShare(r, shares)
	if share == nil {
		http.Redirect(w, r, repoBase(repo.OwnerUsername, repo.Name), http.StatusSeeOther)
		return nil, false
	}
	v := s.shareViewer(repo)
	if track && s.beginVisit(w, r, repo, share) {
		v.View.VisitPing = v.View.BasePath + "/visit/ping"
	}
	return v, true
}

// repoNeedsLogin 处理仓库存在但没有可访问分享的情况：匿名访问引导登录，已登录的其他用户视为不存在。
func (s *Server) repoNeedsLogin(w http.ResponseWriter, r *http.Request) {
	if currentUserFrom(r.Context()) == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.notFound(w, r)
}

// effectiveBranch 返回仓库实际存在的默认分支，兼容只推送了 master 的仓库。
func (s *Server) effectiveBranch(repoPath, want string) string {
	gr, err := gitread.Open(repoPath)
	if err != nil {
		return want
	}
	return gitread.DefaultBranch(gr, want)
}

func (v *repoView) treeLink(ref, path string) string {
	if ref == "" {
		ref = v.DefaultBranch
	}
	link := v.BasePath + "/tree/" + url.PathEscape(ref)
	if path != "" {
		link += "?path=" + url.QueryEscape(path)
	}
	return link
}

func (v *repoView) rawLink(ref, path string) string {
	if ref == "" {
		ref = v.DefaultBranch
	}
	return v.BasePath + "/raw/" + url.PathEscape(ref) + "?path=" + url.QueryEscape(path)
}

func (v *repoView) commitLink(sha string) string {
	return v.BasePath + "/commit/" + url.PathEscape(sha)
}

func (v *repoView) commitsLink(ref string, page int) string {
	if ref == "" {
		ref = v.DefaultBranch
	}
	link := v.BasePath + "/commits/" + url.PathEscape(ref)
	if page > 0 {
		// 第一页不带参数，其余页码从 2 开始，与 GitHub 的地址保持一致。
		link += "?page=" + strconv.Itoa(page+1)
	}
	return link
}

func (v *repoView) header(repo *store.Repo, ref, active string, public bool) repoHeader {
	if ref == "" {
		ref = v.DefaultBranch
	}
	h := repoHeader{
		Owner:    repo.OwnerUsername,
		Name:     repo.Name,
		BasePath: v.BasePath,
		Ref:      ref,
		Public:   public,
	}
	if v.OwnerOnly {
		h.OwnerLink = "/" + url.PathEscape(repo.OwnerUsername)
	}
	if gr, err := gitread.Open(v.RepoPath); err == nil {
		for _, name := range gitread.Branches(gr) {
			link := v.treeLink(name, "")
			if active == "commits" {
				link = v.commitsLink(name, 0)
			}
			h.Branches = append(h.Branches, branchSelectItem{
				Name:   name,
				Link:   link,
				Active: name == ref,
			})
		}
	}
	return h
}

// 侧栏列表的长度上限，避免大仓库把代码首页撑得过长；协议文件只读取前 256 KB。
// 语言列表与 GitHub 一致，只展示前 3 种，其余汇总为 Other。
const (
	maxAsideReleases     = 5
	maxAsideContributors = 10
	maxAsideLanguages    = 3
	maxLicenseBytes      = 256 << 10
)

// buildRepoAside 汇总代码首页右侧的 About、Releases、Contributors 与 Languages 信息。
func buildRepoAside(ctx context.Context, repo *store.Repo, view *repoView, ref string, gr *git.Repository, commit *object.Commit, entries []gitread.Entry) *repoAside {
	aside := &repoAside{
		Description:  repo.Description,
		Website:      repo.Website,
		WebsiteText:  displayWebsite(repo.Website),
		ActivityLink: view.commitsLink(ref, 0),
		RepoID:       repo.ID,
	}

	// README 用于 About 里的锚点链接，协议文件顺带识别具体类型。
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		name := strings.ToLower(e.Name)
		if !aside.HasReadme && (name == "readme.md" || name == "readme.markdown") {
			aside.HasReadme = true
		}
		if aside.License == "" && isLicenseFile(name) {
			content, err := gitread.ReadFile(gr, commit, e.Path)
			if err != nil {
				continue
			}
			if len(content) > maxLicenseBytes {
				content = content[:maxLicenseBytes]
			}
			license := detectLicense(content)
			if license == "" {
				license = "View license"
			} else {
				license += " license"
			}
			aside.License = license
			aside.LicenseLink = view.treeLink(ref, e.Path)
		}
	}

	for _, tag := range gitread.Tags(gr) {
		if len(aside.Releases) >= maxAsideReleases {
			break
		}
		aside.Releases = append(aside.Releases, releaseItem{
			Name:   tag.Name,
			Link:   view.treeLink(tag.Name, ""),
			When:   relativeTime(tag.When),
			Latest: len(aside.Releases) == 0,
		})
	}

	contributors, err := gitread.Contributors(ctx, view.RepoPath, ref)
	if err != nil {
		slog.Error("list contributors", "repo", repo.Name, "err", err)
	} else {
		aside.ContributorCount = len(contributors)
		for i, c := range contributors {
			if i >= maxAsideContributors {
				break
			}
			aside.Contributors = append(aside.Contributors, contributorItem{
				Name:    c.Name,
				Initial: authorInitial(c.Name),
			})
		}
	}

	aside.Languages = languageStats(commit)
	return aside
}

// languageBytes 是语言占比统计的中间结果。
type languageBytes struct {
	name  string
	bytes int64
}

// languageStats 用 Linguist 的实现（go-enry）统计语言占比，展示前 3 种，其余合并为 Other。
func languageStats(commit *object.Commit) []languageItem {
	bytesByLang, err := gitread.LanguageBytes(commit)
	if err != nil {
		slog.Error("detect languages", "err", err)
		return nil
	}
	all := make([]languageBytes, 0, len(bytesByLang))
	var total int64
	for name, size := range bytesByLang {
		all = append(all, languageBytes{name: name, bytes: size})
		total += size
	}
	if total == 0 {
		return nil
	}
	sort.Slice(all, func(i, j int) bool { return all[i].bytes > all[j].bytes })

	var other int64
	if len(all) > maxAsideLanguages {
		for _, l := range all[maxAsideLanguages:] {
			other += l.bytes
		}
		all = all[:maxAsideLanguages]
	}
	if other > 0 {
		all = append(all, languageBytes{name: "Other", bytes: other})
	}

	items := make([]languageItem, 0, len(all))
	var offset float64
	for _, l := range all {
		pct := float64(l.bytes) / float64(total) * 100
		items = append(items, languageItem{
			Name:        l.name,
			Color:       languageColor(l.name),
			Percent:     pct,
			Offset:      offset,
			PercentText: formatPercent(pct),
		})
		offset += pct
	}
	return items
}

// formatPercent 与 GitHub 一致：占比达到 10% 时取整，其余保留一位小数。
func formatPercent(pct float64) string {
	if pct >= 10 {
		return fmt.Sprintf("%.0f%%", pct)
	}
	return fmt.Sprintf("%.1f%%", pct)
}

// languageColor 使用 Linguist 的语言配色；Other 用 GitHub 的浅灰。
func languageColor(name string) string {
	if name == "Other" {
		return "#d0d7de"
	}
	return enry.GetColor(name)
}

// displayWebsite 去掉协议与末尾斜杠，用于 About 里的网站链接文案。
func displayWebsite(raw string) string {
	if raw == "" {
		return ""
	}
	text := strings.TrimPrefix(raw, "https://")
	text = strings.TrimPrefix(text, "http://")
	return strings.TrimSuffix(text, "/")
}

// isLicenseFile 判断根目录文件是否是常见的许可证文件。
func isLicenseFile(name string) bool {
	switch name {
	case "license", "license.md", "license.txt", "licence", "licence.md", "copying", "copying.txt":
		return true
	}
	return strings.HasPrefix(name, "license-") || strings.HasPrefix(name, "license.")
}

// detectLicense 根据许可证正文识别常见协议；无法识别时返回空字符串。
func detectLicense(content []byte) string {
	text := strings.ToLower(string(content))
	switch {
	case strings.Contains(text, "gnu affero general public license"):
		return "AGPL-3.0"
	case strings.Contains(text, "gnu lesser general public license"):
		if strings.Contains(text, "version 3") {
			return "LGPL-3.0"
		}
		return "LGPL-2.1"
	case strings.Contains(text, "gnu general public license"):
		if strings.Contains(text, "version 3") {
			return "GPL-3.0"
		}
		return "GPL-2.0"
	case strings.Contains(text, "apache license") && strings.Contains(text, "version 2.0"):
		return "Apache-2.0"
	case strings.Contains(text, "mozilla public license version 2.0"):
		return "MPL-2.0"
	case strings.Contains(text, "eclipse public license") && strings.Contains(text, "2.0"):
		return "EPL-2.0"
	case strings.Contains(text, "mit license"),
		strings.Contains(text, "permission is hereby granted, free of charge") && strings.Contains(text, "above copyright notice"):
		return "MIT"
	case strings.Contains(text, "redistribution and use in source and binary forms"):
		if strings.Contains(text, "neither the name") {
			return "BSD-3-Clause"
		}
		return "BSD-2-Clause"
	case strings.Contains(text, "isc license"),
		strings.Contains(text, "permission to use, copy, modify, and/or distribute this software"):
		return "ISC"
	case strings.Contains(text, "this is free and unencumbered software released into the public domain"):
		return "Unlicense"
	case strings.Contains(text, "boost software license"):
		return "BSL-1.0"
	case strings.Contains(text, "cc0 1.0"):
		return "CC0-1.0"
	}
	return ""
}

// buildCrumbs 根据当前路径逐级生成面包屑导航。
func buildCrumbs(repo *store.Repo, view *repoView, ref, path string) []crumb {
	crumbs := []crumb{{Name: repo.Name, Link: view.treeLink(ref, ""), Repo: true}}
	if path == "" {
		return crumbs
	}
	acc := ""
	for _, part := range strings.Split(path, "/") {
		if part == "" {
			continue
		}
		acc = joinPath(acc, part)
		crumbs = append(crumbs, crumb{Name: part, Link: view.treeLink(ref, acc)})
	}
	crumbs[len(crumbs)-1].Current = true
	return crumbs
}

// buildFileTree 把深度优先的完整文件树转换为侧栏节点，
// 并展开当前路径本身及其所有祖先目录。
func buildFileTree(entries []gitread.Entry, view *repoView, ref, current string) []fileTreeNode {
	i := 0
	return buildFileTreeLevel(entries, &i, "", view, ref, current)
}

func buildFileTreeLevel(entries []gitread.Entry, idx *int, parent string, view *repoView, ref, current string) []fileTreeNode {
	var nodes []fileTreeNode
	for *idx < len(entries) {
		e := entries[*idx]
		if parentPath(e.Path) != parent {
			break
		}
		*idx = *idx + 1
		node := fileTreeNode{
			Name:   e.Name,
			Link:   view.treeLink(ref, e.Path),
			IsDir:  e.IsDir,
			Active: e.Path == current,
			Open:   e.IsDir && (e.Path == current || strings.HasPrefix(current, e.Path+"/")),
		}
		if e.IsDir {
			node.Children = buildFileTreeLevel(entries, idx, e.Path, view, ref, current)
		}
		nodes = append(nodes, node)
	}
	return nodes
}

// isMarkdownFile 判断路径是否是可渲染的 Markdown 文件。
func isMarkdownFile(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".md", ".markdown":
		return true
	}
	return false
}

// readmeContent 在目录条目中查找 README.md / README.markdown 并读取其内容。
func readmeContent(repo *git.Repository, commit *object.Commit, entries []gitread.Entry) ([]byte, bool) {
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		switch strings.ToLower(e.Name) {
		case "readme.md", "readme.markdown":
			content, err := gitread.ReadFile(repo, commit, e.Path)
			if err != nil || len(content) > 512<<10 {
				return nil, false
			}
			return content, true
		}
	}
	return nil, false
}

// buildFileView 决定文件如何展示：过大或二进制时只标记，文本则做语法高亮。
func buildFileView(content []byte, name, backLink, rawLink string) *fileViewData {
	fv := &fileViewData{
		SizeText: formatBytes(len(content)),
		RawLink:  rawLink,
		BackLink: backLink,
	}
	if len(content) > maxRenderSize {
		fv.TooLarge = true
		return fv
	}
	if gitread.IsBinary(name, content) {
		fv.Binary = true
		return fv
	}
	text := strings.ReplaceAll(string(content), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	fv.HTML = highlightSource(name, text)
	return fv
}

// hunkHeaderRe 匹配 "@@ -旧起点,行数 +新起点,行数 @@" 形式的 hunk 头。
var hunkHeaderRe = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parseDiff 把统一 diff 文本解析为按文件、按 hunk 组织的双栏结构：
// 连续的删除行与新增行按顺序左右配对，多出的行在另一侧留空。
func parseDiff(text string) []diffFile {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}

	var (
		files []diffFile
		cur   *diffFile
		hunk  *diffHunk
		oldNo int
		newNo int
		dels  []diffCell
		adds  []diffCell
	)

	flush := func() {
		if hunk == nil {
			dels, adds = nil, nil
			return
		}
		n := len(dels)
		if len(adds) > n {
			n = len(adds)
		}
		for i := 0; i < n; i++ {
			row := diffRow{
				Left:  diffCell{Kind: "empty"},
				Right: diffCell{Kind: "empty"},
			}
			if i < len(dels) {
				row.Left = dels[i]
			}
			if i < len(adds) {
				row.Right = adds[i]
			}
			hunk.Rows = append(hunk.Rows, row)
		}
		dels, adds = nil, nil
	}

	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			files = append(files, diffFile{})
			cur = &files[len(files)-1]
			hunk = nil
			cur.OldPath, cur.NewPath = gitHeaderPaths(line)
			continue
		}
		if cur == nil {
			continue
		}

		if strings.HasPrefix(line, "@@") {
			flush()
			oldNo, newNo = hunkStarts(line)
			cur.Hunks = append(cur.Hunks, diffHunk{Header: line})
			hunk = &cur.Hunks[len(cur.Hunks)-1]
			continue
		}

		if hunk == nil {
			switch {
			case strings.HasPrefix(line, "new file mode"):
				cur.Status = "added"
			case strings.HasPrefix(line, "deleted file mode"):
				cur.Status = "deleted"
			case strings.HasPrefix(line, "rename from "):
				cur.Status = "renamed"
				cur.OldPath = strings.TrimPrefix(line, "rename from ")
			case strings.HasPrefix(line, "rename to "):
				cur.Status = "renamed"
				cur.NewPath = strings.TrimPrefix(line, "rename to ")
			case strings.HasPrefix(line, "Binary files"):
				cur.Status = "binary"
			case strings.HasPrefix(line, "--- "):
				cur.OldPath = stripDiffPath(strings.TrimPrefix(line, "--- "))
			case strings.HasPrefix(line, "+++ "):
				cur.NewPath = stripDiffPath(strings.TrimPrefix(line, "+++ "))
			}
			continue
		}

		if line == "" {
			continue
		}
		switch line[0] {
		case '-':
			dels = append(dels, diffCell{Kind: "del", LineNo: oldNo, Text: line[1:]})
			oldNo++
			cur.Deletions++
		case '+':
			adds = append(adds, diffCell{Kind: "add", LineNo: newNo, Text: line[1:]})
			newNo++
			cur.Additions++
		case ' ':
			flush()
			text := line[1:]
			hunk.Rows = append(hunk.Rows, diffRow{
				Left:  diffCell{Kind: "ctx", LineNo: oldNo, Text: text},
				Right: diffCell{Kind: "ctx", LineNo: newNo, Text: text},
			})
			oldNo++
			newNo++
		case '\\':
			flush()
			hunk.Rows = append(hunk.Rows, diffRow{Meta: line})
		}
	}
	flush()

	for i := range files {
		files[i].Path = diffFilePath(&files[i])
		hunks := make([]diffHunk, 0, len(files[i].Hunks))
		for hi, h := range files[i].Hunks {
			hunks = append(hunks, splitHunk(h, i, hi)...)
		}
		files[i].Hunks = hunks
	}

	maxChange := 0
	for _, f := range files {
		if n := f.Additions + f.Deletions; n > maxChange {
			maxChange = n
		}
	}
	for i := range files {
		files[i].StatBlocks = buildDiffStatBlocks(files[i].Additions, files[i].Deletions, maxChange)
	}
	return files
}

// buildDiffStatBlocks 生成文件头右上角的 5 格变更占比条，仿照 GitHub：
// 先按整个 diff 的最大变更量缩放该文件占几格（至少 1 格），
// 再按新增、删除行数比例把这几格分成绿色与红色，剩余补中性色；
// 有变更的一侧至少占一格，避免小改动按比例取整后整条都是空白。
func buildDiffStatBlocks(additions, deletions, maxChange int) [diffStatBlocks]string {
	var blocks [diffStatBlocks]string
	total := additions + deletions
	if total == 0 || maxChange <= 0 {
		return blocks
	}

	filled := (total*diffStatBlocks + maxChange/2) / maxChange
	if filled < 1 {
		filled = 1
	}
	if filled > diffStatBlocks {
		filled = diffStatBlocks
	}

	green := additions * filled / total
	red := deletions * filled / total
	if additions > 0 && green == 0 {
		green = 1
	}
	if deletions > 0 && red == 0 {
		red = 1
	}

	for i := 0; i < green+red && i < diffStatBlocks; i++ {
		if i < green {
			blocks[i] = "add"
		} else {
			blocks[i] = "del"
		}
	}
	return blocks
}

// buildDiffTree 把变更文件路径组织成目录树，供提交页左侧的文件导航复用仓库文件树样式。
// 与 GitHub 一致，只有一个子目录且没有文件的目录链会合并成一行（如 include/storage/disk）。
func buildDiffTree(files []diffFile) []fileTreeNode {
	type dirNode struct {
		dirs  map[string]*dirNode
		files []fileTreeNode
	}
	root := &dirNode{dirs: map[string]*dirNode{}}
	for i, f := range files {
		// 重命名文件的 Path 是「旧 → 新」的展示文案，入树时取实际存在的一侧路径。
		p := f.NewPath
		if p == "" {
			p = f.OldPath
		}
		if p == "" {
			continue
		}
		parts := strings.Split(p, "/")
		node := root
		for _, part := range parts[:len(parts)-1] {
			next, ok := node.dirs[part]
			if !ok {
				next = &dirNode{dirs: map[string]*dirNode{}}
				node.dirs[part] = next
			}
			node = next
		}
		node.files = append(node.files, fileTreeNode{
			Name: parts[len(parts)-1],
			Link: "#diff-" + strconv.Itoa(i),
		})
	}

	var walk func(d *dirNode) []fileTreeNode
	walk = func(d *dirNode) []fileTreeNode {
		names := make([]string, 0, len(d.dirs))
		for name := range d.dirs {
			names = append(names, name)
		}
		sort.Strings(names)

		nodes := make([]fileTreeNode, 0, len(names)+len(d.files))
		for _, name := range names {
			child := d.dirs[name]
			for len(child.files) == 0 && len(child.dirs) == 1 {
				var only string
				for n := range child.dirs {
					only = n
				}
				name += "/" + only
				child = child.dirs[only]
			}
			nodes = append(nodes, fileTreeNode{
				Name:     name,
				IsDir:    true,
				Open:     true,
				Children: walk(child),
			})
		}
		sort.Slice(d.files, func(i, j int) bool { return d.files[i].Name < d.files[j].Name })
		return append(nodes, d.files...)
	}
	return walk(root)
}

// splitHunk 按 GitHub 的规则把一个 hunk 拆成若干小块：相距超过 2*diffKeepContext
// 行上下文的变更属于不同小块；每块只保留变更行附近的 diffKeepContext 行上下文，
// 其余上下文按 diffExpandStep 行一段折叠，交给页面上的展开按钮逐段显示。
func splitHunk(h diffHunk, fileIdx, hunkIdx int) []diffHunk {
	suffix := hunkSuffix(h.Header)

	var changes []int
	for i, row := range h.Rows {
		if row.Left.Kind == "del" || row.Right.Kind == "add" {
			changes = append(changes, i)
		}
	}
	if len(changes) == 0 {
		h.Header = diffHunkHeader(h.Rows, suffix)
		return []diffHunk{h}
	}

	// 把变更行按间隔分组，间隔不超过 2*diffKeepContext 行上下文时视为同一块，
	// 与 git -U3 合并 hunk 的规则一致。
	type group struct{ first, last int }
	groups := []group{{changes[0], changes[0]}}
	for _, idx := range changes[1:] {
		g := &groups[len(groups)-1]
		if idx-g.last-1 <= 2*diffKeepContext {
			g.last = idx
			continue
		}
		groups = append(groups, group{idx, idx})
	}

	type span struct{ start, end int }
	spans := make([]span, len(groups))
	for i, g := range groups {
		start := g.first - diffKeepContext
		if start < 0 {
			start = 0
		}
		end := g.last + 1 + diffKeepContext
		if end > len(h.Rows) {
			end = len(h.Rows)
		}
		spans[i] = span{start, end}
	}

	blocks := make([]diffHunk, len(groups))
	for i := range groups {
		blocks[i].Rows = h.Rows[spans[i].start:spans[i].end]
	}

	// 第一块上方的隐藏上下文：头部只显示向上展开按钮。
	if above := h.Rows[:spans[0].start]; len(above) > 0 {
		id := gapID(fileIdx, hunkIdx, 0, "b")
		blocks[0].Gap = &diffGap{Lines: len(above), UpGap: id}
		blocks[0].BeforeChunks = chunkRowsFromEnd(above, id)
	}

	// 相邻两块之间的隐藏上下文：间隙较窄时在下一块头部合并为一颗上下按钮，
	// 一次性展开全部；间隙较大时保留上下两颗按钮，分别从两端分段展开。
	for i := 1; i < len(groups); i++ {
		gap := h.Rows[spans[i-1].end:spans[i].start]
		if len(gap) == 0 {
			continue
		}
		if len(gap) <= diffExpandStep {
			id := gapID(fileIdx, hunkIdx, i-1, "a")
			blocks[i-1].AfterChunks = chunkRows(gap, id)
			blocks[i].Gap = &diffGap{Merged: true, Lines: len(gap), UpGap: id}
			continue
		}
		cut := len(gap) / 2
		downID := gapID(fileIdx, hunkIdx, i-1, "a")
		blocks[i-1].AfterChunks = chunkRows(gap[:cut], downID)
		upID := gapID(fileIdx, hunkIdx, i, "b")
		blocks[i].Gap = &diffGap{
			Lines:   len(gap),
			UpGap:   upID,
			DownGap: downID,
			HasDown: true,
		}
		blocks[i].BeforeChunks = chunkRowsFromEnd(gap[cut:], upID)
	}

	// 本块之后没有下一块可承载按钮（文件末尾或跨原始 hunk）时，在块底部放向下展开按钮。
	last := len(groups) - 1
	if below := h.Rows[spans[last].end:]; len(below) > 0 {
		id := gapID(fileIdx, hunkIdx, last, "t")
		blocks[last].AfterChunks = chunkRows(below, id)
		blocks[last].BottomGap = id
	}

	for i := range blocks {
		// 只有第一块与原始 hunk 起点一致时，原始 hunk 头的函数上下文才有效；
		// 拆分出的其他块起点不同，保留原后缀会指向错误的行。
		blockSuffix := ""
		if i == 0 {
			if rawStart, _ := hunkStarts(h.Header); firstOldLine(blocks[i].Rows) == rawStart {
				blockSuffix = suffix
			}
		}
		blocks[i].Header = diffHunkHeader(blocks[i].Rows, blockSuffix)
	}
	return blocks
}

// firstOldLine 返回块内第一条旧文件行号，用于判断是否与原始 hunk 起点一致。
func firstOldLine(rows []diffRow) int {
	for _, row := range rows {
		if row.Left.Kind == "ctx" || row.Left.Kind == "del" {
			return row.Left.LineNo
		}
	}
	return 0
}

// gapID 为每组隐藏上下文生成唯一的标识，供前端按 gap 分批展开。
func gapID(fileIdx, hunkIdx, groupIdx int, dir string) string {
	return "f" + strconv.Itoa(fileIdx) + "h" + strconv.Itoa(hunkIdx) +
		"g" + strconv.Itoa(groupIdx) + dir
}

// diffHunkHeader 按小块的可见行重新生成 "@@ -旧范围 +新范围 @@"，
// 行范围只统计 -U3 等价的三行上下文，与 GitHub 展示的 hunk 头一致。
func diffHunkHeader(rows []diffRow, suffix string) string {
	oldStart, newStart := 0, 0
	oldCount, newCount := 0, 0
	minOld, minNew := 0, 0
	for _, row := range rows {
		if row.Meta != "" {
			continue
		}
		if row.Left.Kind == "ctx" || row.Left.Kind == "del" {
			if row.Left.LineNo > 0 && (minOld == 0 || row.Left.LineNo < minOld) {
				minOld = row.Left.LineNo
			}
			if oldCount == 0 {
				oldStart = row.Left.LineNo
			}
			oldCount++
		}
		if row.Right.Kind == "ctx" || row.Right.Kind == "add" {
			if row.Right.LineNo > 0 && (minNew == 0 || row.Right.LineNo < minNew) {
				minNew = row.Right.LineNo
			}
			if newCount == 0 {
				newStart = row.Right.LineNo
			}
			newCount++
		}
	}
	// 全是新增或全是删除时，git 用变更位置的前一行作为另一侧的起点（0 表示文件开头）。
	if oldCount == 0 && minNew > 0 {
		oldStart = minNew - 1
	}
	if newCount == 0 && minOld > 0 {
		newStart = minOld - 1
	}
	return "@@ -" + hunkRange(oldStart, oldCount) + " +" + hunkRange(newStart, newCount) + " @@" + suffix
}

// hunkRange 按 git 的格式输出行范围：单行时省略 ",1"。
func hunkRange(start, count int) string {
	if count == 1 {
		return strconv.Itoa(start)
	}
	return strconv.Itoa(start) + "," + strconv.Itoa(count)
}

// hunkSuffix 取出 hunk 头末尾的函数上下文（如 "@@ ... @@ func name" 中的 " func name"）。
func hunkSuffix(header string) string {
	if i := strings.Index(header, " @@"); i >= 0 {
		return header[i+3:]
	}
	return ""
}

// chunkRows 把上下文按 diffExpandStep 行切分，每段对应一次「展开」点击。
func chunkRows(rows []diffRow, gap string) []diffChunk {
	chunks := make([]diffChunk, 0, (len(rows)+diffExpandStep-1)/diffExpandStep)
	for i := 0; i < len(rows); i += diffExpandStep {
		end := i + diffExpandStep
		if end > len(rows) {
			end = len(rows)
		}
		chunks = append(chunks, diffChunk{Rows: rows[i:end], Gap: gap})
	}
	return chunks
}

// chunkRowsFromEnd 从靠近 hunk 的一端开始分段，保证「向上展开」首次就显示完整一段。
func chunkRowsFromEnd(rows []diffRow, gap string) []diffChunk {
	chunks := make([]diffChunk, 0, (len(rows)+diffExpandStep-1)/diffExpandStep)
	for end := len(rows); end > 0; end -= diffExpandStep {
		start := end - diffExpandStep
		if start < 0 {
			start = 0
		}
		chunks = append(chunks, diffChunk{Rows: rows[start:end], Gap: gap})
	}
	for i, j := 0, len(chunks)-1; i < j; i, j = i+1, j-1 {
		chunks[i], chunks[j] = chunks[j], chunks[i]
	}
	return chunks
}

// gitHeaderPaths 从 "diff --git a/x b/y" 中拆出新旧路径。
func gitHeaderPaths(line string) (string, string) {
	rest := strings.TrimPrefix(line, "diff --git ")
	if i := strings.Index(rest, " b/"); i >= 0 {
		return stripDiffPath(rest[:i]), stripDiffPath(rest[i+1:])
	}
	return "", ""
}

// stripDiffPath 去掉 diff 路径的 a/、b/ 前缀；/dev/null 表示该侧文件不存在。
func stripDiffPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")
}

// hunkStarts 解析 hunk 头中的旧、新起始行号。
func hunkStarts(line string) (int, int) {
	m := hunkHeaderRe.FindStringSubmatch(line)
	if m == nil {
		return 0, 0
	}
	oldNo, _ := strconv.Atoi(m[1])
	newNo, _ := strconv.Atoi(m[2])
	return oldNo, newNo
}

// diffFilePath 决定文件标题的展示路径：重命名展示 "旧 → 新"，其余取存在的一侧。
func diffFilePath(f *diffFile) string {
	switch f.Status {
	case "added":
		return f.NewPath
	case "deleted":
		return f.OldPath
	case "renamed":
		if f.OldPath != "" && f.NewPath != "" && f.OldPath != f.NewPath {
			return f.OldPath + " → " + f.NewPath
		}
	}
	if f.NewPath != "" {
		return f.NewPath
	}
	return f.OldPath
}

// renderMarkdown 把 Markdown 渲染为 HTML，并用 bluemonday 清洗后再输出，避免 XSS。
// README 中的相对图片路径会改写为仓库 raw 链接，否则浏览器会把它拼到当前页面路径上导致 404。
func renderMarkdown(src []byte, view *repoView, ref string) template.HTML {
	doc := markdown.Parser().Parse(text.NewReader(src))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		img, ok := n.(*ast.Image)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}
		img.Destination = resolveImageSrc(img.Destination, view, ref)
		return ast.WalkContinue, nil
	})

	var buf bytes.Buffer
	if err := markdown.Renderer().Render(&buf, src, doc); err != nil {
		return ""
	}
	sanitized := mdSanitizer.SanitizeBytes(buf.Bytes())
	return template.HTML(rewriteHTMLImages(sanitized, view, ref))
}

// rewriteHTMLImages 处理 README 里手写的 <img> 标签，把它们与 Markdown 图片一样改写为 raw 链接。
func rewriteHTMLImages(src []byte, view *repoView, ref string) []byte {
	ctx := &xhtml.Node{Type: xhtml.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := xhtml.ParseFragment(bytes.NewReader(src), ctx)
	if err != nil {
		return src
	}
	for _, n := range nodes {
		walkHTMLImages(n, view, ref)
	}
	var buf bytes.Buffer
	for _, n := range nodes {
		if err := xhtml.Render(&buf, n); err != nil {
			return src
		}
	}
	return buf.Bytes()
}

func walkHTMLImages(n *xhtml.Node, view *repoView, ref string) {
	if n.Type == xhtml.ElementNode && n.Data == "img" {
		for i, a := range n.Attr {
			if strings.EqualFold(a.Key, "src") {
				n.Attr[i].Val = string(resolveImageSrc([]byte(a.Val), view, ref))
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkHTMLImages(c, view, ref)
	}
}

// resolveImageSrc 把 README 里以仓库为基准的相对图片地址（含 /xxx）转换为 raw 链接；
// 外链、协议相对地址与空地址保持原样。
func resolveImageSrc(dest []byte, view *repoView, ref string) []byte {
	raw := string(dest)
	if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "//") {
		return dest
	}
	// 已经指向本站 raw 链接的图片（Markdown 图片已在上一步改写）不再重复处理。
	if strings.HasPrefix(raw, view.BasePath+"/") {
		return dest
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return dest
	}
	p := cleanRepoPath(u.Path)
	if p == "" {
		return dest
	}
	return []byte(view.rawLink(ref, p))
}

// parsePage 解析 ?page= 参数，页码与 GitHub 一样从 1 开始，返回内部从 0 开始的序号。
func parsePage(raw string) int {
	page, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || page < 1 || page > 10000 {
		return 0
	}
	return page - 1
}

// cleanRepoPath 清理用户传入的仓库内路径：去掉首尾斜杠、空段与 "."，遇到 ".." 直接拒绝。
func cleanRepoPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, "/")
	if p == "" {
		return ""
	}
	parts := make([]string, 0, 8)
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return ""
		}
		parts = append(parts, seg)
	}
	return strings.Join(parts, "/")
}

func baseName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

func parentPath(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// authorInitial 取作者名首字符，用作提交栏头像占位。
func authorInitial(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "?"
	}
	return strings.ToUpper(string([]rune(name)[0]))
}

// relativeTime 把提交时间转换为「刚刚 / N 分钟前 / N 天前」等相对描述。
func relativeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " 分钟前"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " 小时前"
	case d < 30*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/24)) + " 天前"
	case d < 365*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/24/30)) + " 个月前"
	default:
		return strconv.Itoa(int(d.Hours()/24/365)) + " 年前"
	}
}

func formatBytes(n int) string {
	switch {
	case n < 1024:
		return strconv.Itoa(n) + " B"
	case n < 1<<20:
		return strconv.FormatFloat(float64(n)/1024, 'f', 1, 64) + " KB"
	default:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	}
}
