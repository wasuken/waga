package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// UpdateSourceStatus は取得ワーカーから呼び出し、履歴と現在値を一括で更新する。
func UpdateSourceStatus(ctx context.Context, db *sql.DB, sourceID int64, success bool, httpStatus, window int, completedAt time.Time) error {
	if window < 1 {
		return errors.New("取得履歴の保持件数は1以上が必要です")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var previous string
	var failures int
	var lastSuccess sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT consecutive_failures, recent_results, last_success_at
		FROM source_status WHERE source_id = ?`, sourceID).Scan(&failures, &previous, &lastSuccess)
	var recent []bool
	switch {
	case err == nil:
		if err := json.Unmarshal([]byte(previous), &recent); err != nil {
			return err
		}
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}

	if success {
		failures = 0
		lastSuccess = sql.NullInt64{Int64: completedAt.Unix(), Valid: true}
	} else {
		failures++
	}
	if len(recent) >= window {
		recent = recent[len(recent)-window+1:]
	}
	history, err := json.Marshal(append(recent, success))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO source_status
		(source_id, consecutive_failures, recent_results, last_success_at, last_http_status)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(source_id) DO UPDATE SET
			consecutive_failures = excluded.consecutive_failures,
			recent_results = excluded.recent_results,
			last_success_at = excluded.last_success_at,
			last_http_status = excluded.last_http_status`,
		sourceID, failures, string(history), lastSuccess, httpStatus)
	if err != nil {
		return err
	}
	return tx.Commit()
}
