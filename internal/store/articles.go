package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/owner/waga/internal/tagname"
)

type Article struct {
	URL        string
	SourceID   int64
	Title      string
	Summary    string
	FetchedAt  time.Time
	Tags       []string
	RecordSeen bool
}

type ArticlePlacement struct {
	ArticleID int64
	ClusterID int64
	Existing  bool
}

type Representative struct {
	ClusterID int64
	Title     string
	Summary   string
}

type articleQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// FindArticle はURLが未登録なら sql.ErrNoRows を返す。
func FindArticle(ctx context.Context, db *sql.DB, url string) (ArticlePlacement, error) {
	return findArticle(ctx, db, url)
}

func findArticle(ctx context.Context, db articleQuerier, url string) (ArticlePlacement, error) {
	var result ArticlePlacement
	err := db.QueryRowContext(ctx, "SELECT id, cluster_id FROM articles WHERE url = ?", url).
		Scan(&result.ArticleID, &result.ClusterID)
	result.Existing = err == nil
	return result, err
}

// DedupCandidates はクラスタ内で最も共有タグが多い記事の順位を使い、代表記事を返す。
func DedupCandidates(ctx context.Context, db *sql.DB, tags []string, minShared, limit int) ([]Representative, error) {
	clean := make([]string, 0, len(tags))
	for _, tag := range tags {
		if name := tagname.Clean(tag); name != "" {
			clean = append(clean, name)
		}
	}
	if len(clean) == 0 {
		return nil, nil
	}
	names, err := json.Marshal(clean)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `WITH matching AS (
		SELECT a.id, a.cluster_id, a.fetched_at, COUNT(DISTINCT t.name COLLATE NOCASE) AS shared
		FROM tags AS t
		JOIN article_tags AS at ON at.tag_id = t.id
		JOIN articles AS a ON a.id = at.article_id
		WHERE t.name COLLATE NOCASE IN (SELECT value FROM json_each(?))
		GROUP BY a.id
		HAVING shared >= ?
	), ranked AS (
		SELECT *, ROW_NUMBER() OVER (
			PARTITION BY cluster_id ORDER BY shared DESC, fetched_at DESC, id DESC
		) AS rank
		FROM matching
	)
	SELECT c.id, representative.title, representative.summary
	FROM ranked AS r
	JOIN clusters AS c ON c.id = r.cluster_id
	JOIN articles AS representative ON representative.id = c.representative_article_id
	WHERE r.rank = 1
	ORDER BY r.shared DESC, r.fetched_at DESC, r.id DESC
	LIMIT ?`, string(names), minShared, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Representative
	for rows.Next() {
		var candidate Representative
		if err := rows.Scan(&candidate.ClusterID, &candidate.Title, &candidate.Summary); err != nil {
			return nil, err
		}
		result = append(result, candidate)
	}
	return result, rows.Err()
}

// SaveArticle は記事、タグ、クラスタを一括で保存する。clusterID が0なら新規クラスタを作る。
func SaveArticle(ctx context.Context, db *sql.DB, article Article, clusterID int64) (ArticlePlacement, error) {
	// store.Open の BEGIN IMMEDIATE によりURL確認からコミットまで書き込みを直列化する。
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ArticlePlacement{}, err
	}
	defer tx.Rollback()

	existing, err := findArticle(ctx, tx, article.URL)
	if err == nil {
		return existing, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ArticlePlacement{}, err
	}
	if article.RecordSeen {
		isNew, err := markSeen(ctx, tx, article.URL, article.SourceID)
		if err != nil {
			return ArticlePlacement{}, err
		}
		if !isNew {
			return ArticlePlacement{Existing: true}, tx.Commit()
		}
	}
	now := time.Now()
	if article.FetchedAt.IsZero() {
		article.FetchedAt = now
	}
	newCluster := clusterID == 0
	if newCluster {
		err := tx.QueryRowContext(ctx, `INSERT INTO clusters(size, created_at)
			VALUES (1, ?) RETURNING id`, now.Unix()).Scan(&clusterID)
		if err != nil {
			return ArticlePlacement{}, err
		}
	}

	summaryState := "pending"
	if !newCluster || article.Summary != "" {
		summaryState = "done"
	}
	result := ArticlePlacement{ClusterID: clusterID}
	err = tx.QueryRowContext(ctx, `INSERT INTO articles(url, source_id, title, summary, fetched_at, cluster_id, summary_state)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		article.URL, article.SourceID, article.Title, article.Summary, article.FetchedAt.Unix(), clusterID, summaryState).Scan(&result.ArticleID)
	if err != nil {
		return ArticlePlacement{}, err
	}
	if err := saveArticleTags(ctx, tx, result.ArticleID, article.Tags, now.Unix()); err != nil {
		return ArticlePlacement{}, err
	}
	if newCluster {
		_, err = tx.ExecContext(ctx, "UPDATE clusters SET representative_article_id = ? WHERE id = ?", result.ArticleID, clusterID)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE clusters SET size = size + 1 WHERE id = ?", clusterID)
	}
	if err != nil {
		return ArticlePlacement{}, err
	}
	if err := tx.Commit(); err != nil {
		return ArticlePlacement{}, err
	}
	return result, nil
}

func saveArticleTags(ctx context.Context, tx *sql.Tx, articleID int64, tags []string, now int64) error {
	for _, raw := range tags {
		name := tagname.Clean(raw)
		if name == "" {
			continue
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO tags(name, created_at)
			SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM tags WHERE name = ? COLLATE NOCASE)`, name, now, name)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO article_tags(article_id, tag_id)
			SELECT ?, id FROM tags WHERE name = ? COLLATE NOCASE ORDER BY id LIMIT 1
			ON CONFLICT(article_id, tag_id) DO NOTHING`, articleID, name)
		if err != nil {
			return err
		}
	}
	return nil
}
