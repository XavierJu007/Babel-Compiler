package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const HistoryStoreSchemaVersion = "history-store-v1"

const (
	histSrcOther uint8 = iota
	histSrcProxy
	histSrcCompile
)

const (
	histProtoOther uint8 = iota
	histProtoOpenAI
	histProtoResponses
	histProtoAnthropic
	histProtoGemini
	histProtoCompiler
)

const (
	histDecOther uint16 = 0
	histDecAdopted uint16 = 1 << iota
	histDecLocalFast
	histDecKeptOriginal
	histDecBudgetTimeout
	histDecBypass
	histDecOversize
	histDecPassthrough
	histDecDryRun
	histDecDryRunWouldAdopt
	histDecUpstreamError
	histDecCanceled
	histDecFailed

	histDecGroupKeptOriginal = histDecKeptOriginal | histDecBudgetTimeout | histDecBypass | histDecOversize | histDecPassthrough
	histDecGroupDryRun       = histDecDryRun | histDecDryRunWouldAdopt
	histDecGroupUpstreamErr  = histDecUpstreamError | histDecCanceled
)

type historyFilterKey struct {
	unixTS  int64
	decMask uint16
	src     uint8
	proto   uint8
}

func classifyHistorySource(s string) uint8 {
	switch s {
	case "proxy":
		return histSrcProxy
	case "compile":
		return histSrcCompile
	}
	if strings.EqualFold(s, "proxy") {
		return histSrcProxy
	}
	if strings.EqualFold(s, "compile") {
		return histSrcCompile
	}
	return histSrcOther
}

func classifyHistoryProtocol(s string) uint8 {
	switch s {
	case "openai":
		return histProtoOpenAI
	case "responses":
		return histProtoResponses
	case "anthropic":
		return histProtoAnthropic
	case "gemini":
		return histProtoGemini
	case "compiler":
		return histProtoCompiler
	}
	switch {
	case strings.EqualFold(s, "openai"):
		return histProtoOpenAI
	case strings.EqualFold(s, "responses"):
		return histProtoResponses
	case strings.EqualFold(s, "anthropic"):
		return histProtoAnthropic
	case strings.EqualFold(s, "gemini"):
		return histProtoGemini
	case strings.EqualFold(s, "compiler"):
		return histProtoCompiler
	default:
		return histProtoOther
	}
}

func classifyHistoryDecision(s string) uint16 {
	a := trimSpaceFast(s)
	switch a {
	case "adopted":
		return histDecAdopted
	case "local_fast":
		return histDecLocalFast
	case "kept_original":
		return histDecKeptOriginal
	case "budget_timeout":
		return histDecBudgetTimeout
	case "bypass":
		return histDecBypass
	case "oversize":
		return histDecOversize
	case "passthrough":
		return histDecPassthrough
	case "dry_run":
		return histDecDryRun
	case "dry_run_would_adopt":
		return histDecDryRunWouldAdopt
	case "upstream_error":
		return histDecUpstreamError
	case "canceled":
		return histDecCanceled
	case "failed":
		return histDecFailed
	}
	switch {
	case strings.EqualFold(a, "adopted"):
		return histDecAdopted
	case strings.EqualFold(a, "local_fast"):
		return histDecLocalFast
	case strings.EqualFold(a, "kept_original"):
		return histDecKeptOriginal
	case strings.EqualFold(a, "budget_timeout"):
		return histDecBudgetTimeout
	case strings.EqualFold(a, "bypass"):
		return histDecBypass
	case strings.EqualFold(a, "oversize"):
		return histDecOversize
	case strings.EqualFold(a, "passthrough"):
		return histDecPassthrough
	case strings.EqualFold(a, "dry_run"):
		return histDecDryRun
	case strings.EqualFold(a, "dry_run_would_adopt"):
		return histDecDryRunWouldAdopt
	case strings.EqualFold(a, "upstream_error"):
		return histDecUpstreamError
	case strings.EqualFold(a, "canceled"):
		return histDecCanceled
	case strings.EqualFold(a, "failed"):
		return histDecFailed
	default:
		return histDecOther
	}
}

func decisionFilterMask(filterLower string) uint16 {
	switch filterLower {
	case "kept_original":
		return histDecGroupKeptOriginal
	case "dry_run":
		return histDecGroupDryRun
	case "upstream_error":
		return histDecGroupUpstreamErr
	default:
		return classifyHistoryDecision(filterLower)
	}
}

func makeHistoryFilterKey(rec *HistoryRecord) historyFilterKey {
	return historyFilterKey{
		unixTS:  rec.UnixTS,
		decMask: classifyHistoryDecision(rec.Decision),
		src:     classifyHistorySource(rec.Source),
		proto:   classifyHistoryProtocol(rec.Protocol),
	}
}

// MemoryHistoryStore is the default zero-daemon JSON-backed HistoryStore implementation.
// It keeps records ordered oldest -> newest with O(1) ID lookup and server-side filtering
// strictly before pagination.
type MemoryHistoryStore struct {
	mu         sync.RWMutex
	records    []HistoryRecord
	keys       []historyFilterKey
	idIndex    map[string]int
	maxRecords int
}

// NewMemoryHistoryStore constructs a bounded in-memory HistoryStore.
func NewMemoryHistoryStore(maxRecords int) *MemoryHistoryStore {
	if maxRecords <= 0 {
		maxRecords = 10000
	}
	initCap := min(maxRecords, 1024)
	return &MemoryHistoryStore{
		records:    make([]HistoryRecord, 0, initCap),
		keys:       make([]historyFilterKey, 0, initCap),
		idIndex:    make(map[string]int, initCap),
		maxRecords: maxRecords,
	}
}

func (s *MemoryHistoryStore) Append(rec HistoryRecord) error {
	key := makeHistoryFilterKey(&rec)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxRecords > 0 && len(s.records) >= s.maxRecords {
		drop := len(s.records) - s.maxRecords + 1
		if extra := s.maxRecords / 10; extra > drop && len(s.records)-extra > 0 {
			drop = extra
		}
		copy(s.records, s.records[drop:])
		clear(s.records[len(s.records)-drop:])
		s.records = s.records[:len(s.records)-drop]
		copy(s.keys, s.keys[drop:])
		s.keys = s.keys[:len(s.keys)-drop]
		s.rebuildIDIndexLocked()
	}
	s.idIndex[rec.ID] = len(s.records)
	s.records = append(s.records, rec)
	s.keys = append(s.keys, key)
	return nil
}

func (s *MemoryHistoryStore) rebuildIDIndexLocked() {
	s.idIndex = make(map[string]int, len(s.records))
	for i := range s.records {
		s.idIndex[s.records[i].ID] = i
	}
}

func (s *MemoryHistoryStore) rebuildIndexLocked() {
	s.rebuildIDIndexLocked()
	if cap(s.keys) < len(s.records) {
		s.keys = make([]historyFilterKey, len(s.records))
	} else {
		s.keys = s.keys[:len(s.records)]
	}
	for i := range s.records {
		s.keys[i] = makeHistoryFilterKey(&s.records[i])
	}
}

func (s *MemoryHistoryStore) GetByID(id string) (HistoryRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	idx, ok := s.idIndex[id]
	if !ok || idx < 0 || idx >= len(s.records) {
		return HistoryRecord{}, false
	}
	return s.records[idx], true
}

func (s *MemoryHistoryStore) Clear() error {
	s.mu.Lock()
	clear(s.records)
	s.records = s.records[:0]
	s.keys = s.keys[:0]
	s.idIndex = make(map[string]int)
	s.mu.Unlock()
	return nil
}

// Query applies source, decision, protocol, range, and search query filters BEFORE pagination.
func (s *MemoryHistoryStore) Query(filter HistoryFilter, now time.Time) ([]HistoryRecord, int, int) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	src := strings.ToLower(strings.TrimSpace(filter.Source))
	dec := strings.ToLower(strings.TrimSpace(filter.Decision))
	proto := strings.ToLower(strings.TrimSpace(filter.Protocol))
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))

	var minUnix int64
	if now.IsZero() {
		now = time.Now()
	}
	switch strings.ToLower(strings.TrimSpace(filter.Range)) {
	case "1h":
		minUnix = now.Add(-time.Hour).Unix()
	case "24h":
		minUnix = now.Add(-24 * time.Hour).Unix()
	case "7d":
		minUnix = now.Add(-7 * 24 * time.Hour).Unix()
	case "30d":
		minUnix = now.Add(-30 * 24 * time.Hour).Unix()
	}

	checkSrc := src != "" && src != "all"
	checkProto := proto != "" && proto != "all"
	checkDec := dec != "" && dec != "all"
	checkQuery := qLower != ""
	queryASCII := isASCIIString(qLower)
	var wantSrc uint8
	if checkSrc {
		wantSrc = classifyHistorySource(src)
	}
	var wantProto uint8
	if checkProto {
		wantProto = classifyHistoryProtocol(proto)
	}
	var wantDecMask uint16
	if checkDec {
		wantDecMask = decisionFilterMask(dec)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	total := len(s.records)
	startIdx := (page - 1) * pageSize
	endIdx := startIdx + pageSize
	out := make([]HistoryRecord, 0, pageSize)
	filtered := 0

	// Iterate newest -> oldest using compact pre-normalized filter keys so standard
	// protocol/source/decision scans touch 16 bytes/record instead of 240-byte structs.
	keys := s.keys
	for i := len(keys) - 1; i >= 0; i-- {
		k := keys[i]
		if minUnix > 0 && k.unixTS < minUnix {
			continue
		}
		if checkSrc {
			if wantSrc != histSrcOther {
				if k.src != wantSrc {
					continue
				}
			} else if k.src != histSrcOther || (s.records[i].Source != src && !strings.EqualFold(s.records[i].Source, src)) {
				continue
			}
		}
		if checkProto {
			if wantProto != histProtoOther {
				if k.proto != wantProto {
					continue
				}
			} else if k.proto != histProtoOther || (s.records[i].Protocol != proto && !strings.EqualFold(s.records[i].Protocol, proto)) {
				continue
			}
		}
		if checkDec {
			if wantDecMask != histDecOther {
				if k.decMask&wantDecMask == 0 {
					continue
				}
			} else if k.decMask != histDecOther || !matchHistoryDecision(s.records[i].Decision, dec) {
				continue
			}
		}
		if checkQuery {
			r := &s.records[i]
			if !containsFoldFast(r.Protocol, qLower, queryASCII) &&
				!containsFoldFast(r.ClientName, qLower, queryASCII) &&
				!containsFoldFast(r.UpstreamModel, qLower, queryASCII) &&
				!containsFoldFast(r.Decision, qLower, queryASCII) &&
				!containsFoldFast(r.ReasonLabel, qLower, queryASCII) &&
				!containsFoldFast(r.ReasonDetail, qLower, queryASCII) {
				continue
			}
		}
		if filtered >= startIdx && filtered < endIdx {
			out = append(out, s.records[i])
		}
		filtered++
	}
	return out, total, filtered
}

func trimSpaceFast(s string) string {
	n := len(s)
	if n == 0 {
		return s
	}
	if s[0] > ' ' && s[0] < utf8.RuneSelf && s[n-1] > ' ' && s[n-1] < utf8.RuneSelf {
		return s
	}
	return strings.TrimSpace(s)
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func containsFoldFast(s, lowerNeedle string, needleASCII bool) bool {
	if len(lowerNeedle) == 0 {
		return true
	}
	if len(s) < len(lowerNeedle) {
		return false
	}
	if !needleASCII {
		return strings.Contains(strings.ToLower(s), lowerNeedle)
	}
	n := len(lowerNeedle)
	first := lowerNeedle[0]
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b |= 0x20
		}
		if b != first {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c |= 0x20
			}
			if c != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func matchHistoryDecision(actual, filter string) bool {
	a := trimSpaceFast(actual)
	switch filter {
	case "kept_original":
		switch a {
		case "kept_original", "budget_timeout", "bypass", "oversize", "passthrough":
			return true
		}
		return strings.EqualFold(a, "kept_original") ||
			strings.EqualFold(a, "budget_timeout") ||
			strings.EqualFold(a, "bypass") ||
			strings.EqualFold(a, "oversize") ||
			strings.EqualFold(a, "passthrough")
	case "dry_run":
		if a == "dry_run" || a == "dry_run_would_adopt" {
			return true
		}
		return strings.EqualFold(a, "dry_run") || strings.EqualFold(a, "dry_run_would_adopt")
	case "upstream_error":
		if a == "upstream_error" || a == "canceled" {
			return true
		}
		return strings.EqualFold(a, "upstream_error") || strings.EqualFold(a, "canceled")
	default:
		return a == filter || strings.EqualFold(a, filter)
	}
}

type persistedHistoryStoreDoc struct {
	SchemaVersion string          `json:"schema_version"`
	Records       []HistoryRecord `json:"records"`
}

func (s *MemoryHistoryStore) Save(path string) error {
	s.mu.RLock()
	doc := persistedHistoryStoreDoc{
		SchemaVersion: HistoryStoreSchemaVersion,
		Records:       append([]HistoryRecord(nil), s.records...),
	}
	s.mu.RUnlock()

	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".babel-hist-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *MemoryHistoryStore) Load(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var doc persistedHistoryStoreDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	s.mu.Lock()
	s.records = doc.Records
	if s.maxRecords > 0 && len(s.records) > s.maxRecords {
		s.records = s.records[len(s.records)-s.maxRecords:]
	}
	s.rebuildIndexLocked()
	s.mu.Unlock()
	return nil
}
