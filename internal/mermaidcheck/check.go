package mermaidcheck

import (
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

type Limits struct {
	MaxLines int
	MaxChars int
}

const (
	labelText = `[\p{L}\p{M}\p{N} .,:!?+/＝=_…・。、！？「」ー-]+`
	label     = `(?:` + labelText + `|"` + labelText + `")`
	node      = `[A-Za-z_][A-Za-z0-9_]*(?:\[` + label + `\]|\(` + label + `\)|\{` + label + `\}|\(\(` + label + `\)\)|\(\[` + label + `\]\)|\[\[` + label + `\]\]|\{\{` + label + `\}\})?`
	edge      = `[ \t]*(?:-->|---|==>|-\.->)[ \t]*(?:\|` + labelText + `\|[ \t]*)?`
)

var statement = regexp.MustCompile(`^` + node + `(?:` + edge + node + `)*$`)

// Check はflowchartのヘッダーと、許可した形のノード・辺のみを受け付ける。
func Check(src string, limits Limits) error {
	if limits.MaxLines < 1 || limits.MaxChars < 1 {
		return errors.New("図の上限設定が範囲外です")
	}
	if utf8.RuneCountInString(src) > limits.MaxChars || strings.Count(src, "\n") >= limits.MaxLines {
		return errors.New("図の文字数または行数が上限を超えました")
	}
	first := true
	hasStatement := false
	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if first {
			if line != "flowchart TD" && line != "flowchart LR" {
				return errors.New("図の先頭行が不正です")
			}
			first = false
			continue
		}
		lower := strings.ToLower(line)
		for _, forbidden := range []string{"click", "<script", "javascript:", "%%{", "href", "<iframe"} {
			if strings.Contains(lower, forbidden) {
				return errors.New("図に許可されていない記述があります")
			}
		}
		if !statement.MatchString(line) {
			return errors.New("図のノードまたは辺の形式が不正です")
		}
		hasStatement = true
	}
	if !hasStatement {
		return errors.New("図にノードがありません")
	}
	return nil
}
