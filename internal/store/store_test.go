package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateTwice(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "waga.db")
	for i := 0; i < 2; i++ {
		if err := <-Migrate(ctx, path); err != nil {
			t.Fatal(err)
		}
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var count, number int
		err = db.QueryRow("SELECT count(*), max(version) FROM schema_migrations").Scan(&count, &number)
		db.Close()
		if err != nil || count != 6 || number != 6 {
			t.Fatalf("適用履歴 = (%d, %d), err = %v", count, number, err)
		}
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatal(err)
	}
	before, err := sql.Open("sqlite", path+".bak")
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	var tables int
	if err := before.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type = 'table'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("適用前バックアップのテーブル数 = %d, err = %v", tables, err)
	}
}

func TestMigrationBackupPreservesCommittedWAL(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "waga.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO settings VALUES ('page_size', '35');`); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("テスト用のWALがありません: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := <-Migrate(ctx, path); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := sql.Open("sqlite", path+".bak")
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	var value string
	if err := snapshot.QueryRow("SELECT value FROM settings WHERE key='page_size'").Scan(&value); err != nil || value != "35" {
		t.Fatalf("バックアップの値 = %q, err = %v", value, err)
	}
	var migrated bool
	if err := snapshot.QueryRow("SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name='schema_migrations')").Scan(&migrated); err != nil || migrated {
		t.Fatalf("バックアップに適用履歴がある = %t, err = %v", migrated, err)
	}
}
