package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxLocalJSONBodyBytes = 8 * 1024 * 1024

const localPageCSP = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"
const localDataCSP = "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; sandbox"

type lanModeCtxKeyType struct{}

var lanModeCtxKey = lanModeCtxKeyType{}

func isRequestInLANMode(r *http.Request) bool {
	if r == nil {
		return false
	}
	v, _ := r.Context().Value(lanModeCtxKey).(bool)
	return v
}

func rejectDisallowedLANUpstreamHeader(r *http.Request) error {
	if r == nil || strings.TrimSpace(r.Header.Get("X-Upstream-BaseURL")) == "" {
		return nil
	}
	if !isRequestInLANMode(r) {
		return nil
	}
	if parseProxyBool(os.Getenv("BABEL_ALLOW_LAN_UPSTREAM_HEADER"), false) {
		return nil
	}
	return fmt.Errorf("局域网监听模式下默认禁止通过 X-Upstream-BaseURL 动态覆盖上游地址；请在服务端固定上游，或显式设置 BABEL_ALLOW_LAN_UPSTREAM_HEADER=1")
}

func isStructuredProxyJSONPath(path string) bool {
	trimmed := strings.TrimRight(path, "/")
	return trimmed == "/v1/chat/completions" || trimmed == "/v1/responses" || trimmed == "/v1/messages" || isGeminiGeneratePath(path)
}

func guardProxyProtocolForRequest(r *http.Request) string {
	if r == nil || r.URL == nil {
		return "openai"
	}
	path := r.URL.Path
	if strings.HasPrefix(path, "/v1beta/") {
		return "gemini"
	}
	trimmed := strings.TrimRight(path, "/")
	if strings.HasPrefix(trimmed, "/v1/messages") {
		return "anthropic"
	}
	if trimmed == "/v1/chat/completions" || trimmed == "/v1/responses" {
		return "openai"
	}
	if hasEffectiveRequestHeader(r.Header, "x-api-key") || hasEffectiveRequestHeader(r.Header, "anthropic-version") {
		return "anthropic"
	}
	return "openai"
}

func parseStrictPort(port string) (string, error) {
	if port == "" {
		return "", fmt.Errorf("服务端口须为 0 至 65535 的整数")
	}
	for _, r := range port {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("服务端口须为 0 至 65535 的整数")
		}
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 0 || number > 65535 {
		return "", fmt.Errorf("服务端口须为 0 至 65535 的整数")
	}
	return strconv.Itoa(number), nil
}

// loopbackListenAddress validates strict loopback listeners (used by loopback-only
// callers such as MCP status probes).
func loopbackListenAddress(addr string) (string, string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", "", fmt.Errorf("服务地址须为明确的环回地址和端口，例如 127.0.0.1:8080: %w", err)
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1" // Do not let a hostname resolver choose a nonlocal bind.
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", "", fmt.Errorf("本机服务仅允许 127.0.0.0/8、[::1] 或 localhost 环回监听")
	}
	normPort, err := parseStrictPort(port)
	if err != nil {
		return "", "", err
	}
	return ip.String(), normPort, nil
}

func isCGNATIP(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

func isLocalInterfaceIP(target netip.Addr) bool {
	if !target.IsValid() {
		return false
	}
	target = target.WithZone("").Unmap()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil {
			continue
		}
		if parsed, ok := netip.AddrFromSlice(ip); ok && parsed.WithZone("").Unmap() == target {
			return true
		}
	}
	return false
}

func isLocalInterfaceNetIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	parsed, ok := netip.AddrFromSlice(ip)
	return ok && isLocalInterfaceIP(parsed)
}

func discoverLANIPv4s() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	type rankedIP struct {
		rank int
		ip   string
	}
	seen := make(map[string]bool)
	var list []rankedIP
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, addrErr := iface.Addrs()
		if addrErr != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() || ip4.IsMulticast() {
				continue
			}
			s := ip4.String()
			if seen[s] {
				continue
			}
			seen[s] = true
			rank := 2
			if ip4.IsPrivate() {
				rank = 0
			} else if isCGNATIP(ip4) {
				rank = 1
			}
			list = append(list, rankedIP{rank: rank, ip: s})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].rank != list[j].rank {
			return list[i].rank < list[j].rank
		}
		return list[i].ip < list[j].ip
	})
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, item.ip)
	}
	return out
}

// serverListenAddress validates server listen addresses for -serve / service units.
// Default startups remain loopback-only; explicit 0.0.0.0:<port>, :<port>, [::]:<port>,
// or private/local LAN interface IPs are permitted so LAN & headless Linux users can
// reach the Web UI and proxy without SSH tunneling.
func serverListenAddress(addr string) (string, string, bool, error) {
	trimmed := strings.TrimSpace(addr)
	host, port, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", "", false, fmt.Errorf("服务地址须为 <IP>:<端口> 或 :<端口>，例如 127.0.0.1:8080、0.0.0.0:18080 或 :18080: %w", err)
	}
	normPort, err := parseStrictPort(port)
	if err != nil {
		return "", "", false, err
	}
	if host == "" {
		return "0.0.0.0", normPort, true, nil
	}
	if strings.EqualFold(host, "localhost") {
		return "127.0.0.1", normPort, false, nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return "", "", false, fmt.Errorf("服务地址须为环回地址（127.0.0.1 / [::1] / localhost）、通配地址（0.0.0.0 / [::] / :端口）或本机/局域网 IP，不支持域名绑定")
	}
	if ip.IsLoopback() {
		return ip.String(), normPort, false, nil
	}
	if ip.IsUnspecified() {
		return ip.String(), normPort, true, nil
	}
	if ip.IsPrivate() || isCGNATIP(ip) || isLocalInterfaceNetIP(ip) {
		return ip.String(), normPort, true, nil
	}
	return "", "", false, fmt.Errorf("服务地址仅允许环回地址（127.0.0.1 / [::1] / localhost）、通配地址（0.0.0.0 / [::]）或本机/局域网私有 IP")
}

// localProbeAddress resolves a user-supplied -serve address to a dialable local
// address (mapping wildcard 0.0.0.0 / [::] to 127.0.0.1 / [::1]) and the bound address.
func localProbeAddress(rawAddr string) (dialAddr, boundAddr string, err error) {
	host, port, _, err := serverListenAddress(rawAddr)
	if err != nil {
		return "", "", err
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if ip.To4() != nil {
			return net.JoinHostPort("127.0.0.1", port), net.JoinHostPort("0.0.0.0", port), nil
		}
		return net.JoinHostPort("::1", port), net.JoinHostPort("::", port), nil
	}
	joined := net.JoinHostPort(host, port)
	return joined, joined, nil
}

func isLocalProbeHost(host string) bool {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" {
		return false
	}
	if isOutboundLoopback(trimmed) {
		return true
	}
	addr, ok := parseOutboundIP(trimmed)
	if !ok || isBlockedOutboundAddr(addr) {
		return false
	}
	return isLocalInterfaceNetIP(net.IP(addr.AsSlice()))
}

func isLocalProbeAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	return isLocalProbeHost(host)
}

var sharedLocalProbeTransport = &http.Transport{
	Proxy: nil, // Local-interface probes must never traverse HTTP_PROXY/HTTPS_PROXY.
	DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if strings.EqualFold(host, "localhost") {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		}
		addr, ok := parseOutboundIP(host)
		if !ok || (!addr.IsLoopback() && (isBlockedOutboundAddr(addr) || !isLocalInterfaceIP(addr))) {
			return nil, fmt.Errorf("本地探针仅允许访问本机环回或本机网卡地址")
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
	},
	DisableKeepAlives:     true,
	IdleConnTimeout:       5 * time.Second,
	ExpectContinueTimeout: time.Second,
}

func newLocalProbeHTTPClient(addr string, timeout time.Duration) *http.Client {
	if !isLocalProbeAddr(addr) {
		return newOutboundHTTPClient(timeout)
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     sharedLocalProbeTransport,
		CheckRedirect: noRedirectCheck,
	}
}

func isAllowedCustomHost(host string) bool {
	raw := strings.TrimSpace(os.Getenv("BABEL_ALLOWED_HOSTS"))
	if raw == "" {
		return false
	}
	host = strings.ToLower(strings.TrimSpace(host))
	for _, entry := range strings.Split(raw, ",") {
		candidate := strings.ToLower(strings.TrimSpace(entry))
		if candidate == "" || candidate == "*" {
			continue
		}
		if h, _, err := net.SplitHostPort(candidate); err == nil {
			candidate = strings.ToLower(strings.TrimSpace(h))
		}
		candidate = strings.Trim(candidate, "[]")
		if candidate == "" || candidate == "*" {
			continue
		}
		if candidate == host {
			return true
		}
	}
	return false
}

func isAllowedWildcardHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	// Raw IP literals (LAN IPs, loopback, Tailscale, etc.) cannot be DNS-rebound.
	if net.ParseIP(host) != nil {
		return true
	}
	if hn, err := os.Hostname(); err == nil {
		hn = strings.ToLower(strings.TrimSpace(hn))
		if hn != "" {
			bare := strings.TrimSuffix(hn, ".local")
			if host == hn || host == bare || host == bare+".local" {
				return true
			}
		}
	}
	return isAllowedCustomHost(host)
}

func newServerHandler(listenAddr string) (http.Handler, error) {
	host, port, nonLoopback, err := serverListenAddress(listenAddr)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	return &localHTTPGuard{
		next:        newServerMux(),
		host:        host,
		port:        port,
		wildcard:    ip != nil && ip.IsUnspecified(),
		nonLoopback: nonLoopback,
	}, nil
}

type serverListenAddrCtxKeyType struct{}

var serverListenAddrCtxKey = serverListenAddrCtxKeyType{}

type localHTTPGuard struct {
	next        http.Handler
	host, port  string
	wildcard    bool
	nonLoopback bool
}

func (g *localHTTPGuard) allowRequestHost(host, port string) bool {
	if isAllowedCustomHost(host) {
		return true
	}
	if !g.nonLoopback {
		return port == g.port && (host == "localhost" || host == g.host)
	}
	if g.wildcard {
		return isAllowedWildcardHost(host)
	}
	if port != g.port {
		return false
	}
	if host == g.host || host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func isTrustedReverseProxyPeer(remoteAddr string) bool {
	trimmed := strings.TrimSpace(remoteAddr)
	if trimmed == "" {
		return false
	}
	var addr netip.Addr
	if ap, err := netip.ParseAddrPort(trimmed); err == nil {
		addr = ap.Addr()
	} else if host, _, err := net.SplitHostPort(trimmed); err == nil {
		parsed, parseErr := netip.ParseAddr(strings.Trim(host, "[]"))
		if parseErr != nil {
			return false
		}
		addr = parsed
	} else {
		parsed, parseErr := netip.ParseAddr(strings.Trim(trimmed, "[]"))
		if parseErr != nil {
			return false
		}
		addr = parsed
	}
	addr = addr.WithZone("").Unmap()
	return addr.IsLoopback() || addr.IsPrivate()
}

func parseXForwardedProto(values []string) (proto string, present bool) {
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			val := strings.TrimSpace(part)
			if val != "" {
				proto = strings.ToLower(val)
				present = true
			}
		}
	}
	return proto, present
}

func parseForwardedProto(values []string) (proto string, present bool) {
	for _, raw := range values {
		for _, elem := range strings.Split(raw, ",") {
			for _, param := range strings.Split(elem, ";") {
				k, v, ok := strings.Cut(param, "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(k), "proto") {
					continue
				}
				val := strings.Trim(strings.TrimSpace(v), `"`)
				if val != "" {
					proto = strings.ToLower(val)
					present = true
				}
			}
		}
	}
	return proto, present
}

// isEffectiveHTTPSRequest treats X-Forwarded-Proto / Forwarded proto=https as
// TLS only when the immediate network peer is loopback or RFC1918/ULA private.
func isEffectiveHTTPSRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !isTrustedReverseProxyPeer(r.RemoteAddr) {
		return false
	}
	xfp, hasXFP := parseXForwardedProto(r.Header.Values("X-Forwarded-Proto"))
	fwd, hasFwd := parseForwardedProto(r.Header.Values("Forwarded"))
	if !hasXFP && !hasFwd {
		return false
	}
	if hasXFP && xfp != "https" {
		return false
	}
	if hasFwd && fwd != "https" {
		return false
	}
	return true
}

func (g *localHTTPGuard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	isGetOrHead := r.Method == http.MethodGet || r.Method == http.MethodHead
	protected := &localResponseWriter{
		ResponseWriter: w,
		page:           r.URL.Path == "/" && isGetOrHead,
		immutableAsset: strings.HasPrefix(r.URL.Path, "/ui/assets/") && isGetOrHead,
	}
	reject := func(status int, detail string) {
		protected.page = false
		protected.immutableAsset = false
		protected.Header().Set("Content-Type", "application/json; charset=utf-8")
		protected.WriteHeader(status)
		_ = json.NewEncoder(protected).Encode(map[string]string{"detail": detail})
	}
	isHTTPS := isEffectiveHTTPSRequest(r)
	defaultPort := "80"
	if isHTTPS {
		defaultPort = "443"
	}
	host, port, ok := localRequestAuthorityWithDefaultPort(r.Host, defaultPort)
	if !ok || !g.allowRequestHost(host, port) {
		reject(http.StatusForbidden, "拒绝与本机监听地址不匹配的 Host")
		return
	}
	isProxyRoute := strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/v1beta/")
	allowedProxyOrigin := ""
	if origins, present := r.Header["Origin"]; present {
		if len(origins) != 1 {
			reject(http.StatusForbidden, "拒绝跨源或不透明来源请求")
			return
		}
		if sameLocalOrigin(origins[0], host, port, isHTTPS) {
			// Same-origin browser request is always allowed.
		} else if isProxyRoute && isAllowedProxyCORSOrigin(origins[0]) {
			allowedProxyOrigin = origins[0]
		} else {
			reject(http.StatusForbidden, "拒绝跨源或不透明来源请求")
			return
		}
	}
	if sites, present := r.Header["Sec-Fetch-Site"]; present {
		if len(sites) != 1 || (sites[0] != "same-origin" && sites[0] != "none" && allowedProxyOrigin == "") {
			reject(http.StatusForbidden, "拒绝跨站浏览器请求")
			return
		}
	}
	if allowedProxyOrigin != "" {
		protected.corsOrigin = allowedProxyOrigin
		if r.Method == http.MethodOptions {
			protected.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			reqHeaders := sanitizeCORSRequestHeaders(r.Header.Get("Access-Control-Request-Headers"))
			if reqHeaders == "" {
				reqHeaders = "Authorization, Content-Type, x-api-key, api-key, x-goog-api-key, anthropic-version, anthropic-beta, OpenAI-Organization, OpenAI-Beta, X-Babel-Profile, X-Babel-Domains, X-Babel-Token-Encoding, X-Babel-Validation-Mode, X-Babel-Reader-Profile, X-Babel-Audit-Profile, X-Babel-Bypass, X-Babel-Dry-Run, X-Babel-Compile-Budget, X-Babel-Skip-Cache-Control, X-Babel-Compress-Developer, X-Babel-Compress-Tool-Results, X-Babel-Auto-Repair-Literals, X-Babel-Compress-Tool-Descriptions, X-Babel-Tool-Result-Distill, X-Upstream-BaseURL"
			}
			protected.Header().Set("Access-Control-Allow-Headers", reqHeaders)
			protected.Header().Set("Access-Control-Max-Age", "600")
			protected.WriteHeader(http.StatusNoContent)
			return
		}
	}
	apiRoute := strings.HasPrefix(r.URL.Path, "/api/")
	if apiRoute && !authorizeAPIAuthToken(r) {
		protected.Header().Set("WWW-Authenticate", "Bearer")
		reject(http.StatusUnauthorized, "缺少或无效的管理接口鉴权凭据（请通过 Authorization: Bearer 或 X-Babel-Auth-Token 提供 BABEL_AUTH_TOKEN）")
		return
	}
	rejectProxyBodyLimit := func(limit int64) {
		protected.page = false
		writeProxyError(protected, guardProxyProtocolForRequest(r), http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", limit))
	}
	proxyJSONRoute := isStructuredProxyJSONPath(r.URL.Path)
	if apiRoute || proxyJSONRoute {
		maxBytes := int64(maxLocalJSONBodyBytes)
		if proxyJSONRoute {
			maxBytes = proxyMaxBodyLimit()
		}
		if r.ContentLength > maxBytes {
			if proxyJSONRoute {
				rejectProxyBodyLimit(maxBytes)
			} else {
				reject(http.StatusRequestEntityTooLarge, fmt.Sprintf("请求正文超过 %d 字节上限", maxBytes))
			}
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || contentType != "application/json" {
				reject(http.StatusUnsupportedMediaType, "此接口仅接受 application/json 请求")
				return
			}
		}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
		}
	} else if isProxyRoute {
		maxPassthrough := proxyMaxBodyLimit()
		if maxPassthrough < 64*1024*1024 {
			maxPassthrough = 64 * 1024 * 1024
		}
		if r.ContentLength > maxPassthrough {
			rejectProxyBodyLimit(maxPassthrough)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = http.MaxBytesReader(w, r.Body, maxPassthrough)
		}
	}
	if g.host != "" && g.port != "" {
		r = r.WithContext(context.WithValue(r.Context(), serverListenAddrCtxKey, net.JoinHostPort(g.host, g.port)))
	}
	if g.nonLoopback {
		r = r.WithContext(context.WithValue(r.Context(), lanModeCtxKey, true))
	}
	g.next.ServeHTTP(protected, r)
	if !protected.wroteHeader {
		protected.WriteHeader(http.StatusOK)
	}
}

// authorizeAPIAuthToken enforces optional BABEL_AUTH_TOKEN on /api/* management
// routes using constant-time comparison across Authorization: Bearer and
// X-Babel-Auth-Token. When BABEL_AUTH_TOKEN is unset, trusted local/LAN access
// remains open as before.
func authorizeAPIAuthToken(r *http.Request) bool {
	expected := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN"))
	if expected == "" {
		return true
	}
	provided := ""
	if tok := strings.TrimSpace(r.Header.Get("X-Babel-Auth-Token")); tok != "" {
		provided = tok
	} else {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(auth) > len("Bearer ") && strings.EqualFold(auth[:len("Bearer ")], "Bearer ") {
			provided = strings.TrimSpace(auth[len("Bearer "):])
		}
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func localRequestAuthorityWithDefaultPort(authority, defaultPort string) (string, string, bool) {
	u, err := url.Parse("http://" + authority)
	if err != nil || u.User != nil || u.Host == "" || u.Host != authority || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	} else if strings.Contains(host, ":") {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", "", false
	}
	return host, strconv.Itoa(number), true
}

func localRequestAuthority(authority string) (string, string, bool) {
	return localRequestAuthorityWithDefaultPort(authority, "80")
}

func sameLocalOrigin(origin, requestHost, requestPort string, tls bool) bool {
	u, err := url.Parse(origin)
	wantScheme := "http"
	defaultPort := "80"
	if tls {
		wantScheme = "https"
		defaultPort = "443"
	}
	if err != nil || u.Scheme != wantScheme || u.User != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host, port, ok := localRequestAuthorityWithDefaultPort(u.Host, defaultPort)
	return ok && host == requestHost && port == requestPort
}

// isAllowedProxyCORSOrigin checks explicit opt-in origins configured via
// BABEL_PROXY_ALLOWED_ORIGINS (comma-separated). Wildcards ("*") and opaque
// "null" origins are always rejected so the local boundary stays explicit.
func isAllowedProxyCORSOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" || origin == "*" || strings.EqualFold(origin, "null") {
		return false
	}
	raw := strings.TrimSpace(os.Getenv("BABEL_PROXY_ALLOWED_ORIGINS"))
	if raw == "" {
		return false
	}
	for _, entry := range strings.Split(raw, ",") {
		candidate := strings.TrimSpace(entry)
		if candidate == "" || candidate == "*" || strings.EqualFold(candidate, "null") {
			continue
		}
		if strings.EqualFold(candidate, origin) {
			return true
		}
	}
	return false
}

func sanitizeCORSRequestHeaders(raw string) string {
	var safe []string
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		valid := true
		for i := 0; i < len(name); i++ {
			c := name[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
				valid = false
				break
			}
		}
		if valid {
			safe = append(safe, name)
		}
	}
	return strings.Join(safe, ", ")
}

// Set headers at the actual commit point so an upstream response cannot replace
// the local browser boundary with its own HTML policy, sniffing, or duplicate CORS headers.
type localResponseWriter struct {
	http.ResponseWriter
	page, wroteHeader, immutableAsset bool
	corsOrigin                        string
}

func headerContainsToken(values []string, token string) bool {
	for _, val := range values {
		for _, part := range strings.Split(val, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func (w *localResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !(w.immutableAsset && status == http.StatusOK && w.Header().Get("Cache-Control") != "") {
		w.Header().Set("Cache-Control", "no-store")
	}
	policy := localDataCSP
	if w.page {
		policy = localPageCSP
	}
	w.Header().Set("Content-Security-Policy", policy)
	if w.corsOrigin != "" {
		// Replace any upstream Access-Control-* headers so browsers never see
		// duplicate Access-Control-Allow-Origin values (which Fetch rejects).
		w.Header().Set("Access-Control-Allow-Origin", w.corsOrigin)
		w.Header().Del("Access-Control-Allow-Credentials")
		w.Header().Set("Access-Control-Expose-Headers", "X-Babel-Request-Id, X-Babel-Status, X-Babel-Compile-Ms, X-Babel-Request-Original-Tokens, X-Babel-Request-Sent-Tokens")
		if !headerContainsToken(w.Header().Values("Vary"), "Origin") {
			w.Header().Add("Vary", "Origin")
		}
	}
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *localResponseWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (w *localResponseWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *localResponseWriter) FlushError() error {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *localResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
