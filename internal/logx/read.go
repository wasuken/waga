package logx

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const RunLogLimit = 1000
const maxLogLineBytes = 64 << 10

type RunLog struct {
	Kind, JSON string
	stamp      time.Time
	order      int
}

// ReadRunLogs は対象の実行IDを持つ最新のログだけを保持する。
func ReadRunLogs(ctx context.Context, root string, id int64, start, end time.Time) ([]RunLog, bool, error) {
	first := start.In(jst).Format(time.DateOnly)
	// 終了レコードの記録が JST の日付境界をまたぐ場合もある。
	last := end.In(jst).AddDate(0, 0, 1).Format(time.DateOnly)
	var lines []RunLog
	seen := 0
	for _, kind := range []string{"fetch", "ai", "run"} {
		dir := filepath.Join(root, kind)
		files, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		for _, file := range files {
			day, ok := strings.CutSuffix(file.Name(), ".jsonl")
			if !ok || day < first || day > last || !file.Type().IsRegular() {
				continue
			}
			if _, err := time.Parse(time.DateOnly, day); err != nil {
				continue
			}
			err := readLogFile(ctx, filepath.Join(dir, file.Name()), func(body []byte) {
				var record struct {
					TS    time.Time `json:"ts"`
					RunID int64     `json:"run_id"`
					URL   string    `json:"url"`
				}
				if err := json.Unmarshal(body, &record); err != nil || record.RunID != id || record.TS.IsZero() {
					return
				}
				seen++
				line := RunLog{Kind: kind, stamp: record.TS, order: seen}
				index, _ := slices.BinarySearchFunc(lines, line, func(a, b RunLog) int {
					if order := b.stamp.Compare(a.stamp); order != 0 {
						return order
					}
					return cmp.Compare(b.order, a.order)
				})
				if index >= RunLogLimit {
					return
				}
				line.JSON = redactLogLine(body, record.URL)
				if len(lines) == RunLogLimit {
					copy(lines[index+1:], lines[index:len(lines)-1])
					lines[index] = line
					return
				}
				lines = slices.Insert(lines, index, line)
			})
			if err != nil {
				return nil, false, err
			}
		}
	}
	return lines, seen > RunLogLimit, nil
}

func readLogFile(ctx context.Context, path string, accept func([]byte)) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, maxLogLineBytes)
	oversized := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := reader.ReadSlice('\n')
		switch {
		case err == nil:
			if !oversized {
				accept(bytes.TrimSpace(line))
			}
			oversized = false
		case errors.Is(err, bufio.ErrBufferFull):
			oversized = true
		case errors.Is(err, io.EOF):
			return nil
		default:
			return err
		}
	}
}

func redactLogLine(body []byte, rawURL string) string {
	cleanURL := publicURL(rawURL)
	if cleanURL == rawURL {
		return string(body)
	}
	// 保存済みのログにも出力時に同じURL検査を適用する。
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return ""
	}
	if cleanURL == "" {
		delete(fields, "url")
	} else {
		fields["url"], _ = json.Marshal(cleanURL)
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(fields); err != nil {
		return ""
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}
