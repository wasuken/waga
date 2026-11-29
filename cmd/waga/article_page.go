package main

import (
	"database/sql"
	_ "embed"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/mermaidcheck"
	"github.com/owner/waga/internal/store"
)

// Mermaid が生成する SVG 内のスタイルにだけ緩和が必要なため、描画する詳細画面に適用する。
const diagramCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'"

//go:embed article_page.html
var articlePageHTML string

var articlePageTemplate = template.Must(template.New("article").Parse(layoutHTML + articlePageHTML))

func originalArticleHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	return parsed.Hostname()
}

func registerArticlePages(mux *http.ServeMux, db *sql.DB, assets fs.FS) {
	bundle, err := fs.Stat(assets, "static/mermaid.min.js")
	hasMermaid := err == nil && bundle.Mode().IsRegular() && bundle.Size() > 0
	mux.HandleFunc("GET /articles/{id}", articlePage(db, hasMermaid))
	mux.HandleFunc("GET /static/{asset}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("asset")
		switch name {
		case "app.css", "article.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case "diagram.js", "mermaid.min.js":
			if !hasMermaid {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "mermaid.LICENSE", "mermaid.THIRD_PARTY_NOTICES", "mermaid.VERSION", "mermaid.SHA256SUMS":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		http.ServeFileFS(w, r, assets, "static/"+name)
	})
}

func articlePage(db *sql.DB, hasMermaid bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id < 1 {
			http.NotFound(w, r)
			return
		}
		article, err := store.ArticlePage(r.Context(), db, id)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "記事を読み込めませんでした", http.StatusInternalServerError)
			return
		}

		render := false
		if hasMermaid && article.Diagram != "" {
			// 保存済みの図も描画前に検証する。検証できない場合はテキストとして表示する。
			cfg, err := config.Load(r.Context(), db)
			render = err == nil && mermaidcheck.Check(article.Diagram, mermaidcheck.Limits{
				MaxLines: cfg.MermaidMaxLines, MaxChars: cfg.MermaidMaxChars,
			}) == nil
		}
		if render {
			w.Header().Set("Content-Security-Policy", diagramCSP)
		}
		article.FetchedAt = article.FetchedAt.In(siteJST)
		renderPage(w, r, articlePageTemplate, article.Title, struct {
			store.ArticleDetail
			RenderDiagram bool
			OriginalHost  string
			RelatedMore   int
		}{article, render, originalArticleHost(article.URL), max(0, len(article.Related)-1)})
	}
}
