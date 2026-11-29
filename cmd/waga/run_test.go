package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

func TestRunExitCodes(t *testing.T) {
	t.Setenv("FCC_TOKEN", "")
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "waga.db")
	if err := <-store.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lockPath := filepath.Join(t.TempDir(), "custom.lock")
	if _, err := db.Exec("INSERT INTO settings(key,value) VALUES ('run_lock_path',json_quote(?))", lockPath); err != nil {
		t.Fatal(err)
	}
	args := []string{"run", "-db", path}
	var out, errOut bytes.Buffer
	if code := execute(ctx, args, &out, &errOut, nil, fetch.Options{}); code != 2 || !strings.Contains(errOut.String(), "AI未設定") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	t.Setenv("FCC_TOKEN", "test-token")
	if _, err := db.Exec("INSERT INTO settings(key,value) VALUES ('ai_endpoint',json_quote(''))"); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := execute(ctx, args, &out, &errOut, nil, fetch.Options{}); code != 2 || !strings.Contains(errOut.String(), "AI未設定") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	lock, err := os.OpenFile(lockPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := execute(ctx, args, &out, &errOut, nil, fetch.Options{}); code != 3 || !strings.Contains(errOut.String(), "実行中") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 0 {
		t.Fatalf("runs=%d err=%v", count, err)
	}
}

func TestFetchTestOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<rss version="2.0"><channel><title>Feed</title><item><title>One</title></item><item><title>Two</title></item><item><title>Three</title></item><item><title>Four</title></item></channel></rss>`)
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	path := filepath.Join(t.TempDir(), "missing.db")
	code := execute(context.Background(), []string{"fetchtest", "-db", path, srv.URL}, &out, &errOut, nil, fetch.Options{AllowPrivate: true})
	want := "HTTPステータス: 200\nフィード解釈: true\n件数: 4\n合格: true\n- One\n- Two\n- Three\n"
	if code != 0 || out.String() != want {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestRunUsesFCC(t *testing.T) {
	const token = "test-fcc-secret"
	t.Setenv("FCC_TOKEN", token)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed":
			io.WriteString(w, `<rss version="2.0"><channel><title>Feed</title><item><title>Article</title><link>http://`+r.Host+`/article</link></item></channel></rss>`)
		case "/v1/messages":
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("FCCの認証ヘッダが不正です")
			}
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, token)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "waga.db")
	if err := <-store.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO settings(key,value) VALUES ('ai_endpoint',json_quote(?))", srv.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO sources(name,url,kind,enabled) VALUES('test',?,'rss',1)", srv.URL+"/feed"); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := execute(ctx, []string{"run", "-db", path}, &out, &errOut, nil, fetch.Options{AllowPrivate: true})
	if code != 0 || calls.Load() != 1 || !strings.Contains(out.String(), "打ち切り: true") {
		t.Fatalf("code=%d calls=%d stdout=%q stderr=%q", code, calls.Load(), out.String(), errOut.String())
	}
	if strings.Contains(out.String()+errOut.String(), token) {
		t.Fatal("CLI出力にトークンが含まれています")
	}
	logs, err := filepath.Glob(filepath.Join(dir, "logs", "*", "*.jsonl"))
	if err != nil || len(logs) == 0 {
		t.Fatalf("ログを取得できません: %v", err)
	}
	for _, path := range logs {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(token)) {
			t.Fatal("ログにトークンが含まれています")
		}
	}
}
