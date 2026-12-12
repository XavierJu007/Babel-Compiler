package main

import (
	"bytes"
	"encoding/json"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAnalyzePromptStrategiesProtectedRatioAndBreakEven(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. Short prompt -> passthrough, 0 break-even turns
	shortRes, err := analyzePrompt("禁止删除线上订单，单笔退款>=500元必须双签。", "o200k_base", nil)
	if err != nil {
		t.Fatalf("analyze short: %v", err)
	}
	if shortRes.RecommendedStrategy != "passthrough" || shortRes.EstimatedBreakEvenTurns != 0 {
		t.Fatalf("expected passthrough / 0 break-even for short prompt, got %+v", shortRes)
	}

	// 2. Pretty JSON -> local_fast with immediate lossless token savings
	prettyJSON := "{\n  \"service\": \"refund\",\n  \"max_amount\": 2000,\n  \"required_headers\": [\n    \"Authorization\",\n    \"X-Request-Id\"\n  ]\n}"
	jsonRes, err := analyzePrompt(prettyJSON, "o200k_base", nil)
	if err != nil {
		t.Fatalf("analyze pretty json: %v", err)
	}
	if jsonRes.RecommendedStrategy != "local_fast" || !jsonRes.LocalFastChanged || jsonRes.LocalFastSavedTokens <= 0 {
		t.Fatalf("expected local_fast savings on pretty JSON, got %+v", jsonRes)
	}

	// 3. Prose with code fence & coding-agent triggers -> protected ratio > 0, coding-agent suggested
	agentPrompt := strings.Repeat("Always inspect callers and unit tests before modifying any public function signature or HTTP route. Never run git reset --hard or push --force without confirmation. Keep diffs minimal, preserve docstrings, never commit API keys or JWT tokens, and report exact test counts.\n", 2) +
		"```bash\ngo test ./babel-go -count=1 -v && go vet ./...\n```\n"
	prof := Profile{
		CompilerInputUSDPer1M:  0.14,
		CompilerOutputUSDPer1M: 0.28,
		ConsumerInputUSDPer1M:  3.0,
	}
	agentRes, err := analyzePrompt(agentPrompt, "o200k_base", &prof)
	if err != nil {
		t.Fatalf("analyze coding-agent: %v", err)
	}
	if agentRes.Language != "en" || agentRes.ProtectedTokens == 0 || agentRes.ProtectedRatio <= 0 {
		t.Fatalf("expected protected fence tokens counted, got %+v", agentRes)
	}
	if len(agentRes.SuggestedDomains) == 0 || agentRes.SuggestedDomains[0].Name != "coding-agent" {
		t.Fatalf("expected coding-agent suggestion, got %+v", agentRes.SuggestedDomains)
	}
	if agentRes.RecommendedStrategy != "llm_compile" || agentRes.EstimatedBreakEvenTurns < 1 {
		t.Fatalf("expected llm_compile with positive break-even turns, got %+v", agentRes)
	}

	// 4. Heavy literal/code prompt with tiny prose -> advises local/passthrough instead of burning LLM
	codeHeavy := "Intro:\n```json\n" + strings.Repeat("{\"id\":\"item-001\",\"count\":42,\"endpoint\":\"https://api.example.com/v1/orders\"}\n", 8) + "```\n"
	heavyRes, err := analyzePrompt(codeHeavy, "o200k_base", nil)
	if err != nil {
		t.Fatalf("analyze code-heavy: %v", err)
	}
	if heavyRes.RecommendedStrategy == "llm_compile" || heavyRes.ProtectedRatio < 0.65 {
		t.Fatalf("expected high protected ratio and non-LLM recommendation, got %+v", heavyRes)
	}

	// 5. deploy-canary-gate (literal + compact inline JSON dominated) -> passthrough pre-flight
	// while security-rbac-bounds & concurrency-lock-guard-en keep llm_compile.
	canaryGate := `Release Pipeline Gatekeeper: Deployment sequence is strictly staging -> canary -> production. Canary phase routes exactly 5% traffic for 20 minutes; automatic promotion to production requires HTTP 5xx error rate < 0.5% and p99 <= 450ms. If p99 > 450ms or error rate >= 0.5%, execute immediate rollback. Return JSON only: {"sequence":["staging","canary","production"],"canary_traffic_pct":5,"canary_minutes":20,"max_error_pct":0.5,"rollback_p99_ms":450}.`
	canaryRes, err := analyzePrompt(canaryGate, "o200k_base", nil)
	if err != nil {
		t.Fatalf("analyze deploy-canary-gate: %v", err)
	}
	if canaryRes.JSONRatio < 0.30 || canaryRes.ProtectedRatio < 0.60 || canaryRes.RecommendedStrategy != "passthrough" {
		t.Fatalf("expected deploy-canary-gate to measure literal/JSON dominated and recommend passthrough, got %+v", canaryRes)
	}

	autoResp, handledAuto, autoErr := tryFastCompileStrategy(CompileReq{Text: canaryGate, Strategy: "auto"}, Profile{TokenEncoding: "o200k_base"}, Dialect{Name: defaultDialectName})
	if autoErr != nil || !handledAuto || autoResp.Strategy != "passthrough" {
		t.Fatalf("expected strategy=auto to short-circuit deploy-canary-gate cleanly, got handled=%v err=%v resp=%+v", handledAuto, autoErr, autoResp)
	}
	if _, handledDeep, deepErr := tryFastCompileStrategy(CompileReq{Text: canaryGate, Strategy: "deep"}, Profile{TokenEncoding: "o200k_base"}, Dialect{Name: defaultDialectName}); deepErr != nil || handledDeep {
		t.Fatalf("expected strategy=deep to never short-circuit, got handled=%v err=%v", handledDeep, deepErr)
	}

	securityRBAC := `Security Access Controller Policy: Role admin always requires MFA (mfa_required: true) and hardware token FIDO2; role guest is strictly read-only. Maximum concurrent sessions per user is 5. After 3 consecutive failed password attempts, lock account for 15 minutes. Respond only in JSON: {"action":"DENY|ALLOW","lock_after_failures":3,"lock_minutes":15,"max_concurrent_sessions":5,"mfa_required":true}.`
	rbacRes, err := analyzePrompt(securityRBAC, "o200k_base", nil)
	if err != nil || rbacRes.RecommendedStrategy != "llm_compile" {
		t.Fatalf("expected compressible security-rbac-bounds to stay llm_compile, got err=%v %+v", err, rbacRes)
	}
	concurrencyLock := `Distributed Lock & Fencing Token Policy: All storage writes require a monotonically increasing fencing_token. Default lease_ttl_sec is 30 and renewal heartbeat_sec is 10. If incoming fencing_token < current_epoch_token, reject immediately with action="REJECT" and http_status=412 (Precondition Failed). Return pure JSON: {"action":"ALLOW|REJECT","http_status":200|412,"lease_ttl_sec":30,"heartbeat_sec":10}.`
	lockRes, err := analyzePrompt(concurrencyLock, "o200k_base", nil)
	if err != nil || lockRes.RecommendedStrategy != "llm_compile" {
		t.Fatalf("expected compressible concurrency-lock-guard-en to stay llm_compile, got err=%v %+v", err, lockRes)
	}
}

func TestCLIAnalyzeAndHTTPAnalyzeWithoutAPIKey(t *testing.T) {
	isolateDomainIntegration(t)
	_ = os.Remove(configPath())

	// Single positional input without any saved config or API key
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"analyze", "-encoding", "o200k_base", "-json",
		"Always inspect callers before editing any signature and never run git reset --hard without confirmation. Never commit API keys or JWT secrets.",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cli analyze exit=%d err=%s", code, stderr.String())
	}
	var cliOut PromptAnalysis
	if err := json.Unmarshal(stdout.Bytes(), &cliOut); err != nil {
		t.Fatalf("decode cli analyze json: %v\nraw=%s", err, stdout.String())
	}
	if cliOut.OriginalTokens <= 0 || cliOut.MeasurementEncoding != "o200k_base" {
		t.Fatalf("unexpected cli analysis metrics: %+v", cliOut)
	}

	// -glob batch analysis
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("<!-- strip comment -->\nAlways verify unit tests and inspect callers before modifying public functions and never leak secrets.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte("{\n  \"alpha\": 1,\n  \"beta\": 2\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"analyze", "-glob", filepath.Join(dir, "*"), "-encoding", "o200k_base", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cli analyze -glob exit=%d err=%s", code, stderr.String())
	}
	var batchOut struct {
		TotalFiles          int `json:"total_files"`
		TotalOriginalTokens int `json:"total_original_tokens"`
		TotalLocalFastSaved int `json:"total_local_fast_saved"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &batchOut); err != nil {
		t.Fatalf("decode glob json: %v\nraw=%s", err, stdout.String())
	}
	if batchOut.TotalFiles != 2 || batchOut.TotalOriginalTokens <= 0 || batchOut.TotalLocalFastSaved <= 0 {
		t.Fatalf("unexpected glob batch totals: %+v", batchOut)
	}

	// HTTP POST /api/analyze (loopback, 0 LLM calls)
	req := httptest.NewRequest(http.MethodPost, "/api/analyze", strings.NewReader(`{"text":"────────────────────────────────\n\nPlease note that   run full unit test suite and never commit secrets.","token_encoding":"o200k_base"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/analyze status=%d body=%s", rec.Code, rec.Body.String())
	}
	var httpOut PromptAnalysis
	if err := json.Unmarshal(rec.Body.Bytes(), &httpOut); err != nil {
		t.Fatalf("decode /api/analyze: %v", err)
	}
	if !httpOut.LocalFastChanged || httpOut.LocalFastSavedTokens <= 0 {
		t.Fatalf("expected lossless local preview in /api/analyze, got %+v", httpOut)
	}
}

func TestCLIAnalyzeBoundedRegularFileRejectsSymlinksAndOversizedFiles(t *testing.T) {
	isolateDomainIntegration(t)

	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(realFile, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(dir, "link.txt")
	if err := os.Symlink(realFile, linkFile); err != nil {
		t.Skipf("symlink unsupported in test environment: %v", err)
	}
	bigDir := t.TempDir()
	bigFile := filepath.Join(bigDir, "oversized.txt")
	if err := os.WriteFile(bigFile, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(bigFile, maxCLIGlobFileBytes+1); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"analyze -f symlink", []string{"analyze", "-f", linkFile}},
		{"analyze -f oversized", []string{"analyze", "-f", bigFile}},
		{"analyze -glob oversized", []string{"analyze", "-glob", filepath.Join(bigDir, "*.txt"), "-json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI(tc.args, strings.NewReader(""), true, &stdout, &stderr)
			if code == 0 {
				t.Fatalf("expected non-zero exit for %s, got 0 (stdout=%s stderr=%s)", tc.name, stdout.String(), stderr.String())
			}
		})
	}
}

func TestAnalyzePromptPrecomputedAndPathologicalJSONPrefix(t *testing.T) {
	isolateDomainIntegration(t)

	samples := []string{
		"Always verify invariants before editing any API route and never commit secrets.",
		strings.Join([]string{
			"---",
			"owner: ops",
			"---",
			"## Rules ##",
			"",
			"Please note that   every request must check `verifySig(req)`   in order to   avoid errors.",
			"```go",
			"func ok() bool { return true }",
			"```",
			`{"service": "orders", "max_retries": 3, "strict": true}`,
		}, "\n"),
		"\x1b[32m{\n  \"status\": \"ok\",\n  \"count\": 12\n}\x1b[0m",
	}

	for _, sample := range samples {
		res, err := analyzePrompt(sample, "o200k_base", nil)
		if err != nil {
			t.Fatalf("analyzePrompt failed: %v", err)
		}
		comp := measureLiteralComposition(sample, "o200k_base")
		_, _, localTok, localChanged := localCompressDeterministic(sample, "o200k_base", nil)
		if res.OriginalTokens != comp.OriginalTokens || res.ProtectedTokens != comp.ProtectedTokens || res.JSONTokens != comp.JSONTokens || res.ProseTokens != comp.ProseTokens {
			t.Fatalf("composition mismatch: analyze=%+v vs measureLiteralComposition=%+v", res, comp)
		}
		if res.LocalFastChanged != localChanged || (localChanged && res.LocalFastTokens != localTok) {
			t.Fatalf("local_fast mismatch: analyze=(%v,%d) vs localCompressDeterministic=(%v,%d)", res.LocalFastChanged, res.LocalFastTokens, localChanged, localTok)
		}
	}

	// Ensure valid JSON immediately following a >=maxJSONScanDepth unclosed prefix is still discovered.
	exact64 := strings.Repeat("{", maxJSONScanDepth) + `{"ok": true, "n": 1}`
	spans64 := findValidJSONSpansOutsideFences(exact64, nil, nil, 0)
	if len(spans64) != 1 || exact64[spans64[0][0]:spans64[0][1]] != `{"ok": true, "n": 1}` {
		t.Fatalf("expected valid JSON after %d unclosed '{' to be found, got %+v", maxJSONScanDepth, spans64)
	}

	deepBrackets := strings.Repeat("[\n", maxJSONScanDepth*2+5) + "note\n{\n  \"ok\": true,\n  \"count\": 2\n}\nend"
	compacted := compactEmbeddedJSONBlocks(deepBrackets)
	if !strings.Contains(compacted, `{"ok":true,"count":2}`) {
		t.Fatalf("expected embedded JSON after deep unclosed '[' prefix to compact, got %q", compacted)
	}
}

func BenchmarkAnalyzePrompt(b *testing.B) {
	doc := strings.Join([]string{
		"---",
		"owner:   platform-ops",
		"version: 2",
		"---",
		"",
		"## Deployment Rules ##",
		"",
		"Please note that   every request must check `verifySig(req)`   in order to   avoid errors.",
		"Run audit logs on a daily basis and keep p99 <= 450ms for https://api.example.com/v1/health.",
		"",
		"```go",
		"func check(id string) bool { return id != \"\" }",
		"```",
		"",
		`{"service": "orders", "max_retries": 3, "strict": true}`,
	}, "\n")
	doc = doc + "\n" + strings.Repeat("As a reminder,   verify checksum SHA256   prior to   deploying   at this point in time.\n", 4)
	prof := Profile{
		TokenEncoding:          "o200k_base",
		CompilerInputUSDPer1M:  0.14,
		CompilerOutputUSDPer1M: 0.28,
		ConsumerInputUSDPer1M:  3.0,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := analyzePrompt(doc, "o200k_base", &prof); err != nil {
			b.Fatal(err)
		}
	}
}

func isTechnicalProtectedTokenRef(token string) bool {
	if token == "" {
		return false
	}
	if strings.ContainsAny(token, "/\\") {
		if strings.HasPrefix(token, "/") && strings.Count(token, "/") == 1 && !strings.Contains(token, ".") {
			return false
		}
		return true
	}
	if strings.Contains(strings.Trim(token, "_"), "_") {
		return true
	}
	for i := 1; i < len(token); i++ {
		if token[i-1] >= 'a' && token[i-1] <= 'z' && token[i] >= 'A' && token[i] <= 'Z' {
			return true
		}
	}
	return false
}

func measureLiteralCompositionWithPrecomputedRegexRef(text, encoding string, origTok int, keepLocalMasks bool) (comp LiteralComposition, localMask []bool, fmEnd int, jsonSpans [][2]int) {
	if origTok <= 0 {
		return LiteralComposition{}, nil, 0, nil
	}
	baseMask, codeMask, fmEnd := buildLocalProtectionAndCodeMasks(text, true)
	jsonSpans = findValidJSONSpansOutsideFences(text, baseMask, codeMask, fmEnd)

	var protMask []bool
	if keepLocalMasks && len(baseMask) == len(text) {
		protMask = make([]bool, len(text))
		copy(protMask, baseMask)
	} else {
		protMask = baseMask
		if len(protMask) != len(text) {
			protMask = make([]bool, len(text))
		}
	}
	markMaskSpan(protMask, 0, fmEnd)

	var jsonMask []bool
	if len(jsonSpans) > 0 {
		jsonMask = make([]bool, len(text))
		for _, span := range jsonSpans {
			markMaskSpan(jsonMask, span[0], span[1])
			markMaskSpan(protMask, span[0], span[1])
		}
	}

	techMask := make([]bool, len(text))
	markTech := func(start, end int) {
		if maskHasAnyTrue(protMask, start, end) {
			return
		}
		markMaskSpan(techMask, start, end)
		markMaskSpan(protMask, start, end)
	}
	for _, loc := range technicalHeaderRegex.FindAllStringIndex(text, -1) {
		markTech(loc[0], loc[1])
	}
	for _, loc := range technicalCLIFlagRegex.FindAllStringSubmatchIndex(text, -1) {
		markTech(loc[2], loc[3])
	}
	for _, loc := range technicalTokenRegex.FindAllStringIndex(text, -1) {
		if loc[0] > 0 && isASCIIIdentifier(text[loc[0]-1]) {
			continue
		}
		if isTechnicalProtectedTokenRef(text[loc[0]:loc[1]]) {
			markTech(loc[0], loc[1])
		}
	}
	for _, loc := range analyzeAllCapsConstRE.FindAllStringIndex(text, -1) {
		markTech(loc[0], loc[1])
	}
	for _, loc := range analyzeNumThresholdRE.FindAllStringIndex(text, -1) {
		markTech(loc[0], loc[1])
	}

	codeTok := measureMaskTokens(text, codeMask, encoding)
	jsonTok := 0
	if len(jsonSpans) > 0 {
		jsonTok = measureMaskTokens(text, jsonMask, encoding)
	}
	techTok := measureMaskTokens(text, techMask, encoding)
	protTok := measureMaskTokens(text, protMask, encoding)

	if jsonTok > origTok {
		jsonTok = origTok
	}
	if codeTok > origTok {
		codeTok = origTok
	}
	if protTok > origTok {
		protTok = origTok
	}
	if techTok > protTok {
		techTok = protTok
	}
	proseTok := origTok - protTok
	protRatio := math.Round(float64(protTok)/float64(origTok)*1000.0) / 1000.0
	jsonRatio := math.Round(float64(jsonTok)/float64(origTok)*1000.0) / 1000.0
	comp = LiteralComposition{
		OriginalTokens:  origTok,
		ProtectedTokens: protTok,
		JSONTokens:      jsonTok,
		CodeTokens:      codeTok,
		TechnicalTokens: techTok,
		ProseTokens:     proseTok,
		ProtectedRatio:  protRatio,
		JSONRatio:       jsonRatio,
	}
	if keepLocalMasks {
		return comp, baseMask, fmEnd, jsonSpans
	}
	return comp, nil, fmEnd, nil
}

func TestAnalyzeMeasureLiteralCompositionDifferentialParity(t *testing.T) {
	assertParity := func(label, text string) {
		t.Helper()
		var gotSpans, wantSpans [][2]int
		scanTechnicalProtectedSpans(text, func(start, end int) {
			gotSpans = append(gotSpans, [2]int{start, end})
		})
		for _, loc := range technicalTokenRegex.FindAllStringIndex(text, -1) {
			if loc[0] > 0 && isASCIIIdentifier(text[loc[0]-1]) {
				continue
			}
			if isTechnicalProtectedTokenRef(text[loc[0]:loc[1]]) {
				wantSpans = append(wantSpans, [2]int{loc[0], loc[1]})
			}
		}
		if !reflect.DeepEqual(gotSpans, wantSpans) {
			t.Fatalf("span parity mismatch (%s) for %q:\n got=%v\nwant=%v", label, text, gotSpans, wantSpans)
		}

		checkSpans := func(name string, scan func(string, func(int, int)), want [][2]int) {
			t.Helper()
			var got [][2]int
			scan(text, func(s, e int) { got = append(got, [2]int{s, e}) })
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s span parity mismatch (%s) for %q:\n got=%v\nwant=%v", name, label, text, got, want)
			}
		}
		var wantHeaders, wantFlags, wantCaps, wantNums [][2]int
		for _, loc := range technicalHeaderRegex.FindAllStringIndex(text, -1) {
			wantHeaders = append(wantHeaders, [2]int{loc[0], loc[1]})
		}
		for _, loc := range technicalCLIFlagRegex.FindAllStringSubmatchIndex(text, -1) {
			wantFlags = append(wantFlags, [2]int{loc[2], loc[3]})
		}
		for _, loc := range analyzeAllCapsConstRE.FindAllStringIndex(text, -1) {
			wantCaps = append(wantCaps, [2]int{loc[0], loc[1]})
		}
		for _, loc := range analyzeNumThresholdRE.FindAllStringIndex(text, -1) {
			wantNums = append(wantNums, [2]int{loc[0], loc[1]})
		}
		checkSpans("header", scanTechnicalHeaderSpans, wantHeaders)
		checkSpans("cliflag", scanTechnicalCLIFlagSpans, wantFlags)
		checkSpans("allcaps", scanAnalyzeAllCapsConstSpans, wantCaps)
		checkSpans("numthreshold", scanAnalyzeNumThresholdSpans, wantNums)

		cnt, err := measureTokens(text, "o200k_base")
		if err != nil {
			t.Fatalf("measureTokens(%s): %v", label, err)
		}
		gotComp, gotMask, gotFM, gotJSON := measureLiteralCompositionWithPrecomputed(text, "o200k_base", cnt.Tokens, true)
		wantComp, wantMask, wantFM, wantJSON := measureLiteralCompositionWithPrecomputedRegexRef(text, "o200k_base", cnt.Tokens, true)
		if gotComp != wantComp || gotFM != wantFM || !reflect.DeepEqual(gotMask, wantMask) || !reflect.DeepEqual(gotJSON, wantJSON) {
			t.Fatalf("composition parity mismatch (%s):\n got=%+v fm=%d json=%v\nwant=%+v fm=%d json=%v",
				label, gotComp, gotFM, gotJSON, wantComp, wantFM, wantJSON)
		}
	}

	// 1. sys15 & coding-agent tool outputs
	assertParity("sys15", buildRealCodingAgentSystemPrompt())
	for _, h := range buildRealCodingAgentToolHistory() {
		assertParity("history-"+h.ID, h.Output)
	}

	// 2. Targeted edge cases (camelCase, snake_case, UPPER, versions, symbol/path spans, bilingual prose)
	edges := []string{
		"",
		"plain English prose with no technical identifiers.",
		"纯中文叙述，不包含任何英文标识符或路径。",
		"Validate user_id, userId, UPPER_CASE, _leading, trailing_, _both_, __, _a_b_, a__b.",
		"Binary units KiB MiB GiB TiB PiB vs KiB_1 MiB2 fooBar fooBar2.1 v2.1 TLS1.3.",
		"Paths /foo /foo. /a\\b /api/v1/users.,; /api/v1/users: 必须鉴权。 ./config.json ../shared/lib.go ~/bin/tool",
		"RelPaths src/main.go a/b.txt. a/b.txt./foo a/b.txt/foo C:\\app\\config.json c://foo and/or and/or_else",
		"Headers & flags X-Request-ID X-Goog-Api-Key --force-with-lease --count=1 p99 <= 450ms 5xx >= 0.5%",
		"Bilingual: 请调用/api/v1/users接口验证user_id和authToken，确保p99<=200ms且UPPER_CONST不变。",
		"Thresholds: <=-5ms >=10.5KiB != 100 req/s == 50元 < 3天 > 24小时 <= 60分钟 >= 30秒 != 5次 == 99USD <= 88CNY",
		"Numeric edges: 50% 50%a -50% -50%a 1.2a 100.5.6 <<=5 <>5 !=-1.2ms 4xx 4XX p95 P99 p1 p1000 foo100ms 1-2ms",
		"Consts & flags: AB ABC AB_1 _ABC ABC_ A1B X-A X-AB X-A-B --a --ab - --no-pager X-1-2",
	}
	for i, s := range edges {
		assertParity("edge-"+string(rune('0'+i%10)), s)
	}

	// 3. 2,000+ fuzzed/bilingual strings
	rng := rand.New(rand.NewSource(20261212))
	tokens := []string{
		"a", "B", "0", "9", "_", ".", "-", "/", "\\", ":", "~", "+", "?", "=", "&", "#", ",", ";", " ", "\n",
		"<", ">", "!", "%", "p", "P", "x", "X",
		"中", "文", "接口", "验证", "元", "天", "小时", "分钟", "秒", "次", "req/s",
		"v2.1", "fooBar2.1", "TLS1.3", "://", "./", "../", "~/", "X-", "--",
		"KiB", "MiB", "GiB", "USD", "CNY", "user_id", "userId", "UPPER_CASE", "p99<=450ms", "`code`", `{"k":1}`,
	}
	for iter := 0; iter < 2000; iter++ {
		var b strings.Builder
		parts := 3 + rng.Intn(28)
		for k := 0; k < parts; k++ {
			b.WriteString(tokens[rng.Intn(len(tokens))])
		}
		assertParity("fuzz", b.String())
	}
}
