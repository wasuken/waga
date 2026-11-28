package fetch

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"
	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/store"
)

type Source struct {
	ID          int64
	URL         string
	Kind        string
	ScoreMethod string // RSS拡張の「接頭辞:要素名」。
}

type Candidate struct {
	Title        string
	URL          string
	Excerpt      string
	FeedScore    int
	HasFeedScore bool
}

type Result struct {
	SourceID    int64
	Category    logx.FetchResult
	HTTPStatus  int
	Count       int
	Duration    time.Duration
	Bytes       int64
	Error       string
	Candidates  []Candidate
	StatusError error // 取得の成否と独立した、source_status の更新結果。
}

type TestResult struct {
	HTTPStatus int
	Parsed     bool
	Count      int
	Titles     []string
	Passed     bool
	Category   logx.FetchResult
	Error      string
}

type Options struct {
	AllowPrivate bool // ローカルの偽フィードを使うテスト用。
}

type Fetcher struct {
	http   *requester
	db     *sql.DB
	logger *logx.Writer
	window int
}

// New は config.Load で読み込んだ設定のスナップショットを使う。
func New(settings config.Settings, db *sql.DB, logger *logx.Writer, options Options) (*Fetcher, error) {
	const maxSeconds = int64((1<<63 - 1) / time.Second)
	if settings.FetchParallelism < 1 || settings.SourceStatusWindow < 1 || settings.FetchRedirectLimit < 0 ||
		settings.FetchHostIntervalSeconds < 0 || int64(settings.FetchHostIntervalSeconds) > maxSeconds ||
		settings.FetchTimeoutSeconds < 1 || int64(settings.FetchTimeoutSeconds) > maxSeconds {
		return nil, errors.New("取得設定の値が範囲外です")
	}
	return &Fetcher{
		http: newRequester(settings, options),
		db:   db, logger: logger, window: settings.SourceStatusWindow,
	}, nil
}

func (f *Fetcher) CloseIdleConnections() { f.http.transport.CloseIdleConnections() }

func (f *Fetcher) Fetch(ctx context.Context, runID int64, source Source) <-chan Result {
	result := make(chan Result, 1)
	go func() {
		defer close(result)
		result <- f.fetch(ctx, runID, source, true)
	}()
	return result
}

// FetchAll は完了順に結果を返す。受信側が待っていなくてもワーカーは終了できる。
func (f *Fetcher) FetchAll(ctx context.Context, runID int64, sources []Source) <-chan Result {
	results := make(chan Result, len(sources))
	go func() {
		defer close(results)
		var pending sync.WaitGroup
		for _, source := range sources {
			if ctx.Err() != nil {
				break
			}
			pending.Go(func() {
				if ctx.Err() == nil {
					results <- f.fetch(ctx, runID, source, true)
				}
			})
		}
		pending.Wait()
	}()
	return results
}

// Test は保存前のソースを取得し、取得ログを残す。ソースの状態は更新しない。
func (f *Fetcher) Test(ctx context.Context, address string) <-chan TestResult {
	result := make(chan TestResult, 1)
	go func() {
		defer close(result)
		got := f.fetch(ctx, 0, Source{URL: address, Kind: "rss"}, false)
		titles := make([]string, 0, min(got.Count, 3))
		for _, candidate := range got.Candidates[:min(got.Count, 3)] {
			titles = append(titles, candidate.Title)
		}
		result <- TestResult{
			HTTPStatus: got.HTTPStatus, Parsed: got.Category == logx.OK || got.Category == logx.Empty,
			Count: got.Count, Titles: titles, Passed: got.Category == logx.OK && got.Count > 0,
			Category: got.Category, Error: got.Error,
		}
	}()
	return result
}

func (f *Fetcher) fetch(ctx context.Context, runID int64, source Source, update bool) Result {
	started := time.Now()
	result := Result{SourceID: source.ID}
	if source.Kind != "rss" {
		result.Category, result.Error = logx.Blocked, "未対応のソース種別"
	} else {
		f.readFeed(ctx, source, &result)
	}

	completed := time.Now()
	result.Duration = completed.Sub(started)
	if f.logger != nil {
		f.logger.Fetch(logx.FetchRecord{
			RunID: runID, SourceID: source.ID, URL: source.URL, Status: result.HTTPStatus, Result: result.Category,
			DurationMS: result.Duration.Milliseconds(), Bytes: result.Bytes, Error: result.Error,
		})
	}
	if update && f.db != nil && source.ID > 0 && ctx.Err() == nil {
		result.StatusError = store.UpdateSourceStatus(ctx, f.db, source.ID, result.Category == logx.OK, result.HTTPStatus, f.window, completed)
	}
	return result
}

func (f *Fetcher) readFeed(ctx context.Context, source Source, result *Result) {
	body, _, err := f.http.get(ctx, source.URL, result)
	if err != nil {
		result.Category, result.Error = classify(err)
		return
	}

	format := gofeed.DetectFeedType(bytes.NewReader(body))
	if format != gofeed.FeedTypeRSS && format != gofeed.FeedTypeAtom {
		result.Category, result.Error = logx.ParseError, "RSSまたはAtomとして解釈できません"
		return
	}
	feed, err := gofeed.NewParser().Parse(contextReader{ctx, bytes.NewReader(body)})
	if err := ctx.Err(); err != nil {
		result.Category, result.Error = classify(err)
		return
	}
	if err != nil {
		result.Category, result.Error = logx.ParseError, "フィードを解釈できません"
		return
	}
	if len(feed.Items) == 0 {
		result.Category, result.Error = logx.Empty, "フィードに記事がありません"
		return
	}
	prefix, element, scoreConfigured := strings.Cut(source.ScoreMethod, ":")
	result.Candidates = make([]Candidate, 0, len(feed.Items))
	for _, item := range feed.Items {
		candidate := Candidate{Title: item.Title, URL: item.Link, Excerpt: item.Description}
		if scoreConfigured {
			if nodes := item.Extensions[prefix][element]; len(nodes) != 0 {
				score, err := strconv.Atoi(strings.TrimSpace(nodes[0].Value))
				if err == nil {
					candidate.FeedScore, candidate.HasFeedScore = score, true
				}
			}
		}
		result.Candidates = append(result.Candidates, candidate)
	}
	result.Count, result.Category = len(result.Candidates), logx.OK
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// Page はフィードと同じHTTP制約で記事ページを取得する。
func (f *Fetcher) Page(ctx context.Context, address string) ([]byte, *url.URL, error) {
	return f.http.get(ctx, address, &Result{})
}
