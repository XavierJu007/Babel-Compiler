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
	"testing"
	"time"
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
