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
