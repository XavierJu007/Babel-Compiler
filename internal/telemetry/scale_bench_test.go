package telemetry

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func seedLedgerStore(n int, now time.Time) *MemoryLedgerStore {
	store := NewMemoryLedgerStore(n + 16)
	protocols := []string{"anthropic", "openai", "gemini", "responses"}
	clients := []string{"Claude Code", "Codex", "Gemini CLI", "OpenAI SDK"}
	models := []string{"claude-sonnet-4-5", "gpt-4o", "gemini-2.5-pro", "gpt-5.4"}
	reasons := []ReasonCode{
		ReasonAdoptedLLM, ReasonAdoptedLocal, ReasonAdoptedCache,
		ReasonTooShort, ReasonFirstSeenWarmup, ReasonUpstreamCachePrefixGuard,
	}
	pricing := PricingSnapshot{
		ConsumerInputUSDPer1M:  5.0,
		CompilerInputUSDPer1M:  0.28,
		CompilerOutputUSDPer1M: 0.42,
		CacheReadDiscount:      0.9,
		Configured:             true,
	}
	spanSec := int64(6 * 24 * 3600)
	for i := 0; i < n; i++ {
		rc := reasons[i%len(reasons)]
		saved := int64(0)
		outcome := "passthrough"
		compSrc := "passthrough"
		if rc == ReasonAdoptedLLM || rc == ReasonAdoptedLocal || rc == ReasonAdoptedCache {
			saved = 1200 + int64(i%800)
			outcome = "adopted"
			if rc == ReasonAdoptedLocal {
				compSrc = "local"
			} else {
				compSrc = "llm"
			}
		}
		_ = store.AppendRequest(RequestCompleted{
			RequestID:            fmt.Sprintf("r-%d", i),
			Timestamp:            now.Add(-time.Duration(int64(i)%spanSec) * time.Second),
			Protocol:             protocols[i%len(protocols)],
			ClientName:           clients[i%len(clients)],
			UpstreamModel:        models[i%len(models)],
			Outcome:              outcome,
			Mode:                 "live",
			Strategy:             string(rc),
			CompressionSource:    compSrc,
			CacheHit:             rc == ReasonAdoptedCache,
			UpstreamOK:           true,
			UpstreamStatus:       200,
			ReasonCode:           rc,
			OriginalTokens:       4000 + int64(i%2000),
			SavedTokens:          saved,
			CompilerInputTokens:  1000,
			CompilerOutputTokens: 400,
			ExactMetering:        i%2 == 0,
			PricingSnapshot:      pricing,
		})
	}
	return store
}

func benchmarkLedgerQueryScale(b *testing.B, records int) {
	now := time.Now()
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)
	store := seedLedgerStore(records, now)
	runtime.GC()
	runtime.ReadMemStats(&mAfter)
	var heapMB float64
	if mAfter.HeapAlloc > mBefore.HeapAlloc {
		heapMB = float64(mAfter.HeapAlloc-mBefore.HeapAlloc) / (1024 * 1024)
	}
	b.ReportMetric(heapMB, "heap_MB")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep, err := store.QueryReport("7d", now)
		if err != nil || rep.ProxyActual.Requests == 0 {
			b.Fatalf("unexpected query result: err=%v reqs=%d", err, rep.ProxyActual.Requests)
		}
	}
}

func BenchmarkLedgerQuery_10k(b *testing.B)  { benchmarkLedgerQueryScale(b, 10_000) }
func BenchmarkLedgerQuery_100k(b *testing.B) { benchmarkLedgerQueryScale(b, 100_000) }
func BenchmarkLedgerQuery_1M(b *testing.B)   { benchmarkLedgerQueryScale(b, 1_000_000) }

func benchmarkLedgerPersistScale(b *testing.B, records int) {
	now := time.Now()
	store := seedLedgerStore(records, now)
	path := filepath.Join(b.TempDir(), fmt.Sprintf("ledger_%d.json", records))
	b.ResetTimer()
	var fileBytes int64
	for i := 0; i < b.N; i++ {
		store.mu.Lock()
		store.dirty = true
		store.mu.Unlock()
		if err := store.Save(path); err != nil {
			b.Fatalf("Save failed: %v", err)
		}
		if fi, err := os.Stat(path); err == nil {
			fileBytes = fi.Size()
		}
		loaded := NewMemoryLedgerStore(records + 16)
		if err := loaded.Load(path); err != nil {
			b.Fatalf("Load failed: %v", err)
		}
		if loaded.Count() != records {
			b.Fatalf("count mismatch: got %d want %d", loaded.Count(), records)
		}
	}
	if fileBytes > 0 {
		b.ReportMetric(float64(fileBytes)/(1024*1024), "file_MB")
	}
}

func BenchmarkLedgerPersistAndLoad_10k(b *testing.B)  { benchmarkLedgerPersistScale(b, 10_000) }
func BenchmarkLedgerPersistAndLoad_100k(b *testing.B) { benchmarkLedgerPersistScale(b, 100_000) }
func BenchmarkLedgerPersistAndLoad_1M(b *testing.B)   { benchmarkLedgerPersistScale(b, 1_000_000) }

func benchmarkHistoryStoreQueryScale(b *testing.B, records int) {
	now := time.Now()
	store := NewMemoryHistoryStore(records + 16)
	protocols := []string{"anthropic", "openai", "gemini", "responses"}
	for i := 0; i < records; i++ {
		_ = store.Append(HistoryRecord{
			ID:            fmt.Sprintf("h-%d", i),
			UnixTS:        now.Add(-time.Duration(i%86400) * time.Second).Unix(),
			Source:        "proxy",
			Protocol:      protocols[i%len(protocols)],
			ClientName:    "Claude Code",
			UpstreamModel: "claude-sonnet-4-5",
			Decision:      "adopted",
			ReasonCode:    ReasonAdoptedCache,
			ReasonLabel:   "缓存命中",
			OriginalTok:   2000,
			CompiledTok:   1200,
			SavedTok:      800,
		})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		items, _, filtered := store.Query(HistoryFilter{
			Protocol: "anthropic",
			Decision: "adopted",
			Range:    "24h",
			Page:     1,
			PageSize: 20,
		}, now)
		if len(items) != 20 || filtered == 0 {
			b.Fatalf("unexpected history query: len=%d filtered=%d", len(items), filtered)
		}
	}
}

func BenchmarkHistoryQuery_10k(b *testing.B)  { benchmarkHistoryStoreQueryScale(b, 10_000) }
func BenchmarkHistoryQuery_100k(b *testing.B) { benchmarkHistoryStoreQueryScale(b, 100_000) }
func BenchmarkHistoryQuery_1M(b *testing.B)   { benchmarkHistoryStoreQueryScale(b, 1_000_000) }

// BenchmarkBoundedCallIDSet_SustainedPostCap verifies O(1) amortized steady-state insertion
// and eviction after reaching DefaultMaxModelCalls (200k) capacity (R4-P2-01).
func BenchmarkBoundedCallIDSet_SustainedPostCap(b *testing.B) {
	const capSize = DefaultMaxModelCalls
	set := newBoundedCallIDSet(DefaultLedgerRetention, capSize)
	baseTS := time.Now().Unix() - 3600
	for i := 0; i < capSize; i++ {
		if !set.Accept("seed-"+strconv.Itoa(i), baseTS+int64(i/1000)) {
			b.Fatalf("unexpected duplicate during seed at %d", i)
		}
	}
	if got := set.Len(); got != capSize {
		b.Fatalf("seeded len=%d, want %d", got, capSize)
	}
	// Pre-generate unique post-cap keys so benchmark measures boundedCallIDSet.Accept itself.
	keys := make([]string, b.N)
	for i := 0; i < b.N; i++ {
		keys[i] = "post-" + strconv.Itoa(i)
	}
	postTS := baseTS + 1000
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !set.Accept(keys[i], postTS+int64(i/1000)) {
			b.Fatalf("unexpected duplicate on unique post-cap key %s", keys[i])
		}
	}
	b.StopTimer()
	if got := set.Len(); got != capSize {
		b.Fatalf("post-cap len=%d, want %d", got, capSize)
	}
}
