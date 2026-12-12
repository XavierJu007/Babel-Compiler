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

	// 1) Replay against built-in --mock-upstream: verify cache prefix stability, zero errors,
	//    adopted turns, and positive /healthz tool_result_distilled_total & tool_result_compacted_total.
	outPath := filepath.Join(root, "wave16-replay.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--sessions", sessionsPath,
		"--endpoint", endpoint,
		"--max-requests", "20",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("wave16 proxy-replay against real binary failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode wave16 summary: %v\n%s", err, stdout.String())
	}
	t.Logf("wave16_real_binary_summary: %s", strings.TrimSpace(stdout.String()))

	if errTurns, _ := integer(summary["error_turns"]); errTurns != 0 {
		t.Fatalf("expected 0 error_turns, got %v", summary["error_turns"])
	}
	if totalTurns, _ := integer(summary["total_turns"]); totalTurns != 11 {
		t.Fatalf("expected 11 executed turns, got %v", summary["total_turns"])
	}
	if violations, _ := integer(summary["cache_prefix_violations"]); violations != 0 {
		t.Fatalf("expected 0 cache_prefix_violations, got %v", summary["cache_prefix_violations"])
	}
	if checks, _ := integer(summary["cache_prefix_checks"]); checks != 9 {
		t.Fatalf("expected 9 cache_prefix_checks (5 anth + 2 resp + 2 gem), got %v", summary["cache_prefix_checks"])
	}
	if adopted, _ := integer(summary["adopted_turns"]); adopted < 4 {
		t.Fatalf("expected >=4 adopted_turns across Wave 16 coding-agent + cached sessions, got %v", summary["adopted_turns"])
	}
	if savedTok, _ := integer(summary["total_saved_tokens"]); savedTok <= 0 {
		t.Fatalf("expected positive total_saved_tokens, got %v", summary["total_saved_tokens"])
	}
	delta := object(summary["proxy_healthz_delta"])
	if delta == nil {
		t.Fatalf("missing proxy_healthz_delta")
	}
	if distilled, _ := integer(delta["tool_result_distilled_total"]); distilled <= 0 {
		t.Fatalf("expected positive tool_result_distilled_total, got %v", delta["tool_result_distilled_total"])
	}
	if compacted, _ := integer(delta["tool_result_compacted_total"]); compacted <= 0 {
		t.Fatalf("expected positive tool_result_compacted_total, got %v", delta["tool_result_compacted_total"])
	}

	rawLog, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	var anthT5Adopted, oaT2Adopted bool
	anthPreEpochPassthrough := make(map[int64]bool, 3)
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
	}
	if len(anthPreEpochPassthrough) != 3 || !anthT5Adopted || !oaT2Adopted {
		t.Fatalf("expected Anthropic turns 2-4 passthrough and turn 5 + OpenAI turn 2 adopted cleanly: preEpoch=%v anthT5=%v oaT2=%v", anthPreEpochPassthrough, anthT5Adopted, oaT2Adopted)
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
