package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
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
			Query:  limitQueryValue(query.Get("q"), 200),
			Sort:   limitQueryValue(query.Get("sort"), 32),
			Tag:    limitQueryValue(query.Get("tag"), 256),
			Source: limitQueryValue(query.Get("source"), 256),
		}
		switch filters.Sort {
		case store.SortDateDesc, store.SortDateAsc, store.SortSource:
		default:
			filters.Sort = ""
		}
		page := requestedPage(query.Get("page"))
		articles, current, last, err := store.ListRepresentatives(r.Context(), db, page, articlesPerPage, filters)
		if err != nil {
			http.Error(w, "記事一覧を読み込めませんでした", http.StatusInternalServerError)
			return
		}
		data := struct {
			Articles              []store.ListedArticle
			Filters               store.ArticleFilters
			Current, Last         int
			Previous, Next, Clear string
		}{Articles: articles, Filters: filters, Current: current, Last: last}
		if current > 1 {
			data.Previous = listingURL(filters, current-1)
		}
		if current < last {
			data.Next = listingURL(filters, current+1)
		}
		if filters.Tag != "" || filters.Source != "" {
			clear := filters
			clear.Tag, clear.Source = "", ""
			data.Clear = listingURL(clear, 0)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = articleListTemplate.Execute(w, data)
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
		"q": filters.Query, "sort": filters.Sort, "tag": filters.Tag, "source": filters.Source,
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

func articleLink(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Hostname() != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

const siteNavigation = `{{define "navigation"}}
<nav aria-label="画面"><a href="/">記事一覧</a> <a href="/sources">ソース</a> <a href="/settings">設定</a> <a href="/runs">履歴</a> <a href="/stats">統計</a></nav>
{{end}}`

var articleListTemplate = template.Must(template.New("articles").Funcs(template.FuncMap{
	"articleLink": articleLink,
	"tagURL": func(filters store.ArticleFilters, tag string) string {
		filters.Tag = tag
		return listingURL(filters, 0)
	},
	"sourceURL": func(filters store.ArticleFilters, source string) string {
		filters.Source = source
		return listingURL(filters, 0)
	},
	"fetchedAt": func(t time.Time) string {
		return t.UTC().Format("2006-01-02 15:04:05 MST")
	},
}).Parse(siteNavigation + `
{{define "pages"}}
<nav aria-label="ページ送り">
  {{if .Previous}}<a rel="prev" href="{{.Previous}}">前のページ</a>{{end}}
  <span>{{.Current}} / {{.Last}} ページ</span>
  {{if .Next}}<a rel="next" href="{{.Next}}">次のページ</a>{{end}}
</nav>
{{end}}
<!doctype html>
<html lang="ja">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>保存した記事 | waga</title>
</head>
<body>
<main>
  {{template "navigation"}}
  <h1>保存した記事</h1>
  <form method="get" action="/">
    <label>検索 <input type="search" name="q" value="{{.Filters.Query}}"></label>
    <label>並び順
      <select name="sort">
        <option value="date_desc"{{if or (eq .Filters.Sort "") (eq .Filters.Sort "date_desc")}} selected{{end}}>新しい順</option>
        <option value="date_asc"{{if eq .Filters.Sort "date_asc"}} selected{{end}}>古い順</option>
        <option value="source"{{if eq .Filters.Sort "source"}} selected{{end}}>ソース名順</option>
      </select>
    </label>
    {{if .Filters.Tag}}<input type="hidden" name="tag" value="{{.Filters.Tag}}">{{end}}
    {{if .Filters.Source}}<input type="hidden" name="source" value="{{.Filters.Source}}">{{end}}
    <button type="submit">適用</button>
  </form>
  {{if .Clear}}
  <p>{{if .Filters.Tag}}タグ: {{.Filters.Tag}} {{end}}{{if .Filters.Source}}ソース: {{.Filters.Source}} {{end}}<a href="{{.Clear}}">絞り込みを解除</a></p>
  {{end}}
  {{template "pages" .}}
  {{range .Articles}}
  <article>
    <h2>{{if articleLink .URL}}<a href="{{.URL}}">{{.Title}}</a>{{else}}{{.Title}}{{end}} <a href="/articles/{{.ID}}">詳細</a></h2>
    <p>{{if .Source}}<a href="{{sourceURL $.Filters .Source}}">{{.Source}}</a> · {{end}}<time datetime="{{.FetchedAt.UTC.Format "2006-01-02T15:04:05Z"}}">{{fetchedAt .FetchedAt}}</time></p>
    {{if not (articleLink .URL)}}<p>{{.URL}}</p>{{end}}
    {{if .Summary}}<p>{{.Summary}}</p>{{end}}
    {{if .Tags}}<p>タグ: {{range $i, $tag := .Tags}}{{if $i}}、{{end}}<a href="{{tagURL $.Filters $tag}}">{{$tag}}</a>{{end}}</p>{{end}}
  </article>
  {{else}}
  <p>該当する記事はありません</p>
  {{end}}
  {{template "pages" .}}
</main>
</body>
</html>
`))
