package pipeline

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/owner/waga/internal/ai"
	"github.com/owner/waga/internal/article"
	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/dedup"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/store"
	"github.com/owner/waga/internal/summarize"
	"github.com/owner/waga/internal/tagger"
	"github.com/owner/waga/internal/urlnorm"
)

var (
	ErrAIUnconfigured  = errors.New("AI未設定")
	ErrAIClientMissing = errors.New("AIクライアントが接続されていません")
)

type Deps struct {
	DB       *sql.DB
	Fetcher  *fetch.Fetcher
	Settings config.Settings
	LockPath string
	Client   ai.Client
	Logger   *logx.Writer
}

type Summary = store.RunCounts

type candidate struct {
	fetch.Candidate
	sourceID   int64
	sourceName string
	fetchedAt  time.Time
}

// Run はバックグラウンドワーカーまたは一回実行のCLIから呼び出す。
func Run(ctx context.Context, deps Deps) (summary Summary, err error) {
	lock, err := acquireLock(deps.LockPath)
	if err != nil {
		return summary, err
	}
	defer lock.Close()
	if deps.Client == nil {
		if strings.TrimSpace(deps.Settings.AIEndpoint) == "" {
			return summary, ErrAIUnconfigured
		}
		return summary, ErrAIClientMissing
	}
	if deps.Settings.DailyLimit < 1 || deps.Settings.PendingSummaryLimit < 1 || deps.DB == nil || deps.Fetcher == nil {
		return summary, errors.New("実行に必要な設定または依存先がありません")
	}
	started := time.Now()
	runID, err := store.StartRun(ctx, deps.DB, started)
	if err != nil {
		return summary, err
	}
	defer func() {
		finished := time.Now()
		duration := finished.Sub(started)
		// 中断時も取得・保存済みの件数を短い期限内で確定する。
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 200*time.Millisecond)
		defer cancel()
		err = errors.Join(err, store.FinishRun(finishCtx, deps.DB, runID, finished, duration, summary))
		if deps.Logger != nil {
			deps.Logger.Run(logx.RunRecord{RunID: runID, Finished: true, StartedAt: started.Unix(), FinishedAt: finished.Unix(),
				Processed: summary.Saved, Saved: summary.Saved, Failures: summary.Failed, DurationMS: duration.Milliseconds(),
				Fetched: summary.Fetched, Seen: summary.Seen, Limited: summary.Limited, RateLimited: summary.RateLimited})
		}
	}()
	if err := retrySummaries(ctx, deps, runID, &summary); err != nil || summary.RateLimited {
		return summary, err
	}
	candidates, err := collect(ctx, deps, runID, &summary)
	if err != nil {
		return summary, err
	}
	if len(candidates) == 0 {
		return summary, nil
	}
	aliases, err := store.ListTagAliases(ctx, deps.DB)
	if err != nil {
		return summary, err
	}
	for _, item := range candidates {
		existing, err := store.ListTags(ctx, deps.DB)
		if err != nil {
			return summary, err
		}
		tags, err := tagger.Tag(ctx, deps.Client, tagger.Input{Title: item.Title, Lead: item.Excerpt}, existing, aliases, deps.Settings)
		var decision dedup.Decision
		if err == nil {
			decision, err = dedup.Judge(ctx, deps.Client, dedup.Input{URL: item.URL, SourceID: item.sourceID, Title: item.Title,
				Lead: item.Excerpt, Tags: tags, FetchedAt: item.fetchedAt, RecordSeen: true}, deps.DB, deps.Settings)
		}
		if err == nil {
			if decision.Existing {
				summary.Seen++
			} else {
				summary.Saved++
				if !decision.Same {
					err = summarizeArticle(ctx, deps, runID, store.PendingSummary{
						ArticleID: decision.ArticleID, URL: item.URL, Title: item.Title, SourceName: item.sourceName,
					})
				}
			}
		}
		if err := recordFailure(ctx, &summary, err); err != nil || summary.RateLimited {
			return summary, err
		}
	}
	return summary, ctx.Err()
}

func recordFailure(ctx context.Context, summary *Summary, err error) error {
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		summary.Failed++
		summary.RateLimited = errors.Is(err, ai.ErrRateLimited)
	}
	return nil
}

func retrySummaries(ctx context.Context, deps Deps, runID int64, summary *Summary) error {
	pending, err := store.ListPendingSummaries(ctx, deps.DB, deps.Settings.PendingSummaryLimit)
	if err != nil {
		return err
	}
	for _, job := range pending {
		err := summarizeArticle(ctx, deps, runID, job)
		if err := recordFailure(ctx, summary, err); err != nil || summary.RateLimited {
			return err
		}
	}
	return nil
}

func summarizeArticle(ctx context.Context, deps Deps, runID int64, job store.PendingSummary) (err error) {
	defer func() {
		if deps.Logger != nil && err != nil && ctx.Err() == nil {
			deps.Logger.RunFailure(logx.RunFailureRecord{
				RunID: runID, ArticleID: job.ArticleID, Stage: "summary", Error: err.Error(),
			})
		}
	}()
	body, err := article.FetchBodyWith(ctx, job.URL, deps.Settings, deps.Fetcher)
	if err != nil {
		return err
	}
	result, err := summarize.Summarize(ctx, deps.Client, summarize.Input{
		Title: job.Title, SourceName: job.SourceName, Body: body,
	}, deps.Settings)
	if err != nil {
		return err
	}
	return store.FinishSummary(ctx, deps.DB, job.ArticleID, result.Summary, result.Diagrammable, result.Mermaid)
}

func collect(ctx context.Context, deps Deps, id int64, summary *Summary) ([]candidate, error) {
	enabled, err := store.ListEnabledSources(ctx, deps.DB)
	if err != nil {
		return nil, err
	}
	sources := make([]fetch.Source, 0, len(enabled))
	names := make(map[int64]string, len(enabled))
	for _, s := range enabled {
		names[s.ID] = s.Name
		sources = append(sources, fetch.Source{ID: s.ID, URL: s.URL, Kind: s.Kind, ScoreMethod: s.ScoreMethod})
	}
	bySource := make(map[int64][]candidate)
	for r := range deps.Fetcher.FetchAll(ctx, id, sources) {
		summary.Fetched += r.Count
		if ctx.Err() != nil {
			continue
		}
		if r.Category != logx.OK && r.Category != logx.Empty || r.StatusError != nil {
			summary.Failed++
		}
		at := time.Now()
		for _, item := range r.Candidates {
			bySource[r.SourceID] = append(bySource[r.SourceID], candidate{Candidate: item, sourceID: r.SourceID, sourceName: names[r.SourceID], fetchedAt: at})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var ranked []candidate
	for _, s := range sources {
		ranked = append(ranked, bySource[s.ID]...)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.HasFeedScore != b.HasFeedScore {
			return a.HasFeedScore
		}
		return a.HasFeedScore && a.FeedScore > b.FeedScore
	})
	batch := make(map[string]bool)
	selected := ranked[:0]
	for _, item := range ranked {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		address, err := urlnorm.Normalize(item.URL)
		if err != nil {
			summary.Failed++
			continue
		}
		if batch[address] {
			summary.Seen++
			continue
		}
		seen, err := store.IsSeen(ctx, deps.DB, address)
		if err != nil {
			return nil, err
		}
		if seen {
			summary.Seen++
			continue
		}
		batch[address] = true
		item.URL = address
		if len(selected) == deps.Settings.DailyLimit {
			summary.Limited++
			continue
		}
		selected = append(selected, item)
	}
	return selected, nil
}
