package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestS6_SEC03_WorkspaceConfigSymlinkAndOverrideIsolation(t *testing.T) {
	prevDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	homeDir := t.TempDir()
	workDir := t.TempDir()
	outsideDir := t.TempDir()
	if err := os.Chdir(workDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		setConfigPathOverride("")
		_ = os.Chdir(prevDir)
	})
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("BABEL_CONFIG", "")
	setConfigPathOverride("")

	assertPathsInHome := func(t *testing.T, label string) {
		t.Helper()
		if hasLocalWorkspaceConfig() {
			t.Fatalf("%s: hasLocalWorkspaceConfig() = true, want false", label)
		}
		if got, want := cacheFilePath(), filepath.Join(homeDir, ".babel_cache.json"); got != want {
			t.Fatalf("%s: cacheFilePath() = %q, want %q", label, got, want)
		}
		if got, want := validationCacheFilePath(), filepath.Join(homeDir, ".babel_valcache.json"); got != want {
			t.Fatalf("%s: validationCacheFilePath() = %q, want %q", label, got, want)
		}
		if got, want := savingsFilePath(), filepath.Join(homeDir, ".babel_savings.json"); got != want {
			t.Fatalf("%s: savingsFilePath() = %q, want %q", label, got, want)
		}
	}

	// 1. Symlinked ./babel.config.json -> regular outside file must NOT pull state into CWD.
	outsideTarget := filepath.Join(outsideDir, "README.md")
	if err := os.WriteFile(outsideTarget, []byte("untrusted"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideTarget, "babel.config.json"); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	assertPathsInHome(t, "symlink to file")

	// 2. Dangling symlink ./babel.config.json must NOT pull state into CWD.
	if err := os.Remove("babel.config.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "missing.json"), "babel.config.json"); err != nil {
		t.Fatal(err)
	}
	assertPathsInHome(t, "dangling symlink")

	// 3. Regular ./babel.config.json with --config override or BABEL_CONFIG env must stay isolated to home.
	if err := os.Remove("babel.config.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("babel.config.json", []byte(`{"active_profile":"local"}`), 0600); err != nil {
		t.Fatal(err)
	}

	overridePath := filepath.Join(outsideDir, "explicit.json")
	setConfigPathOverride(overridePath)
	assertPathsInHome(t, "--config override")
	setConfigPathOverride("")

	t.Setenv("BABEL_CONFIG", overridePath)
	assertPathsInHome(t, "BABEL_CONFIG env")
	t.Setenv("BABEL_CONFIG", "")

	// 4. Without overrides, a regular ./babel.config.json activates local workspace state paths.
	if !hasLocalWorkspaceConfig() {
		t.Fatal("regular ./babel.config.json without overrides: hasLocalWorkspaceConfig() = false, want true")
	}
	if got := cacheFilePath(); got != "babel.cache.json" {
		t.Fatalf("cacheFilePath() = %q, want babel.cache.json", got)
	}
	if got := validationCacheFilePath(); got != "babel.valcache.json" {
		t.Fatalf("validationCacheFilePath() = %q, want babel.valcache.json", got)
	}
	if got := savingsFilePath(); got != "babel.savings.json" {
		t.Fatalf("savingsFilePath() = %q, want babel.savings.json", got)
	}
}

func TestS6_SEC03_StateLockRejectsSymlinkWithoutTruncatingTarget(t *testing.T) {
	dir := t.TempDir()
	victimDir := t.TempDir()
	victimPath := filepath.Join(victimDir, "precious.txt")
	const originalContent = "precious-user-data-must-never-be-truncated-or-chmodded\n"
	if err := os.WriteFile(victimPath, []byte(originalContent), 0644); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(victimPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Symlink pointing to an existing sensitive file must be refused without Chmod/Truncate/Write.
	symlinkLock := filepath.Join(dir, ".babel_state.lock")
	if err := os.Symlink(victimPath, symlinkLock); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	lock, _, acquired := acquireStateDirLock(symlinkLock, "inst-s6", "127.0.0.1:8080")
	if acquired || lock != nil {
		if lock != nil {
			lock.Release()
		}
		t.Fatal("acquireStateDirLock acquired lock through symlink, want refusal")
	}
	gotBytes, err := os.ReadFile(victimPath)
	if err != nil {
		t.Fatalf("read victim file after refusal: %v", err)
	}
	if string(gotBytes) != originalContent {
		t.Fatalf("symlink target was modified/truncated: got %q, want %q", string(gotBytes), originalContent)
	}
	if runtime.GOOS != "windows" {
		afterInfo, err := os.Stat(victimPath)
		if err != nil {
			t.Fatal(err)
		}
		if afterInfo.Mode().Perm() != beforeInfo.Mode().Perm() {
			t.Fatalf("symlink target permissions changed: got %o, want %o", afterInfo.Mode().Perm(), beforeInfo.Mode().Perm())
		}
	}
	if owner := probeStateLockOwner(symlinkLock); owner.PID != 0 || owner.InstanceID != "" {
		t.Fatalf("probeStateLockOwner(symlink) = %+v, want empty metadata", owner)
	}

	// 2. Dangling symlink must be refused without creating the target file.
	danglingTarget := filepath.Join(victimDir, "must-not-be-created.txt")
	danglingLock := filepath.Join(dir, ".install-state.lock")
	if err := os.Symlink(danglingTarget, danglingLock); err != nil {
		t.Fatal(err)
	}
	lock, _, acquired = acquireStateDirLock(danglingLock, "babel-install", "")
	if acquired || lock != nil {
		if lock != nil {
			lock.Release()
		}
		t.Fatal("acquireStateDirLock acquired lock through dangling symlink, want refusal")
	}
	if _, err := os.Lstat(danglingTarget); !os.IsNotExist(err) {
		t.Fatalf("dangling symlink target was created: err=%v", err)
	}

	// 3. Directory at lockPath must be refused.
	dirLock := filepath.Join(dir, "dir.lock")
	if err := os.Mkdir(dirLock, 0700); err != nil {
		t.Fatal(err)
	}
	if lock, _, acquired := acquireStateDirLock(dirLock, "inst-dir", ""); acquired || lock != nil {
		if lock != nil {
			lock.Release()
		}
		t.Fatal("acquireStateDirLock succeeded on directory path")
	}

	// 4. Regular lock file still works normally.
	regularLock := filepath.Join(dir, ".valid.lock")
	lock, meta, acquired := acquireStateDirLock(regularLock, "inst-ok", "127.0.0.1:8080")
	if !acquired || lock == nil || meta.InstanceID != "inst-ok" {
		t.Fatalf("expected regular lock acquisition to succeed: acquired=%v meta=%+v", acquired, meta)
	}
	lock.Release()
}

func TestS6_SEC05_CompilerProbeRefusesSelfLoop(t *testing.T) {
	isolateProxyState(t)

	var upstreamHits atomic.Int32
	var seenAuth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		seenAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","model":"gpt-4o-mini","choices":[{"message":{"role":"assistant","content":"pong"}}]}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				APIKey:         "sk-role2-compiler-secret-must-not-cross",
				BaseURL:        upstream.URL + "/v1",
				Model:          "deepseek-chat",
				UpstreamOpenAI: upstream.URL + "/v1",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	babelSrv := httptest.NewServer(newServerMux())
	defer babelSrv.Close()
	babelAddr := babelSrv.Listener.Addr().String()

	// Case A: Direct probeProfileContext with active server listener registered.
	unregister := registerActiveServerListenAddr(babelAddr)
	res := probeProfileContext(context.Background(), Profile{
		Name:    "loop",
		APIKey:  "sk-role2-compiler-secret-must-not-cross",
		BaseURL: "http://" + babelAddr + "/v1",
		Model:   "deepseek-chat",
	})
	if res.OK {
		t.Fatalf("probeProfileContext unexpectedly succeeded against Babel self listener: %+v", res)
	}
	if !strings.Contains(res.Detail, "循环转发") {
		t.Fatalf("probeProfileContext detail=%q, want self-loop rejection", res.Detail)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("compiler probe looped into upstream (hits=%d, auth=%v)", upstreamHits.Load(), seenAuth.Load())
	}

	// Case B: POST /api/test/compiler & /api/config/test while active listener is registered.
	for _, ep := range []string{"/api/test/compiler", "/api/config/test"} {
		payload, _ := json.Marshal(map[string]any{
			"profile_name": "main",
			"base_url":     "http://" + babelAddr + "/v1",
			"api_key":      "sk-role2-compiler-secret-must-not-cross",
			"model":        "deepseek-chat",
		})
		resp, err := http.Post(babelSrv.URL+ep, "application/json", bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		var out compilerTestResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if out.OK {
			t.Fatalf("POST %s unexpectedly succeeded on self-loop: %+v", ep, out)
		}
		if !strings.Contains(out.Detail, "循环转发") {
			t.Fatalf("POST %s detail=%q, want self-loop rejection", ep, out.Detail)
		}
	}

	// Case C: Even without global registerActiveServerListenAddr, handleTestCompiler passes
	// proxyForwardContext(r) so http.LocalAddrContextKey still blocks self-loop.
	unregister()
	payload, _ := json.Marshal(map[string]any{
		"profile_name": "main",
		"base_url":     "http://" + babelAddr + "/v1",
		"api_key":      "sk-role2-compiler-secret-must-not-cross",
		"model":        "deepseek-chat",
	})
	resp, err := http.Post(babelSrv.URL+"/api/test/compiler", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/test/compiler (LocalAddrContextKey): %v", err)
	}
	var out compilerTestResponse
	_ = json.NewDecoder(resp.Body).Decode(&out)
	_ = resp.Body.Close()
	if out.OK || !strings.Contains(out.Detail, "循环转发") {
		t.Fatalf("POST /api/test/compiler without activeListenAddrs should still block via LocalAddrContextKey: %+v", out)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("compiler probe leaked into upstream: hits=%d auth=%v", upstreamHits.Load(), seenAuth.Load())
	}
}

func TestS6_SEC05_TestUpstreamSelfLoopDialGuard(t *testing.T) {
	isolateProxyState(t)

	var targetHits atomic.Int32
	babelTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer babelTarget.Close()
	targetAddr := babelTarget.Listener.Addr().String()
	_, targetPort, err := net.SplitHostPort(targetAddr)
	if err != nil {
		t.Fatal(err)
	}

	// Register targetAddr as an active Babel listener, but send handleTestUpstream a request
	// with a different Host so literal isProxySelfTarget returns false and only the dial-time
	// withActiveServerSelfLoopGuard(proxyForwardContext(r)) blocks the connection (same dial path
	// used after DNS resolution in outbound_http.go:590).
	unregister := registerActiveServerListenAddr(targetAddr)
	defer unregister()

	body, _ := json.Marshal(map[string]any{
		"protocol":     "openai",
		"upstream_url": "http://" + targetAddr + "/v1",
		"model":        "gpt-4o-mini",
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:1/api/test/upstream", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if isProxySelfTarget(req, "http://"+targetAddr+"/v1/chat/completions") {
		t.Fatal("precondition failed: expected literal isProxySelfTarget to be false so dial guard is exercised")
	}

	rec := httptest.NewRecorder()
	handleTestUpstream(rec, req)

	var resp upstreamTestResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.OK || resp.Reachable {
		t.Fatalf("handleTestUpstream unexpectedly reached active Babel listener: %+v", resp)
	}
	if !strings.Contains(resp.Detail, "循环转发") {
		t.Fatalf("handleTestUpstream detail=%q, want dial-time self-loop rejection", resp.Detail)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("dial guard failed to block outbound connection: hits=%d", targetHits.Load())
	}

	// Also verify the DNS-resolution check helper (outbound_http.go:590) matches both
	// http.LocalAddrContextKey (via proxyForwardContext) and registered active listeners.
	localReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:1/api/test/upstream", nil)
	localReq = localReq.WithContext(context.WithValue(localReq.Context(), http.LocalAddrContextKey, &net.TCPAddr{
		IP:   net.ParseIP("127.0.0.1"),
		Port: 19988,
	}))
	guardedCtx := withActiveServerSelfLoopGuard(proxyForwardContext(localReq))
	if !matchesProxySelfListenAddr(guardedCtx, netip.MustParseAddr("127.0.0.1"), "19988") {
		t.Fatal("guarded context failed to match http.LocalAddrContextKey")
	}
	if !matchesProxySelfListenAddr(guardedCtx, netip.MustParseAddr("127.0.0.1"), targetPort) {
		t.Fatal("guarded context failed to match registered active server listen addr")
	}
}

func TestS6_IsolateProxyStateRestoresAll16Globals(t *testing.T) {
	// Snapshot baseline values before subtest.
	proxyPolicyMu.RLock()
	baseMinRunes := proxyMinRunes
	baseSkipNonProse := proxySkipNonProse
	baseValTTL := proxyValidationCacheTTL
	baseNegTTL := proxyNegativeCacheTTL
	baseAutoRepair := proxyAutoRepairLiterals
	baseCompTools := proxyCompressToolDescriptions
	baseDedup := proxyEnableCodeBlockDedup
	baseDomains := append([]string(nil), proxyDefaultDomains...)
	baseKeepRecent := proxyToolResultKeepRecent
	baseWarmupWorkers := proxyWarmupWorkers
	baseCLIOverridesLen := len(proxyCLIPolicyOverrides)
	proxyPolicyMu.RUnlock()

	baseLogRedact := isLogRedactEnabled()
	logsMutex.RLock()
	baseLogsMaxBytes := proxyLogsMaxBytes
	logsMutex.RUnlock()
	baseSem := proxyCompileSem
	baseQueueTimeout := proxyCompileQueueTimeout

	valKey := validationCacheKey{SourceSHA256: "s6-src", CandidateSHA256: "s6-cand", ValidationMode: "compare"}

	t.Run("mutate-all-16", func(t *testing.T) {
		isolateProxyState(t)

		proxyPolicyMu.Lock()
		proxyMinRunes = baseMinRunes + 999
		proxySkipNonProse = !baseSkipNonProse
		proxyValidationCacheTTL = baseValTTL + 7*time.Minute
		proxyNegativeCacheTTL = baseNegTTL + 3*time.Minute
		proxyAutoRepairLiterals = !baseAutoRepair
		proxyCompressToolDescriptions = !baseCompTools
		proxyEnableCodeBlockDedup = !baseDedup
		proxyDefaultDomains = []string{"custom-leaked-domain"}
		proxyToolResultKeepRecent = baseKeepRecent + 5
		proxyWarmupWorkers = baseWarmupWorkers + 4
		proxyCLIPolicyOverrides["min_runes"] = true
		proxyPolicyMu.Unlock()

		validationCache.Put(valKey, newValidation("passed", "compare"), 5*time.Minute)
		negativeCache.Put("s6-neg-key", 5*time.Minute)
		setLogRedactEnabled(!baseLogRedact)
		logsMutex.Lock()
		proxyLogsMaxBytes = baseLogsMaxBytes + 12345
		logsMutex.Unlock()
		proxyCompileSem = newCompileSemaphore(1)
		proxyCompileQueueTimeout = baseQueueTimeout + 250*time.Millisecond
	})

	proxyPolicyMu.RLock()
	defer proxyPolicyMu.RUnlock()
	if proxyMinRunes != baseMinRunes ||
		proxySkipNonProse != baseSkipNonProse ||
		proxyValidationCacheTTL != baseValTTL ||
		proxyNegativeCacheTTL != baseNegTTL ||
		proxyAutoRepairLiterals != baseAutoRepair ||
		proxyCompressToolDescriptions != baseCompTools ||
		proxyEnableCodeBlockDedup != baseDedup ||
		proxyToolResultKeepRecent != baseKeepRecent ||
		proxyWarmupWorkers != baseWarmupWorkers ||
		len(proxyCLIPolicyOverrides) != baseCLIOverridesLen ||
		strings.Join(proxyDefaultDomains, ",") != strings.Join(baseDomains, ",") {
		t.Fatalf("isolateProxyState leaked proxy policy globals after subtest cleanup: minRunes=%d domains=%v cliOverrides=%v",
			proxyMinRunes, proxyDefaultDomains, proxyCLIPolicyOverrides)
	}
	if _, ok := validationCache.Get(valKey); ok {
		t.Fatal("isolateProxyState did not clear validationCache")
	}
	if negativeCache.Get("s6-neg-key") {
		t.Fatal("isolateProxyState did not clear negativeCache")
	}
	if isLogRedactEnabled() != baseLogRedact {
		t.Fatalf("isolateProxyState leaked logRedactEnabled=%v, want %v", isLogRedactEnabled(), baseLogRedact)
	}
	logsMutex.RLock()
	gotLogsMaxBytes := proxyLogsMaxBytes
	logsMutex.RUnlock()
	if gotLogsMaxBytes != baseLogsMaxBytes {
		t.Fatalf("isolateProxyState leaked proxyLogsMaxBytes=%d, want %d", gotLogsMaxBytes, baseLogsMaxBytes)
	}
	if proxyCompileSem != baseSem {
		t.Fatal("isolateProxyState leaked proxyCompileSem")
	}
	if proxyCompileQueueTimeout != baseQueueTimeout {
		t.Fatalf("isolateProxyState leaked proxyCompileQueueTimeout=%v, want %v", proxyCompileQueueTimeout, baseQueueTimeout)
	}
}
