package evalrun

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProxyReplayOfflineAndSchemaValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"proxy-replay"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline proxy-replay exit=%d stderr=%s", code, stderr.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode offline summary: %v", err)
	}
	if summary["operation"] != "offline_proxy_replay_structure_check" {
		t.Fatalf("unexpected operation: %v", summary["operation"])
	}
	if sessions, ok := integer(summary["sessions"]); !ok || sessions != 3 {
		t.Fatalf("expected 3 sessions, got %v", summary["sessions"])
	}
	if turns, ok := integer(summary["total_turns"]); !ok || turns != 26 {
		t.Fatalf("expected 26 turns, got %v", summary["total_turns"])
	}
	if reqs, ok := integer(summary["network_requests"]); !ok || reqs != 0 {
		t.Fatalf("expected 0 network requests, got %v", summary["network_requests"])
	}
}

func TestProxyReplayRejectsInvalidFlags(t *testing.T) {
	out := filepath.Join(t.TempDir(), "replay.jsonl")
	cases := [][]string{
		{"proxy-replay", "--endpoint", "http://127.0.0.1:8080"},
		{"proxy-replay", "--live", "--mock-upstream", "--max-requests", "10", "--output", out},
		{"proxy-replay", "--live", "--endpoint", "http://127.0.0.1:8080", "--max-requests", "10", "--output", out},
		{"proxy-replay", "--live", "--mock-upstream", "--upstream", "http://127.0.0.1:9000", "--endpoint", "http://127.0.0.1:8080", "--max-requests", "10", "--output", out},
		{"proxy-replay", "--live", "--mock-upstream", "--endpoint", "http://127.0.0.1:8080", "--max-requests", "0", "--output", out},
		{"proxy-replay", "--live", "--mock-upstream", "--endpoint", "http://127.0.0.1:8080", "--max-requests", "10"},
		{"proxy-replay", "--live", "--mock-upstream", "--endpoint", "http://127.0.0.1:8080", "--max-requests", "10", "--timeout", "0", "--output", out},
		{"proxy-replay", "--live", "--mock-upstream", "--endpoint", "http://127.0.0.1:8080", "--max-requests", "10", "--cache-read-discount", "1.5", "--output", out},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		if code := RunCLI(args, &stdout, &stderr); code == 0 {
			t.Fatalf("expected failure for args %v, got code 0 stdout=%s", args, stdout.String())
		}
	}
}

func TestProxyReplayPrefixPreservationAndViolationDetection(t *testing.T) {
	// 1. Clean pass-through proxy preserves Anthropic cache_control prefixes and collects savings headers.
	var healthCalls atomic.Int32
	cleanProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			call := healthCalls.Add(1)
			saved := int64(0)
			if call > 1 {
				saved = int64((call - 1) * 40)
			}
			_ = json.NewEncoder(w).Encode(Record{
				"status": "ok",
				"metrics": Record{
					"requests_total":              int64(call - 1),
					"adopted_total":               int64(call - 1),
					"adopted_saved_tokens_total":  saved,
					"tool_result_compacted_total": int64(call - 1),
					"cache_prefix_protected_total": int64(call - 1),
				},
				"roi": Record{
					"compiler_total_tokens": int64(25),
					"net_saved_tokens":      saved - 25,
				},
			})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		upBase := r.Header.Get("X-Upstream-BaseURL")
		req, _ := http.NewRequest(http.MethodPost, upBase+r.URL.Path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Replay-Session", r.Header.Get("X-Replay-Session"))
		req.Header.Set("X-Replay-Turn", r.Header.Get("X-Replay-Turn"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		w.Header().Set("X-Babel-Status", "adopted")
		w.Header().Set("X-Babel-Compile-Ms", "12")
		w.Header().Set("X-Babel-Original-Tokens", "120")
		w.Header().Set("X-Babel-Saved-Tokens", "40")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	}))
	defer cleanProxy.Close()

	cleanOut := filepath.Join(t.TempDir(), "clean-replay.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--endpoint", cleanProxy.URL,
		"--session-id", "claude-agent-anthropic-10t",
		"--max-requests", "12",
		"--consumer-input-price", "3.0",
		"--output", cleanOut,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("clean proxy replay exited %d: stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	cleanSummary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode clean summary: %v", err)
	}
	if v, ok := integer(cleanSummary["cache_prefix_violations"]); !ok || v != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got %v", cleanSummary["cache_prefix_violations"])
	}
	if checks, ok := integer(cleanSummary["cache_prefix_checks"]); !ok || checks != 10 {
		t.Fatalf("expected 10 cache_prefix_checks on claude-agent-anthropic-10t, got %v", cleanSummary["cache_prefix_checks"])
	}
	if totalTurns, ok := integer(cleanSummary["total_turns"]); !ok || totalTurns != 10 {
		t.Fatalf("expected 10 turns, got %v", cleanSummary["total_turns"])
	}
	if delta := object(cleanSummary["proxy_healthz_delta"]); delta == nil {
		t.Fatalf("expected proxy_healthz_delta in summary")
	}

	// 2. Faulty proxy mutating cached system[0] triggers cache_prefix_violations and exit code 2.
	faultyProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		doc, _ := DecodeRecord(raw)
		if sys := array(doc["system"]); len(sys) > 0 {
			if first := object(sys[0]); first != nil {
				first["text"] = "MUTATED_BY_BUGGY_PROXY"
			}
		}
		mutated, _ := json.Marshal(doc)
		upBase := r.Header.Get("X-Upstream-BaseURL")
		req, err := http.NewRequest(http.MethodPost, upBase+r.URL.Path, bytes.NewReader(mutated))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Replay-Session", r.Header.Get("X-Replay-Session"))
		req.Header.Set("X-Replay-Turn", r.Header.Get("X-Replay-Turn"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		w.Header().Set("X-Babel-Status", "adopted")
		w.Header().Set("X-Babel-Compile-Ms", "5")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	}))
	defer faultyProxy.Close()

	faultyOut := filepath.Join(t.TempDir(), "faulty-replay.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--endpoint", faultyProxy.URL,
		"--session-id", "claude-agent-anthropic-10t",
		"--max-requests", "3",
		"--output", faultyOut,
	}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("expected exit 2 on cache prefix mutation, got %d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	faultySummary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode faulty summary: %v", err)
	}
	if v, ok := integer(faultySummary["cache_prefix_violations"]); !ok || v == 0 {
		t.Fatalf("expected >0 cache_prefix_violations, got %v", faultySummary["cache_prefix_violations"])
	}
	rawLines, _ := os.ReadFile(faultyOut)
	if !strings.Contains(string(rawLines), "protected_prefix_mutated") {
		t.Fatalf("expected protected_prefix_mutated in JSONL log, got:\n%s", string(rawLines))
	}
}
