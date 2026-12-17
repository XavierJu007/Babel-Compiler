package protocol

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
)

// AnthropicAdapter implements Adapter for the Anthropic Messages API (/v1/messages).
type AnthropicAdapter struct{}

func (AnthropicAdapter) Kind() Kind          { return KindAnthropic }
func (AnthropicAdapter) DisplayName() string { return "Anthropic Messages" }
func (AnthropicAdapter) MissingAuthMessage() string {
	return "代理请求必须携带最终服务的 x-api-key 或 Authorization；不会使用已保存的编译密钥"
}

func (AnthropicAdapter) HasCallerAuth(r *http.Request) bool {
	if r == nil {
		return false
	}
	return hasNonEmptyHeader(r.Header, "x-api-key") || hasNonEmptyHeader(r.Header, "Authorization")
}

// BuildAnthropicMessagesURL resolves the target Anthropic Messages endpoint from an explicit base URL.
func BuildAnthropicMessagesURL(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		clean := strings.TrimRight(raw, "/")
		if strings.HasSuffix(clean, "/v1/messages") || strings.HasSuffix(clean, "/messages") {
			return clean
		}
		if strings.HasSuffix(clean, "/v1") {
			return clean + "/messages"
		}
		return clean + "/v1/messages"
	}
	path := strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(path, "/v1/messages") || strings.HasSuffix(path, "/messages"):
		return raw
	case IsAPIBasePath(path):
		u.Path = path + "/messages"
	default:
		u.Path = path + "/v1/messages"
	}
	u.RawPath = ""
	return u.String()
}

func (AnthropicAdapter) BuildTargetURL(upstreamBase, _ string, rawQuery string) (string, error) {
	if strings.TrimSpace(upstreamBase) == "" {
		return "", fmt.Errorf("未配置 Anthropic 上游地址")
	}
	return MergeRequestQuery(BuildAnthropicMessagesURL(upstreamBase), rawQuery), nil
}

// ExtractAnthropicUsage extracts input, cache creation, and cache read token counts.
func ExtractAnthropicUsage(respBytes []byte) Usage {
	var resp struct {
		Usage struct {
			InputTokens              int `json:"input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(respBytes, &resp) == nil {
		u := resp.Usage
		input := u.InputTokens
		if input < 0 {
			input = 0
		}
		cacheCreate := u.CacheCreationInputTokens
		if cacheCreate < 0 {
			cacheCreate = 0
		}
		cacheRead := u.CacheReadInputTokens
		if cacheRead < 0 {
			cacheRead = 0
		}
		total := input
		if cacheCreate > math.MaxInt-total {
			total = math.MaxInt
		} else {
			total += cacheCreate
		}
		if cacheRead > math.MaxInt-total {
			total = math.MaxInt
		} else {
			total += cacheRead
		}
		if total > 0 {
			return Usage{
				PromptTokens:        total,
				CachedTokens:        cacheRead,
				CacheCreationTokens: cacheCreate,
			}
		}
	}
	return Usage{}
}

func (AnthropicAdapter) ExtractUsage(respBytes []byte) Usage {
	return ExtractAnthropicUsage(respBytes)
}

func (AnthropicAdapter) ExtractModel(payload map[string]any, _ string) string {
	if m, ok := payload["model"].(string); ok {
		return strings.TrimSpace(m)
	}
	return ""
}
