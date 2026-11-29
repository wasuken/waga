package store

import (
	"context"
	"database/sql"
)

type RunEntry struct {
	ID, StartedAt int64
	FinishedAt    sql.NullInt64
	RunCounts
}

const runColumns = "id, started_at, finished_at, fetched_count, seen_count, limited_count, saved_count, failure_count, rate_limited"

func (r *RunEntry) fields() []any {
	return []any{&r.ID, &r.StartedAt, &r.FinishedAt, &r.Fetched, &r.Seen, &r.Limited, &r.Saved, &r.Failed, &r.RateLimited}
}

func GetRun(ctx context.Context, db *sql.DB, id int64) (RunEntry, error) {
	var run RunEntry
	err := db.QueryRowContext(ctx, "SELECT "+runColumns+" FROM runs WHERE id = ?", id).Scan(run.fields()...)
	return run, err
}

func ListRuns(ctx context.Context, db *sql.DB, page, size int) (runs []RunEntry, current, last int, err error) {
	rows, err := db.QueryContext(ctx, `
		WITH bounds AS (
			SELECT max(1, (count(*) + :size - 1) / :size) AS last FROM runs
		), selected AS (
			SELECT min(:page, last) AS current, last FROM bounds
		), listing AS (
			SELECT `+runColumns+` FROM runs ORDER BY started_at DESC, id DESC
			LIMIT :size OFFSET (SELECT (current - 1) * :size FROM selected)
		)
		SELECT current, last, coalesce(id, 0), coalesce(started_at, 0), finished_at,
			coalesce(fetched_count, 0), coalesce(seen_count, 0), coalesce(limited_count, 0),
			coalesce(saved_count, 0), coalesce(failure_count, 0), coalesce(rate_limited, 0)
		FROM selected LEFT JOIN listing ON true
		ORDER BY started_at DESC, id DESC`, sql.Named("page", page), sql.Named("size", size))
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var run RunEntry
		if err := rows.Scan(append([]any{&current, &last}, run.fields()...)...); err != nil {
			return nil, 0, 0, err
		}
		if run.ID != 0 {
			runs = append(runs, run)
		}
	}
	return runs, current, last, rows.Err()
}
