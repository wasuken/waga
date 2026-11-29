package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrSourceDuplicate = errors.New("同じ名前またはURLのソースが登録済みです")

type SourceEntry struct {
	ID              int64
	Name, URL, Kind string
	Enabled         bool
	LastResult      sql.NullBool
	LastHTTPStatus  sql.NullInt64
}

func ListSources(ctx context.Context, db *sql.DB) ([]SourceEntry, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.name, s.url, s.kind, s.enabled,
		json_extract(t.recent_results, '$[#-1]'), t.last_http_status
		FROM sources AS s LEFT JOIN source_status AS t ON t.source_id = s.id
		ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []SourceEntry
	for rows.Next() {
		var s SourceEntry
		if err := rows.Scan(&s.ID, &s.Name, &s.URL, &s.Kind, &s.Enabled, &s.LastResult, &s.LastHTTPStatus); err != nil {
			return nil, err
		}
		sources = append(sources, s)
	}
	return sources, rows.Err()
}

// SourcePendingCounts は要約待ちの記事をソース別に集計する。
func SourcePendingCounts(ctx context.Context, db *sql.DB) (map[int64]int, error) {
	rows, err := db.QueryContext(ctx, `SELECT source_id, count(*) FROM articles
		WHERE summary_state = 'pending' AND source_id IS NOT NULL GROUP BY source_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[int64]int)
	for rows.Next() {
		var id int64
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	return counts, rows.Err()
}

func AddSource(ctx context.Context, db *sql.DB, name, address string, enabled bool) error {
	// 同名・同URLの確認と書き込みを同じ文で実行する。
	result, err := db.ExecContext(ctx, `INSERT INTO sources (name, url, kind, enabled)
		SELECT ?, ?, 'rss', ? WHERE NOT EXISTS (SELECT 1 FROM sources WHERE name = ? OR url = ?)`,
		name, address, enabled, name, address)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrSourceDuplicate
	}
	return err
}

func SetSourceEnabled(ctx context.Context, db *sql.DB, name string, enabled bool) error {
	// 既存DBに同名の行があっても、一括で切り替えない。
	result, err := db.ExecContext(ctx, `UPDATE sources SET enabled = ? WHERE name = ?
		AND (SELECT count(*) FROM sources WHERE name = ?) = 1`, enabled, name, name)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("指定した名前のソースが見つからないか、複数あります")
	}
	return err
}

func SetSourceEnabledByID(ctx context.Context, db *sql.DB, id int64, enabled bool) error {
	result, err := db.ExecContext(ctx, "UPDATE sources SET enabled = ? WHERE id = ?", enabled, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}
