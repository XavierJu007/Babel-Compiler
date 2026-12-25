package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// XRaySnapshotSchemaVersion identifies the on-disk redacted X-Ray snapshot format.
	XRaySnapshotSchemaVersion = "xray-v1"
	// DefaultMaxXRayEvents is the default bounded ring capacity for in-memory X-Ray events.
	DefaultMaxXRayEvents = 2000

	maxXRaySnapshotBytes     = 16 * 1024 * 1024
	maxXRayToolsPerServer    = 512
	maxXRayServersPerEvent   = 64
	maxXRayFileReadsPerEvent = 128
	maxXRayTopServers        = 20
	maxXRayTopFileHotspots   = 20
	maxXRayLabelBytes        = 160
)

// XRayComposition breaks down request context tokens across structural categories.
type XRayComposition struct {
	SystemPrompt int64 `json:"system_prompt"`
	ToolSchemas  int64 `json:"tool_schemas"`
	FileReads    int64 `json:"file_reads"`
	ShellLogs    int64 `json:"shell_logs"`
	Conversation int64 `json:"conversation"`
}

// Total returns the sum of all five composition buckets.
func (c XRayComposition) Total() int64 {
	return c.SystemPrompt + c.ToolSchemas + c.FileReads + c.ShellLogs + c.Conversation
}

// XRayMCPServerSample stores privacy-safe per-request tool-schema and call counters for one server namespace.
type XRayMCPServerSample struct {
	Server           string   `json:"server"`
	DefinedToolNames []string `json:"defined_tool_names,omitempty"`
	CalledToolNames  []string `json:"called_tool_names,omitempty"`
	DefinedTools     int      `json:"defined_tools"`
	CalledTools      int      `json:"called_tools"`
	CallCount        int64    `json:"call_count"`
	Tokens           int64    `json:"tokens"`
}

// XRayFileReadSample stores privacy-safe per-request file-read metrics using sanitized relative/basename paths.
type XRayFileReadSample struct {
	Path        string `json:"path"`
	ReadCount   int64  `json:"read_count"`
	TotalTokens int64  `json:"total_tokens"`
	SavedTokens int64  `json:"saved_tokens"`
}

// XRayEvent captures privacy-safe structural context telemetry for a single proxy request.
// It stores zero raw source code, zero raw prompts, and zero secrets.
type XRayEvent struct {
	Timestamp       time.Time             `json:"timestamp"`
	Protocol        string                `json:"protocol"`
	Model           string                `json:"model"`
	TotalTokens     int64                 `json:"total_tokens"`
	SavedTokens     int64                 `json:"saved_tokens"`
	Composition     XRayComposition       `json:"composition"`
	MCPServers      []XRayMCPServerSample `json:"mcp_servers,omitempty"`
	FileReads       []XRayFileReadSample  `json:"file_reads,omitempty"`
	ColdPassthrough bool                  `json:"cold_passthrough,omitempty"`
}

// XRayMCPServer is the aggregated MCP/tool-namespace bloat row returned by GET /api/xray.
type XRayMCPServer struct {
	Server           string `json:"server"`
	DefinedTools     int    `json:"defined_tools"`
	CalledTools      int    `json:"called_tools"`
	UnusedTools      int    `json:"unused_tools"`
	CallCount        int64  `json:"call_count"`
	AvgTokensPerTurn int64  `json:"avg_tokens_per_turn"`
	TotalTokens      int64  `json:"total_tokens"`
	WastedTokens     int64  `json:"wasted_tokens"`
	IsZombie         bool   `json:"is_zombie"`
}

// XRayFileHotspot is the aggregated repeated-file-read row returned by GET /api/xray.
type XRayFileHotspot struct {
	Path            string `json:"path"`
	ReadCount       int64  `json:"read_count"`
	TotalTokens     int64  `json:"total_tokens"`
	SavedTokens     int64  `json:"saved_tokens"`
	RemainingTokens int64  `json:"remaining_tokens"`
}

// XRayRecommendation is an actionable context-bloat remediation returned by GET /api/xray.
type XRayRecommendation struct {
	ID                    string `json:"id"`
	Severity              string `json:"severity"`
	Category              string `json:"category"`
	Title                 string `json:"title"`
	Detail                string `json:"detail"`
	EstSavedTokensPerTurn int64  `json:"est_saved_tokens_per_turn"`
	ActionCommand         string `json:"action_command"`
}

// XRayReport is the aggregated context-bloat X-Ray payload returned by GET /api/xray and `babel xray --json`.
type XRayReport struct {
	Range            string               `json:"range"`
	RequestsAnalyzed int64                `json:"requests_analyzed"`
	TotalTokens      int64                `json:"total_tokens"`
	SavedTokens      int64                `json:"saved_tokens"`
	Composition      XRayComposition      `json:"composition"`
	MCPServers       []XRayMCPServer      `json:"mcp_servers"`
	FileHotspots     []XRayFileHotspot    `json:"file_hotspots"`
	Recommendations  []XRayRecommendation `json:"recommendations"`
	UpdatedAt        string               `json:"updated_at"`
}

type persistedXRaySnapshotDoc struct {
	SchemaVersion string      `json:"schema_version"`
	UpdatedAt     string      `json:"updated_at"`
	Events        []XRayEvent `json:"events"`
}

// XRayTracker maintains a thread-safe bounded ring buffer of privacy-safe XRayEvents
// with optional debounced atomic persistence for offline `babel xray` reads.
type XRayTracker struct {
	mu          sync.RWMutex
	ring        []XRayEvent
	head        int
	count       int
	maxEvents   int
	revision    uint64
	lastEventAt time.Time

	saveMu      sync.Mutex
	saveTimer   *time.Timer
	pendingPath string
	saveWG      sync.WaitGroup
}

// NewXRayTracker creates a bounded in-memory X-Ray ring buffer.
func NewXRayTracker(maxEvents int) *XRayTracker {
	if maxEvents <= 0 {
		maxEvents = DefaultMaxXRayEvents
	}
	return &XRayTracker{
		ring:      make([]XRayEvent, maxEvents),
		maxEvents: maxEvents,
	}
}

// Revision returns a monotonic revision counter incremented on every state mutation.
func (t *XRayTracker) Revision() uint64 {
	t.mu.RLock()
	rev := t.revision
	t.mu.RUnlock()
	return rev
}

// Len returns the current number of retained events in the ring buffer.
func (t *XRayTracker) Len() int {
	t.mu.RLock()
	n := t.count
	t.mu.RUnlock()
	return n
}

// Record appends a sanitized XRayEvent to the bounded ring buffer.
func (t *XRayTracker) Record(evt XRayEvent) {
	clean := sanitizeXRayEvent(evt)
	t.mu.Lock()
	t.pushLocked(clean)
	t.revision++
	t.mu.Unlock()
}

func (t *XRayTracker) pushLocked(evt XRayEvent) {
	if len(t.ring) == 0 {
		if t.maxEvents <= 0 {
			t.maxEvents = DefaultMaxXRayEvents
		}
		t.ring = make([]XRayEvent, t.maxEvents)
	}
	if t.count < len(t.ring) {
		idx := (t.head + t.count) % len(t.ring)
		t.ring[idx] = evt
		t.count++
	} else {
		t.ring[t.head] = evt
		t.head++
		if t.head == len(t.ring) {
			t.head = 0
		}
	}
	if evt.Timestamp.After(t.lastEventAt) {
		t.lastEventAt = evt.Timestamp
	}
}

// Reset clears all buffered events and cancels any pending debounced disk write.
func (t *XRayTracker) Reset() {
	t.CancelPendingSave()
	t.mu.Lock()
	clear(t.ring)
	t.head = 0
	t.count = 0
	t.lastEventAt = time.Time{}
	t.revision++
	t.mu.Unlock()
}

// ScheduleSave debounces an atomic snapshot write to path.
// Only one timer is active at a time; call Flush or CancelPendingSave before shutdown/cleanup.
func (t *XRayTracker) ScheduleSave(path string, debounce time.Duration) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return
	}
	if debounce <= 0 {
		_ = t.Save(trimmed)
		return
	}
	t.saveMu.Lock()
	t.pendingPath = trimmed
	if t.saveTimer != nil {
		t.saveMu.Unlock()
		return
	}
	t.saveTimer = time.AfterFunc(debounce, func() {
		t.saveMu.Lock()
		target := t.pendingPath
		t.pendingPath = ""
		t.saveTimer = nil
		if target == "" {
			t.saveMu.Unlock()
			return
		}
		t.saveWG.Add(1)
		t.saveMu.Unlock()
		defer t.saveWG.Done()
		_ = t.Save(target)
	})
	t.saveMu.Unlock()
}

// CancelPendingSave stops any pending debounced write and waits for any active save goroutine.
func (t *XRayTracker) CancelPendingSave() {
	t.saveMu.Lock()
	if t.saveTimer != nil {
		t.saveTimer.Stop()
		t.saveTimer = nil
	}
	t.pendingPath = ""
	t.saveMu.Unlock()
	t.saveWG.Wait()
}

// Flush cancels any pending debounce timer and immediately writes the snapshot to path (or the pending path).
func (t *XRayTracker) Flush(path string) error {
	t.saveMu.Lock()
	if t.saveTimer != nil {
		t.saveTimer.Stop()
		t.saveTimer = nil
	}
	target := strings.TrimSpace(path)
	if target == "" {
		target = t.pendingPath
	}
	t.pendingPath = ""
	t.saveMu.Unlock()
	t.saveWG.Wait()
	if target == "" {
		return nil
	}
	return t.Save(target)
}

func (t *XRayTracker) copyEventsChronological() ([]XRayEvent, time.Time) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.count == 0 {
		return nil, t.lastEventAt
	}
	out := make([]XRayEvent, t.count)
	n := len(t.ring)
	for i := 0; i < t.count; i++ {
		out[i] = t.ring[(t.head+i)%n]
	}
	return out, t.lastEventAt
}

// Save atomically persists the redacted X-Ray event ring to path (mode 0600, refusing symlinks).
func (t *XRayTracker) Save(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return fmt.Errorf("empty xray snapshot path")
	}
	if info, err := os.Lstat(trimmed); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink: %s", trimmed)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite non-regular file: %s", trimmed)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	events, lastAt := t.copyEventsChronological()
	if events == nil {
		events = []XRayEvent{}
	}
	updatedAt := lastAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	doc := persistedXRaySnapshotDoc{
		SchemaVersion: XRaySnapshotSchemaVersion,
		UpdatedAt:     updatedAt.UTC().Format(time.RFC3339),
		Events:        events,
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(trimmed)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".babel-xray-*")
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
	return os.Rename(tmp, trimmed)
}

// Load populates the ring buffer from a persisted redacted snapshot file (refusing symlinks and oversized files).
func (t *XRayTracker) Load(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil
	}
	data, err := readBoundedRegularXRayFile(trimmed, maxXRaySnapshotBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var doc persistedXRaySnapshotDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}

	t.mu.Lock()
	clear(t.ring)
	t.head = 0
	t.count = 0
	t.lastEventAt = time.Time{}
	start := 0
	if t.maxEvents > 0 && len(doc.Events) > t.maxEvents {
		start = len(doc.Events) - t.maxEvents
	}
	for _, evt := range doc.Events[start:] {
		t.pushLocked(sanitizeXRayEvent(evt))
	}
	t.revision++
	t.mu.Unlock()
	return nil
}

func readBoundedRegularXRayFile(path string, maxBytes int64) ([]byte, error) {
	f, finfo, err := openRegularLedgerFileReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if finfo.Size() > maxBytes {
		return nil, fmt.Errorf("xray snapshot exceeds %d byte limit: %s", maxBytes, path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("xray snapshot exceeds %d byte limit: %s", maxBytes, path)
	}
	return data, nil
}

// NormalizeXRayRange validates and normalizes a range key ("1h", "24h", "7d", default "24h").
func NormalizeXRayRange(rangeKey string) (string, time.Duration) {
	switch strings.ToLower(strings.TrimSpace(rangeKey)) {
	case "1h":
		return "1h", time.Hour
	case "7d":
		return "7d", 7 * 24 * time.Hour
	default:
		return "24h", 24 * time.Hour
	}
}

type mcpServerAgg struct {
	server        string
	definedSet    map[string]struct{}
	calledSet     map[string]struct{}
	maxDefined    int
	maxCalled     int
	callCount     int64
	totalTokens   int64
	turnsWithServ int64
}

type fileHotspotAgg struct {
	path        string
	readCount   int64
	totalTokens int64
	savedTokens int64
}

// Snapshot aggregates all buffered X-Ray events falling within rangeKey ("1h"|"24h"|"7d", default "24h")
// relative to now and synthesizes sorted MCP server bloat, file-read hotspots, and recommendations.
func (t *XRayTracker) Snapshot(rangeKey string, now time.Time) XRayReport {
	normRange, window := NormalizeXRayRange(rangeKey)
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	cutoff := now.Add(-window)

	events, lastEventAt := t.copyEventsChronological()

	rep := XRayReport{
		Range:           normRange,
		MCPServers:      []XRayMCPServer{},
		FileHotspots:    []XRayFileHotspot{},
		Recommendations: []XRayRecommendation{},
		UpdatedAt:       now.Format(time.RFC3339),
	}

	mcpByServer := make(map[string]*mcpServerAgg)
	fileByPath := make(map[string]*fileHotspotAgg)
	var (
		latestInWindow   time.Time
		coldCount        int64
		coldTotalTokens  int64
		coldSystemTokens int64
	)

	for _, evt := range events {
		if evt.Timestamp.IsZero() || evt.Timestamp.Before(cutoff) {
			continue
		}
		if evt.Timestamp.After(latestInWindow) {
			latestInWindow = evt.Timestamp
		}
		rep.RequestsAnalyzed++
		rep.TotalTokens += evt.TotalTokens
		rep.SavedTokens += evt.SavedTokens
		rep.Composition.SystemPrompt += evt.Composition.SystemPrompt
		rep.Composition.ToolSchemas += evt.Composition.ToolSchemas
		rep.Composition.FileReads += evt.Composition.FileReads
		rep.Composition.ShellLogs += evt.Composition.ShellLogs
		rep.Composition.Conversation += evt.Composition.Conversation

		if evt.ColdPassthrough {
			coldCount++
			coldTotalTokens += evt.TotalTokens
			coldSystemTokens += evt.Composition.SystemPrompt + evt.Composition.ToolSchemas
		}

		for _, s := range evt.MCPServers {
			if s.Server == "" {
				continue
			}
			agg := mcpByServer[s.Server]
			if agg == nil {
				agg = &mcpServerAgg{server: s.Server}
				mcpByServer[s.Server] = agg
			}
			if len(s.DefinedToolNames) > 0 {
				if agg.definedSet == nil {
					agg.definedSet = make(map[string]struct{}, len(s.DefinedToolNames))
				}
				for _, name := range s.DefinedToolNames {
					if name != "" && len(agg.definedSet) < maxXRayToolsPerServer {
						agg.definedSet[name] = struct{}{}
					}
				}
			}
			if len(s.CalledToolNames) > 0 {
				if agg.calledSet == nil {
					agg.calledSet = make(map[string]struct{}, len(s.CalledToolNames))
				}
				for _, name := range s.CalledToolNames {
					if name != "" && len(agg.calledSet) < maxXRayToolsPerServer {
						agg.calledSet[name] = struct{}{}
					}
				}
			}
			if s.DefinedTools > agg.maxDefined {
				agg.maxDefined = s.DefinedTools
			}
			if s.CalledTools > agg.maxCalled {
				agg.maxCalled = s.CalledTools
			}
			agg.callCount += s.CallCount
			agg.totalTokens += s.Tokens
			if s.DefinedTools > 0 || len(s.DefinedToolNames) > 0 || s.Tokens > 0 || s.CallCount > 0 {
				agg.turnsWithServ++
			}
		}

		for _, f := range evt.FileReads {
			if f.Path == "" {
				continue
			}
			agg := fileByPath[f.Path]
			if agg == nil {
				agg = &fileHotspotAgg{path: f.Path}
				fileByPath[f.Path] = agg
			}
			agg.readCount += f.ReadCount
			agg.totalTokens += f.TotalTokens
			agg.savedTokens += f.SavedTokens
		}
	}

	if !latestInWindow.IsZero() {
		rep.UpdatedAt = latestInWindow.UTC().Format(time.RFC3339)
	} else if !lastEventAt.IsZero() {
		rep.UpdatedAt = lastEventAt.UTC().Format(time.RFC3339)
	}

	// Build sorted MCP server list (wasted_tokens desc, total_tokens desc, server asc; top 20).
	if len(mcpByServer) > 0 {
		servers := make([]XRayMCPServer, 0, len(mcpByServer))
		for _, agg := range mcpByServer {
			defined := agg.maxDefined
			if len(agg.definedSet) > defined {
				defined = len(agg.definedSet)
			}
			called := agg.maxCalled
			if len(agg.calledSet) > called {
				called = len(agg.calledSet)
			}
			if agg.callCount > 0 && called == 0 {
				called = 1
			}
			if defined > 0 && called > defined {
				called = defined
			}
			unused := defined - called
			if unused < 0 {
				unused = 0
			}
			var avgPerTurn int64
			if agg.turnsWithServ > 0 {
				avgPerTurn = (agg.totalTokens + agg.turnsWithServ/2) / agg.turnsWithServ
			}
			isZombie := agg.callCount == 0 && defined > 0 && agg.server != "builtin"
			var wasted int64
			switch {
			case isZombie:
				wasted = agg.totalTokens
			case defined > 0 && unused > 0 && agg.totalTokens > 0:
				wasted = (agg.totalTokens * int64(unused)) / int64(defined)
			}
			servers = append(servers, XRayMCPServer{
				Server:           agg.server,
				DefinedTools:     defined,
				CalledTools:      called,
				UnusedTools:      unused,
				CallCount:        agg.callCount,
				AvgTokensPerTurn: avgPerTurn,
				TotalTokens:      agg.totalTokens,
				WastedTokens:     wasted,
				IsZombie:         isZombie,
			})
		}
		sort.Slice(servers, func(i, j int) bool {
			if servers[i].WastedTokens != servers[j].WastedTokens {
				return servers[i].WastedTokens > servers[j].WastedTokens
			}
			if servers[i].TotalTokens != servers[j].TotalTokens {
				return servers[i].TotalTokens > servers[j].TotalTokens
			}
			if servers[i].IsZombie != servers[j].IsZombie {
				return servers[i].IsZombie
			}
			return servers[i].Server < servers[j].Server
		})
		if len(servers) > maxXRayTopServers {
			servers = servers[:maxXRayTopServers]
		}
		rep.MCPServers = servers
	}

	// Build sorted file-read hotspot list (total_tokens desc, read_count desc, path asc; top 20).
	if len(fileByPath) > 0 {
		hotspots := make([]XRayFileHotspot, 0, len(fileByPath))
		for _, agg := range fileByPath {
			saved := agg.savedTokens
			if saved < 0 {
				saved = 0
			}
			if saved > agg.totalTokens {
				saved = agg.totalTokens
			}
			remaining := agg.totalTokens - saved
			if remaining < 0 {
				remaining = 0
			}
			hotspots = append(hotspots, XRayFileHotspot{
				Path:            agg.path,
				ReadCount:       agg.readCount,
				TotalTokens:     agg.totalTokens,
				SavedTokens:     saved,
				RemainingTokens: remaining,
			})
		}
		sort.Slice(hotspots, func(i, j int) bool {
			if hotspots[i].TotalTokens != hotspots[j].TotalTokens {
				return hotspots[i].TotalTokens > hotspots[j].TotalTokens
			}
			if hotspots[i].ReadCount != hotspots[j].ReadCount {
				return hotspots[i].ReadCount > hotspots[j].ReadCount
			}
			return hotspots[i].Path < hotspots[j].Path
		})
		if len(hotspots) > maxXRayTopFileHotspots {
			hotspots = hotspots[:maxXRayTopFileHotspots]
		}
		rep.FileHotspots = hotspots
	}

	rep.Recommendations = buildXRayRecommendations(rep, coldCount, coldTotalTokens, coldSystemTokens)
	return rep
}

func buildXRayRecommendations(rep XRayReport, coldCount, coldTotalTokens, coldSystemTokens int64) []XRayRecommendation {
	recs := make([]XRayRecommendation, 0, 8)
	if rep.RequestsAnalyzed == 0 {
		return recs
	}

	// 1. Zombie MCP servers with >= 1000 avg tokens/turn.
	for _, srv := range rep.MCPServers {
		if !srv.IsZombie || srv.AvgTokensPerTurn < 1000 {
			continue
		}
		sev := "medium"
		if srv.AvgTokensPerTurn >= 4000 {
			sev = "high"
		}
		recs = append(recs, XRayRecommendation{
			ID:       "disable-zombie-mcp:" + srv.Server,
			Severity: sev,
			Category: "mcp_zombie",
			Title:    fmt.Sprintf("禁用未使用的 MCP 服务 %s", srv.Server),
			Detail: fmt.Sprintf(
				"定义了 %d 个工具但在统计窗口内 0 次调用，每轮额外消耗约 %s tokens。",
				srv.DefinedTools, formatIntWithCommas(srv.AvgTokensPerTurn),
			),
			EstSavedTokensPerTurn: srv.AvgTokensPerTurn,
			ActionCommand:         "",
		})
	}

	// 2. Repeated file reads (>= 3x, cap top 3 actionable files).
	fileRecCount := 0
	for _, h := range rep.FileHotspots {
		if h.ReadCount < 3 || h.RemainingTokens <= 0 {
			continue
		}
		estPerTurn := h.RemainingTokens / rep.RequestsAnalyzed
		if estPerTurn <= 0 {
			estPerTurn = 1
		}
		sev := "medium"
		if h.RemainingTokens >= 10000 || h.ReadCount >= 6 {
			sev = "high"
		}
		actionCmd := ""
		if h.SavedTokens == 0 {
			actionCmd = "babel config set --tool-result-distill epoch"
		}
		recs = append(recs, XRayRecommendation{
			ID:       "file-reread:" + h.Path,
			Severity: sev,
			Category: "file_reread",
			Title:    fmt.Sprintf("减少高频重复读取文件 %s", h.Path),
			Detail: fmt.Sprintf(
				"统计窗口内读取 %d 次（原始约 %s tokens，已省 %s，剩余 %s tokens）；建议按行范围读取或启用分代蒸馏。",
				h.ReadCount,
				formatIntWithCommas(h.TotalTokens),
				formatIntWithCommas(h.SavedTokens),
				formatIntWithCommas(h.RemainingTokens),
			),
			EstSavedTokensPerTurn: estPerTurn,
			ActionCommand:         actionCmd,
		})
		fileRecCount++
		if fileRecCount >= 3 {
			break
		}
	}

	// 3. Cold passthrough suggesting `babel prewarm`.
	if coldCount > 0 {
		basis := coldSystemTokens
		if basis <= 0 {
			basis = coldTotalTokens
		}
		estPerTurn := (basis * 35 / 100) / coldCount
		if estPerTurn <= 0 && basis > 0 {
			estPerTurn = 1
		}
		sev := "low"
		if coldCount >= 3 && coldCount*100 >= rep.RequestsAnalyzed*40 {
			sev = "high"
		} else if coldCount >= 2 || coldCount*100 >= rep.RequestsAnalyzed*20 {
			sev = "medium"
		}
		recs = append(recs, XRayRecommendation{
			ID:       "prewarm-cold-passthrough",
			Severity: sev,
			Category: "cold_passthrough",
			Title:    "对项目提示词执行预热以减少冷启动透传",
			Detail: fmt.Sprintf(
				"统计窗口内有 %d / %d 次请求因首次冷启动原文透传（约 %s tokens）；运行 babel prewarm 可提前预热 AGENTS.md / CLAUDE.md 缓存。",
				coldCount, rep.RequestsAnalyzed, formatIntWithCommas(coldTotalTokens),
			),
			EstSavedTokensPerTurn: estPerTurn,
			ActionCommand:         "babel prewarm",
		})
	}

	// 4. High shell-log bloat (>= 20% of composition or >= 2000 avg shell tokens/turn).
	compTotal := rep.Composition.Total()
	if rep.Composition.ShellLogs > 0 && compTotal > 0 {
		avgShellPerTurn := rep.Composition.ShellLogs / rep.RequestsAnalyzed
		shellSharePct := float64(rep.Composition.ShellLogs) * 100.0 / float64(compTotal)
		if shellSharePct >= 20.0 || avgShellPerTurn >= 2000 {
			sev := "medium"
			if shellSharePct >= 35.0 || avgShellPerTurn >= 5000 {
				sev = "high"
			}
			estPerTurn := avgShellPerTurn * 60 / 100
			if estPerTurn <= 0 {
				estPerTurn = 1
			}
			recs = append(recs, XRayRecommendation{
				ID:       "reduce-shell-log-bloat",
				Severity: sev,
				Category: "shell_bloat",
				Title:    "压缩冗长终端日志输出以降低上下文膨胀",
				Detail: fmt.Sprintf(
					"Shell / 终端输出占上下文 %.1f%%（共 %s tokens，每轮约 %s tokens）；建议使用 tail/grep 裁剪输出或开启分代工具蒸馏。",
					shellSharePct,
					formatIntWithCommas(rep.Composition.ShellLogs),
					formatIntWithCommas(avgShellPerTurn),
				),
				EstSavedTokensPerTurn: estPerTurn,
				ActionCommand:         "babel config set --tool-result-distill epoch",
			})
		}
	}

	sort.Slice(recs, func(i, j int) bool {
		ri := xraySeverityRank(recs[i].Severity)
		rj := xraySeverityRank(recs[j].Severity)
		if ri != rj {
			return ri > rj
		}
		if recs[i].EstSavedTokensPerTurn != recs[j].EstSavedTokensPerTurn {
			return recs[i].EstSavedTokensPerTurn > recs[j].EstSavedTokensPerTurn
		}
		return recs[i].ID < recs[j].ID
	})
	return recs
}

func xraySeverityRank(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func sanitizeXRayEvent(evt XRayEvent) XRayEvent {
	ts := evt.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	} else {
		ts = ts.UTC()
	}
	clean := XRayEvent{
		Timestamp:       ts,
		Protocol:        sanitizeXRayLabel(evt.Protocol, 32),
		Model:           sanitizeXRayLabel(evt.Model, 96),
		TotalTokens:     maxInt64(0, evt.TotalTokens),
		SavedTokens:     maxInt64(0, evt.SavedTokens),
		ColdPassthrough: evt.ColdPassthrough,
		Composition: XRayComposition{
			SystemPrompt: maxInt64(0, evt.Composition.SystemPrompt),
			ToolSchemas:  maxInt64(0, evt.Composition.ToolSchemas),
			FileReads:    maxInt64(0, evt.Composition.FileReads),
			ShellLogs:    maxInt64(0, evt.Composition.ShellLogs),
			Conversation: maxInt64(0, evt.Composition.Conversation),
		},
	}
	if clean.TotalTokens > 0 && clean.SavedTokens > clean.TotalTokens {
		clean.SavedTokens = clean.TotalTokens
	}
	if len(evt.MCPServers) > 0 {
		limit := min(len(evt.MCPServers), maxXRayServersPerEvent)
		servers := make([]XRayMCPServerSample, 0, limit)
		for _, s := range evt.MCPServers[:limit] {
			srvName := sanitizeXRayLabel(s.Server, 96)
			if srvName == "" {
				continue
			}
			defNames := sanitizeXRayNameList(s.DefinedToolNames, maxXRayToolsPerServer)
			callNames := sanitizeXRayNameList(s.CalledToolNames, maxXRayToolsPerServer)
			defCount := s.DefinedTools
			if len(defNames) > defCount {
				defCount = len(defNames)
			}
			if defCount < 0 {
				defCount = 0
			}
			callDistinct := s.CalledTools
			if len(callNames) > callDistinct {
				callDistinct = len(callNames)
			}
			if callDistinct < 0 {
				callDistinct = 0
			}
			servers = append(servers, XRayMCPServerSample{
				Server:           srvName,
				DefinedToolNames: defNames,
				CalledToolNames:  callNames,
				DefinedTools:     defCount,
				CalledTools:      callDistinct,
				CallCount:        maxInt64(0, s.CallCount),
				Tokens:           maxInt64(0, s.Tokens),
			})
		}
		if len(servers) > 0 {
			clean.MCPServers = servers
		}
	}
	if len(evt.FileReads) > 0 {
		limit := min(len(evt.FileReads), maxXRayFileReadsPerEvent)
		reads := make([]XRayFileReadSample, 0, limit)
		for _, f := range evt.FileReads[:limit] {
			p := sanitizeXRayLabel(f.Path, maxXRayLabelBytes)
			if p == "" {
				continue
			}
			tot := maxInt64(0, f.TotalTokens)
			sav := maxInt64(0, f.SavedTokens)
			if sav > tot {
				sav = tot
			}
			reads = append(reads, XRayFileReadSample{
				Path:        p,
				ReadCount:   maxInt64(0, f.ReadCount),
				TotalTokens: tot,
				SavedTokens: sav,
			})
		}
		if len(reads) > 0 {
			clean.FileReads = reads
		}
	}
	return clean
}

func sanitizeXRayLabel(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), maxBytes))
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			continue
		}
		rLen := utf8.RuneLen(r)
		if rLen < 0 {
			continue
		}
		if b.Len()+rLen > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func sanitizeXRayNameList(names []string, limit int) []string {
	if len(names) == 0 {
		return nil
	}
	if limit > len(names) {
		limit = len(names)
	}
	seen := make(map[string]struct{}, limit)
	out := make([]string, 0, limit)
	for _, raw := range names {
		if len(out) >= limit {
			break
		}
		clean := sanitizeXRayLabel(raw, 96)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func formatIntWithCommas(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := strconv.FormatInt(v, 10)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem == 0 {
		rem = 3
	}
	b.WriteString(s[:rem])
	for i := rem; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
