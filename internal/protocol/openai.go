package protocol

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// OpenAIAdapter implements Adapter for OpenAI Chat Completions (/v1/chat/completions).
type OpenAIAdapter struct{}

func (OpenAIAdapter) Kind() Kind          { return KindOpenAI }
func (OpenAIAdapter) DisplayName() string { return "OpenAI Chat" }
func (OpenAIAdapter) MissingAuthMessage() string {
	return "代理请求必须携带最终服务的 Authorization 或 api-key；不会使用已保存的编译密钥"
}

func (OpenAIAdapter) HasCallerAuth(r *http.Request) bool {
	if r == nil {
		return false
	}
	return hasNonEmptyHeader(r.Header, "Authorization") || hasNonEmptyHeader(r.Header, "api-key")
}

// BuildOpenAICompletionsURL resolves the target Chat Completions endpoint from an explicit OpenAI upstream base.
func BuildOpenAICompletionsURL(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		clean := strings.TrimRight(raw, "/")
		if strings.HasSuffix(clean, "/chat/completions") {
			return clean
		}
		return clean + "/chat/completions"
	}
	path := strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(path, "/chat/completions"):
		return raw
	case path == "":
		u.Path = "/v1/chat/completions"
	default:
		u.Path = path + "/chat/completions"
	}
	u.RawPath = ""
	return u.String()
}

func (OpenAIAdapter) BuildTargetURL(upstreamBase, _ string, rawQuery string) (string, error) {
	if strings.TrimSpace(upstreamBase) == "" {
		return "", fmt.Errorf("未配置 OpenAI 上游地址")
	}
	return MergeRequestQuery(BuildOpenAICompletionsURL(upstreamBase), rawQuery), nil
}

// ExtractOpenAIUsage extracts prompt and cached token usage from a Chat Completions JSON response.
func ExtractOpenAIUsage(respBytes []byte) Usage {
	var resp struct {
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(respBytes, &resp) == nil && resp.Usage.PromptTokens > 0 {
		cached := resp.Usage.PromptTokensDetails.CachedTokens
		if cached < 0 {
			cached = 0
		}
		return Usage{
			PromptTokens: resp.Usage.PromptTokens,
			CachedTokens: cached,
		}
	}
	return Usage{}
}

func (OpenAIAdapter) ExtractUsage(respBytes []byte) Usage {
	return ExtractOpenAIUsage(respBytes)
}

func (OpenAIAdapter) ExtractModel(payload map[string]any, _ string) string {
	if m, ok := payload["model"].(string); ok {
		return strings.TrimSpace(m)
	}
	return ""
}
