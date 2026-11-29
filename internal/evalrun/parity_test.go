package evalrun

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
	if total, ok := integer(summary["cases_total"]); !ok || total != 10 {
		t.Fatalf("expected 10 parity cases, got %v", summary["cases_total"])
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
