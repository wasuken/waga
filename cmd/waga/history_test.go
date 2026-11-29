package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/store"
)

func historyFixture(t *testing.T) (string, *sql.DB, http.Handler) {
	t.Helper()
	path := sourceTestDB(t)
	writer, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close() })
	reader, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	return filepath.Join(filepath.Dir(path), "logs"), writer, siteHandler(reader, path, fetch.Options{})
}

func TestWebRunHistory(t *testing.T) {
	_, db, handler := historyFixture(t)
	get := func(path string) string {
		return webRequest(t, handler, http.MethodGet, path, http.StatusOK)
	}
	if body := get("/runs"); !strings.Contains(body, "実行履歴はありません。") || strings.Count(body, "1 / 1 ページ") != 2 {
		t.Fatal(body)
	}
	for _, path := range []string{"/runs/999", "/runs/invalid", "/runs/0"} {
		webRequest(t, handler, http.MethodGet, path, http.StatusNotFound)
	}
	for i := 0; i < 21; i++ {
		id, err := store.StartRun(t.Context(), db, time.Unix(int64(i), 0))
		if err != nil {
			t.Fatal(err)
		}
		if i == 20 {
			if err := store.FinishRun(t.Context(), db, id, time.Unix(100, 0), time.Minute,
				store.RunCounts{Fetched: 41, Seen: 12, Saved: 13, Failed: 4, RateLimited: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	first := get("/runs")
	if strings.Count(first, `href="/runs/`) != 20 ||
		strings.Contains(first, `href="/runs/1"`) ||
		strings.Index(first, `href="/runs/21"`) > strings.Index(first, `href="/runs/2"`) ||
		strings.Count(first, `rel="next" href="?page=2"`) != 2 {
		t.Fatal(first)
	}
	second := get("/runs?page=99")
	if strings.Count(second, `href="/runs/`) != 1 || !strings.Contains(second, `href="/runs/1"`) ||
		strings.Count(second, `rel="prev" href="?page=1"`) != 2 {
		t.Fatal(second)
	}
	detail := get("/runs/21")
	for _, text := range []string{"実行ID 21", "1970-01-01 00:01:40 UTC", "<td>41</td><td>12</td><td>13</td><td>4</td>",
		"あり（レート制限）", "この実行のログはありません。"} {
		if !strings.Contains(detail, text) {
			t.Fatalf("%q がありません: %s", text, detail)
		}
	}
	if !strings.Contains(get("/runs/1"), "未終了") {
		t.Fatal("未終了の実行が表示されません")
	}
}

func TestWebRunLogs(t *testing.T) {
	root, db, handler := historyFixture(t)
	jst := time.FixedZone("JST", 9*60*60)
	start := time.Date(2026, 11, 28, 23, 58, 0, 0, jst)
	id, err := store.StartRun(t.Context(), db, start)
	if err != nil {
		t.Fatal(err)
	}
	end := start.Add(3 * time.Minute)
	if err := store.FinishRun(t.Context(), db, id, end, end.Sub(start), store.RunCounts{}); err != nil {
		t.Fatal(err)
	}
	writer := logx.New(root, 2, func() time.Time { return end })
	writer.Fetch(logx.FetchRecord{RunID: id, URL: "https://user:password@example.org/feed?token=writer-secret#fragment"})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	appendLog := func(kind string, day time.Time, lines string) {
		t.Helper()
		dir := filepath.Join(root, kind)
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(filepath.Join(dir, day.Format(time.DateOnly)+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if _, err := file.WriteString(lines); err != nil {
			t.Fatal(err)
		}
	}
	var lines strings.Builder
	for i := 0; i < 1002; i++ {
		fmt.Fprintf(&lines, `{"ts":%q,"run_id":%d,"sequence":"row-%04d"}`+"\n",
			start.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano), id, i)
	}
	fmt.Fprintf(&lines, `{"ts":%q,"run_id":%d,"sequence":"other-run"}`+"\n", start.Format(time.RFC3339), id+1)
	appendLog("run", start, lines.String())
	appendLog("ai", end, fmt.Sprintf(`{"ts":%q,"run_id":%d,"model":"<script>test</script>"}`+"\n", end.Add(-time.Second).Format(time.RFC3339), id))
	appendLog("fetch", end, fmt.Sprintf(`{"ts":%q,"run_id":%d,"url":"https://discord.com/api/webhooks/42/reader-secret"}`+"\n", end.Add(-2*time.Second).Format(time.RFC3339), id))
	appendLog("fetch", end, fmt.Sprintf(`{"ts":%q,"run_id":%d,"url":"https://user:password@example.org/article?token=reader-secret#fragment"}`+"\n", end.Add(-3*time.Second).Format(time.RFC3339), id))
	path := fmt.Sprintf("/runs/%d", id)
	body := webRequest(t, handler, http.MethodGet, path, http.StatusOK)
	if strings.Count(body, "<pre>") != 100 || strings.Count(body, `rel="next" href="?page=2"`) != 2 ||
		!strings.Contains(body, "最新1000行") || !strings.Contains(body, "&lt;script&gt;test&lt;/script&gt;") ||
		strings.Contains(body, "<script>") || strings.Contains(body, "other-run") {
		t.Fatal("ログ一覧の件数、ページ送り、またはエスケープが不正です")
	}
	for _, hidden := range []string{"password", "writer-secret", "reader-secret", "fragment", "/webhooks/"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("%q がログに残っています", hidden)
		}
	}
	newest, ai := strings.Index(body, "https://example.org/feed"), strings.Index(body, "&lt;script&gt;")
	oldest, run := strings.Index(body, "https://example.org/article"), strings.Index(body, "row-1001")
	if newest < 0 || ai <= newest || oldest <= ai || run <= oldest {
		t.Fatal("ログが時刻の降順で表示されていません")
	}
	last := webRequest(t, handler, http.MethodGet, path+"?page=99", http.StatusOK)
	if strings.Count(last, "<pre>") != 100 || strings.Count(last, "10 / 10 ページ") != 2 ||
		!strings.Contains(last, "row-0006") || strings.Contains(last, "row-0005") {
		t.Fatal("表示対象が最新1000行に制限されていません")
	}
}

func TestWebStats(t *testing.T) {
	_, db, handler := historyFixture(t)
	body := webRequest(t, handler, http.MethodGet, "/stats", http.StatusOK)
	if !strings.Contains(body, "<dt>記事数</dt><dd>0 件</dd>") ||
		!strings.Contains(body, "失敗中のソースはありません") || strings.Count(body, " — 0 件</li>") != 7 {
		t.Fatal(body)
	}
	for i, name := range []string{"巡回元A", "<script>巡回元B</script>"} {
		if err := store.AddSource(t.Context(), db, name, fmt.Sprintf("https://example.com/feed/%d", i), true); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Add(-48 * time.Hour)
	first, err := store.SaveArticle(t.Context(), db, store.Article{
		URL: "https://example.com/a", SourceID: 1, FetchedAt: now, Tags: []string{"共通タグ"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveArticle(t.Context(), db, store.Article{
		URL: "https://example.com/b", SourceID: 2, FetchedAt: now, Tags: []string{"共通タグ"},
	}, first.ClusterID); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateSourceStatus(t.Context(), db, 2, false, 503, 10, now); err != nil {
		t.Fatal(err)
	}
	body = webRequest(t, handler, http.MethodGet, "/stats", http.StatusOK)
	day := now.In(time.FixedZone("JST", 9*60*60)).Format(time.DateOnly)
	for _, text := range []string{"<dt>記事数</dt><dd>2 件</dd>", "<dt>要約保留</dt><dd>1 件</dd>", "巡回元A — 1 件",
		"共通タグ — 2 件", day + " — 2 件", "&lt;script&gt;巡回元B&lt;/script&gt; — 1 回連続失敗"} {
		if !strings.Contains(body, text) || strings.Contains(body, "<script>") {
			t.Fatalf("%q が正しく表示されません: %s", text, body)
		}
	}
	for _, path := range []string{"/", "/sources", "/settings", "/runs", "/stats"} {
		page := webRequest(t, handler, http.MethodGet, path, http.StatusOK)
		for _, location := range []string{"/", "/sources", "/settings", "/runs", "/stats"} {
			if !strings.Contains(page, `href="`+location+`"`) {
				t.Errorf("%s に %s のナビゲーションがありません", path, location)
			}
		}
	}
	webRequest(t, handler, http.MethodPost, "/runs", http.StatusMethodNotAllowed)
	webRequest(t, handler, http.MethodPost, "/stats", http.StatusMethodNotAllowed)
}

func TestWebRunSummaryFailure(t *testing.T) {
	root, db, handler := historyFixture(t)
	now := time.Now()
	runID, err := store.StartRun(t.Context(), db, now)
	if err != nil {
		t.Fatal(err)
	}
	writer := logx.New(root, 1, func() time.Time { return now })
	writer.RunFailure(logx.RunFailureRecord{
		RunID: runID, ArticleID: 42, Stage: "summary", Error: "出力が上限で途切れました",
	})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	body := webRequest(t, handler, http.MethodGet, fmt.Sprintf("/runs/%d", runID), http.StatusOK)
	for _, want := range []string{`&#34;article_id&#34;:42`, `&#34;stage&#34;:&#34;summary&#34;`, "出力が上限で途切れました"} {
		if !strings.Contains(body, want) {
			t.Errorf("実行ログに %q がありません: %s", want, body)
		}
	}
}
