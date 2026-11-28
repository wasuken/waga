package fetch

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/logx"
)

func TestRedirectRechecksDestination(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"127.0.0.1", "localhost"} {
		t.Run(host, func(t *testing.T) {
			var targetRequests atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetRequests.Add(1)
			}))
			defer target.Close()
			location := strings.Replace(target.URL, "127.0.0.1", host, 1)
			redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, location, http.StatusFound)
			}))
			defer redirect.Close()

			f, err := New(config.Settings{
				FetchParallelism: 1, FetchTimeoutSeconds: 2, FetchRedirectLimit: 1, SourceStatusWindow: 1,
			}, nil, nil, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer f.CloseIdleConnections()
			// 最初の応答だけ偽サーバーから返す。転送先は通常の検査を通る。
			checkedDial := f.http.transport.DialContext
			f.http.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if address == "192.0.2.1:80" {
					return (&net.Dialer{}).DialContext(ctx, network, redirect.Listener.Addr().String())
				}
				return checkedDial(ctx, network, address)
			}
			got := <-f.Fetch(context.Background(), 0, Source{Kind: "rss", URL: "http://192.0.2.1/feed"})
			if got.Category != logx.Blocked || got.HTTPStatus != http.StatusFound || targetRequests.Load() != 0 {
				t.Fatalf("取得結果 = %+v、転送先へのリクエスト数 = %d", got, targetRequests.Load())
			}
		})
	}
}
