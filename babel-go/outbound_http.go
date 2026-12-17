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
	trimmed := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if trimmed == "" {
		return false
	}
	if blockedMetadataHosts[trimmed] {
		return true
	}
	for blocked := range blockedMetadataHosts {
		if strings.HasSuffix(trimmed, "."+blocked) {
			return true
		}
	}
	return false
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
	} else if addr.Is6() && !addr.IsLoopback() {
		b := addr.As16()
		// Block deprecated IPv4-compatible IPv6 (::/96 other than :: and ::1, e.g. ::169.254.169.254).
		if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 &&
			b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
			b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0 {
			return true
		}
		// RFC 6052 Well-Known NAT64 (64:ff9b::/96): validate embedded trailing IPv4.
		if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b &&
			b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
			b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0 {
			if isBlockedOutboundAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})) {
				return true
			}
		}
		// RFC 8215 Local-Use NAT64 (64:ff9b:1::/48): validate embedded IPv4
		// (trailing /96 bytes b[12..15] and RFC 6052 /64 slot b[9..12] when present).
		if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && b[4] == 0x00 && b[5] == 0x01 {
			if isBlockedOutboundAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})) {
				return true
			}
			if b[6] == 0 && b[7] == 0 && b[8] == 0 && (b[9] != 0 || b[10] != 0 || b[11] != 0) && b[13] == 0 && b[14] == 0 && b[15] == 0 {
				if isBlockedOutboundAddr(netip.AddrFrom4([4]byte{b[9], b[10], b[11], b[12]})) {
					return true
				}
			}
		}
		// RFC 2765 IPv4-translated (::ffff:0:0/96): bytes 0..7=0, 8..9=0xff, 10..11=0, 12..15=IPv4.
		if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 &&
			b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
			b[8] == 0xff && b[9] == 0xff && b[10] == 0 && b[11] == 0 {
			if isBlockedOutboundAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})) {
				return true
			}
		}
		// RFC 3056 6to4 (2002::/16): bytes 2..5 hold the embedded IPv4 address.
		if b[0] == 0x20 && b[1] == 0x02 {
			if isBlockedOutboundAddr(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})) {
				return true
			}
		}
	}
	for _, blocked := range blockedMetadataAddrs {
		if addr == blocked {
			return true
		}
	}
	return false
}

// isNonCanonicalIPv4Host detects inet_aton-style numeric/octal/hex/short IPv4
// host literals (e.g. 2130706433, 0x7f000001, 0177.0.0.1, 127.1) that bypass
// strict netip.ParseAddr checks yet can be resolved by libc or HTTP proxies.
func isNonCanonicalIPv4Host(host string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(host), ".")
	if trimmed == "" {
		return false
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		if strings.HasPrefix(part, "0x") || strings.HasPrefix(part, "0X") {
			hexDigits := part[2:]
			if hexDigits == "" {
				return false
			}
			for i := 0; i < len(hexDigits); i++ {
				c := hexDigits[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
					return false
				}
			}
			continue
		}
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}
	return true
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
	host := u.Hostname()
	if isBlockedMetadataHostname(host) {
		return fmt.Errorf("出站目标地址不允许访问云元数据主机")
	}
	if addr, ok := parseOutboundIP(host); ok {
		if isBlockedOutboundAddr(addr) {
			return fmt.Errorf("出站目标地址不允许访问链路本地、云元数据或未指定网段")
		}
	} else if isNonCanonicalIPv4Host(host) {
		return fmt.Errorf("出站目标地址不允许使用非规范数值 IP 形式")
	}
	if u.Scheme == "http" && !isOutboundLoopback(host) {
		return fmt.Errorf("远程请求必须使用 HTTPS；仅本机环回地址 127.0.0.0/8、[::1] 或 localhost 允许 HTTP")
	}
	return nil
}

func closeReqBody(req *http.Request) {
	if req != nil && req.Body != nil {
		_ = req.Body.Close()
	}
}

func effectiveTargetPort(u *url.URL) string {
	if u == nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "socks5", "socks5h":
		return "1080"
	default:
		return "80"
	}
}

func checkTargetSelfLoop(ctx context.Context, host, port string) bool {
	if ipAddr, isIP := parseOutboundIP(host); isIP {
		return matchesProxySelfListenAddr(ctx, ipAddr, port)
	}
	if strings.EqualFold(host, "localhost") {
		return matchesProxySelfListenAddr(ctx, netip.MustParseAddr("127.0.0.1"), port)
	}
	return false
}

type outboundTransport struct {
	base *http.Transport
}

func (t *outboundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, fmt.Errorf("出站请求为空")
	}
	if err := validateOutboundDestination(req.URL); err != nil {
		// RoundTripper owns the request body even when rejecting before dialing.
		closeReqBody(req)
		return nil, err
	}
	if t == nil || t.base == nil {
		closeReqBody(req)
		return nil, fmt.Errorf("出站 HTTP Transport 未初始化")
	}
	targetPort := effectiveTargetPort(req.URL)
	targetHost := req.URL.Hostname()
	if checkTargetSelfLoop(req.Context(), targetHost, targetPort) {
		closeReqBody(req)
		return nil, fmt.Errorf("出站目标地址指向当前 Babel 代理监听地址，已拒绝循环转发")
	}
	// When an environment proxy is active, enforce zero-cost in-memory checks
	// on metadata hostnames, blocked IP literals, and loopback self-loops without
	// blocking every keep-alive request on local DNS (which may be unavailable in
	// corporate/proxy-only networks).
	if t.base.Proxy != nil {
		proxyURL, pErr := t.base.Proxy(req)
		if pErr != nil {
			closeReqBody(req)
			return nil, pErr
		}
		if proxyURL != nil {
			proxyHost := proxyURL.Hostname()
			proxyPort := effectiveTargetPort(proxyURL)
			if isBlockedMetadataHostname(proxyHost) {
				closeReqBody(req)
				return nil, fmt.Errorf("出站代理地址不允许指向云元数据主机")
			}
			if pAddr, ok := parseOutboundIP(proxyHost); ok {
				if isBlockedOutboundAddr(pAddr) {
					closeReqBody(req)
					return nil, fmt.Errorf("出站代理地址不允许指向链路本地、云元数据或未指定网段")
				}
				if matchesProxySelfListenAddr(req.Context(), pAddr, proxyPort) {
					closeReqBody(req)
					return nil, fmt.Errorf("出站代理地址指向当前 Babel 代理监听地址，已拒绝循环转发")
				}
			} else if isNonCanonicalIPv4Host(proxyHost) {
				closeReqBody(req)
				return nil, fmt.Errorf("出站代理地址不允许使用非规范数值 IP 形式")
			} else if isOutboundLoopback(proxyHost) &&
				(matchesProxySelfListenAddr(req.Context(), netip.MustParseAddr("127.0.0.1"), proxyPort) ||
					matchesProxySelfListenAddr(req.Context(), netip.MustParseAddr("::1"), proxyPort)) {
				closeReqBody(req)
				return nil, fmt.Errorf("出站代理地址指向当前 Babel 代理监听地址，已拒绝循环转发")
			}
		}
	}
	return t.base.RoundTrip(req)
}

func (t *outboundTransport) CloseIdleConnections() {
	if t != nil && t.base != nil {
		t.base.CloseIdleConnections()
	}
}

func partialDialDeadline(now, deadline time.Time, addrsRemaining int) time.Time {
	if deadline.IsZero() {
		return time.Time{}
	}
	timeRemaining := deadline.Sub(now)
	if timeRemaining <= 0 || addrsRemaining <= 1 {
		return deadline
	}
	timeout := timeRemaining / time.Duration(addrsRemaining)
	const minAttemptTimeout = 2 * time.Second
	if timeout < minAttemptTimeout {
		timeout = minAttemptTimeout
		if timeout > timeRemaining {
			timeout = timeRemaining
		}
	}
	return now.Add(timeout)
}

func dialSerialIPs(ctx context.Context, dialer *net.Dialer, network string, ips []netip.Addr, port string) (net.Conn, error) {
	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline && dialer.Timeout > 0 {
		deadline = time.Now().Add(dialer.Timeout)
	}
	var lastErr error
	for i, ip := range ips {
		if ctx.Err() != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, ctx.Err()
		}
		attemptCtx := ctx
		var attemptCancel context.CancelFunc
		if !deadline.IsZero() {
			attemptDeadline := partialDialDeadline(time.Now(), deadline, len(ips)-i)
			attemptCtx, attemptCancel = context.WithDeadline(ctx, attemptDeadline)
		}
		conn, err := dialer.DialContext(attemptCtx, network, net.JoinHostPort(ip.String(), port))
		if attemptCancel != nil {
			attemptCancel()
		}
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func dialValidatedIPs(ctx context.Context, dialer *net.Dialer, network string, allowedIPs []netip.Addr, port string) (net.Conn, error) {
	if len(allowedIPs) == 1 {
		return dialer.DialContext(ctx, network, net.JoinHostPort(allowedIPs[0].String(), port))
	}
	primaryIs4 := allowedIPs[0].Is4()
	var primaries, fallbacks []netip.Addr
	for _, ip := range allowedIPs {
		if ip.Is4() == primaryIs4 {
			primaries = append(primaries, ip)
		} else {
			fallbacks = append(fallbacks, ip)
		}
	}
	if len(fallbacks) == 0 {
		return dialSerialIPs(ctx, dialer, network, primaries, port)
	}

	// RFC 6555 Happy Eyeballs: avoid hanging 30s on unreachable IPv6 when IPv4 is reachable.
	const fallbackDelay = 300 * time.Millisecond
	raceCtx, raceCancel := context.WithCancel(ctx)
	defer raceCancel()

	type dialResult struct {
		conn    net.Conn
		err     error
		primary bool
	}
	results := make(chan dialResult, 2)
	var claimed atomic.Bool

	startRacer := func(ips []netip.Addr, isPrimary bool) {
		go func() {
			conn, err := dialSerialIPs(raceCtx, dialer, network, ips, port)
			if err == nil && conn != nil {
				if !claimed.CompareAndSwap(false, true) {
					_ = conn.Close()
					conn = nil
					err = context.Canceled
				}
			}
			results <- dialResult{conn: conn, err: err, primary: isPrimary}
		}()
	}

	startRacer(primaries, true)
	fallbackTimer := time.NewTimer(fallbackDelay)
	defer fallbackTimer.Stop()
	fallbackStarted := false
	pending := 1
	var primaryErr, fallbackErr error

	for pending > 0 {
		var timerCh <-chan time.Time
		if !fallbackStarted {
			timerCh = fallbackTimer.C
		}
		select {
		case <-ctx.Done():
			raceCancel()
			if !claimed.CompareAndSwap(false, true) {
				for pending > 0 {
					res := <-results
					pending--
					if res.conn != nil {
						_ = res.conn.Close()
						break
					}
				}
			}
			return nil, ctx.Err()
		case <-timerCh:
			if !fallbackStarted {
				fallbackStarted = true
				pending++
				startRacer(fallbacks, false)
			}
		case res := <-results:
			pending--
			if res.conn != nil {
				raceCancel()
				return res.conn, nil
			}
			if res.primary {
				primaryErr = res.err
				if !fallbackStarted {
					fallbackTimer.Stop()
					fallbackStarted = true
					pending++
					startRacer(fallbacks, false)
				}
			} else {
				fallbackErr = res.err
			}
		}
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	return nil, fallbackErr
}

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
			if isNonCanonicalIPv4Host(host) {
				return nil, fmt.Errorf("出站目标地址不允许使用非规范数值 IP 形式")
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
			return dialValidatedIPs(ctx, dialer, network, allowedIPs, port)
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
	body          io.ReadCloser
	idleTimeout   time.Duration
	start         time.Time
	lastActivity  atomic.Int64
	inRead        atomic.Bool
	armed         atomic.Bool
	closed        atomic.Bool
	timedOut      atomic.Bool
	closeBodyOnce sync.Once
	closeBodyErr  error
	mu            sync.Mutex
	timer         *time.Timer
}

func wrapIdleTimeoutBody(body io.ReadCloser, idleTimeout time.Duration) io.ReadCloser {
	if body == nil || idleTimeout <= 0 {
		return body
	}
	b := &idleTimeoutBody{
		body:        body,
		idleTimeout: idleTimeout,
		start:       time.Now(),
	}
	b.lastActivity.Store(0)
	return b
}

func (b *idleTimeoutBody) closeBodyOnceOnly() error {
	b.closeBodyOnce.Do(func() {
		b.closeBodyErr = b.body.Close()
	})
	return b.closeBodyErr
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
		elapsed := time.Since(b.start) - time.Duration(b.lastActivity.Load())
		if elapsed < 0 {
			elapsed = 0
		}
		inRead := b.inRead.Load()
		if inRead && elapsed >= b.idleTimeout {
			b.timedOut.Store(true)
			_ = b.closeBodyOnceOnly()
			return
		}
		var rem time.Duration
		if !inRead && elapsed >= b.idleTimeout {
			// Between Read calls: wait another full idle window instead of spinning every 1ms.
			rem = b.idleTimeout
		} else {
			rem = b.idleTimeout - elapsed
			if rem < time.Millisecond {
				rem = time.Millisecond
			}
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
	b.lastActivity.Store(int64(time.Since(b.start)))
	b.inRead.Store(true)
	if !b.armed.Load() {
		b.armTimer()
	}
	n, err := b.body.Read(p)
	b.lastActivity.Store(int64(time.Since(b.start)))
	b.inRead.Store(false)
	if b.timedOut.Load() && err != nil && !errors.Is(err, io.EOF) {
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
	return b.closeBodyOnceOnly()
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

func noRedirectCheck(req *http.Request, via []*http.Request) error {
	return http.ErrUseLastResponse
}

// Reuse connections while keeping our security policy independent of mutable
// package-wide http.DefaultTransport settings. There is no insecure TLS mode.
var sharedOutboundTransport = newSecureOutboundTransport()

// Proxy forwarding uses ResponseHeaderTimeout instead of http.Client.Timeout so
// long-running SSE streams (e.g. reasoning models) are never cut off mid-stream.
var (
	defaultProxyHeaderTimeout     = proxyUpstreamHeaderTimeout()
	sharedProxyOutboundTransport  = newSecureOutboundTransportWithHeaderTimeout(defaultProxyHeaderTimeout)
	proxyTransportByHeaderMu      sync.Mutex
	proxyTransportByHeaderTimeout = map[time.Duration]*outboundTransport{}
)

func proxyOutboundTransportForTimeout(headerTimeout time.Duration) *outboundTransport {
	if headerTimeout == defaultProxyHeaderTimeout {
		return sharedProxyOutboundTransport
	}
	proxyTransportByHeaderMu.Lock()
	defer proxyTransportByHeaderMu.Unlock()
	if tr, ok := proxyTransportByHeaderTimeout[headerTimeout]; ok {
		return tr
	}
	if len(proxyTransportByHeaderTimeout) >= 8 {
		for k, tr := range proxyTransportByHeaderTimeout {
			tr.CloseIdleConnections()
			delete(proxyTransportByHeaderTimeout, k)
			break
		}
	}
	tr := newSecureOutboundTransportWithHeaderTimeout(headerTimeout)
	proxyTransportByHeaderTimeout[headerTimeout] = tr
	return tr
}

func closeAllOutboundIdleConnections() {
	sharedOutboundTransport.CloseIdleConnections()
	sharedProxyOutboundTransport.CloseIdleConnections()
	proxyTransportByHeaderMu.Lock()
	extra := make([]*outboundTransport, 0, len(proxyTransportByHeaderTimeout))
	for _, tr := range proxyTransportByHeaderTimeout {
		extra = append(extra, tr)
	}
	proxyTransportByHeaderMu.Unlock()
	for _, tr := range extra {
		tr.CloseIdleConnections()
	}
}

// A configured endpoint is the complete destination. Replaying prompts or keys
// at a provider-supplied Location crosses that boundary, even if Go strips some
// authentication headers. Callers handle the original 3xx response explicitly.
func newOutboundHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     sharedOutboundTransport,
		CheckRedirect: noRedirectCheck,
	}
}

func newProxyForwardHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       0,
		Transport:     proxyOutboundTransportForTimeout(proxyUpstreamHeaderTimeout()),
		CheckRedirect: noRedirectCheck,
	}
}
