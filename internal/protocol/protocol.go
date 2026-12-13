package protocol

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Kind identifies a supported LLM wire protocol.
type Kind string

const (
	KindOpenAI    Kind = "openai"
	KindResponses Kind = "responses"
	KindAnthropic Kind = "anthropic"
	KindGemini    Kind = "gemini"
)

// Usage holds real upstream token usage reported by a provider response.
type Usage struct {
	PromptTokens        int
	CachedTokens        int
	CacheCreationTokens int
}

// UpstreamConfig holds explicit per-protocol upstream endpoints (strictly decoupled from compiler URL).
type UpstreamConfig struct {
	OpenAI    string `json:"openai_url"`
	Anthropic string `json:"anthropic_url"`
	Gemini    string `json:"gemini_url"`
	Fallback  string `json:"fallback_url"`
}

// ConfiguredProtocols lists protocols that have an explicit upstream configured.
func (u UpstreamConfig) ConfiguredProtocols() []string {
	var out []string
	fb := strings.TrimSpace(u.Fallback)
	if strings.TrimSpace(u.OpenAI) != "" || fb != "" {
		out = append(out, string(KindOpenAI))
	}
	if strings.TrimSpace(u.Anthropic) != "" || fb != "" {
		out = append(out, string(KindAnthropic))
	}
	if strings.TrimSpace(u.Gemini) != "" || fb != "" {
		out = append(out, string(KindGemini))
	}
	return out
}

// ResolveBase returns the explicit upstream base URL for a protocol.
// It NEVER falls back to any compiler model URL.
func (u UpstreamConfig) ResolveBase(headerOverride string, kind Kind) string {
	if hdr := strings.TrimSpace(headerOverride); hdr != "" {
		return hdr
	}
	switch NormalizeKind(string(kind)) {
	case KindOpenAI, KindResponses:
		if v := strings.TrimSpace(u.OpenAI); v != "" {
			return v
		}
	case KindAnthropic:
		if v := strings.TrimSpace(u.Anthropic); v != "" {
			return v
		}
	case KindGemini:
		if v := strings.TrimSpace(u.Gemini); v != "" {
			return v
		}
	}
	return strings.TrimSpace(u.Fallback)
}

// Adapter defines the protocol-specific contract for auth detection, URL construction,
// model extraction, and usage extraction.
type Adapter interface {
	Kind() Kind
	DisplayName() string
	MissingAuthMessage() string
	HasCallerAuth(r *http.Request) bool
	BuildTargetURL(upstreamBase, reqPath, rawQuery string) (string, error)
	ExtractUsage(respBytes []byte) Usage
	ExtractModel(payload map[string]any, reqPath string) string
}

// NormalizeKind maps protocol aliases to canonical Kind values.
func NormalizeKind(raw string) Kind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "openai", "openai-chat", "openai_chat", "chat":
		return KindOpenAI
	case "responses", "openai-responses", "openai_responses":
		return KindResponses
	case "anthropic", "claude":
		return KindAnthropic
	case "gemini", "google", "google-gemini":
		return KindGemini
	default:
		return Kind(strings.ToLower(strings.TrimSpace(raw)))
	}
}

// MatchesFilter checks whether a log/history item's protocol matches a query filter.
// Filter "all" or "" matches everything. "openai" matches "openai" (and "openai-chat");
// "responses" matches "responses" / "openai-responses".
func MatchesFilter(itemProtocol, filterProtocol string) bool {
	f := strings.ToLower(strings.TrimSpace(filterProtocol))
	if f == "" || f == "all" {
		return true
	}
	item := strings.ToLower(strings.TrimSpace(itemProtocol))
	if item == f {
		return true
	}
	return NormalizeKind(item) == NormalizeKind(f)
}

// For returns the registered Adapter for a protocol Kind.
func For(kind Kind) Adapter {
	switch NormalizeKind(string(kind)) {
	case KindResponses:
		return ResponsesAdapter{}
	case KindAnthropic:
		return AnthropicAdapter{}
	case KindGemini:
		return GeminiAdapter{}
	default:
		return OpenAIAdapter{}
	}
}

// DetectClient infers a human-readable client name from request headers and protocol.
func DetectClient(r *http.Request, kind Kind) string {
	if r != nil {
		if explicit := strings.TrimSpace(r.Header.Get("X-Babel-Client")); explicit != "" {
			return explicit
		}
		ua := strings.ToLower(strings.TrimSpace(r.Header.Get("User-Agent")))
		title := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Title")))
		combined := ua + " " + title
		switch {
		case strings.Contains(combined, "claude-cli") || strings.Contains(combined, "claude-code") || strings.Contains(combined, "claude code"):
			return "Claude Code"
		case strings.Contains(combined, "codex"):
			return "Codex"
		case strings.Contains(combined, "gemini-cli") || strings.Contains(combined, "gemini cli") || strings.Contains(combined, "google-genai"):
			return "Gemini CLI"
		case strings.Contains(combined, "cline"):
			return "Cline"
		case strings.Contains(combined, "cherry"):
			return "Cherry Studio"
		case strings.Contains(combined, "roo-code") || strings.Contains(combined, "roo code"):
			return "Roo Code"
		case strings.Contains(combined, "opencode"):
			return "OpenCode"
		case strings.Contains(combined, "anthropic-sdk") || strings.Contains(combined, "anthropic/"):
			return "Anthropic SDK"
		case strings.Contains(combined, "openai/python") || strings.Contains(combined, "openai/js") || strings.Contains(combined, "openai-"):
			return "OpenAI SDK"
		}
		if r.Header.Get("anthropic-beta") != "" || r.Header.Get("anthropic-version") != "" {
			return "Anthropic Client"
		}
	}
	switch NormalizeKind(string(kind)) {
	case KindAnthropic:
		return "Claude / Anthropic"
	case KindResponses:
		return "Codex / Responses"
	case KindGemini:
		return "Gemini Client"
	case KindOpenAI:
		return "OpenAI Client"
	default:
		return "Unknown"
	}
}

// IsAPIBasePath reports whether a URL path ends in a standard API version prefix like /v1.
func IsAPIBasePath(path string) bool {
	p := strings.ToLower(strings.TrimRight(strings.TrimSpace(path), "/"))
	if p == "/v1" || strings.HasSuffix(p, "/v1") ||
		p == "/v1beta" || strings.HasSuffix(p, "/v1beta") ||
		p == "/v1alpha" || strings.HasSuffix(p, "/v1alpha") {
		return true
	}
	if strings.HasSuffix(p, "/api/v3") || strings.HasSuffix(p, "/compatible-mode/v1") || strings.HasSuffix(p, "/openai/v1") {
		return true
	}
	return false
}

// MergeRequestQuery merges incoming query parameters onto targetURL without dropping existing ones.
func MergeRequestQuery(targetURL, rawQuery string) string {
	rawQuery = strings.TrimSpace(rawQuery)
	if rawQuery == "" {
		return targetURL
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		if strings.Contains(targetURL, "?") {
			return targetURL + "&" + rawQuery
		}
		return targetURL + "?" + rawQuery
	}
	if u.RawQuery == "" {
		u.RawQuery = rawQuery
	} else {
		u.RawQuery = u.RawQuery + "&" + rawQuery
	}
	return u.String()
}

// BuildV1PassthroughURL maps an arbitrary /v1/... request path onto upstreamBase
// without duplicating /v1 or appending onto a configured chat/messages endpoint.
func BuildV1PassthroughURL(upstreamBase, reqPath, rawQuery string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(upstreamBase))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("上游地址不是有效的 HTTP(S) URL")
	}
	basePath := strings.TrimRight(u.Path, "/")
	lowerBase := strings.ToLower(basePath)
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages"} {
		if strings.HasSuffix(lowerBase, suffix) {
			basePath = basePath[:len(basePath)-len(suffix)]
			break
		}
	}
	relPath := reqPath
	if IsAPIBasePath(basePath) && (strings.HasPrefix(strings.ToLower(relPath), "/v1/") || strings.EqualFold(relPath, "/v1")) {
		relPath = relPath[3:]
	}
	if !strings.HasPrefix(relPath, "/") && relPath != "" {
		relPath = "/" + relPath
	}
	u.Path = basePath + relPath
	u.RawPath = ""
	return MergeRequestQuery(u.String(), rawQuery), nil
}

func hasNonEmptyHeader(h http.Header, name string) bool {
	if h == nil {
		return false
	}
	return strings.TrimSpace(h.Get(name)) != ""
}
