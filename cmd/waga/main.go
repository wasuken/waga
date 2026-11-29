package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/owner/waga/internal/ai"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/pipeline"
	"github.com/owner/waga/internal/store"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := execute(ctx, os.Args[1:], os.Stdout, os.Stderr, nil, fetch.Options{})
	stop()
	os.Exit(code)
}

func execute(ctx context.Context, args []string, out, errOut io.Writer, client ai.Client, options fetch.Options) int {
	err := run(ctx, args, out, errOut, client, options)
	if err == nil {
		return 0
	}
	fmt.Fprintln(errOut, err)
	switch {
	case errors.Is(err, pipeline.ErrAIUnconfigured):
		return 2
	case errors.Is(err, pipeline.ErrAlreadyRunning):
		return 3
	default:
		return 1
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer, client ai.Client, options fetch.Options) error {
	usage := errors.New("使い方: waga version | migrate [-db DB] [-backup] | serve [-db DB] | run [-db DB] | digest [-db DB] | fetchtest [-db DB] URL | source <list|add|enable|disable|seed>")
	if len(args) == 0 {
		return usage
	}
	switch args[0] {
	case "version":
		if len(args) != 1 {
			return usage
		}
		fmt.Fprintln(out, "waga", version)
		return nil
	case "migrate":
		flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
		flags.SetOutput(errOut)
		path := flags.String("db", store.DefaultPath, "SQLiteファイル")
		backup := flags.Bool("backup", false, "未適用SQLがない場合もDBをバックアップ")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *path == "" {
			return usage
		}
		logger := logx.New(filepath.Join(filepath.Dir(*path), "logs"), 128, nil)
		logger.App(logx.AppRecord{Level: logx.Info, Event: logx.MigrationStarted})
		migrate := store.Migrate
		if *backup {
			migrate = store.MigrateWithBackup
		}
		err := <-migrate(ctx, *path)
		if err != nil {
			logger.App(logx.AppRecord{Level: logx.Error, Event: logx.MigrationFailed})
		} else {
			logger.App(logx.AppRecord{Level: logx.Info, Event: logx.MigrationFinished})
		}
		return errors.Join(err, logger.Close())
	case "source":
		return runSource(ctx, args[1:], out, errOut, options)
	case "run", "serve", "fetchtest", "digest":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(errOut)
		path := flags.String("db", store.DefaultPath, "SQLiteファイル")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || (args[0] != "fetchtest" && flags.NArg() != 0) || (args[0] == "fetchtest" && flags.NArg() != 1) {
			return usage
		}
		if args[0] == "serve" {
			return runWeb(ctx, *path, options)
		}
		if args[0] == "digest" {
			return runDigest(ctx, *path, nil, time.Now())
		}
		if args[0] == "run" {
			return runPipeline(ctx, *path, out, client, options)
		}
		return runFetchTest(ctx, *path, flags.Arg(0), out, options)
	default:
		return usage
	}
}
