package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/logx"
	"github.com/owner/waga/internal/store"
)

func runDigest(ctx context.Context, path string, client *http.Client, now time.Time) (err error) {
	logger := logx.New(filepath.Join(filepath.Dir(path), "logs"), 128, nil)
	defer func() {
		if err != nil {
			logger.App(logx.AppRecord{Level: logx.Error, Event: logx.DigestFailed, Message: err.Error()})
		}
		err = errors.Join(err, logger.Close())
	}()
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	webhook, err := config.DiscordWebhook(ctx, db)
	if err != nil {
		return err
	}
	if webhook == nil {
		logger.App(logx.AppRecord{Level: logx.Info, Event: logx.DigestSkipped, Message: "Discord 未設定"})
		return nil
	}
	articles, err := store.RecentRepresentatives(ctx, db, now)
	if err != nil {
		return err
	}
	if len(articles) == 0 {
		logger.App(logx.AppRecord{Level: logx.Info, Event: logx.DigestSkipped, Message: "新着なし"})
		return nil
	}
	cfg, err := config.Load(ctx, db)
	if err != nil {
		return err
	}
	for _, message := range digestMessages(articles, cfg.ServeBaseURL) {
		if err := sendDiscord(ctx, client, webhook, message); err != nil {
			return err
		}
	}
	return nil
}

func digestMessages(articles []store.DigestArticle, baseURL string) []string {
	var messages []string
	var message strings.Builder
	size := 0
	flush := func() {
		messages = append(messages, message.String())
		message.Reset()
		size = 0
	}
	for _, article := range articles {
		summary := []rune(article.Summary)
		if len(summary) > 200 {
			summary = summary[:200]
		}
		block := fmt.Sprintf("%s\nソース: %s\n%s\n%s\nタグ: %s",
			article.Title, article.Source, string(summary), article.URL, strings.Join(article.Tags, "、"))
		if article.HasDiagram {
			block += "\n図あり"
			if baseURL != "" {
				block += fmt.Sprintf(" %s/articles/%d", strings.TrimRight(baseURL, "/"), article.ID)
			}
		}
		// Discordの文字数制限に合わせ、補助平面の文字は2単位として数える。
		if size > 0 && size+2+discordLength(block) > 2000 {
			flush()
		}
		if size > 0 {
			message.WriteString("\n\n")
			size += 2
		}
		for _, r := range block {
			width := discordWidth(r)
			if size+width > 2000 {
				flush()
			}
			message.WriteRune(r)
			size += width
		}
	}
	if size > 0 {
		flush()
	}
	return messages
}

func discordWidth(r rune) int {
	if r > 0xffff {
		return 2
	}
	return 1
}

func discordLength(s string) int {
	length := 0
	for _, r := range s {
		length += discordWidth(r)
	}
	return length
}

func sendDiscord(ctx context.Context, client *http.Client, webhook *url.URL, content string) error {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	httpClient := *client
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	payload, err := json.Marshal(struct {
		Content         string              `json:"content"`
		AllowedMentions map[string][]string `json:"allowed_mentions"`
	}{content, map[string][]string{"parse": {}}})
	if err != nil {
		return errors.New("Discord の送信データを作成できませんでした")
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook.String(), bytes.NewReader(payload))
		if err != nil {
			return config.ErrDiscordWebhookURL
		}
		req.Header.Set("Content-Type", "application/json")
		response, err := httpClient.Do(req)
		if err != nil {
			// net/http のエラーにはトークンを含むリクエストURLが入る。
			return errors.New("Discord に接続できませんでした")
		}
		response.Body.Close()
		status := response.StatusCode
		if status >= 200 && status < 300 {
			return nil
		}
		if status == http.StatusTooManyRequests && attempt < 2 {
			seconds, err := strconv.ParseFloat(strings.TrimSpace(response.Header.Get("Retry-After")), 64)
			if err == nil && seconds >= 0 && seconds < float64(math.MaxInt64)/float64(time.Second) {
				timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
				continue
			}
		}
		return fmt.Errorf("Discord への送信に失敗しました (HTTP %d)", status)
	}
}
