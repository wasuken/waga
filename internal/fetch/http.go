package fetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/owner/waga/internal/config"
	"github.com/owner/waga/internal/logx"
)

const maxFeedBytes = 4 << 20

var (
	errBlocked       = errors.New("許可されていない取得先です")
	errRedirectLimit = errors.New("リダイレクト上限に達しました")
	errBodyTooLarge  = errors.New("レスポンスのサイズ上限を超えました")
	carrierNAT       = netip.MustParsePrefix("100.64.0.0/10")
)

type requester struct {
	transport    *http.Transport
	allowPrivate bool
	parallel     chan struct{}
	interval     time.Duration
	timeout      time.Duration
	redirects    int

	mu    sync.Mutex
	hosts map[string]*hostSlot
}

type hostSlot struct {
	active chan struct{}
	next   time.Time
	users  int
}

func newRequester(settings config.Settings, options Options) *requester {
	r := &requester{
		allowPrivate: options.AllowPrivate,
		parallel:     make(chan struct{}, settings.FetchParallelism),
		interval:     time.Duration(settings.FetchHostIntervalSeconds) * time.Second,
		timeout:      time.Duration(settings.FetchTimeoutSeconds) * time.Second,
		redirects:    settings.FetchRedirectLimit,
		hosts:        make(map[string]*hostSlot),
	}
	// プロキシを使わず、DNSで検査したアドレスへ直接接続する。
	r.transport = &http.Transport{
		DialContext:       r.dial,
		ForceAttemptHTTP2: true,
		MaxIdleConns:      32,
		IdleConnTimeout:   30 * time.Second,
	}
	return r
}

// ValidateURL は接続せずに取得先URLを検査する。名前解決後の検査は接続時に行う。
func ValidateURL(address string, options Options) error {
	u, err := url.Parse(address)
	if err != nil {
		return errBlocked
	}
	return validateURL(u, options.AllowPrivate)
}

func validateURL(u *url.URL, allowPrivate bool) error {
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return errBlocked
	}
	host := hostKey(u.Hostname())
	ip, err := netip.ParseAddr(host)
	if !allowPrivate && (host == "localhost" || strings.HasSuffix(host, ".localhost") || (err == nil && blockedIP(ip))) {
		return errBlocked
	}
	return nil
}

func hostKey(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return host
}

func blockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierNAT.Contains(ip)
}

func (r *requester) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	host = hostKey(host)
	var addresses []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{ip}
	} else {
		addresses, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
	}
	for _, ip := range addresses {
		if !r.allowPrivate && blockedIP(ip) {
			return nil, errBlocked
		}
	}
	// ホスト名を渡し直さず、検査済みのIPだけをダイアルする。
	dialer := net.Dialer{}
	var dialErr error = &net.DNSError{Err: "no addresses", Name: host}
	for _, ip := range addresses {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		dialErr = err
	}
	return nil, dialErr
}

func (r *requester) retainHost(host string) *hostSlot {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for key, slot := range r.hosts {
		if slot.users == 0 && !now.Before(slot.next) {
			delete(r.hosts, key)
		}
	}
	slot := r.hosts[host]
	if slot == nil {
		slot = &hostSlot{active: make(chan struct{}, 1)}
		r.hosts[host] = slot
	}
	slot.users++
	return slot
}

func (r *requester) releaseHost(slot *hostSlot) {
	r.mu.Lock()
	slot.users--
	r.mu.Unlock()
}

func (r *requester) get(ctx context.Context, address string, result *Result) ([]byte, *url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, nil, errBlocked
	}
	for redirects := 0; ; redirects++ {
		if err := validateURL(u, r.allowPrivate); err != nil {
			return nil, nil, err
		}
		body, location, err := r.request(ctx, u, result)
		if err != nil || location == "" {
			return body, u, err
		}
		if redirects >= r.redirects {
			return nil, nil, errRedirectLimit
		}
		u, err = u.Parse(location)
		if err != nil {
			return nil, nil, errBlocked
		}
	}
}

func (r *requester) request(ctx context.Context, u *url.URL, result *Result) ([]byte, string, error) {
	slot := r.retainHost(hostKey(u.Hostname()))
	defer r.releaseHost(slot)
	select {
	case slot.active <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	defer func() { <-slot.active }()
	if delay := time.Until(slot.next); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}

	// 同じホストの順番待ちで、他ホストが使える枠を消費しない。
	select {
	case r.parallel <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	defer func() { <-r.parallel }()
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	// レスポンスの処理終了から次のHTTPリクエストまでの間隔を確保する。
	defer func() { slot.next = time.Now().Add(r.interval) }()
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", errBlocked
	}
	req.Header.Set("User-Agent", "waga")
	resp, err := r.transport.RoundTrip(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	result.HTTPStatus = resp.StatusCode
	switch resp.StatusCode {
	case 301, 302, 303, 307, 308:
		if location := resp.Header.Get("Location"); location != "" {
			return nil, location, nil
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", statusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	result.Bytes += int64(len(body))
	if err != nil {
		return nil, "", err
	}
	if len(body) > maxFeedBytes {
		return nil, "", errBodyTooLarge
	}
	return body, "", nil
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("HTTP %d", e) }

func classify(err error) (logx.FetchResult, string) {
	var status statusError
	var dns *net.DNSError
	var network net.Error
	switch {
	case errors.Is(err, errBlocked):
		return logx.Blocked, errBlocked.Error()
	case errors.Is(err, errRedirectLimit):
		return logx.HTTPError, errRedirectLimit.Error()
	case errors.Is(err, errBodyTooLarge):
		return logx.ParseError, errBodyTooLarge.Error()
	case errors.As(err, &status):
		if status == http.StatusTooManyRequests {
			return logx.RateLimited, status.Error()
		}
		return logx.HTTPError, status.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return logx.Timeout, "取得がタイムアウトしました"
	case errors.Is(err, context.Canceled):
		return logx.HTTPError, "取得がキャンセルされました"
	case errors.As(err, &dns):
		return logx.DNS, "DNSの名前解決に失敗しました"
	case isTLSError(err):
		return logx.TLS, "TLS接続に失敗しました"
	default:
		return logx.HTTPError, "HTTP通信に失敗しました"
	}
}

func isTLSError(err error) bool {
	var cert *tls.CertificateVerificationError
	var header tls.RecordHeaderError
	var alert tls.AlertError
	return errors.As(err, &cert) || errors.As(err, &header) || errors.As(err, &alert) ||
		strings.Contains(err.Error(), "tls:")
}
