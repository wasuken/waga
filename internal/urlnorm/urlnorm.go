package urlnorm

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Normalize はネットワークに接続せず、公開記事URLの比較用表現を返す。
func Normalize(raw string) (string, error) {
	for {
		u, err := url.Parse(raw)
		if err != nil {
			return "", fmt.Errorf("URLの形式が不正です: %w", err)
		}
		scheme := strings.ToLower(u.Scheme)
		if (scheme != "http" && scheme != "https") || u.Hostname() == "" {
			return "", fmt.Errorf("ホスト付きのHTTPまたはHTTPS URLが必要です")
		}

		path := normalizeEscapes(u.EscapedPath())
		if original, ok := hatenaOriginal(u, path); ok {
			raw = original
			continue
		}
		if path != "" {
			path = strings.TrimRight(path, "/")
			if path == "" {
				path = "/"
			}
		}

		query, err := normalizeQuery(u.RawQuery)
		if err != nil {
			return "", fmt.Errorf("URLクエリの形式が不正です: %w", err)
		}
		u.Scheme = scheme
		host := u.Host
		port := u.Port()
		portNumber := strings.TrimLeft(port, "0")
		if (scheme == "http" && portNumber == "80") || (scheme == "https" && portNumber == "443") {
			host = strings.TrimSuffix(host, ":"+port)
		}
		u.Host = lowerHost(host)

		// URL.String で再構成し、エンコード済みの予約文字はそのまま使う。
		u.Path, err = url.PathUnescape(path)
		if err != nil {
			return "", err
		}
		u.RawPath, u.RawQuery, u.ForceQuery = path, query, false
		u.Fragment, u.RawFragment = "", ""
		if u.User == nil {
			return u.String(), nil
		}
		_, parsedAuthority, _ := strings.Cut(raw, "://")
		authority := strings.SplitN(parsedAuthority, "/", 2)[0]
		authority = strings.SplitN(authority, "?", 2)[0]
		authority = strings.SplitN(authority, "#", 2)[0]
		userinfo := authority[:strings.LastIndexByte(authority, '@')]
		u.User = nil
		return scheme + "://" + normalizeEscapes(userinfo) + "@" + strings.TrimPrefix(u.String(), scheme+"://"), nil
	}
}

func lowerHost(host string) string {
	// IPv6のゾーン識別子はネットワークインターフェース名なので元の表記を保つ。
	if zone := strings.IndexByte(host, '%'); strings.HasPrefix(host, "[") && zone >= 0 {
		return strings.ToLower(host[:zone]) + host[zone:]
	}
	return strings.ToLower(host)
}

func hatenaOriginal(u *url.URL, path string) (string, bool) {
	if u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "b.hatena.ne.jp") || u.User != nil {
		return "", false
	}
	target, ok := strings.CutPrefix(path, "/entry/")
	if !ok || target == "" || target == "s" {
		return "", false
	}
	scheme := "http"
	if rest, secure := strings.CutPrefix(target, "s/"); secure {
		scheme, target = "https", rest
	}
	if target == "" {
		return "", false
	}
	raw := scheme + "://" + target
	if u.RawQuery != "" {
		raw += "?" + u.RawQuery
	}
	return raw, true
}

func normalizeQuery(raw string) (string, error) {
	type parameter struct {
		key string
		raw string
	}
	var kept []parameter
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		decodedKey, err := url.QueryUnescape(key)
		if err != nil {
			return "", err
		}
		decodedValue, err := url.QueryUnescape(value)
		if err != nil {
			return "", err
		}
		if !trackingParameter(decodedKey, decodedValue) {
			kept = append(kept, parameter{decodedKey, normalizeEscapes(part)})
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].key < kept[j].key })
	parts := make([]string, len(kept))
	for i, item := range kept {
		parts[i] = item.raw
	}
	return strings.Join(parts, "&"), nil
}

func trackingParameter(key, value string) bool {
	key = strings.ToLower(key)
	if strings.HasPrefix(key, "utm_") {
		return true
	}
	switch key {
	case "fbclid", "gclid", "ref", "ref_src", "mc_cid", "mc_eid":
		return true
	case "source":
		switch strings.ToLower(value) {
		case "social", "twitter", "facebook", "instagram", "linkedin", "reddit", "mastodon", "bluesky", "threads", "tiktok":
			return true
		}
	}
	return false
}

// normalizeEscapes は検証済みのエスケープからRFC 3986の非予約文字だけを復元する。
func normalizeEscapes(raw string) string {
	const hex = "0123456789ABCDEF"
	if !strings.Contains(raw, "%") {
		return raw
	}
	var out strings.Builder
	out.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] != '%' {
			out.WriteByte(raw[i])
			continue
		}
		high, low := hexValue(raw[i+1]), hexValue(raw[i+2])
		c := byte(high<<4 | low)
		if ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') || strings.IndexByte("-._~", c) >= 0 {
			out.WriteByte(c)
		} else {
			out.WriteByte('%')
			out.WriteByte(hex[high])
			out.WriteByte(hex[low])
		}
		i += 2
	}
	return out.String()
}

func hexValue(c byte) byte {
	if c <= '9' {
		return c - '0'
	}
	return (c | 0x20) - 'a' + 10
}
