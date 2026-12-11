package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalHTTPGuardPreservesNoBodyForGetPassthrough(t *testing.T) {
	var isNoBody atomic.Bool
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isNoBody.Store(r.Body == nil || r.Body == http.NoBody)
		w.WriteHeader(http.StatusOK)
	})
	guard := &localHTTPGuard{next: inner, host: "127.0.0.1", port: "8080"}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/v1/models", http.NoBody)
	w := httptest.NewRecorder()
	guard.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !isNoBody.Load() {
		t.Fatalf("expected GET /v1/models to keep http.NoBody unwrapped (status=%d isNoBody=%v)", w.Code, isNoBody.Load())
	}

	// Verify streamPassthroughBodyWithStatus normalizes wrapped empty GET bodies to nil
	// so HTTP/2 never emits END_STREAM=false (ContentLength=-1) on GET /v1/models.
	wrappedEmpty := http.MaxBytesReader(httptest.NewRecorder(), http.NoBody, 64<<20)
	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/v1/models", wrappedEmpty)
	getReq.ContentLength = 0
	if !isBodylessPassthroughRequest(getReq, wrappedEmpty, 0) {
		t.Fatalf("expected empty GET passthrough request to be treated as bodyless")
	}

	postReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/embeddings", strings.NewReader(`{"input":"a"}`))
	if isBodylessPassthroughRequest(postReq, postReq.Body, postReq.ContentLength) {
		t.Fatalf("expected POST with body not to be treated as bodyless")
	}
}

func TestProxySSEClearsWriteDeadlineBeforeFinishRequest(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	t.Setenv("BABEL_PROXY_STREAM_WRITE_TIMEOUT", "120ms")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Pause longer than the downstream write timeout before closing the stream
		// (simulating a reasoning model finishing quietly before EOF).
		time.Sleep(240 * time.Millisecond)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fixture", Profiles: map[string]Profile{
		"fixture": {Name: "fixture", APIKey: "k", BaseURL: upstream.URL, UpstreamOpenAI: upstream.URL, Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	proxy := httptest.NewServer(newServerMux())
	defer proxy.Close()

	req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-6.2-sol","stream":true,"input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer consumer-key")

	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	data, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		t.Fatalf("expected clean SSE EOF after pause > write timeout, got readErr=%v body=%q", readErr, string(data))
	}
	if !strings.Contains(string(data), "response.created") {
		t.Fatalf("missing SSE payload: %q", string(data))
	}
}

func TestProxySSESetsIdentityAcceptEncoding(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var gotAcceptEncoding string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAcceptEncoding = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":42}}}\n\n"))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fixture", Profiles: map[string]Profile{
		"fixture": {Name: "fixture", APIKey: "k", BaseURL: upstream.URL, UpstreamOpenAI: upstream.URL, Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-6.2-sol","stream":true,"input":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer consumer-key")
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if gotAcceptEncoding != "identity" {
		t.Fatalf("expected SSE upstream Accept-Encoding=identity to avoid gzip buffering, got %q", gotAcceptEncoding)
	}
}

func TestProxyPassthroughAllows304NotModifiedAndRejectsRedirects(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"etag-v1"` {
			w.Header().Set("ETag", `"etag-v1"`)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.URL.Path == "/v1/redirect-me" {
			http.Redirect(w, r, "https://example.invalid/elsewhere", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fixture", Profiles: map[string]Profile{
		"fixture": {Name: "fixture", APIKey: "k", BaseURL: upstream.URL, UpstreamOpenAI: upstream.URL, Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 304 Not Modified must pass through cleanly.
	req304 := httptest.NewRequest(http.MethodGet, "/v1/models", http.NoBody)
	req304.Header.Set("Authorization", "Bearer consumer-key")
	req304.Header.Set("If-None-Match", `"etag-v1"`)
	rec304 := httptest.NewRecorder()
	mux.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified passthrough, got %d body=%s", rec304.Code, rec304.Body.String())
	}

	// 307 Redirect must still be rejected as 502.
	req307 := httptest.NewRequest(http.MethodGet, "/v1/redirect-me", http.NoBody)
	req307.Header.Set("Authorization", "Bearer consumer-key")
	rec307 := httptest.NewRecorder()
	mux.ServeHTTP(rec307, req307)
	if rec307.Code != http.StatusBadGateway {
		t.Fatalf("expected 307 redirect rejected with 502, got %d body=%s", rec307.Code, rec307.Body.String())
	}
}

func TestProxyRecordsPromptLogsForCacheProtectedAndShortRequests(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true
	proxyMinRunes = 150

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":117317,\"input_tokens_details\":{\"cached_tokens\":100000}}}}\n\n"))
		case "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_1","usage":{"input_tokens":50,"cache_read_input_tokens":400}}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl_1","usage":{"prompt_tokens":25}}`))
		}
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fixture", Profiles: map[string]Profile{
		"fixture": {
			Name:              "fixture",
			APIKey:            "k",
			BaseURL:           upstream.URL,
			UpstreamOpenAI:    upstream.URL,
			UpstreamAnthropic: upstream.URL,
			Model:             "m",
		},
	}}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. Codex-style /v1/responses with prompt_cache_key + instructions + developer + short user prompt.
	codexPayload := map[string]any{
		"model":            "gpt-6.2-sol",
		"stream":           true,
		"prompt_cache_key": "session-uuid-123",
		"instructions":     "You are Codex, an engineering assistant.",
		"input": []any{
			map[string]any{
				"type":    "message",
				"role":    "developer",
				"content": []any{map[string]any{"type": "input_text", "text": "Workspace policy instructions."}},
			},
			map[string]any{
				"type":    "message",
				"role":    "user",
				"content": []any{map[string]any{"type": "input_text", "text": "查一下为什么上游报错"}},
			},
		},
	}
	codexRaw, _ := json.Marshal(codexPayload)
	req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(codexRaw))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer consumer-key")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("responses proxy failed: %d %s", rec1.Code, rec1.Body.String())
	}

	logsMutex.RLock()
	if len(proxyLogs) != 1 {
		logsMutex.RUnlock()
		t.Fatalf("expected 1 prompt log for cache-protected /v1/responses, got %d", len(proxyLogs))
	}
	log1 := proxyLogs[0]
	logsMutex.RUnlock()

	if log1.Decision != "kept_original" || log1.Strategy != "cache_protected" {
		t.Fatalf("unexpected cache-protected log metadata: decision=%q strategy=%q reason=%q", log1.Decision, log1.Strategy, log1.Reason)
	}
	if !strings.Contains(log1.Original, "You are Codex") || !strings.Contains(log1.Original, "查一下为什么上游报错") {
		t.Fatalf("expected snapshot to include instructions and user prompt, got %q", log1.Original)
	}
	if log1.Compiled != log1.Original {
		t.Fatalf("passthrough log should have Compiled == Original")
	}
	if log1.RealPromptTokens != 117317 || log1.UpstreamCachedTokens != 100000 {
		t.Fatalf("expected upstream SSE usage attached to fallback log, got prompt=%d cached=%d", log1.RealPromptTokens, log1.UpstreamCachedTokens)
	}

	// 2. Short chat prompt (< MinRunes) still records original vs forwarded prompt.
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hello world"}]}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer consumer-key")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("chat proxy failed: %d %s", rec2.Code, rec2.Body.String())
	}
	logsMutex.RLock()
	log2 := proxyLogs[0]
	logsMutex.RUnlock()
	if log2.Decision != "kept_original" || log2.Strategy != "short_prompt" || log2.Original != "hello world" || log2.Compiled != "hello world" {
		t.Fatalf("unexpected short prompt log: %+v", log2)
	}

	// 3. Anthropic top-level cache_control still records prompt snapshot.
	req3 := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude","cache_control":{"type":"ephemeral"},"system":"Claude system prompt","messages":[{"role":"user","content":"fix bug"}]}`))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("x-api-key", "sk-ant-consumer")
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("anthropic proxy failed: %d %s", rec3.Code, rec3.Body.String())
	}
	logsMutex.RLock()
	log3 := proxyLogs[0]
	logsMutex.RUnlock()
	if log3.Protocol != "anthropic" || log3.Strategy != "cache_protected" || !strings.Contains(log3.Original, "Claude system prompt") || !strings.Contains(log3.Original, "fix bug") {
		t.Fatalf("unexpected anthropic cache-protected log: %+v", log3)
	}

	// 4. Oversized multi-turn prompt snapshot keeps both head instructions and latest user turn.
	var bigInput []any
	for i := 0; i < 40; i++ {
		bigInput = append(bigInput, map[string]any{
			"type":    "message",
			"role":    "user",
			"content": strings.Repeat("历史上下文内容", 400),
		})
	}
	bigInput = append(bigInput, map[string]any{
		"type":    "message",
		"role":    "user",
		"content": "LATEST_USER_PROMPT_MARKER",
	})
	_, bigSnap := extractProxyPromptSnapshot("openai", map[string]any{
		"instructions": "HEAD_INSTRUCTIONS_MARKER",
		"input":        bigInput,
	})
	if !strings.Contains(bigSnap, "HEAD_INSTRUCTIONS_MARKER") || !strings.Contains(bigSnap, "LATEST_USER_PROMPT_MARKER") {
		t.Fatalf("oversized prompt snapshot dropped head or tail marker (len=%d)", len(bigSnap))
	}
	if len(bigSnap) > maxProxyLogTextBytes+256 {
		t.Fatalf("oversized prompt snapshot exceeded bound: %d", len(bigSnap))
	}
}

func TestCircuitBreakerCanAdmitAndRedactedLastError(t *testing.T) {
	cb := newCircuitBreaker(2, 50*time.Millisecond)
	if !cb.CanAdmit() {
		t.Fatalf("expected fresh breaker to admit requests")
	}
	cb.RecordFailureWithReason("upstream error Bearer sk-secret-1234567890abcdef timeout")
	if !cb.CanAdmit() {
		t.Fatalf("expected breaker below threshold to still admit")
	}
	cb.RecordFailureWithReason("context deadline exceeded http://127.0.0.1:3425/v1?key=topsecret123")
	if cb.CanAdmit() {
		t.Fatalf("expected OPEN breaker not to admit")
	}
	st := cb.Status()
	lastErr, _ := st["last_error"].(string)
	if lastErr == "" || strings.Contains(lastErr, "topsecret123") {
		t.Fatalf("expected redacted last_error in breaker status, got %q", lastErr)
	}

	time.Sleep(60 * time.Millisecond)
	if !cb.CanAdmit() {
		t.Fatalf("expected HALF-OPEN idle breaker to admit one probe")
	}
	allowed, probeID := cb.Acquire()
	if !allowed || probeID == 0 {
		t.Fatalf("expected Acquire to grant half-open probe, got allowed=%v probeID=%d", allowed, probeID)
	}
	if cb.CanAdmit() {
		t.Fatalf("expected HALF-OPEN busy breaker not to admit concurrent callers")
	}
	cb.RecordSuccess()
	st = cb.Status()
	if _, hasErr := st["last_error"]; hasErr {
		t.Fatalf("expected RecordSuccess to clear last_error, got %+v", st)
	}
}

func TestAdaptiveConcurrencyAIMDPriorityQueueAndChunkSingleflight(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// 1. AIMD limiter scales up on healthy completions, shrinks on 429/timeout,
	// and never caps high-concurrency backends down to a static 2.
	configureProxySpeedDefaults()
	if proxyWarmupWorkers < defaultProxyMaxConcurrency {
		t.Fatalf("expected high-concurrency warmup pool >= %d, got %d", defaultProxyMaxConcurrency, proxyWarmupWorkers)
	}
	lim := newAdaptiveConcurrencyLimiter(1, 4, 16)
	for i := 0; i < 8; i++ {
		lim.RecordSuccess(200 * time.Millisecond)
	}
	if lim.Limit() != 8 {
		t.Fatalf("expected AIMD window to grow from 4 to 8 after 8 healthy calls, got %d", lim.Limit())
	}
	lim.RecordBackpressure(compilerErrRateLimit)
	if lim.Limit() != 4 {
		t.Fatalf("expected AIMD multiplicative decrease 8->4 on 429, got %d", lim.Limit())
	}
	if !lim.IsSaturated() {
		t.Fatalf("expected 429 pacing window to mark limiter temporarily saturated")
	}

	// 2. Priority queue pops system/developer > tool:* > user and sheds oldest
	// low-priority jobs when full so high-reuse prefixes are preserved.
	pq := newShadowWarmupPriorityQueue(2, 1024*1024)
	ok1, ev1 := pq.Enqueue(shadowWarmupJob{role: "user", cacheKey: "u1", reservedBytes: 100})
	ok2, ev2 := pq.Enqueue(shadowWarmupJob{role: "user", cacheKey: "u2", reservedBytes: 100})
	if !ok1 || !ok2 || len(ev1) != 0 || len(ev2) != 0 {
		t.Fatalf("expected initial low-priority enqueues to succeed cleanly")
	}
	ok3, ev3 := pq.Enqueue(shadowWarmupJob{role: "developer", cacheKey: "dev1", reservedBytes: 100})
	if !ok3 || len(ev3) != 1 || ev3[0].cacheKey != "u1" {
		t.Fatalf("expected high-priority developer job to shed oldest low-priority u1, got ok=%v evicted=%+v", ok3, ev3)
	}
	ok4, ev4 := pq.Enqueue(shadowWarmupJob{role: "tool:read", cacheKey: "t1", reservedBytes: 100})
	if !ok4 || len(ev4) != 1 || ev4[0].cacheKey != "u2" {
		t.Fatalf("expected medium-priority tool job to shed remaining low-priority u2, got ok=%v evicted=%+v", ok4, ev4)
	}
	first := pq.Pop()
	second := pq.Pop()
	if first.cacheKey != "dev1" || second.cacheKey != "t1" {
		t.Fatalf("expected strict priority pop order dev1 -> t1, got %q -> %q", first.cacheKey, second.cacheKey)
	}

	// 3. Chunk-level singleflight deduplicates identical overlapping chunk compiles.
	var chunkHits atomic.Int32
	chunkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunkHits.Add(1)
		time.Sleep(60 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"├规则: 合并校验"},"finish_reason":"stop"}]}`))
	}))
	defer chunkSrv.Close()

	dialect := getDialect(defaultDialectName)
	p := Profile{Name: "sf-prof", APIKey: "k", BaseURL: chunkSrv.URL, Model: "m"}
	chunks := []string{"同一章节文本内容，用于验证分块并发单飞去重逻辑。", "第二段内容"}
	var wg sync.WaitGroup
	var resA, resB string
	var errA, errB error
	wg.Add(2)
	go func() {
		defer wg.Done()
		resA, _, errA = generateChunk(context.Background(), p, dialect, chunks, 0, false, true, false, nil)
	}()
	go func() {
		defer wg.Done()
		resB, _, errB = generateChunk(context.Background(), p, dialect, chunks, 0, false, true, false, nil)
	}()
	wg.Wait()
	if errA != nil || errB != nil || resA != resB || resA == "" {
		t.Fatalf("chunk singleflight failed: errA=%v errB=%v resA=%q resB=%q", errA, errB, resA, resB)
	}
	if chunkHits.Load() != 1 {
		t.Fatalf("expected 1 upstream chunk call via singleflight, got %d", chunkHits.Load())
	}
}

func TestRateLimitDoesNotTripBreakerAndFallbackProfileHandlesFailoverAndCaching(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyValidationCacheTTL = 5 * time.Minute

	var primaryCalls atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
	}))
	defer primarySrv.Close()

	var fallbackCalls atomic.Int32
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fallbackCalls.Add(1)
		// Call 1 generates compact candidate; call 2 audits PASS.
		if n%2 == 1 {
			writeModelContent(w, "├约束: 遵循工程规范; 保留回滚审计")
		} else {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
		}
	}))
	defer fallbackSrv.Close()

	cfg := Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary": {
				Name:            "primary",
				APIKey:          "k1",
				BaseURL:         primarySrv.URL,
				Model:           "spark-qwen",
				FallbackProfile: "backup",
			},
			"backup": {
				Name:    "backup",
				APIKey:  "k2",
				BaseURL: fallbackSrv.URL,
				Model:   "deepseek-flash",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	text := strings.Repeat("请严格遵循工程规范并在每次变更时保留完整回滚与审计日志。", 8)
	dialect, err := composeDialect(defaultDialectName, nil, text)
	if err != nil {
		t.Fatal(err)
	}
	primaryProf := cfg.Profiles["primary"]
	key := makeCacheKey(dialect, primaryProf, text)

	// 1. Warmup hits primary 429 -> must NOT open primary breaker, AND must failover to backup!
	beforeFailover := proxyMetrics.compilerFailoverTotal.Load()
	shadowWarmupPending.Add(1)
	runShadowWarmup(shadowWarmupJob{
		protocol: "openai",
		role:     "developer",
		text:     text,
		profile:  primaryProf,
		cfg:      &cfg,
		dialect:  dialect,
		cacheKey: key,
	})
	if primaryCalls.Load() != 1 {
		t.Fatalf("expected 1 primary call before failover, got %d", primaryCalls.Load())
	}
	if compilerCB.Status()["state"] != "CLOSED" || compilerCB.Status()["failures"].(int) != 0 {
		t.Fatalf("expected HTTP 429 not to trip primary circuit breaker, got %+v", compilerCB.Status())
	}
	if fallbackCalls.Load() < 2 {
		t.Fatalf("expected fallback compiler to execute compile + audit, got %d calls", fallbackCalls.Load())
	}
	if proxyMetrics.compilerFailoverTotal.Load() <= beforeFailover {
		t.Fatalf("expected compilerFailoverTotal to increment on failover")
	}

	// 2. Subsequent proxy turn must hit fallback's warm cache immediately in memory with 0 extra LLM calls!
	beforeCalls := fallbackCalls.Load()
	compiled, logID, origTok, compTok := translateMessageBlockWithOptions(
		context.Background(), "openai", "developer", text, primaryProf, dialect, nil, nil, &cfg, false,
	)
	if logID == "" || compTok >= origTok || !strings.Contains(compiled, "保留回滚审计") {
		t.Fatalf("expected cache hit adoption from fallback-warmed cache, got logID=%q %d->%d compiled=%q", logID, origTok, compTok, compiled)
	}
	if fallbackCalls.Load() != beforeCalls {
		t.Fatalf("expected zero extra compiler calls on warm fallback cache hit")
	}

	// 3. Config API delete guard blocks deleting a profile referenced as fallback_profile.
	mux := newServerMux()
	delReq := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"delete","profile_name":"backup"}`))
	delReq.Header.Set("Content-Type", "application/json")
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusBadRequest || !strings.Contains(delRec.Body.String(), "备用编译方案") {
		t.Fatalf("expected delete guard for referenced fallback_profile, got %d %s", delRec.Code, delRec.Body.String())
	}
}

func TestFailSafeTimeoutsSpecialAddrsAndCompilerSelfLoop(t *testing.T) {
	if got := parseFailSafeTimeout("15min", 15*time.Minute); got != 15*time.Minute {
		t.Fatalf("expected typo 15min to fail-safe to 15m, got %v", got)
	}
	if got := parseFailSafeTimeout("15", 15*time.Minute); got != 15*time.Minute {
		t.Fatalf("expected unitless 15 to fail-safe to 15m, got %v", got)
	}
	if got := parseFailSafeTimeout("off", 15*time.Minute); got != 0 {
		t.Fatalf("expected explicit off to disable timeout, got %v", got)
	}
	if got := parseFailSafeTimeout("25s", 15*time.Minute); got != 25*time.Second {
		t.Fatalf("expected valid 25s duration, got %v", got)
	}
	if got := compilerHTTPTimeout(); got <= shadowWarmupTimeout {
		t.Fatalf("expected default compilerHTTPTimeout (%v) > shadowWarmupTimeout (%v)", got, shadowWarmupTimeout)
	}
	t.Setenv("BABEL_COMPILER_HTTP_TIMEOUT", "45s")
	if got := compilerHTTPTimeout(); got != 45*time.Second {
		t.Fatalf("expected env override 45s, got %v", got)
	}

	if !isBlockedOutboundAddr(netip.MustParseAddr("0.1.2.3")) {
		t.Fatalf("expected 0.0.0.0/8 address to be blocked")
	}
	if !isBlockedOutboundAddr(netip.MustParseAddr("255.255.255.255")) {
		t.Fatalf("expected 255.255.255.255 broadcast address to be blocked")
	}

	unreg := registerActiveServerListenAddr("127.0.0.1:19876")
	defer unreg()
	guardCtx := withActiveServerSelfLoopGuard(context.Background())
	if !matchesProxySelfListenAddr(guardCtx, netip.MustParseAddr("127.0.0.1"), "19876") {
		t.Fatalf("expected active server listen addr to catch compiler self-loop")
	}
	if matchesProxySelfListenAddr(context.Background(), netip.MustParseAddr("127.0.0.1"), "19876") {
		t.Fatalf("expected non-compiler local probe ctx (e.g. doctor/wrap /healthz) not to be blocked")
	}
	unreg()
	if matchesProxySelfListenAddr(guardCtx, netip.MustParseAddr("127.0.0.1"), "19876") {
		t.Fatalf("expected unregistered listen addr no longer matched")
	}
}

func TestAuditFormatErrorDoesNotTripBreakerOrShrinkAIMDAndCoolsDown(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyNegativeCacheTTL = 5 * time.Minute

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			writeModelContent(w, "├约束: 遵循工程规范")
			return
		}
		// Simulate unescaped quote inside audit JSON missing array.
		writeModelContent(w, `{"pass":false,"missing":["缺少"关键"约束"]}`)
	}))
	defer srv.Close()

	cfg := Config{
		ActiveProfile: "p",
		Profiles: map[string]Profile{
			"p": {Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "qwen4"},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	text := strings.Repeat("请严格遵循所有工程安全规范并在变更前保留完整回滚脚本。", 8)
	dialect, err := composeDialect(defaultDialectName, nil, text)
	if err != nil {
		t.Fatal(err)
	}
	beforeLimit := warmupLimiter.Limit()
	_, _, _, _ = translateMessageBlockWithOptions(context.Background(), "openai", "user", text, cfg.Profiles["p"], dialect, nil, nil, &cfg, false)

	if compilerCB.Status()["failures"].(int) != 0 || compilerCB.Status()["state"] != "CLOSED" {
		t.Fatalf("expected audit JSON format error not to count as breaker failure, got %+v", compilerCB.Status())
	}
	if warmupLimiter.Limit() < beforeLimit {
		t.Fatalf("expected audit JSON format error not to shrink AIMD window (%d -> %d)", beforeLimit, warmupLimiter.Limit())
	}

	// Second turn on identical text must hit audit_format_cooldown with 0 extra LLM calls.
	callsAfterFirst := calls.Load()
	_, _, _, _ = translateMessageBlockWithOptions(context.Background(), "openai", "user", text, cfg.Profiles["p"], dialect, nil, nil, &cfg, false)
	if calls.Load() != callsAfterFirst {
		t.Fatalf("expected audit format cooldown to prevent repeat calls (%d -> %d)", callsAfterFirst, calls.Load())
	}
}

func TestTrailingSlashRouteLANHeaderGuardAndUpstreamStatusLogging(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyMinRunes = 150

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "fail=1") || r.Header.Get("X-Test-Fail") == "1" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","usage":{"prompt_tokens":12}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fixture", Profiles: map[string]Profile{
		"fixture": {Name: "fixture", APIKey: "k", BaseURL: upstream.URL, UpstreamOpenAI: upstream.URL, Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	loopGuard := &localHTTPGuard{next: mux, host: "127.0.0.1", port: "8080"}

	// 1. Trailing slash /v1/chat/completions/ must enforce application/json (415) and route through structured proxy.
	badCT := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions/", strings.NewReader("not-json"))
	badCT.Header.Set("Content-Type", "text/plain")
	badCT.Header.Set("Authorization", "Bearer user-key")
	recBadCT := httptest.NewRecorder()
	loopGuard.ServeHTTP(recBadCT, badCT)
	if recBadCT.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for trailing-slash /v1/chat/completions/ with text/plain, got %d", recBadCT.Code)
	}

	okTrailing := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions/", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"short hello"}]}`))
	okTrailing.Header.Set("Content-Type", "application/json")
	okTrailing.Header.Set("Authorization", "Bearer user-key")
	recOK := httptest.NewRecorder()
	loopGuard.ServeHTTP(recOK, okTrailing)
	if recOK.Code != http.StatusOK || recOK.Header().Get("X-Babel-Status") == "" {
		t.Fatalf("expected trailing-slash /v1/chat/completions/ to run structured proxy, got status=%d hdr=%q", recOK.Code, recOK.Header().Get("X-Babel-Status"))
	}
	logsMutex.RLock()
	if len(proxyLogs) == 0 || proxyLogs[0].UpstreamStatus != http.StatusOK {
		logsMutex.RUnlock()
		t.Fatalf("expected upstream_status=200 recorded on proxy log, got %+v", proxyLogs)
	}
	logsMutex.RUnlock()

	// 2. Upstream 500 on short prompt must be rewritten to upstream_error with UpstreamStatus=500 and match filter=upstream_error.
	failReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"short fail"}]}`))
	failReq.Header.Set("Content-Type", "application/json")
	failReq.Header.Set("Authorization", "Bearer user-key")
	failReq.Header.Set("X-Test-Fail", "1")
	recFail := httptest.NewRecorder()
	loopGuard.ServeHTTP(recFail, failReq)
	if recFail.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 from failing upstream, got %d", recFail.Code)
	}
	items, _, _ := queryProxyLogs("upstream_error", "", 1, 20, true)
	if len(items) != 1 || items[0].Decision != "upstream_error" || items[0].UpstreamStatus != http.StatusInternalServerError {
		t.Fatalf("expected short-prompt upstream 500 visible in upstream_error filter with status=500, got %+v", items)
	}

	// 3. LAN mode rejects X-Upstream-BaseURL by default, allows only when BABEL_ALLOW_LAN_UPSTREAM_HEADER=1.
	lanGuard := &localHTTPGuard{next: mux, host: "0.0.0.0", port: "18080", wildcard: true, nonLoopback: true}
	lanReq := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:18080/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	lanReq.Header.Set("Content-Type", "application/json")
	lanReq.Header.Set("Authorization", "Bearer user-key")
	lanReq.Header.Set("X-Upstream-BaseURL", upstream.URL)
	recLAN := httptest.NewRecorder()
	lanGuard.ServeHTTP(recLAN, lanReq)
	if recLAN.Code != http.StatusBadRequest || !strings.Contains(recLAN.Body.String(), "BABEL_ALLOW_LAN_UPSTREAM_HEADER") {
		t.Fatalf("expected LAN mode to block X-Upstream-BaseURL by default, got %d %s", recLAN.Code, recLAN.Body.String())
	}

	t.Setenv("BABEL_ALLOW_LAN_UPSTREAM_HEADER", "1")
	lanReq2 := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:18080/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	lanReq2.Header.Set("Content-Type", "application/json")
	lanReq2.Header.Set("Authorization", "Bearer user-key")
	lanReq2.Header.Set("X-Upstream-BaseURL", upstream.URL)
	recLAN2 := httptest.NewRecorder()
	lanGuard.ServeHTTP(recLAN2, lanReq2)
	if recLAN2.Code != http.StatusOK {
		t.Fatalf("expected LAN mode with BABEL_ALLOW_LAN_UPSTREAM_HEADER=1 to succeed, got %d %s", recLAN2.Code, recLAN2.Body.String())
	}
}

func TestToolResultMemoCacheDeduplicatesRepeatedLogs(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	dialect := getDialect(defaultDialectName)
	p := Profile{Name: "fixture", TokenEncoding: "estimate"}
	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, "  INFO 2026-12-09 repeated diagnostic output line for tool result compaction check   ")
	}
	rawToolOut := strings.Join(lines, "\n")

	comp1, logID1, _, _, compacted1 := translateToolResultBlock(context.Background(), "openai", "tool_result", rawToolOut, p, dialect, nil, nil, false)
	if !compacted1 || logID1 == "" || len(comp1) >= len(rawToolOut) {
		t.Fatalf("expected first tool_result compaction to succeed and log (compacted=%v logID=%q len %d->%d)", compacted1, logID1, len(rawToolOut), len(comp1))
	}

	comp2, logID2, _, _, compacted2 := translateToolResultBlock(context.Background(), "openai", "tool_result", rawToolOut, p, dialect, nil, nil, false)
	if !compacted2 || comp2 != comp1 || logID2 != "" {
		t.Fatalf("expected second identical tool_result to reuse memoized output without duplicate log (compacted=%v logID=%q)", compacted2, logID2)
	}

	logsMutex.RLock()
	count := len(proxyLogs)
	logsMutex.RUnlock()
	if count != 1 {
		t.Fatalf("expected only 1 proxy log for repeated identical tool_result, got %d", count)
	}
}

func TestProxyLogStorageDedupMemoryBudgetAndPaginatedAPI(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	logsMutex.Lock()
	oldMaxBytes := proxyLogsMaxBytes
	proxyLogsMaxBytes = 40 * 1024 // 40 KiB tight test budget
	logsMutex.Unlock()
	t.Cleanup(func() {
		logsMutex.Lock()
		proxyLogsMaxBytes = oldMaxBytes
		logsMutex.Unlock()
	})

	// 1. Content-addressed deduplication: 30 identical 12 KiB passthrough logs must
	// share a single backing buffer (~12 KiB unique vs ~720 KiB logical).
	sharedPrompt := strings.Repeat("SYSTEM_PROMPT_REPEATED_BLOCK_", 420) // ~12 KiB
	for i := 0; i < 30; i++ {
		appendProxyLog(ProxyLog{
			ID:       "shared-" + string(rune('a'+(i%26))) + "-" + time.Now().Format("150405.000000"),
			Protocol: "openai",
			Role:     "developer",
			Decision: "kept_original",
			Reason:   "repeated system prompt",
			Original: sharedPrompt,
			Compiled: sharedPrompt,
		})
	}
	st := proxyLogStorageSnapshot()
	uniqueBytes := st["unique_bytes"].(int64)
	logicalBytes := st["logical_bytes"].(int64)
	dedupSaved := st["dedup_saved_bytes"].(int64)
	if uniqueBytes > int64(len(sharedPrompt))+256 {
		t.Fatalf("expected deduplicated unique_bytes ~%d, got %d (logical=%d)", len(sharedPrompt), uniqueBytes, logicalBytes)
	}
	if dedupSaved < logicalBytes/2 {
		t.Fatalf("expected substantial dedup savings, got logical=%d unique=%d saved=%d", logicalBytes, uniqueBytes, dedupSaved)
	}

	// 2. Hard byte budget: inserting 8 distinct 12 KiB logs (~96 KiB > 40 KiB)
	// must evict oldest exclusive full bodies while preserving newest entry & metadata.
	var newestID string
	for i := 0; i < 8; i++ {
		id := "uniq-" + string(rune('0'+i))
		newestID = id
		uniqueBody := id + "-" + strings.Repeat("UNIQUE_PAYLOAD_DATA_", 600) // ~12 KiB each
		appendProxyLog(ProxyLog{
			ID:       id,
			Protocol: "openai",
			Role:     "user",
			Decision: "adopted",
			Reason:   "compressed " + id,
			Original: uniqueBody,
			Compiled: "short-" + id,
		})
	}
	stAfter := proxyLogStorageSnapshot()
	if stAfter["unique_bytes"].(int64) > 40*1024 {
		t.Fatalf("expected unique_bytes <= 40 KiB after eviction, got %d", stAfter["unique_bytes"].(int64))
	}
	if stAfter["evicted_bodies"].(int64) == 0 {
		t.Fatalf("expected older large bodies to be evicted, got %+v", stAfter)
	}
	newest, ok := findProxyLogByID(newestID)
	if !ok || newest.BodyEvicted || len(newest.Original) < 10000 {
		t.Fatalf("expected newest entry to keep full body intact, got ok=%v evicted=%v len=%d", ok, newest.BodyEvicted, len(newest.Original))
	}

	// 3. Server-side paginated summary mode + on-demand detail endpoint.
	mux := newServerMux()
	reqSummary := httptest.NewRequest(http.MethodGet, "/api/logs?view=summary&page=2&page_size=5&filter=system_tools", nil)
	recSummary := httptest.NewRecorder()
	mux.ServeHTTP(recSummary, reqSummary)
	if recSummary.Code != http.StatusOK {
		t.Fatalf("summary /api/logs failed: %d %s", recSummary.Code, recSummary.Body.String())
	}
	if recSummary.Body.Len() > 16*1024 {
		t.Fatalf("expected compact summary page response (<16 KiB), got %d bytes", recSummary.Body.Len())
	}
	var summaryResp struct {
		Logs       []ProxyLog     `json:"logs"`
		Pagination map[string]any `json:"pagination"`
		Storage    map[string]any `json:"storage"`
	}
	if err := json.Unmarshal(recSummary.Body.Bytes(), &summaryResp); err != nil {
		t.Fatal(err)
	}
	if len(summaryResp.Logs) != 5 {
		t.Fatalf("expected 5 logs on page 2, got %d", len(summaryResp.Logs))
	}
	if !summaryResp.Logs[0].TextOmitted || summaryResp.Logs[0].Original != "" || summaryResp.Logs[0].OriginalChars < 10000 {
		t.Fatalf("expected large summary item to omit text and preserve OriginalChars, got %+v", summaryResp.Logs[0])
	}
	if int(summaryResp.Pagination["page"].(float64)) != 2 || int(summaryResp.Pagination["filtered_total"].(float64)) != 30 || int(summaryResp.Pagination["total_pages"].(float64)) != 6 {
		t.Fatalf("unexpected pagination metadata: %+v", summaryResp.Pagination)
	}

	// On-demand detail lookup returns full original & compiled.
	reqDetail := httptest.NewRequest(http.MethodGet, "/api/logs?id="+newestID, nil)
	recDetail := httptest.NewRecorder()
	mux.ServeHTTP(recDetail, reqDetail)
	if recDetail.Code != http.StatusOK {
		t.Fatalf("detail /api/logs?id= failed: %d %s", recDetail.Code, recDetail.Body.String())
	}
	var detailResp struct {
		Log ProxyLog `json:"log"`
	}
	if err := json.Unmarshal(recDetail.Body.Bytes(), &detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.Log.ID != newestID || len(detailResp.Log.Original) < 10000 || detailResp.Log.Compiled != "short-"+newestID {
		t.Fatalf("unexpected detail log response: id=%q origLen=%d comp=%q", detailResp.Log.ID, len(detailResp.Log.Original), detailResp.Log.Compiled)
	}

	// Missing detail ID returns 404.
	reqMissing := httptest.NewRequest(http.MethodGet, "/api/logs?id=does-not-exist", nil)
	recMissing := httptest.NewRecorder()
	mux.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing detail ID, got %d", recMissing.Code)
	}
}

func TestProxyPassthroughSSEAcceptHeaderSetsIdentityAndFlushes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		bypass bool
	}{
		{name: "v1_passthrough", path: "/v1/custom-stream", bypass: false},
		{name: "bypass_structured", path: "/v1/chat/completions", bypass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateDomainIntegration(t)
			isolateProxyState(t)

			var gotAcceptEncoding atomic.Value
			releaseChunk2 := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAcceptEncoding.Store(r.Header.Get("Accept-Encoding"))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"chunk":1}`+"\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				select {
				case <-releaseChunk2:
				case <-time.After(3 * time.Second):
				}
				_, _ = io.WriteString(w, `{"chunk":2}`+"\n")
			}))
			defer upstream.Close()

			if err := writeConfigFile(Config{
				ActiveProfile: "fixture",
				Profiles: map[string]Profile{
					"fixture": {Name: "fixture", APIKey: "k", BaseURL: upstream.URL, UpstreamOpenAI: upstream.URL, Model: "m"},
				},
			}); err != nil {
				t.Fatal(err)
			}

			srv := httptest.NewServer(newServerMux())
			defer srv.Close()

			req, err := http.NewRequest(http.MethodPost, srv.URL+tc.path, strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer user-key")
			req.Header.Set("Accept", "text/event-stream")
			req.Header.Set("Accept-Encoding", "gzip, br")
			if tc.bypass {
				req.Header.Set("X-Babel-Bypass", "1")
			}

			client := srv.Client()
			client.Timeout = 5 * time.Second
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			buf := make([]byte, 128)
			n, readErr := resp.Body.Read(buf)
			close(releaseChunk2)
			if readErr != nil || n == 0 || !strings.Contains(string(buf[:n]), `"chunk":1`) {
				t.Fatalf("expected immediate first chunk flush before chunk2 release, n=%d err=%v got=%q", n, readErr, string(buf[:n]))
			}
			rest, err := io.ReadAll(resp.Body)
			if err != nil || !strings.Contains(string(rest), `"chunk":2`) {
				t.Fatalf("expected second chunk, err=%v rest=%q", err, string(rest))
			}
			if enc, _ := gotAcceptEncoding.Load().(string); enc != "identity" {
				t.Fatalf("expected Accept-Encoding=identity for %s, got %q", tc.name, enc)
			}
		})
	}
}

func TestProxyOpenAIResponsesSSEUsageSamplerCapturesOver64KiBCompletedEvent(t *testing.T) {
	// Non-data line > 64 KiB must be bounded/ignored without breaking later valid events.
	hugeComment := ": " + strings.Repeat("x", maxSSELineBytes+1024) + "\n"

	// Put large output before type/usage to verify late-appearing usage fields are also captured.
	largeOutput := strings.Repeat("a", 96*1024)
	completedLine := `data: {"response":{"output":[{"type":"message","content":[{"type":"output_text","text":"` + largeOutput + `"}]}],"usage":{"input_tokens":777,"input_tokens_details":{"cached_tokens":333}}},"type":"response.completed"}` + "\n\n"
	if len(completedLine) <= maxSSELineBytes || len(completedLine) >= maxProxyUsageCaptureBytes {
		t.Fatalf("unexpected fixture size: %d", len(completedLine))
	}

	sampler := newOpenAIResponsesSSEUsageSampler()
	// Split "data:" prefix across chunks as well as body chunks.
	sampler.Write([]byte(hugeComment))
	sampler.Write([]byte("da"))
	sampler.Write([]byte(completedLine[2 : len(completedLine)/2]))
	sampler.Write([]byte(completedLine[len(completedLine)/2:]))

	u := sampler.Usage()
	if u.PromptTokens != 777 || u.CachedTokens != 333 {
		t.Fatalf("expected PromptTokens=777 CachedTokens=333 from >64KiB response.completed, got %+v", u)
	}

	// Oversized data line (> 1 MiB) must drop cleanly without breaking subsequent events.
	sampler2 := newOpenAIResponsesSSEUsageSampler()
	oversizedData := "data: " + strings.Repeat("z", maxProxyUsageCaptureBytes+1024) + "\n"
	smallCompleted := "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":55}}}\n\n"
	sampler2.Write([]byte(oversizedData))
	sampler2.Write([]byte(smallCompleted))
	if got := sampler2.Usage(); got.PromptTokens != 55 {
		t.Fatalf("expected recovery after >1MiB data line overflow, got %+v", got)
	}
}

func TestProxyAsyncLogFallbackPendingUsageAppliesToAuditHistory(t *testing.T) {
	isolateAuditHistoryState(t)

	const logID = "px-pending-usage-1"
	// 1. Sync usage arrives before insertProxyLog (simulating async append queued while usage falls back to sync).
	applyUpstreamUsageSync([]string{logID}, 220, 110, proxyUpstreamUsage{
		PromptTokens:        350,
		CachedTokens:        120,
		CacheCreationTokens: 30,
	})
	insertProxyLog(ProxyLog{
		ID:       logID,
		Protocol: "openai",
		Role:     "system",
		Decision: "adopted",
		Ratio:    "220→110 tok",
	})

	entry, ok := findProxyLogByID(logID)
	if !ok || entry.RealPromptTokens != 350 || entry.UpstreamCachedTokens != 120 || entry.UpstreamCacheCreationTokens != 30 || entry.EstOrigTokens != 220 {
		t.Fatalf("expected pendingLogUsage applied to proxyLogs, got ok=%v entry=%+v", ok, entry)
	}
	hist, hOK := findAuditHistoryByID(logID)
	if !hOK || hist.RealPromptTokens != 350 || hist.UpstreamCachedTokens != 120 || hist.UpstreamCacheCreationTokens != 30 || hist.EstOrigTokens != 220 {
		t.Fatalf("expected pendingLogUsage applied to auditHistory, got ok=%v hist=%+v", hOK, hist)
	}

	// 2. Async queue overflow fallback via applyUpstreamUsageDetails also preserves usage end-to-end.
	startAsyncLogRedaction()
	const asyncID = "px-pending-usage-async-2"
	appendProxyLog(ProxyLog{
		ID:       asyncID,
		Protocol: "openai",
		Role:     "user",
		Decision: "adopted",
		Ratio:    "180→90 tok",
	})
	oldReserved := logRedactQueueBytes.Swap(maxAsyncLogQueueBytes + 1)
	applyUpstreamUsageDetails([]string{asyncID}, 180, 90, proxyUpstreamUsage{PromptTokens: 410, CachedTokens: 90})
	logRedactQueueBytes.Store(oldReserved)
	drainAsyncLogRedaction(2 * time.Second)

	entry2, ok2 := findProxyLogByID(asyncID)
	if !ok2 || entry2.RealPromptTokens != 410 || entry2.UpstreamCachedTokens != 90 {
		t.Fatalf("expected async fallback usage on proxyLogs, got ok=%v entry=%+v", ok2, entry2)
	}
	hist2, hOK2 := findAuditHistoryByID(asyncID)
	if !hOK2 || hist2.RealPromptTokens != 410 || hist2.UpstreamCachedTokens != 90 {
		t.Fatalf("expected async fallback usage on auditHistory, got ok=%v hist=%+v", hOK2, hist2)
	}
}

func TestProxyForwardDirectDoesNotDoubleCountUpstreamErrors(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	beforeErrors := proxyMetrics.upstreamErrorTotal.Load()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":"bad_gateway"}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "fixture",
		Profiles: map[string]Profile{
			"fixture": {Name: "fixture", APIKey: "k", BaseURL: upstream.URL, UpstreamOpenAI: upstream.URL, Model: "m"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-key")
	req.Header.Set("X-Babel-Bypass", "1")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", rec.Code)
	}
	if delta := proxyMetrics.upstreamErrorTotal.Load() - beforeErrors; delta != 1 {
		t.Fatalf("expected upstreamErrorTotal delta == 1 for single bypass 502 (no double-count), got %d", delta)
	}
}

func TestOutboundIdleTimeoutBodyEOFAndBetweenReadBehavior(t *testing.T) {
	// 1. Pauses BETWEEN Read calls (consumer backpressure) must NOT trigger an upstream idle timeout,
	// and must not spin the timer.
	pr, pw := io.Pipe()
	defer pw.Close()
	wrapped := wrapIdleTimeoutBody(pr, 40*time.Millisecond)
	defer wrapped.Close()

	go func() {
		_, _ = pw.Write([]byte("part1"))
		time.Sleep(15 * time.Millisecond)
		_, _ = pw.Write([]byte("part2"))
		_ = pw.Close()
	}()

	buf := make([]byte, 16)
	n, err := wrapped.Read(buf)
	if err != nil || string(buf[:n]) != "part1" {
		t.Fatalf("first read failed: n=%d err=%v", n, err)
	}
	// Pause longer than idleTimeout while NOT inside Read.
	time.Sleep(70 * time.Millisecond)

	n, err = wrapped.Read(buf)
	if err != nil || string(buf[:n]) != "part2" {
		t.Fatalf("second read after consumer pause should succeed, got n=%d err=%v", n, err)
	}
	_, err = wrapped.Read(buf)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected clean io.EOF after stream finish, got %v", err)
	}

	// 2. Underlying body Close() must be invoked at most once even when idle timeout fires and Close() is called.
	var closeCalls atomic.Int32
	pr2, pw2 := io.Pipe()
	defer pw2.Close()
	tracked := &struct {
		io.Reader
		closeFn func() error
	}{
		Reader: pr2,
		closeFn: func() error {
			closeCalls.Add(1)
			return pr2.Close()
		},
	}
	wrapped2 := wrapIdleTimeoutBody(&funcReadCloser{Reader: tracked.Reader, closeFn: tracked.closeFn}, 25*time.Millisecond)
	_, err = wrapped2.Read(buf)
	if err == nil || !strings.Contains(err.Error(), "空闲超时") {
		t.Fatalf("expected idle timeout on stalled read, got %v", err)
	}
	_ = wrapped2.Close()
	if closeCalls.Load() != 1 {
		t.Fatalf("expected underlying body Close() to be called once, got %d", closeCalls.Load())
	}
}

type funcReadCloser struct {
	io.Reader
	closeFn func() error
}

func (f *funcReadCloser) Close() error { return f.closeFn() }

func TestOutboundHappyEyeballsAndHeaderTimeoutPool(t *testing.T) {
	// 1. dialValidatedIPs falls back cleanly to working IPv4 listener even when primary family fails.
	ln4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp4: %v", err)
	}
	defer ln4.Close()
	doneAccept := make(chan struct{})
	go func() {
		defer close(doneAccept)
		c, acceptErr := ln4.Accept()
		if acceptErr == nil {
			_ = c.Close()
		}
	}()
	_, port4, _ := net.SplitHostPort(ln4.Addr().String())

	// Pick an unreachable/closed IPv4 or IPv6 address on the same port.
	// Closing a temporary listener gives a deterministic closed loopback port on IPv6 if available.
	ips := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	if ln6, err6 := net.Listen("tcp6", "[::1]:"+port4); err6 == nil {
		_ = ln6.Close()
		ips = []netip.Addr{netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")}
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, dialErr := dialValidatedIPs(context.Background(), dialer, "tcp", ips, port4)
	if dialErr != nil {
		t.Fatalf("expected dialValidatedIPs fallback to succeed, got %v", dialErr)
	}
	_ = conn.Close()
	<-doneAccept

	// Verify partialDialDeadline divides budget across multiple remaining addrs.
	now := time.Now()
	d := partialDialDeadline(now, now.Add(12*time.Second), 3)
	if got := d.Sub(now); got < 3*time.Second || got > 5*time.Second {
		t.Fatalf("expected partialDialDeadline ~4s for 12s/3 addrs, got %v", got)
	}

	// 2. newProxyForwardHTTPClient reuses shared transport by default and honors BABEL_PROXY_UPSTREAM_HEADER_TIMEOUT.
	defaultClient := newProxyForwardHTTPClient()
	if defaultClient.Transport != sharedProxyOutboundTransport {
		t.Fatal("expected default newProxyForwardHTTPClient to reuse sharedProxyOutboundTransport")
	}

	slowHeaderSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowHeaderSrv.Close()

	t.Setenv("BABEL_PROXY_UPSTREAM_HEADER_TIMEOUT", "40ms")
	c1 := newProxyForwardHTTPClient()
	c2 := newProxyForwardHTTPClient()
	if c1.Transport != c2.Transport {
		t.Fatal("expected cached transport reuse for matching BABEL_PROXY_UPSTREAM_HEADER_TIMEOUT")
	}
	if _, reqErr := c1.Get(slowHeaderSrv.URL); reqErr == nil {
		t.Fatal("expected 40ms ResponseHeaderTimeout to abort 120ms delayed header server")
	}
}
