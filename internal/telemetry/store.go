package telemetry

import (
	"sync"
	"time"
)

// EventSink consumes structured telemetry events emitted once final request outcomes or model calls complete.
type EventSink interface {
	OnRequestCompleted(evt RequestCompleted)
	OnCompileCompleted(evt CompileCompleted)
	OnModelCallCompleted(evt ModelCallCompleted)
}

// EventBus dispatches RequestCompleted, CompileCompleted, and ModelCallCompleted events synchronously
// to registered consumers (metrics, ledger, savings series, dry-run lab, history).
type EventBus struct {
	mu    sync.RWMutex
	sinks []EventSink
}

// NewEventBus creates an empty synchronous event dispatcher.
func NewEventBus() *EventBus {
	return &EventBus{}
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

// EmitModelCallCompleted normalizes and fans out an independent Babel-side model call cost event.
func (b *EventBus) EmitModelCallCompleted(evt ModelCallCompleted) ModelCallCompleted {
	evt.Normalize()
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
