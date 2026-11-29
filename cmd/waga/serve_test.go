package main

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/owner/waga/internal/store"
)

func webFixture(t *testing.T) (*sql.DB, http.Handler) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "waga.db")
	if err := <-store.Migrate(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO sources (id, name, url, kind) VALUES (1, '巡回元', 'https://example.com/feed', 'rss')"); err != nil {
		t.Fatal(err)
	}
	readOnly, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readOnly.Close() })
	return db, webHandler(readOnly)
}

func webRequest(t *testing.T, handler http.Handler, method, path string, status int) string {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(method, path, nil))
	if response.Code != status ||
		response.Header().Get("Content-Security-Policy") != siteCSP ||
		response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%s %s: %d, %v, %s", method, path, response.Code, response.Header(), response.Body)
	}
	return response.Body.String()
}

func TestWebArticlePages(t *testing.T) {
	db, handler := webFixture(t)
	check := func(path string, count int, required ...string) string {
		t.Helper()
		body := webRequest(t, handler, http.MethodGet, path, http.StatusOK)
		if strings.Count(body, "<article>") != count {
			t.Fatalf("%s: %s", path, body)
		}
		for _, value := range required {
			if !strings.Contains(body, value) {
				t.Fatalf("%s に %q がありません", path, value)
			}
		}
		return body
	}
	check("/?page=99", 0, "1 / 1 ページ", "記事はまだありません")
	var cluster int64
	for i := 1; i <= 21; i++ {
		placement, err := store.SaveArticle(t.Context(), db, store.Article{
			URL: fmt.Sprintf("https://example.com/%02d", i), SourceID: 1,
			Title: fmt.Sprintf("記事%02d", i), Summary: "保存した要約", Tags: []string{"共同タグ"},
			FetchedAt: time.Unix(int64(100-i), 0),
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		cluster = placement.ClusterID
		if i == 20 {
			body := check("/", 20, "1 / 1 ページ")
			if strings.Contains(body, `rel="next"`) {
				t.Fatal("20件ちょうどで次ページが表示されました")
			}
		}
	}
	if _, err := store.SaveArticle(t.Context(), db, store.Article{
		URL: "https://example.com/duplicate", SourceID: 1, Title: "重複記事", FetchedAt: time.Unix(500, 0),
	}, cluster); err != nil {
		t.Fatal(err)
	}
	body := check("/", 20, "記事01", "記事20", `class="article-card" href="/articles/1"`, "巡回元", "保存した要約", ">09:01</time>")
	if strings.Contains(body, "重複記事") || strings.Contains(body, "記事21") ||
		strings.Count(body, `rel="next" href="/?page=2"`) != 2 {
		t.Fatal(body)
	}
	for i := 1; i < 20; i++ {
		if strings.Index(body, fmt.Sprintf("記事%02d", i)) >= strings.Index(body, fmt.Sprintf("記事%02d", i+1)) {
			t.Fatal("取得日時の降順ではありません")
		}
	}
	last := check("/?page=2", 1, "2 / 2 ページ", "記事21")
	if strings.Count(last, `rel="prev" href="/?page=1"`) != 2 || check("/?page=99", 1) != last ||
		check("/?page=999999999999999999999999", 1) != last {
		t.Fatal("最終ページまたは前ページへのリンクが不正です")
	}
	if _, err := store.SaveArticle(t.Context(), db, store.Article{
		URL: "https://example.com/other", SourceID: 1, Title: "対象外", FetchedAt: time.Unix(550, 0),
	}, 0); err != nil {
		t.Fatal(err)
	}
	pending := check("/?summary=pending&page=99", 1, "1 / 1 ページ", "対象外", "1件 · 要約済み 0 / 待ち 1")
	if strings.Contains(pending, "記事01") || strings.Contains(pending, `rel="next"`) {
		t.Fatal("要約待ちの絞り込みがページ分割に反映されていません")
	}
	check("/", 20, "22件 · 要約済み 21 / 待ち 1")
	query := url.Values{"q": {"記事 要約"}, "sort": {"date_asc"}, "tag": {"共同タグ"}, "source": {"巡回元"}}
	firstURL := "/?" + query.Encode()
	query.Set("page", "2")
	secondURL := "/?" + query.Encode()
	query.Del("page")
	first := html.UnescapeString(check("/?"+query.Encode(), 20, "記事21", "1 / 2 ページ"))
	if strings.Contains(first, "記事01") || strings.Contains(first, "対象外") ||
		strings.Count(first, `rel="next" href="`+secondURL+`"`) != 2 {
		t.Fatal(first)
	}
	query.Set("page", "99")
	second := html.UnescapeString(check("/?"+query.Encode(), 1, "記事01", "2 / 2 ページ"))
	query.Set("page", "1")
	previousURL := "/?" + query.Encode()
	if strings.Count(second, `rel="prev" href="`+previousURL+`"`) != 2 ||
		!strings.Contains(second, `href="`+firstURL+`" aria-current="true">共同タグ</a>`) ||
		!strings.Contains(second, `<option value="巡回元" selected>`) {
		t.Fatal(second)
	}
	query.Del("page")
	query.Del("tag")
	query.Del("source")
	if !strings.Contains(second, `href="/?`+query.Encode()+`">絞り込みを解除</a>`) {
		t.Fatal("解除リンクが検索語と並び順を保持していません")
	}
}

func TestWebArticleSearch(t *testing.T) {
	db, handler := webFixture(t)
	if _, err := db.Exec("INSERT INTO sources (id, name, url, kind) VALUES (2, 'B & 技術', 'https://example.com/other', 'rss')"); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("界", 200)
	for i, article := range []store.Article{
		{Title: "甲 東京の地図 100%", Summary: "交通案内", Tags: []string{"地理", "地図情報"}, SourceID: 1},
		{Title: "乙 東京 ABXC", Summary: "観光案内", Tags: []string{"地理情報"}, SourceID: 2},
		{Title: "丙 京都 AB_C", Summary: `記号 a\b`, Tags: []string{"地理"}, SourceID: 2},
		{Title: "丁 " + long, SourceID: 1},
	} {
		article.URL = fmt.Sprintf("https://example.com/search/%d", i)
		article.FetchedAt = time.Unix(int64(i+1), 0)
		if _, err := store.SaveArticle(t.Context(), db, article, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		query url.Values
		want  string
	}{
		{"タイトル部分一致", url.Values{"q": {"京"}}, "丙乙甲"},
		{"異なる列とタグでAND", url.Values{"q": {"東京　交通 図情"}}, "甲"},
		{"タグ完全一致", url.Values{"tag": {"地理"}}, "丙甲"},
		{"ソース完全一致", url.Values{"source": {"B & 技術"}}, "丙乙"},
		{"タグとソースのAND", url.Values{"tag": {"地理"}, "source": {"B & 技術"}}, "丙"},
		{"パーセント", url.Values{"q": {"%"}}, "甲"},
		{"アンダースコア", url.Values{"q": {"AB_C"}}, "丙"},
		{"バックスラッシュ", url.Values{"q": {`a\b`}}, "丙"},
		{"引用符の注入", url.Values{"q": {"' OR 1=1 --"}}, ""},
		{"SQL文の注入", url.Values{"q": {"; DROP TABLE articles --"}}, ""},
		{"ソートの注入", url.Values{"sort": {"date_asc; DROP TABLE articles"}}, "丁丙乙甲"},
		{"古い順", url.Values{"sort": {"date_asc"}}, "甲乙丙丁"},
		{"ソース名順", url.Values{"sort": {"source"}}, "丙乙丁甲"},
		{"200文字に切り詰め", url.Values{"q": {long + "余分"}}, "丁"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := webRequest(t, handler, http.MethodGet, "/?"+tc.query.Encode(), http.StatusOK)
			if strings.Count(body, "<article>") != len([]rune(tc.want)) {
				t.Fatal(body)
			}
			previous := -1
			for _, marker := range tc.want {
				position := strings.Index(body, ">"+string(marker)+" ")
				if position <= previous {
					t.Fatalf("期待する記事順 %q: %s", tc.want, body)
				}
				previous = position
			}
			if tc.want == "" && !strings.Contains(body, "該当する記事はありません") {
				t.Fatal(body)
			}
			if tc.query.Get("q") == long+"余分" && !strings.Contains(body, `value="`+long+`"`) {
				t.Fatal("検索欄に切り詰め後の値がありません")
			}
		})
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM articles").Scan(&count); err != nil || count != 4 {
		t.Fatalf("検索後の記事件数 = %d, err = %v", count, err)
	}
}

func TestWebEscapingAndMethods(t *testing.T) {
	db, handler := webFixture(t)
	if _, err := store.SaveArticle(t.Context(), db, store.Article{
		URL: "javascript:alert(1)", Title: "<script>title</script>",
		Summary: "<script>summary</script>", Tags: []string{"<script>tag</script>"},
	}, 0); err != nil {
		t.Fatal(err)
	}
	body := webRequest(t, handler, http.MethodGet, "/", http.StatusOK)
	for _, value := range []string{"&lt;script&gt;title&lt;/script&gt;", "&lt;script&gt;summary&lt;/script&gt;", "&lt;script&gt;tag&lt;/script&gt;"} {
		if !strings.Contains(body, value) {
			t.Fatalf("%q がありません: %s", value, body)
		}
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, `href="javascript:`) || strings.Contains(body, "#ZgotmplZ") || !strings.Contains(body, `class="article-card" href="/articles/1"`) {
		t.Fatal(body)
	}
	if body := webRequest(t, handler, http.MethodGet, "/healthz", http.StatusOK); body != "ok" {
		t.Fatal(body)
	}
	webRequest(t, handler, http.MethodPost, "/", http.StatusMethodNotAllowed)
	webRequest(t, handler, http.MethodDelete, "/healthz", http.StatusMethodNotAllowed)
}

func TestWebArticleEdition(t *testing.T) {
	db, handler := webFixture(t)
	ctx := t.Context()
	today := time.Now().In(siteJST)
	pending, err := store.SaveArticle(ctx, db, store.Article{
		Title: "保留の記事", SourceID: 1, FetchedAt: today, URL: "http://example.com/pending",
		Tags: []string{"共通タグ"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	yesterday := today.AddDate(0, 0, -1)
	done, err := store.SaveArticle(ctx, db, store.Article{
		Title: "要約のある記事", SourceID: 1, FetchedAt: yesterday, URL: "https://example.com/done",
		Tags: []string{"共通タグ"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishSummary(ctx, db, done.ArticleID, "記事の要点", true, "flowchart LR\nA --> B"); err != nil {
		t.Fatal(err)
	}

	body := webRequest(t, handler, http.MethodGet, "/", http.StatusOK)
	for _, pattern := range []string{`(?i)\bhref\s*=\s*["']?https?://`, `(?i)\sstyle\s*=`, `(?i)<script\b`} {
		if regexp.MustCompile(pattern).MatchString(body) {
			t.Errorf("一覧に禁止されたマークアップがあります: %s", pattern)
		}
	}
	for _, want := range []string{
		"<h1>今日の記事</h1>", "2件 · 要約済み 1 / 待ち 1",
		`<h2 class="edition-date"><time datetime="` + yesterday.Format(time.DateOnly) + `">`,
		"カードをタップすると詳細に移動します。元記事は詳細画面の『元記事を開く』から。",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("一覧に %q がありません", want)
		}
	}
	for _, card := range []struct {
		id                         int64
		badge, label, action, text string
	}{
		{pending.ArticleID, "badge-pending", "要約待ち", "詳細を見る", "次の実行で要約されます"},
		{done.ArticleID, "badge-done", "要約済み", "要約を読む", "記事の要点"},
	} {
		_, content, found := strings.Cut(body, fmt.Sprintf(`<a class="article-card" href="/articles/%d">`, card.id))
		content, _, closed := strings.Cut(content, "</article>")
		if !found || !closed || strings.Count(content, "href=") != 0 || strings.Count(content, "</a>") != 1 ||
			!strings.Contains(content, card.badge) || !strings.Contains(content, `</svg>`+card.label) ||
			!strings.Contains(content, card.action+" ›") || !strings.Contains(content, card.text) {
			t.Errorf("記事 %d のカードが不正です: %s", card.id, content)
		}
		if strings.Contains(content, "</svg>図あり") != (card.id == done.ArticleID) {
			t.Errorf("記事 %d の図バッジが不正です", card.id)
		}
	}
	filtered := webRequest(t, handler, http.MethodGet, "/?summary=pending&tag="+url.QueryEscape("共通タグ"), http.StatusOK)
	if strings.Count(filtered, `class="article-card"`) != 1 || strings.Contains(filtered, "要約のある記事") ||
		!strings.Contains(filtered, "1件 · 要約済み 0 / 待ち 1") ||
		!strings.Contains(filtered, `aria-current="true">要約待ち 1</a>`) ||
		!strings.Contains(filtered, `aria-current="true">共通タグ</a>`) {
		t.Fatal(filtered)
	}
}

func TestWebShutdown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	done := make(chan error, 1)
	go func() {
		done <- serveWeb(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
	}()
	client := &http.Client{Timeout: time.Second}
	go func() {
		response, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			response.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("リクエストが開始しませんでした")
	}
	cancel()
	select {
	case <-done:
		t.Fatal("処理中のリクエストを待たずに終了しました")
	case <-time.After(20 * time.Millisecond):
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(480 * time.Millisecond):
		t.Fatal("キャンセル後500ms以内に終了しませんでした")
	}
}

func TestWebArticleSummaryFilters(t *testing.T) {
	db, handler := webFixture(t)
	for i := 1; i <= 24; i++ {
		article := store.Article{
			URL: fmt.Sprintf("https://example.com/state/%d", i), Title: fmt.Sprintf("記事 %02d", i),
			SourceID: 1, FetchedAt: time.Unix(int64(i), 0), Tags: []string{"Go"},
		}
		switch {
		case i <= 21:
			article.Summary = "要約本文"
		case i == 23:
			article.Tags = []string{"別タグ"}
		case i == 24:
			article.Tags = []string{"待ちのみ"}
		}
		if _, err := store.SaveArticle(t.Context(), db, article, 0); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		query, active, doneLabel, pendingLabel string
		count                                  int
		hasPending, hasDone                    bool
	}{
		{"", "すべて", "要約済み 21", "要約待ち 3", 20, true, true},
		{"state=xxx", "すべて", "要約済み 21", "要約待ち 3", 20, true, true},
		{"state=xxx&summary=pending", "すべて", "要約済み 21", "要約待ち 3", 20, true, true},
		{"state=done", "要約済み 21", "要約済み 21", "要約待ち 3", 20, false, true},
		{"state=pending", "要約待ち 3", "要約済み 21", "要約待ち 3", 3, true, false},
		{"tag=Go", "すべて", "要約済み 21", "要約待ち 1", 20, true, true},
		{"state=done&tag=Go", "要約済み 21", "要約済み 21", "要約待ち 1", 20, false, true},
		{"state=pending&tag=Go", "要約待ち 1", "要約済み 21", "要約待ち 1", 1, true, false},
		{"state=done&tag=" + url.QueryEscape("待ちのみ"), "要約済み 0", "要約済み 0", "要約待ち 1", 0, false, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			body := webRequest(t, handler, http.MethodGet, "/?"+tc.query, http.StatusOK)
			if strings.Count(body, `class="article-card"`) != tc.count ||
				strings.Contains(body, `class="badge badge-pending"`) != tc.hasPending ||
				strings.Contains(body, `class="badge badge-done"`) != tc.hasDone {
				t.Fatal("絞り込み結果が不正です")
			}
			all, done, pending := strings.Index(body, ">すべて</a>"), strings.Index(body, ">"+tc.doneLabel+"</a>"),
				strings.Index(body, ">"+tc.pendingLabel+"</a>")
			if all < 0 || done <= all || pending <= done ||
				!strings.Contains(body, `aria-current="true">`+tc.active+"</a>") {
				t.Fatal("要約状態チップの件数・順序・選択状態が不正です")
			}
			if tc.count == 0 && !strings.Contains(body, "該当する記事はありません") {
				t.Fatal("絞り込み結果が0件の案内がありません")
			}
		})
	}

	path := "/?q=記事&sort=date_asc&source=" + url.QueryEscape("巡回元") + "&state=done&tag=Go"
	first := html.UnescapeString(webRequest(t, handler, http.MethodGet, path, http.StatusOK))
	second := html.UnescapeString(webRequest(t, handler, http.MethodGet, path+"&page=2", http.StatusOK))
	params := url.Values{"q": {"記事"}, "sort": {"date_asc"}, "source": {"巡回元"}, "state": {"done"}, "tag": {"Go"}}
	for _, link := range []struct{ body, rel, page string }{{first, "next", "2"}, {second, "prev", "1"}} {
		params.Set("page", link.page)
		if !strings.Contains(link.body, `rel="`+link.rel+`" href="/?`+params.Encode()+`"`) {
			t.Errorf("ページ送りに絞り込み条件が引き継がれていません: %s", link.rel)
		}
	}
	params.Del("page")
	for _, chip := range []struct{ state, label string }{{"", "すべて"}, {"done", "要約済み 21"}, {"pending", "要約待ち 1"}} {
		params.Del("state")
		if chip.state != "" {
			params.Set("state", chip.state)
		}
		if !strings.Contains(first, `href="/?`+params.Encode()+`"`) {
			t.Errorf("%s チップに他の絞り込み条件が引き継がれていません", chip.label)
		}
	}
}
