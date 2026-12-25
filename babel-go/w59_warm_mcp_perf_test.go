package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func buildW59SecretMCPTools(count int, extraSecrets ...string) []any {
	tools := buildTestMCPTools(count)
	if len(tools) == 0 {
		return tools
	}
	if tm, ok := tools[0].(map[string]any); ok {
		if fn, ok := tm["function"].(map[string]any); ok {
			desc, _ := fn["description"].(string)
			fn["description"] = desc + " " + strings.Join(extraSecrets, " ")
		}
	}
	return tools
}

func setupW59ProxyServer(t *testing.T, preset string, upstreamHandler http.HandlerFunc) (http.Handler, func()) {
	t.Helper()
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()

	if upstreamHandler == nil {
		upstreamHandler = func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-w59","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":120,"completion_tokens":8}}`))
		}
	}
	up := httptest.NewServer(upstreamHandler)
	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				StrategyPreset: preset,
				UpstreamOpenAI: up.URL + "/v1",
				TokenEncoding:  "o200k_base",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		up.Close()
		t.Fatalf("writeConfigFile: %v", err)
	}
	if err := applyStrategyPresetToRuntime(preset); err != nil {
		up.Close()
		t.Fatalf("applyStrategyPresetToRuntime(%s): %v", preset, err)
	}
	mux := newServerMux()
	return mux, func() {
		up.Close()
		resetToolSchemaArtifactCache()
		resetToolWarmDecodeCache()
	}
}

func TestW59WarmToolSchemaLogRedactionParity(t *testing.T) {
	const (
		secAnt    = "sk-ant-api03-warmSecretToken1234567890"
		secGHP    = "ghp_WarmMcpSecretToken9876543210abcd"
		secBearer = "Bearer warmBearerSecretTokenXYZ987654"
		secURL    = "https://alice:topSecretPass99@relay.example.test/v1?key=AIzaSyWarmQuerySecret1234567"
	)
	secrets := []string{
		secAnt,
		secGHP,
		"warmBearerSecretTokenXYZ987654",
		"topSecretPass99",
		"AIzaSyWarmQuerySecret1234567",
	}

	mux, cleanup := setupW59ProxyServer(t, StrategyPresetLocalOnly, nil)
	defer cleanup()

	tools := buildW59SecretMCPTools(12, secAnt, secGHP, secBearer, secURL)
	rawBody, err := json.Marshal(map[string]any{
		"model":    "gpt-4o-mini",
		"tools":    tools,
		"messages": []any{map[string]any{"role": "user", "content": "ping"}},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	sendOnce := func(dryRun bool) (ProxyLog, AuditHistoryEntry) {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-upstream-key")
		if dryRun {
			req.Header.Set("X-Babel-Dry-Run", "1")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("dryRun=%v status=%d body=%s", dryRun, rec.Code, rec.Body.String())
		}
		logsMutex.RLock()
		if len(proxyLogs) == 0 {
			logsMutex.RUnlock()
			t.Fatalf("expected proxy log entry for dryRun=%v", dryRun)
		}
		latest := proxyLogs[0]
		logsMutex.RUnlock()

		hist, ok := findAuditHistoryByID(latest.ID)
		if !ok {
			t.Fatalf("expected audit history entry for log id %q", latest.ID)
		}
		return latest, hist
	}

	// 1. Live Cold Hit vs Warm Hit parity.
	beforeRedactCount := proxyMetrics.redactMatchedTotal.Load()
	hitsBefore := perfMetrics.toolSchemaArtifactHits.Load()

	coldLog, coldHist := sendOnce(false)
	afterColdRedactCount := proxyMetrics.redactMatchedTotal.Load()
	if afterColdRedactCount <= beforeRedactCount {
		t.Fatalf("expected redactMatchedTotal to increment on cold hit, before=%d after=%d", beforeRedactCount, afterColdRedactCount)
	}

	warmLog, warmHist := sendOnce(false)
	afterWarmRedactCount := proxyMetrics.redactMatchedTotal.Load()
	if perfMetrics.toolSchemaArtifactHits.Load() <= hitsBefore {
		t.Fatalf("expected toolSchemaArtifactHits to increment on warm hit")
	}
	if afterWarmRedactCount <= afterColdRedactCount {
		t.Fatalf("expected redactMatchedTotal to increment on warm hit too, cold=%d warm=%d", afterColdRedactCount, afterWarmRedactCount)
	}

	if !coldLog.Redacted || !warmLog.Redacted {
		t.Fatalf("expected Redacted=true on both cold (%v) and warm (%v) logs", coldLog.Redacted, warmLog.Redacted)
	}
	if !coldHist.Redacted || !warmHist.Redacted {
		t.Fatalf("expected AuditHistory Redacted=true on both cold (%v) and warm (%v)", coldHist.Redacted, warmHist.Redacted)
	}
	if coldLog.Original != warmLog.Original || coldLog.Compiled != warmLog.Compiled {
		t.Fatalf("cold vs warm redacted log body mismatch:\ncold orig len=%d comp len=%d\nwarm orig len=%d comp len=%d",
			len(coldLog.Original), len(coldLog.Compiled), len(warmLog.Original), len(warmLog.Compiled))
	}
	if coldLog.OriginalChars != warmLog.OriginalChars || coldLog.CompiledChars != warmLog.CompiledChars {
		t.Fatalf("cold vs warm char count mismatch: cold=(%d,%d) warm=(%d,%d)",
			coldLog.OriginalChars, coldLog.CompiledChars, warmLog.OriginalChars, warmLog.CompiledChars)
	}
	if coldHist.Original != warmHist.Original || coldHist.Compiled != warmHist.Compiled {
		t.Fatalf("cold vs warm audit history body mismatch")
	}
	for _, secret := range secrets {
		for label, text := range map[string]string{
			"coldLog.Original":  coldLog.Original,
			"coldLog.Compiled":  coldLog.Compiled,
			"warmLog.Original":  warmLog.Original,
			"warmLog.Compiled":  warmLog.Compiled,
			"coldHist.Original": coldHist.Original,
			"coldHist.Compiled": coldHist.Compiled,
			"warmHist.Original": warmHist.Original,
			"warmHist.Compiled": warmHist.Compiled,
		} {
			if strings.Contains(text, secret) {
				t.Fatalf("secret %q leaked into %s", secret, label)
			}
		}
	}

	// 2. Dry-Run warm hit parity (Compiled == Original, still redacted, Redacted=true).
	dryRedactBefore := proxyMetrics.redactMatchedTotal.Load()
	dryLog, dryHist := sendOnce(true)
	if dryLog.Mode != "dry_run" || dryLog.Decision != "dry_run_would_adopt" {
		t.Fatalf("expected Dry-Run warm log mode=dry_run decision=dry_run_would_adopt, got mode=%q decision=%q", dryLog.Mode, dryLog.Decision)
	}
	if !dryLog.Redacted || !dryHist.Redacted {
		t.Fatalf("expected Dry-Run warm log/hist Redacted=true, got log=%v hist=%v", dryLog.Redacted, dryHist.Redacted)
	}
	if proxyMetrics.redactMatchedTotal.Load() <= dryRedactBefore {
		t.Fatalf("expected redactMatchedTotal increment on Dry-Run warm hit")
	}
	if dryLog.Original != dryLog.Compiled || dryLog.Original != warmLog.Original {
		t.Fatalf("Dry-Run warm log should alias redacted Original")
	}
	for _, secret := range secrets {
		if strings.Contains(dryLog.Original, secret) || strings.Contains(dryHist.Original, secret) {
			t.Fatalf("secret %q leaked in Dry-Run warm hit", secret)
		}
	}

	// 3. Redaction toggle: cold with logRedactEnabled=false followed by warm with logRedactEnabled=true
	// MUST NEVER serve unredacted cached blobs when redaction is enabled.
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()
	setLogRedactEnabled(false)
	unredactedColdLog, unredactedColdHist := sendOnce(false)
	if !strings.Contains(unredactedColdLog.Original, secAnt) {
		t.Fatalf("expected unredacted ProxyLog when logRedactEnabled=false")
	}
	if strings.Contains(unredactedColdHist.Original, secAnt) {
		t.Fatalf("audit history must stay redacted even when logRedactEnabled=false")
	}
	setLogRedactEnabled(true)
	reEnabledWarmLog, reEnabledWarmHist := sendOnce(false)
	if !reEnabledWarmLog.Redacted || !reEnabledWarmHist.Redacted {
		t.Fatalf("expected warm hit after re-enabling redaction to set Redacted=true")
	}
	for _, secret := range secrets {
		if strings.Contains(reEnabledWarmLog.Original, secret) || strings.Contains(reEnabledWarmLog.Compiled, secret) {
			t.Fatalf("secret %q leaked on warm hit after logRedactEnabled false->true toggle", secret)
		}
	}
	if reEnabledWarmLog.Original != coldLog.Original || reEnabledWarmLog.Compiled != coldLog.Compiled {
		t.Fatalf("warm hit after false->true toggle diverged from baseline redacted log")
	}
}

func TestW59PreRedactedBodyDynamicFieldsBoundaryAndTamperSafety(t *testing.T) {
	isolateAuditHistoryState(t)
	setLogRedactEnabled(true)

	// 1. Secret straddling and past the 64KB maxProxyLogTextBytes boundary must match redactProxyLogChecked identically.
	const boundarySecret = "sk-ant-api03-boundarySecret9876543210"
	const tailSecret = "ghp_TailBeyond64KBSecret1234567890abcd"
	prefix := strings.Repeat("a", maxProxyLogTextBytes-len(proxyLogTruncSuffix)-12)
	rawBefore := `{"desc":"` + prefix + " " + boundarySecret + " " + strings.Repeat("b", 2048) + " " + tailSecret + `"}`
	rawAfter := `{"desc":"` + prefix + " " + boundarySecret + `"}`

	art := &toolSchemaPruneArtifact{origTokens: 500, savedTokens: 100}
	blob := buildCachedToolSchemaRedactedLog(art, rawBefore, rawAfter)
	if blob == nil {
		t.Fatal("expected non-nil cachedToolSchemaRedactedLog")
	}
	baseline, _ := redactProxyLogChecked(ProxyLog{
		ID:       "baseline-boundary",
		Role:     "tools",
		Original: rawBefore,
		Compiled: rawAfter,
	})
	if blob.liveBody.origText != baseline.Original || blob.liveBody.compText != baseline.Compiled {
		t.Fatalf("boundary truncation/redaction diverged from redactProxyLogChecked:\ncached orig len=%d comp len=%d\nbase   orig len=%d comp len=%d",
			len(blob.liveBody.origText), len(blob.liveBody.compText), len(baseline.Original), len(baseline.Compiled))
	}
	if !blob.liveBody.bodyChanged || !blob.dryRunBody.bodyChanged {
		t.Fatalf("expected bodyChanged=true for secrets straddling/past 64KB boundary")
	}
	if strings.Contains(blob.liveBody.origText, "boundarySecret") || strings.Contains(blob.liveBody.origText, tailSecret) {
		t.Fatalf("secret leaked past 64KB boundary truncation")
	}

	// 2. Clean pre-redacted body MUST still redact all dynamic fields (Model, ClientName, Reason, URL, BlockReasons, Stages).
	cleanArt := &toolSchemaPruneArtifact{origTokens: 200, savedTokens: 50}
	cleanBlob := buildCachedToolSchemaRedactedLog(cleanArt, `{"tools":[{"name":"ls","description":"list files"}]}`, `{"tools":[{"name":"ls"}]}`)
	if cleanBlob == nil || cleanBlob.liveBody.bodyChanged {
		t.Fatalf("expected clean cached blob with bodyChanged=false")
	}
	const (
		dynModel  = "gpt-4o-sk-ant-api03-modelSecret123456789"
		dynClient = "cli-ghp_ClientSecretToken1234567890abcd"
		dynReason = "forwarded https://u:dynPass99@host.internal/v1?key=AIzaSyDynQuerySecret123456"
		dynBlock  = "Bearer dynBlockSecretToken9988776655"
	)
	appendProxyLogWithPreRedactedBody(ProxyLog{
		ID:            "w59-dyn-fields",
		Protocol:      "openai",
		Role:          "tools api_key=roleSecret12345",
		Original:      cleanBlob.liveBody.origText,
		Compiled:      cleanBlob.liveBody.compText,
		Decision:      "local_fast",
		Reason:        dynReason,
		ClientName:    dynClient,
		UpstreamModel: dynModel,
		BlockReasons:  []telemetry.BlockReason{{Role: "tools", ReasonLabel: dynBlock}},
		Stages:        []telemetry.StageTiming{{Name: "local", Detail: "sk-ant-api03-stageSecret1234567890"}},
	}, &cleanBlob.liveBody)

	gotLog, ok := findProxyLogByID("w59-dyn-fields")
	if !ok {
		t.Fatal("expected w59-dyn-fields log")
	}
	if !gotLog.Redacted {
		t.Fatal("expected dynamic secret to mark Redacted=true even with clean pre-redacted body")
	}
	for _, secret := range []string{
		"roleSecret12345",
		"dynPass99",
		"AIzaSyDynQuerySecret123456",
		"ClientSecretToken1234567890abcd",
		"modelSecret123456789",
		"dynBlockSecretToken9988776655",
		"stageSecret1234567890",
	} {
		combined := gotLog.Role + "\n" + gotLog.Reason + "\n" + gotLog.ClientName + "\n" + gotLog.UpstreamModel + "\n" + gotLog.BlockReasons[0].ReasonLabel + "\n" + gotLog.Stages[0].Detail
		if strings.Contains(combined, secret) {
			t.Fatalf("dynamic field secret %q leaked when preBody was used:\n%s", secret, combined)
		}
	}

	// 3. Tampered Original/Compiled (does not match certified preBody) MUST NOT bypass redaction!
	tamperedSecret := "sk-ant-api03-tamperedSecret1234567890"
	tampered, didRedact, usedPre := redactProxyLogWithPreRedactedBodyChecked(ProxyLog{
		ID:       "w59-tampered",
		Role:     "tools",
		Original: "tampered " + tamperedSecret,
		Compiled: cleanBlob.liveBody.compText,
	}, &cleanBlob.liveBody)
	if !didRedact || usedPre {
		t.Fatalf("expected tampered entry to reject preBody fast path (didRedact=%v usedPre=%v)", didRedact, usedPre)
	}
	if !tampered.Redacted || strings.Contains(tampered.Original, tamperedSecret) {
		t.Fatalf("tampered entry bypassed redaction: %+v", tampered)
	}

	// 4. Async redaction queue preserves preBody redaction parity cleanly.
	startAsyncLogRedaction()
	t.Cleanup(func() {
		drainAsyncLogRedaction(2 * time.Second)
		logRedactAsync.Store(false)
	})
	appendProxyLogWithPreRedactedBody(ProxyLog{
		ID:            "w59-async-prebody",
		Protocol:      "openai",
		Role:          "tools",
		Original:      blob.liveBody.origText,
		Compiled:      blob.liveBody.compText,
		OriginalChars: blob.liveBody.origChars,
		CompiledChars: blob.liveBody.compChars,
		Decision:      "local_fast",
		Reason:        "async warm hit with sk-ant-api03-asyncReasonSecret123456",
		Ratio:         "500→400 tok",
	}, &blob.liveBody)
	drainAsyncLogRedaction(2 * time.Second)
	asyncLog, ok := findProxyLogByID("w59-async-prebody")
	if !ok || !asyncLog.Redacted || strings.Contains(asyncLog.Reason, "asyncReasonSecret123456") {
		t.Fatalf("async preBody log failed redaction parity: ok=%v log=%+v", ok, asyncLog)
	}
}

func TestW59WarmMCP80ConcurrentRaceAndPoolSafety(t *testing.T) {
	var upstreamHandled atomic.Int64
	var corruptionErr atomic.Value

	upstreamHandler := func(w http.ResponseWriter, r *http.Request) {
		// Simulate early-response upstream error (without reading full body) on 1 out of every 11 requests
		// to stress pooledBodyHolder concurrent writeLoop Read vs RoundTrip Close/Release!
		if r.Header.Get("X-W59-Early-Reject") == "1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"early reject"}}`))
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			corruptionErr.CompareAndSwap(nil, fmt.Sprintf("read upstream body failed: %v", err))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			corruptionErr.CompareAndSwap(nil, fmt.Sprintf("upstream received corrupt JSON: %v (len=%d)", err, len(body)))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		wantMarker := r.Header.Get("X-W59-Marker")
		if wantMarker != "" {
			if !bytes.Contains(body, []byte(wantMarker)) {
				corruptionErr.CompareAndSwap(nil, fmt.Sprintf("buffer aliasing detected: missing marker %q in upstream body", wantMarker))
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		if r.Header.Get("X-W59-Expect-Pruned") == "1" && bytes.Contains(body, []byte(`"examples":[]`)) {
			corruptionErr.CompareAndSwap(nil, "expected pruned MCP-80 tools without empty examples")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		upstreamHandled.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-race","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":200,"completion_tokens":5}}`))
	}

	mux, cleanup := setupW59ProxyServer(t, StrategyPresetLocalOnly, upstreamHandler)
	defer cleanup()

	tools80 := buildTestMCPTools(80)
	// Prime warm MCP-80 cache on 2 turns.
	for step := 0; step < 2; step++ {
		raw, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o-mini",
			"tools":    tools80,
			"messages": []any{map[string]any{"role": "user", "content": "warmup"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Babel-Status") != "adopted" {
			t.Fatalf("warmup %d failed: status=%d babel=%q", step, rec.Code, rec.Header().Get("X-Babel-Status"))
		}
	}

	const workers = 12
	const itersPerWorker = 20
	var wg sync.WaitGroup
	wg.Add(workers)
	for wIdx := 0; wIdx < workers; wIdx++ {
		go func(id int) {
			defer wg.Done()
			for it := 0; it < itersPerWorker; it++ {
				marker := fmt.Sprintf("W59_MARKER_W%d_I%d", id, it)
				payload := map[string]any{
					"model": "gpt-4o-mini",
					"tools": tools80,
					"messages": []any{
						map[string]any{"role": "user", "content": marker},
					},
				}
				raw, err := json.Marshal(payload)
				if err != nil {
					corruptionErr.CompareAndSwap(nil, err.Error())
					return
				}
				// Mix known-length and unknown-length (chunked) bodies across workers.
				var bodyReader io.Reader = bytes.NewReader(raw)
				if (id+it)%4 == 0 {
					bodyReader = io.NopCloser(bytes.NewReader(raw))
				}
				ctx := context.Background()
				var cancel context.CancelFunc
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bodyReader)
				if (id+it)%4 == 0 {
					req.ContentLength = -1
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer bench-key")
				req.Header.Set("X-W59-Marker", marker)
				modeIdx := (id*itersPerWorker + it) % 11
				switch modeIdx {
				case 0:
					req.Header.Set("X-W59-Early-Reject", "1")
				case 1:
					req.Header.Set("X-Babel-Dry-Run", "1")
				case 2:
					req.Header.Set("X-Babel-Bypass", "1")
				default:
					req.Header.Set("X-W59-Expect-Pruned", "1")
				}
				if modeIdx == 3 {
					ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
					req = req.WithContext(ctx)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if cancel != nil {
					cancel()
				}
				if modeIdx == 0 {
					if rec.Code != http.StatusUnauthorized {
						corruptionErr.CompareAndSwap(nil, fmt.Sprintf("early reject expected 401, got %d", rec.Code))
						return
					}
				} else if rec.Code != http.StatusOK {
					corruptionErr.CompareAndSwap(nil, fmt.Sprintf("worker %d iter %d status=%d body=%s", id, it, rec.Code, rec.Body.String()))
					return
				}
			}
		}(wIdx)
	}
	wg.Wait()

	if errMsg, ok := corruptionErr.Load().(string); ok && errMsg != "" {
		t.Fatalf("concurrent warm MCP-80 stress detected corruption/error: %s", errMsg)
	}
	if upstreamHandled.Load() == 0 {
		t.Fatal("expected upstream requests to complete")
	}
}

func TestW59PooledBodyHolderAndBoundedReaderParity(t *testing.T) {
	// 1. Verify readBoundedProxyBodyPooled parity across all tier boundaries (known & unknown length) and >512KB unpooled.
	sizes := []int{0, 17, proxyBodyPoolTier0 - 1, proxyBodyPoolTier0, proxyBodyPoolTier0 + 1, proxyBodyPoolTier1, proxyBodyPoolTier2, proxyBodyPoolTier3, proxyBodyPoolTier3 + 4096}
	for _, sz := range sizes {
		src := bytes.Repeat([]byte("0123456789abcdef"), (sz/16)+1)[:sz]
		for _, cl := range []int64{int64(sz), -1} {
			got, poolPtr, err := readBoundedProxyBodyPooled(bytes.NewReader(src), cl, int64(sz)+1024)
			if err != nil {
				t.Fatalf("size=%d cl=%d unexpected err: %v", sz, cl, err)
			}
			if !bytes.Equal(got, src) {
				t.Fatalf("size=%d cl=%d data mismatch len=%d want=%d", sz, cl, len(got), len(src))
			}
			if sz > proxyBodyPoolTier3 && poolPtr != nil {
				t.Fatalf("size=%d exceeded max pool tier but returned non-nil poolPtr", sz)
			}
			releaseProxyBodyBuf(poolPtr)
		}
	}

	// Verify limit enforcement and error release.
	limitedSrc := bytes.Repeat([]byte("x"), 20000)
	gotLim, limPtr, err := readBoundedProxyBodyPooled(bytes.NewReader(limitedSrc), -1, 1025)
	if err != nil || len(gotLim) != 1025 {
		t.Fatalf("expected exact limit 1025, got len=%d err=%v", len(gotLim), err)
	}
	releaseProxyBodyBuf(limPtr)

	sentinelErr := errors.New("boom-read")
	_, errPtr, err := readBoundedProxyBodyPooled(&errReader{err: sentinelErr}, 1024, 4096)
	if !errors.Is(err, sentinelErr) || errPtr != nil {
		t.Fatalf("expected error reader to release pool buf and return nil ptr, got err=%v ptr=%v", err, errPtr)
	}

	// 2. Concurrent Read + Close + GetBody + Release race test on pooledBodyHolder.
	for i := 0; i < 64; i++ {
		ptr, buf := acquireProxyBodyBuf(1024)
		payload := fmt.Appendf(buf, `{"iter":%d,"pad":"%s"}`, i, strings.Repeat("Z", 512))
		h := newPooledBodyHolder(payload, ptr)
		r1, err := h.NewReader()
		if err != nil {
			t.Fatalf("NewReader r1: %v", err)
		}
		r2, err := h.NewReader()
		if err != nil {
			t.Fatalf("NewReader r2: %v", err)
		}

		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			var tmp [64]byte
			for {
				_, rErr := r1.Read(tmp[:])
				if rErr != nil {
					break
				}
			}
			_ = r1.Close()
		}()
		go func() {
			defer wg.Done()
			// Race Close concurrently with Read on r1 and r2.
			_ = r1.Close()
			got, _ := io.ReadAll(r2)
			_ = r2.Close()
			_ = got
		}()
		go func() {
			defer wg.Done()
			h.Release()
		}()
		wg.Wait()
	}
}

func TestW59SanitizeDoctorProbeAddrHostAndPathSecrets(t *testing.T) {
	const (
		skKey  = "sk-ant-api03-doctorHostPathSecret12345"
		ghKey  = "ghp_DoctorPathToken1234567890abcdef12"
		awsKey = "AKIAIOSFODNN7EXAMPLE"
	)
	cases := []struct {
		name   string
		raw    string
		secret string
	}{
		{"host_sk", "http://" + skKey + ".evil.example:8080/v1", skKey},
		{"path_sk", "https://127.0.0.1:8080/api/" + skKey, skKey},
		{"path_ghp", "http://192.0.2.1:8080/relay/" + ghKey, ghKey},
		{"path_akia", "https://192.0.2.1:8080/aws/" + awsKey, awsKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeDoctorProbeAddr(tc.raw)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("sanitizeDoctorProbeAddr(%q) leaked %q -> %q", tc.raw, tc.secret, got)
			}
			checks := checkDoctorProxyWithAuth(tc.raw, true)
			if len(checks) != 1 || checks[0].Status != "fail" {
				t.Fatalf("expected fail check for %q, got %+v", tc.raw, checks)
			}
			if strings.Contains(checks[0].Summary, tc.secret) || strings.Contains(checks[0].Detail, tc.secret) {
				t.Fatalf("checkDoctorProxyWithAuth(%q) leaked %q in CLI summary/detail: %+v", tc.raw, tc.secret, checks[0])
			}
		})
	}
}
