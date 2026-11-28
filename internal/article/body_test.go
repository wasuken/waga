package article

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
)

func TestBodyExtraction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<html><body><nav><a>Navigation marker</a></nav><div class="advertisement">Advertisement marker</div><article><p>%s</p><script>Script marker</script></article></body></html>`,
			strings.Repeat("これは記事本文です。公開記事の詳しい内容を説明する段落です。", 12))
	}))
	defer srv.Close()
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FetchHostIntervalSeconds = 0
	f := newLocalFetcher(t, cfg)
	got, err := FetchBodyWith(context.Background(), srv.URL, cfg, f)
	if err != nil || !strings.HasPrefix(got, "これは記事本文です。") || strings.Contains(got, "marker") {
		t.Fatalf("本文 = %q, err = %v", got, err)
	}
	cfg.BodyMaxChars = 9
	got, err = FetchBodyWith(context.Background(), srv.URL, cfg, f)
	if err != nil || got != "これは記事本文です" || utf8.RuneCountInString(got) != 9 {
		t.Fatalf("切り詰めた本文 = %q, err = %v", got, err)
	}
}

func newLocalFetcher(t *testing.T, cfg config.Settings) *fetch.Fetcher {
	t.Helper()
	f, err := fetch.New(cfg, nil, nil, fetch.Options{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.CloseIdleConnections)
	return f
}

func TestFetchBodyRejectsPrivateAndUnsupportedURLs(t *testing.T) {
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	_, port, err := net.SplitHostPort(target.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, url string }{
		{"loopback", "http://127.0.0.1:" + port + "/"},
		{"localhost", "http://localhost:" + port + "/"},
		{"file", "file:///etc/passwd"},
		{"ftp", "ftp://example.com/a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := FetchBody(context.Background(), tc.url, cfg)
			checkBlocked(t, body, err)
			if got := requests.Load(); got != 0 {
				t.Fatalf("転送先の受信件数 = %d、期待値 0", got)
			}
		})
	}
}

func TestFetchBodyRejectsPrivateRedirect(t *testing.T) {
	var starts, targets atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targets.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		starts.Add(1)
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer start.Close()

	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	f, err := fetch.New(cfg, nil, nil, fetch.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer f.CloseIdleConnections()
	// fetch のテストと同様に、初回のダイアルだけを偽サーバーに向ける。
	// テストでのみ非公開の Transport を参照し、転送先には既定の検査を適用する。
	requester := reflect.ValueOf(f).Elem().FieldByName("http").Elem()
	transport := (*http.Transport)(requester.FieldByName("transport").UnsafePointer())
	checkedDial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "192.0.2.1:80" {
			return (&net.Dialer{}).DialContext(ctx, network, start.Listener.Addr().String())
		}
		return checkedDial(ctx, network, address)
	}

	body, err := FetchBodyWith(context.Background(), "http://192.0.2.1/article", cfg, f)
	checkBlocked(t, body, err)
	if starts.Load() != 1 || targets.Load() != 0 {
		t.Fatalf("初回の受信件数 = %d、転送先の受信件数 = %d、期待値は 1 と 0", starts.Load(), targets.Load())
	}
}

func checkBlocked(t *testing.T, body string, err error) {
	t.Helper()
	if body != "" || err == nil || err.Error() != "許可されていない取得先です" {
		t.Fatalf("取得拒否を期待しました: 本文 = %q、err = %v", body, err)
	}
}
