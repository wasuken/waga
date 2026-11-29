package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/owner/waga/internal/ai"
	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/pipeline"
	"github.com/owner/waga/internal/store"
)

func readSettings(ctx context.Context, path string) (config.Settings, error) {
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return config.Settings{}, err
	}
	defer db.Close()
	return config.Load(ctx, db)
}

func runPipeline(ctx context.Context, path string, out io.Writer, client ai.Client, options fetch.Options) (err error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && client == nil {
		return pipeline.ErrAIUnconfigured
	}
	cfg, err := readSettings(ctx, path)
	if err != nil {
		return err
	}
	lockPath := cfg.RunLockPath
	if lockPath == "" {
		lockPath = path + ".lock"
	}
	if client == nil {
		token := os.Getenv("FCC_TOKEN")
		if strings.TrimSpace(token) == "" || strings.TrimSpace(cfg.AIEndpoint) == "" {
			cfg.AIEndpoint = ""
			_, err := pipeline.Run(ctx, pipeline.Deps{Settings: cfg, LockPath: lockPath})
			return err
		}
		fcc, err := ai.NewFCC(cfg, token)
		if err != nil {
			return err
		}
		defer fcc.CloseIdleConnections()
		client = fcc
	}
	deps := pipeline.Deps{Settings: cfg, LockPath: lockPath, Client: client}
	db, err := store.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	logger := logx.New(filepath.Join(filepath.Dir(path), "logs"), 128, nil)
	defer func() { err = errors.Join(err, logger.Close()) }()
	f, err := fetch.New(cfg, db, logger, options)
	if err != nil {
		return err
	}
	defer f.CloseIdleConnections()
	deps.DB, deps.Fetcher, deps.Logger = db, f, logger
	summary, err := pipeline.Run(ctx, deps)
	if err == nil {
		fmt.Fprintf(out, "取得: %d、既出: %d、上限で除外: %d、保存: %d、失敗: %d、打ち切り: %t\n",
			summary.Fetched, summary.Seen, summary.Limited, summary.Saved, summary.Failed, summary.RateLimited)
	}
	return err
}

func runFetchTest(ctx context.Context, path, address string, out io.Writer, options fetch.Options) (err error) {
	var cfg config.Settings
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		cfg, err = config.Defaults()
	} else {
		cfg, err = readSettings(ctx, path)
	}
	if err != nil {
		return err
	}
	f, err := fetch.New(cfg, nil, nil, options)
	if err != nil {
		return err
	}
	defer f.CloseIdleConnections()
	result := <-f.Test(ctx, address)
	fmt.Fprintf(out, "HTTPステータス: %d\nフィード解釈: %t\n件数: %d\n合格: %t\n",
		result.HTTPStatus, result.Parsed, result.Count, result.Passed)
	for _, title := range result.Titles {
		fmt.Fprintln(out, "-", title)
	}
	if result.Error != "" {
		fmt.Fprintln(out, result.Error)
	}
	return ctx.Err()
}
