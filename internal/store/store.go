package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const DefaultPath = "/var/lib/waga/waga.db"

//go:embed migrations/*.sql
var migrationSQL embed.FS

var migrations = []string{"migrations/001_initial.sql", "migrations/002_seen_urls.sql", "migrations/003_tags.sql", "migrations/004_articles_clusters.sql", "migrations/005_run_counts.sql", "migrations/006_article_summaries.sql"}

func Open(path string) (*sql.DB, error) {
	return open(path, "rwc")
}

func OpenReadOnly(path string) (*sql.DB, error) {
	return open(path, "ro")
}

func open(path, mode string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	query := url.Values{
		"mode":    {mode},
		"_pragma": {"busy_timeout(5000)", "foreign_keys(ON)"},
		"_txlock": {"immediate"},
	}
	if mode != "ro" {
		query.Add("_pragma", "journal_mode(WAL)")
	}
	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Migrate はバックグラウンドで前進マイグレーションを適用する。
func Migrate(ctx context.Context, path string) <-chan error {
	return startMigration(ctx, path, false)
}

// MigrateWithBackup は版更新時に、未適用SQLがなくてもDBをバックアップする。
func MigrateWithBackup(ctx context.Context, path string) <-chan error {
	return startMigration(ctx, path, true)
}

func startMigration(ctx context.Context, path string, forceBackup bool) <-chan error {
	result := make(chan error, 1)
	go func() {
		defer close(result)
		result <- migrate(ctx, path, forceBackup)
	}()
	return result
}

func migrate(ctx context.Context, path string, forceBackup bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}

	db, err := Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	// BEGIN IMMEDIATEで履歴確認からコミットまで別の書き込みを待たせる。
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'schema_migrations'
	)`).Scan(&exists)
	if err != nil {
		return err
	}
	var applied int
	if exists {
		var first, last int
		err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(min(version), 0),
			coalesce(max(version), 0) FROM schema_migrations`).Scan(&applied, &first, &last)
		if err != nil {
			return err
		}
		if applied != last || (applied > 0 && first != 1) || applied > len(migrations) {
			return fmt.Errorf("未対応のマイグレーション履歴です（適用数 %d、最大番号 %d）", applied, last)
		}
	}
	if exists && applied == len(migrations) && !forceBackup {
		return tx.Commit()
	}
	if err := backup(ctx, path); err != nil {
		return fmt.Errorf("DBバックアップ: %w", err)
	}
	if !exists {
		_, err := tx.ExecContext(ctx, `CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY CHECK (version > 0),
			applied_at INTEGER NOT NULL
		)`)
		if err != nil {
			return err
		}
	}
	for i := applied; i < len(migrations); i++ {
		name := migrations[i]
		body, err := migrationSQL.ReadFile(name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations VALUES (?, ?)`, i+1, time.Now().Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func backup(ctx context.Context, path string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".waga-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return err
	}

	// 別接続からWALを含むコミット済み状態を単一のDBファイルに複製する。
	db, err := open(path, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", file.Name()); err != nil {
		return err
	}
	snapshot, err := os.OpenFile(file.Name(), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	syncErr := snapshot.Sync()
	closeErr := snapshot.Close()
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path+".bak")
}
