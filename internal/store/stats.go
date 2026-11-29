package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
)

type StatCount struct {
	Label string
	Count int64
}

type ArticleStats struct {
	Total, Pending                int64
	Sources, Tags, Days, Failures []StatCount
}

func ReadArticleStats(ctx context.Context, db *sql.DB, now time.Time) (ArticleStats, error) {
	jst := time.FixedZone("JST", 9*60*60)
	today := now.In(jst).Format(time.DateOnly)
	rows, err := db.QueryContext(ctx, `
		WITH RECURSIVE days(day) AS (
			SELECT date(:today, '-6 days')
			UNION ALL SELECT date(day, '+1 day') FROM days WHERE day < :today
		), top_tags AS (
			SELECT t.name, count(*) AS n FROM article_tags AS a JOIN tags AS t ON t.id = a.tag_id
			GROUP BY t.id ORDER BY n DESC, t.name LIMIT 10
		), daily AS (
			SELECT date(fetched_at, 'unixepoch', '+9 hours') AS day, count(*) AS n FROM articles
			WHERE fetched_at >= unixepoch(date(:today, '-6 days'), '-9 hours')
			AND fetched_at < unixepoch(date(:today, '+1 day'), '-9 hours') GROUP BY day
		)
		SELECT 'total' AS kind, '' AS label, count(*) AS n FROM articles
		UNION ALL SELECT 'pending', '', count(*) FROM articles WHERE summary_state = 'pending'
		UNION ALL SELECT 'source', s.name, count(a.id)
			FROM sources AS s LEFT JOIN articles AS a ON a.source_id = s.id GROUP BY s.id
		UNION ALL SELECT 'source', 'ソース不明', count(*)
			FROM articles AS a WHERE NOT EXISTS (SELECT 1 FROM sources AS s WHERE s.id = a.source_id)
			HAVING count(*) > 0
		UNION ALL SELECT 'tag', name, n FROM top_tags
		UNION ALL SELECT 'day', days.day, coalesce(daily.n, 0) FROM days LEFT JOIN daily USING(day)
		UNION ALL SELECT 'failure', s.name, t.consecutive_failures
			FROM source_status AS t JOIN sources AS s ON s.id = t.source_id WHERE t.consecutive_failures > 0
		ORDER BY kind, n DESC, label`, sql.Named("today", today))
	if err != nil {
		return ArticleStats{}, err
	}
	defer rows.Close()
	var stats ArticleStats
	for rows.Next() {
		var kind string
		var row StatCount
		if err := rows.Scan(&kind, &row.Label, &row.Count); err != nil {
			return ArticleStats{}, err
		}
		switch kind {
		case "total":
			stats.Total = row.Count
		case "pending":
			stats.Pending = row.Count
		case "source":
			stats.Sources = append(stats.Sources, row)
		case "tag":
			stats.Tags = append(stats.Tags, row)
		case "day":
			stats.Days = append(stats.Days, row)
		case "failure":
			stats.Failures = append(stats.Failures, row)
		}
	}
	slices.SortFunc(stats.Days, func(a, b StatCount) int { return strings.Compare(b.Label, a.Label) })
	return stats, rows.Err()
}
