package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/owner/waga/internal/config"
)

var (
	ErrEmptyResponse  = errors.New("AIのテキスト応答が空です")
	ErrAuthentication = errors.New("FCCの認証に失敗しました")
	errFCCMaxTokens   = errors.New("出力が上限で途切れました")
	errFCCServer      = errors.New("FCCのサーバーエラー")
)

type FCC struct {
	client    *http.Client
	endpoint  string
	token     string
	model     string
	maxTokens int
}

func NewFCC(cfg config.Settings, token string) (*FCC, error) {
	endpoint, err := url.Parse(strings.TrimSpace(cfg.AIEndpoint))
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("ai_endpoint はローカルのHTTPまたはHTTPS URLで指定してください")
	}
	switch strings.ToLower(endpoint.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return nil, errors.New("ai_endpoint のホストは localhost、127.0.0.1、::1 のいずれかにしてください")
	}
	if cfg.AITimeoutSec <= 0 || int64(cfg.AITimeoutSec) > math.MaxInt64/int64(time.Second) {
		return nil, errors.New("ai_timeout_sec の整数値が範囲外です")
	}
	if strings.TrimSpace(token) == "" {
		return nil, ErrAuthentication
	}
	// localhost の名前解決後も、接続直前にループバックを確認する。
	dialer := net.Dialer{
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil || !net.ParseIP(host).IsLoopback() {
				return errors.New("FCCの接続先がループバックではありません")
			}
			return nil
		},
	}
	transport := &http.Transport{DialContext: dialer.DialContext}
	return &FCC{
		client: &http.Client{
			Transport: transport,
			Timeout:   time.Duration(cfg.AITimeoutSec) * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		endpoint: strings.TrimRight(endpoint.String(), "/") + "/v1/messages",
		token:    token, model: cfg.AIModel, maxTokens: cfg.AIMaxTokens,
	}, nil
}

func (f *FCC) CloseIdleConnections() {
	f.client.CloseIdleConnections()
}

func (f *FCC) Complete(ctx context.Context, prompt string) (string, error) {
	return f.CompleteWithSystem(ctx, prompt, "")
}

type fccMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (f *FCC) CompleteWithSystem(ctx context.Context, prompt, system string) (string, error) {
	request := struct {
		Model     string       `json:"model"`
		MaxTokens int          `json:"max_tokens"`
		Messages  []fccMessage `json:"messages"`
		System    string       `json:"system,omitempty"`
	}{
		Model:     f.model,
		MaxTokens: f.maxTokens,
		Messages:  []fccMessage{{Role: "user", Content: prompt}},
		System:    system,
	}
	body, err := json.Marshal(request)
	if err != nil {
		return "", errors.New("FCCリクエストを組み立てられません")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New("FCCリクエストを作成できません")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := f.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("FCCとの通信に失敗しました")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return "", ErrRateLimited
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", ErrAuthentication
	case resp.StatusCode >= 500 && resp.StatusCode < 600:
		return "", fmt.Errorf("%w（HTTP %d）", errFCCServer, resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return "", fmt.Errorf("FCCがHTTP %dを返しました", resp.StatusCode)
	}

	var result struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("FCCの応答を読み取れません")
	}
	if result.StopReason == "max_tokens" {
		return "", errFCCMaxTokens
	}
	var response strings.Builder
	for _, block := range result.Content {
		if block.Type == "text" {
			response.WriteString(block.Text)
		}
	}
	if strings.TrimSpace(response.String()) == "" {
		return "", ErrEmptyResponse
	}
	return response.String(), nil
}
