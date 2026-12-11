package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	savingsSchemaVersion    = "savings-v1"
	savingsRetention        = 7*24*time.Hour + time.Hour
	savingsRetentionMinutes = int64(savingsRetention / time.Minute)
	maxSavingsBuckets       = 10240
	savingsHistoryNote      = "节省为文本 token 计数，口径随各方案目标编码（estimate 或精确编码）；编译台按每次成功编译计，代理按上游 2xx 后实际采用计，Dry-Run 为潜在可省。"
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
	mu              sync.Mutex
	buckets         map[int64]*savingsBucket // key = unix minute (floorDiv(t.Unix(), 60))
	dirty           bool
	seq             uint64
	maxMinute       int64
	lastPruneMinute int64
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

func floorDiv(a, b int64) int64 {
	q := a / b
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		q--
	}
	return q
}

func validSavingsBucket(b savingsBucket) bool {
	if b.ProxyOrig < 0 || b.ProxySaved < 0 || b.ProxyEvents < 0 ||
		b.CompileOrig < 0 || b.CompileSaved < 0 || b.CompileEvents < 0 ||
		b.DryRunOrig < 0 || b.DryRunSaved < 0 || b.DryRunEvents < 0 {
		return false
	}
	return b != (savingsBucket{})
}

func (s *savingsStore) pruneLocked(cutoffMinute int64) {
	for k := range s.buckets {
		if k < cutoffMinute {
			delete(s.buckets, k)
		}
	}
	if len(s.buckets) <= maxSavingsBuckets {
		return
	}
	keys := make([]int64, 0, len(s.buckets))
	for k := range s.buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	excess := len(keys) - maxSavingsBuckets
	for i := 0; i < excess; i++ {
		delete(s.buckets, keys[i])
	}
}

func (s *savingsStore) record(source string, orig, saved int, at time.Time) {
	if saved <= 0 || orig <= 0 {
		return
	}
	if source != "proxy" && source != "compile" && source != "dry_run" {
		return
	}
	minute := floorDiv(at.Unix(), 60)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buckets == nil {
		s.buckets = make(map[int64]*savingsBucket)
	}
	if len(s.buckets) == 0 || minute > s.maxMinute {
		s.maxMinute = minute
	}
	cutoffMinute := s.maxMinute - savingsRetentionMinutes
	if minute < cutoffMinute {
		return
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
	if s.maxMinute > s.lastPruneMinute || len(s.buckets) > maxSavingsBuckets {
		s.pruneLocked(cutoffMinute)
		s.lastPruneMinute = s.maxMinute
	}
	s.seq++
	s.dirty = true
}

func (s *savingsStore) reset() {
	s.mu.Lock()
	s.buckets = make(map[int64]*savingsBucket)
	s.dirty = false
	s.seq++
	s.maxMinute = 0
	s.lastPruneMinute = 0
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
	end := floorDiv(nowSec, stepSec)*stepSec + stepSec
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
	savingsPersistMu.Lock()
	defer savingsPersistMu.Unlock()

	data, err := readBoundedRegularFile(savingsFilePath(), 8<<20)
	if err != nil {
		return
	}
	var doc persistedSavingsFile
	if err := json.Unmarshal(data, &doc); err != nil || doc.SchemaVersion != savingsSchemaVersion {
		return
	}
	nowMinute := floorDiv(time.Now().Unix(), 60)
	cutoffMinute := nowMinute - savingsRetentionMinutes
	maxFutureMinute := nowMinute + 60

	savingsHistory.mu.Lock()
	if savingsHistory.buckets == nil {
		savingsHistory.buckets = make(map[int64]*savingsBucket)
	}
	for rawKey, b := range doc.Buckets {
		minute, err := strconv.ParseInt(rawKey, 10, 64)
		if err != nil || minute < cutoffMinute || minute > maxFutureMinute || !validSavingsBucket(b) {
			continue
		}
		bCopy := b
		savingsHistory.buckets[minute] = &bCopy
		if len(savingsHistory.buckets) == 1 || minute > savingsHistory.maxMinute {
			savingsHistory.maxMinute = minute
		}
	}
	savingsHistory.pruneLocked(cutoffMinute)
	savingsHistory.lastPruneMinute = savingsHistory.maxMinute
	savingsHistory.dirty = false
	savingsHistory.seq++
	savingsHistory.mu.Unlock()
}

func saveSavingsHistory() {
	_ = saveSavingsHistoryErr()
}

func saveSavingsHistoryErr() error {
	savingsPersistMu.Lock()
	defer savingsPersistMu.Unlock()

	cutoffMinute := floorDiv(time.Now().Unix(), 60) - savingsRetentionMinutes
	savingsHistory.mu.Lock()
	if !savingsHistory.dirty {
		savingsHistory.mu.Unlock()
		return nil
	}
	savingsHistory.pruneLocked(cutoffMinute)
	doc := persistedSavingsFile{
		SchemaVersion: savingsSchemaVersion,
		Buckets:       make(map[string]savingsBucket, len(savingsHistory.buckets)),
	}
	for minute, b := range savingsHistory.buckets {
		doc.Buckets[strconv.FormatInt(minute, 10)] = *b
	}
	snapSeq := savingsHistory.seq
	savingsHistory.mu.Unlock()

	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	path := savingsFilePath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".babel-savings-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}

	savingsHistory.mu.Lock()
	if savingsHistory.seq == snapSeq {
		savingsHistory.dirty = false
	}
	savingsHistory.mu.Unlock()
	return nil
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
	defer savingsFlusherMu.Unlock()
	savingsPersistEnabled.Store(false)
	stopCh := savingsFlusherStop
	doneCh := savingsFlusherDone
	savingsFlusherStop = nil
	savingsFlusherDone = nil

	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
	saveSavingsHistory()
}
