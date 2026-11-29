package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

type ListedArticle struct {
	ID                     int64
	Title, Source, Summary string
	Pending, HasDiagram    bool
	Tags                   []string
	FetchedAt              time.Time
}

const (
	SortDateDesc = "date_desc"
	SortDateAsc  = "date_asc"
	SortSource   = "source"
)

type ArticleFilters struct {
	Query, Sort, Tag, Source string
	State                    string
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

type RepresentativePage struct {
	Articles      []ListedArticle
	Current, Last int
	Done, Pending int
}

// ListRepresentatives は絞り込み後の件数と一覧を同じSQLiteスナップショットから取得する。
// page と size は正の整数を指定する。
func ListRepresentatives(ctx context.Context, db *sql.DB, page, size int, filters ArticleFilters) (RepresentativePage, error) {
	patterns := make([]string, 0)
	for _, term := range strings.Fields(filters.Query) {
		patterns = append(patterns, "%"+likeEscaper.Replace(term)+"%")
	}
	encoded, err := json.Marshal(patterns)
	if err != nil {
		return RepresentativePage{}, err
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
			SELECT a.id, a.title, coalesce(s.name, '') AS source, a.summary, a.fetched_at,
				a.summary_state AS state, a.mermaid <> '' AS has_diagram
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
			SELECT count(*) FILTER (WHERE state = 'done') AS done,
				count(*) FILTER (WHERE state = 'pending') AS pending_count
			FROM matching
		), selected AS (
			SELECT min(:page, last) AS current, last, done, pending_count
			FROM (
				SELECT *, max(1, (CASE :state WHEN 'done' THEN done WHEN 'pending' THEN pending_count ELSE done + pending_count END + :size - 1) / :size) AS last
				FROM bounds
			)
		), listing AS (
			SELECT a.* FROM matching AS a
			WHERE :state = '' OR a.state = :state
			ORDER BY `+order+`
			LIMIT :size OFFSET (SELECT (current - 1) * :size FROM selected)
		)
		SELECT current, last, done, pending_count, a.id, a.title, a.source, a.summary,
			a.fetched_at, a.state = 'pending', a.has_diagram,
			(SELECT json_group_array(name ORDER BY name, t.id)
			 FROM article_tags AS at JOIN tags AS t ON t.id = at.tag_id
			 WHERE at.article_id = a.id)
		FROM selected LEFT JOIN listing AS a ON true
		ORDER BY `+order,
		sql.Named("size", size), sql.Named("page", page), sql.Named("source", filters.Source),
		sql.Named("state", filters.State), sql.Named("tag", filters.Tag), sql.Named("patterns", string(encoded)))
	if err != nil {
		return RepresentativePage{}, err
	}
	defer rows.Close()
	var result RepresentativePage
	for rows.Next() {
		var title, source, summary sql.NullString
		var pending, hasDiagram sql.NullBool
		var id, fetchedAt sql.NullInt64
		var tags string
		if err := rows.Scan(&result.Current, &result.Last, &result.Done, &result.Pending,
			&id, &title, &source, &summary, &fetchedAt, &pending, &hasDiagram, &tags); err != nil {
			return RepresentativePage{}, err
		}
		if !id.Valid {
			continue
		}
		article := ListedArticle{
			ID:      id.Int64,
			Pending: pending.Bool, HasDiagram: hasDiagram.Bool,
			Title: title.String, Source: source.String, Summary: summary.String,
			FetchedAt: time.Unix(fetchedAt.Int64, 0),
		}
		if err := json.Unmarshal([]byte(tags), &article.Tags); err != nil {
			return RepresentativePage{}, err
		}
		result.Articles = append(result.Articles, article)
	}
	return result, rows.Err()
}

type RelatedArticle struct {
	ID    int64
	Title string
}

type ArticleDetail struct {
	URL, Title, Source, Summary, Diagram string
	Tags                                 []string
	FetchedAt                            time.Time
	Pending                              bool
	Related                              []RelatedArticle
}

func ArticlePage(ctx context.Context, db *sql.DB, id int64) (ArticleDetail, error) {
	var article ArticleDetail
	var tags, related string
	var fetchedAt int64
	err := db.QueryRowContext(ctx, `
		SELECT a.url, a.title, coalesce(s.name, ''), a.summary, a.mermaid,
			a.fetched_at, a.summary_state = 'pending',
			(SELECT json_group_array(t.name ORDER BY t.name, t.id)
			 FROM article_tags AS at JOIN tags AS t ON t.id = at.tag_id
			 WHERE at.article_id = a.id),
			(SELECT json_group_array(json_object('id', r.id, 'title', r.title)
				ORDER BY r.fetched_at DESC, r.id DESC)
			 FROM articles AS r WHERE r.cluster_id = a.cluster_id AND r.id <> a.id)
		FROM articles AS a
		LEFT JOIN sources AS s ON s.id = a.source_id
		WHERE a.id = ?`, id).Scan(
		&article.URL, &article.Title, &article.Source, &article.Summary, &article.Diagram,
		&fetchedAt, &article.Pending, &tags, &related)
	if err != nil {
		return ArticleDetail{}, err
	}
	if err := json.Unmarshal([]byte(tags), &article.Tags); err != nil {
		return ArticleDetail{}, err
	}
	if err := json.Unmarshal([]byte(related), &article.Related); err != nil {
		return ArticleDetail{}, err
	}
	article.FetchedAt = time.Unix(fetchedAt, 0)
	return article, nil
}
