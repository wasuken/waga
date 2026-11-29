package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

type ListedArticle struct {
	ID                          int64
	URL, Title, Source, Summary string
	Tags                        []string
	FetchedAt                   time.Time
}

const (
	SortDateDesc = "date_desc"
	SortDateAsc  = "date_asc"
	SortSource   = "source"
)

type ArticleFilters struct {
	Query, Sort, Tag, Source string
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

// ListRepresentatives は絞り込み後の件数と一覧を同じSQLiteスナップショットから取得する。
// page と size は正の整数を指定する。
func ListRepresentatives(ctx context.Context, db *sql.DB, page, size int, filters ArticleFilters) (articles []ListedArticle, current, last int, err error) {
	patterns := make([]string, 0)
	for _, term := range strings.Fields(filters.Query) {
		patterns = append(patterns, "%"+likeEscaper.Replace(term)+"%")
	}
	encoded, err := json.Marshal(patterns)
	if err != nil {
		return nil, 0, 0, err
	}
	order := "a.fetched_at DESC, a.id DESC"
	switch filters.Sort {
	case SortDateAsc:
		order = "a.fetched_at ASC, a.id ASC"
	case SortSource:
		order = "a.source ASC, a.fetched_at DESC, a.id DESC"
	}
	// ORDER BY に組み込むのは上で定義した固定句だけ。
	rows, err := db.QueryContext(ctx, `
		WITH matching AS (
			SELECT a.id, a.url, a.title, coalesce(s.name, '') AS source, a.summary, a.fetched_at
			FROM clusters AS c
			JOIN articles AS a ON a.id = c.representative_article_id
			LEFT JOIN sources AS s ON s.id = a.source_id
			WHERE (:source = '' OR s.name = :source)
			AND (:tag = '' OR EXISTS (
				SELECT 1 FROM article_tags AS at JOIN tags AS t ON t.id = at.tag_id
				WHERE at.article_id = a.id AND t.name = :tag
			))
			AND NOT EXISTS (
				SELECT 1 FROM json_each(:patterns) AS term
				WHERE a.title NOT LIKE term.value ESCAPE '\'
				AND a.summary NOT LIKE term.value ESCAPE '\'
				AND NOT EXISTS (
					SELECT 1 FROM article_tags AS at JOIN tags AS t ON t.id = at.tag_id
					WHERE at.article_id = a.id AND t.name LIKE term.value ESCAPE '\'
				)
			)
		), bounds AS (
			SELECT max(1, (count(*) + :size - 1) / :size) AS last FROM matching
		), selected AS (
			SELECT min(:page, last) AS current, last FROM bounds
		), listing AS (
			SELECT a.* FROM matching AS a
			ORDER BY `+order+`
			LIMIT :size OFFSET (SELECT (current - 1) * :size FROM selected)
		)
		SELECT current, last, a.id, a.url, a.title, a.source, a.summary, a.fetched_at,
			(SELECT json_group_array(name ORDER BY name, t.id)
			 FROM article_tags AS at JOIN tags AS t ON t.id = at.tag_id
			 WHERE at.article_id = a.id)
		FROM selected LEFT JOIN listing AS a ON true
		ORDER BY `+order,
		sql.Named("size", size), sql.Named("page", page), sql.Named("source", filters.Source),
		sql.Named("tag", filters.Tag), sql.Named("patterns", string(encoded)))
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var url, title, source, summary sql.NullString
		var id, fetchedAt sql.NullInt64
		var tags string
		if err := rows.Scan(&current, &last, &id, &url, &title, &source, &summary, &fetchedAt, &tags); err != nil {
			return nil, 0, 0, err
		}
		if !url.Valid {
			continue
		}
		article := ListedArticle{
			ID:  id.Int64,
			URL: url.String, Title: title.String, Source: source.String, Summary: summary.String,
			FetchedAt: time.Unix(fetchedAt.Int64, 0),
		}
		if err := json.Unmarshal([]byte(tags), &article.Tags); err != nil {
			return nil, 0, 0, err
		}
		articles = append(articles, article)
	}
	return articles, current, last, rows.Err()
}

type ArticleDetail struct {
	URL, Title, Source, Summary, Diagram string
	Tags                                 []string
}

func ArticlePage(ctx context.Context, db *sql.DB, id int64) (ArticleDetail, error) {
	var article ArticleDetail
	var tags string
	err := db.QueryRowContext(ctx, `
		SELECT a.url, a.title, coalesce(s.name, ''), a.summary, a.mermaid,
			(SELECT json_group_array(t.name ORDER BY t.name, t.id)
			 FROM article_tags AS at JOIN tags AS t ON t.id = at.tag_id
			 WHERE at.article_id = a.id)
		FROM articles AS a
		LEFT JOIN sources AS s ON s.id = a.source_id
		WHERE a.id = ?`, id).Scan(
		&article.URL, &article.Title, &article.Source, &article.Summary, &article.Diagram, &tags)
	if err != nil {
		return ArticleDetail{}, err
	}
	if err := json.Unmarshal([]byte(tags), &article.Tags); err != nil {
		return ArticleDetail{}, err
	}
	return article, nil
}
