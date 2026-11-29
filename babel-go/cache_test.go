package main

import (
	"context"
	"os"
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
