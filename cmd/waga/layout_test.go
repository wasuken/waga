package main

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/owner/waga/internal/store"
)

func TestSiteLayout(t *testing.T) {
	db, handler := adminFixture(t)
	article, err := store.SaveArticle(t.Context(), db, store.Article{
		Title: "共通レイアウトの確認", URL: "https://example.com/layout",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.StartRun(t.Context(), db, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	const stylesheet = `<link rel="stylesheet" href="/static/app.css">`
	const viewport = `<meta name="viewport" content="width=device-width, initial-scale=1">`
	const policy = "default-src 'self'; script-src 'self'; style-src 'self'"
	inlineStyle := regexp.MustCompile(`(?i)<[a-z][^>]*[[:space:]]style[[:space:]]*=`)

	for _, tc := range []struct{ path, current string }{
		{"/?q=確認", "/"},
		{fmt.Sprintf("/articles/%d", article.ArticleID), "/"},
		{"/sources", "/sources"},
		{"/runs?page=1", "/runs"},
		{fmt.Sprintf("/runs/%d", run), "/runs"},
		{"/stats", "/stats"},
		{"/settings", "/settings"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			page := adminGET(handler, tc.path)
			if page.Code != http.StatusOK || page.Header().Get("Content-Security-Policy") != policy ||
				page.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("画面のステータスまたはセキュリティヘッダーが不正です: %d, %v", page.Code, page.Header())
			}
			body := page.Body.String()
			if !strings.Contains(body, stylesheet) || !strings.Contains(body, viewport) || !strings.Contains(body, "</html>") {
				t.Fatal("共通レイアウトが欠けています")
			}
			if inlineStyle.MatchString(body) {
				t.Error("インライン style 属性が含まれています")
			}
			_, nav, found := strings.Cut(body, `<nav class="site-nav" aria-label="画面">`)
			nav, _, closed := strings.Cut(nav, "</nav>")
			const current = ` aria-current="page"`
			if !found || !closed || strings.Count(body, current) != 1 ||
				!strings.Contains(nav, `href="`+tc.current+`"`+current) {
				t.Errorf("ナビゲーションの現在地が %q ではありません", tc.current)
			}
		})
	}

	css := adminGET(handler, "/static/app.css")
	if css.Code != http.StatusOK || css.Header().Get("Content-Type") != "text/css; charset=utf-8" ||
		css.Header().Get("Content-Security-Policy") != policy ||
		css.Header().Get("X-Content-Type-Options") != "nosniff" || css.Body.Len() == 0 {
		t.Fatalf("共通CSSの配信が不正です: %d, %v", css.Code, css.Header())
	}
}
