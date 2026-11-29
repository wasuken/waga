package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// CompleteParsed は解析失敗と再試行可能なAI応答を同じ回数上限で扱う。
func CompleteParsed[T any](ctx context.Context, client Client, prompt string, retries int, parse func(string) (T, error)) (T, error) {
	var zero T
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		response, err := client.Complete(ctx, prompt)
		if canceled := ctx.Err(); canceled != nil {
			return zero, canceled
		}
		if err != nil {
			if attempt < retries && (errors.Is(err, ErrEmptyResponse) || errors.Is(err, errFCCServer) || errors.Is(err, errFCCMaxTokens)) {
				continue
			}
			return zero, fmt.Errorf("AI呼び出し: %w", err)
		}
		value, err := parse(response)
		if err == nil {
			return value, nil
		}
		if attempt >= retries {
			return zero, fmt.Errorf("AI応答の解析に失敗しました（再試行 %d 回）: %w", attempt, err)
		}
	}
}

// UnfenceJSON は応答全体を囲うMarkdownコードフェンスを外す。
func UnfenceJSON(response string) string {
	text := strings.TrimSpace(response)
	if header, rest, ok := strings.Cut(text, "\n"); ok {
		header = strings.TrimSpace(header)
		if header == "```" || strings.EqualFold(header, "```json") {
			if body, ok := strings.CutSuffix(rest, "\n```"); ok {
				return strings.TrimSpace(body)
			}
		}
	}
	return text
}
