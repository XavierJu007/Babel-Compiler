package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestTokenCountCachesLazyInitConcurrent(t *testing.T) {
	t.Run("shardedTokenCountCache", func(t *testing.T) {
		cache := newShardedTokenCountCache(1024)
		for i, shard := range cache.shards {
			if shard.entries != nil || shard.slots != nil || shard.inited.Load() {
				t.Fatalf("shard %d eagerly allocated before first Put", i)
			}
		}

		// Untouched shard Get returns (0, false) without allocating.
		k0 := tokenCountCacheKey{sum: sha256SumString("cold-miss"), enc: 2}
		if got, ok := cache.Get(k0); ok || got != 0 {
			t.Fatalf("expected cold miss, got (%d, %v)", got, ok)
		}
		if cache.shardFor(k0).entries != nil {
			t.Fatal("Get unexpectedly allocated shard backing map")
		}

		// Single Put only allocates its target shard.
		cache.Put(k0, 42)
		allocated := 0
		for _, shard := range cache.shards {
			if shard.entries != nil {
				allocated++
			}
		}
		if allocated != 1 {
			t.Fatalf("expected exactly 1 lazily allocated shard, got %d", allocated)
		}
		if got, ok := cache.Get(k0); !ok || got != 42 {
			t.Fatalf("expected hit 42, got (%d, %v)", got, ok)
		}

		// Concurrent Get/Put under -race across all shards.
		var wg sync.WaitGroup
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					key := tokenCountCacheKey{sum: sha256SumString(fmt.Sprintf("tc-%d-%d", id, i)), enc: 2}
					_, _ = cache.Get(key)
					cache.Put(key, i+1)
					if got, ok := cache.Get(key); ok && got != i+1 {
						t.Errorf("mismatch for %d-%d: got %d want %d", id, i, got, i+1)
					}
				}
			}(g)
		}
		wg.Wait()
		for i, shard := range cache.shards {
			if len(shard.entries) > len(shard.slots) {
				t.Fatalf("shard %d entries=%d > slots=%d", i, len(shard.entries), len(shard.slots))
			}
		}
	})

	t.Run("shardedBPEMedPieceCache", func(t *testing.T) {
		cache := newShardedBPEMedPieceCache()
		for i, shard := range cache.shards {
			if shard.entries != nil || shard.slots != nil || shard.inited.Load() {
				t.Fatalf("bpe shard %d eagerly allocated before first Put", i)
			}
		}
		if got, ok := cache.Get("cold-piece-12345", 2); ok || got != 0 {
			t.Fatalf("expected cold miss, got (%d, %v)", got, ok)
		}

		cache.Put("warm-piece-12345", 2, 5)
		allocated := 0
		for _, shard := range cache.shards {
			if shard.entries != nil {
				allocated++
			}
		}
		if allocated != 1 {
			t.Fatalf("expected exactly 1 lazily allocated bpe shard, got %d", allocated)
		}
		if got, ok := cache.Get("warm-piece-12345", 2); !ok || got != 5 {
			t.Fatalf("expected hit 5, got (%d, %v)", got, ok)
		}

		var wg sync.WaitGroup
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					piece := fmt.Sprintf("medium_piece_%02d_%03d", id, i)
					_, _ = cache.Get(piece, 1)
					cache.Put(piece, 1, (i%7)+1)
					_, _ = cache.Get(piece, 1)
				}
			}(g)
		}
		wg.Wait()
		for i, shard := range cache.shards {
			if len(shard.entries) > len(shard.slots) {
				t.Fatalf("bpe shard %d entries=%d > slots=%d", i, len(shard.entries), len(shard.slots))
			}
		}
	})
}

func TestValidationCacheLazyInitConcurrentAndSnapshot(t *testing.T) {
	cache := newShardedValidationCache(256)
	for i, shard := range cache.shards {
		if shard.entries != nil || shard.order != nil || shard.inited.Load() {
			t.Fatalf("validation shard %d eagerly allocated before first Put", i)
		}
	}

	// Untouched Get, Snapshot, and Reset must not allocate or panic.
	coldKey := validationCacheKey{SourceSHA256: "deadbeef", CandidateSHA256: "abcdef01", ValidationMode: "compare"}
	if _, ok := cache.Get(coldKey); ok {
		t.Fatal("expected cold validation cache miss")
	}
	if snap := cache.Snapshot(time.Now()); len(snap) != 0 {
		t.Fatalf("expected empty snapshot, got %d", len(snap))
	}
	for _, shard := range cache.shards {
		shard.Reset()
		if shard.entries != nil || shard.order != nil {
			t.Fatal("Reset unexpectedly allocated backing structures")
		}
	}

	// First Put lazily allocates only its shard.
	cache.Put(coldKey, ValidationResult{Status: "passed"}, time.Minute)
	allocated := 0
	for _, shard := range cache.shards {
		if shard.entries != nil {
			allocated++
		}
	}
	if allocated != 1 {
		t.Fatalf("expected 1 lazily allocated validation shard, got %d", allocated)
	}
	if got, ok := cache.Get(coldKey); !ok || got.Status != "passed" {
		t.Fatalf("expected cached passed result, got (%+v, %v)", got, ok)
	}
	if snap := cache.Snapshot(time.Now()); len(snap) != 1 {
		t.Fatalf("expected 1 snapshot entry, got %d", len(snap))
	}

	// Concurrent Get/Put/Snapshot/Reset under -race.
	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				k := validationCacheKey{
					SourceSHA256:    fmt.Sprintf("%x-src-%d", id, i),
					CandidateSHA256: fmt.Sprintf("%x-cand-%d", (id+i)&0xf, i),
					ValidationMode:  "compare",
				}
				_, _ = cache.Get(k)
				cache.Put(k, ValidationResult{Status: "passed"}, time.Minute)
				if i%25 == 0 {
					_ = cache.Snapshot(time.Now())
				}
				if i%40 == 0 && id == 0 {
					for _, shard := range cache.shards {
						shard.Reset()
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestDomainBuiltinPacksLazyInitConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			packs := getBuiltinDomainPacks()
			if len(packs) < 5 {
				t.Errorf("expected >=5 builtin domain packs, got %d", len(packs))
				return
			}
			for _, req := range []string{"common", "api-contract", "application-security", "coding-agent"} {
				if _, ok := packs[req]; !ok {
					t.Errorf("missing builtin domain pack %q", req)
				}
			}
		}()
	}
	wg.Wait()
}

func TestUIAssetsLazyInitConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			paths := uiAssetPaths()
			if len(paths) == 0 {
				t.Error("uiAssetPaths returned empty")
				return
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+paths[0], nil)
			serveUIAsset(rec, req)
			if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
				t.Errorf("serveUIAsset(%s) failed: status=%d len=%d", paths[0], rec.Code, rec.Body.Len())
			}
		}()
	}
	wg.Wait()
}
