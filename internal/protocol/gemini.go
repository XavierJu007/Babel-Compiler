package protocol

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// GeminiAdapter implements Adapter for the Google Gemini v1beta API.
type GeminiAdapter struct{}

func (GeminiAdapter) Kind() Kind          { return KindGemini }
func (GeminiAdapter) DisplayName() string { return "Google Gemini" }
func (GeminiAdapter) MissingAuthMessage() string {
	return "代理请求必须携带最终服务的 x-goog-api-key、Authorization 或 ?key=；不会使用已保存的编译密钥"
}

func (GeminiAdapter) HasCallerAuth(r *http.Request) bool {
	if r == nil {
		return false
	}
	if hasNonEmptyHeader(r.Header, "x-goog-api-key") || hasNonEmptyHeader(r.Header, "Authorization") {
		return true
	}
	if r.URL == nil {
		return false
	}
	return strings.TrimSpace(r.URL.Query().Get("key")) != ""
}

// IsGeminiGeneratePath matches /v1beta/models/<model>:generateContent and :streamGenerateContent.
func IsGeminiGeneratePath(reqPath string) bool {
	if !strings.HasPrefix(reqPath, "/v1beta/models/") || strings.Contains(reqPath, "..") {
		return false
	}
	rest := strings.TrimPrefix(reqPath, "/v1beta/models/")
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 {
		return false
	}
	model := rest[:colon]
	if strings.Contains(model, "/") || strings.TrimSpace(model) == "" {
		return false
	}
	action := rest[colon+1:]
	return action == "generateContent" || action == "streamGenerateContent"
}

// IsGeminiStreamGeneratePath reports whether reqPath is a Gemini SSE streaming generate endpoint.
func IsGeminiStreamGeneratePath(reqPath string) bool {
	return IsGeminiGeneratePath(reqPath) && strings.HasSuffix(reqPath, ":streamGenerateContent")
}

// BuildGeminiProxyURL maps a /v1beta/... request path onto an explicit Gemini upstream base.
func BuildGeminiProxyURL(upstreamBase, reqPath, rawQuery string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(upstreamBase))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("Gemini 上游地址不是有效的 HTTP(S) URL")
	}
	basePath := strings.TrimRight(u.Path, "/")
	relPath := reqPath
	if strings.HasSuffix(strings.ToLower(basePath), "/v1beta") &&
		(strings.HasPrefix(strings.ToLower(relPath), "/v1beta/") || strings.EqualFold(relPath, "/v1beta")) {
		relPath = relPath[len("/v1beta"):]
	}
	if !strings.HasPrefix(relPath, "/") && relPath != "" {
		relPath = "/" + relPath
	}
	u.Path = basePath + relPath
	u.RawPath = ""
	return MergeRequestQuery(u.String(), rawQuery), nil
}

func (GeminiAdapter) BuildTargetURL(upstreamBase, reqPath, rawQuery string) (string, error) {
	if strings.TrimSpace(upstreamBase) == "" {
		return "", fmt.Errorf("未配置 Gemini 上游地址")
	}
	return BuildGeminiProxyURL(upstreamBase, reqPath, rawQuery)
}

// ExtractGeminiUsage extracts prompt and cached token usage from a Gemini JSON response.
func ExtractGeminiUsage(respBytes []byte) Usage {
	var resp struct {
		UsageMetadata struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(respBytes, &resp) == nil && resp.UsageMetadata.PromptTokenCount > 0 {
		cached := resp.UsageMetadata.CachedContentTokenCount
		if cached < 0 {
			cached = 0
		}
		return Usage{
			PromptTokens: resp.UsageMetadata.PromptTokenCount,
			CachedTokens: cached,
		}
	}
	return Usage{}
}

func (GeminiAdapter) ExtractUsage(respBytes []byte) Usage {
	return ExtractGeminiUsage(respBytes)
}

func (GeminiAdapter) ExtractModel(payload map[string]any, reqPath string) string {
	if strings.HasPrefix(reqPath, "/v1beta/models/") {
		rest := strings.TrimPrefix(reqPath, "/v1beta/models/")
		if colon := strings.IndexByte(rest, ':'); colon > 0 {
			return strings.TrimSpace(rest[:colon])
		}
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			return strings.TrimSpace(rest[:slash])
		}
		return strings.TrimSpace(rest)
	}
	if m, ok := payload["model"].(string); ok {
		return strings.TrimSpace(m)
	}
	return ""
}
