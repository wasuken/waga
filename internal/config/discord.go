package config

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

const DiscordWebhookKey = "discord_webhook_url"

var ErrDiscordWebhookURL = errors.New("Discord Webhook URL が不正です")

func ParseDiscordWebhookURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return nil, ErrDiscordWebhookURL
	}
	host := strings.ToLower(u.Hostname())
	if host != "discord.com" && host != "discordapp.com" {
		return nil, ErrDiscordWebhookURL
	}
	return u, nil
}

// DiscordWebhook は検証済みのURLを返す。未設定なら nil を返す。
func DiscordWebhook(ctx context.Context, db *sql.DB) (*url.URL, error) {
	var encoded, raw string
	err := db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", DiscordWebhookKey).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal([]byte(encoded), &raw) != nil {
		return nil, ErrDiscordWebhookURL
	}
	if raw == "" {
		return nil, nil
	}
	return ParseDiscordWebhookURL(raw)
}

func DeleteDiscordWebhook(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", DiscordWebhookKey)
	return err
}
