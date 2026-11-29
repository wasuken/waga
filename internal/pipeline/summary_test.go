package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/owner/waga/internal/ai"
	"github.com/owner/waga/internal/logx"
)

const summaryReply = `{"summary":"記事の要点です。\n仕組みを説明します。\n結論を示します。","diagrammable":true,"mermaid":"flowchart LR\nA[入口] --> B[結果]"}`

func TestOnlyRepresentativesAndNoBodyPersistence(t *testing.T) {
	d, _ := fixture(t, false)
	d.Settings.DailyLimit = 2
	root := filepath.Dir(d.LockPath)
	d.Logger = logx.New(filepath.Join(root, "logs"), 32, nil)
	defer d.Logger.Close()
	summaries := 0
	d.Client = fakeAI(func(_ context.Context, prompt string) (string, error) {
		switch {
		case strings.Contains(prompt, "<body>"):
			summaries++
			if !strings.Contains(prompt, "BODY-SENTINEL-xyz") {
				t.Error("抽出本文がプロンプトにありません")
			}
			return summaryReply, nil
		case strings.Contains(prompt, "<existing_summary>"):
			return `{"same":true,"reason":"同じ主張"}`, nil
		default:
			return `["Article"]`, nil
		}
	})
	got, err := Run(context.Background(), d)
	if err != nil || got.Saved != 2 || got.Failed != 0 || summaries != 1 {
		t.Fatalf("run=%+v summaries=%d err=%v", got, summaries, err)
	}
	var done, members int
	if err := d.DB.QueryRow(`SELECT (SELECT count(*) FROM articles WHERE summary_state='done' AND diagrammable=1 AND mermaid LIKE 'flowchart LR%' AND summary LIKE '記事の要点%'),
		(SELECT count(*) FROM articles WHERE summary='' AND id NOT IN (SELECT representative_article_id FROM clusters))`).Scan(&done, &members); err != nil || done != 1 || members != 1 {
		t.Fatalf("done=%d members=%d err=%v", done, members, err)
	}
	if err := d.Logger.Close(); err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte("BODY-SENTINEL-xyz")) {
			t.Errorf("本文が %s に保存されました", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPendingRunsBeforeNewWorkAndRateLimit(t *testing.T) {
	d, _ := fixture(t, false)
	d.Settings.DailyLimit = 2
	ctx := context.Background()
	d.Client = fakeAI(func(_ context.Context, p string) (string, error) {
		if strings.Contains(p, "<body>") {
			return "{", nil
		}
		return "[]", nil
	})
	got, err := Run(ctx, d)
	if err != nil || got.Saved != 2 || got.Failed != 2 {
		t.Fatalf("run=%+v err=%v", got, err)
	}
	checkStates(t, d, 2, 0)
	d.Client = fakeAI(func(_ context.Context, p string) (string, error) {
		if !strings.Contains(p, "<body>") {
			t.Error("pending より先に新規処理が始まりました")
		}
		return "", ai.ErrRateLimited
	})
	got, err = Run(ctx, d)
	if err != nil || !got.RateLimited || got.Fetched != 0 || got.Failed != 1 {
		t.Fatalf("run=%+v err=%v", got, err)
	}
	checkStates(t, d, 2, 0)
	var limited bool
	if err := d.DB.QueryRow("SELECT rate_limited FROM runs ORDER BY id DESC LIMIT 1").Scan(&limited); err != nil || !limited {
		t.Fatalf("rate_limited=%v err=%v", limited, err)
	}
	d.Settings.PendingSummaryLimit = 1
	d.Client = fakeAI(func(_ context.Context, p string) (string, error) {
		if strings.Contains(p, "<body>") {
			return summaryReply, nil
		}
		return "[]", nil
	})
	if _, err := d.DB.Exec("UPDATE sources SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, d); err != nil {
		t.Fatal(err)
	}
	checkStates(t, d, 1, 1)
	if _, err := Run(ctx, d); err != nil {
		t.Fatal(err)
	}
	checkStates(t, d, 0, 2)
}

func TestCancelDuringSummary(t *testing.T) {
	d, _ := fixture(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	d.Client = fakeAI(func(ctx context.Context, p string) (string, error) {
		if !strings.Contains(p, "<body>") {
			return "[]", nil
		}
		close(entered)
		<-ctx.Done()
		return "", ctx.Err()
	})
	done := make(chan error, 1)
	go func() { _, err := Run(ctx, d); done <- err }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("要約が始まりませんでした")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("キャンセルが間に合いません")
	}
	checkStates(t, d, 1, 0)
	var failures int
	if err := d.DB.QueryRow("SELECT failure_count FROM runs").Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("キャンセル時の失敗件数 = %d, err = %v", failures, err)
	}
}

func checkStates(t *testing.T, d Deps, pending, done int) {
	t.Helper()
	var p, n int
	if err := d.DB.QueryRow(`SELECT count(*) FILTER(WHERE summary_state='pending'), count(*) FILTER(WHERE summary_state='done') FROM articles`).Scan(&p, &n); err != nil || p != pending || n != done {
		t.Fatalf("pending=%d done=%d err=%v", p, n, err)
	}
}

func TestRejectedDiagramSavesSummaryAndPendingComparisonUsesTitle(t *testing.T) {
	d, _ := fixture(t, false)
	d.Settings.DailyLimit = 2
	summaries := 0
	d.Client = fakeAI(func(_ context.Context, p string) (string, error) {
		switch {
		case strings.Contains(p, "<body>"):
			summaries++
			if summaries <= 3 {
				return "{", nil
			}
			return `{"summary":"第一行\n第二行\n第三行","diagrammable":true,"mermaid":"flowchart LR\nclick A call f()"}`, nil
		case strings.Contains(p, "<existing_title>"):
			if strings.Contains(p, "<existing_summary>") {
				t.Error("要約保留中の候補の比較に要約欄が含まれました")
			}
			return `{"same":false,"reason":"別の主張"}`, nil
		default:
			return `["Article"]`, nil
		}
	})
	got, err := Run(context.Background(), d)
	if err != nil || got.Saved != 2 || got.Failed != 1 || summaries != 4 {
		t.Fatalf("run=%+v summaries=%d err=%v", got, summaries, err)
	}
	checkStates(t, d, 1, 1)
	var summary, diagram string
	var diagrammable bool
	err = d.DB.QueryRow("SELECT summary, mermaid, diagrammable FROM articles WHERE summary_state='done'").
		Scan(&summary, &diagram, &diagrammable)
	if err != nil || summary != "第一行\n第二行\n第三行" || diagram != "" || diagrammable {
		t.Fatalf("summary=%q diagram=%q diagrammable=%v err=%v", summary, diagram, diagrammable, err)
	}
}

func TestSummaryFailuresInRunLogs(t *testing.T) {
	d, _ := fixture(t, false)
	d.Settings.DailyLimit = 1
	root := filepath.Join(filepath.Dir(d.LockPath), "logs")
	d.Logger = logx.New(root, 32, nil)
	defer d.Logger.Close()
	ctx := t.Context()
	start := time.Now()
	d.Client = fakeAI(func(_ context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "<body>") {
			return "", errors.New("先頭\r\n" + strings.Repeat("理由", 120) + "末尾")
		}
		return "[]", nil
	})
	first, err := Run(ctx, d)
	if err != nil || first.Saved != 1 || first.Failed != 1 {
		t.Fatalf("新着処理 = %+v, err = %v", first, err)
	}
	var articleID int64
	if err := d.DB.QueryRow("SELECT id FROM articles").Scan(&articleID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec("UPDATE sources SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	d.Client = fakeAI(func(_ context.Context, _ string) (string, error) {
		return `{"summary":"1文だけ。","diagrammable":false,"mermaid":""}`, nil
	})
	second, err := Run(ctx, d)
	if err != nil || second.Saved != 0 || second.Failed != 1 {
		t.Fatalf("再処理 = %+v, err = %v", second, err)
	}
	var firstID, secondID int64
	if err := d.DB.QueryRow("SELECT min(id), max(id) FROM runs").Scan(&firstID, &secondID); err != nil {
		t.Fatal(err)
	}
	if err := d.Logger.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		runID int64
		want  string
		long  bool
	}{
		{firstID, "先頭 理由", true},
		{secondID, "要約は2〜6行が必要です(実際: 1行)", false},
	} {
		lines, _, err := logx.ReadRunLogs(ctx, root, tc.runID, start, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var found int
		for _, line := range lines {
			var failure logx.RunFailureRecord
			if err := json.Unmarshal([]byte(line.JSON), &failure); err != nil {
				t.Fatal(err)
			}
			if failure.Stage == "" {
				continue
			}
			found++
			size := utf8.RuneCountInString(failure.Error)
			if line.Kind != "run" || failure.RunID != tc.runID || failure.ArticleID != articleID ||
				failure.Stage != "summary" || !strings.Contains(failure.Error, tc.want) ||
				strings.ContainsAny(failure.Error, "\r\n") || size > 200 || (tc.long && size != 200) {
				t.Errorf("実行ログが不正です: %+v (%d 文字)", failure, size)
			}
		}
		if found != 1 {
			t.Errorf("実行 %d の要約失敗ログが %d 件です", tc.runID, found)
		}
	}
}
