package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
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
	if s1h.Totals.OrigTokens != 1500 || s1h.Totals.SavedTokens != 500 || s1h.Totals.Events != 2 {
		t.Fatalf("unexpected 1h totals: %+v", s1h.Totals)
	}
	wantRatio1h := 500.0 / 1500.0 * 100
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
	if s24h.Totals.DryRunOrig != 800 || s24h.Totals.DryRunSaved != 250 || s24h.Totals.SavedTokens != 500 {
		t.Fatalf("unexpected 24h totals: %+v", s24h.Totals)
	}

	s7d, err := store.query("7d", now)
	if err != nil {
		t.Fatalf("7d query error: %v", err)
	}
	if len(s7d.Points) != 28 || s7d.StepSeconds != 6*3600 {
		t.Fatalf("7d expected 28 points of 21600s, got len=%d step=%d", len(s7d.Points), s7d.StepSeconds)
	}
	if s7d.Totals.OrigTokens != 3500 || s7d.Totals.SavedTokens != 1000 || s7d.Totals.ProxySaved != 800 || s7d.Totals.CompileSaved != 200 {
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
	if len(series.Points) != 60 || series.Totals.SavedTokens != 350 || series.Totals.OrigTokens != 1400 {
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
