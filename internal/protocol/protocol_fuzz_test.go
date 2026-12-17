package protocol

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func FuzzProtocolAdaptersAndURLs(f *testing.F) {
	f.Add("https://api.openai.com/v1", "/v1/chat/completions", "stream=true", "openai", "")
	f.Add("https://api.openai.com/v1/chat/completions", "/v1/responses", "a=1&b=2", "responses", "")
	f.Add("https://api.anthropic.com", "/v1/messages", "", "anthropic", "https://relay.example.com/v1")
	f.Add("https://generativelanguage.googleapis.com/v1beta", "/v1beta/models/gemini-2.5-pro:streamGenerateContent", "alt=sse&key=abc", "gemini", "")
	f.Add("https://example.com/compatible-mode/v1", "/v1/models", "", "openai-responses", "")
	f.Add("http://127.0.0.1:8080/api/v3/", "/v1/chat/completions", "x=1", "claude", "")
	f.Add("https://example.com/\u0130/chat/completions", "/v1/models", "", "google-gemini", "")
	f.Add("not-a-url://bad host", "/v1beta/models/../secret:generateContent", "key=1", "unknown", "")
	f.Add("", "/v1beta/models/gemini-2.5-flash:generateContent", "", "all", "")

	f.Fuzz(func(t *testing.T, upstreamBase, reqPath, rawQuery, kindRaw, headerOverride string) {
		if len(upstreamBase) > 4096 || len(reqPath) > 4096 || len(rawQuery) > 4096 || len(kindRaw) > 256 || len(headerOverride) > 4096 {
			return
		}

		kind := NormalizeKind(kindRaw)
		adapter := For(kind)
		if adapter == nil {
			t.Fatalf("For(%q) returned nil", kind)
		}
		_ = adapter.Kind()
		_ = adapter.DisplayName()
		_ = adapter.MissingAuthMessage()

		// Wildcard & reflexivity invariants for MatchesFilter.
		if !MatchesFilter(kindRaw, "") || !MatchesFilter(kindRaw, "all") || !MatchesFilter(kindRaw, "ALL") {
			t.Fatalf("MatchesFilter wildcard failed for item=%q", kindRaw)
		}
		if !MatchesFilter(kindRaw, kindRaw) {
			t.Fatalf("MatchesFilter not reflexive for %q", kindRaw)
		}

		// UpstreamConfig strict empty-config decoupling invariant.
		var emptyCfg UpstreamConfig
		if got := emptyCfg.ResolveBase("", kind); got != "" {
			t.Fatalf("empty UpstreamConfig returned %q", got)
		}
		if got := emptyCfg.ConfiguredProtocols(); len(got) != 0 {
			t.Fatalf("empty UpstreamConfig.ConfiguredProtocols() = %v", got)
		}
		cfg := UpstreamConfig{
			OpenAI:    upstreamBase,
			Anthropic: upstreamBase,
			Gemini:    upstreamBase,
		}
		_ = cfg.ConfiguredProtocols()
		_ = cfg.ResolveBase(headerOverride, kind)

		// URL builders must never panic or hang.
		_ = IsAPIBasePath(reqPath)
		_ = MergeRequestQuery(upstreamBase, rawQuery)
		_ = BuildOpenAICompletionsURL(upstreamBase)
		_ = BuildOpenAIResponsesURL(upstreamBase)
		_ = BuildAnthropicMessagesURL(upstreamBase)
		_, _ = BuildGeminiProxyURL(upstreamBase, reqPath, rawQuery)
		if gotURL, err := BuildV1PassthroughURL(upstreamBase, reqPath, rawQuery); err == nil {
			if !strings.HasPrefix(gotURL, "http://") && !strings.HasPrefix(gotURL, "https://") {
				t.Fatalf("BuildV1PassthroughURL returned non-http(s) URL without error: %q (base=%q path=%q)", gotURL, upstreamBase, reqPath)
			}
		}

		// All 4 adapters' BuildTargetURL must reject empty/whitespace upstreamBase.
		adapters := []Adapter{OpenAIAdapter{}, ResponsesAdapter{}, AnthropicAdapter{}, GeminiAdapter{}}
		for _, a := range adapters {
			if _, err := a.BuildTargetURL("   \t\n ", reqPath, rawQuery); err == nil {
				t.Fatalf("%T.BuildTargetURL accepted whitespace upstreamBase", a)
			}
			_, _ = a.BuildTargetURL(upstreamBase, reqPath, rawQuery)
		}

		// Gemini path invariants.
		isGen := IsGeminiGeneratePath(reqPath)
		isStream := IsGeminiStreamGeneratePath(reqPath)
		if isStream && !isGen {
			t.Fatalf("IsGeminiStreamGeneratePath(%q)=true but IsGeminiGeneratePath=false", reqPath)
		}
		if isGen {
			if strings.Contains(reqPath, "..") {
				t.Fatalf("IsGeminiGeneratePath accepted '..': %q", reqPath)
			}
			if m := (GeminiAdapter{}).ExtractModel(nil, reqPath); m == "" {
				t.Fatalf("IsGeminiGeneratePath(%q)=true but ExtractModel returned empty", reqPath)
			}
		}

		// HasCallerAuth & DetectClient must never panic even on nil request or zero-value &http.Request{} (nil Header / nil URL).
		bareReq := &http.Request{}
		hdrOnlyReq := &http.Request{Header: http.Header{"User-Agent": {kindRaw}, "X-Title": {headerOverride}}}
		fullReq := &http.Request{
			Header: http.Header{"Authorization": {"Bearer tok"}, "User-Agent": {reqPath}},
			URL:    &url.URL{Path: reqPath, RawQuery: rawQuery},
		}
		for _, a := range adapters {
			if a.HasCallerAuth(nil) {
				t.Fatalf("%T.HasCallerAuth(nil) returned true", a)
			}
			if a.HasCallerAuth(bareReq) {
				t.Fatalf("%T.HasCallerAuth(&http.Request{}) returned true", a)
			}
			_ = a.HasCallerAuth(hdrOnlyReq)
			_ = a.HasCallerAuth(fullReq)
		}
		if DetectClient(nil, kind) == "" || DetectClient(bareReq, kind) == "" || DetectClient(hdrOnlyReq, kind) == "" {
			t.Fatalf("DetectClient returned empty string for kind=%q", kind)
		}
	})
}

func FuzzProtocolJSONExtractors(f *testing.F) {
	f.Add([]byte(`{"usage":{"prompt_tokens":1200,"prompt_tokens_details":{"cached_tokens":400}},"model":"gpt-4o"}`), "/v1/chat/completions")
	f.Add([]byte(`{"status":"completed","usage":{"input_tokens":800,"input_tokens_details":{"cached_tokens":200}},"model":"o3"}`), "/v1/responses")
	f.Add([]byte(`{"status":"failed","error":{"message":"boom"}}`), "/v1/responses")
	f.Add([]byte(`{"status":"  INCOMPLETE  "}`), "/v1/responses")
	f.Add([]byte(`{"status":"cancelled"}`), "/v1/responses")
	f.Add([]byte(`{"usage":{"input_tokens":100,"cache_creation_input_tokens":50,"cache_read_input_tokens":300},"model":"claude-3-7-sonnet"}`), "/v1/messages")
	f.Add([]byte(`{"usage":{"input_tokens":100,"cache_creation_input_tokens":-20,"cache_read_input_tokens":-30}}`), "/v1/messages")
	f.Add([]byte(`{"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":-50}}}`), "/v1/chat/completions")
	f.Add([]byte(`{"usageMetadata":{"promptTokenCount":950,"cachedContentTokenCount":-120}}`), "/v1beta/models/gemini-2.5-pro:generateContent")
	f.Add([]byte(`{"usage":{"input_tokens":9223372036854775807,"cache_read_input_tokens":10}}`), "/v1/messages")
	f.Add([]byte(`{"usage":{"prompt_tokens":1},"usage":{"prompt_tokens":2}}`), "/v1/chat/completions")
	f.Add([]byte(strings.Repeat(`{"a":`, 128)+`1`+strings.Repeat(`}`, 128)), "/v1/responses")
	f.Add([]byte("{\xff\"model\":\"bad\xfeutf8\"}"), "/v1beta/models/gemini-2.5-flash:streamGenerateContent")

	f.Fuzz(func(t *testing.T, raw []byte, reqPath string) {
		if len(raw) > 128*1024 || len(reqPath) > 2048 {
			return
		}

		adapters := []Adapter{OpenAIAdapter{}, ResponsesAdapter{}, AnthropicAdapter{}, GeminiAdapter{}}
		for _, a := range adapters {
			u := a.ExtractUsage(raw)
			if u.PromptTokens < 0 || u.CachedTokens < 0 || u.CacheCreationTokens < 0 {
				t.Fatalf("%T.ExtractUsage returned negative token count: %+v for input=%q", a, u, string(raw))
			}
			if u.PromptTokens == 0 && (u.CachedTokens != 0 || u.CacheCreationTokens != 0) {
				t.Fatalf("%T.ExtractUsage returned non-zero cache tokens with zero PromptTokens: %+v", a, u)
			}
		}

		status, isErr := ExtractResponsesOutcomeError(raw)
		if isErr {
			switch status {
			case "failed", "incomplete", "cancelled", "canceled":
			default:
				t.Fatalf("ExtractResponsesOutcomeError returned unexpected error status %q", status)
			}
		}

		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		for _, a := range adapters {
			_ = a.ExtractModel(payload, reqPath)
			_ = a.ExtractModel(nil, reqPath)
		}
	})
}
