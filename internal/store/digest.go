package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type DigestArticle struct {
	ID                          int64
	URL, Title, Source, Summary string
	HasDiagram                  bool
	Tags                        []string
}

// RecentRepresentatives は代表記事と同じトランザクションで記録したクラスタ作成時刻を使う。
func RecentRepresentatives(ctx context.Context, db *sql.DB, now time.Time) ([]DigestArticle, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT a.id, a.url, a.title, coalesce(s.name, ''), a.summary, a.mermaid <> '',
			(SELECT json_group_array(t.name ORDER BY t.name, t.id)
			 FROM article_tags AS at JOIN tags AS t ON t.id = at.tag_id
			 WHERE at.article_id = a.id)
		FROM clusters AS c
		JOIN articles AS a ON a.id = c.representative_article_id
		LEFT JOIN sources AS s ON s.id = a.source_id
		WHERE c.created_at BETWEEN ? AND ?
		ORDER BY c.created_at DESC, a.id DESC
		LIMIT 10`, now.Add(-24*time.Hour).Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var articles []DigestArticle
	for rows.Next() {
		var a DigestArticle
		var tags string
		if err := rows.Scan(&a.ID, &a.URL, &a.Title, &a.Source, &a.Summary, &a.HasDiagram, &tags); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(tags), &a.Tags); err != nil {
			return nil, err
		}
		articles = append(articles, a)
	}
	return articles, rows.Err()
}
