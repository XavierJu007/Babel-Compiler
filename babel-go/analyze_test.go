package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalyzePromptStrategiesProtectedRatioAndBreakEven(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. Short prompt -> passthrough, 0 break-even turns
	shortRes, err := analyzePrompt("禁止删除线上订单，单笔退款>=500元必须双签。", "o200k_base", nil)
	if err != nil {
		t.Fatalf("analyze short: %v", err)
	}
	if shortRes.RecommendedStrategy != "passthrough" || shortRes.EstimatedBreakEvenTurns != 0 {
		t.Fatalf("expected passthrough / 0 break-even for short prompt, got %+v", shortRes)
	}

	// 2. Pretty JSON -> local_fast with immediate lossless token savings
	prettyJSON := "{\n  \"service\": \"refund\",\n  \"max_amount\": 2000,\n  \"required_headers\": [\n    \"Authorization\",\n    \"X-Request-Id\"\n  ]\n}"
	jsonRes, err := analyzePrompt(prettyJSON, "o200k_base", nil)
	if err != nil {
		t.Fatalf("analyze pretty json: %v", err)
	}
	if jsonRes.RecommendedStrategy != "local_fast" || !jsonRes.LocalFastChanged || jsonRes.LocalFastSavedTokens <= 0 {
		t.Fatalf("expected local_fast savings on pretty JSON, got %+v", jsonRes)
	}

	// 3. Prose with code fence & coding-agent triggers -> protected ratio > 0, coding-agent suggested
	agentPrompt := strings.Repeat("Always inspect callers and unit tests before modifying any public function signature or HTTP route. Never run git reset --hard or push --force without confirmation. Keep diffs minimal, preserve docstrings, never commit API keys or JWT tokens, and report exact test counts.\n", 2) +
		"```bash\ngo test ./babel-go -count=1 -v && go vet ./...\n```\n"
	prof := Profile{
		CompilerInputUSDPer1M:  0.14,
		CompilerOutputUSDPer1M: 0.28,
		ConsumerInputUSDPer1M:  3.0,
	}
	agentRes, err := analyzePrompt(agentPrompt, "o200k_base", &prof)
	if err != nil {
		t.Fatalf("analyze coding-agent: %v", err)
	}
	if agentRes.Language != "en" || agentRes.ProtectedTokens == 0 || agentRes.ProtectedRatio <= 0 {
		t.Fatalf("expected protected fence tokens counted, got %+v", agentRes)
	}
	if len(agentRes.SuggestedDomains) == 0 || agentRes.SuggestedDomains[0].Name != "coding-agent" {
		t.Fatalf("expected coding-agent suggestion, got %+v", agentRes.SuggestedDomains)
	}
	if agentRes.RecommendedStrategy != "llm_compile" || agentRes.EstimatedBreakEvenTurns < 1 {
		t.Fatalf("expected llm_compile with positive break-even turns, got %+v", agentRes)
	}

	// 4. Heavy literal/code prompt with tiny prose -> advises local/passthrough instead of burning LLM
	codeHeavy := "Intro:\n```json\n" + strings.Repeat("{\"id\":\"item-001\",\"count\":42,\"endpoint\":\"https://api.example.com/v1/orders\"}\n", 8) + "```\n"
	heavyRes, err := analyzePrompt(codeHeavy, "o200k_base", nil)
	if err != nil {
		t.Fatalf("analyze code-heavy: %v", err)
	}
	if heavyRes.RecommendedStrategy == "llm_compile" || heavyRes.ProtectedRatio < 0.65 {
		t.Fatalf("expected high protected ratio and non-LLM recommendation, got %+v", heavyRes)
	}
}

func TestCLIAnalyzeAndHTTPAnalyzeWithoutAPIKey(t *testing.T) {
	isolateDomainIntegration(t)
	_ = os.Remove(configPath())

	// Single positional input without any saved config or API key
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"analyze", "-encoding", "o200k_base", "-json",
		"Always inspect callers before editing any signature and never run git reset --hard without confirmation. Never commit API keys or JWT secrets.",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cli analyze exit=%d err=%s", code, stderr.String())
	}
	var cliOut PromptAnalysis
	if err := json.Unmarshal(stdout.Bytes(), &cliOut); err != nil {
		t.Fatalf("decode cli analyze json: %v\nraw=%s", err, stdout.String())
	}
	if cliOut.OriginalTokens <= 0 || cliOut.MeasurementEncoding != "o200k_base" {
		t.Fatalf("unexpected cli analysis metrics: %+v", cliOut)
	}

	// -glob batch analysis
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("<!-- strip comment -->\nAlways verify unit tests and inspect callers before modifying public functions and never leak secrets.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte("{\n  \"alpha\": 1,\n  \"beta\": 2\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"analyze", "-glob", filepath.Join(dir, "*"), "-encoding", "o200k_base", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cli analyze -glob exit=%d err=%s", code, stderr.String())
	}
	var batchOut struct {
		TotalFiles          int `json:"total_files"`
		TotalOriginalTokens int `json:"total_original_tokens"`
		TotalLocalFastSaved int `json:"total_local_fast_saved"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &batchOut); err != nil {
		t.Fatalf("decode glob json: %v\nraw=%s", err, stdout.String())
	}
	if batchOut.TotalFiles != 2 || batchOut.TotalOriginalTokens <= 0 || batchOut.TotalLocalFastSaved <= 0 {
		t.Fatalf("unexpected glob batch totals: %+v", batchOut)
	}

	// HTTP POST /api/analyze (loopback, 0 LLM calls)
	req := httptest.NewRequest(http.MethodPost, "/api/analyze", strings.NewReader(`{"text":"<!-- comment -->\nRun full unit test suite and never commit secrets.","token_encoding":"o200k_base"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/analyze status=%d body=%s", rec.Code, rec.Body.String())
	}
	var httpOut PromptAnalysis
	if err := json.Unmarshal(rec.Body.Bytes(), &httpOut); err != nil {
		t.Fatalf("decode /api/analyze: %v", err)
	}
	if !httpOut.LocalFastChanged || httpOut.LocalFastSavedTokens <= 0 {
		t.Fatalf("expected lossless local preview in /api/analyze, got %+v", httpOut)
	}
}
