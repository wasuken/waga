package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	seedconfig "github.com/owner/waga/config"
	"github.com/owner/waga/internal/fetch"
	"github.com/owner/waga/internal/store"
)

func runSource(ctx context.Context, args []string, out, errOut io.Writer, options fetch.Options) error {
	usage := errors.New("使い方: waga source list|seed [-db DB] | add [-db DB] [--enable] 名前 URL | enable|disable [-db DB] 名前")
	if len(args) == 0 {
		return usage
	}
	command := args[0]
	flags := flag.NewFlagSet("source "+command, flag.ContinueOnError)
	flags.SetOutput(errOut)
	path := flags.String("db", store.DefaultPath, "SQLiteファイル")
	var enabled bool
	if command == "add" {
		flags.BoolVar(&enabled, "enable", false, "有効で登録")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	values := flags.Args()
	if command == "add" && len(values) > 2 {
		// 名前とURLの後にも --enable を指定できる。
		if err := flags.Parse(values[2:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return usage
		}
		values = values[:2]
	}
	var name, address string
	switch command {
	case "list", "seed":
		if len(values) != 0 {
			return usage
		}
	case "enable", "disable", "add":
		want := 1
		if command == "add" {
			want = 2
		}
		if len(values) != want {
			return usage
		}
		var err error
		name, err = validatedSourceName(values[0])
		if err != nil {
			return err
		}
		if command == "add" {
			address, err = validatedSourceURL(values[1], options)
			if err != nil {
				return err
			}
		}
	default:
		return usage
	}
	if *path == "" {
		return usage
	}
	if _, err := os.Stat(*path); err != nil {
		return err
	}

	if command == "list" {
		db, err := store.OpenReadOnly(*path)
		if err != nil {
			return err
		}
		defer db.Close()
		sources, err := store.ListSources(ctx, db)
		if err != nil {
			return err
		}
		return printSources(out, sources)
	}

	db, err := store.Open(*path)
	if err != nil {
		return err
	}
	defer db.Close()
	switch command {
	case "add":
		return store.AddSource(ctx, db, name, address, enabled)
	case "enable", "disable":
		return store.SetSourceEnabled(ctx, db, name, command == "enable")
	default:
		_, err := db.ExecContext(ctx, seedconfig.SourceSeedSQL())
		return err
	}
}

func validatedSourceName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || strings.ContainsFunc(name, unicode.IsControl) {
		return "", errors.New("ソース名に空文字や制御文字は使えません")
	}
	return name, nil
}

func validatedSourceURL(raw string, options fetch.Options) (string, error) {
	address := strings.TrimSpace(raw)
	return address, fetch.ValidateURL(address, options)
}

func sourceResult(source store.SourceEntry) string {
	if !source.LastResult.Valid {
		return "未取得"
	}
	status := "失敗"
	if source.LastResult.Bool {
		status = "成功"
	}
	if source.LastHTTPStatus.Valid && source.LastHTTPStatus.Int64 > 0 {
		status += fmt.Sprintf(" (HTTP %d)", source.LastHTTPStatus.Int64)
	}
	return status
}

func printSources(out io.Writer, sources []store.SourceEntry) error {
	if _, err := fmt.Fprintln(out, "名前\tURL\t種別\t有効状態\t最終取得状態"); err != nil {
		return err
	}
	for _, source := range sources {
		enabled := "無効"
		if source.Enabled {
			enabled = "有効"
		}
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", source.Name, source.URL, source.Kind, enabled, sourceResult(source)); err != nil {
			return err
		}
	}
	return nil
}
