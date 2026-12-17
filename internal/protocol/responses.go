package protocol

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ResponsesAdapter implements Adapter for the OpenAI Responses API (/v1/responses).
type ResponsesAdapter struct{}

func (ResponsesAdapter) Kind() Kind          { return KindResponses }
func (ResponsesAdapter) DisplayName() string { return "OpenAI Responses" }
func (ResponsesAdapter) MissingAuthMessage() string {
	return "代理请求必须携带最终服务的 Authorization 或 api-key；不会使用已保存的编译密钥"
}

func (ResponsesAdapter) HasCallerAuth(r *http.Request) bool {
	if r == nil {
		return false
	}
	return hasNonEmptyHeader(r.Header, "Authorization") || hasNonEmptyHeader(r.Header, "api-key")
}

// BuildOpenAIResponsesURL resolves the target Responses API URL from an explicit OpenAI upstream base.
func BuildOpenAIResponsesURL(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		clean := strings.TrimRight(raw, "/")
		if strings.HasSuffix(clean, "/responses") {
			return clean
		}
		return clean + "/responses"
	}
	path := strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(path, "/responses"):
		return raw
	case strings.HasSuffix(path, "/chat/completions"):
		u.Path = strings.TrimSuffix(path, "/chat/completions") + "/responses"
	case path == "":
		u.Path = "/v1/responses"
	case IsAPIBasePath(path):
		u.Path = path + "/responses"
	default:
		u.Path = path + "/responses"
	}
	u.RawPath = ""
	return u.String()
}

func (ResponsesAdapter) BuildTargetURL(upstreamBase, _ string, rawQuery string) (string, error) {
	if strings.TrimSpace(upstreamBase) == "" {
		return "", fmt.Errorf("未配置 OpenAI 上游地址")
	}
	return MergeRequestQuery(BuildOpenAIResponsesURL(upstreamBase), rawQuery), nil
}

// ExtractResponsesOutcomeError reports a non-streaming OpenAI Responses terminal failure/incompletion status.
func ExtractResponsesOutcomeError(respBytes []byte) (string, bool) {
	var resp struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(respBytes, &resp) != nil {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(resp.Status)) {
	case "failed", "incomplete", "cancelled", "canceled":
		return strings.ToLower(strings.TrimSpace(resp.Status)), true
	default:
		return "", false
	}
}

// ExtractResponsesUsage extracts input and cached token counts from an OpenAI Responses JSON payload.
func ExtractResponsesUsage(respBytes []byte) Usage {
	var resp struct {
		Usage struct {
			InputTokens        int `json:"input_tokens"`
			InputTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(respBytes, &resp) == nil && resp.Usage.InputTokens > 0 {
		cached := resp.Usage.InputTokensDetails.CachedTokens
		if cached < 0 {
			cached = 0
		}
		return Usage{
			PromptTokens: resp.Usage.InputTokens,
			CachedTokens: cached,
		}
	}
	return Usage{}
}

func (ResponsesAdapter) ExtractUsage(respBytes []byte) Usage {
	return ExtractResponsesUsage(respBytes)
}

func (ResponsesAdapter) ExtractModel(payload map[string]any, _ string) string {
	if m, ok := payload["model"].(string); ok {
		return strings.TrimSpace(m)
	}
	return ""
}
