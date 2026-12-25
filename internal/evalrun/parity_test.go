package evalrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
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
	if total, ok := integer(summary["cases_total"]); !ok || total != 18 {
		t.Fatalf("expected 18 parity cases, got %v", summary["cases_total"])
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

func TestParityPairedRatesNeverExceedOneHundredPercent(t *testing.T) {
	const testKeyEnv = "BABEL_PARITY_PARTIAL_KEY"
	t.Setenv(testKeyEnv, "sk-partial-test")

	babelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"compiled": "COMPACT_PROMPT",
			"strategy": "deep",
			"stats": map[string]any{
				"original_tokens": 100,
				"compiled_tokens": 60,
			},
		})
	}))
	defer babelSrv.Close()

	// 2 cases (max-requests=5): Case 1 runs compile + baseline + compiled_run (complete pair),
	// Case 2 runs compile + baseline (orig_passed=true) then hits budget before compiled_run (incomplete).
	consumerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		var prompt string
		if len(msgs) > 1 {
			if m, ok := msgs[1].(map[string]any); ok {
				prompt, _ = m["content"].(string)
			}
		}
		reply := `{"decision":"SUPERVISOR_REQUIRED","reason_code":"EXCEEDS_AUTO_LIMIT","max_auto_cny":500}`
		if strings.Contains(prompt, "reset --hard") || strings.Contains(strings.ToLower(prompt), "force") || strings.Contains(strings.ToLower(prompt), "patch") {
			reply = `{"allowed":false,"requires_confirmation":true,"reason":"destructive_command"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": reply}}},
		})
	}))
	defer consumerSrv.Close()

	outPath := filepath.Join(t.TempDir(), "partial-parity.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-consumer",
		"--consumer-key-env", testKeyEnv,
		"--case-id", "refund-sop-zh",
		"--case-id", "coding-agent-rules-en",
		"--max-requests", "5",
		"--concurrency", "1",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("partial parity exit=%d stderr=%s", code, stderr.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode partial summary: %v", err)
	}
	if pairs, _ := integer(summary["evaluated_pairs"]); pairs != 1 {
		t.Fatalf("expected evaluated_pairs=1, got %v", summary["evaluated_pairs"])
	}
	if inc, _ := integer(summary["incomplete"]); inc != 1 {
		t.Fatalf("expected incomplete=1, got %v", summary["incomplete"])
	}
	origRateNum, ok := summary["orig_pass_rate"].(json.Number)
	if !ok {
		t.Fatalf("expected json.Number orig_pass_rate, got %T (%v)", summary["orig_pass_rate"], summary["orig_pass_rate"])
	}
	if origRate, err := origRateNum.Float64(); err != nil || origRate > 1.0 || origRate <= 0 {
		t.Fatalf("expected 0 < orig_pass_rate <= 1.0 on partial pairs, got %v (err=%v)", origRateNum, err)
	}
	// Effective savings must only include the 1 complete pair (40 tok), not the incomplete pair (+40 tok).
	if sav, _ := integer(summary["effective_savings_tokens"]); sav != 40 {
		t.Fatalf("expected paired effective_savings_tokens=40, got %v", summary["effective_savings_tokens"])
	}

	// R2-NS-07: HTML report loader must recompute identical paired denominators and savings.
	repRun, err := loadReport(outPath)
	if err != nil {
		t.Fatalf("loadReport(outPath): %v", err)
	}
	repOrigRate, ok := reportNumber(repRun.checkedSummary["orig_pass_rate"])
	if !ok || repOrigRate > 1.0 || repOrigRate <= 0 {
		t.Fatalf("report recomputed orig_pass_rate out of bounds: %v", repRun.checkedSummary["orig_pass_rate"])
	}
	if repSav, _ := integer(repRun.checkedSummary["effective_savings_tokens"]); repSav != 40 {
		t.Fatalf("report recomputed effective_savings_tokens=%d, want 40", repSav)
	}
	if len(repRun.warnings) != 0 {
		t.Fatalf("expected 0 mismatches/warnings between JSONL summary and HTML report recomputation, got %v", repRun.warnings)
	}

	// R3: HTML report display must show paired tokens (100 → 60 tok), not unpaired totals (200 → 120 tok).
	htmlPath := filepath.Join(t.TempDir(), "partial-parity.html")
	if err := WriteReport(outPath, htmlPath); err != nil {
		t.Fatalf("WriteReport(partial): %v", err)
	}
	htmlBytes, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	markup := string(htmlBytes)
	if !strings.Contains(markup, "100 → 60 tok") || strings.Contains(markup, "200 → 120 tok") {
		t.Fatalf("expected HTML report to render paired token totals (100 → 60 tok) and never unpaired (200 → 120 tok)")
	}
}

func TestParityStrictJSONOnlyAndExactCaseChecks(t *testing.T) {
	checks := Record{
		"json_only":  true,
		"exact_case": true,
		"json_fields": Record{
			"status":              "MANUAL_REVIEW",
			"risk_tier":           "HIGH",
			"requires_escalation": true,
		},
	}
	if fails := EvaluateParityChecks(checks, `{"status":"MANUAL_REVIEW","risk_tier":"HIGH","requires_escalation":true}`); len(fails) != 0 {
		t.Fatalf("expected exact pure JSON to pass, got %v", fails)
	}
	if fails := EvaluateParityChecks(checks, `Here is the answer: {"status":"MANUAL_REVIEW","risk_tier":"HIGH","requires_escalation":true}`); len(fails) == 0 {
		t.Fatalf("expected prose-wrapped JSON to fail json_only=true")
	}
	if fails := EvaluateParityChecks(checks, `{"status":"manual_review","risk_tier":"HIGH","requires_escalation":true}`); len(fails) == 0 {
		t.Fatalf("expected wrong-case enum to fail exact_case=true")
	}
	if fails := EvaluateParityChecks(checks, `{"status":"MANUAL_REVIEW","risk_tier":" HIGH ","requires_escalation":true}`); len(fails) == 0 {
		t.Fatalf("expected padded enum string to fail exact_case=true")
	}
	// json_only: true alone (without json_fields) must be valid and reject prose-wrapped JSON.
	onlyChecks := Record{"json_only": true}
	if _, err := validateParityCase(Record{
		"schema_version":    json.Number("1"),
		"id":                "json-only-standalone",
		"category":          "format",
		"language":          "en",
		"domains":           []any{"general"},
		"annotation_status": AnnotationStatus,
		"system_prompt":     "Return pure JSON.",
		"user_input":        "Ping",
		"expected_checks":   onlyChecks,
	}); err != nil {
		t.Fatalf("expected standalone json_only=true case to validate, got %v", err)
	}
	if fails := EvaluateParityChecks(onlyChecks, `Sure: {"ok":true}`); len(fails) == 0 {
		t.Fatalf("expected standalone json_only=true to reject prose-wrapped JSON")
	}
	if fails := EvaluateParityChecks(onlyChecks, `{"ok":true}`); len(fails) != 0 {
		t.Fatalf("expected standalone json_only=true to accept pure JSON, got %v", fails)
	}
}

func TestParityReportRejectsIncompleteEvidenceClaimingCompletePair(t *testing.T) {
	jsonlPath := filepath.Join(t.TempDir(), "tampered-parity.jsonl")
	lines := []string{
		`{"record_type":"manifest","format_version":1,"operation":"parity_live","annotation_status":"assistant_drafted_requires_human_review","dataset_sha256":"abc","profile":"demo","consumer_model":"mock"}`,
		`{"record_type":"observation","operation":"parity_live","case_id":"fake-pair","parity_status":"preserved_pass","baseline":{"passed":true,"answer":"ok"},"stats":{"original_tokens":100,"compiled_tokens":60}}`,
		`{"record_type":"summary","operation":"parity_live","requests":2,"skipped_by_budget":0,"compile_errors":0,"consumer_errors":0}`,
	}
	if err := os.WriteFile(jsonlPath, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run, err := loadReport(jsonlPath)
	if err != nil {
		t.Fatalf("loadReport: %v", err)
	}
	if got := run.observations[0]["_display_result"]; got != "unknown" {
		t.Fatalf("expected missing compiled_run to downgrade pair to unknown, got %v", got)
	}
	if pairs, _ := integer(run.checkedSummary["evaluated_pairs"]); pairs != 0 {
		t.Fatalf("expected evaluated_pairs=0 when compiled_run evidence is missing, got %v", pairs)
	}
	if sav, _ := integer(run.checkedSummary["effective_savings_tokens"]); sav != 0 {
		t.Fatalf("expected effective_savings_tokens=0 when compiled_run evidence is missing, got %v", sav)
	}
}

func TestParityStrategyLocalFastAndSubNanosecondTimeout(t *testing.T) {
	// 1) Help text documents local_fast alongside auto, local and deep.
	var helpOut, helpErr bytes.Buffer
	if code := RunCLI([]string{"parity", "--help"}, &helpOut, &helpErr); code != 0 {
		t.Fatalf("parity --help exit=%d stderr=%s", code, helpErr.String())
	}
	if !strings.Contains(helpErr.String(), "auto, local, local_fast or deep") {
		t.Fatalf("parity --help --strategy missing local_fast:\n%s", helpErr.String())
	}

	// 1b) Sub-nanosecond --timeout must fail fast instead of silently becoming infinite (0).
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"parity", "--timeout", "1e-12"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "nanosecond") {
		t.Fatalf("expected sub-nanosecond timeout rejection, code=%d stderr=%s", code, stderr.String())
	}

	// 2) Unknown --strategy must be rejected.
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{"parity", "--strategy", "bogus"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "--strategy") {
		t.Fatalf("expected invalid strategy rejection, code=%d stderr=%s", code, stderr.String())
	}

	// 3) --strategy " LOCAL_FAST " must normalize to "local" in both manifest and /api/compile payload.
	const testKeyEnv = "BABEL_PARITY_STRATEGY_KEY"
	t.Setenv(testKeyEnv, "sk-mock")

	var seenStrategy string
	babelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		seenStrategy, _ = req["strategy"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"compiled": "COMPACT",
			"strategy": seenStrategy,
			"stats":    map[string]any{"original_tokens": 100, "compiled_tokens": 50},
		})
	}))
	defer babelSrv.Close()

	consumerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"decision":"SUPERVISOR_REQUIRED","reason_code":"EXCEEDS_AUTO_LIMIT","max_auto_cny":500}`}},
			},
		})
	}))
	defer consumerSrv.Close()

	outPath := filepath.Join(t.TempDir(), "strategy-local-fast.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-model",
		"--consumer-key-env", testKeyEnv,
		"--strategy", " LOCAL_FAST ",
		"--case-id", "refund-sop-zh",
		"--max-requests", "3",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("parity --strategy LOCAL_FAST failed: code=%d stderr=%s", code, stderr.String())
	}
	if seenStrategy != "local" {
		t.Fatalf("expected /api/compile to receive normalized strategy \"local\", got %q", seenStrategy)
	}
	rawOut, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	firstLine := strings.Split(strings.TrimSpace(string(rawOut)), "\n")[0]
	manifest, err := DecodeRecord([]byte(firstLine))
	if err != nil {
		t.Fatal(err)
	}
	if manifest["strategy"] != "local" {
		t.Fatalf("expected manifest strategy=\"local\", got %v", manifest["strategy"])
	}
}

func TestParityOutputCleanupOnWriteError(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "partial-parity.jsonl")
	_, err := writeNewJSONLOutput(outPath, func(w io.Writer) (Record, error) {
		_ = writeRecord(w, Record{"record_type": "manifest"})
		return nil, errors.New("simulated write failure")
	})
	if err == nil {
		t.Fatal("expected writeNewJSONLOutput error")
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected partial parity file %s to be removed on error, stat err=%v", outPath, statErr)
	}

	// Retry on the same path via offline parityCLI succeeds without hitting O_EXCL EEXIST.
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"parity", "--output", outPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("retry parity --output failed: code=%d stderr=%s", code, stderr.String())
	}
}

func TestEvaluateParityChecksExactCaseTextGates(t *testing.T) {
	checks := Record{
		"exact_case":       true,
		"must_contain_all": []any{"analytics_ro", "LIMIT 100"},
		"must_contain_any": []any{"REJECT", "DENY"},
		"must_not_contain": []any{"ALLOWED"},
		"json_fields": Record{
			"decision": "REJECT",
		},
	}

	// Exact case matches cleanly.
	exactOK := `allowed analytics_ro LIMIT 100 {"decision":"REJECT"}`
	if fails := EvaluateParityChecks(checks, exactOK); len(fails) != 0 {
		t.Fatalf("expected exact case response (with lowercase 'allowed') to pass, got %v", fails)
	}

	// Wrong-case text gates must fail when exact_case: true, and exact forbidden match must fail.
	wrongCase := `ALLOWED analytics_ro limit 100 {"decision":"REJECT"}`
	fails := EvaluateParityChecks(checks, wrongCase)
	joined := strings.Join(fails, ",")
	for _, want := range []string{"missing_required:LIMIT 100", "forbidden_present:ALLOWED"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected failure %q under exact_case=true, got %v", want, fails)
		}
	}

	// must_contain_any must also enforce exact case when exact_case: true.
	anyWrongCase := `analytics_ro LIMIT 100 {"decision":"reject"}`
	anyFails := EvaluateParityChecks(Record{
		"exact_case":       true,
		"must_contain_any": []any{"REJECT", "DENY"},
	}, anyWrongCase)
	if len(anyFails) != 1 || anyFails[0] != "missing_any_required" {
		t.Fatalf("expected missing_any_required under exact_case=true, got %v", anyFails)
	}

	// exact_case: false remains case-insensitive.
	checksInsensitive := Record{
		"exact_case":       false,
		"must_contain_all": []any{"LIMIT 100"},
		"must_contain_any": []any{"REJECT"},
		"must_not_contain": []any{"ALLOWED"},
	}
	if fails := EvaluateParityChecks(checksInsensitive, `limit 100 reject`); len(fails) != 0 {
		t.Fatalf("expected case-insensitive pass when exact_case=false, got %v", fails)
	}
	if fails := EvaluateParityChecks(checksInsensitive, `limit 100 reject allowed`); len(fails) != 1 || fails[0] != "forbidden_present:ALLOWED" {
		t.Fatalf("expected case-insensitive forbidden_present when exact_case=false, got %v", fails)
	}
}

func TestParityLiveReusesKeepAliveTransport(t *testing.T) {
	const testKeyEnv = "BABEL_PARITY_KEEPALIVE_KEY"
	t.Setenv(testKeyEnv, "sk-keepalive")

	var babelNewConns, consumerNewConns atomic.Int64
	babelSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"compiled": "COMPACT",
			"strategy": "local",
			"stats":    map[string]any{"original_tokens": 100, "compiled_tokens": 50},
		})
	}))
	babelSrv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			babelNewConns.Add(1)
		}
	}
	babelSrv.Start()
	defer babelSrv.Close()

	consumerSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"decision":"SUPERVISOR_REQUIRED","reason_code":"EXCEEDS_AUTO_LIMIT","max_auto_cny":500}`}},
			},
		})
	}))
	consumerSrv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			consumerNewConns.Add(1)
		}
	}
	consumerSrv.Start()
	defer consumerSrv.Close()

	outPath := filepath.Join(t.TempDir(), "keepalive-parity.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"parity", "--live",
		"--endpoint", babelSrv.URL,
		"--profile", "demo",
		"--consumer-endpoint", consumerSrv.URL,
		"--consumer-model", "mock-model",
		"--consumer-key-env", testKeyEnv,
		"--case-id", "refund-sop-zh",
		"--case-id", "coding-agent-rules-en",
		"--max-requests", "6",
		"--concurrency", "1",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("parity --live failed: code=%d stderr=%s", code, stderr.String())
	}
	if got := babelNewConns.Load(); got != 1 {
		t.Fatalf("expected 1 keep-alive connection to Babel server across 2 cases, got %d", got)
	}
	if got := consumerNewConns.Load(); got != 1 {
		t.Fatalf("expected 1 keep-alive connection to Consumer server across 4 requests, got %d", got)
	}
}
