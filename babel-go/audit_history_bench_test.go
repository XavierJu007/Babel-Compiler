package main

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func seedProductionAuditHistoryForBench(b *testing.B, records int) {
	b.Helper()
	homeDir := b.TempDir()
	b.Setenv("HOME", homeDir)
	b.Setenv("USERPROFILE", homeDir)

	oldMaxEntries := auditHistoryMaxEntries
	oldMaxBytes := auditHistoryMaxBytes
	oldRetention := auditHistoryRetentionDays
	oldPersist := auditHistoryPersistEnabled.Swap(false)

	auditHistoryMaxEntries = records + 32
	auditHistoryMaxBytes = 256 << 20
	auditHistoryRetentionDays = 30

	b.Cleanup(func() {
		auditHistory.mu.Lock()
		auditHistory.resetLocked()
		auditHistory.dirty = false
		auditHistory.mu.Unlock()
		auditHistoryMaxEntries = oldMaxEntries
		auditHistoryMaxBytes = oldMaxBytes
		auditHistoryRetentionDays = oldRetention
		auditHistoryPersistEnabled.Store(oldPersist)
	})

	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.dirty = false
	auditHistory.mu.Unlock()

	// Use 64 distinct realistic prompt/compiled pairs to model repeated Coding Agent system prompts
	// and deduplicated blob storage in production.
	const blobVariants = 64
	origBlobs := make([]string, blobVariants)
	compBlobs := make([]string, blobVariants)
	for i := 0; i < blobVariants; i++ {
		origBlobs[i] = fmt.Sprintf("System policy variant #%d: preserve all exact CLI flags (`--json`, `--profile`), endpoints (`/api/config`, `/v1/messages`), and numeric invariants (timeout <= 30s, retries >= 3) across every engineering task.", i)
		compBlobs[i] = fmt.Sprintf("Policy #%d: keep `--json`,`--profile`,`/api/config`,`/v1/messages`,timeout<=30s,retries>=3.", i)
	}

	protocols := []string{"anthropic", "openai", "gemini", "responses"}
	decisions := []string{"adopted", "local_fast", "kept_original", "dry_run_would_adopt"}
	reasons := []telemetry.ReasonCode{
		telemetry.ReasonAdoptedCache,
		telemetry.ReasonAdoptedLocal,
		telemetry.ReasonFirstSeenWarmup,
		telemetry.ReasonDryRun,
	}
	now := time.Now()
	baseUnix := now.Add(-6 * 24 * time.Hour).Unix()

	for i := 0; i < records; i++ {
		v := i % blobVariants
		ts := baseUnix + int64(i)*5
		if ts > now.Unix() {
			ts = now.Unix()
		}
		t := time.Unix(ts, 0)
		rc := reasons[i%len(reasons)]
		label, _ := telemetry.ReasonMeta(rc)
		entry := AuditHistoryEntry{
			ID:               fmt.Sprintf("ah-%d", i),
			CreatedAt:        t.UTC().Format(time.RFC3339),
			UnixTS:           ts,
			Timestamp:        t.Format("15:04:05"),
			Source:           "proxy",
			Protocol:         protocols[i%len(protocols)],
			Role:             "system",
			Decision:         decisions[i%len(decisions)],
			Strategy:         string(rc),
			ValidationMethod: "local_guards",
			UpstreamStatus:   200,
			ElapsedMs:        int64(2 + i%15),
			CacheHit:         rc == telemetry.ReasonAdoptedCache,
			OriginalTokens:   1800 + i%400,
			CompiledTokens:   1100 + i%200,
			SavedTokens:      700 + i%200,
			RequestID:        fmt.Sprintf("req-%d", i),
			ClientName:       "Claude Code",
			UpstreamModel:    "claude-sonnet-4-5",
			Mode:             "live",
			ReasonCode:       rc,
			ReasonLabel:      label,
			Original:         origBlobs[v],
			Compiled:         compBlobs[v],
			preSanitizedBody: true,
			preSanitizedReason: true,
		}
		auditHistory.mu.Lock()
		auditHistory.insertLocked(entry, now)
		auditHistory.mu.Unlock()
	}
}

func benchmarkProductionAuditHistoryQuery(b *testing.B, records int) {
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)
	seedProductionAuditHistoryForBench(b, records)
	runtime.GC()
	runtime.ReadMemStats(&mAfter)
	if mAfter.HeapAlloc > mBefore.HeapAlloc {
		b.ReportMetric(float64(mAfter.HeapAlloc-mBefore.HeapAlloc)/(1024*1024), "heap_MB")
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		entries, pagination, _, _ := queryAuditHistory("proxy", "adopted", "anthropic", "7d", "", 1, 20, true)
		if len(entries) != 20 {
			b.Fatalf("expected 20 entries, got %d (pagination=%+v)", len(entries), pagination)
		}
	}
}

func benchmarkProductionAuditHistoryPersistAndLoad(b *testing.B, records int) {
	seedProductionAuditHistoryForBench(b, records)
	path := auditHistoryFilePath()
	b.ResetTimer()
	var fileBytes int64
	for i := 0; i < b.N; i++ {
		auditHistory.mu.Lock()
		auditHistory.markDirtyLocked()
		auditHistory.mu.Unlock()
		saveAuditHistory()
		if fi, err := os.Stat(path); err == nil {
			fileBytes = fi.Size()
		} else {
			b.Fatalf("expected persisted audit history at %s: %v", path, err)
		}
		auditHistory.mu.Lock()
		auditHistory.resetLocked()
		auditHistory.mu.Unlock()
		loadAuditHistory()
		auditHistory.mu.RLock()
		got := auditHistory.activeCountLocked()
		auditHistory.mu.RUnlock()
		if got != records {
			b.Fatalf("reloaded audit history count = %d, want %d", got, records)
		}
	}
	if fileBytes > 0 {
		b.ReportMetric(float64(fileBytes)/(1024*1024), "file_MB")
	}
}

func BenchmarkAuditHistoryQuery_10k(b *testing.B)  { benchmarkProductionAuditHistoryQuery(b, 10_000) }
func BenchmarkAuditHistoryQuery_100k(b *testing.B) { benchmarkProductionAuditHistoryQuery(b, 100_000) }

func BenchmarkAuditHistoryPersistAndLoad_10k(b *testing.B) {
	benchmarkProductionAuditHistoryPersistAndLoad(b, 10_000)
}
func BenchmarkAuditHistoryPersistAndLoad_100k(b *testing.B) {
	benchmarkProductionAuditHistoryPersistAndLoad(b, 100_000)
}
