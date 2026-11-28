package ai

import (
	"context"
	"errors"
)

var ErrRateLimited = errors.New("AIのレート制限に達しました")

// Client はプロンプトを補完する。実装は ctx のキャンセルで速やかに戻る。
type Client interface {
	Complete(ctx context.Context, prompt string) (string, error)
}
