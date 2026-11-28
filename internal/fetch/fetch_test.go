package fetch_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/store"
)

const rss = `<rss version="2.0" xmlns:rank="urn:rank"><channel><title>News</title><item><title>First</title><link>https://example.org/1</link><description>Excerpt</description><rank:score>12</rank:score></item><item><title>Second</title></item><item><title>Third</title></item><item><title>Fourth</title></item></channel></rss>`
const atom = `<feed xmlns="http://www.w3.org/2005/Atom"><title>News</title><entry><title>Atom first</title><link href="https://example.org/a"/></entry></feed>`

func newFetcher(t *testing.T, settings config.Settings, db *sql.DB, logger *logx.Writer, local bool) *fetch.Fetcher {
	t.Helper()
	f, err := fetch.New(settings, db, logger, fetch.Options{AllowPrivate: local})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.CloseIdleConnections)
	return f
}

func settings() config.Settings {
	return config.Settings{FetchParallelism: 3, FetchTimeoutSeconds: 1, FetchRedirectLimit: 2, SourceStatusWindow: 3}
}

func TestFeedResults(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rss":
			fmt.Fprint(w, rss)
		case "/atom":
			fmt.Fprint(w, atom)
		case "/404":
			w.WriteHeader(404)
		case "/500":
			w.WriteHeader(500)
		case "/429":
			w.WriteHeader(429)
		case "/slow":
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/invalid":
			fmt.Fprint(w, "<rss><channel><item")
		case "/empty":
			fmt.Fprint(w, `<rss version="2.0"><channel><title>Empty</title></channel></rss>`)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	}))
	defer srv.Close()
	f := newFetcher(t, settings(), nil, nil, true)
	for _, want := range []struct {
		path          string
		result        logx.FetchResult
		status, count int
		title         string
	}{
		{"/rss", logx.OK, 200, 4, "First"},
		{"/atom", logx.OK, 200, 1, "Atom first"},
		{"/404", logx.HTTPError, 404, 0, ""},
		{"/500", logx.HTTPError, 500, 0, ""},
		{"/429", logx.RateLimited, 429, 0, ""},
		{"/slow", logx.Timeout, 200, 0, ""},
		{"/invalid", logx.ParseError, 200, 0, ""},
		{"/empty", logx.Empty, 200, 0, ""},
		{"/loop", logx.HTTPError, 302, 0, ""},
	} {
		t.Run(want.path, func(t *testing.T) {
			got := <-f.Fetch(context.Background(), 7, fetch.Source{URL: srv.URL + want.path, Kind: "rss", ScoreMethod: "rank:score"})
			if got.Category != want.result || got.HTTPStatus != want.status || got.Count != want.count {
				t.Fatalf("result = %+v", got)
			}
			if want.title != "" && got.Candidates[0].Title != want.title {
				t.Fatalf("title = %q", got.Candidates[0].Title)
			}
			if want.path == "/rss" && (got.Candidates[0].FeedScore != 12 || got.Candidates[0].Excerpt != "Excerpt") {
				t.Fatalf("candidate = %+v", got.Candidates[0])
			}
		})
	}
	test := <-f.Test(context.Background(), srv.URL+"/rss")
	if !test.Passed || !test.Parsed || test.HTTPStatus != 200 || test.Count != 4 || strings.Join(test.Titles, ",") != "First,Second,Third" {
		t.Fatalf("test = %+v", test)
	}
	test = <-f.Test(context.Background(), srv.URL+"/empty")
	if test.Passed || !test.Parsed || test.Count != 0 {
		t.Fatalf("empty test = %+v", test)
	}
	unsupported := <-f.Fetch(context.Background(), 7, fetch.Source{Kind: "html", URL: srv.URL})
	if unsupported.Error == "" {
		t.Fatal("HTMLを取得しました")
	}
}

func TestBlockedURLs(t *testing.T) {
	t.Parallel()
	f := newFetcher(t, settings(), nil, nil, false)
	for _, address := range []string{
		"file:///etc/hosts", "ftp://example.org/feed", "http://10.1.2.3",
		"http://127.0.0.1", "http://[::1]", "http://169.254.1.1", "http://100.127.1.1",
		"http://localhost",
	} {
		got := <-f.Fetch(context.Background(), 0, fetch.Source{Kind: "rss", URL: address})
		if got.Category != logx.Blocked {
			t.Errorf("%s = %+v", address, got)
		}
	}
}

func TestPerHostAndGlobalConcurrency(t *testing.T) {
	t.Parallel()
	var firstActive, firstPeak, allActive, allPeak atomic.Int32
	enter := make(chan struct{}, 7)
	release := make(chan struct{})
	handler := func(first bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			a := allActive.Add(1)
			defer allActive.Add(-1)
			raisePeak(&allPeak, a)
			if first {
				a = firstActive.Add(1)
				defer firstActive.Add(-1)
				raisePeak(&firstPeak, a)
			}
			enter <- struct{}{}
			select {
			case <-release:
				fmt.Fprint(w, rss)
			case <-r.Context().Done():
			}
		}
	}
	a := httptest.NewServer(handler(true))
	defer a.Close()
	b := httptest.NewServer(handler(false))
	defer b.Close()
	c := httptest.NewServer(handler(false))
	defer c.Close()
	cfg := settings()
	cfg.FetchParallelism, cfg.FetchTimeoutSeconds = 2, 5
	f := newFetcher(t, cfg, nil, nil, true)
	var sources []fetch.Source
	for i := 0; i < 5; i++ {
		sources = append(sources, fetch.Source{Kind: "rss", URL: a.URL})
	}
	sources = append(sources,
		fetch.Source{Kind: "rss", URL: strings.Replace(b.URL, "127.0.0.1", "localhost", 1)},
		fetch.Source{Kind: "rss", URL: strings.Replace(c.URL, "127.0.0.1", "127.0.0.1.", 1)},
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := f.FetchAll(ctx, 0, sources)
	for i := 0; i < 2; i++ {
		select {
		case <-enter:
		case <-time.After(time.Second):
			t.Fatal("別ホストの処理が並列に開始しませんでした")
		}
	}
	close(release)
	for got := range results {
		if got.Category != logx.OK {
			t.Fatalf("result = %+v", got)
		}
	}
	if firstPeak.Load() != 1 || allPeak.Load() != 2 {
		t.Fatalf("同時実行の最大値: 同一ホスト %d、全体 %d", firstPeak.Load(), allPeak.Load())
	}
}

func raisePeak(peak *atomic.Int32, value int32) {
	for old := peak.Load(); value > old && !peak.CompareAndSwap(old, value); old = peak.Load() {
	}
}

func TestIntervalAndCancellation(t *testing.T) {
	t.Parallel()
	arrivals := make(chan time.Time, 3)
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		arrivals <- time.Now()
		fmt.Fprint(w, rss)
	}))
	defer srv.Close()
	cfg := settings()
	cfg.FetchHostIntervalSeconds = 1
	cfg.FetchTimeoutSeconds = 5
	f := newFetcher(t, cfg, nil, nil, true)
	src := fetch.Source{Kind: "rss", URL: srv.URL}
	for got := range f.FetchAll(context.Background(), 0, []fetch.Source{src, src}) {
		if got.Category != logx.OK {
			t.Fatalf("result = %+v", got)
		}
	}
	first, second := <-arrivals, <-arrivals
	if delta := second.Sub(first); delta < time.Second {
		t.Fatalf("到着間隔 = %s", delta)
	}
	f = newFetcher(t, cfg, nil, nil, true)
	src.URL += "/wait"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := f.FetchAll(ctx, 0, []fetch.Source{src, src, src})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("取得が開始しませんでした")
	}
	cancel()
	stopped := make(chan struct{})
	go func() {
		for range results {
		}
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("キャンセル後も取得が続いています")
	}
}

func TestStatusAndFetchLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "waga.db")
	if err := <-store.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/failure" {
			w.WriteHeader(500)
			return
		}
		fmt.Fprint(w, rss)
	}))
	defer srv.Close()
	if _, err := db.Exec("INSERT INTO sources(id, name, url, kind) VALUES (4, 'feed', ?, 'rss')", srv.URL); err != nil {
		t.Fatal(err)
	}
	logger := logx.New(dir, 16, nil)
	defer logger.Close()
	f := newFetcher(t, settings(), db, logger, true)
	for i, want := range []struct {
		path, history    string
		failures, status int
	}{
		{"/failure", "[false]", 1, 500},
		{"/failure", "[false,false]", 2, 500},
		{"/", "[false,false,true]", 0, 200},
		{"/failure", "[false,true,false]", 1, 500},
	} {
		src := fetch.Source{ID: 4, Kind: "rss", URL: srv.URL + want.path + "?key=secret"}
		got := <-f.Fetch(ctx, 8, src)
		if got.StatusError != nil {
			t.Fatal(got.StatusError)
		}
		var failures, status int
		var history string
		var hasSuccess bool
		err := db.QueryRow(`SELECT consecutive_failures, recent_results, last_http_status,
			last_success_at IS NOT NULL FROM source_status WHERE source_id=4`).Scan(&failures, &history, &status, &hasSuccess)
		if err != nil || failures != want.failures || history != want.history || status != want.status || hasSuccess != (i >= 2) {
			t.Fatalf("状態 = %d %s %d %t, err = %v", failures, history, status, hasSuccess, err)
		}
	}
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "fetch", "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("ログファイル = %v, err = %v", files, err)
	}
	var lines int
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		for scanner.Scan() {
			var record logx.FetchRecord
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				t.Fatal(err)
			}
			if record.SourceID != 4 || record.RunID != 8 || !strings.HasPrefix(record.URL, srv.URL) || strings.ContainsAny(record.URL, "?#") {
				t.Fatalf("ログ = %+v", record)
			}
			if record.Status == 500 && record.Error == "" {
				t.Fatal("失敗理由がありません")
			}
			lines++
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if lines != 4 {
		t.Fatalf("ログ行数 = %d, want 4", lines)
	}
}
