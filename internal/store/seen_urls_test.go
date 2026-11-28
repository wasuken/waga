package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
)

func openMigratedTestDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "waga.db")
	if err := <-Migrate(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMarkSeenConcurrent(t *testing.T) {
	db := openMigratedTestDB(t)
	db.SetMaxOpenConns(8)
	const address = "https://example.com/article"
	type outcome struct {
		sourceID int64
		isNew    bool
		err      error
	}
	const callers = 100
	start := make(chan struct{})
	results := make(chan outcome, callers)
	var group sync.WaitGroup
	for i := range callers {
		group.Go(func() {
			<-start
			id := int64(i + 1)
			isNew, err := MarkSeen(context.Background(), db, address, id)
			results <- outcome{id, isNew, err}
		})
	}
	close(start)
	group.Wait()
	close(results)

	var count int
	var winner int64
	for got := range results {
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.isNew {
			count++
			winner = got.sourceID
		}
	}
	if count != 1 {
		t.Fatalf("新規判定 = %d 件、期待値 1 件", count)
	}
	var sourceID, firstSeen int64
	err := db.QueryRow("SELECT source_id, first_seen_at FROM seen_urls WHERE url = ?", address).Scan(&sourceID, &firstSeen)
	if err != nil || sourceID != winner || firstSeen <= 0 {
		t.Fatalf("初回ソース = %d、時刻 = %d、err = %v", sourceID, firstSeen, err)
	}
}

func TestMarkSeenDistinctURLs(t *testing.T) {
	db := openMigratedTestDB(t)
	for _, tt := range []struct {
		address string
		isNew   bool
	}{
		{"https://example.com/a", true},
		{"https://example.com/b", true},
		{"https://example.com/a", false},
	} {
		got, err := MarkSeen(context.Background(), db, tt.address, 1)
		if err != nil || got != tt.isNew {
			t.Fatalf("%s: 新規判定 = %t, %v、期待値 %t", tt.address, got, err, tt.isNew)
		}
	}
}
