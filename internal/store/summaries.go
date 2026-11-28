package store

import (
	"context"
	"database/sql"
)

type PendingSummary struct {
	ArticleID              int64
	URL, Title, SourceName string
}

func ListPendingSummaries(ctx context.Context, db *sql.DB, limit int) ([]PendingSummary, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.id, a.url, a.title, coalesce(s.name, '')
		FROM articles AS a
		JOIN clusters AS c ON c.representative_article_id = a.id
		LEFT JOIN sources AS s ON s.id = a.source_id
		WHERE a.summary_state = 'pending'
		ORDER BY a.fetched_at, a.id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []PendingSummary
	for rows.Next() {
		var article PendingSummary
		if err := rows.Scan(&article.ArticleID, &article.URL, &article.Title, &article.SourceName); err != nil {
			return nil, err
		}
		pending = append(pending, article)
	}
	return pending, rows.Err()
}

func FinishSummary(ctx context.Context, db *sql.DB, id int64, summary string, diagrammable bool, mermaid string) error {
	_, err := db.ExecContext(ctx, `UPDATE articles SET summary=?, diagrammable=?, mermaid=?, summary_state='done'
		WHERE id=? AND summary_state='pending'
		AND EXISTS (SELECT 1 FROM clusters WHERE representative_article_id = articles.id)`, summary, diagrammable, mermaid, id)
	return err
}
