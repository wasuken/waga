package main

import (
	"database/sql"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"strconv"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/mermaidcheck"
	"github.com/owner/waga/internal/store"
)

//go:embed static/*
var articleAssets embed.FS

// Mermaid が生成する SVG 内のスタイルにだけ緩和が必要なため、描画する詳細画面に適用する。
const diagramCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'"

var articlePageTemplate = template.Must(template.New("article").Funcs(template.FuncMap{
	"articleLink": articleLink,
}).Parse(siteNavigation + `<!doctype html>
<html lang="ja">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.Title}} | waga</title>
  <link rel="stylesheet" href="/admin.css">
  <link rel="stylesheet" href="/static/article.css">
  {{if .RenderDiagram}}
    <script src="/static/mermaid.min.js" defer></script>
    <script src="/static/diagram.js" defer></script>
  {{end}}
</head>
<body>
<main>
  {{template "navigation"}}
  <article>
    <h1>{{if articleLink .URL}}<a href="{{.URL}}">{{.Title}}</a>{{else}}{{.Title}}{{end}}</h1>
    {{if .Source}}<p>ソース: {{.Source}}</p>{{end}}
    {{if .Tags}}<p>タグ: {{range $i, $tag := .Tags}}{{if $i}}、{{end}}{{$tag}}{{end}}</p>{{end}}
    <h2>要約</h2>
    <p class="article-summary">{{.Summary}}</p>
    {{if .Diagram}}<h2>図</h2><pre class="mermaid">{{.Diagram}}</pre>{{end}}
  </article>
</main>
</body>
</html>`))

func registerArticlePages(mux *http.ServeMux, db *sql.DB, assets fs.FS) {
	bundle, err := fs.Stat(assets, "static/mermaid.min.js")
	hasMermaid := err == nil && bundle.Mode().IsRegular() && bundle.Size() > 0
	mux.HandleFunc("GET /articles/{id}", articlePage(db, hasMermaid))
	mux.HandleFunc("GET /static/{asset}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("asset")
		switch name {
		case "article.css":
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
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = articlePageTemplate.Execute(w, struct {
			store.ArticleDetail
			RenderDiagram bool
		}{article, render})
	}
}
