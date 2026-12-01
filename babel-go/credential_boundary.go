package main

import (
	"fmt"
	"net/url"
	"strings"
)

func explicitAPIKey(key string) bool {
	return strings.TrimSpace(key) != "" && !strings.Contains(key, "***")
}

// Credentials belong to an origin, not to an arbitrary URL supplied by a
// compile/probe request. Changing only a path on that origin remains supported.
func compilerCredentialOrigin(raw string) (string, bool) {
	u, err := url.Parse(compilerRequestURL(raw))
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port, true
}

func sameCompilerCredentialOrigin(a, b string) bool {
	x, xOK := compilerCredentialOrigin(a)
	y, yOK := compilerCredentialOrigin(b)
	return xOK && yOK && x == y
}

func applyCompilerCredentials(p Profile, baseURL, apiKey string) (Profile, error) {
	return applyCompilerCredentialsWithOptions(p, baseURL, apiKey, true)
}

// applyRequestCompilerCredentials blocks per-request `env:VAR` secret refs on
// HTTP API overrides so an API caller cannot exfiltrate arbitrary process env
// variables to a caller-chosen base_url.
func applyRequestCompilerCredentials(p Profile, baseURL, apiKey string) (Profile, error) {
	return applyCompilerCredentialsWithOptions(p, baseURL, apiKey, false)
}

// applyHTTPConfigSaveCredentials allows keeping an already-persisted env:VAR
// reference unchanged on the same origin, while rejecting brand-new or altered
// env:VAR references submitted over HTTP (which must be configured via local CLI).
func applyHTTPConfigSaveCredentials(p Profile, baseURL, apiKey string) (Profile, error) {
	trimmedKey := strings.TrimSpace(apiKey)
	allowEnv := false
	if isEnvSecretRef(trimmedKey) && strings.TrimSpace(p.APIKey) == trimmedKey {
		if strings.TrimSpace(baseURL) == "" || sameCompilerCredentialOrigin(p.BaseURL, baseURL) {
			allowEnv = true
		}
	}
	return applyCompilerCredentialsWithOptions(p, baseURL, apiKey, allowEnv)
}

func applyCompilerCredentialsWithOptions(p Profile, baseURL, apiKey string, allowEnvRef bool) (Profile, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL != "" {
		if p.APIKey != "" && !explicitAPIKey(apiKey) && !sameCompilerCredentialOrigin(p.BaseURL, baseURL) {
			return Profile{}, fmt.Errorf("更换服务地址的协议、主机或端口时，必须显式填写该服务的 API Key；不会向新地址发送已保存的密钥")
		}
		p.BaseURL = baseURL
	}
	if explicitAPIKey(apiKey) {
		trimmed := strings.TrimSpace(apiKey)
		if isEnvSecretRef(trimmed) {
			if !allowEnvRef {
				return Profile{}, fmt.Errorf("HTTP 接口不允许新增或修改 env: 环境变量引用；请通过本机 CLI (-save-config) 配置，或直接填写临时密钥")
			}
			if !envSecretRefPattern.MatchString(strings.TrimPrefix(trimmed, "env:")) {
				return Profile{}, fmt.Errorf("无效的环境变量密钥引用 %q（格式应为 env:VAR_NAME）", trimmed)
			}
		}
		p.APIKey = trimmed
	}
	return p, nil
}

// stripAuthRawQuery strips credential-like parameters from a raw URL query string.
func stripAuthRawQuery(rawQuery string) string {
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" {
		return ""
	}
	cleaned := stripAuthQueryParams("https://example.invalid/?" + trimmed)
	if idx := strings.IndexByte(cleaned, '?'); idx >= 0 {
		return cleaned[idx+1:]
	}
	return ""
}

// stripAuthQueryParams removes credential-like query parameters from a URL while
// preserving benign routing parameters such as api-version.
func stripAuthQueryParams(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.Contains(trimmed, "?") {
		return trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		// Fail closed on unparseable URLs containing a query separator.
		if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
			return trimmed[:idx]
		}
		return trimmed
	}
	if u.RawQuery == "" {
		return trimmed
	}
	q, parseErr := url.ParseQuery(u.RawQuery)
	if parseErr != nil {
		// Fail closed: drop malformed query strings instead of forwarding raw unparsed params.
		u.RawQuery = ""
		return u.String()
	}
	removed := false
	for k := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "key" || lk == "api_key" || lk == "api-key" || lk == "apikey" ||
			lk == "x-api-key" || lk == "x-goog-api-key" || lk == "authorization" ||
			lk == "token" || lk == "access_token" || lk == "auth" || lk == "secret" ||
			lk == "sig" || lk == "signature" || lk == "password" || lk == "credential" {
			q.Del(k)
			removed = true
		}
	}
	if !removed {
		return trimmed
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// sanitizeURLCredentialsForDisplay removes userinfo and auth query parameters
// while preserving benign query parameters such as Azure api-version.
// Unparseable inputs return a fixed credential-free placeholder rather than
// echoing raw text that may contain userinfo or malformed query credentials.
func sanitizeURLCredentialsForDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "[invalid-url]"
	}
	u.User = nil
	u.Fragment = ""
	return stripAuthQueryParams(u.String())
}

// sanitizeURLForDisplay strips userinfo, query parameters, and fragments from a URL
// before logging, exposing in diagnostics/health views, or echoing in error messages.
func sanitizeURLForDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "[invalid-url]"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// sanitizeEndpointForCacheKey keeps scheme/host/path readable while hashing any
// query string so persisted validation caches never store `?key=...` in plaintext.
func sanitizeEndpointForCacheKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return sha256Hex(trimmed)
	}
	u.User = nil
	u.Fragment = ""
	if u.RawQuery == "" {
		return u.String()
	}
	qHash := sha256Hex(u.RawQuery)
	if len(qHash) > 16 {
		qHash = qHash[:16]
	}
	u.RawQuery = "qsha=" + qHash
	return u.String()
}
