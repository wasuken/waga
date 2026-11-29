package main

import (
	"database/sql"
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"time"

	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/store"
)

const runsPerPage = 20
const logsPerPage = 100

//go:embed history.html
var historyHTML string

var historyTemplate = template.Must(template.New("history").Funcs(template.FuncMap{
	"runTime": func(unix int64) string {
		return time.Unix(unix, 0).UTC().Format("2006-01-02 15:04:05 MST")
	},
}).Parse(siteNavigation + historyHTML))

type historyRoutes struct {
	db      *sql.DB
	logRoot string
}

type historyPage struct {
	Title                  string
	Page, Last, Prev, Next int
	Runs                   []store.RunEntry
	Run                    *store.RunEntry
	Logs                   []logx.RunLog
	LogsTruncated          bool
	LogLimit               int
	Stats                  *store.ArticleStats
}

func (p *historyPage) paginate(page, last int) {
	p.Page, p.Last = page, last
	if page > 1 {
		p.Prev = page - 1
	}
	if page < last {
		p.Next = page + 1
	}
}

func renderHistory(w http.ResponseWriter, data historyPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = historyTemplate.Execute(w, data)
}

func (h historyRoutes) runs(w http.ResponseWriter, r *http.Request) {
	page := requestedPage(r.URL.Query().Get("page"))
	runs, current, last, err := store.ListRuns(r.Context(), h.db, page, runsPerPage)
	if err != nil {
		http.Error(w, "実行履歴を読み込めませんでした", http.StatusInternalServerError)
		return
	}
	data := historyPage{Title: "実行履歴", Runs: runs}
	data.paginate(current, last)
	renderHistory(w, data)
}

func (h historyRoutes) run(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	run, err := store.GetRun(r.Context(), h.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "実行詳細を読み込めませんでした", http.StatusInternalServerError)
		return
	}
	end := time.Now()
	if run.FinishedAt.Valid {
		end = time.Unix(run.FinishedAt.Int64, 0)
	}
	lines, truncated, err := logx.ReadRunLogs(r.Context(), h.logRoot, id, time.Unix(run.StartedAt, 0), end)
	if err != nil {
		http.Error(w, "実行ログを読み込めませんでした", http.StatusInternalServerError)
		return
	}
	last := max(1, (len(lines)+logsPerPage-1)/logsPerPage)
	page := min(requestedPage(r.URL.Query().Get("page")), last)
	start := (page - 1) * logsPerPage
	data := historyPage{
		Title: "実行詳細", Run: &run, Logs: lines[start:min(start+logsPerPage, len(lines))],
		LogsTruncated: truncated, LogLimit: logx.RunLogLimit,
	}
	data.paginate(page, last)
	renderHistory(w, data)
}

func (h historyRoutes) stats(w http.ResponseWriter, r *http.Request) {
	stats, err := store.ReadArticleStats(r.Context(), h.db, time.Now())
	if err != nil {
		http.Error(w, "統計を読み込めませんでした", http.StatusInternalServerError)
		return
	}
	renderHistory(w, historyPage{Title: "統計", Stats: &stats})
}
