package logx

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var jst = time.FixedZone("JST", 9*60*60)

type FetchResult string

const (
	OK          FetchResult = "ok"
	HTTPError   FetchResult = "http_error"
	Timeout     FetchResult = "timeout"
	DNS         FetchResult = "dns"
	TLS         FetchResult = "tls"
	Blocked     FetchResult = "blocked"
	RateLimited FetchResult = "rate_limited"
	ParseError  FetchResult = "parse_error"
	Empty       FetchResult = "empty"
)

type FetchRecord struct {
	RunID      int64       `json:"run_id"`
	SourceID   int64       `json:"source_id"`
	URL        string      `json:"url,omitempty"` // 公開記事・公開フィードのURL。
	Status     int         `json:"http_status"`
	Result     FetchResult `json:"result"`
	DurationMS int64       `json:"duration_ms"`
	Bytes      int64       `json:"bytes"`
	Error      string      `json:"error,omitempty"` // 取得処理が定義した短いエラー文。
}

type AIPurpose string

const (
	Tag       AIPurpose = "tag"
	Dedup     AIPurpose = "dedup"
	Summarize AIPurpose = "summarize"
)

type AIRecord struct {
	RunID      int64     `json:"run_id"`
	Purpose    AIPurpose `json:"purpose"`
	Model      string    `json:"model"`
	DurationMS int64     `json:"duration_ms"`
	Success    bool      `json:"success"`
	Retries    int       `json:"retries"`
}

type RunRecord struct {
	Saved       int   `json:"saved"`
	StartedAt   int64 `json:"started_at"`
	FinishedAt  int64 `json:"finished_at"`
	Fetched     int   `json:"fetched"`
	Seen        int   `json:"seen"`
	Limited     int   `json:"limited"`
	RateLimited bool  `json:"rate_limited"`
	RunID       int64 `json:"run_id"`
	Finished    bool  `json:"finished"`
	Processed   int   `json:"processed"`
	Failures    int   `json:"failures"`
	DurationMS  int64 `json:"duration_ms"`
}

type RunFailureRecord struct {
	RunID     int64  `json:"run_id"`
	ArticleID int64  `json:"article_id"`
	Stage     string `json:"stage"`
	Error     string `json:"error"`
}

type AppEvent uint8

const (
	MigrationStarted AppEvent = iota + 1
	MigrationFinished
	MigrationFailed
	DigestSkipped
	DigestFailed
)

type AppLevel uint8

const (
	Info AppLevel = iota + 1
	Warn
	Error
)

type AppRecord struct {
	Level   AppLevel `json:"level"`
	Event   AppEvent `json:"event"`
	Message string   `json:"message,omitempty"`
}

type entry struct {
	kind string
	ts   time.Time
	data any
}

type Writer struct {
	root    string
	now     func() time.Time
	queue   chan entry
	done    chan struct{}
	mu      sync.RWMutex
	closed  bool
	dropped atomic.Uint64
	err     error
}

func New(root string, capacity int, now func() time.Time) *Writer {
	if now == nil {
		now = time.Now
	}
	w := &Writer{
		root: root, now: now,
		queue: make(chan entry, capacity), done: make(chan struct{}),
	}
	go w.work()
	return w
}

func (w *Writer) Fetch(record FetchRecord) { w.enqueue("fetch", record) }
func (w *Writer) AI(record AIRecord)       { w.enqueue("ai", record) }
func (w *Writer) Run(record RunRecord)     { w.enqueue("run", record) }
func (w *Writer) App(record AppRecord)     { w.enqueue("app", record) }

func (w *Writer) RunFailure(record RunFailureRecord) {
	message := []rune(strings.Join(strings.Fields(record.Error), " "))
	record.Error = string(message[:min(len(message), 200)])
	w.enqueue("run", record)
}

func (w *Writer) enqueue(kind string, data any) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.closed {
		select {
		case w.queue <- entry{kind: kind, ts: w.now().In(jst), data: data}:
			return
		default:
		}
	}
	w.dropped.Add(1)
}

func (w *Writer) Dropped() uint64 { return w.dropped.Load() }

// Close は受け付け済みの全レコードの書き込みを待つ。
func (w *Writer) Close() error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
	w.mu.Unlock()
	<-w.done
	return w.err
}

func (w *Writer) work() {
	defer close(w.done)
	for item := range w.queue {
		if err := w.write(item); err != nil && w.err == nil {
			w.err = err
		}
	}
}

type timestamp struct {
	TS time.Time `json:"ts"`
}

func (w *Writer) write(item entry) error {
	stamp := timestamp{TS: item.ts}
	var line any
	switch record := item.data.(type) {
	case FetchRecord:
		record.URL = publicURL(record.URL)
		line = struct {
			timestamp
			FetchRecord
		}{stamp, record}
	case AIRecord:
		line = struct {
			timestamp
			AIRecord
		}{stamp, record}
	case RunRecord:
		line = struct {
			timestamp
			RunRecord
		}{stamp, record}
	case RunFailureRecord:
		line = struct {
			timestamp
			RunFailureRecord
		}{stamp, record}
	case AppRecord:
		line = struct {
			timestamp
			AppRecord
		}{stamp, record}
	}
	dir := filepath.Join(w.root, item.kind)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	path := filepath.Join(dir, item.ts.Format(time.DateOnly)+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if err != nil {
		return err
	}
	writeErr := json.NewEncoder(file).Encode(line)
	return errors.Join(writeErr, file.Close())
}

func publicURL(raw string) string {
	value, err := url.Parse(raw)
	if err != nil || value.Hostname() == "" || (value.Scheme != "https" && value.Scheme != "http") {
		return ""
	}
	// WebhookのトークンはURLのパスにも含まれる。
	if strings.Contains(strings.ToLower(value.Path), "/webhooks/") {
		return ""
	}
	value.User = nil
	value.RawQuery = ""
	value.ForceQuery = false
	value.Fragment = ""
	return value.String()
}
