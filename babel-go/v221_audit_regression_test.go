package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
	"github.com/XavierJu007/Babel-Compiler/internal/pipeline"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestV221MultiInstanceSubprocessHelper(t *testing.T) {
	mode := strings.TrimSpace(os.Getenv("BABEL_V221_HELPER_MODE"))
	if mode == "" {
		return
	}
	if mode == "wrap_client" || (mode == "wrap_or_client" && strings.TrimSpace(os.Getenv("BABEL_PROXY_URL")) != "") {
		baseURL := strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
		if baseURL == "" {
			os.Exit(2)
		}
		payload := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello from ephemeral wrap"}]}`
		req, err := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", strings.NewReader(payload))
		if err != nil {
			os.Exit(3)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer client-key")
		client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 5 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			os.Exit(4)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(5)
		}
		os.Exit(0)
	}

	var args []string
	if rawArgs := os.Getenv("BABEL_V221_HELPER_ARGS"); rawArgs != "" {
		_ = json.Unmarshal([]byte(rawArgs), &args)
	}
	code := runCLI(args, strings.NewReader(""), false, os.Stdout, os.Stderr)
	os.Exit(code)
}

func startV221SubprocessServer(t *testing.T, homeDir string, args ...string) (addr string, pid int, stop func()) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	encodedArgs, _ := json.Marshal(args)
	cmd := exec.Command(exe, "-test.run=^TestV221MultiInstanceSubprocessHelper$")
	var outBuf bytes.Buffer
	var muOut syncBuffer
	cmd.Stdout = &muOut
	cmd.Stderr = &outBuf
	cmd.Env = append(os.Environ(),
		"HOME="+homeDir,
		"USERPROFILE="+homeDir,
		"BABEL_V221_HELPER_MODE=serve",
		"BABEL_V221_HELPER_ARGS="+string(encodedArgs),
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start subprocess %v: %v", args, err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		txt := muOut.String()
		for _, line := range strings.Split(txt, "\n") {
			if idx := strings.Index(line, "http://127.0.0.1:"); idx >= 0 {
				raw := strings.TrimSpace(line[idx:])
				if end := strings.Index(raw, "/healthz"); end > 0 {
					addr = strings.TrimPrefix(raw[:end], "http://")
					break
				}
			}
		}
		if addr != "" {
			resp, err := (&http.Client{Timeout: 500 * time.Millisecond}).Get("http://" + addr + "/healthz")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
			addr = ""
		}
		time.Sleep(25 * time.Millisecond)
	}
	if addr == "" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("subprocess failed to become healthy: stdout=%s stderr=%s", muOut.String(), outBuf.String())
	}

	return addr, cmd.Process.Pid, func() {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/api/shutdown", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestV221_P102_MultiInstancePersistenceOwnershipAndIsolation(t *testing.T) {
	homeDir := t.TempDir()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-p102","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23}}`))
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}
	cfgBytes, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(filepath.Join(homeDir, ".babel_config.json"), cfgBytes, 0600); err != nil {
		t.Fatalf("write .babel_config.json: %v", err)
	}

	// Start primary daemon A sharing homeDir.
	addrA, pidA, stopA := startV221SubprocessServer(t, homeDir, "-serve", "127.0.0.1:0")
	cleanedA := false
	defer func() {
		if !cleanedA {
			stopA()
		}
	}()

	// Start secondary daemon B sharing the same homeDir -> must degrade to secondary_readonly.
	addrB, _, stopB := startV221SubprocessServer(t, homeDir, "-serve", "127.0.0.1:0")
	cleanedB := false
	defer func() {
		if !cleanedB {
			stopB()
		}
	}()

	fetchHealth := func(addr string) map[string]any {
		t.Helper()
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + addr + "/healthz")
		if err != nil {
			t.Fatalf("GET /healthz %s: %v", addr, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode /healthz: %v", err)
		}
		return out
	}

	hA := fetchHealth(addrA)
	phA, _ := hA["persistence_health"].(map[string]any)
	if phA["mode"] != persistenceModePrimaryOwner || phA["writable"] != true {
		t.Fatalf("primary A expected mode=primary_owner writable=true, got %+v", phA)
	}

	hB := fetchHealth(addrB)
	phB, _ := hB["persistence_health"].(map[string]any)
	if phB["mode"] != persistenceModeSecondaryReadonly || phB["writable"] != false {
		t.Fatalf("secondary B expected mode=secondary_readonly writable=false, got %+v", phB)
	}
	if int(phB["owner_pid"].(float64)) != pidA {
		t.Fatalf("secondary B expected owner_pid=%d, got %v", pidA, phB["owner_pid"])
	}

	sendOpenAIReq := func(addr, prompt string) {
		t.Helper()
		body := fmt.Sprintf(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":%q}]}`, prompt)
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer client-key")
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", addr, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s unexpected status %d", addr, resp.StatusCode)
		}
	}

	// Send 2 requests to A, 1 request to B.
	sendOpenAIReq(addrA, "primary-request-1")
	sendOpenAIReq(addrA, "primary-request-2")
	sendOpenAIReq(addrB, "secondary-request-1")

	// Also run an ephemeral `babel wrap` subprocess with session override while A holds the lock.
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	wrapChildArgs, _ := json.Marshal([]string{"wrap", "-dry-run", "--", exe, "-test.run=^TestV221MultiInstanceSubprocessHelper$"})
	wrapCmd := exec.Command(exe, "-test.run=^TestV221MultiInstanceSubprocessHelper$")
	wrapCmd.Env = append(os.Environ(),
		"HOME="+homeDir,
		"USERPROFILE="+homeDir,
		"BABEL_LANG=zh",
		"BABEL_V221_HELPER_MODE=wrap_or_client",
		"BABEL_V221_HELPER_ARGS="+string(wrapChildArgs),
	)
	wrapOut, wrapRunErr := wrapCmd.CombinedOutput()
	if wrapRunErr != nil {
		t.Fatalf("ephemeral wrap run failed: %v\noutput:\n%s", wrapRunErr, string(wrapOut))
	}
	if !strings.Contains(string(wrapOut), "账本隔离:仅内存") {
		t.Fatalf("expected ephemeral wrap banner to disclose isolated non-persistent scope, got:\n%s", string(wrapOut))
	}

	// Send 3rd request to A, then stop B FIRST and verify A's 3rd request persists cleanly after A stops without B overwriting it.
	sendOpenAIReq(addrA, "primary-request-3")
	stopB()
	cleanedB = true
	stopA()
	cleanedA = true

	// Verify ~/.babel_ledger.json contains all 3 requests from primary A (and was NOT overwritten by B or ephemeral wrap).
	ledgerData, err := os.ReadFile(filepath.Join(homeDir, ".babel_ledger.json"))
	if err != nil {
		t.Fatalf("read .babel_ledger.json: %v", err)
	}
	var persisted struct {
		Entries []struct {
			Mode string `json:"mode"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(ledgerData, &persisted); err != nil {
		t.Fatalf("unmarshal .babel_ledger.json: %v", err)
	}
	if len(persisted.Entries) != 3 {
		t.Fatalf("expected 3 primary ledger entries (never overwritten by secondary/ephemeral), got %d (%+v)", len(persisted.Entries), persisted.Entries)
	}
	for i, e := range persisted.Entries {
		if e.Mode != "live" {
			t.Fatalf("entry %d expected live primary entry, got mode=%q", i, e.Mode)
		}
	}
}


func TestV221_P101_DistillHonestyJSONAdmissionAndLocalDistillEvidence(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	// 1. A 30-key business JSON object (no collapsible arrays) with late-alphabet keys and >260-char values
	// MUST NOT drop keys or truncate strings in deterministic distillation; lossless fallback preserves every key & value!
	bizObj := make(map[string]any, 30)
	for i := 0; i < 24; i++ {
		bizObj[fmt.Sprintf("alpha_%02d_metric", i)] = fmt.Sprintf("value-%02d-", i) + strings.Repeat("x", 80)
	}
	longResult := "CRITICAL_BUSINESS_RESULT_" + strings.Repeat("ok_", 110) + "_END_MARKER"
	bizObj["result"] = longResult
	bizObj["status"] = "failed"
	bizObj["test_failures"] = []any{"pkg/auth_test.go:TestStrictToken"}
	bizObj["warnings"] = "migration_v3_pending_final_verification"
	bizObj["yaml_anchor"] = "kept_late_key"
	bizObj["z_final_checksum"] = "sha256:9f86d081884c7d659a2feaa0c55ad015"

	prettyBizBytes, _ := json.MarshalIndent(bizObj, "", "    ")
	if _, _, _, distilled := compression.DistillToolResultDeterministic(string(prettyBizBytes), "epoch", nil); distilled {
		t.Fatalf("expected non-array business JSON object NOT to be lossily distilled")
	}
	outBiz, _, _, changedBiz, distilledBiz := compression.DistillToolOutput(string(prettyBizBytes), nil, nil)
	if !changedBiz || distilledBiz {
		t.Fatalf("expected lossless compaction fallback (changed=true, distilled=false), got changed=%v distilled=%v", changedBiz, distilledBiz)
	}
	if strings.Contains(outBiz, "_babel_omitted_keys") || strings.Contains(outBiz, "chars omitted]") {
		t.Fatalf("lossless fallback must never drop keys or truncate strings:\n%s", outBiz)
	}
	for _, want := range []string{longResult, "pkg/auth_test.go:TestStrictToken", "migration_v3_pending_final_verification", "z_final_checksum", "sha256:9f86d081884c7d659a2feaa0c55ad015"} {
		if !strings.Contains(outBiz, want) {
			t.Fatalf("business JSON missing critical value %q after compaction", want)
		}
	}

	// 2. Proxy pipeline: distilled historical tool result MUST emit ValidationMethod="local_distill" (NOT "local_guards")
	// and carry explicit lossy disclosure, while tool_result_distill=off emits "local_guards" without losing details.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_p101","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":50,"output_tokens":3}}`))
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "p101",
		Profiles: map[string]Profile{
			"p101": {
				Name:              "p101",
				UpstreamAnthropic: upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetBalanced,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetBalanced)

	// Build a large log output across 4 earlier tool epochs + 1 recent protected batch.
	var bigLog strings.Builder
	for i := 0; i < 160; i++ {
		fmt.Fprintf(&bigLog, "[info] step %03d processing package internal/service/worker_%03d ok elapsed=12ms\n", i, i)
	}
	fmt.Fprintln(&bigLog, "ERROR: panic in step 160 rollback required")

	msgs := make([]map[string]any, 0, 12)
	for turn := 0; turn < 5; turn++ {
		id := fmt.Sprintf("tu_%d", turn)
		msgs = append(msgs,
			map[string]any{
				"role": "assistant",
				"content": []map[string]any{
					{"type": "tool_use", "id": id, "name": "run_build", "input": map[string]any{"turn": turn}},
				},
			},
			map[string]any{
				"role": "user",
				"content": []map[string]any{
					{"type": "tool_result", "tool_use_id": id, "content": fmt.Sprintf("TURN_%d\n%s", turn, bigLog.String())},
				},
			},
		)
	}
	reqBytes, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"messages":   msgs,
	})

	mux, err := newServerHandler("127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	cap1 := &proxyProbeCapture{}
	req1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/messages", bytes.NewReader(reqBytes))
	req1 = req1.WithContext(withProxyProbeCapture(req1.Context(), cap1))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-api-key", "anth-key")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("distill request failed: %d %s", rec1.Code, rec1.Body.String())
	}
	cap1.mu.Lock()
	evt1 := cap1.event
	cap1.mu.Unlock()
	var validateStage telemetry.StageTiming
	foundValidate := false
	for _, st := range evt1.Stages {
		if st.Name == pipeline.StageValidate {
			validateStage = st
			foundValidate = true
			break
		}
	}
	if !foundValidate {
		t.Fatalf("missing validate stage in %+v", evt1.Stages)
	}
	if validateStage.Method != "local_distill" {
		t.Fatalf("expected StageValidate.Method=%q for historical distillation, got %q (%+v)", "local_distill", validateStage.Method, validateStage)
	}
	if !strings.Contains(validateStage.Detail, "可能省略") {
		t.Fatalf("expected lossy disclosure in StageValidate.Detail, got %q", validateStage.Detail)
	}

	// Switch tool_result_distill=off -> must strictly disable lossy distillation (only lossless local_guards if compactable).
	offMode := "off"
	_ = updateProxyPolicy(proxyPolicyPatch{ToolResultDistill: &offMode})
	resetToolResultMemoCache()
	cap2 := &proxyProbeCapture{}
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/messages", bytes.NewReader(reqBytes))
	req2 = req2.WithContext(withProxyProbeCapture(req2.Context(), cap2))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("x-api-key", "anth-key")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("off-distill request failed: %d %s", rec2.Code, rec2.Body.String())
	}
	cap2.mu.Lock()
	evt2 := cap2.event
	cap2.mu.Unlock()
	for _, st := range evt2.Stages {
		if st.Name == pipeline.StageValidate && st.Method == "local_distill" {
			t.Fatalf("tool_result_distill=off must never run local_distill: %+v", st)
		}
	}
}

func TestV221_P204_ToolResultMemoCacheNoOpAndSizeCap(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	p := Profile{TokenEncoding: "o200k_base"}
	dialect, _ := composeDialect("mixed", nil, "")
	// 1. No-op entry (cannot be compressed locally): memo cache must NOT retain original text in compiled!
	noopText := "plain_single_line_uncompressible_payload_" + strings.Repeat("abc123_", 40)
	out, _, oTok, cTok, compacted, _ := translateToolResultBlockWithMode(context.Background(), "openai", "tool", noopText, p, dialect, nil, nil, "", false)
	if compacted || out != noopText || oTok != cTok {
		t.Fatalf("expected no-op result, got compacted=%v orig=%d comp=%d", compacted, oTok, cTok)
	}
	memoKey := makeToolResultMemoCacheKey(p.TokenEncoding, "", nil, noopText)
	toolResultMemoMu.Lock()
	entry, ok := toolResultMemoCache.Get(memoKey)
	toolResultMemoMu.Unlock()
	if !ok {
		t.Fatalf("expected no-op entry to be recorded in memo cache")
	}
	if entry.changed || entry.compiled != "" {
		t.Fatalf("P2-04 violation: no-op memo entry must not retain original text (compiled len=%d, changed=%v)", len(entry.compiled), entry.changed)
	}

	// Second hit must still reconstruct original noopText cleanly.
	out2, _, _, _, compacted2, _ := translateToolResultBlockWithMode(context.Background(), "openai", "tool", noopText, p, dialect, nil, nil, "", false)
	if compacted2 || out2 != noopText {
		t.Fatalf("expected memo no-op hit to return exact original text")
	}

	// 2. Oversized compressed candidate (> 64 KiB) must NOT be stored in toolResultMemoCache.
	var huge strings.Builder
	for i := 0; i < 4200; i++ {
		fmt.Fprintf(&huge, "line_%04d   unique_col_%06d   payload_token\n", i, i)
	}
	hugeText := huge.String()
	compHuge, _, _, _, compactedHuge, _ := translateToolResultBlockWithMode(context.Background(), "openai", "tool", hugeText, p, dialect, nil, nil, "", false)
	if !compactedHuge || len(compHuge) <= toolResultMemoMaxCompiledBytes {
		t.Fatalf("expected oversized local compaction > %d bytes, got compacted=%v len=%d", toolResultMemoMaxCompiledBytes, compactedHuge, len(compHuge))
	}
	hugeKey := makeToolResultMemoCacheKey(p.TokenEncoding, "", nil, hugeText)
	toolResultMemoMu.Lock()
	_, storedHuge := toolResultMemoCache.Get(hugeKey)
	toolResultMemoMu.Unlock()
	if storedHuge {
		t.Fatalf("P2-04 violation: compiled tool result > %d bytes must not be stored in memo cache", toolResultMemoMaxCompiledBytes)
	}
}


func TestV221_P103_DryRunReadOnlyGETsFrozenStrategyAndMixedPolicy(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-p103","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))
	defer upstream.Close()

	// 1. Legacy empty strategy_preset -> must surface "compat_default", NEVER silently switch on balanced distillation.
	cfg := Config{
		ActiveProfile: "legacy",
		Profiles: map[string]Profile{
			"legacy": {
				Name:           "legacy",
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
			},
			"fast": {
				Name:           "fast",
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetInstant,
			},
			"bal": {
				Name:           "bal",
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetBalanced,
			},
			"loc": {
				Name:           "loc",
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	mux := newServerMux()

	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hResp map[string]any
	_ = json.Unmarshal(hRec.Body.Bytes(), &hResp)
	if hResp["configured_preset"] != StrategyPresetCompatDefault || hResp["effective_preset"] != StrategyPresetCompatDefault {
		t.Fatalf("P2-06 violation: legacy profile expected compat_default, got configured=%v effective=%v", hResp["configured_preset"], hResp["effective_preset"])
	}

	// 2. Switch to "fast" (instant), start Dry-Run, record a sample, then stop Dry-Run, then switch to "local_only".
	swFast := httptest.NewRecorder()
	mux.ServeHTTP(swFast, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"fast"}`)))
	if swFast.Code != http.StatusOK {
		t.Fatalf("switch fast failed: %d %s", swFast.Code, swFast.Body.String())
	}
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	if stRec.Code != http.StatusOK {
		t.Fatalf("dry-run start failed: %d %s", stRec.Code, stRec.Body.String())
	}
	var startBody struct {
		Lab telemetry.DryRunLabState `json:"lab"`
	}
	_ = json.Unmarshal(stRec.Body.Bytes(), &startBody)
	expID := startBody.Lab.SessionID
	if startBody.Lab.StartedPreset != StrategyPresetInstant || startBody.Lab.EffectivePolicyDigest == "" {
		t.Fatalf("expected frozen started_preset=instant and digest, got %+v", startBody.Lab.DryRunLabSummary)
	}
	if startBody.Lab.StrategyComparison[1].Label != "当前策略（极速模式）" {
		t.Fatalf("P2-08 violation: expected instant row label 当前策略（极速模式）, got %q", startBody.Lab.StrategyComparison[1].Label)
	}

	// Concurrent GET polling (/healthz, /api/logs, /api/dry-run/lab) must NEVER mutate session_id or stop experiment!
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				paths := []string{"/healthz", "/api/logs", "/api/dry-run/lab"}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, paths[i%len(paths)], nil))
			}
		}(g)
	}
	wg.Wait()

	afterPoll := dryRunLab.Snapshot(time.Now())
	if !afterPoll.Active || afterPoll.SessionID != expID || afterPoll.ExperimentState != telemetry.ExperimentRunning {
		t.Fatalf("P1-03 violation: GETs mutated active Dry-Run experiment: want session=%q active=true, got %+v", expID, afterPoll.DryRunLabSummary)
	}

	// Stop experiment -> completed snapshot freezes StartedPreset="instant" and CompletedAt.
	stopRec := httptest.NewRecorder()
	mux.ServeHTTP(stopRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"stop"}`)))
	if stopRec.Code != http.StatusOK {
		t.Fatalf("dry-run stop failed: %d", stopRec.Code)
	}

	// Switch runtime preset to "local_only" AFTER completion -> completed snapshot must stay labeled "instant"!
	swLoc := httptest.NewRecorder()
	mux.ServeHTTP(swLoc, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"loc"}`)))
	if swLoc.Code != http.StatusOK {
		t.Fatalf("switch loc failed: %d", swLoc.Code)
	}

	labGet := httptest.NewRecorder()
	mux.ServeHTTP(labGet, httptest.NewRequest(http.MethodGet, "/api/dry-run/lab", nil))
	var completedLab telemetry.DryRunLabState
	_ = json.Unmarshal(labGet.Body.Bytes(), &completedLab)
	if completedLab.ExperimentState != telemetry.ExperimentCompleted || completedLab.CompletedAt == "" {
		t.Fatalf("expected completed experiment with completed_at, got %+v", completedLab.DryRunLabSummary)
	}
	if completedLab.StartedPreset != StrategyPresetInstant || completedLab.StrategyComparison[1].EffectivePreset != StrategyPresetInstant {
		t.Fatalf("P1-03 violation: post-completion switch relabeled completed snapshot: started=%q effective_row=%q current=%q",
			completedLab.StartedPreset, completedLab.StrategyComparison[1].EffectivePreset, completedLab.CurrentPreset)
	}
	if completedLab.CurrentPreset != StrategyPresetLocalOnly {
		t.Fatalf("expected current_preset=local_only while started_preset frozen at instant, got %q", completedLab.CurrentPreset)
	}

	// Switching preset WHILE a Dry-Run experiment is running must mark mixed_policy=true without overwriting started_preset.
	st2 := httptest.NewRecorder()
	mux.ServeHTTP(st2, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	if st2.Code != http.StatusOK {
		t.Fatalf("start 2 failed: %d", st2.Code)
	}
	swBal := httptest.NewRecorder()
	mux.ServeHTTP(swBal, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"bal"}`)))
	if swBal.Code != http.StatusOK {
		t.Fatalf("switch bal failed: %d", swBal.Code)
	}
	midSnap := dryRunLab.Snapshot(time.Now())
	if !midSnap.MixedPolicy || midSnap.StartedPreset != StrategyPresetLocalOnly || midSnap.CurrentPreset != StrategyPresetBalanced {
		t.Fatalf("expected mixed_policy=true with started=local_only current=balanced, got %+v", midSnap.DryRunLabSummary)
	}
}


func TestV221_P104_FullRequestTokenDenominatorsAcrossProtocols(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/v1/responses"):
			_, _ = w.Write([]byte(`{"id":"resp_p104","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":950,"output_tokens":4}}`))
		case strings.Contains(r.URL.Path, "/v1/messages"):
			_, _ = w.Write([]byte(`{"id":"msg_p104","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":850,"output_tokens":4}}`))
		case strings.Contains(r.URL.Path, "/v1/chat/completions"):
			_, _ = w.Write([]byte(`{"id":"chatcmpl_p104","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":750,"completion_tokens":4,"total_tokens":754}}`))
		default:
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":650,"candidatesTokenCount":4}}`))
		}
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "p104",
		Profiles: map[string]Profile{
			"p104": {
				Name:              "p104",
				UpstreamOpenAI:    upstream.URL,
				UpstreamAnthropic: upstream.URL,
				UpstreamGemini:    upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetLocalOnly,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	largeArgsPayload := `{"patch":"` + strings.Repeat("alpha beta gamma delta epsilon ", 25) + `","checks":["lint","race","eval"]}`
	largeArgsTok := countProxyTokens(largeArgsPayload, "o200k_base")
	outputTextArrStr := "Assistant architectural analysis " + strings.Repeat("reasoning step detail ", 20)
	outputTextTok := countProxyTokens(outputTextArrStr, "o200k_base")
	if largeArgsTok < 80 || outputTextTok < 50 {
		t.Fatalf("expected substantial token fixtures, got args=%d output=%d", largeArgsTok, outputTextTok)
	}

	// 1. OpenAI Responses: function_call.arguments + reasoning summary + assistant output_text array
	respBody, _ := json.Marshal(map[string]any{
		"model": "gpt-5",
		"input": []any{
			map[string]any{"type": "function_call", "call_id": "fc_1", "name": "apply_patch", "arguments": largeArgsPayload},
			map[string]any{"type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": outputTextArrStr}}},
			map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": outputTextArrStr}}},
			map[string]any{"type": "message", "role": "user", "content": "Note: please   keep   everything   simple   please"},
		},
	})
	capResp := &proxyProbeCapture{}
	reqResp := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respBody))
	reqResp = reqResp.WithContext(withProxyProbeCapture(reqResp.Context(), capResp))
	reqResp.Header.Set("Content-Type", "application/json")
	reqResp.Header.Set("Authorization", "Bearer cli-key")
	recResp := httptest.NewRecorder()
	mux.ServeHTTP(recResp, reqResp)
	if recResp.Code != http.StatusOK {
		t.Fatalf("responses req failed: %d %s", recResp.Code, recResp.Body.String())
	}
	capResp.mu.Lock()
	evtResp := capResp.event
	capResp.mu.Unlock()
	minRespOrig := int64(largeArgsTok + outputTextTok*2)
	if evtResp.OriginalTokens < minRespOrig {
		t.Fatalf("P1-04 Responses denominator undercounted: got OriginalTokens=%d < min %d", evtResp.OriginalTokens, minRespOrig)
	}

	// 2. Anthropic: assistant tool_use.input must enter OriginalTokens
	anthBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "tool_use", "id": "tu_1", "name": "edit_file", "input": map[string]any{"diff": largeArgsPayload}},
				},
			},
			map[string]any{"role": "user", "content": "    Note:   compactable\n\n\n\n\n    prompt   here   "},
		},
	})
	capAnth := &proxyProbeCapture{}
	reqAnth := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthBody))
	reqAnth = reqAnth.WithContext(withProxyProbeCapture(reqAnth.Context(), capAnth))
	reqAnth.Header.Set("Content-Type", "application/json")
	reqAnth.Header.Set("x-api-key", "anth-key")
	recAnth := httptest.NewRecorder()
	mux.ServeHTTP(recAnth, reqAnth)
	if recAnth.Code != http.StatusOK {
		t.Fatalf("anthropic req failed: %d %s", recAnth.Code, recAnth.Body.String())
	}
	capAnth.mu.Lock()
	evtAnth := capAnth.event
	capAnth.mu.Unlock()
	if evtAnth.OriginalTokens < int64(largeArgsTok) {
		t.Fatalf("P1-04 Anthropic denominator missing tool_use.input: got OriginalTokens=%d < argsTok %d", evtAnth.OriginalTokens, largeArgsTok)
	}

	// 3. OpenAI Chat: assistant tool_calls[].function.arguments must enter OriginalTokens
	oaiBody, _ := json.Marshal(map[string]any{
		"model": "gpt-4o-mini",
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{"id": "tc_1", "type": "function", "function": map[string]any{"name": "run_cmd", "arguments": largeArgsPayload}},
				},
			},
			map[string]any{"role": "user", "content": "proceed"},
		},
	})
	capOAI := &proxyProbeCapture{}
	reqOAI := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(oaiBody))
	reqOAI = reqOAI.WithContext(withProxyProbeCapture(reqOAI.Context(), capOAI))
	reqOAI.Header.Set("Content-Type", "application/json")
	reqOAI.Header.Set("Authorization", "Bearer cli-key")
	recOAI := httptest.NewRecorder()
	mux.ServeHTTP(recOAI, reqOAI)
	if recOAI.Code != http.StatusOK {
		t.Fatalf("openai req failed: %d %s", recOAI.Code, recOAI.Body.String())
	}
	capOAI.mu.Lock()
	evtOAI := capOAI.event
	capOAI.mu.Unlock()
	if evtOAI.OriginalTokens < int64(largeArgsTok) {
		t.Fatalf("P1-04 OpenAI Chat denominator missing tool_calls arguments: got OriginalTokens=%d < argsTok %d", evtOAI.OriginalTokens, largeArgsTok)
	}

	// 4. Gemini: functionCall.args + nested non-string functionResponse.response must enter OriginalTokens
	gemBody, _ := json.Marshal(map[string]any{
		"contents": []any{
			map[string]any{
				"role": "model",
				"parts": []any{
					map[string]any{"functionCall": map[string]any{"name": "search_code", "args": map[string]any{"query": largeArgsPayload}}},
				},
			},
			map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{"functionResponse": map[string]any{"name": "search_code", "response": map[string]any{"nested": map[string]any{"items": []any{outputTextArrStr}}}}},
				},
			},
			map[string]any{"role": "user", "content": "ok", "parts": []any{map[string]any{"text": "summarize"}}},
		},
	})
	capGem := &proxyProbeCapture{}
	reqGem := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(gemBody))
	reqGem = reqGem.WithContext(withProxyProbeCapture(reqGem.Context(), capGem))
	reqGem.Header.Set("Content-Type", "application/json")
	reqGem.Header.Set("x-goog-api-key", "gem-key")
	recGem := httptest.NewRecorder()
	mux.ServeHTTP(recGem, reqGem)
	if recGem.Code != http.StatusOK {
		t.Fatalf("gemini req failed: %d %s", recGem.Code, recGem.Body.String())
	}
	capGem.mu.Lock()
	evtGem := capGem.event
	capGem.mu.Unlock()
	if evtGem.OriginalTokens < int64(largeArgsTok+outputTextTok) {
		t.Fatalf("P1-04 Gemini denominator missing functionCall.args or nested functionResponse: got OriginalTokens=%d < min %d", evtGem.OriginalTokens, largeArgsTok+outputTextTok)
	}

	// 5. Verify MeteringDetail transparent denominator reconstruction & Dry-Run 1:1 symmetry
	mdSample := telemetry.RequestCompleted{
		Outcome:              "local_fast",
		Mode:                 "live",
		UpstreamOK:           true,
		OriginalTokens:       330,
		SentTokens:           500,
		SavedTokens:          50,
		UpstreamPromptTokens: 500,
		MeteringQuality:      telemetry.MeteringQuality{Original: "tokenizer", Sent: "provider", Savings: "estimated", Pricing: "model_snapshot"},
	}.BuildMetering()
	if mdSample.MeasuredContentTokens != 330 || mdSample.EstimatedFullOriginalTokens != 550 || mdSample.DenominatorNote == "" {
		t.Fatalf("expected MeteringDetail transparent denominator fields, got %+v", mdSample)
	}

	_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: func() *string { s := "dry_run"; return &s }()})
	capDry := &proxyProbeCapture{}
	reqDry := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respBody))
	reqDry = reqDry.WithContext(withProxyProbeCapture(reqDry.Context(), capDry))
	reqDry.Header.Set("Content-Type", "application/json")
	reqDry.Header.Set("Authorization", "Bearer cli-key")
	recDry := httptest.NewRecorder()
	mux.ServeHTTP(recDry, reqDry)
	if recDry.Code != http.StatusOK {
		t.Fatalf("dry-run responses req failed: %d", recDry.Code)
	}
	capDry.mu.Lock()
	evtDry := capDry.event
	capDry.mu.Unlock()
	if evtDry.OriginalTokens != evtDry.SentTokens || evtDry.OriginalTokens < minRespOrig {
		t.Fatalf("Dry-Run must preserve 1:1 SentTokens==OriginalTokens across full denominator: orig=%d sent=%d", evtDry.OriginalTokens, evtDry.SentTokens)
	}
}


func TestV221_P201_ResponsesNonStreamFailedOrIncompleteNotBooked(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.Header.Get("X-Test-Status"), "incomplete") {
			_, _ = w.Write([]byte(`{"id":"resp_inc","status":"incomplete","usage":{"input_tokens":120,"output_tokens":0}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"resp_fail","status":"failed","error":{"message":"backend failure"},"usage":{"input_tokens":120,"output_tokens":0}}`))
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "p201",
		Profiles: map[string]Profile{
			"p201": {
				Name:           "p201",
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	body, _ := json.Marshal(map[string]any{
		"model": "gpt-5",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Note:     please    always    preserve    exact    token_123    please   " + strings.Repeat("whitespace   padding   ", 15)},
		},
	})

	beforeSaved := proxyMetrics.adoptedSavedTokensTotal.Load()
	for _, st := range []string{"failed", "incomplete"} {
		capEv := &proxyProbeCapture{}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		req = req.WithContext(withProxyProbeCapture(req.Context(), capEv))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer cli-key")
		req.Header.Set("X-Test-Status", st)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200 forwarded for status=%s, got %d", st, rec.Code)
		}
		capEv.mu.Lock()
		evt := capEv.event
		capEv.mu.Unlock()
		if evt.UpstreamOK || evt.Outcome != "upstream_error" || evt.SavedTokens != 0 {
			t.Fatalf("P2-01 violation for Responses status=%s: expected UpstreamOK=false outcome=upstream_error saved=0, got ok=%v outcome=%q saved=%d", st, evt.UpstreamOK, evt.Outcome, evt.SavedTokens)
		}
	}
	if afterSaved := proxyMetrics.adoptedSavedTokensTotal.Load(); afterSaved != beforeSaved {
		t.Fatalf("P2-01 violation: failed/incomplete Responses booked %d saved tokens", afterSaved-beforeSaved)
	}
}

func TestV221_P203_ClearHistoryAndCacheReturnRealPersistenceOutcome(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	if err := writeConfigFile(Config{ActiveProfile: "default", Profiles: map[string]Profile{"default": {Name: "default"}}}); err != nil {
		t.Fatal(err)
	}
	auditHistoryPersistEnabled.Store(true)
	t.Cleanup(func() { auditHistoryPersistEnabled.Store(false) })
	mux := newServerMux()

	// 1. Healthy clear history & clear cache commit cleanly.
	delOK := httptest.NewRecorder()
	mux.ServeHTTP(delOK, httptest.NewRequest(http.MethodDelete, "/api/history", nil))
	if delOK.Code != http.StatusOK {
		t.Fatalf("DELETE /api/history failed: %d", delOK.Code)
	}
	var delOKBody map[string]any
	_ = json.Unmarshal(delOK.Body.Bytes(), &delOKBody)
	if delOKBody["status"] != "cleared" || delOKBody["memory_cleared"] != true || delOKBody["persistence_committed"] != true || delOKBody["retry_pending"] != false {
		t.Fatalf("unexpected healthy clear history response: %+v", delOKBody)
	}

	// 2. Make auditHistoryFilePath() a non-empty directory so atomic rename fails!
	histPath := auditHistoryFilePath()
	_ = os.Remove(histPath)
	if err := os.MkdirAll(filepath.Join(histPath, "blocker"), 0700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(histPath)

	delFail := httptest.NewRecorder()
	mux.ServeHTTP(delFail, httptest.NewRequest(http.MethodDelete, "/api/history", nil))
	var delFailBody map[string]any
	_ = json.Unmarshal(delFail.Body.Bytes(), &delFailBody)
	if delFailBody["status"] != "partial" || delFailBody["memory_cleared"] != true || delFailBody["persistence_committed"] != false || delFailBody["retry_pending"] != true {
		t.Fatalf("P2-03 violation: failed history persistence must return partial + retry_pending=true, got %+v", delFailBody)
	}

	// 3. Make cacheFilePath() a non-empty directory so clear_cache persistence fails!
	cPath := cacheFilePath()
	_ = os.Remove(cPath)
	if err := os.MkdirAll(filepath.Join(cPath, "blocker"), 0700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(cPath)

	clrFail := httptest.NewRecorder()
	mux.ServeHTTP(clrFail, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"clear_cache"}`)))
	var clrFailBody map[string]any
	_ = json.Unmarshal(clrFail.Body.Bytes(), &clrFailBody)
	if clrFailBody["status"] != "partial" || clrFailBody["memory_cleared"] != true || clrFailBody["persistence_committed"] != false || clrFailBody["retry_pending"] != true {
		t.Fatalf("P2-03 violation: failed cache persistence must return partial + retry_pending=true, got %+v", clrFailBody)
	}
}
