package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

const articlesPerPage = 20

func runWeb(ctx context.Context, path string, options fetch.Options) error {
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()

	settings, err := config.Load(ctx, db)
	if err != nil {
		return err
	}
	if settings.ServeAddr == "" {
		return errors.New("serve_addr に待ち受けアドレスを指定してください")
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", settings.ServeAddr)
	if err != nil {
		return fmt.Errorf("HTTPの待ち受け: %w", err)
	}
	return serveWeb(ctx, listener, siteHandler(db, path, options))
}

func serveWeb(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// 処理中のリクエストに猶予を与え、期限を過ぎた接続は閉じる。
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		closeErr := server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return errors.Join(err, closeErr)
		}
		return closeErr
	}
}

func webHandler(db *sql.DB) http.Handler {
	return webSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		if r.URL.Path != "/" && r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, "ok")
			return
		}

		query := r.URL.Query()
		filters := store.ArticleFilters{
			State:  query.Get("state"),
			Query:  limitQueryValue(query.Get("q"), 200),
			Sort:   limitQueryValue(query.Get("sort"), 32),
			Tag:    limitQueryValue(query.Get("tag"), 256),
			Source: limitQueryValue(query.Get("source"), 256),
		}
		// 旧形式のブックマークは state が指定されていないときだけ受け付ける。
		if !query.Has("state") && query.Get("summary") == "pending" {
			filters.State = "pending"
		}
		switch filters.State {
		case "done", "pending":
		default:
			filters.State = ""
		}
		switch filters.Sort {
		case store.SortDateDesc, store.SortDateAsc, store.SortSource:
		default:
			filters.Sort = ""
		}
		page := requestedPage(query.Get("page"))
		pageData, err := store.ListRepresentatives(r.Context(), db, page, articlesPerPage, filters)
		if err != nil {
			http.Error(w, "記事一覧を読み込めませんでした", http.StatusInternalServerError)
			return
		}
		sources, err := store.ListSources(r.Context(), db)
		if err != nil {
			http.Error(w, "ソース一覧を読み込めませんでした", http.StatusInternalServerError)
			return
		}
		renderPage(w, r, articleListTemplate, "今日の記事", newArticleListing(pageData, filters, sources, time.Now()))
	}))
}

func requestedPage(raw string) int {
	page, err := strconv.Atoi(limitQueryValue(raw, 32))
	if page < 1 || errors.Is(err, strconv.ErrSyntax) {
		return 1
	}
	return page
}

func limitQueryValue(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	end := 0
	for range limit {
		if end == len(value) {
			break
		}
		_, size := utf8.DecodeRuneInString(value[end:])
		end += size
	}
	return value[:end]
}

func listingURL(filters store.ArticleFilters, page int) string {
	query := url.Values{}
	for key, value := range map[string]string{
		"q": filters.Query, "sort": filters.Sort, "tag": filters.Tag, "source": filters.Source, "state": filters.State,
	} {
		if value != "" {
			query.Set(key, value)
		}
	}
	if page > 0 {
		query.Set("page", strconv.Itoa(page))
	}
	return (&url.URL{Path: "/", RawQuery: query.Encode()}).String()
}

//go:embed article_list.html
var articleListHTML string

var articleListTemplate = template.Must(template.New("articles").Funcs(template.FuncMap{
	"jst": func(t time.Time) time.Time { return t.In(siteJST) },
}).Parse(layoutHTML + articleListHTML))

type articleDay struct {
	Date     string
	Today    bool
	Articles []store.ListedArticle
}

type articleFilterChip struct {
	Label, URL string
	Active     bool
}

type articleListing struct {
	Days                                               []articleDay
	Filters                                            store.ArticleFilters
	Sources                                            []store.SourceEntry
	TagChips                                           []articleFilterChip
	Current, Last, Total, Done, Pending                int
	DoneCount, PendingCount                            int
	Previous, Next, Clear, AllURL, DoneURL, PendingURL string
}

func newArticleListing(page store.RepresentativePage, filters store.ArticleFilters, sources []store.SourceEntry, now time.Time) articleListing {
	view := articleListing{
		Filters: filters, Sources: sources, Current: page.Current, Last: page.Last,
		Done: page.Done, Pending: page.Pending, DoneCount: page.Done, PendingCount: page.Pending,
	}
	switch filters.State {
	case "done":
		view.Pending = 0
	case "pending":
		view.Done = 0
	}
	view.Total = view.Done + view.Pending
	if page.Current > 1 {
		view.Previous = listingURL(filters, page.Current-1)
	}
	if page.Current < page.Last {
		view.Next = listingURL(filters, page.Current+1)
	}
	if filters.Tag != "" || filters.Source != "" {
		clear := filters
		clear.Tag, clear.Source = "", ""
		view.Clear = listingURL(clear, 0)
	}
	status := filters
	status.State = ""
	view.AllURL = listingURL(status, 0)
	status.State = "done"
	view.DoneURL = listingURL(status, 0)
	status.State = "pending"
	view.PendingURL = listingURL(status, 0)

	today := now.In(siteJST).Format(time.DateOnly)
	var tags []string
	if filters.Tag != "" {
		tags = append(tags, filters.Tag)
	}
	for _, article := range page.Articles {
		date := article.FetchedAt.In(siteJST).Format(time.DateOnly)
		// ソース名順でもSQLの並びを保ち、日付が変わった位置で区切る。
		if len(view.Days) == 0 || view.Days[len(view.Days)-1].Date != date {
			view.Days = append(view.Days, articleDay{Date: date, Today: date == today})
		}
		day := &view.Days[len(view.Days)-1]
		day.Articles = append(day.Articles, article)
		tags = append(tags, article.Tags...)
	}
	slices.Sort(tags)
	for _, tag := range slices.Compact(tags) {
		filter := filters
		filter.Tag = tag
		view.TagChips = append(view.TagChips, articleFilterChip{Label: tag, URL: listingURL(filter, 0), Active: tag == filters.Tag})
	}
	return view
}
