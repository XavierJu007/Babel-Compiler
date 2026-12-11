package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func twoSectionChunkedDoc() (string, string, string) {
	sec1 := "一、第一章节规则 SECTION_ONE_MARKER\n" + strings.Repeat("请检查请求签名和时间戳有效期后再执行后续业务处理动作。\n", 18)
	sec2 := "二、第二章节规则 SECTION_TWO_MARKER\n" + strings.Repeat("发生限流或者上游超时的情况下必须按照指数退避策略进行重试并记录。\n", 18)
	return sec1 + "\n" + sec2, sec1, sec2
}

func TestChunkedValidationPartialFallback(t *testing.T) {
	isolateCompilerState(t)

	var genCalls, auditCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		if sys == verifyGatePrompt {
			auditCalls.Add(1)
			if strings.Contains(body.Messages[1].Content, "SECTION_TWO_MARKER") {
				writeModelContent(w, `{"pass":false,"missing":["第二块漏了指数退避"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			writeModelContent(w, "├块一:SECTION_ONE_MARKER 验签名与时间戳")
			return
		}
		writeModelContent(w, "└块二候选:SECTION_TWO_MARKER CANDIDATE_TWO_SHOULD_NOT_APPEAR")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, sec2 := twoSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     true,
		NoCache:        true,
	})
	if err != nil {
		t.Fatalf("expected partial fallback to pass StrictGate, got err: %v", err)
	}
	if out.Validation.Status != "passed" || out.Validation.Method != "llm_compare" {
		t.Fatalf("unexpected validation: %+v", out.Validation)
	}
	if !strings.Contains(out.Compiled, "├块一:SECTION_ONE_MARKER 验签名与时间戳") {
		t.Fatalf("compiled missing chunk 1 candidate: %q", out.Compiled)
	}
	if !strings.Contains(out.Compiled, strings.TrimRight(sec2, "\r\n")) {
		t.Fatalf("compiled missing trimmed chunk 2 original: %q", out.Compiled)
	}
	if strings.Contains(out.Compiled, "CANDIDATE_TWO_SHOULD_NOT_APPEAR") {
		t.Fatalf("compiled still contains rejected chunk 2 candidate: %q", out.Compiled)
	}
	if !strings.Contains(out.Reason, "保留原文") {
		t.Fatalf("expected fallback reason, got %q", out.Reason)
	}
	if genCalls.Load() != 2 || auditCalls.Load() != 2 {
		t.Fatalf("expected 2 gen calls and 2 audit calls, got gen=%d audit=%d", genCalls.Load(), auditCalls.Load())
	}
}

func TestChunkedValidationAllFailedReturnsValidationError(t *testing.T) {
	isolateCompilerState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":false,"missing":["语义缺失"]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			writeModelContent(w, "├块一候选")
			return
		}
		writeModelContent(w, "└块二候选")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := twoSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     true,
		NoCache:        true,
	})
	var vErr *ValidationError
	if !errors.As(err, &vErr) {
		t.Fatalf("expected *ValidationError, got %T: %v", err, err)
	}
	if out.Compiled != "├块一候选\n└块二候选" {
		t.Fatalf("expected joined candidates for inspection, got %q", out.Compiled)
	}
}

func TestChunkedValidationPipelinedBeforeSlowChunkFinishes(t *testing.T) {
	isolateCompilerState(t)

	var chunk1AuditAt, chunk2GenDoneAt time.Time
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
				mu.Lock()
				chunk1AuditAt = time.Now()
				mu.Unlock()
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			time.Sleep(10 * time.Millisecond)
			writeModelContent(w, "├块一:SECTION_ONE_MARKER 验签名与时间戳")
			return
		}
		time.Sleep(200 * time.Millisecond)
		mu.Lock()
		chunk2GenDoneAt = time.Now()
		mu.Unlock()
		writeModelContent(w, "└块二:SECTION_TWO_MARKER 限流退避重试")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := twoSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     true,
		NoCache:        true,
	})
	if err != nil || out.Validation.Status != "passed" {
		t.Fatalf("unexpected compile failure: err=%v out=%+v", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if chunk1AuditAt.IsZero() || chunk2GenDoneAt.IsZero() || !chunk1AuditAt.Before(chunk2GenDoneAt) {
		t.Fatalf("expected chunk 1 audit (%v) before chunk 2 generation finished (%v)", chunk1AuditAt, chunk2GenDoneAt)
	}
}

func TestChunkedValidationRequiredKeywordFallback(t *testing.T) {
	isolateCompilerState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			// Preserves technical literal SECTION_ONE_MARKER, intentionally drops keyword "时间戳".
			writeModelContent(w, "├块一:SECTION_ONE_MARKER 验签名")
			return
		}
		writeModelContent(w, "└块二:SECTION_TWO_MARKER 限流退避重试")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := twoSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:          "compiler",
		Text:             doc,
		Strategy:         "auto",
		ParallelChunks:   true,
		StrictGate:       true,
		NoCache:          true,
		RequiredKeywords: []string{"时间戳"},
	})
	if err != nil {
		t.Fatalf("expected chunk 1 fallback to satisfy required keyword, got err: %v", err)
	}
	if out.Validation.Status != "passed" {
		t.Fatalf("expected passed, got %+v", out.Validation)
	}
	if !strings.Contains(out.Compiled, "时间戳") {
		t.Fatalf("compiled missing required keyword from chunk 1 fallback: %q", out.Compiled)
	}
}

func TestChunkedValidationPartialGenErrorFallback(t *testing.T) {
	isolateCompilerState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			writeModelContent(w, "├块一:SECTION_ONE_MARKER 验签名与时间戳")
			return
		}
		http.Error(w, "upstream failure", http.StatusInternalServerError)
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, sec2 := twoSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     true,
		NoCache:        true,
	})
	if err != nil {
		t.Fatalf("expected partial gen error fallback to pass, got err: %v", err)
	}
	if out.Validation.Status != "passed" {
		t.Fatalf("expected passed, got %+v", out.Validation)
	}
	if !strings.Contains(out.Compiled, "├块一:SECTION_ONE_MARKER 验签名与时间戳") || !strings.Contains(out.Compiled, strings.TrimRight(sec2, "\r\n")) {
		t.Fatalf("unexpected compiled output: %q", out.Compiled)
	}
}

func TestParallelChunksWithoutVerifyUsesLegacyPath(t *testing.T) {
	isolateCompilerState(t)

	var genCalls, auditCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			auditCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			writeModelContent(w, "├块一:验签名与时间戳")
			return
		}
		writeModelContent(w, "└块二:限流退避重试")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := twoSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		NoCache:        true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Validation.Status != "not_run" || genCalls.Load() != 2 || auditCalls.Load() != 0 {
		t.Fatalf("expected 2 gen and 0 audit calls with not_run, got gen=%d audit=%d val=%+v", genCalls.Load(), auditCalls.Load(), out.Validation)
	}
}

func TestCallLLMStreamContextJSONFallback(t *testing.T) {
	isolateCompilerState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "stop",
				"message":       map[string]string{"content": "├json fallback"},
			}},
		})
	}))
	defer srv.Close()

	p := Profile{Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen"}
	var deltas []string
	content, finish, err := callLLMStreamContext(context.Background(), p, "sys", "user", 0.0, 0, func(delta string) {
		deltas = append(deltas, delta)
	})
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if content != "├json fallback" || finish != "stop" {
		t.Fatalf("unexpected content=%q finish=%q", content, finish)
	}
	if len(deltas) != 1 || deltas[0] != "├json fallback" {
		t.Fatalf("expected exactly 1 delta callback, got %q", deltas)
	}
}

func TestCompileStreamFirstChunkLiveSSE(t *testing.T) {
	isolateCompilerState(t)

	var chunk1Streamed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			chunk1Streamed.Store(body.Stream)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			for _, tok := range []string{"├规则", "一:SECTION_ONE_MARKER 验签"} {
				frame, _ := json.Marshal(map[string]any{
					"choices": []any{map[string]any{"delta": map[string]string{"content": tok}}},
				})
				_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		writeModelContent(w, "└规则二:SECTION_TWO_MARKER 退避")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := twoSectionChunkedDoc()
	reqBody, _ := json.Marshal(map[string]any{
		"text":            doc,
		"strategy":        "auto",
		"parallel_chunks": true,
		"strict_gate":     true,
		"no_cache":        true,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(string(reqBody)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	if !chunk1Streamed.Load() {
		t.Fatal("expected chunk 1 generation request to have stream=true")
	}
	events := parseStreamEvents(t, rec.Body.String())
	var deltas []string
	var resultCompiled string
	for _, ev := range events {
		switch ev.Event {
		case "delta":
			if chunk, ok := ev.Data["chunk"].(string); ok && chunk != "" {
				deltas = append(deltas, chunk)
			}
		case "result":
			if comp, ok := ev.Data["compiled"].(string); ok {
				resultCompiled = comp
			}
		}
	}
	if len(deltas) <= 1 {
		t.Fatalf("expected >1 delta fragments from live chunk 0 stream + chunk 1, got %q", deltas)
	}
	if resultCompiled != "├规则一:SECTION_ONE_MARKER 验签\n└规则二:SECTION_TWO_MARKER 退避" {
		t.Fatalf("unexpected final result compiled: %q", resultCompiled)
	}
}

func TestPromptAvoidsFragmentationAndHardRatioTargets(t *testing.T) {
	for _, bad := range []string{"调...复可售量", "32%~45%", "约降42%"} {
		if strings.Contains(composedCompilerPrompt, bad) {
			t.Errorf("composedCompilerPrompt should not contain %q", bad)
		}
	}
	if !strings.Contains(composedCompilerPrompt, "禁止把词截成非通用片段") {
		t.Error("composedCompilerPrompt missing anti-fragmentation rule")
	}
}

func TestChunkedValidationPartialFailureDoesNotPoisonDiskCache(t *testing.T) {
	isolateCompilerState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			if strings.Contains(body.Messages[1].Content, "SECTION_TWO_MARKER") {
				writeModelContent(w, `{"pass":false,"missing":["第二块漏了指数退避"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			writeModelContent(w, "├块一:SECTION_ONE_MARKER 验签名与时间戳")
			return
		}
		writeModelContent(w, "└块二候选:SECTION_TWO_MARKER CANDIDATE_TWO_SHOULD_NOT_BE_CACHED")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := twoSectionChunkedDoc()
	out1, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		Verify:         true,
	})
	if err != nil {
		t.Fatalf("partial fallback compile failed: %v", err)
	}
	if strings.Contains(out1.Compiled, "CANDIDATE_TWO_SHOULD_NOT_BE_CACHED") {
		t.Fatalf("failed chunk leaked into partial fallback response: %q", out1.Compiled)
	}

	// Verify whole-doc diskCache does not hold the poisoned rawJoined entry.
	p, err := resolveCompileProfile(loadConfig(), CompileReq{Profile: "compiler"})
	if err != nil {
		t.Fatal(err)
	}
	dialect, err := composeDialect("", nil, doc)
	if err != nil {
		t.Fatal(err)
	}
	key := makeCacheKey(dialect, p, doc)
	cacheMutex.RLock()
	_, poisoned := diskCache[key]
	cacheMutex.RUnlock()
	if poisoned {
		t.Fatalf("diskCache was poisoned by partially-failed chunked compilation")
	}

	// Subsequent Verify:false request must not receive the rejected chunk candidate from diskCache.
	out2, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		Verify:         false,
	})
	if err != nil {
		t.Fatalf("second compile failed: %v", err)
	}
	if out2.CacheHit && strings.Contains(out2.Compiled, "CANDIDATE_TWO_SHOULD_NOT_BE_CACHED") {
		t.Fatalf("subsequent Verify:false hit poisoned diskCache: %q", out2.Compiled)
	}
}

func TestChunkedValidationBlindModeAutoRepairLiterals(t *testing.T) {
	isolateCompilerState(t)

	sec1 := "一、第一章节规则 `sig_chunk_one`\n" + strings.Repeat("请检查请求签名 `sig_chunk_one` 和时间戳有效期后再执行。\n", 18)
	sec2 := "二、第二章节规则 SECTION_TWO_MARKER\n" + strings.Repeat("发生限流或者上游超时的情况下必须按照指数退避策略进行重试并记录。\n", 18)
	doc := sec1 + "\n" + sec2

	var repairCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		switch {
		case sys == blindReaderPrompt:
			var req struct {
				Candidate string `json:"candidate"`
			}
			_ = json.Unmarshal([]byte(body.Messages[1].Content), &req)
			writeModelContent(w, blindReadingJSON(t, BlindReading{
				SchemaVersion: 1,
				Entities:      []string{},
				Ambiguities:   []string{},
				Relations: []BlindRelation{{
					Relation: "rule", Conditions: []string{}, Modality: "obligation", Quantities: []BlindQuantity{}, Evidence: req.Candidate,
				}},
			}))
		case sys == blindComparatorPrompt:
			writeModelContent(w, `{"pass":true,"missing":[]}`)
		case strings.Contains(sys, literalRepairInstruction):
			repairCalls.Add(1)
			writeModelContent(w, "├块一:验 `sig_chunk_one` 签名与时间戳")
		case strings.Contains(body.Messages[1].Content, "sig_chunk_one"):
			writeModelContent(w, "├块一:验签名与时间戳")
		default:
			writeModelContent(w, "└块二:SECTION_TWO_MARKER 限流退避重试")
		}
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base", ValidationMode: "blind"},
	}}); err != nil {
		t.Fatal(err)
	}

	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:            "compiler",
		Text:               doc,
		Strategy:           "auto",
		ParallelChunks:     true,
		StrictGate:         true,
		NoCache:            true,
		AutoRepairLiterals: true,
	})
	if err != nil {
		t.Fatalf("expected blind chunked literal repair to pass, got err=%v val=%+v", err, out.Validation)
	}
	if repairCalls.Load() != 1 {
		t.Fatalf("expected 1 repair call in blind chunked mode, got %d", repairCalls.Load())
	}
	if out.Validation.Status != "passed" || out.Validation.Method != "blind_read" || !strings.Contains(out.Compiled, "`sig_chunk_one`") {
		t.Fatalf("unexpected blind chunked repair result: %+v", out)
	}
}

func TestGenerateChunkLiveStreamCoalescesAndIsolatesLeaderCancel(t *testing.T) {
	isolateCompilerState(t)

	var upstreamCalls atomic.Int32
	leaderStarted := make(chan struct{})
	releaseStream := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"├第一段\"}}]}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-leaderStarted:
			default:
				close(leaderStarted)
			}
			<-releaseStream
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"汇总\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		writeModelContent(w, "├第一段汇总")
	}))
	defer srv.Close()

	dialect := getDialect(defaultDialectName)
	p := Profile{Name: "stream-sf", APIKey: "k", BaseURL: srv.URL, Model: "m"}
	chunks := []string{"分块流式并发单飞测试第一部分文本。", "分块流式并发单飞测试第二部分文本。"}

	beforeSaved := proxyMetrics.chunkSingleflightSavedTotal.Load()

	// 1) Leader with live hooks coalesces with a concurrent streaming follower.
	var leaderDeltasMu sync.Mutex
	var leaderDeltas []string
	var wg sync.WaitGroup
	var resLeader, resFollower string
	var hitLeader, hitFollower bool
	var errLeader, errFollower error

	wg.Add(1)
	go func() {
		defer wg.Done()
		resLeader, hitLeader, errLeader = generateChunk(context.Background(), p, dialect, chunks, 0, false, true, false, &streamHooks{
			onDelta: func(d string) {
				leaderDeltasMu.Lock()
				leaderDeltas = append(leaderDeltas, d)
				leaderDeltasMu.Unlock()
			},
		})
	}()

	<-leaderStarted
	wg.Add(1)
	go func() {
		defer wg.Done()
		resFollower, hitFollower, errFollower = generateChunk(context.Background(), p, dialect, chunks, 0, false, true, false, &streamHooks{
			onDelta: func(string) {},
		})
	}()

	time.Sleep(25 * time.Millisecond)
	close(releaseStream)
	wg.Wait()

	if errLeader != nil || errFollower != nil {
		t.Fatalf("unexpected errors: leader=%v follower=%v", errLeader, errFollower)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call with live+live singleflight, got %d", upstreamCalls.Load())
	}
	if resLeader != "├第一段汇总" || resFollower != "├第一段汇总" {
		t.Fatalf("unexpected coalesced results: leader=%q follower=%q", resLeader, resFollower)
	}
	if hitLeader || !hitFollower {
		t.Fatalf("expected hitLeader=false hitFollower=true so ordered emission handles follower, got hitLeader=%v hitFollower=%v", hitLeader, hitFollower)
	}
	if len(leaderDeltas) == 0 {
		t.Fatalf("expected leader live.onDelta to receive streaming deltas")
	}
	if proxyMetrics.chunkSingleflightSavedTotal.Load()-beforeSaved != 1 {
		t.Fatalf("expected chunkSingleflightSavedTotal +1, got delta=%d", proxyMetrics.chunkSingleflightSavedTotal.Load()-beforeSaved)
	}

	// 2) Leader cancellation mid-stream must not fire leader hooks after returning, and follower still succeeds.
	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedValid = false
	cacheMutex.Unlock()

	started2 := make(chan struct{})
	release2 := make(chan struct{})
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"├part1\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-started2:
		default:
			close(started2)
		}
		<-release2
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"-part2\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv2.Close()

	p2 := Profile{Name: "stream-sf-cancel", APIKey: "k", BaseURL: srv2.URL, Model: "m"}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	var leaderReturned atomic.Bool
	var lateHookAfterReturn atomic.Bool
	var wg2 sync.WaitGroup
	var cancelErr error
	var followerOut string
	var followerErr error

	wg2.Add(1)
	go func() {
		defer wg2.Done()
		_, _, cancelErr = generateChunk(leaderCtx, p2, dialect, chunks, 0, false, true, false, &streamHooks{
			onDelta: func(string) {
				if leaderReturned.Load() {
					lateHookAfterReturn.Store(true)
				}
			},
		})
		leaderReturned.Store(true)
	}()

	<-started2
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		followerOut, _, followerErr = generateChunk(context.Background(), p2, dialect, chunks, 0, false, true, false, nil)
	}()
	time.Sleep(20 * time.Millisecond)
	cancelLeader()
	// Wait briefly until leader exits before releasing upstream stream.
	deadline := time.Now().Add(time.Second)
	for !leaderReturned.Load() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	close(release2)
	wg2.Wait()

	if !errors.Is(cancelErr, context.Canceled) {
		t.Fatalf("expected leader context.Canceled, got %v", cancelErr)
	}
	if lateHookAfterReturn.Load() {
		t.Fatalf("leader live.onDelta fired after generateChunk returned")
	}
	if followerErr != nil || followerOut != "├part1-part2" {
		t.Fatalf("expected follower to complete cleanly after leader cancel, got out=%q err=%v", followerOut, followerErr)
	}
}

func TestCompileChunkPlanMatchesLegacyHelpers(t *testing.T) {
	zhDoc, _, _ := twoSectionChunkedDoc()
	enHeadings := "# Section One\n" + strings.Repeat("Check request signature and timestamp validity before executing business logic.\n", 18) +
		"\n# Section Two\n" + strings.Repeat("Apply exponential backoff retry and record structured telemetry on rate limits.\n", 18)
	shortDoc := "Short rule: require approval when amount >= 500."

	cases := []CompileReq{
		{Text: zhDoc, Strategy: "auto"},
		{Text: zhDoc, Strategy: "deep"},
		{Text: enHeadings, Strategy: "auto"},
		{Text: shortDoc, Strategy: "auto"},
		{Text: zhDoc, Strategy: "local"},
		{Text: zhDoc, Strategy: "", ParallelChunks: true},
	}
	for i, req := range cases {
		legacyReq := enableAutoParallelChunks(req)
		legacyShould := shouldCompileInChunks(legacyReq)
		legacyChunks := selectChunksForReq(legacyReq)

		planReq, plan := newCompileChunkPlan(req, true)
		if planReq.ParallelChunks != legacyReq.ParallelChunks {
			t.Fatalf("case %d ParallelChunks mismatch: got %v want %v", i, planReq.ParallelChunks, legacyReq.ParallelChunks)
		}
		if plan.shouldChunk != legacyShould {
			t.Fatalf("case %d shouldChunk mismatch: got %v want %v", i, plan.shouldChunk, legacyShould)
		}
		if planChunks := plan.selectChunks(); len(planChunks) != len(legacyChunks) {
			t.Fatalf("case %d chunks len mismatch: got %d want %d", i, len(planChunks), len(legacyChunks))
		} else {
			for j := range legacyChunks {
				if planChunks[j] != legacyChunks[j] {
					t.Fatalf("case %d chunk %d mismatch", i, j)
				}
			}
		}
	}
}


