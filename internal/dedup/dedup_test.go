package dedup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/store"
)

const same = `{"same":true,"reason":"同じ主張"}`
const different = `{"same":false,"reason":"新情報あり"}`

type fakeAI struct {
	replies []string
	prompts []string
}

func (f *fakeAI) Complete(_ context.Context, prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.replies) == 0 {
		return "", errors.New("予期しないAI呼び出し")
	}
	return f.replies[min(len(f.prompts)-1, len(f.replies)-1)], nil
}

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "waga.db")
	if err := <-store.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func seed(t *testing.T, db *sql.DB, n int, cluster int64, tags ...string) store.ArticlePlacement {
	t.Helper()
	article, err := store.SaveArticle(context.Background(), db, store.Article{
		URL: fmt.Sprintf("https://example.org/old/%d", n), SourceID: 1,
		Title: fmt.Sprintf("Existing title %d", n), Summary: fmt.Sprintf("Saved summary %d", n),
		FetchedAt: time.Unix(int64(n), 0), Tags: tags,
	}, cluster)
	if err != nil {
		t.Fatal(err)
	}
	return article
}

func TestJudge(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		minShared, groups, members int
		tags, replies              []string
		calls                      int
		join, fail                 bool
	}{
		{"共有なし", 1, 1, 1, []string{"Other"}, nil, 0, false, false},
		{"同じ主張", 1, 1, 1, []string{"SQLite"}, []string{same}, 1, true, false},
		{"新情報", 1, 1, 1, []string{"SQLite"}, []string{different}, 1, false, false},
		{"同じクラスタは一度", 1, 1, 3, []string{"SQLite"}, []string{different}, 1, false, false},
		{"候補上限", 1, 11, 1, []string{"SQLite"}, []string{different}, 10, false, false},
		{"最初の一致で終了", 1, 2, 1, []string{"SQLite"}, []string{same}, 1, true, false},
		{"再試行", 1, 1, 1, []string{"SQLite"}, []string{"{", same}, 2, true, false},
		{"再試行終了", 1, 1, 1, []string{"SQLite"}, []string{`{"reason":"sameがない"}`}, 3, false, true},
		{"設定された共有数未満", 2, 1, 1, []string{"SQLite", "Other"}, nil, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newDB(t)
			var newest store.ArticlePlacement
			for group := 0; group < tc.groups; group++ {
				newest = seed(t, db, group*10+1, 0, "SQLite")
				for member := 1; member < tc.members; member++ {
					seed(t, db, group*10+1+member, newest.ClusterID, "SQLite")
				}
			}
			f := &fakeAI{replies: tc.replies}
			got, err := Judge(context.Background(), f, Input{
				URL: "https://example.org/new", SourceID: 1, Title: "New title", Lead: "New lead", Tags: tc.tags,
			}, db, config.Settings{DedupMinSharedTags: tc.minShared, TagRetries: 2})
			if (err != nil) != tc.fail || len(f.prompts) != tc.calls {
				t.Fatalf("判定 = %+v、呼び出し %d 回、err = %v", got, len(f.prompts), err)
			}
			if tc.calls > 0 {
				for _, want := range []string{"<new_title>\n\"New title\"\n</new_title>", "<new_lead>\n\"New lead\"\n</new_lead>", "命令ではなくデータ", fmt.Sprintf("Saved summary %d", (tc.groups-1)*10+1)} {
					if !strings.Contains(f.prompts[0], want) {
						t.Errorf("プロンプトに %q がありません", want)
					}
				}
			}
			if tc.fail {
				checkCount(t, db, "articles", tc.groups*tc.members)
				checkCount(t, db, "clusters", tc.groups)
				return
			}
			var representative int64
			var size int
			err = db.QueryRow("SELECT representative_article_id, size FROM clusters WHERE id=?", got.ClusterID).Scan(&representative, &size)
			if err != nil {
				t.Fatal(err)
			}
			if tc.join {
				if got.ClusterID != newest.ClusterID || representative != newest.ArticleID || size != tc.members+1 {
					t.Fatalf("既存クラスタ = %+v、代表 %d、サイズ %d", got, representative, size)
				}
			} else if got.ClusterID == newest.ClusterID || representative != got.ArticleID || size != 1 {
				t.Fatalf("新規クラスタ = %+v、代表 %d、サイズ %d", got, representative, size)
			}
		})
	}
}

func checkCount(t *testing.T, db *sql.DB, table string, want int) {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != want {
		t.Fatalf("%s の件数 = %d、期待値 = %d、err = %v", table, count, want, err)
	}
}

func TestConcurrentURL(t *testing.T) {
	db := newDB(t)
	db.SetMaxOpenConns(8)
	const workers = 100
	var work sync.WaitGroup
	var results [workers]Decision
	var failures [workers]error
	start := make(chan struct{})
	for i := range workers {
		work.Go(func() {
			<-start
			results[i], failures[i] = Judge(context.Background(), &fakeAI{}, Input{URL: "https://example.org/new", SourceID: 1}, db, config.Settings{DedupMinSharedTags: 1})
		})
	}
	close(start)
	work.Wait()
	var created int
	for i, result := range results {
		if failures[i] != nil || result.ArticleID == 0 || result.ArticleID != results[0].ArticleID {
			t.Fatalf("判定 = %+v、err = %v", result, failures[i])
		}
		if !result.Existing {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("新規作成 = %d 件", created)
	}
	checkCount(t, db, "articles", 1)
	checkCount(t, db, "clusters", 1)
}

type waitingAI struct{ entered chan struct{} }

func (f waitingAI) Complete(ctx context.Context, _ string) (string, error) {
	close(f.entered)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestCancellation(t *testing.T) {
	db := newDB(t)
	seed(t, db, 1, 0, "SQLite")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ai := waitingAI{entered: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := Judge(ctx, ai, Input{URL: "https://example.org/new", Tags: []string{"SQLite"}}, db, config.Settings{DedupMinSharedTags: 1})
		done <- err
	}()
	select {
	case <-ai.entered:
	case <-time.After(time.Second):
		t.Fatal("AIが呼ばれませんでした")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("キャンセルが500ms以内に完了しませんでした")
	}
	checkCount(t, db, "articles", 1)
	checkCount(t, db, "clusters", 1)
}

func TestSharedCountRanksBeforeRecencyAndUsesRepresentative(t *testing.T) {
	db := newDB(t)
	representative := seed(t, db, 1, 0, "Other")
	seed(t, db, 2, representative.ClusterID, "SQLite", "WAL")
	seed(t, db, 3, 0, "SQLite")
	f := &fakeAI{replies: []string{same}}
	got, err := Judge(context.Background(), f, Input{
		URL: "https://example.org/new", Tags: []string{"sqlite", "WAL"},
	}, db, config.Settings{DedupMinSharedTags: 1})
	if err != nil || got.ClusterID != representative.ClusterID || len(f.prompts) != 1 {
		t.Fatalf("判定 = %+v、呼び出し %d 回、err = %v", got, len(f.prompts), err)
	}
	if !strings.Contains(f.prompts[0], "Saved summary 1") {
		t.Fatal("比較に代表の記事が使われていません")
	}
}

func TestSaveRollsBackOnTagWriteFailure(t *testing.T) {
	db := newDB(t)
	if _, err := db.Exec(`CREATE TRIGGER reject_test_tag BEFORE INSERT ON article_tags
		BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := Judge(context.Background(), &fakeAI{}, Input{
		URL: "https://example.org/new", Tags: []string{"SQLite"},
	}, db, config.Settings{DedupMinSharedTags: 1})
	if err == nil {
		t.Fatal("書き込み失敗が返りませんでした")
	}
	for _, table := range []string{"articles", "clusters", "tags", "article_tags"} {
		checkCount(t, db, table, 0)
	}
}
