package main

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

const csrfCookie = "waga_csrf"
const noticeCookie = "waga_notice"

//go:embed admin.html
var adminHTML string

//go:embed admin.css
var adminCSS string

var adminTemplate = template.Must(template.New("admin").Funcs(template.FuncMap{
	"sourceResult": sourceResult,
}).Parse(layoutHTML + adminHTML))

const siteCSP = "default-src 'self'; script-src 'self'; style-src 'self'"

func webSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", siteCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func siteHandler(db *sql.DB, path string, options fetch.Options) http.Handler {
	return siteHandlerWithDiscord(db, path, options, nil)
}

func siteHandlerWithDiscord(db *sql.DB, path string, options fetch.Options, client *http.Client) http.Handler {
	admin := adminRoutes{db: db, path: path, options: options, discordClient: client}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sources", admin.show)
	mux.HandleFunc("GET /settings", admin.show)
	mux.HandleFunc("GET /admin.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		fmt.Fprint(w, adminCSS)
	})
	mux.HandleFunc("POST /settings", admin.post)
	mux.HandleFunc("POST /settings/discord-delete", admin.post)
	mux.HandleFunc("POST /settings/discord-test", admin.post)
	registerArticlePages(mux, db, siteAssets)
	mux.HandleFunc("POST /sources/add", admin.post)
	mux.HandleFunc("POST /sources/{id}/enable", admin.post)
	mux.HandleFunc("POST /sources/{id}/disable", admin.post)
	history := historyRoutes{db: db, logRoot: filepath.Join(filepath.Dir(path), "logs")}
	mux.HandleFunc("GET /runs", history.runs)
	mux.HandleFunc("GET /runs/{id}", history.run)
	mux.HandleFunc("GET /stats", history.stats)
	readOnly := webHandler(db)
	mux.Handle("/{$}", readOnly)
	mux.Handle("/healthz", readOnly)
	return webSecurityHeaders(mux)
}

type adminRoutes struct {
	db            *sql.DB
	path          string
	options       fetch.Options
	discordClient *http.Client
}

func requestCookie(r *http.Request, name string) string {
	cookie, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func adminCookie(w http.ResponseWriter, r *http.Request, name, value, path string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: path, MaxAge: maxAge, HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode,
	})
}

func validCSRFToken(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func csrfForPage(w http.ResponseWriter, r *http.Request) (string, error) {
	if token := requestCookie(r, csrfCookie); validCSRFToken(token) {
		return token, nil
	}
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(bytes[:])
	adminCookie(w, r, csrfCookie, token, "/", 0)
	return token, nil
}

func validPost(w http.ResponseWriter, r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) > 1 {
		return false
	}
	reference := r.Referer()
	if len(origins) == 1 {
		reference = origins[0]
	}
	origin, err := url.Parse(reference)
	if err != nil || origin.User != nil || (origin.Scheme != "http" && origin.Scheme != "https") ||
		origin.Host == "" || !strings.EqualFold(origin.Host, r.Host) {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		return false
	}
	token := requestCookie(r, csrfCookie)
	submitted := r.PostForm["csrf_token"]
	return validCSRFToken(token) && len(submitted) == 1 &&
		subtle.ConstantTimeCompare([]byte(token), []byte(submitted[0])) == 1
}

type adminPage struct {
	Settings      bool
	CSRF          string
	Sources       []store.SourceEntry
	PendingCounts map[int64]int
	Fields        []config.FormField
	Notice        string
	Success       bool
	InvalidKey    string
	DiscordStatus string
}

func (a adminRoutes) show(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token, err := csrfForPage(w, r)
	if err != nil {
		http.Error(w, "フォームを表示できませんでした", http.StatusInternalServerError)
		return
	}
	data := adminPage{Settings: r.URL.Path == "/settings", CSRF: token}
	if data.Settings {
		data.Fields, err = config.FormFields(r.Context(), a.db)
		data.DiscordStatus = discordStatus(r, a.db)
	} else {
		data.Sources, err = store.ListSources(r.Context(), a.db)
		if err == nil {
			data.PendingCounts, err = store.SourcePendingCounts(r.Context(), a.db)
		}
	}
	if err != nil {
		http.Error(w, "管理画面を表示できませんでした", http.StatusInternalServerError)
		return
	}
	if code := requestCookie(r, noticeCookie); r.Method == http.MethodGet && code != "" {
		adminCookie(w, r, noticeCookie, "", r.URL.Path, -1)
		data.applyNotice(code)
	}
	title := "ソース"
	if data.Settings {
		title = "設定"
	}
	renderPage(w, r, adminTemplate, title, data)
}

func (p *adminPage) applyNotice(code string) {
	switch code {
	case "added":
		p.Notice, p.Success = "ソースを追加しました", true
	case "updated":
		p.Notice, p.Success = "ソースの有効状態を変更しました", true
	case "discord-deleted":
		p.Notice, p.Success = "Discord Webhook URL を削除しました", true
	case "discord-test-ok":
		p.Notice, p.Success = "Discord にテストを送信しました", true
	case "discord-test-failed":
		p.Notice = "Discord にテストを送信できませんでした"
	case "setting-" + config.DiscordWebhookKey:
		p.Notice, p.InvalidKey = config.ErrDiscordWebhookURL.Error(), config.DiscordWebhookKey
	case "saved":
		p.Notice, p.Success = "設定を保存しました", true
	case "duplicate":
		p.Notice = store.ErrSourceDuplicate.Error()
	case "name":
		p.Notice = "ソース名に空文字や制御文字は使えません"
	case "url":
		p.Notice = "許可されていない取得先です"
	case "missing":
		p.Notice = "指定したソースが見つかりません"
	case "failed":
		p.Notice = "変更を保存できませんでした"
	default:
		for _, field := range p.Fields {
			if code == "setting-"+field.Key {
				p.Notice = "設定値を確認してください"
				p.InvalidKey = field.Key
				break
			}
		}
	}
}

func (a adminRoutes) post(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !validPost(w, r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	destination := "/sources"
	if r.URL.Path == "/settings" || strings.HasPrefix(r.URL.Path, "/settings/") {
		destination = "/settings"
	}
	code := a.update(r)
	adminCookie(w, r, noticeCookie, code, destination, 60)
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func (a adminRoutes) update(r *http.Request) string {
	ctx := r.Context()
	if r.URL.Path == "/settings/discord-test" {
		webhook, err := config.DiscordWebhook(ctx, a.db)
		if err != nil || webhook == nil || sendDiscord(ctx, a.discordClient, webhook, "テスト") != nil {
			return "discord-test-failed"
		}
		return "discord-test-ok"
	}
	db, err := store.Open(a.path)
	if err != nil {
		return "failed"
	}
	defer db.Close()

	switch r.URL.Path {
	case "/settings":
		key, err := config.SaveForm(ctx, db, r.PostForm)
		if key != "" {
			return "setting-" + key
		}
		if err != nil {
			return "failed"
		}
		return "saved"
	case "/settings/discord-delete":
		if err := config.DeleteDiscordWebhook(ctx, db); err != nil {
			return "failed"
		}
		return "discord-deleted"
	case "/sources/add":
		name, err := validatedSourceName(r.PostForm.Get("name"))
		if err != nil {
			return "name"
		}
		address, err := validatedSourceURL(r.PostForm.Get("url"), a.options)
		if err != nil {
			return "url"
		}
		switch err := store.AddSource(ctx, db, name, address, r.PostForm.Get("enabled") == "true"); {
		case errors.Is(err, store.ErrSourceDuplicate):
			return "duplicate"
		case err != nil:
			return "failed"
		default:
			return "added"
		}
	default:
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return "missing"
		}
		switch err := store.SetSourceEnabledByID(ctx, db, id, strings.HasSuffix(r.URL.Path, "/enable")); {
		case errors.Is(err, sql.ErrNoRows):
			return "missing"
		case err != nil:
			return "failed"
		default:
			return "updated"
		}
	}
}

func discordStatus(r *http.Request, db *sql.DB) string {
	webhook, err := config.DiscordWebhook(r.Context(), db)
	if err != nil {
		return "設定を確認してください"
	}
	if webhook == nil {
		return "未設定"
	}
	path := strings.TrimRight(webhook.EscapedPath(), "/")
	last := path[strings.LastIndex(path, "/")+1:]
	if len(last) > 4 {
		last = last[len(last)-4:]
	}
	if last == "" {
		return "設定済み (" + webhook.Hostname() + ")"
	}
	return "設定済み (" + webhook.Hostname() + " / …" + last + ")"
}
