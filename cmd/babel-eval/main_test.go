package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var babelEvalBin string

func TestMain(m *testing.M) {
	tmpDir, err := os.MkdirTemp("", "babel-eval-bin-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create temp dir:", err)
		os.Exit(1)
	}
	binName := "babel-eval"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	babelEvalBin = filepath.Join(tmpDir, binName)
	buildCmd := exec.Command("go", "build", "-o", babelEvalBin, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build babel-eval failed: %v\n%s\n", err, out)
		_ = os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(tmpDir)
	os.Exit(code)
}

func runBabelEvalCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(babelEvalBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("exec babel-eval %v failed: %v", args, err)
	return -1, "", ""
}

func decodeJSONObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("expected JSON object, got %q (%v)", raw, err)
	}
	return doc
}

func TestBabelEvalCLIDispatchAndHelp(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		operation string
	}{
		{name: "default_offline", args: nil, operation: "offline_structure_check"},
		{name: "proxy_replay_offline", args: []string{"proxy-replay"}, operation: "offline_proxy_replay_structure_check"},
		{name: "parity_offline", args: []string{"parity"}, operation: "parity_offline_check"},
		{name: "benchmark_verify_only", args: []string{"benchmark", "--verify-only"}, operation: "benchmark_verify_only"},
		{name: "benchmark_review_status", args: []string{"benchmark", "review-status"}, operation: "benchmark_review_status"},
		{name: "benchmark_review_status_golden", args: []string{"benchmark", "review-status", "--golden-only"}, operation: "benchmark_review_status"},
		{name: "benchmark_offline_slice", args: []string{"benchmark", "--limit", "16"}, operation: "benchmark_offline_abcd"},
		{name: "benchmark_proxy_e2e_offline", args: []string{"benchmark", "--mode", "proxy-e2e", "--limit", "8"}, operation: "benchmark_proxy_e2e_offline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runBabelEvalCLI(t, tc.args...)
			if code != 0 || stderr != "" {
				t.Fatalf("args=%v: exit=%d stderr=%q stdout=%q", tc.args, code, stderr, stdout)
			}
			doc := decodeJSONObject(t, stdout)
			if doc["operation"] != tc.operation {
				t.Fatalf("operation=%v; want %s", doc["operation"], tc.operation)
			}
			if netReqs, ok := doc["network_requests"].(float64); !ok || netReqs != 0 {
				t.Fatalf("expected network_requests=0, got %v", doc["network_requests"])
			}
		})
	}

	for _, helpArgs := range [][]string{{"-h"}, {"report", "-h"}} {
		code, _, _ := runBabelEvalCLI(t, helpArgs...)
		if code != 0 {
			t.Fatalf("help %v exited %d, want 0", helpArgs, code)
		}
	}
}

func TestBabelEvalCLIFlagValidationAndErrorPaths(t *testing.T) {
	outDir := t.TempDir()
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{name: "unknown_flag", args: []string{"--no-such-flag"}, wantStderr: "flag provided but not defined"},
		{name: "positional_arg", args: []string{"unexpected"}, wantStderr: "unexpected positional arguments"},
		{name: "invalid_strategy", args: []string{"--strategy", "bogus"}, wantStderr: "--strategy must be auto, local, local_fast or deep"},
		{name: "offline_local_fast_requires_live", args: []string{"--strategy", "local_fast"}, wantStderr: "require explicit --live"},
		{name: "report_missing_args", args: []string{"report"}, wantStderr: "usage: babel-eval report"},
		{name: "report_missing_output_flag", args: []string{"report", "run.jsonl"}, wantStderr: "report requires one input file and -output"},
		{name: "report_missing_input_file", args: []string{"report", filepath.Join(outDir, "missing.jsonl"), "-output", filepath.Join(outDir, "report.html")}, wantStderr: "report error:"},
		{name: "benchmark_invalid_arm", args: []string{"benchmark", "--arms", "Z"}, wantStderr: "unsupported arm"},
		{name: "benchmark_invalid_mode", args: []string{"benchmark", "--mode", "invalid"}, wantStderr: "--mode must be"},
		{name: "benchmark_unknown_scenario", args: []string{"benchmark", "--scenario", "nonexistent"}, wantStderr: "unknown --scenario"},
		{name: "benchmark_offline_rejects_endpoint", args: []string{"benchmark", "--endpoint", "http://127.0.0.1:8080"}, wantStderr: "requires explicit --live"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _, stderr := runBabelEvalCLI(t, tc.args...)
			if code != 1 {
				t.Fatalf("args=%v: exit=%d, want 1 (stderr=%q)", tc.args, code, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("args=%v: stderr=%q missing %q", tc.args, stderr, tc.wantStderr)
			}
		})
	}
}

func TestBabelEvalCLIExitCode2Propagation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"upstream"}`, http.StatusBadGateway)
	}))
	defer srv.Close()

	outPath := filepath.Join(t.TempDir(), "compile-err.jsonl")
	code, stdout, stderr := runBabelEvalCLI(t,
		"--live", "compile",
		"--endpoint", srv.URL,
		"--profile", "compiler",
		"--limit", "1",
		"--max-requests", "1",
		"--output", outPath,
	)
	if code != 2 {
		t.Fatalf("expected exit code 2 on compile error summary, got %d (stderr=%q stdout=%q)", code, stderr, stdout)
	}
	doc := decodeJSONObject(t, stdout)
	if errs, ok := doc["error"].(float64); !ok || errs != 1 {
		t.Fatalf("expected error=1 in summary, got %v", doc["error"])
	}
}

func TestBabelEvalBenchmarkEnforceGatesAndMarkdown(t *testing.T) {
	code, stdout, stderr := runBabelEvalCLI(t, "benchmark", "--enforce-gates", "--format", "markdown")
	if code != 0 || stderr != "" {
		t.Fatalf("benchmark --enforce-gates exit=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{
		"babel-benchmark-v1.0.0",
		"offline_rubric_only",
		"Human Review Coverage",
		"/ 1000",
		"Paired A vs D Confusion Matrix",
		"Regression Gates (PASS)",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %q in benchmark markdown output", want)
		}
	}
}
