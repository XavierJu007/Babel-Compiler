package main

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
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func parseOutboundIP(host string) (netip.Addr, bool) {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" {
		return netip.Addr{}, false
	}
	if addr, err := netip.ParseAddr(trimmed); err == nil {
		return addr.WithZone("").Unmap(), true
	}
	if zoneIdx := strings.IndexByte(trimmed, '%'); zoneIdx > 0 {
		if addr, err := netip.ParseAddr(trimmed[:zoneIdx]); err == nil {
			return addr.WithZone("").Unmap(), true
		}
	}
	return netip.Addr{}, false
}

var blockedMetadataAddrs = []netip.Addr{
	netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud metadata
	netip.MustParseAddr("192.0.0.192"),     // Oracle / IETF special metadata
	netip.MustParseAddr("fd00:ec2::254"),   // AWS IPv6 IMDS
}

var blockedMetadataHosts = map[string]bool{
	"metadata.google.internal":    true,
	"metadata.goog":               true,
	"metadata.azure.internal":     true,
	"metadata.tencentyun.com":     true,
	"instance-data":               true,
	"instance-data.ec2.internal":  true,
}

func isBlockedMetadataHostname(host string) bool {
	trimmed := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return blockedMetadataHosts[trimmed]
}

type proxyLocalAddrCtxKeyType struct{}
type compilerSelfLoopGuardCtxKeyType struct{}

var (
	proxyLocalAddrCtxKey        = proxyLocalAddrCtxKeyType{}
	compilerSelfLoopGuardCtxKey = compilerSelfLoopGuardCtxKeyType{}
	activeListenAddrsMu         sync.RWMutex
	activeListenAddrs           = map[uint64]string{}
	activeListenAddrSeq         atomic.Uint64
)

func registerActiveServerListenAddr(localAddr string) func() {
	trimmed := strings.TrimSpace(localAddr)
	if trimmed == "" {
		return func() {}
	}
	id := activeListenAddrSeq.Add(1)
	activeListenAddrsMu.Lock()
	activeListenAddrs[id] = trimmed
	activeListenAddrsMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			activeListenAddrsMu.Lock()
			delete(activeListenAddrs, id)
			activeListenAddrsMu.Unlock()
		})
	}
}

func withProxyLocalAddr(ctx context.Context, localAddr string) context.Context {
	if strings.TrimSpace(localAddr) == "" {
		return ctx
	}
	return context.WithValue(ctx, proxyLocalAddrCtxKey, strings.TrimSpace(localAddr))
}

func withActiveServerSelfLoopGuard(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, compilerSelfLoopGuardCtxKey, true)
}

func matchesListenAddrValue(localRaw string, targetIP netip.Addr, targetPort string) bool {
	if localRaw == "" {
		return false
	}
	lh, lp, err := net.SplitHostPort(localRaw)
	if err != nil {
		return false
	}
	if normalizePortNumber(lp) != normalizePortNumber(targetPort) {
		return false
	}
	targetIP = targetIP.WithZone("").Unmap()
	if lIP, ok := parseOutboundIP(lh); ok {
		lIP = lIP.WithZone("").Unmap()
		if lIP.IsUnspecified() {
			return targetIP.IsLoopback() || targetIP == lIP || isLocalInterfaceIP(targetIP)
		}
		if lIP == targetIP {
			return true
		}
	}
	return false
}

func matchesProxySelfListenAddr(ctx context.Context, targetIP netip.Addr, targetPort string) bool {
	if ctx == nil {
		return false
	}
	if localRaw, _ := ctx.Value(proxyLocalAddrCtxKey).(string); localRaw != "" {
		if matchesListenAddrValue(localRaw, targetIP, targetPort) {
			return true
		}
	}
	if checkActive, _ := ctx.Value(compilerSelfLoopGuardCtxKey).(bool); checkActive {
		activeListenAddrsMu.RLock()
		defer activeListenAddrsMu.RUnlock()
		for _, localRaw := range activeListenAddrs {
			if matchesListenAddrValue(localRaw, targetIP, targetPort) {
				return true
			}
		}
	}
	return false
}

func isBlockedOutboundAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.WithZone("").Unmap()
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		// Block 0.0.0.0/8 ("this network", routed to loopback on Linux) and limited broadcast 255.255.255.255.
		if b[0] == 0 || b == [4]byte{255, 255, 255, 255} {
			return true
		}
	}
	for _, blocked := range blockedMetadataAddrs {
		if addr == blocked {
			return true
		}
	}
	return false
}

func isOutboundLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, ok := parseOutboundIP(host)
	return ok && addr.IsLoopback()
}

// Check the actual destination, without resolving names or rewriting paths.
// A hostname that happens to resolve to a private address is not a safe HTTP
// exception: its next DNS answer could route the same plaintext off this host.
func validateOutboundURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("请求地址不是有效的 HTTP(S) URL")
	}
	return validateOutboundDestination(u)
}

func validateOutboundDestination(u *url.URL) error {
	if u == nil || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("请求地址须为不含用户信息或片段的完整 HTTP(S) URL")
	}
	if port := u.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return fmt.Errorf("请求地址端口须为 1 至 65535 的整数")
		}
	}
	if isBlockedMetadataHostname(u.Hostname()) {
		return fmt.Errorf("出站目标地址不允许访问云元数据主机")
	}
	if addr, ok := parseOutboundIP(u.Hostname()); ok {
		if isBlockedOutboundAddr(addr) {
			return fmt.Errorf("出站目标地址不允许访问链路本地、云元数据或未指定网段")
		}
	}
	if u.Scheme == "http" && !isOutboundLoopback(u.Hostname()) {
		return fmt.Errorf("远程请求必须使用 HTTPS；仅本机环回地址 127.0.0.0/8、[::1] 或 localhost 允许 HTTP")
	}
	return nil
}

type outboundTransport struct {
	base *http.Transport
}

func (t *outboundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := validateOutboundDestination(req.URL); err != nil {
		// RoundTripper owns the request body even when rejecting before dialing.
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	// When an environment proxy is active, enforce zero-cost in-memory checks
	// on metadata hostnames, blocked IP literals, and loopback self-loops without
	// blocking every keep-alive request on local DNS (which may be unavailable in
	// corporate/proxy-only networks).
	if t.base != nil && t.base.Proxy != nil {
		if proxyURL, pErr := t.base.Proxy(req); pErr == nil && proxyURL != nil {
			proxyHost := proxyURL.Hostname()
			proxyPort := proxyURL.Port()
			if proxyPort == "" {
				if strings.EqualFold(proxyURL.Scheme, "https") {
					proxyPort = "443"
				} else {
					proxyPort = "80"
				}
			}
			if isBlockedMetadataHostname(proxyHost) {
				if req.Body != nil {
					_ = req.Body.Close()
				}
				return nil, fmt.Errorf("出站代理地址不允许指向云元数据主机")
			}
			if pAddr, ok := parseOutboundIP(proxyHost); ok {
				if isBlockedOutboundAddr(pAddr) {
					if req.Body != nil {
						_ = req.Body.Close()
					}
					return nil, fmt.Errorf("出站代理地址不允许指向链路本地、云元数据或未指定网段")
				}
				if matchesProxySelfListenAddr(req.Context(), pAddr, proxyPort) {
					if req.Body != nil {
						_ = req.Body.Close()
					}
					return nil, fmt.Errorf("出站代理地址指向当前 Babel 代理监听地址，已拒绝循环转发")
				}
			} else if isOutboundLoopback(proxyHost) &&
				(matchesProxySelfListenAddr(req.Context(), netip.MustParseAddr("127.0.0.1"), proxyPort) ||
					matchesProxySelfListenAddr(req.Context(), netip.MustParseAddr("::1"), proxyPort)) {
				if req.Body != nil {
					_ = req.Body.Close()
				}
				return nil, fmt.Errorf("出站代理地址指向当前 Babel 代理监听地址，已拒绝循环转发")
			}
			targetPort := req.URL.Port()
			if targetPort == "" {
				if req.URL.Scheme == "http" {
					targetPort = "80"
				} else {
					targetPort = "443"
				}
			}
			host := req.URL.Hostname()
			if ipAddr, isIP := parseOutboundIP(host); isIP {
				if matchesProxySelfListenAddr(req.Context(), ipAddr, targetPort) {
					if req.Body != nil {
						_ = req.Body.Close()
					}
					return nil, fmt.Errorf("出站目标地址指向当前 Babel 代理监听地址，已拒绝循环转发")
				}
			}
		}
	}
	return t.base.RoundTrip(req)
}

func (t *outboundTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

func newSecureOutboundTransport() *outboundTransport {
	return newSecureOutboundTransportWithHeaderTimeout(0)
}

func newSecureOutboundTransportWithHeaderTimeout(responseHeaderTimeout time.Duration) *outboundTransport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &outboundTransport{base: &http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
			if isOutboundLoopback(req.URL.Hostname()) {
				return nil, nil
			}
			// A normal CONNECT proxy remains supported. HTTPS still verifies the
			// destination's certificate inside that tunnel before sending data.
			return http.ProxyFromEnvironment(req)
		},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if strings.EqualFold(host, "localhost") {
				// Keep the HTTP exception on this machine even if hosts/DNS is
				// changed. Explicit [::1] remains available for IPv6-only services.
				if matchesProxySelfListenAddr(ctx, netip.MustParseAddr("127.0.0.1"), port) {
					return nil, fmt.Errorf("出站拨号目标指向当前 Babel 代理监听地址，已拒绝循环转发")
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
			}
			if addr, ok := parseOutboundIP(host); ok {
				if isBlockedOutboundAddr(addr) {
					return nil, fmt.Errorf("出站目标地址不允许访问链路本地、云元数据或未指定网段")
				}
				if matchesProxySelfListenAddr(ctx, addr, port) {
					return nil, fmt.Errorf("出站拨号目标指向当前 Babel 代理监听地址，已拒绝循环转发")
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
			}
			dnsCtx := ctx
			var dnsCancel context.CancelFunc
			if dnsTimeout := outboundDNSTimeout(); dnsTimeout > 0 {
				dnsCtx, dnsCancel = context.WithTimeout(ctx, dnsTimeout)
			}
			ips, lookupErr := net.DefaultResolver.LookupIPAddr(dnsCtx, host)
			if dnsCancel != nil {
				dnsCancel()
			}
			if lookupErr != nil {
				return nil, lookupErr
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("无法解析出站目标主机 %q", host)
			}
			allowedIPs := make([]netip.Addr, 0, len(ips))
			for _, ipAddr := range ips {
				parsed, ok := netip.AddrFromSlice(ipAddr.IP)
				if !ok {
					continue
				}
				parsed = parsed.WithZone("").Unmap()
				if isBlockedOutboundAddr(parsed) {
					return nil, fmt.Errorf("出站目标域名解析到了受限网段（链路本地/云元数据/未指定地址）")
				}
				if matchesProxySelfListenAddr(ctx, parsed, port) {
					return nil, fmt.Errorf("出站目标域名解析到了当前 Babel 代理监听地址，已拒绝循环转发")
				}
				allowedIPs = append(allowedIPs, parsed)
			}
			if len(allowedIPs) == 0 {
				return nil, fmt.Errorf("出站目标主机 %q 无可用合法 IP", host)
			}
			var lastErr error
			for _, ip := range allowedIPs {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Standard chain, hostname and validity verification stays enabled.
			// RootCAs is nil to use the operating system's trusted authorities.
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64, // 默认 2 条会在 HTTP/1.1 上游下反复建连
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}}
}

// parseFailSafeTimeout parses an environment duration fail-safely:
// only explicit disable tokens ("0"/"off"/"false"/"no") disable the timeout (return 0);
// empty or malformed values fall back to defaultTimeout so a typo never disables timeouts.
func parseFailSafeTimeout(raw string, defaultTimeout time.Duration) time.Duration {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	switch trimmed {
	case "":
		return defaultTimeout
	case "0", "off", "false", "no":
		return 0
	}
	if d, err := time.ParseDuration(trimmed); err == nil && d > 0 {
		return d
	}
	return defaultTimeout
}

func outboundDNSTimeout() time.Duration {
	if raw, ok := os.LookupEnv("BABEL_OUTBOUND_DNS_TIMEOUT"); ok {
		return parseFailSafeTimeout(raw, 10*time.Second)
	}
	return 10 * time.Second
}

func compilerHTTPTimeout() time.Duration {
	const fallback = 120 * time.Second
	d := fallback
	if raw, ok := os.LookupEnv("BABEL_COMPILER_HTTP_TIMEOUT"); ok {
		d = parseFailSafeTimeout(raw, fallback)
	}
	if d > 0 && d < 5*time.Second {
		return 5 * time.Second
	}
	if d > 30*time.Minute {
		return 30 * time.Minute
	}
	return d
}

func compilerStreamHTTPTimeout() time.Duration {
	const fallback = 180 * time.Second
	d := fallback
	if raw, ok := os.LookupEnv("BABEL_COMPILER_STREAM_TIMEOUT"); ok {
		d = parseFailSafeTimeout(raw, fallback)
	}
	if d > 0 && d < 10*time.Second {
		return 10 * time.Second
	}
	if d > 30*time.Minute {
		return 30 * time.Minute
	}
	return d
}

func proxyUpstreamHeaderTimeout() time.Duration {
	if raw, ok := os.LookupEnv("BABEL_PROXY_UPSTREAM_HEADER_TIMEOUT"); ok {
		return parseFailSafeTimeout(raw, 15*time.Minute)
	}
	return 15 * time.Minute
}

func proxyStreamIdleTimeout() time.Duration {
	if raw, ok := os.LookupEnv("BABEL_PROXY_STREAM_IDLE_TIMEOUT"); ok {
		return parseFailSafeTimeout(raw, 15*time.Minute)
	}
	return 15 * time.Minute
}

type idleTimeoutBody struct {
	body         io.ReadCloser
	idleTimeout  time.Duration
	lastActivity atomic.Int64
	inRead       atomic.Bool
	armed        atomic.Bool
	closed       atomic.Bool
	timedOut     atomic.Bool
	mu           sync.Mutex
	timer        *time.Timer
}

func wrapIdleTimeoutBody(body io.ReadCloser, idleTimeout time.Duration) io.ReadCloser {
	if body == nil || idleTimeout <= 0 {
		return body
	}
	b := &idleTimeoutBody{body: body, idleTimeout: idleTimeout}
	b.lastActivity.Store(time.Now().UnixNano())
	return b
}

func (b *idleTimeoutBody) armTimer() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() || b.timer != nil {
		return
	}
	var onFire func()
	onFire = func() {
		if b.closed.Load() {
			return
		}
		elapsed := time.Duration(time.Now().UnixNano() - b.lastActivity.Load())
		if b.inRead.Load() && elapsed >= b.idleTimeout {
			b.timedOut.Store(true)
			_ = b.body.Close()
			return
		}
		rem := b.idleTimeout - elapsed
		if rem < time.Millisecond {
			rem = time.Millisecond
		}
		b.mu.Lock()
		if !b.closed.Load() && b.timer != nil {
			b.timer.Reset(rem)
		}
		b.mu.Unlock()
	}
	b.timer = time.AfterFunc(b.idleTimeout, onFire)
	b.armed.Store(true)
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	if b.idleTimeout <= 0 {
		return b.body.Read(p)
	}
	b.lastActivity.Store(time.Now().UnixNano())
	b.inRead.Store(true)
	if !b.armed.Load() {
		b.armTimer()
	}
	n, err := b.body.Read(p)
	b.lastActivity.Store(time.Now().UnixNano())
	b.inRead.Store(false)
	if b.timedOut.Load() && err != nil {
		return n, fmt.Errorf("上游响应流空闲超时 (%s)", b.idleTimeout)
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.closed.Store(true)
	b.inRead.Store(false)
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.mu.Unlock()
	return b.body.Close()
}

type sanitizedOutboundErr struct {
	msg   string
	cause error
}

func (e *sanitizedOutboundErr) Error() string { return e.msg }
func (e *sanitizedOutboundErr) Unwrap() error { return e.cause }

// sanitizeOutboundError strips URL query credentials and userinfo from *url.Error
// before surfacing network failures to callers or logs, while preserving Unwrap()
// so callers can still detect context.Canceled / context.DeadlineExceeded.
func sanitizeOutboundError(err error) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		innerMsg := ""
		if urlErr.Err != nil {
			innerMsg = redactSecrets(redactURLQuerySecret(urlErr.Err.Error()))
		}
		return &sanitizedOutboundErr{
			msg:   fmt.Sprintf("%s %q: %s", urlErr.Op, sanitizeURLForDisplay(urlErr.URL), innerMsg),
			cause: urlErr.Err,
		}
	}
	return &sanitizedOutboundErr{
		msg:   redactSecrets(redactURLQuerySecret(err.Error())),
		cause: err,
	}
}

// Reuse connections while keeping our security policy independent of mutable
// package-wide http.DefaultTransport settings. There is no insecure TLS mode.
var sharedOutboundTransport = newSecureOutboundTransport()

// Proxy forwarding uses ResponseHeaderTimeout instead of http.Client.Timeout so
// long-running SSE streams (e.g. reasoning models) are never cut off mid-stream.
var sharedProxyOutboundTransport = newSecureOutboundTransportWithHeaderTimeout(proxyUpstreamHeaderTimeout())

// A configured endpoint is the complete destination. Replaying prompts or keys
// at a provider-supplied Location crosses that boundary, even if Go strips some
// authentication headers. Callers handle the original 3xx response explicitly.
func newOutboundHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: sharedOutboundTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newProxyForwardHTTPClient() *http.Client {
	return &http.Client{
		Timeout:   0,
		Transport: sharedProxyOutboundTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
