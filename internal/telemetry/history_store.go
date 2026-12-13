package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const HistoryStoreSchemaVersion = "history-store-v1"

// MemoryHistoryStore is the default zero-daemon JSON-backed HistoryStore implementation.
// It keeps records ordered oldest -> newest with O(1) ID lookup and server-side filtering
// strictly before pagination.
type MemoryHistoryStore struct {
	mu         sync.RWMutex
	records    []HistoryRecord
	idIndex    map[string]int
	maxRecords int
}

// NewMemoryHistoryStore constructs a bounded in-memory HistoryStore.
func NewMemoryHistoryStore(maxRecords int) *MemoryHistoryStore {
	if maxRecords <= 0 {
		maxRecords = 10000
	}
	return &MemoryHistoryStore{
		records:    make([]HistoryRecord, 0, min(maxRecords, 1024)),
		idIndex:    make(map[string]int, min(maxRecords, 1024)),
		maxRecords: maxRecords,
	}
}

func (s *MemoryHistoryStore) Append(rec HistoryRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxRecords > 0 && len(s.records) >= s.maxRecords {
		drop := len(s.records) - s.maxRecords + 1
		if extra := s.maxRecords / 10; extra > drop && len(s.records)-extra > 0 {
			drop = extra
		}
		copy(s.records, s.records[drop:])
		s.records = s.records[:len(s.records)-drop]
		s.rebuildIndexLocked()
	}
	s.idIndex[rec.ID] = len(s.records)
	s.records = append(s.records, rec)
	return nil
}

func (s *MemoryHistoryStore) rebuildIndexLocked() {
	s.idIndex = make(map[string]int, len(s.records))
	for i := range s.records {
		s.idIndex[s.records[i].ID] = i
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
	s.records = s.records[:0]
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	total := len(s.records)
	startIdx := (page - 1) * pageSize
	endIdx := startIdx + pageSize
	out := make([]HistoryRecord, 0, pageSize)
	filtered := 0

	// Iterate newest -> oldest.
	for i := len(s.records) - 1; i >= 0; i-- {
		r := &s.records[i]
		if minUnix > 0 && r.UnixTS < minUnix {
			continue
		}
		if src != "" && src != "all" && strings.ToLower(r.Source) != src {
			continue
		}
		if proto != "" && proto != "all" && strings.ToLower(r.Protocol) != proto {
			continue
		}
		if dec != "" && dec != "all" && !matchHistoryDecision(r.Decision, dec) {
			continue
		}
		if qLower != "" &&
			!strings.Contains(strings.ToLower(r.Protocol), qLower) &&
			!strings.Contains(strings.ToLower(r.ClientName), qLower) &&
			!strings.Contains(strings.ToLower(r.UpstreamModel), qLower) &&
			!strings.Contains(strings.ToLower(r.Decision), qLower) &&
			!strings.Contains(strings.ToLower(r.ReasonLabel), qLower) &&
			!strings.Contains(strings.ToLower(r.ReasonDetail), qLower) {
			continue
		}
		if filtered >= startIdx && filtered < endIdx {
			out = append(out, *r)
		}
		filtered++
	}
	return out, total, filtered
}

func matchHistoryDecision(actual, filter string) bool {
	a := strings.ToLower(strings.TrimSpace(actual))
	switch filter {
	case "kept_original":
		return a == "kept_original" || a == "budget_timeout" || a == "bypass" || a == "oversize" || a == "passthrough"
	case "dry_run":
		return a == "dry_run" || a == "dry_run_would_adopt"
	case "upstream_error":
		return a == "upstream_error" || a == "canceled"
	default:
		return a == filter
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
