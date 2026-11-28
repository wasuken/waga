package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
)

func TestTagAliases(t *testing.T) {
	ctx := context.Background()
	db := openMigratedTestDB(t)
	if _, err := db.Exec("INSERT INTO tags (id, name, created_at) VALUES (1, 'PostgreSQL', 10)"); err != nil {
		t.Fatal(err)
	}
	if err := AddTagAlias(ctx, db, "  Postgres   DB  ", 1); err != nil {
		t.Fatal(err)
	}
	name, err := LookupTagAlias(ctx, db, " POSTGRES db ")
	if err != nil || name != "PostgreSQL" {
		t.Fatalf("別名の引き当て = %q, %v", name, err)
	}
	if _, err := LookupTagAlias(ctx, db, "unknown"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("未知の別名 err = %v", err)
	}
	if err := AddTagAlias(ctx, db, "invalid", 999); err == nil {
		t.Fatal("存在しないタグの別名が登録されました")
	}
}

func TestListTagsOrderAndLimit(t *testing.T) {
	db := openMigratedTestDB(t)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 1; i <= 205; i++ {
		if _, err := tx.Exec("INSERT INTO tags (name, created_at) VALUES (?, ?)", fmt.Sprintf("tag-%03d", i), i/2); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	names, err := ListTags(context.Background(), db)
	if err != nil || len(names) != 200 {
		t.Fatalf("件数 = %d, err = %v", len(names), err)
	}
	for i, name := range names {
		if want := fmt.Sprintf("tag-%03d", 205-i); name != want {
			t.Fatalf("位置 %d = %q, want %q", i, name, want)
		}
	}
}
