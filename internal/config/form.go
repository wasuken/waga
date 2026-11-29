package config

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

type FormField struct {
	Key, Value, Hint string
}

// FormFields は既知のDB設定だけをJSON表記で返す。
func FormFields(ctx context.Context, db *sql.DB) ([]FormField, error) {
	saved, err := readSettings(ctx, db)
	if err != nil {
		return nil, err
	}
	var values Settings
	var fields []FormField
	for _, item := range definitions(&values) {
		value, ok := saved[item.key]
		if !ok {
			value = item.value
		}
		fields = append(fields, FormField{Key: item.key, Value: value, Hint: item.formHint()})
	}
	return fields, nil
}

func (s setting) formHint() string {
	switch s.field.(type) {
	case *int:
		if s.allowZero {
			return "0以上の整数"
		}
		return "1以上の整数"
	case *bool:
		return "true または false"
	default:
		if s.key == "serve_addr" {
			return `"ホスト:ポート"（ポートは1〜65535）`
		}
		return "二重引用符で囲んだ文字列"
	}
}

// SaveForm は既知の送信項目をすべて検証してから、一括保存する。
// 入力エラーの場合は該当するキーを返す。
func SaveForm(ctx context.Context, db *sql.DB, form url.Values) (string, error) {
	var values Settings
	fields := make(map[string]string)
	for _, item := range definitions(&values) {
		submitted, ok := form[item.key]
		if !ok {
			continue
		}
		if len(submitted) != 1 {
			return item.key, errors.New("設定値は項目ごとに1つ指定してください")
		}
		value := strings.TrimSpace(submitted[0])
		if value == "null" || !json.Valid([]byte(value)) {
			return item.key, errors.New("設定値のJSON表記が不正です")
		}
		if err := item.parse(value); err != nil {
			return item.key, err
		}
		if item.key == "serve_addr" {
			_, port, err := net.SplitHostPort(values.ServeAddr)
			number, numberErr := strconv.ParseUint(port, 10, 16)
			if err != nil || numberErr != nil || number == 0 {
				return item.key, errors.New("待ち受けアドレスが不正です")
			}
		}
		fields[item.key] = value
	}
	if submitted, ok := form[DiscordWebhookKey]; ok {
		if len(submitted) != 1 {
			return DiscordWebhookKey, ErrDiscordWebhookURL
		}
		if raw := strings.TrimSpace(submitted[0]); raw != "" {
			if _, err := ParseDiscordWebhookURL(raw); err != nil {
				return DiscordWebhookKey, err
			}
			encoded, _ := json.Marshal(raw)
			fields[DiscordWebhookKey] = string(encoded)
		} else if len(fields) == 0 {
			return "", nil
		}
	}
	if len(fields) == 0 {
		return "", errors.New("保存する設定がありません")
	}
	return "", writeSettings(ctx, db, fields)
}
