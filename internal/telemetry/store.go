package telemetry

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// AcceptedCallID stores a bounded, durable CallID deduplication record.
type AcceptedCallID struct {
	CallID string `json:"call_id"`
	UnixTS int64  `json:"unix_ts"`
}

type callIDMeta struct {
	ts  int64
	gen uint64
}

type callIDRingEntry struct {
	id  string
	ts  int64
	gen uint64
}

// boundedCallIDSet provides an O(1)-amortized, lifecycle-bounded, thread-safe CallID deduplication table
// backed by a membership map and a circular ring queue with generation markers (R4-P2-01).
type boundedCallIDSet struct {
	mu           sync.Mutex
	seen         map[string]callIDMeta
	ring         []callIDRingEntry
	head         int
	count        int
	nextGen      uint64
	lastPushTS   int64
	outOfOrder   bool
	retentionSec int64
	maxEntries   int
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
		seen:         make(map[string]callIDMeta),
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

func (c *boundedCallIDSet) popRingLocked() (callIDRingEntry, bool) {
	if c.count == 0 {
		return callIDRingEntry{}, false
	}
	e := c.ring[c.head]
	c.ring[c.head] = callIDRingEntry{} // release string reference for GC
	c.head++
	if c.head == len(c.ring) {
		c.head = 0
	}
	c.count--
	return e, true
}

func (c *boundedCallIDSet) dropStaleHeadLocked() {
	for c.count > 0 {
		e := c.ring[c.head]
		if cur, ok := c.seen[e.id]; ok && cur.gen == e.gen {
			return
		}
		c.popRingLocked()
	}
}

func (c *boundedCallIDSet) evictHeadExpiredLocked(cutoff int64) {
	for c.count > 0 {
		e := c.ring[c.head]
		cur, ok := c.seen[e.id]
		if !ok || cur.gen != e.gen {
			c.popRingLocked()
			continue
		}
		if e.ts < cutoff {
			c.popRingLocked()
			delete(c.seen, e.id)
			continue
		}
		return
	}
}

func (c *boundedCallIDSet) evictToCapLocked(target int) {
	if target < 0 {
		target = 0
	}
	for len(c.seen) > target && c.count > 0 {
		e, ok := c.popRingLocked()
		if !ok {
			break
		}
		if cur, exists := c.seen[e.id]; exists && cur.gen == e.gen {
			delete(c.seen, e.id)
		}
	}
}

func (c *boundedCallIDSet) compactRingLocked(sortByTS bool) {
	if len(c.seen) == 0 {
		c.head = 0
		c.count = 0
		clear(c.ring)
		c.lastPushTS = 0
		c.outOfOrder = false
		return
	}
	live := make([]callIDRingEntry, 0, len(c.seen))
	n := len(c.ring)
	for i := 0; i < c.count; i++ {
		e := c.ring[(c.head+i)%n]
		if cur, ok := c.seen[e.id]; ok && cur.gen == e.gen {
			live = append(live, e)
		}
	}
	if sortByTS {
		sort.Slice(live, func(i, j int) bool {
			if live[i].ts != live[j].ts {
				return live[i].ts < live[j].ts
			}
			return live[i].gen < live[j].gen
		})
		c.outOfOrder = false
	}
	capNeeded := len(live)
	if c.maxEntries > capNeeded {
		capNeeded = min(c.maxEntries, max(len(live)*2, 64))
	} else if capNeeded < 16 {
		capNeeded = 16
	}
	if len(c.ring) < len(live) || len(c.ring) > max(capNeeded*2, 256) {
		c.ring = make([]callIDRingEntry, capNeeded)
	} else {
		clear(c.ring)
	}
	copy(c.ring, live)
	c.head = 0
	c.count = len(live)
	if c.count > 0 {
		c.lastPushTS = live[c.count-1].ts
	} else {
		c.lastPushTS = 0
	}
}

func (c *boundedCallIDSet) pushRingLocked(e callIDRingEntry) {
	if len(c.ring) == 0 {
		initCap := min(max(c.maxEntries, 16), 256)
		c.ring = make([]callIDRingEntry, initCap)
	}
	if c.count == len(c.ring) {
		c.dropStaleHeadLocked()
	}
	if c.count == len(c.ring) {
		if len(c.seen)*2 <= len(c.ring) {
			c.compactRingLocked(false)
		}
		if c.count == len(c.ring) {
			newCap := len(c.ring) * 2
			if c.maxEntries > 0 && len(c.ring) < c.maxEntries && newCap > c.maxEntries {
				newCap = c.maxEntries
			}
			if newCap <= c.count {
				newCap = c.count + 1
			}
			next := make([]callIDRingEntry, newCap)
			n := len(c.ring)
			first := min(c.count, n-c.head)
			copy(next, c.ring[c.head:c.head+first])
			if first < c.count {
				copy(next[first:], c.ring[:c.count-first])
			}
			c.ring = next
			c.head = 0
		}
	}
	tail := (c.head + c.count) % len(c.ring)
	c.ring[tail] = e
	c.count++
	if c.count > 1 && e.ts < c.lastPushTS {
		c.outOfOrder = true
	}
	if e.ts > c.lastPushTS {
		c.lastPushTS = e.ts
	}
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
		c.seen = make(map[string]callIDMeta)
	}
	cutoff := unixTS - c.retentionSec
	prev, exists := c.seen[id]
	if exists && prev.ts >= cutoff {
		return false
	}
	c.evictHeadExpiredLocked(cutoff)
	if c.maxEntries > 0 {
		target := c.maxEntries
		if _, stillExists := c.seen[id]; !stillExists {
			target = c.maxEntries - 1
		}
		if len(c.seen) > target {
			c.evictToCapLocked(target)
		}
	}
	c.nextGen++
	gen := c.nextGen
	c.seen[id] = callIDMeta{ts: unixTS, gen: gen}
	c.pushRingLocked(callIDRingEntry{id: id, ts: unixTS, gen: gen})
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
	cutoff := nowUnix - c.retentionSec
	c.evictHeadExpiredLocked(cutoff)
	if c.outOfOrder {
		for k, meta := range c.seen {
			if meta.ts < cutoff {
				delete(c.seen, k)
			}
		}
		c.compactRingLocked(true)
	}
	if c.maxEntries > 0 && len(c.seen) > c.maxEntries {
		c.evictToCapLocked(c.maxEntries)
	}
}

// Snapshot returns all currently retained accepted CallIDs in chronological order.
func (c *boundedCallIDSet) Snapshot() []AcceptedCallID {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) == 0 || c.count == 0 {
		return nil
	}
	out := make([]AcceptedCallID, 0, len(c.seen))
	n := len(c.ring)
	for i := 0; i < c.count; i++ {
		e := c.ring[(c.head+i)%n]
		if cur, ok := c.seen[e.id]; ok && cur.gen == e.gen {
			out = append(out, AcceptedCallID{CallID: e.id, UnixTS: e.ts})
		}
	}
	return out
}

// Seed populates the dedup table from persisted AcceptedCallID metadata (ignoring expired entries).
func (c *boundedCallIDSet) Seed(items []AcceptedCallID, nowUnix int64) {
	if len(items) == 0 {
		return
	}
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = make(map[string]callIDMeta, min(len(items), c.maxEntries))
	}
	cutoff := nowUnix - c.retentionSec
	for _, it := range items {
		id := strings.TrimSpace(it.CallID)
		if id == "" || it.UnixTS < cutoff {
			continue
		}
		if prev, ok := c.seen[id]; ok && prev.ts >= it.UnixTS {
			continue
		}
		c.nextGen++
		gen := c.nextGen
		c.seen[id] = callIDMeta{ts: it.UnixTS, gen: gen}
		c.pushRingLocked(callIDRingEntry{id: id, ts: it.UnixTS, gen: gen})
	}
	c.pruneLocked(nowUnix)
}

func (c *boundedCallIDSet) Reset() {
	c.mu.Lock()
	clear(c.seen)
	c.ring = nil
	c.head = 0
	c.count = 0
	c.lastPushTS = 0
	c.outOfOrder = false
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

// SeedCallIDs initializes the universal EventBus dedup boundary from persisted ledger metadata (R4-P2-02).
func (b *EventBus) SeedCallIDs(items []AcceptedCallID) {
	if b.callDedup != nil && len(items) > 0 {
		b.callDedup.Seed(items, time.Now().Unix())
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
