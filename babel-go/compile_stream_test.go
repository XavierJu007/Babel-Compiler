package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type streamEvent struct {
	Event string
	Data  map[string]any
}

func parseStreamEvents(t *testing.T, raw string) []streamEvent {
	t.Helper()
	var events []streamEvent
	var current streamEvent
	scanner := bufio.NewScanner(strings.NewReader(raw))
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			current.Event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &current.Data); err != nil {
				t.Fatalf("invalid data frame %q: %v", line, err)
			}
			events = append(events, current)
			current = streamEvent{}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

// 流式接口按 stage → delta → result 推送；非 stop 的结束原因必须转成 error 事件。
func TestCompileStreamEmitsStagesAndRejectsTruncatedStream(t *testing.T) {
	isolateCompilerState(t)
	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: "https://compiler.example/v1", Model: "gen"},
	}}); err != nil {
		t.Fatal(err)
	}

	finish := atomic.Value{}
	finish.Store("stop")
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); !stream {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"状态=待审\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\" ⇒ 主管批准\"},\"finish_reason\":\"" + finish.Load().(string) + "\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer compiler.Close()

	// 把配置里的地址指向测试服务器（compiler 端点必须是完整 URL）。
	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen"},
	}}); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]any{"text": "订单处于待审核状态时，必须由主管批准后才能继续处理。", "strict_gate": true})
	uncachedBody, _ := json.Marshal(map[string]any{"text": "订单处于待审核状态时，必须由主管批准后才能继续处理，并记录审批人与时间。", "strict_gate": true, "no_cache": true})
	req := httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream response invalid: status=%d headers=%v", rec.Code, rec.Header())
	}

	events := parseStreamEvents(t, rec.Body.String())
	var stages []string
	sawDelta, sawResult := false, false
	for _, event := range events {
		switch event.Event {
		case "stage":
			stages = append(stages, event.Data["stage"].(string))
		case "delta":
			if event.Data["chunk"] == "状态=待审" || event.Data["chunk"] == " ⇒ 主管批准" {
				sawDelta = true
			}
		case "result":
			sawResult = true
			if event.Data["compiled"] != "状态=待审 ⇒ 主管批准" {
				t.Fatalf("unexpected result payload: %+v", event.Data)
			}
		}
	}
	if !sawDelta || !sawResult {
		t.Fatalf("missing delta/result events: %+v", events)
	}
	if len(stages) < 2 || stages[0] != "generating" || stages[len(stages)-1] != "validating" {
		t.Fatalf("unexpected stage sequence: %v", stages)
	}

	// finish_reason=length 必须按既有防截断规则报错，而不是当成完整候选。
	finish.Store("length")
	rec = httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(string(uncachedBody))).WithContext(context.Background()))
	events = parseStreamEvents(t, rec.Body.String())
	sawError := false
	for _, event := range events {
		if event.Event == "result" {
			t.Fatal("truncated stream produced a result event")
		}
		if event.Event == "error" && strings.Contains(event.Data["error"].(string), "finish_reason=length") {
			sawError = true
		}
	}
	if !sawError {
		t.Fatalf("truncated stream did not surface an error event: %+v", events)
	}
}

// 长文分块：只在受保护片段之外切分，每块生成后立即对照对应原文块校验。
func TestParallelChunkCompilePreservesCodeBlocksAndRunsGlobalValidation(t *testing.T) {
	isolateCompilerState(t)

	var genCalls, auditCalls atomic.Int32
	var mu sync.Mutex
	var chunkInputs []string
	auditOriginals := make(map[string]int)
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			auditCalls.Add(1)
			var payload struct{ Original, Candidate string }
			_ = json.Unmarshal([]byte(body.Messages[1].Content), &payload)
			mu.Lock()
			auditOriginals[payload.Original]++
			mu.Unlock()
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		var payload struct{ Original, Candidate string }
		_ = json.Unmarshal([]byte(body.Messages[1].Content), &payload)
		mu.Lock()
		chunkInputs = append(chunkInputs, payload.Original)
		mu.Unlock()
		candidate := "├─关系A⇒结果A\n└─关系B⇒结果B"
		if strings.Contains(payload.Original, "```text") {
			// 分块必须整段保留围栏内容，否则本地/模型字面量校验会拦下候选。
			candidate = "```text\n" + strings.Repeat("keep this code line intact\n", 6) + "```\n├─代码⇒原样保留\n└─其余⇒压缩"
		}
		writeModelContent(w, candidate)
	}))
	defer compiler.Close()
	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen"},
	}}); err != nil {
		t.Fatal(err)
	}

	fence := "```text\n" + strings.Repeat("keep this code line intact\n", 6) + "```\n"
	paragraph := "审批流程要求在提交之前完成全部检查，并在执行之后记录结果，确保每个环节都能追溯到责任人。\n\n"
	source := strings.Repeat(paragraph, 30) + fence + strings.Repeat(paragraph, 10)
	if len([]rune(source)) <= parallelChunkThreshold {
		t.Fatalf("fixture too short: %d runes", len([]rune(source)))
	}

	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           source,
		StrictGate:     true,
		ParallelChunks: true,
	})
	if err != nil {
		t.Fatalf("parallel chunk compile failed: %v", err)
	}
	if !strings.Contains(out.Compiled, "├─") {
		t.Fatalf("chunk candidates were not joined: %q", out.Compiled)
	}
	if genCalls.Load() < 2 {
		t.Fatalf("expected multiple chunk generations, got %d", genCalls.Load())
	}
	if auditCalls.Load() != genCalls.Load() {
		t.Fatalf("chunked validation ran %d times; want %d (once per chunk)", auditCalls.Load(), genCalls.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	for idx, chunk := range chunkInputs {
		if strings.Count(chunk, "```")%2 != 0 {
			t.Fatalf("chunk %d split a fenced block: %q", idx, chunk)
		}
		if auditOriginals[chunk] != 1 {
			t.Fatalf("chunk %d audited %d times; want 1", idx, auditOriginals[chunk])
		}
	}
}

// 切分器本身：不切开围栏，且分块数量随长度增长。
func TestSplitCompileChunksKeepsFencesWhole(t *testing.T) {
	fence := "```go\n" + strings.Repeat("var value = compute()\n", 20) + "```\n"
	text := strings.Repeat("普通段落内容，用于撑开分块边界。\n", 80) + fence + strings.Repeat("尾段内容。\n", 40)
	chunks := splitCompileChunks(text, chunkTargetRunes)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	joined := strings.Join(chunks, "")
	if joined != text {
		t.Fatal("chunking lost or reordered source bytes")
	}
	for idx, chunk := range chunks {
		if strings.Count(chunk, "```")%2 != 0 {
			t.Fatalf("chunk %d broke a fenced block", idx)
		}
	}
	if small := splitCompileChunks("短文本", chunkTargetRunes); len(small) != 1 {
		t.Fatalf("short text should stay in one chunk, got %d", len(small))
	}
}

// 尾块过短会白烧一次带完整系统提示词的请求：必须并回前一块。
func TestSplitCompileChunksMergesShortTail(t *testing.T) {
	paragraph := strings.Repeat("审", 190) + "。\n"
	text := strings.Repeat(paragraph, 11) + strings.Repeat("尾", 80) + "\n"
	chunks := splitCompileChunks(text, chunkTargetRunes)
	if len(chunks) < 2 {
		t.Fatalf("fixture did not produce multiple chunks: %d", len(chunks))
	}
	if tail := utf8.RuneCountInString(chunks[len(chunks)-1]); tail < chunkMinRunes {
		t.Fatalf("short tail chunk (%d runes) was not merged", tail)
	}
	if strings.Join(chunks, "") != text {
		t.Fatal("tail merge changed source bytes")
	}
}

func TestSplitSectionChunksRespectsBlankLinesAndAutoParallel(t *testing.T) {
	sec1 := "总则：处理订单时每步保留操作日志。\n\n一、资格\n1. 已签收未超过 7 天且未拆封可自助退款。\n" + strings.Repeat("补充条款说明内容用于达到章节分段门槛。\n", 18)
	sec2 := "二、审批与限流\n1. 超过 2000 元禁止线上直接放款；限流每秒 20 次请求。\n" + strings.Repeat("补充执行规则条款说明用于达到章节阈值。\n", 18)
	sec3 := "三、质检边界\n1. 所有写操作保留 180 天快照。\n" + strings.Repeat("职责边界条款说明用于构成完整尾段内容。\n", 14)
	doc := sec1 + "\n" + sec2 + "\n" + sec3
	runes := utf8.RuneCountInString(doc)
	if runes <= autoSectionChunkThreshold || runes > parallelChunkThreshold {
		t.Fatalf("unexpected fixture rune count: %d", runes)
	}
	chunks := splitSectionChunks(doc, autoSectionTargetRunes, autoSectionMinRunes)
	if len(chunks) < 2 {
		t.Fatalf("expected multi-section split, got %d chunk(s)", len(chunks))
	}
	if strings.Join(chunks, "") != doc {
		t.Fatal("section chunking changed source bytes")
	}
	req := enableAutoParallelChunks(CompileReq{Text: doc, Strategy: "auto"})
	if !shouldCompileInChunks(req) {
		t.Fatal("expected auto strategy with multi-section 900+ rune text to enable parallel chunking")
	}
}

func TestSplitSectionChunksSplitsTopLevelHeadingsWithoutBlankLines(t *testing.T) {
	sec1 := "## 变更冻结窗口\n" + strings.Repeat("发布窗口与灰度验证规则说明用于达到章节切分目标长度。\n", 18)
	sec2 := "## 故障分级与响应 SLA\n" + strings.Repeat("核心链路异常必须在五分钟内响应并同步值班群与工单系统。\n", 18) +
		"```sh\n# inside code fence must never split\necho ok\n```\n"
	sec3 := "## 事后复盘要求\n" + strings.Repeat("故障恢复后二十四小时内完成根因分析与改进项跟踪。\n", 12)
	doc := sec1 + sec2 + sec3
	runes := utf8.RuneCountInString(doc)
	if runes <= autoSectionChunkThreshold || runes > parallelChunkThreshold {
		t.Fatalf("unexpected fixture rune count: %d", runes)
	}
	chunks := splitSectionChunks(doc, autoSectionTargetRunes, autoSectionMinRunes)
	if len(chunks) < 2 {
		t.Fatalf("expected heading-based split without blank lines, got %d chunk(s)", len(chunks))
	}
	if strings.Join(chunks, "") != doc {
		t.Fatal("heading section chunking changed source bytes")
	}
	for idx, chunk := range chunks {
		if strings.Count(chunk, "```")%2 != 0 {
			t.Fatalf("chunk %d split a fenced code block: %q", idx, chunk)
		}
	}
	req := enableAutoParallelChunks(CompileReq{Text: doc, Strategy: "auto"})
	if !shouldCompileInChunks(req) {
		t.Fatal("expected auto strategy with Markdown heading sections to enable parallel chunking")
	}
}

func TestEnglishChunkThresholdsAvoidOverSplittingShortEnglishDocs(t *testing.T) {
	shortEN := strings.Repeat("Validate HMAC signatures and reject expired timestamps cleanly.\n\n", 36)
	if r := utf8.RuneCountInString(shortEN); r <= parallelChunkThreshold || r > autoSectionChunkThresholdEN {
		t.Fatalf("unexpected shortEN fixture rune count: %d", r)
	}
	if req := enableAutoParallelChunks(CompileReq{Text: shortEN, Strategy: "auto"}); shouldCompileInChunks(req) {
		t.Fatal("expected ~2300-char pure English doc to stay single-shot rather than over-splitting")
	}

	sec1 := "## Authentication & Tenant Isolation\n" + strings.Repeat("Enforce strict tenant matching and reject malformed payloads immediately.\n", 22)
	sec2 := "## Rate Limiting & Retries\n" + strings.Repeat("Apply token-bucket throttling and bounded exponential backoff for retries.\n", 22)
	longSectionEN := sec1 + "\n" + sec2
	if r := utf8.RuneCountInString(longSectionEN); r <= autoSectionChunkThresholdEN || r > parallelChunkThresholdEN {
		t.Fatalf("unexpected longSectionEN fixture rune count: %d", r)
	}
	if req := enableAutoParallelChunks(CompileReq{Text: longSectionEN, Strategy: "auto"}); !shouldCompileInChunks(req) {
		t.Fatal("expected 2800+ char multi-section English doc to enable parallel chunking")
	}
	if chunks := selectChunksForReq(CompileReq{Text: longSectionEN, Strategy: "auto"}); len(chunks) != 2 {
		t.Fatalf("expected 2 English section chunks, got %d", len(chunks))
	}
}

func TestEnglishMultiHeadingPlaybookEnablesParallelChunks(t *testing.T) {
	sec1 := "You are a senior repository engineering agent operating in automated pull-request verification workflows across multiple backend services and packages.\n\n" +
		"## 1. Repository Inspection and Package Discipline\n" +
		"Before editing any public function, interface, or configuration file, you must carefully inspect all existing callers, related unit tests, and caller contracts across every package. " +
		"Always use `pnpm` when installing, auditing, or running JavaScript and TypeScript package scripts, and explicitly forbid invoking `npm` or `yarn` anywhere in the repository. " +
		"Keep every modification strictly scoped to files directly required for the task, with at most `max_files=8` changed per PR, while preserving docstrings and comments.\n\n"
	sec2 := "## 2. Credentials Security and Destructive Command Guards\n" +
		"Under no circumstances may plaintext API keys, JWT bearer tokens, private keys, or database passwords be committed to version control, test fixtures, or console logs. " +
		"External compiler and upstream credentials must always use environment variable indirection (`key_storage=\"env:VAR\"`). Never execute `git push --force`, `git reset --hard`, or `DROP TABLE` without maintainer sign-off.\n" +
		"```sh\n# Heading inside fenced code block must never trigger a chunk split\necho \"verify env:VAR guard\"\n```\n\n"
	sec3 := "## 3. Verification Budget and Deterministic Output Contract\n" +
		"After completing implementation changes, execute the relevant unit test suite with a hard per-run timeout limit of `timeout_sec=120` seconds and report only exact counts directly observed from tool outputs without extrapolating skipped or unexecuted checks or invented statuses. " +
		"Respond strictly with one valid pure JSON object (without Markdown fences or commentary) containing package_manager, max_files, timeout_sec, allow_force_push, and key_storage fields for downstream automation."
	doc := sec1 + sec2 + sec3

	runes := utf8.RuneCountInString(doc)
	if runes <= autoHeadingSectionChunkThresholdEN || runes > autoSectionChunkThresholdEN {
		t.Fatalf("unexpected fixture rune count: %d (want (%d, %d])", runes, autoHeadingSectionChunkThresholdEN, autoSectionChunkThresholdEN)
	}
	req := enableAutoParallelChunks(CompileReq{Text: doc, Strategy: "auto"})
	if !shouldCompileInChunks(req) {
		t.Fatalf("expected multi-heading %d-rune English playbook to enable parallel chunks", runes)
	}
	chunks := selectChunksForReq(req)
	if len(chunks) != 3 {
		t.Fatalf("expected 3 English heading chunks, got %d", len(chunks))
	}
	if strings.Join(chunks, "") != doc {
		t.Fatal("heading chunking altered source bytes")
	}
	for idx, chunk := range chunks {
		if strings.Count(chunk, "```")%2 != 0 {
			t.Fatalf("chunk %d split a fenced code block: %q", idx, chunk)
		}
	}
}

func TestParallelChunkReportsNonCanceledRootError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 1 && strings.Contains(body.Messages[1].Content, "CHUNK_ONE_SLOW") {
			<-r.Context().Done()
			http.Error(w, "canceled", http.StatusRequestTimeout)
			return
		}
		http.Error(w, "502 Bad Gateway", http.StatusBadGateway)
	}))
	defer srv.Close()

	dialect, err := composeDialect("", nil, "CHUNK_ONE_SLOW CHUNK_TWO_FAIL")
	if err != nil {
		t.Fatal(err)
	}
	prof := Profile{Name: "test", APIKey: "k", BaseURL: srv.URL, Model: "m"}
	_, err = runParallelChunkGeneration(
		context.Background(),
		prof,
		dialect,
		"CHUNK_ONE_SLOW\n\nCHUNK_TWO_FAIL",
		[]string{"CHUNK_ONE_SLOW", "CHUNK_TWO_FAIL"},
		true,
	)
	if err == nil {
		t.Fatal("expected error from failing chunk")
	}
	if !strings.Contains(err.Error(), "第 2 块编译失败") || strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("expected chunk 2 root error rather than context canceled, got: %v", err)
	}
}

func TestCompileStreamEmitsOrderedParallelChunksAndErrorStats(t *testing.T) {
	isolateCompilerState(t)

	chunk2Done := make(chan struct{})
	var closeOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		if sys == verifyGatePrompt {
			writeModelContent(w, `{"pass":false,"missing":["缺少最终审计要求"]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			select {
			case <-chunk2Done:
			case <-time.After(2 * time.Second):
			}
			writeModelContent(w, "├规则一⇒执行A\n╰规则一补充⇒记录")
			return
		}
		writeModelContent(w, "├规则二⇒执行B\n╰规则二补充⇒告警")
		closeOnce.Do(func() { close(chunk2Done) })
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	sec1 := "一、第一章节规则 SECTION_ONE_MARKER\n" + strings.Repeat("请检查请求签名和时间戳有效期后再执行后续业务处理动作。\n", 18)
	sec2 := "二、第二章节规则 SECTION_TWO_MARKER\n" + strings.Repeat("发生限流或者上游超时的情况下必须按照指数退避策略进行重试并记录。\n", 18)
	doc := sec1 + "\n" + sec2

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

	events := parseStreamEvents(t, rec.Body.String())
	var progressCounts []float64
	var deltas []string
	var errEvent map[string]any
	for _, ev := range events {
		switch ev.Event {
		case "stage":
			if ev.Data["stage"] == "generating" {
				if done, ok := ev.Data["chunk_done"].(float64); ok {
					progressCounts = append(progressCounts, done)
				}
			}
		case "delta":
			if chunk, ok := ev.Data["chunk"].(string); ok {
				deltas = append(deltas, chunk)
			}
		case "error":
			errEvent = ev.Data
		}
	}
	if len(progressCounts) < 3 || progressCounts[0] != 0 || progressCounts[len(progressCounts)-1] != 2 {
		t.Fatalf("expected chunk progress 0..2, got %v", progressCounts)
	}
	if len(deltas) != 2 || !strings.Contains(deltas[0], "规则一") || !strings.HasPrefix(deltas[1], "\n├规则二") {
		t.Fatalf("expected ordered chunk deltas despite out-of-order completion, got %q", deltas)
	}
	if errEvent == nil {
		t.Fatalf("expected strict_gate rejection error event")
	}
	if errEvent["compiled"] != "├规则一⇒执行A\n╰规则一补充⇒记录\n├规则二⇒执行B\n╰规则二补充⇒告警" {
		t.Fatalf("missing or mismatched compiled field in SSE error: %+v", errEvent)
	}
	if errEvent["candidate"] != errEvent["compiled"] || errEvent["dialect"] != defaultDialectName || errEvent["strategy"] != "llm_parallel" {
		t.Fatalf("missing metadata in SSE error: %+v", errEvent)
	}
	stats, _ := errEvent["stats"].(map[string]any)
	if stats == nil || stats["measurement_encoding"] != "o200k_base" || stats["original_tokens"].(float64) <= 0 {
		t.Fatalf("missing stats in SSE error: %+v", errEvent)
	}
}

func TestParallelChunksPreserveIdenticalSystemPromptAndSplitBalancedSections(t *testing.T) {
	sopBytes, err := os.ReadFile(filepath.Join("..", "docs", "examples", "refund-sop.source.txt"))
	if err != nil {
		t.Fatal(err)
	}
	isolateCompilerState(t)
	sop := string(sopBytes)
	chunks := selectChunksForReq(CompileReq{Text: sop, Strategy: "deep", ParallelChunks: true})
	if len(chunks) != 3 {
		t.Fatalf("expected refund-sop to split into 3 balanced section chunks, got %d", len(chunks))
	}
	if len(chunks) > parallelChunkWorkers {
		t.Fatalf("chunks (%d) exceed parallelChunkWorkers (%d)", len(chunks), parallelChunkWorkers)
	}
	if strings.Join(chunks, "") != sop {
		t.Fatal("refund-sop section chunking lost or reordered bytes")
	}

	var mu sync.Mutex
	var sysPrompts []string
	var chunkHints []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		input := decodeCompilerInput(t, body.Messages[1].Content)
		mu.Lock()
		sysPrompts = append(sysPrompts, body.Messages[0].Content)
		chunkHints = append(chunkHints, input.ChunkHint)
		mu.Unlock()
		writeModelContent(w, "├规则A:动作A\n└规则B:动作B")
	}))
	defer srv.Close()

	dialect, err := composeDialect("", nil, sop)
	if err != nil {
		t.Fatal(err)
	}
	out, err := runParallelChunkGenerationWithHooks(
		context.Background(),
		Profile{Name: "test", APIKey: "k", BaseURL: srv.URL, Model: "m"},
		dialect,
		sop,
		chunks,
		true,
		chunkStreamHooks{},
	)
	if err != nil || out == "" {
		t.Fatalf("parallel generation failed: err=%v out=%q", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sysPrompts) != 3 {
		t.Fatalf("expected 3 chunk requests, got %d", len(sysPrompts))
	}
	for i, sp := range sysPrompts {
		if sp != dialect.Prompt {
			t.Fatalf("chunk %d mutated system prompt (breaks upstream KV prefix cache)", i)
		}
		if strings.TrimSpace(chunkHints[i]) == "" {
			t.Fatalf("chunk %d omitted chunk_hint in user JSON envelope", i)
		}
	}
}

func TestParallelChunkIncrementalCacheReusesUnchangedSections(t *testing.T) {
	isolateCompilerState(t)

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		orig := decodeCompilerInput(t, body.Messages[1].Content).Original
		llmCalls.Add(1)
		switch {
		case strings.Contains(orig, "SEC_ONE_TAG"):
			writeModelContent(w, "├规则1⇒校验SEC1\n╰审计1⇒留痕1")
		case strings.Contains(orig, "SEC_TWO_TAG"):
			writeModelContent(w, "├规则2⇒校验SEC2\n╰审计2⇒留痕2")
		case strings.Contains(orig, "SEC_THREE_V2"):
			writeModelContent(w, "├规则3⇒校验SEC3_V2\n╰审计3⇒留痕3V2")
		default:
			writeModelContent(w, "├规则3⇒校验SEC3_V1\n╰审计3⇒留痕3V1")
		}
	}))
	defer srv.Close()

	sec1 := "## 一、身份核验 SEC_ONE_TAG\n" + strings.Repeat("请求入口必须校验身份签名、商户权限及并发锁状态。\n", 20)
	sec2 := "## 二、额度规则 SEC_TWO_TAG\n" + strings.Repeat("单笔金额超过限额时须触发财务复核并保留审计记录。\n", 20)
	sec3v1 := "## 三、归档策略 SEC_THREE_V1\n" + strings.Repeat("所有归档日志必须保留至少一百八十天以供事后核查。\n", 20)
	sec3v2 := "## 三、归档策略 SEC_THREE_V2\n" + strings.Repeat("所有归档日志必须保留至少三百六十五天以供合规审计。\n", 20)

	prof := Profile{Name: "test", APIKey: "k", BaseURL: srv.URL, Model: "m"}
	dialect, err := composeDialect("", nil, sec1)
	if err != nil {
		t.Fatal(err)
	}

	req1 := CompileReq{Text: sec1 + "\n" + sec2 + "\n" + sec3v1, Strategy: "deep", ParallelChunks: true}
	out1, err := generateBabelCandidateParallelForReq(context.Background(), req1, prof, dialect, req1.Text)
	if err != nil {
		t.Fatalf("first parallel compile failed: %v", err)
	}
	if llmCalls.Load() != 3 {
		t.Fatalf("expected 3 initial chunk calls, got %d", llmCalls.Load())
	}
	if !strings.Contains(out1, "校验SEC1") || !strings.Contains(out1, "校验SEC3_V1") {
		t.Fatalf("unexpected first parallel output: %q", out1)
	}

	// Edit ONLY section 3: sections 1 & 2 must be served from chunk cache (only 1 LLM call).
	beforeChunkHits := proxyMetrics.chunkCacheHitTotal.Load()
	req2 := CompileReq{Text: sec1 + "\n" + sec2 + "\n" + sec3v2, Strategy: "deep", ParallelChunks: true}
	out2, err := generateBabelCandidateParallelForReq(context.Background(), req2, prof, dialect, req2.Text)
	if err != nil {
		t.Fatalf("second parallel compile failed: %v", err)
	}
	if llmCalls.Load() != 4 {
		t.Fatalf("expected only 1 incremental chunk LLM call (total 4), got %d", llmCalls.Load())
	}
	if gotHits := proxyMetrics.chunkCacheHitTotal.Load() - beforeChunkHits; gotHits != 2 {
		t.Fatalf("chunk_cache_hit_total delta=%d; want 2", gotHits)
	}
	wantOut2 := "├规则1⇒校验SEC1\n╰审计1⇒留痕1\n├规则2⇒校验SEC2\n╰审计2⇒留痕2\n├规则3⇒校验SEC3_V2\n╰审计3⇒留痕3V2"
	if out2 != wantOut2 {
		t.Fatalf("ordered stitched chunk output mismatch:\ngot:  %q\nwant: %q", out2, wantOut2)
	}

	// NoCache must bypass chunk cache and invoke all 3 chunks again.
	req3 := req2
	req3.NoCache = true
	if _, err := generateBabelCandidateParallelForReq(context.Background(), req3, prof, dialect, req3.Text); err != nil {
		t.Fatalf("no-cache parallel compile failed: %v", err)
	}
	if llmCalls.Load() != 7 {
		t.Fatalf("expected NoCache to execute all 3 chunk calls (total 7), got %d", llmCalls.Load())
	}
}

func TestCompileStreamUpdatesDiskCacheTrackedBytesOnOverwrite(t *testing.T) {
	isolateCompilerState(t)

	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); !stream {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"├─审核⇒主管批准\\n└─归档⇒记录审批人与时间\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer compiler.Close()

	prof := Profile{Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen"}
	if err := writeConfigFile(Config{
		ActiveProfile: "compiler",
		Profiles:      map[string]Profile{"compiler": prof},
	}); err != nil {
		t.Fatal(err)
	}

	source := "1. 审核阶段\n订单待审核时须由主管批准。\n\n2. 归档阶段\n审批完成后记录审批人与时间。"
	dialect, err := composeDialect("", nil, source)
	if err != nil {
		t.Fatal(err)
	}
	cacheKey := makeCacheKey(dialect, prof, source)

	// Seed an oversized entry that fails babelStructureIssues so compileStreamHandler overwrites the same key.
	staleCandidate := strings.Repeat("普通段落没有树形分支。", 40)
	cacheMutex.Lock()
	setDiskCacheEntryLocked(cacheKey, CacheEntry{
		Compiled:   staleCandidate,
		Model:      prof.Model,
		Mode:       dialect.Name,
		LastAccess: time.Now().Unix(),
	})
	beforeBytes := diskCacheTrackedBytes
	cacheMutex.Unlock()

	body, _ := json.Marshal(map[string]any{"text": source, "strict_gate": true})
	req := httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status=%d body=%s", rec.Code, rec.Body.String())
	}

	events := parseStreamEvents(t, rec.Body.String())
	sawResult := false
	for _, ev := range events {
		if ev.Event == "result" {
			sawResult = true
		}
	}
	if !sawResult {
		t.Fatalf("expected result event, got %+v", events)
	}

	cacheMutex.RLock()
	gotTracked := diskCacheTrackedBytes
	wantApprox := diskCacheApproxBytesLocked()
	gotEntry := diskCache[cacheKey]
	cacheMutex.RUnlock()
	if gotEntry.Compiled == staleCandidate || gotEntry.Compiled == "" {
		t.Fatalf("expected diskCache entry to be overwritten, got %q", gotEntry.Compiled)
	}
	if gotTracked == beforeBytes {
		t.Fatalf("diskCacheTrackedBytes stayed stale at %d after overwrite", gotTracked)
	}
	if gotTracked != wantApprox {
		t.Fatalf("diskCacheTrackedBytes=%d; want exact %d", gotTracked, wantApprox)
	}
}

func TestCompileStreamCallLLMContextCanceledAndReadErrorSanitized(t *testing.T) {
	t.Run("canceled context after SSE chunk returns ctx.Err", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		prof := Profile{Name: "c", APIKey: "k", BaseURL: srv.URL, Model: "m"}
		_, _, err := callLLMStreamContext(ctx, prof, "sys", "usr", 0.1, 0, func(string) {
			cancel()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})

	t.Run("abrupt SSE close returns read error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("ResponseWriter does not support Hijacker")
			}
			conn, buf, err := hj.Hijack()
			if err != nil {
				t.Fatal(err)
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: 500\r\n\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			_ = buf.Flush()
			_ = conn.Close()
		}))
		defer srv.Close()

		prof := Profile{Name: "c", APIKey: "k", BaseURL: srv.URL, Model: "m"}
		_, _, err := callLLMStreamContext(context.Background(), prof, "sys", "usr", 0.1, 0, nil)
		if err == nil {
			t.Fatal("expected error on truncated SSE stream, got nil")
		}
	})
}

func TestRunChunkedCompileValidatedPreservesBlankLineAndResetsChunk0OnFail(t *testing.T) {
	isolateCompilerState(t)

	t.Run("non-final unadopted fallback chunk preserves double-newline boundary", func(t *testing.T) {
		sec1 := "第一段完整要求：必须记录全部审计事件并保留原始时间戳。\n\n"
		sec2 := "第二段完整要求：所有异常都必须返回结构化错误码与上下文。"
		doc := sec1 + sec2

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				var payload map[string]string
				_ = json.Unmarshal([]byte(body.Messages[1].Content), &payload)
				if strings.Contains(payload["original"], "第一段完整要求") {
					writeModelContent(w, `{"pass":false,"missing":["lost audit detail"]}`)
					return
				}
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			if strings.Contains(body.Messages[1].Content, "第一段完整要求") {
				writeModelContent(w, "├块一: 记录事件")
				return
			}
			writeModelContent(w, "└块二: 返回结构化错误")
		}))
		defer srv.Close()

		p := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m", ValidationMode: "compare"}
		dialect := getDialect(defaultDialectName)
		out, err := compileChunkedValidated(context.Background(), CompileReq{
			Text:       doc,
			Strategy:   "deep",
			Verify:     true,
			StrictGate: false,
			NoCache:    true,
		}, p, p, p, dialect, "chunk-boundary-key", []string{sec1, sec2}, chunkStreamHooks{}, time.Now())
		if err != nil {
			t.Fatalf("compileChunkedValidated error: %v", err)
		}
		wantPrefix := "第一段完整要求：必须记录全部审计事件并保留原始时间戳。\n\n└块二: 返回结构化错误"
		if out.Compiled != wantPrefix {
			t.Fatalf("collapsed blank-line boundary:\ngot:  %q\nwant: %q", out.Compiled, wantPrefix)
		}
	})

	t.Run("chunk 0 live stream error resets before emitting chunk 1", func(t *testing.T) {
		sec1 := "第一块原文：包含重要前提条件与触发规则。"
		sec2 := "第二块原文：包含收尾验证步骤与输出格式。"
		doc := sec1 + "\n\n" + sec2

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			if strings.Contains(body.Messages[1].Content, "第一块原文") {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"chunk0-partial\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			writeModelContent(w, "└块二压缩")
		}))
		defer srv.Close()

		p := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m", ValidationMode: "compare"}
		dialect := getDialect(defaultDialectName)
		var mu sync.Mutex
		var events []string
		out, err := compileChunkedValidated(context.Background(), CompileReq{
			Text:       doc,
			Strategy:   "deep",
			Verify:     true,
			StrictGate: false,
			NoCache:    true,
		}, p, p, p, dialect, "chunk0-reset-key", []string{sec1, sec2}, chunkStreamHooks{
			onFirstDelta: func(d string) {
				mu.Lock()
				events = append(events, "delta:"+d)
				mu.Unlock()
			},
			onFirstReset: func() {
				mu.Lock()
				events = append(events, "reset")
				mu.Unlock()
			},
			onOrderedChunk: func(chunk string) {
				mu.Lock()
				events = append(events, "ordered:"+chunk)
				mu.Unlock()
			},
		}, time.Now())
		if err != nil {
			t.Fatalf("compileChunkedValidated error: %v", err)
		}
		if !strings.Contains(out.Compiled, "└块二压缩") {
			t.Fatalf("expected chunk 1 adopted in compiled output, got %q", out.Compiled)
		}
		resetIdx, orderedIdx := -1, -1
		for i, ev := range events {
			if ev == "reset" && resetIdx < 0 {
				resetIdx = i
			}
			if strings.HasPrefix(ev, "ordered:") && orderedIdx < 0 {
				orderedIdx = i
			}
		}
		if resetIdx < 0 || orderedIdx < 0 || resetIdx > orderedIdx {
			t.Fatalf("expected reset before ordered chunk 1 emission, got events=%v", events)
		}
		if events[orderedIdx] != "ordered:└块二压缩" {
			t.Fatalf("expected clean chunk 1 after reset without leading newline, got %q", events[orderedIdx])
		}
	})
}

func TestGenerateBabelCandidateStreamUnwrapsFenceAndNormalizesBullets(t *testing.T) {
	isolateCompilerState(t)

	t.Run("pass-1 dsl fence triggers reset and emits unwrapped delta", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"```dsl\\n状态=待审 ⇒ 主管批准\\n```\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer srv.Close()

		p := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m"}
		dialect := getDialect(defaultDialectName)
		var buf strings.Builder
		resets := 0
		cand, err := generateBabelCandidateStreamWithHint(context.Background(), p, dialect, "订单处于待审核状态时，必须由主管批准后才能继续处理。", "", streamHooks{
			onDelta: func(d string) { buf.WriteString(d) },
			onReset: func() { resets++; buf.Reset() },
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cand != "状态=待审 ⇒ 主管批准" {
			t.Fatalf("got candidate %q", cand)
		}
		if resets != 1 || buf.String() != cand {
			t.Fatalf("expected 1 reset replacing fence with %q, got resets=%d buf=%q", cand, resets, buf.String())
		}
	})

	t.Run("pass-1 markdown bullets normalize to babel tree without rewrite", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"- 第一项规则：必须校验请求签名\\n- 第二项规则：必须保留审计日志\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer srv.Close()

		p := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m"}
		dialect := getDialect(defaultDialectName)
		orig := "## 签名核验\n所有请求必须校验证书与签名完整性。\n\n## 日志留痕\n所有关键操作必须完整保留审计日志以便排查。"
		var buf strings.Builder
		resets := 0
		cand, err := generateBabelCandidateStreamWithHint(context.Background(), p, dialect, orig, "", streamHooks{
			onDelta: func(d string) { buf.WriteString(d) },
			onReset: func() { resets++; buf.Reset() },
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 pass without rewrite, got %d calls", calls.Load())
		}
		if !strings.Contains(cand, "├") || !strings.Contains(cand, "└") {
			t.Fatalf("expected normalized babel tree, got %q", cand)
		}
		if resets != 1 || buf.String() != cand {
			t.Fatalf("expected reset+delta with normalized tree, got resets=%d buf=%q", resets, buf.String())
		}
	})
}

func TestCallLLMStreamContextBoundsOversizedMalformedJSONResponse(t *testing.T) {
	isolateCompilerState(t)

	prefix := `{"choices":[],"debug":"Authorization: Bearer secret-stream-tok-123456","pad":"`
	boundaryPad := strings.Repeat("c", maxUpstreamErrorExcerptBytes-len(prefix)-2) + "文"
	oversized := prefix + boundaryPad + strings.Repeat("y", 512*1024) + `"}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(oversized))
	}))
	defer srv.Close()

	p := Profile{Name: "test", APIKey: "k", BaseURL: srv.URL, Model: "m"}
	start := time.Now()
	_, _, err := callLLMStreamContext(context.Background(), p, "sys", "user", 0.1, 0, nil)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "解析响应失败:") {
		t.Fatalf("expected parse error, got %v", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("truncated stream error message is not valid UTF-8")
	}
	if len(err.Error()) > maxUpstreamErrorExcerptBytes+128 {
		t.Fatalf("malformed stream JSON error exceeded bounded size: got %d bytes", len(err.Error()))
	}
	if strings.Contains(err.Error(), "secret-stream-tok-123456") {
		t.Fatalf("bearer secret in malformed stream JSON prefix was not redacted")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("oversized stream malformed JSON redaction took too long: %v", elapsed)
	}
}

func TestCompileStreamHandlerAutoChunksWithoutVerify(t *testing.T) {
	isolateCompilerState(t)

	var calls atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeModelContent(w, "├─条款⇒必须遵守\n└─校验⇒留痕")
	}))
	defer compiler.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen"},
	}}); err != nil {
		t.Fatal(err)
	}

	sec1 := "一、资格\n" + strings.Repeat("已签收未超过七天且未拆封可自助退款。\n", 28)
	sec2 := "二、审批与限流\n" + strings.Repeat("超过两千元禁止线上直接放款且每秒限流二十次。\n", 28)
	doc := sec1 + "\n" + sec2
	body, _ := json.Marshal(map[string]any{"text": doc, "strategy": "auto"})
	req := httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	events := parseStreamEvents(t, rec.Body.String())
	var gotResult map[string]any
	for _, ev := range events {
		if ev.Event == "error" {
			t.Fatalf("unexpected error event: %+v", ev.Data)
		}
		if ev.Event == "result" {
			gotResult = ev.Data
		}
	}
	if gotResult == nil {
		t.Fatalf("expected result event, got %+v", events)
	}
	if gotResult["strategy"] != "llm_parallel" {
		t.Fatalf("expected strategy=llm_parallel, got %v", gotResult["strategy"])
	}
	if calls.Load() < 2 {
		t.Fatalf("expected >=2 chunk compile calls, got %d", calls.Load())
	}
}
