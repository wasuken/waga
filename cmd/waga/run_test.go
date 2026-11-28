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
	"syscall"
	"testing"

	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

func TestRunExitCodes(t *testing.T) {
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
