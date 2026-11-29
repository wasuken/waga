package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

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
				"<h1>記事 &lt;詳細&gt;</h1>", "巡回元 ·", "Go</li>", "タグ</li>",
				"AIによる要約", "記事の要約",
				"この要約は元記事の内容を機械的にまとめたものです。正確な内容は元記事で確認してください。",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("詳細画面に %q がありません", want)
				}
			}
			if hasDiagram := strings.Contains(body, `<pre class="mermaid">`); hasDiagram != (tc.diagram != "") {
				t.Error("図の表示条件が不正です")
			}
			assertArticleDetails(t, body, tc.diagram != "")
			assertOriginalArticleLink(t, body, fmt.Sprintf("https://example.com/%d", len(tc.diagram)), "example.com")
			if tc.diagram == unsafe && (!strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(body, "<script>")) {
				t.Error("未検証の図がエスケープされていません")
			}
			policy := "default-src 'self'; script-src 'self'; style-src 'self'"
			if tc.render {
				policy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'"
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
				page.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("不正なCSP: %s", csp)
			}
		})
	}
	for _, path := range []string{"/articles/999", "/articles/0", "/articles/invalid"} {
		webRequest(t, handler, http.MethodGet, path, http.StatusNotFound)
	}
}

func assertArticleDetails(t *testing.T, body string, wantDiagram bool) {
	t.Helper()
	if regexp.MustCompile(`(?i)\sstyle\s*=`).MatchString(body) {
		t.Error("詳細画面にインライン style 属性があります")
	}
	tags := regexp.MustCompile(`(?i)<details\b[^>]*>`).FindAllString(body, -1)
	if !wantDiagram {
		if len(tags) != 0 {
			t.Error("図のない記事に折りたたみが表示されています")
		}
		return
	}
	if len(tags) != 1 || regexp.MustCompile(`(?i)\sopen(?:\s|=|>)`).MatchString(tags[0]) ||
		!strings.Contains(body, "<summary>処理の流れ(図)</summary>") {
		t.Error("図が既定で閉じた折りたたみに表示されていません")
	}
}

func assertOriginalArticleLink(t *testing.T, body, address, host string) {
	t.Helper()
	external := regexp.MustCompile(`(?i)<a\b[^>]*\shref\s*=\s*["']?https?://[^>]*>`).FindAllString(body, -1)
	if address == "" {
		if len(external) != 0 || strings.Contains(body, "元記事を開く") || strings.Contains(body, "article-original") ||
			strings.Contains(body, "#ZgotmplZ") || regexp.MustCompile(`(?i)\bhref\s*=\s*["']?javascript:`).MatchString(body) {
			t.Error("無効なURLに元記事ボタンが表示されています")
		}
		return
	}
	if len(external) != 1 || !strings.Contains(external[0], `class="button button-secondary article-original"`) ||
		!strings.Contains(external[0], `href="`+address+`"`) ||
		!strings.Contains(external[0], `target="_blank" rel="noopener noreferrer"`) ||
		!strings.Contains(body, "<span>元記事を開く</span>") ||
		!strings.Contains(body, `<span class="article-original-host">`+host+`</span>`) ||
		!strings.Contains(body, `<svg aria-hidden="true"`) {
		t.Errorf("元記事ボタンが不正です: %v", external)
	}
}

func TestArticleDetailSummaryStates(t *testing.T) {
	db, handler := adminFixture(t)
	for _, tc := range []struct {
		name, address, host string
		done                bool
	}{
		{"要約済み", "https://publickey1.jp:443/entry", "publickey1.jp", true},
		{"要約待ち", "http://example.com/pending", "example.com", false},
		{"JavaScript URL", "javascript:alert(1)", "", false},
		{"FTP URL", "ftp://example.com/entry", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var summary string
			if tc.done {
				summary = "<script>summary</script>"
			}
			item, err := store.SaveArticle(t.Context(), db, store.Article{
				URL: tc.address, Title: "<script>title</script>", Summary: summary,
				FetchedAt: time.Date(2026, 11, 27, 23, 34, 0, 0, time.UTC),
			}, 0)
			if err != nil {
				t.Fatal(err)
			}
			body := webRequest(t, handler, http.MethodGet, fmt.Sprintf("/articles/%d", item.ArticleID), http.StatusOK)
			if regexp.MustCompile(`(?i)\sstyle\s*=|<script\b`).MatchString(body) ||
				!strings.Contains(body, "&lt;script&gt;title&lt;/script&gt;") ||
				!strings.Contains(body, "2026-11-28 08:34") || !strings.Contains(body, `href="/">‹ 一覧へ</a>`) {
				t.Fatal(body)
			}
			done := strings.Contains(body, "<h2>AIによる要約</h2>") &&
				strings.Contains(body, "&lt;script&gt;summary&lt;/script&gt;") &&
				strings.Contains(body, "この要約は元記事の内容を機械的にまとめたものです。")
			pending := strings.Contains(body, "<h2>要約はまだありません</h2>") &&
				strings.Contains(body, "次の実行で要約されます。いま読みたい場合は元記事へ。")
			if done != tc.done || pending == tc.done || strings.Contains(body, "似た記事") {
				t.Fatal(body)
			}
			address := tc.address
			if tc.host == "" {
				address = ""
			}
			assertOriginalArticleLink(t, body, address, tc.host)
		})
	}
}

func TestArticleDetailRelated(t *testing.T) {
	db, handler := adminFixture(t)
	add := func(title string, clusterID, seconds int64) store.ArticlePlacement {
		t.Helper()
		item, err := store.SaveArticle(t.Context(), db, store.Article{
			URL: fmt.Sprintf("https://example.com/%d", seconds), Title: title, FetchedAt: time.Unix(seconds, 0),
		}, clusterID)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	main := add("代表記事", 0, 1)
	older := add("古い関連記事", main.ClusterID, 2)
	newer := add("<関連記事>", main.ClusterID, 3)
	add("別クラスタの記事", 0, 4)
	body := webRequest(t, handler, http.MethodGet, fmt.Sprintf("/articles/%d", main.ArticleID), http.StatusOK)
	for _, want := range []string{
		fmt.Sprintf(`似た記事: <a href="/articles/%d">&lt;関連記事&gt;</a> ほか1件`, newer.ArticleID),
		fmt.Sprintf(`<a href="/articles/%d">古い関連記事</a>`, older.ArticleID),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("詳細画面に %q がありません", want)
		}
	}
	if strings.Contains(body, "別クラスタの記事") || strings.Contains(body, fmt.Sprintf(`href="/articles/%d"`, main.ArticleID)) {
		t.Fatal(body)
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
			checksums, err := siteAssets.ReadFile("static/mermaid.SHA256SUMS")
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
	assertArticleDetails(t, page, true)
	webRequest(t, fallback, http.MethodGet, "/static/mermaid.min.js", http.StatusNotFound)
}
