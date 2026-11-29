package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

func TestArticleDetail(t *testing.T) {
	db, _ := webFixture(t)
	handler := siteHandler(db, "", fetch.Options{})
	const valid = "flowchart LR\nA[開始] --> B[終了]"
	const unsafe = "flowchart LR\nA[<script>alert(1)</script>] --> B"
	for _, tc := range []struct {
		name, diagram string
		render        bool
	}{
		{"図あり", valid, true},
		{"図なし", "", false},
		{"未検証の図", unsafe, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			article, err := store.SaveArticle(t.Context(), db, store.Article{
				Title: "記事 <詳細>", URL: "https://example.com/" + fmt.Sprint(len(tc.diagram)),
				SourceID: 1, Tags: []string{"Go", "タグ"},
			}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.FinishSummary(t.Context(), db, article.ArticleID, "記事の要約", tc.diagram != "", tc.diagram); err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/articles/%d", article.ArticleID)
			page := adminGET(handler, path)
			body := page.Body.String()
			if page.Code != http.StatusOK {
				t.Fatalf("記事詳細: %d", page.Code)
			}
			for _, want := range []string{
				`<h1><a href="` + fmt.Sprintf("https://example.com/%d", len(tc.diagram)) + `">記事 &lt;詳細&gt;</a></h1>`,
				"ソース: 巡回元", "タグ: Go、タグ", "記事の要約",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("詳細画面に %q がありません", want)
				}
			}
			if hasDiagram := strings.Contains(body, `<pre class="mermaid">`); hasDiagram != (tc.diagram != "") {
				t.Error("図の表示条件が不正です")
			}
			if tc.diagram == unsafe && (!strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(body, "<script>")) {
				t.Error("未検証の図がエスケープされていません")
			}
			policy := siteCSP
			if tc.render {
				policy = diagramCSP
				if !strings.Contains(body, "flowchart LR") ||
					strings.Count(body, "<script") != 2 ||
					!strings.Contains(body, `<script src="/static/mermaid.min.js" defer></script>`) ||
					!strings.Contains(body, `<script src="/static/diagram.js" defer></script>`) {
					t.Error("図または外部ファイルからのスクリプト読み込みがありません")
				}
			} else if strings.Contains(body, "<script") {
				t.Error("描画対象外のページがスクリプトを読み込んでいます")
			}
			if csp := page.Header().Get("Content-Security-Policy"); csp != policy ||
				strings.Contains(csp, "://") || !strings.Contains(csp, "script-src 'self';") {
				t.Errorf("不正なCSP: %s", csp)
			}
		})
	}
	for _, path := range []string{"/articles/999", "/articles/0", "/articles/invalid"} {
		webRequest(t, handler, http.MethodGet, path, http.StatusNotFound)
	}
}

func TestArticleStaticAndFallback(t *testing.T) {
	db, _ := webFixture(t)
	handler := siteHandler(db, "", fetch.Options{})
	for _, name := range []string{"diagram.js", "mermaid.min.js"} {
		page := adminGET(handler, "/static/"+name)
		if page.Code != http.StatusOK || page.Header().Get("Content-Type") != "text/javascript; charset=utf-8" {
			t.Fatalf("%s の配信: %d, %v", name, page.Code, page.Header())
		}
		if name == "mermaid.min.js" {
			checksums, err := articleAssets.ReadFile("static/mermaid.SHA256SUMS")
			hash := fmt.Sprintf("%x  %s\n", sha256.Sum256(page.Body.Bytes()), name)
			if err != nil || !strings.Contains(string(checksums), hash) {
				t.Fatal("配信したMermaidのチェックサムが一致しません")
			}
		} else if body := page.Body.String(); !strings.Contains(body, "startOnLoad: false") ||
			!strings.Contains(body, `securityLevel: "strict"`) || !strings.Contains(body, "diagram.textContent") {
			t.Fatal("Mermaid の初期化設定が不正です")
		}
	}
	webRequest(t, handler, http.MethodGet, "/static/unknown.js", http.StatusNotFound)

	article, err := store.SaveArticle(t.Context(), db, store.Article{URL: "https://example.com/diagram"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	const diagram = "flowchart LR\nA --> B"
	if err := store.FinishSummary(t.Context(), db, article.ArticleID, "記事の要約", true, diagram); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerArticlePages(mux, db, fstest.MapFS{"static/diagram.js": {Data: []byte("// 初期化")}})
	fallback := webSecurityHeaders(mux)
	page := webRequest(t, fallback, http.MethodGet, fmt.Sprintf("/articles/%d", article.ArticleID), http.StatusOK)
	if !strings.Contains(page, "<pre class=\"mermaid\">flowchart LR\nA --&gt; B</pre>") || strings.Contains(page, "<script") {
		t.Fatal("Mermaidが無い場合に図のテキストが残りません")
	}
	webRequest(t, fallback, http.MethodGet, "/static/mermaid.min.js", http.StatusNotFound)
}
