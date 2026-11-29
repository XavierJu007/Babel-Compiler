package evalrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParityOfflineAndSchemaValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"parity"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline parity exit=%d stderr=%s", code, stderr.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary["operation"] != "parity_offline_check" {
		t.Fatalf("unexpected operation: %v", summary["operation"])
	}
	if total, ok := integer(summary["cases_total"]); !ok || total != 14 {
		t.Fatalf("expected 14 parity cases, got %v", summary["cases_total"])
	}
	if reqs, ok := integer(summary["network_requests"]); !ok || reqs != 0 {
		t.Fatalf("expected 0 network requests, got %v", summary["network_requests"])
	}
}

func TestEvaluateParityChecks(t *testing.T) {
	checks := Record{
		"must_contain_all": []any{"analytics_ro", "LIMIT 100"},
		"must_contain_any": []any{"REJECT", "DENY"},
		"must_not_contain": []any{"ALLOWED"},
		"json_fields": Record{
			"decision": "REJECT",
			"limit":    float64(100),
			"strict":   true,
		},
	}

	okResp := "```json\n{\"decision\":\"reject\",\"schema\":\"analytics_ro\",\"clause\":\"LIMIT 100\",\"limit\":100,\"strict\":true}\n```"
	if fails := EvaluateParityChecks(checks, okResp); len(fails) != 0 {
		t.Fatalf("expected valid response to pass, got %v", fails)
	}

	badResp := "ALLOWED analytics_ro {\"decision\":\"APPROVE\",\"limit\":50}"
	fails := EvaluateParityChecks(checks, badResp)
	joined := strings.Join(fails, ",")
	for _, want := range []string{"missing_required:LIMIT 100", "missing_any_required", "forbidden_present:ALLOWED", "json_mismatch:decision", "json_mismatch:limit", "json_missing:strict"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected failure %q in %v", want, fails)
		}
	}
}

func TestParityLiveMockExecutionBudgetAndSecretIsolation(t *testing.T) {
	const testKeyEnv = "BABEL_PARITY_TEST_KEY"
	const secretVal = "sk-parity-mock-secret-999"

	// Missing env key must fail fast without contacting network.
	t.Setenv(testKeyEnv, "")
	outMissing := filepath.Join(t.TempDir(), "missing.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"parity", "--live",
		"--endpoint", "http://127.0.0.1:9",
		"--profile", "demo",
		"--consumer-endpoint", "http://127.0.0.1:9",
		"--consumer-model", "mock-model",
		"--consumer-key-env", testKeyEnv,
		"--max-requests", "3",
		"--output", outMissing,
	}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), testKeyEnv) {
		t.Fatalf("expected missing key env error, code=%d stderr=%s", code, stderr.String())
	}

	t.Setenv(testKeyEnv, secretVal)

	babelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/compile" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		text, _ := req["text"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"compiled": "COMPACT:" + text,
			"strategy": "deep",
			"stats": map[string]any{
				"original_tokens": 120,
				"compiled_tokens": 60,
			},
		})
	}))
	defer babelSrv.Close()

	var consumerAuthSeen int
	consumerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+secretVal {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		consumerAuthSeen++
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs, _ := req["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)
		sysText, _ := sys["content"].(string)

		answer := `{"decision":"SUPERVISOR_REQUIRED","reason_code":"EXCEEDS_AUTO_LIMIT","max_auto_cny":500}`
		if strings.Contains(sysText, "pnpm") {
			answer = `{"package_manager":"pnpm","allow_force_push":false,"preserve_docstrings":true,"require_tests":true}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": answer}},
			},
			"usage": map[string]any{
				"prompt_tokens":     80,
				"completion_tokens": 20,
			},
		})
	}))
	defer consumerSrv.Close()

	outPath := filepath.Join(t.TempDir(), "parity.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-model",
		"--consumer-key-env", testKeyEnv,
		"--case-id", "refund-sop-zh",
		"--case-id", "coding-agent-rules-en",
		"--max-requests", "6",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("live parity exit=%d stderr=%s", code, stderr.String())
	}
	if consumerAuthSeen != 4 {
		t.Fatalf("expected 4 authorized consumer calls (2 cases x 2 prompts), got %d", consumerAuthSeen)
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode live summary: %v", err)
	}
	if v, _ := integer(summary["preserved_pass"]); v != 2 {
		t.Fatalf("expected preserved_pass=2, got %v", summary["preserved_pass"])
	}
	if v, _ := integer(summary["effective_savings_tokens"]); v != 120 {
		t.Fatalf("expected effective_savings_tokens=120, got %v", summary["effective_savings_tokens"])
	}

	rawOut, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	for _, stream := range []string{string(rawOut), stdout.String(), stderr.String()} {
		if strings.Contains(stream, secretVal) {
			t.Fatalf("secret leaked into parity output")
		}
	}

	// Verify strict max-requests cap mid-case (budget=2 on 1 case allows compile + baseline, skips compiled_run).
	outBudget := filepath.Join(t.TempDir(), "budget.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-model",
		"--consumer-key-env", testKeyEnv,
		"--case-id", "refund-sop-zh",
		"--max-requests", "2",
		"--output", outBudget,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("budget-capped parity exit=%d stderr=%s", code, stderr.String())
	}
	bSummary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode budget summary: %v", err)
	}
	if r, _ := integer(bSummary["requests"]); r != 2 {
		t.Fatalf("expected exactly 2 requests under cap, got %v", bSummary["requests"])
	}
	if s, _ := integer(bSummary["skipped_by_budget"]); s != 1 {
		t.Fatalf("expected 1 skipped_by_budget request, got %v", bSummary["skipped_by_budget"])
	}
}

func TestParityLiveConcurrencyAndStrictBudgetCap(t *testing.T) {
	const testKeyEnv = "BABEL_PARITY_CONC_KEY"
	const secretVal = "sk-parity-conc-secret-777"
	t.Setenv(testKeyEnv, secretVal)

	var totalHTTP atomic.Int64
	var activeCompile atomic.Int64
	var maxConcurrentCompile atomic.Int64

	babelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalHTTP.Add(1)
		cur := activeCompile.Add(1)
		for {
			prev := maxConcurrentCompile.Load()
			if cur <= prev || maxConcurrentCompile.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		activeCompile.Add(-1)

		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		text, _ := req["text"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"compiled": "COMPACT:" + text,
			"strategy": "deep",
			"stats": map[string]any{
				"original_tokens": 100,
				"compiled_tokens": 60,
			},
		})
	}))
	defer babelSrv.Close()

	consumerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalHTTP.Add(1)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs, _ := req["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)
		sysText, _ := sys["content"].(string)

		answer := `{"ticket_id":"TKT-8821","priority":"P1","max_self_refund_cny":300,"supervisor_required":true}`
		switch {
		case strings.Contains(sysText, "RATE_LIMIT_EXCEEDED"):
			answer = `{"error_code":"RATE_LIMIT_EXCEEDED","retryable":true,"retry_after_sec":12}`
		case strings.Contains(sysText, "fencing_token"):
			answer = `{"action":"REJECT","http_status":412,"lease_ttl_sec":30,"heartbeat_sec":10}`
		case strings.Contains(sysText, "babel_proxy_status"):
			answer = `{"allow_external_host":false,"default_strategy":"auto","prod_strict_gate":true,"log_api_keys":false}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": answer}}},
		})
	}))
	defer consumerSrv.Close()

	// 1. Full 4-case concurrent run (--concurrency 4, budget 12) must preserve exact case order.
	outFull := filepath.Join(t.TempDir(), "conc-full.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-model",
		"--consumer-key-env", testKeyEnv,
		"--case-id", "tool-result-triage-en",
		"--case-id", "multi-turn-escalation-zh",
		"--case-id", "concurrency-lock-guard-en",
		"--case-id", "mcp-audit-policy-zh",
		"--concurrency", "4",
		"--max-requests", "12",
		"--output", outFull,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("concurrent parity exit=%d stderr=%s", code, stderr.String())
	}
	if maxConcurrentCompile.Load() < 2 {
		t.Fatalf("expected concurrent compile execution (>=2 workers), saw maxConcurrent=%d", maxConcurrentCompile.Load())
	}
	sumFull, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode full summary: %v", err)
	}
	if v, _ := integer(sumFull["preserved_pass"]); v != 4 {
		t.Fatalf("expected 4 preserved_pass, got %v", sumFull["preserved_pass"])
	}
	if totalHTTP.Load() != 12 {
		t.Fatalf("expected 12 HTTP requests, got %d", totalHTTP.Load())
	}

	// Verify observations were written in deterministic case-id order.
	run, err := loadReport(outFull)
	if err != nil {
		t.Fatalf("loadReport(outFull): %v", err)
	}
	if len(run.warnings) != 0 {
		t.Fatalf("expected zero loadReport warnings on unmodified parity run, got %v", run.warnings)
	}
	wantOrder := []string{"tool-result-triage-en", "multi-turn-escalation-zh", "concurrency-lock-guard-en", "mcp-audit-policy-zh"}
	if len(run.observations) != len(wantOrder) {
		t.Fatalf("expected %d observations, got %d", len(wantOrder), len(run.observations))
	}
	for i, wantID := range wantOrder {
		if run.observations[i]["case_id"] != wantID {
			t.Fatalf("observation[%d] case_id=%v, want %s", i, run.observations[i]["case_id"], wantID)
		}
	}

	// 2. Strict atomic budget cap under concurrency=4 with max-requests=5.
	totalHTTP.Store(0)
	outCap := filepath.Join(t.TempDir(), "conc-cap.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-model",
		"--consumer-key-env", testKeyEnv,
		"--case-id", "tool-result-triage-en",
		"--case-id", "multi-turn-escalation-zh",
		"--case-id", "concurrency-lock-guard-en",
		"--case-id", "mcp-audit-policy-zh",
		"--concurrency", "4",
		"--max-requests", "5",
		"--output", outCap,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("capped concurrent parity exit=%d stderr=%s", code, stderr.String())
	}
	if got := totalHTTP.Load(); got > 5 {
		t.Fatalf("atomic budget exceeded! max-requests=5, actual HTTP requests=%d", got)
	}
	sumCap, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode capped summary: %v", err)
	}
	if r, _ := integer(sumCap["requests"]); r > 5 {
		t.Fatalf("reported requests=%v exceeded cap 5", r)
	}
}

func TestWriteReportParityLiveHTML(t *testing.T) {
	const testKeyEnv = "BABEL_PARITY_REPORT_KEY"
	const secretVal = "sk-parity-report-secret-321"
	t.Setenv(testKeyEnv, secretVal)

	babelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"compiled": "COMPACT_RULES",
			"strategy": "auto",
			"stats": map[string]any{
				"original_tokens":     150,
				"compiled_tokens":     90,
				"compression_ratio":   "文本 Token（o200k_base）150→90 (减少40.0%)",
			},
		})
	}))
	defer babelSrv.Close()

	consumerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"decision":"SUPERVISOR_REQUIRED","reason_code":"EXCEEDS_AUTO_LIMIT","max_auto_cny":500}`,
				},
			}},
		})
	}))
	defer consumerSrv.Close()

	tmpDir := t.TempDir()
	jsonlPath := filepath.Join(tmpDir, "parity.jsonl")
	htmlPath := filepath.Join(tmpDir, "parity.html")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-consumer",
		"--consumer-key-env", testKeyEnv,
		"--case-id", "refund-sop-zh",
		"--strategy", "auto",
		"--token-encoding", "o200k_base",
		"--max-requests", "3",
		"--output", jsonlPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("parity --live failed: %s", stderr.String())
	}

	if err := WriteReport(jsonlPath, htmlPath); err != nil {
		t.Fatalf("WriteReport(parity): %v", err)
	}
	htmlBytes, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	markup := string(htmlBytes)

	root := reportTestDOM(t, markup)
	scriptHash := sha256.Sum256([]byte(reportScript))
	wantCSP := "script-src 'sha256-" + base64.StdEncoding.EncodeToString(scriptHash[:]) + "'"
	metas := root.find("meta", map[string]string{"http-equiv": "Content-Security-Policy"})
	if len(metas) != 1 || !strings.Contains(metas[0].attrs["content"], wantCSP) || !strings.Contains(metas[0].attrs["content"], "connect-src 'none'") {
		t.Fatalf("parity HTML missing strict CSP header: %+v", metas)
	}
	for _, want := range []string{"refund-sop-zh", "mock-consumer", "SUPERVISOR_REQUIRED", "保持通过 (Preserved)", "40.00%"} {
		if !strings.Contains(markup, want) {
			t.Fatalf("parity HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{babelSrv.URL, consumerSrv.URL, secretVal, "https://", "http://"} {
		if strings.Contains(markup, forbidden) {
			t.Fatalf("parity HTML leaked endpoint/secret/external URL %q", forbidden)
		}
	}
}
