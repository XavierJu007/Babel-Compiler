package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCandidateCacheIdentityIncludesProviderPromptAndExactSource(t *testing.T) {
	dialect := Dialect{Name: "token", Prompt: "public policy", PromptHash: "policy-version"}
	profile := Profile{BaseURL: "https://compiler.example/v1", Model: "model"}
	text := "  a literal  \n"
	baseline := makeCacheKey(dialect, profile, text)
	changedProfile := profile
	changedProfile.BaseURL = "https://other.example/v1"
	changedModel := profile
	changedModel.Model = "other-model"
	changedPrompt := dialect
	changedPrompt.Prompt = "another public policy"
	changedVersion := dialect
	changedVersion.PromptHash = "next-version"
	changedGuidance := dialect
	changedGuidance.Guidance = `{"公开表达":"untrusted reference"}`
	changedCredential := profile
	changedCredential.APIKey = "other-credential"
	for name, key := range map[string]string{
		"provider":          makeCacheKey(dialect, changedProfile, text),
		"model":             makeCacheKey(dialect, changedModel, text),
		"full prompt":       makeCacheKey(changedPrompt, profile, text),
		"prompt version":    makeCacheKey(changedVersion, profile, text),
		"domain data":       makeCacheKey(changedGuidance, profile, text),
		"credential":        makeCacheKey(dialect, changedCredential, text),
		"source whitespace": makeCacheKey(dialect, profile, "a literal"),
	} {
		if key == baseline {
			t.Errorf("%s omitted from cache identity", name)
		}
	}
	for _, address := range []string{
		"https://compiler.example/gateway/complete", "https://compiler.example/gateway/complete/",
		"https://compiler.example/gateway/complete?route=a", "https://other.example/v1",
	} {
		differentEndpoint := profile
		differentEndpoint.BaseURL = address
		if makeCacheKey(dialect, differentEndpoint, text) == baseline {
			t.Errorf("distinct request endpoint shares a candidate: %s", address)
		}
	}
	for _, address := range []string{
		"https://compiler.example/v1/chat/completions", "https://compiler.example/v1/",
	} {
		sameEndpoint := profile
		sameEndpoint.BaseURL = address
		if makeCacheKey(dialect, sameEndpoint, text) != baseline {
			t.Errorf("base URL and its completed endpoint must share a candidate: %s", address)
		}
	}
	sameEndpoint := profile
	sameEndpoint.BaseURL = "  " + profile.BaseURL + " \n"
	if makeCacheKey(dialect, sameEndpoint, text) != baseline {
		t.Fatal("outer URL whitespace changed the actual endpoint identity")
	}
	rotatedKey := profile
	rotatedKey.APIKey = "do-not-store-secret"
	if makeCacheKey(dialect, rotatedKey, text) == baseline {
		t.Fatal("different credentials must not share candidates or in-flight generation")
	}
}

func TestInvalidDiskCacheDoesNotReplaceLiveMap(t *testing.T) {
	isolateCompilerState(t)
	diskCache["preserved"] = CacheEntry{Compiled: "existing"}
	for _, raw := range []string{"null", "{invalid"} {
		if err := os.WriteFile(cacheFilePath(), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		initDiskCache()
		if diskCache["preserved"].Compiled != "existing" {
			t.Fatal("invalid cache replaced live state")
		}
	}
	if err := os.WriteFile(cacheFilePath(), []byte(`{"candidate":{"compiled":"text","audit":"[PASS] legacy"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	initDiskCache()
	if diskCache["candidate"].Compiled != "text" || diskCache["candidate"].Audit != "" {
		t.Fatal("legacy audit must not be restored as evidence")
	}
}

func TestChunkCacheIdentityIncludesHintAndRefreshesLastAccess(t *testing.T) {
	isolateCompilerState(t)

	dialect := Dialect{Name: defaultDialectName, Prompt: composedCompilerPrompt, PromptHash: "v1"}
	profile := Profile{BaseURL: "https://compiler.example/v1/chat/completions", Model: "mock-model"}
	k1 := makeChunkCacheKey(dialect, profile, "chunk body", "first", false, "hint v1")
	k2 := makeChunkCacheKey(dialect, profile, "chunk body", "first", false, "hint v2")
	kEmpty := makeChunkCacheKey(dialect, profile, "chunk body", "first", false, "")
	if k1 == k2 || k1 == kEmpty {
		t.Fatalf("expected chunk hint changes to alter chunk cache key: k1=%s k2=%s kEmpty=%s", k1, k2, kEmpty)
	}

	c0 := "Section 1 source content"
	c1 := "Section 2 source content"
	key0 := makeChunkCacheKey(dialect, profile, c0, "first", true, "")
	key1 := makeChunkCacheKey(dialect, profile, c1, "continuation", true, "")
	staleAccess := time.Now().Unix() - 120
	cacheMutex.Lock()
	diskCache[key0] = CacheEntry{Compiled: "S1_COMPACT", Model: profile.Model, Mode: dialect.Name, LastAccess: staleAccess}
	diskCache[key1] = CacheEntry{Compiled: "S2_COMPACT", Model: profile.Model, Mode: dialect.Name, LastAccess: staleAccess}
	cacheMutex.Unlock()

	beforeHits := proxyMetrics.chunkCacheHitTotal.Load()
	out, err := runParallelChunkGenerationWithOptions(context.Background(), profile, dialect, c0+"\n"+c1, []string{c0, c1}, false, false, chunkStreamHooks{})
	if err != nil {
		t.Fatalf("parallel chunk cache hit failed: %v", err)
	}
	if out != "S1_COMPACT\nS2_COMPACT" {
		t.Fatalf("unexpected cached parallel output: %q", out)
	}
	if proxyMetrics.chunkCacheHitTotal.Load()-beforeHits != 2 {
		t.Fatalf("expected 2 chunk cache hits, got delta=%d", proxyMetrics.chunkCacheHitTotal.Load()-beforeHits)
	}
	cacheMutex.RLock()
	a0, a1 := diskCache[key0].LastAccess, diskCache[key1].LastAccess
	cacheMutex.RUnlock()
	if a0 <= staleAccess || a1 <= staleAccess {
		t.Fatalf("expected chunk hit to refresh LastAccess beyond %d, got a0=%d a1=%d", staleAccess, a0, a1)
	}
}

func BenchmarkEvictCacheIfNeededLocked(b *testing.B) {
	cacheMutex.Lock()
	prev := diskCache
	diskCache = make(map[string]CacheEntry, 1500)
	for i := 0; i < 1500; i++ {
		k := fmt.Sprintf("bench-cache-key-%04d", i)
		diskCache[k] = CacheEntry{
			Compiled:   strings.Repeat("x", 512),
			Model:      "deepseek-chat",
			Mode:       "mixed",
			CreatedAt:  "2026-01-01T00:00:00Z",
			LastAccess: int64(i),
		}
	}
	cacheMutex.Unlock()
	defer func() {
		cacheMutex.Lock()
		diskCache = prev
		cacheMutex.Unlock()
	}()

	b.ReportAllocs()
	b.ResetTimer()
	cacheMutex.Lock()
	for i := 0; i < b.N; i++ {
		evictCacheIfNeededLocked()
	}
	cacheMutex.Unlock()
}

func BenchmarkSetDiskCacheEntryAndEvict(b *testing.B) {
	cacheMutex.Lock()
	prev := diskCache
	diskCache = make(map[string]CacheEntry, 1500)
	diskCacheTrackedValid = false
	for i := 0; i < 1500; i++ {
		k := fmt.Sprintf("bench-init-%04d", i)
		setDiskCacheEntryLocked(k, CacheEntry{
			Compiled:   strings.Repeat("x", 512),
			Model:      "deepseek-chat",
			Mode:       "mixed",
			CreatedAt:  "2026-01-01T00:00:00Z",
			LastAccess: int64(i),
		})
	}
	evictCacheIfNeededLocked()
	cacheMutex.Unlock()
	defer func() {
		cacheMutex.Lock()
		diskCache = prev
		diskCacheTrackedValid = false
		cacheMutex.Unlock()
	}()

	keys := make([]string, 256)
	for i := range keys {
		keys[i] = fmt.Sprintf("bench-hot-%03d", i)
	}
	entry := CacheEntry{
		Compiled:   strings.Repeat("y", 512),
		Model:      "deepseek-chat",
		Mode:       "mixed",
		CreatedAt:  "2026-01-01T00:00:00Z",
		LastAccess: 99999,
	}

	b.ReportAllocs()
	b.ResetTimer()
	cacheMutex.Lock()
	for i := 0; i < b.N; i++ {
		setDiskCacheEntryLocked(keys[i&255], entry)
		evictCacheIfNeededLocked()
	}
	cacheMutex.Unlock()
}

func TestSetDiskCacheEntryIncrementalBytesAndEvictionParity(t *testing.T) {
	isolateCompilerState(t)
	t.Setenv("BABEL_CACHE_MAX_BYTES", "900")

	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedValid = false

	setDiskCacheEntryLocked("k1", CacheEntry{Compiled: strings.Repeat("a", 200), LastAccess: 100})
	setDiskCacheEntryLocked("k2", CacheEntry{Compiled: strings.Repeat("b", 200), LastAccess: 200})
	// Overwrite existing key with a larger entry, then smaller entry.
	setDiskCacheEntryLocked("k1", CacheEntry{Compiled: strings.Repeat("a", 300), LastAccess: 250})
	setDiskCacheEntryLocked("k1", CacheEntry{Compiled: strings.Repeat("a", 150), LastAccess: 260})
	if got, want := diskCacheTrackedBytes, diskCacheApproxBytesLocked(); got != want {
		cacheMutex.Unlock()
		t.Fatalf("tracked bytes mismatch before eviction: tracked=%d approx=%d", got, want)
	}

	setDiskCacheEntryLocked("k3", CacheEntry{Compiled: strings.Repeat("c", 250), LastAccess: 300})
	setDiskCacheEntryLocked("k4", CacheEntry{Compiled: strings.Repeat("d", 250), LastAccess: 400})
	evictCacheIfNeededLocked()
	if got, want := diskCacheTrackedBytes, diskCacheApproxBytesLocked(); got != want {
		cacheMutex.Unlock()
		t.Fatalf("tracked bytes mismatch after eviction: tracked=%d approx=%d", got, want)
	}
	if diskCacheTrackedBytes > 900 {
		cacheMutex.Unlock()
		t.Fatalf("expected tracked bytes <= 900 after eviction, got %d", diskCacheTrackedBytes)
	}
	if _, hasK2 := diskCache["k2"]; hasK2 {
		cacheMutex.Unlock()
		t.Fatalf("expected oldest entry k2 (LastAccess=200) to be evicted")
	}
	if _, hasK4 := diskCache["k4"]; !hasK4 {
		cacheMutex.Unlock()
		t.Fatalf("expected newest entry k4 (LastAccess=400) to be kept")
	}
	cacheMutex.Unlock()

	// Env budget change after clearAllRuntimeCaches() must take effect immediately even with setDiskCacheEntryLocked.
	clearAllRuntimeCaches()
	t.Setenv("BABEL_CACHE_MAX_BYTES", "600")
	cacheMutex.Lock()
	setDiskCacheEntryLocked("e1", CacheEntry{Compiled: strings.Repeat("e", 250), LastAccess: 10})
	setDiskCacheEntryLocked("e2", CacheEntry{Compiled: strings.Repeat("f", 250), LastAccess: 20})
	evictCacheIfNeededLocked()
	_, hasE1 := diskCache["e1"]
	_, hasE2 := diskCache["e2"]
	bytesAfter := diskCacheTrackedBytes
	cacheMutex.Unlock()
	if hasE1 || !hasE2 || bytesAfter > 600 {
		t.Fatalf("expected updated BABEL_CACHE_MAX_BYTES=600 to evict e1 and keep e2: hasE1=%v hasE2=%v bytes=%d", hasE1, hasE2, bytesAfter)
	}
}

func TestValidationCacheSaveDoesNotRewriteDiskCache(t *testing.T) {
	isolateCompilerState(t)
	validationCache.Reset()
	oldPersist := proxyValidationCachePersist
	proxyValidationCachePersist = true
	t.Cleanup(func() { proxyValidationCachePersist = oldPersist })

	// Sync mode: scheduleValidationCacheSave writes babel.valcache.json without creating babel.cache.json.
	vk := validationCacheKey{SourceSHA256: "src-val-only", CandidateSHA256: "cand-val-only", ValidationMode: "compare"}
	validationCache.Put(vk, newValidation("passed", "llm_compare"), 5*time.Minute)
	scheduleValidationCacheSave()

	if _, err := os.Stat(validationCacheFilePath()); err != nil {
		t.Fatalf("expected validation cache file to be written: %v", err)
	}
	if _, err := os.Stat(cacheFilePath()); !os.IsNotExist(err) {
		t.Fatalf("scheduleValidationCacheSave must not write diskCache file, got err=%v", err)
	}

	// Async flusher mode: validation-only flush still must not touch babel.cache.json.
	_ = os.Remove(validationCacheFilePath())
	stopFlush := startAsyncCacheFlusher(10 * time.Millisecond)
	vk2 := validationCacheKey{SourceSHA256: "src-val-async", CandidateSHA256: "cand-val-async", ValidationMode: "compare"}
	validationCache.Put(vk2, newValidation("passed", "llm_compare"), 5*time.Minute)
	scheduleValidationCacheSave()
	stopFlush()

	if _, err := os.Stat(validationCacheFilePath()); err != nil {
		t.Fatalf("expected async validation cache file to be written: %v", err)
	}
	if _, err := os.Stat(cacheFilePath()); !os.IsNotExist(err) {
		t.Fatalf("async validation-only flush must not write diskCache file, got err=%v", err)
	}
}

func TestCLISingleRequestRecoveryTracksCacheBytes(t *testing.T) {
	isolateCompilerState(t)
	source := strings.Repeat("Always inspect all callers before editing any shared contract. ", 4)
	staleCandidate := "role:assistant -> inspect callers"
	freshCandidate := "role:assistant\n├inspect callers before editing shared contracts\n└preserve existing tests and behavior (" + strings.Repeat("z", 120) + ")"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) < 2 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if body.Messages[0].Content == verifyGatePrompt {
			var payload map[string]string
			_ = json.Unmarshal([]byte(body.Messages[1].Content), &payload)
			if payload["candidate"] == staleCandidate {
				writeModelContent(w, `{"pass":false,"missing":["missing shared contract requirement"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, freshCandidate)
	}))
	defer srv.Close()

	req := CompileReq{
		Text:       source,
		APIKey:     "fixture-key",
		BaseURL:    srv.URL,
		Model:      "fixture-model",
		Verify:     true,
		StrictGate: true,
	}
	prof, err := resolveCompileProfile(loadConfig(), req)
	if err != nil {
		t.Fatal(err)
	}
	key, err := candidateCacheKey(req, prof)
	if err != nil {
		t.Fatal(err)
	}
	cacheMutex.Lock()
	setDiskCacheEntryLocked(key, CacheEntry{
		Compiled:   staleCandidate,
		Model:      prof.Model,
		Mode:       defaultDialectName,
		CreatedAt:  time.Now().Format(time.RFC3339),
		LastAccess: time.Now().Unix(),
	})
	cacheMutex.Unlock()

	var stderr bytes.Buffer
	res, err := compileCLISingleRequestWithRecovery(req, true, true, &stderr)
	if err != nil {
		t.Fatalf("compileCLISingleRequestWithRecovery failed: %v", err)
	}
	if res.Compiled != freshCandidate {
		t.Fatalf("expected fresh candidate %q, got %q", freshCandidate, res.Compiled)
	}

	cacheMutex.Lock()
	tracked := diskCacheTrackedBytes
	approx := diskCacheApproxBytesLocked()
	cached := diskCache[key].Compiled
	cacheMutex.Unlock()
	if cached != freshCandidate {
		t.Fatalf("expected diskCache updated to %q, got %q", freshCandidate, cached)
	}
	if tracked != approx {
		t.Fatalf("diskCacheTrackedBytes drifted after CLI recovery: tracked=%d approx=%d", tracked, approx)
	}
}

func TestCacheKeysIsolateThinkingControls(t *testing.T) {
	dialect := getDialect(defaultDialectName)
	base := Profile{Name: "p", APIKey: "k", BaseURL: "https://api.example.com/v1", Model: "gpt-4o-mini"}
	disabled := base
	disabled.DisableThinking = true
	effortNone := base
	effortNone.ReasoningEffort = "none"
	effortLow := base
	effortLow.ReasoningEffort = "low"
	effortDefault := base
	effortDefault.ReasoningEffort = "default"

	kBase := makeCacheKey(dialect, base, "prompt text")
	if makeCacheKey(dialect, effortDefault, "prompt text") != kBase {
		t.Fatal("ReasoningEffort='default' should normalize to empty in makeCacheKey")
	}
	for name, other := range map[string]Profile{
		"disable_thinking": disabled,
		"effort_none":      effortNone,
		"effort_low":       effortLow,
	} {
		if makeCacheKey(dialect, other, "prompt text") == kBase {
			t.Fatalf("makeCacheKey collided when %s changed", name)
		}
		if makeChunkCacheKey(dialect, other, "chunk", "first", false, "") == makeChunkCacheKey(dialect, base, "chunk", "first", false, "") {
			t.Fatalf("makeChunkCacheKey collided when %s changed", name)
		}
	}
	if makeCacheKey(dialect, effortNone, "prompt text") == makeCacheKey(dialect, effortLow, "prompt text") {
		t.Fatal("makeCacheKey collided between effort=none and effort=low")
	}

	req := CompileReq{Text: "source text"}
	vkBase := makeValidationCacheKey(req, "blind", base, base, "candidate")
	if makeValidationCacheKey(req, "blind", disabled, base, "candidate") == vkBase {
		t.Fatal("validationCacheKey collided when auditor DisableThinking changed")
	}
	if makeValidationCacheKey(req, "blind", base, effortLow, "candidate") == vkBase {
		t.Fatal("validationCacheKey collided when reader ReasoningEffort changed")
	}
	if makeValidationCacheKey(req, "blind", effortDefault, base, "candidate") != vkBase {
		t.Fatal("validationCacheKey should normalize auditor ReasoningEffort='default' to empty")
	}
}

func TestAsyncCacheFlusherStopFlushesDirtyFlagsOnStop(t *testing.T) {
	isolateCompilerState(t)
	oldPersist := proxyValidationCachePersist
	proxyValidationCachePersist = true
	t.Cleanup(func() { proxyValidationCachePersist = oldPersist })

	stopFlush := startAsyncCacheFlusher(time.Hour)
	cacheMutex.Lock()
	setDiskCacheEntryLocked("stop-flush-key", CacheEntry{Compiled: "persisted-on-stop", Model: "m", Mode: defaultDialectName})
	cacheMutex.Unlock()
	validationCache.Put(validationCacheKey{SourceSHA256: "s1", CandidateSHA256: "c1", ValidationMode: "compare"}, newValidation("passed", "llm_compare"), 5*time.Minute)

	// Simulate dirty flags set right as stop() runs without trigger consumed.
	cacheFlushDiskDirty.Store(true)
	cacheFlushValDirty.Store(true)
	stopFlush()

	if cacheFlushDiskDirty.Load() || cacheFlushValDirty.Load() {
		t.Fatal("expected dirty flags cleared by stop()")
	}
	rawCache, err := os.ReadFile(cacheFilePath())
	if err != nil || !strings.Contains(string(rawCache), "persisted-on-stop") {
		t.Fatalf("expected disk cache flushed on stop(), err=%v body=%s", err, string(rawCache))
	}
	rawVal, err := os.ReadFile(validationCacheFilePath())
	if err != nil || !strings.Contains(string(rawVal), "cand") && !strings.Contains(string(rawVal), "c1") {
		t.Fatalf("expected validation cache flushed on stop(), err=%v body=%s", err, string(rawVal))
	}
}

func TestNegativeCacheShardedConcurrencyAndExpiration(t *testing.T) {
	store := newNegativeCacheStore(64)
	store.Put("expiring", 15*time.Millisecond)
	if !store.Get("expiring") {
		t.Fatal("expected fresh key to hit")
	}
	time.Sleep(30 * time.Millisecond)
	if store.Get("expiring") {
		t.Fatal("expected expired key to miss")
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				key := fmt.Sprintf("neg-worker-%d-%d", id, i%32)
				store.Put(key, time.Minute)
				_ = store.Get(key)
				_ = store.Get(fmt.Sprintf("neg-miss-%d-%d", id, i))
			}
		}(g)
	}
	wg.Wait()

	for idx, shard := range store.shards {
		shard.mu.RLock()
		n := len(shard.entries)
		capShard := shard.capacity
		shard.mu.RUnlock()
		if n > capShard {
			t.Fatalf("shard %d exceeded capacity: len=%d cap=%d", idx, n, capShard)
		}
	}

	store.Reset()
	for idx, shard := range store.shards {
		shard.mu.RLock()
		n := len(shard.entries)
		shard.mu.RUnlock()
		if n != 0 {
			t.Fatalf("shard %d not empty after Reset: len=%d", idx, n)
		}
	}
}

func BenchmarkNegativeCacheParallelGetMiss(b *testing.B) {
	store := newNegativeCacheStore(negativeCacheCapacity)
	keys := make([]string, 1024)
	for i := range keys {
		keys[i] = fmt.Sprintf("miss-key-%04d", i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = store.Get(keys[i&1023])
			i++
		}
	})
}

func BenchmarkNegativeCacheParallelGetHotHit(b *testing.B) {
	store := newNegativeCacheStore(negativeCacheCapacity)
	keys := make([]string, 64)
	for i := range keys {
		keys[i] = fmt.Sprintf("hit-key-%02d", i)
		store.Put(keys[i], time.Hour)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = store.Get(keys[i&63])
			i++
		}
	})
}

func TestSaveCacheFailurePreservesDirtyFlagAndThrottlesWarning(t *testing.T) {
	isolateCompilerState(t)
	oldPersist := proxyValidationCachePersist
	proxyValidationCachePersist = true
	t.Cleanup(func() { proxyValidationCachePersist = oldPersist })

	// Replace target files with directories so os.Rename fails cleanly on all platforms.
	if err := os.Mkdir(cacheFilePath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(validationCacheFilePath(), 0700); err != nil {
		t.Fatal(err)
	}

	var warnBuf bytes.Buffer
	cachePersistWarnMu.Lock()
	prevWriter := cachePersistWarnWriter
	prevLast := cachePersistWarnLastAt
	prevSuppressed := cachePersistWarnSuppressed
	cachePersistWarnWriter = &warnBuf
	cachePersistWarnLastAt = make(map[string]time.Time)
	cachePersistWarnSuppressed = make(map[string]int64)
	cachePersistWarnMu.Unlock()
	t.Cleanup(func() {
		cachePersistWarnMu.Lock()
		cachePersistWarnWriter = prevWriter
		cachePersistWarnLastAt = prevLast
		cachePersistWarnSuppressed = prevSuppressed
		cachePersistWarnMu.Unlock()
		cacheFlushDiskDirty.Store(false)
		cacheFlushValDirty.Store(false)
	})

	cacheFlushDiskDirty.Store(false)
	cacheFlushValDirty.Store(false)

	scheduleDiskCacheSave()
	if !cacheFlushDiskDirty.Load() {
		t.Fatal("expected cacheFlushDiskDirty to remain true after disk cache save failure")
	}
	scheduleDiskCacheSave()

	scheduleValidationCacheSave()
	if !cacheFlushValDirty.Load() {
		t.Fatal("expected cacheFlushValDirty to remain true after validation cache save failure")
	}
	scheduleValidationCacheSave()

	cachePersistWarnMu.Lock()
	out := warnBuf.String()
	diskSupp := cachePersistWarnSuppressed["disk_cache"]
	valSupp := cachePersistWarnSuppressed["validation_cache"]
	cachePersistWarnMu.Unlock()

	if strings.Count(out, "disk_cache") != 1 || strings.Count(out, "validation_cache") != 1 {
		t.Fatalf("expected exactly 1 throttled warning per kind, got:\n%s", out)
	}
	if diskSupp != 1 || valSupp != 1 {
		t.Fatalf("expected 1 suppressed warning per kind, got disk=%d val=%d", diskSupp, valSupp)
	}
}


