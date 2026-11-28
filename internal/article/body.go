package article

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	readability "github.com/go-shiori/go-readability"
	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/fetch"
)

// FetchBody は標準の接続制限で公開記事のテキストを取得する。
func FetchBody(ctx context.Context, address string, cfg config.Settings) (string, error) {
	http, err := fetch.New(cfg, nil, nil, fetch.Options{})
	if err != nil {
		return "", err
	}
	defer http.CloseIdleConnections()
	return FetchBodyWith(ctx, address, cfg, http)
}

// FetchBodyWith は巡回全体でHTTP接続とホストごとの取得間隔を共有する。
func FetchBodyWith(ctx context.Context, address string, cfg config.Settings, http *fetch.Fetcher) (string, error) {
	if cfg.BodyMaxChars < 1 {
		return "", errors.New("本文の文字数上限が範囲外です")
	}
	body, finalURL, err := http.Page(ctx, address)
	if err != nil {
		return "", err
	}
	parser := readability.NewParser()
	parser.MaxElemsToParse = 50_000
	page, err := parser.Parse(contextReader{ctx, bytes.NewReader(body)}, finalURL)
	if canceled := ctx.Err(); canceled != nil {
		return "", canceled
	}
	if err != nil {
		return "", errors.New("記事本文を抽出できません")
	}
	text := strings.TrimSpace(page.TextContent)
	if text == "" {
		return "", errors.New("記事本文が空です")
	}
	// バイト境界ではなく文字境界で切る。
	end := 0
	for i := 0; i < cfg.BodyMaxChars && end < len(text); i++ {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}
	return text[:end], nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
