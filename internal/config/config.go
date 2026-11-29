package config

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
)

type Settings struct {
	AIEndpoint               string
	AIModel                  string
	AIMaxTokens              int
	AITimeoutSec             int
	RunLockPath              string
	DailyLimit               int
	PageSize                 int
	LogRetentionDays         int
	AIRetentionDays          int
	AutoStopSources          bool
	FetchParallelism         int
	FetchHostIntervalSeconds int
	FetchTimeoutSeconds      int
	FetchRedirectLimit       int
	SourceStatusWindow       int
	MaxTags                  int
	TagRetries               int
	DedupMinSharedTags       int
	BodyMaxChars             int
	MermaidMaxLines          int
	MermaidMaxChars          int
	PendingSummaryLimit      int
}

type setting struct {
	key       string
	value     string
	field     any
	allowZero bool
}

func definitions(values *Settings) []setting {
	return []setting{
		{"body_max_chars", "8000", &values.BodyMaxChars, false},             // 未決。
		{"mermaid_max_lines", "40", &values.MermaidMaxLines, false},         // 未決。
		{"mermaid_max_chars", "2000", &values.MermaidMaxChars, false},       // 未決。
		{"pending_summary_limit", "10", &values.PendingSummaryLimit, false}, // 未決。
		{"ai_endpoint", `"http://127.0.0.1:8082"`, &values.AIEndpoint, false},
		{"ai_model", `"anthropic/nvidia_nim/nvidia/nemotron-3-ultra-550b-a55b"`, &values.AIModel, false},
		{"ai_max_tokens", "2048", &values.AIMaxTokens, false},
		{"ai_timeout_sec", "120", &values.AITimeoutSec, false},
		{"run_lock_path", `""`, &values.RunLockPath, false},
		{"daily_limit", "20", &values.DailyLimit, false}, // 未決。暫定値。
		{"page_size", "20", &values.PageSize, false},
		{"log_retention_days", "30", &values.LogRetentionDays, false},
		{"ai_retention_days", "7", &values.AIRetentionDays, false},
		{"auto_stop_sources", "false", &values.AutoStopSources, false},
		{"fetch_parallelism", "4", &values.FetchParallelism, false},                  // 未決。
		{"fetch_host_interval_seconds", "1", &values.FetchHostIntervalSeconds, true}, // 未決。
		{"fetch_timeout_seconds", "15", &values.FetchTimeoutSeconds, false},          // 未決。
		{"fetch_redirect_limit", "5", &values.FetchRedirectLimit, true},              // 未決。
		{"dedup_min_shared_tags", "1", &values.DedupMinSharedTags, false},            // 未決。
		{"max_tags", "4", &values.MaxTags, false},
		{"tag_retries", "2", &values.TagRetries, true},                    // 未決。
		{"source_status_window", "10", &values.SourceStatusWindow, false}, // 未決。
	}
}

func (s setting) valid(value int) bool {
	return value > 0 || (s.allowZero && value == 0)
}

func Load(ctx context.Context, db *sql.DB) (Settings, error) {
	rows, err := db.QueryContext(ctx, "SELECT key, value FROM settings")
	if err != nil {
		return Settings{}, err
	}
	defer rows.Close()
	saved := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return Settings{}, err
		}
		saved[key] = value
	}
	if err := rows.Err(); err != nil {
		return Settings{}, err
	}

	return fromSaved(saved)
}

func Defaults() (Settings, error) {
	return fromSaved(nil)
}

func fromSaved(saved map[string]string) (Settings, error) {
	var values Settings
	for _, item := range definitions(&values) {
		value, ok := saved[item.key]
		if !ok {
			value = item.value
		}
		switch field := item.field.(type) {
		case *string:
			if err := json.Unmarshal([]byte(value), field); err != nil {
				return Settings{}, fmt.Errorf("%s は文字列で指定してください", item.key)
			}
		case *int:
			number, err := strconv.Atoi(value)
			if err != nil || !item.valid(number) {
				return Settings{}, fmt.Errorf("%s の整数値が範囲外です", item.key)
			}
			*field = number
		case *bool:
			if value != "true" && value != "false" {
				return Settings{}, fmt.Errorf("%s は真偽値で指定してください", item.key)
			}
			*field = value == "true"
		}
	}
	return values, nil
}

// Save は設定のスナップショットを1トランザクションで非同期に保存する。
func Save(ctx context.Context, db *sql.DB, values Settings) <-chan error {
	result := make(chan error, 1)
	go func() {
		defer close(result)
		result <- save(ctx, db, values)
	}()
	return result
}

func save(ctx context.Context, db *sql.DB, values Settings) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range definitions(&values) {
		var value string
		switch field := item.field.(type) {
		case *string:
			encoded, _ := json.Marshal(*field)
			value = string(encoded)
		case *int:
			if !item.valid(*field) {
				return fmt.Errorf("%s の整数値が範囲外です", item.key)
			}
			value = strconv.Itoa(*field)
		case *bool:
			value = strconv.FormatBool(*field)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, item.key, value)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
