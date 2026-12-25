package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestProxySessionsRecordSnapshotHealthAndAPI(t *testing.T) {
	isolateProxyState(t)
	resetProxySessionTracker()
	t.Cleanup(resetProxySessionTracker)

	const authToken = "sessions-api-secret-token"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)

	// 1. Auth gate: missing or invalid token -> 401.
	recUnauth := httptest.NewRecorder()
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	handleAPISessions(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth token, got %d", recUnauth.Code)
	}

	// 2. Method gate: POST -> 405 with Allow: GET and Cache-Control: no-store.
	recPost := httptest.NewRecorder()
	reqPost := httptest.NewRequest(http.MethodPost, "/api/sessions", nil)
	reqPost.Header.Set("X-Babel-Auth-Token", authToken)
	handleAPISessions(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST, got %d", recPost.Code)
	}
	if recPost.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("expected Allow: GET, got %q", recPost.Header().Get("Allow"))
	}
	if recPost.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", recPost.Header().Get("Cache-Control"))
	}

	// 3. Invalid range -> 400.
	recBadRange := httptest.NewRecorder()
	reqBadRange := httptest.NewRequest(http.MethodGet, "/api/sessions?range=90d", nil)
	reqBadRange.Header.Set("Authorization", "Bearer "+authToken)
	handleAPISessions(recBadRange, reqBadRange)
	if recBadRange.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid range, got %d", recBadRange.Code)
	}

	// 4. Empty state returns valid 200 JSON with non-null sessions: [].
	recEmpty := httptest.NewRecorder()
	reqEmpty := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	reqEmpty.Header.Set("X-Babel-Auth-Token", authToken)
	handleAPISessions(recEmpty, reqEmpty)
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("expected 200 on empty GET, got %d body=%s", recEmpty.Code, recEmpty.Body.String())
	}
	if !strings.Contains(recEmpty.Body.String(), `"sessions":[]`) {
		t.Fatalf("expected non-null empty sessions array, got %s", recEmpty.Body.String())
	}

	// 5. Record turns across two sessions (one critical, one ok with secret-redacted metadata) + zero-FP fallback.
	fp1 := sha256.Sum256([]byte("claude-session-1"))
	recordProxySessionTurn(fp1, "Claude Code", "anthropic", "claude-sonnet-4-5", 160000, 150000, 10000, 100000, 0.03, false, false, "adopted")
	recordProxySessionTurn(fp1, "Claude Code", "anthropic", "claude-sonnet-4-5", 190000, 175000, 15000, 120000, 0.045, false, true, "adopted")

	fp2 := sha256.Sum256([]byte("codex-session-2"))
	recordProxySessionTurn(fp2, "Codex sk-1234567890abcdef1234567890abcdef", "responses", "gpt-5", 40000, 32000, 8000, 0, 0.012, true, false, "adopted")

	// Zero-fingerprint fallback still produces a valid 12-hex SHA-256 ID.
	recordProxySessionTurn([32]byte{}, "Gemini CLI", "gemini", "gemini-2.5-pro", 20000, 18000, 2000, 0, 0.002, false, false, "adopted")

	// 6. Healthz summary hook adds active_sessions and session_watermark_alerts.
	health := map[string]any{"status": "ok"}
	applySessionHealthSummary(health)
	if gotActive, _ := health["active_sessions"].(int); gotActive != 3 {
		t.Fatalf("health active_sessions = %v, want 3", health["active_sessions"])
	}
	if gotAlerts, _ := health["session_watermark_alerts"].(int); gotAlerts != 1 {
		t.Fatalf("health session_watermark_alerts = %v, want 1", health["session_watermark_alerts"])
	}
	// Nil map safety.
	applySessionHealthSummary(nil)

	// 7. GET /api/sessions?range=1h returns structured report with redacted client & 12-hex session IDs.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions?range=1h", nil)
	req.Header.Set("Authorization", "Bearer "+authToken)
	handleAPISessions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	if !strings.Contains(rec.Header().Get("Vary"), "X-Babel-Auth-Token") {
		t.Fatalf("expected Vary header, got %q", rec.Header().Get("Vary"))
	}
	if strings.Contains(rec.Body.String(), "sk-1234567890abcdef1234567890abcdef") {
		t.Fatalf("secret leaked into /api/sessions response: %s", rec.Body.String())
	}

	var rep telemetry.SessionReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode SessionReport: %v", err)
	}
	if rep.Range != "1h" || rep.SessionsTotal != 3 || rep.ActiveSessions != 3 || rep.WatermarkAlerts != 1 {
		t.Fatalf("unexpected report header: %+v", rep)
	}

	wantID1 := telemetry.FormatSessionID(fp1)
	found1 := false
	for _, s := range rep.Sessions {
		if len(s.SessionID) != 12 {
			t.Fatalf("expected 12-hex session_id, got %q", s.SessionID)
		}
		if s.SessionID == wantID1 {
			found1 = true
			if s.WatermarkLevel != telemetry.WatermarkCritical || s.Turns != 2 || s.GuardAlertTurns != 1 {
				t.Fatalf("unexpected session 1 summary: %+v", s)
			}
		}
	}
	if !found1 {
		t.Fatalf("session %s not found in report", wantID1)
	}

	// 8. Reset clears state cleanly.
	resetProxySessionTracker()
	afterReset, err := snapshotSessionReport("24h")
	if err != nil {
		t.Fatalf("snapshotSessionReport after reset: %v", err)
	}
	if afterReset.SessionsTotal != 0 {
		t.Fatalf("expected 0 sessions after reset, got %d", afterReset.SessionsTotal)
	}
}

func TestProxySessionsURLSecretRedactionAndNosniff(t *testing.T) {
	isolateProxyState(t)
	resetProxySessionTracker()
	t.Cleanup(resetProxySessionTracker)
	t.Setenv("BABEL_AUTH_TOKEN", "sess-nosniff-tok")

	// 1. Direct X-Content-Type-Options: nosniff on 401 and 200.
	rec401 := httptest.NewRecorder()
	handleAPISessions(rec401, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	if rec401.Code != http.StatusUnauthorized || rec401.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected 401 + nosniff, got code=%d header=%q", rec401.Code, rec401.Header().Get("X-Content-Type-Options"))
	}

	// 2. P1-6: URL userinfo and query secrets in clientName and model must be scrubbed.
	fp := sha256.Sum256([]byte("url-secret-session"))
	recordProxySessionTurn(
		fp,
		"Client https://alice:superpass99@relay.invalid/v1?api_key=clientQuerySecret",
		"openai",
		"gpt-5 https://bob:modelpass88@host.invalid/m?token=modelQuerySecret",
		4000, 3500, 500, 0, 0.01, false, false, "adopted",
	)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions?range=1h", nil)
	req.Header.Set("X-Babel-Auth-Token", "sess-nosniff-tok")
	handleAPISessions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions status=%d", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options: nosniff, got %q", rec.Header().Get("X-Content-Type-Options"))
	}
	body := rec.Body.String()
	for _, secret := range []string{"superpass99", "clientQuerySecret", "modelpass88", "modelQuerySecret"} {
		if strings.Contains(body, secret) {
			t.Fatalf("URL secret %q leaked into /api/sessions: %s", secret, body)
		}
	}
}

func TestProxySessionPassthroughFingerprintParityAndDistinctness(t *testing.T) {
	cases := []struct {
		name       string
		proto      string
		routeProto string
		kind       protocol.Kind
		path       string
		bodyA      string
		bodyATurn2 string
		bodyB      string
	}{
		{
			name:       "openai_chat",
			proto:      "openai",
			routeProto: "openai",
			kind:       protocol.KindOpenAI,
			path:       "/v1/chat/completions",
			bodyA:      `{"model":"gpt-4o","messages":[{"role":"system","content":"Sys Alpha"},{"role":"user","content":"First user Alpha"}]}`,
			bodyATurn2: `{"model":"gpt-4o","messages":[{"role":"system","content":"Sys Alpha"},{"role":"user","content":"First user Alpha"},{"role":"assistant","content":"ok"},{"role":"user","content":"Followup turn 2"}]}`,
			bodyB:      `{"model":"gpt-4o","messages":[{"role":"system","content":"Sys Beta"},{"role":"user","content":"First user Beta"}]}`,
		},
		{
			name:       "anthropic",
			proto:      "anthropic",
			routeProto: "anthropic",
			kind:       protocol.KindAnthropic,
			path:       "/v1/messages",
			bodyA:      `{"model":"claude-sonnet-4-5","system":"Anthropic sys A","messages":[{"role":"user","content":[{"type":"text","text":"Task A"}]}]}`,
			bodyATurn2: `{"model":"claude-sonnet-4-5","system":"Anthropic sys A","messages":[{"role":"user","content":[{"type":"text","text":"Task A"}]},{"role":"assistant","content":"done"},{"role":"user","content":"Task A step 2"}]}`,
			bodyB:      `{"model":"claude-sonnet-4-5","system":"Anthropic sys B","messages":[{"role":"user","content":[{"type":"text","text":"Task B"}]}]}`,
		},
		{
			name:       "responses_with_cache_key",
			proto:      "openai",
			routeProto: "responses",
			kind:       protocol.KindResponses,
			path:       "/v1/responses",
			bodyA:      `{"model":"gpt-5","prompt_cache_key":"sess-key-alpha","instructions":"Inst A","input":[{"type":"message","role":"user","content":"Hello A"}]}`,
			bodyATurn2: `{"model":"gpt-5","prompt_cache_key":"sess-key-alpha","instructions":"Inst A","input":[{"type":"message","role":"user","content":"Hello A"},{"type":"message","role":"assistant","content":"Hi"},{"type":"message","role":"user","content":"More A"}]}`,
			bodyB:      `{"model":"gpt-5","prompt_cache_key":"sess-key-beta","instructions":"Inst A","input":[{"type":"message","role":"user","content":"Hello A"}]}`,
		},
		{
			name:       "gemini",
			proto:      "gemini",
			routeProto: "gemini",
			kind:       protocol.KindGemini,
			path:       "/v1beta/models/gemini-2.5-pro:generateContent",
			bodyA:      `{"systemInstruction":{"parts":[{"text":"Gem Sys A"}]},"contents":[{"role":"user","parts":[{"text":"Gem User A"}]}]}`,
			bodyATurn2: `{"systemInstruction":{"parts":[{"text":"Gem Sys A"}]},"contents":[{"role":"user","parts":[{"text":"Gem User A"}]},{"role":"model","parts":[{"text":"Ans"}]},{"role":"user","parts":[{"text":"Gem Turn 2"}]}]}`,
			bodyB:      `{"systemInstruction":{"parts":[{"text":"Gem Sys B"}]},"contents":[{"role":"user","parts":[{"text":"Gem User B"}]}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inspA, okA := inspectPassthroughPayload(context.Background(), []byte(tc.bodyA), tc.proto, tc.kind, tc.path, "o200k_base")
			if !okA {
				t.Fatalf("inspectPassthroughPayload(bodyA) returned ok=false")
			}
			inspA2, okA2 := inspectPassthroughPayload(context.Background(), []byte(tc.bodyATurn2), tc.proto, tc.kind, tc.path, "o200k_base")
			if !okA2 {
				t.Fatalf("inspectPassthroughPayload(bodyATurn2) returned ok=false")
			}
			inspB, okB := inspectPassthroughPayload(context.Background(), []byte(tc.bodyB), tc.proto, tc.kind, tc.path, "o200k_base")
			if !okB {
				t.Fatalf("inspectPassthroughPayload(bodyB) returned ok=false")
			}

			payA, err := decodeProxyPayload([]byte(tc.bodyA))
			if err != nil {
				t.Fatalf("decode bodyA: %v", err)
			}
			payB, err := decodeProxyPayload([]byte(tc.bodyB))
			if err != nil {
				t.Fatalf("decode bodyB: %v", err)
			}

			fastFPA := computeProxySessionFingerprint(tc.routeProto, inspA.upstreamModel, nil, true, inspA)
			fullFPA := computeGuardSessionFingerprint(tc.routeProto, inspA.upstreamModel, payA)
			if fastFPA != fullFPA {
				t.Fatalf("fast passthrough FP != full decoded FP for %s: %x != %x", tc.name, fastFPA[:6], fullFPA[:6])
			}

			fastFPA2 := computeProxySessionFingerprint(tc.routeProto, inspA2.upstreamModel, nil, true, inspA2)
			if fastFPA2 != fastFPA {
				t.Fatalf("turn 2 changed passthrough FP for %s: %x != %x", tc.name, fastFPA2[:6], fastFPA[:6])
			}

			fastFPB := computeProxySessionFingerprint(tc.routeProto, inspB.upstreamModel, nil, true, inspB)
			fullFPB := computeGuardSessionFingerprint(tc.routeProto, inspB.upstreamModel, payB)
			if fastFPB != fullFPB {
				t.Fatalf("fast passthrough FP B != full decoded FP B: %x != %x", fastFPB[:6], fullFPB[:6])
			}
			if fastFPA == fastFPB {
				t.Fatalf("distinct concurrent passthrough sessions collapsed onto identical FP %x", fastFPA[:6])
			}
		})
	}
}

func TestProxySessionFidelityEndToEndGuardBlockDryRunZeroSaveCostAndPassthrough(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxySessionTracker()
	t.Cleanup(resetProxySessionTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	// Mock OpenAI upstream returning usage.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":10,"total_tokens":1210}}`))
	}))
	defer upstream.Close()

	// Mock compiler that returns slightly longer output (so compilation fails gain check => 0 saved tokens, >0 compiler cost).
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"comp-1","choices":[{"message":{"role":"assistant","content":"This compiled output is deliberately longer than the original prompt so babel rejects it with zero savings while still incurring compiler operating cost."}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`))
	}))
	defer compiler.Close()

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:                   "main",
				BaseURL:                compiler.URL,
				APIKey:                 "test-compiler-key",
				Model:                  "deepseek-chat",
				UpstreamOpenAI:         upstream.URL,
				TokenEncoding:          "o200k_base",
				ConsumerInputUSDPer1M:  5.0,
				CompilerInputUSDPer1M:  1.0,
				CompilerOutputUSDPer1M: 2.0,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}
	mux := newServerMux()

	// 1. Two concurrent passthrough sessions on the same (openai, gpt-4o) must NOT collapse into one session_id.
	proxyPolicyMu.Lock()
	proxyMode = telemetry.ProxyModePassthrough
	proxyPolicyMu.Unlock()
	for _, body := range []string{
		`{"model":"gpt-4o","messages":[{"role":"system","content":"Project Alpha rules"},{"role":"user","content":"Explain alpha module"}]}`,
		`{"model":"gpt-4o","messages":[{"role":"system","content":"Project Beta rules"},{"role":"user","content":"Explain beta module"}]}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer user-key")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("passthrough status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	proxyPolicyMu.Lock()
	proxyMode = telemetry.ProxyModeActive
	proxyPolicyMu.Unlock()
	repPT, err := snapshotSessionReport("1h")
	if err != nil {
		t.Fatalf("snapshotSessionReport(passthrough): %v", err)
	}
	if repPT.SessionsTotal != 2 {
		t.Fatalf("expected 2 distinct passthrough sessions, got %d (%+v)", repPT.SessionsTotal, repPT.Sessions)
	}

	// 2. Dry-run requests must NOT pollute live SessionTracker at all.
	resetProxySessionTracker()
	dryBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("Please summarize this repeated verbose text carefully. ", 30) + `"}]}`
	reqDry := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(dryBody))
	reqDry.Header.Set("Authorization", "Bearer user-key")
	reqDry.Header.Set("Content-Type", "application/json")
	reqDry.Header.Set("X-Babel-Dry-Run", "1")
	recDry := httptest.NewRecorder()
	mux.ServeHTTP(recDry, reqDry)
	if recDry.Code != http.StatusOK {
		t.Fatalf("dry_run status=%d body=%s", recDry.Code, recDry.Body.String())
	}
	repDry, err := snapshotSessionReport("1h")
	if err != nil {
		t.Fatalf("snapshotSessionReport(dry_run): %v", err)
	}
	if repDry.SessionsTotal != 0 {
		t.Fatalf("dry_run polluted live sessions: got %d sessions (%+v)", repDry.SessionsTotal, repDry.Sessions)
	}

	// 3. Zero-saving turn with compiler cost must subtract compiler cost from session NetSavedUSD (negative USD).
	resetProxySessionTracker()
	zeroSaveBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("Investigate architecture details for zero-saving cost accounting. ", 12) + `"}]}`
	reqZero := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(zeroSaveBody))
	reqZero.Header.Set("Authorization", "Bearer user-key")
	reqZero.Header.Set("Content-Type", "application/json")
	reqZero.Header.Set("X-Babel-Local-Fast", "0")
	reqZero.Header.Set("X-Babel-Compile-Budget-Ms", "5000")
	recZero := httptest.NewRecorder()
	mux.ServeHTTP(recZero, reqZero)
	if recZero.Code != http.StatusOK {
		t.Fatalf("zero-save live status=%d body=%s", recZero.Code, recZero.Body.String())
	}
	repZero, err := snapshotSessionReport("1h")
	if err != nil {
		t.Fatalf("snapshotSessionReport(zero-save): %v", err)
	}
	if repZero.SessionsTotal != 1 {
		t.Fatalf("expected 1 session after zero-save turn, got %d", repZero.SessionsTotal)
	}
	if repZero.Sessions[0].TotalSavedTokens != 0 {
		t.Fatalf("expected 0 saved tokens on rejected compile, got %d", repZero.Sessions[0].TotalSavedTokens)
	}
	if repZero.Sessions[0].NetSavedUSD >= 0 {
		t.Fatalf("expected negative NetSavedUSD reflecting compiler cost on 0-saving turn, got %.6f", repZero.Sessions[0].NetSavedUSD)
	}

	// 4. Guardrail 429 hard-block must record a guardrail_blocked turn on the same session without masking LatestContextTokens.
	hardStop := true
	tinyBudget := 0.0001
	if _, _, err := proxyGuardrails.updateConfig(&guardrailConfigPatch{
		HourlyBudgetUSD: &tinyBudget,
		BudgetHardStop:  &hardStop,
	}, nil, false); err != nil {
		t.Fatalf("configure budget hard-stop: %v", err)
	}
	// Step 3 already recorded >$0.006 live spend in costLedger, exceeding tinyBudget ($0.0001).

	reqBlock := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(zeroSaveBody))
	reqBlock.Header.Set("Authorization", "Bearer user-key")
	reqBlock.Header.Set("Content-Type", "application/json")
	recBlock := httptest.NewRecorder()
	mux.ServeHTTP(recBlock, reqBlock)
	if recBlock.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 guardrail hard-block, got %d body=%s", recBlock.Code, recBlock.Body.String())
	}
	repAfterBlock, err := snapshotSessionReport("1h")
	if err != nil {
		t.Fatalf("snapshotSessionReport(after block): %v", err)
	}
	if repAfterBlock.SessionsTotal != 1 {
		t.Fatalf("expected 429 hard-block to attach to existing session, got %d sessions", repAfterBlock.SessionsTotal)
	}
	s := repAfterBlock.Sessions[0]
	if s.GuardAlertTurns != 1 {
		t.Fatalf("expected GuardAlertTurns=1 after 429 hard-block, got %d", s.GuardAlertTurns)
	}
	if s.LatestContextTokens != 1200 {
		t.Fatalf("expected LatestContextTokens=1200 preserved after 429 hard-block, got %d", s.LatestContextTokens)
	}
	if len(s.Points) != 2 || s.Points[1].Outcome != "guardrail_blocked" || !s.Points[1].GuardAlert || s.Points[1].OrigTokens != 0 {
		t.Fatalf("unexpected points after 429 hard-block: %+v", s.Points)
	}
}

func TestTranslatePrecompiledProjectRuleSkeletonMetadata(t *testing.T) {
	isolateProxyState(t)
	clearProxyLogs()

	blk := proxyTextBlock{
		role:                 "tool_result",
		text:                 strings.Repeat("func example(a int) int { return a + 1 }\n", 20),
		precompiled:          "func example(a int) int",
		precompiledOrigTok:   220,
		precompiledCompTok:   12,
		precompiledDistilled: true,
		precompiledStrategy:  "project_rule_skeleton",
	}
	res := translatePrecompiledToolResultBlockContext(
		context.Background(),
		"anthropic",
		blk,
		Profile{Name: "main", TokenEncoding: "o200k_base"},
		Dialect{Name: "concise"},
		[]string{"code"},
		false,
	)
	if res.reasonCode != telemetry.ReasonAdoptedDistill {
		t.Fatalf("reasonCode = %q, want %q", res.reasonCode, telemetry.ReasonAdoptedDistill)
	}
	if res.validationMethod != "local_distill" {
		t.Fatalf("validationMethod = %q, want local_distill", res.validationMethod)
	}
	if res.strategy != "project_rule_skeleton" {
		t.Fatalf("strategy = %q, want project_rule_skeleton", res.strategy)
	}
	logs, _, _ := queryProxyLogs("", "", 1, 10, false)
	if len(logs) == 0 {
		t.Fatalf("expected ProxyLog entry for project_rule_skeleton")
	}
	entry := logs[0]
	wantReason := "项目规则结构骨架蒸馏（<1ms），按 .babelrules.json 压缩为代码骨架"
	if entry.Reason != wantReason {
		t.Fatalf("ProxyLog.Reason = %q, want %q", entry.Reason, wantReason)
	}
	if entry.ValidationMethod != "local_distill" {
		t.Fatalf("ProxyLog.ValidationMethod = %q, want local_distill", entry.ValidationMethod)
	}
}
