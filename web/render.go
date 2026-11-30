package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
)

//go:embed templates/*.html templates/partials/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// staticVersion 汇总静态资源的内容哈希，供模板拼出带版本号的 URL，
// 这样升级二进制后浏览器会请求新地址而不是继续使用最长 10 分钟的旧缓存。
// fsys 是包含 static/ 子目录的文件系统根，生产为内嵌资源，开发为 web/ 目录。
func staticVersion(fsys fs.FS) string {
	h := sha256.New()
	for _, name := range []string{"app.css", "app.js", "favicon.png", "logo.png"} {
		data, err := fs.ReadFile(fsys, "static/"+name)
		if err != nil {
			slog.Warn("read static asset", "asset", name, "err", err)
			continue
		}
		h.Write([]byte(name))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

var pageNames = []string{
	"index", "login", "register", "dashboard", "tree", "commits", "commit",
	"settings", "gate", "notfound",
}

type renderer struct {
	fsys  fs.FS
	dev   bool
	pages map[string]*template.Template
}

// newRenderer 为每个页面单独解析「布局 + 局部模板 + 页面模板」，避免不同页面的模板块互相覆盖。
// dev 为 true 时模板从磁盘目录读取，并在每次渲染前重新解析，改 HTML 后刷新浏览器即生效。
func newRenderer(fsys fs.FS, dev bool) (*renderer, error) {
	r := &renderer{fsys: fsys, dev: dev, pages: make(map[string]*template.Template, len(pageNames))}
	for _, page := range pageNames {
		t, err := parsePageTemplates(fsys, page)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", page, err)
		}
		r.pages[page] = t
	}
	return r, nil
}

func parsePageTemplates(fsys fs.FS, page string) (*template.Template, error) {
	return template.ParseFS(
		fsys,
		"templates/layout.html",
		"templates/partials/*.html",
		"templates/"+page+".html",
	)
}

// render 输出指定页面；页面名未知或模板执行失败时记录日志并返回错误状态。
func (r *renderer) render(w http.ResponseWriter, status int, page string, data any) {
	t, ok := r.pages[page]
	if !ok {
		http.Error(w, "unknown page", http.StatusInternalServerError)
		return
	}
	if r.dev {
		var err error
		if t, err = parsePageTemplates(r.fsys, page); err != nil {
			slog.Error("parse template", "page", page, "err", err)
			http.Error(w, "template error", http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, "layout", data); err != nil {
		slog.Error("render failed", "page", page, "err", err)
	}
}
