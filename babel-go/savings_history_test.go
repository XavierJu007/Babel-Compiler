package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestSavingsStoreQueryBucketsPruningAndTotals(t *testing.T) {
	store := &savingsStore{buckets: make(map[int64]*savingsBucket)}
	now := time.Date(2026, 12, 4, 10, 35, 20, 0, time.UTC)

	// Old event 8 days ago should be pruned once a newer event is recorded.
	store.record("proxy", 1000, 300, now.Add(-8*24*time.Hour))
	store.record("proxy", 1000, 300, now.Add(-15*time.Minute))
	store.record("compile", 500, 200, now.Add(-15*time.Minute))
	store.record("dry_run", 800, 250, now.Add(-2*time.Hour))
	store.record("proxy", 2000, 500, now.Add(-3*24*time.Hour))

	if len(store.buckets) != 3 {
		t.Fatalf("expected 8-day-old bucket pruned leaving 3 buckets, got %d", len(store.buckets))
	}

	s1h, err := store.query("1h", now)
	if err != nil {
		t.Fatalf("1h query error: %v", err)
	}
	if len(s1h.Points) != 60 || s1h.StepSeconds != 60 {
		t.Fatalf("1h expected 60 points of 60s, got len=%d step=%d", len(s1h.Points), s1h.StepSeconds)
	}
	if s1h.Totals.OrigTokens != 1000 || s1h.Totals.SavedTokens != 300 || s1h.Totals.Events != 1 || s1h.Totals.CompileSaved != 200 || s1h.Totals.CompileOrig != 500 {
		t.Fatalf("unexpected 1h totals (proxy must stay isolated from compile): %+v", s1h.Totals)
	}
	wantRatio1h := 300.0 / 1000.0 * 100
	if math.Abs(s1h.Totals.RatioPct-wantRatio1h) > 0.01 {
		t.Fatalf("1h ratio=%.4f; want %.4f", s1h.Totals.RatioPct, wantRatio1h)
	}

	s24h, err := store.query("24h", now)
	if err != nil {
		t.Fatalf("24h query error: %v", err)
	}
	if len(s24h.Points) != 24 || s24h.StepSeconds != 3600 {
		t.Fatalf("24h expected 24 points of 3600s, got len=%d step=%d", len(s24h.Points), s24h.StepSeconds)
	}
	if s24h.Totals.DryRunOrig != 800 || s24h.Totals.DryRunSaved != 250 || s24h.Totals.SavedTokens != 300 {
		t.Fatalf("unexpected 24h totals: %+v", s24h.Totals)
	}

	s7d, err := store.query("7d", now)
	if err != nil {
		t.Fatalf("7d query error: %v", err)
	}
	if len(s7d.Points) != 28 || s7d.StepSeconds != 6*3600 {
		t.Fatalf("7d expected 28 points of 21600s, got len=%d step=%d", len(s7d.Points), s7d.StepSeconds)
	}
	if s7d.Totals.OrigTokens != 3000 || s7d.Totals.SavedTokens != 800 || s7d.Totals.ProxySaved != 800 || s7d.Totals.CompileSaved != 200 {
		t.Fatalf("unexpected 7d totals: %+v", s7d.Totals)
	}

	if _, err := store.query("5m", now); err == nil {
		t.Fatal("expected error for invalid range 5m")
	}
}

func TestSavingsHTTPHandlerAndPersistenceRoundTrip(t *testing.T) {
	isolateCompilerState(t)
	savingsHistory.reset()
	t.Cleanup(func() { savingsHistory.reset() })

	now := time.Now()
	recordSavingsEvent("proxy", 1000, 250, now.Add(-5*time.Minute))
	recordSavingsEvent("compile", 400, 100, now.Add(-2*time.Minute))
	saveSavingsHistory()

	savingsHistory.reset()
	loadSavingsHistory()

	mux := newServerMux()

	req := httptest.NewRequest(http.MethodGet, "/api/savings?range=1h", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/savings?range=1h status=%d body=%s", rec.Code, rec.Body.String())
	}
	var series savingsSeries
	if err := json.Unmarshal(rec.Body.Bytes(), &series); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if len(series.Points) != 60 || series.Totals.SavedTokens != 250 || series.Totals.OrigTokens != 1000 || series.Totals.CompileSaved != 100 {
		t.Fatalf("unexpected series after reload: len=%d totals=%+v", len(series.Points), series.Totals)
	}

	badReq := httptest.NewRequest(http.MethodGet, "/api/savings?range=5m", nil)
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for range=5m, got %d", badRec.Code)
	}

	postReq := httptest.NewRequest(http.MethodPost, "/api/savings", nil)
	postRec := httptest.NewRecorder()
	mux.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /api/savings, got %d", postRec.Code)
	}
}

func TestSavingsHistoryDirtyPreservedOnWriteFailure(t *testing.T) {
	isolateCompilerState(t)
	savingsHistory.reset()
	t.Cleanup(func() { savingsHistory.reset() })

	// Create a directory at savingsFilePath() so atomic os.Rename fails.
	target := savingsFilePath()
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	recordSavingsEvent("proxy", 1000, 300, now)
	if err := saveSavingsHistoryErr(); err == nil {
		t.Fatal("expected saveSavingsHistoryErr to fail when target path is a directory")
	}

	savingsHistory.mu.Lock()
	stillDirty := savingsHistory.dirty
	savingsHistory.mu.Unlock()
	if !stillDirty {
		t.Fatal("dirty flag was cleared despite write failure")
	}

	// Remove the blocking directory and verify retry persists the unsaved data.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := saveSavingsHistoryErr(); err != nil {
		t.Fatalf("retry saveSavingsHistoryErr failed: %v", err)
	}
	savingsHistory.mu.Lock()
	afterDirty := savingsHistory.dirty
	savingsHistory.mu.Unlock()
	if afterDirty {
		t.Fatal("dirty flag remained true after successful retry")
	}

	savingsHistory.reset()
	loadSavingsHistory()
	series, err := savingsHistory.query("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if series.Totals.SavedTokens != 300 || series.Totals.OrigTokens != 1000 {
		t.Fatalf("lost savings across write failure retry: %+v", series.Totals)
	}
}

func TestSavingsHistoryConcurrentRecordingAndFlush(t *testing.T) {
	isolateCompilerState(t)
	savingsHistory.reset()
	t.Cleanup(func() { savingsHistory.reset() })

	now := time.Now()
	const workers = 8
	const perWorker = 100
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				src := "proxy"
				if (id+i)%2 == 0 {
					src = "compile"
				}
				recordSavingsEvent(src, 100, 25, now.Add(-time.Duration(i%10)*time.Minute))
				if i%20 == 0 {
					saveSavingsHistory()
					_, _ = savingsHistory.query("1h", now)
				}
			}
		}(w)
	}
	wg.Wait()
	if err := saveSavingsHistoryErr(); err != nil {
		t.Fatalf("final flush failed: %v", err)
	}

	savingsHistory.reset()
	loadSavingsHistory()
	series, err := savingsHistory.query("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	wantProxyEvents := int64(workers * perWorker / 2)
	wantCompileEvents := int64(workers * perWorker / 2)
	wantProxySaved := wantProxyEvents * 25
	wantCompileSaved := wantCompileEvents * 25
	if series.Totals.ProxyEvents != wantProxyEvents || series.Totals.ProxySaved != wantProxySaved ||
		series.Totals.CompileEvents != wantCompileEvents || series.Totals.CompileSaved != wantCompileSaved {
		t.Fatalf("concurrent flush lost events: got proxy=%d/%d compile=%d/%d, want proxy=%d/%d compile=%d/%d",
			series.Totals.ProxyEvents, series.Totals.ProxySaved, series.Totals.CompileEvents, series.Totals.CompileSaved,
			wantProxyEvents, wantProxySaved, wantCompileEvents, wantCompileSaved)
	}
}

func TestSavingsHistoryDSTTimezoneAndOutOfOrderPruning(t *testing.T) {
	store := &savingsStore{buckets: make(map[int64]*savingsBucket)}
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skipf("timezone unavailable: %v", err)
	}
	ist := time.FixedZone("IST", 5*3600+30*60)

	// Spring-forward DST transition in America/Los_Angeles (2026-03-08 02:00 jumps to 03:00).
	beforeDST := time.Date(2026, 3, 8, 1, 30, 0, 0, la)
	afterDST := beforeDST.Add(time.Hour) // 03:30 PDT (1 elapsed hour later)
	inIST := afterDST.In(ist)

	store.record("proxy", 1000, 200, beforeDST)
	store.record("compile", 500, 100, afterDST)
	store.record("proxy", 500, 100, inIST)

	// Out-of-order stale event older than 7d+1h should be dropped immediately.
	store.record("proxy", 9999, 9999, afterDST.Add(-8*24*time.Hour))

	s24h, err := store.query("24h", afterDST)
	if err != nil {
		t.Fatal(err)
	}
	if s24h.Totals.OrigTokens != 1500 || s24h.Totals.SavedTokens != 300 || s24h.Totals.Events != 2 || s24h.Totals.CompileSaved != 100 {
		t.Fatalf("unexpected DST/timezone 24h totals: %+v", s24h.Totals)
	}
	s7d, err := store.query("7d", afterDST)
	if err != nil {
		t.Fatal(err)
	}
	if s7d.Totals.SavedTokens != 300 || s7d.Totals.CompileSaved != 100 || len(store.buckets) != 2 {
		t.Fatalf("stale out-of-order event leaked into buckets: len=%d totals=%+v", len(store.buckets), s7d.Totals)
	}
}

func TestSavingsHistoryLoadValidationAndCaps(t *testing.T) {
	isolateCompilerState(t)
	savingsHistory.reset()
	t.Cleanup(func() { savingsHistory.reset() })

	nowMinute := floorDiv(time.Now().Unix(), 60)
	doc := persistedSavingsFile{
		SchemaVersion: savingsSchemaVersion,
		Buckets: map[string]savingsBucket{
			strconv.FormatInt(nowMinute-5, 10):        {ProxyOrig: 100, ProxySaved: 40, ProxyEvents: 1},
			strconv.FormatInt(nowMinute-2, 10):        {ProxyOrig: -10, ProxySaved: 5, ProxyEvents: 1}, // invalid negative
			strconv.FormatInt(nowMinute-1, 10):        {},                                             // empty zero bucket
			strconv.FormatInt(nowMinute+10000, 10):    {ProxyOrig: 999, ProxySaved: 999, ProxyEvents: 1}, // far future
			strconv.FormatInt(nowMinute-20000, 10):    {ProxyOrig: 999, ProxySaved: 999, ProxyEvents: 1}, // expired
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(savingsFilePath(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	loadSavingsHistory()

	savingsHistory.mu.Lock()
	gotLen := len(savingsHistory.buckets)
	savingsHistory.mu.Unlock()
	if gotLen != 1 {
		t.Fatalf("expected only 1 valid bucket after load filtering, got %d", gotLen)
	}
}
