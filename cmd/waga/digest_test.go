package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

const testWebhook = "https://discord.com/api/webhooks/123/confidential-ABCD"

type discordTestTransport func(*http.Request) (*http.Response, error)

func (f discordTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func discordTestClient(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := server.Client()
	transport := client.Transport
	client.Transport = discordTestTransport(func(r *http.Request) (*http.Response, error) {
		local := r.Clone(r.Context())
		local.URL.Host = target.Host
		return transport.RoundTrip(local)
	})
	return client
}

type discordTestPayload struct {
	Content         string              `json:"content"`
	AllowedMentions map[string][]string `json:"allowed_mentions"`
}

func receiveDiscord(t *testing.T, r *http.Request) discordTestPayload {
	t.Helper()
	var p discordTestPayload
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
		json.NewDecoder(r.Body).Decode(&p) != nil || len(p.AllowedMentions) != 1 ||
		p.AllowedMentions["parse"] == nil || len(p.AllowedMentions["parse"]) != 0 ||
		discordLength(p.Content) > 2000 {
		t.Errorf("不正なDiscordリクエスト: %+v", p)
	}
	return p
}

func TestDigestSelectionAndMessages(t *testing.T) {
	path := sourceTestDB(t)
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if err := store.AddSource(ctx, db, "テストソース", "https://example.org/feed", true); err != nil {
		t.Fatal(err)
	}
	if key, err := config.SaveForm(ctx, db, url.Values{
		config.DiscordWebhookKey: {testWebhook}, "serve_base_url": {`"https://waga.test/"`},
	}); err != nil {
		t.Fatalf("%s: %v", key, err)
	}

	messages := make(chan string, 20)
	client := discordTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		messages <- receiveDiscord(t, r).Content
		w.WriteHeader(http.StatusNoContent)
	})
	now := time.Now()
	if err := runDigest(ctx, path, client, now); err != nil || len(messages) != 0 {
		t.Fatalf("記事が空の場合: %v, %d", err, len(messages))
	}

	var newestID int64
	for i := 0; i < 13; i++ {
		article, err := store.SaveArticle(ctx, db, store.Article{
			Title: fmt.Sprintf("記事[%02d] @everyone @here", i),
			URL:   fmt.Sprintf("https://example.org/%d", i), SourceID: 1,
			FetchedAt: now.Add(-72 * time.Hour), Tags: []string{"Go"},
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		saved := now.Add(time.Duration(i-12) * time.Hour)
		if i == 0 {
			saved = now.Add(-25 * time.Hour)
		}
		if _, err := db.Exec("UPDATE clusters SET created_at=? WHERE id=?", saved.Unix(), article.ClusterID); err != nil {
			t.Fatal(err)
		}
		diagram := ""
		if i == 12 {
			newestID = article.ArticleID
			diagram = "flowchart LR\nA --> B"
			if _, err := store.SaveArticle(ctx, db, store.Article{URL: "https://example.org/member", Title: "非代表記事"}, article.ClusterID); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.FinishSummary(ctx, db, article.ArticleID, strings.Repeat("要", 200)+"切", diagram != "", diagram); err != nil {
			t.Fatal(err)
		}
	}
	articles, err := store.RecentRepresentatives(ctx, db, now)
	if err != nil || len(articles) != 10 {
		t.Fatalf("抽出件数: %d, %v", len(articles), err)
	}
	if !strings.Contains(digestMessages(articles[:1], "")[0], "図あり") ||
		strings.Contains(digestMessages(articles[:1], "")[0], "/articles/") {
		t.Fatal("ベースURLが空の場合の図の表示が不正です")
	}
	page := adminGET(siteHandler(db, path, fetch.Options{}), fmt.Sprintf("/articles/%d", newestID))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "flowchart LR") {
		t.Fatalf("記事ページ: %d %s", page.Code, page.Body)
	}
	if err := runDigest(ctx, path, client, now); err != nil {
		t.Fatal(err)
	}
	if len(messages) < 2 {
		t.Fatal("メッセージが分割されていません")
	}
	var joined strings.Builder
	for len(messages) > 0 {
		joined.WriteString(<-messages)
	}
	body := joined.String()
	previous := -1
	for i := 12; i >= 3; i-- {
		pos := strings.Index(body, fmt.Sprintf("記事[%02d]", i))
		if pos <= previous {
			t.Fatalf("記事の順序が不正です: 記事[%02d]", i)
		}
		previous = pos
	}
	if strings.Count(body, "記事[") != 10 || strings.Count(body, strings.Repeat("要", 200)) != 10 ||
		strings.Contains(body, "切") || strings.Contains(body, "非代表記事") ||
		!strings.Contains(body, "ソース: テストソース") || !strings.Contains(body, "タグ: Go") ||
		!strings.Contains(body, "https://example.org/12") ||
		!strings.Contains(body, fmt.Sprintf("図あり https://waga.test/articles/%d", newestID)) {
		t.Fatal("ダイジェストの本文が不正です")
	}
	if err := runDigest(ctx, path, client, now.Add(48*time.Hour)); err != nil || len(messages) != 0 {
		t.Fatalf("対象期間外の記事: %v, %d", err, len(messages))
	}
	assertDigestLogs(t, path, "新着なし")
}

func assertDigestLogs(t *testing.T, path, expected string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(filepath.Dir(path), "logs", "app", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		logs.Write(data)
	}
	if !strings.Contains(logs.String(), expected) || strings.Contains(logs.String(), "confidential-") {
		t.Fatalf("ログに期待した記録がないか、秘密値が含まれています")
	}
}

func TestDigestWebhookValidationAndErrors(t *testing.T) {
	path := sourceTestDB(t)
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var stderr bytes.Buffer
	runCommand := func() int {
		stderr.Reset()
		return execute(t.Context(), []string{"digest", "-db", path}, &bytes.Buffer{}, &stderr, nil, fetch.Options{})
	}
	if code := runCommand(); code != 0 || stderr.Len() != 0 {
		t.Fatalf("未設定: 終了コード %d, %s", code, &stderr)
	}
	assertDigestLogs(t, path, "Discord 未設定")

	for _, bad := range []string{
		"http://discord.com/confidential-ABCD", "https://other.test/confidential-ABCD",
		"https://discord.com.other.test/confidential-ABCD", "https://discord.com/%confidential-ABCD",
	} {
		encoded, _ := json.Marshal(bad)
		if _, err := db.Exec("REPLACE INTO settings VALUES (?, ?)", config.DiscordWebhookKey, string(encoded)); err != nil {
			t.Fatal(err)
		}
		if code := runCommand(); code == 0 || strings.Contains(stderr.String(), "confidential-") {
			t.Fatalf("不正なURL: 終了コード %d、標準エラーの秘密値検査失敗", code)
		}
	}
	assertDigestLogs(t, path, "Discord Webhook URL が不正です")

	if _, err := store.SaveArticle(t.Context(), db, store.Article{Title: "記事", URL: "https://example.org/article"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := config.SaveForm(t.Context(), db, url.Values{config.DiscordWebhookKey: {testWebhook}}); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: discordTestTransport(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("接続エラー %s", r.URL)
	})}
	err = runDigest(t.Context(), path, client, time.Now())
	if err == nil || strings.Contains(err.Error(), "confidential-") {
		t.Fatal("接続エラーの秘密値検査失敗")
	}
	assertDigestLogs(t, path, "Discord に接続できませんでした")
}

func TestDiscordRetry(t *testing.T) {
	webhook, err := config.ParseDiscordWebhookURL(testWebhook)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                        string
		status, attempts, successAt int32
	}{
		{"429から回復", 429, 2, 2},
		{"429の上限", 429, 3, 0},
		{"500は再試行しない", 500, 1, 0},
		{"リダイレクトしない", 307, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const retryAfter = 20 * time.Millisecond
			var calls atomic.Int32
			client := discordTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				receiveDiscord(t, r)
				if calls.Add(1) == tc.successAt {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Retry-After", "0.020")
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(int(tc.status))
				fmt.Fprint(w, testWebhook)
			})
			start := time.Now()
			err := sendDiscord(t.Context(), client, webhook, "テスト")
			if calls.Load() != tc.attempts || (err == nil) != (tc.successAt > 0) ||
				(err != nil && strings.Contains(err.Error(), "confidential-")) {
				t.Fatal("再試行回数、結果、またはエラーの秘密値検査が不正です")
			}
			if time.Since(start) < time.Duration(tc.attempts-1)*retryAfter {
				t.Fatal("Retry-After の待機時間が不足しています")
			}
		})
	}
}

func TestAdminDiscordWebhook(t *testing.T) {
	path := sourceTestDB(t)
	db, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var calls atomic.Int32
	client := discordTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if p := receiveDiscord(t, r); p.Content != "テスト" {
			t.Errorf("テスト送信の本文: %q", p.Content)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, testWebhook, http.StatusBadRequest)
	})
	handler := siteHandlerWithDiscord(db, path, fetch.Options{}, client)
	token := adminToken(t, handler, "/settings")
	submit := func(route string, values url.Values, expected string) {
		t.Helper()
		page := adminSubmit(t, handler, route, "/settings", values, token)
		body := page.Body.String()
		if !strings.Contains(body, expected) || strings.Contains(body, "confidential-") {
			t.Fatalf("%s: 通知または秘密値の表示が不正です", route)
		}
	}
	save := func(address, expected string) {
		t.Helper()
		submit("/settings", url.Values{config.DiscordWebhookKey: {address}}, expected)
	}
	save(testWebhook, "設定済み (discord.com / …ABCD)")
	page := adminGET(handler, "/settings", token)
	if body := page.Body.String(); strings.Contains(body, "confidential-") ||
		!strings.Contains(body, `name="discord_webhook_url" type="password"`) {
		t.Fatal("Webhookの入力欄または秘密値の表示が不正です")
	}
	save("", "設定済み (discord.com / …ABCD)")
	for _, address := range []string{
		"http://discord.com/confidential-ABCD", "https://other.test/confidential-ABCD", "https://discord.com/%confidential-ABCD",
	} {
		save(address, "Discord Webhook URL が不正です")
	}
	for _, route := range []string{"/settings/discord-test", "/settings/discord-delete"} {
		response := adminPOST(handler, route, url.Values{"csrf_token": {strings.Repeat("0", 64)}}, token, "http://waga.test", "")
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s: CSRF検証: %d", route, response.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("CSRF検証失敗後に送信されました")
	}
	submit("/settings/discord-test", url.Values{}, "Discord にテストを送信しました")
	submit("/settings/discord-test", url.Values{}, "Discord にテストを送信できませんでした")
	submit("/settings/discord-delete", url.Values{}, "Discord Webhook URL を削除しました")
	if webhook, err := config.DiscordWebhook(t.Context(), db); err != nil || webhook != nil {
		t.Fatal("Webhookが削除されていません")
	}
	submit("/settings/discord-test", url.Values{}, "Discord にテストを送信できませんでした")
	if calls.Load() != 2 {
		t.Fatalf("テスト送信のリクエスト数: %d", calls.Load())
	}
}
