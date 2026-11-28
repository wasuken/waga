package logx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFullQueueDoesNotBlock(t *testing.T) {
	// ワーカーの起動前に1件を詰めて、満杯の状態を固定する。
	w := &Writer{
		root: t.TempDir(), now: time.Now,
		queue: make(chan entry, 1), done: make(chan struct{}),
	}
	defer func() {
		go w.work()
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	}()
	w.App(AppRecord{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 5; i++ {
			w.App(AppRecord{})
		}
	}()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("満杯のチャネルでログ呼び出しがブロックしました")
	}
	if got := w.Dropped(); got != 5 {
		t.Fatalf("Dropped() = %d, want 5", got)
	}
}

func TestJSTBoundaryAndCloseDrains(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 28, 14, 59, 59, 0, time.UTC)
	w := New(root, 16, func() time.Time { return now })
	w.Fetch(FetchRecord{Status: 200})
	now = now.Add(time.Second)
	for i := 0; i < 8; i++ {
		w.Fetch(FetchRecord{Status: 429})
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		name          string
		lines, status int
	}{
		{"2026-11-28.jsonl", 1, 200},
		{"2026-11-29.jsonl", 8, 429},
	} {
		data, err := os.ReadFile(filepath.Join(root, "fetch", want.name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != want.lines {
			t.Fatalf("%s: %d 行, want %d", want.name, len(lines), want.lines)
		}
		for _, line := range lines {
			var record FetchRecord
			if err := json.Unmarshal([]byte(line), &record); err != nil || record.Status != want.status {
				t.Fatalf("ログ = %q, err = %v", line, err)
			}
		}
	}
}

func TestFetchURLRedaction(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	w := New(root, 2, func() time.Time { return now })
	w.Fetch(FetchRecord{URL: "https://user:password@example.org/article?key=example-secret#private"})
	w.Fetch(FetchRecord{URL: "https://discord.com/api/webhooks/123/webhook-secret"})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "fetch", "2026-11-28.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	for _, want := range []string{"https://example.org/article", ""} {
		var got FetchRecord
		if err := decoder.Decode(&got); err != nil || got.URL != want {
			t.Fatalf("URL = %q, want %q, err = %v", got.URL, want, err)
		}
	}
}
