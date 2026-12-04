package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	savingsSchemaVersion = "savings-v1"
	savingsRetention     = 7*24*time.Hour + time.Hour
	savingsHistoryNote   = "节省为文本 token 计数，口径随各方案目标编码（estimate 或精确编码）；编译台按每次成功编译计，代理按上游 2xx 后实际采用计，Dry-Run 为潜在可省。"
)

type savingsBucket struct {
	ProxyOrig     int64 `json:"proxy_orig"`
	ProxySaved    int64 `json:"proxy_saved"`
	ProxyEvents   int64 `json:"proxy_events"`
	CompileOrig   int64 `json:"compile_orig"`
	CompileSaved  int64 `json:"compile_saved"`
	CompileEvents int64 `json:"compile_events"`
	DryRunOrig    int64 `json:"dry_run_orig"`
	DryRunSaved   int64 `json:"dry_run_saved"`
	DryRunEvents  int64 `json:"dry_run_events"`
}

type savingsStore struct {
	mu      sync.Mutex
	buckets map[int64]*savingsBucket // key = unix minute (t.Unix()/60)
	dirty   bool
}

type savingsPoint struct {
	T            int64 `json:"t"`
	ProxyOrig    int64 `json:"proxy_orig"`
	ProxySaved   int64 `json:"proxy_saved"`
	CompileOrig  int64 `json:"compile_orig"`
	CompileSaved int64 `json:"compile_saved"`
	DryRunOrig   int64 `json:"dry_run_orig"`
	DryRunSaved  int64 `json:"dry_run_saved"`
	Events       int64 `json:"events"`
}

type savingsSeries struct {
	Range       string         `json:"range"`
	StepSeconds int64          `json:"step_seconds"`
	Start       int64          `json:"start"`
	End         int64          `json:"end"`
	Points      []savingsPoint `json:"points"`
	Totals      struct {
		OrigTokens   int64   `json:"orig_tokens"`
		SavedTokens  int64   `json:"saved_tokens"`
		RatioPct     float64 `json:"ratio_pct"`
		ProxySaved   int64   `json:"proxy_saved"`
		CompileSaved int64   `json:"compile_saved"`
		DryRunOrig   int64   `json:"dry_run_orig"`
		DryRunSaved  int64   `json:"dry_run_saved"`
		Events       int64   `json:"events"`
	} `json:"totals"`
	Note string `json:"note"`
}

type persistedSavingsFile struct {
	SchemaVersion string                   `json:"schema_version"`
	Buckets       map[string]savingsBucket `json:"buckets"`
}

var (
	savingsHistory        = &savingsStore{buckets: map[int64]*savingsBucket{}}
	savingsPersistEnabled atomic.Bool
	savingsPersistMu      sync.Mutex
	savingsFlusherMu      sync.Mutex
	savingsFlusherStop    chan struct{}
	savingsFlusherDone    chan struct{}
)

func recordSavingsEvent(source string, orig, saved int, at time.Time) {
	savingsHistory.record(source, orig, saved, at)
}

func recordCompileSavings(out CompileResp) {
	if out.Stats.OriginalTokens > 0 && out.Stats.CompiledTokens < out.Stats.OriginalTokens {
		recordSavingsEvent("compile", out.Stats.OriginalTokens, out.Stats.OriginalTokens-out.Stats.CompiledTokens, time.Now())
	}
}

func (s *savingsStore) record(source string, orig, saved int, at time.Time) {
	if saved <= 0 || orig <= 0 {
		return
	}
	if source != "proxy" && source != "compile" && source != "dry_run" {
		return
	}
	minute := at.Unix() / 60
	cutoffMinute := at.Add(-savingsRetention).Unix() / 60

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buckets == nil {
		s.buckets = make(map[int64]*savingsBucket)
	}
	b := s.buckets[minute]
	if b == nil {
		b = &savingsBucket{}
		s.buckets[minute] = b
	}
	switch source {
	case "proxy":
		b.ProxyOrig += int64(orig)
		b.ProxySaved += int64(saved)
		b.ProxyEvents++
	case "compile":
		b.CompileOrig += int64(orig)
		b.CompileSaved += int64(saved)
		b.CompileEvents++
	case "dry_run":
		b.DryRunOrig += int64(orig)
		b.DryRunSaved += int64(saved)
		b.DryRunEvents++
	}
	for k := range s.buckets {
		if k < cutoffMinute {
			delete(s.buckets, k)
		}
	}
	s.dirty = true
}

func (s *savingsStore) reset() {
	s.mu.Lock()
	s.buckets = make(map[int64]*savingsBucket)
	s.dirty = false
	s.mu.Unlock()
}

func (s *savingsStore) query(rangeKey string, now time.Time) (savingsSeries, error) {
	var stepSec int64
	var count int
	switch rangeKey {
	case "1h":
		stepSec = 60
		count = 60
	case "24h":
		stepSec = 3600
		count = 24
	case "7d":
		stepSec = 6 * 3600
		count = 28
	default:
		return savingsSeries{}, fmt.Errorf("range 仅支持 1h / 24h / 7d")
	}

	nowSec := now.Unix()
	end := (nowSec/stepSec)*stepSec + stepSec
	start := end - stepSec*int64(count)

	out := savingsSeries{
		Range:       rangeKey,
		StepSeconds: stepSec,
		Start:       start,
		End:         end,
		Points:      make([]savingsPoint, count),
		Note:        savingsHistoryNote,
	}
	for i := 0; i < count; i++ {
		out.Points[i].T = start + int64(i)*stepSec
	}

	s.mu.Lock()
	for minute, b := range s.buckets {
		sec := minute * 60
		if sec < start || sec >= end {
			continue
		}
		idx := int((sec - start) / stepSec)
		if idx < 0 || idx >= count {
			continue
		}
		pt := &out.Points[idx]
		pt.ProxyOrig += b.ProxyOrig
		pt.ProxySaved += b.ProxySaved
		pt.CompileOrig += b.CompileOrig
		pt.CompileSaved += b.CompileSaved
		pt.DryRunOrig += b.DryRunOrig
		pt.DryRunSaved += b.DryRunSaved
		pt.Events += b.ProxyEvents + b.CompileEvents
	}
	s.mu.Unlock()

	for _, pt := range out.Points {
		out.Totals.OrigTokens += pt.ProxyOrig + pt.CompileOrig
		out.Totals.SavedTokens += pt.ProxySaved + pt.CompileSaved
		out.Totals.ProxySaved += pt.ProxySaved
		out.Totals.CompileSaved += pt.CompileSaved
		out.Totals.DryRunOrig += pt.DryRunOrig
		out.Totals.DryRunSaved += pt.DryRunSaved
		out.Totals.Events += pt.Events
	}
	if out.Totals.OrigTokens > 0 {
		out.Totals.RatioPct = float64(out.Totals.SavedTokens) / float64(out.Totals.OrigTokens) * 100
	}
	return out, nil
}

func savingsFilePath() string {
	const localFile = "babel.savings.json"
	if _, err := os.Stat("babel.config.json"); err == nil {
		return localFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localFile
	}
	return filepath.Join(home, ".babel_savings.json")
}

func loadSavingsHistory() {
	data, err := readBoundedRegularFile(savingsFilePath(), 8<<20)
	if err != nil {
		return
	}
	var doc persistedSavingsFile
	if err := json.Unmarshal(data, &doc); err != nil || doc.SchemaVersion != savingsSchemaVersion {
		return
	}
	cutoffMinute := time.Now().Add(-savingsRetention).Unix() / 60

	savingsHistory.mu.Lock()
	if savingsHistory.buckets == nil {
		savingsHistory.buckets = make(map[int64]*savingsBucket)
	}
	for rawKey, b := range doc.Buckets {
		minute, err := strconv.ParseInt(rawKey, 10, 64)
		if err != nil || minute < cutoffMinute {
			continue
		}
		bCopy := b
		savingsHistory.buckets[minute] = &bCopy
	}
	savingsHistory.dirty = false
	savingsHistory.mu.Unlock()
}

func saveSavingsHistory() {
	savingsPersistMu.Lock()
	defer savingsPersistMu.Unlock()

	cutoffMinute := time.Now().Add(-savingsRetention).Unix() / 60
	savingsHistory.mu.Lock()
	if !savingsHistory.dirty {
		savingsHistory.mu.Unlock()
		return
	}
	doc := persistedSavingsFile{
		SchemaVersion: savingsSchemaVersion,
		Buckets:       make(map[string]savingsBucket, len(savingsHistory.buckets)),
	}
	for minute, b := range savingsHistory.buckets {
		if minute < cutoffMinute {
			delete(savingsHistory.buckets, minute)
			continue
		}
		doc.Buckets[strconv.FormatInt(minute, 10)] = *b
	}
	savingsHistory.dirty = false
	savingsHistory.mu.Unlock()

	data, err := json.Marshal(doc)
	if err != nil {
		return
	}
	path := savingsFilePath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, ".babel-savings-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Close(); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func startSavingsFlusher() {
	savingsFlusherMu.Lock()
	defer savingsFlusherMu.Unlock()
	if savingsFlusherStop != nil {
		return
	}
	savingsPersistEnabled.Store(true)
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	savingsFlusherStop = stopCh
	savingsFlusherDone = doneCh
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if savingsPersistEnabled.Load() {
					saveSavingsHistory()
				}
			case <-stopCh:
				return
			}
		}
	}()
}

func stopSavingsFlusher() {
	savingsFlusherMu.Lock()
	stopCh := savingsFlusherStop
	doneCh := savingsFlusherDone
	savingsFlusherStop = nil
	savingsFlusherDone = nil
	savingsFlusherMu.Unlock()

	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
	saveSavingsHistory()
	savingsPersistEnabled.Store(false)
}
