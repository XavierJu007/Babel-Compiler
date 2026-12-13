package telemetry

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// boundedCallIDSet provides a lifecycle-bounded, thread-safe CallID deduplication table
// that prunes expired IDs alongside the retention window and caps maximum retained keys.
type boundedCallIDSet struct {
	mu           sync.Mutex
	seen         map[string]int64 // callID -> unixTS
	retentionSec int64
	maxEntries   int
	lastPruneTS  int64
}

func newBoundedCallIDSet(retention time.Duration, maxEntries int) *boundedCallIDSet {
	retSec := int64(retention / time.Second)
	if retSec <= 0 {
		retSec = int64(DefaultLedgerRetention / time.Second)
	}
	if maxEntries <= 0 {
		maxEntries = DefaultMaxModelCalls
	}
	return &boundedCallIDSet{
		seen:         make(map[string]int64),
		retentionSec: retSec,
		maxEntries:   maxEntries,
	}
}

func (c *boundedCallIDSet) Configure(retention time.Duration, maxEntries int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if retention > 0 {
		c.retentionSec = int64(retention / time.Second)
		if c.retentionSec <= 0 {
			c.retentionSec = 1
		}
	}
	if maxEntries > 0 {
		c.maxEntries = maxEntries
	}
	c.pruneLocked(time.Now().Unix())
}

// Accept returns true if callID has not been accepted within the active retention window.
func (c *boundedCallIDSet) Accept(callID string, unixTS int64) bool {
	id := strings.TrimSpace(callID)
	if id == "" {
		return true
	}
	if unixTS <= 0 {
		unixTS = time.Now().Unix()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = make(map[string]int64)
	}
	cutoff := unixTS - c.retentionSec
	if prevTS, ok := c.seen[id]; ok && prevTS >= cutoff {
		return false
	}
	c.seen[id] = unixTS
	if len(c.seen) > c.maxEntries || (unixTS-c.lastPruneTS >= 60 && len(c.seen) > 0) {
		c.pruneLocked(unixTS)
	}
	return true
}

func (c *boundedCallIDSet) Prune(nowUnix int64) {
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	c.mu.Lock()
	c.pruneLocked(nowUnix)
	c.mu.Unlock()
}

func (c *boundedCallIDSet) pruneLocked(nowUnix int64) {
	c.lastPruneTS = nowUnix
	cutoff := nowUnix - c.retentionSec
	for k, ts := range c.seen {
		if ts < cutoff {
			delete(c.seen, k)
		}
	}
	if c.maxEntries > 0 && len(c.seen) > c.maxEntries {
		type kv struct {
			k  string
			ts int64
		}
		items := make([]kv, 0, len(c.seen))
		for k, ts := range c.seen {
			items = append(items, kv{k: k, ts: ts})
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].ts != items[j].ts {
				return items[i].ts < items[j].ts
			}
			return items[i].k < items[j].k
		})
		drop := len(items) - c.maxEntries
		for i := 0; i < drop; i++ {
			delete(c.seen, items[i].k)
		}
	}
}

func (c *boundedCallIDSet) Reset() {
	c.mu.Lock()
	clear(c.seen)
	c.lastPruneTS = 0
	c.mu.Unlock()
}

func (c *boundedCallIDSet) Len() int {
	c.mu.Lock()
	n := len(c.seen)
	c.mu.Unlock()
	return n
}

// EventSink consumes structured telemetry events emitted once final request outcomes or model calls complete.
type EventSink interface {
	OnRequestCompleted(evt RequestCompleted)
	OnCompileCompleted(evt CompileCompleted)
	OnModelCallCompleted(evt ModelCallCompleted)
}

// EventBus dispatches RequestCompleted, CompileCompleted, and ModelCallCompleted events synchronously
// to registered consumers (metrics, ledger, savings series, dry-run lab, history),
// enforcing a single bounded CallID deduplication boundary before fan-out.
type EventBus struct {
	mu        sync.RWMutex
	sinks     []EventSink
	callDedup *boundedCallIDSet
}

// NewEventBus creates an empty synchronous event dispatcher with bounded CallID deduplication.
func NewEventBus() *EventBus {
	return &EventBus{
		callDedup: newBoundedCallIDSet(DefaultLedgerRetention, DefaultMaxModelCalls),
	}
}

// SetCallIDDedupConfig updates the retention window and max size of the universal CallID dedup boundary.
func (b *EventBus) SetCallIDDedupConfig(retention time.Duration, maxEntries int) {
	if b.callDedup == nil {
		b.callDedup = newBoundedCallIDSet(retention, maxEntries)
		return
	}
	b.callDedup.Configure(retention, maxEntries)
}

// PruneCallIDs explicitly prunes expired CallIDs relative to now.
func (b *EventBus) PruneCallIDs(now time.Time) {
	if b.callDedup != nil {
		b.callDedup.Prune(now.Unix())
	}
}

// ResetDedup clears the bus-level CallID deduplication cache (used in full telemetry resets/tests).
func (b *EventBus) ResetDedup() {
	if b.callDedup != nil {
		b.callDedup.Reset()
	}
}

// DedupSize returns the current number of tracked CallIDs in the universal dedup boundary.
func (b *EventBus) DedupSize() int {
	if b.callDedup == nil {
		return 0
	}
	return b.callDedup.Len()
}

// Subscribe registers a sink to receive all future events.
func (b *EventBus) Subscribe(sink EventSink) {
	if sink == nil {
		return
	}
	b.mu.Lock()
	b.sinks = append(b.sinks, sink)
	b.mu.Unlock()
}

// EmitRequestCompleted normalizes and fans out a final RequestCompleted event.
func (b *EventBus) EmitRequestCompleted(evt RequestCompleted) RequestCompleted {
	evt.Normalize()
	b.mu.RLock()
	sinks := append([]EventSink(nil), b.sinks...)
	b.mu.RUnlock()
	for _, s := range sinks {
		s.OnRequestCompleted(evt)
	}
	return evt
}

// EmitCompileCompleted normalizes and fans out a manual compiler workbench event.
func (b *EventBus) EmitCompileCompleted(evt CompileCompleted) CompileCompleted {
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now()
	}
	if evt.OriginalTokens < 0 {
		evt.OriginalTokens = 0
	}
	if evt.CompiledTokens < 0 {
		evt.CompiledTokens = 0
	}
	if evt.ReducedTokens == 0 && evt.OriginalTokens > evt.CompiledTokens {
		evt.ReducedTokens = evt.OriginalTokens - evt.CompiledTokens
	}
	if evt.ReducedTokens < 0 {
		evt.ReducedTokens = 0
	}
	b.mu.RLock()
	sinks := append([]EventSink(nil), b.sinks...)
	b.mu.RUnlock()
	for _, s := range sinks {
		s.OnCompileCompleted(evt)
	}
	return evt
}

// EmitModelCallCompleted normalizes, deduplicates by CallID once at the acceptance boundary,
// and fans out an independent Babel-side model call cost event to all registered sinks.
func (b *EventBus) EmitModelCallCompleted(evt ModelCallCompleted) ModelCallCompleted {
	evt.Normalize()
	if b.callDedup != nil && !b.callDedup.Accept(evt.CallID, evt.Timestamp.Unix()) {
		return evt
	}
	b.mu.RLock()
	sinks := append([]EventSink(nil), b.sinks...)
	b.mu.RUnlock()
	for _, s := range sinks {
		s.OnModelCallCompleted(evt)
	}
	return evt
}

// LedgerStore abstracts cost-ledger & telemetry event storage so default compact JSON
// persistence can be cleanly swapped for SQLite or another backend without changing callers.
type LedgerStore interface {
	EventSink
	AppendRequest(evt RequestCompleted) error
	AppendCompile(evt CompileCompleted) error
	AppendModelCall(evt ModelCallCompleted) error
	QueryReport(rangeKey string, now time.Time) (LedgerReport, error)
	QueryRecent(limit int) []LedgerEntry
	Count() int
	Reset() error
	Save(path string) error
	Load(path string) error
}

// HistoryFilter defines server-side filtering applied BEFORE pagination.
type HistoryFilter struct {
	Source   string
	Decision string
	Protocol string
	Range    string
	Query    string
	Page     int
	PageSize int
	Summary  bool
}

// HistoryRecord is a storage-agnostic representation of a persisted audit record,
// allowing JSON or SQLite backends to sit cleanly behind HistoryStore.
type HistoryRecord struct {
	ID            string         `json:"id"`
	UnixTS        int64          `json:"unix_ts"`
	Source        string         `json:"source"`
	Protocol      string         `json:"protocol"`
	ClientName    string         `json:"client_name,omitempty"`
	UpstreamModel string         `json:"upstream_model,omitempty"`
	Decision      string         `json:"decision"`
	ReasonCode    ReasonCode     `json:"reason_code,omitempty"`
	ReasonLabel   string         `json:"reason_label,omitempty"`
	ReasonDetail  string         `json:"reason_detail,omitempty"`
	OriginalTok   int            `json:"original_tokens,omitempty"`
	CompiledTok   int            `json:"compiled_tokens,omitempty"`
	SavedTok      int            `json:"saved_tokens,omitempty"`
	Stages        []StageTiming  `json:"stages,omitempty"`
	Metering      *MeteringDetail `json:"metering,omitempty"`
}

// HistoryStore abstracts persistent audit history storage (JSON by default; SQLite-pluggable).
type HistoryStore interface {
	Append(rec HistoryRecord) error
	Query(filter HistoryFilter, now time.Time) (items []HistoryRecord, total int, filtered int)
	GetByID(id string) (HistoryRecord, bool)
	Clear() error
	Save(path string) error
	Load(path string) error
}
