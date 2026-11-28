package pipeline

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/owner/waga/internal/ai"
	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/store"
)

type fakeAI func(context.Context, string) (string, error)

func (f fakeAI) Complete(ctx context.Context, prompt string) (string, error) { return f(ctx, prompt) }

func fixture(t *testing.T, failSecond bool) (Deps, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "waga.db")
	ctx := context.Background()
	if err := <-store.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/article/") {
			io.WriteString(w, "<html><body><article><p>"+strings.Repeat("BODY-SENTINEL-xyz はこの記事の内容を説明する文章の一部です。", 12)+"</p></article></body></html>")
			return
		}
		items := []int{1, 2, 3, 4, 5}
		if r.URL.Path == "/b" {
			if failSecond {
				w.WriteHeader(500)
				return
			}
			items = []int{6, 7, 8, 9, 10}
		}
		io.WriteString(w, `<rss version="2.0" xmlns:rank="urn:rank"><channel><title>Feed</title>`)
		for _, n := range items {
			fmt.Fprintf(w, `<item><title>Article %d</title><link>http://%s/article/%d/?utm_source=test</link>`, n, r.Host, n)
			if score, ok := map[int]int{4: 0, 5: 1, 7: 20, 8: 20}[n]; ok {
				fmt.Fprintf(w, "<rank:score>%d</rank:score>", score)
			}
			io.WriteString(w, "</item>")
		}
		io.WriteString(w, "</channel></rss>")
	}))
	t.Cleanup(srv.Close)
	for _, p := range []string{"/a", "/b"} {
		if _, err := db.Exec("INSERT INTO sources(name,url,kind,enabled,score_method) VALUES(?,?,'rss',1,'rank:score')", p, srv.URL+p); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DailyLimit = 5
	cfg.FetchHostIntervalSeconds = 0
	f, err := fetch.New(cfg, db, nil, fetch.Options{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.CloseIdleConnections)
	return Deps{DB: db, Fetcher: f, Settings: cfg, LockPath: filepath.Join(dir, "run.lock"), Client: fakeAI(func(context.Context, string) (string, error) { return "[]", nil })}, srv
}

func checkRun(t *testing.T, db *sql.DB, want Summary, titles []string) {
	t.Helper()
	var got Summary
	var ended bool
	err := db.QueryRow(`SELECT fetched_count,seen_count,limited_count,saved_count,failure_count,rate_limited,
   finished_at IS NOT NULL FROM runs ORDER BY id DESC LIMIT 1`).Scan(&got.Fetched, &got.Seen, &got.Limited, &got.Saved, &got.Failed, &got.RateLimited, &ended)
	if err != nil || got != want || !ended {
		t.Fatalf("run=%+v ended=%v err=%v want=%+v", got, ended, err, want)
	}
	rows, err := db.Query("SELECT title, EXISTS(SELECT 1 FROM seen_urls WHERE seen_urls.url=articles.url) FROM articles ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		var seen bool
		if err := rows.Scan(&name, &seen); err != nil || !seen {
			t.Fatalf("article=%q seen=%v err=%v", name, seen, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(names, titles) {
		t.Fatalf("保存順=%v want=%v", names, titles)
	}
}

func TestRankingAndSeen(t *testing.T) {
	d, srv := fixture(t, false)
	ctx := context.Background()
	for _, n := range []int{1, 2, 3} {
		if _, err := store.MarkSeen(ctx, d.DB, fmt.Sprintf("%s/article/%d", srv.URL, n), 1); err != nil {
			t.Fatal(err)
		}
	}
	got, err := runWithGoodSummaries(ctx, d)
	want := Summary{Fetched: 10, Seen: 3, Limited: 2, Saved: 5}
	if got != want || err != nil {
		t.Fatalf("run=%+v err=%v", got, err)
	}
	checkRun(t, d.DB, want, []string{"Article 7", "Article 8", "Article 5", "Article 4", "Article 6"})
	var excluded int
	if err := d.DB.QueryRow(`SELECT count(*) FROM seen_urls WHERE url IN (?,?)`, srv.URL+"/article/9", srv.URL+"/article/10").Scan(&excluded); err != nil || excluded != 0 {
		t.Fatalf("除外URLの記録=%d err=%v", excluded, err)
	}
}

func TestRetryOnNextRun(t *testing.T) {
	d, srv := fixture(t, false)
	d.Settings.DailyLimit = 10
	calls := 0
	d.Client = fakeAI(func(_ context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, `"Article 7"`) {
			calls++
			return "{", nil
		}
		return "[]", nil
	})
	ctx := context.Background()
	if _, err := runWithGoodSummaries(ctx, d); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("AI呼び出し=%d", calls)
	}
	checkRun(t, d.DB, Summary{Fetched: 10, Saved: 9, Failed: 1}, []string{"Article 8", "Article 5", "Article 4", "Article 1", "Article 2", "Article 3", "Article 6", "Article 9", "Article 10"})
	var present bool
	if err := d.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM seen_urls WHERE url=?)", srv.URL+"/article/7").Scan(&present); err != nil || present {
		t.Fatalf("失敗URLの記録=%v err=%v", present, err)
	}
	d.Client = fakeAI(func(context.Context, string) (string, error) { return "[]", nil })
	if _, err := runWithGoodSummaries(ctx, d); err != nil {
		t.Fatal(err)
	}
	checkRun(t, d.DB, Summary{Fetched: 10, Seen: 9, Saved: 1}, []string{"Article 8", "Article 5", "Article 4", "Article 1", "Article 2", "Article 3", "Article 6", "Article 9", "Article 10", "Article 7"})
}

func TestRateLimitAndSourceFailure(t *testing.T) {
	d, _ := fixture(t, true)
	calls := 0
	d.Client = fakeAI(func(context.Context, string) (string, error) {
		calls++
		if calls == 3 {
			return "", ai.ErrRateLimited
		}
		return "[]", nil
	})
	_, err := runWithGoodSummaries(context.Background(), d)
	if err != nil || calls != 3 {
		t.Fatalf("AI呼び出し=%d err=%v", calls, err)
	}
	checkRun(t, d.DB, Summary{Fetched: 5, Saved: 2, Failed: 2, RateLimited: true}, []string{"Article 5", "Article 4"})
	var stopped int
	if err := d.DB.QueryRow("SELECT count(*) FROM seen_urls").Scan(&stopped); err != nil || stopped != 2 {
		t.Fatalf("既出=%d err=%v", stopped, err)
	}
}

func TestCancellation(t *testing.T) {
	d, _ := fixture(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	d.Client = fakeAI(func(ctx context.Context, _ string) (string, error) {
		close(entered)
		<-ctx.Done()
		return "", ctx.Err()
	})
	done := make(chan error, 1)
	go func() { _, err := runWithGoodSummaries(ctx, d); done <- err }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("AIが呼ばれません")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("キャンセルが間に合いません")
	}
	checkRun(t, d.DB, Summary{Fetched: 10, Limited: 5}, nil)
}

func TestDedupAndAtomicSeenWithRunLog(t *testing.T) {
	d, _ := fixture(t, false)
	d.Settings.DailyLimit = 3
	root := t.TempDir()
	d.Logger = logx.New(root, 16, nil)
	defer d.Logger.Close()
	var comparisons int
	d.Client = fakeAI(func(_ context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "<existing_summary>") {
			comparisons++
			return `{"same":true,"reason":"同じ主張"}`, nil
		}
		return `["Article"]`, nil
	})
	if _, err := d.DB.Exec(`CREATE TRIGGER reject_article BEFORE INSERT ON articles
		WHEN new.url LIKE '%/article/5' BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	summary, err := runWithGoodSummaries(context.Background(), d)
	want := Summary{Fetched: 10, Limited: 7, Saved: 2, Failed: 1}
	if err != nil || summary != want || comparisons != 2 {
		t.Fatalf("run=%+v comparisons=%d err=%v", summary, comparisons, err)
	}
	checkRun(t, d.DB, want, []string{"Article 7", "Article 8"})
	var clusters, seen, links int
	query := `SELECT (SELECT count(*) FROM clusters WHERE size=2 AND representative_article_id=1),
		(SELECT count(*) FROM seen_urls), (SELECT count(*) FROM article_tags)`
	if err := d.DB.QueryRow(query).Scan(&clusters, &seen, &links); err != nil || clusters != 1 || seen != 2 || links != 2 {
		t.Fatalf("clusters=%d seen=%d links=%d err=%v", clusters, seen, links, err)
	}
	if err := d.Logger.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "run", "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files=%v err=%v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var record logx.RunRecord
	if err := json.Unmarshal(data, &record); err != nil || record.RunID == 0 || !record.Finished ||
		record.Fetched != 10 || record.Limited != 7 || record.Saved != 2 || record.Failures != 1 {
		t.Fatalf("record=%+v err=%v", record, err)
	}
}

func runWithGoodSummaries(ctx context.Context, d Deps) (Summary, error) {
	client := d.Client
	d.Client = fakeAI(func(ctx context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "<body>") {
			return summaryReply, nil
		}
		return client.Complete(ctx, prompt)
	})
	return Run(ctx, d)
}
