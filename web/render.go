package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
)

//go:embed templates/*.html templates/partials/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// staticVersion 汇总内嵌静态资源的内容哈希，供模板拼出带版本号的 URL，
// 这样升级二进制后浏览器会请求新地址而不是继续使用最长 10 分钟的旧缓存。
func staticVersion() string {
	h := sha256.New()
	for _, name := range []string{"app.css", "app.js", "favicon.svg"} {
		data, err := staticFS.ReadFile("static/" + name)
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
	pages map[string]*template.Template
}

// newRenderer 为每个页面单独解析「布局 + 局部模板 + 页面模板」，避免不同页面的模板块互相覆盖。
func newRenderer() (*renderer, error) {
	r := &renderer{pages: make(map[string]*template.Template, len(pageNames))}
	for _, page := range pageNames {
		t, err := template.ParseFS(
			templateFS,
			"templates/layout.html",
			"templates/partials/*.html",
			"templates/"+page+".html",
		)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", page, err)
		}
		r.pages[page] = t
	}
	return r, nil
}

// render 输出指定页面；页面名未知或模板执行失败时记录日志并返回错误状态。
func (r *renderer) render(w http.ResponseWriter, status int, page string, data any) {
	t, ok := r.pages[page]
	if !ok {
		http.Error(w, "unknown page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, "layout", data); err != nil {
		slog.Error("render failed", "page", page, "err", err)
	}
}
