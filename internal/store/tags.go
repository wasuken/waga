package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/owner/waga/internal/tagname"
)

const existingTagLimit = 200 // 未決。暫定値。

// ListTags はプロンプトに渡す既存タグ名を新しい順に返す。
func ListTags(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM tags ORDER BY created_at DESC, id DESC LIMIT ?", existingTagLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tags = append(tags, name)
	}
	return tags, rows.Err()
}

// AddTagAlias は既存タグへの別名を登録する。DBを待てる処理から呼ぶ。
func AddTagAlias(ctx context.Context, db *sql.DB, alias string, tagID int64) error {
	key := tagname.Key(alias)
	if key == "" {
		return errors.New("タグの別名が空です")
	}
	_, err := db.ExecContext(ctx, "INSERT INTO tag_aliases (alias, tag_id) VALUES (?, ?)", key, tagID)
	return err
}

// LookupTagAlias は別名に対応する代表名を返す。
func LookupTagAlias(ctx context.Context, db *sql.DB, alias string) (string, error) {
	var name string
	err := db.QueryRowContext(ctx, `SELECT tags.name FROM tag_aliases
		JOIN tags ON tags.id = tag_aliases.tag_id WHERE tag_aliases.alias = ?`, tagname.Key(alias)).Scan(&name)
	return name, err
}

func ListTagAliases(ctx context.Context, db *sql.DB) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT tag_aliases.alias, tags.name FROM tag_aliases
		JOIN tags ON tags.id = tag_aliases.tag_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	aliases := make(map[string]string)
	for rows.Next() {
		var alias, name string
		if err := rows.Scan(&alias, &name); err != nil {
			return nil, err
		}
		aliases[alias] = name
	}
	return aliases, rows.Err()
}
