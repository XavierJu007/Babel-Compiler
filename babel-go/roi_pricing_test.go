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
		Name:                  "ollama-vs-opus",
		CompilerInputUSDPer1M: 0,
		CompilerOutputUSDPer1M: 0,
		ConsumerInputUSDPer1M: 15.0,
		CacheReadDiscount:     0.9,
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
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"-proxy-status", "-serve", addr}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "美元 ROI:") {
		t.Fatalf("expected -proxy-status to display USD ROI line, code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}
