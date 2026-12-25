package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	auditHistorySchemaVersion         = "audit-history-v1"
	defaultAuditHistoryMaxEntries     = 2000
	minAuditHistoryMaxEntries         = 100
	maxAuditHistoryMaxEntriesCap      = 10000
	defaultAuditHistoryMaxBytes       = 16 * 1024 * 1024
	minAuditHistoryMaxBytes           = 512 * 1024
	maxAuditHistoryMaxBytesCap        = 128 * 1024 * 1024
	defaultAuditHistoryRetentionDays  = 30
	minAuditHistoryRetentionDays      = 1
	maxAuditHistoryRetentionDaysCap   = 365
	auditHistorySummaryInlineMaxBytes = 256
	auditHistoryEvictedPreviewBytes   = 512
	auditHistoryEvictedNotice         = "\n...[已自动回收旧审计记录全文以控制存储体积]"
)

type AuditHistoryEntry struct {
	ID                          string   `json:"id"`
	CreatedAt                   string   `json:"created_at"`
	UnixTS                      int64    `json:"unix_ts"`
	Timestamp                   string   `json:"timestamp"`
	Source                      string   `json:"source"` // "proxy" | "compile"
	Protocol                    string   `json:"protocol"`
	Role                        string   `json:"role"`
	Decision                    string   `json:"decision"`
	Strategy                    string   `json:"strategy,omitempty"`
	ValidationMethod            string   `json:"validation_method,omitempty"`
	UpstreamStatus              int      `json:"upstream_status,omitempty"`
	ElapsedMs                   int64    `json:"elapsed_ms,omitempty"`
	CacheHit                    bool     `json:"cache_hit,omitempty"`
	Redacted                    bool     `json:"redacted,omitempty"`
	Dialect                     string   `json:"dialect,omitempty"`
	Domains                     []string `json:"domains,omitempty"`
	Ratio                       string   `json:"ratio,omitempty"`
	Reason                      string   `json:"reason,omitempty"`
	OriginalTokens              int      `json:"original_tokens,omitempty"`
	CompiledTokens              int      `json:"compiled_tokens,omitempty"`
	SavedTokens                 int      `json:"saved_tokens,omitempty"`
	RealPromptTokens            int      `json:"real_prompt_tokens,omitempty"`
	UpstreamCachedTokens        int      `json:"upstream_cached_tokens,omitempty"`
	UpstreamCacheCreationTokens int      `json:"upstream_cache_creation_tokens,omitempty"`
	EstOrigTokens               int      `json:"est_orig_tokens,omitempty"`
	RealBillingRatio            string   `json:"real_billing_ratio,omitempty"`
	MeasurementKind             string   `json:"measurement_kind,omitempty"`
	MeasurementEncoding         string   `json:"measurement_encoding,omitempty"`
	OriginalChars               int      `json:"original_chars,omitempty"`
	CompiledChars               int      `json:"compiled_chars,omitempty"`
	BodyEvicted                 bool                      `json:"body_evicted,omitempty"`
	TextOmitted                 bool                      `json:"text_omitted,omitempty"`
	RequestID                   string                    `json:"request_id,omitempty"`
	ClientName                  string                    `json:"client_name,omitempty"`
	UpstreamModel               string                    `json:"upstream_model,omitempty"`
	Mode                        string                    `json:"mode,omitempty"`
	ReasonCode                  telemetry.ReasonCode      `json:"reason_code,omitempty"`
	ReasonLabel                 string                    `json:"reason_label,omitempty"`
	ReasonDetail                string                    `json:"reason_detail,omitempty"`
	BlockReasons                []telemetry.BlockReason   `json:"block_reasons,omitempty"`
	WhyAdopted                  []string                  `json:"why_adopted,omitempty"`
	Stages                      []telemetry.StageTiming   `json:"stages,omitempty"`
	Metering                    *telemetry.MeteringDetail `json:"metering,omitempty"`
	Original                    string                    `json:"original"`
	Compiled                    string                    `json:"compiled"`

	origHash           string
	compHash           string
	preSanitizedBody   bool
	preSanitizedReason bool
	sourceCode         uint8
	protoCode          uint8
	decisionCode       uint8
}

const (
	auditSourceUnset uint8 = iota
	auditSourceProxy
	auditSourceCompile
	auditSourceOther
)

const (
	auditProtoUnset uint8 = iota
	auditProtoOpenAI
	auditProtoResponses
	auditProtoAnthropic
	auditProtoGemini
	auditProtoCompiler
	auditProtoOther
)

const (
	auditDecisionUnset uint8 = iota
	auditDecisionAdopted
	auditDecisionLocalFast
	auditDecisionDryRunWouldAdopt
	auditDecisionDryRun
	auditDecisionKeptOriginal
	auditDecisionBudgetTimeout
	auditDecisionBypass
	auditDecisionOversize
	auditDecisionUpstreamError
	auditDecisionCanceled
	auditDecisionFailed
	auditDecisionOther
)

type auditEntryMeta struct {
	unixTS         int64
	originalTokens int
	savedTokens    int
	sourceCode     uint8
	protoCode      uint8
	decisionCode   uint8
}

func classifyAuditSource(s string) uint8 {
	switch s {
	case "proxy":
		return auditSourceProxy
	case "compile":
		return auditSourceCompile
	default:
		return auditSourceOther
	}
}

func classifyAuditProtocol(raw string) uint8 {
	switch raw {
	case "openai":
		return auditProtoOpenAI
	case "responses":
		return auditProtoResponses
	case "anthropic":
		return auditProtoAnthropic
	case "gemini":
		return auditProtoGemini
	case "compiler":
		return auditProtoCompiler
	}
	trimmed := trimSpaceASCIIFast(raw)
	switch trimmed {
	case "openai":
		return auditProtoOpenAI
	case "responses":
		return auditProtoResponses
	case "anthropic":
		return auditProtoAnthropic
	case "gemini":
		return auditProtoGemini
	case "compiler":
		return auditProtoCompiler
	}
	switch {
	case strings.EqualFold(trimmed, "openai"),
		strings.EqualFold(trimmed, "openai-chat"),
		strings.EqualFold(trimmed, "openai_chat"),
		strings.EqualFold(trimmed, "chat"):
		return auditProtoOpenAI
	case strings.EqualFold(trimmed, "responses"),
		strings.EqualFold(trimmed, "openai-responses"),
		strings.EqualFold(trimmed, "openai_responses"):
		return auditProtoResponses
	case strings.EqualFold(trimmed, "anthropic"),
		strings.EqualFold(trimmed, "claude"):
		return auditProtoAnthropic
	case strings.EqualFold(trimmed, "gemini"),
		strings.EqualFold(trimmed, "google"),
		strings.EqualFold(trimmed, "google-gemini"):
		return auditProtoGemini
	case strings.EqualFold(trimmed, "compiler"):
		return auditProtoCompiler
	default:
		return auditProtoOther
	}
}

func classifyAuditDecision(d string) uint8 {
	switch d {
	case "adopted":
		return auditDecisionAdopted
	case "local_fast":
		return auditDecisionLocalFast
	case "dry_run_would_adopt":
		return auditDecisionDryRunWouldAdopt
	case "dry_run":
		return auditDecisionDryRun
	case "kept_original":
		return auditDecisionKeptOriginal
	case "budget_timeout":
		return auditDecisionBudgetTimeout
	case "bypass":
		return auditDecisionBypass
	case "oversize":
		return auditDecisionOversize
	case "upstream_error":
		return auditDecisionUpstreamError
	case "canceled":
		return auditDecisionCanceled
	case "failed":
		return auditDecisionFailed
	default:
		return auditDecisionOther
	}
}

func (e *AuditHistoryEntry) normalizeFilterCodes() {
	e.sourceCode = classifyAuditSource(e.Source)
	e.protoCode = classifyAuditProtocol(e.Protocol)
	e.decisionCode = classifyAuditDecision(e.Decision)
}

func makeAuditEntryMeta(e *AuditHistoryEntry) auditEntryMeta {
	return auditEntryMeta{
		unixTS:         e.UnixTS,
		originalTokens: e.OriginalTokens,
		savedTokens:    e.SavedTokens,
		sourceCode:     e.sourceCode,
		protoCode:      e.protoCode,
		decisionCode:   e.decisionCode,
	}
}

type auditBlobRef struct {
	text string
	refs int
}

type persistedAuditEntry struct {
	ID                          string   `json:"id"`
	CreatedAt                   string   `json:"created_at"`
	UnixTS                      int64    `json:"unix_ts"`
	Timestamp                   string   `json:"timestamp"`
	Source                      string   `json:"source"`
	Protocol                    string   `json:"protocol"`
	Role                        string   `json:"role"`
	Decision                    string   `json:"decision"`
	Strategy                    string   `json:"strategy,omitempty"`
	ValidationMethod            string   `json:"validation_method,omitempty"`
	UpstreamStatus              int      `json:"upstream_status,omitempty"`
	ElapsedMs                   int64    `json:"elapsed_ms,omitempty"`
	CacheHit                    bool     `json:"cache_hit,omitempty"`
	Redacted                    bool     `json:"redacted,omitempty"`
	Dialect                     string   `json:"dialect,omitempty"`
	Domains                     []string `json:"domains,omitempty"`
	Ratio                       string   `json:"ratio,omitempty"`
	Reason                      string   `json:"reason,omitempty"`
	OriginalTokens              int      `json:"original_tokens,omitempty"`
	CompiledTokens              int      `json:"compiled_tokens,omitempty"`
	SavedTokens                 int      `json:"saved_tokens,omitempty"`
	RealPromptTokens            int      `json:"real_prompt_tokens,omitempty"`
	UpstreamCachedTokens        int      `json:"upstream_cached_tokens,omitempty"`
	UpstreamCacheCreationTokens int      `json:"upstream_cache_creation_tokens,omitempty"`
	EstOrigTokens               int      `json:"est_orig_tokens,omitempty"`
	RealBillingRatio            string   `json:"real_billing_ratio,omitempty"`
	MeasurementKind             string   `json:"measurement_kind,omitempty"`
	MeasurementEncoding         string   `json:"measurement_encoding,omitempty"`
	OriginalChars               int      `json:"original_chars,omitempty"`
	CompiledChars               int      `json:"compiled_chars,omitempty"`
	BodyEvicted                 bool                      `json:"body_evicted,omitempty"`
	RequestID                   string                    `json:"request_id,omitempty"`
	ClientName                  string                    `json:"client_name,omitempty"`
	UpstreamModel               string                    `json:"upstream_model,omitempty"`
	Mode                        string                    `json:"mode,omitempty"`
	ReasonCode                  telemetry.ReasonCode      `json:"reason_code,omitempty"`
	ReasonLabel                 string                    `json:"reason_label,omitempty"`
	ReasonDetail                string                    `json:"reason_detail,omitempty"`
	BlockReasons                []telemetry.BlockReason   `json:"block_reasons,omitempty"`
	WhyAdopted                  []string                  `json:"why_adopted,omitempty"`
	Stages                      []telemetry.StageTiming   `json:"stages,omitempty"`
	Metering                    *telemetry.MeteringDetail `json:"metering,omitempty"`
	OrigHash                    string                    `json:"orig_hash,omitempty"`
	CompHash                    string                    `json:"comp_hash,omitempty"`
}

type persistedAuditHistoryFile struct {
	SchemaVersion string                `json:"schema_version"`
	Blobs         map[string]string     `json:"blobs"`
	Entries       []persistedAuditEntry `json:"entries"`
}

type auditHistoryManager struct {
	mu              sync.RWMutex
	entries         []AuditHistoryEntry // oldest at head .. newest at len-1
	meta            []auditEntryMeta    // compact parallel metadata aligned 1:1 with entries
	head            int
	firstNonEvicted int
	idIndex         map[string]int
	blobs           map[string]*auditBlobRef
	uniqueBytes     int64
	logicalBytes    int64
	evictedCount    int64
	evictedTotal    int64
	minUnixTS       int64
	outOfOrderTS    bool
	dirty           bool
	dirtySeq        uint64
}

func (m *auditHistoryManager) markDirtyLocked() {
	m.dirty = true
	m.dirtySeq++
	auditHistoryRevision.Add(1)
}

func auditHistoryRevisionSnapshot() uint64 {
	return auditHistoryRevision.Load()
}

var (
	auditHistoryMaxEntries    = clampInt(envPositiveInt("BABEL_AUDIT_HISTORY_MAX_ENTRIES", defaultAuditHistoryMaxEntries), minAuditHistoryMaxEntries, maxAuditHistoryMaxEntriesCap)
	auditHistoryMaxBytes      = int64(clampInt(envPositiveInt("BABEL_AUDIT_HISTORY_MAX_BYTES", defaultAuditHistoryMaxBytes), minAuditHistoryMaxBytes, maxAuditHistoryMaxBytesCap))
	auditHistoryRetentionDays = clampInt(envPositiveInt("BABEL_AUDIT_HISTORY_RETENTION_DAYS", defaultAuditHistoryRetentionDays), minAuditHistoryRetentionDays, maxAuditHistoryRetentionDaysCap)

	auditHistory = &auditHistoryManager{
		idIndex: make(map[string]int),
		blobs:   make(map[string]*auditBlobRef),
	}
	auditHistorySeq            atomic.Uint64
	auditHistoryRevision       atomic.Uint64
	auditHistoryPersistEnabled atomic.Bool
	auditHistoryPersistMu      sync.Mutex
	auditHistoryFlusherMu      sync.Mutex
	auditHistoryFlusherStop    chan struct{}
	auditHistoryFlusherDone    chan struct{}
	auditHistoryPathCache      atomic.Pointer[auditHistoryPathCacheEntry]
)

type auditHistoryPathCacheEntry struct {
	override    string
	envCfg      string
	home        string
	userProfile string
	cwd         string
	path        string
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

func parseRatioTokenPair(ratio string) (origTok, compTok int) {
	const arrow = "→"
	for searchFrom := 0; searchFrom < len(ratio); {
		rel := strings.Index(ratio[searchFrom:], arrow)
		if rel < 0 {
			return 0, 0
		}
		arrowPos := searchFrom + rel
		leftEnd := arrowPos
		for leftEnd > 0 && isASCIIWhitespace(ratio[leftEnd-1]) {
			leftEnd--
		}
		leftStart := leftEnd
		for leftStart > 0 && ratio[leftStart-1] >= '0' && ratio[leftStart-1] <= '9' {
			leftStart--
		}
		rightStart := arrowPos + len(arrow)
		for rightStart < len(ratio) && isASCIIWhitespace(ratio[rightStart]) {
			rightStart++
		}
		rightEnd := rightStart
		for rightEnd < len(ratio) && ratio[rightEnd] >= '0' && ratio[rightEnd] <= '9' {
			rightEnd++
		}
		if leftStart < leftEnd && rightStart < rightEnd {
			o, errO := strconv.Atoi(ratio[leftStart:leftEnd])
			c, errC := strconv.Atoi(ratio[rightStart:rightEnd])
			if errO == nil && errC == nil {
				return o, c
			}
		}
		searchFrom = arrowPos + len(arrow)
	}
	return 0, 0
}

// sanitizeAuditText unconditionally redacts secrets/URL credentials before storing
// or persisting audit entries so sensitive tokens never touch disk regardless of UI toggles.
func sanitizeAuditText(raw string) (string, bool) {
	cleaned := redactSecrets(redactURLQuerySecretFast(raw))
	redacted := cleaned != raw
	return truncateProxyLogText(cleaned, maxProxyLogTextBytes), redacted
}

func auditHistoryFilePath() string {
	const localFile = "babel.audit_history.json"
	if hasLocalWorkspaceConfig() {
		return localFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localFile
	}
	return filepath.Join(home, ".babel_audit_history.json")
}

func auditHistoryFilePathCached() string {
	curOverride := currentConfigPathOverride()
	curEnv := strings.TrimSpace(os.Getenv("BABEL_CONFIG"))
	curHome := os.Getenv("HOME")
	curUserProfile := os.Getenv("USERPROFILE")
	curCWD := ""
	if curOverride == "" && curEnv == "" {
		curCWD, _ = os.Getwd()
	}
	if cached := auditHistoryPathCache.Load(); cached != nil &&
		cached.override == curOverride &&
		cached.envCfg == curEnv &&
		cached.home == curHome &&
		cached.userProfile == curUserProfile &&
		cached.cwd == curCWD {
		return cached.path
	}
	p := auditHistoryFilePath()
	auditHistoryPathCache.Store(&auditHistoryPathCacheEntry{
		override:    curOverride,
		envCfg:      curEnv,
		home:        curHome,
		userProfile: curUserProfile,
		cwd:         curCWD,
		path:        p,
	})
	return p
}

func (m *auditHistoryManager) addEntryStorageLocked(e *AuditHistoryEntry) {
	m.logicalBytes += int64(len(e.Original) + len(e.Compiled))
	if e.BodyEvicted {
		m.evictedCount++
	}
}

func (m *auditHistoryManager) subtractEntryStorageLocked(e *AuditHistoryEntry) {
	m.logicalBytes -= int64(len(e.Original) + len(e.Compiled))
	if m.logicalBytes < 0 {
		m.logicalBytes = 0
	}
	if e.BodyEvicted && m.evictedCount > 0 {
		m.evictedCount--
	}
}

func (m *auditHistoryManager) resetLocked() {
	auditHistoryPathCache.Store(nil)
	m.entries = nil
	m.meta = nil
	m.head = 0
	m.firstNonEvicted = 0
	m.idIndex = make(map[string]int)
	m.blobs = make(map[string]*auditBlobRef)
	m.uniqueBytes = 0
	m.logicalBytes = 0
	m.evictedCount = 0
	m.evictedTotal = 0
	m.minUnixTS = 0
	m.outOfOrderTS = false
}

func (m *auditHistoryManager) activeCountLocked() int {
	if m.head >= len(m.entries) {
		return 0
	}
	return len(m.entries) - m.head
}

func (m *auditHistoryManager) compactLocked() {
	if m.head <= 0 {
		return
	}
	if m.head >= len(m.entries) {
		m.entries = nil
		m.meta = nil
		m.head = 0
		m.firstNonEvicted = 0
		m.logicalBytes = 0
		m.evictedCount = 0
		m.idIndex = make(map[string]int)
		return
	}
	active := len(m.entries) - m.head
	copy(m.entries[:active], m.entries[m.head:])
	for i := active; i < len(m.entries); i++ {
		m.entries[i] = AuditHistoryEntry{}
	}
	m.entries = m.entries[:active]
	if len(m.meta) >= m.head+active {
		copy(m.meta[:active], m.meta[m.head:m.head+active])
		m.meta = m.meta[:active]
	}
	m.firstNonEvicted -= m.head
	if m.firstNonEvicted < 0 {
		m.firstNonEvicted = 0
	}
	m.head = 0
	m.idIndex = make(map[string]int, active)
	for i := 0; i < active; i++ {
		m.idIndex[m.entries[i].ID] = i
	}
}

func (m *auditHistoryManager) internBlobWithHashLocked(s, preHash string) (string, string) {
	if s == "" {
		return "", ""
	}
	hash := preHash
	if hash == "" {
		hash = sha256Hex(s)
	}
	if ref, ok := m.blobs[hash]; ok && ref.text == s {
		ref.refs++
		return ref.text, hash
	}
	// Collision-safe fallback: create distinct key if mismatched content ever shares SHA-256.
	if _, exists := m.blobs[hash]; exists {
		return s, ""
	}
	m.blobs[hash] = &auditBlobRef{text: s, refs: 1}
	m.uniqueBytes += int64(len(s))
	return s, hash
}

func (m *auditHistoryManager) internBlobLocked(s string) (string, string) {
	return m.internBlobWithHashLocked(s, "")
}

func (m *auditHistoryManager) releaseBlobLocked(hash string) {
	if hash == "" {
		return
	}
	ref, ok := m.blobs[hash]
	if !ok {
		return
	}
	ref.refs--
	if ref.refs <= 0 {
		delete(m.blobs, hash)
		m.uniqueBytes -= int64(len(ref.text))
		if m.uniqueBytes < 0 {
			m.uniqueBytes = 0
		}
	}
}

func (m *auditHistoryManager) releaseEntryBlobsLocked(entry AuditHistoryEntry) {
	m.releaseBlobLocked(entry.origHash)
	m.releaseBlobLocked(entry.compHash)
}

func (m *auditHistoryManager) hasExclusiveLargeBodyLocked(entry AuditHistoryEntry) bool {
	if entry.origHash != "" && len(entry.Original) > auditHistoryEvictedPreviewBytes {
		if ref := m.blobs[entry.origHash]; ref != nil {
			needed := 1
			if entry.compHash == entry.origHash {
				needed = 2
			}
			if ref.refs <= needed {
				return true
			}
		}
	}
	if entry.compHash != "" && entry.compHash != entry.origHash && len(entry.Compiled) > auditHistoryEvictedPreviewBytes {
		if ref := m.blobs[entry.compHash]; ref != nil && ref.refs <= 1 {
			return true
		}
	}
	return false
}

func (m *auditHistoryManager) evictEntryBodyLocked(entry *AuditHistoryEntry) {
	oldBytes := int64(len(entry.Original) + len(entry.Compiled))
	wasEvicted := entry.BodyEvicted
	origPreview := truncateProxyLogPreview(entry.Original, auditHistoryEvictedPreviewBytes, auditHistoryEvictedNotice)
	compPreview := origPreview
	if entry.Compiled != entry.Original {
		compPreview = truncateProxyLogPreview(entry.Compiled, auditHistoryEvictedPreviewBytes, auditHistoryEvictedNotice)
	}
	m.releaseEntryBlobsLocked(*entry)
	entry.Original, entry.origHash = m.internBlobLocked(origPreview)
	if compPreview == origPreview {
		entry.Compiled = entry.Original
		entry.compHash = ""
		if entry.origHash != "" {
			if ref := m.blobs[entry.origHash]; ref != nil {
				ref.refs++
				entry.compHash = entry.origHash
			}
		}
	} else {
		entry.Compiled, entry.compHash = m.internBlobLocked(compPreview)
	}
	entry.BodyEvicted = true
	m.logicalBytes += int64(len(entry.Original)+len(entry.Compiled)) - oldBytes
	if m.logicalBytes < 0 {
		m.logicalBytes = 0
	}
	if !wasEvicted {
		m.evictedCount++
	}
	m.evictedTotal++
}

func (m *auditHistoryManager) needsPruneLocked(now time.Time) bool {
	if m.head >= len(m.entries) {
		return m.head > 0
	}
	maxEntries := auditHistoryMaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultAuditHistoryMaxEntries
	}
	if len(m.entries)-m.head > maxEntries {
		return true
	}
	if limit := auditHistoryMaxBytes; limit > 0 && m.uniqueBytes > limit {
		return true
	}
	retentionDays := auditHistoryRetentionDays
	if retentionDays <= 0 {
		retentionDays = defaultAuditHistoryRetentionDays
	}
	cutoffUnix := now.Add(-time.Duration(retentionDays) * 24 * time.Hour).Unix()
	if m.minUnixTS > 0 && m.minUnixTS < cutoffUnix {
		return true
	}
	return false
}

func (m *auditHistoryManager) pruneAndBoundLocked(now time.Time) {
	retentionDays := auditHistoryRetentionDays
	if retentionDays <= 0 {
		retentionDays = defaultAuditHistoryRetentionDays
	}
	cutoffUnix := now.Add(-time.Duration(retentionDays) * 24 * time.Hour).Unix()

	if m.minUnixTS > 0 && m.minUnixTS < cutoffUnix {
		for m.head < len(m.entries) && m.entries[m.head].UnixTS > 0 && m.entries[m.head].UnixTS < cutoffUnix {
			oldest := m.entries[m.head]
			m.subtractEntryStorageLocked(&oldest)
			m.releaseEntryBlobsLocked(oldest)
			delete(m.idIndex, oldest.ID)
			m.entries[m.head] = AuditHistoryEntry{}
			m.head++
			m.markDirtyLocked()
		}
		if m.head >= len(m.entries) {
			m.minUnixTS = 0
			m.outOfOrderTS = false
		} else if !m.outOfOrderTS {
			m.minUnixTS = m.entries[m.head].UnixTS
		} else {
			kept := m.entries[:0]
			var keptMeta []auditEntryMeta
			if len(m.meta) >= len(m.entries) {
				keptMeta = m.meta[:0]
			}
			m.minUnixTS = 0
			m.outOfOrderTS = false
			var prevTS int64
			for i := m.head; i < len(m.entries); i++ {
				e := m.entries[i]
				if e.UnixTS > 0 && e.UnixTS < cutoffUnix {
					m.subtractEntryStorageLocked(&e)
					m.releaseEntryBlobsLocked(e)
					delete(m.idIndex, e.ID)
					m.markDirtyLocked()
					continue
				}
				if e.UnixTS == 0 {
					m.outOfOrderTS = true
				} else {
					if m.minUnixTS == 0 || e.UnixTS < m.minUnixTS {
						m.minUnixTS = e.UnixTS
					}
					if prevTS > 0 && e.UnixTS < prevTS {
						m.outOfOrderTS = true
					}
					prevTS = e.UnixTS
				}
				kept = append(kept, e)
				if keptMeta != nil {
					keptMeta = append(keptMeta, m.meta[i])
				}
			}
			for i := len(kept); i < len(m.entries); i++ {
				m.entries[i] = AuditHistoryEntry{}
			}
			m.entries = kept
			if keptMeta != nil {
				m.meta = keptMeta
			}
			m.head = 0
			m.firstNonEvicted = 0
			m.idIndex = make(map[string]int, len(kept))
			for i := range kept {
				m.idIndex[kept[i].ID] = i
			}
		}
	}

	maxEntries := auditHistoryMaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultAuditHistoryMaxEntries
	}
	for len(m.entries)-m.head > maxEntries {
		oldest := m.entries[m.head]
		m.subtractEntryStorageLocked(&oldest)
		m.releaseEntryBlobsLocked(oldest)
		delete(m.idIndex, oldest.ID)
		m.entries[m.head] = AuditHistoryEntry{}
		m.head++
		m.markDirtyLocked()
		if m.head < len(m.entries) && !m.outOfOrderTS && m.entries[m.head].UnixTS > 0 {
			m.minUnixTS = m.entries[m.head].UnixTS
		}
	}
	if m.head >= len(m.entries) {
		m.entries = nil
		m.meta = nil
		m.head = 0
		m.firstNonEvicted = 0
		m.logicalBytes = 0
		m.evictedCount = 0
		m.minUnixTS = 0
		m.outOfOrderTS = false
		if len(m.idIndex) > 0 {
			m.idIndex = make(map[string]int)
		}
		return
	}
	if m.head >= 1024 && m.head*2 >= len(m.entries) {
		m.compactLocked()
	}
	if m.firstNonEvicted < m.head {
		m.firstNonEvicted = m.head
	}

	limit := auditHistoryMaxBytes
	if limit <= 0 || m.uniqueBytes <= limit {
		return
	}
	for m.firstNonEvicted < len(m.entries)-1 {
		cur := &m.entries[m.firstNonEvicted]
		if cur.BodyEvicted || (len(cur.Original) <= auditHistoryEvictedPreviewBytes && len(cur.Compiled) <= auditHistoryEvictedPreviewBytes) {
			m.firstNonEvicted++
			continue
		}
		break
	}
	for i := m.firstNonEvicted; i < len(m.entries)-1 && m.uniqueBytes > limit; i++ {
		if m.entries[i].BodyEvicted || !m.hasExclusiveLargeBodyLocked(m.entries[i]) {
			continue
		}
		m.evictEntryBodyLocked(&m.entries[i])
		m.markDirtyLocked()
	}
	for i := m.firstNonEvicted; i < len(m.entries)-1 && m.uniqueBytes > limit; i++ {
		if m.entries[i].BodyEvicted {
			continue
		}
		if len(m.entries[i].Original) <= auditHistoryEvictedPreviewBytes && len(m.entries[i].Compiled) <= auditHistoryEvictedPreviewBytes {
			continue
		}
		m.evictEntryBodyLocked(&m.entries[i])
		m.markDirtyLocked()
	}
}

func (m *auditHistoryManager) insertLocked(entry AuditHistoryEntry, now time.Time) {
	if entry.ID == "" {
		entry.ID = fmt.Sprintf("aud-%d-%d", now.UnixNano(), auditHistorySeq.Add(1))
	}
	if entry.UnixTS <= 0 {
		entry.UnixTS = now.Unix()
	}
	if entry.CreatedAt == "" {
		entry.CreatedAt = now.Format(time.RFC3339)
	}
	if entry.Timestamp == "" {
		entry.Timestamp = now.Format("2006-01-02 15:04:05")
	}

	preSanitizedBody := entry.preSanitizedBody
	preSanitizedReason := entry.preSanitizedReason
	if !preSanitizedBody || !preSanitizedReason {
		sanitizeAuditHistoryEntry(&entry, preSanitizedBody, preSanitizedReason)
	}
	entry.preSanitizedBody = false
	entry.preSanitizedReason = false

	preOrigHash := entry.origHash
	preCompHash := entry.compHash
	if entry.OriginalChars == 0 && entry.Original != "" {
		entry.OriginalChars = utf8.RuneCountInString(entry.Original)
	}
	if entry.CompiledChars == 0 && entry.Compiled != "" {
		entry.CompiledChars = utf8.RuneCountInString(entry.Compiled)
	}

	entry.Original, entry.origHash = m.internBlobWithHashLocked(entry.Original, preOrigHash)
	if entry.Compiled == entry.Original {
		entry.Compiled = entry.Original
		entry.compHash = ""
		if entry.origHash != "" {
			if ref := m.blobs[entry.origHash]; ref != nil {
				ref.refs++
				entry.compHash = entry.origHash
			}
		}
	} else {
		entry.Compiled, entry.compHash = m.internBlobWithHashLocked(entry.Compiled, preCompHash)
	}

	entry.normalizeFilterCodes()

	// Deduplicate by ID in O(1) when updating/re-inserting.
	if oldIdx, exists := m.idIndex[entry.ID]; exists && oldIdx >= m.head && oldIdx < len(m.entries) {
		m.subtractEntryStorageLocked(&m.entries[oldIdx])
		m.releaseEntryBlobsLocked(m.entries[oldIdx])
		m.entries[oldIdx] = entry
		if oldIdx < len(m.meta) {
			m.meta[oldIdx] = makeAuditEntryMeta(&entry)
		}
		m.addEntryStorageLocked(&entry)
		if oldIdx < m.firstNonEvicted {
			m.firstNonEvicted = oldIdx
		}
		if entry.UnixTS > 0 && (m.minUnixTS == 0 || entry.UnixTS < m.minUnixTS) {
			m.minUnixTS = entry.UnixTS
		}
		if oldIdx > m.head && m.entries[oldIdx-1].UnixTS > 0 && entry.UnixTS < m.entries[oldIdx-1].UnixTS {
			m.outOfOrderTS = true
		}
		if oldIdx+1 < len(m.entries) && m.entries[oldIdx+1].UnixTS > 0 && entry.UnixTS > m.entries[oldIdx+1].UnixTS {
			m.outOfOrderTS = true
		}
		m.markDirtyLocked()
		m.pruneAndBoundLocked(now)
		return
	}

	if m.activeCountLocked() > 0 {
		if prevTS := m.entries[len(m.entries)-1].UnixTS; prevTS > 0 && entry.UnixTS < prevTS {
			m.outOfOrderTS = true
		}
	}
	if entry.UnixTS > 0 && (m.minUnixTS == 0 || entry.UnixTS < m.minUnixTS) {
		m.minUnixTS = entry.UnixTS
	}
	idx := len(m.entries)
	m.entries = append(m.entries, entry)
	m.meta = append(m.meta, makeAuditEntryMeta(&entry))
	m.addEntryStorageLocked(&entry)
	m.idIndex[entry.ID] = idx
	m.markDirtyLocked()
	m.pruneAndBoundLocked(now)
}

func sanitizeAuditHistoryEntry(entry *AuditHistoryEntry, bodySanitized, reasonSanitized bool) {
	if !reasonSanitized {
		var redRole, redReason bool
		entry.Role, redRole = sanitizeAuditText(entry.Role)
		entry.Reason, redReason = sanitizeAuditText(entry.Reason)
		if redRole || redReason {
			entry.Redacted = true
		}
	}
	entry.Role = truncateProxyLogText(entry.Role, maxProxyLogRoleBytes)
	entry.Reason = truncateProxyLogText(entry.Reason, maxProxyLogTextBytes)

	if s, changed := redactSecretText(entry.ReasonLabel); changed {
		entry.ReasonLabel = s
		entry.Redacted = true
	}
	if s, changed := redactSecretText(entry.ReasonDetail); changed {
		entry.ReasonDetail = truncateProxyLogText(s, maxProxyLogTextBytes)
		entry.Redacted = true
	} else if len(entry.ReasonDetail) > maxProxyLogTextBytes {
		entry.ReasonDetail = truncateProxyLogText(entry.ReasonDetail, maxProxyLogTextBytes)
	}
	if br, changed := redactBlockReasonsCOW(entry.BlockReasons); changed {
		entry.BlockReasons = br
		entry.Redacted = true
	}
	if wa, changed := redactStringsCOW(entry.WhyAdopted); changed {
		entry.WhyAdopted = wa
		entry.Redacted = true
	}
	if st, changed := redactStagesCOW(entry.Stages); changed {
		entry.Stages = st
		entry.Redacted = true
	}

	if !bodySanitized {
		var redOrig, redComp bool
		origRaw := entry.Original
		entry.Original, redOrig = sanitizeAuditText(origRaw)
		if entry.Compiled == origRaw {
			entry.Compiled = entry.Original
		} else {
			entry.Compiled, redComp = sanitizeAuditText(entry.Compiled)
		}
		if redOrig || redComp {
			entry.Redacted = true
		}
		entry.origHash = ""
		entry.compHash = ""
	} else {
		sameAsOrig := entry.Compiled == entry.Original
		entry.Original = truncateProxyLogText(entry.Original, maxProxyLogTextBytes)
		if sameAsOrig {
			entry.Compiled = entry.Original
		} else {
			entry.Compiled = truncateProxyLogText(entry.Compiled, maxProxyLogTextBytes)
		}
	}
	entry.preSanitizedBody = true
	entry.preSanitizedReason = true
}

func buildProxyAuditHistoryEntry(entry ProxyLog, now time.Time, bodySanitized, reasonSanitized bool) AuditHistoryEntry {
	origTok, compTok := parseRatioTokenPair(entry.Ratio)
	savedTok := 0
	if origTok > compTok && (entry.Decision == "adopted" || entry.Decision == "local_fast" || entry.Decision == "dry_run_would_adopt") {
		savedTok = origTok - compTok
	}
	var domainsCopy []string
	if len(entry.Domains) > 0 {
		domainsCopy = make([]string, len(entry.Domains))
		copy(domainsCopy, entry.Domains)
		domainsCopy = domainsCopy[:len(domainsCopy):len(domainsCopy)]
	}
	var blockReasonsCopy []telemetry.BlockReason
	if len(entry.BlockReasons) > 0 {
		blockReasonsCopy = make([]telemetry.BlockReason, len(entry.BlockReasons))
		copy(blockReasonsCopy, entry.BlockReasons)
		blockReasonsCopy = blockReasonsCopy[:len(blockReasonsCopy):len(blockReasonsCopy)]
	}
	var whyAdoptedCopy []string
	if len(entry.WhyAdopted) > 0 {
		whyAdoptedCopy = make([]string, len(entry.WhyAdopted))
		copy(whyAdoptedCopy, entry.WhyAdopted)
		whyAdoptedCopy = whyAdoptedCopy[:len(whyAdoptedCopy):len(whyAdoptedCopy)]
	}
	var stagesCopy []telemetry.StageTiming
	if len(entry.Stages) > 0 {
		stagesCopy = cloneStagesImmutable(entry.Stages)
	}
	var meteringCopy *telemetry.MeteringDetail
	if entry.Metering != nil {
		m := *entry.Metering
		meteringCopy = &m
	}
	hist := AuditHistoryEntry{
		ID:                          entry.ID,
		CreatedAt:                   now.Format(time.RFC3339),
		UnixTS:                      now.Unix(),
		Timestamp:                   now.Format("2006-01-02 15:04:05"),
		Source:                      "proxy",
		Protocol:                    firstNonEmpty(entry.Protocol, "openai"),
		Role:                        entry.Role,
		Decision:                    entry.Decision,
		Strategy:                    entry.Strategy,
		ValidationMethod:            entry.ValidationMethod,
		UpstreamStatus:              entry.UpstreamStatus,
		ElapsedMs:                   entry.ElapsedMs,
		CacheHit:                    entry.CacheHit,
		Redacted:                    entry.Redacted,
		Dialect:                     entry.Dialect,
		Domains:                     domainsCopy,
		Ratio:                       entry.Ratio,
		Reason:                      entry.Reason,
		OriginalTokens:              origTok,
		CompiledTokens:              compTok,
		SavedTokens:                 savedTok,
		RealPromptTokens:            entry.RealPromptTokens,
		UpstreamCachedTokens:        entry.UpstreamCachedTokens,
		UpstreamCacheCreationTokens: entry.UpstreamCacheCreationTokens,
		EstOrigTokens:               entry.EstOrigTokens,
		RealBillingRatio:            entry.RealBillingRatio,
		MeasurementKind:             entry.MeasurementKind,
		MeasurementEncoding:         entry.MeasurementEncoding,
		OriginalChars:               entry.OriginalChars,
		CompiledChars:               entry.CompiledChars,
		BodyEvicted:                 entry.BodyEvicted,
		RequestID:                   entry.RequestID,
		ClientName:                  entry.ClientName,
		UpstreamModel:               entry.UpstreamModel,
		Mode:                        entry.Mode,
		ReasonCode:                  entry.ReasonCode,
		ReasonLabel:                 entry.ReasonLabel,
		ReasonDetail:                entry.ReasonDetail,
		BlockReasons:                blockReasonsCopy,
		WhyAdopted:                  whyAdoptedCopy,
		Stages:                      stagesCopy,
		Metering:                    meteringCopy,
		Original:                    entry.Original,
		Compiled:                    entry.Compiled,
		origHash:                    entry.origHash,
		compHash:                    entry.compHash,
	}
	sanitizeAuditHistoryEntry(&hist, bodySanitized, reasonSanitized)
	return hist
}

func recordProxyAuditHistory(entry ProxyLog) {
	now := time.Now()
	hist := buildProxyAuditHistoryEntry(entry, now, false, false)
	auditHistory.mu.Lock()
	auditHistory.insertLocked(hist, now)
	auditHistory.mu.Unlock()
}

func recordPreparedProxyAuditHistory(hist AuditHistoryEntry, now time.Time) {
	auditHistory.mu.Lock()
	auditHistory.insertLocked(hist, now)
	auditHistory.mu.Unlock()
}

func applyOutcomeToAuditHistoryEntryLocked(idx int, decision, safeNote string, redNote bool, upstreamStatus int) {
	e := &auditHistory.entries[idx]
	if upstreamStatus > 0 {
		e.UpstreamStatus = upstreamStatus
		auditHistory.markDirtyLocked()
	}
	if decision != "" {
		tmp := ProxyLog{
			Decision: e.Decision,
			Reason:   e.Reason,
		}
		applyOutcomeToProxyLog(&tmp, decision, safeNote, upstreamStatus)
		if tmp.Decision != e.Decision || tmp.Reason != e.Reason {
			e.Decision = tmp.Decision
			e.Reason = tmp.Reason
			e.decisionCode = classifyAuditDecision(e.Decision)
			if redNote {
				e.Redacted = true
			}
			if decision == "upstream_error" || decision == "canceled" || decision == "budget_timeout" {
				e.SavedTokens = 0
			}
			if idx < len(auditHistory.meta) {
				auditHistory.meta[idx].decisionCode = e.decisionCode
				auditHistory.meta[idx].savedTokens = e.SavedTokens
			}
			auditHistory.markDirtyLocked()
		}
	}
}

func updateProxyAuditHistoryOutcome(logIDs []string, decision, note string, upstreamStatus int) {
	if len(logIDs) == 0 || (decision == "" && upstreamStatus <= 0) {
		return
	}
	safeNote, redNote := sanitizeAuditText(note)

	auditHistory.mu.Lock()
	defer auditHistory.mu.Unlock()
	if len(logIDs) == 1 {
		if idx, ok := auditHistory.idIndex[logIDs[0]]; ok && idx >= auditHistory.head && idx < len(auditHistory.entries) {
			applyOutcomeToAuditHistoryEntryLocked(idx, decision, safeNote, redNote, upstreamStatus)
		}
		return
	}
	seen := make(map[string]struct{}, len(logIDs))
	for _, id := range logIDs {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if idx, ok := auditHistory.idIndex[id]; ok && idx >= auditHistory.head && idx < len(auditHistory.entries) {
			applyOutcomeToAuditHistoryEntryLocked(idx, decision, safeNote, redNote, upstreamStatus)
		}
	}
}

func applyUsageToAuditHistoryEntryLocked(e *AuditHistoryEntry, estOrigTotal int, usage proxyUpstreamUsage, usageTag string) {
	e.RealPromptTokens = usage.PromptTokens
	e.UpstreamCachedTokens = usage.CachedTokens
	e.UpstreamCacheCreationTokens = usage.CacheCreationTokens
	e.EstOrigTokens = estOrigTotal
	e.RealBillingRatio = usageTag
	auditHistory.markDirtyLocked()
}

func updateProxyAuditHistoryUsage(logIDs []string, estOrigTotal, estCompTotal int, usage proxyUpstreamUsage) {
	if usage.PromptTokens <= 0 || len(logIDs) == 0 {
		return
	}
	usageTag := fmt.Sprintf("上游实际输入 %d tok（整次请求）；文本估算 %d→%d tok", usage.PromptTokens, estOrigTotal, estCompTotal)
	if usage.CachedTokens > 0 {
		usageTag += fmt.Sprintf(" (缓存命中 %d tok)", usage.CachedTokens)
	}
	auditHistory.mu.Lock()
	defer auditHistory.mu.Unlock()
	if len(logIDs) == 1 {
		if idx, ok := auditHistory.idIndex[logIDs[0]]; ok && idx >= auditHistory.head && idx < len(auditHistory.entries) {
			applyUsageToAuditHistoryEntryLocked(&auditHistory.entries[idx], estOrigTotal, usage, usageTag)
		}
		return
	}
	seen := make(map[string]struct{}, len(logIDs))
	for _, id := range logIDs {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if idx, ok := auditHistory.idIndex[id]; ok && idx >= auditHistory.head && idx < len(auditHistory.entries) {
			applyUsageToAuditHistoryEntryLocked(&auditHistory.entries[idx], estOrigTotal, usage, usageTag)
		}
	}
}

func recordCompileAuditHistory(req CompileReq, res CompileResp, compileErr error) {
	if strings.TrimSpace(req.Text) == "" {
		return
	}
	now := time.Now()
	origTok := res.Stats.OriginalTokens
	compTok := res.Stats.CompiledTokens
	candidateSavedTok := 0
	if origTok > compTok && compTok > 0 {
		candidateSavedTok = origTok - compTok
	}

	decision := "kept_original"
	reason := strings.TrimSpace(res.Reason)
	switch {
	case compileErr != nil:
		decision = "failed"
		if reason == "" {
			reason = compileErr.Error()
		}
	case res.Validation.Status == "failed" || res.Validation.Status == "error":
		decision = "failed"
		if reason == "" && len(res.Validation.Issues) > 0 {
			reason = strings.Join(res.Validation.Issues, "；")
		}
	case res.Strategy == "local_fast" && candidateSavedTok > 0:
		decision = "local_fast"
		if reason == "" {
			reason = "编译台本地无损压缩（<1ms）"
		}
	case candidateSavedTok > 0 && res.Compiled != req.Text && strings.TrimSpace(res.Compiled) != "":
		decision = "adopted"
		if reason == "" {
			reason = "编译与校验通过，已采用候选"
		}
	default:
		if reason == "" {
			reason = "原文未缩短或已保留原文"
		}
	}

	savedTok := 0
	ratio := res.Stats.CompressionRatio
	switch decision {
	case "adopted", "local_fast":
		savedTok = candidateSavedTok
	case "failed":
		savedTok = 0
		if origTok > 0 && compTok > 0 {
			ratio = fmt.Sprintf("未采纳候选 %d→%d tok", origTok, compTok)
		} else {
			ratio = ""
		}
	default:
		savedTok = 0
	}

	compiledText := res.Compiled
	if strings.TrimSpace(compiledText) == "" {
		compiledText = req.Text
	}
	var domainsCopy []string
	if len(req.Domains) > 0 {
		domainsCopy = make([]string, len(req.Domains))
		copy(domainsCopy, req.Domains)
		domainsCopy = domainsCopy[:len(domainsCopy):len(domainsCopy)]
	}
	hist := AuditHistoryEntry{
		ID:                  fmt.Sprintf("cmp-%d-%d", now.UnixNano(), auditHistorySeq.Add(1)),
		CreatedAt:           now.Format(time.RFC3339),
		UnixTS:              now.Unix(),
		Timestamp:           now.Format("2006-01-02 15:04:05"),
		Source:              "compile",
		Protocol:            "compiler",
		Role:                "compile",
		Decision:            decision,
		Strategy:            res.Strategy,
		ValidationMethod:    res.Validation.Method,
		ElapsedMs:           res.ElapsedMs,
		CacheHit:            res.CacheHit,
		Dialect:             firstNonEmpty(res.Dialect, req.Mode),
		Domains:             domainsCopy,
		Ratio:               ratio,
		Reason:              reason,
		OriginalTokens:      origTok,
		CompiledTokens:      compTok,
		SavedTokens:         savedTok,
		MeasurementKind:     res.Stats.MeasurementKind,
		MeasurementEncoding: res.Stats.MeasurementEncoding,
		OriginalChars:       res.Stats.OriginalChars,
		CompiledChars:       res.Stats.CompiledChars,
		Original:            req.Text,
		Compiled:            compiledText,
	}
	auditHistory.mu.Lock()
	auditHistory.insertLocked(hist, now)
	auditHistory.mu.Unlock()
}

// cloneInspectorPayloadImmutable clones slice and pointer fields of an inspector update
// ONCE with capacity clamped to length so sibling block rows of the same request can safely
// share immutable read-only slices without O(B^2) per-row deep copies.
func cloneInspectorPayloadImmutable(upd inspectorUpdatePayload) inspectorUpdatePayload {
	return cloneInspectorPayloadOnce(upd)
}

func applySharedInspectorToAuditHistoryEntry(e *AuditHistoryEntry, upd inspectorUpdatePayload) {
	if e == nil {
		return
	}
	if !upd.sanitized || !upd.cloned {
		upd = sanitizeInspectorUpdatePayload(upd)
	}
	if upd.RequestID != "" {
		e.RequestID = upd.RequestID
	}
	if upd.ClientName != "" {
		e.ClientName = upd.ClientName
	}
	if upd.UpstreamModel != "" {
		e.UpstreamModel = upd.UpstreamModel
	}
	if upd.Mode != "" {
		e.Mode = upd.Mode
	}
	if upd.ReasonCode != "" && (e.ReasonCode == "" || e.ReasonCode == telemetry.ReasonPassthroughPolicy || upd.ReasonCode == telemetry.ReasonUpstreamError) {
		e.ReasonCode = upd.ReasonCode
		e.ReasonLabel = upd.ReasonLabel
		if upd.ReasonDetail != "" {
			e.ReasonDetail = upd.ReasonDetail
		}
	}
	if len(upd.BlockReasons) > 0 {
		e.BlockReasons = upd.BlockReasons
	}
	if len(upd.WhyAdopted) > 0 {
		e.WhyAdopted = upd.WhyAdopted
	}
	if len(upd.Stages) > 0 {
		e.Stages = upd.Stages
	}
	if upd.Metering != nil {
		e.Metering = upd.Metering
	}
	if upd.redacted {
		e.Redacted = true
	}
}

func applyInspectorToAuditHistoryEntry(e *AuditHistoryEntry, upd inspectorUpdatePayload) {
	if e == nil {
		return
	}
	applySharedInspectorToAuditHistoryEntry(e, sanitizeInspectorUpdatePayload(upd))
}

func updateProxyAuditHistoryInspector(logIDs []string, upd inspectorUpdatePayload) {
	if len(logIDs) == 0 {
		return
	}
	var shared inspectorUpdatePayload
	prepared := false
	auditHistory.mu.Lock()
	defer auditHistory.mu.Unlock()
	for _, id := range logIDs {
		if idx, ok := auditHistory.idIndex[id]; ok && idx >= auditHistory.head && idx < len(auditHistory.entries) {
			if !prepared {
				shared = sanitizeInspectorUpdatePayload(upd)
				prepared = true
			}
			applySharedInspectorToAuditHistoryEntry(&auditHistory.entries[idx], shared)
			auditHistory.markDirtyLocked()
		}
	}
}

const (
	auditDecFilterAll uint8 = iota
	auditDecFilterAdopted
	auditDecFilterLocalFast
	auditDecFilterDryRun
	auditDecFilterKeptOriginal
	auditDecFilterUpstreamError
	auditDecFilterFailed
	auditDecFilterExact
)

type auditHistoryQueryFilter struct {
	source         string
	sourceCode     uint8
	checkSource    bool
	decision       string
	decisionMode   uint8
	decisionMask   uint16
	protoLower     string
	protoTrimLower string
	protoKind      protocol.Kind
	protoCode      uint8
	checkProto     bool
	minUnix        int64
	checkRange     bool
	queryLower     string
	queryASCII     bool
}

func newAuditHistoryQueryFilter(source, decision, protocolFilter, rangeKey, queryLower string, nowUnix int64) auditHistoryQueryFilter {
	f := auditHistoryQueryFilter{
		source:     source,
		decision:   decision,
		queryLower: queryLower,
	}
	if source != "" && source != "all" {
		f.checkSource = true
		f.sourceCode = classifyAuditSource(source)
	}
	if protocolFilter == "compile" {
		protocolFilter = "compiler"
	}
	if protocolFilter != "" && protocolFilter != "all" {
		f.checkProto = true
		f.protoLower = protocolFilter
		f.protoTrimLower = trimSpaceASCIIFast(protocolFilter)
		f.protoKind = protocol.NormalizeKind(protocolFilter)
		f.protoCode = classifyAuditProtocol(protocolFilter)
	}
	switch decision {
	case "", "all":
		f.decisionMode = auditDecFilterAll
	case "adopted":
		f.decisionMode = auditDecFilterAdopted
		f.decisionMask = 1 << auditDecisionAdopted
	case "local_fast":
		f.decisionMode = auditDecFilterLocalFast
		f.decisionMask = 1 << auditDecisionLocalFast
	case "dry_run":
		f.decisionMode = auditDecFilterDryRun
		f.decisionMask = (1 << auditDecisionDryRunWouldAdopt) | (1 << auditDecisionDryRun)
	case "kept_original":
		f.decisionMode = auditDecFilterKeptOriginal
		f.decisionMask = (1 << auditDecisionKeptOriginal) | (1 << auditDecisionBudgetTimeout) | (1 << auditDecisionBypass) | (1 << auditDecisionOversize)
	case "upstream_error", "error":
		f.decisionMode = auditDecFilterUpstreamError
		f.decisionMask = (1 << auditDecisionUpstreamError) | (1 << auditDecisionCanceled)
	case "failed":
		f.decisionMode = auditDecFilterFailed
		f.decisionMask = 1 << auditDecisionFailed
	default:
		f.decisionMode = auditDecFilterExact
		if dc := classifyAuditDecision(decision); dc != auditDecisionOther {
			f.decisionMask = 1 << dc
		}
	}
	switch rangeKey {
	case "1h":
		f.checkRange = true
		f.minUnix = nowUnix - 3600
	case "24h":
		f.checkRange = true
		f.minUnix = nowUnix - 24*3600
	case "7d":
		f.checkRange = true
		f.minUnix = nowUnix - 7*24*3600
	case "30d":
		f.checkRange = true
		f.minUnix = nowUnix - 30*24*3600
	}
	if queryLower != "" {
		f.queryASCII = isASCII(queryLower)
	}
	return f
}

func (f *auditHistoryQueryFilter) canUseMetaOnly() bool {
	if f.queryLower != "" {
		return false
	}
	if f.checkSource && f.sourceCode == auditSourceOther {
		return false
	}
	if f.checkProto && f.protoCode == auditProtoOther {
		return false
	}
	if f.decisionMode == auditDecFilterExact && f.decisionMask == 0 {
		return false
	}
	return true
}

func (f *auditHistoryQueryFilter) matchesMeta(m *auditEntryMeta) bool {
	if f.checkSource && m.sourceCode != f.sourceCode {
		return false
	}
	if f.checkProto && m.protoCode != f.protoCode {
		return false
	}
	if f.decisionMask != 0 && (f.decisionMask&(1<<m.decisionCode)) == 0 {
		return false
	}
	if f.checkRange && m.unixTS > 0 && m.unixTS < f.minUnix {
		return false
	}
	return true
}

func trimSpaceASCIIFast(s string) string {
	n := len(s)
	if n == 0 {
		return s
	}
	if s[0] > ' ' && s[0] < utf8.RuneSelf && s[n-1] > ' ' && s[n-1] < utf8.RuneSelf {
		return s
	}
	return strings.TrimSpace(s)
}

func matchesAuditProtocolFilter(itemProto, filterLower string, filterKind protocol.Kind) bool {
	trimmed := trimSpaceASCIIFast(itemProto)
	if trimmed == filterLower || trimmed == string(filterKind) {
		return true
	}
	switch trimmed {
	case "openai", "responses", "anthropic", "gemini", "compiler":
		return false
	}
	switch filterKind {
	case protocol.KindOpenAI:
		return strings.EqualFold(trimmed, "openai") ||
			strings.EqualFold(trimmed, "openai-chat") ||
			strings.EqualFold(trimmed, "openai_chat") ||
			strings.EqualFold(trimmed, "chat")
	case protocol.KindResponses:
		return strings.EqualFold(trimmed, "responses") ||
			strings.EqualFold(trimmed, "openai-responses") ||
			strings.EqualFold(trimmed, "openai_responses")
	case protocol.KindAnthropic:
		return strings.EqualFold(trimmed, "anthropic") ||
			strings.EqualFold(trimmed, "claude")
	case protocol.KindGemini:
		return strings.EqualFold(trimmed, "gemini") ||
			strings.EqualFold(trimmed, "google") ||
			strings.EqualFold(trimmed, "google-gemini")
	default:
		return strings.EqualFold(trimmed, filterLower)
	}
}

func (f *auditHistoryQueryFilter) matches(item *AuditHistoryEntry) bool {
	if f.checkSource {
		sc := item.sourceCode
		if sc == auditSourceUnset {
			sc = classifyAuditSource(item.Source)
		}
		if sc != f.sourceCode || (sc == auditSourceOther && item.Source != f.source) {
			return false
		}
	}
	if f.checkProto {
		pc := item.protoCode
		if pc == auditProtoUnset {
			pc = classifyAuditProtocol(item.Protocol)
		}
		if pc != f.protoCode {
			return false
		}
		if pc == auditProtoOther && !strings.EqualFold(trimSpaceASCIIFast(item.Protocol), f.protoTrimLower) {
			return false
		}
	}
	if f.decisionMask != 0 {
		dc := item.decisionCode
		if dc == auditDecisionUnset {
			dc = classifyAuditDecision(item.Decision)
		}
		if (f.decisionMask & (1 << dc)) == 0 {
			return false
		}
	} else if f.decisionMode == auditDecFilterExact && item.Decision != f.decision {
		return false
	}
	if f.checkRange && item.UnixTS > 0 && item.UnixTS < f.minUnix {
		return false
	}
	if f.queryLower != "" {
		compDifferent := item.Compiled != item.Original
		if !containsASCIIFold(item.Role, f.queryLower) &&
			!containsASCIIFold(item.Decision, f.queryLower) &&
			!containsASCIIFold(item.Reason, f.queryLower) &&
			!containsASCIIFold(item.Protocol, f.queryLower) &&
			!containsASCIIFold(item.Strategy, f.queryLower) &&
			!containsASCIIFold(item.Dialect, f.queryLower) &&
			!containsASCIIFold(item.ClientName, f.queryLower) &&
			!containsASCIIFold(item.UpstreamModel, f.queryLower) &&
			!containsASCIIFold(item.Original, f.queryLower) &&
			!(compDifferent && containsASCIIFold(item.Compiled, f.queryLower)) {
			if f.queryASCII ||
				(!strings.Contains(strings.ToLower(item.Role), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.Decision), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.Reason), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.Protocol), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.Strategy), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.Dialect), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.ClientName), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.UpstreamModel), f.queryLower) &&
					!strings.Contains(strings.ToLower(item.Original), f.queryLower) &&
					!(compDifferent && strings.Contains(strings.ToLower(item.Compiled), f.queryLower))) {
				return false
			}
		}
	}
	return true
}

func matchesAuditHistoryFilter(item *AuditHistoryEntry, source, decision, protocolFilter, rangeKey, queryLower string, nowUnix int64) bool {
	f := newAuditHistoryQueryFilter(source, decision, protocolFilter, rangeKey, queryLower, nowUnix)
	return f.matches(item)
}

func summarizeAuditHistoryEntry(item AuditHistoryEntry) AuditHistoryEntry {
	if item.OriginalChars == 0 && item.Original != "" {
		item.OriginalChars = utf8.RuneCountInString(item.Original)
	}
	if item.CompiledChars == 0 && item.Compiled != "" {
		item.CompiledChars = utf8.RuneCountInString(item.Compiled)
	}
	if len(item.Original) > auditHistorySummaryInlineMaxBytes || len(item.Compiled) > auditHistorySummaryInlineMaxBytes {
		item.Original = ""
		item.Compiled = ""
		item.TextOmitted = true
	}
	return item
}

func (m *auditHistoryManager) buildStorageSnapshotLocked(active int, logicalBytes, evictedCount int64) map[string]any {
	uniqueBytes := m.uniqueBytes
	if active == 0 {
		uniqueBytes = 0
	}
	dedupSaved := logicalBytes - uniqueBytes
	if dedupSaved < 0 {
		dedupSaved = 0
	}
	return map[string]any{
		"entries":           active,
		"max_entries":       auditHistoryMaxEntries,
		"retention_days":    auditHistoryRetentionDays,
		"unique_bytes":      uniqueBytes,
		"logical_bytes":     logicalBytes,
		"dedup_saved_bytes": dedupSaved,
		"max_bytes":         auditHistoryMaxBytes,
		"evicted_bodies":    evictedCount,
		"file_path":         auditHistoryFilePathCached(),
	}
}

func (m *auditHistoryManager) storageSnapshotLocked() map[string]any {
	var logicalBytes int64
	var evictedCount int64
	active := m.activeCountLocked()
	for i := m.head; i < len(m.entries); i++ {
		logicalBytes += int64(len(m.entries[i].Original) + len(m.entries[i].Compiled))
		if m.entries[i].BodyEvicted {
			evictedCount++
		}
	}
	return m.buildStorageSnapshotLocked(active, logicalBytes, evictedCount)
}

func queryAuditHistory(source, decision, protocol, rangeKey, query string, page, pageSize int, summary bool) ([]AuditHistoryEntry, map[string]any, map[string]any, map[string]any) {
	maxPageSize := 100
	if !summary {
		maxPageSize = auditHistoryMaxEntries
		if maxPageSize < 100 {
			maxPageSize = 100
		}
	}
	pageSize = clampInt(pageSize, 1, maxPageSize)
	queryLower := strings.ToLower(strings.TrimSpace(query))
	source = strings.ToLower(strings.TrimSpace(source))
	decision = strings.ToLower(strings.TrimSpace(decision))
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	rangeKey = strings.ToLower(strings.TrimSpace(rangeKey))
	nowUnix := time.Now().Unix()
	filter := newAuditHistoryQueryFilter(source, decision, protocol, rangeKey, queryLower, nowUnix)

	auditHistory.mu.RLock()
	defer auditHistory.mu.RUnlock()

	totalEntries := auditHistory.activeCountLocked()
	reqPage := page
	if reqPage < 1 {
		reqPage = 1
	}
	wantStart := totalEntries
	wantEnd := totalEntries
	if reqPage-1 <= totalEntries/pageSize {
		wantStart = (reqPage - 1) * pageSize
		wantEnd = wantStart + pageSize
	}

	var stackIdx [64]int
	var pageIdx []int
	if pageSize <= len(stackIdx) {
		pageIdx = stackIdx[:0]
	} else {
		pageIdx = make([]int, 0, min(pageSize, totalEntries))
	}

	var (
		filteredTotal  int
		proxyCount     int
		compileCount   int
		adoptedCount   int
		localFastCount int
		dryRunCount    int
		errorCount     int
		failedCount    int
		savedTokTotal  int64
		origTokTotal   int64
	)
	entries := auditHistory.entries
	meta := auditHistory.meta
	head := auditHistory.head
	logicalBytes := auditHistory.logicalBytes
	evictedCount := auditHistory.evictedCount
	useMetaOnly := len(meta) == len(entries) && filter.canUseMetaOnly()
	if useMetaOnly {
		checkSource := filter.checkSource
		wantSource := filter.sourceCode
		checkProto := filter.checkProto
		wantProto := filter.protoCode
		decMask := filter.decisionMask
		checkRange := filter.checkRange
		minUnix := filter.minUnix
		for i := len(meta) - 1; i >= head; i-- {
			m := &meta[i]
			if checkSource && m.sourceCode != wantSource {
				continue
			}
			if checkProto && m.protoCode != wantProto {
				continue
			}
			if decMask != 0 && (decMask&(1<<m.decisionCode)) == 0 {
				continue
			}
			if checkRange && m.unixTS > 0 && m.unixTS < minUnix {
				continue
			}
			if filteredTotal >= wantStart && filteredTotal < wantEnd {
				pageIdx = append(pageIdx, i)
			}
			filteredTotal++
			if m.sourceCode == auditSourceCompile {
				compileCount++
			} else {
				proxyCount++
			}
			switch m.decisionCode {
			case auditDecisionAdopted:
				adoptedCount++
				if m.savedTokens > 0 {
					savedTokTotal += int64(m.savedTokens)
					origTokTotal += int64(m.originalTokens)
				}
			case auditDecisionLocalFast:
				localFastCount++
				if m.savedTokens > 0 {
					savedTokTotal += int64(m.savedTokens)
					origTokTotal += int64(m.originalTokens)
				}
			case auditDecisionDryRunWouldAdopt:
				dryRunCount++
			case auditDecisionUpstreamError, auditDecisionCanceled:
				errorCount++
			case auditDecisionFailed:
				failedCount++
			}
		}
	} else {
		for i := len(entries) - 1; i >= head; i-- {
			item := &entries[i]
			if !filter.matches(item) {
				continue
			}
			if filteredTotal >= wantStart && filteredTotal < wantEnd {
				pageIdx = append(pageIdx, i)
			}
			filteredTotal++
			if item.sourceCode == auditSourceCompile {
				compileCount++
			} else {
				proxyCount++
			}
			switch item.decisionCode {
			case auditDecisionAdopted:
				adoptedCount++
				if item.SavedTokens > 0 {
					savedTokTotal += int64(item.SavedTokens)
					origTokTotal += int64(item.OriginalTokens)
				}
			case auditDecisionLocalFast:
				localFastCount++
				if item.SavedTokens > 0 {
					savedTokTotal += int64(item.SavedTokens)
					origTokTotal += int64(item.OriginalTokens)
				}
			case auditDecisionDryRunWouldAdopt:
				dryRunCount++
			case auditDecisionUpstreamError, auditDecisionCanceled:
				errorCount++
			case auditDecisionFailed:
				failedCount++
			}
		}
	}

	totalPages := (filteredTotal + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	page = clampInt(page, 1, totalPages)
	start := (page - 1) * pageSize
	if start > filteredTotal {
		start = filteredTotal
	}
	end := start + pageSize
	if end > filteredTotal {
		end = filteredTotal
	}

	// If requested page exceeded totalPages, clamped page is always the last page:
	// collect only the oldest (end-start) matching entries from head without allocating all matches.
	if end > start && start != wantStart {
		need := end - start
		pageIdx = pageIdx[:0]
		if useMetaOnly {
			for i := head; i < len(meta) && len(pageIdx) < need; i++ {
				if filter.matchesMeta(&meta[i]) {
					pageIdx = append(pageIdx, i)
				}
			}
		} else {
			for i := head; i < len(entries) && len(pageIdx) < need; i++ {
				if filter.matches(&entries[i]) {
					pageIdx = append(pageIdx, i)
				}
			}
		}
		for l, r := 0, len(pageIdx)-1; l < r; l, r = l+1, r-1 {
			pageIdx[l], pageIdx[r] = pageIdx[r], pageIdx[l]
		}
	}

	out := make([]AuditHistoryEntry, 0, len(pageIdx))
	for _, idx := range pageIdx {
		item := entries[idx]
		if summary {
			item = summarizeAuditHistoryEntry(item)
		}
		out = append(out, item)
	}

	pagination := map[string]any{
		"page":           page,
		"page_size":      pageSize,
		"total_entries":  totalEntries,
		"filtered_total": filteredTotal,
		"total_pages":    totalPages,
	}
	summaryStats := map[string]any{
		"total":          filteredTotal,
		"proxy_count":    proxyCount,
		"compile_count":  compileCount,
		"adopted_count":  adoptedCount,
		"local_count":    localFastCount,
		"dry_run_count":  dryRunCount,
		"error_count":    errorCount,
		"failed_count":   failedCount,
		"saved_tokens":   savedTokTotal,
		"orig_tokens":    origTokTotal,
		"retention_days": auditHistoryRetentionDays,
	}
	return out, pagination, summaryStats, auditHistory.buildStorageSnapshotLocked(totalEntries, logicalBytes, evictedCount)
}

func findAuditHistoryByID(id string) (AuditHistoryEntry, bool) {
	auditHistory.mu.RLock()
	defer auditHistory.mu.RUnlock()
	if idx, ok := auditHistory.idIndex[id]; ok && idx >= auditHistory.head && idx < len(auditHistory.entries) {
		return auditHistory.entries[idx], true
	}
	return AuditHistoryEntry{}, false
}

func clearAuditHistoryWithResult() ClearPersistenceResult {
	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.markDirtyLocked()
	auditHistory.mu.Unlock()

	mode, writable, _, _, _, _ := currentPersistenceOwnership()
	if !writable {
		return ClearPersistenceResult{
			MemoryCleared:        true,
			PersistenceCommitted: false,
			RetryPending:         false,
			PersistenceMode:      mode,
		}
	}
	if !auditHistoryPersistEnabled.Load() {
		return ClearPersistenceResult{
			MemoryCleared:        true,
			PersistenceCommitted: false,
			RetryPending:         false,
			PersistenceMode:      mode,
		}
	}
	_, err := saveAuditHistoryErr()
	if err != nil {
		return ClearPersistenceResult{
			MemoryCleared:        true,
			PersistenceCommitted: false,
			RetryPending:         true,
			PersistenceMode:      mode,
			Error:                sanitizeCircuitError(err.Error()),
		}
	}
	return ClearPersistenceResult{
		MemoryCleared:        true,
		PersistenceCommitted: true,
		RetryPending:         false,
		PersistenceMode:      mode,
	}
}

func clearAuditHistory() {
	_ = clearAuditHistoryWithResult()
}

func isLowerHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isCleanStandardAuditRole(role string) bool {
	switch role {
	case "system", "user", "assistant", "tool", "developer", "compile", "":
		return true
	default:
		return false
	}
}

type auditBlobSnapshot struct {
	hash string
	text string
}

func toPersistedAuditEntry(e *AuditHistoryEntry) persistedAuditEntry {
	return persistedAuditEntry{
		ID:                          e.ID,
		CreatedAt:                   e.CreatedAt,
		UnixTS:                      e.UnixTS,
		Timestamp:                   e.Timestamp,
		Source:                      e.Source,
		Protocol:                    e.Protocol,
		Role:                        e.Role,
		Decision:                    e.Decision,
		Strategy:                    e.Strategy,
		ValidationMethod:            e.ValidationMethod,
		UpstreamStatus:              e.UpstreamStatus,
		ElapsedMs:                   e.ElapsedMs,
		CacheHit:                    e.CacheHit,
		Redacted:                    e.Redacted,
		Dialect:                     e.Dialect,
		Domains:                     e.Domains,
		Ratio:                       e.Ratio,
		Reason:                      e.Reason,
		OriginalTokens:              e.OriginalTokens,
		CompiledTokens:              e.CompiledTokens,
		SavedTokens:                 e.SavedTokens,
		RealPromptTokens:            e.RealPromptTokens,
		UpstreamCachedTokens:        e.UpstreamCachedTokens,
		UpstreamCacheCreationTokens: e.UpstreamCacheCreationTokens,
		EstOrigTokens:               e.EstOrigTokens,
		RealBillingRatio:            e.RealBillingRatio,
		MeasurementKind:             e.MeasurementKind,
		MeasurementEncoding:         e.MeasurementEncoding,
		OriginalChars:               e.OriginalChars,
		CompiledChars:               e.CompiledChars,
		BodyEvicted:                 e.BodyEvicted,
		RequestID:                   e.RequestID,
		ClientName:                  e.ClientName,
		UpstreamModel:               e.UpstreamModel,
		Mode:                        e.Mode,
		ReasonCode:                  e.ReasonCode,
		ReasonLabel:                 e.ReasonLabel,
		ReasonDetail:                e.ReasonDetail,
		BlockReasons:                e.BlockReasons,
		WhyAdopted:                  e.WhyAdopted,
		Stages:                      e.Stages,
		Metering:                    e.Metering,
		OrigHash:                    e.origHash,
		CompHash:                    e.compHash,
	}
}

func writePersistedAuditHistoryStream(bw *bufio.Writer, blobs []auditBlobSnapshot, rawEntries []AuditHistoryEntry) error {
	var scratch bytes.Buffer
	scratch.Grow(128 * 1024)
	enc := json.NewEncoder(&scratch)

	if _, err := bw.WriteString(`{"schema_version":"` + auditHistorySchemaVersion + `","blobs":{`); err != nil {
		return err
	}
	if len(blobs) > 0 {
		sort.Slice(blobs, func(i, j int) bool { return blobs[i].hash < blobs[j].hash })
		for i := range blobs {
			if i > 0 {
				if err := bw.WriteByte(','); err != nil {
					return err
				}
			}
			scratch.Reset()
			if err := enc.Encode(blobs[i].hash); err != nil {
				return err
			}
			b := scratch.Bytes()
			if len(b) > 0 && b[len(b)-1] == '\n' {
				b = b[:len(b)-1]
			}
			if _, err := bw.Write(b); err != nil {
				return err
			}
			if err := bw.WriteByte(':'); err != nil {
				return err
			}
			scratch.Reset()
			if err := enc.Encode(blobs[i].text); err != nil {
				return err
			}
			b = scratch.Bytes()
			if len(b) > 0 && b[len(b)-1] == '\n' {
				b = b[:len(b)-1]
			}
			if _, err := bw.Write(b); err != nil {
				return err
			}
		}
	}
	if _, err := bw.WriteString(`},"entries":[`); err != nil {
		return err
	}
	const chunkSize = 64
	var chunk [chunkSize]persistedAuditEntry
	wroteChunk := false
	for pos := len(rawEntries) - 1; pos >= 0; {
		n := 0
		for n < chunkSize && pos >= 0 {
			chunk[n] = toPersistedAuditEntry(&rawEntries[pos])
			n++
			pos--
		}
		if wroteChunk {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}
		wroteChunk = true
		scratch.Reset()
		if err := enc.Encode(chunk[:n]); err != nil {
			return err
		}
		b := scratch.Bytes()
		if len(b) > 0 && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
		}
		if len(b) >= 2 && b[0] == '[' && b[len(b)-1] == ']' {
			b = b[1 : len(b)-1]
		}
		if _, err := bw.Write(b); err != nil {
			return err
		}
	}
	_, err := bw.WriteString(`]}`)
	return err
}

func openBoundedRegularAuditHistoryFile(path string, maxBytes int64) (*os.File, int64, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("仅允许读取常规文件: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	if !finfo.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, fmt.Errorf("仅允许读取常规文件: %s", path)
	}
	size := finfo.Size()
	if size > maxBytes {
		_ = f.Close()
		return nil, 0, fmt.Errorf("输入文件超过单文件大小上限 (%d 字节): %s", maxBytes, path)
	}
	return f, size, nil
}

type boundedAuditReader struct {
	r    io.Reader
	read int64
	max  int64
	path string
}

func (b *boundedAuditReader) Read(p []byte) (int, error) {
	rem := b.max - b.read + 1
	if rem <= 0 {
		return 0, fmt.Errorf("输入文件超过单文件大小上限 (%d 字节): %s", b.max, b.path)
	}
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := b.r.Read(p)
	b.read += int64(n)
	if b.read > b.max {
		return n, fmt.Errorf("输入文件超过单文件大小上限 (%d 字节): %s", b.max, b.path)
	}
	return n, err
}

// readBoundedAuditHistoryFile reads a regular non-symlink file up to maxBytes using a
// single size-hinted allocation instead of io.ReadAll's 512B doubling growth.
func readBoundedAuditHistoryFile(path string, maxBytes int64) ([]byte, error) {
	f, size, err := openBoundedRegularAuditHistoryFile(path, maxBytes)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	initCap := int(size) + 1
	if initCap < 512 {
		initCap = 512
	}
	buf := make([]byte, 0, initCap)
	lr := io.LimitReader(f, maxBytes+1)
	for {
		if len(buf) == cap(buf) {
			nextCap := cap(buf) * 2
			if int64(nextCap) > maxBytes+1 {
				nextCap = int(maxBytes + 1)
			}
			if nextCap <= len(buf) {
				nextCap = len(buf) + 1
			}
			next := make([]byte, len(buf), nextCap)
			copy(next, buf)
			buf = next
		}
		n, readErr := lr.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, readErr
		}
	}
	if int64(len(buf)) > maxBytes {
		return nil, fmt.Errorf("输入文件超过单文件大小上限 (%d 字节): %s", maxBytes, path)
	}
	return buf, nil
}

func skipAuditJSONWS(br *bufio.Reader) (byte, error) {
	for {
		n := br.Buffered()
		if n == 0 {
			if _, err := br.Peek(1); err != nil {
				return 0, err
			}
			n = br.Buffered()
		}
		buf, err := br.Peek(n)
		if len(buf) == 0 {
			if err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		for i, c := range buf {
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				continue
			}
			if i > 0 {
				_, _ = br.Discard(i)
			}
			return c, nil
		}
		_, _ = br.Discard(len(buf))
	}
}

func readAuditJSONValueRaw(br *bufio.Reader, dst []byte) ([]byte, error) {
	first, err := skipAuditJSONWS(br)
	if err != nil {
		return dst, err
	}
	switch first {
	case '{', '[':
		depth := 0
		inString := false
		escaped := false
		for {
			n := br.Buffered()
			if n == 0 {
				if _, peekErr := br.Peek(1); peekErr != nil {
					if peekErr == io.EOF {
						return dst, io.ErrUnexpectedEOF
					}
					return dst, peekErr
				}
				n = br.Buffered()
			}
			buf, _ := br.Peek(n)
			for i, c := range buf {
				if inString {
					if escaped {
						escaped = false
					} else if c == '\\' {
						escaped = true
					} else if c == '"' {
						inString = false
					}
					continue
				}
				switch c {
				case '"':
					inString = true
				case '{', '[':
					depth++
				case '}', ']':
					depth--
					if depth == 0 {
						dst = append(dst, buf[:i+1]...)
						_, _ = br.Discard(i + 1)
						return dst, nil
					}
				}
			}
			dst = append(dst, buf...)
			_, _ = br.Discard(len(buf))
		}
	case '"':
		started := false
		escaped := false
		for {
			n := br.Buffered()
			if n == 0 {
				if _, peekErr := br.Peek(1); peekErr != nil {
					if peekErr == io.EOF {
						return dst, io.ErrUnexpectedEOF
					}
					return dst, peekErr
				}
				n = br.Buffered()
			}
			buf, _ := br.Peek(n)
			startIdx := 0
			if !started {
				started = true
				startIdx = 1
			}
			for i := startIdx; i < len(buf); i++ {
				c := buf[i]
				if escaped {
					escaped = false
					continue
				}
				if c == '\\' {
					escaped = true
					continue
				}
				if c == '"' {
					dst = append(dst, buf[:i+1]...)
					_, _ = br.Discard(i + 1)
					return dst, nil
				}
			}
			dst = append(dst, buf...)
			_, _ = br.Discard(len(buf))
		}
	case ',', ']', '}', ':':
		return dst, fmt.Errorf("unexpected JSON token %q", first)
	default:
		for {
			n := br.Buffered()
			if n == 0 {
				if _, peekErr := br.Peek(1); peekErr != nil {
					if peekErr == io.EOF {
						return dst, nil
					}
					return dst, peekErr
				}
				n = br.Buffered()
			}
			buf, _ := br.Peek(n)
			for i, c := range buf {
				switch c {
				case ' ', '\t', '\r', '\n', ',', ']', '}':
					dst = append(dst, buf[:i]...)
					_, _ = br.Discard(i)
					return dst, nil
				}
			}
			dst = append(dst, buf...)
			_, _ = br.Discard(len(buf))
		}
	}
}

func loadAuditHistory() {
	path := auditHistoryFilePath()
	const maxBytes = maxAuditHistoryMaxBytesCap * 2
	f, fileSize, err := openBoundedRegularAuditHistoryFile(path, maxBytes)
	if err != nil {
		if !os.IsNotExist(err) {
			recordPersistenceRead("audit_history_load", err)
		}
		return
	}
	defer f.Close()

	now := time.Now()
	retentionDays := auditHistoryRetentionDays
	if retentionDays <= 0 {
		retentionDays = defaultAuditHistoryRetentionDays
	}
	cutoffUnix := now.Add(-time.Duration(retentionDays) * 24 * time.Hour).Unix()

	// Sanitize each referenced blob once rather than redundantly per entry,
	// preserving known SHA-256 hashes when content is unchanged to avoid per-entry re-hashing.
	type sanitizedAuditBlob struct {
		text     string
		hash     string
		redacted bool
	}
	var (
		schemaVersion  string
		rawBlobs       map[string]string
		blobsSeen      bool
		deferredBlobs  bool
		sanitizedBlobs map[string]sanitizedAuditBlob
		prepared       []AuditHistoryEntry
	)
	getSanitizedBlob := func(hash string) (string, string, bool) {
		if hash == "" {
			return "", "", false
		}
		if sanitizedBlobs == nil {
			sanitizedBlobs = make(map[string]sanitizedAuditBlob, len(rawBlobs))
		}
		if sb, ok := sanitizedBlobs[hash]; ok {
			return sb.text, sb.hash, sb.redacted
		}
		raw, exists := rawBlobs[hash]
		if !exists || raw == "" {
			sanitizedBlobs[hash] = sanitizedAuditBlob{}
			return "", "", false
		}
		cleaned, red := sanitizeAuditText(raw)
		outHash := hash
		if cleaned != raw || !isLowerHexSHA256(hash) {
			outHash = sha256Hex(cleaned)
		}
		sanitizedBlobs[hash] = sanitizedAuditBlob{text: cleaned, hash: outHash, redacted: red}
		return cleaned, outHash, red
	}

	br := bufio.NewReaderSize(&boundedAuditReader{r: f, max: maxBytes, path: path}, 256*1024)
	firstByte, err := skipAuditJSONWS(br)
	if err != nil {
		recordPersistenceRead("audit_history_load", err)
		return
	}
	if firstByte != '{' {
		recordPersistenceRead("audit_history_load", fmt.Errorf("invalid audit history root token: %q", firstByte))
		return
	}
	_, _ = br.ReadByte()

	scratch := make([]byte, 0, 128*1024)
	firstField := true
	for {
		next, err := skipAuditJSONWS(br)
		if err != nil {
			recordPersistenceRead("audit_history_load", err)
			return
		}
		if next == '}' {
			_, _ = br.ReadByte()
			break
		}
		if !firstField {
			if next != ',' {
				recordPersistenceRead("audit_history_load", fmt.Errorf("expected ',' in audit history root object, got %q", next))
				return
			}
			_, _ = br.ReadByte()
			next, err = skipAuditJSONWS(br)
			if err != nil {
				recordPersistenceRead("audit_history_load", err)
				return
			}
		}
		firstField = false
		if next != '"' {
			recordPersistenceRead("audit_history_load", fmt.Errorf("expected string key in audit history root object, got %q", next))
			return
		}
		scratch, err = readAuditJSONValueRaw(br, scratch[:0])
		if err != nil {
			recordPersistenceRead("audit_history_load", err)
			return
		}
		var key string
		if err := json.Unmarshal(scratch, &key); err != nil {
			recordPersistenceRead("audit_history_load", err)
			return
		}
		colon, err := skipAuditJSONWS(br)
		if err != nil {
			recordPersistenceRead("audit_history_load", err)
			return
		}
		if colon != ':' {
			recordPersistenceRead("audit_history_load", fmt.Errorf("expected ':' after key %q, got %q", key, colon))
			return
		}
		_, _ = br.ReadByte()

		switch key {
		case "schema_version":
			scratch, err = readAuditJSONValueRaw(br, scratch[:0])
			if err != nil {
				recordPersistenceRead("audit_history_load", err)
				return
			}
			if err := json.Unmarshal(scratch, &schemaVersion); err != nil {
				recordPersistenceRead("audit_history_load", err)
				return
			}
			if schemaVersion != auditHistorySchemaVersion {
				recordPersistenceRead("audit_history_load", fmt.Errorf("unsupported audit history schema: %s", schemaVersion))
				return
			}
		case "blobs":
			scratch, err = readAuditJSONValueRaw(br, scratch[:0])
			if err != nil {
				recordPersistenceRead("audit_history_load", err)
				return
			}
			if err := json.Unmarshal(scratch, &rawBlobs); err != nil {
				recordPersistenceRead("audit_history_load", err)
				return
			}
			blobsSeen = true
			if len(rawBlobs) > 0 {
				sanitizedBlobs = make(map[string]sanitizedAuditBlob, len(rawBlobs))
			}
			if cap(scratch) > 512*1024 {
				scratch = make([]byte, 0, 128*1024)
			}
		case "entries":
			arrStart, err := skipAuditJSONWS(br)
			if err != nil {
				recordPersistenceRead("audit_history_load", err)
				return
			}
			if arrStart == 'n' {
				scratch, err = readAuditJSONValueRaw(br, scratch[:0])
				if err != nil {
					recordPersistenceRead("audit_history_load", err)
					return
				}
				if !bytes.Equal(scratch, []byte("null")) {
					recordPersistenceRead("audit_history_load", fmt.Errorf("invalid entries value: %q", string(scratch)))
					return
				}
				continue
			}
			if arrStart != '[' {
				recordPersistenceRead("audit_history_load", fmt.Errorf("invalid audit history entries token: %q", arrStart))
				return
			}
			_, _ = br.ReadByte()

			if prepared == nil && fileSize >= 4096 {
				estCap := int(fileSize / 600)
				maxCap := max(auditHistoryMaxEntries+32, defaultAuditHistoryMaxEntries)
				if estCap > maxCap {
					estCap = maxCap
				}
				if estCap > 64 {
					prepared = make([]AuditHistoryEntry, 0, estCap)
				}
			}

			const decodeBatchSize = 64
			batch := make([]persistedAuditEntry, 0, decodeBatchSize)
			flushBatch := func() error {
				scratch = append(scratch, ']')
				batch = batch[:0]
				if err := json.Unmarshal(scratch, &batch); err != nil {
					return err
				}
				for j := range batch {
					pe := &batch[j]
					if pe.UnixTS > 0 && pe.UnixTS < cutoffUnix {
						continue
					}
					var (
						origText, origHash string
						compText, compHash string
						redOrig, redComp   bool
					)
					if blobsSeen {
						origText, origHash, redOrig = getSanitizedBlob(pe.OrigHash)
						compText, compHash, redComp = origText, origHash, redOrig
						if pe.CompHash != pe.OrigHash {
							compText, compHash, redComp = getSanitizedBlob(pe.CompHash)
						}
					} else {
						if pe.OrigHash != "" || pe.CompHash != "" {
							deferredBlobs = true
						}
						origHash = pe.OrigHash
						compHash = pe.CompHash
					}
					redacted := pe.Redacted || redOrig || redComp
					safeRole := pe.Role
					if !isCleanStandardAuditRole(safeRole) {
						var redRole bool
						safeRole, redRole = sanitizeAuditText(safeRole)
						safeRole = truncateProxyLogText(safeRole, maxProxyLogRoleBytes)
						if redRole {
							redacted = true
						}
					}
					safeReason := pe.Reason
					if safeReason != "" {
						var redReason bool
						safeReason, redReason = sanitizeAuditText(safeReason)
						if redReason {
							redacted = true
						}
					}
					safeReasonLabel := pe.ReasonLabel
					if safeReasonLabel != "" {
						if cleaned, changed := redactSecretText(safeReasonLabel); changed {
							safeReasonLabel = cleaned
							redacted = true
						}
					}
					safeReasonDetail := pe.ReasonDetail
					if safeReasonDetail != "" {
						if cleaned, changed := redactSecretText(safeReasonDetail); changed {
							safeReasonDetail = truncateProxyLogText(cleaned, maxProxyLogTextBytes)
							redacted = true
						} else if len(safeReasonDetail) > maxProxyLogTextBytes {
							safeReasonDetail = truncateProxyLogText(safeReasonDetail, maxProxyLogTextBytes)
						}
					}
					safeBlockReasons := pe.BlockReasons
					if len(safeBlockReasons) > 0 {
						if cleaned, changed := redactBlockReasonsCOW(safeBlockReasons); changed {
							safeBlockReasons = cleaned
							redacted = true
						}
					}
					safeWhyAdopted := pe.WhyAdopted
					if len(safeWhyAdopted) > 0 {
						if cleaned, changed := redactStringsCOW(safeWhyAdopted); changed {
							safeWhyAdopted = cleaned
							redacted = true
						}
					}
					safeStages := pe.Stages
					if len(safeStages) > 0 {
						if cleaned, changed := redactStagesCOW(safeStages); changed {
							safeStages = cleaned
							redacted = true
						}
					}
					prepared = append(prepared, AuditHistoryEntry{
						ID:                          pe.ID,
						CreatedAt:                   pe.CreatedAt,
						UnixTS:                      pe.UnixTS,
						Timestamp:                   pe.Timestamp,
						Source:                      pe.Source,
						Protocol:                    pe.Protocol,
						Role:                        safeRole,
						Decision:                    pe.Decision,
						Strategy:                    pe.Strategy,
						ValidationMethod:            pe.ValidationMethod,
						UpstreamStatus:              pe.UpstreamStatus,
						ElapsedMs:                   pe.ElapsedMs,
						CacheHit:                    pe.CacheHit,
						Redacted:                    redacted,
						Dialect:                     pe.Dialect,
						Domains:                     pe.Domains,
						Ratio:                       pe.Ratio,
						Reason:                      safeReason,
						OriginalTokens:              pe.OriginalTokens,
						CompiledTokens:              pe.CompiledTokens,
						SavedTokens:                 pe.SavedTokens,
						RealPromptTokens:            pe.RealPromptTokens,
						UpstreamCachedTokens:        pe.UpstreamCachedTokens,
						UpstreamCacheCreationTokens: pe.UpstreamCacheCreationTokens,
						EstOrigTokens:               pe.EstOrigTokens,
						RealBillingRatio:            pe.RealBillingRatio,
						MeasurementKind:             pe.MeasurementKind,
						MeasurementEncoding:         pe.MeasurementEncoding,
						OriginalChars:               pe.OriginalChars,
						CompiledChars:               pe.CompiledChars,
						BodyEvicted:                 pe.BodyEvicted,
						RequestID:                   pe.RequestID,
						ClientName:                  pe.ClientName,
						UpstreamModel:               pe.UpstreamModel,
						Mode:                        pe.Mode,
						ReasonCode:                  pe.ReasonCode,
						ReasonLabel:                 safeReasonLabel,
						ReasonDetail:                safeReasonDetail,
						BlockReasons:                safeBlockReasons,
						WhyAdopted:                  safeWhyAdopted,
						Stages:                      safeStages,
						Metering:                    pe.Metering,
						Original:                    origText,
						Compiled:                    compText,
						origHash:                    origHash,
						compHash:                    compHash,
					})
				}
				clear(batch)
				return nil
			}

			firstElem := true
			batchCount := 0
			scratch = append(scratch[:0], '[')
			for {
				elStart, err := skipAuditJSONWS(br)
				if err != nil {
					recordPersistenceRead("audit_history_load", err)
					return
				}
				if firstElem && elStart == ']' {
					_, _ = br.ReadByte()
					break
				}
				firstElem = false
				if batchCount > 0 {
					scratch = append(scratch, ',')
				}
				scratch, err = readAuditJSONValueRaw(br, scratch)
				if err != nil {
					recordPersistenceRead("audit_history_load", err)
					return
				}
				batchCount++
				sep, err := skipAuditJSONWS(br)
				if err != nil {
					recordPersistenceRead("audit_history_load", err)
					return
				}
				if sep == ']' {
					_, _ = br.ReadByte()
					if err := flushBatch(); err != nil {
						recordPersistenceRead("audit_history_load", err)
						return
					}
					break
				}
				if sep != ',' {
					recordPersistenceRead("audit_history_load", fmt.Errorf("expected ',' or ']' in audit history entries, got %q", sep))
					return
				}
				_, _ = br.ReadByte()
				afterComma, err := skipAuditJSONWS(br)
				if err != nil {
					recordPersistenceRead("audit_history_load", err)
					return
				}
				if afterComma == ']' {
					recordPersistenceRead("audit_history_load", fmt.Errorf("trailing comma in audit history entries"))
					return
				}
				if batchCount >= decodeBatchSize {
					if err := flushBatch(); err != nil {
						recordPersistenceRead("audit_history_load", err)
						return
					}
					scratch = append(scratch[:0], '[')
					batchCount = 0
				}
			}
		default:
			scratch, err = readAuditJSONValueRaw(br, scratch[:0])
			if err != nil {
				recordPersistenceRead("audit_history_load", err)
				return
			}
			if !json.Valid(scratch) {
				recordPersistenceRead("audit_history_load", fmt.Errorf("invalid JSON value for field %q", key))
				return
			}
		}
	}
	if _, err := skipAuditJSONWS(br); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("unexpected trailing data in audit history")
		}
		recordPersistenceRead("audit_history_load", err)
		return
	}
	if schemaVersion != auditHistorySchemaVersion {
		recordPersistenceRead("audit_history_load", fmt.Errorf("unsupported audit history schema: %s", schemaVersion))
		return
	}
	if deferredBlobs {
		for i := range prepared {
			e := &prepared[i]
			origText, origHash, redOrig := getSanitizedBlob(e.origHash)
			compText, compHash, redComp := origText, origHash, redOrig
			if e.compHash != e.origHash {
				compText, compHash, redComp = getSanitizedBlob(e.compHash)
			}
			e.Original = origText
			e.origHash = origHash
			e.Compiled = compText
			e.compHash = compHash
			if redOrig || redComp {
				e.Redacted = true
			}
		}
	}
	// Disk format stores newest-first; reverse in-place to oldest-first before interning/deduping.
	for l, r := 0, len(prepared)-1; l < r; l, r = l+1, r-1 {
		prepared[l], prepared[r] = prepared[r], prepared[l]
	}

	auditHistory.mu.Lock()
	defer auditHistory.mu.Unlock()
	auditHistory.resetLocked()
	auditHistory.idIndex = make(map[string]int, len(prepared))
	auditHistory.blobs = make(map[string]*auditBlobRef, len(sanitizedBlobs))

	var prevTS int64
	entries := prepared[:0]
	meta := make([]auditEntryMeta, 0, len(prepared))
	for i := range prepared {
		entry := prepared[i]
		entry.Original, entry.origHash = auditHistory.internBlobWithHashLocked(entry.Original, entry.origHash)
		if entry.Compiled == entry.Original {
			entry.Compiled = entry.Original
			entry.compHash = ""
			if entry.origHash != "" {
				if ref := auditHistory.blobs[entry.origHash]; ref != nil {
					ref.refs++
					entry.compHash = entry.origHash
				}
			}
		} else {
			entry.Compiled, entry.compHash = auditHistory.internBlobWithHashLocked(entry.Compiled, entry.compHash)
		}
		entry.normalizeFilterCodes()
		if oldIdx, dup := auditHistory.idIndex[entry.ID]; dup && oldIdx >= 0 && oldIdx < len(entries) {
			auditHistory.subtractEntryStorageLocked(&entries[oldIdx])
			auditHistory.releaseEntryBlobsLocked(entries[oldIdx])
			entries[oldIdx] = entry
			meta[oldIdx] = makeAuditEntryMeta(&entry)
			auditHistory.addEntryStorageLocked(&entry)
			auditHistory.outOfOrderTS = true
		} else {
			idx := len(entries)
			entries = append(entries, entry)
			meta = append(meta, makeAuditEntryMeta(&entry))
			auditHistory.addEntryStorageLocked(&entry)
			auditHistory.idIndex[entry.ID] = idx
			if entry.UnixTS <= 0 {
				auditHistory.outOfOrderTS = true
			} else {
				if auditHistory.minUnixTS == 0 || entry.UnixTS < auditHistory.minUnixTS {
					auditHistory.minUnixTS = entry.UnixTS
				}
				if prevTS > 0 && entry.UnixTS < prevTS {
					auditHistory.outOfOrderTS = true
				}
				prevTS = entry.UnixTS
			}
		}
	}
	clear(prepared[len(entries):])
	auditHistory.entries = entries
	auditHistory.meta = meta
	auditHistory.dirty = false
	auditHistory.pruneAndBoundLocked(now)
	auditHistoryRevision.Add(1)
	recordPersistenceRead("audit_history_load", nil)
}

func saveAuditHistoryErr() (bool, error) {
	if !isStatePersistenceWritable() {
		return false, nil
	}
	auditHistoryPersistMu.Lock()
	defer auditHistoryPersistMu.Unlock()

	now := time.Now()
	auditHistory.mu.RLock()
	needPrune := auditHistory.needsPruneLocked(now)
	dirty := auditHistory.dirty
	auditHistory.mu.RUnlock()

	if !dirty && !needPrune {
		return false, nil
	}
	if needPrune {
		auditHistory.mu.Lock()
		auditHistory.pruneAndBoundLocked(now)
		dirty = auditHistory.dirty
		auditHistory.mu.Unlock()
		if !dirty {
			return false, nil
		}
	}

	auditHistory.mu.RLock()
	if !auditHistory.dirty {
		auditHistory.mu.RUnlock()
		return false, nil
	}
	active := auditHistory.activeCountLocked()
	blobsSnap := make([]auditBlobSnapshot, 0, len(auditHistory.blobs))
	for hash, ref := range auditHistory.blobs {
		if ref != nil && ref.refs > 0 {
			blobsSnap = append(blobsSnap, auditBlobSnapshot{hash: hash, text: ref.text})
		}
	}
	rawEntries := make([]AuditHistoryEntry, active)
	if active > 0 {
		copy(rawEntries, auditHistory.entries[auditHistory.head:])
	}
	snapSeq := auditHistory.dirtySeq
	auditHistory.mu.RUnlock()

	// Fill any missing blob hashes directly on our private rawEntries snapshot so we stream
	// without allocating a second 10k-entry persistedAuditEntry slice.
	var extraBlobs map[string]string
	var localTextHashes map[string]string
	for i := len(rawEntries) - 1; i >= 0; i-- {
		e := &rawEntries[i]
		if e.origHash == "" && e.Original != "" {
			origHash := ""
			if localTextHashes != nil {
				origHash = localTextHashes[e.Original]
			}
			if origHash == "" {
				origHash = sha256Hex(e.Original)
				if localTextHashes == nil {
					localTextHashes = make(map[string]string)
				}
				localTextHashes[e.Original] = origHash
			}
			e.origHash = origHash
			if extraBlobs == nil {
				extraBlobs = make(map[string]string)
			}
			extraBlobs[origHash] = e.Original
		}
		if e.compHash == "" && e.Compiled != "" {
			if e.Compiled == e.Original && e.origHash != "" {
				e.compHash = e.origHash
			} else {
				compHash := ""
				if localTextHashes != nil {
					compHash = localTextHashes[e.Compiled]
				}
				if compHash == "" {
					compHash = sha256Hex(e.Compiled)
					if localTextHashes == nil {
						localTextHashes = make(map[string]string)
					}
					localTextHashes[e.Compiled] = compHash
				}
				e.compHash = compHash
				if extraBlobs == nil {
					extraBlobs = make(map[string]string)
				}
				extraBlobs[compHash] = e.Compiled
			}
		}
	}

	if len(extraBlobs) > 0 {
		existing := make(map[string]int, len(blobsSnap))
		for i := range blobsSnap {
			existing[blobsSnap[i].hash] = i
		}
		for h, txt := range extraBlobs {
			if idx, ok := existing[h]; ok {
				blobsSnap[idx].text = txt
			} else {
				blobsSnap = append(blobsSnap, auditBlobSnapshot{hash: h, text: txt})
			}
		}
	}

	path := auditHistoryFilePath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	f, err := os.CreateTemp(dir, ".babel-audit-history-*")
	if err != nil {
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	bw := bufio.NewWriterSize(f, 256*1024)
	if err := writePersistedAuditHistoryStream(bw, blobsSnap, rawEntries); err != nil {
		_ = f.Close()
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	if err := f.Close(); err != nil {
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	auditHistory.mu.Lock()
	if auditHistory.dirtySeq == snapSeq {
		auditHistory.dirty = false
	}
	auditHistory.mu.Unlock()
	recordPersistenceWrite("audit_history_save", true, nil)
	return true, nil
}

func saveAuditHistory() {
	_, _ = saveAuditHistoryErr()
}

func startAuditHistoryFlusher() {
	auditHistoryFlusherMu.Lock()
	defer auditHistoryFlusherMu.Unlock()
	if auditHistoryFlusherStop != nil {
		return
	}
	auditHistoryPersistEnabled.Store(true)
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	auditHistoryFlusherStop = stopCh
	auditHistoryFlusherDone = doneCh
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if auditHistoryPersistEnabled.Load() {
					saveAuditHistory()
				}
			case <-stopCh:
				return
			}
		}
	}()
}

func stopAuditHistoryFlusher() {
	auditHistoryFlusherMu.Lock()
	stopCh := auditHistoryFlusherStop
	doneCh := auditHistoryFlusherDone
	auditHistoryFlusherStop = nil
	auditHistoryFlusherDone = nil
	auditHistoryFlusherMu.Unlock()

	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
	saveAuditHistory()
	auditHistoryPersistEnabled.Store(false)
}
