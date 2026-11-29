package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

func sourceTestDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "waga.db")
	if err := <-store.Migrate(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	return path
}

func sourceCommand(t *testing.T, path string, options fetch.Options, wantCode int, command string, values ...string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{"source", command, "-db", path}, values...)
	if code := execute(context.Background(), args, &out, &errOut, nil, options); code != wantCode {
		t.Fatalf("%v: code = %d, want %d, stderr = %q", args, code, wantCode, errOut.String())
	}
	if wantCode != 0 {
		return errOut.String()
	}
	return out.String()
}

func TestSourceManagement(t *testing.T) {
	path := sourceTestDB(t)
	var options fetch.Options
	sourceCommand(t, path, options, 0, "add", "記事", "https://example.com/feed")
	sourceCommand(t, path, options, 0, "add", "Atom", "https://example.com/feed.atom", "--enable")

	for _, pair := range [][2]string{
		{"記事", "https://example.com/other"},
		{"別名", "https://example.com/feed"},
	} {
		if err := sourceCommand(t, path, options, 1, "add", pair[0], pair[1]); !strings.Contains(err, "登録済み") {
			t.Fatal(err)
		}
	}
	for _, address := range []string{"file:///tmp/feed", "https://127.0.0.1/feed", "http://localhost/feed", "http://[::1]/feed", "https://user@example.com/feed"} {
		if err := sourceCommand(t, path, options, 1, "add", "拒否", address); !strings.Contains(err, "許可されていない取得先") {
			t.Fatal(err)
		}
	}
	for _, row := range []string{
		"記事\thttps://example.com/feed\trss\t無効\t未取得",
		"Atom\thttps://example.com/feed.atom\trss\t有効\t未取得",
	} {
		if list := sourceCommand(t, path, options, 0, "list"); !strings.Contains(list, row) {
			t.Fatalf("一覧 = %q, 期待する行 = %q", list, row)
		}
	}
	sourceCommand(t, path, options, 0, "enable", "記事")
	sourceCommand(t, path, options, 0, "disable", "Atom")
	sourceCommand(t, path, options, 1, "disable", "未登録")
	list := sourceCommand(t, path, options, 0, "list")
	if !strings.Contains(list, "記事\thttps://example.com/feed\trss\t有効") ||
		!strings.Contains(list, "Atom\thttps://example.com/feed.atom\trss\t無効") {
		t.Fatalf("切り替え後の一覧 = %q", list)
	}
}

func TestSourceSeed(t *testing.T) {
	path := sourceTestDB(t)
	var options fetch.Options
	sourceCommand(t, path, options, 0, "seed")
	first := sourceCommand(t, path, options, 0, "list")
	for _, row := range []string{
		"はてなブックマーク IT\thttps://b.hatena.ne.jp/hotentry/it.rss",
		"Zenn\thttps://zenn.dev/feed",
		"Qiita\thttps://qiita.com/popular-items/feed.atom",
		"Publickey\thttps://www.publickey1.jp/atom.xml",
		"DZone\thttps://feeds.dzone.com/home",
	} {
		if !strings.Contains(first, row+"\trss\t無効\t未取得\n") {
			t.Errorf("初期ソースがありません: %s", row)
		}
	}
	sourceCommand(t, path, options, 0, "seed")
	if second := sourceCommand(t, path, options, 0, "list"); second != first || strings.Count(second, "\n") != 6 {
		t.Fatalf("2回目の一覧 = %q", second)
	}

	path = sourceTestDB(t)
	sourceCommand(t, path, options, 0, "add", "--enable", "Zenn", "https://example.com/feed")
	sourceCommand(t, path, options, 0, "add", "--enable", "Qiita 別名", "https://qiita.com/popular-items/feed.atom")
	sourceCommand(t, path, options, 0, "seed")
	if list := sourceCommand(t, path, options, 0, "list"); strings.Count(list, "\n") != 6 ||
		!strings.Contains(list, "Zenn\thttps://example.com/feed\trss\t有効") ||
		!strings.Contains(list, "Qiita 別名\thttps://qiita.com/popular-items/feed.atom\trss\t有効") {
		t.Fatalf("登録済みソースがある場合の一覧 = %q", list)
	}
}

func TestRunOnlyFetchesEnabledSources(t *testing.T) {
	path := sourceTestDB(t)
	t.Setenv("FCC_TOKEN", "local-test")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			io.WriteString(w, `<rss version="2.0"><channel><title>Feed</title><item><title>Article</title></item></channel></rss>`)
			return
		}
		http.Error(w, "test failure", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	options := fetch.Options{AllowPrivate: true}
	sourceCommand(t, path, options, 0, "add", "ローカル", server.URL)
	runOnce := func() {
		t.Helper()
		var errOut bytes.Buffer
		if code := execute(context.Background(), []string{"run", "-db", path}, io.Discard, &errOut, nil, options); code != 0 {
			t.Fatalf("run: code = %d, stderr = %q", code, errOut.String())
		}
	}
	runOnce()
	if n := requests.Load(); n != 0 {
		t.Fatalf("無効時の取得回数 = %d", n)
	}
	sourceCommand(t, path, options, 0, "enable", "ローカル")
	runOnce()
	if n := requests.Load(); n != 1 {
		t.Fatalf("有効化後の取得回数 = %d", n)
	}
	if list := sourceCommand(t, path, options, 0, "list"); !strings.Contains(list, "\trss\t有効\t成功 (HTTP 200)") {
		t.Fatalf("取得後の一覧 = %q", list)
	}
	runOnce()
	if list := sourceCommand(t, path, options, 0, "list"); !strings.Contains(list, "\trss\t有効\t失敗 (HTTP 503)") {
		t.Fatalf("取得後の一覧 = %q", list)
	}
	sourceCommand(t, path, options, 0, "disable", "ローカル")
	runOnce()
	if n := requests.Load(); n != 2 {
		t.Fatalf("無効化後の取得回数 = %d", n)
	}
}
