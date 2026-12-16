package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	head            int
	firstNonEvicted int
	idIndex         map[string]int
	blobs           map[string]*auditBlobRef
	uniqueBytes     int64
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

	ratioTokenPairRE = regexp.MustCompile(`(\d+)\s*→\s*(\d+)`)
)

func parseRatioTokenPair(ratio string) (origTok, compTok int) {
	m := ratioTokenPairRE.FindStringSubmatch(ratio)
	if len(m) != 3 {
		return 0, 0
	}
	_, _ = fmt.Sscanf(m[1], "%d", &origTok)
	_, _ = fmt.Sscanf(m[2], "%d", &compTok)
	return origTok, compTok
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
	if _, err := os.Stat("babel.config.json"); err == nil {
		return localFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localFile
	}
	return filepath.Join(home, ".babel_audit_history.json")
}

func (m *auditHistoryManager) resetLocked() {
	m.entries = nil
	m.head = 0
	m.firstNonEvicted = 0
	m.idIndex = make(map[string]int)
	m.blobs = make(map[string]*auditBlobRef)
	m.uniqueBytes = 0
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
		m.head = 0
		m.firstNonEvicted = 0
		m.idIndex = make(map[string]int)
		return
	}
	active := len(m.entries) - m.head
	copy(m.entries[:active], m.entries[m.head:])
	for i := active; i < len(m.entries); i++ {
		m.entries[i] = AuditHistoryEntry{}
	}
	m.entries = m.entries[:active]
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
			m.minUnixTS = 0
			m.outOfOrderTS = false
			var prevTS int64
			for i := m.head; i < len(m.entries); i++ {
				e := m.entries[i]
				if e.UnixTS > 0 && e.UnixTS < cutoffUnix {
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
			}
			for i := len(kept); i < len(m.entries); i++ {
				m.entries[i] = AuditHistoryEntry{}
			}
			m.entries = kept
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
		m.head = 0
		m.firstNonEvicted = 0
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

	// Deduplicate by ID in O(1) when updating/re-inserting.
	if oldIdx, exists := m.idIndex[entry.ID]; exists && oldIdx >= m.head && oldIdx < len(m.entries) {
		m.releaseEntryBlobsLocked(m.entries[oldIdx])
		m.entries[oldIdx] = entry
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
		domainsCopy = append([]string(nil), entry.Domains...)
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
		BlockReasons:                append([]telemetry.BlockReason(nil), entry.BlockReasons...),
		WhyAdopted:                  append([]string(nil), entry.WhyAdopted...),
		Stages:                      append([]telemetry.StageTiming(nil), entry.Stages...),
		Metering:                    entry.Metering,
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

func applyOutcomeToAuditHistoryEntryLocked(e *AuditHistoryEntry, decision, safeNote string, redNote bool, upstreamStatus int) {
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
			if redNote {
				e.Redacted = true
			}
			if decision == "upstream_error" || decision == "canceled" || decision == "budget_timeout" {
				e.SavedTokens = 0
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
			applyOutcomeToAuditHistoryEntryLocked(&auditHistory.entries[idx], decision, safeNote, redNote, upstreamStatus)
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
			applyOutcomeToAuditHistoryEntryLocked(&auditHistory.entries[idx], decision, safeNote, redNote, upstreamStatus)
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
	savedTok := 0
	if origTok > compTok && compTok > 0 {
		savedTok = origTok - compTok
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
	case res.Strategy == "local_fast" && savedTok > 0:
		decision = "local_fast"
		if reason == "" {
			reason = "编译台本地无损压缩（<1ms）"
		}
	case savedTok > 0 && res.Compiled != req.Text && strings.TrimSpace(res.Compiled) != "":
		decision = "adopted"
		if reason == "" {
			reason = "编译与校验通过，已采用候选"
		}
	default:
		if reason == "" {
			reason = "原文未缩短或已保留原文"
		}
	}

	compiledText := res.Compiled
	if strings.TrimSpace(compiledText) == "" {
		compiledText = req.Text
	}
	var domainsCopy []string
	if len(req.Domains) > 0 {
		domainsCopy = append([]string(nil), req.Domains...)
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
		Ratio:               res.Stats.CompressionRatio,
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

func applyInspectorToAuditHistoryEntry(e *AuditHistoryEntry, upd inspectorUpdatePayload) {
	if e == nil {
		return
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
		e.BlockReasons = append([]telemetry.BlockReason(nil), upd.BlockReasons...)
	}
	if len(upd.WhyAdopted) > 0 {
		e.WhyAdopted = append([]string(nil), upd.WhyAdopted...)
	}
	if len(upd.Stages) > 0 {
		e.Stages = append([]telemetry.StageTiming(nil), upd.Stages...)
	}
	if upd.Metering != nil {
		mCopy := *upd.Metering
		e.Metering = &mCopy
	}
}

func updateProxyAuditHistoryInspector(logIDs []string, upd inspectorUpdatePayload) {
	if len(logIDs) == 0 {
		return
	}
	auditHistory.mu.Lock()
	defer auditHistory.mu.Unlock()
	for _, id := range logIDs {
		if idx, ok := auditHistory.idIndex[id]; ok && idx >= auditHistory.head && idx < len(auditHistory.entries) {
			applyInspectorToAuditHistoryEntry(&auditHistory.entries[idx], upd)
			auditHistory.markDirtyLocked()
		}
	}
}

func matchesAuditHistoryFilter(item *AuditHistoryEntry, source, decision, protocolFilter, rangeKey, queryLower string, nowUnix int64) bool {
	if source != "" && source != "all" && item.Source != source {
		return false
	}
	if protocolFilter == "compile" {
		protocolFilter = "compiler"
	}
	if protocolFilter != "" && protocolFilter != "all" && !protocol.MatchesFilter(item.Protocol, protocolFilter) {
		return false
	}
	switch decision {
	case "", "all":
	case "adopted":
		if item.Decision != "adopted" {
			return false
		}
	case "local_fast":
		if item.Decision != "local_fast" {
			return false
		}
	case "dry_run":
		if item.Decision != "dry_run_would_adopt" && item.Decision != "dry_run" {
			return false
		}
	case "kept_original":
		switch item.Decision {
		case "kept_original", "budget_timeout", "bypass", "oversize":
		default:
			return false
		}
	case "upstream_error", "error":
		if item.Decision != "upstream_error" && item.Decision != "canceled" {
			return false
		}
	case "failed":
		if item.Decision != "failed" {
			return false
		}
	default:
		if item.Decision != decision {
			return false
		}
	}
	switch rangeKey {
	case "", "all":
	case "1h":
		if item.UnixTS > 0 && nowUnix-item.UnixTS > 3600 {
			return false
		}
	case "24h":
		if item.UnixTS > 0 && nowUnix-item.UnixTS > 24*3600 {
			return false
		}
	case "7d":
		if item.UnixTS > 0 && nowUnix-item.UnixTS > 7*24*3600 {
			return false
		}
	case "30d":
		if item.UnixTS > 0 && nowUnix-item.UnixTS > 30*24*3600 {
			return false
		}
	}
	if queryLower != "" {
		compDifferent := item.Compiled != item.Original
		if !containsASCIIFold(item.Role, queryLower) &&
			!containsASCIIFold(item.Decision, queryLower) &&
			!containsASCIIFold(item.Reason, queryLower) &&
			!containsASCIIFold(item.Protocol, queryLower) &&
			!containsASCIIFold(item.Strategy, queryLower) &&
			!containsASCIIFold(item.Dialect, queryLower) &&
			!containsASCIIFold(item.Original, queryLower) &&
			!(compDifferent && containsASCIIFold(item.Compiled, queryLower)) {
			if isASCII(queryLower) ||
				(!strings.Contains(strings.ToLower(item.Role), queryLower) &&
					!strings.Contains(strings.ToLower(item.Decision), queryLower) &&
					!strings.Contains(strings.ToLower(item.Reason), queryLower) &&
					!strings.Contains(strings.ToLower(item.Protocol), queryLower) &&
					!strings.Contains(strings.ToLower(item.Strategy), queryLower) &&
					!strings.Contains(strings.ToLower(item.Dialect), queryLower) &&
					!strings.Contains(strings.ToLower(item.Original), queryLower) &&
					!(compDifferent && strings.Contains(strings.ToLower(item.Compiled), queryLower))) {
				return false
			}
		}
	}
	return true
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
		"file_path":         auditHistoryFilePath(),
	}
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

	auditHistory.mu.RLock()
	defer auditHistory.mu.RUnlock()

	totalEntries := auditHistory.activeCountLocked()
	var stackIdx [64]int
	matchedIdx := stackIdx[:0]
	var (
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
	for i := len(auditHistory.entries) - 1; i >= auditHistory.head; i-- {
		item := &auditHistory.entries[i]
		if !matchesAuditHistoryFilter(item, source, decision, protocol, rangeKey, queryLower, nowUnix) {
			continue
		}
		matchedIdx = append(matchedIdx, i)
		if item.Source == "compile" {
			compileCount++
		} else {
			proxyCount++
		}
		switch item.Decision {
		case "adopted":
			adoptedCount++
			if item.SavedTokens > 0 {
				savedTokTotal += int64(item.SavedTokens)
				origTokTotal += int64(item.OriginalTokens)
			}
		case "local_fast":
			localFastCount++
			if item.SavedTokens > 0 {
				savedTokTotal += int64(item.SavedTokens)
				origTokTotal += int64(item.OriginalTokens)
			}
		case "dry_run_would_adopt":
			dryRunCount++
		case "upstream_error", "canceled":
			errorCount++
		case "failed":
			failedCount++
		}
	}

	filteredTotal := len(matchedIdx)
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
	out := make([]AuditHistoryEntry, 0, end-start)
	for _, idx := range matchedIdx[start:end] {
		item := auditHistory.entries[idx]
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
	return out, pagination, summaryStats, auditHistory.storageSnapshotLocked()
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

func loadAuditHistory() {
	data, err := readBoundedRegularFile(auditHistoryFilePath(), maxAuditHistoryMaxBytesCap*2)
	if err != nil {
		if !os.IsNotExist(err) {
			recordPersistenceRead("audit_history_load", err)
		}
		return
	}
	var doc persistedAuditHistoryFile
	if err := json.Unmarshal(data, &doc); err != nil {
		recordPersistenceRead("audit_history_load", err)
		return
	}
	if doc.SchemaVersion != auditHistorySchemaVersion {
		recordPersistenceRead("audit_history_load", fmt.Errorf("unsupported audit history schema: %s", doc.SchemaVersion))
		return
	}
	now := time.Now()
	retentionDays := auditHistoryRetentionDays
	if retentionDays <= 0 {
		retentionDays = defaultAuditHistoryRetentionDays
	}
	cutoffUnix := now.Add(-time.Duration(retentionDays) * 24 * time.Hour).Unix()

	// Sanitize each referenced blob in doc.Blobs once rather than redundantly per entry,
	// and do regex work before acquiring auditHistory.mu.
	sanitizedBlobs := make(map[string]string, len(doc.Blobs))
	getSanitizedBlob := func(hash string) string {
		if hash == "" {
			return ""
		}
		if s, ok := sanitizedBlobs[hash]; ok {
			return s
		}
		raw, exists := doc.Blobs[hash]
		if !exists || raw == "" {
			sanitizedBlobs[hash] = ""
			return ""
		}
		cleaned, _ := sanitizeAuditText(raw)
		sanitizedBlobs[hash] = cleaned
		return cleaned
	}

	prepared := make([]AuditHistoryEntry, 0, len(doc.Entries))
	for i := len(doc.Entries) - 1; i >= 0; i-- {
		pe := doc.Entries[i]
		if pe.UnixTS > 0 && pe.UnixTS < cutoffUnix {
			continue
		}
		origText := getSanitizedBlob(pe.OrigHash)
		compText := origText
		if pe.CompHash != "" && pe.CompHash != pe.OrigHash {
			compText = getSanitizedBlob(pe.CompHash)
		}
		safeRole, _ := sanitizeAuditText(pe.Role)
		safeReason, _ := sanitizeAuditText(pe.Reason)
		prepared = append(prepared, AuditHistoryEntry{
			ID:                          pe.ID,
			CreatedAt:                   pe.CreatedAt,
			UnixTS:                      pe.UnixTS,
			Timestamp:                   pe.Timestamp,
			Source:                      pe.Source,
			Protocol:                    pe.Protocol,
			Role:                        truncateProxyLogText(safeRole, maxProxyLogRoleBytes),
			Decision:                    pe.Decision,
			Strategy:                    pe.Strategy,
			ValidationMethod:            pe.ValidationMethod,
			UpstreamStatus:              pe.UpstreamStatus,
			ElapsedMs:                   pe.ElapsedMs,
			CacheHit:                    pe.CacheHit,
			Redacted:                    pe.Redacted,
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
			ReasonLabel:                 pe.ReasonLabel,
			ReasonDetail:                pe.ReasonDetail,
			BlockReasons:                pe.BlockReasons,
			WhyAdopted:                  pe.WhyAdopted,
			Stages:                      pe.Stages,
			Metering:                    pe.Metering,
			Original:                    origText,
			Compiled:                    compText,
		})
	}

	auditHistory.mu.Lock()
	defer auditHistory.mu.Unlock()
	auditHistory.resetLocked()

	var prevTS int64
	for _, entry := range prepared {
		entry.Original, entry.origHash = auditHistory.internBlobLocked(entry.Original)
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
			entry.Compiled, entry.compHash = auditHistory.internBlobLocked(entry.Compiled)
		}
		if oldIdx, dup := auditHistory.idIndex[entry.ID]; dup && oldIdx >= auditHistory.head && oldIdx < len(auditHistory.entries) {
			auditHistory.releaseEntryBlobsLocked(auditHistory.entries[oldIdx])
			auditHistory.entries[oldIdx] = entry
			auditHistory.outOfOrderTS = true
		} else {
			idx := len(auditHistory.entries)
			auditHistory.entries = append(auditHistory.entries, entry)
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
	doc := persistedAuditHistoryFile{
		SchemaVersion: auditHistorySchemaVersion,
		Blobs:         make(map[string]string, len(auditHistory.blobs)),
		Entries:       make([]persistedAuditEntry, 0, active),
	}
	for hash, ref := range auditHistory.blobs {
		if ref != nil && ref.refs > 0 {
			doc.Blobs[hash] = ref.text
		}
	}
	for i := len(auditHistory.entries) - 1; i >= auditHistory.head; i-- {
		e := &auditHistory.entries[i]
		origHash := e.origHash
		if origHash == "" && e.Original != "" {
			origHash = sha256Hex(e.Original)
			doc.Blobs[origHash] = e.Original
		}
		compHash := e.compHash
		if compHash == "" && e.Compiled != "" {
			if e.Compiled == e.Original && origHash != "" {
				compHash = origHash
			} else {
				compHash = sha256Hex(e.Compiled)
				doc.Blobs[compHash] = e.Compiled
			}
		}
		var domainsCopy []string
		if len(e.Domains) > 0 {
			domainsCopy = append([]string(nil), e.Domains...)
		}
		doc.Entries = append(doc.Entries, persistedAuditEntry{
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
			Domains:                     domainsCopy,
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
			BlockReasons:                append([]telemetry.BlockReason(nil), e.BlockReasons...),
			WhyAdopted:                  append([]string(nil), e.WhyAdopted...),
			Stages:                      append([]telemetry.StageTiming(nil), e.Stages...),
			Metering:                    e.Metering,
			OrigHash:                    origHash,
			CompHash:                    compHash,
		})
	}
	snapSeq := auditHistory.dirtySeq
	auditHistory.mu.RUnlock()

	data, err := json.Marshal(doc)
	if err != nil {
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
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
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		recordPersistenceWrite("audit_history_save", false, err)
		return false, err
	}
	if err := f.Chmod(0600); err != nil {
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
