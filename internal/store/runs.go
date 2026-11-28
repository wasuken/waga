package store

import (
	"context"
	"database/sql"
	"time"
)

type EnabledSource struct {
	ID                           int64
	URL, Kind, ScoreMethod, Name string
}

func ListEnabledSources(ctx context.Context, db *sql.DB) ([]EnabledSource, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,url,kind,coalesce(score_method,''),name FROM sources WHERE enabled=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []EnabledSource
	for rows.Next() {
		var s EnabledSource
		if err := rows.Scan(&s.ID, &s.URL, &s.Kind, &s.ScoreMethod, &s.Name); err != nil {
			return nil, err
		}
		sources = append(sources, s)
	}
	return sources, rows.Err()
}

type RunCounts struct {
	Fetched, Seen, Limited, Saved, Failed int
	RateLimited                           bool
}

func StartRun(ctx context.Context, db *sql.DB, started time.Time) (int64, error) {
	var id int64
	err := db.QueryRowContext(ctx, "INSERT INTO runs(started_at) VALUES (?) RETURNING id", started.Unix()).Scan(&id)
	return id, err
}

func FinishRun(ctx context.Context, db *sql.DB, id int64, finished time.Time, duration time.Duration, counts RunCounts) error {
	_, err := db.ExecContext(ctx, `UPDATE runs SET finished_at=?, duration_ms=?, processed_count=?, failure_count=?,
		fetched_count=?, seen_count=?, limited_count=?, saved_count=?, rate_limited=? WHERE id=?`,
		finished.Unix(), duration.Milliseconds(), counts.Saved, counts.Failed, counts.Fetched, counts.Seen,
		counts.Limited, counts.Saved, counts.RateLimited, id)
	return err
}
