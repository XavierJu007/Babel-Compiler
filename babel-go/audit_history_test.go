package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func isolateAuditHistoryState(t *testing.T) string {
	t.Helper()
	isolateProxyState(t)

	prevMaxEntries := auditHistoryMaxEntries
	prevMaxBytes := auditHistoryMaxBytes
	prevRetentionDays := auditHistoryRetentionDays
	prevPersist := auditHistoryPersistEnabled.Swap(false)
	prevRedact := isLogRedactEnabled()

	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.dirty = false
	auditHistory.mu.Unlock()

	t.Cleanup(func() {
		auditHistoryPersistMu.Lock()
		auditHistory.mu.Lock()
		auditHistory.resetLocked()
		auditHistory.dirty = false
		auditHistory.mu.Unlock()
		auditHistoryPersistMu.Unlock()

		auditHistoryMaxEntries = prevMaxEntries
		auditHistoryMaxBytes = prevMaxBytes
		auditHistoryRetentionDays = prevRetentionDays
		auditHistoryPersistEnabled.Store(prevPersist)
		setLogRedactEnabled(prevRedact)
	})

	return os.Getenv("HOME")
}

func TestAuditHistoryMandatoryRedactionIgnoresToggle(t *testing.T) {
	isolateAuditHistoryState(t)
	// Even if real-time proxy log redaction toggle is disabled, persistent audit history must NEVER store raw secrets.
	setLogRedactEnabled(false)

	recordProxyAuditHistory(ProxyLog{
		ID:       "px-secret-1",
		Protocol: "gemini",
		Role:     "user bearer Bearer tok_abcdef1234567890",
		Decision: "adopted",
		Strategy: "deep",
		Ratio:    "120→60 tok",
		Reason:   "upstream https://generativelanguage.googleapis.com/v1beta?key=AIzaSySecretTokenValue1234567890",
		Original: "openai=sk-proj-abcdefghijklmnopqrstuvwxyz123456 and gemini=AIzaSyAnotherSecretToken987654321",
		Compiled: "openai=sk-proj-abcdefghijklmnopqrstuvwxyz123456 compressed",
	})

	entry, ok := findAuditHistoryByID("px-secret-1")
	if !ok {
		t.Fatalf("expected audit history entry px-secret-1")
	}
	if !entry.Redacted {
		t.Fatalf("expected entry.Redacted = true when secrets are scrubbed")
	}
	for _, secret := range []string{
		"sk-proj-abcdefghijklmnopqrstuvwxyz123456",
		"AIzaSySecretTokenValue1234567890",
		"AIzaSyAnotherSecretToken987654321",
		"tok_abcdef1234567890",
	} {
		if strings.Contains(entry.Original, secret) ||
			strings.Contains(entry.Compiled, secret) ||
			strings.Contains(entry.Reason, secret) ||
			strings.Contains(entry.Role, secret) {
			t.Fatalf("secret %q leaked into audit entry: %+v", secret, entry)
		}
	}
}

func TestAuditHistoryDiskPersistenceDedup0600AndRetention(t *testing.T) {
	homeDir := isolateAuditHistoryState(t)
	now := time.Now()
	sharedBody := strings.Repeat("System prompt invariant requirement block. ", 25)

	auditHistory.mu.Lock()
	auditHistory.insertLocked(AuditHistoryEntry{
		ID:        "aud-old-expired",
		UnixTS:    now.Add(-40 * 24 * time.Hour).Unix(),
		CreatedAt: now.Add(-40 * 24 * time.Hour).Format(time.RFC3339),
		Timestamp: now.Add(-40 * 24 * time.Hour).Format("2006-01-02 15:04:05"),
		Source:    "proxy",
		Protocol:  "openai",
		Role:      "system",
		Decision:  "kept_original",
		Original:  "expired entry",
		Compiled:  "expired entry",
	}, now.Add(-40*24*time.Hour))

	for i := 0; i < 3; i++ {
		ts := now.Add(-time.Duration(i) * time.Minute)
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:               fmt.Sprintf("aud-dedup-%d", i),
			UnixTS:           ts.Unix(),
			CreatedAt:        ts.Format(time.RFC3339),
			Timestamp:        ts.Format("2006-01-02 15:04:05"),
			Source:           "proxy",
			Protocol:         "anthropic",
			Role:             "system",
			Decision:         "adopted",
			ValidationMethod: "blind_read",
			Ratio:            "200→100 tok",
			SavedTokens:      100,
			OriginalTokens:   200,
			CompiledTokens:   100,
			Original:         sharedBody,
			Compiled:         "Shortened invariant summary.",
		}, ts)
	}
	auditHistory.mu.Unlock()

	saveAuditHistory()
	histPath := filepath.Join(homeDir, ".babel_audit_history.json")
	info, err := os.Stat(histPath)
	if err != nil {
		t.Fatalf("expected persisted file at %s: %v", histPath, err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Fatalf("expected file mode 0600, got %o", mode)
	}

	rawDisk, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatalf("read persisted audit file: %v", err)
	}
	var persisted persistedAuditHistoryFile
	if err := json.Unmarshal(rawDisk, &persisted); err != nil {
		t.Fatalf("unmarshal persisted audit file: %v", err)
	}
	if persisted.SchemaVersion != auditHistorySchemaVersion {
		t.Fatalf("schema version = %q, want %q", persisted.SchemaVersion, auditHistorySchemaVersion)
	}
	if len(persisted.Entries) != 3 {
		t.Fatalf("expected 3 non-expired entries, got %d", len(persisted.Entries))
	}
	// Shared Original across 3 entries + distinct Compiled => only 2 unique blobs on disk.
	if len(persisted.Blobs) != 2 {
		t.Fatalf("expected 2 deduplicated blobs on disk, got %d", len(persisted.Blobs))
	}

	// Simulate restart: wipe memory and reload from disk.
	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.mu.Unlock()

	loadAuditHistory()
	entries, _, summary, storage := queryAuditHistory("all", "all", "all", "all", "", 1, 20, false)
	if len(entries) != 3 {
		t.Fatalf("reloaded entries = %d, want 3", len(entries))
	}
	if got := storage["dedup_saved_bytes"].(int64); got <= 0 {
		t.Fatalf("expected dedup_saved_bytes > 0 after reload, got %d", got)
	}
	if got := summary["adopted_count"].(int); got != 3 {
		t.Fatalf("expected adopted_count = 3, got %d", got)
	}
	if _, expiredPresent := findAuditHistoryByID("aud-old-expired"); expiredPresent {
		t.Fatalf("expired >30d entry should have been pruned")
	}
}

func TestAuditHistoryByteBudgetEvictsOldestBodies(t *testing.T) {
	isolateAuditHistoryState(t)
	auditHistoryMaxBytes = 4200

	now := time.Now()
	for i := 0; i < 4; i++ {
		ts := now.Add(time.Duration(i) * time.Second)
		orig := fmt.Sprintf("entry-%d-", i) + strings.Repeat(fmt.Sprintf("%c", 'A'+i), 2000)
		comp := fmt.Sprintf("short-%d", i)
		auditHistory.mu.Lock()
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:        fmt.Sprintf("evict-%d", i),
			UnixTS:    ts.Unix(),
			CreatedAt: ts.Format(time.RFC3339),
			Timestamp: ts.Format("2006-01-02 15:04:05"),
			Source:    "compile",
			Protocol:  "compiler",
			Role:      "compile",
			Decision:  "adopted",
			Original:  orig,
			Compiled:  comp,
		}, ts)
		auditHistory.mu.Unlock()
	}

	entries, _, _, storage := queryAuditHistory("all", "all", "all", "all", "", 1, 20, false)
	if len(entries) != 4 {
		t.Fatalf("expected 4 metadata entries preserved after body eviction, got %d", len(entries))
	}
	if unique := storage["unique_bytes"].(int64); unique > auditHistoryMaxBytes {
		t.Fatalf("expected unique_bytes <= %d, got %d", auditHistoryMaxBytes, unique)
	}
	if evicted := storage["evicted_bodies"].(int64); evicted == 0 {
		t.Fatalf("expected oldest entry bodies to be evicted under byte budget")
	}
	oldest, _ := findAuditHistoryByID("evict-0")
	if !oldest.BodyEvicted || !strings.Contains(oldest.Original, "已自动回收旧审计记录全文") {
		t.Fatalf("expected oldest entry body eviction notice, got %+v", oldest)
	}
	newest, _ := findAuditHistoryByID("evict-3")
	if newest.BodyEvicted {
		t.Fatalf("expected newest entry body to remain intact")
	}
}

func TestAuditHistoryHooksAndHTTPAPI(t *testing.T) {
	isolateAuditHistoryState(t)

	// 1. Proxy entry + upstream usage + outcome update + compile entries (pass & fail).
	longPrompt := strings.Repeat("Deterministic system instruction block with parameters. ", 10)
	insertProxyLog(ProxyLog{
		ID:               "px-hook-1",
		Protocol:         "openai",
		Role:             "system",
		Decision:         "adopted",
		Strategy:         "deep",
		ValidationMethod: "llm_compare",
		Ratio:            "200→100 tok",
		Reason:           "语义无损压缩",
		Original:         longPrompt,
		Compiled:         "Concise deterministic system instruction.",
	})
	applyUpstreamUsageSync([]string{"px-hook-1"}, 200, 100, proxyUpstreamUsage{
		PromptTokens: 150,
		CachedTokens: 60,
	})
	markProxyLogsUpstreamOutcomeWithStatusSync([]string{"px-hook-1"}, "upstream_error", "upstream 502 bad gateway", http.StatusBadGateway)

	cResp := CompileResp{
		Compiled: "Preserve X=42.",
		Strategy: "deep",
		Reason:   "编译校验通过",
		Validation: ValidationResult{
			Status: "passed",
			Method: "blind_read",
		},
	}
	cResp.Stats.OriginalTokens = 30
	cResp.Stats.CompiledTokens = 10
	cResp.Stats.CompressionRatio = "30→10 tok (-66.7%)"
	recordCompileAuditHistory(CompileReq{
		Text:    "Please preserve constraint X=42 strictly and omit filler.",
		Mode:    "deep",
		Domains: []string{"coding-agent"},
	}, cResp, nil)

	recordCompileAuditHistory(CompileReq{
		Text: "Broken prompt with sk-ant-secret1234567890abcdef",
		Mode: "fast",
	}, CompileResp{}, fmt.Errorf("upstream timeout"))

	handler, err := newServerHandler("127.0.0.1:18080")
	if err != nil {
		t.Fatalf("newServerHandler: %v", err)
	}

	// Verify /api/history?view=summary pagination & summary fields.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/history?view=summary&page=1&page_size=2", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/history status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Entries    []AuditHistoryEntry `json:"entries"`
		Pagination map[string]any      `json:"pagination"`
		Summary    map[string]any      `json:"summary"`
		Storage    map[string]any      `json:"storage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /api/history: %v", err)
	}
	if len(listResp.Entries) != 2 || int(listResp.Pagination["total_entries"].(float64)) != 3 || int(listResp.Pagination["total_pages"].(float64)) != 2 {
		t.Fatalf("unexpected pagination=%+v entries=%d", listResp.Pagination, len(listResp.Entries))
	}

	// Verify protocol alias ("compile" -> "compiler") and decision filter ("upstream_error" & "error").
	for _, queryURL := range []string{
		"http://127.0.0.1:18080/api/history?source=compile&protocol=compile&decision=failed",
		"http://127.0.0.1:18080/api/history?source=compile&protocol=compiler&decision=failed",
	} {
		fReq := httptest.NewRequest(http.MethodGet, queryURL, nil)
		fRec := httptest.NewRecorder()
		handler.ServeHTTP(fRec, fReq)
		if fRec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d", queryURL, fRec.Code)
		}
		var fResp struct {
			Entries []AuditHistoryEntry `json:"entries"`
		}
		_ = json.Unmarshal(fRec.Body.Bytes(), &fResp)
		if len(fResp.Entries) != 1 || fResp.Entries[0].Decision != "failed" || !fResp.Entries[0].Redacted {
			t.Fatalf("unexpected filtered compile entries for %s: %+v", queryURL, fResp.Entries)
		}
	}

	// Verify proxy summary omits large body & detail endpoint restores it, with upstream usage + status=502 preserved.
	pxListReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/history?view=summary&source=proxy&decision=upstream_error", nil)
	pxListRec := httptest.NewRecorder()
	handler.ServeHTTP(pxListRec, pxListReq)
	var pxList struct {
		Entries []AuditHistoryEntry `json:"entries"`
	}
	_ = json.Unmarshal(pxListRec.Body.Bytes(), &pxList)
	if len(pxList.Entries) != 1 {
		t.Fatalf("expected 1 proxy upstream_error entry, got %d", len(pxList.Entries))
	}
	item := pxList.Entries[0]
	if !item.TextOmitted || item.Original != "" || item.UpstreamStatus != 502 || item.RealPromptTokens != 150 || item.SavedTokens != 0 {
		t.Fatalf("unexpected summarized proxy history item: %+v", item)
	}

	// Fetch detail by ID.
	detReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/history?id=px-hook-1", nil)
	detRec := httptest.NewRecorder()
	handler.ServeHTTP(detRec, detReq)
	if detRec.Code != http.StatusOK {
		t.Fatalf("detail status=%d", detRec.Code)
	}
	var detResp struct {
		Entry AuditHistoryEntry `json:"entry"`
	}
	_ = json.Unmarshal(detRec.Body.Bytes(), &detResp)
	if detResp.Entry.Original != longPrompt || detResp.Entry.TextOmitted {
		t.Fatalf("expected full restored detail, got %+v", detResp.Entry)
	}

	// Unknown ID returns 404; POST returns 405.
	notFoundRec := httptest.NewRecorder()
	handler.ServeHTTP(notFoundRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/history?id=missing-id", nil))
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown id, got %d", notFoundRec.Code)
	}
	methodRec := httptest.NewRecorder()
	postReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18080/api/history", bytes.NewReader([]byte(`{}`)))
	postReq.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(methodRec, postReq)
	if methodRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /api/history, got %d", methodRec.Code)
	}

	// DELETE /api/logs clears live proxy ring buffer WITHOUT deleting persistent audit history.
	delLogsReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:18080/api/logs", nil)
	delLogsReq.Header.Set("Content-Type", "application/json")
	delLogsRec := httptest.NewRecorder()
	handler.ServeHTTP(delLogsRec, delLogsReq)
	if delLogsRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/logs status=%d", delLogsRec.Code)
	}
	afterDelLogs, _, _, _ := queryAuditHistory("all", "all", "all", "all", "", 1, 20, false)
	if len(afterDelLogs) != 3 {
		t.Fatalf("DELETE /api/logs must NOT wipe persistent audit history; got %d entries", len(afterDelLogs))
	}

	// DELETE /api/history clears persistent history.
	delHistReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:18080/api/history", nil)
	delHistReq.Header.Set("Content-Type", "application/json")
	delHistRec := httptest.NewRecorder()
	handler.ServeHTTP(delHistRec, delHistReq)
	if delHistRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/history status=%d", delHistRec.Code)
	}
	afterDelHist, _, _, _ := queryAuditHistory("all", "all", "all", "all", "", 1, 20, false)
	if len(afterDelHist) != 0 {
		t.Fatalf("expected 0 entries after DELETE /api/history, got %d", len(afterDelHist))
	}
}

func TestAuditHistoryExportExceeds100PageSize(t *testing.T) {
	isolateAuditHistoryState(t)
	now := time.Now()
	auditHistory.mu.Lock()
	for i := 0; i < 125; i++ {
		ts := now.Add(time.Duration(i) * time.Millisecond)
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:       fmt.Sprintf("exp-%03d", i),
			UnixTS:   ts.Unix(),
			Source:   "compile",
			Protocol: "compiler",
			Role:     "compile",
			Decision: "adopted",
			Original: fmt.Sprintf("prompt-%d", i),
			Compiled: fmt.Sprintf("short-%d", i),
		}, ts)
	}
	auditHistory.mu.Unlock()

	handler, err := newServerHandler("127.0.0.1:18080")
	if err != nil {
		t.Fatalf("newServerHandler: %v", err)
	}
	// Summary list caps page_size at 100, while non-summary export allows up to auditHistoryMaxEntries.
	sumRec := httptest.NewRecorder()
	handler.ServeHTTP(sumRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/history?view=summary&page=1&page_size=200", nil))
	var sumPayload struct {
		Entries []AuditHistoryEntry `json:"entries"`
	}
	_ = json.Unmarshal(sumRec.Body.Bytes(), &sumPayload)
	if len(sumPayload.Entries) != 100 {
		t.Fatalf("summary view should cap page_size at 100, got %d", len(sumPayload.Entries))
	}

	expRec := httptest.NewRecorder()
	handler.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/history?page=1&page_size=200", nil))
	var expPayload struct {
		Entries []AuditHistoryEntry `json:"entries"`
	}
	_ = json.Unmarshal(expRec.Body.Bytes(), &expPayload)
	if len(expPayload.Entries) != 125 {
		t.Fatalf("export view should return all 125 entries, got %d", len(expPayload.Entries))
	}
}

func TestAuditHistorySavePreservesDirtyOnFailureAndClearsOnSuccess(t *testing.T) {
	isolateAuditHistoryState(t)

	recordProxyAuditHistory(ProxyLog{
		ID:       "aud-dirty-retry-1",
		Protocol: "openai",
		Role:     "user",
		Decision: "adopted",
		Ratio:    "100→50 tok",
		Original: "original prompt text",
		Compiled: "short prompt",
	})

	// Make auditHistoryFilePath() a non-empty directory so os.Rename(tmp, path) fails.
	histPath := auditHistoryFilePath()
	if err := os.MkdirAll(filepath.Join(histPath, "blocker"), 0700); err != nil {
		t.Fatal(err)
	}

	saveAuditHistory()

	auditHistory.mu.RLock()
	stillDirty := auditHistory.dirty
	auditHistory.mu.RUnlock()
	if !stillDirty {
		t.Fatalf("expected auditHistory.dirty to remain true after saveAuditHistory rename failure")
	}

	// Remove the blocker and retry saveAuditHistory(); dirty must clear and entry must persist.
	if err := os.RemoveAll(histPath); err != nil {
		t.Fatal(err)
	}
	saveAuditHistory()

	auditHistory.mu.RLock()
	dirtyAfter := auditHistory.dirty
	auditHistory.mu.RUnlock()
	if dirtyAfter {
		t.Fatalf("expected auditHistory.dirty to clear after successful os.Rename")
	}

	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.mu.Unlock()
	loadAuditHistory()

	loaded, ok := findAuditHistoryByID("aud-dirty-retry-1")
	if !ok || loaded.Compiled != "short prompt" {
		t.Fatalf("expected entry persisted after retry, got ok=%v loaded=%+v", ok, loaded)
	}
}

func isolateAuditHistoryBenchState(b *testing.B) string {
	b.Helper()
	homeDir := b.TempDir()
	b.Setenv("HOME", homeDir)

	prevMaxEntries := auditHistoryMaxEntries
	prevMaxBytes := auditHistoryMaxBytes
	prevRetentionDays := auditHistoryRetentionDays
	prevPersist := auditHistoryPersistEnabled.Swap(false)
	prevRedact := isLogRedactEnabled()

	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.dirty = false
	auditHistory.mu.Unlock()

	b.Cleanup(func() {
		auditHistoryPersistMu.Lock()
		auditHistory.mu.Lock()
		auditHistory.resetLocked()
		auditHistory.dirty = false
		auditHistory.mu.Unlock()
		auditHistoryPersistMu.Unlock()

		auditHistoryMaxEntries = prevMaxEntries
		auditHistoryMaxBytes = prevMaxBytes
		auditHistoryRetentionDays = prevRetentionDays
		auditHistoryPersistEnabled.Store(prevPersist)
		setLogRedactEnabled(prevRedact)
	})

	return homeDir
}

func BenchmarkAuditHistoryScale5K(b *testing.B) {
	b.Run("Insert5K", func(b *testing.B) {
		isolateAuditHistoryBenchState(b)
		auditHistoryMaxEntries = 5000
		auditHistoryMaxBytes = maxAuditHistoryMaxBytesCap
		now := time.Now()
		body := strings.Repeat("Shared invariant system prompt text without secrets. ", 250) // ~13KB
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			id := fmt.Sprintf("aud-ins-%d", i)
			ts := now.Add(time.Duration(i) * time.Millisecond)
			auditHistory.mu.Lock()
			auditHistory.insertLocked(AuditHistoryEntry{
				ID:       id,
				UnixTS:   ts.Unix(),
				Source:   "proxy",
				Protocol: "openai",
				Role:     "system",
				Decision: "adopted",
				Original: body,
				Compiled: "short summary",
			}, ts)
			auditHistory.mu.Unlock()
		}
	})

	b.Run("FindAndOutcome5K", func(b *testing.B) {
		isolateAuditHistoryBenchState(b)
		auditHistoryMaxEntries = 5000
		auditHistoryMaxBytes = maxAuditHistoryMaxBytesCap
		now := time.Now()
		body := strings.Repeat("Shared invariant system prompt text without secrets. ", 250)
		auditHistory.mu.Lock()
		for i := 0; i < 5000; i++ {
			ts := now.Add(time.Duration(i) * time.Millisecond)
			auditHistory.insertLocked(AuditHistoryEntry{
				ID:       fmt.Sprintf("aud-find-%04d", i),
				UnixTS:   ts.Unix(),
				Source:   "proxy",
				Protocol: "openai",
				Role:     "system",
				Decision: "adopted",
				Original: body,
				Compiled: "short summary",
			}, ts)
		}
		auditHistory.mu.Unlock()

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			target := fmt.Sprintf("aud-find-%04d", i%5000)
			if _, ok := findAuditHistoryByID(target); !ok {
				b.Fatalf("missing %s", target)
			}
			updateProxyAuditHistoryOutcome([]string{target}, "upstream_error", "upstream 502", 502)
		}
	})

	b.Run("SearchASCII5K_NoMatch", func(b *testing.B) {
		isolateAuditHistoryBenchState(b)
		auditHistoryMaxEntries = 5000
		auditHistoryMaxBytes = maxAuditHistoryMaxBytesCap
		now := time.Now()
		body := strings.Repeat("System prompt invariant requirement block with structured rules and constraints. ", 180)
		auditHistory.mu.Lock()
		for i := 0; i < 5000; i++ {
			ts := now.Add(time.Duration(i) * time.Millisecond)
			auditHistory.insertLocked(AuditHistoryEntry{
				ID:       fmt.Sprintf("aud-q-%04d", i),
				UnixTS:   ts.Unix(),
				Source:   "proxy",
				Protocol: "openai",
				Role:     "system",
				Decision: "adopted",
				Original: fmt.Sprintf("entry-%04d %s", i, body),
				Compiled: fmt.Sprintf("short-%04d", i),
			}, ts)
		}
		auditHistory.mu.Unlock()

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			entries, _, _, _ := queryAuditHistory("all", "all", "all", "all", "nonexistent_needle_xyz", 1, 20, true)
			if len(entries) != 0 {
				b.Fatalf("expected 0 entries, got %d", len(entries))
			}
		}
	})

	b.Run("Load5K_SharedBlobs", func(b *testing.B) {
		isolateAuditHistoryBenchState(b)
		auditHistoryMaxEntries = 5000
		auditHistoryMaxBytes = maxAuditHistoryMaxBytesCap
		now := time.Now()
		sharedBlobs := make([]string, 10)
		for j := range sharedBlobs {
			sharedBlobs[j] = fmt.Sprintf("blob-%d ", j) + strings.Repeat("Shared system prompt block with rules and constraints. ", 220)
		}
		auditHistory.mu.Lock()
		for i := 0; i < 5000; i++ {
			ts := now.Add(time.Duration(i) * time.Millisecond)
			auditHistory.insertLocked(AuditHistoryEntry{
				ID:       fmt.Sprintf("aud-load-%04d", i),
				UnixTS:   ts.Unix(),
				Source:   "proxy",
				Protocol: "openai",
				Role:     "system",
				Decision: "adopted",
				Original: sharedBlobs[i%len(sharedBlobs)],
				Compiled: fmt.Sprintf("short-%d", i%len(sharedBlobs)),
			}, ts)
		}
		auditHistory.mu.Unlock()
		saveAuditHistory()

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			loadAuditHistory()
		}
	})
}

func TestAuditHistorySearchASCIIZeroAllocAndNonASCIIFallback(t *testing.T) {
	isolateAuditHistoryState(t)
	now := time.Now()
	body := strings.Repeat("System instruction text without target needle. ", 300)

	auditHistory.mu.Lock()
	auditHistory.insertLocked(AuditHistoryEntry{
		ID:       "aud-cjk",
		UnixTS:   now.Unix(),
		Source:   "proxy",
		Protocol: "openai",
		Role:     "user",
		Decision: "adopted",
		Original: "非ASCII关键词 Café 检查",
		Compiled: "short",
	}, now)
	auditHistory.mu.Unlock()

	entries, pag, _, _ := queryAuditHistory("all", "all", "all", "all", "café", 1, 20, true)
	if len(entries) != 1 || entries[0].ID != "aud-cjk" || pag["filtered_total"].(int) != 1 {
		t.Fatalf("expected non-ASCII match for café, got entries=%+v pag=%+v", entries, pag)
	}

	item := AuditHistoryEntry{
		Source:   "proxy",
		Protocol: "openai",
		Role:     "system",
		Decision: "adopted",
		Reason:   "compiled ok",
		Original: body,
		Compiled: body,
	}
	allocs := testing.AllocsPerRun(50, func() {
		if matchesAuditHistoryFilter(&item, "all", "all", "all", "all", "nonexistent_needle", now.Unix()) {
			t.Fatal("unexpected match")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs for ASCII matchesAuditHistoryFilter, got %.1f", allocs)
	}
}

func TestAuditHistoryRingCompactionAndO1Lookup(t *testing.T) {
	isolateAuditHistoryState(t)
	auditHistoryMaxEntries = 100
	now := time.Now()

	auditHistory.mu.Lock()
	for i := 0; i < 2500; i++ {
		ts := now.Add(time.Duration(i) * time.Millisecond)
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:             fmt.Sprintf("ring-%04d", i),
			UnixTS:         ts.Unix(),
			Source:         "proxy",
			Protocol:       "openai",
			Role:           "system",
			Decision:       "adopted",
			Ratio:          "200→100 tok",
			OriginalTokens: 200,
			CompiledTokens: 100,
			SavedTokens:    100,
			Original:       fmt.Sprintf("orig-%04d", i),
			Compiled:       fmt.Sprintf("comp-%04d", i),
		}, ts)
	}
	auditHistory.mu.Unlock()

	// Evicted IDs must not be found; newest 100 IDs (2400..2499) must be found in O(1).
	if _, ok := findAuditHistoryByID("ring-0000"); ok {
		t.Fatalf("expected evicted entry ring-0000 to be absent")
	}
	if _, ok := findAuditHistoryByID("ring-2399"); ok {
		t.Fatalf("expected evicted entry ring-2399 to be absent")
	}
	got, ok := findAuditHistoryByID("ring-2450")
	if !ok || got.Original != "orig-2450" {
		t.Fatalf("expected ring-2450 intact, got ok=%v got=%+v", ok, got)
	}

	// Pagination must stay newest-first (ring-2499 down to ring-2400).
	page1, pag, _, _ := queryAuditHistory("all", "all", "all", "all", "", 1, 20, false)
	if pag["total_entries"].(int) != 100 || len(page1) != 20 || page1[0].ID != "ring-2499" || page1[19].ID != "ring-2480" {
		t.Fatalf("unexpected page1 after ring compaction: pag=%+v first=%q last=%q", pag, page1[0].ID, page1[len(page1)-1].ID)
	}

	// Outcome & usage updates via O(1) index.
	updateProxyAuditHistoryUsage([]string{"ring-2450"}, 200, 100, proxyUpstreamUsage{PromptTokens: 320, CachedTokens: 80})
	updateProxyAuditHistoryOutcome([]string{"ring-2450"}, "upstream_error", "status 502", 502)
	updated, ok := findAuditHistoryByID("ring-2450")
	if !ok || updated.RealPromptTokens != 320 || updated.UpstreamStatus != 502 || updated.Decision != "upstream_error" || updated.SavedTokens != 0 {
		t.Fatalf("unexpected updated entry via O(1) index: ok=%v updated=%+v", ok, updated)
	}

	// Persistence round-trip preserves newest-first order.
	saveAuditHistory()
	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.mu.Unlock()
	loadAuditHistory()

	reloaded, _, _, _ := queryAuditHistory("all", "all", "all", "all", "", 1, 20, false)
	if len(reloaded) != 20 || reloaded[0].ID != "ring-2499" || reloaded[19].ID != "ring-2480" {
		t.Fatalf("unexpected order after save/load round-trip: first=%q last=%q", reloaded[0].ID, reloaded[len(reloaded)-1].ID)
	}
}

func TestAuditHistorySaveNonBlockingConcurrentReadersAndWriters(t *testing.T) {
	isolateAuditHistoryState(t)
	now := time.Now()
	body := strings.Repeat("Concurrent persistence benchmark payload without secrets. ", 100)

	auditHistory.mu.Lock()
	for i := 0; i < 1000; i++ {
		ts := now.Add(time.Duration(i) * time.Millisecond)
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:       fmt.Sprintf("conc-%04d", i),
			UnixTS:   ts.Unix(),
			Source:   "proxy",
			Protocol: "openai",
			Role:     "system",
			Decision: "adopted",
			Original: fmt.Sprintf("%s-%d", body, i),
			Compiled: "short",
		}, ts)
	}
	auditHistory.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			saveAuditHistory()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _, _, _ = queryAuditHistory("all", "all", "all", "all", "payload", 1, 20, true)
			_, _ = findAuditHistoryByID("conc-0500")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 1000; i < 1100; i++ {
			recordProxyAuditHistory(ProxyLog{
				ID:       fmt.Sprintf("conc-%04d", i),
				Protocol: "openai",
				Role:     "user",
				Decision: "adopted",
				Ratio:    "100→50 tok",
				Original: body,
				Compiled: "short",
			})
		}
	}()
	wg.Wait()

	// Final save must persist all 1100 entries with dirty cleared.
	saveAuditHistory()
	auditHistory.mu.RLock()
	dirtyAfter := auditHistory.dirty
	activeAfter := auditHistory.activeCountLocked()
	auditHistory.mu.RUnlock()
	if dirtyAfter || activeAfter != 1100 {
		t.Fatalf("expected dirty=false and active=1100 after final save, got dirty=%v active=%d", dirtyAfter, activeAfter)
	}
}

func TestAuditHistorySanitizeOversizedSameAsOrigAndNegativeUnixTSLoad(t *testing.T) {
	isolateAuditHistoryState(t)

	// 1) sanitizeAuditHistoryEntry with bodySanitized=true aliases truncated Original and Compiled.
	oversized := strings.Repeat("audit-clean-payload-0123456789abcdef\n", maxProxyLogTextBytes/37+120)
	entry := AuditHistoryEntry{
		ID:       "ah-oversized-same",
		Original: oversized,
		Compiled: oversized,
	}
	sanitizeAuditHistoryEntry(&entry, true, true)
	if entry.Compiled != entry.Original || !strings.HasSuffix(entry.Original, "\n...[truncated]") {
		t.Fatalf("expected truncated Original==Compiled, got lenOrig=%d lenComp=%d", len(entry.Original), len(entry.Compiled))
	}
	if unsafe.StringData(entry.Original) != unsafe.StringData(entry.Compiled) {
		t.Fatal("expected sanitizeAuditHistoryEntry to alias truncated Original and Compiled")
	}

	// 2) loadAuditHistory treats negative UnixTS like 0 (outOfOrderTS=true, ignored by minUnixTS).
	nowUnix := time.Now().Unix()
	doc := persistedAuditHistoryFile{
		SchemaVersion: auditHistorySchemaVersion,
		Entries: []persistedAuditEntry{
			{ID: "neg-ts", UnixTS: -42, Source: "proxy", Protocol: "openai", Role: "user", Decision: "kept_original"},
			{ID: "pos-ts", UnixTS: nowUnix, Source: "proxy", Protocol: "openai", Role: "user", Decision: "kept_original"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditHistoryFilePath(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	loadAuditHistory()

	auditHistory.mu.RLock()
	outOfOrder := auditHistory.outOfOrderTS
	minTS := auditHistory.minUnixTS
	active := auditHistory.activeCountLocked()
	auditHistory.mu.RUnlock()

	if !outOfOrder {
		t.Fatal("expected loadAuditHistory to mark outOfOrderTS=true for negative UnixTS")
	}
	if minTS != nowUnix {
		t.Fatalf("expected minUnixTS=%d (ignoring negative UnixTS), got %d", nowUnix, minTS)
	}
	if active != 2 {
		t.Fatalf("expected 2 loaded entries, got %d", active)
	}
}

func TestAuditHistoryStreamSaveByteCompatibleAndNoRehashLoad(t *testing.T) {
	isolateAuditHistoryState(t)
	now := time.Now().Truncate(time.Second)

	metering := &telemetry.MeteringDetail{
		OriginalTokens: 300,
		SentTokens:     180,
		SavedTokens:    120,
		Precision:      "mixed",
	}
	sharedOrig := "System prompt with <tags> & \"quotes\" and 中文 invariants\nline2"
	compA := "Compact <tags> & \"quotes\" 中文"

	auditHistory.mu.Lock()
	for i := 0; i < 4; i++ {
		ts := now.Add(time.Duration(i) * time.Second)
		comp := compA
		if i == 3 {
			comp = sharedOrig
		}
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:             fmt.Sprintf("stream-%d", i),
			UnixTS:         ts.Unix(),
			CreatedAt:      ts.Format(time.RFC3339),
			Timestamp:      ts.Format("2006-01-02 15:04:05"),
			Source:         "proxy",
			Protocol:       "anthropic",
			Role:           "system",
			Decision:       "adopted",
			Strategy:       "llm",
			Domains:        []string{"coding-agent", "ops"},
			OriginalTokens: 300,
			CompiledTokens: 180,
			SavedTokens:    120,
			BlockReasons: []telemetry.BlockReason{
				{Role: "system", Strategy: "llm", ReasonCode: telemetry.ReasonAdoptedLLM, ReasonLabel: "LLM 编译"},
			},
			WhyAdopted: []string{"语义等价 <100%> & 校验通过"},
			Stages: []telemetry.StageTiming{
				{Name: "compile", Label: "编译", Executed: true, Status: "passed", DurationMs: 12.5},
			},
			Metering: metering,
			Original: sharedOrig,
			Compiled: comp,
		}, ts)
	}
	// Snapshot expected persistedAuditHistoryFile for strict byte-for-byte comparison.
	expectedDoc := persistedAuditHistoryFile{
		SchemaVersion: auditHistorySchemaVersion,
		Blobs:         make(map[string]string, len(auditHistory.blobs)),
		Entries:       make([]persistedAuditEntry, 0, len(auditHistory.entries)),
	}
	for h, ref := range auditHistory.blobs {
		if ref != nil && ref.refs > 0 {
			expectedDoc.Blobs[h] = ref.text
		}
	}
	for i := len(auditHistory.entries) - 1; i >= auditHistory.head; i-- {
		e := &auditHistory.entries[i]
		expectedDoc.Entries = append(expectedDoc.Entries, persistedAuditEntry{
			ID:             e.ID,
			CreatedAt:      e.CreatedAt,
			UnixTS:         e.UnixTS,
			Timestamp:      e.Timestamp,
			Source:         e.Source,
			Protocol:       e.Protocol,
			Role:           e.Role,
			Decision:       e.Decision,
			Strategy:       e.Strategy,
			Domains:        e.Domains,
			OriginalTokens: e.OriginalTokens,
			CompiledTokens: e.CompiledTokens,
			SavedTokens:    e.SavedTokens,
			OriginalChars:  e.OriginalChars,
			CompiledChars:  e.CompiledChars,
			BlockReasons:   e.BlockReasons,
			WhyAdopted:     e.WhyAdopted,
			Stages:         e.Stages,
			Metering:       e.Metering,
			OrigHash:       e.origHash,
			CompHash:       e.compHash,
		})
	}
	auditHistory.mu.Unlock()

	wrote, err := saveAuditHistoryErr()
	if err != nil || !wrote {
		t.Fatalf("saveAuditHistoryErr: wrote=%v err=%v", wrote, err)
	}
	gotBytes, err := os.ReadFile(auditHistoryFilePath())
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	wantBytes, err := json.Marshal(expectedDoc)
	if err != nil {
		t.Fatalf("json.Marshal expectedDoc: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("streamed audit history JSON differs from json.Marshal:\nGOT:\n%s\nWANT:\n%s", string(gotBytes), string(wantBytes))
	}

	// Reload and verify blob dedup, refcounts, order, and known-hash interning.
	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.mu.Unlock()
	loadAuditHistory()

	reloaded, pag, _, storage := queryAuditHistory("all", "all", "all", "all", "", 1, 20, false)
	if len(reloaded) != 4 || pag["total_entries"].(int) != 4 {
		t.Fatalf("unexpected reloaded entries=%d pag=%+v", len(reloaded), pag)
	}
	if reloaded[0].ID != "stream-3" || reloaded[3].ID != "stream-0" {
		t.Fatalf("order mismatch after reload: first=%q last=%q", reloaded[0].ID, reloaded[3].ID)
	}
	if reloaded[0].Original != sharedOrig || reloaded[0].Compiled != sharedOrig || reloaded[1].Compiled != compA {
		t.Fatalf("blob text mismatch after reload")
	}
	if storage["dedup_saved_bytes"].(int64) <= 0 {
		t.Fatalf("expected dedup_saved_bytes > 0 after reload, got %+v", storage)
	}

	// Verify non-SHA256 custom blob key or on-load secret redaction still computes valid SHA-256 hash.
	tamperedDoc := persistedAuditHistoryFile{
		SchemaVersion: auditHistorySchemaVersion,
		Blobs: map[string]string{
			"legacy-key": "contains secret sk-proj-abcdefghijklmnopqrstuvwxyz123456",
		},
		Entries: []persistedAuditEntry{
			{
				ID:       "tampered-1",
				UnixTS:   now.Unix(),
				Source:   "proxy",
				Protocol: "openai",
				Role:     "user",
				Decision: "adopted",
				OrigHash: "legacy-key",
				CompHash: "legacy-key",
			},
		},
	}
	rawTampered, _ := json.Marshal(tamperedDoc)
	if err := os.WriteFile(auditHistoryFilePath(), rawTampered, 0600); err != nil {
		t.Fatal(err)
	}
	loadAuditHistory()
	tampered, ok := findAuditHistoryByID("tampered-1")
	if !ok || strings.Contains(tampered.Original, "sk-proj-abcdefghijklmnopqrstuvwxyz123456") {
		t.Fatalf("expected redacted tampered entry, got ok=%v orig=%q", ok, tampered.Original)
	}
	auditHistory.mu.RLock()
	h := auditHistory.entries[0].origHash
	auditHistory.mu.RUnlock()
	if !isLowerHexSHA256(h) {
		t.Fatalf("expected valid SHA-256 hash after non-hex/redacted load, got %q", h)
	}

	// Verify symlink rejection in readBoundedAuditHistoryFile.
	target := filepath.Join(t.TempDir(), "real.json")
	_ = os.WriteFile(target, []byte(`{}`), 0600)
	linkPath := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(target, linkPath); err == nil {
		if _, err := readBoundedAuditHistoryFile(linkPath, 1024); err == nil {
			t.Fatal("expected readBoundedAuditHistoryFile to reject symlink")
		}
	}
}

func TestAuditHistoryInspectorSharesImmutableSlicesAcrossSiblings(t *testing.T) {
	isolateAuditHistoryState(t)
	now := time.Now()
	ids := make([]string, 20)
	auditHistory.mu.Lock()
	for i := range ids {
		ids[i] = fmt.Sprintf("sib-%02d", i)
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:       ids[i],
			UnixTS:   now.Unix(),
			Source:   "proxy",
			Protocol: "anthropic",
			Role:     "tool",
			Decision: "adopted",
			Original: fmt.Sprintf("tool-%d", i),
			Compiled: fmt.Sprintf("t-%d", i),
		}, now)
	}
	auditHistory.mu.Unlock()

	upd := inspectorUpdatePayload{
		RequestID:     "req-sib",
		ClientName:    "Claude Code",
		UpstreamModel: "claude-sonnet-4-5",
		Mode:          "live",
		ReasonCode:    telemetry.ReasonAdoptedCache,
		ReasonLabel:   "缓存命中",
		BlockReasons: []telemetry.BlockReason{
			{Role: "tool", Strategy: "cache", ReasonCode: telemetry.ReasonAdoptedCache, ReasonLabel: "缓存命中"},
			{Role: "system", Strategy: "local", ReasonCode: telemetry.ReasonAdoptedLocal, ReasonLabel: "本地压缩"},
		},
		WhyAdopted: []string{"命中校验缓存"},
		Stages: []telemetry.StageTiming{
			{Name: "cache", Label: "缓存", Executed: true, Status: "passed", DurationMs: 0.2},
		},
		Metering: &telemetry.MeteringDetail{OriginalTokens: 1000, SentTokens: 600, SavedTokens: 400},
	}

	updateProxyAuditHistoryInspector(ids, upd)

	// Mutate caller's slices/pointer after update; stored entries must remain completely unaffected.
	upd.BlockReasons[0].Role = "MUTATED"
	upd.WhyAdopted[0] = "MUTATED"
	upd.Stages[0].Status = "MUTATED"
	upd.Metering.OriginalTokens = 999999

	first, ok := findAuditHistoryByID(ids[0])
	if !ok {
		t.Fatal("missing sib-00")
	}
	if first.BlockReasons[0].Role != "tool" || first.WhyAdopted[0] != "命中校验缓存" ||
		first.Stages[0].Status != "passed" || first.Metering.OriginalTokens != 1000 {
		t.Fatalf("caller mutation leaked into stored audit entry: %+v", first)
	}
	if cap(first.BlockReasons) != len(first.BlockReasons) ||
		cap(first.WhyAdopted) != len(first.WhyAdopted) ||
		cap(first.Stages) != len(first.Stages) {
		t.Fatalf("expected capacity clamped to len for immutable sharing")
	}

	for _, id := range ids[1:] {
		sib, ok := findAuditHistoryByID(id)
		if !ok {
			t.Fatalf("missing %s", id)
		}
		if unsafe.SliceData(sib.BlockReasons) != unsafe.SliceData(first.BlockReasons) ||
			unsafe.SliceData(sib.WhyAdopted) != unsafe.SliceData(first.WhyAdopted) ||
			unsafe.SliceData(sib.Stages) != unsafe.SliceData(first.Stages) ||
			sib.Metering != first.Metering {
			t.Fatalf("expected sibling %s to share cloned immutable slices/metering with sib-00", id)
		}
	}

	// Appending to a returned copy's slice must allocate a new backing array and never mutate siblings.
	_ = append(first.BlockReasons, telemetry.BlockReason{Role: "extra"})
	second, _ := findAuditHistoryByID(ids[1])
	if len(second.BlockReasons) != 2 || second.BlockReasons[0].Role != "tool" {
		t.Fatalf("append on returned entry affected sibling: %+v", second.BlockReasons)
	}
}

func TestAuditHistoryQueryPaginationClampingAndProtocolAliases(t *testing.T) {
	isolateAuditHistoryState(t)
	now := time.Now()

	// Seed 53 entries: mix of protocol aliases, original casing, and evicted body.
	protos := []string{"Anthropic", "Claude", "openai-chat", "OPENAI", "openai-responses", "compiler", "Custom-Proto"}
	auditHistory.mu.Lock()
	for i := 0; i < 53; i++ {
		ts := now.Add(-time.Duration(53-i) * time.Second)
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:             fmt.Sprintf("pg-%03d", i),
			UnixTS:         ts.Unix(),
			Source:         "proxy",
			Protocol:       protos[i%len(protos)],
			Role:           "user",
			Decision:       "adopted",
			OriginalTokens: 100,
			CompiledTokens: 60,
			SavedTokens:    40,
			BodyEvicted:    i%10 == 0,
			Original:       fmt.Sprintf("orig-%03d", i),
			Compiled:       fmt.Sprintf("comp-%03d", i),
		}, ts)
	}
	expectedStorage := auditHistory.storageSnapshotLocked()
	auditHistory.mu.Unlock()

	// 1. Page 1, 2, 3, and out-of-range page clamping (page=99, page=1<<40, page=0, page=-3).
	p3, pag3, sum3, stor3 := queryAuditHistory("all", "all", "all", "all", "", 3, 20, true)
	if len(p3) != 13 || pag3["page"].(int) != 3 || pag3["total_pages"].(int) != 3 || pag3["filtered_total"].(int) != 53 {
		t.Fatalf("page 3 unexpected: len=%d pag=%+v", len(p3), pag3)
	}
	if p3[0].ID != "pg-012" || p3[12].ID != "pg-000" {
		t.Fatalf("page 3 order unexpected: first=%q last=%q", p3[0].ID, p3[12].ID)
	}
	if stor3["logical_bytes"] != expectedStorage["logical_bytes"] ||
		stor3["unique_bytes"] != expectedStorage["unique_bytes"] ||
		stor3["dedup_saved_bytes"] != expectedStorage["dedup_saved_bytes"] ||
		stor3["evicted_bodies"] != expectedStorage["evicted_bodies"] {
		t.Fatalf("fused storage snapshot mismatch:\ngot:  %+v\nwant: %+v", stor3, expectedStorage)
	}

	for _, reqPage := range []int{4, 99, 1 << 40} {
		clamped, pagC, sumC, _ := queryAuditHistory("all", "all", "all", "all", "", reqPage, 20, true)
		if pagC["page"].(int) != 3 || pagC["total_pages"].(int) != 3 || pagC["filtered_total"].(int) != 53 {
			t.Fatalf("clamped page=%d unexpected pag=%+v", reqPage, pagC)
		}
		if sumC["total"].(int) != sum3["total"].(int) || sumC["saved_tokens"].(int64) != sum3["saved_tokens"].(int64) {
			t.Fatalf("clamped page=%d summary mismatch: got=%+v want=%+v", reqPage, sumC, sum3)
		}
		if len(clamped) != len(p3) {
			t.Fatalf("clamped page=%d len=%d want %d", reqPage, len(clamped), len(p3))
		}
		for i := range p3 {
			if clamped[i].ID != p3[i].ID {
				t.Fatalf("clamped page=%d entry[%d]=%q want %q", reqPage, i, clamped[i].ID, p3[i].ID)
			}
		}
	}

	p0, pag0, _, _ := queryAuditHistory("all", "all", "all", "all", "", 0, 20, true)
	if pag0["page"].(int) != 1 || len(p0) != 20 || p0[0].ID != "pg-052" {
		t.Fatalf("page=0 clamp mismatch: pag=%+v len=%d", pag0, len(p0))
	}

	// 2. Protocol alias matching + case-preserving display fields.
	anthEntries, anthPag, _, _ := queryAuditHistory("all", "all", "ANTHROPIC", "all", "", 1, 50, true)
	// Indices i%7 == 0 ("Anthropic") or i%7 == 1 ("Claude") in 0..52 => 8 + 8 = 16.
	if anthPag["filtered_total"].(int) != 16 || len(anthEntries) != 16 {
		t.Fatalf("anthropic alias filter expected 16, got len=%d pag=%+v", len(anthEntries), anthPag)
	}
	sawAnthropicCase, sawClaudeCase := false, false
	for _, e := range anthEntries {
		if e.Protocol == "Anthropic" {
			sawAnthropicCase = true
		}
		if e.Protocol == "Claude" {
			sawClaudeCase = true
		}
	}
	if !sawAnthropicCase || !sawClaudeCase {
		t.Fatalf("expected original protocol casing preserved (Anthropic=%v, Claude=%v)", sawAnthropicCase, sawClaudeCase)
	}

	oaiEntries, oaiPag, _, _ := queryAuditHistory("all", "all", "openai", "all", "", 1, 50, true)
	// Indices i%7 == 2 ("openai-chat") or i%7 == 3 ("OPENAI") in 0..52 => 8 + 8 = 16.
	if oaiPag["filtered_total"].(int) != 16 || len(oaiEntries) != 16 {
		t.Fatalf("openai alias filter expected 16, got len=%d pag=%+v", len(oaiEntries), oaiPag)
	}

	respEntries, respPag, _, _ := queryAuditHistory("all", "all", "responses", "all", "", 1, 50, true)
	// i%7 == 4 ("openai-responses") in 0..52 => 7 (4,11,18,25,32,39,46).
	if respPag["filtered_total"].(int) != 7 || len(respEntries) != 7 {
		t.Fatalf("responses alias filter expected 7, got len=%d pag=%+v", len(respEntries), respPag)
	}

	customEntries, customPag, _, _ := queryAuditHistory("all", "all", "custom-proto", "all", "", 99, 5, true)
	// i%7 == 6 ("Custom-Proto") in 0..52 => 7 (6,13,20,27,34,41,48) -> clamped page 2 has 2 oldest (pg-013, pg-006).
	if customPag["filtered_total"].(int) != 7 || customPag["page"].(int) != 2 || len(customEntries) != 2 ||
		customEntries[0].ID != "pg-013" || customEntries[1].ID != "pg-006" || customEntries[0].Protocol != "Custom-Proto" {
		t.Fatalf("custom-proto clamped query mismatch: pag=%+v entries=%+v", customPag, customEntries)
	}

	// 3. Zero matches with page > 1 returns empty slice, page=1, total_pages=1.
	emptyEntries, emptyPag, _, _ := queryAuditHistory("all", "all", "nonexistent", "all", "", 5, 20, true)
	if len(emptyEntries) != 0 || emptyPag["page"].(int) != 1 || emptyPag["total_pages"].(int) != 1 || emptyPag["filtered_total"].(int) != 0 {
		t.Fatalf("zero-match query mismatch: len=%d pag=%+v", len(emptyEntries), emptyPag)
	}
}

func TestAuditHistoryInspectorRedactionPersistenceAndReloadSEC02(t *testing.T) {
	isolateAuditHistoryState(t)
	// Audit history must redact unconditionally even when real-time log redaction is toggled off.
	setLogRedactEnabled(false)

	const (
		secretQuery  = "AIzaSySecret1234567890"
		secretSK     = "sk-proj-secret1234567890abcdef"
		secretBearer = "secret-tok-99999999"
	)
	rawSecrets := []string{secretQuery, secretSK, secretBearer}
	assertNoRawSecrets := func(label, body string) {
		t.Helper()
		for _, sec := range rawSecrets {
			if strings.Contains(body, sec) {
				t.Fatalf("%s leaked raw secret %q:\n%s", label, sec, body)
			}
		}
	}

	now := time.Now()
	// 1. Direct recordProxyAuditHistory with inspector fields already populated.
	recordProxyAuditHistory(ProxyLog{
		ID:           "aud-sec02-direct",
		Protocol:     "gemini",
		Role:         "user",
		Decision:     "kept_original",
		Original:     "clean prompt",
		Compiled:     "clean prompt",
		ReasonCode:   telemetry.ReasonValidationFailedFallback,
		ReasonLabel:  "校验失败 " + secretSK,
		ReasonDetail: "dropped literal ?key=" + secretQuery + " and Bearer " + secretBearer,
		BlockReasons: []telemetry.BlockReason{{
			Role:        "tool:?key=" + secretQuery,
			Strategy:    "deep",
			ReasonCode:  telemetry.ReasonValidationFailedFallback,
			ReasonLabel: "label " + secretSK,
		}},
		WhyAdopted: []string{"why Bearer " + secretBearer},
		Stages: []telemetry.StageTiming{{
			Name:     "validate",
			Label:    "校验",
			Executed: true,
			Status:   "failed",
			Detail:   "stage detail " + secretSK,
			Evidence: []string{"https://generativelanguage.googleapis.com/v1beta?key=" + secretQuery},
			Attempts: []telemetry.ValidationAttempt{{
				Attempt: 1,
				Method:  "local_guards",
				Status:  "failed",
				Detail:  "attempt Bearer " + secretBearer,
				Issues:  []string{"dropped " + secretSK, "url ?key=" + secretQuery},
			}},
		}},
	})

	// 2. Sibling audit entries updated via updateProxyAuditHistoryInspector + direct applySharedInspector.
	auditHistory.mu.Lock()
	for _, id := range []string{"aud-sec02-sib-1", "aud-sec02-sib-2"} {
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:       id,
			UnixTS:   now.Unix(),
			Source:   "proxy",
			Protocol: "openai",
			Role:     "user",
			Decision: "kept_original",
			Original: "clean sib",
			Compiled: "clean sib",
		}, now)
	}
	auditHistory.mu.Unlock()

	updateProxyAuditHistoryInspector([]string{"aud-sec02-sib-1", "aud-sec02-sib-2"}, inspectorUpdatePayload{
		RequestID:    "req-sec02-sib",
		ReasonCode:   telemetry.ReasonValidationFailedFallback,
		ReasonLabel:  "校验未通过",
		ReasonDetail: "detail ?key=" + secretQuery + " " + secretSK,
		BlockReasons: []telemetry.BlockReason{{
			Role:        "tool:Bearer " + secretBearer,
			Strategy:    "deep",
			ReasonCode:  telemetry.ReasonValidationFailedFallback,
			ReasonLabel: "failed ?key=" + secretQuery,
		}},
		WhyAdopted: []string{"bullet " + secretSK},
		Stages: []telemetry.StageTiming{{
			Name:     "validate",
			Executed: true,
			Status:   "failed",
			Detail:   "Bearer " + secretBearer,
			Evidence: []string{"?key=" + secretQuery, secretSK},
			Attempts: []telemetry.ValidationAttempt{{
				Attempt: 1,
				Method:  "local_guards",
				Status:  "failed",
				Detail:  secretSK,
				Issues:  []string{"Bearer " + secretBearer, "?key=" + secretQuery},
			}},
		}},
	})

	sib1, ok1 := findAuditHistoryByID("aud-sec02-sib-1")
	sib2, ok2 := findAuditHistoryByID("aud-sec02-sib-2")
	if !ok1 || !ok2 || !sib1.Redacted || !sib2.Redacted {
		t.Fatalf("expected redacted sibling audit entries, ok=(%v,%v) redacted=(%v,%v)", ok1, ok2, sib1.Redacted, sib2.Redacted)
	}
	if unsafe.SliceData(sib1.Stages) != unsafe.SliceData(sib2.Stages) ||
		unsafe.SliceData(sib1.Stages[0].Evidence) != unsafe.SliceData(sib2.Stages[0].Evidence) ||
		unsafe.SliceData(sib1.Stages[0].Attempts) != unsafe.SliceData(sib2.Stages[0].Attempts) {
		t.Fatalf("expected sibling audit entries to share redacted immutable stage slices")
	}

	// Direct applyInspectorToAuditHistoryEntry / applySharedInspectorToAuditHistoryEntry check.
	var directEntry AuditHistoryEntry
	applySharedInspectorToAuditHistoryEntry(&directEntry, inspectorUpdatePayload{
		ReasonCode:   telemetry.ReasonValidationFailedFallback,
		ReasonDetail: "direct Bearer " + secretBearer,
		Stages:       []telemetry.StageTiming{{Name: "validate", Evidence: []string{secretSK}, Attempts: []telemetry.ValidationAttempt{{Issues: []string{"?key=" + secretQuery}}}}},
	})
	directBytes, _ := json.Marshal(directEntry)
	assertNoRawSecrets("applySharedInspectorToAuditHistoryEntry", string(directBytes))
	if !directEntry.Redacted {
		t.Fatalf("expected directEntry.Redacted=true")
	}

	// 3. Persist to disk (exercises f.Sync() + atomic rename) and verify saved file has zero raw secrets.
	wrote, err := saveAuditHistoryErr()
	if err != nil || !wrote {
		t.Fatalf("saveAuditHistoryErr failed: wrote=%v err=%v", wrote, err)
	}
	diskPath := auditHistoryFilePath()
	diskRaw, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read persisted audit history: %v", err)
	}
	assertNoRawSecrets("persisted audit history file", string(diskRaw))

	// 4. Verify /api/history leaks zero secrets.
	mux := newServerMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/history status=%d", rec.Code)
	}
	assertNoRawSecrets("GET /api/history", rec.Body.String())

	// 5. Simulate reloading a legacy/poisoned disk file with raw secrets in inspector fields.
	poisoned := persistedAuditHistoryFile{
		SchemaVersion: auditHistorySchemaVersion,
		Blobs:         map[string]string{},
		Entries: []persistedAuditEntry{
			{
				ID:           "aud-legacy-poisoned",
				CreatedAt:    now.Format(time.RFC3339),
				UnixTS:       now.Unix(),
				Timestamp:    now.Format("2006-01-02 15:04:05"),
				Source:       "proxy",
				Protocol:     "gemini",
				Role:         "user",
				Decision:     "kept_original",
				ReasonCode:   telemetry.ReasonValidationFailedFallback,
				ReasonLabel:  "legacy " + secretSK,
				ReasonDetail: "legacy ?key=" + secretQuery + " Bearer " + secretBearer,
				BlockReasons: []telemetry.BlockReason{{
					Role:        "tool:" + secretSK,
					Strategy:    "deep",
					ReasonCode:  telemetry.ReasonValidationFailedFallback,
					ReasonLabel: "Bearer " + secretBearer,
				}},
				WhyAdopted: []string{"legacy ?key=" + secretQuery},
				Stages: []telemetry.StageTiming{{
					Name:     "validate",
					Executed: true,
					Status:   "failed",
					Detail:   "legacy detail " + secretSK,
					Evidence: []string{"https://example.com?key=" + secretQuery},
					Attempts: []telemetry.ValidationAttempt{{
						Attempt: 1,
						Method:  "local_guards",
						Status:  "failed",
						Detail:  "Bearer " + secretBearer,
						Issues:  []string{"missing " + secretSK, "url ?key=" + secretQuery},
					}},
				}},
			},
		},
	}
	poisonBytes, err := json.Marshal(poisoned)
	if err != nil {
		t.Fatalf("marshal poisoned: %v", err)
	}
	if err := os.WriteFile(diskPath, poisonBytes, 0600); err != nil {
		t.Fatalf("write poisoned disk file: %v", err)
	}
	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.mu.Unlock()

	loadAuditHistory()

	reloaded, ok := findAuditHistoryByID("aud-legacy-poisoned")
	if !ok {
		t.Fatalf("expected aud-legacy-poisoned to be loaded")
	}
	if !reloaded.Redacted {
		t.Fatalf("expected reloaded legacy entry to be marked Redacted=true")
	}
	reloadedJSON, _ := json.Marshal(reloaded)
	assertNoRawSecrets("reloaded legacy audit history entry", string(reloadedJSON))

	recReload := httptest.NewRecorder()
	mux.ServeHTTP(recReload, httptest.NewRequest(http.MethodGet, "/api/history?id=aud-legacy-poisoned", nil))
	if recReload.Code != http.StatusOK {
		t.Fatalf("GET /api/history?id=aud-legacy-poisoned status=%d", recReload.Code)
	}
	assertNoRawSecrets("GET /api/history reloaded legacy entry", recReload.Body.String())
}

func TestAuditHistoryAndLedgerPathsIgnoreSymlinkWorkspaceConfigSEC03(t *testing.T) {
	homeDir := isolateAuditHistoryState(t)
	prevOverride := currentConfigPathOverride()
	setConfigPathOverride("")
	t.Cleanup(func() { setConfigPathOverride(prevOverride) })
	t.Setenv("BABEL_CONFIG", "")

	workDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// 1. Symlink ./babel.config.json -> regular file must be ignored (fall back to $HOME).
	target := filepath.Join(workDir, "README.md")
	if err := os.WriteFile(target, []byte("untrusted"), 0600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(workDir, "babel.config.json")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	wantHistHome := filepath.Join(homeDir, ".babel_audit_history.json")
	wantLedgerHome := filepath.Join(homeDir, ".babel_ledger.json")
	if got := auditHistoryFilePath(); got != wantHistHome {
		t.Fatalf("symlink workspace config fooled auditHistoryFilePath(): got %q want %q", got, wantHistHome)
	}
	if got := ledgerFilePath(); got != wantLedgerHome {
		t.Fatalf("symlink workspace config fooled ledgerFilePath(): got %q want %q", got, wantLedgerHome)
	}

	// 2. Replace with regular ./babel.config.json: honored only when BABEL_CONFIG/--config is unset.
	if err := os.Remove(filepath.Join(workDir, "babel.config.json")); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "babel.config.json"), []byte("{}"), 0600); err != nil {
		t.Fatalf("write regular babel.config.json: %v", err)
	}
	if got := auditHistoryFilePath(); got != "babel.audit_history.json" {
		t.Fatalf("regular workspace config auditHistoryFilePath()=%q want babel.audit_history.json", got)
	}
	if got := ledgerFilePath(); got != "babel.ledger.json" {
		t.Fatalf("regular workspace config ledgerFilePath()=%q want babel.ledger.json", got)
	}

	// 3. When BABEL_CONFIG or --config override is set, local ./babel.config.json must be ignored.
	t.Setenv("BABEL_CONFIG", filepath.Join(homeDir, "custom-config.json"))
	if got := auditHistoryFilePath(); got != wantHistHome {
		t.Fatalf("BABEL_CONFIG set: auditHistoryFilePath()=%q want %q", got, wantHistHome)
	}
	if got := ledgerFilePath(); got != wantLedgerHome {
		t.Fatalf("BABEL_CONFIG set: ledgerFilePath()=%q want %q", got, wantLedgerHome)
	}
	t.Setenv("BABEL_CONFIG", "")
	setConfigPathOverride(filepath.Join(homeDir, "flag-config.json"))
	if got := auditHistoryFilePath(); got != wantHistHome {
		t.Fatalf("--config override set: auditHistoryFilePath()=%q want %q", got, wantHistHome)
	}
	if got := ledgerFilePath(); got != wantLedgerHome {
		t.Fatalf("--config override set: ledgerFilePath()=%q want %q", got, wantLedgerHome)
	}
}

func TestRecordCompileAuditHistoryFailedZeroesSavedTokens(t *testing.T) {
	isolateAuditHistoryState(t)

	// 1. Rejected compile (ValidationError / 422 literal gate) with shorter candidate must NEVER persist SavedTokens > 0.
	rejectedResp := CompileResp{
		Compiled: "Short rejected draft missing literal",
		Dialect:  "babel-core",
		Strategy: "deep",
		Validation: ValidationResult{
			Status: "failed",
			Method: "local_checks",
			Issues: []string{"缺失必保字面量: API_KEY_V2"},
		},
	}
	rejectedResp.Stats.OriginalTokens = 137
	rejectedResp.Stats.CompiledTokens = 17
	rejectedResp.Stats.CompressionRatio = "文本 Token（精准）137→17 (节省87.6%)"
	recordCompileAuditHistory(CompileReq{
		Text: "Keep exact literal API_KEY_V2 and all safety invariants intact.",
		Mode: "deep",
	}, rejectedResp, &ValidationError{Validation: rejectedResp.Validation})

	// 2. Validation status "error" even when compileErr == nil must also zero SavedTokens.
	valErrResp := CompileResp{
		Compiled: "Candidate with validator error",
		Dialect:  "babel-core",
		Strategy: "deep",
		Validation: ValidationResult{
			Status: "error",
			Method: "llm_compare",
			Issues: []string{"validator timeout"},
		},
	}
	valErrResp.Stats.OriginalTokens = 200
	valErrResp.Stats.CompiledTokens = 50
	valErrResp.Stats.CompressionRatio = "文本 Token（精准）200→50 (节省75.0%)"
	recordCompileAuditHistory(CompileReq{
		Text: "Prompt whose validator errored out.",
		Mode: "deep",
	}, valErrResp, nil)

	// 3. Passing compile must still record genuine SavedTokens and original Ratio.
	okResp := CompileResp{
		Compiled: "Preserve API_KEY_V2.",
		Dialect:  "babel-core",
		Strategy: "deep",
		Validation: ValidationResult{
			Status: "passed",
			Method: "local_checks",
		},
	}
	okResp.Stats.OriginalTokens = 100
	okResp.Stats.CompiledTokens = 40
	okResp.Stats.CompressionRatio = "文本 Token（精准）100→40 (节省60.0%)"
	recordCompileAuditHistory(CompileReq{
		Text: "Please make sure to always preserve API_KEY_V2 verbatim.",
		Mode: "deep",
	}, okResp, nil)

	entries, _, summary, _ := queryAuditHistory("compile", "all", "all", "all", "", 1, 20, false)
	if len(entries) != 3 {
		t.Fatalf("expected 3 compile audit entries, got %d", len(entries))
	}

	failedSeen := 0
	adoptedSeen := 0
	for _, e := range entries {
		switch e.Decision {
		case "failed":
			failedSeen++
			if e.SavedTokens != 0 {
				t.Fatalf("S7-UI-01 regression: failed compile entry persisted SavedTokens=%d (want 0): %+v", e.SavedTokens, e)
			}
			if strings.Contains(e.Ratio, "节省") {
				t.Fatalf("S7-UI-01 regression: failed compile entry Ratio still claims savings: %q", e.Ratio)
			}
			if !strings.Contains(e.Ratio, "未采纳") {
				t.Fatalf("expected failed compile entry Ratio to indicate unadopted candidate, got %q", e.Ratio)
			}
		case "adopted":
			adoptedSeen++
			if e.SavedTokens != 60 {
				t.Fatalf("adopted compile SavedTokens=%d, want 60", e.SavedTokens)
			}
			if e.Ratio != okResp.Stats.CompressionRatio {
				t.Fatalf("adopted compile Ratio=%q, want %q", e.Ratio, okResp.Stats.CompressionRatio)
			}
		default:
			t.Fatalf("unexpected decision %q in %+v", e.Decision, e)
		}
	}
	if failedSeen != 2 || adoptedSeen != 1 {
		t.Fatalf("expected 2 failed and 1 adopted compile entries, got failed=%d adopted=%d", failedSeen, adoptedSeen)
	}
	if got := summary["saved_tokens"].(int64); got != 60 {
		t.Fatalf("summary saved_tokens=%d, want 60 (failed compiles must contribute 0)", got)
	}
}

func TestAuditHistoryQueryMatchesClientNameAndUpstreamModel(t *testing.T) {
	isolateAuditHistoryState(t)

	recordProxyAuditHistory(ProxyLog{
		ID:            "px-q-anthropic",
		Protocol:      "anthropic",
		Role:          "system",
		Decision:      "adopted",
		ClientName:    "Claude Code",
		UpstreamModel: "claude-sonnet-4",
		Original:      "Summarize repository invariants without changing public behavior.",
		Compiled:      "Summarize repo invariants; keep public behavior.",
	})
	recordProxyAuditHistory(ProxyLog{
		ID:            "px-q-codex",
		Protocol:      "openai",
		Role:          "user",
		Decision:      "local_fast",
		ClientName:    "Codex CLI",
		UpstreamModel: "gpt-5.2-codex",
		Original:      "Inspect compiler pipeline metrics and latency breakdown.",
		Compiled:      "Inspect compiler metrics and latency.",
	})
	recordProxyAuditHistory(ProxyLog{
		ID:            "px-q-cjk-client",
		Protocol:      "gemini",
		Role:          "user",
		Decision:      "kept_original",
		ClientName:    "内部客户端-Alpha",
		UpstreamModel: "gemini-2.5-pro",
		Original:      "Run read-only diagnostics on the local gateway.",
		Compiled:      "Run read-only diagnostics on the local gateway.",
	})

	handler, err := newServerHandler("127.0.0.1:18080")
	if err != nil {
		t.Fatalf("newServerHandler: %v", err)
	}

	cases := []struct {
		name    string
		query   string
		wantIDs []string
	}{
		{
			name:    "upstream_model_exact",
			query:   "claude-sonnet-4",
			wantIDs: []string{"px-q-anthropic"},
		},
		{
			name:    "upstream_model_case_insensitive",
			query:   "CLAUDE-SONNET-4",
			wantIDs: []string{"px-q-anthropic"},
		},
		{
			name:    "client_name_codex",
			query:   "codex",
			wantIDs: []string{"px-q-codex"},
		},
		{
			name:    "client_name_claude_code",
			query:   "Claude Code",
			wantIDs: []string{"px-q-anthropic"},
		},
		{
			name:    "client_name_non_ascii",
			query:   "内部客户端-alpha",
			wantIDs: []string{"px-q-cjk-client"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/history", nil)
			q := req.URL.Query()
			q.Set("q", tc.query)
			req.URL.RawQuery = q.Encode()

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/history?q=%q status=%d body=%s", tc.query, rec.Code, rec.Body.String())
			}
			var resp struct {
				Entries []AuditHistoryEntry `json:"entries"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(resp.Entries) != len(tc.wantIDs) {
				t.Fatalf("q=%q returned %d entries (%+v), want %v", tc.query, len(resp.Entries), resp.Entries, tc.wantIDs)
			}
			for i, wantID := range tc.wantIDs {
				if resp.Entries[i].ID != wantID {
					t.Fatalf("q=%q entry[%d].ID=%q, want %q", tc.query, i, resp.Entries[i].ID, wantID)
				}
			}
		})
	}
}

func TestAuditHistoryFilePathCacheInvalidatesOnUserProfileAndCWD(t *testing.T) {
	homeDir := isolateAuditHistoryState(t)
	prevOverride := currentConfigPathOverride()
	setConfigPathOverride("")
	t.Cleanup(func() { setConfigPathOverride(prevOverride) })
	t.Setenv("BABEL_CONFIG", "")

	dirNoCfg := t.TempDir()
	dirWithCfg := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirWithCfg, "babel.config.json"), []byte(`{}`), 0600); err != nil {
		t.Fatalf("write babel.config.json: %v", err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// 1. CWD without local config resolves to $HOME/.babel_audit_history.json.
	if err := os.Chdir(dirNoCfg); err != nil {
		t.Fatalf("chdir dirNoCfg: %v", err)
	}
	wantHome := filepath.Join(homeDir, ".babel_audit_history.json")
	if got := auditHistoryFilePathCached(); got != wantHome {
		t.Fatalf("dirNoCfg cached path=%q want %q", got, wantHome)
	}

	// 2. Switching CWD into a workspace with regular babel.config.json must invalidate cache immediately.
	if err := os.Chdir(dirWithCfg); err != nil {
		t.Fatalf("chdir dirWithCfg: %v", err)
	}
	if got := auditHistoryFilePathCached(); got != "babel.audit_history.json" {
		t.Fatalf("P2-14 regression: CWD switch to workspace config returned stale cached path %q, want babel.audit_history.json", got)
	}

	// 3. Switching CWD back out must invalidate cache back to $HOME/.babel_audit_history.json.
	if err := os.Chdir(dirNoCfg); err != nil {
		t.Fatalf("chdir back to dirNoCfg: %v", err)
	}
	if got := auditHistoryFilePathCached(); got != wantHome {
		t.Fatalf("P2-14 regression: CWD switch back returned stale cached path %q, want %q", got, wantHome)
	}

	// 4. Changing USERPROFILE must invalidate the cache (Windows os.UserHomeDir reads USERPROFILE).
	primed := auditHistoryPathCache.Load()
	if primed == nil {
		t.Fatal("expected auditHistoryPathCache to be populated")
	}
	// Poison cached path while keeping keys identical; USERPROFILE change must trigger recomputation.
	poisoned := *primed
	poisoned.path = "/stale/userprofile/path"
	auditHistoryPathCache.Store(&poisoned)

	altUserProfile := t.TempDir()
	t.Setenv("USERPROFILE", altUserProfile)
	gotAfterUP := auditHistoryFilePathCached()
	if gotAfterUP == "/stale/userprofile/path" {
		t.Fatalf("P2-14 regression: changing USERPROFILE did not invalidate auditHistoryPathCache")
	}
	refreshed := auditHistoryPathCache.Load()
	if refreshed == nil || refreshed.userProfile != altUserProfile {
		t.Fatalf("expected refreshed cache entry with userProfile=%q, got %+v", altUserProfile, refreshed)
	}
}

func TestAuditHistoryStreamPersistLoadRoundTripMultiBatchAndPreNormalizedQuery(t *testing.T) {
	isolateAuditHistoryState(t)
	now := time.Now().Truncate(time.Second)

	// 1. Seed 150 entries (>2x 64-entry stream chunks & decode batches) with mixed protocol aliases,
	// decisions, sources, shared blobs, and missing-hash fallback entry.
	protos := []string{"Anthropic", "Claude", "openai-chat", "OPENAI", "openai-responses", "gemini", "compiler", "Custom-Proto"}
	decisions := []string{"adopted", "local_fast", "dry_run_would_adopt", "kept_original", "upstream_error", "canceled", "failed"}
	sources := []string{"proxy", "compile"}

	auditHistory.mu.Lock()
	for i := 0; i < 150; i++ {
		ts := now.Add(-time.Duration(150-i) * time.Second)
		src := sources[i%len(sources)]
		proto := protos[i%len(protos)]
		dec := decisions[i%len(decisions)]
		auditHistory.insertLocked(AuditHistoryEntry{
			ID:             fmt.Sprintf("rt-%03d", i),
			UnixTS:         ts.Unix(),
			CreatedAt:      ts.Format(time.RFC3339),
			Timestamp:      ts.Format("2006-01-02 15:04:05"),
			Source:         src,
			Protocol:       proto,
			Role:           "system",
			Decision:       dec,
			OriginalTokens: 200,
			CompiledTokens: 120,
			SavedTokens:    80,
			Original:       fmt.Sprintf("shared-prompt-body-%d", i%10),
			Compiled:       fmt.Sprintf("shared-compiled-body-%d", i%10),
		}, ts)
	}
	// Clear origHash/compHash on one entry to exercise extraBlobs path in zero-double-copy saveAuditHistoryErr.
	auditHistory.entries[0].origHash = ""
	auditHistory.entries[0].compHash = ""
	expectedStorage := auditHistory.storageSnapshotLocked()
	auditHistory.mu.Unlock()

	// Verify outcome update syncs pre-normalized decisionCode & compact meta!
	updateProxyAuditHistoryOutcome([]string{"rt-140"}, "upstream_error", "bad gateway", http.StatusBadGateway)
	upEntries, upPag, _, _ := queryAuditHistory("all", "upstream_error", "all", "all", "bad gateway", 1, 20, false)
	if len(upEntries) != 1 || upEntries[0].ID != "rt-140" || upPag["filtered_total"].(int) != 1 {
		t.Fatalf("expected outcome-updated rt-140 matched under upstream_error, got len=%d pag=%+v entries=%+v", len(upEntries), upPag, upEntries)
	}
	gotMut, ok := findAuditHistoryByID("rt-140")
	if !ok || gotMut.Decision != "upstream_error" || gotMut.SavedTokens != 0 {
		t.Fatalf("expected rt-140 updated to upstream_error with SavedTokens=0, got %+v", gotMut)
	}

	// Capture pre-save query results across filters.
	_, pagAnthBefore, sumAnthBefore, storBefore := queryAuditHistory("proxy", "adopted", "anthropic", "7d", "", 1, 50, true)
	if storBefore["logical_bytes"] != expectedStorage["logical_bytes"] ||
		storBefore["evicted_bodies"] != expectedStorage["evicted_bodies"] {
		t.Fatalf("incremental storage stats mismatch: got %+v want %+v", storBefore, expectedStorage)
	}

	wrote, err := saveAuditHistoryErr()
	if err != nil || !wrote {
		t.Fatalf("saveAuditHistoryErr failed: wrote=%v err=%v", wrote, err)
	}

	// Wipe memory and stream-reload from disk.
	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.mu.Unlock()
	loadAuditHistory()

	reloadedAll, pagAll, _, storAfter := queryAuditHistory("all", "all", "all", "all", "", 1, 200, false)
	if len(reloadedAll) != 150 || pagAll["total_entries"].(int) != 150 {
		t.Fatalf("expected 150 reloaded entries, got len=%d pag=%+v", len(reloadedAll), pagAll)
	}
	if reloadedAll[0].ID != "rt-149" || reloadedAll[149].ID != "rt-000" {
		t.Fatalf("reloaded order mismatch: first=%q last=%q", reloadedAll[0].ID, reloadedAll[149].ID)
	}
	if reloadedAll[149].Original != "shared-prompt-body-0" || reloadedAll[149].Compiled != "shared-compiled-body-0" {
		t.Fatalf("extraBlobs entry lost body on round-trip: %+v", reloadedAll[149])
	}
	if storAfter["logical_bytes"] != storBefore["logical_bytes"] {
		t.Fatalf("logical_bytes mismatch after reload: got %v want %v", storAfter["logical_bytes"], storBefore["logical_bytes"])
	}

	_, pagAnthAfter, sumAnthAfter, _ := queryAuditHistory("proxy", "adopted", "anthropic", "7d", "", 1, 50, true)
	if pagAnthAfter["filtered_total"] != pagAnthBefore["filtered_total"] ||
		sumAnthAfter["saved_tokens"] != sumAnthBefore["saved_tokens"] {
		t.Fatalf("query parity mismatch after reload: before=(%v,%v) after=(%v,%v)",
			pagAnthBefore, sumAnthBefore, pagAnthAfter, sumAnthAfter)
	}

	// Custom protocol & exact decision filter parity after reload.
	customEntries, customPag, _, _ := queryAuditHistory("all", "all", "custom-proto", "all", "", 1, 50, true)
	if customPag["filtered_total"].(int) == 0 || len(customEntries) != customPag["filtered_total"].(int) {
		t.Fatalf("custom-proto query failed after reload: len=%d pag=%+v", len(customEntries), customPag)
	}
	cancelEntries, cancelPag, _, _ := queryAuditHistory("all", "canceled", "all", "all", "", 1, 50, true)
	if cancelPag["filtered_total"].(int) == 0 || len(cancelEntries) != cancelPag["filtered_total"].(int) {
		t.Fatalf("exact decision 'canceled' query failed after reload: len=%d pag=%+v", len(cancelEntries), cancelPag)
	}

	// 2. Verify streaming loader handles out-of-order root JSON keys ("entries" BEFORE "blobs", "schema_version" last).
	reorderedJSON := fmt.Sprintf(
		`{"entries":[{"id":"reord-1","unix_ts":%d,"source":"proxy","protocol":"openai","role":"user","decision":"adopted","orig_hash":"h1","comp_hash":"h2"}],"blobs":{"h1":"orig text sk-proj-abcdefghijklmnopqrstuvwxyz123456","h2":"comp text"},"schema_version":"%s"}`,
		now.Unix(), auditHistorySchemaVersion,
	)
	if err := os.WriteFile(auditHistoryFilePath(), []byte(reorderedJSON), 0600); err != nil {
		t.Fatal(err)
	}
	loadAuditHistory()
	reord, ok := findAuditHistoryByID("reord-1")
	if !ok || !reord.Redacted || strings.Contains(reord.Original, "sk-proj-abcdefghijklmnopqrstuvwxyz123456") || reord.Compiled != "comp text" {
		t.Fatalf("reordered JSON streaming load mismatch: ok=%v entry=%+v", ok, reord)
	}

	// 3. Verify streaming loader rejects trailing garbage without wiping existing in-memory entries.
	badTrailing := fmt.Sprintf(`{"schema_version":"%s","blobs":{},"entries":[]} garbage`, auditHistorySchemaVersion)
	if err := os.WriteFile(auditHistoryFilePath(), []byte(badTrailing), 0600); err != nil {
		t.Fatal(err)
	}
	loadAuditHistory()
	if _, stillPresent := findAuditHistoryByID("reord-1"); !stillPresent {
		t.Fatal("malformed trailing JSON should not overwrite valid in-memory audit history")
	}
}
