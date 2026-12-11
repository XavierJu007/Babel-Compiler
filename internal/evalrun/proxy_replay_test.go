package evalrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if sessions, ok := integer(summary["sessions"]); !ok || sessions != 7 {
		t.Fatalf("expected 7 sessions, got %v", summary["sessions"])
	}
	if turns, ok := integer(summary["total_turns"]); !ok || turns != 45 {
		t.Fatalf("expected 45 turns, got %v", summary["total_turns"])
	}
	protos := object(summary["protocols"])
	for proto, want := range map[string]int64{"openai": 3, "responses": 2, "anthropic": 1, "gemini": 1} {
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
