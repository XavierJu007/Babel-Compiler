package protocol

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProtocolURLBuildersAndStrictUpstreamDecoupling(t *testing.T) {
	// Empty upstream config must return empty string (never infer compiler URL).
	var empty UpstreamConfig
	if got := empty.ResolveBase("", KindOpenAI); got != "" {
		t.Fatalf("expected empty OpenAI upstream, got %q", got)
	}
	if _, err := (OpenAIAdapter{}).BuildTargetURL("", "/v1/chat/completions", ""); err == nil {
		t.Fatal("expected error for empty OpenAI upstream")
	}
	if _, err := (ResponsesAdapter{}).BuildTargetURL("", "/v1/responses", ""); err == nil {
		t.Fatal("expected error for empty Responses upstream")
	}

	if got := BuildOpenAICompletionsURL("https://api.openai.com/v1"); got != "https://api.openai.com/v1/chat/completions" {
		t.Fatalf("BuildOpenAICompletionsURL = %q", got)
	}
	if got := BuildOpenAIResponsesURL("https://api.openai.com/v1"); got != "https://api.openai.com/v1/responses" {
		t.Fatalf("BuildOpenAIResponsesURL = %q", got)
	}
	if got := BuildAnthropicMessagesURL("https://api.anthropic.com?beta=1"); got != "https://api.anthropic.com/v1/messages?beta=1" {
		t.Fatalf("BuildAnthropicMessagesURL = %q", got)
	}
	gemURL, err := BuildGeminiProxyURL("https://generativelanguage.googleapis.com", "/v1beta/models/gemini-2.5-pro:generateContent", "alt=sse")
	if err != nil || gemURL != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:generateContent?alt=sse" {
		t.Fatalf("BuildGeminiProxyURL = %q, err=%v", gemURL, err)
	}
}

func TestProtocolUsageModelAndClientDetection(t *testing.T) {
	if u := ExtractOpenAIUsage([]byte(`{"usage":{"prompt_tokens":1200,"prompt_tokens_details":{"cached_tokens":400}}}`)); u.PromptTokens != 1200 || u.CachedTokens != 400 {
		t.Fatalf("unexpected OpenAI usage: %+v", u)
	}
	if u := ExtractResponsesUsage([]byte(`{"usage":{"input_tokens":800,"input_tokens_details":{"cached_tokens":200}}}`)); u.PromptTokens != 800 || u.CachedTokens != 200 {
		t.Fatalf("unexpected Responses usage: %+v", u)
	}
	if u := ExtractAnthropicUsage([]byte(`{"usage":{"input_tokens":100,"cache_creation_input_tokens":50,"cache_read_input_tokens":300}}`)); u.PromptTokens != 450 || u.CachedTokens != 300 || u.CacheCreationTokens != 50 {
		t.Fatalf("unexpected Anthropic usage: %+v", u)
	}
	if u := ExtractGeminiUsage([]byte(`{"usageMetadata":{"promptTokenCount":950,"cachedContentTokenCount":120}}`)); u.PromptTokens != 950 || u.CachedTokens != 120 {
		t.Fatalf("unexpected Gemini usage: %+v", u)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("User-Agent", "claude-cli/1.0.24")
	if got := DetectClient(req, KindAnthropic); got != "Claude Code" {
		t.Fatalf("DetectClient = %q, want Claude Code", got)
	}

	if got := (GeminiAdapter{}).ExtractModel(nil, "/v1beta/models/gemini-2.5-pro:streamGenerateContent"); got != "gemini-2.5-pro" {
		t.Fatalf("Gemini ExtractModel = %q", got)
	}

	if !MatchesFilter("openai", "openai") || MatchesFilter("anthropic", "openai") || !MatchesFilter("responses", "openai-responses") {
		t.Fatal("MatchesFilter mismatch")
	}
}
