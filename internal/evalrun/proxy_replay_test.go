package evalrun

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
	if sessions, ok := integer(summary["sessions"]); !ok || sessions != 18 {
		t.Fatalf("expected 18 sessions, got %v", summary["sessions"])
	}
	if turns, ok := integer(summary["total_turns"]); !ok || turns != 116 {
		t.Fatalf("expected 116 turns, got %v", summary["total_turns"])
	}
	protos := object(summary["protocols"])
	for proto, want := range map[string]int64{"openai": 6, "responses": 5, "anthropic": 5, "gemini": 2} {
		if got, ok := integer(protos[proto]); !ok || got != want {
			t.Fatalf("protocols[%q]=%v; want %d", proto, protos[proto], want)
		}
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
		{"proxy-replay", "--live", "--mock-upstream", "--endpoint", "http://127.0.0.1:8080", "--max-requests", "10", "--tool-result-distill", "invalid", "--output", out},
		{"proxy-replay", "--tool-result-distill", "epoch"},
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

func TestReplayAnthropicTopLevelAndPartBreakpointPrefix(t *testing.T) {
	// 1. Top-level automatic cache_control must produce a protected prefix hash.
	autoPayload := Record{
		"model":         "claude-3-5-sonnet-latest",
		"cache_control": Record{"type": "ephemeral"},
		"system":        "System instructions.",
		"messages": []any{
			Record{"role": "user", "content": "Hello world"},
		},
	}
	hAuto, _, hasAuto := computeProtectedPrefixHash("anthropic", autoPayload)
	if !hasAuto || hAuto == "" {
		t.Fatalf("expected Anthropic top-level cache_control to produce a protected prefix hash")
	}
	autoMutated := Record{
		"model":         "claude-3-5-sonnet-latest",
		"cache_control": Record{"type": "ephemeral"},
		"system":        "System instructions MUTATED.",
		"messages": []any{
			Record{"role": "user", "content": "Hello world"},
		},
	}
	hAutoMut, _, _ := computeProtectedPrefixHash("anthropic", autoMutated)
	if hAuto == hAutoMut {
		t.Fatalf("expected mutating system under top-level cache_control to change prefix hash")
	}

	// 2. Content block AFTER the last cache_control breakpoint inside the last cached message
	// is legally mutable and must NOT alter the protected prefix hash.
	partOrig := Record{
		"model": "claude-3-5-sonnet-latest",
		"messages": []any{
			Record{
				"role": "user",
				"content": []any{
					Record{"type": "text", "text": "Cached prefix block", "cache_control": Record{"type": "ephemeral"}},
					Record{"type": "text", "text": "Trailing mutable block version 1"},
				},
			},
		},
	}
	partAfterMutated := Record{
		"model": "claude-3-5-sonnet-latest",
		"messages": []any{
			Record{
				"role": "user",
				"content": []any{
					Record{"type": "text", "text": "Cached prefix block", "cache_control": Record{"type": "ephemeral"}},
					Record{"type": "text", "text": "Shortened v2"},
				},
			},
		},
	}
	h1, _, ok1 := computeProtectedPrefixHash("anthropic", partOrig)
	h2, _, ok2 := computeProtectedPrefixHash("anthropic", partAfterMutated)
	if !ok1 || !ok2 || h1 != h2 {
		t.Fatalf("expected content after last cache_control part breakpoint not to alter prefix hash: h1=%s h2=%s", h1, h2)
	}
}

func TestReplayDryRunWithoutHealthzDoesNotClaimNetUSDOrBreakEven(t *testing.T) {
	// Proxy with unavailable /healthz returning Dry-Run potential header must never claim
	// positive net_saved_usd or break_even_turn.
	noHealthProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Status", "dry-run-hit")
		w.Header().Set("X-Babel-Compile-Ms", "3")
		w.Header().Set("X-Babel-Dry-Run-Saved-Tokens", "250")
		w.WriteHeader(http.StatusCreated) // verify 2xx (not just 200) succeeds cleanly
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100}}`))
	}))
	defer noHealthProxy.Close()

	outPath := filepath.Join(t.TempDir(), "dryrun-nohealth.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--upstream", "http://127.0.0.1:1", "--dry-run",
		"--endpoint", noHealthProxy.URL,
		"--session-id", "claude-agent-anthropic-10t",
		"--max-requests", "2",
		"--consumer-input-price", "3.0",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("dry-run replay exit=%d stderr=%s", code, stderr.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary["cumulative_net_saved_usd"] != nil {
		t.Fatalf("expected cumulative_net_saved_usd=nil without healthz baseline, got %v", summary["cumulative_net_saved_usd"])
	}
	if summary["break_even_turn"] != nil {
		t.Fatalf("expected break_even_turn=nil on dry-run without baseline, got %v", summary["break_even_turn"])
	}
	if pot, _ := integer(summary["total_dry_run_potential_tok"]); pot != 500 {
		t.Fatalf("expected total_dry_run_potential_tok=500 across 2 turns, got %v", summary["total_dry_run_potential_tok"])
	}
	if saved, _ := integer(summary["total_saved_tokens"]); saved != 0 {
		t.Fatalf("expected realized total_saved_tokens=0 during dry-run, got %v", summary["total_saved_tokens"])
	}
	if errTurns, _ := integer(summary["error_turns"]); errTurns != 0 {
		t.Fatalf("expected HTTP 201 to count as 2xx success (error_turns=0), got %v", summary["error_turns"])
	}
	if summary["total_forwarded_bytes"] != nil || summary["total_saved_ratio"] != nil {
		t.Fatalf("expected unknown forwarded_bytes/saved_ratio to be nil under external --upstream, got bytes=%v ratio=%v", summary["total_forwarded_bytes"], summary["total_saved_ratio"])
	}
}

func TestReplayHealthzRejectsEmpty200AndTopLevelTTLChange(t *testing.T) {
	// 1. fetchReplayProxyHealth must reject HTTP 200 {} without status=ok & required metrics/roi fields.
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer emptySrv.Close()
	if _, ok := fetchReplayProxyHealth(emptySrv.Client(), emptySrv.URL); ok {
		t.Fatalf("expected fetchReplayProxyHealth to reject 200 {}")
	}

	// 2. Mutating Anthropic top-level cache_control ttl must change computeProtectedPrefixHash.
	p1 := Record{
		"model":         "claude-3-5-sonnet-latest",
		"cache_control": Record{"type": "ephemeral", "ttl": "5m"},
		"system":        "System instructions.",
		"messages":      []any{Record{"role": "user", "content": "Hello"}},
	}
	p2 := Record{
		"model":         "claude-3-5-sonnet-latest",
		"cache_control": Record{"type": "ephemeral", "ttl": "1h"},
		"system":        "System instructions.",
		"messages":      []any{Record{"role": "user", "content": "Hello"}},
	}
	h1, _, ok1 := computeProtectedPrefixHash("anthropic", p1)
	h2, _, ok2 := computeProtectedPrefixHash("anthropic", p2)
	if !ok1 || !ok2 || h1 == h2 {
		t.Fatalf("expected top-level cache_control ttl mutation to change prefix hash: ok1=%v ok2=%v h1=%s h2=%s", ok1, ok2, h1, h2)
	}

	// 3. OpenAI request with BOTH prompt_cache_key AND explicit user message cache_control
	//    must detect mutation of that user message.
	combo1 := Record{
		"model":            "gpt-4o",
		"prompt_cache_key": "sess-1",
		"messages": []any{
			Record{"role": "system", "content": "Stable system"},
			Record{"role": "user", "content": "Cached user prefix", "cache_control": Record{"type": "ephemeral"}},
		},
	}
	combo2 := Record{
		"model":            "gpt-4o",
		"prompt_cache_key": "sess-1",
		"messages": []any{
			Record{"role": "system", "content": "Stable system"},
			Record{"role": "user", "content": "MUTATED user prefix", "cache_control": Record{"type": "ephemeral"}},
		},
	}
	ch1, _, cok1 := computeProtectedPrefixHash("openai", combo1)
	ch2, _, cok2 := computeProtectedPrefixHash("openai", combo2)
	if !cok1 || !cok2 || ch1 == ch2 {
		t.Fatalf("expected combined prompt_cache_key + msg cache_control to detect user msg mutation: h1=%s h2=%s", ch1, ch2)
	}

	// 4. PricingConfigured=true with missing exact USD fields must NEVER claim break-even or net USD.
	var calls atomic.Int32
	missingUSDProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			c := calls.Add(1)
			saved := int64(0)
			if c > 1 {
				saved = 50
			}
			_ = json.NewEncoder(w).Encode(Record{
				"status": "ok",
				"metrics": Record{
					"requests_total":             int64(c - 1),
					"adopted_saved_tokens_total": saved,
				},
				"roi": Record{
					"compiler_total_tokens": int64(10),
					"net_saved_tokens":      saved - 10,
					"pricing_configured":    true,
					// Deliberately omit net_saved_usd_exact and compiler_cost_usd_exact.
				},
			})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Status", "adopted")
		w.Header().Set("X-Babel-Original-Tokens", "100")
		w.Header().Set("X-Babel-Saved-Tokens", "50")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer missingUSDProxy.Close()

	outMissing := filepath.Join(t.TempDir(), "missing-usd.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--upstream", "http://127.0.0.1:1",
		"--endpoint", missingUSDProxy.URL,
		"--session-id", "claude-agent-anthropic-10t",
		"--max-requests", "1",
		"--output", outMissing,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("missing-usd replay exit=%d stderr=%s", code, stderr.String())
	}
	sumMissing, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode missing-usd summary: %v", err)
	}
	if sumMissing["break_even_turn"] != nil || sumMissing["cumulative_net_saved_usd"] != nil {
		t.Fatalf("expected nil break_even_turn & cumulative_net_saved_usd when exact USD fields missing, got be=%v usd=%v", sumMissing["break_even_turn"], sumMissing["cumulative_net_saved_usd"])
	}
}

func TestProxyReplayGeminiResponsesAndDistillModes(t *testing.T) {
	var (
		mu             sync.Mutex
		seenPaths      []string
		seenGoogKeys   []string
		seenDistillHdr []string
		healthCalls    atomic.Int32
	)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			c := healthCalls.Add(1)
			distilled := int64(0)
			if c > 1 {
				distilled = 5
			}
			_ = json.NewEncoder(w).Encode(Record{
				"status": "ok",
				"metrics": Record{
					"requests_total":               int64(c - 1),
					"adopted_total":                int64(c - 1),
					"adopted_saved_tokens_total":   int64((c - 1) * 80),
					"tool_result_compacted_total":  int64(c - 1),
					"tool_result_distilled_total":  distilled,
					"cache_prefix_protected_total": int64(2),
				},
				"roi": Record{
					"compiler_total_tokens": int64(0),
					"net_saved_tokens":      int64((c - 1) * 80),
				},
			})
			return
		}
		mu.Lock()
		seenPaths = append(seenPaths, r.URL.Path)
		seenGoogKeys = append(seenGoogKeys, r.Header.Get("x-goog-api-key"))
		seenDistillHdr = append(seenDistillHdr, r.Header.Get("X-Babel-Tool-Result-Distill"))
		mu.Unlock()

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
		w.Header().Set("X-Babel-Compile-Ms", "4")
		w.Header().Set("X-Babel-Original-Tokens", "200")
		w.Header().Set("X-Babel-Saved-Tokens", "80")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	}))
	defer proxySrv.Close()

	outPath := filepath.Join(t.TempDir(), "gemini-responses-distill.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--endpoint", proxySrv.URL,
		"--session-id", "gemini-repo-audit-v1beta-5t",
		"--session-id", "codex-responses-api-5t",
		"--session-id", "codex-responses-cached-3t",
		"--session-id", "agent-epoch-distill-openai-6t",
		"--max-requests", "25",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("replay exited %d: stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if turns, _ := integer(summary["total_turns"]); turns != 19 {
		t.Fatalf("expected 19 turns across 4 new sessions, got %v", summary["total_turns"])
	}
	if violations, _ := integer(summary["cache_prefix_violations"]); violations != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got %v", summary["cache_prefix_violations"])
	}
	if checks, _ := integer(summary["cache_prefix_checks"]); checks != 3 {
		t.Fatalf("expected 3 cache_prefix_checks for codex-responses-cached-3t, got %v", summary["cache_prefix_checks"])
	}
	delta := object(summary["proxy_healthz_delta"])
	if distilled, _ := integer(delta["tool_result_distilled_total"]); distilled != 5 {
		t.Fatalf("expected tool_result_distilled_total=5 in health delta, got %v", delta["tool_result_distilled_total"])
	}

	mu.Lock()
	defer mu.Unlock()
	gemCount, respCount, chatCount := 0, 0, 0
	aggCount, epochCount := 0, 0
	for i, p := range seenPaths {
		switch p {
		case "/v1beta/models/gemini-2.5-flash:generateContent":
			gemCount++
			if seenGoogKeys[i] == "" {
				t.Fatalf("gemini request %d missing x-goog-api-key", i)
			}
		case "/v1/responses":
			respCount++
		case "/v1/chat/completions":
			chatCount++
		default:
			t.Fatalf("unexpected path %q", p)
		}
		switch seenDistillHdr[i] {
		case "aggressive":
			aggCount++
		case "epoch":
			epochCount++
		}
	}
	if gemCount != 5 || respCount != 8 || chatCount != 6 {
		t.Fatalf("unexpected path counts: gem=%d resp=%d chat=%d", gemCount, respCount, chatCount)
	}
	if aggCount != 10 || epochCount != 6 {
		t.Fatalf("unexpected distill header counts: aggressive=%d epoch=%d", aggCount, epochCount)
	}

	// Verify CLI --tool-result-distill override + prefix mutation detection for Gemini cachedContent and Responses prompt_cache_key.
	gemCached1 := Record{
		"cachedContent":     "cachedContents/abc123",
		"systemInstruction": Record{"parts": []any{Record{"text": "Keep policy."}}},
		"tools":             []any{Record{"functionDeclarations": []any{Record{"name": "read", "parametersJsonSchema": Record{"type": "object"}}}}},
	}
	gemCached2 := Record{
		"cachedContent":     "cachedContents/abc123",
		"systemInstruction": Record{"parts": []any{Record{"text": "MUTATED policy."}}},
		"tools":             []any{Record{"functionDeclarations": []any{Record{"name": "read", "parametersJsonSchema": Record{"type": "object"}}}}},
	}
	gh1, _, gok1 := computeProtectedPrefixHash("gemini", gemCached1)
	gh2, _, gok2 := computeProtectedPrefixHash("gemini", gemCached2)
	if !gok1 || !gok2 || gh1 == gh2 {
		t.Fatalf("expected Gemini cachedContent prefix hash to detect systemInstruction mutation: ok=(%v,%v) h=(%s,%s)", gok1, gok2, gh1, gh2)
	}

	respCached1 := Record{
		"prompt_cache_key": "sess-resp-1",
		"instructions":     "Original instructions",
		"tools":            []any{Record{"type": "function", "name": "f", "parameters": Record{"type": "object"}}},
		"input":            []any{Record{"type": "message", "role": "developer", "content": "Dev rule"}},
	}
	respCached2 := Record{
		"prompt_cache_key": "sess-resp-1",
		"instructions":     "MUTATED instructions",
		"tools":            []any{Record{"type": "function", "name": "f", "parameters": Record{"type": "object"}}},
		"input":            []any{Record{"type": "message", "role": "developer", "content": "Dev rule"}},
	}
	rh1, _, rok1 := computeProtectedPrefixHash("responses", respCached1)
	rh2, _, rok2 := computeProtectedPrefixHash("responses", respCached2)
	if !rok1 || !rok2 || rh1 == rh2 {
		t.Fatalf("expected Responses prompt_cache_key prefix hash to detect instructions mutation: ok=(%v,%v) h=(%s,%s)", rok1, rok2, rh1, rh2)
	}
}

type failingProxyWriter struct {
	inner     io.Writer
	failAfter int
	writes    int
}

func (f *failingProxyWriter) Write(p []byte) (int, error) {
	f.writes++
	if f.writes > f.failAfter {
		return 0, fmt.Errorf("simulated disk full")
	}
	return f.inner.Write(p)
}

func TestProxyReplayOutputCleanupAndRetry(t *testing.T) {
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Status", "passthrough")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer proxySrv.Close()

	sessions, sha, err := LoadProxySessions("")
	if err != nil {
		t.Fatal(err)
	}
	selected := sessions[:1]
	opts := proxyReplayOptions{
		live:        true,
		endpoint:    proxySrv.URL,
		upstream:    "http://127.0.0.1:1",
		maxRequests: 1,
		timeout:     5 * time.Second,
	}

	outPath := filepath.Join(t.TempDir(), "proxy-retry.jsonl")
	_, writeErr := writeNewJSONLOutput(outPath, func(w io.Writer) (Record, error) {
		// Allow manifest write, fail on first observation write so a partial file exists.
		return runLiveProxyReplay(opts, selected, sha, &failingProxyWriter{inner: w, failAfter: 1})
	})
	if writeErr == nil || !strings.Contains(writeErr.Error(), "simulated disk full") {
		t.Fatalf("expected simulated disk full error, got %v", writeErr)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected truncated proxy replay file %s to be removed, stat err=%v", outPath, statErr)
	}

	// Retry via RunCLI on the exact same output path must succeed cleanly.
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--upstream", "http://127.0.0.1:1",
		"--endpoint", proxySrv.URL,
		"--session-id", textValue(selected[0]["id"]),
		"--max-requests", "1",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("retry proxy-replay exited %d: stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if _, statErr := os.Stat(outPath); statErr != nil {
		t.Fatalf("expected retried output file to exist: %v", statErr)
	}
}

func wave16ReplayGitDiffFixture() string {
	var diff strings.Builder
	diff.WriteString("diff --git a/auth/middleware.go b/auth/middleware.go\n")
	diff.WriteString("index 8a31f21..c94e01b 100644\n")
	diff.WriteString("--- a/auth/middleware.go\n")
	diff.WriteString("+++ b/auth/middleware.go\n")
	for h := 0; h < 10; h++ {
		fmt.Fprintf(&diff, "@@ -%d,11 +%d,12 @@ func rule%d(ctx context.Context) error {\n", 20+h*20, 20+h*20, h)
		diff.WriteString(" \t// leading unchanged context line 1 with verbose audit commentary\n")
		diff.WriteString(" \t// leading unchanged context line 2 checking session state\n")
		diff.WriteString(" \t// leading unchanged context line 3 validating token claims\n")
		diff.WriteString("-\tif oldCheck() {\n")
		diff.WriteString("+\tif newCheck() {\n")
		diff.WriteString(" \t\treturn nil\n")
		diff.WriteString(" \t}\n")
		diff.WriteString(" \t// trailing unchanged context line 4 after branch\n")
		diff.WriteString(" \t// trailing unchanged context line 5 before return\n")
	}
	diff.WriteString("diff --git a/new_file.ts b/new_file.ts\n")
	diff.WriteString("new file mode 100644\n")
	diff.WriteString("index 0000000..1234abc\n")
	diff.WriteString("--- /dev/null\n")
	diff.WriteString("+++ b/new_file.ts\n")
	diff.WriteString("@@ -0,0 +1,2 @@\n")
	diff.WriteString("+export const addedFlag = true;\n")
	diff.WriteString("+export const maxRetries = 3;\n")
	diff.WriteString("diff --git a/old_name.go b/renamed_name.go\n")
	diff.WriteString("similarity index 98%\n")
	diff.WriteString("rename from old_name.go\n")
	diff.WriteString("rename to renamed_name.go\n")
	diff.WriteString("diff --git a/logo.png b/logo.png\n")
	diff.WriteString("index a1b2c3d..e4f5a6b 100644\n")
	diff.WriteString("Binary files a/logo.png and b/logo.png differ\n")
	return diff.String()
}

func wave16ReplayLsTreeFixture() string {
	var ls strings.Builder
	ls.WriteString("$ ls -la build/\ntotal 960\n")
	ls.WriteString("drwxr-xr-x  12 dev  staff     384 Dec 11 10:15 .\n")
	ls.WriteString("drwxr-xr-x  20 dev  staff     640 Dec 11 10:15 ..\n")
	ls.WriteString("lrwxr-xr-x   1 dev  staff      14 Dec 11 10:15 current -> release_v2\n")
	ls.WriteString("-rw-r--r--   1 dev  staff   12000 Dec 11 10:27 file  with  spaces 00.txt\n")
	for i := 0; i < 24; i++ {
		links := 1
		if i == 2 {
			links = 3
		}
		fmt.Fprintf(&ls, "-rw-r--r--   %d dev  staff   %5d Dec 11 10:15 artifact_%02d.js.map\n", links, 10000+i*128, i)
	}
	ls.WriteString("\nsrc/\n├── auth\n│   ├── middleware.ts\n│   └── session.ts\n└── generated\n")
	for i := 0; i < 14; i++ {
		prefix := "    ├── "
		if i == 13 {
			prefix = "    └── "
		}
		fmt.Fprintf(&ls, "%sgen_file_%02d.ts\n", prefix, i)
	}
	return ls.String()
}

func wave16ReplayTestRunnerFixture() string {
	var sb strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, "=== RUN   TestParallelCase_%02d\n=== PAUSE TestParallelCase_%02d\n", i, i)
	}
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, "=== CONT  TestParallelCase_%02d\n--- PASS: TestParallelCase_%02d (0.01s)\n", i, i)
	}
	sb.WriteString("=== RUN   TestCriticalFailure\n    auth_test.go:88: expected 401, got 500\n--- FAIL: TestCriticalFailure (0.02s)\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&sb, "tests/test_auth.py::test_token_case_%02d PASSED                             [ %2d%%]\n", i, (i+1)*8)
	}
	sb.WriteString("tests/test_auth.py::test_expired_rejected FAILED                    [ 90%]\n")
	return sb.String()
}

func wave16ReplayMarkdownTableFixture() string {
	var tbl strings.Builder
	tbl.WriteString("| Check ID | Module | Status | Latency |\n")
	tbl.WriteString("|-|:-:|:-|-:|\n")
	for i := 0; i < 42; i++ {
		status := "PASS"
		if i == 15 {
			status = "ERROR: timeout_exceeded"
		}
		fmt.Fprintf(&tbl, "| check_%02d | service_auth_module_component_v%d | %s | %dms |\n", i, i, status, 10+i)
	}
	return tbl.String()
}

func waitProxyWarmupDrained(t *testing.T, endpoint string, timeout time.Duration) {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(timeout)
	var lastOutstanding int64 = -1
	var lastErr error
	for {
		resp, err := client.Get(strings.TrimRight(endpoint, "/") + "/healthz")
		if err == nil {
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				rec, decErr := DecodeRecord(raw)
				if decErr == nil {
					if ps := object(rec["proxy_speed"]); ps != nil {
						if out, ok := integer(ps["warmup_outstanding"]); ok {
							lastOutstanding = out
							lastErr = nil
							if out == 0 {
								return
							}
						} else {
							lastErr = fmt.Errorf("missing proxy_speed.warmup_outstanding")
						}
					} else {
						lastErr = fmt.Errorf("missing proxy_speed in /healthz")
					}
				} else {
					lastErr = decErr
				}
			} else if readErr != nil {
				lastErr = readErr
			} else {
				lastErr = fmt.Errorf("/healthz status %d", resp.StatusCode)
			}
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for proxy_speed.warmup_outstanding == 0 (last=%d err=%v)", timeout, lastOutstanding, lastErr)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestRealBinaryWave16CodingAgentReplay(t *testing.T) {
	root := t.TempDir()
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		body, _ := DecodeRecord(raw)
		msgs := array(body["messages"])
		answer := "ok"
		if len(msgs) >= 2 {
			sysMsg := textValue(object(msgs[0])["content"])
			if strings.Contains(sysMsg, "语义对照审阅器") {
				answer = `{"pass":true,"missing":[]}`
			} else {
				inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"])))
				if err == nil {
					answer = compactMockCompilerText(textValue(inRec["original"]))
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
			"usage":   Record{"prompt_tokens": 90, "completion_tokens": 30},
		})
	}))
	defer compilerSrv.Close()

	profiles := Record{
		"replay": Record{
			"base_url":                   compilerSrv.URL,
			"api_key":                    "sk-replay-mock-compiler",
			"model":                      "mock-flash",
			"token_encoding":             "o200k_base",
			"compiler_input_usd_per_1m":  0.25,
			"compiler_output_usd_per_1m": 1.0,
			"consumer_input_usd_per_1m":  3.0,
			"cache_read_discount":        0.9,
		},
	}
	endpoint := startBabelServerProcess(t, root, profiles, "replay")

	gitDiffOut := wave16ReplayGitDiffFixture()
	lsTreeOut := wave16ReplayLsTreeFixture()
	testRunnerOut := wave16ReplayTestRunnerFixture()
	mdTableOut := wave16ReplayMarkdownTableFixture()
	recentOut := "recent build ok: 12 targets up-to-date"

	const (
		anthCachedSys = "Before editing any public function signature, interface, or configuration file, you must carefully inspect all existing callers, related unit tests, and downstream caller contracts across every package."
		nestedPrefix  = "Prefix user instruction preceding nested tool_result cache_control; must remain completely untouched."
		trailingText  = "Before editing any public function signature, interface, or configuration file, you must carefully inspect all existing callers, related unit tests, and downstream caller contracts across every package."
		rawToolOut    = "\u001b[32mExit code: 0\u001b[0m\n{\n  \"status\": \"ok\",\n  \"items\": [\n    {\"id\": \"w18-1\", \"note\": \"historical output\"}\n  ]\n}\n"
	)

	makeAnthTurn := func(turn int, outputs []string) Record {
		msgs := make([]any, 0, len(outputs)*2+1)
		for i, out := range outputs {
			callID := fmt.Sprintf("tu_%d", i+1)
			msgs = append(msgs,
				Record{"role": "assistant", "content": []any{Record{"type": "tool_use", "id": callID, "name": "bash", "input": Record{}}}},
				Record{"role": "user", "content": []any{Record{"type": "tool_result", "tool_use_id": callID, "content": out}}},
			)
		}
		msgs = append(msgs, Record{"role": "user", "content": fmt.Sprintf("Summarize turn %d", turn)})
		return Record{
			"turn":                       turn,
			"expect_cache_prefix_stable": true,
			"payload": Record{
				"model":      "claude-sonnet-4",
				"max_tokens": 128,
				"system":     []any{Record{"type": "text", "text": anthCachedSys, "cache_control": Record{"type": "ephemeral"}}},
				"messages":   msgs,
			},
		}
	}

	sessions := []Record{
		{
			"schema_version":      1,
			"id":                  "wave16-coding-anthropic-5t",
			"protocol":            "anthropic",
			"tool_result_distill": "epoch",
			"description":         "Wave 16 Anthropic multi-turn coding-agent outputs with system cache_control",
			"annotation_status":   AnnotationStatus,
			"turns": []any{
				makeAnthTurn(1, []string{gitDiffOut}),
				makeAnthTurn(2, []string{gitDiffOut, lsTreeOut}),
				makeAnthTurn(3, []string{gitDiffOut, lsTreeOut, testRunnerOut}),
				makeAnthTurn(4, []string{gitDiffOut, lsTreeOut, testRunnerOut, mdTableOut}),
				makeAnthTurn(5, []string{gitDiffOut, lsTreeOut, testRunnerOut, mdTableOut, recentOut}),
			},
		},
		{
			"schema_version":      1,
			"id":                  "wave16-coding-openai-2t",
			"protocol":            "openai",
			"tool_result_distill": "aggressive",
			"description":         "Wave 16 OpenAI aggressive coding-agent outputs",
			"annotation_status":   AnnotationStatus,
			"turns": []any{
				Record{
					"turn":                       1,
					"expect_cache_prefix_stable": false,
					"payload": Record{
						"model": "gpt-4o",
						"messages": []any{
							Record{"role": "system", "content": "Inspect coding tool outputs."},
							Record{"role": "assistant", "tool_calls": []any{Record{"id": "c1", "type": "function"}}},
							Record{"role": "tool", "tool_call_id": "c1", "content": gitDiffOut},
							Record{"role": "user", "content": "Next run ls and tests"},
						},
					},
				},
				Record{
					"turn":                       2,
					"expect_cache_prefix_stable": false,
					"payload": Record{
						"model": "gpt-4o",
						"messages": []any{
							Record{"role": "system", "content": "Inspect coding tool outputs."},
							Record{"role": "assistant", "tool_calls": []any{Record{"id": "c1", "type": "function"}}},
							Record{"role": "tool", "tool_call_id": "c1", "content": gitDiffOut},
							Record{"role": "assistant", "tool_calls": []any{Record{"id": "c2", "type": "function"}}},
							Record{"role": "tool", "tool_call_id": "c2", "content": lsTreeOut},
							Record{"role": "assistant", "tool_calls": []any{Record{"id": "c3", "type": "function"}}},
							Record{"role": "tool", "tool_call_id": "c3", "content": testRunnerOut},
							Record{"role": "assistant", "tool_calls": []any{Record{"id": "c4", "type": "function"}}},
							Record{"role": "tool", "tool_call_id": "c4", "content": mdTableOut},
							Record{"role": "assistant", "tool_calls": []any{Record{"id": "c5", "type": "function"}}},
							Record{"role": "tool", "tool_call_id": "c5", "content": recentOut},
							Record{"role": "user", "content": "Report findings"},
						},
					},
				},
			},
		},
		{
			"schema_version":    1,
			"id":                "wave16-cached-responses-2t",
			"protocol":          "responses",
			"description":       "Wave 15/16 Responses prompt_cache_key + nested cache_control stability",
			"annotation_status": AnnotationStatus,
			"turns": []any{
				Record{
					"turn":                       1,
					"expect_cache_prefix_stable": true,
					"payload": Record{
						"model":            "gpt-5",
						"prompt_cache_key": "w18-resp-key",
						"instructions":     anthCachedSys,
						"tools":            []any{Record{"type": "function", "name": "bash", "parameters": Record{"type": "object", "required": []any{}, "properties": Record{}}}},
						"input": []any{
							Record{"type": "function_call", "call_id": "r1", "name": "bash"},
							Record{"type": "function_call_output", "call_id": "r1", "output": rawToolOut},
							Record{
								"type": "message",
								"role": "user",
								"content": []any{
									Record{"type": "input_text", "text": nestedPrefix},
									Record{"type": "tool_result", "content": []any{Record{"type": "input_text", "text": "cached", "cache_control": Record{"type": "ephemeral"}}}},
									Record{"type": "input_text", "text": trailingText},
								},
							},
						},
					},
				},
				Record{
					"turn":                       2,
					"expect_cache_prefix_stable": true,
					"payload": Record{
						"model":            "gpt-5",
						"prompt_cache_key": "w18-resp-key",
						"instructions":     anthCachedSys,
						"tools":            []any{Record{"type": "function", "name": "bash", "parameters": Record{"type": "object", "required": []any{}, "properties": Record{}}}},
						"input": []any{
							Record{"type": "function_call", "call_id": "r1", "name": "bash"},
							Record{"type": "function_call_output", "call_id": "r1", "output": rawToolOut},
							Record{"type": "message", "role": "user", "content": trailingText},
						},
					},
				},
			},
		},
		{
			"schema_version":    1,
			"id":                "wave16-cached-gemini-2t",
			"protocol":          "gemini",
			"endpoint_path":     "/v1beta/models/gemini-2.5-flash:generateContent",
			"description":       "Wave 16 Gemini cachedContent prefix stability",
			"annotation_status": AnnotationStatus,
			"turns": []any{
				Record{
					"turn":                       1,
					"expect_cache_prefix_stable": true,
					"payload": Record{
						"cachedContent":     "cachedContents/w18-gem",
						"systemInstruction": Record{"parts": []any{Record{"text": anthCachedSys}}},
						"tools":             []any{Record{"functionDeclarations": []any{Record{"name": "bash", "parametersJsonSchema": Record{"type": "object"}}}}},
						"contents":          []any{Record{"role": "user", "parts": []any{Record{"text": trailingText}}}},
					},
				},
				Record{
					"turn":                       2,
					"expect_cache_prefix_stable": true,
					"payload": Record{
						"cachedContent":     "cachedContents/w18-gem",
						"systemInstruction": Record{"parts": []any{Record{"text": anthCachedSys}}},
						"tools":             []any{Record{"functionDeclarations": []any{Record{"name": "bash", "parametersJsonSchema": Record{"type": "object"}}}}},
						"contents": []any{
							Record{"role": "model", "parts": []any{Record{"functionCall": Record{"name": "bash", "args": Record{}}}}},
							Record{"role": "user", "parts": []any{Record{"functionResponse": Record{"name": "bash", "response": Record{"output": rawToolOut}}}}},
							Record{"role": "user", "parts": []any{Record{"text": trailingText}}},
						},
					},
				},
			},
		},
	}

	sessionsPath := filepath.Join(root, "wave16_sessions.jsonl")
	var sessBuf bytes.Buffer
	for _, s := range sessions {
		line, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		sessBuf.Write(line)
		sessBuf.WriteByte('\n')
	}
	if err := os.WriteFile(sessionsPath, sessBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	// 1) Replay against built-in --mock-upstream in two deterministic phases:
	//    Phase 1a runs the first 3 sessions (Anthropic, OpenAI, Responses), then we
	//    drain /healthz proxy_speed.warmup_outstanding == 0 so async warmup triggered
	//    on wave16-cached-responses-2t Turn 2 lands in cache before Phase 1b replays
	//    wave16-cached-gemini-2t (eliminating the non-race warmup timing flake).
	outPath1 := filepath.Join(root, "wave16-replay-phase1.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--sessions", sessionsPath,
		"--session-id", "wave16-coding-anthropic-5t",
		"--session-id", "wave16-coding-openai-2t",
		"--session-id", "wave16-cached-responses-2t",
		"--endpoint", endpoint,
		"--max-requests", "20",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", outPath1,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("wave16 phase1 proxy-replay against real binary failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	summary1, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode wave16 phase1 summary: %v\n%s", err, stdout.String())
	}
	t.Logf("wave16_real_binary_phase1_summary: %s", strings.TrimSpace(stdout.String()))

	waitProxyWarmupDrained(t, endpoint, 5*time.Second)

	outPath2 := filepath.Join(root, "wave16-replay-phase2-gemini.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--sessions", sessionsPath,
		"--session-id", "wave16-cached-gemini-2t",
		"--endpoint", endpoint,
		"--max-requests", "10",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", outPath2,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("wave16 phase2 gemini proxy-replay against real binary failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	summary2, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode wave16 phase2 summary: %v\n%s", err, stdout.String())
	}
	t.Logf("wave16_real_binary_phase2_summary: %s", strings.TrimSpace(stdout.String()))

	errTurns1, _ := integer(summary1["error_turns"])
	errTurns2, _ := integer(summary2["error_turns"])
	if errTurns1 != 0 || errTurns2 != 0 {
		t.Fatalf("expected 0 error_turns, got phase1=%v phase2=%v", summary1["error_turns"], summary2["error_turns"])
	}
	totalTurns1, _ := integer(summary1["total_turns"])
	totalTurns2, _ := integer(summary2["total_turns"])
	if totalTurns1 != 9 || totalTurns2 != 2 || totalTurns1+totalTurns2 != 11 {
		t.Fatalf("expected 9+2=11 executed turns, got phase1=%v phase2=%v", summary1["total_turns"], summary2["total_turns"])
	}
	violations1, _ := integer(summary1["cache_prefix_violations"])
	violations2, _ := integer(summary2["cache_prefix_violations"])
	if violations1 != 0 || violations2 != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got phase1=%v phase2=%v", summary1["cache_prefix_violations"], summary2["cache_prefix_violations"])
	}
	checks1, _ := integer(summary1["cache_prefix_checks"])
	checks2, _ := integer(summary2["cache_prefix_checks"])
	if checks1 != 7 || checks2 != 2 || checks1+checks2 != 9 {
		t.Fatalf("expected 7+2=9 cache_prefix_checks (5 anth + 2 resp + 2 gem), got phase1=%v phase2=%v", summary1["cache_prefix_checks"], summary2["cache_prefix_checks"])
	}
	adopted1, _ := integer(summary1["adopted_turns"])
	adopted2, _ := integer(summary2["adopted_turns"])
	if adopted2 != 2 {
		t.Fatalf("expected both cached Gemini turns to adopt after warmup drain, got phase2 adopted_turns=%v", summary2["adopted_turns"])
	}
	if adopted1+adopted2 < 4 {
		t.Fatalf("expected >=4 adopted_turns across Wave 16 coding-agent + cached sessions, got phase1=%v phase2=%v", summary1["adopted_turns"], summary2["adopted_turns"])
	}
	savedTok1, _ := integer(summary1["total_saved_tokens"])
	savedTok2, _ := integer(summary2["total_saved_tokens"])
	if savedTok1 <= 0 || savedTok2 <= 0 {
		t.Fatalf("expected positive total_saved_tokens in both phases, got phase1=%v phase2=%v", summary1["total_saved_tokens"], summary2["total_saved_tokens"])
	}
	delta := object(summary1["proxy_healthz_delta"])
	if delta == nil {
		t.Fatalf("missing proxy_healthz_delta")
	}
	if distilled, _ := integer(delta["tool_result_distilled_total"]); distilled <= 0 {
		t.Fatalf("expected positive tool_result_distilled_total, got %v", delta["tool_result_distilled_total"])
	}
	if compacted, _ := integer(delta["tool_result_compacted_total"]); compacted <= 0 {
		t.Fatalf("expected positive tool_result_compacted_total, got %v", delta["tool_result_compacted_total"])
	}
	delta2 := object(summary2["proxy_healthz_delta"])
	if delta2 == nil {
		t.Fatalf("missing phase2 proxy_healthz_delta")
	}
	if cacheHits, _ := integer(delta2["cache_hit_total"]); cacheHits < 2 {
		t.Fatalf("expected >=2 cache_hit_total for cached Gemini turns after warmup drain, got %v", delta2["cache_hit_total"])
	}

	rawLog1, err := os.ReadFile(outPath1)
	if err != nil {
		t.Fatal(err)
	}
	rawLog2, err := os.ReadFile(outPath2)
	if err != nil {
		t.Fatal(err)
	}
	var anthT5Adopted, oaT2Adopted bool
	anthPreEpochPassthrough := make(map[int64]bool, 3)
	gemAdoptedTurns := make(map[int64]bool, 2)
	for _, rawLog := range [][]byte{rawLog1, rawLog2} {
		for _, line := range bytes.Split(bytes.TrimSpace(rawLog), []byte("\n")) {
			rec, decErr := DecodeRecord(line)
			if decErr != nil {
				t.Fatal(decErr)
			}
			if textValue(rec["record_type"]) != "observation" {
				continue
			}
			sid := textValue(rec["session_id"])
			turn, _ := integer(rec["turn"])
			status := textValue(rec["babel_status"])
			saved, _ := integer(rec["header_saved_tokens"])
			if sid == "wave16-coding-anthropic-5t" && turn >= 2 && turn <= 4 {
				if status == "adopted" || saved != 0 {
					t.Fatalf("expected Anthropic pre-epoch turn %d not to adopt with 0 saved tokens, got status=%q saved=%d", turn, status, saved)
				}
				anthPreEpochPassthrough[turn] = true
			}
			if sid == "wave16-coding-anthropic-5t" && turn == 5 && status == "adopted" && saved > 0 {
				anthT5Adopted = true
			}
			if sid == "wave16-coding-openai-2t" && turn == 2 && status == "adopted" && saved > 0 {
				oaT2Adopted = true
			}
			if sid == "wave16-cached-gemini-2t" && (turn == 1 || turn == 2) {
				if status != "adopted" || saved <= 0 {
					t.Fatalf("expected cached Gemini turn %d to hit cache and adopt, got status=%q saved=%d", turn, status, saved)
				}
				gemAdoptedTurns[turn] = true
			}
		}
	}
	if len(anthPreEpochPassthrough) != 3 || !anthT5Adopted || !oaT2Adopted || len(gemAdoptedTurns) != 2 {
		t.Fatalf("expected Anthropic turns 2-4 passthrough, turn 5 + OpenAI turn 2 + both Gemini turns adopted cleanly: preEpoch=%v anthT5=%v oaT2=%v gem=%v", anthPreEpochPassthrough, anthT5Adopted, oaT2Adopted, gemAdoptedTurns)
	}

	// 2) Replay against a capturing upstream to verify the real compiled binary preserved
	//    Wave 16 git diff headers/@@, ls -l/tree details, test-runner failures, and Markdown tables.
	var (
		capMu       sync.Mutex
		capPayloads = make(map[string][]byte)
	)
	captureSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sid := r.Header.Get("X-Replay-Session")
		turn := r.Header.Get("X-Replay-Turn")
		capMu.Lock()
		capPayloads[sid+"\x00"+turn] = raw
		capMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = io.WriteString(w, `{"id":"msg_cap","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":50}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chat_cap","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":50}}`)
	}))
	defer captureSrv.Close()

	capOutPath := filepath.Join(root, "wave16-capture.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"proxy-replay", "--live",
		"--upstream", captureSrv.URL,
		"--sessions", sessionsPath,
		"--session-id", "wave16-coding-anthropic-5t",
		"--session-id", "wave16-coding-openai-2t",
		"--endpoint", endpoint,
		"--max-requests", "10",
		"--output", capOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("wave16 capture replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	capMu.Lock()
	defer capMu.Unlock()
	expectedPreEpoch := [][]string{
		2: {gitDiffOut, lsTreeOut},
		3: {gitDiffOut, lsTreeOut, testRunnerOut},
		4: {gitDiffOut, lsTreeOut, testRunnerOut, mdTableOut},
	}
	for _, turn := range []int{2, 3, 4} {
		preDoc, decErr := DecodeRecord(capPayloads[fmt.Sprintf("wave16-coding-anthropic-5t\x00%d", turn)])
		if decErr != nil {
			t.Fatalf("decode captured anthropic pre-epoch turn %d: %v", turn, decErr)
		}
		preMsgs := array(preDoc["messages"])
		for idx, wantOut := range expectedPreEpoch[turn] {
			gotOut := textValue(object(array(object(preMsgs[idx*2+1])["content"])[0])["content"])
			if gotOut != wantOut {
				t.Fatalf("real binary anthropic epoch turn %d batch[%d] mutated before epoch commit", turn, idx)
			}
		}
	}
	anthDoc, err := DecodeRecord(capPayloads["wave16-coding-anthropic-5t\x005"])
	if err != nil {
		t.Fatalf("decode captured anthropic turn 5: %v", err)
	}
	oaDoc, err := DecodeRecord(capPayloads["wave16-coding-openai-2t\x002"])
	if err != nil {
		t.Fatalf("decode captured openai turn 2: %v", err)
	}

	anthMsgs := array(anthDoc["messages"])
	anthJoined := fmt.Sprintf("%s\n%s\n%s\n%s\n%s",
		textValue(object(array(object(anthMsgs[1])["content"])[0])["content"]),
		textValue(object(array(object(anthMsgs[3])["content"])[0])["content"]),
		textValue(object(array(object(anthMsgs[5])["content"])[0])["content"]),
		textValue(object(array(object(anthMsgs[7])["content"])[0])["content"]),
		textValue(object(array(object(anthMsgs[9])["content"])[0])["content"]),
	)
	oaMsgs := array(oaDoc["messages"])
	oaJoined := fmt.Sprintf("%s\n%s\n%s\n%s\n%s",
		textValue(object(oaMsgs[2])["content"]),
		textValue(object(oaMsgs[4])["content"]),
		textValue(object(oaMsgs[6])["content"]),
		textValue(object(oaMsgs[8])["content"]),
		textValue(object(oaMsgs[10])["content"]),
	)

	for label, joined := range map[string]string{"anthropic_turn5": anthJoined, "openai_turn2": oaJoined} {
		for _, want := range []string{
			"diff --git a/auth/middleware.go b/auth/middleware.go",
			"@@ -200,11 +200,12 @@ func rule9(ctx context.Context) error {",
			"new file mode 100644",
			"rename from old_name.go",
			"Binary files a/logo.png and b/logo.png differ",
			"[ls -l common: -rw-r--r-- 1 dev:staff Dec 11 10:15]",
			"-rw-r--r-- 3 dev staff",
			"file  with  spaces 00.txt",
			"├── auth",
			"TestCriticalFailure",
			"auth_test.go:88: expected 401, got 500",
			"tests/test_auth.py::test_expired_rejected FAILED",
			"| Check ID | Module | Status | Latency |",
			"|-|:-:|:-|-:|",
			"ERROR: timeout_exceeded",
			recentOut,
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("real binary %s missing %q", label, want)
			}
		}
		for _, folded := range []string{"index 8a31f21..c94e01b", "--- a/auth/middleware.go"} {
			if strings.Contains(joined, folded) {
				t.Fatalf("real binary %s failed to fold %q", label, folded)
			}
		}
	}
}

func TestRealBinaryV23ProxyCodeDedupPresetsAndMultimodalSafety(t *testing.T) {
	if strings.TrimSpace(os.Getenv("BABEL_TEST_BINARY")) == "" {
		t.Skip("set BABEL_TEST_BINARY to a built Babel binary for v2.3 proxy E2E")
	}

	httpClient := &http.Client{Timeout: 10 * time.Second}

	fetchHealthz := func(t *testing.T, endpoint string) Record {
		t.Helper()
		resp, err := httpClient.Get(endpoint + "/healthz")
		if err != nil {
			t.Fatalf("GET /healthz: %v", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /healthz status=%d err=%v body=%s", resp.StatusCode, readErr, raw)
		}
		rec, err := DecodeRecord(raw)
		if err != nil {
			t.Fatalf("decode /healthz: %v", err)
		}
		return rec
	}

	t.Run("code_block_dedup", func(t *testing.T) {
		root := t.TempDir()
		var (
			upMu     sync.Mutex
			captured Record
		)
		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
			rec, _ := DecodeRecord(raw)
			upMu.Lock()
			captured = rec
			upMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat_dedup","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":120,"completion_tokens":8}}`)
		}))
		defer upSrv.Close()

		profiles := Record{
			"dedup": Record{
				"token_encoding":  "o200k_base",
				"upstream_openai": upSrv.URL + "/v1",
				"strategy_preset": "balanced",
			},
		}
		endpoint := startBabelServerProcess(t, root, profiles, "dedup")

		var codeBlock strings.Builder
		codeBlock.WriteString("```go\npackage auth\n\nimport \"context\"\n\n")
		for i := 1; i <= 65; i++ {
			fmt.Fprintf(&codeBlock, "func validateRule_%02d(ctx context.Context, tenant string, quota int) bool { return tenant != \"\" && quota >= %d }\n", i, i)
		}
		codeBlock.WriteString("```\n")
		sharedFence := codeBlock.String()

		turnOutputs := make([]string, 5)
		msgs := make([]any, 0, 12)
		msgs = append(msgs, Record{"role": "system", "content": "Inspect repeated Read tool outputs."})
		for i := 1; i <= 5; i++ {
			cid := fmt.Sprintf("read_%d", i)
			// Distinct per-turn wrapper around the same fenced code block exercises
			// sub-output code_block_dedup rather than whole-output exact dedup.
			turnOutputs[i-1] = fmt.Sprintf("Step %d Read internal/auth/rules.go:\n%s", i, sharedFence)
			msgs = append(msgs,
				Record{"role": "assistant", "tool_calls": []any{Record{"id": cid, "type": "function", "function": Record{"name": "Read", "arguments": "{}"}}}},
				Record{"role": "tool", "tool_call_id": cid, "content": turnOutputs[i-1]},
			)
		}
		msgs = append(msgs, Record{"role": "user", "content": "Summarize the auth rules."})

		rawReq, err := json.Marshal(Record{"model": "gpt-4o-mini", "messages": msgs})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, endpoint+"/v1/chat/completions", bytes.NewReader(rawReq))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-dedup-test")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("POST /v1/chat/completions: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("code_block_dedup status=%d body=%s", resp.StatusCode, respBody)
		}
		if got := resp.Header.Get("X-Babel-Status"); got != "adopted" {
			t.Fatalf("expected X-Babel-Status=adopted on code_block_dedup, got %q", got)
		}
		savedTok, _ := strconv.Atoi(resp.Header.Get("X-Babel-Saved-Tokens"))
		if savedTok <= 0 {
			t.Fatalf("expected positive X-Babel-Saved-Tokens on code_block_dedup, got %q", resp.Header.Get("X-Babel-Saved-Tokens"))
		}

		upMu.Lock()
		capMsgs := array(captured["messages"])
		upMu.Unlock()
		var toolContents []string
		for _, m := range capMsgs {
			mm := object(m)
			if textValue(mm["role"]) == "tool" {
				toolContents = append(toolContents, textValue(mm["content"]))
			}
		}
		if len(toolContents) != 5 {
			t.Fatalf("expected 5 forwarded tool outputs, got %d", len(toolContents))
		}
		folded := 0
		for i := 0; i < 3; i++ {
			if strings.Contains(toolContents[i], "[babel-ref: duplicate code block") {
				folded++
			}
		}
		if folded != 3 {
			t.Fatalf("expected turns 1..3 folded via [babel-ref: duplicate code block], folded=%d (t1=%q)", folded, toolContents[0])
		}
		if toolContents[3] != turnOutputs[3] || toolContents[4] != turnOutputs[4] {
			t.Fatalf("expected anchor turn 4 and recent turn 5 preserved verbatim")
		}

		// Confirm /api/logs records strategy="code_block_dedup".
		logsResp, err := httpClient.Get(endpoint + "/api/logs")
		if err != nil {
			t.Fatalf("GET /api/logs: %v", err)
		}
		logsRaw, _ := io.ReadAll(io.LimitReader(logsResp.Body, 2<<20))
		_ = logsResp.Body.Close()
		logsDoc, err := DecodeRecord(logsRaw)
		if err != nil {
			t.Fatalf("decode /api/logs: %v", err)
		}
		foundCodeBlockStrategy := false
		for _, entry := range array(logsDoc["logs"]) {
			if textValue(object(entry)["strategy"]) == "code_block_dedup" {
				foundCodeBlockStrategy = true
				break
			}
		}
		if !foundCodeBlockStrategy {
			t.Fatalf("expected /api/logs to contain strategy=code_block_dedup, got: %s", logsRaw)
		}
	})

	t.Run("local_only_zero_compiler_calls", func(t *testing.T) {
		root := t.TempDir()
		var compilerCalls atomic.Int64
		compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			compilerCalls.Add(1)
			http.Error(w, "compiler must not be called in local_only preset", http.StatusInternalServerError)
		}))
		defer compilerSrv.Close()

		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat_local","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":50,"completion_tokens":5}}`)
		}))
		defer upSrv.Close()

		profiles := Record{
			"local": Record{
				"base_url":        compilerSrv.URL,
				"api_key":         "sk-unused-in-local-only",
				"model":           "mock-compiler",
				"token_encoding":  "o200k_base",
				"upstream_openai": upSrv.URL + "/v1",
				"strategy_preset": "local_only",
			},
		}
		endpoint := startBabelServerProcess(t, root, profiles, "local")

		hz := fetchHealthz(t, endpoint)
		if textValue(hz["effective_preset"]) != "local_only" {
			t.Fatalf("expected /healthz effective_preset=local_only, got %v", hz["effective_preset"])
		}

		longSystem := "Before editing any public function signature, interface, or configuration file, you must carefully inspect all existing callers, related unit tests, and downstream caller contracts across every package. Never drop numerical bounds or error codes."
		noisyTool := "\u001b[32mExit code: 0\u001b[0m\n{\n  \"status\": \"ok\",\n  \"items\": [\n    {\"id\": \"item-1\", \"note\": \"pretty printed historical output\"},\n    {\"id\": \"item-2\", \"note\": \"extra whitespace should compact deterministically\"}\n  ]\n}\n"

		for turn := 1; turn <= 3; turn++ {
			payload := Record{
				"model": "gpt-4o-mini",
				"messages": []any{
					Record{"role": "system", "content": longSystem},
					Record{"role": "assistant", "tool_calls": []any{Record{"id": "c1", "type": "function"}}},
					Record{"role": "tool", "tool_call_id": "c1", "content": noisyTool},
					Record{"role": "assistant", "tool_calls": []any{Record{"id": "c2", "type": "function"}}},
					Record{"role": "tool", "tool_call_id": "c2", "content": "ok step 2"},
					Record{"role": "assistant", "tool_calls": []any{Record{"id": "c3", "type": "function"}}},
					Record{"role": "tool", "tool_call_id": "c3", "content": "ok step 3"},
					Record{"role": "user", "content": longSystem},
				},
			}
			rawReq, _ := json.Marshal(payload)
			req, _ := http.NewRequest(http.MethodPost, endpoint+"/v1/chat/completions", bytes.NewReader(rawReq))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-local-only-test")
			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("local_only turn %d failed: %v", turn, err)
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("local_only turn %d status=%d", turn, resp.StatusCode)
			}
			savedTok, _ := strconv.Atoi(resp.Header.Get("X-Babel-Saved-Tokens"))
			if resp.Header.Get("X-Babel-Status") != "adopted" || savedTok <= 0 {
				t.Fatalf("local_only turn %d expected local compaction adoption, got status=%q saved=%q", turn, resp.Header.Get("X-Babel-Status"), resp.Header.Get("X-Babel-Saved-Tokens"))
			}
		}

		waitProxyWarmupDrained(t, endpoint, 5*time.Second)
		if calls := compilerCalls.Load(); calls != 0 {
			t.Fatalf("local_only preset must make 0 compiler calls, got %d", calls)
		}
	})

	t.Run("instant_preset_nonblocking_and_warmup_cache_reuse", func(t *testing.T) {
		root := t.TempDir()
		var compilerCalls atomic.Int64
		compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			compilerCalls.Add(1)
			raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
			body, _ := DecodeRecord(raw)
			msgs := array(body["messages"])
			answer := "ok"
			if len(msgs) >= 2 {
				sysMsg := textValue(object(msgs[0])["content"])
				if strings.Contains(sysMsg, "语义对照审阅器") {
					answer = `{"pass":true,"missing":[]}`
				} else {
					inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"])))
					if err == nil {
						answer = compactMockCompilerText(textValue(inRec["original"]))
					}
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(Record{
				"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
				"usage":   Record{"prompt_tokens": 80, "completion_tokens": 25},
			})
		}))
		defer compilerSrv.Close()

		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat_instant","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":60,"completion_tokens":6}}`)
		}))
		defer upSrv.Close()

		profiles := Record{
			"inst": Record{
				"base_url":        compilerSrv.URL,
				"api_key":         "sk-instant-compiler",
				"model":           "mock-flash",
				"token_encoding":  "o200k_base",
				"upstream_openai": upSrv.URL + "/v1",
				"strategy_preset": "instant",
			},
		}
		endpoint := startBabelServerProcess(t, root, profiles, "inst")

		hz := fetchHealthz(t, endpoint)
		if textValue(hz["effective_preset"]) != "instant" {
			t.Fatalf("expected /healthz effective_preset=instant, got %v", hz["effective_preset"])
		}

		sysPrompt := "Before editing any public function signature, interface, or configuration file, you must carefully inspect all existing callers, related unit tests, and downstream caller contracts across every package."
		sendTurn := func(userText string) http.Header {
			payload := Record{
				"model": "gpt-4o-mini",
				"messages": []any{
					Record{"role": "system", "content": sysPrompt},
					Record{"role": "user", "content": userText},
				},
			}
			rawReq, _ := json.Marshal(payload)
			req, _ := http.NewRequest(http.MethodPost, endpoint+"/v1/chat/completions", bytes.NewReader(rawReq))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-instant-test")
			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("instant POST /v1/chat/completions failed: %v", err)
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("instant status=%d", resp.StatusCode)
			}
			return resp.Header
		}

		// Turn 1 triggers async warmup of repeated system prompt without blocking; drain warmup then Turn 2 hits cache.
		h1 := sendTurn("first instant request")
		if h1.Get("X-Babel-Status") == "adopted" {
			t.Fatalf("instant Turn 1 unexpectedly adopted synchronously before warmup: status=%q", h1.Get("X-Babel-Status"))
		}
		waitProxyWarmupDrained(t, endpoint, 5*time.Second)

		h2 := sendTurn("second instant request")
		saved2, _ := strconv.Atoi(h2.Get("X-Babel-Saved-Tokens"))
		if h2.Get("X-Babel-Status") != "adopted" || saved2 <= 0 {
			t.Fatalf("instant Turn 2 expected cache hit adoption after warmup drain, got status=%q saved=%q", h2.Get("X-Babel-Status"), h2.Get("X-Babel-Saved-Tokens"))
		}
		if compilerCalls.Load() == 0 {
			t.Fatalf("expected instant preset async warmup to invoke compiler at least once")
		}
	})

	t.Run("multimodal_safety_and_gemini_prompt_feedback", func(t *testing.T) {
		root := t.TempDir()
		rawPDF := bytes.Repeat([]byte("%PDF-1.7\n1 0 obj << /Type /Catalog >> endobj\n"), 2200)
		b64PDF := base64.StdEncoding.EncodeToString(rawPDF)
		rawPNG := bytes.Repeat([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0xde, 0xad, 0xbe, 0xef}, 8000)
		b64PNG := base64.StdEncoding.EncodeToString(rawPNG)
		pngDataURI := "data:image/png;base64," + b64PNG

		var (
			upMu       sync.Mutex
			anthBody   []byte
			respBody   []byte
			geminiBody []byte
		)
		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
			switch {
			case strings.HasPrefix(r.URL.Path, "/v1/messages"):
				upMu.Lock()
				anthBody = body
				upMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"msg_mm","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":40}}`)
			case strings.HasPrefix(r.URL.Path, "/v1/responses"):
				upMu.Lock()
				respBody = body
				upMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"resp_mm","status":"completed","usage":{"input_tokens":30}}`)
			case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"},\"usageMetadata\":{\"promptTokenCount\":512}}\n\n")
			case strings.HasSuffix(r.URL.Path, ":generateContent"):
				upMu.Lock()
				geminiBody = body
				upMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":45}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer upSrv.Close()

		profiles := Record{
			"mm": Record{
				"token_encoding":     "o200k_base",
				"upstream_anthropic": upSrv.URL,
				"upstream_openai":    upSrv.URL + "/v1",
				"upstream_gemini":    upSrv.URL,
				"strategy_preset":    "local_only",
			},
		}
		endpoint := startBabelServerProcess(t, root, profiles, "mm")

		// 1) Anthropic document block inside tool_result
		anthPayload := Record{
			"model":      "claude-sonnet-4",
			"max_tokens": 64,
			"messages": []any{
				Record{"role": "assistant", "content": []any{Record{"type": "tool_use", "id": "tu_doc", "name": "read_pdf", "input": Record{}}}},
				Record{"role": "user", "content": []any{Record{
					"type":        "tool_result",
					"tool_use_id": "tu_doc",
					"content": []any{
						Record{"type": "text", "text": "Attached PDF document."},
						Record{"type": "document", "source": Record{"type": "base64", "media_type": "application/pdf", "data": b64PDF}},
					},
				}}},
				Record{"role": "assistant", "content": "Noted."},
				Record{"role": "user", "content": "Summarize page 1."},
			},
		}
		rawAnth, _ := json.Marshal(anthPayload)
		reqAnth, _ := http.NewRequest(http.MethodPost, endpoint+"/v1/messages", bytes.NewReader(rawAnth))
		reqAnth.Header.Set("Content-Type", "application/json")
		reqAnth.Header.Set("x-api-key", "sk-ant-mm")
		rAnth, err := httpClient.Do(reqAnth)
		if err != nil {
			t.Fatalf("POST /v1/messages document: %v", err)
		}
		_, _ = io.ReadAll(rAnth.Body)
		_ = rAnth.Body.Close()
		if rAnth.StatusCode != http.StatusOK {
			t.Fatalf("Anthropic document status=%d", rAnth.StatusCode)
		}
		if origHdr := rAnth.Header.Get("X-Babel-Request-Original-Tokens"); origHdr != "" {
			if n, err := strconv.Atoi(origHdr); err != nil || n > 500 {
				t.Fatalf("Anthropic document inflated X-Babel-Request-Original-Tokens=%q (want <=500)", origHdr)
			}
		}
		upMu.Lock()
		anthHasPDF := bytes.Contains(anthBody, []byte(b64PDF))
		upMu.Unlock()
		if !anthHasPDF {
			t.Fatalf("Anthropic upstream body corrupted base64 PDF document payload")
		}

		// 2) OpenAI Responses computer_screenshot + input_image
		responsesPayload := Record{
			"model": "computer-use-preview",
			"input": []any{
				Record{
					"type":    "computer_call_output",
					"call_id": "cc_1",
					"output": Record{
						"type":      "computer_screenshot",
						"image_url": pngDataURI,
					},
				},
				Record{
					"type": "message",
					"role": "user",
					"content": []any{
						Record{"type": "input_text", "text": "Click the login button."},
						Record{"type": "input_image", "image_url": pngDataURI},
					},
				},
			},
		}
		rawResp, _ := json.Marshal(responsesPayload)
		reqResp, _ := http.NewRequest(http.MethodPost, endpoint+"/v1/responses", bytes.NewReader(rawResp))
		reqResp.Header.Set("Content-Type", "application/json")
		reqResp.Header.Set("Authorization", "Bearer sk-oa-mm")
		rResp, err := httpClient.Do(reqResp)
		if err != nil {
			t.Fatalf("POST /v1/responses computer_screenshot: %v", err)
		}
		_, _ = io.ReadAll(rResp.Body)
		_ = rResp.Body.Close()
		if rResp.StatusCode != http.StatusOK {
			t.Fatalf("Responses computer_screenshot status=%d", rResp.StatusCode)
		}
		if origHdr := rResp.Header.Get("X-Babel-Request-Original-Tokens"); origHdr != "" {
			if n, err := strconv.Atoi(origHdr); err != nil || n > 500 {
				t.Fatalf("Responses computer_screenshot inflated X-Babel-Request-Original-Tokens=%q (want <=500)", origHdr)
			}
		}
		upMu.Lock()
		respHasPNG := bytes.Contains(respBody, []byte(pngDataURI))
		upMu.Unlock()
		if !respHasPNG {
			t.Fatalf("Responses upstream body corrupted computer_screenshot/input_image payload")
		}

		// 3) Gemini inlineData (verbatim preservation + no token inflation)
		gemInlinePayload := Record{
			"contents": []any{
				Record{
					"role": "user",
					"parts": []any{
						Record{"text": "Describe this screenshot."},
						Record{"inlineData": Record{"mimeType": "image/png", "data": b64PNG}},
					},
				},
			},
		}
		rawGem, _ := json.Marshal(gemInlinePayload)
		reqGem, _ := http.NewRequest(http.MethodPost, endpoint+"/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(rawGem))
		reqGem.Header.Set("Content-Type", "application/json")
		reqGem.Header.Set("x-goog-api-key", "gem-mm-key")
		rGem, err := httpClient.Do(reqGem)
		if err != nil {
			t.Fatalf("POST Gemini inlineData: %v", err)
		}
		_, _ = io.ReadAll(rGem.Body)
		_ = rGem.Body.Close()
		if rGem.StatusCode != http.StatusOK {
			t.Fatalf("Gemini inlineData status=%d", rGem.StatusCode)
		}
		if origHdr := rGem.Header.Get("X-Babel-Request-Original-Tokens"); origHdr != "" {
			if n, err := strconv.Atoi(origHdr); err != nil || n > 500 {
				t.Fatalf("Gemini inlineData inflated X-Babel-Request-Original-Tokens=%q (want <=500)", origHdr)
			}
		}
		upMu.Lock()
		gemHasPNG := bytes.Contains(geminiBody, []byte(b64PNG))
		upMu.Unlock()
		if !gemHasPNG {
			t.Fatalf("Gemini upstream body corrupted inlineData base64 payload")
		}

		// 4) Gemini SSE promptFeedback.blockReason completes cleanly without bumping upstream_error_total
		beforeMetrics := object(fetchHealthz(t, endpoint)["metrics"])
		beforeErr, _ := integer(beforeMetrics["upstream_error_total"])

		reqSSE, _ := http.NewRequest(http.MethodPost, endpoint+"/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"safety block check"}]}]}`))
		reqSSE.Header.Set("Content-Type", "application/json")
		reqSSE.Header.Set("x-goog-api-key", "gem-mm-key")
		rSSE, err := httpClient.Do(reqSSE)
		if err != nil {
			t.Fatalf("POST Gemini SSE promptFeedback: %v", err)
		}
		sseBody, _ := io.ReadAll(rSSE.Body)
		_ = rSSE.Body.Close()
		if rSSE.StatusCode != http.StatusOK {
			t.Fatalf("Gemini SSE promptFeedback status=%d body=%s", rSSE.StatusCode, sseBody)
		}
		if !strings.Contains(string(sseBody), `"promptFeedback"`) {
			t.Fatalf("Gemini SSE body missing promptFeedback: %s", sseBody)
		}

		afterMetrics := object(fetchHealthz(t, endpoint)["metrics"])
		afterErr, _ := integer(afterMetrics["upstream_error_total"])
		if afterErr != beforeErr {
			t.Fatalf("Gemini SSE promptFeedback.blockReason falsely bumped upstream_error_total: %d -> %d", beforeErr, afterErr)
		}
	})
}

func TestRealBinaryWave61ModernProtocolsReplay(t *testing.T) {
	root := t.TempDir()
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		body, _ := DecodeRecord(raw)
		msgs := array(body["messages"])
		answer := "ok"
		if len(msgs) >= 2 {
			sysMsg := textValue(object(msgs[0])["content"])
			if strings.Contains(sysMsg, "语义对照审阅器") {
				answer = `{"pass":true,"missing":[]}`
			} else {
				inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"])))
				if err == nil {
					answer = compactMockCompilerText(textValue(inRec["original"]))
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
			"usage":   Record{"prompt_tokens": 90, "completion_tokens": 30},
		})
	}))
	defer compilerSrv.Close()

	profiles := Record{
		"w61": Record{
			"base_url":                   compilerSrv.URL,
			"api_key":                    "sk-w61-mock-compiler",
			"model":                      "mock-flash",
			"token_encoding":             "o200k_base",
			"strategy_preset":            "balanced",
			"compiler_input_usd_per_1m":  0.25,
			"compiler_output_usd_per_1m": 1.0,
			"consumer_input_usd_per_1m":  3.0,
			"cache_read_discount":        0.9,
		},
	}
	endpoint := startBabelServerProcess(t, root, profiles, "w61")

	const (
		codexID  = "codex-responses-modern-tools-4t"
		claudeID = "claude-code-xml-fastmcp-autocache-4t"
		geminiID = "gemini-25-signed-parts-distill-4t"
	)

	// Load embedded fixtures so assertions compare directly against original turn payloads.
	allSessions, _, err := LoadProxySessions("")
	if err != nil {
		t.Fatalf("LoadProxySessions: %v", err)
	}
	origTurnPayload := make(map[string]Record)
	for _, s := range allSessions {
		sid := textValue(s["id"])
		if sid != codexID && sid != claudeID && sid != geminiID {
			continue
		}
		for _, rt := range array(s["turns"]) {
			tm := object(rt)
			tn, _ := integer(tm["turn"])
			origTurnPayload[fmt.Sprintf("%s\x00%d", sid, tn)] = object(tm["payload"])
		}
	}
	if len(origTurnPayload) != 12 {
		t.Fatalf("expected 12 embedded Wave 61 turns across 3 sessions, got %d", len(origTurnPayload))
	}

	// 1) Replay all 3 embedded sessions against --mock-upstream and verify CLI summary & cache checks.
	mockOutPath := filepath.Join(root, "w61-mock-replay.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--endpoint", endpoint,
		"--session-id", codexID,
		"--session-id", claudeID,
		"--session-id", geminiID,
		"--max-requests", "20",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", mockOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("Wave 61 --mock-upstream replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode Wave 61 summary: %v\n%s", err, stdout.String())
	}
	t.Logf("wave61_real_binary_summary: %s", strings.TrimSpace(stdout.String()))

	if v, _ := integer(summary["error_turns"]); v != 0 {
		t.Fatalf("expected 0 error_turns, got %v", summary["error_turns"])
	}
	if v, _ := integer(summary["sessions"]); v != 3 {
		t.Fatalf("expected 3 sessions, got %v", summary["sessions"])
	}
	if v, _ := integer(summary["total_turns"]); v != 12 {
		t.Fatalf("expected 12 turns, got %v", summary["total_turns"])
	}
	if v, _ := integer(summary["cache_prefix_violations"]); v != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got %v", summary["cache_prefix_violations"])
	}
	if v, _ := integer(summary["cache_prefix_checks"]); v != 2 {
		t.Fatalf("expected 2 cache_prefix_checks (Codex T4 prompt_cache_key + Claude T4 top-level cache_control), got %v", summary["cache_prefix_checks"])
	}
	if v, _ := integer(summary["adopted_turns"]); v < 9 {
		t.Fatalf("expected >=9 adopted_turns across unprotected turns, got %v", summary["adopted_turns"])
	}
	if v, _ := integer(summary["total_saved_tokens"]); v <= 0 {
		t.Fatalf("expected positive total_saved_tokens, got %v", summary["total_saved_tokens"])
	}
	delta := object(summary["proxy_healthz_delta"])
	if delta == nil {
		t.Fatalf("missing proxy_healthz_delta")
	}
	if v, _ := integer(delta["tool_result_compacted_total"]); v <= 0 {
		t.Fatalf("expected positive tool_result_compacted_total, got %v", delta["tool_result_compacted_total"])
	}
	if v, _ := integer(delta["tool_result_distilled_total"]); v <= 0 {
		t.Fatalf("expected positive tool_result_distilled_total, got %v", delta["tool_result_distilled_total"])
	}
	if v, _ := integer(delta["cache_prefix_protected_total"]); v < 2 {
		t.Fatalf("expected >=2 cache_prefix_protected_total, got %v", delta["cache_prefix_protected_total"])
	}

	// Verify per-session observation metrics from the JSONL log.
	rawMockLog, err := os.ReadFile(mockOutPath)
	if err != nil {
		t.Fatal(err)
	}
	sessionSaved := map[string]int64{}
	sessionOrig := map[string]int64{}
	for _, line := range bytes.Split(bytes.TrimSpace(rawMockLog), []byte("\n")) {
		rec, decErr := DecodeRecord(line)
		if decErr != nil {
			t.Fatal(decErr)
		}
		if textValue(rec["record_type"]) != "observation" {
			continue
		}
		sid := textValue(rec["session_id"])
		turn, _ := integer(rec["turn"])
		status := textValue(rec["babel_status"])
		saved, _ := integer(rec["header_saved_tokens"])
		orig, _ := integer(rec["header_orig_tokens"])
		sessionSaved[sid] += saved
		sessionOrig[sid] += orig
		if (sid == codexID || sid == claudeID) && turn == 4 {
			if status == "adopted" || saved != 0 {
				t.Fatalf("expected cache-frozen %s T4 to passthrough with 0 saved tokens, got status=%q saved=%d", sid, status, saved)
			}
		}
	}
	t.Logf("wave61_per_session_tokens: codex=%d/%d claude=%d/%d gemini=%d/%d",
		sessionSaved[codexID], sessionOrig[codexID],
		sessionSaved[claudeID], sessionOrig[claudeID],
		sessionSaved[geminiID], sessionOrig[geminiID])
	for _, sid := range []string{codexID, claudeID, geminiID} {
		if sessionSaved[sid] <= 0 {
			t.Fatalf("expected positive saved tokens for %s, got %d", sid, sessionSaved[sid])
		}
	}

	// 2) Replay all 3 embedded sessions against a capturing mock upstream to assert forwarded wire invariants.
	var (
		capMu       sync.Mutex
		capPayloads = make(map[string][]byte)
		lastDirect  []byte
	)
	captureSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		sid := r.Header.Get("X-Replay-Session")
		turn := r.Header.Get("X-Replay-Turn")
		capMu.Lock()
		if sid != "" && turn != "" {
			capPayloads[sid+"\x00"+turn] = raw
		} else {
			lastDirect = raw
		}
		capMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = io.WriteString(w, `{"id":"msg_w61_cap","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":8}}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_, _ = io.WriteString(w, `{"id":"resp_w61_cap","object":"response","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":80,"output_tokens":8}}`)
		case strings.HasPrefix(r.URL.Path, "/v1beta/models/"):
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":80,"candidatesTokenCount":8}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer captureSrv.Close()

	capOutPath := filepath.Join(root, "w61-capture-replay.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"proxy-replay", "--live",
		"--upstream", captureSrv.URL,
		"--endpoint", endpoint,
		"--session-id", codexID,
		"--session-id", claudeID,
		"--session-id", geminiID,
		"--max-requests", "20",
		"--output", capOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("Wave 61 capture replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	getCaptured := func(sid string, turn int) ([]byte, Record) {
		t.Helper()
		key := fmt.Sprintf("%s\x00%d", sid, turn)
		capMu.Lock()
		raw, ok := capPayloads[key]
		capMu.Unlock()
		if !ok {
			t.Fatalf("missing captured upstream payload for %s turn %d", sid, turn)
		}
		doc, decErr := DecodeRecord(raw)
		if decErr != nil {
			t.Fatalf("decode captured %s turn %d: %v", sid, turn, decErr)
		}
		return raw, doc
	}
	assertCanonicalEqual := func(label string, got, want any) {
		t.Helper()
		gh, _ := canonicalSHA256(got)
		wh, _ := canonicalSHA256(want)
		if gh == "" || gh != wh {
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(want)
			t.Fatalf("%s mismatch:\ngot =%s\nwant=%s", label, gb, wb)
		}
	}

	// --- A. Codex Responses (`codex-responses-modern-tools-4t`) ---
	{
		codexT3Raw, codexT3 := getCaptured(codexID, 3)
		origT3 := origTurnPayload[codexID+"\x003"]

		// Top-level tools: strict:true preserves required:[] & prunes examples:[]; strict:false prunes required:[] & redundant title.
		tools3 := array(codexT3["tools"])
		strictParams := object(object(tools3[0])["parameters"])
		if reqs, ok := strictParams["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("Codex T3 strict:true top-level tool lost required:[]: %#v", strictParams)
		}
		if _, hasEx := strictParams["examples"]; hasEx {
			t.Fatalf("Codex T3 strict:true top-level tool failed to prune examples:[]: %#v", strictParams)
		}
		nonStrictParams := object(object(tools3[1])["parameters"])
		if _, hasReq := nonStrictParams["required"]; hasReq {
			t.Fatalf("Codex T3 strict:false top-level tool failed to prune required:[]: %#v", nonStrictParams)
		}
		if _, hasTitle := object(object(nonStrictParams["properties"])["include_untracked"])["title"]; hasTitle {
			t.Fatalf("Codex T3 non-strict tool failed to prune redundant FastMCP title")
		}

		// mcp_list_tools: $defs.InputSpec kept, UnusedDeadDef pruned, source.title/examples pruned, strict empty_meta.required:[] kept.
		inp3 := array(codexT3["input"])
		origInp3 := array(origT3["input"])
		mcpSchema := object(object(array(object(inp3[0])["tools"])[0])["input_schema"])
		mcpDefs := object(mcpSchema["$defs"])
		if mcpDefs == nil || mcpDefs["InputSpec"] == nil {
			t.Fatalf("Codex T3 mcp_list_tools corrupted $defs.InputSpec: %#v", mcpDefs)
		}
		if _, deadExists := mcpDefs["UnusedDeadDef"]; deadExists {
			t.Fatalf("Codex T3 mcp_list_tools failed to prune unreachable $defs.UnusedDeadDef: %#v", mcpDefs)
		}
		mcpProps := object(mcpSchema["properties"])
		sourceProp := object(mcpProps["source"])
		if _, hasTitle := sourceProp["title"]; hasTitle {
			t.Fatalf("Codex T3 mcp_list_tools failed to prune source.title: %#v", sourceProp)
		}
		if _, hasEx := sourceProp["examples"]; hasEx {
			t.Fatalf("Codex T3 mcp_list_tools failed to prune source.examples: %#v", sourceProp)
		}
		emptyMeta := object(mcpProps["empty_meta"])
		if reqs, ok := emptyMeta["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("Codex T3 mcp_list_tools strict:true empty_meta lost required:[]: %#v", emptyMeta)
		}

		// reasoning.encrypted_content untouched across all 5 reasoning items.
		const wantEnc = "gAAAAABw61EncryptedReasoningMustStayByteIdentical=="
		if gotCount := strings.Count(string(codexT3Raw), wantEnc); gotCount != 5 {
			t.Fatalf("Codex T3 reasoning.encrypted_content count=%d; want 5", gotCount)
		}

		// Historical local_shell_call_output (idx 4) distilled cleanly, keeping FAIL & removing ANSI.
		origLS := textValue(object(origInp3[4])["output"])
		gotLS := textValue(object(inp3[4])["output"])
		if len(gotLS) >= len(origLS) || strings.Contains(gotLS, "\x1b[") {
			t.Fatalf("Codex T3 local_shell_call_output not distilled (%d -> %d): %q", len(origLS), len(gotLS), gotLS)
		}
		for _, keep := range []string{"TestAuthTokenExpiry", "guard_test.go:114", "FAIL"} {
			if !strings.Contains(gotLS, keep) {
				t.Fatalf("Codex T3 local_shell_call_output dropped %q:\n%s", keep, gotLS)
			}
		}

		// Historical apply_patch_call_output (idx 8) distilled cleanly, keeping diff headers & +/- changes.
		origAP := textValue(object(origInp3[8])["output"])
		gotAP := textValue(object(inp3[8])["output"])
		if len(gotAP) >= len(origAP) {
			t.Fatalf("Codex T3 apply_patch_call_output not distilled (%d -> %d)", len(origAP), len(gotAP))
		}
		for _, keep := range []string{"diff --git a/internal/auth/guard.go", "-\tif oldVerifyToken(ctx) {", "+\tif newVerifyToken(ctx) {", "new file mode 100644"} {
			if !strings.Contains(gotAP, keep) {
				t.Fatalf("Codex T3 apply_patch_call_output dropped %q:\n%s", keep, gotAP)
			}
		}
		if strings.Contains(gotAP, "index 7b21c04..9f43a18") {
			t.Fatalf("Codex T3 apply_patch_call_output failed to fold git index metadata")
		}

		// Historical shell_call_output (idx 12) stdout compacted while outcome.exit_code stays 0.
		origSh := textValue(object(array(object(origInp3[12])["output"])[0])["stdout"])
		gotShObj := object(array(object(inp3[12])["output"])[0])
		gotSh := textValue(gotShObj["stdout"])
		if len(gotSh) >= len(origSh) || strings.Contains(gotSh, "\x1b[") {
			t.Fatalf("Codex T3 shell_call_output[0].stdout not compacted (%d -> %d): %q", len(origSh), len(gotSh), gotSh)
		}
		if ec, ok := integer(object(gotShObj["outcome"])["exit_code"]); !ok || ec != 0 {
			t.Fatalf("Codex T3 shell_call_output outcome.exit_code corrupted: %#v", gotShObj["outcome"])
		}

		// Most recent mcp_call (idx 14) preserved verbatim despite trailing reasoning (idx 15).
		assertCanonicalEqual("Codex T3 recent mcp_call", inp3[14], origInp3[14])

		// Turn 4 with prompt_cache_key: full prefix & body protection (zero mutation).
		_, codexT4 := getCaptured(codexID, 4)
		assertCanonicalEqual("Codex T4 prompt_cache_key full payload", codexT4, origTurnPayload[codexID+"\x004"])
	}

	// --- B. Claude Code Anthropic (`claude-code-xml-fastmcp-autocache-4t`) ---
	{
		_, claudeT3 := getCaptured(claudeID, 3)
		origT3 := origTurnPayload[claudeID+"\x003"]

		// FastMCP tool schema: root title & informative property title preserved; trivial property titles & examples pruned.
		schema3 := object(object(array(claudeT3["tools"])[0])["input_schema"])
		if textValue(schema3["title"]) != "RunWorkspaceToolArgs" {
			t.Fatalf("Claude T3 root FastMCP title altered: %#v", schema3["title"])
		}
		props3 := object(schema3["properties"])
		if _, hasTitle := object(props3["file_path"])["title"]; hasTitle {
			t.Fatalf("Claude T3 failed to prune trivial file_path.title")
		}
		if _, hasEx := object(props3["file_path"])["examples"]; hasEx {
			t.Fatalf("Claude T3 failed to prune file_path.examples:[]")
		}
		if _, hasTitle := object(props3["max_lines"])["title"]; hasTitle {
			t.Fatalf("Claude T3 failed to prune trivial max_lines.title")
		}
		if textValue(object(props3["timeout"])["title"]) != "Timeout in seconds" {
			t.Fatalf("Claude T3 dropped informative timeout.title: %#v", props3["timeout"])
		}

		msgs3 := array(claudeT3["messages"])
		origMsgs3 := array(origT3["messages"])
		getToolSubText := func(msgs []any, msgIdx, subIdx int) string {
			tr := object(array(object(msgs[msgIdx])["content"])[0])
			return textValue(object(array(tr["content"])[subIdx])["text"])
		}

		// T1 single-line JSON-wrapped shell output distilled while remaining valid JSON & preserving FAIL TargetAuth.
		origShellJSON := getToolSubText(origMsgs3, 1, 0)
		gotShellJSON := getToolSubText(msgs3, 1, 0)
		if len(gotShellJSON) >= len(origShellJSON) {
			t.Fatalf("Claude T3 historical JSON shell output not distilled (%d -> %d)", len(origShellJSON), len(gotShellJSON))
		}
		if !json.Valid([]byte(gotShellJSON)) {
			t.Fatalf("Claude T3 distilled shell JSON is invalid JSON:\n%s", gotShellJSON)
		}
		parsedShell, err := DecodeRecord([]byte(gotShellJSON))
		if err != nil {
			t.Fatalf("decode distilled shell JSON: %v", err)
		}
		if ec, ok := integer(parsedShell["exit_code"]); !ok || ec != 1 {
			t.Fatalf("Claude T3 shell JSON exit_code=%v; want 1", parsedShell["exit_code"])
		}
		if !strings.Contains(textValue(parsedShell["stdout"]), "FAIL TargetAuth: token expired") {
			t.Fatalf("Claude T3 distilled shell JSON dropped FAIL TargetAuth:\n%s", textValue(parsedShell["stdout"]))
		}

		// T2 MCP JSON-wrapped git diff distilled while remaining valid JSON & preserving -oldCall/+newCall.
		origDiffJSON := getToolSubText(origMsgs3, 4, 0)
		gotDiffJSON := getToolSubText(msgs3, 4, 0)
		if len(gotDiffJSON) >= len(origDiffJSON) {
			t.Fatalf("Claude T3 historical MCP git diff JSON not distilled (%d -> %d)", len(origDiffJSON), len(gotDiffJSON))
		}
		if !json.Valid([]byte(gotDiffJSON)) {
			t.Fatalf("Claude T3 distilled MCP diff JSON is invalid JSON:\n%s", gotDiffJSON)
		}
		parsedDiff, err := DecodeRecord([]byte(gotDiffJSON))
		if err != nil {
			t.Fatalf("decode distilled MCP diff JSON: %v", err)
		}
		diffText := textValue(object(array(parsedDiff["content"])[0])["text"])
		if !strings.Contains(diffText, "-\toldCall()") || !strings.Contains(diffText, "+\tnewCall()") {
			t.Fatalf("Claude T3 distilled MCP git diff lost -oldCall/+newCall:\n%s", diffText)
		}

		// Cross-turn <system-reminder> XML dedup: T1 & T2 folded to backref, T3 stays verbatim anchor.
		for _, idx := range []int{1, 4} {
			gotRem := getToolSubText(msgs3, idx, 1)
			if !strings.Contains(gotRem, "[Babel deduplicated identical <system-reminder>") || strings.Contains(gotRem, "</system-reminder>") {
				t.Fatalf("Claude T3 msg[%d] <system-reminder> not deduplicated cleanly: %q", idx, gotRem)
			}
		}
		gotAnchorRem := getToolSubText(msgs3, 7, 1)
		origAnchorRem := getToolSubText(origMsgs3, 7, 1)
		if gotAnchorRem != origAnchorRem || !strings.Contains(gotAnchorRem, "<system-reminder>") {
			t.Fatalf("Claude T3 newest <system-reminder> anchor was mutated")
		}

		// Turn 4 top-level automatic cache_control: zero mutation of tools/system/messages & all Wave 61 blocks.
		_, claudeT4 := getCaptured(claudeID, 4)
		origClaudeT4 := origTurnPayload[claudeID+"\x004"]
		assertCanonicalEqual("Claude T4 top-level cache_control full payload", claudeT4, origClaudeT4)

		// Direct HTTP check on Claude T4: exact byte preservation, zero tool double-counting,
		// and zero web_search_tool_result.encrypted_content token inflation.
		httpClient := &http.Client{Timeout: 10 * time.Second}
		sendAnthDirect := func(payload Record, dryRun bool) (int, string, []byte) {
			t.Helper()
			raw, mErr := json.Marshal(payload)
			if mErr != nil {
				t.Fatal(mErr)
			}
			req, rErr := http.NewRequest(http.MethodPost, endpoint+"/v1/messages", bytes.NewReader(raw))
			if rErr != nil {
				t.Fatal(rErr)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-api-key", "sk-w61-anth-direct")
			req.Header.Set("anthropic-version", "2023-06-01")
			req.Header.Set("X-Upstream-BaseURL", captureSrv.URL)
			if dryRun {
				req.Header.Set("X-Babel-Dry-Run", "true")
			}
			resp, doErr := httpClient.Do(req)
			if doErr != nil {
				t.Fatalf("direct POST /v1/messages: %v", doErr)
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("direct POST /v1/messages status=%d", resp.StatusCode)
			}
			origTok, pErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Babel-Request-Original-Tokens")))
			if pErr != nil || origTok <= 0 {
				t.Fatalf("invalid X-Babel-Request-Original-Tokens=%q err=%v", resp.Header.Get("X-Babel-Request-Original-Tokens"), pErr)
			}
			capMu.Lock()
			fwd := append([]byte(nil), lastDirect...)
			capMu.Unlock()
			return origTok, resp.Header.Get("X-Babel-Status"), fwd
		}

		rawT4Bytes, _ := json.Marshal(origClaudeT4)
		tokWithCache, statusWithCache, fwdT4Bytes := sendAnthDirect(origClaudeT4, false)
		if statusWithCache != "passthrough" {
			t.Fatalf("expected Claude T4 top-level cache_control status=passthrough, got %q", statusWithCache)
		}
		if !bytes.Equal(fwdT4Bytes, rawT4Bytes) {
			t.Fatalf("Claude T4 top-level cache_control forwarded bytes differed from raw request")
		}

		// Clone without top-level cache_control -> X-Babel-Request-Original-Tokens must match (zero tool double-counting).
		var noCacheClone Record
		if err := json.Unmarshal(rawT4Bytes, &noCacheClone); err != nil {
			t.Fatal(err)
		}
		delete(noCacheClone, "cache_control")
		tokWithoutCache, _, _ := sendAnthDirect(noCacheClone, true)
		if tokWithCache != tokWithoutCache {
			t.Fatalf("Claude T4 top-level cache_control double-counted or miscounted tokens: with_cache=%d without_cache=%d", tokWithCache, tokWithoutCache)
		}

		// Clone with 4x larger encrypted_content -> X-Babel-Request-Original-Tokens must stay identical (zero inflation).
		var bigEncClone Record
		if err := json.Unmarshal(rawT4Bytes, &bigEncClone); err != nil {
			t.Fatal(err)
		}
		bigMsgs := array(bigEncClone["messages"])
		wsParts := array(object(bigMsgs[9])["content"])
		wsRes := object(array(object(wsParts[3])["content"])[0])
		wsRes["encrypted_content"] = strings.Repeat("ENC_W61_WEB_SEARCH_OPAQUE_", 320)
		tokBigEnc, _, _ := sendAnthDirect(bigEncClone, false)
		if tokBigEnc != tokWithCache {
			t.Fatalf("Claude T4 web_search_tool_result.encrypted_content inflated tokens: base=%d big_enc=%d", tokWithCache, tokBigEnc)
		}
	}

	// --- C. Gemini 2.5 Pro (`gemini-25-signed-parts-distill-4t`) ---
	{
		// Verify inline_data, thoughtSignature, thought:true, thought_signature sub-part, and signed
		// snake_case function_response stay byte-identical across ALL 4 turns.
		for turn := 1; turn <= 4; turn++ {
			_, gemDoc := getCaptured(geminiID, turn)
			origGem := origTurnPayload[fmt.Sprintf("%s\x00%d", geminiID, turn)]
			gotC := array(gemDoc["contents"])
			origC := array(origGem["contents"])
			assertCanonicalEqual(fmt.Sprintf("Gemini T%d inline_data", turn), array(object(gotC[0])["parts"])[0], array(object(origC[0])["parts"])[0])
			assertCanonicalEqual(fmt.Sprintf("Gemini T%d thoughtSignature user part", turn), array(object(gotC[0])["parts"])[1], array(object(origC[0])["parts"])[1])
			assertCanonicalEqual(fmt.Sprintf("Gemini T%d model thought:true", turn), array(object(gotC[1])["parts"])[0], array(object(origC[1])["parts"])[0])
			gotRuffParts := array(object(object(array(object(gotC[2])["parts"])[0])["functionResponse"])["parts"])
			origRuffParts := array(object(object(array(object(origC[2])["parts"])[0])["functionResponse"])["parts"])
			assertCanonicalEqual(fmt.Sprintf("Gemini T%d thought_signature sub-part", turn), gotRuffParts[1], origRuffParts[1])
			assertCanonicalEqual(fmt.Sprintf("Gemini T%d signed snake_case function_response", turn), array(object(gotC[2])["parts"])[1], array(object(origC[2])["parts"])[1])
		}

		// Verify T4 tools pruning + ruff / terraform plan / git status distillations.
		_, gemT4 := getCaptured(geminiID, 4)
		origGemT4 := origTurnPayload[geminiID+"\x004"]

		decls := array(object(array(gemT4["tools"])[0])["functionDeclarations"])
		ruffSchema := object(object(decls[0])["parametersJsonSchema"])
		if textValue(ruffSchema["title"]) != "RunRuffArgs" {
			t.Fatalf("Gemini T4 root parametersJsonSchema title altered: %#v", ruffSchema["title"])
		}
		ruffProps := object(ruffSchema["properties"])
		if _, hasTitle := object(ruffProps["target_path"])["title"]; hasTitle {
			t.Fatalf("Gemini T4 failed to prune FastMCP target_path.title")
		}
		if _, hasEx := object(ruffProps["target_path"])["examples"]; hasEx {
			t.Fatalf("Gemini T4 failed to prune target_path.examples:[]")
		}
		if textValue(object(ruffProps["select_rules"])["title"]) != "Ruff Rule Codes" {
			t.Fatalf("Gemini T4 dropped informative select_rules.title: %#v", ruffProps["select_rules"])
		}

		gotC4 := array(gemT4["contents"])
		origC4 := array(origGemT4["contents"])

		// 1) T1 ruff check in functionResponse.parts[0].text
		origRuff := textValue(object(array(object(object(array(object(origC4[2])["parts"])[0])["functionResponse"])["parts"])[0])["text"])
		gotRuff := textValue(object(array(object(object(array(object(gotC4[2])["parts"])[0])["functionResponse"])["parts"])[0])["text"])
		if len(gotRuff) >= len(origRuff) || !strings.Contains(gotRuff, "Ruff code-frame/help lines") || !strings.Contains(gotRuff, "Found 14 errors.") {
			t.Fatalf("Gemini T4 ruff check not distilled cleanly (%d -> %d):\n%s", len(origRuff), len(gotRuff), gotRuff)
		}
		for i := 1; i <= 14; i++ {
			loc := fmt.Sprintf("src/pkg/file_%02d.py:%d:8:", i, i*10)
			if !strings.Contains(gotRuff, loc) {
				t.Fatalf("Gemini T4 distilled ruff dropped location %q:\n%s", loc, gotRuff)
			}
		}

		// 2) T2 terraform plan in nested MCP response.result.content[0].text
		getMCPText := func(contents []any, idx int) string {
			fr := object(object(array(object(contents[idx])["parts"])[0])["functionResponse"])
			res := object(object(fr["response"])["result"])
			return textValue(object(array(res["content"])[0])["text"])
		}
		origTF := getMCPText(origC4, 5)
		gotTF := getMCPText(gotC4, 5)
		if len(gotTF) >= len(origTF) {
			t.Fatalf("Gemini T4 terraform plan not distilled (%d -> %d)", len(origTF), len(gotTF))
		}
		for _, want := range []string{
			"Terraform (known after apply) attributes (45 total)",
			`-/+ resource "aws_db_instance" "main"`,
			`~ engine_version = "15.4" -> "16.1" # forces replacement`,
			"Warning: Deprecated provider setting in prod",
			"Plan: 2 to add, 0 to change, 1 to destroy.",
		} {
			if !strings.Contains(gotTF, want) {
				t.Fatalf("Gemini T4 distilled terraform plan missing %q:\n%s", want, gotTF)
			}
		}

		// 3) T3 git status in functionResponse.parts[0].text
		origGit := textValue(object(array(object(object(array(object(origC4[8])["parts"])[0])["functionResponse"])["parts"])[0])["text"])
		gotGit := textValue(object(array(object(object(array(object(gotC4[8])["parts"])[0])["functionResponse"])["parts"])[0])["text"])
		if len(gotGit) >= len(origGit) {
			t.Fatalf("Gemini T4 git status not distilled (%d -> %d)", len(origGit), len(gotGit))
		}
		for _, want := range []string{
			"On branch feat/wave-61",
			"Unmerged paths:",
			"both modified:   internal/compression/distill.go",
			"18 total",
			"35 total",
			"service_handler_01.go",
			"generated_artifact_report_35.json",
		} {
			if !strings.Contains(gotGit, want) {
				t.Fatalf("Gemini T4 distilled git status missing %q:\n%s", want, gotGit)
			}
		}

		// 4) Direct HTTP check verifying snake_case inline_data does not inflate X-Babel-Request-Original-Tokens.
		httpClient := &http.Client{Timeout: 10 * time.Second}
		sendGemDirect := func(payload Record) int {
			t.Helper()
			raw, _ := json.Marshal(payload)
			req, _ := http.NewRequest(http.MethodPost, endpoint+"/v1beta/models/gemini-2.5-pro:generateContent", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-goog-api-key", "gem-w61-direct")
			req.Header.Set("X-Upstream-BaseURL", captureSrv.URL)
			resp, doErr := httpClient.Do(req)
			if doErr != nil {
				t.Fatalf("direct POST Gemini: %v", doErr)
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("direct POST Gemini status=%d", resp.StatusCode)
			}
			tok, pErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Babel-Request-Original-Tokens")))
			if pErr != nil || tok <= 0 {
				t.Fatalf("invalid Gemini X-Babel-Request-Original-Tokens=%q err=%v", resp.Header.Get("X-Babel-Request-Original-Tokens"), pErr)
			}
			return tok
		}
		gemT1Bytes, _ := json.Marshal(origTurnPayload[geminiID+"\x001"])
		var gemSmall, gemBig Record
		_ = json.Unmarshal(gemT1Bytes, &gemSmall)
		_ = json.Unmarshal(gemT1Bytes, &gemBig)
		bigInline := object(object(array(object(array(gemBig["contents"])[0])["parts"])[0])["inline_data"])
		bigInline["data"] = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 0xde, 0xad, 0xbe, 0xef}, 1200))
		if tokSmall, tokBig := sendGemDirect(gemSmall), sendGemDirect(gemBig); tokSmall != tokBig {
			t.Fatalf("Gemini snake_case inline_data inflated X-Babel-Request-Original-Tokens: small=%d big=%d", tokSmall, tokBig)
		}
	}
}

func TestV27CodingAgentReplaySessionFixtures(t *testing.T) {
	sessions, _, err := LoadProxySessions("")
	if err != nil {
		t.Fatalf("LoadProxySessions: %v", err)
	}
	byID := make(map[string]Record, len(sessions))
	for _, s := range sessions {
		byID[textValue(s["id"])] = s
	}

	const (
		claudeRereadID = "claude-file-reread-edit-cycle"
		codexRereadID  = "codex-responses-reread-patch"
		heavyMCPID     = "heavy-mcp-bloat-session"
		longCtxID      = "long-context-adaptive-budget"
	)

	assertMonotonicPrefix := func(t *testing.T, sid string, listKey string) []Record {
		t.Helper()
		s, ok := byID[sid]
		if !ok {
			t.Fatalf("missing session %q", sid)
		}
		rawTurns := array(s["turns"])
		turns := make([]Record, 0, len(rawTurns))
		var prevList []any
		for i, rt := range rawTurns {
			tm := object(rt)
			payload := object(tm["payload"])
			curList := array(payload[listKey])
			if len(curList) == 0 {
				t.Fatalf("%s turn %d missing %s", sid, i+1, listKey)
			}
			if i > 0 {
				if len(curList) <= len(prevList) {
					t.Fatalf("%s turn %d %s did not grow (%d <= %d)", sid, i+1, listKey, len(curList), len(prevList))
				}
				for j := range prevList {
					hPrev, _ := canonicalSHA256(prevList[j])
					hCur, _ := canonicalSHA256(curList[j])
					if hPrev == "" || hPrev != hCur {
						t.Fatalf("%s turn %d mutated prior %s[%d]", sid, i+1, listKey, j)
					}
				}
			}
			prevList = curList
			turns = append(turns, tm)
		}
		return turns
	}

	// 1. claude-file-reread-edit-cycle: anthropic, 10 turns, cache_control on system[0],
	//    120-line Read -> Edit -> 123-line re-Read (+3 shift) -> L10-45 sub-range Read -> Edit -> 125-line re-Read -> question.
	{
		s := byID[claudeRereadID]
		if textValue(s["protocol"]) != "anthropic" {
			t.Fatalf("%s protocol=%q; want anthropic", claudeRereadID, textValue(s["protocol"]))
		}
		turns := assertMonotonicPrefix(t, claudeRereadID, "messages")
		if len(turns) != 10 {
			t.Fatalf("%s turns=%d; want 10", claudeRereadID, len(turns))
		}
		for i, tm := range turns {
			wantStable := i > 0
			if got, _ := tm["expect_cache_prefix_stable"].(bool); got != wantStable {
				t.Fatalf("%s turn %d expect_cache_prefix_stable=%v; want %v", claudeRereadID, i+1, got, wantStable)
			}
			sys := array(object(tm["payload"])["system"])
			if len(sys) == 0 || !mapHasCacheControl(object(sys[0])) {
				t.Fatalf("%s turn %d missing cache_control on system[0]", claudeRereadID, i+1)
			}
		}
		lastMsgs := array(object(turns[9]["payload"])["messages"])
		findToolResult := func(callID string) string {
			for _, m := range lastMsgs {
				for _, part := range array(object(m)["content"]) {
					pm := object(part)
					if textValue(pm["type"]) == "tool_result" && textValue(pm["tool_use_id"]) == callID {
						return textValue(pm["content"])
					}
				}
			}
			return ""
		}
		r1 := findToolResult("toolu_read_1")
		r4 := findToolResult("toolu_read_4")
		r6 := findToolResult("toolu_read_6")
		r9 := findToolResult("toolu_read_9")
		if !strings.Contains(r1, "   1→package main") || len(strings.Split(r1, "\n")) != 120 {
			t.Fatalf("%s toolu_read_1 expected 120 lines with Claude Code 1→ gutter, got %d lines", claudeRereadID, len(strings.Split(r1, "\n")))
		}
		if len(strings.Split(r4, "\n")) != 123 || !strings.Contains(r4, " 123→") {
			t.Fatalf("%s toolu_read_4 expected 123 shifted lines, got %d lines", claudeRereadID, len(strings.Split(r4, "\n")))
		}
		if len(strings.Split(r6, "\n")) != 36 || !strings.Contains(r6, "  10→") || !strings.Contains(r6, "  45→") {
			t.Fatalf("%s toolu_read_6 expected 36 sub-range lines 10..45, got %d lines", claudeRereadID, len(strings.Split(r6, "\n")))
		}
		if len(strings.Split(r9, "\n")) != 125 || !strings.Contains(r9, " 125→") {
			t.Fatalf("%s toolu_read_9 expected 125 final lines, got %d lines", claudeRereadID, len(strings.Split(r9, "\n")))
		}
	}

	// 2. codex-responses-reread-patch: responses, 8 turns, read_file L1-140 + apply_patch_call + re-read + non-overlapping L200-279 + local_shell_call.
	{
		s := byID[codexRereadID]
		if textValue(s["protocol"]) != "responses" {
			t.Fatalf("%s protocol=%q; want responses", codexRereadID, textValue(s["protocol"]))
		}
		turns := assertMonotonicPrefix(t, codexRereadID, "input")
		if len(turns) != 8 {
			t.Fatalf("%s turns=%d; want 8", codexRereadID, len(turns))
		}
		lastInput := array(object(turns[7]["payload"])["input"])
		var hasApplyPatch, hasLocalShell, hasNonOverlapArg, hasNonOverlapMarker bool
		for _, item := range lastInput {
			im := object(item)
			switch textValue(im["type"]) {
			case "apply_patch_call":
				hasApplyPatch = true
			case "local_shell_call":
				hasLocalShell = true
			case "function_call":
				if textValue(im["call_id"]) == "call_rf_5" && strings.Contains(textValue(im["arguments"]), `"offset":200`) && strings.Contains(textValue(im["arguments"]), `"limit":80`) {
					hasNonOverlapArg = true
				}
			case "function_call_output":
				if textValue(im["call_id"]) == "call_rf_5" && strings.Contains(textValue(im["output"]), "NON_OVERLAPPING_RANGE_L200_WS_UPGRADE_GUARD") {
					hasNonOverlapMarker = true
				}
			}
		}
		if !hasApplyPatch || !hasLocalShell || !hasNonOverlapArg || !hasNonOverlapMarker {
			t.Fatalf("%s missing expected Responses items: patch=%v shell=%v nonOverlapArg=%v nonOverlapMarker=%v",
				codexRereadID, hasApplyPatch, hasLocalShell, hasNonOverlapArg, hasNonOverlapMarker)
		}
	}

	// 3. heavy-mcp-bloat-session: 6 turns, 36 MCP tools across 4 servers, only 2 unique tools ever called.
	{
		s := byID[heavyMCPID]
		proto := textValue(s["protocol"])
		if proto != "anthropic" && proto != "openai" {
			t.Fatalf("%s protocol=%q; want anthropic or openai", heavyMCPID, proto)
		}
		turns := assertMonotonicPrefix(t, heavyMCPID, "messages")
		if len(turns) != 6 {
			t.Fatalf("%s turns=%d; want 6", heavyMCPID, len(turns))
		}
		tools := array(object(turns[0]["payload"])["tools"])
		if len(tools) != 36 {
			t.Fatalf("%s tools=%d; want 36", heavyMCPID, len(tools))
		}
		prefixes := map[string]int{}
		for _, rawTool := range tools {
			tm := object(rawTool)
			name := textValue(tm["name"])
			if fn := object(tm["function"]); fn != nil && name == "" {
				name = textValue(fn["name"])
			}
			for _, pfx := range []string{"mcp__github__", "mcp__playwright__", "mcp__postgres__", "mcp__linear__"} {
				if strings.HasPrefix(name, pfx) {
					prefixes[pfx]++
				}
			}
		}
		for _, pfx := range []string{"mcp__github__", "mcp__playwright__", "mcp__postgres__", "mcp__linear__"} {
			if prefixes[pfx] == 0 {
				t.Fatalf("%s missing tools with prefix %s (counts=%v)", heavyMCPID, pfx, prefixes)
			}
		}
		calledTools := map[string]bool{}
		for _, m := range array(object(turns[5]["payload"])["messages"]) {
			for _, part := range array(object(m)["content"]) {
				pm := object(part)
				if textValue(pm["type"]) == "tool_use" {
					calledTools[textValue(pm["name"])] = true
				}
			}
		}
		if len(calledTools) != 2 {
			t.Fatalf("%s called unique tools=%v; want exactly 2", heavyMCPID, calledTools)
		}
	}

	// 4. long-context-adaptive-budget: openai, 12 turns, >200KB final payload (~>50k tokens) with valid JSON tool outputs.
	{
		s := byID[longCtxID]
		if textValue(s["protocol"]) != "openai" {
			t.Fatalf("%s protocol=%q; want openai", longCtxID, textValue(s["protocol"]))
		}
		turns := assertMonotonicPrefix(t, longCtxID, "messages")
		if len(turns) != 12 {
			t.Fatalf("%s turns=%d; want 12", longCtxID, len(turns))
		}
		lastPayload := object(turns[11]["payload"])
		rawLast, err := json.Marshal(lastPayload)
		if err != nil {
			t.Fatal(err)
		}
		if len(rawLast) < 200000 {
			t.Fatalf("%s turn 12 payload too small to cross >50k tokens: %d bytes", longCtxID, len(rawLast))
		}
		for _, m := range array(lastPayload["messages"]) {
			mm := object(m)
			cid := textValue(mm["tool_call_id"])
			if cid == "call_lc_05" || cid == "call_lc_08" || cid == "call_lc_11" {
				if !json.Valid([]byte(textValue(mm["content"]))) {
					t.Fatalf("%s %s fixture content is not valid JSON", longCtxID, cid)
				}
			}
		}
	}
}

func TestRealBinaryV27CodingAgentPainPointsReplay(t *testing.T) {
	root := t.TempDir()
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		body, _ := DecodeRecord(raw)
		msgs := array(body["messages"])
		answer := "ok"
		if len(msgs) >= 2 {
			sysMsg := textValue(object(msgs[0])["content"])
			if strings.Contains(sysMsg, "语义对照审阅器") {
				answer = `{"pass":true,"missing":[]}`
			} else {
				inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"])))
				if err == nil {
					answer = compactMockCompilerText(textValue(inRec["original"]))
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
			"usage":   Record{"prompt_tokens": 90, "completion_tokens": 30},
		})
	}))
	defer compilerSrv.Close()

	profiles := Record{
		"v27ab": Record{
			"base_url":                   compilerSrv.URL,
			"api_key":                    "sk-v27ab-mock-compiler",
			"model":                      "mock-flash",
			"token_encoding":             "o200k_base",
			"strategy_preset":            "balanced",
			"compiler_input_usd_per_1m":  0.25,
			"compiler_output_usd_per_1m": 1.0,
			"consumer_input_usd_per_1m":  3.0,
			"cache_read_discount":        0.9,
		},
	}
	endpoint := startBabelServerProcess(t, root, profiles, "v27ab")

	const (
		claudeRereadID = "claude-file-reread-edit-cycle"
		codexRereadID  = "codex-responses-reread-patch"
		heavyMCPID     = "heavy-mcp-bloat-session"
		longCtxID      = "long-context-adaptive-budget"
	)

	allSessions, _, err := LoadProxySessions("")
	if err != nil {
		t.Fatalf("LoadProxySessions: %v", err)
	}
	origTurnPayload := make(map[string]Record)
	for _, s := range allSessions {
		sid := textValue(s["id"])
		if sid != claudeRereadID && sid != codexRereadID && sid != heavyMCPID && sid != longCtxID {
			continue
		}
		for _, rt := range array(s["turns"]) {
			tm := object(rt)
			tn, _ := integer(tm["turn"])
			origTurnPayload[fmt.Sprintf("%s\x00%d", sid, tn)] = object(tm["payload"])
		}
	}
	if len(origTurnPayload) != 36 {
		t.Fatalf("expected 36 embedded turns across 4 v2.7 sessions, got %d", len(origTurnPayload))
	}

	// 1) Replay all 4 new sessions against built-in --mock-upstream and verify metrics & cache-prefix safety.
	mockOutPath := filepath.Join(root, "v27-mock-replay.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--endpoint", endpoint,
		"--session-id", claudeRereadID,
		"--session-id", codexRereadID,
		"--session-id", heavyMCPID,
		"--session-id", longCtxID,
		"--max-requests", "50",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", mockOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("v2.7 4-session --mock-upstream replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode v2.7 replay summary: %v\n%s", err, stdout.String())
	}
	t.Logf("v27_pain_points_summary: %s", strings.TrimSpace(stdout.String()))

	if v, _ := integer(summary["error_turns"]); v != 0 {
		t.Fatalf("expected 0 error_turns, got %v", summary["error_turns"])
	}
	if v, _ := integer(summary["sessions"]); v != 4 {
		t.Fatalf("expected 4 sessions, got %v", summary["sessions"])
	}
	if v, _ := integer(summary["total_turns"]); v != 36 {
		t.Fatalf("expected 36 executed turns, got %v", summary["total_turns"])
	}
	if v, _ := integer(summary["cache_prefix_violations"]); v != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got %v", summary["cache_prefix_violations"])
	}
	if v, _ := integer(summary["cache_prefix_checks"]); v != 10 {
		t.Fatalf("expected 10 cache_prefix_checks on %s, got %v", claudeRereadID, summary["cache_prefix_checks"])
	}
	if v, _ := integer(summary["total_saved_tokens"]); v <= 0 {
		t.Fatalf("expected positive total_saved_tokens across the 4 sessions, got %v", summary["total_saved_tokens"])
	}

	rawMockLog, err := os.ReadFile(mockOutPath)
	if err != nil {
		t.Fatal(err)
	}
	sessionSaved := map[string]int64{}
	sessionOrig := map[string]int64{}
	sessionRawBytes := map[string]int64{}
	sessionFwdBytes := map[string]int64{}
	for _, line := range bytes.Split(bytes.TrimSpace(rawMockLog), []byte("\n")) {
		rec, decErr := DecodeRecord(line)
		if decErr != nil {
			t.Fatal(decErr)
		}
		if textValue(rec["record_type"]) != "observation" {
			continue
		}
		sid := textValue(rec["session_id"])
		saved, _ := integer(rec["header_saved_tokens"])
		orig, _ := integer(rec["header_orig_tokens"])
		rawB, _ := integer(rec["raw_bytes"])
		fwdB, _ := integer(rec["forwarded_bytes"])
		if saved < 0 {
			t.Fatalf("%s turn %v reported negative saved tokens: %d", sid, rec["turn"], saved)
		}
		if fwdB > rawB {
			t.Fatalf("%s turn %v expanded payload bytes: raw=%d forwarded=%d", sid, rec["turn"], rawB, fwdB)
		}
		sessionSaved[sid] += saved
		sessionOrig[sid] += orig
		sessionRawBytes[sid] += rawB
		sessionFwdBytes[sid] += fwdB
	}
	for _, sid := range []string{claudeRereadID, codexRereadID, heavyMCPID, longCtxID} {
		byteSavedPct := 0.0
		if sessionRawBytes[sid] > 0 {
			byteSavedPct = float64(sessionRawBytes[sid]-sessionFwdBytes[sid]) / float64(sessionRawBytes[sid]) * 100
		}
		t.Logf("v27_session_metrics sid=%s saved_tok=%d orig_tok=%d raw_bytes=%d fwd_bytes=%d byte_saved_pct=%.2f%%",
			sid, sessionSaved[sid], sessionOrig[sid], sessionRawBytes[sid], sessionFwdBytes[sid], byteSavedPct)
		if sessionSaved[sid] < 0 || sessionFwdBytes[sid] > sessionRawBytes[sid] {
			t.Fatalf("%s regressed compression: saved_tok=%d raw=%d fwd=%d", sid, sessionSaved[sid], sessionRawBytes[sid], sessionFwdBytes[sid])
		}
	}

	// 2) Replay all 4 sessions against a capturing upstream to assert strict wire invariants
	//    that must hold on BOTH v2.6.0 and v2.7.0.
	var (
		capMu       sync.Mutex
		capPayloads = make(map[string][]byte)
	)
	captureSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
		sid := r.Header.Get("X-Replay-Session")
		turn := r.Header.Get("X-Replay-Turn")
		capMu.Lock()
		if sid != "" && turn != "" {
			capPayloads[sid+"\x00"+turn] = raw
		}
		capMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = io.WriteString(w, `{"id":"msg_v27_cap","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":8}}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_, _ = io.WriteString(w, `{"id":"resp_v27_cap","object":"response","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":80,"output_tokens":8}}`)
		default:
			_, _ = io.WriteString(w, `{"id":"chat_v27_cap","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":80,"completion_tokens":8}}`)
		}
	}))
	defer captureSrv.Close()

	capOutPath := filepath.Join(root, "v27-capture-replay.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"proxy-replay", "--live",
		"--upstream", captureSrv.URL,
		"--endpoint", endpoint,
		"--session-id", claudeRereadID,
		"--session-id", codexRereadID,
		"--session-id", heavyMCPID,
		"--session-id", longCtxID,
		"--max-requests", "50",
		"--output", capOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("v2.7 capture replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	getCaptured := func(sid string, turn int) ([]byte, Record) {
		t.Helper()
		key := fmt.Sprintf("%s\x00%d", sid, turn)
		capMu.Lock()
		raw, ok := capPayloads[key]
		capMu.Unlock()
		if !ok {
			t.Fatalf("missing captured upstream payload for %s turn %d", sid, turn)
		}
		doc, decErr := DecodeRecord(raw)
		if decErr != nil {
			t.Fatalf("decode captured %s turn %d: %v", sid, turn, decErr)
		}
		return raw, doc
	}
	assertCanonicalEqual := func(label string, got, want any) {
		t.Helper()
		gh, _ := canonicalSHA256(got)
		wh, _ := canonicalSHA256(want)
		if gh == "" || gh != wh {
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(want)
			t.Fatalf("%s mismatch:\ngot =%s\nwant=%s", label, gb, wb)
		}
	}

	// --- A. claude-file-reread-edit-cycle ---
	{
		for turn := 1; turn <= 10; turn++ {
			_, gotDoc := getCaptured(claudeRereadID, turn)
			origDoc := origTurnPayload[fmt.Sprintf("%s\x00%d", claudeRereadID, turn)]
			assertCanonicalEqual(fmt.Sprintf("%s T%d tools prefix", claudeRereadID, turn), gotDoc["tools"], origDoc["tools"])
			assertCanonicalEqual(fmt.Sprintf("%s T%d system prefix", claudeRereadID, turn), gotDoc["system"], origDoc["system"])
		}
		_, gotT10 := getCaptured(claudeRereadID, 10)
		origT10 := origTurnPayload[claudeRereadID+"\x0010"]
		gotMsgs := array(gotT10["messages"])
		origMsgs := array(origT10["messages"])
		if len(gotMsgs) != len(origMsgs) {
			t.Fatalf("%s T10 message count=%d; want %d", claudeRereadID, len(gotMsgs), len(origMsgs))
		}
		// Most recent full re-read (toolu_read_9, msg 18) and final user question (msg 20) must stay verbatim.
		assertCanonicalEqual(claudeRereadID+" T10 recent toolu_read_9", gotMsgs[18], origMsgs[18])
		assertCanonicalEqual(claudeRereadID+" T10 final user question", gotMsgs[20], origMsgs[20])
	}

	// --- B. codex-responses-reread-patch ---
	{
		codexT8Raw, codexT8 := getCaptured(codexRereadID, 8)
		origT8 := origTurnPayload[codexRereadID+"\x008"]

		const wantEnc = "gAAAAABv27CodexRereadPatchEncryptedReasoningOpaque=="
		if gotCount := strings.Count(string(codexT8Raw), wantEnc); gotCount != 8 {
			t.Fatalf("%s T8 reasoning.encrypted_content count=%d; want 8", codexRereadID, gotCount)
		}

		// strict:true repo_health_check retains required:[] while pruning examples:[].
		healthParams := object(object(array(codexT8["tools"])[1])["parameters"])
		if reqs, ok := healthParams["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("%s T8 strict:true tool lost required:[]: %#v", codexRereadID, healthParams)
		}
		if _, hasEx := healthParams["examples"]; hasEx {
			t.Fatalf("%s T8 strict:true tool failed to prune examples:[]: %#v", codexRereadID, healthParams)
		}

		findRespOutput := func(doc Record, callID string) string {
			for _, item := range array(doc["input"]) {
				im := object(item)
				if textValue(im["call_id"]) == callID && strings.HasSuffix(textValue(im["type"]), "_output") {
					return textValue(im["output"])
				}
			}
			return ""
		}

		// Non-overlapping range (offset=200, limit=80, call_rf_5) MUST NEVER be falsely collapsed!
		origNonOverlap := findRespOutput(origT8, "call_rf_5")
		gotNonOverlap := findRespOutput(codexT8, "call_rf_5")
		for _, mustKeep := range []string{
			"NON_OVERLAPPING_RANGE_L200_WS_UPGRADE_GUARD",
			"export function handleUpgradeFallback(",
			"isOriginPermitted",
			"verifyBearerTokenConstantTime",
		} {
			if !strings.Contains(gotNonOverlap, mustKeep) {
				t.Fatalf("%s T8 non-overlapping range call_rf_5 lost %q:\n%s", codexRereadID, mustKeep, gotNonOverlap)
			}
		}
		if strings.Contains(gotNonOverlap, "[Babel 过期文件读取已折叠") ||
			strings.Contains(gotNonOverlap, "[Babel 跨轮文件引用") ||
			strings.Contains(gotNonOverlap, "[Babel 跨轮文件增量") ||
			len(gotNonOverlap) < 600 {
			t.Fatalf("%s T8 non-overlapping range call_rf_5 was falsely collapsed (%d -> %d bytes):\n%s", codexRereadID, len(origNonOverlap), len(gotNonOverlap), gotNonOverlap)
		}

		// Most recent read_file (call_rf_7) must stay verbatim.
		if gotLatest, origLatest := findRespOutput(codexT8, "call_rf_7"), findRespOutput(origT8, "call_rf_7"); gotLatest != origLatest {
			t.Fatalf("%s T8 most recent read_file call_rf_7 was mutated", codexRereadID)
		}

		// Historical local_shell_call_output (call_ls_2) strips ANSI and preserves failing diagnostics
		// (either full AssertionError lines or a v3.1+ cmd_supersede summary retaining both failed test names).
		gotFailShell := findRespOutput(codexT8, "call_ls_2")
		if strings.Contains(gotFailShell, "\x1b[") {
			t.Fatalf("%s T8 call_ls_2 retained ANSI escapes", codexRereadID)
		}
		if strings.Contains(gotFailShell, "[Babel 过期命令输出已折叠：") {
			for _, mustKeep := range []string{"normalizePath", "buildResponseHeaders", "failed"} {
				if !strings.Contains(gotFailShell, mustKeep) {
					t.Fatalf("%s T8 superseded call_ls_2 summary dropped %q:\n%s", codexRereadID, mustKeep, gotFailShell)
				}
			}
		} else {
			for _, mustKeep := range []string{"AssertionError: expected '/v1/orders/' to be '/v1/orders'", "AssertionError: expected undefined to be '15000'"} {
				if !strings.Contains(gotFailShell, mustKeep) {
					t.Fatalf("%s T8 call_ls_2 dropped failure %q:\n%s", codexRereadID, mustKeep, gotFailShell)
				}
			}
		}

		// Historical apply_patch_call_output (call_ap_3) retains diff file header and changed hunks.
		gotPatch := findRespOutput(codexT8, "call_ap_3")
		for _, mustKeep := range []string{"diff --git a/src/router.ts b/src/router.ts", "ROUTE_TIMEOUT_HEADER", "collapsed.endsWith('/')"} {
			if !strings.Contains(gotPatch, mustKeep) {
				t.Fatalf("%s T8 call_ap_3 dropped %q:\n%s", codexRereadID, mustKeep, gotPatch)
			}
		}
	}

	// --- C. heavy-mcp-bloat-session ---
	{
		mcpT6Raw, mcpT6 := getCaptured(heavyMCPID, 6)
		origT6 := origTurnPayload[heavyMCPID+"\x006"]
		origT6Raw, _ := json.Marshal(origT6)
		if len(mcpT6Raw) >= len(origT6Raw) {
			t.Fatalf("%s T6 expected positive byte reduction (%d -> %d)", heavyMCPID, len(origT6Raw), len(mcpT6Raw))
		}
		gotTools := array(mcpT6["tools"])
		origTools := array(origT6["tools"])
		if len(gotTools) != 36 || len(origTools) != 36 {
			t.Fatalf("%s T6 tools count=%d; want 36", heavyMCPID, len(gotTools))
		}
		for i := range origTools {
			gt := object(gotTools[i])
			ot := object(origTools[i])
			if textValue(gt["name"]) != textValue(ot["name"]) {
				t.Fatalf("%s T6 tool[%d] name changed: %q -> %q", heavyMCPID, i, textValue(ot["name"]), textValue(gt["name"]))
			}
			gotSchema := object(gt["input_schema"])
			origSchema := object(ot["input_schema"])
			if textValue(gotSchema["title"]) != textValue(origSchema["title"]) {
				t.Fatalf("%s T6 tool[%d] root title altered: %v -> %v", heavyMCPID, i, origSchema["title"], gotSchema["title"])
			}
			gotProps := object(gotSchema["properties"])
			origProps := object(origSchema["properties"])
			if len(gotProps) != len(origProps) {
				t.Fatalf("%s T6 tool[%d] properties count changed: %d -> %d", heavyMCPID, i, len(origProps), len(gotProps))
			}
			for pk := range origProps {
				gp := object(gotProps[pk])
				if gp == nil {
					t.Fatalf("%s T6 tool[%d] dropped property %q", heavyMCPID, i, pk)
				}
				if _, hasTitle := gp["title"]; hasTitle {
					t.Fatalf("%s T6 tool[%d].%s failed to prune trivial FastMCP title", heavyMCPID, i, pk)
				}
				if _, hasDep := gp["deprecated"]; hasDep {
					t.Fatalf("%s T6 tool[%d].%s failed to prune deprecated:false", heavyMCPID, i, pk)
				}
			}
		}
		// Spot-check critical safety literals stay intact in forwarded descriptions.
		gotAllToolsJSON, _ := json.Marshal(gotTools)
		for _, mustKeep := range []string{
			"NEVER merge pull requests",
			"HTTP 429",
			"169.254.169.254",
			"NEVER execute INSERT, UPDATE, DELETE, DROP, or ALTER",
			"max_rows=500",
			"statement_timeout_ms=10000",
			"MUST NOT create duplicate incident tickets",
		} {
			if !strings.Contains(string(gotAllToolsJSON), mustKeep) {
				t.Fatalf("%s T6 dropped critical safety constraint %q", heavyMCPID, mustKeep)
			}
		}
		// Recent tool_result (toolu_mcp_5) remains valid JSON and verbatim.
		gotMsgs := array(mcpT6["messages"])
		origMsgs := array(origT6["messages"])
		assertCanonicalEqual(heavyMCPID+" T6 recent toolu_mcp_5", gotMsgs[10], origMsgs[10])
	}

	// --- D. long-context-adaptive-budget ---
	{
		lcT12Raw, lcT12 := getCaptured(longCtxID, 12)
		origT12 := origTurnPayload[longCtxID+"\x0012"]
		origT12Raw, _ := json.Marshal(origT12)
		if !json.Valid(lcT12Raw) {
			t.Fatalf("%s T12 forwarded body is not valid JSON", longCtxID)
		}
		if len(lcT12Raw) >= len(origT12Raw) {
			t.Fatalf("%s T12 expected positive byte compression (%d -> %d)", longCtxID, len(origT12Raw), len(lcT12Raw))
		}

		findOpenAITool := func(doc Record, callID string) string {
			for _, m := range array(doc["messages"]) {
				mm := object(m)
				if textValue(mm["role"]) == "tool" && textValue(mm["tool_call_id"]) == callID {
					return textValue(mm["content"])
				}
			}
			return ""
		}

		// Recent Turn 11 canary verification output MUST stay verbatim & valid JSON.
		gotRecent := findOpenAITool(lcT12, "call_lc_11")
		origRecent := findOpenAITool(origT12, "call_lc_11")
		if gotRecent != origRecent || !json.Valid([]byte(gotRecent)) {
			t.Fatalf("%s T12 recent call_lc_11 was mutated or corrupted", longCtxID)
		}
		if !strings.Contains(gotRecent, "LONG_CTX_RECENT_TURN11_VERBATIM_MARKER") {
			t.Fatalf("%s T12 recent call_lc_11 missing verbatim marker", longCtxID)
		}

		// Historical JSON tool outputs (call_lc_05, call_lc_08) MUST stay strictly valid JSON.
		for _, cid := range []string{"call_lc_05", "call_lc_08"} {
			gotJSON := findOpenAITool(lcT12, cid)
			if !json.Valid([]byte(gotJSON)) {
				t.Fatalf("%s T12 historical JSON output %s became invalid JSON:\n%s", longCtxID, cid, gotJSON[:min(400, len(gotJSON))])
			}
		}

		// Historical critical diagnostics preserved across distillation.
		joinedHistory := findOpenAITool(lcT12, "call_lc_01") + "\n" + findOpenAITool(lcT12, "call_lc_03") + "\n" + findOpenAITool(lcT12, "call_lc_09")
		for _, mustKeep := range []string{"SQLSTATE 57014", "TestLedgerIdempotencyConflict", "CRITICAL: deadlock_detected"} {
			if !strings.Contains(joinedHistory, mustKeep) {
				t.Fatalf("%s T12 dropped critical diagnostic %q", longCtxID, mustKeep)
			}
		}

		// Direct HTTP check confirming Turn 12 real o200k_base prompt tokens genuinely cross >50,000 tokens
		// (exercising the 48k adaptive budget threshold without hitting oversize passthrough).
		httpClient := &http.Client{Timeout: 20 * time.Second}
		req, err := http.NewRequest(http.MethodPost, endpoint+"/v1/chat/completions", bytes.NewReader(origT12Raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-v27-longctx-direct")
		req.Header.Set("X-Upstream-BaseURL", captureSrv.URL)
		req.Header.Set("X-Babel-Tool-Result-Distill", "epoch")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("direct POST %s T12: %v", longCtxID, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("direct POST %s T12 status=%d", longCtxID, resp.StatusCode)
		}
		if status := resp.Header.Get("X-Babel-Status"); status == "oversize" {
			t.Fatalf("%s T12 unexpectedly hit oversize passthrough", longCtxID)
		}
		reqOrigTok, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Babel-Request-Original-Tokens")))
		if err != nil || reqOrigTok <= 50000 {
			t.Fatalf("%s T12 X-Babel-Request-Original-Tokens=%q (err=%v); want > 50000 o200k_base tokens to exercise 48k adaptive budget",
				longCtxID, resp.Header.Get("X-Babel-Request-Original-Tokens"), err)
		}
		t.Logf("long_context_t12_direct: status=%s orig_tokens=%d saved_tokens=%s adaptive_hdr=%q",
			resp.Header.Get("X-Babel-Status"), reqOrigTok, resp.Header.Get("X-Babel-Saved-Tokens"), resp.Header.Get("X-Babel-Adaptive-Budget"))
	}
}

func stripClaudeLineNumberGutter(src string) string {
	lines := strings.Split(src, "\n")
	out := make([]string, len(lines))
	for i, ln := range lines {
		if idx := strings.Index(ln, "→"); idx >= 0 {
			out[i] = ln[idx+len("→"):]
		} else {
			out[i] = ln
		}
	}
	return strings.Join(out, "\n")
}

func TestV31CodingAgentReplaySessionFixtures(t *testing.T) {
	sessions, _, err := LoadProxySessions("")
	if err != nil {
		t.Fatalf("LoadProxySessions: %v", err)
	}
	byID := make(map[string]Record, len(sessions))
	for _, s := range sessions {
		byID[textValue(s["id"])] = s
	}

	const (
		astDistillID  = "go-ts-ast-code-distill-cycle"
		repeatedCmdID = "repeated-test-git-grep-cycle"
	)

	assertMonotonic := func(t *testing.T, sid, listKey string) []Record {
		t.Helper()
		s, ok := byID[sid]
		if !ok {
			t.Fatalf("missing session %q", sid)
		}
		rawTurns := array(s["turns"])
		turns := make([]Record, 0, len(rawTurns))
		var prevList []any
		for i, rt := range rawTurns {
			tm := object(rt)
			payload := object(tm["payload"])
			curList := array(payload[listKey])
			if len(curList) == 0 {
				t.Fatalf("%s turn %d missing %s", sid, i+1, listKey)
			}
			if i > 0 {
				if len(curList) <= len(prevList) {
					t.Fatalf("%s turn %d %s did not grow (%d <= %d)", sid, i+1, listKey, len(curList), len(prevList))
				}
				for j := range prevList {
					hPrev, _ := canonicalSHA256(prevList[j])
					hCur, _ := canonicalSHA256(curList[j])
					if hPrev == "" || hPrev != hCur {
						t.Fatalf("%s turn %d mutated prior %s[%d]", sid, i+1, listKey, j)
					}
				}
			}
			prevList = curList
			turns = append(turns, tm)
		}
		return turns
	}

	// 1. go-ts-ast-code-distill-cycle: anthropic, 8 turns, epoch distill, cache_control on system[0],
	//    140-line syntactically valid Go engine.go + 130-line TypeScript session.ts.
	{
		s := byID[astDistillID]
		if textValue(s["protocol"]) != "anthropic" || textValue(s["tool_result_distill"]) != "epoch" {
			t.Fatalf("%s protocol=%q distill=%q; want anthropic/epoch", astDistillID, textValue(s["protocol"]), textValue(s["tool_result_distill"]))
		}
		turns := assertMonotonic(t, astDistillID, "messages")
		if len(turns) != 8 {
			t.Fatalf("%s turns=%d; want 8", astDistillID, len(turns))
		}
		for i, tm := range turns {
			wantStable := i > 0
			if got, _ := tm["expect_cache_prefix_stable"].(bool); got != wantStable {
				t.Fatalf("%s turn %d expect_cache_prefix_stable=%v; want %v", astDistillID, i+1, got, wantStable)
			}
			sys := array(object(tm["payload"])["system"])
			if len(sys) == 0 || !mapHasCacheControl(object(sys[0])) {
				t.Fatalf("%s turn %d missing cache_control on system[0]", astDistillID, i+1)
			}
		}

		lastMsgs := array(object(turns[7]["payload"])["messages"])
		findAnthropicToolResult := func(callID string) string {
			for _, m := range lastMsgs {
				for _, part := range array(object(m)["content"]) {
					pm := object(part)
					if textValue(pm["type"]) == "tool_result" && textValue(pm["tool_use_id"]) == callID {
						return textValue(pm["content"])
					}
				}
			}
			return ""
		}

		goGuttered := findAnthropicToolResult("toolu_ast_read_go_1")
		goLines := strings.Split(goGuttered, "\n")
		if len(goLines) != 140 || !strings.Contains(goGuttered, "   1→package router") {
			t.Fatalf("%s toolu_ast_read_go_1 expected 140 guttered Go lines, got %d", astDistillID, len(goLines))
		}
		goClean := stripClaudeLineNumberGutter(goGuttered)
		fset := token.NewFileSet()
		if _, parseErr := parser.ParseFile(fset, "internal/router/engine.go", goClean, parser.ParseComments); parseErr != nil {
			t.Fatalf("%s Go fixture failed go/parser.ParseFile: %v", astDistillID, parseErr)
		}
		for _, wantSym := range []string{"type TargetHealth interface", "type RouteSelector interface", "type UpstreamNode struct", "type RoutePolicy struct", "type Engine struct", "func NewEngine(", "func (e *Engine) SelectTarget(", "func (e *Engine) DrainUnhealthy("} {
			if !strings.Contains(goClean, wantSym) {
				t.Fatalf("%s Go fixture missing expected symbol %q", astDistillID, wantSym)
			}
		}

		tsGuttered := findAnthropicToolResult("toolu_ast_read_ts_2")
		tsLines := strings.Split(tsGuttered, "\n")
		if len(tsLines) != 130 || !strings.Contains(tsGuttered, "   1→import ") {
			t.Fatalf("%s toolu_ast_read_ts_2 expected 130 guttered TS lines, got %d", astDistillID, len(tsLines))
		}
		tsClean := stripClaudeLineNumberGutter(tsGuttered)
		for _, wantSym := range []string{"export interface SessionTokenState", "export interface SessionMetricsSnapshot", "export class SessionStore", "export function parseExpiryHeader(", "export function normalizeSessionScope(", "export function createDefaultSessionStore("} {
			if !strings.Contains(tsClean, wantSym) {
				t.Fatalf("%s TS fixture missing expected symbol %q", astDistillID, wantSym)
			}
		}
	}

	// 2. repeated-test-git-grep-cycle: responses, 8 turns, aggressive distill,
	//    go test 3x (fail->fail->pass), git status 3x, git diff 2x, rg 2x.
	{
		s := byID[repeatedCmdID]
		if textValue(s["protocol"]) != "responses" || textValue(s["tool_result_distill"]) != "aggressive" {
			t.Fatalf("%s protocol=%q distill=%q; want responses/aggressive", repeatedCmdID, textValue(s["protocol"]), textValue(s["tool_result_distill"]))
		}
		turns := assertMonotonic(t, repeatedCmdID, "input")
		if len(turns) != 8 {
			t.Fatalf("%s turns=%d; want 8", repeatedCmdID, len(turns))
		}
		lastInput := array(object(turns[7]["payload"])["input"])
		cmdCounts := map[string]int{}
		callOutputs := map[string]string{}
		reasoningCount := 0
		for _, item := range lastInput {
			im := object(item)
			switch textValue(im["type"]) {
			case "reasoning":
				if textValue(im["encrypted_content"]) != "" {
					reasoningCount++
				}
			case "local_shell_call":
				action := object(im["action"])
				var parts []string
				for _, arg := range array(action["command"]) {
					parts = append(parts, textValue(arg))
				}
				cmdCounts[strings.Join(parts, " ")]++
			case "local_shell_call_output":
				callOutputs[textValue(im["call_id"])] = textValue(im["output"])
			}
		}
		if reasoningCount != 8 {
			t.Fatalf("%s expected 8 encrypted reasoning items, got %d", repeatedCmdID, reasoningCount)
		}
		wantCmdCounts := map[string]int{
			"go test ./babel-go/...":       3,
			"git status":                   3,
			"git diff babel-go/proxy.go":   2,
			"rg resolveUpstream babel-go/": 2,
		}
		for cmd, want := range wantCmdCounts {
			if cmdCounts[cmd] != want {
				t.Fatalf("%s command %q count=%d; want %d (all=%v)", repeatedCmdID, cmd, cmdCounts[cmd], want, cmdCounts)
			}
		}
		if !strings.Contains(callOutputs["call_rtg_test_1"], "--- FAIL: TestProxyUpstreamRouteFailover") ||
			!strings.Contains(callOutputs["call_rtg_test_2"], "--- FAIL: TestProxyUpstreamRouteFailover") ||
			!strings.Contains(callOutputs["call_rtg_test_3"], "--- PASS: TestProxyUpstreamRouteFailover") ||
			strings.Contains(callOutputs["call_rtg_test_3"], "--- FAIL:") {
			t.Fatalf("%s go test progression must be fail -> fail -> pass", repeatedCmdID)
		}
	}
}

func TestRealBinaryV31CodingAgentReplayBaseline(t *testing.T) {
	root := t.TempDir()
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		body, _ := DecodeRecord(raw)
		msgs := array(body["messages"])
		answer := "ok"
		if len(msgs) >= 2 {
			sysMsg := textValue(object(msgs[0])["content"])
			if strings.Contains(sysMsg, "语义对照审阅器") {
				answer = `{"pass":true,"missing":[]}`
			} else {
				inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"])))
				if err == nil {
					answer = compactMockCompilerText(textValue(inRec["original"]))
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
			"usage":   Record{"prompt_tokens": 90, "completion_tokens": 30},
		})
	}))
	defer compilerSrv.Close()

	profiles := Record{
		"v31ab": Record{
			"base_url":                   compilerSrv.URL,
			"api_key":                    "sk-v31ab-mock-compiler",
			"model":                      "mock-flash",
			"token_encoding":             "o200k_base",
			"strategy_preset":            "balanced",
			"compiler_input_usd_per_1m":  0.25,
			"compiler_output_usd_per_1m": 1.0,
			"consumer_input_usd_per_1m":  3.0,
			"cache_read_discount":        0.9,
		},
	}
	endpoint := startBabelServerProcess(t, root, profiles, "v31ab")

	const (
		astDistillID  = "go-ts-ast-code-distill-cycle"
		repeatedCmdID = "repeated-test-git-grep-cycle"
	)

	allSessions, _, err := LoadProxySessions("")
	if err != nil {
		t.Fatalf("LoadProxySessions: %v", err)
	}
	origTurnPayload := make(map[string]Record)
	for _, s := range allSessions {
		sid := textValue(s["id"])
		if sid != astDistillID && sid != repeatedCmdID {
			continue
		}
		for _, rt := range array(s["turns"]) {
			tm := object(rt)
			tn, _ := integer(tm["turn"])
			origTurnPayload[fmt.Sprintf("%s\x00%d", sid, tn)] = object(tm["payload"])
		}
	}
	if len(origTurnPayload) != 16 {
		t.Fatalf("expected 16 turns across 2 v3.1 sessions, got %d", len(origTurnPayload))
	}

	// 1. Replay both v3.1 sessions against --mock-upstream and log exact baseline metrics.
	mockOutPath := filepath.Join(root, "v31-mock-replay.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--endpoint", endpoint,
		"--session-id", astDistillID,
		"--session-id", repeatedCmdID,
		"--max-requests", "25",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", mockOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("v3.1 2-session --mock-upstream replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode v3.1 replay summary: %v\n%s", err, stdout.String())
	}
	t.Logf("v31_baseline_summary: %s", strings.TrimSpace(stdout.String()))

	if v, _ := integer(summary["error_turns"]); v != 0 {
		t.Fatalf("expected 0 error_turns, got %v", summary["error_turns"])
	}
	if v, _ := integer(summary["sessions"]); v != 2 {
		t.Fatalf("expected 2 sessions, got %v", summary["sessions"])
	}
	if v, _ := integer(summary["total_turns"]); v != 16 {
		t.Fatalf("expected 16 turns, got %v", summary["total_turns"])
	}
	if v, _ := integer(summary["cache_prefix_violations"]); v != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got %v", summary["cache_prefix_violations"])
	}
	if v, _ := integer(summary["cache_prefix_checks"]); v != 8 {
		t.Fatalf("expected 8 cache_prefix_checks on %s, got %v", astDistillID, summary["cache_prefix_checks"])
	}

	rawMockLog, err := os.ReadFile(mockOutPath)
	if err != nil {
		t.Fatal(err)
	}
	sessionSaved := map[string]int64{}
	sessionOrig := map[string]int64{}
	sessionRawBytes := map[string]int64{}
	sessionFwdBytes := map[string]int64{}
	for _, line := range bytes.Split(bytes.TrimSpace(rawMockLog), []byte("\n")) {
		rec, decErr := DecodeRecord(line)
		if decErr != nil {
			t.Fatal(decErr)
		}
		if textValue(rec["record_type"]) != "observation" {
			continue
		}
		sid := textValue(rec["session_id"])
		saved, _ := integer(rec["header_saved_tokens"])
		orig, _ := integer(rec["header_orig_tokens"])
		rawB, _ := integer(rec["raw_bytes"])
		fwdB, _ := integer(rec["forwarded_bytes"])
		if saved < 0 {
			t.Fatalf("%s turn %v reported negative saved tokens: %d", sid, rec["turn"], saved)
		}
		if fwdB > rawB {
			t.Fatalf("%s turn %v expanded payload bytes: raw=%d forwarded=%d", sid, rec["turn"], rawB, fwdB)
		}
		sessionSaved[sid] += saved
		sessionOrig[sid] += orig
		sessionRawBytes[sid] += rawB
		sessionFwdBytes[sid] += fwdB
	}
	for _, sid := range []string{astDistillID, repeatedCmdID} {
		byteSavedPct := 0.0
		if sessionRawBytes[sid] > 0 {
			byteSavedPct = float64(sessionRawBytes[sid]-sessionFwdBytes[sid]) / float64(sessionRawBytes[sid]) * 100
		}
		t.Logf("v31_session_metrics sid=%s saved_tok=%d orig_tok=%d raw_bytes=%d fwd_bytes=%d byte_saved_pct=%.2f%%",
			sid, sessionSaved[sid], sessionOrig[sid], sessionRawBytes[sid], sessionFwdBytes[sid], byteSavedPct)
	}

	// 2. Capture forwarded upstream payloads to assert strict wire invariants.
	var (
		capMu       sync.Mutex
		capPayloads = make(map[string][]byte)
	)
	captureSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
		sid := r.Header.Get("X-Replay-Session")
		turn := r.Header.Get("X-Replay-Turn")
		capMu.Lock()
		if sid != "" && turn != "" {
			capPayloads[sid+"\x00"+turn] = raw
		}
		capMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = io.WriteString(w, `{"id":"msg_v31_cap","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":8}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"resp_v31_cap","object":"response","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":80,"output_tokens":8}}`)
	}))
	defer captureSrv.Close()

	capOutPath := filepath.Join(root, "v31-capture-replay.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"proxy-replay", "--live",
		"--upstream", captureSrv.URL,
		"--endpoint", endpoint,
		"--session-id", astDistillID,
		"--session-id", repeatedCmdID,
		"--max-requests", "25",
		"--output", capOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("v3.1 capture replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	getCaptured := func(sid string, turn int) ([]byte, Record) {
		t.Helper()
		key := fmt.Sprintf("%s\x00%d", sid, turn)
		capMu.Lock()
		raw, ok := capPayloads[key]
		capMu.Unlock()
		if !ok {
			t.Fatalf("missing captured upstream payload for %s turn %d", sid, turn)
		}
		doc, decErr := DecodeRecord(raw)
		if decErr != nil {
			t.Fatalf("decode captured %s turn %d: %v", sid, turn, decErr)
		}
		return raw, doc
	}
	assertCanonicalEqual := func(label string, got, want any) {
		t.Helper()
		gh, _ := canonicalSHA256(got)
		wh, _ := canonicalSHA256(want)
		if gh == "" || gh != wh {
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(want)
			t.Fatalf("%s mismatch:\ngot =%s\nwant=%s", label, gb, wb)
		}
	}

	// Verify Anthropic system/tools cache_control prefix immutability across all 8 turns & recent turn verbatim.
	for turn := 1; turn <= 8; turn++ {
		_, gotDoc := getCaptured(astDistillID, turn)
		origDoc := origTurnPayload[fmt.Sprintf("%s\x00%d", astDistillID, turn)]
		assertCanonicalEqual(fmt.Sprintf("%s T%d tools prefix", astDistillID, turn), gotDoc["tools"], origDoc["tools"])
		assertCanonicalEqual(fmt.Sprintf("%s T%d system prefix", astDistillID, turn), gotDoc["system"], origDoc["system"])
	}
	_, astT8 := getCaptured(astDistillID, 8)
	origAstT8 := origTurnPayload[astDistillID+"\x008"]
	gotAstMsgs := array(astT8["messages"])
	origAstMsgs := array(origAstT8["messages"])
	if len(gotAstMsgs) != len(origAstMsgs) {
		t.Fatalf("%s T8 message count=%d; want %d", astDistillID, len(gotAstMsgs), len(origAstMsgs))
	}
	assertCanonicalEqual(astDistillID+" T8 recent toolu_ast_bash_7", gotAstMsgs[len(gotAstMsgs)-3], origAstMsgs[len(origAstMsgs)-3])
	assertCanonicalEqual(astDistillID+" T8 final user question", gotAstMsgs[len(gotAstMsgs)-1], origAstMsgs[len(origAstMsgs)-1])

	// Verify Responses encrypted_content preservation, strict required:[], and latest git status / go test verbatim.
	cmdT8Raw, cmdT8 := getCaptured(repeatedCmdID, 8)
	origCmdT8 := origTurnPayload[repeatedCmdID+"\x008"]
	const wantEnc = "gAAAAABv31RepeatedCmdCycleEncryptedReasoningOpaque=="
	if gotCount := strings.Count(string(cmdT8Raw), wantEnc); gotCount != 8 {
		t.Fatalf("%s T8 reasoning.encrypted_content count=%d; want 8", repeatedCmdID, gotCount)
	}
	healthParams := object(object(array(cmdT8["tools"])[1])["parameters"])
	if reqs, ok := healthParams["required"].([]any); !ok || len(reqs) != 0 {
		t.Fatalf("%s T8 strict:true tool lost required:[]: %#v", repeatedCmdID, healthParams)
	}
	findRespOutput := func(doc Record, callID string) string {
		for _, item := range array(doc["input"]) {
			im := object(item)
			if textValue(im["call_id"]) == callID && strings.HasSuffix(textValue(im["type"]), "_output") {
				return textValue(im["output"])
			}
		}
		return ""
	}
	if got, orig := findRespOutput(cmdT8, "call_rtg_status_3"), findRespOutput(origCmdT8, "call_rtg_status_3"); got != orig {
		t.Fatalf("%s T8 latest git status call_rtg_status_3 was mutated", repeatedCmdID)
	}
	if got := findRespOutput(cmdT8, "call_rtg_test_3"); !strings.Contains(got, "--- PASS: TestProxyUpstreamRouteFailover") {
		t.Fatalf("%s T8 latest go test call_rtg_test_3 lost PASS summary", repeatedCmdID)
	}
}

func v41JavaClassFixture(version int) string {
	lines := []string{
		"// Copyright 2026 Acme Payments Corp - PaymentLedgerService",
		"// Module: core-ledger-settlement | Owner: payments-platform",
		"package com.acme.ledger;",
		"",
		"import java.time.Instant;",
		"import java.util.ArrayList;",
		"import java.util.List;",
		"import java.util.Objects;",
		"",
		"public class PaymentLedgerService implements LedgerGateway {",
		"    public static final String ERR_LEDGER_LOCK_TIMEOUT = \"ERR_LEDGER_LOCK_TIMEOUT\";",
		"    private final LedgerRepository repository;",
		"    private final FencingClock fencingClock;",
		"    private long activeEpoch;",
		"",
		"    public PaymentLedgerService(LedgerRepository repository, FencingClock fencingClock) {",
		"        this.repository = Objects.requireNonNull(repository, \"repository\");",
		"        this.fencingClock = Objects.requireNonNull(fencingClock, \"fencingClock\");",
		"        this.activeEpoch = 42L;",
		"    }",
		"",
		"    public SettlementReceipt settleBatch(String batchId, List<LedgerEntry> entries) {",
		"        if (batchId == null || batchId.isBlank()) {",
		"            throw new IllegalArgumentException(\"batchId required\");",
		"        }",
		"        long totalCents = 0L;",
		"        List<String> processedKeys = new ArrayList<>(entries.size());",
		"        for (LedgerEntry entry : entries) {",
		"            if (!verifyIdempotencyKey(entry.idempotencyKey(), entry.amountCents())) {",
		"                continue;",
		"            }",
		"            totalCents += entry.amountCents();",
		"            processedKeys.add(entry.idempotencyKey());",
		"        }",
	}
	if version >= 2 {
		lines = append(lines, "        enforceFencingToken(activeEpoch, fencingClock.currentEpoch()); // v2 strict check")
	} else {
		lines = append(lines, "        enforceFencingToken(activeEpoch, fencingClock.currentEpoch());")
	}
	lines = append(lines,
		"        return new SettlementReceipt(batchId, totalCents, processedKeys.size(), Instant.now());",
		"    }",
		"",
	)
	for i := 0; i < 12; i++ {
		lines = append(lines,
			fmt.Sprintf("    public boolean validateShardPolicy%02d(String accountId, long amountCents, String currency) {", i),
			fmt.Sprintf("        if (accountId == null || accountId.isEmpty()) { return false; }"),
			fmt.Sprintf("        long normalizedLimit = %dL * 100L;", 1000+i*250),
			fmt.Sprintf("        if (amountCents <= 0L || amountCents > normalizedLimit) { return false; }"),
			fmt.Sprintf("        String auditTag = \"shard-%02d:\" + currency + \":\" + accountId;", i),
			"        repository.recordAuditTrace(auditTag, amountCents, activeEpoch);",
			"        return true;",
			"    }",
			"",
		)
	}
	lines = append(lines,
		"    public boolean verifyIdempotencyKey(String key, long amountCents) {",
		"        if (key == null || key.length() < 8) { return false; }",
		"        return repository.registerIdempotency(key, amountCents);",
		"    }",
		"",
		"    private void enforceFencingToken(long expectedEpoch, long observedEpoch) {",
		"        if (observedEpoch < expectedEpoch) {",
		"            throw new IllegalStateException(\"ERROR: ERR_LEDGER_LOCK_TIMEOUT fencing token expired\");",
		"        }",
		"    }",
		"}",
	)
	var b strings.Builder
	for i, ln := range lines {
		fmt.Fprintf(&b, "%4d→%s\n", i+1, ln)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func v41CppHeaderFixture() string {
	lines := []string{
		"// OrderBook Matching Engine Header - C++20 lock-free core",
		"// Module: native/engine | Owner: matching-systems",
		"#pragma once",
		"",
		"#include <cstdint>",
		"#include <optional>",
		"#include <string>",
		"#include <vector>",
		"",
		"namespace acme::matching {",
		"",
		"static constexpr const char* ERR_ORDER_BOOK_OVERFLOW = \"ERR_ORDER_BOOK_OVERFLOW\";",
		"",
		"struct MatchFill {",
		"    std::uint64_t order_id{0};",
		"    std::int64_t price_ticks{0};",
		"    std::int64_t filled_qty{0};",
		"    bool maker_side{false};",
		"};",
		"",
		"class OrderBookEngine {",
		"public:",
		"    explicit OrderBookEngine(std::size_t max_levels);",
		"    MatchFill submitLimitOrder(std::uint64_t order_id, std::int64_t price_ticks, std::int64_t qty, bool is_bid);",
		"    bool cancelOrder(std::uint64_t order_id);",
	}
	for i := 0; i < 14; i++ {
		lines = append(lines,
			fmt.Sprintf("    inline std::int64_t computeRiskBand%02d(std::int64_t base_ticks, std::int64_t qty) const {", i),
			fmt.Sprintf("        const std::int64_t spread_bps = %d;", 15+i*3),
			"        const std::int64_t notional = base_ticks * qty;",
			"        if (notional <= 0) { return 0; }",
			"        return (notional * spread_bps) / 10000;",
			"    }",
			"",
		)
	}
	lines = append(lines,
		"    std::size_t depthLevels() const noexcept;",
		"private:",
		"    std::size_t max_levels_{0};",
		"    std::vector<MatchFill> recent_fills_;",
		"    // ERROR: ERR_ORDER_BOOK_OVERFLOW triggers circuit breaker",
		"};",
		"",
		"} // namespace acme::matching",
	)
	var b strings.Builder
	for i, ln := range lines {
		fmt.Fprintf(&b, "%4d→%s\n", i+1, ln)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func v41CppImplFixture() string {
	lines := []string{
		"// OrderBook Matching Engine Implementation - C++20",
		"#include \"native/engine/order_book.hpp\"",
		"#include <stdexcept>",
		"",
		"namespace acme::matching {",
		"",
		"OrderBookEngine::OrderBookEngine(std::size_t max_levels) : max_levels_(max_levels) {",
		"    recent_fills_.reserve(max_levels);",
		"}",
		"",
		"MatchFill OrderBookEngine::submitLimitOrder(std::uint64_t order_id, std::int64_t price_ticks, std::int64_t qty, bool is_bid) {",
		"    if (recent_fills_.size() >= max_levels_) {",
		"        throw std::runtime_error(ERR_ORDER_BOOK_OVERFLOW);",
		"    }",
		"    MatchFill fill{order_id, price_ticks, qty, is_bid};",
		"    recent_fills_.push_back(fill);",
		"    return fill;",
		"}",
		"",
	}
	for i := 0; i < 12; i++ {
		lines = append(lines,
			fmt.Sprintf("static std::int64_t normalizeBookTick%02d(std::int64_t raw_tick) {", i),
			fmt.Sprintf("    const std::int64_t floor_tick = %d;", 100+i*10),
			"    if (raw_tick < floor_tick) { return floor_tick; }",
			"    return raw_tick - (raw_tick % 5);",
			"}",
			"",
		)
	}
	lines = append(lines,
		"bool OrderBookEngine::cancelOrder(std::uint64_t order_id) {",
		"    return order_id != 0 && !recent_fills_.empty();",
		"}",
		"",
		"std::size_t OrderBookEngine::depthLevels() const noexcept { return recent_fills_.size(); }",
		"// ERROR: ERR_MATCH_ENGINE_SEQUENCE_GAP detected during replay",
		"} // namespace acme::matching",
	)
	var b strings.Builder
	for i, ln := range lines {
		fmt.Fprintf(&b, "%4d→%s\n", i+1, ln)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func v41SQLSchemaAndBulkFixture(version int) string {
	lines := []string{
		"-- Migration 20260401: Core Ledger DDL and Bulk Seed Fixtures",
		"-- Engine: PostgreSQL 16 | Safety: idempotent schema migration",
		"CREATE TABLE ledger_entries (",
		"    entry_id BIGINT PRIMARY KEY,",
		"    idempotency_key VARCHAR(128) NOT NULL UNIQUE,",
		"    account_id VARCHAR(64) NOT NULL,",
		"    amount_cents BIGINT NOT NULL CONSTRAINT chk_positive_amount CHECK (amount_cents > 0),",
		"    currency CHAR(3) NOT NULL DEFAULT 'USD',",
		"    fencing_epoch BIGINT NOT NULL",
		");",
		"CREATE INDEX idx_ledger_idempotency ON ledger_entries (idempotency_key);",
		"CREATE TABLE settlement_batches (",
		"    batch_id VARCHAR(64) PRIMARY KEY,",
		"    status VARCHAR(32) NOT NULL,",
		"    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
	}
	if version >= 2 {
		lines = append(lines, "    , verified_epoch BIGINT NOT NULL DEFAULT 42")
	}
	lines = append(lines, ");", "")
	for i := 1; i <= 88; i++ {
		lines = append(lines, fmt.Sprintf(
			"INSERT INTO ledger_entries (entry_id, idempotency_key, account_id, amount_cents, currency, fencing_epoch) VALUES (%d, 'idem-seed-20260401-%04d', 'acct_merchant_%03d', %d, 'USD', 42);",
			1000+i, i, i%25, 2500+i*15,
		))
	}
	lines = append(lines,
		"",
		"CREATE VIEW v_active_settlements AS",
		"SELECT batch_id, status FROM settlement_batches WHERE status <> 'CLOSED';",
		"-- ERROR_GUARD: chk_positive_amount prevents negative settlement rows",
	)
	var b strings.Builder
	for i, ln := range lines {
		fmt.Fprintf(&b, "%4d→%s\n", i+1, ln)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func v41YAMLConfigFixture(version int) string {
	replicas := 6
	if version >= 2 {
		replicas = 8
	}
	lines := []string{
		"# Production Gateway Deployment Manifest - v4.1",
		"# Cluster: payments-us-east-1 | Strict fail-closed routing",
		"apiVersion: apps/v1",
		"kind: Deployment",
		"metadata:",
		"  name: payment-gateway-api",
		"  namespace: payments-prod",
		"  labels:",
		"    app.kubernetes.io/name: payment-gateway-api",
		"    app.kubernetes.io/version: v4.1.0",
		"spec:",
		fmt.Sprintf("  replicas: %d", replicas),
		"  template:",
		"    spec:",
		"      containers:",
		"        - name: gateway",
		"          image: registry.acme.internal/gateway:v4.1.0",
		"          env:",
	}
	for i := 0; i < 42; i++ {
		lines = append(lines,
			fmt.Sprintf("            - name: GATEWAY_SHARD_ROUTE_%02d", i),
			fmt.Sprintf("              value: \"https://shard-%02d.payments.internal:8443/v1/settle\"", i),
		)
	}
	lines = append(lines,
		"          readinessProbe:",
		"            httpGet:",
		"              path: /healthz",
		"              port: 8080",
		"      terminationGracePeriodSeconds: 45",
		"  resilience:",
		"    failurePolicy: FAIL_CLOSED_UPSTREAM_503",
		"    rollbackTrigger: ERROR_RATE_GT_1PCT",
	)
	var b strings.Builder
	for i, ln := range lines {
		fmt.Fprintf(&b, "%4d→%s\n", i+1, ln)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func v41LongGoTestLogFixture(withFailure bool) string {
	var b strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&b, "=== RUN   TestLedgerShardCase_%03d\n--- PASS: TestLedgerShardCase_%03d (0.01s)\n", i, i)
	}
	if withFailure {
		b.WriteString("=== RUN   TestSettlementFencingTokenConflict\n")
		b.WriteString("    ledger_test.go:214: expected HTTP 412 Precondition Failed, got 200 OK\n")
		b.WriteString("    ledger_test.go:219: stale fencing_epoch=41 accepted after leader epoch=42\n")
		b.WriteString("--- FAIL: TestSettlementFencingTokenConflict (0.03s)\n")
	} else {
		b.WriteString("=== RUN   TestSettlementFencingTokenConflict\n")
		b.WriteString("--- PASS: TestSettlementFencingTokenConflict (0.01s)\n")
	}
	for i := 65; i < 120; i++ {
		fmt.Fprintf(&b, "=== RUN   TestLedgerShardCase_%03d\n--- PASS: TestLedgerShardCase_%03d (0.01s)\n", i, i)
	}
	if withFailure {
		b.WriteString("FAIL\tgithub.com/acme/payments/internal/ledger\t2.418s\n")
	} else {
		b.WriteString("ok  \tgithub.com/acme/payments/internal/ledger\t1.904s\n")
	}
	return b.String()
}

func v41LongPytestLogFixture(withFailure bool) string {
	var b strings.Builder
	b.WriteString("============================= test session starts ==============================\n")
	b.WriteString("collected 118 items\n\n")
	for i := 0; i < 62; i++ {
		fmt.Fprintf(&b, "tests/test_billing_rules.py::test_invoice_case_%03d PASSED                [ %2d%%]\n", i, (i*48)/62+1)
	}
	if withFailure {
		b.WriteString("tests/test_billing_rules.py::test_currency_rounding_edge FAILED          [ 51%]\n")
		b.WriteString("=================================== FAILURES ===================================\n")
		b.WriteString("_________________________ test_currency_rounding_edge __________________________\n")
		b.WriteString("tests/test_billing_rules.py:187: in test_currency_rounding_edge\n")
		b.WriteString("    assert settle_minor_units(105, \"JPY\") == 105\n")
		b.WriteString("E   AssertionError: assert 104 == 105\n")
	} else {
		b.WriteString("tests/test_billing_rules.py::test_currency_rounding_edge PASSED          [ 51%]\n")
	}
	for i := 62; i < 117; i++ {
		fmt.Fprintf(&b, "tests/test_billing_rules.py::test_invoice_case_%03d PASSED                [ %2d%%]\n", i, 52+((i-62)*47)/55)
	}
	if withFailure {
		b.WriteString("=========================== 1 failed, 117 passed in 3.92s ======================\n")
	} else {
		b.WriteString("============================== 118 passed in 3.41s =============================\n")
	}
	return b.String()
}

func v41LongTscBuildLogFixture(withFailure bool) string {
	var b strings.Builder
	b.WriteString("tsc --noEmit --listEmittedFiles -p tsconfig.checkout.json\n")
	for i := 0; i < 58; i++ {
		fmt.Fprintf(&b, "TSFILE: dist/checkout/components/widget_%03d.js (ok, 4ms)\n", i)
	}
	if withFailure {
		b.WriteString("src/checkout/idempotency.ts(94,19): error TS2345: Argument of type 'string | undefined' is not assignable to parameter of type 'string'.\n")
		b.WriteString("src/checkout/reconcile.ts(152,7): error TS2322: Type 'number' is not assignable to type 'bigint'.\n")
	}
	for i := 58; i < 122; i++ {
		fmt.Fprintf(&b, "TSFILE: dist/checkout/components/widget_%03d.js (ok, 3ms)\n", i)
	}
	if withFailure {
		b.WriteString("Found 2 errors in 2 files.\n")
	} else {
		b.WriteString("Found 0 errors. Build succeeded.\n")
	}
	return b.String()
}

func v41TreeListingFixture() string {
	var b strings.Builder
	b.WriteString("services/\n")
	b.WriteString("├── gateway\n")
	b.WriteString("│   ├── router.go\n")
	b.WriteString("│   └── health.go\n")
	b.WriteString("├── ledger\n")
	b.WriteString("│   ├── fencing.go\n")
	b.WriteString("│   └── settlement.go\n")
	b.WriteString("└── generated\n")
	for i := 0; i < 95; i++ {
		prefix := "    ├── "
		if i == 94 {
			prefix = "    └── "
		}
		fmt.Fprintf(&b, "%sproto_codec_shard_%03d.pb.go\n", prefix, i)
	}
	b.WriteString("\n4 directories, 99 files\n")
	return b.String()
}

func v41FindListingFixture() string {
	var b strings.Builder
	b.WriteString("services/gateway/router.go\n")
	b.WriteString("services/gateway/health.go\n")
	b.WriteString("services/ledger/fencing.go\n")
	b.WriteString("services/ledger/settlement.go\n")
	for i := 0; i < 96; i++ {
		fmt.Fprintf(&b, "services/generated/v41_schema_binding_%03d.pb.go\n", i)
	}
	return b.String()
}

func v41GitDiffEvolvingFixture(rev int) string {
	var b strings.Builder
	b.WriteString("diff --git a/services/gateway/router.go b/services/gateway/router.go\n")
	b.WriteString("index 4a2c891..9f1d204 100644\n")
	b.WriteString("--- a/services/gateway/router.go\n")
	b.WriteString("+++ b/services/gateway/router.go\n")
	for h := 0; h < 9; h++ {
		fmt.Fprintf(&b, "@@ -%d,11 +%d,12 @@ func selectUpstreamHop%02d(ctx context.Context, epoch int64) error {\n", 15+h*22, 15+h*22, h)
		b.WriteString(" \t// unchanged leading context line 1 describing health probe backoff state\n")
		b.WriteString(" \t// unchanged leading context line 2 validating request trace metadata\n")
		b.WriteString(" \t// unchanged leading context line 3 checking cluster capacity watermark\n")
		if h == 0 {
			b.WriteString("-\tconst maxFailoverHops = 1\n")
			fmt.Fprintf(&b, "+\tconst maxFailoverHops = %d\n", rev+2)
		} else {
			fmt.Fprintf(&b, "-\tif oldHopGuard%02d(epoch) {\n", h)
			fmt.Fprintf(&b, "+\tif verifyFencingEpoch(ctx, epoch+%d) != nil {\n", rev)
		}
		b.WriteString(" \t\treturn nil\n")
		b.WriteString(" \t}\n")
		b.WriteString(" \t// unchanged trailing context line 4 recording route histogram bucket\n")
		b.WriteString(" \t// unchanged trailing context line 5 closing telemetry span cleanly\n")
	}
	b.WriteString("diff --git a/services/ledger/fencing.go b/services/ledger/fencing.go\n")
	b.WriteString("index 12ab34c..56de78f 100644\n")
	b.WriteString("--- a/services/ledger/fencing.go\n")
	b.WriteString("+++ b/services/ledger/fencing.go\n")
	b.WriteString("@@ -40,8 +40,9 @@ func verifyFencingEpoch(ctx context.Context, epoch int64) error {\n")
	b.WriteString(" \t// unchanged leading fencing context line 1\n")
	b.WriteString(" \t// unchanged leading fencing context line 2\n")
	b.WriteString("-\tif epoch < currentEpoch {\n")
	fmt.Fprintf(&b, "+\tif epoch <= currentEpoch && rev%dStrict {\n", rev)
	b.WriteString(" \t\treturn ErrStaleFencingEpoch\n")
	b.WriteString(" \t}\n")
	b.WriteString(" \t// unchanged trailing fencing context line 3\n")
	return b.String()
}

func TestRealBinaryV41CompressionUplift(t *testing.T) {
	babelBin := resolveOrBuildBabelBinaryForTest(t)
	t.Setenv("BABEL_TEST_BINARY", babelBin)

	root := t.TempDir()
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		body, _ := DecodeRecord(raw)
		msgs := array(body["messages"])
		answer := "ok"
		if len(msgs) >= 2 {
			sysMsg := textValue(object(msgs[0])["content"])
			if strings.Contains(sysMsg, "语义对照审阅器") {
				answer = `{"pass":true,"missing":[]}`
			} else if inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"]))); err == nil {
				answer = compactMockCompilerText(textValue(inRec["original"]))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
			"usage":   Record{"prompt_tokens": 90, "completion_tokens": 30},
		})
	}))
	defer compilerSrv.Close()

	profiles := Record{
		"v41uplift": Record{
			"base_url":                   compilerSrv.URL,
			"api_key":                    "sk-v41uplift-mock-compiler",
			"model":                      "mock-flash",
			"token_encoding":             "o200k_base",
			"strategy_preset":            "balanced",
			"compiler_input_usd_per_1m":  0.25,
			"compiler_output_usd_per_1m": 1.0,
			"consumer_input_usd_per_1m":  3.0,
			"cache_read_discount":        0.9,
		},
	}
	endpoint := startBabelServerProcess(t, root, profiles, "v41uplift")

	const (
		javaCppSqlYamlID = "java-cpp-sql-yaml-reread-cycle"
		longCILogID      = "long-ci-build-test-log-cycle"
		treeFindDiffID   = "tree-find-git-diff-cycle"
	)

	// -------------------------------------------------------------------------
	// 1. Build 3 realistic v4.1 multi-turn sessions
	// -------------------------------------------------------------------------
	const anthSysPrompt = "You are a senior staff engineer reviewing polyglot Java, C++, SQL, and Kubernetes YAML services. Always preserve security constraints, fencing tokens, and cache_control prefixes verbatim."
	type readStep struct {
		id      string
		path    string
		content string
	}
	polySteps := []readStep{
		{id: "toolu_v41_java_1", path: "src/main/java/com/acme/ledger/PaymentLedgerService.java", content: v41JavaClassFixture(1)},
		{id: "toolu_v41_cpp_hdr_2", path: "native/engine/order_book.hpp", content: v41CppHeaderFixture()},
		{id: "toolu_v41_sql_3", path: "db/migrations/20260401_ledger_schema.sql", content: v41SQLSchemaAndBulkFixture(1)},
		{id: "toolu_v41_yaml_4", path: "deploy/k8s/production-gateway.yaml", content: v41YAMLConfigFixture(1)},
		{id: "toolu_v41_java_5", path: "src/main/java/com/acme/ledger/PaymentLedgerService.java", content: v41JavaClassFixture(2)},
		{id: "toolu_v41_cpp_impl_6", path: "native/engine/order_book.cpp", content: v41CppImplFixture()},
		{id: "toolu_v41_sql_7", path: "db/migrations/20260401_ledger_schema.sql", content: v41SQLSchemaAndBulkFixture(2)},
		{id: "toolu_v41_yaml_8", path: "deploy/k8s/production-gateway.yaml", content: v41YAMLConfigFixture(2)},
	}
	polyTurns := make([]any, 0, len(polySteps))
	for turnIdx := 1; turnIdx <= len(polySteps); turnIdx++ {
		msgs := make([]any, 0, turnIdx*2+1)
		for j := 0; j < turnIdx; j++ {
			st := polySteps[j]
			msgs = append(msgs,
				Record{
					"role": "assistant",
					"content": []any{
						Record{"type": "tool_use", "id": st.id, "name": "Read", "input": Record{"file_path": st.path}},
					},
				},
				Record{
					"role": "user",
					"content": []any{
						Record{"type": "tool_result", "tool_use_id": st.id, "content": st.content},
					},
				},
			)
		}
		msgs = append(msgs, Record{"role": "user", "content": fmt.Sprintf("Audit step %d across Java/C++/SQL/YAML modules.", turnIdx)})
		polyTurns = append(polyTurns, Record{
			"turn":                       turnIdx,
			"expect_cache_prefix_stable": turnIdx > 1,
			"payload": Record{
				"model":      "claude-sonnet-4-20250514",
				"max_tokens": 512,
				"system": []any{
					Record{"type": "text", "text": anthSysPrompt, "cache_control": Record{"type": "ephemeral"}},
				},
				"tools": []any{
					Record{
						"name":        "Read",
						"description": "Read a workspace file by relative path.",
						"input_schema": Record{
							"type":       "object",
							"properties": Record{"file_path": Record{"type": "string"}},
							"required":   []any{"file_path"},
						},
					},
				},
				"messages": msgs,
			},
		})
	}

	// Session 2: long-ci-build-test-log-cycle (OpenAI Chat, aggressive distill, 6 turns)
	type ciStep struct {
		id     string
		cmd    string
		output string
	}
	ciSteps := []ciStep{
		{id: "call_ci_go_1", cmd: "go test -v ./internal/ledger/...", output: v41LongGoTestLogFixture(true)},
		{id: "call_ci_py_2", cmd: "pytest -v tests/test_billing_rules.py", output: v41LongPytestLogFixture(true)},
		{id: "call_ci_tsc_3", cmd: "tsc --noEmit -p tsconfig.checkout.json", output: v41LongTscBuildLogFixture(true)},
		{id: "call_ci_go_4", cmd: "go test -v ./internal/settlement/...", output: v41LongGoTestLogFixture(false)},
		{id: "call_ci_py_5", cmd: "pytest -v tests/test_webhook_retry.py", output: v41LongPytestLogFixture(false)},
		{id: "call_ci_tsc_6", cmd: "tsc --noEmit -p tsconfig.gateway.json", output: v41LongTscBuildLogFixture(false)},
	}
	ciTurns := make([]any, 0, len(ciSteps))
	for turnIdx := 1; turnIdx <= len(ciSteps); turnIdx++ {
		msgs := []any{
			Record{"role": "system", "content": "You are a CI triage agent diagnosing Go, pytest, and TypeScript build logs."},
		}
		for j := 0; j < turnIdx; j++ {
			st := ciSteps[j]
			argJSON, _ := json.Marshal(Record{"command": st.cmd})
			msgs = append(msgs,
				Record{
					"role": "assistant",
					"tool_calls": []any{
						Record{
							"id":   st.id,
							"type": "function",
							"function": Record{
								"name":      "bash",
								"arguments": string(argJSON),
							},
						},
					},
				},
				Record{"role": "tool", "tool_call_id": st.id, "content": st.output},
			)
		}
		msgs = append(msgs, Record{"role": "user", "content": fmt.Sprintf("Triage CI step %d and preserve all failure diagnostics.", turnIdx)})
		ciTurns = append(ciTurns, Record{
			"turn":                       turnIdx,
			"expect_cache_prefix_stable": false,
			"payload": Record{
				"model":    "gpt-4o",
				"messages": msgs,
			},
		})
	}

	// Session 3: tree-find-git-diff-cycle (OpenAI Responses with prompt_cache_key, aggressive distill, 6 turns)
	type shellStep struct {
		id     string
		argv   []string
		output string
	}
	treeDiffSteps := []shellStep{
		{id: "call_tf_tree_1", argv: []string{"tree", "services/"}, output: v41TreeListingFixture()},
		{id: "call_tf_diff_1", argv: []string{"git", "diff", "services/gateway/router.go"}, output: v41GitDiffEvolvingFixture(1)},
		{id: "call_tf_find_1", argv: []string{"find", "services/", "-maxdepth", "3"}, output: v41FindListingFixture()},
		{id: "call_tf_diff_2", argv: []string{"git", "diff", "services/gateway/router.go"}, output: v41GitDiffEvolvingFixture(2)},
		{id: "call_tf_tree_2", argv: []string{"tree", "services/"}, output: v41TreeListingFixture()},
		{id: "call_tf_diff_3", argv: []string{"git", "diff", "services/gateway/router.go"}, output: v41GitDiffEvolvingFixture(3)},
	}
	const (
		respInstructions  = "You are Codex CLI reviewing directory structure and evolving git diffs across gateway and ledger services."
		v41OpaqueEncrypt  = "gAAAAABv41TreeFindGitDiffEncryptedReasoningOpaque=="
	)
	respTools := []any{
		Record{
			"type":   "function",
			"name":   "repo_check",
			"strict": true,
			"parameters": Record{
				"type":                 "object",
				"properties":           Record{},
				"required":             []any{},
				"additionalProperties": false,
			},
		},
	}
	treeDiffTurns := make([]any, 0, len(treeDiffSteps))
	for turnIdx := 1; turnIdx <= len(treeDiffSteps); turnIdx++ {
		input := make([]any, 0, turnIdx*3+1)
		for j := 0; j < turnIdx; j++ {
			st := treeDiffSteps[j]
			cmdAny := make([]any, len(st.argv))
			for k, a := range st.argv {
				cmdAny[k] = a
			}
			input = append(input,
				Record{
					"type":              "reasoning",
					"id":                fmt.Sprintf("rs_v41_%d", j+1),
					"encrypted_content": v41OpaqueEncrypt,
				},
				Record{
					"type":    "local_shell_call",
					"call_id": st.id,
					"action":  Record{"type": "exec", "command": cmdAny},
				},
				Record{
					"type":    "local_shell_call_output",
					"call_id": st.id,
					"output":  st.output,
				},
			)
		}
		input = append(input, Record{"type": "message", "role": "user", "content": fmt.Sprintf("Inspect directory and diff state at turn %d.", turnIdx)})
		treeDiffTurns = append(treeDiffTurns, Record{
			"turn":                       turnIdx,
			"expect_cache_prefix_stable": false,
			"payload": Record{
				"model":        "gpt-5",
				"instructions": respInstructions,
				"tools":        respTools,
				"input":        input,
			},
		})
	}

	sessions := []Record{
		{
			"schema_version":      1,
			"id":                  javaCppSqlYamlID,
			"protocol":            "anthropic",
			"tool_result_distill": "epoch",
			"description":         "v4.1 polyglot Java, C++, SQL DDL+bulk inserts, and YAML multi-turn re-read cycle",
			"annotation_status":   AnnotationStatus,
			"turns":               polyTurns,
		},
		{
			"schema_version":      1,
			"id":                  longCILogID,
			"protocol":            "openai",
			"tool_result_distill": "aggressive",
			"description":         "v4.1 140-line go test, pytest, and tsc CI logs with mid-log FAIL/ERROR anchors",
			"annotation_status":   AnnotationStatus,
			"turns":               ciTurns,
		},
		{
			"schema_version":      1,
			"id":                  treeFindDiffID,
			"protocol":            "responses",
			"tool_result_distill": "aggressive",
			"description":         "v4.1 repeated tree/find directory listings and evolving git diff hunks",
			"annotation_status":   AnnotationStatus,
			"turns":               treeDiffTurns,
		},
	}

	sessionsPath := filepath.Join(root, "v41_uplift_sessions.jsonl")
	var sessBuf bytes.Buffer
	origTurnPayload := make(map[string]Record)
	for _, s := range sessions {
		sid := textValue(s["id"])
		for _, rt := range array(s["turns"]) {
			tm := object(rt)
			tn, _ := integer(tm["turn"])
			origTurnPayload[fmt.Sprintf("%s\x00%d", sid, tn)] = object(tm["payload"])
		}
		line, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		sessBuf.Write(line)
		sessBuf.WriteByte('\n')
	}
	if err := os.WriteFile(sessionsPath, sessBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	// -------------------------------------------------------------------------
	// 2. Replay all 3 sessions against --mock-upstream and log v41_session_metrics
	// -------------------------------------------------------------------------
	mockOutPath := filepath.Join(root, "v41-mock-replay.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--sessions", sessionsPath,
		"--endpoint", endpoint,
		"--max-requests", "30",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", mockOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("v4.1 3-session --mock-upstream replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode v4.1 replay summary: %v\n%s", err, stdout.String())
	}
	t.Logf("v41_uplift_summary: %s", strings.TrimSpace(stdout.String()))

	if v, _ := integer(summary["error_turns"]); v != 0 {
		t.Fatalf("expected 0 error_turns, got %v", summary["error_turns"])
	}
	if v, _ := integer(summary["sessions"]); v != 3 {
		t.Fatalf("expected 3 sessions, got %v", summary["sessions"])
	}
	if v, _ := integer(summary["total_turns"]); v != 20 {
		t.Fatalf("expected 20 executed turns across 3 v4.1 sessions, got %v", summary["total_turns"])
	}
	if v, _ := integer(summary["cache_prefix_violations"]); v != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got %v", summary["cache_prefix_violations"])
	}
	if v, _ := integer(summary["cache_prefix_checks"]); v != 8 {
		t.Fatalf("expected 8 cache_prefix_checks on %s, got %v", javaCppSqlYamlID, summary["cache_prefix_checks"])
	}
	if v, _ := integer(summary["total_saved_tokens"]); v <= 0 {
		t.Fatalf("expected positive total_saved_tokens, got %v", summary["total_saved_tokens"])
	}
	if lat := object(summary["compile_latency_ms"]); lat != nil {
		if p95, ok := reportNumber(lat["p95_ms"]); !ok || p95 >= 200 {
			t.Fatalf("expected overall compile p95_ms < 200, got %v", lat["p95_ms"])
		}
	} else {
		t.Fatalf("missing compile_latency_ms in summary")
	}

	rawMockLog, err := os.ReadFile(mockOutPath)
	if err != nil {
		t.Fatal(err)
	}
	sessionSaved := map[string]int64{}
	sessionOrig := map[string]int64{}
	sessionRawBytes := map[string]int64{}
	sessionFwdBytes := map[string]int64{}
	sessionViolations := map[string]int64{}
	sessionCompileMS := map[string][]float64{}

	for _, line := range bytes.Split(bytes.TrimSpace(rawMockLog), []byte("\n")) {
		rec, decErr := DecodeRecord(line)
		if decErr != nil {
			t.Fatal(decErr)
		}
		if textValue(rec["record_type"]) != "observation" {
			continue
		}
		sid := textValue(rec["session_id"])
		saved, _ := integer(rec["header_saved_tokens"])
		orig, _ := integer(rec["header_orig_tokens"])
		rawB, _ := integer(rec["raw_bytes"])
		fwdB, _ := integer(rec["forwarded_bytes"])
		if saved < 0 {
			t.Fatalf("%s turn %v reported negative saved tokens: %d", sid, rec["turn"], saved)
		}
		if fwdB > rawB {
			t.Fatalf("%s turn %v expanded payload bytes: raw=%d forwarded=%d", sid, rec["turn"], rawB, fwdB)
		}
		if checked, _ := rec["cache_prefix_checked"].(bool); checked {
			if okPrefix, _ := rec["cache_prefix_ok"].(bool); !okPrefix {
				sessionViolations[sid]++
			}
		}
		if ms, ok := reportNumber(rec["compile_ms"]); ok && ms >= 0 {
			sessionCompileMS[sid] = append(sessionCompileMS[sid], ms)
		}
		sessionSaved[sid] += saved
		sessionOrig[sid] += orig
		sessionRawBytes[sid] += rawB
		sessionFwdBytes[sid] += fwdB
	}

	for _, sid := range []string{javaCppSqlYamlID, longCILogID, treeFindDiffID} {
		byteSavedPct := 0.0
		if sessionRawBytes[sid] > 0 {
			byteSavedPct = float64(sessionRawBytes[sid]-sessionFwdBytes[sid]) / float64(sessionRawBytes[sid]) * 100
		}
		latStats := computeLatencyStats(sessionCompileMS[sid])
		p95MS, _ := reportNumber(latStats["p95_ms"])
		t.Logf("v41_session_metrics sid=%s saved_tok=%d orig_tok=%d raw_bytes=%d fwd_bytes=%d byte_saved_pct=%.2f%% cache_prefix_violations=%d p95_ms=%.1f",
			sid, sessionSaved[sid], sessionOrig[sid], sessionRawBytes[sid], sessionFwdBytes[sid], byteSavedPct, sessionViolations[sid], p95MS)
		if sessionViolations[sid] != 0 {
			t.Fatalf("%s had %d cache_prefix_violations", sid, sessionViolations[sid])
		}
		if p95MS >= 200 {
			t.Fatalf("%s compile p95_ms=%.1f; want < 200", sid, p95MS)
		}
		if sessionSaved[sid] <= 0 || sessionFwdBytes[sid] >= sessionRawBytes[sid] {
			t.Fatalf("%s expected positive savings: saved_tok=%d raw_bytes=%d fwd_bytes=%d",
				sid, sessionSaved[sid], sessionRawBytes[sid], sessionFwdBytes[sid])
		}
	}

	// -------------------------------------------------------------------------
	// 3. Capture forwarded upstream payloads to assert strict fidelity invariants
	// -------------------------------------------------------------------------
	var (
		capMu       sync.Mutex
		capPayloads = make(map[string][]byte)
	)
	captureSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
		sid := r.Header.Get("X-Replay-Session")
		turn := r.Header.Get("X-Replay-Turn")
		capMu.Lock()
		if sid != "" && turn != "" {
			capPayloads[sid+"\x00"+turn] = raw
		}
		capMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = io.WriteString(w, `{"id":"msg_v41_cap","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":8}}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_, _ = io.WriteString(w, `{"id":"resp_v41_cap","object":"response","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":80,"output_tokens":8}}`)
		default:
			_, _ = io.WriteString(w, `{"id":"chat_v41_cap","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":80,"completion_tokens":8}}`)
		}
	}))
	defer captureSrv.Close()

	capOutPath := filepath.Join(root, "v41-capture-replay.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"proxy-replay", "--live",
		"--sessions", sessionsPath,
		"--upstream", captureSrv.URL,
		"--endpoint", endpoint,
		"--max-requests", "30",
		"--output", capOutPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("v4.1 capture replay failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	getCaptured := func(sid string, turn int) ([]byte, Record) {
		t.Helper()
		key := fmt.Sprintf("%s\x00%d", sid, turn)
		capMu.Lock()
		raw, ok := capPayloads[key]
		capMu.Unlock()
		if !ok {
			t.Fatalf("missing captured upstream payload for %s turn %d", sid, turn)
		}
		doc, decErr := DecodeRecord(raw)
		if decErr != nil {
			t.Fatalf("decode captured %s turn %d: %v", sid, turn, decErr)
		}
		return raw, doc
	}
	assertCanonicalEqual := func(label string, got, want any) {
		t.Helper()
		gh, _ := canonicalSHA256(got)
		wh, _ := canonicalSHA256(want)
		if gh == "" || gh != wh {
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(want)
			t.Fatalf("%s mismatch:\ngot =%s\nwant=%s", label, gb, wb)
		}
	}

	// --- A. java-cpp-sql-yaml-reread-cycle invariants ---
	{
		for turn := 1; turn <= 8; turn++ {
			_, gotDoc := getCaptured(javaCppSqlYamlID, turn)
			origDoc := origTurnPayload[fmt.Sprintf("%s\x00%d", javaCppSqlYamlID, turn)]
			assertCanonicalEqual(fmt.Sprintf("%s T%d system prefix", javaCppSqlYamlID, turn), gotDoc["system"], origDoc["system"])
		}
		_, gotT8 := getCaptured(javaCppSqlYamlID, 8)
		origT8 := origTurnPayload[javaCppSqlYamlID+"\x008"]
		findAnthToolResult := func(doc Record, callID string) string {
			for _, m := range array(doc["messages"]) {
				for _, p := range array(object(m)["content"]) {
					pm := object(p)
					if textValue(pm["type"]) == "tool_result" && textValue(pm["tool_use_id"]) == callID {
						return textValue(pm["content"])
					}
				}
			}
			return ""
		}

		// Epoch 1 distilled polyglot files must preserve leading header comments, key symbols/schemas, and error markers verbatim.
		polyChecks := []struct {
			callID   string
			mustKeep []string
		}{
			{
				callID: "toolu_v41_java_1",
				mustKeep: []string{
					"// Copyright 2026 Acme Payments Corp - PaymentLedgerService",
					"public class PaymentLedgerService implements LedgerGateway",
					"ERR_LEDGER_LOCK_TIMEOUT",
				},
			},
			{
				callID: "toolu_v41_cpp_hdr_2",
				mustKeep: []string{
					"// OrderBook Matching Engine Header - C++20 lock-free core",
					"namespace acme::matching",
					"class OrderBookEngine",
					"ERR_ORDER_BOOK_OVERFLOW",
				},
			},
			{
				callID: "toolu_v41_sql_3",
				mustKeep: []string{
					"-- Migration 20260401: Core Ledger DDL and Bulk Seed Fixtures",
					"CREATE TABLE ledger_entries",
					"CREATE INDEX idx_ledger_idempotency",
					"chk_positive_amount",
				},
			},
			{
				callID: "toolu_v41_yaml_4",
				mustKeep: []string{
					"# Production Gateway Deployment Manifest - v4.1",
					"apiVersion: apps/v1",
					"name: payment-gateway-api",
					"FAIL_CLOSED_UPSTREAM_503",
				},
			},
		}
		for _, chk := range polyChecks {
			got := findAnthToolResult(gotT8, chk.callID)
			for _, anchor := range chk.mustKeep {
				if !strings.Contains(got, anchor) {
					t.Fatalf("%s T8 %s dropped critical anchor %q:\n%s", javaCppSqlYamlID, chk.callID, anchor, got)
				}
			}
		}
		// Most recent read (toolu_v41_yaml_8) stays verbatim.
		if got, orig := findAnthToolResult(gotT8, "toolu_v41_yaml_8"), findAnthToolResult(origT8, "toolu_v41_yaml_8"); got != orig {
			t.Fatalf("%s T8 most recent read toolu_v41_yaml_8 was mutated", javaCppSqlYamlID)
		}
	}

	// --- B. long-ci-build-test-log-cycle invariants ---
	{
		_, ciT6 := getCaptured(longCILogID, 6)
		origT6 := origTurnPayload[longCILogID+"\x006"]
		findOpenAITool := func(doc Record, callID string) string {
			for _, m := range array(doc["messages"]) {
				mm := object(m)
				if textValue(mm["role"]) == "tool" && textValue(mm["tool_call_id"]) == callID {
					return textValue(mm["content"])
				}
			}
			return ""
		}

		ciChecks := []struct {
			callID   string
			mustKeep []string
		}{
			{
				callID: "call_ci_go_1",
				mustKeep: []string{
					"--- FAIL: TestSettlementFencingTokenConflict",
					"ledger_test.go:214: expected HTTP 412 Precondition Failed, got 200 OK",
					"ledger_test.go:219: stale fencing_epoch=41 accepted after leader epoch=42",
					"FAIL\tgithub.com/acme/payments/internal/ledger",
				},
			},
			{
				callID: "call_ci_py_2",
				mustKeep: []string{
					"tests/test_billing_rules.py::test_currency_rounding_edge FAILED",
					"tests/test_billing_rules.py:187: in test_currency_rounding_edge",
					"E   AssertionError: assert 104 == 105",
				},
			},
			{
				callID: "call_ci_tsc_3",
				mustKeep: []string{
					"src/checkout/idempotency.ts(94,19): error TS2345",
					"src/checkout/reconcile.ts(152,7): error TS2322",
					"Found 2 errors in 2 files.",
				},
			},
		}
		for _, chk := range ciChecks {
			got := findOpenAITool(ciT6, chk.callID)
			orig := findOpenAITool(origT6, chk.callID)
			if len(got) >= len(orig) {
				t.Fatalf("%s T6 %s was not compressed: orig=%d fwd=%d", longCILogID, chk.callID, len(orig), len(got))
			}
			for _, anchor := range chk.mustKeep {
				if !strings.Contains(got, anchor) {
					t.Fatalf("%s T6 %s dropped critical failure anchor %q:\n%s", longCILogID, chk.callID, anchor, got)
				}
			}
		}
		// Most recent log (call_ci_tsc_6) remains verbatim.
		if got, orig := findOpenAITool(ciT6, "call_ci_tsc_6"), findOpenAITool(origT6, "call_ci_tsc_6"); got != orig {
			t.Fatalf("%s T6 most recent log call_ci_tsc_6 was mutated", longCILogID)
		}
	}

	// --- C. tree-find-git-diff-cycle invariants ---
	{
		tdT6Raw, tdT6 := getCaptured(treeFindDiffID, 6)
		origT6 := origTurnPayload[treeFindDiffID+"\x006"]
		if gotEnc := strings.Count(string(tdT6Raw), v41OpaqueEncrypt); gotEnc != 6 {
			t.Fatalf("%s T6 reasoning.encrypted_content count=%d; want 6", treeFindDiffID, gotEnc)
		}
		repoParams := object(object(array(tdT6["tools"])[0])["parameters"])
		if reqs, ok := repoParams["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("%s T6 strict:true tool lost required:[]: %#v", treeFindDiffID, repoParams)
		}
		findRespOutput := func(doc Record, callID string) string {
			for _, item := range array(doc["input"]) {
				im := object(item)
				if textValue(im["call_id"]) == callID && strings.HasSuffix(textValue(im["type"]), "_output") {
					return textValue(im["output"])
				}
			}
			return ""
		}

		// Latest git diff (call_tf_diff_3) stays verbatim with all changed hunks.
		gotLatestDiff := findRespOutput(tdT6, "call_tf_diff_3")
		origLatestDiff := findRespOutput(origT6, "call_tf_diff_3")
		if gotLatestDiff != origLatestDiff {
			t.Fatalf("%s T6 latest git diff call_tf_diff_3 was mutated", treeFindDiffID)
		}
		for _, anchor := range []string{
			"diff --git a/services/gateway/router.go b/services/gateway/router.go",
			"const maxFailoverHops = 5",
			"verifyFencingEpoch(ctx, epoch+3)",
			"diff --git a/services/ledger/fencing.go b/services/ledger/fencing.go",
		} {
			if !strings.Contains(gotLatestDiff, anchor) {
				t.Fatalf("%s T6 latest git diff lost anchor %q", treeFindDiffID, anchor)
			}
		}

		// Earlier tree/find and git diff turns compressed cleanly while retaining path/hunk anchors.
		gotTree1 := findRespOutput(tdT6, "call_tf_tree_1")
		origTree1 := findRespOutput(origT6, "call_tf_tree_1")
		if len(gotTree1) >= len(origTree1) {
			t.Fatalf("%s T6 expected call_tf_tree_1 to compress: orig=%d fwd=%d", treeFindDiffID, len(origTree1), len(gotTree1))
		}
		if !strings.Contains(gotTree1, "router.go") && !strings.Contains(gotTree1, "call_tf_tree_2") {
			t.Fatalf("%s T6 call_tf_tree_1 dropped both router.go anchor and call_tf_tree_2 backref:\n%s", treeFindDiffID, gotTree1)
		}
		gotTree2 := findRespOutput(tdT6, "call_tf_tree_2")
		for _, anchor := range []string{"router.go", "fencing.go"} {
			if !strings.Contains(gotTree2, anchor) {
				t.Fatalf("%s T6 call_tf_tree_2 dropped anchor %q:\n%s", treeFindDiffID, anchor, gotTree2)
			}
		}
		gotFind1 := findRespOutput(tdT6, "call_tf_find_1")
		origFind1 := findRespOutput(origT6, "call_tf_find_1")
		if len(gotFind1) >= len(origFind1) {
			t.Fatalf("%s T6 expected call_tf_find_1 to compress: orig=%d fwd=%d", treeFindDiffID, len(origFind1), len(gotFind1))
		}
		for _, anchor := range []string{"services/gateway/router.go", "services/ledger/fencing.go"} {
			if !strings.Contains(gotFind1, anchor) {
				t.Fatalf("%s T6 call_tf_find_1 dropped anchor %q:\n%s", treeFindDiffID, anchor, gotFind1)
			}
		}
		gotDiff1 := findRespOutput(tdT6, "call_tf_diff_1")
		origDiff1 := findRespOutput(origT6, "call_tf_diff_1")
		if len(gotDiff1) >= len(origDiff1) {
			t.Fatalf("%s T6 expected call_tf_diff_1 to compress: orig=%d fwd=%d", treeFindDiffID, len(origDiff1), len(gotDiff1))
		}
		if !strings.Contains(gotDiff1, "services/gateway/router.go") {
			t.Fatalf("%s T6 call_tf_diff_1 dropped file path anchor:\n%s", treeFindDiffID, gotDiff1)
		}
	}
}
