package web

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestRenderCommitPreviewTmp(t *testing.T) {
	r, err := newRenderer()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("diff --git a/a.go b/a.go\nindex 111..222 100644\n--- a/a.go\n+++ b/a.go\n@@ -40,61 +40,61 @@\n")
	for i := 47; i <= 70; i++ {
		fmt.Fprintf(&b, " before line %d\n", i)
	}
	b.WriteString("-old changed line\n+new changed line\n")
	for i := 71; i <= 100; i++ {
		fmt.Fprintf(&b, " after line %d\n", i)
	}
	d := commitPageData{
		pageData: pageData{Title: "展开按钮验证"},
		Header:   repoHeader{Owner: "alice", Name: "demo", BasePath: "/alice/demo", DefaultBranch: "main", Active: "commits"},
		Commit:   commitRow{Subject: "展开按钮验证", Author: "alice", When: "2026-11-11 10:00", Short: "abc1234"},
		Diff:     parseDiff(b.String()),
	}
	h := d.Diff[0].Hunks[0]
	t.Logf("visible=%d beforeChunks=%d(len %d,%d) afterChunks=%d(len %d,%d)",
		len(h.Rows), len(h.BeforeChunks), len(h.BeforeChunks[0].Rows), len(h.BeforeChunks[1].Rows),
		len(h.AfterChunks), len(h.AfterChunks[0].Rows), len(h.AfterChunks[1].Rows))

	f, err := os.Create("/tmp/diffpreview/index.html")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := r.pages["commit"].ExecuteTemplate(f, "layout", d); err != nil {
		t.Fatal(err)
	}
}
