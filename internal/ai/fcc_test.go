package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owner/waga/internal/config"
)

const testToken = "fcc-test-secret"

func newTestFCC(t *testing.T, endpoint, token string) (*FCC, int) {
	t.Helper()
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.AIEndpoint, cfg.AIModel, cfg.AIMaxTokens = endpoint, "test-model", 512
	client, err := NewFCC(cfg, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client, cfg.TagRetries
}

func TestFCCRequestAndText(t *testing.T) {
	for _, system := range []string{"", "system prompt"} {
		t.Run(system, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" ||
					r.Header.Get("Authorization") != "Bearer "+testToken ||
					r.Header.Get("Content-Type") != "application/json" {
					t.Error("リクエストのメソッド、パス、またはヘッダが不正です")
				}
				var got map[string]any
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				want := map[string]any{
					"model": "test-model", "max_tokens": float64(512),
					"messages": []any{map[string]any{"role": "user", "content": "prompt"}},
				}
				if system != "" {
					want["system"] = system
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("リクエスト = %v, want %v", got, want)
				}
				io.WriteString(w, `{"content":[{"type":"thinking","text":"discard"},{"type":"text","text":"first "},{"type":"text","text":"second"}],"stop_reason":"end_turn"}`)
			}))
			defer server.Close()

			client, _ := newTestFCC(t, server.URL+"/", testToken)
			got, err := client.CompleteWithSystem(context.Background(), "prompt", system)
			if err != nil || got != "first second" {
				t.Fatalf("応答 = %q, err = %v", got, err)
			}
		})
	}
}

func TestFCCRetries(t *testing.T) {
	for _, tc := range []struct {
		name              string
		status, wantCalls int
		recover           bool
		wantErr           error
	}{
		{"empty", 200, 3, false, ErrEmptyResponse},
		{"unauthorized", 401, 1, false, ErrAuthentication},
		{"forbidden", 403, 1, false, ErrAuthentication},
		{"rate limit", 429, 1, false, ErrRateLimited},
		{"bad request", 400, 1, false, nil},
		{"server recovers", 503, 2, true, nil},
		{"server fails", 503, 3, false, errFCCServer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) > 1 && tc.recover {
					io.WriteString(w, `{"content":[{"type":"text","text":"ok"}]}`)
					return
				}
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					io.WriteString(w, `{"content":[{"type":"text","text":" \t\n"}]}`)
					return
				}
				io.WriteString(w, `{"error":{"type":"api_error","message":"`+testToken+`"}}`)
			}))
			defer server.Close()
			client, retries := newTestFCC(t, server.URL, testToken)
			got, err := CompleteParsed(context.Background(), client, "prompt", retries,
				func(text string) (string, error) { return text, nil })
			if int(calls.Load()) != tc.wantCalls {
				t.Fatalf("呼び出し回数 = %d, want %d", calls.Load(), tc.wantCalls)
			}
			if tc.recover {
				if err != nil || got != "ok" {
					t.Fatalf("応答 = %q, err = %v", got, err)
				}
				return
			}
			if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || strings.Contains(err.Error(), testToken) {
				t.Fatal("エラー分類またはトークンの扱いが不正です")
			}
		})
	}
}

func TestFCCEndpoint(t *testing.T) {
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"http://example.com", "http://127.0.0.2", "http://[::2]", "http://localhost.example.com", "http://localhost@example.com"} {
		cfg.AIEndpoint = endpoint
		if _, err := NewFCC(cfg, testToken); err == nil {
			t.Errorf("接続先が拒否されませんでした: %s", endpoint)
		}
	}
	for _, endpoint := range []string{"http://localhost:8082", "http://127.0.0.1:8082", "http://[::1]:8082"} {
		newTestFCC(t, endpoint, testToken)
	}
}

func TestFCCDoesNotFollowRedirect(t *testing.T) {
	var received atomic.Bool
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		received.Store(true)
	}))
	defer destination.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client, _ := newTestFCC(t, server.URL, testToken)
	if _, err := client.Complete(context.Background(), "prompt"); err == nil || received.Load() {
		t.Fatal("リダイレクトが拒否されませんでした")
	}
}

func TestFCCTokenNotLogged(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, testToken)
	}))
	defer server.Close()
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	for _, token := range []string{testToken, testToken + "\ninvalid"} {
		client, _ := newTestFCC(t, server.URL, token)
		_, err := client.Complete(context.Background(), "prompt")
		if err == nil || strings.Contains(err.Error(), testToken) || strings.Contains(logs.String(), testToken) {
			t.Fatal("エラー応答またはログでのトークンの扱いが不正です")
		}
	}
}

func TestFCCCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"content":[`)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	client, _ := newTestFCC(t, server.URL, testToken)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.Complete(ctx, "prompt")
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("リクエストが届きませんでした")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("キャンセル後のエラー = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("キャンセルから500ms以内に戻りませんでした")
	}
}

func TestFCCMaxTokensStop(t *testing.T) {
	for _, block := range []string{
		`{"type":"thinking","thinking":"途中の推論"}`,
		`{"type":"text","text":"途中の回答"}`,
	} {
		t.Run(block, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				io.WriteString(w, `{"stop_reason":"max_tokens","content":[`+block+`]}`)
			}))
			defer server.Close()
			client, retries := newTestFCC(t, server.URL, testToken)
			got, err := CompleteParsed(t.Context(), client, "prompt", retries, func(string) (string, error) {
				t.Error("出力上限で途切れた応答がパーサーに渡されました")
				return "", nil
			})
			if got != "" || !errors.Is(err, errFCCMaxTokens) || !strings.Contains(err.Error(), "出力が上限で途切れました") ||
				int(calls.Load()) != retries+1 {
				t.Fatalf("応答=%q, err=%v, 呼び出し回数=%d", got, err, calls.Load())
			}
		})
	}
}
