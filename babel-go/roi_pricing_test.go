package main

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateProfilePricingBoundaries(t *testing.T) {
	if err := validateProfilePricing(0, 0, 15.0, 0.9); err != nil {
		t.Fatalf("valid pricing rejected: %v", err)
	}
	for _, tc := range []struct {
		name                             string
		compIn, compOut, consIn, disc    float64
	}{
		{"negative_comp_in", -0.1, 0, 10, 0},
		{"negative_comp_out", 0, -1, 10, 0},
		{"negative_cons_in", 0, 0, -5, 0},
		{"negative_discount", 0, 0, 10, -0.01},
		{"discount_over_one", 0, 0, 10, 1.05},
		{"nan_price", math.NaN(), 0, 10, 0},
		{"inf_price", 0, math.Inf(1), 10, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateProfilePricing(tc.compIn, tc.compOut, tc.consIn, tc.disc); err == nil {
				t.Fatalf("expected invalid pricing error for %s", tc.name)
			}
		})
	}
}

func TestCostWeightedROICalculationAndConfigRoundTrip(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	// Scenarios 1 & 2 exercise the legacy metrics-fallback ROI calculation when sessionLedger is unavailable (nil).
	origSessionLedger := sessionLedger
	sessionLedger = nil
	t.Cleanup(func() { sessionLedger = origSessionLedger })

	proxyMetrics.adoptedSavedTokensTotal.Store(0)
	proxyMetrics.compilerCallsTotal.Store(0)
	proxyMetrics.compilerPromptTokensTotal.Store(0)
	proxyMetrics.compilerCompletionTokensTotal.Store(0)
	proxyMetrics.upstreamCachedTokensTotal.Store(0)

	// Scenario 1: Free local compiler (Ollama $0) spends 1000 tokens to save 200 tokens
	// on $15/1M consumer. Raw net tokens is -800, yet net USD ROI is strictly positive (+$0.003).
	proxyMetrics.adoptedSavedTokensTotal.Store(200)
	proxyMetrics.compilerCallsTotal.Store(2)
	proxyMetrics.compilerPromptTokensTotal.Store(700)
	proxyMetrics.compilerCompletionTokensTotal.Store(300)
	proxyMetrics.upstreamCachedTokensTotal.Store(500)

	freeCompProf := Profile{
		Name:                   "ollama-vs-opus",
		Model:                  "ollama/qwen2.5:7b",
		CompilerInputUSDPer1M:  0,
		CompilerOutputUSDPer1M: 0,
		ConsumerInputUSDPer1M:  15.0,
		CacheReadDiscount:      0.9,
	}
	freeROI := proxyROISummaryForProfile(freeCompProf)
	if freeROI["pricing_configured"] != true || freeROI["break_even_reached"] != false || freeROI["cost_break_even_reached"] != true {
		t.Fatalf("unexpected free-compiler USD ROI break-even flags: %+v", freeROI)
	}
	if freeROI["roi_multiple"] != nil {
		t.Fatalf("expected nil roi_multiple when compiler cost is $0, got %v", freeROI["roi_multiple"])
	}
	// gross saved = 200 * 15 / 1e6 = 0.003; cache saved = 500 * 15 * 0.9 / 1e6 = 0.00675 (tracked separately); combined = 0.00975
	if got := freeROI["net_saved_usd"].(float64); math.Abs(got-0.003) > 1e-9 {
		t.Fatalf("expected Babel-only net_saved_usd=0.003, got %v", got)
	}
	if got := freeROI["upstream_cache_saved_usd"].(float64); math.Abs(got-0.00675) > 1e-9 {
		t.Fatalf("expected upstream_cache_saved_usd=0.00675, got %v", got)
	}
	if got := freeROI["combined_saved_usd"].(float64); math.Abs(got-0.00975) > 1e-9 {
		t.Fatalf("expected combined_saved_usd=0.00975, got %v", got)
	}

	// Scenario 2: Cheap DeepSeek compiler ($0.20/1M in, $0.60/1M out) vs $10/1M consumer.
	paidProf := Profile{
		CompilerInputUSDPer1M:  0.20,
		CompilerOutputUSDPer1M: 0.60,
		ConsumerInputUSDPer1M:  10.0,
		CacheReadDiscount:      0.5,
	}
	paidROI := proxyROISummaryForProfile(paidProf)
	// comp cost = (700*0.2 + 300*0.6)/1e6 = 0.00032
	// gross = 200*10/1e6 = 0.002; Babel-only mult = 0.002 / 0.00032 = 6.25
	if got := paidROI["compiler_cost_usd"].(float64); math.Abs(got-0.00032) > 1e-9 {
		t.Fatalf("expected compiler_cost_usd=0.00032, got %v", got)
	}
	if mult, ok := paidROI["roi_multiple"].(float64); !ok || math.Abs(mult-6.25) > 0.01 {
		t.Fatalf("expected Babel-only roi_multiple ~6.25, got %v", paidROI["roi_multiple"])
	}

	// Zero-adoption guard (NS-06): provider prompt cache alone must NEVER mark Babel break-even.
	proxyMetrics.adoptedSavedTokensTotal.Store(0)
	proxyMetrics.compilerPromptTokensTotal.Store(0)
	proxyMetrics.compilerCompletionTokensTotal.Store(0)
	proxyMetrics.upstreamCachedTokensTotal.Store(5000)
	zeroAdoptROI := proxyROISummaryForProfile(freeCompProf)
	if zeroAdoptROI["cost_break_even_reached"] != false || zeroAdoptROI["net_saved_usd"].(float64) != 0 {
		t.Fatalf("expected zero-adoption session not to claim break-even from upstream caching: %+v", zeroAdoptROI)
	}

	// Scenario 3: Save pricing via /api/config + CLI -proxy-status displays USD ROI cleanly.
	sessionLedger = origSessionLedger
	srv := httptest.NewUnstartedServer(nil)
	handler, err := newServerHandler(srv.Listener.Addr().String())
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	srv.Config.Handler = handler
	srv.Start()
	defer srv.Close()

	saveBody := `{"action":"save","profile_name":"priced","base_url":"https://api.openai.com/v1","api_key":"k","model":"gpt-4o-mini","compiler_input_usd_per_1m":0.15,"compiler_output_usd_per_1m":0.60,"consumer_input_usd_per_1m":15.0,"cache_read_discount":0.9}`
	postRes, err := srv.Client().Post(srv.URL+"/api/config", "application/json", strings.NewReader(saveBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = postRes.Body.Close()
	if postRes.StatusCode != http.StatusOK {
		t.Fatalf("save pricing config failed: %d", postRes.StatusCode)
	}

	// Reject negative price via /api/config.
	badRes, err := srv.Client().Post(srv.URL+"/api/config", "application/json", strings.NewReader(`{"action":"save","profile_name":"priced","consumer_input_usd_per_1m":-1}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = badRes.Body.Close()
	if badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected negative price 400, got %d", badRes.StatusCode)
	}

	// Verify /healthz exposes cost-weighted ROI and -proxy-status formats it.
	healthRes, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	var healthDoc map[string]any
	_ = json.NewDecoder(healthRes.Body).Decode(&healthDoc)
	_ = healthRes.Body.Close()
	if roiMap, ok := healthDoc["roi"].(map[string]any); !ok || roiMap["pricing_configured"] != true {
		t.Fatalf("expected pricing_configured=true in /healthz roi, got %#v", healthDoc["roi"])
	}

	addr := strings.TrimPrefix(srv.URL, "http://")
	t.Setenv("BABEL_LANG", "zh")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"-proxy-status", "-serve", addr}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "美元 ROI:") {
		t.Fatalf("expected -proxy-status to display USD ROI line, code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}

func TestEstimateModelPricing2025_2026AndLongestPrefix(t *testing.T) {
	cases := []struct {
		name         string
		model        string
		wantOK       bool
		wantIn       float64
		wantOut      float64
		wantDiscount float64
	}{
		// Anthropic 4.x & 3.x + longest-prefix disambiguation
		{"opus-4-5", "claude-opus-4-5", true, 5.00, 25.00, 0.90},
		{"opus-4-5-dated-provider", "Anthropic/claude-opus-4-5-20251101", true, 5.00, 25.00, 0.90},
		{"opus-4-1", "claude-opus-4-1-20250805", true, 15.00, 75.00, 0.90},
		{"opus-4", "claude-opus-4-20250514", true, 15.00, 75.00, 0.90},
		{"sonnet-4-5", "anthropic/claude-sonnet-4-5-20250929", true, 3.00, 15.00, 0.90},
		{"sonnet-4", "claude-sonnet-4-20250514", true, 3.00, 15.00, 0.90},
		{"haiku-4-5", "claude-haiku-4-5-20251001", true, 1.00, 5.00, 0.90},
		{"claude-3-7-sonnet", "claude-3-7-sonnet-20250219", true, 3.00, 15.00, 0.90},
		{"claude-3-5-sonnet", "claude-3-5-sonnet-20241022", true, 3.00, 15.00, 0.90},
		{"claude-3-5-haiku", "claude-3-5-haiku-20241022", true, 0.80, 4.00, 0.90},
		{"claude-3-opus", "claude-3-opus-20240229", true, 15.00, 75.00, 0.90},
		{"claude-3-haiku", "claude-3-haiku-20240307", true, 0.25, 1.25, 0.90},

		// OpenAI GPT-5, 4.1, 4o, o-series + mini/nano disambiguation
		{"gpt-5", "openai/gpt-5-2025-08-07", true, 1.25, 10.00, 0.90},
		{"gpt-5-mini", "gpt-5-mini-2025-08-07", true, 0.25, 2.00, 0.90},
		{"gpt-5-nano", "gpt-5-nano", true, 0.05, 0.40, 0.90},
		{"gpt-4.1", "gpt-4.1-2025-04-14", true, 2.00, 8.00, 0.75},
		{"gpt-4.1-mini", "gpt-4.1-mini-2025-04-14", true, 0.40, 1.60, 0.75},
		{"gpt-4.1-nano", "gpt-4.1-nano", true, 0.10, 0.40, 0.75},
		{"gpt-4o", "gpt-4o-2024-11-20", true, 2.50, 10.00, 0.50},
		{"gpt-4o-latest", "openai/gpt-4o:latest", true, 2.50, 10.00, 0.50},
		{"gpt-4o-mini", "gpt-4o-mini-2024-07-18", true, 0.15, 0.60, 0.50},
		{"o3", "o3-2025-04-16", true, 2.00, 8.00, 0.75},
		{"o3-mini", "o3-mini-2025-01-31", true, 1.10, 4.40, 0.50},
		{"o4-mini", "o4-mini-2025-04-16", true, 1.10, 4.40, 0.75},

		// Google Gemini 3, 2.5, 2.0
		{"gemini-3-pro", "google/gemini-3-pro-preview", true, 2.00, 12.00, 0.90},
		{"gemini-3-flash", "gemini-3-flash", true, 0.50, 3.00, 0.90},
		{"gemini-2.5-pro", "models/gemini-2.5-pro", true, 1.25, 10.00, 0.90},
		{"gemini-2.5-flash", "gemini-2.5-flash-preview-05-20", true, 0.30, 2.50, 0.90},
		{"gemini-2.5-flash-lite", "gemini-2.5-flash-lite-preview-06-17", true, 0.10, 0.40, 0.90},
		{"gemini-2.0-flash", "gemini-2.0-flash-001", true, 0.10, 0.40, 0.75},

		// DeepSeek
		{"deepseek-chat", "deepseek/deepseek-chat:latest", true, 0.28, 0.42, 0.90},
		{"deepseek-reasoner", "deepseek-reasoner", true, 0.55, 2.19, 0.75},

		// Qwen3 local $0 vs API tiers
		{"qwen3-ollama-local", "ollama/qwen3:8b", true, 0.0, 0.0, 0.0},
		{"qwen3-tag-local", "qwen3:latest", true, 0.0, 0.0, 0.0},
		{"qwen3-coder-local-tag", "qwen3-coder:30b", true, 0.0, 0.0, 0.0},
		{"qwen3-quant-local", "qwen3-8b-q4_k_m", true, 0.0, 0.0, 0.0},
		{"qwen3-max-api", "qwen/qwen3-max", true, 1.20, 6.00, 0.80},
		{"qwen3-plus-api", "qwen3-plus", true, 0.40, 1.20, 0.80},
		{"qwen3-flash-api", "qwen3-flash", true, 0.05, 0.40, 0.80},
		{"qwen3-coder-api", "qwen3-coder-plus", true, 1.00, 5.00, 0.80},
		{"qwen3-235b-api", "qwen/qwen3-235b-a22b", true, 0.22, 0.88, 0.80},
		{"qwen3-free-tag", "qwen/qwen3-235b-a22b:free", true, 0.0, 0.0, 0.0},

		// Boundary & unknown guards
		{"empty", "   ", false, 0, 0, 0},
		{"unknown", "acme-custom-v9", false, 0, 0, 0},
		{"prefix-boundary-o30", "o30-experimental", false, 0, 0, 0},
		{"prefix-boundary-gpt-50", "gpt-50-preview", false, 0, 0, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := estimateModelPricing(tc.model)
			if ok != tc.wantOK {
				t.Fatalf("estimateModelPricing(%q) ok=%v; want %v (got=%+v)", tc.model, ok, tc.wantOK, got)
			}
			if !tc.wantOK {
				return
			}
			if math.Abs(got.InputUSDPer1M-tc.wantIn) > 1e-9 ||
				math.Abs(got.OutputUSDPer1M-tc.wantOut) > 1e-9 ||
				math.Abs(got.CacheReadDiscount-tc.wantDiscount) > 1e-9 {
				t.Fatalf("estimateModelPricing(%q) = %+v; want in=%.4f out=%.4f disc=%.2f",
					tc.model, got, tc.wantIn, tc.wantOut, tc.wantDiscount)
			}
		})
	}
}
