package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

func adminFixture(t *testing.T) (*sql.DB, http.Handler) {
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
	return writer, siteHandler(reader, path, fetch.Options{})
}

func adminGET(handler http.Handler, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "http://waga.test"+path, nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func responseCookie(t *testing.T, response *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
				t.Fatalf("不正なCookie属性: %v", cookie)
			}
			return cookie
		}
	}
	t.Fatalf("%s がありません: %v", name, response.Header())
	return nil
}

func adminToken(t *testing.T, handler http.Handler, path string) *http.Cookie {
	t.Helper()
	response := adminGET(handler, path)
	token := responseCookie(t, response, csrfCookie)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `name="csrf_token" value="`+token.Value+`"`) {
		t.Fatalf("トークンが表示されません: %d, %s", response.Code, response.Body)
	}
	return token
}

func adminPOST(handler http.Handler, path string, values url.Values, token *http.Cookie, origin, referer string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "http://waga.test"+path, strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if referer != "" {
		request.Header.Set("Referer", referer)
	}
	if token != nil {
		request.AddCookie(token)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func adminSubmit(t *testing.T, handler http.Handler, path, destination string, values url.Values, token *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	values.Set("csrf_token", token.Value)
	response := adminPOST(handler, path, values, token, "http://waga.test", "")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != destination {
		t.Fatalf("%s: %d %v", path, response.Code, response.Header())
	}
	notice := responseCookie(t, response, noticeCookie)
	if notice.Path != destination {
		t.Fatalf("通知CookieのPath = %q", notice.Path)
	}
	return adminGET(handler, destination, token, notice)
}

func TestAdminSources(t *testing.T) {
	db, handler := adminFixture(t)
	token := adminToken(t, handler, "/sources")
	name, address := "<script>name</script>", "https://example.com/<script>"
	add := func(name, address string) string {
		t.Helper()
		page := adminSubmit(t, handler, "/sources/add", "/sources", url.Values{"name": {name}, "url": {address}}, token)
		return page.Body.String()
	}
	body := add(name, address)
	for _, text := range []string{"ソースを追加しました", "&lt;script&gt;name&lt;/script&gt;", "https://example.com/&lt;script&gt;", "未取得", "/sources/1/enable"} {
		if !strings.Contains(body, text) || strings.Contains(body, "<script>") {
			t.Fatalf("%q が正しく表示されません: %s", text, body)
		}
	}
	if body := adminGET(handler, "/sources", token).Body.String(); strings.Contains(body, "ソースを追加しました") {
		t.Fatal("再読み込みで通知が表示されました")
	}
	if !strings.Contains(add(name, "https://example.com/other"), "登録済み") ||
		!strings.Contains(add("別名", address), "登録済み") ||
		!strings.Contains(add("不正", "file:///etc/hosts"), "許可されていない取得先") ||
		!strings.Contains(add("不正", "http://192.168.1.1/feed"), "許可されていない取得先") {
		t.Fatal("ソースの検証結果が不正です")
	}
	if err := store.UpdateSourceStatus(t.Context(), db, 1, false, 503, 10, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"enable", "disable"} {
		page := adminSubmit(t, handler, "/sources/1/"+action, "/sources", url.Values{}, token)
		if !strings.Contains(page.Body.String(), "ソースの有効状態を変更しました") ||
			!strings.Contains(page.Body.String(), "失敗 (HTTP 503)") {
			t.Fatal(page.Body)
		}
		sources, err := store.ListSources(t.Context(), db)
		if err != nil || len(sources) != 1 || sources[0].Enabled != (action == "enable") {
			t.Fatalf("%s: %+v, %v", action, sources, err)
		}
	}
}

func TestManagementMarkup(t *testing.T) {
	db, handler := adminFixture(t)
	if _, err := db.Exec(`INSERT INTO sources (id, name, url, kind, enabled) VALUES
		(1, '無効ソース', 'https://example.com/off', 'rss', 0),
		(2, '有効ソース', 'https://example.com/on', 'rss', 1),
		(3, '取得エラーのソース', 'https://example.com/error', 'rss', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateSourceStatus(t.Context(), db, 3, false, 503, 10, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, article := range []store.Article{
		{SourceID: 2, URL: "https://example.com/pending"},
		{SourceID: 2, URL: "https://example.com/done", Summary: "要約済み"},
	} {
		if _, err := store.SaveArticle(t.Context(), db, article, 0); err != nil {
			t.Fatal(err)
		}
	}
	run, err := store.StartRun(t.Context(), db, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	inlineStyle := regexp.MustCompile(`(?i)<[a-z][^>]*\sstyle\s*=`)
	for _, path := range []string{"/sources", "/settings", "/runs", fmt.Sprintf("/runs/%d", run), "/stats"} {
		t.Run(path, func(t *testing.T) {
			body := webRequest(t, handler, http.MethodGet, path, http.StatusOK)
			if inlineStyle.MatchString(body) {
				t.Error("インライン style 属性があります")
			}
			if path != "/sources" {
				return
			}
			for _, column := range []string{"名前", "状態", "最終取得", "未要約", "操作"} {
				if !strings.Contains(body, `<th scope="col">`+column+"</th>") {
					t.Errorf("列見出し %q がありません", column)
				}
			}
			for _, row := range []struct {
				name, state, action, button string
				pending                     int
			}{
				{"無効ソース", "source-state-disabled", "1/enable", "有効にする", 0},
				{"有効ソース", "source-state-enabled", "2/disable", "無効にする", 1},
				{"取得エラーのソース", "source-state-error", "3/disable", "無効にする", 0},
			} {
				_, markup, found := strings.Cut(body, "<strong>"+row.name+"</strong>")
				markup, _, closed := strings.Cut(markup, "</tr>")
				if !found || !closed || !strings.Contains(markup, row.state) ||
					!strings.Contains(markup, `method="post" action="/sources/`+row.action+`"`) ||
					!strings.Contains(markup, ">"+row.button+"</button>") ||
					!strings.Contains(markup, fmt.Sprintf("<td>%d</td>", row.pending)) {
					t.Errorf("ソース %q の表示または操作が不正です: %s", row.name, markup)
				}
			}
			if !strings.Contains(body, `<tr class="source-disabled">`) {
				t.Error("無効行のクラスがありません")
			}
		})
	}
}

func TestAdminSettings(t *testing.T) {
	db, handler := adminFixture(t)
	t.Setenv("FCC_TOKEN", "secret-abc")
	if _, err := db.Exec("INSERT INTO settings VALUES ('FCC_TOKEN', '\"saved-secret\"')"); err != nil {
		t.Fatal(err)
	}
	token := adminToken(t, handler, "/settings")
	page := adminSubmit(t, handler, "/settings", "/settings", url.Values{
		"daily_limit": {"42"}, "auto_stop_sources": {"true"}, "ai_model": {`"new-model"`},
		"FCC_TOKEN": {`"overwrite-secret"`},
	}, token)
	body := page.Body.String()
	if !strings.Contains(body, "設定を保存しました") ||
		!strings.Contains(body, "設定の変更は次回の巡回から反映されます") ||
		strings.Contains(body, "FCC_TOKEN") || strings.Contains(body, "secret") {
		t.Fatal(body)
	}
	if cookie := responseCookie(t, page, noticeCookie); cookie.MaxAge >= 0 {
		t.Fatal("表示済み通知の削除指示がありません")
	}
	for _, pair := range [][2]string{
		{"daily_limit", "0"}, {"max_tags", `"3"`}, {"auto_stop_sources", "1"},
		{"ai_model", "null"}, {"serve_addr", `"127.0.0.1:65536"`},
	} {
		body := adminSubmit(t, handler, "/settings", "/settings", url.Values{
			"ai_timeout_sec": {"99"}, pair[0]: {pair[1]},
		}, token).Body.String()
		if !strings.Contains(body, `class="toast failure"`) ||
			!strings.Contains(body, pair[0]+`-hint" aria-invalid="true"`) {
			t.Fatal(body)
		}
		settings, err := config.Load(t.Context(), db)
		if err != nil || settings.DailyLimit != 42 || !settings.AutoStopSources ||
			settings.AIModel != "new-model" || settings.AITimeoutSec != 120 ||
			settings.MaxTags != 4 || settings.ServeAddr != "127.0.0.1:8090" {
			t.Fatalf("設定が不正です: %+v, %v", settings, err)
		}
	}
	var storedSecret string
	if err := db.QueryRow("SELECT value FROM settings WHERE key='FCC_TOKEN'").Scan(&storedSecret); err != nil ||
		storedSecret != `"saved-secret"` {
		t.Fatalf("既存の未定義設定が変わりました: %v", err)
	}
}

func TestAdminCSRF(t *testing.T) {
	db, handler := adminFixture(t)
	token := adminToken(t, handler, "/settings")
	for _, tc := range []struct {
		name, submitted, origin, referer string
		token                            *http.Cookie
		want                             int
	}{
		{"cookieなし", token.Value, "http://waga.test", "", nil, 403},
		{"フォームのトークンなし", "", "http://waga.test", "", token, 403},
		{"トークン不一致", strings.Repeat("0", 64), "http://waga.test", "", token, 403},
		{"Origin優先", token.Value, "http://else.test", "http://waga.test/settings", token, 403},
		{"異なるポート", token.Value, "http://waga.test:8090", "", token, 403},
		{"送信元なし", token.Value, "", "", token, 403},
		{"Referer", token.Value, "", "http://waga.test/settings", token, 303},
		{"Origin", token.Value, "http://waga.test", "", token, 303},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := adminPOST(handler, "/settings", url.Values{
				"daily_limit": {"51"}, "csrf_token": {tc.submitted},
			}, tc.token, tc.origin, tc.referer)
			if response.Code != tc.want {
				t.Fatalf("HTTP %d, want %d", response.Code, tc.want)
			}
			wantLimit := 20
			if tc.want == 303 {
				wantLimit = 51
			}
			settings, err := config.Load(t.Context(), db)
			if err != nil || settings.DailyLimit != wantLimit {
				t.Fatalf("設定 = %+v, %v", settings, err)
			}
		})
	}
	for _, path := range []string{"/", "/healthz"} {
		webRequest(t, handler, http.MethodPost, path, http.StatusMethodNotAllowed)
	}
	for _, path := range []string{"/sources/add", "/sources/1/enable", "/sources/1/disable"} {
		webRequest(t, handler, http.MethodPost, path, http.StatusForbidden)
	}
}
