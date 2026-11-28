package store

import (
	"context"
	"database/sql"
	"time"
)

// MarkSeen は正規化済みURLを登録する。DBを待てるバックグラウンド処理から呼ぶ。
func MarkSeen(ctx context.Context, db *sql.DB, url string, sourceID int64) (isNew bool, err error) {
	return markSeen(ctx, db, url, sourceID)
}

type seenWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func markSeen(ctx context.Context, db seenWriter, url string, sourceID int64) (bool, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO seen_urls (url, first_seen_at, source_id)
		VALUES (?, ?, ?) ON CONFLICT(url) DO NOTHING`, url, time.Now().Unix(), sourceID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func IsSeen(ctx context.Context, db *sql.DB, url string) (bool, error) {
	var seen bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seen_urls WHERE url = ?)
		OR EXISTS(SELECT 1 FROM articles WHERE url = ?)`, url, url).Scan(&seen)
	return seen, err
}
