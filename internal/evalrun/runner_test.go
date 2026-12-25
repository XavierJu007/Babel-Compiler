package evalrun

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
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

func runnerStats() Record {
	return Record{"original_tokens": 30, "compiled_tokens": 20, "measurement_kind": "exact",
		"measurement_source": "fixture_encoding", "measurement_scope": "text",
		"measurement_encoding": "o200k_base", "measurement_version": "fixture"}
}

func runnerReceipt(status string) Record {
	issues := []any{}
	if status == "failed" {
		issues = append(issues, "changed condition")
	}
	return Record{"validation": Record{"status": status, "method": "llm_compare", "policy_version": ComparePolicy, "issues": issues}}
}

func invokeRunner(t *testing.T, args ...string) (int, Record, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := RunCLI(args, &stdout, &stderr)
	var summary Record
	if stdout.Len() > 0 {
		var err error
		summary, err = DecodeRecord(stdout.Bytes())
		if err != nil {
			t.Fatalf("CLI output is not one JSON object: %s (%v)", stdout.String(), err)
		}
	}
	return code, summary, stderr.String()
}

func readRunnerRecords(t *testing.T, path string) []Record {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	records := []Record{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	for scanner.Scan() {
		record, err := DecodeRecord(scanner.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func liveArgs(endpoint, operation, output string, budget int) []string {
	return []string{"--live", operation, "--endpoint", endpoint, "--profile", "explicit-compiler",
		"--limit", "1", "--max-requests", fmt.Sprint(budget), "--output", output}
}

func readRunnerRequest(t *testing.T, r *http.Request) Record {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return nil
	}
	body, err := DecodeRecord(raw)
	if err != nil {
		t.Error(err)
	}
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "" {
		t.Errorf("unexpected method/credentials: %s", r.Method)
	}
	for _, forbidden := range []string{"api_key", "expected_relations", "valid_candidate", "invalid_candidates", "reason", "draft_expected_validation"} {
		if _, exists := body[forbidden]; exists {
			t.Errorf("draft labels or credentials sent upstream: %s", forbidden)
		}
	}
	return body
}

func TestRunnerDefaultsToOfflineEmbeddedCases(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	t.Setenv("BABEL_BASE_URL", server.URL)
	t.Setenv("BABEL_API_KEY", "must-not-be-read")
	code, summary, stderr := invokeRunner(t)
	if code != 0 || stderr != "" || summary["operation"] != "offline_structure_check" || calls.Load() != 0 {
		t.Fatalf("unexpected offline behavior: %d %v %s", code, summary, stderr)
	}
	for key, want := range map[string]int64{"cases": 38, "invalid_candidates": 76, "network_requests": 0} {
		if n, ok := integer(summary[key]); !ok || n != want {
			t.Fatalf("%s=%v", key, summary[key])
		}
	}
	if summary["semantic_quality"] != "not_evaluated" {
		t.Fatal("offline result claimed semantic quality")
	}
}

func TestRunnerRejectsIncompleteLiveOptionsBeforeRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	for _, missing := range []string{"--endpoint", "--profile", "--max-requests", "--output"} {
		args := liveArgs(server.URL, "pipeline", filepath.Join(t.TempDir(), "run.jsonl"), 2)
		for i, arg := range args {
			if arg == missing {
				args = append(args[:i], args[i+2:]...)
				break
			}
		}
		if code, _, _ := invokeRunner(t, args...); code != 1 {
			t.Fatalf("accepted missing %s", missing)
		}
	}
	for _, args := range [][]string{
		{"--endpoint", server.URL}, {"--reader-profile="}, {"--max-requests", "1"},
		{"--timeout", "NaN"}, {"--timeout", "+Inf"}, {"--timeout", "1e-10"},
		{"--timeout", "1e20"}, {"--limit", "0"}, {"--case-id", "unknown"},
		{"--mode", "private-codebook"}, {"--token-encoding", "auto"},
	} {
		if code, _, _ := invokeRunner(t, args...); code != 1 {
			t.Fatalf("accepted invalid options: %v", args)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid options made a request")
	}
}

func TestRunnerAcceptsLegacyBuiltinModeSpellings(t *testing.T) {
	for _, mode := range []string{"", "standard.md", " code-audit.md ", "mixed.md", "en-terse"} {
		if code, _, stderr := invokeRunner(t, "--mode", mode, "--timeout", "1e-9"); code != 0 {
			t.Fatalf("rejected builtin spelling %q: %s", mode, stderr)
		}
	}
}

func TestPipelineForwardsActualCandidateAndComparatorProfile(t *testing.T) {
	candidate := "  generated α → \x60user_id\x60\n\"two  spaces\"\n"
	var requests []Record
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, readRunnerRequest(t, r))
		routes = append(routes, r.URL.Path)
		if r.URL.Path == "/api/compile" {
			writeRecord(w, Record{"compiled": candidate, "stats": runnerStats(), "usage": Record{"prompt_tokens": 1000}})
			return
		}
		writeRecord(w, runnerReceipt("passed"))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "run.jsonl")
	args := append(liveArgs(server.URL, "pipeline", path, 2),
		"--validation-profile", "explicit-checker", "--token-encoding", "o200k_base")
	code, summary, stderr := invokeRunner(t, args...)
	if code != 0 || stderr != "" || len(requests) != 2 {
		t.Fatalf("pipeline failed: %d %s, requests=%d", code, stderr, len(requests))
	}
	if routes[0] != "/api/compile" || routes[1] != "/api/validate" ||
		requests[1]["candidate"] != candidate || requests[1]["profile"] != "explicit-checker" ||
		requests[0]["mode"] != "mixed" || requests[0]["no_cache"] != true ||
		requests[0]["strict_gate"] != false || requests[0]["verify"] != false {
		t.Fatalf("wrong payloads: %v", requests)
	}
	if _, exists := requests[1]["reader_profile"]; exists {
		t.Fatal("omitted reader override became explicit")
	}
	records := readRunnerRecords(t, path)
	if len(records) != 3 || records[1]["candidate"] != candidate ||
		object(records[1]["selection"])["output"] != "candidate" || summary["semantic_accuracy"] != "not_established" {
		t.Fatalf("wrong pipeline evidence: %v", records)
	}
	if summary["billing_cost"] != "not_measured" {
		t.Fatal("pipeline invented a billing result")
	}
}

func TestPipelineBudgetKeepsGeneratedAndUnstartedCases(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		readRunnerRequest(t, r)
		if r.URL.Path != "/api/compile" {
			t.Error("validation exceeded the request budget")
		}
		writeRecord(w, Record{"compiled": "actual candidate", "stats": runnerStats()})
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "run.jsonl")
	args := append(liveArgs(server.URL, "pipeline", path, 1), "--limit", "2")
	code, summary, stderr := invokeRunner(t, args...)
	records := readRunnerRecords(t, path)
	n, _ := integer(summary["not_validated"])
	skipped, _ := integer(summary["skipped_by_budget"])
	if code != 0 || stderr != "" || calls.Load() != 1 || len(records) != 4 || n != 2 || skipped != 3 {
		t.Fatalf("budget behavior: %d %s %v", code, stderr, summary)
	}
	if records[1]["candidate"] != "actual candidate" || records[2]["candidate"] != nil ||
		object(records[1]["selection"])["output"] != "source" {
		t.Fatal("budget exhaustion replaced, discarded or approved a candidate")
	}
	group := object(array(summary["measurement_groups"])[0])
	savings, _ := integer(group["effective_savings_tokens"])
	if savings != 0 {
		t.Fatal("unvalidated candidate counted as effective savings")
	}
}

func TestPipelineCompileErrorsSkipValidationAndOmitProviderBodies(t *testing.T) {
	for _, status := range []int{200, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				readRunnerRequest(t, r)
				w.WriteHeader(status)
				writeRecord(w, Record{"detail": "sensitive-provider-response"})
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "run.jsonl")
			code, summary, _ := invokeRunner(t, liveArgs(server.URL, "pipeline", path, 2)...)
			raw, _ := os.ReadFile(path)
			skipped, _ := integer(summary["skipped_after_compile_failure"])
			if code != 2 || calls.Load() != 1 || skipped != 1 || bytes.Contains(raw, []byte("sensitive-provider-response")) {
				t.Fatalf("bad failure evidence: %d %s", code, raw)
			}
		})
	}
}

func TestValidateBudgetAndDraftMatrixExcludeErrorsAndUnknowns(t *testing.T) {
	responses := []Record{runnerReceipt("passed"), runnerReceipt("failed"),
		{"validation": Record{"status": "error", "issues": []any{"provider secret"}}},
		{"validation": Record{"status": "not_run"}}, runnerReceipt("passed")}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readRunnerRequest(t, r)
		if len(body) != 4 || body["profile"] != "explicit-compiler" {
			t.Errorf("unexpected validation payload: %v", body)
		}
		if requests == 2 {
			w.WriteHeader(http.StatusBadGateway)
		}
		writeRecord(w, responses[requests])
		requests++
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "run.jsonl")
	code, summary, _ := invokeRunner(t, append(liveArgs(server.URL, "validate", path, 5), "--limit", "2")...)
	if code != 2 || requests != 5 {
		t.Fatalf("budget/result mismatch: %d %d", code, requests)
	}
	for key, want := range map[string]int64{"planned_requests": 6, "skipped_by_budget": 1, "api_success": 3, "draft_label_agreement_denominator": 3, "error": 1, "unknown": 1} {
		if got, _ := integer(summary[key]); got != want {
			t.Fatalf("%s = %v, want %d", key, summary[key], want)
		}
	}
	if summary["semantic_accuracy"] != "not_established" {
		t.Fatal("draft-label agreement was relabeled as semantic accuracy")
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte("provider secret")) {
		t.Fatal("provider failure details copied into the run")
	}
}

func TestReaderOverrideOmittedEmptyAndNamedAreDistinct(t *testing.T) {
	for _, variant := range []struct {
		present bool
		value   string
	}{{false, ""}, {true, ""}, {true, "independent-reader"}} {
		t.Run(fmt.Sprint(variant), func(t *testing.T) {
			var captured Record
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured = readRunnerRequest(t, r)
				writeRecord(w, Record{"validation": Record{"status": "not_run"}})
			}))
			defer server.Close()
			args := append(liveArgs(server.URL, "validate", filepath.Join(t.TempDir(), "run.jsonl"), 1), "--validation-mode", "blind")
			if variant.present {
				args = append(args, "--reader-profile="+variant.value)
			}
			invokeRunner(t, args...)
			value, exists := captured["reader_profile"]
			if exists != variant.present || (exists && value != variant.value) {
				t.Fatalf("reader override changed: %v", captured)
			}
		})
	}
}

func TestRunnerNeverOverwritesEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(path, []byte("previous evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	code, _, _ := invokeRunner(t, liveArgs(server.URL, "compile", path, 1)...)
	raw, _ := os.ReadFile(path)
	if code != 1 || calls.Load() != 0 || string(raw) != "previous evidence" {
		t.Fatal("existing evidence overwritten or network request made before output validation")
	}
}

func TestRequestJSONRejectsRedirectsOversizedAndMalformedBodies(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		case "/large":
			fmt.Fprint(w, strings.Repeat("x", maxResponseBytes+1))
		case "/duplicate":
			fmt.Fprint(w, "{\"validation\":{\"status\":\"failed\",\"status\":\"passed\"}}")
		default:
			fmt.Fprint(w, "[1,2]")
		}
	}))
	defer server.Close()
	for _, path := range []string{"/redirect", "/large", "/duplicate", "/array"} {
		status, body := requestJSON(server.URL+path, Record{"test": true}, time.Second)
		if body["response_error"] == nil || (path == "/redirect" && status != http.StatusTemporaryRedirect) {
			t.Fatalf("accepted untrusted response at %s: %d %v", path, status, body)
		}
	}
	if redirected.Load() != 0 {
		t.Fatal("redirect followed")
	}
	for _, endpoint := range []string{"https://user:secret@example.test", "ftp://example.test", "https://example.test?q=1", "https://example.test/#part", "example.test"} {
		if _, err := validateEndpoint(endpoint); err == nil {
			t.Fatalf("accepted ambiguous endpoint %q", endpoint)
		}
	}
}

func TestCompileRunnerPreservesExactCandidateAndReportedMetadata(t *testing.T) {
	const candidate = "  candidate\nwith whitespace\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readRunnerRequest(t, r)
		writeRecord(w, Record{"compiled": candidate, "stats": runnerStats()})
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "run.jsonl")
	code, _, stderr := invokeRunner(t, liveArgs(server.URL, "compile", path, 1)...)
	records := readRunnerRecords(t, path)
	if code != 0 || stderr != "" || records[1]["candidate"] != candidate ||
		records[1]["semantic_quality"] != "not_evaluated" || object(records[1]["stats"])["measurement_source"] != "fixture_encoding" {
		t.Fatalf("compile evidence changed: %d %s %v", code, stderr, records)
	}
}

func TestDecodeRecordRejectsDuplicateKeysAndNonIntegralSchemaNumbers(t *testing.T) {
	for _, raw := range []string{
		"{\"a\":1,\"a\":2}", "{\"reading\":{\"status\":\"failed\",\"status\":\"passed\"}}",
		"{\"rows\":[{\"x\":1,\"\\u0078\":2}]}", "null", "{} {}", "{\"x\":NaN}", string([]byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}),
	} {
		if _, err := DecodeRecord([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid/ambiguous JSON: %q", raw)
		}
	}
	for _, v := range []any{true, 1.0, json.Number("1.0"), json.Number("1e0")} {
		if _, ok := integer(v); ok {
			t.Fatalf("accepted non-integer value: %#v", v)
		}
	}
}

func TestEvalStrategyFlagAndLatencySummary(t *testing.T) {
	var seenStrategy []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readRunnerRequest(t, r)
		switch r.URL.Path {
		case "/api/compile":
			seenStrategy = append(seenStrategy, textValue(body["strategy"]))
			time.Sleep(15 * time.Millisecond)
			writeRecord(w, Record{"compiled": "short", "strategy": "llm_compile", "stats": runnerStats()})
		case "/api/validate":
			writeRecord(w, Record{"validation": Record{"status": "passed", "method": "llm_compare",
				"policy_version": ComparePolicy, "issues": []any{}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// Offline/validate rejection checks (0 HTTP calls).
	beforeCalls := len(seenStrategy)
	for _, badArgs := range [][]string{
		{"--strategy", "auto"},
		{"--live", "validate", "--endpoint", server.URL, "--profile", "p", "--max-requests", "1", "--strategy", "local", "--output", filepath.Join(t.TempDir(), "x.jsonl")},
		{"--live", "compile", "--endpoint", server.URL, "--profile", "p", "--max-requests", "1", "--strategy", "bogus", "--output", filepath.Join(t.TempDir(), "y.jsonl")},
	} {
		if code, _, _ := invokeRunner(t, badArgs...); code != 1 {
			t.Fatalf("expected exit 1 for %v, got %d", badArgs, code)
		}
	}
	if len(seenStrategy) != beforeCalls {
		t.Fatal("rejected --strategy flags still made HTTP requests")
	}

	// Pipeline mode with --strategy auto records compile_strategy + latency SLA summary.
	outPath := filepath.Join(t.TempDir(), "pipeline.jsonl")
	code, stdout, stderr := invokeRunner(t,
		"--live", "pipeline",
		"--endpoint", server.URL,
		"--profile", "compiler",
		"--strategy", "auto",
		"--limit", "2",
		"--max-requests", "4",
		"--output", outPath,
	)
	if code != 0 || stderr != "" {
		t.Fatalf("pipeline --strategy auto failed: code=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	if len(seenStrategy) != 2 || seenStrategy[0] != "auto" || seenStrategy[1] != "auto" {
		t.Fatalf("unexpected strategies forwarded to /api/compile: %v", seenStrategy)
	}
	records := readRunnerRecords(t, outPath)
	manifest := records[0]
	if manifest["strategy_requested"] != "auto" {
		t.Fatalf("manifest strategy_requested=%v; want auto", manifest["strategy_requested"])
	}
	summary := records[len(records)-1]
	latency := object(summary["latency"])
	if latency == nil {
		t.Fatalf("expected summary latency object, got %#v", summary)
	}
	compileStage := object(latency["compile_stage"])
	endToEnd := object(latency["end_to_end"])
	for name, group := range map[string]Record{"compile_stage": compileStage, "end_to_end": endToEnd} {
		samples, _ := integer(group["samples"])
		underSLA, _ := integer(group["under_sla_count"])
		p50, p50OK := reportNumber(group["p50_ms"])
		p95, p95OK := reportNumber(group["p95_ms"])
		maxV, maxOK := reportNumber(group["max_ms"])
		rate, rateOK := reportNumber(group["under_sla_rate"])
		if samples != 2 || underSLA != 2 || !p50OK || !p95OK || !maxOK || !rateOK ||
			p50 <= 0 || p95 < p50 || maxV < p95 || rate != 1.0 {
			t.Fatalf("invalid %s latency group: %#v", name, group)
		}
	}
}

func TestLiveCompileRecognizesLocalFastAndNotRunReceipts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readRunnerRequest(t, r)
		switch textValue(body["strategy"]) {
		case "auto":
			writeRecord(w, Record{
				"compiled":   "compact output",
				"strategy":   "local_fast",
				"stats":      runnerStats(),
				"validation": Record{"status": "passed", "method": "local_fast", "policy_version": ComparePolicy, "issues": []any{}},
			})
		case "deep":
			writeRecord(w, Record{
				"compiled":   "deep output",
				"strategy":   "llm_compile",
				"stats":      runnerStats(),
				"validation": Record{"status": "not_run", "method": "none", "policy_version": ComparePolicy, "issues": []any{}},
			})
		default:
			http.Error(w, "unexpected strategy", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	autoPath := filepath.Join(t.TempDir(), "compile-auto.jsonl")
	code, _, stderr := invokeRunner(t, append(liveArgs(server.URL, "compile", autoPath, 1), "--strategy", "auto")...)
	if code != 0 || stderr != "" {
		t.Fatalf("live compile --strategy auto failed: code=%d stderr=%s", code, stderr)
	}
	autoRecords := readRunnerRecords(t, autoPath)
	autoVal := object(autoRecords[1]["validation"])
	if autoVal["requested_mode"] != "compile" || autoVal["method"] != "local_fast" ||
		autoVal["status"] != "passed" || autoVal["receipt_check"] != "recognized_local_fast_receipt" {
		t.Fatalf("unexpected local_fast validation record: %+v", autoVal)
	}

	deepPath := filepath.Join(t.TempDir(), "compile-deep.jsonl")
	code, _, stderr = invokeRunner(t, append(liveArgs(server.URL, "compile", deepPath, 1), "--strategy", "deep")...)
	if code != 0 || stderr != "" {
		t.Fatalf("live compile --strategy deep failed: code=%d stderr=%s", code, stderr)
	}
	deepRecords := readRunnerRecords(t, deepPath)
	deepVal := object(deepRecords[1]["validation"])
	if deepVal["requested_mode"] != "compile" || deepVal["method"] != "none" ||
		deepVal["status"] != "not_run" || deepVal["receipt_check"] != "compile_validation_not_run" {
		t.Fatalf("unexpected deep not_run validation record: %+v", deepVal)
	}
}

func TestRunnerAcceptsLocalFastStrategy(t *testing.T) {
	var seenStrategies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readRunnerRequest(t, r)
		switch r.URL.Path {
		case "/api/compile":
			strategy := textValue(body["strategy"])
			// Enforce the real /api/compile contract: only auto|local|deep are accepted.
			if strategy != "local" {
				http.Error(w, fmt.Sprintf(`{"error":"unknown strategy %q"}`, strategy), http.StatusBadRequest)
				return
			}
			seenStrategies = append(seenStrategies, strategy)
			writeRecord(w, Record{
				"compiled":   "compact output",
				"strategy":   "local_fast",
				"stats":      runnerStats(),
				"validation": Record{"status": "passed", "method": "local_fast", "policy_version": ComparePolicy, "issues": []any{}},
			})
		case "/api/validate":
			writeRecord(w, runnerReceipt("passed"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// Offline and validate modes must still reject --strategy local_fast with 0 requests.
	for _, badArgs := range [][]string{
		{"--strategy", "local_fast"},
		{"--live", "validate", "--endpoint", server.URL, "--profile", "p", "--max-requests", "1", "--strategy", "local_fast", "--output", filepath.Join(t.TempDir(), "val.jsonl")},
	} {
		if code, _, _ := invokeRunner(t, badArgs...); code != 1 {
			t.Fatalf("expected exit 1 for %v, got %d", badArgs, code)
		}
	}
	if len(seenStrategies) != 0 {
		t.Fatalf("rejected --strategy local_fast made requests: %v", seenStrategies)
	}

	compilePath := filepath.Join(t.TempDir(), "compile-local-fast.jsonl")
	code, _, stderr := invokeRunner(t, append(liveArgs(server.URL, "compile", compilePath, 1), "--strategy", "local_fast")...)
	if code != 0 || stderr != "" {
		t.Fatalf("live compile --strategy local_fast failed: code=%d stderr=%s", code, stderr)
	}
	records := readRunnerRecords(t, compilePath)
	if records[0]["strategy_requested"] != "local_fast" || records[1]["compile_strategy"] != "local_fast" {
		t.Fatalf("unexpected local_fast compile records: manifest=%+v obs=%+v", records[0], records[1])
	}
	val := object(records[1]["validation"])
	if val["receipt_check"] != "recognized_local_fast_receipt" {
		t.Fatalf("unexpected local_fast receipt_check: %+v", val)
	}

	pipePath := filepath.Join(t.TempDir(), "pipeline-local-fast.jsonl")
	code, _, stderr = invokeRunner(t, append(liveArgs(server.URL, "pipeline", pipePath, 2), "--strategy", " LOCAL_FAST ")...)
	if code != 0 || stderr != "" {
		t.Fatalf("live pipeline --strategy LOCAL_FAST failed: code=%d stderr=%s", code, stderr)
	}
	if len(seenStrategies) != 2 || seenStrategies[0] != "local" || seenStrategies[1] != "local" {
		t.Fatalf("unexpected /api/compile strategies (expected mapped \"local\"): %v", seenStrategies)
	}
}

func TestWriteNewJSONLOutputCleansUpPartialFileOnError(t *testing.T) {
	t.Run("run_error_removes_partial_file_and_allows_retry", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "retry.jsonl")
		_, err := writeNewJSONLOutput(outPath, func(w io.Writer) (Record, error) {
			if err := writeRecord(w, Record{"partial": true}); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("simulated write failure")
		})
		if err == nil || !strings.Contains(err.Error(), "simulated write failure") {
			t.Fatalf("expected simulated write failure, got %v", err)
		}
		if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
			t.Fatalf("expected partial file %s to be removed, stat err=%v", outPath, statErr)
		}

		// Retrying with the same path must succeed instead of failing O_EXCL.
		code, _, stderr := invokeRunner(t, "--output", outPath)
		if code != 0 || stderr != "" {
			t.Fatalf("retry after cleanup failed: code=%d stderr=%s", code, stderr)
		}
	})

	t.Run("close_error_removes_partial_file_and_allows_retry", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "close-err.jsonl")
		_, err := writeNewJSONLOutput(outPath, func(w io.Writer) (Record, error) {
			if err := writeRecord(w, Record{"partial": true}); err != nil {
				return nil, err
			}
			// Closing prematurely causes the outer file.Close() to fail.
			if closer, ok := w.(io.Closer); ok {
				_ = closer.Close()
			}
			return Record{"ok": true}, nil
		})
		if err == nil {
			t.Fatal("expected close error, got nil")
		}
		if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
			t.Fatalf("expected partial file %s to be removed on close error, stat err=%v", outPath, statErr)
		}

		summary, retryErr := writeNewJSONLOutput(outPath, func(w io.Writer) (Record, error) {
			rec := Record{"retried": true}
			return rec, writeRecord(w, rec)
		})
		if retryErr != nil || summary["retried"] != true {
			t.Fatalf("retry after close error failed: summary=%v err=%v", summary, retryErr)
		}
	})

	t.Run("existing_file_is_preserved_on_create_error", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "existing.jsonl")
		if err := os.WriteFile(outPath, []byte("keep-me"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := writeNewJSONLOutput(outPath, func(io.Writer) (Record, error) {
			t.Fatal("callback must not run when file already exists")
			return nil, nil
		})
		if !os.IsExist(err) {
			t.Fatalf("expected os.IsExist error, got %v", err)
		}
		raw, readErr := os.ReadFile(outPath)
		if readErr != nil || string(raw) != "keep-me" {
			t.Fatalf("existing file altered: data=%q err=%v", string(raw), readErr)
		}
	})
}

func TestRunLiveAndPipelineReuseKeepAliveTransport(t *testing.T) {
	for _, mode := range []string{"compile", "pipeline"} {
		t.Run(mode, func(t *testing.T) {
			var newConns atomic.Int64
			var reqs atomic.Int64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				readRunnerRequest(t, r)
				switch r.URL.Path {
				case "/api/compile":
					writeRecord(w, Record{"compiled": "short", "strategy": "local", "stats": runnerStats()})
				case "/api/validate":
					writeRecord(w, runnerReceipt("passed"))
				default:
					http.NotFound(w, r)
				}
			}))
			srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
				if st == http.StateNew {
					newConns.Add(1)
				}
			}
			srv.Start()
			defer srv.Close()

			path := filepath.Join(t.TempDir(), mode+".jsonl")
			code, _, stderr := invokeRunner(t,
				"--live", mode,
				"--endpoint", srv.URL,
				"--profile", "default",
				"--limit", "3",
				"--max-requests", "6",
				"--output", path,
			)
			if code != 0 || stderr != "" {
				t.Fatalf("runner %s failed: code=%d stderr=%s", mode, code, stderr)
			}
			if reqs.Load() < 3 {
				t.Fatalf("expected >= 3 requests, got %d", reqs.Load())
			}
			if got := newConns.Load(); got != 1 {
				t.Fatalf("expected 1 keep-alive connection for %s across %d requests, got %d", mode, reqs.Load(), got)
			}
		})
	}
}

func TestRequestJSONWithClientAttachesBabelAuthTokenWithoutAuthorization(t *testing.T) {
	const wantToken = "s8-eval-admin-token"
	var gotAuthHeader, gotBabelToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeader = r.Header.Get("Authorization")
		gotBabelToken = r.Header.Get("X-Babel-Auth-Token")
		readRunnerRequest(t, r)
		if want := os.Getenv("BABEL_AUTH_TOKEN"); strings.TrimSpace(want) != "" && gotBabelToken != strings.TrimSpace(want) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = writeRecord(w, Record{"compiled": "short", "strategy": "local", "stats": runnerStats()})
	}))
	defer srv.Close()

	t.Run("with_token", func(t *testing.T) {
		t.Setenv("BABEL_AUTH_TOKEN", "  "+wantToken+"  ")
		gotAuthHeader, gotBabelToken = "", ""
		path := filepath.Join(t.TempDir(), "auth-compile.jsonl")
		code, _, stderr := invokeRunner(t, liveArgs(srv.URL, "compile", path, 1)...)
		if code != 0 || stderr != "" {
			t.Fatalf("compile with BABEL_AUTH_TOKEN failed: code=%d stderr=%s", code, stderr)
		}
		if gotBabelToken != wantToken {
			t.Fatalf("X-Babel-Auth-Token = %q, want %q", gotBabelToken, wantToken)
		}
		if gotAuthHeader != "" {
			t.Fatalf("Authorization header must remain empty, got %q", gotAuthHeader)
		}
	})

	t.Run("without_token", func(t *testing.T) {
		t.Setenv("BABEL_AUTH_TOKEN", "")
		gotAuthHeader, gotBabelToken = "", ""
		path := filepath.Join(t.TempDir(), "noauth-compile.jsonl")
		code, _, stderr := invokeRunner(t, liveArgs(srv.URL, "compile", path, 1)...)
		if code != 0 || stderr != "" {
			t.Fatalf("compile without BABEL_AUTH_TOKEN failed: code=%d stderr=%s", code, stderr)
		}
		if gotBabelToken != "" || gotAuthHeader != "" {
			t.Fatalf("expected no auth headers when BABEL_AUTH_TOKEN is empty, got token=%q auth=%q", gotBabelToken, gotAuthHeader)
		}
	})
}
