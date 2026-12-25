package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
)

const (
	maxUpstreamRoutesPerProfile = 64
	maxFallbacksPerRoute        = 16
	maxRouteIDRunes             = 64
	maxRouteNameRunes           = 128
	maxRoutePatternRunes        = 256
	maxRouteModelRewriteRunes   = 256
	maxPendingLogRouteMeta      = 4096
	maxFailedBodyDrainBytes     = 64 * 1024
)

type resolvedUpstreamCandidate struct {
	URL            string
	APIKey         string
	ModelRewrite   string
	TargetProtocol string // "" (same-protocol) | "openai" | "anthropic" | "gemini"
	Role           string // "primary" | "fallback"
}

// matchModelGlob matches model against pattern using case-insensitive '*' (zero or
// more runes) and '?' (any single rune) wildcards via a non-backtracking two-pointer
// scan (zero regex DoS, linear fast path, O(len(pattern)*len(model)) worst case).
func matchModelGlob(pattern, model string) bool {
	pat := []rune(strings.ToLower(strings.TrimSpace(pattern)))
	str := []rune(strings.ToLower(strings.TrimSpace(model)))
	if len(pat) == 0 {
		return false
	}
	pi, si := 0, 0
	starIdx := -1
	matchIdx := 0
	for si < len(str) {
		if pi < len(pat) && (pat[pi] == '?' || pat[pi] == str[si]) {
			pi++
			si++
		} else if pi < len(pat) && pat[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func isPrintableASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func sanitizeRouteLogName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	count := 0
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if count >= maxRouteNameRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// sanitizeRouteHeaderValue guarantees a strictly printable ASCII value (RFC 9110
// field-value) for HTTP response headers such as X-Babel-Upstream-Route.
func sanitizeRouteHeaderValue(raw string) string {
	clean := sanitizeRouteLogName(raw)
	if clean == "" {
		return ""
	}
	if isPrintableASCII(clean) {
		return clean
	}
	return url.PathEscape(clean)
}

// formatUpstreamRouteHeaderValue selects an RFC 9110 printable-ASCII identifier
// for X-Babel-Upstream-Route while ProxyLog.UpstreamRoute keeps full UTF-8 route.Name:
// pure printable-ASCII routeName is kept as-is; otherwise ASCII routeID is preferred,
// falling back to percent-encoded UTF-8.
func formatUpstreamRouteHeaderValue(routeName, routeID string) string {
	cleanName := sanitizeRouteLogName(routeName)
	if cleanName != "" && isPrintableASCII(cleanName) {
		return cleanName
	}
	cleanID := sanitizeRouteLogName(routeID)
	if cleanID != "" && isPrintableASCII(cleanID) {
		return cleanID
	}
	return sanitizeRouteHeaderValue(firstNonEmpty(cleanName, cleanID))
}

func normalizeRouteProtocol(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "openai", "anthropic", "gemini", "responses", "*":
		return p, nil
	default:
		return "", fmt.Errorf("无效的路由协议 %q（仅支持 openai / anthropic / gemini / responses / *）", raw)
	}
}

func normalizeRouteTestProtocol(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "openai", "anthropic", "gemini", "responses":
		return p, nil
	default:
		return "", fmt.Errorf("无效的测试协议 %q（仅支持 openai / anthropic / gemini / responses）", raw)
	}
}

func routeProtocolMatches(routeProto, reqProto string) bool {
	rp := strings.ToLower(strings.TrimSpace(routeProto))
	qp := strings.ToLower(strings.TrimSpace(reqProto))
	if rp == "*" {
		return true
	}
	if rp == qp {
		return true
	}
	if qp == "responses" && rp == "openai" {
		return true
	}
	return false
}

func validateRouteModelPattern(raw string) (string, error) {
	pat := strings.TrimSpace(raw)
	if pat == "" {
		return "", fmt.Errorf("模型匹配模式 model_pattern 不能为空")
	}
	if containsControlChars(pat) {
		return "", fmt.Errorf("模型匹配模式包含非法控制字符")
	}
	if len([]rune(pat)) > maxRoutePatternRunes {
		return "", fmt.Errorf("模型匹配模式长度不能超过 %d 字符", maxRoutePatternRunes)
	}
	return pat, nil
}

func normalizeGeminiModelRewrite(raw string) (string, error) {
	m := strings.TrimSpace(raw)
	if m == "" {
		return "", nil
	}
	m = strings.TrimPrefix(m, "models/")
	if m == "" || strings.Contains(m, "..") || strings.ContainsAny(m, "/\\:?#% \t\r\n") || containsControlChars(m) {
		return "", fmt.Errorf("Gemini 模型重写值 %q 非法（只能为单个模型名，不能包含路径分隔符或控制字符）", raw)
	}
	return m, nil
}

func validateRouteModelRewrite(raw, proto string) (string, error) {
	m := strings.TrimSpace(raw)
	if m == "" {
		return "", nil
	}
	if containsControlChars(m) {
		return "", fmt.Errorf("model_rewrite 包含非法控制字符")
	}
	if len([]rune(m)) > maxRouteModelRewriteRunes {
		return "", fmt.Errorf("model_rewrite 长度不能超过 %d 字符", maxRouteModelRewriteRunes)
	}
	if proto == "gemini" {
		if _, err := normalizeGeminiModelRewrite(m); err != nil {
			return "", err
		}
	}
	return m, nil
}

func upstreamTargetOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port, true
}

func sameUpstreamTargetOrigin(a, b string) bool {
	oa, okA := upstreamTargetOrigin(a)
	ob, okB := upstreamTargetOrigin(b)
	return okA && okB && oa == ob
}

func generateUpstreamRouteID(name string, used map[string]bool) string {
	var slug strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			slug.WriteRune(r)
			lastDash = false
		} else if (r == '-' || r == '_' || unicode.IsSpace(r)) && slug.Len() > 0 && !lastDash {
			slug.WriteByte('-')
			lastDash = true
		}
		if slug.Len() >= 32 {
			break
		}
	}
	base := strings.Trim(slug.String(), "-")
	if base == "" {
		var buf [4]byte
		_, _ = rand.Read(buf[:])
		base = "route-" + hex.EncodeToString(buf[:])
	}
	cand := base
	for i := 2; used[cand]; i++ {
		cand = fmt.Sprintf("%s-%d", base, i)
	}
	return cand
}

func buildSafeUpstreamRouteTarget(t UpstreamRouteTarget) SafeUpstreamRouteTarget {
	out := SafeUpstreamRouteTarget{
		URL:            sanitizeURLCredentialsForDisplay(strings.TrimSpace(t.URL)),
		ModelRewrite:   strings.TrimSpace(t.ModelRewrite),
		TargetProtocol: strings.ToLower(strings.TrimSpace(t.TargetProtocol)),
	}
	trimmedKey := strings.TrimSpace(t.APIKey)
	switch {
	case trimmedKey == "":
		out.APIKeyConfigured = false
		out.APIKeySource = "client_passthrough"
	case isEnvSecretRef(trimmedKey):
		out.APIKeyConfigured = true
		out.APIKeyMasked = maskKey(trimmedKey)
		out.APIKeySource = "env"
		out.APIKeyEnvRef = trimmedKey
	default:
		out.APIKeyConfigured = true
		out.APIKeyMasked = maskKey(trimmedKey)
		out.APIKeySource = "inline"
	}
	return out
}

func buildSafeUpstreamRoutes(routes []UpstreamRoute) []SafeUpstreamRoute {
	out := make([]SafeUpstreamRoute, 0, len(routes))
	for _, r := range routes {
		sr := SafeUpstreamRoute{
			ID:           r.ID,
			Name:         r.Name,
			Protocol:     r.Protocol,
			ModelPattern: r.ModelPattern,
			Primary:      buildSafeUpstreamRouteTarget(r.Primary),
			Enabled:      r.Enabled,
		}
		if len(r.Fallbacks) > 0 {
			sr.Fallbacks = make([]SafeUpstreamRouteTarget, len(r.Fallbacks))
			for j, fb := range r.Fallbacks {
				sr.Fallbacks[j] = buildSafeUpstreamRouteTarget(fb)
			}
		}
		out = append(out, sr)
	}
	return out
}

func routeCandidateAuthMode(apiKey string) string {
	trimmed := strings.TrimSpace(apiKey)
	if trimmed == "" {
		return "client_passthrough"
	}
	if isEnvSecretRef(trimmed) {
		return "route_env"
	}
	return "route_inline"
}

func validateRouteTargetAPIKeyValue(raw string, rejectEnvRef bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if isEnvSecretRef(trimmed) {
		if rejectEnvRef {
			return "", fmt.Errorf("工作区配置文件（babel.config.json）禁止通过 HTTP 接口配置 env: 环境变量引用；请使用 ~/.babel_config.json 或设置 BABEL_ALLOW_WORKSPACE_ENV_REFS=1")
		}
		varName := strings.TrimPrefix(trimmed, "env:")
		if !envSecretRefPattern.MatchString(varName) {
			return "", fmt.Errorf("无效的环境变量密钥引用 %q（格式应为 env:VAR_NAME）", trimmed)
		}
	}
	return trimmed, nil
}

func mergeUpstreamRouteTargetInput(
	oldTarget UpstreamRouteTarget,
	hasOld bool,
	in UpstreamRouteTargetInput,
	proto string,
	workspaceConfig bool,
) (UpstreamRouteTarget, error) {
	rawURL := strings.TrimSpace(in.URL)
	if rawURL == "" {
		return UpstreamRouteTarget{}, fmt.Errorf("路由目标 URL 不能为空")
	}
	if hasOld && strings.TrimSpace(oldTarget.URL) != "" && rawURL == sanitizeURLCredentialsForDisplay(oldTarget.URL) {
		rawURL = strings.TrimSpace(oldTarget.URL)
	}
	if err := validateOutboundURL(rawURL); err != nil {
		return UpstreamRouteTarget{}, fmt.Errorf("路由目标地址无效: %v", err)
	}
	targetProto, err := normalizeRouteTargetProtocol(in.TargetProtocol)
	if err != nil {
		return UpstreamRouteTarget{}, err
	}
	effProto := effectiveCandidateProtocol(proto, targetProto)
	modelRewrite, err := validateRouteModelRewrite(in.ModelRewrite, effProto)
	if err != nil {
		return UpstreamRouteTarget{}, err
	}

	oldKey := strings.TrimSpace(oldTarget.APIKey)
	inKey := strings.TrimSpace(in.APIKey)
	finalKey := ""

	switch {
	case in.ClearAPIKey:
		finalKey = ""
	case inKey != "":
		if isEnvSecretRef(inKey) {
			// Mirror applyHTTPConfigSaveCredentials: over HTTP (POST /api/config &
			// POST /api/routes/test), never allow creating, modifying, or moving an
			// env:VAR ref to a different URL origin. Only allow keeping an unchanged
			// CLI-saved env:VAR on the exact same origin outside workspace configs.
			if workspaceConfig {
				return UpstreamRouteTarget{}, fmt.Errorf("工作区配置文件（babel.config.json）禁止通过 HTTP 接口配置或保留 env: 环境变量引用；请使用 ~/.babel_config.json 并通过本机 CLI（babel route add --api-key env:VAR）配置，或设置 BABEL_ALLOW_WORKSPACE_ENV_REFS=1")
			}
			if !hasOld || oldKey != inKey || !sameUpstreamTargetOrigin(oldTarget.URL, rawURL) {
				return UpstreamRouteTarget{}, fmt.Errorf("HTTP 接口不允许新增、修改或跨源迁移 env: 环境变量引用；请通过本机 CLI（babel route add --api-key env:VAR）配置，或直接填写显式 API Key")
			}
			validatedKey, keyErr := validateRouteTargetAPIKeyValue(inKey, false)
			if keyErr != nil {
				return UpstreamRouteTarget{}, keyErr
			}
			finalKey = validatedKey
		} else if explicitAPIKey(inKey) {
			finalKey = inKey
		} else {
			// Masked placeholder echoed back from UI (e.g. "sk-ant***").
			if !hasOld || oldKey == "" {
				return UpstreamRouteTarget{}, fmt.Errorf("路由目标 API Key 不能为脱敏占位值，请填写完整密钥或留空以透传客户端鉴权")
			}
			if !sameUpstreamTargetOrigin(oldTarget.URL, rawURL) {
				return UpstreamRouteTarget{}, fmt.Errorf("更换路由目标的协议、主机或端口时，必须显式填写新的 API Key 或清除密钥；不会向新地址发送已保存的密钥")
			}
			if workspaceConfig && isEnvSecretRef(oldKey) {
				return UpstreamRouteTarget{}, fmt.Errorf("工作区配置文件（babel.config.json）禁止保留 env: 环境变量引用")
			}
			finalKey = oldKey
		}
	default:
		// Incoming api_key is empty and clear_api_key is false.
		if hasOld && oldKey != "" {
			sameOrigin := sameUpstreamTargetOrigin(oldTarget.URL, rawURL)
			if in.KeepExistingAPIKey {
				if !sameOrigin {
					return UpstreamRouteTarget{}, fmt.Errorf("更换路由目标的协议、主机或端口时，必须显式填写新的 API Key 或清除密钥；不会向新地址发送已保存的密钥")
				}
				if workspaceConfig && isEnvSecretRef(oldKey) {
					return UpstreamRouteTarget{}, fmt.Errorf("工作区配置文件（babel.config.json）禁止保留 env: 环境变量引用")
				}
				finalKey = oldKey
			} else if sameOrigin && strings.EqualFold(sanitizeURLCredentialsForDisplay(oldTarget.URL), sanitizeURLCredentialsForDisplay(rawURL)) {
				if !workspaceConfig || !isEnvSecretRef(oldKey) {
					finalKey = oldKey
				}
			}
		}
	}

	return UpstreamRouteTarget{
		URL:            rawURL,
		APIKey:         finalKey,
		ModelRewrite:   modelRewrite,
		TargetProtocol: targetProto,
	}, nil
}

func matchExistingFallbackTarget(oldFallbacks []UpstreamRouteTarget, idx int, in UpstreamRouteTargetInput, consumed []bool) (UpstreamRouteTarget, bool) {
	if len(oldFallbacks) == 0 {
		return UpstreamRouteTarget{}, false
	}
	inURLNorm := sanitizeURLCredentialsForDisplay(strings.TrimSpace(in.URL))
	// 1. Exact sanitized URL match at same index first.
	if idx >= 0 && idx < len(oldFallbacks) && !consumed[idx] {
		if strings.EqualFold(sanitizeURLCredentialsForDisplay(oldFallbacks[idx].URL), inURLNorm) {
			consumed[idx] = true
			return oldFallbacks[idx], true
		}
	}
	// 2. Exact sanitized URL match anywhere in existing fallbacks (handles reordering).
	for j, oldFB := range oldFallbacks {
		if consumed[j] {
			continue
		}
		if strings.EqualFold(sanitizeURLCredentialsForDisplay(oldFB.URL), inURLNorm) {
			consumed[j] = true
			return oldFB, true
		}
	}
	// 3. Same index fallback when caller explicitly asked to preserve key, sent masked key,
	//    or echoed an existing env:VAR (same-origin path edits preserve key; cross-origin
	//    edits are rejected by mergeUpstreamRouteTargetInput).
	if idx >= 0 && idx < len(oldFallbacks) && !consumed[idx] {
		inKey := strings.TrimSpace(in.APIKey)
		if in.KeepExistingAPIKey || (inKey != "" && (!explicitAPIKey(inKey) || isEnvSecretRef(inKey))) {
			consumed[idx] = true
			return oldFallbacks[idx], true
		}
	}
	return UpstreamRouteTarget{}, false
}

// mergeUpstreamRoutesHTTPInput validates and merges upstream_routes submitted over
// HTTP APIs (POST /api/config and POST /api/routes/test), enforcing the HTTP
// credential boundary so env:VAR refs can never be created, altered, or moved
// cross-origin via HTTP.
func mergeUpstreamRoutesHTTPInput(existing []UpstreamRoute, inputs []UpstreamRouteInput, workspaceConfig bool) ([]UpstreamRoute, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if len(inputs) > maxUpstreamRoutesPerProfile {
		return nil, fmt.Errorf("单个配置方案最多支持 %d 条上游路由规则", maxUpstreamRoutesPerProfile)
	}
	existingByID := make(map[string]UpstreamRoute, len(existing))
	for _, r := range existing {
		if id := strings.TrimSpace(r.ID); id != "" {
			existingByID[id] = r
		}
	}
	usedIDs := make(map[string]bool, len(inputs))
	out := make([]UpstreamRoute, 0, len(inputs))
	for i, in := range inputs {
		proto, err := normalizeRouteProtocol(in.Protocol)
		if err != nil {
			return nil, fmt.Errorf("第 %d 条路由配置无效: %v", i+1, err)
		}
		pattern, err := validateRouteModelPattern(in.ModelPattern)
		if err != nil {
			return nil, fmt.Errorf("第 %d 条路由配置无效: %v", i+1, err)
		}
		id := strings.TrimSpace(in.ID)
		name := strings.TrimSpace(in.Name)
		if id != "" {
			if containsControlChars(id) || len([]rune(id)) > maxRouteIDRunes {
				return nil, fmt.Errorf("第 %d 条路由 ID 非法或超长（上限 %d 字符）", i+1, maxRouteIDRunes)
			}
			if usedIDs[id] {
				return nil, fmt.Errorf("存在重复的上游路由 ID: %q", id)
			}
		} else {
			id = generateUpstreamRouteID(name, usedIDs)
		}
		usedIDs[id] = true

		if name == "" {
			name = id
		}
		if containsControlChars(name) || len([]rune(name)) > maxRouteNameRunes {
			return nil, fmt.Errorf("路由 [%s] 名称非法或超长（上限 %d 字符）", id, maxRouteNameRunes)
		}

		oldRoute, hasOld := existingByID[id]
		primary, err := mergeUpstreamRouteTargetInput(oldRoute.Primary, hasOld, in.Primary, proto, workspaceConfig)
		if err != nil {
			return nil, fmt.Errorf("路由 [%s] 主目标无效: %v", name, err)
		}

		if len(in.Fallbacks) > maxFallbacksPerRoute {
			return nil, fmt.Errorf("路由 [%s] 最多配置 %d 个备用上游目标", name, maxFallbacksPerRoute)
		}
		var fallbacks []UpstreamRouteTarget
		if len(in.Fallbacks) > 0 {
			fallbacks = make([]UpstreamRouteTarget, 0, len(in.Fallbacks))
			consumed := make([]bool, len(oldRoute.Fallbacks))
			for j, inFB := range in.Fallbacks {
				oldFB, hasOldFB := matchExistingFallbackTarget(oldRoute.Fallbacks, j, inFB, consumed)
				mergedFB, fbErr := mergeUpstreamRouteTargetInput(oldFB, hasOldFB, inFB, proto, workspaceConfig)
				if fbErr != nil {
					return nil, fmt.Errorf("路由 [%s] 第 %d 个备用目标无效: %v", name, j+1, fbErr)
				}
				fallbacks = append(fallbacks, mergedFB)
			}
		}

		out = append(out, UpstreamRoute{
			ID:           id,
			Name:         name,
			Protocol:     proto,
			ModelPattern: pattern,
			Primary:      primary,
			Fallbacks:    fallbacks,
			Enabled:      in.Enabled,
		})
	}
	return out, nil
}

func resolveLegacyUpstreamBase(protocol string, p Profile) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "openai", "responses":
		if u := strings.TrimSpace(p.UpstreamOpenAI); u != "" {
			return u
		}
	case "anthropic":
		if u := strings.TrimSpace(p.UpstreamAnthropic); u != "" {
			return u
		}
	case "gemini":
		if u := strings.TrimSpace(p.UpstreamGemini); u != "" {
			return u
		}
	}
	return strings.TrimSpace(p.UpstreamURL)
}

func resolveUpstreamCandidatesDetailed(r *http.Request, protocol, model string, p Profile) (candidates []resolvedUpstreamCandidate, routeID, routeName string, matchedNamedRoute bool) {
	// Priority 0: internal test-proxy probe capture override.
	if r != nil {
		if cap := proxyProbeCaptureFromContext(r.Context()); cap != nil && strings.TrimSpace(cap.upstreamURL) != "" {
			return []resolvedUpstreamCandidate{{
				URL:  strings.TrimSpace(cap.upstreamURL),
				Role: "primary",
			}}, "", "probe_override", false
		}
	}
	// Priority 1: explicit X-Upstream-BaseURL header (guarded by LAN override policy).
	if r != nil {
		if hdr := strings.TrimSpace(r.Header.Get("X-Upstream-BaseURL")); hdr != "" && rejectDisallowedLANUpstreamHeader(r) == nil {
			return []resolvedUpstreamCandidate{{
				URL:  hdr,
				Role: "primary",
			}}, "", "header_override", false
		}
	}
	// Priority 2: first enabled UpstreamRoute whose protocol & model_pattern match.
	for _, route := range p.UpstreamRoutes {
		if !route.Enabled {
			continue
		}
		if !routeProtocolMatches(route.Protocol, protocol) {
			continue
		}
		if !matchModelGlob(route.ModelPattern, model) {
			continue
		}
		primaryURL := strings.TrimSpace(route.Primary.URL)
		if primaryURL == "" {
			continue
		}
		cands := make([]resolvedUpstreamCandidate, 0, 1+len(route.Fallbacks))
		cands = append(cands, resolvedUpstreamCandidate{
			URL:            primaryURL,
			APIKey:         strings.TrimSpace(route.Primary.APIKey),
			ModelRewrite:   strings.TrimSpace(route.Primary.ModelRewrite),
			TargetProtocol: strings.ToLower(strings.TrimSpace(route.Primary.TargetProtocol)),
			Role:           "primary",
		})
		for _, fb := range route.Fallbacks {
			fbURL := strings.TrimSpace(fb.URL)
			if fbURL == "" {
				continue
			}
			cands = append(cands, resolvedUpstreamCandidate{
				URL:            fbURL,
				APIKey:         strings.TrimSpace(fb.APIKey),
				ModelRewrite:   strings.TrimSpace(fb.ModelRewrite),
				TargetProtocol: strings.ToLower(strings.TrimSpace(fb.TargetProtocol)),
				Role:           "fallback",
			})
		}
		rName := firstNonEmpty(strings.TrimSpace(route.Name), strings.TrimSpace(route.ID))
		return cands, strings.TrimSpace(route.ID), rName, true
	}
	// Priority 3: legacy protocol/shared default upstream.
	if base := resolveLegacyUpstreamBase(protocol, p); base != "" {
		return []resolvedUpstreamCandidate{{
			URL:  base,
			Role: "primary",
		}}, "", "default", false
	}
	return nil, "", "default", false
}

// resolveUpstreamCandidates resolves the ordered primary+fallback upstream candidate
// chain for a proxy request according to Priority 1 (X-Upstream-BaseURL) >
// Priority 2 (first matching enabled UpstreamRoute) > Priority 3 (legacy profile upstream).
func resolveUpstreamCandidates(r *http.Request, protocol, model string, p Profile) (candidates []resolvedUpstreamCandidate, routeName string) {
	cands, _, rName, _ := resolveUpstreamCandidatesDetailed(r, protocol, model, p)
	return cands, rName
}

func missingUpstreamMessageForProtocol(proto, profName string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "anthropic":
		return missingAnthropicUpstreamMessage(profName)
	case "gemini":
		return fmt.Sprintf("Babel 透明代理未配置 Gemini 上游（upstream_gemini / upstream_url），不知道把请求转发到哪里。修复：在 Web「设置」页填写「Gemini 上游」（官方为 https://generativelanguage.googleapis.com），或运行 babel -profile %s -upstream-gemini https://generativelanguage.googleapis.com -save-config 后重启；也可用 babel wrap -- gemini 自动配置。也可在请求头携带 X-Upstream-BaseURL。%s",
			firstNonEmpty(strings.TrimSpace(profName), "default"), proxyQuickstartDocHint)
	default:
		return missingOpenAIUpstreamMessage(profName)
	}
}

func rewriteGeminiModelPath(reqPath, modelRewrite string) (string, error) {
	cleanModel, err := normalizeGeminiModelRewrite(modelRewrite)
	if err != nil || cleanModel == "" {
		return reqPath, err
	}
	const prefix = "/v1beta/models/"
	if !strings.HasPrefix(reqPath, prefix) {
		return reqPath, nil
	}
	rest := strings.TrimPrefix(reqPath, prefix)
	if colon := strings.IndexByte(rest, ':'); colon > 0 {
		return prefix + url.PathEscape(cleanModel) + rest[colon:], nil
	}
	if slash := strings.IndexByte(rest, '/'); slash > 0 {
		return prefix + url.PathEscape(cleanModel) + rest[slash:], nil
	}
	return prefix + url.PathEscape(cleanModel), nil
}

func buildCandidateTargetURL(r *http.Request, routeProto string, cand resolvedUpstreamCandidate) (string, error) {
	base := strings.TrimSpace(cand.URL)
	if base == "" {
		return "", fmt.Errorf("上游地址为空")
	}
	rawQuery := ""
	reqPath := ""
	if r != nil && r.URL != nil {
		rawQuery = r.URL.RawQuery
		reqPath = r.URL.Path
	}
	switch strings.ToLower(strings.TrimSpace(routeProto)) {
	case "openai":
		return mergeRequestQuery(buildOpenAICompletionsURL(base), stripAuthRawQuery(rawQuery)), nil
	case "responses":
		return mergeRequestQuery(buildOpenAIResponsesURL(base), stripAuthRawQuery(rawQuery)), nil
	case "anthropic":
		return mergeRequestQuery(buildAnthropicMessagesURL(base), stripAuthRawQuery(rawQuery)), nil
	case "gemini":
		effPath := reqPath
		if strings.TrimSpace(cand.ModelRewrite) != "" {
			rewrittenPath, err := rewriteGeminiModelPath(reqPath, cand.ModelRewrite)
			if err != nil {
				return "", err
			}
			effPath = rewrittenPath
		}
		effQuery := rawQuery
		if strings.TrimSpace(cand.APIKey) != "" {
			// When a route supplies its own Gemini key, never leak the caller's ?key= query param.
			effQuery = stripAuthRawQuery(rawQuery)
		}
		return buildGeminiProxyURL(base, effPath, effQuery)
	default:
		return "", fmt.Errorf("不支持的路由协议: %s", routeProto)
	}
}

func rewriteJSONBodyModel(baseBody []byte, newModel string) ([]byte, error) {
	payload, err := decodeProxyPayload(baseBody)
	if err != nil {
		return nil, err
	}
	payload["model"] = newModel
	return marshalProxyPayload(payload)
}

// applyCandidateAuthHeaders injects a candidate's own APIKey into ONLY the
// protocol-appropriate upstream auth header (stripping caller auth headers so
// primary credentials are never leaked to a different fallback provider).
// When apiKey is empty, caller auth headers are preserved unchanged.
// This NEVER borrows the Role-2 compiler key.
func applyCandidateAuthHeaders(h http.Header, routeProto, apiKey string) error {
	trimmed := strings.TrimSpace(apiKey)
	if trimmed == "" {
		return nil
	}
	resolved, err := resolveAPIKeyValue(trimmed)
	if err != nil {
		return err
	}
	h.Del("Authorization")
	h.Del("Api-Key")
	h.Del("X-Api-Key")
	h.Del("X-Goog-Api-Key")
	switch strings.ToLower(strings.TrimSpace(routeProto)) {
	case "anthropic":
		h.Set("x-api-key", resolved)
	case "gemini":
		h.Set("x-goog-api-key", resolved)
	default:
		h.Set("Authorization", "Bearer "+resolved)
	}
	return nil
}

func isRetryableUpstreamStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, // 429
		http.StatusBadGateway,         // 502
		http.StatusServiceUnavailable, // 503
		529:                           // Anthropic Overloaded
		return true
	default:
		return false
	}
}

func drainAndCloseResponseBody(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxFailedBodyDrainBytes))
	_ = resp.Body.Close()
}

// preValidateUpstreamCandidates verifies BEFORE compilation that at least one
// candidate is syntactically valid, passes outbound SSRF checks, and is not a
// self-loop. Single-candidate configs preserve exact 400 / 508 pre-flight errors.
func preValidateUpstreamCandidates(r *http.Request, routeProto string, candidates []resolvedUpstreamCandidate, profName string) (int, string, bool) {
	return preValidateUpstreamCandidatesWithContext(r, routeProto, "", false, candidates, profName)
}

func preValidateUpstreamCandidatesWithContext(r *http.Request, routeProto, model string, isStream bool, candidates []resolvedUpstreamCandidate, profName string) (int, string, bool) {
	if len(candidates) == 0 {
		return http.StatusBadRequest, missingUpstreamMessageForProtocol(routeProto, profName), false
	}
	var (
		firstInvalidErr error
		sawSelfLoop     bool
	)
	for _, cand := range candidates {
		var (
			targetURL string
			err       error
		)
		if isCrossProtocolCandidate(routeProto, cand) {
			tp := effectiveCandidateProtocol(routeProto, cand.TargetProtocol)
			effModel := model
			if tp == "gemini" && strings.TrimSpace(effModel) == "" && strings.TrimSpace(cand.ModelRewrite) == "" {
				// Model may be absent in oversize/direct pre-flight; validate base URL syntax & SSRF.
				effModel = "model"
			}
			targetURL, err = buildTranslatedCandidateURL(r, tp, effModel, isStream, cand)
		} else {
			targetURL, err = buildCandidateTargetURL(r, routeProto, cand)
		}
		if err != nil {
			if firstInvalidErr == nil {
				firstInvalidErr = err
			}
			continue
		}
		if err := validateOutboundURL(targetURL); err != nil {
			if firstInvalidErr == nil {
				firstInvalidErr = fmt.Errorf("上游地址无效: %v", err)
			}
			continue
		}
		if isProxySelfTarget(r, targetURL) {
			sawSelfLoop = true
			continue
		}
		return 0, "", true
	}
	if sawSelfLoop && firstInvalidErr == nil {
		return http.StatusLoopDetected, "代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发", false
	}
	if firstInvalidErr != nil {
		return http.StatusBadRequest, firstInvalidErr.Error(), false
	}
	return http.StatusLoopDetected, "代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发", false
}

// executeStructuredCandidates executes ordered primary+fallback candidates with
// strict pre-first-byte failover. It NEVER retries after returning a response to
// the caller (before headers/bytes are written to w), preserves zero-overhead
// same-protocol forwarding when TargetProtocol is empty or matches routeProto,
// and performs on-the-fly cross-protocol translation when TargetProtocol differs.
func executeStructuredCandidates(
	r *http.Request,
	adapter proxyProtocolAdapter,
	routeProto string,
	upstreamModel string,
	candidates []resolvedUpstreamCandidate,
	baseBody []byte,
	baseBodyHolder *pooledBodyHolder,
	isStream bool,
) (resp *http.Response, failovers int, winningTargetProto string, winningModel string, finalErr error, errHTTPStatus int) {
	client := newProxyForwardHTTPClient()
	errHTTPStatus = http.StatusBadGateway
	allTranslationValidationErrs := true

	for idx, cand := range candidates {
		hasMore := idx < len(candidates)-1
		crossProto := isCrossProtocolCandidate(routeProto, cand)

		var (
			targetURL     string
			targetProto   string
			effModel      string
			reqBody       io.ReadCloser
			contentLength int64
			getBody       func() (io.ReadCloser, error)
			err           error
		)
		if crossProto {
			var translatedBody []byte
			targetURL, translatedBody, targetProto, effModel, err = translateRequestForCandidate(r, routeProto, cand, baseBody, upstreamModel, isStream)
			if err != nil {
				var ufErr *protocol.UnsupportedFeatureError
				if errors.As(err, &ufErr) {
					finalErr = ufErr
					errHTTPStatus = http.StatusBadRequest
				} else {
					finalErr = fmt.Errorf("跨协议请求转换失败: %v", err)
					if allTranslationValidationErrs {
						errHTTPStatus = http.StatusBadRequest
					} else {
						errHTTPStatus = http.StatusBadGateway
					}
				}
				if hasMore {
					failovers++
					continue
				}
				return nil, failovers, "", "", finalErr, errHTTPStatus
			}
			allTranslationValidationErrs = false
			bodyCopy := translatedBody
			reqBody = io.NopCloser(bytes.NewReader(bodyCopy))
			contentLength = int64(len(bodyCopy))
			getBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bodyCopy)), nil
			}
		} else {
			allTranslationValidationErrs = false
			targetURL, err = buildCandidateTargetURL(r, routeProto, cand)
			if err != nil {
				finalErr = fmt.Errorf("上游地址无效: %v", err)
				errHTTPStatus = http.StatusBadGateway
				if len(candidates) == 1 {
					errHTTPStatus = http.StatusBadRequest
				}
				if hasMore {
					failovers++
					continue
				}
				return nil, failovers, "", "", finalErr, errHTTPStatus
			}
		}

		if err := validateOutboundURL(targetURL); err != nil {
			if reqBody != nil {
				_ = reqBody.Close()
			}
			finalErr = fmt.Errorf("上游地址无效: %v", err)
			errHTTPStatus = http.StatusBadGateway
			if len(candidates) == 1 {
				errHTTPStatus = http.StatusBadRequest
			}
			if hasMore {
				failovers++
				continue
			}
			return nil, failovers, "", "", finalErr, errHTTPStatus
		}
		if isProxySelfTarget(r, targetURL) {
			if reqBody != nil {
				_ = reqBody.Close()
			}
			finalErr = fmt.Errorf("代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发")
			errHTTPStatus = http.StatusLoopDetected
			if hasMore {
				failovers++
				continue
			}
			return nil, failovers, "", "", finalErr, errHTTPStatus
		}

		if !crossProto {
			if rwModel := strings.TrimSpace(cand.ModelRewrite); rwModel != "" && routeProto != "gemini" {
				rewritten, rwErr := rewriteJSONBodyModel(baseBody, rwModel)
				if rwErr != nil {
					finalErr = fmt.Errorf("模型重写失败: %v", rwErr)
					errHTTPStatus = http.StatusBadGateway
					if hasMore {
						failovers++
						continue
					}
					return nil, failovers, "", "", finalErr, errHTTPStatus
				}
				bodyCopy := rewritten
				reqBody = io.NopCloser(bytes.NewReader(bodyCopy))
				contentLength = int64(len(bodyCopy))
				getBody = func() (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(bodyCopy)), nil
				}
			} else if baseBodyHolder != nil {
				rBody, bErr := baseBodyHolder.NewReader()
				if bErr != nil {
					return nil, failovers, "", "", bErr, http.StatusInternalServerError
				}
				reqBody = rBody
				contentLength = int64(len(baseBody))
				getBody = baseBodyHolder.NewReader
			} else {
				reqBody = io.NopCloser(bytes.NewReader(baseBody))
				contentLength = int64(len(baseBody))
				getBody = func() (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(baseBody)), nil
				}
			}
		}

		proxyReq, reqErr := http.NewRequestWithContext(proxyForwardContext(r), http.MethodPost, targetURL, reqBody)
		if reqErr != nil {
			_ = reqBody.Close()
			finalErr = reqErr
			errHTTPStatus = http.StatusInternalServerError
			if hasMore {
				failovers++
				continue
			}
			return nil, failovers, "", "", finalErr, errHTTPStatus
		}
		proxyReq.ContentLength = contentLength
		proxyReq.GetBody = getBody
		if crossProto {
			if err := prepareCrossProtocolRequestHeaders(proxyReq.Header, r.Header, r, routeProto, targetProto, cand.APIKey); err != nil {
				_ = reqBody.Close()
				finalErr = fmt.Errorf("上游路由凭据解析失败: %v", err)
				errHTTPStatus = http.StatusBadGateway
				if hasMore {
					failovers++
					continue
				}
				return nil, failovers, "", "", finalErr, errHTTPStatus
			}
		} else {
			adapter.prepareHeaders(proxyReq.Header, r.Header)
			configureProxyUpstreamAcceptEncoding(proxyReq.Header, r.Header, isStream)
			if err := applyCandidateAuthHeaders(proxyReq.Header, routeProto, cand.APIKey); err != nil {
				_ = reqBody.Close()
				finalErr = fmt.Errorf("上游路由凭据解析失败: %v", err)
				errHTTPStatus = http.StatusBadGateway
				if hasMore {
					failovers++
					continue
				}
				return nil, failovers, "", "", finalErr, errHTTPStatus
			}
		}

		upResp, doErr := client.Do(proxyReq)
		if doErr != nil {
			if r.Context().Err() != nil {
				return nil, failovers, "", "", doErr, 0
			}
			finalErr = doErr
			errHTTPStatus = http.StatusBadGateway
			if hasMore {
				failovers++
				continue
			}
			return nil, failovers, "", "", finalErr, errHTTPStatus
		}
		if isRetryableUpstreamStatus(upResp.StatusCode) && hasMore && r.Context().Err() == nil {
			drainAndCloseResponseBody(upResp)
			failovers++
			continue
		}
		if crossProto {
			return upResp, failovers, targetProto, effModel, nil, upResp.StatusCode
		}
		winModel := strings.TrimSpace(cand.ModelRewrite)
		if winModel == "" {
			winModel = strings.TrimSpace(upstreamModel)
		}
		return upResp, failovers, "", winModel, nil, upResp.StatusCode
	}
	return nil, failovers, "", "", fmt.Errorf("无可用上游目标"), http.StatusBadGateway
}

// peekJSONModelPrefix scans a JSON object prefix at depth 1 for a top-level
// `"model": "..."` string value without requiring the entire JSON body.
func peekJSONModelPrefix(data []byte) string {
	i := 0
	n := len(data)
	skipWS := func() {
		for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
	}
	scanString := func() (int, int, bool) {
		if i >= n || data[i] != '"' {
			return 0, 0, false
		}
		start := i
		i++
		escaped := false
		for i < n {
			b := data[i]
			if escaped {
				escaped = false
				i++
				continue
			}
			if b == '\\' {
				escaped = true
				i++
				continue
			}
			if b == '"' {
				i++
				return start, i, true
			}
			i++
		}
		return 0, 0, false
	}
	skipWS()
	if i >= n || data[i] != '{' {
		return ""
	}
	depth := 0
	expectKey := false
	for i < n {
		c := data[i]
		switch c {
		case '"':
			s, e, ok := scanString()
			if !ok {
				return ""
			}
			if depth == 1 && expectKey {
				expectKey = false
				rawKey := data[s+1 : e-1]
				skipWS()
				if i < n && data[i] == ':' {
					i++
					if bytes.Equal(rawKey, []byte("model")) {
						skipWS()
						if vs, ve, vok := scanString(); vok {
							var decoded string
							if json.Unmarshal(data[vs:ve], &decoded) == nil {
								return strings.TrimSpace(decoded)
							}
						}
						return ""
					}
				}
			}
		case '{', '[':
			depth++
			expectKey = c == '{' && depth == 1
			i++
		case '}', ']':
			depth--
			expectKey = false
			i++
			if depth <= 0 {
				return ""
			}
		case ',':
			if depth == 1 {
				expectKey = true
			}
			i++
		default:
			i++
		}
	}
	return ""
}

type countingStreamReader struct {
	r           io.Reader
	readStarted atomic.Bool
	n           atomic.Int64
	mu          sync.Mutex
	detached    bool
}

func (c *countingStreamReader) Read(p []byte) (int, error) {
	c.mu.Lock()
	if c.detached {
		c.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	c.readStarted.Store(true)
	r := c.r
	c.mu.Unlock()

	n, err := r.Read(p)
	if n > 0 {
		c.n.Add(int64(n))
	}
	return n, err
}

// detachIfUnread atomically checks whether any Read has started and, if not,
// detaches the underlying reader so a lingering http.Transport writeLoop can
// never race on streamBody after failover hands it to the next candidate.
func (c *countingStreamReader) detachIfUnread() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readStarted.Load() {
		return false
	}
	c.detached = true
	return true
}

// streamPassthroughCandidates forwards a direct passthrough request (bypass or
// oversize) across resolved upstream candidates with pre-first-byte failover.
// When replayBody is non-nil (bounded bypass request), full body replay and
// per-candidate model_rewrite are supported; for unbuffered oversize streams,
// failover is attempted only while zero request bytes have been consumed.
func streamPassthroughCandidates(
	w http.ResponseWriter,
	r *http.Request,
	adapter proxyProtocolAdapter,
	routeProto string,
	candidates []resolvedUpstreamCandidate,
	routeHeaderName string,
	babelStatus string,
	replayBody []byte,
	streamBody io.Reader,
	preReadPrefix []byte,
	contentLength int64,
	extraHeaders func(http.Header),
) (upstreamStatus int, clientOversizeLimit int64, failovers int) {
	isStream := isStreamingProxyRequest(r)
	if !isStream && isJSONProxyRequest(r) {
		if len(replayBody) > 0 {
			isStream = isJSONStreamPrefix(replayBody)
		} else if len(preReadPrefix) > 0 {
			isStream = isJSONStreamPrefix(preReadPrefix)
		}
	}

	client := newProxyForwardHTTPClient()
	var (
		resp          *http.Response
		lastErr       error
		lastErrStatus = http.StatusBadGateway
	)

	for idx, cand := range candidates {
		hasMore := idx < len(candidates)-1
		if isCrossProtocolCandidate(routeProto, cand) {
			lastErr = fmt.Errorf("跨协议路由目标 (%s -> %s) 不支持 X-Babel-Bypass / 超大请求体直通，请关闭旁路或配置同协议目标", routeProto, cand.TargetProtocol)
			lastErrStatus = http.StatusBadRequest
			if hasMore {
				failovers++
				continue
			}
			break
		}
		targetURL, err := buildCandidateTargetURL(r, routeProto, cand)
		if err != nil {
			lastErr = fmt.Errorf("上游地址无效: %v", err)
			lastErrStatus = http.StatusBadGateway
			if len(candidates) == 1 {
				lastErrStatus = http.StatusBadRequest
			}
			if hasMore {
				failovers++
				continue
			}
			break
		}
		if err := validateOutboundURL(targetURL); err != nil {
			lastErr = fmt.Errorf("上游地址无效: %v", err)
			lastErrStatus = http.StatusBadGateway
			if len(candidates) == 1 {
				lastErrStatus = http.StatusBadRequest
			}
			if hasMore {
				failovers++
				continue
			}
			break
		}
		if isProxySelfTarget(r, targetURL) {
			lastErr = fmt.Errorf("代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发")
			lastErrStatus = http.StatusLoopDetected
			if hasMore {
				failovers++
				continue
			}
			break
		}

		var (
			reqBody       io.Reader
			reqCL         int64
			getBody       func() (io.ReadCloser, error)
			streamCounter *countingStreamReader
		)
		if replayBody != nil {
			candBody := replayBody
			if rwModel := strings.TrimSpace(cand.ModelRewrite); rwModel != "" && routeProto != "gemini" {
				if rewritten, rwErr := rewriteJSONBodyModel(replayBody, rwModel); rwErr == nil {
					candBody = rewritten
				}
			}
			bodyCopy := candBody
			reqBody = bytes.NewReader(bodyCopy)
			reqCL = int64(len(bodyCopy))
			getBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bodyCopy)), nil
			}
		} else {
			if isBodylessPassthroughRequest(r, streamBody, contentLength) {
				reqBody = nil
				reqCL = 0
			} else {
				streamCounter = &countingStreamReader{r: streamBody}
				reqBody = streamCounter
				reqCL = contentLength
			}
		}

		proxyReq, reqErr := http.NewRequestWithContext(proxyForwardContext(r), r.Method, targetURL, reqBody)
		if reqErr != nil {
			lastErr = reqErr
			lastErrStatus = http.StatusInternalServerError
			if hasMore && (replayBody != nil || streamCounter == nil || streamCounter.detachIfUnread()) {
				failovers++
				continue
			}
			break
		}
		if reqBody != nil && reqCL >= 0 {
			proxyReq.ContentLength = reqCL
		}
		if getBody != nil {
			proxyReq.GetBody = getBody
		}
		copyProxyRequestHeadersForProtocol(proxyReq.Header, r.Header, adapter.protocol)
		configureProxyUpstreamAcceptEncoding(proxyReq.Header, r.Header, isStream)
		if extraHeaders != nil {
			extraHeaders(proxyReq.Header)
		}
		if err := applyCandidateAuthHeaders(proxyReq.Header, routeProto, cand.APIKey); err != nil {
			lastErr = fmt.Errorf("上游路由凭据解析失败: %v", err)
			lastErrStatus = http.StatusBadGateway
			if hasMore && (replayBody != nil || streamCounter == nil || streamCounter.detachIfUnread()) {
				failovers++
				continue
			}
			break
		}

		upResp, doErr := client.Do(proxyReq)
		if doErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(doErr, &maxErr) {
				writeProxyError(w, adapter.protocol, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", maxErr.Limit))
				return http.StatusRequestEntityTooLarge, maxErr.Limit, failovers
			}
			if r.Context().Err() != nil {
				return 0, 0, failovers
			}
			lastErr = doErr
			lastErrStatus = http.StatusBadGateway
			if hasMore && (replayBody != nil || streamCounter == nil || streamCounter.detachIfUnread()) {
				failovers++
				continue
			}
			break
		}
		if isRetryableUpstreamStatus(upResp.StatusCode) && hasMore && r.Context().Err() == nil &&
			(replayBody != nil || streamCounter == nil || streamCounter.detachIfUnread()) {
			drainAndCloseResponseBody(upResp)
			failovers++
			continue
		}
		resp = upResp
		break
	}

	if resp == nil {
		proxyMetrics.upstreamErrorTotal.Add(1)
		setDiagnosticHeader(w.Header(), "X-Babel-Status", "upstream_error")
		emitUpstreamRouteHeaders(w.Header(), routeHeaderName, failovers)
		if lastErr == nil {
			lastErr = fmt.Errorf("无可用上游目标")
		}
		errType := "api_error"
		if lastErrStatus == http.StatusBadRequest || lastErrStatus == http.StatusLoopDetected {
			errType = "invalid_request_error"
		}
		msg := sanitizeOutboundError(lastErr).Error()
		if lastErrStatus == http.StatusBadGateway {
			msg = fmt.Sprintf("上游转发失败: %s", msg)
		}
		writeProxyError(w, adapter.protocol, lastErrStatus, errType, msg)
		return lastErrStatus, 0, failovers
	}

	respBody := wrapIdleTimeoutBody(resp.Body, proxyStreamIdleTimeout())
	defer respBody.Close()
	if rejectProxyRedirectForProtocol(w, adapter.protocol, resp) {
		proxyMetrics.upstreamErrorTotal.Add(1)
		return http.StatusBadGateway, 0, failovers
	}

	effectiveStatus := babelStatus
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		proxyMetrics.upstreamErrorTotal.Add(1)
		effectiveStatus = "upstream_error"
	}

	copyProxyResponseHeaders(w.Header(), resp.Header)
	setDiagnosticHeader(w.Header(), "X-Babel-Status", effectiveStatus)
	emitUpstreamRouteHeaders(w.Header(), routeHeaderName, failovers)
	w.WriteHeader(resp.StatusCode)

	if isEventStreamResponse(resp) || (isStream && resp.StatusCode >= 200 && resp.StatusCode < 300) {
		pw := newProxyDeadlineWriter(w, proxyStreamWriteTimeout())
		defer pw.Clear()
		if err := pw.WriteAndFlush(nil); err != nil {
			return resp.StatusCode, 0, failovers
		}
		bufPtr := proxyStreamBufPool.Get().(*[]byte)
		defer putProxyStreamBuf(bufPtr)
		buf := *bufPtr
		for {
			n, readErr := respBody.Read(buf)
			if n > 0 {
				if writeErr := pw.WriteAndFlush(buf[:n]); writeErr != nil {
					return resp.StatusCode, 0, failovers
				}
			}
			if readErr != nil {
				if !errors.Is(readErr, io.EOF) && r.Context().Err() == nil {
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						proxyMetrics.upstreamErrorTotal.Add(1)
					}
					panic(http.ErrAbortHandler)
				}
				return resp.StatusCode, 0, failovers
			}
		}
	}

	if copyErr := copyProxyBodyWithWriteDeadline(w, respBody, nil, proxyStreamWriteTimeout()); copyErr != nil && r.Context().Err() == nil {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			proxyMetrics.upstreamErrorTotal.Add(1)
		}
		panic(http.ErrAbortHandler)
	}
	return resp.StatusCode, 0, failovers
}

func emitUpstreamRouteHeaders(h http.Header, routeHeaderName string, failovers int) {
	if safeName := sanitizeRouteHeaderValue(routeHeaderName); safeName != "" {
		setDiagnosticHeader(h, "X-Babel-Upstream-Route", safeName)
	}
	if failovers > 0 {
		setDiagnosticHeader(h, "X-Babel-Upstream-Failovers", strconv.Itoa(failovers))
	}
}

// ==================== ProxyLog Route Telemetry Sync ====================

type pendingProxyLogRouteMeta struct {
	route              string
	failovers          int
	translatedProtocol string
	tierRouted         string
	guardAlert         string
}

var (
	pendingLogRouteMeta      = make(map[string]pendingProxyLogRouteMeta)
	pendingLogRouteMetaOrder []string
)

func clearPendingLogRouteMeta() {
	logsMutex.Lock()
	pendingLogRouteMeta = make(map[string]pendingProxyLogRouteMeta)
	pendingLogRouteMetaOrder = nil
	logsMutex.Unlock()
}

func applyRouteMetaToProxyLogs(logIDs []string, routeName string, failovers int) {
	applyProxyLogRoutingAndGuardMeta(logIDs, routeName, failovers, "", "", "")
}

func applyRouteMetaWithTranslationToProxyLogs(logIDs []string, routeName string, failovers int, translatedProtocol string) {
	applyProxyLogRoutingAndGuardMeta(logIDs, routeName, failovers, translatedProtocol, "", "")
}

func applyProxyLogRoutingAndGuardMeta(logIDs []string, routeName string, failovers int, translatedProtocol, tierRouted, guardAlert string) {
	safeRoute := sanitizeRouteLogName(routeName)
	safeTranslated := sanitizeRouteHeaderValue(translatedProtocol)
	safeTier := sanitizeGuardHeaderValue(tierRouted)
	safeAlert := sanitizeGuardLabel(guardAlert, 160)
	if len(logIDs) == 0 || (safeRoute == "" && failovers <= 0 && safeTranslated == "" && safeTier == "" && safeAlert == "") {
		return
	}
	idSet := make(map[string]bool, len(logIDs))
	for _, id := range logIDs {
		if id != "" {
			idSet[id] = true
		}
	}
	if len(idSet) == 0 {
		return
	}
	logsMutex.Lock()
	matched := make(map[string]bool, len(idSet))
	for i := range proxyLogs {
		id := proxyLogs[i].ID
		if !idSet[id] {
			continue
		}
		matched[id] = true
		if safeRoute != "" {
			proxyLogs[i].UpstreamRoute = safeRoute
		}
		if failovers > 0 {
			proxyLogs[i].UpstreamFailovers = failovers
		}
		if safeTranslated != "" {
			proxyLogs[i].TranslatedProtocol = safeTranslated
		}
		if safeTier != "" {
			proxyLogs[i].TierRouted = safeTier
		}
		if safeAlert != "" {
			proxyLogs[i].GuardAlert = safeAlert
		}
	}
	for id := range idSet {
		if matched[id] {
			continue
		}
		if _, exists := pendingLogRouteMeta[id]; !exists {
			pendingLogRouteMetaOrder = append(pendingLogRouteMetaOrder, id)
		}
		pendingLogRouteMeta[id] = pendingProxyLogRouteMeta{
			route:              safeRoute,
			failovers:          failovers,
			translatedProtocol: safeTranslated,
			tierRouted:         safeTier,
			guardAlert:         safeAlert,
		}
	}
	for len(pendingLogRouteMeta) > maxPendingLogRouteMeta && len(pendingLogRouteMetaOrder) > 0 {
		evict := pendingLogRouteMetaOrder[0]
		pendingLogRouteMetaOrder = pendingLogRouteMetaOrder[1:]
		delete(pendingLogRouteMeta, evict)
	}
	logsMutex.Unlock()
}

func hydrateProxyLogRouteMetaSingle(entry *ProxyLog) {
	if entry == nil || entry.ID == "" {
		return
	}
	logsMutex.RLock()
	meta, ok := pendingLogRouteMeta[entry.ID]
	logsMutex.RUnlock()
	if !ok {
		return
	}
	if entry.UpstreamRoute == "" && meta.route != "" {
		entry.UpstreamRoute = meta.route
	}
	if entry.UpstreamFailovers == 0 && meta.failovers > 0 {
		entry.UpstreamFailovers = meta.failovers
	}
	if entry.TranslatedProtocol == "" && meta.translatedProtocol != "" {
		entry.TranslatedProtocol = meta.translatedProtocol
	}
	if entry.TierRouted == "" && meta.tierRouted != "" {
		entry.TierRouted = meta.tierRouted
	}
	if entry.GuardAlert == "" && meta.guardAlert != "" {
		entry.GuardAlert = meta.guardAlert
	}
}

func hydrateProxyLogRouteMeta(entries []ProxyLog) {
	if len(entries) == 0 {
		return
	}
	logsMutex.RLock()
	if len(pendingLogRouteMeta) == 0 {
		logsMutex.RUnlock()
		return
	}
	for i := range entries {
		meta, ok := pendingLogRouteMeta[entries[i].ID]
		if !ok {
			continue
		}
		if entries[i].UpstreamRoute == "" && meta.route != "" {
			entries[i].UpstreamRoute = meta.route
		}
		if entries[i].UpstreamFailovers == 0 && meta.failovers > 0 {
			entries[i].UpstreamFailovers = meta.failovers
		}
		if entries[i].TranslatedProtocol == "" && meta.translatedProtocol != "" {
			entries[i].TranslatedProtocol = meta.translatedProtocol
		}
		if entries[i].TierRouted == "" && meta.tierRouted != "" {
			entries[i].TierRouted = meta.tierRouted
		}
		if entries[i].GuardAlert == "" && meta.guardAlert != "" {
			entries[i].GuardAlert = meta.guardAlert
		}
	}
	logsMutex.RUnlock()
}

// ==================== Dry-Run Route Match API (/api/routes/test) ====================

type routeTestRequest struct {
	Protocol       string                `json:"protocol"`
	Model          string                `json:"model"`
	Profile        string                `json:"profile,omitempty"`
	UpstreamRoutes *[]UpstreamRouteInput `json:"upstream_routes,omitempty"`
}

func evaluateRouteTest(proto, model string, p Profile) RouteTestResponse {
	cands, routeID, routeName, matched := resolveUpstreamCandidatesDetailed(nil, proto, model, p)
	outCands := make([]RouteTestCandidate, 0, len(cands))
	for _, c := range cands {
		outCands = append(outCands, RouteTestCandidate{
			URL:            sanitizeURLCredentialsForDisplay(c.URL),
			ModelRewrite:   strings.TrimSpace(c.ModelRewrite),
			TargetProtocol: strings.ToLower(strings.TrimSpace(c.TargetProtocol)),
			AuthMode:       routeCandidateAuthMode(c.APIKey),
			Role:           c.Role,
		})
	}
	return RouteTestResponse{
		Matched:    matched,
		RouteID:    routeID,
		RouteName:  routeName,
		Candidates: outCands,
	}
}

func handleAPIRoutesTest(w http.ResponseWriter, r *http.Request) {
	if !authorizeAPIAuthToken(r) {
		writeUnauthorizedAPI(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 POST"})
		return
	}
	var req routeTestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
		return
	}
	proto, err := normalizeRouteTestProtocol(req.Protocol)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
		return
	}
	model := strings.TrimSpace(req.Model)
	if containsControlChars(model) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "model 包含非法控制字符"})
		return
	}

	cfg := loadConfig()
	var prof Profile
	if profName := strings.TrimSpace(req.Profile); profName != "" {
		found, ok := cfg.Profiles[profName]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": fmt.Sprintf("配置方案不存在: %s", profName)})
			return
		}
		found.Name = profName
		prof = found
	} else {
		prof, _ = resolveEffectiveServerProfile(cfg)
	}

	if req.UpstreamRoutes != nil {
		merged, mergeErr := mergeUpstreamRoutesHTTPInput(prof.UpstreamRoutes, *req.UpstreamRoutes, isWorkspaceConfigPath(configPath()))
		if mergeErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": mergeErr.Error()})
			return
		}
		prof.UpstreamRoutes = merged
	}

	resp := evaluateRouteTest(proto, model, prof)
	_ = json.NewEncoder(w).Encode(resp)
}
