package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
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
	maxProxyLogTextBytes          = 64 * 1024
	maxProxyLogRoleBytes          = 128
	defaultMaxProxyLogsBytes      = 8 * 1024 * 1024
	minProxyLogsBytes             = 256 * 1024
	maxProxyLogsBytesCap          = 128 * 1024 * 1024
	minProxyLogsEntries           = 20
	maxProxyLogsEntriesCap        = 2000
	evictedProxyLogPreviewBytes   = 512
	proxyLogSummaryInlineMaxBytes = 256
	proxyLogEvictedNotice         = "\n...[已自动回收旧记录全文以控制内存]"
)

type proxyLogTextRef struct {
	text string
	refs int
}

var (
	proxyLogsMaxEntries  = clampInt(envPositiveInt("BABEL_PROXY_LOG_MAX_ENTRIES", maxLogs), minProxyLogsEntries, maxProxyLogsEntriesCap)
	proxyLogsMaxBytes    = int64(clampInt(envPositiveInt("BABEL_PROXY_LOG_MAX_BYTES", defaultMaxProxyLogsBytes), minProxyLogsBytes, maxProxyLogsBytesCap))
	proxyLogsBacking     []ProxyLog
	proxyLogsHead        int
	proxyLogTextPool     = make(map[string]*proxyLogTextRef)
	proxyLogUniqueBytes  int64
	proxyLogEvictedTotal int64
)

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func resetProxyLogPoolLocked() {
	proxyLogTextPool = make(map[string]*proxyLogTextRef)
	proxyLogUniqueBytes = 0
	proxyLogEvictedTotal = 0
}

func rebuildProxyLogPoolLocked() {
	resetProxyLogPoolLocked()
	for i := range proxyLogs {
		proxyLogs[i].Original, proxyLogs[i].origHash = internProxyLogTextLocked(proxyLogs[i].Original)
		if proxyLogs[i].Compiled == proxyLogs[i].Original {
			proxyLogs[i].Compiled = proxyLogs[i].Original
			proxyLogs[i].compHash = ""
			if proxyLogs[i].origHash != "" {
				if ref := proxyLogTextPool[proxyLogs[i].origHash]; ref != nil {
					ref.refs++
					proxyLogs[i].compHash = proxyLogs[i].origHash
				}
			}
		} else {
			proxyLogs[i].Compiled, proxyLogs[i].compHash = internProxyLogTextLocked(proxyLogs[i].Compiled)
		}
		if proxyLogs[i].BodyEvicted {
			proxyLogEvictedTotal++
		}
	}
}

func proxyLogTextHash(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256SumString(s)
	return hex.EncodeToString(sum[:])
}

func internProxyLogTextWithHashLocked(s, hash string) (string, string) {
	if s == "" {
		return "", ""
	}
	if hash == "" {
		hash = proxyLogTextHash(s)
	}
	if ref, ok := proxyLogTextPool[hash]; ok && ref.text == s {
		ref.refs++
		return ref.text, hash
	}
	// Extremely unlikely hash collision guard: do not share mismatched content.
	if _, exists := proxyLogTextPool[hash]; exists {
		return s, ""
	}
	proxyLogTextPool[hash] = &proxyLogTextRef{text: s, refs: 1}
	proxyLogUniqueBytes += int64(len(s))
	return s, hash
}

func internProxyLogTextLocked(s string) (string, string) {
	return internProxyLogTextWithHashLocked(s, "")
}

func releaseProxyLogTextLocked(hash string) {
	if hash == "" {
		return
	}
	ref, ok := proxyLogTextPool[hash]
	if !ok {
		return
	}
	ref.refs--
	if ref.refs <= 0 {
		delete(proxyLogTextPool, hash)
		proxyLogUniqueBytes -= int64(len(ref.text))
		if proxyLogUniqueBytes < 0 {
			proxyLogUniqueBytes = 0
		}
	}
}

func releaseProxyLogEntryLocked(entry ProxyLog) {
	releaseProxyLogTextLocked(entry.origHash)
	releaseProxyLogTextLocked(entry.compHash)
}

func truncateProxyLogPreview(s string, maxBytes int, suffix string) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

func proxyLogHasExclusiveLargeBodyLocked(entry ProxyLog) bool {
	if entry.origHash != "" && len(entry.Original) > evictedProxyLogPreviewBytes {
		if ref := proxyLogTextPool[entry.origHash]; ref != nil {
			needed := 1
			if entry.compHash == entry.origHash {
				needed = 2
			}
			if ref.refs <= needed {
				return true
			}
		}
	}
	if entry.compHash != "" && entry.compHash != entry.origHash && len(entry.Compiled) > evictedProxyLogPreviewBytes {
		if ref := proxyLogTextPool[entry.compHash]; ref != nil && ref.refs <= 1 {
			return true
		}
	}
	return false
}

func evictProxyLogBodyLocked(entry *ProxyLog) {
	origPreview := truncateProxyLogPreview(entry.Original, evictedProxyLogPreviewBytes, proxyLogEvictedNotice)
	compPreview := origPreview
	if entry.Compiled != entry.Original {
		compPreview = truncateProxyLogPreview(entry.Compiled, evictedProxyLogPreviewBytes, proxyLogEvictedNotice)
	}
	releaseProxyLogEntryLocked(*entry)
	entry.Original, entry.origHash = internProxyLogTextLocked(origPreview)
	if compPreview == origPreview {
		entry.Compiled = entry.Original
		entry.compHash = ""
		if entry.origHash != "" {
			if ref := proxyLogTextPool[entry.origHash]; ref != nil {
				ref.refs++
				entry.compHash = entry.origHash
			}
		}
	} else {
		entry.Compiled, entry.compHash = internProxyLogTextLocked(compPreview)
	}
	entry.BodyEvicted = true
	proxyLogEvictedTotal++
}

func enforceProxyLogMemoryBudgetLocked() {
	limit := proxyLogsMaxBytes
	if limit <= 0 || proxyLogUniqueBytes <= limit {
		return
	}
	// Pass 1: evict oldest entries holding exclusive large bodies so RAM drops immediately
	// without needlessly fragmenting shared strings still referenced by newer turns.
	for i := len(proxyLogs) - 1; i >= 1 && proxyLogUniqueBytes > limit; i-- {
		if proxyLogs[i].BodyEvicted || !proxyLogHasExclusiveLargeBodyLocked(proxyLogs[i]) {
			continue
		}
		evictProxyLogBodyLocked(&proxyLogs[i])
	}
	// Pass 2: if shared blobs across many older turns still exceed the cap, evict oldest
	// remaining large bodies until all references to old blobs drop to zero.
	for i := len(proxyLogs) - 1; i >= 1 && proxyLogUniqueBytes > limit; i-- {
		if proxyLogs[i].BodyEvicted {
			continue
		}
		if len(proxyLogs[i].Original) <= evictedProxyLogPreviewBytes && len(proxyLogs[i].Compiled) <= evictedProxyLogPreviewBytes {
			continue
		}
		evictProxyLogBodyLocked(&proxyLogs[i])
	}
}

func proxyLogStorageSnapshotLocked() map[string]any {
	var logicalBytes int64
	var evictedCount int64
	for i := range proxyLogs {
		logicalBytes += int64(len(proxyLogs[i].Original) + len(proxyLogs[i].Compiled))
		if proxyLogs[i].BodyEvicted {
			evictedCount++
		}
	}
	uniqueBytes := proxyLogUniqueBytes
	if len(proxyLogs) == 0 {
		uniqueBytes = 0
	}
	dedupSaved := logicalBytes - uniqueBytes
	if dedupSaved < 0 {
		dedupSaved = 0
	}
	return map[string]any{
		"entries":           len(proxyLogs),
		"max_entries":       proxyLogsMaxEntries,
		"unique_bytes":      uniqueBytes,
		"logical_bytes":     logicalBytes,
		"dedup_saved_bytes": dedupSaved,
		"max_bytes":         proxyLogsMaxBytes,
		"evicted_bodies":    evictedCount,
	}
}

func proxyLogStorageSnapshot() map[string]any {
	logsMutex.RLock()
	defer logsMutex.RUnlock()
	return proxyLogStorageSnapshotLocked()
}

func matchesProxyLogFilter(item *ProxyLog, filter, queryLower string) bool {
	return matchesProxyLogFilterWithProtocol(item, filter, "", queryLower)
}

func matchesProxyLogFilterWithProtocol(item *ProxyLog, filter, protocolFilter, queryLower string) bool {
	if !protocol.MatchesFilter(item.Protocol, protocolFilter) {
		return false
	}
	switch filter {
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
	case "upstream_error":
		if item.Decision != "upstream_error" && item.Decision != "canceled" {
			return false
		}
	case "system_tools":
		if item.Role != "system" && item.Role != "developer" && !strings.HasPrefix(item.Role, "tool:") {
			return false
		}
	}
	if queryLower != "" {
		compDifferent := item.Compiled != item.Original
		if !containsASCIIFold(item.Role, queryLower) &&
			!containsASCIIFold(item.Decision, queryLower) &&
			!containsASCIIFold(item.Reason, queryLower) &&
			!containsASCIIFold(item.ReasonLabel, queryLower) &&
			!containsASCIIFold(item.Protocol, queryLower) &&
			!containsASCIIFold(item.ClientName, queryLower) &&
			!containsASCIIFold(item.UpstreamModel, queryLower) &&
			!containsASCIIFold(item.Original, queryLower) &&
			!(compDifferent && containsASCIIFold(item.Compiled, queryLower)) {
			// Fallback for non-ASCII case folding (e.g. CJK or accented chars).
			if isASCII(queryLower) ||
				(!strings.Contains(strings.ToLower(item.Role), queryLower) &&
					!strings.Contains(strings.ToLower(item.Decision), queryLower) &&
					!strings.Contains(strings.ToLower(item.Reason), queryLower) &&
					!strings.Contains(strings.ToLower(item.ReasonLabel), queryLower) &&
					!strings.Contains(strings.ToLower(item.Protocol), queryLower) &&
					!strings.Contains(strings.ToLower(item.ClientName), queryLower) &&
					!strings.Contains(strings.ToLower(item.UpstreamModel), queryLower) &&
					!strings.Contains(strings.ToLower(item.Original), queryLower) &&
					!(compDifferent && strings.Contains(strings.ToLower(item.Compiled), queryLower))) {
				return false
			}
		}
	}
	return true
}

func summarizeProxyLog(item ProxyLog) ProxyLog {
	if item.OriginalChars == 0 && item.Original != "" {
		item.OriginalChars = utf8.RuneCountInString(item.Original)
	}
	if item.CompiledChars == 0 && item.Compiled != "" {
		item.CompiledChars = utf8.RuneCountInString(item.Compiled)
	}
	if len(item.Original) > proxyLogSummaryInlineMaxBytes || len(item.Compiled) > proxyLogSummaryInlineMaxBytes {
		item.Original = ""
		item.Compiled = ""
		item.TextOmitted = true
	}
	return item
}

func queryProxyLogs(filter, query string, page, pageSize int, summary bool) ([]ProxyLog, map[string]any, map[string]any) {
	return queryProxyLogsWithProtocol(filter, "", query, page, pageSize, summary)
}

func queryProxyLogsWithProtocol(filter, protocolFilter, query string, page, pageSize int, summary bool) ([]ProxyLog, map[string]any, map[string]any) {
	pageSize = clampInt(pageSize, 1, 100)
	queryLower := strings.ToLower(strings.TrimSpace(query))
	filter = strings.TrimSpace(filter)
	protocolFilter = strings.TrimSpace(protocolFilter)

	logsMutex.RLock()
	defer logsMutex.RUnlock()

	totalLogs := len(proxyLogs)
	var stackIdx [64]int
	matchedIdx := stackIdx[:0]
	for i := range proxyLogs {
		if matchesProxyLogFilterWithProtocol(&proxyLogs[i], filter, protocolFilter, queryLower) {
			matchedIdx = append(matchedIdx, i)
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
	items := make([]ProxyLog, 0, end-start)
	for _, idx := range matchedIdx[start:end] {
		item := proxyLogs[idx]
		if summary {
			item = summarizeProxyLog(item)
		}
		items = append(items, item)
	}
	pagination := map[string]any{
		"page":           page,
		"page_size":      pageSize,
		"total_logs":     totalLogs,
		"filtered_total": filteredTotal,
		"total_pages":    totalPages,
	}
	return items, pagination, proxyLogStorageSnapshotLocked()
}

func findProxyLogByID(id string) (ProxyLog, bool) {
	logsMutex.RLock()
	defer logsMutex.RUnlock()
	for i := range proxyLogs {
		if proxyLogs[i].ID == id {
			return proxyLogs[i], true
		}
	}
	return ProxyLog{}, false
}

const proxyLogTruncSuffix = "\n...[truncated]"

func truncateProxyLogText(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(proxyLogTruncSuffix) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(proxyLogTruncSuffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + proxyLogTruncSuffix
}

var (
	proxyLogSequence        atomic.Uint64
	proxyTerminalLogEnabled atomic.Bool
	proxyTerminalLogMu      sync.Mutex
	proxyTerminalLogWriter  io.Writer = os.Stdout
)

func formatProxyTerminalLog(ts, protocol, babelStatus string, compileMS int64, origTokens, savedTokens, blocksCount, upstreamCode int, totalMS int64) string {
	var detail string
	if origTokens > 0 && savedTokens > 0 {
		pct := float64(savedTokens) * 100.0 / float64(origTokens)
		if babelStatus == "dry-run-hit" {
			detail = fmt.Sprintf("potential=%d tok (-%.1f%%)", savedTokens, pct)
		} else {
			detail = fmt.Sprintf("saved=%d->%d (-%.1f%%)", origTokens, origTokens-savedTokens, pct)
		}
	} else if blocksCount > 0 {
		detail = fmt.Sprintf("blocks=%d", blocksCount)
	}
	if detail != "" {
		return fmt.Sprintf("[%s] PROXY %s status=%s compile=%dms %s upstream=%d total=%dms\n",
			ts, protocol, babelStatus, compileMS, detail, upstreamCode, totalMS)
	}
	return fmt.Sprintf("[%s] PROXY %s status=%s compile=%dms upstream=%d total=%dms\n",
		ts, protocol, babelStatus, compileMS, upstreamCode, totalMS)
}

func emitProxyTerminalLog(protocol, babelStatus string, compileMS int64, origTokens, savedTokens, blocksCount, upstreamCode int, totalMS int64) {
	if !proxyTerminalLogEnabled.Load() {
		return
	}
	line := formatProxyTerminalLog(time.Now().Format("15:04:05"), protocol, babelStatus, compileMS, origTokens, savedTokens, blocksCount, upstreamCode, totalMS)
	proxyTerminalLogMu.Lock()
	w := proxyTerminalLogWriter
	if w != nil {
		_, _ = io.WriteString(w, line)
	}
	proxyTerminalLogMu.Unlock()
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// asciiLowerFreqRank ranks lowercase ASCII letters 'a'..'z' from rarest (1) to
// most common (26) in English/JSON logs so containsASCIIFold anchors SIMD IndexByte
// scans on the lowest-frequency byte in the query.
var asciiLowerFreqRank = [26]uint8{
	24, // a
	9,  // b
	16, // c
	15, // d
	26, // e
	10, // f
	11, // g
	14, // h
	22, // i
	3,  // j
	6,  // k
	17, // l
	13, // m
	20, // n
	23, // o
	12, // p
	2,  // q
	18, // r
	21, // s
	25, // t
	14, // u
	5,  // v
	7,  // w
	4,  // x
	8,  // y
	1,  // z
}

func matchASCIIFoldAt(s string, start int, lowerNeedle string) bool {
	for j := 0; j < len(lowerNeedle); j++ {
		c := s[start+j]
		if c >= 'A' && c <= 'Z' {
			c |= 0x20
		}
		if c != lowerNeedle[j] {
			return false
		}
	}
	return true
}

func containsASCIIFold(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	if n == 1 {
		b := lowerNeedle[0]
		if b >= 'A' && b <= 'Z' {
			return false
		}
		if b >= 'a' && b <= 'z' {
			return strings.IndexByte(s, b) >= 0 || strings.IndexByte(s, b-0x20) >= 0
		}
		return strings.IndexByte(s, b) >= 0
	}

	bestIdx := 0
	bestRank := uint8(255)
	for j := 0; j < n; j++ {
		b := lowerNeedle[j]
		if b >= 'A' && b <= 'Z' {
			return false
		}
		var rank uint8
		if b >= 'a' && b <= 'z' {
			rank = asciiLowerFreqRank[b-'a']
		} else if b == ' ' {
			rank = 20
		} else {
			rank = 0
		}
		if rank < bestRank {
			bestRank = rank
			bestIdx = j
		}
	}

	win := s[bestIdx : len(s)-n+1+bestIdx]
	target := lowerNeedle[bestIdx]
	if target < 'a' || target > 'z' {
		pos := 0
		for {
			rel := strings.IndexByte(win[pos:], target)
			if rel < 0 {
				return false
			}
			idx := pos + rel
			if matchASCIIFoldAt(s, idx, lowerNeedle) {
				return true
			}
			pos = idx + 1
			if pos >= len(win) {
				return false
			}
		}
	}

	lo := target
	hi := target - 0x20
	nextLo := strings.IndexByte(win, lo)
	nextHi := strings.IndexByte(win, hi)
	for {
		var idx int
		if nextLo < 0 {
			if nextHi < 0 {
				return false
			}
			idx = nextHi
		} else if nextHi < 0 || nextLo < nextHi {
			idx = nextLo
		} else {
			idx = nextHi
		}
		if matchASCIIFoldAt(s, idx, lowerNeedle) {
			return true
		}
		pos := idx + 1
		if pos >= len(win) {
			return false
		}
		if nextLo >= 0 && nextLo < pos {
			if rel := strings.IndexByte(win[pos:], lo); rel >= 0 {
				nextLo = pos + rel
			} else {
				nextLo = -1
			}
		}
		if nextHi >= 0 && nextHi < pos {
			if rel := strings.IndexByte(win[pos:], hi); rel >= 0 {
				nextHi = pos + rel
			} else {
				nextHi = -1
			}
		}
	}
}

func hasASCIIFoldSuffix(s, lowerSuffix string) bool {
	if len(s) < len(lowerSuffix) {
		return false
	}
	off := len(s) - len(lowerSuffix)
	for i := 0; i < len(lowerSuffix); i++ {
		c := s[off+i]
		if c >= 'A' && c <= 'Z' {
			c |= 0x20
		}
		if c != lowerSuffix[i] {
			return false
		}
	}
	return true
}

func isSKTokenChar(b byte) bool {
	return isASCIIIdentifier(b) || b == '-'
}

func isBearerTokenChar(b byte) bool {
	return isASCIIIdentifier(b) || b == '.' || b == '-' || b == '+' || b == '/' || b == '='
}

func isAssignSecretValueChar(b byte) bool {
	if isASCIIIdentifier(b) {
		return true
	}
	switch b {
	case '.', '-', '+', '/', '=', '!', '@', '#', '$', '%', '^', '&', '*':
		return true
	}
	return false
}

// unicodeFoldASCIILetterWidth matches the two non-ASCII runes that Go RE2's (?i)[a-zA-Z]
// case-folds to ASCII letters: U+017F ('ſ', \xc5\xbf -> 's') and U+212A ('K', \xe2\x84\xaa -> 'k').
func unicodeFoldASCIILetterWidth(s string, p int) int {
	switch s[p] {
	case 0xc5:
		if p+1 < len(s) && s[p+1] == 0xbf {
			return 2
		}
	case 0xe2:
		if p+2 < len(s) && s[p+1] == 0x84 && s[p+2] == 0xaa {
			return 3
		}
	}
	return 0
}

func hasSKSecretCandidate(s string) bool {
	if len(s) < 19 {
		return false
	}
	for off := 0; off+19 <= len(s); {
		idx := strings.Index(s[off:], "sk-")
		if idx < 0 {
			return false
		}
		pos := off + idx
		if (pos == 0 || !isASCIIIdentifier(s[pos-1])) && pos+19 <= len(s) {
			ok := true
			for k := pos + 3; k < pos+19; k++ {
				if !isSKTokenChar(s[k]) {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
		off = pos + 3
	}
	return false
}

func hasGitHubSecretCandidate(s string) bool {
	if len(s) < 24 {
		return false
	}
	for off := 0; off+24 <= len(s); {
		idx := strings.Index(s[off:], "gh")
		if idx < 0 {
			return false
		}
		pos := off + idx
		if pos+24 <= len(s) && (pos == 0 || !isASCIIIdentifier(s[pos-1])) && s[pos+3] == '_' {
			switch s[pos+2] {
			case 'p', 'o', 'u', 's', 'r':
				return true
			}
		}
		off = pos + 2
	}
	return false
}

func hasQueryKeySecretCandidate(s string) bool {
	if len(s) < 6 {
		return false
	}
	for off := 0; off < len(s); {
		idx := strings.IndexByte(s[off:], '=')
		if idx < 0 {
			return false
		}
		eq := off + idx
		if eq+1 < len(s) && s[eq+1] != '&' && s[eq+1] != '"' && s[eq+1] != '\'' && !isRE2Space(s[eq+1]) {
			if eq >= 4 && (s[eq-4] == '?' || s[eq-4] == '&') &&
				(s[eq-3]|0x20) == 'k' && (s[eq-2]|0x20) == 'e' && (s[eq-1]|0x20) == 'y' {
				return true
			}
			if eq >= 6 && (s[eq-6] == '?' || s[eq-6] == '&') &&
				s[eq-5] == 0xe2 && s[eq-4] == 0x84 && s[eq-3] == 0xaa &&
				(s[eq-2]|0x20) == 'e' && (s[eq-1]|0x20) == 'y' {
				return true
			}
		}
		off = eq + 1
	}
	return false
}

func hasBearerSecretCandidate(s string) bool {
	const minLen = 6 + 1 + 12
	if len(s) < minLen {
		return false
	}
	limit := len(s) - minLen
	for i := 0; i <= limit; {
		last := s[i+5] | 0x20
		if last != 'r' {
			switch last {
			case 'b':
				i += 5
			case 'e':
				i += 1
			case 'a':
				i += 3
			default:
				i += 6
			}
			continue
		}
		if (s[i]|0x20) == 'b' && (s[i+1]|0x20) == 'e' && (s[i+2]|0x20) == 'a' &&
			(s[i+3]|0x20) == 'r' && (s[i+4]|0x20) == 'e' &&
			(i == 0 || !isASCIIIdentifier(s[i-1])) {
			p := i + 6
			if isRE2Space(s[p]) {
				for p < len(s) && isRE2Space(s[p]) {
					p++
				}
				valCount := 0
				for p < len(s) {
					step := 0
					if isBearerTokenChar(s[p]) {
						step = 1
					} else if s[p] >= 0x80 {
						step = unicodeFoldASCIILetterWidth(s, p)
					}
					if step == 0 {
						break
					}
					valCount++
					if valCount >= 12 {
						return true
					}
					p += step
				}
			}
		}
		i += 2
	}
	return false
}

func hasAssignKeywordSuffix(s string) bool {
	n := len(s)
	if n < 3 {
		return false
	}
	switch s[n-1] | 0x20 {
	case 'y':
		if n >= 6 && (s[n-3]|0x20) == 'k' && (s[n-2]|0x20) == 'e' {
			base := n - 3
			if base > 0 && (s[base-1] == '_' || s[base-1] == '-') {
				base--
			}
			if hasASCIIFoldSuffix(s[:base], "api") || hasASCIIFoldSuffix(s[:base], "secret") {
				return true
			}
		}
	case 't':
		if n >= 12 && hasASCIIFoldSuffix(s, "secret") {
			base := n - 6
			if base > 0 && (s[base-1] == '_' || s[base-1] == '-') {
				base--
			}
			if hasASCIIFoldSuffix(s[:base], "client") {
				return true
			}
		}
	case 'd':
		if hasASCIIFoldSuffix(s, "pwd") || hasASCIIFoldSuffix(s, "passwd") || hasASCIIFoldSuffix(s, "password") {
			return true
		}
	case 'n':
		if n >= 9 && hasASCIIFoldSuffix(s, "token") {
			base := n - 5
			if base > 0 && (s[base-1] == '_' || s[base-1] == '-') {
				base--
			}
			if hasASCIIFoldSuffix(s[:base], "access") || hasASCIIFoldSuffix(s[:base], "auth") || hasASCIIFoldSuffix(s[:base], "refresh") {
				return true
			}
		}
	default:
		return false
	}
	winStart := n - 18
	if winStart < 0 {
		winStart = 0
	}
	win := s[winStart:n]
	return strings.Contains(win, "\u212a") || strings.Contains(win, "\u017f")
}

func hasAssignSecretCandidate(s string) bool {
	if len(s) < 10 {
		return false
	}
	nextColon := strings.IndexByte(s, ':')
	nextEq := strings.IndexByte(s, '=')
	if nextColon < 0 && nextEq < 0 {
		return false
	}
	prevSep := -1
	for nextColon >= 0 || nextEq >= 0 {
		var sep int
		if nextColon >= 0 && (nextEq < 0 || nextColon < nextEq) {
			sep = nextColon
			if idx := strings.IndexByte(s[sep+1:], ':'); idx >= 0 {
				nextColon = sep + 1 + idx
			} else {
				nextColon = -1
			}
		} else {
			sep = nextEq
			if idx := strings.IndexByte(s[sep+1:], '='); idx >= 0 {
				nextEq = sep + 1 + idx
			} else {
				nextEq = -1
			}
		}

		p := sep + 1
		for p < len(s) && isRE2Space(s[p]) {
			p++
		}
		if p < len(s) && (s[p] == '"' || s[p] == '\'') {
			p++
		}
		valLen := 0
		for p < len(s) {
			step := 0
			if isAssignSecretValueChar(s[p]) {
				step = 1
			} else if s[p] >= 0x80 {
				step = unicodeFoldASCIILetterWidth(s, p)
			}
			if step == 0 {
				break
			}
			valLen++
			if valLen >= 6 {
				break
			}
			p += step
		}
		if valLen >= 6 {
			kwEnd := sep
			for kwEnd > prevSep+1 && isRE2Space(s[kwEnd-1]) {
				kwEnd--
			}
			if kwEnd > prevSep+1 && (s[kwEnd-1] == '"' || s[kwEnd-1] == '\'') {
				kwEnd--
				for kwEnd > prevSep+1 && isRE2Space(s[kwEnd-1]) {
					kwEnd--
				}
			}
			if kwEnd >= 3 && hasAssignKeywordSuffix(s[:kwEnd]) {
				return true
			}
		}
		prevSep = sep
	}
	return false
}

var secretPatterns = []struct {
	re         *regexp.Regexp
	repl       string
	maybeMatch func(string) bool
}{
	{
		re:         regexp.MustCompile(`\bsk-(?:ant-|proj-)?[a-zA-Z0-9_-]{16,}\b`),
		repl:       `sk-***[REDACTED]`,
		maybeMatch: hasSKSecretCandidate,
	},
	{
		re:         regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		repl:       `AKIA***[REDACTED]`,
		maybeMatch: func(s string) bool { return len(s) >= 20 && strings.Contains(s, "AKIA") },
	},
	{
		re:         regexp.MustCompile(`\bgh[pousr]_[a-zA-Z0-9]{20,}\b`),
		repl:       `gh*_***[REDACTED]`,
		maybeMatch: hasGitHubSecretCandidate,
	},
	{
		re:         regexp.MustCompile(`\beyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\b`),
		repl:       `eyJ***[JWT_REDACTED]`,
		maybeMatch: func(s string) bool { return len(s) >= 35 && strings.Contains(s, "eyJ") && strings.Contains(s, ".") },
	},
	{
		re:         regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}\b`),
		repl:       `AIza***[REDACTED]`,
		maybeMatch: func(s string) bool { return len(s) >= 24 && strings.Contains(s, "AIza") },
	},
	{
		re:         regexp.MustCompile(`(?i)([?&]key=)[^&\s"']+`),
		repl:       `${1}***[REDACTED]`,
		maybeMatch: hasQueryKeySecretCandidate,
	},
	{
		re:         regexp.MustCompile(`(?i)(\bBearer\s+)[a-zA-Z0-9._\-+/=]{12,}`),
		repl:       `${1}***[REDACTED]`,
		maybeMatch: hasBearerSecretCandidate,
	},
	{
		re:         regexp.MustCompile(`(?i)((?:api[_-]?key|secret[_-]?key|client[_-]?secret|password|passwd|pwd|access[_-]?token|auth[_-]?token|refresh[_-]?token)\s*["']?\s*[:=]\s*["']?)[a-zA-Z0-9._\-+/=!@#$%^&*]{6,}(["']?)`),
		repl:       `${1}***[REDACTED]${2}`,
		maybeMatch: hasAssignSecretCandidate,
	},
}

func hasURLUserinfoSecretCandidate(s string) bool {
	if len(s) < 5 {
		return false
	}
	for off := 0; off+5 <= len(s); {
		idx := strings.Index(s[off:], "://")
		if idx < 0 {
			return false
		}
		p := off + idx + 3
		hasUserinfo := false
		for p < len(s) {
			b := s[p]
			if b == '@' {
				if hasUserinfo {
					return true
				}
				break
			}
			if b == '/' || b == '"' || b == '\'' || isRE2Space(b) {
				break
			}
			hasUserinfo = true
			p++
		}
		off = off + idx + 3
	}
	return false
}

func isGeminiQueryParamChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '-'
}

func matchesGeminiQueryParamASCII(p string) bool {
	switch len(p) {
	case 3:
		return strings.EqualFold(p, "key") || strings.EqualFold(p, "sig")
	case 4:
		return strings.EqualFold(p, "auth")
	case 5:
		return strings.EqualFold(p, "token")
	case 6:
		return strings.EqualFold(p, "apikey") || strings.EqualFold(p, "secret")
	case 7:
		return strings.EqualFold(p, "api_key") || strings.EqualFold(p, "api-key")
	case 8:
		return strings.EqualFold(p, "password")
	case 9:
		return strings.EqualFold(p, "signature") || strings.EqualFold(p, "x-api-key")
	case 10:
		return strings.EqualFold(p, "credential")
	case 12:
		return strings.EqualFold(p, "access_token")
	case 13:
		return strings.EqualFold(p, "authorization")
	case 14:
		return strings.EqualFold(p, "x-goog-api-key")
	}
	return false
}

func hasGeminiQuerySecretCandidate(s string) bool {
	if len(s) < 6 {
		return false
	}
	for off := 0; off < len(s); {
		idx := strings.IndexByte(s[off:], '=')
		if idx < 0 {
			return false
		}
		eq := off + idx
		if eq >= 4 && eq+1 < len(s) {
			next := s[eq+1]
			if next != '&' && next != '"' && next != '\'' && !isRE2Space(next) {
				minStart := eq - 22
				if minStart < 0 {
					minStart = 0
				}
				sawNonASCII := false
				for q := eq - 1; q >= minStart; q-- {
					b := s[q]
					if b == '?' || b == '&' {
						if sawNonASCII {
							return true
						}
						if matchesGeminiQueryParamASCII(s[q+1 : eq]) {
							return true
						}
						break
					}
					if b >= 0x80 {
						sawNonASCII = true
						continue
					}
					if !isGeminiQueryParamChar(b) {
						break
					}
				}
			}
		}
		off = eq + 1
	}
	return false
}

func redactURLQuerySecretFast(raw string) string {
	res := raw
	if hasURLUserinfoSecretCandidate(res) {
		res = urlUserinfoSecretRE.ReplaceAllString(res, `${1}***[REDACTED]@`)
	}
	if hasGeminiQuerySecretCandidate(res) {
		res = geminiQuerySecretRE.ReplaceAllString(res, `${1}***[REDACTED]`)
	}
	return res
}

func redactSecrets(text string) string {
	if len(text) < 6 {
		return text
	}
	res := text
	for _, p := range secretPatterns {
		if p.maybeMatch != nil && !p.maybeMatch(res) {
			continue
		}
		res = p.re.ReplaceAllString(res, p.repl)
	}
	return res
}

// 服务端模式下把 6 条密钥正则的扫描与上游用量回填串行丢到单个后台 goroutine，
// 既避免热路径同步跑正则，又保证用量更新严格排在日志写入之后不发生竞态；
// 单测与 CLI 仍是同步脱敏，日志可见性与既有断言不变。
type proxyLogEventKind int

const (
	proxyLogEventAppend proxyLogEventKind = iota
	proxyLogEventUsage
	proxyLogEventOutcome
	proxyLogEventClear
	proxyLogEventBarrier
)

// preRedactedProxyLogBody certifies that an immutable warm log body pair
// (origText, compText) has already passed full redactSecrets+redactURLQuerySecretFast
// followed by maxProxyLogTextBytes truncation, along with its exact SHA-256 hashes,
// rune counts, and whether redaction altered either raw string.
type preRedactedProxyLogBody struct {
	origText    string
	origHash    string
	origChars   int
	compText    string
	compHash    string
	compChars   int
	bodyChanged bool
}

func (p *preRedactedProxyLogBody) matchesEntry(entry *ProxyLog) bool {
	return p != nil && entry != nil &&
		entry.Original == p.origText &&
		entry.Compiled == p.compText &&
		len(entry.Original) <= maxProxyLogTextBytes &&
		len(entry.Compiled) <= maxProxyLogTextBytes
}

type proxyLogEvent struct {
	kind            proxyLogEventKind
	entry           ProxyLog
	preRedactedBody *preRedactedProxyLogBody
	logIDs          []string
	estOrigTotal    int
	estCompTotal    int
	upstreamUsage   proxyUpstreamUsage
	outcomeDecision string
	outcomeNote     string
	outcomeStatus   int
	reservedBytes   int64
	done            chan struct{}
}

var (
	logRedactAsync atomic.Bool
	logRedactQueue chan proxyLogEvent
	logRedactOnce  sync.Once
)

const maxAsyncLogQueueBytes = 16 * 1024 * 1024

var (
	logRedactQueueBytes atomic.Int64
)

func approxProxyLogEventBytes(entry ProxyLog) int64 {
	return int64(len(entry.Original) + len(entry.Compiled) + len(entry.Reason) + len(entry.Role) + len(entry.Ratio))
}

func approxProxyLogIDsBytes(logIDs []string, note string) int64 {
	total := int64(len(note))
	for _, id := range logIDs {
		total += int64(len(id)) + 16
	}
	return total
}

func startAsyncLogRedaction() {
	logRedactOnce.Do(func() {
		logRedactQueue = make(chan proxyLogEvent, 2048)
		go func() {
			for ev := range logRedactQueue {
				if ev.reservedBytes > 0 {
					logRedactQueueBytes.Add(-ev.reservedBytes)
				}
				switch ev.kind {
				case proxyLogEventAppend:
					redacted, didRedact, usedPreBody := redactProxyLogWithPreRedactedBodyChecked(ev.entry, ev.preRedactedBody)
					var preBody *preRedactedProxyLogBody
					if usedPreBody {
						preBody = ev.preRedactedBody
					}
					insertProxyLogWithPreRedactedBody(redacted, didRedact, preBody)
				case proxyLogEventUsage:
					applyUpstreamUsageSync(ev.logIDs, ev.estOrigTotal, ev.estCompTotal, ev.upstreamUsage)
				case proxyLogEventOutcome:
					markProxyLogsUpstreamOutcomeWithStatusSync(ev.logIDs, ev.outcomeDecision, ev.outcomeNote, ev.outcomeStatus)
				case proxyLogEventClear:
					logsMutex.Lock()
					resetProxyLogsStorageLocked()
					logsMutex.Unlock()
					if ev.done != nil {
						close(ev.done)
					}
				case proxyLogEventBarrier:
					if ev.done != nil {
						close(ev.done)
					}
				}
			}
		}()
	})
	logRedactAsync.Store(true)
}

func resetProxyLogsStorageLocked() {
	proxyLogs = nil
	proxyLogsBacking = nil
	proxyLogsHead = 0
	resetProxyLogPoolLocked()
	pendingLogOutcomes = map[string]pendingLogOutcome{}
	pendingLogOutcomeOrder = nil
	pendingLogUsage = map[string]pendingLogUsageUpdate{}
	pendingLogUsageOrder = nil
	pendingLogInspectors = map[string]inspectorUpdatePayload{}
	pendingLogInspectorOrder = nil
}

func clearProxyLogs() {
	if logRedactAsync.Load() && logRedactQueue != nil {
		done := make(chan struct{})
		logRedactQueue <- proxyLogEvent{kind: proxyLogEventClear, done: done}
		<-done
		return
	}
	logsMutex.Lock()
	resetProxyLogsStorageLocked()
	logsMutex.Unlock()
}

func drainAsyncLogRedaction(timeout time.Duration) {
	if !logRedactAsync.Load() || logRedactQueue == nil {
		return
	}
	done := make(chan struct{})
	if timeout <= 0 {
		logRedactQueue <- proxyLogEvent{kind: proxyLogEventBarrier, done: done}
		<-done
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case logRedactQueue <- proxyLogEvent{kind: proxyLogEventBarrier, done: done}:
	case <-timer.C:
		return
	}
	select {
	case <-done:
	case <-timer.C:
	}
}

func redactSecretText(s string) (string, bool) {
	if len(s) < 5 {
		return s, false
	}
	cleaned := redactSecrets(redactURLQuerySecretFast(s))
	return cleaned, cleaned != s
}

func redactStringsCOW(in []string) ([]string, bool) {
	if len(in) == 0 {
		return in, false
	}
	var out []string
	for i, s := range in {
		cleaned, changed := redactSecretText(s)
		if changed {
			if out == nil {
				out = make([]string, len(in))
				copy(out, in)
				out = out[:len(out):len(out)]
			}
			out[i] = cleaned
		}
	}
	if out == nil {
		return in, false
	}
	return out, true
}

func redactBlockReasonsCOW(in []telemetry.BlockReason) ([]telemetry.BlockReason, bool) {
	if len(in) == 0 {
		return in, false
	}
	var out []telemetry.BlockReason
	for i, br := range in {
		cleanRole, rChanged := redactSecretText(br.Role)
		cleanLabel, lChanged := redactSecretText(br.ReasonLabel)
		if rChanged || lChanged {
			if out == nil {
				out = make([]telemetry.BlockReason, len(in))
				copy(out, in)
				out = out[:len(out):len(out)]
			}
			if rChanged {
				out[i].Role = truncateProxyLogText(cleanRole, maxProxyLogRoleBytes)
			}
			if lChanged {
				out[i].ReasonLabel = cleanLabel
			}
		}
	}
	if out == nil {
		return in, false
	}
	return out, true
}

func redactValidationAttemptsCOW(in []telemetry.ValidationAttempt) ([]telemetry.ValidationAttempt, bool) {
	if len(in) == 0 {
		return in, false
	}
	var out []telemetry.ValidationAttempt
	for i, att := range in {
		cleanDetail, dChanged := redactSecretText(att.Detail)
		cleanIssues, iChanged := redactStringsCOW(att.Issues)
		if dChanged || iChanged {
			if out == nil {
				out = make([]telemetry.ValidationAttempt, len(in))
				copy(out, in)
				out = out[:len(out):len(out)]
			}
			if dChanged {
				out[i].Detail = cleanDetail
			}
			if iChanged {
				out[i].Issues = cleanIssues
			}
		}
	}
	if out == nil {
		return in, false
	}
	return out, true
}

func redactStagesCOW(in []telemetry.StageTiming) ([]telemetry.StageTiming, bool) {
	if len(in) == 0 {
		return in, false
	}
	var out []telemetry.StageTiming
	for i, st := range in {
		cleanDetail, dChanged := redactSecretText(st.Detail)
		cleanEv, eChanged := redactStringsCOW(st.Evidence)
		cleanAtt, aChanged := redactValidationAttemptsCOW(st.Attempts)
		if dChanged || eChanged || aChanged {
			if out == nil {
				out = make([]telemetry.StageTiming, len(in))
				copy(out, in)
				out = out[:len(out):len(out)]
			}
			if dChanged {
				out[i].Detail = cleanDetail
			}
			if eChanged {
				out[i].Evidence = cleanEv
			}
			if aChanged {
				out[i].Attempts = cleanAtt
			}
		}
	}
	if out == nil {
		return in, false
	}
	return out, true
}

func cloneStagesImmutable(in []telemetry.StageTiming) []telemetry.StageTiming {
	if len(in) == 0 {
		return nil
	}
	st := make([]telemetry.StageTiming, len(in))
	for i, s := range in {
		if len(s.Evidence) > 0 {
			ev := make([]string, len(s.Evidence))
			copy(ev, s.Evidence)
			s.Evidence = ev[:len(ev):len(ev)]
		} else {
			s.Evidence = nil
		}
		if len(s.Attempts) > 0 {
			at := make([]telemetry.ValidationAttempt, len(s.Attempts))
			for j, a := range s.Attempts {
				if len(a.Issues) > 0 {
					iss := make([]string, len(a.Issues))
					copy(iss, a.Issues)
					a.Issues = iss[:len(iss):len(iss)]
				} else {
					a.Issues = nil
				}
				at[j] = a
			}
			s.Attempts = at[:len(at):len(at)]
		} else {
			s.Attempts = nil
		}
		st[i] = s
	}
	return st[:len(st):len(st)]
}

func redactProxyLogChecked(entry ProxyLog) (ProxyLog, bool) {
	redacted, didRedact, _ := redactProxyLogWithPreRedactedBodyChecked(entry, nil)
	return redacted, didRedact
}

func redactProxyLogWithPreRedactedBodyChecked(entry ProxyLog, preBody *preRedactedProxyLogBody) (ProxyLog, bool, bool) {
	if !isLogRedactEnabled() {
		sameAsOrig := entry.Compiled == entry.Original
		entry.Role = truncateProxyLogText(entry.Role, maxProxyLogRoleBytes)
		entry.Original = truncateProxyLogText(entry.Original, maxProxyLogTextBytes)
		if sameAsOrig {
			entry.Compiled = entry.Original
		} else {
			entry.Compiled = truncateProxyLogText(entry.Compiled, maxProxyLogTextBytes)
		}
		entry.Reason = truncateProxyLogText(entry.Reason, maxProxyLogTextBytes)
		entry.ReasonDetail = truncateProxyLogText(entry.ReasonDetail, maxProxyLogTextBytes)
		return entry, false, false
	}
	redactedRole := redactSecrets(redactURLQuerySecretFast(entry.Role))
	usedPreBody := preBody.matchesEntry(&entry)
	var bodyChanged bool
	if usedPreBody {
		bodyChanged = preBody.bodyChanged
		if entry.OriginalChars == 0 {
			entry.OriginalChars = preBody.origChars
		}
		if entry.CompiledChars == 0 {
			entry.CompiledChars = preBody.compChars
		}
	} else {
		redactedOrig := redactSecrets(redactURLQuerySecretFast(entry.Original))
		redactedComp := redactedOrig
		if entry.Compiled != entry.Original {
			redactedComp = redactSecrets(redactURLQuerySecretFast(entry.Compiled))
		}
		bodyChanged = redactedOrig != entry.Original || redactedComp != entry.Compiled
		entry.Original = truncateProxyLogText(redactedOrig, maxProxyLogTextBytes)
		if redactedComp == redactedOrig {
			entry.Compiled = entry.Original
		} else {
			entry.Compiled = truncateProxyLogText(redactedComp, maxProxyLogTextBytes)
		}
	}
	redactedReason := redactSecrets(redactURLQuerySecretFast(entry.Reason))
	redactedReasonLabel, rlChanged := redactSecretText(entry.ReasonLabel)
	redactedReasonDetail, rdChanged := redactSecretText(entry.ReasonDetail)
	redactedClientName, cnChanged := redactSecretText(entry.ClientName)
	redactedUpstreamModel, umChanged := redactSecretText(entry.UpstreamModel)
	redactedBlockReasons, brChanged := redactBlockReasonsCOW(entry.BlockReasons)
	redactedWhyAdopted, waChanged := redactStringsCOW(entry.WhyAdopted)
	redactedStages, stChanged := redactStagesCOW(entry.Stages)
	if redactedRole != entry.Role || bodyChanged || redactedReason != entry.Reason ||
		rlChanged || rdChanged || cnChanged || umChanged || brChanged || waChanged || stChanged {
		entry.Redacted = true
		proxyMetrics.redactMatchedTotal.Add(1)
	}
	entry.Role = truncateProxyLogText(redactedRole, maxProxyLogRoleBytes)
	entry.Reason = truncateProxyLogText(redactedReason, maxProxyLogTextBytes)
	entry.ReasonLabel = redactedReasonLabel
	entry.ReasonDetail = truncateProxyLogText(redactedReasonDetail, maxProxyLogTextBytes)
	entry.ClientName = redactedClientName
	entry.UpstreamModel = redactedUpstreamModel
	entry.BlockReasons = redactedBlockReasons
	entry.WhyAdopted = redactedWhyAdopted
	entry.Stages = redactedStages
	return entry, true, usedPreBody
}

func redactProxyLog(entry ProxyLog) ProxyLog {
	res, _ := redactProxyLogChecked(entry)
	return res
}

type pendingLogOutcome struct {
	decision       string
	note           string
	upstreamStatus int
}

type pendingLogUsageUpdate struct {
	estOrigTotal int
	estCompTotal int
	usage        proxyUpstreamUsage
	usageTag     string
}

const maxPendingLogOutcomes = 4096

var (
	pendingLogOutcomes     = map[string]pendingLogOutcome{}
	pendingLogOutcomeOrder []string
	pendingLogUsage        = map[string]pendingLogUsageUpdate{}
	pendingLogUsageOrder   []string
)

func stashPendingLogUpdate[T any](m map[string]T, order *[]string, id string, val T) {
	if _, exists := m[id]; !exists {
		for len(m) >= maxPendingLogOutcomes && len(*order) > 0 {
			oldest := (*order)[0]
			(*order)[0] = ""
			*order = (*order)[1:]
			delete(m, oldest)
		}
		if len(*order) == 0 {
			*order = nil
		}
		*order = append(*order, id)
	}
	m[id] = val
}

func compactPendingLogOrder[T any](m map[string]T, order *[]string) {
	if len(*order) <= maxPendingLogOutcomes*2 {
		return
	}
	oldLen := len(*order)
	compacted := (*order)[:0]
	for _, id := range *order {
		if _, ok := m[id]; ok {
			compacted = append(compacted, id)
		}
	}
	clear((*order)[len(compacted):oldLen])
	if len(compacted) == 0 {
		*order = nil
		return
	}
	*order = compacted
}

func applyUsageToProxyLog(entry *ProxyLog, u pendingLogUsageUpdate) {
	if entry == nil || u.usage.PromptTokens <= 0 {
		return
	}
	entry.RealPromptTokens = u.usage.PromptTokens
	entry.UpstreamCachedTokens = u.usage.CachedTokens
	entry.UpstreamCacheCreationTokens = u.usage.CacheCreationTokens
	entry.EstOrigTokens = u.estOrigTotal
	entry.RealBillingRatio = u.usageTag
}

func ensureProxyLogReasonMeta(entry *ProxyLog) {
	if entry == nil {
		return
	}
	if entry.ReasonCode == "" {
		entry.ReasonCode = telemetry.ClassifyReason(entry.Decision, entry.Strategy, entry.Reason, entry.CacheHit)
	}
	if entry.ReasonLabel == "" || entry.ReasonDetail == "" {
		label, defDetail := telemetry.ReasonMeta(entry.ReasonCode)
		if entry.ReasonLabel == "" {
			entry.ReasonLabel = label
		}
		if entry.ReasonDetail == "" {
			if strings.TrimSpace(entry.Reason) != "" {
				entry.ReasonDetail = entry.Reason
			} else {
				entry.ReasonDetail = defDetail
			}
		}
	}
}

func applyOutcomeToProxyLog(entry *ProxyLog, decision, note string, upstreamStatus int) {
	if entry == nil {
		return
	}
	if upstreamStatus > 0 {
		entry.UpstreamStatus = upstreamStatus
	}
	if decision == "" {
		return
	}
	if note != "" && isLogRedactEnabled() {
		if safeNote, changed := redactSecretText(note); changed {
			note = safeNote
			entry.Redacted = true
		}
	}
	canRewrite := entry.Decision == "adopted" || entry.Decision == "local_fast" || entry.Decision == "dry_run_would_adopt"
	if decision == "upstream_error" {
		canRewrite = canRewrite || entry.Decision == "kept_original" || entry.Decision == "bypass" || entry.Decision == "oversize"
	}
	if canRewrite {
		entry.Decision = decision
		if note != "" {
			if entry.Reason != "" {
				entry.Reason = truncateProxyLogText(entry.Reason+"；"+note, maxProxyLogTextBytes)
			} else {
				entry.Reason = truncateProxyLogText(note, maxProxyLogTextBytes)
			}
		}
		entry.ReasonCode = telemetry.ClassifyReason(entry.Decision, entry.Strategy, entry.Reason, entry.CacheHit)
		label, defDetail := telemetry.ReasonMeta(entry.ReasonCode)
		entry.ReasonLabel = label
		if note != "" {
			entry.ReasonDetail = note
		} else {
			entry.ReasonDetail = defDetail
		}
	}
}

func prependProxyLogLocked(entry ProxyLog, limitEntries int) {
	if limitEntries <= 0 {
		limitEntries = maxLogs
	}
	n := len(proxyLogs)
	if n == 0 {
		// Detach from any previous backing slice (preserves saved oldLogs slices in tests).
		initCap := limitEntries * 2
		if initCap > 64 {
			initCap = 64
		}
		if initCap < 2 {
			initCap = 2
		}
		proxyLogsBacking = make([]ProxyLog, initCap)
		proxyLogsHead = initCap - 1
		proxyLogsBacking[proxyLogsHead] = entry
		proxyLogs = proxyLogsBacking[proxyLogsHead : proxyLogsHead+1]
		return
	}

	ownsBacking := proxyLogsHead >= 0 &&
		proxyLogsHead+n <= len(proxyLogsBacking) &&
		&proxyLogs[0] == &proxyLogsBacking[proxyLogsHead]

	keep := n
	if n >= limitEntries {
		keep = limitEntries - 1
		for i := keep; i < n; i++ {
			releaseProxyLogEntryLocked(proxyLogs[i])
			if ownsBacking {
				proxyLogsBacking[proxyLogsHead+i] = ProxyLog{}
			}
		}
	}

	if ownsBacking && proxyLogsHead > 0 {
		proxyLogsHead--
		proxyLogsBacking[proxyLogsHead] = entry
		proxyLogs = proxyLogsBacking[proxyLogsHead : proxyLogsHead+keep+1]
		return
	}

	targetCap := limitEntries * 2
	if targetCap < keep+2 {
		targetCap = keep + 2
	}
	if ownsBacking && len(proxyLogsBacking) >= targetCap {
		dstStart := len(proxyLogsBacking) - keep
		copy(proxyLogsBacking[dstStart:], proxyLogsBacking[proxyLogsHead:proxyLogsHead+keep])
		clearEnd := proxyLogsHead + keep
		if clearEnd > dstStart {
			clearEnd = dstStart
		}
		clear(proxyLogsBacking[proxyLogsHead:clearEnd])
		proxyLogsHead = dstStart - 1
		proxyLogsBacking[proxyLogsHead] = entry
		proxyLogs = proxyLogsBacking[proxyLogsHead : proxyLogsHead+keep+1]
		return
	}

	newCap := len(proxyLogsBacking) * 2
	if newCap < 64 {
		newCap = 64
	}
	if newCap < keep+2 {
		newCap = keep + 2
	}
	if newCap > targetCap {
		newCap = targetCap
	}
	newBacking := make([]ProxyLog, newCap)
	dstStart := newCap - keep
	copy(newBacking[dstStart:], proxyLogs[:keep])
	proxyLogsBacking = newBacking
	proxyLogsHead = dstStart - 1
	proxyLogsBacking[proxyLogsHead] = entry
	proxyLogs = proxyLogsBacking[proxyLogsHead : proxyLogsHead+keep+1]
}

func insertProxyLog(entry ProxyLog) {
	insertProxyLogWithSanitized(entry, false)
}

func insertProxyLogWithSanitized(entry ProxyLog, sanitized bool) {
	insertProxyLogWithPreRedactedBody(entry, sanitized, nil)
}

func insertProxyLogWithPreRedactedBody(entry ProxyLog, sanitized bool, preBody *preRedactedProxyLogBody) {
	ensureProxyLogReasonMeta(&entry)
	usePreBody := sanitized && preBody.matchesEntry(&entry)
	sameAsOrig := entry.Compiled == entry.Original
	entry.Role = truncateProxyLogText(entry.Role, maxProxyLogRoleBytes)
	if !usePreBody {
		entry.Original = truncateProxyLogText(entry.Original, maxProxyLogTextBytes)
		if sameAsOrig {
			entry.Compiled = entry.Original
		} else {
			entry.Compiled = truncateProxyLogText(entry.Compiled, maxProxyLogTextBytes)
		}
	}
	entry.Reason = truncateProxyLogText(entry.Reason, maxProxyLogTextBytes)
	if usePreBody {
		if entry.OriginalChars == 0 {
			entry.OriginalChars = preBody.origChars
		}
		if entry.CompiledChars == 0 {
			entry.CompiledChars = preBody.compChars
		}
	} else {
		if entry.OriginalChars == 0 && entry.Original != "" {
			entry.OriginalChars = utf8.RuneCountInString(entry.Original)
		}
		if entry.CompiledChars == 0 && entry.Compiled != "" {
			if sameAsOrig {
				entry.CompiledChars = entry.OriginalChars
			} else {
				entry.CompiledChars = utf8.RuneCountInString(entry.Compiled)
			}
		}
	}

	// Compute SHA-256 text hashes and build audit history entry outside logsMutex so
	// hashing, regex scans, and parseRatioTokenPair never hold locks.
	var origHash, compHash string
	if usePreBody {
		origHash = preBody.origHash
		compHash = preBody.compHash
	} else {
		origHash = proxyLogTextHash(entry.Original)
		compHash = origHash
		if !sameAsOrig {
			compHash = proxyLogTextHash(entry.Compiled)
		}
	}
	now := time.Now()
	histEntry := buildProxyAuditHistoryEntry(entry, now, sanitized, sanitized)

	logsMutex.Lock()
	if len(proxyLogs) == 0 && len(proxyLogTextPool) > 0 {
		resetProxyLogPoolLocked()
	}
	var pendingOutcome *pendingLogOutcome
	if pending, ok := pendingLogOutcomes[entry.ID]; ok {
		delete(pendingLogOutcomes, entry.ID)
		applyOutcomeToProxyLog(&entry, pending.decision, pending.note, pending.upstreamStatus)
		pCopy := pending
		pendingOutcome = &pCopy
	}
	if pendingUsage, ok := pendingLogUsage[entry.ID]; ok {
		delete(pendingLogUsage, entry.ID)
		applyUsageToProxyLog(&entry, pendingUsage)
		histEntry.RealPromptTokens = entry.RealPromptTokens
		histEntry.UpstreamCachedTokens = entry.UpstreamCachedTokens
		histEntry.UpstreamCacheCreationTokens = entry.UpstreamCacheCreationTokens
		histEntry.EstOrigTokens = entry.EstOrigTokens
		histEntry.RealBillingRatio = entry.RealBillingRatio
	}
	if pendingInsp, ok := pendingLogInspectors[entry.ID]; ok {
		delete(pendingLogInspectors, entry.ID)
		applyInspectorToProxyLog(&entry, pendingInsp)
		applyInspectorToAuditHistoryEntry(&histEntry, pendingInsp)
	}
	entry.Original, entry.origHash = internProxyLogTextWithHashLocked(entry.Original, origHash)
	if sameAsOrig {
		entry.Compiled = entry.Original
		entry.compHash = ""
		if entry.origHash != "" {
			if ref := proxyLogTextPool[entry.origHash]; ref != nil {
				ref.refs++
				entry.compHash = entry.origHash
			}
		}
	} else {
		entry.Compiled, entry.compHash = internProxyLogTextWithHashLocked(entry.Compiled, compHash)
	}
	// Amortized O(1) reverse-prepend into backing ring-window: avoids O(N) memmove on every log insert
	// while preserving newest-first proxyLogs[0] indexing and releasing evicted shared text pool refs.
	prependProxyLogLocked(entry, proxyLogsMaxEntries)
	enforceProxyLogMemoryBudgetLocked()

	if sanitized {
		// Reuse SHA-256 hashes already computed by internProxyLogTextLocked.
		histEntry.origHash = entry.origHash
		histEntry.compHash = entry.compHash
	}
	if pendingOutcome != nil {
		histEntry.Decision = entry.Decision
		histEntry.Reason = entry.Reason
		histEntry.ReasonCode = entry.ReasonCode
		histEntry.ReasonLabel = entry.ReasonLabel
		histEntry.ReasonDetail = entry.ReasonDetail
		histEntry.UpstreamStatus = entry.UpstreamStatus
		if pendingOutcome.decision == "upstream_error" || pendingOutcome.decision == "canceled" || pendingOutcome.decision == "budget_timeout" {
			histEntry.SavedTokens = 0
		}
		if !sanitized || pendingOutcome.note != "" {
			histEntry.preSanitizedReason = false
		}
	}
	// Record into auditHistory while holding logsMutex so concurrent outcome/usage sync fallbacks
	// never observe entry in proxyLogs and update auditHistory before histEntry is inserted.
	recordPreparedProxyAuditHistory(histEntry, now)
	logsMutex.Unlock()
}

func appendProxyLog(entry ProxyLog) {
	appendProxyLogWithPreRedactedBody(entry, nil)
}

func appendProxyLogWithPreRedactedBody(entry ProxyLog, preBody *preRedactedProxyLogBody) {
	entry.Role = truncateProxyLogText(entry.Role, maxProxyLogRoleBytes)
	if logRedactAsync.Load() && logRedactQueue != nil {
		evBytes := approxProxyLogEventBytes(entry)
		if logRedactQueueBytes.Add(evBytes) > maxAsyncLogQueueBytes {
			// In-flight byte budget exceeded: retain sanitized metadata without
			// blocking the request thread on synchronous regex redaction or hoarding raw text.
			logRedactQueueBytes.Add(-evBytes)
			entry.Original = ""
			entry.Compiled = ""
			preBody = nil
			entry.Reason = truncateProxyLogText(entry.Reason, maxProxyLogTextBytes)
			evBytes = approxProxyLogEventBytes(entry)
			if logRedactQueueBytes.Add(evBytes) > maxAsyncLogQueueBytes {
				logRedactQueueBytes.Add(-evBytes)
				proxyMetrics.redactSyncFallbackTotal.Add(1)
				redacted, didRedact, _ := redactProxyLogWithPreRedactedBodyChecked(entry, nil)
				insertProxyLogWithPreRedactedBody(redacted, didRedact, nil)
				return
			}
		}
		select {
		case logRedactQueue <- proxyLogEvent{kind: proxyLogEventAppend, entry: entry, preRedactedBody: preBody, reservedBytes: evBytes}:
			proxyMetrics.redactAsyncTotal.Add(1)
			return
		default: // 队列满时释放字节配额并退回同步路径，绝不阻塞请求
			logRedactQueueBytes.Add(-evBytes)
			proxyMetrics.redactSyncFallbackTotal.Add(1)
		}
	}
	redacted, didRedact, usedPreBody := redactProxyLogWithPreRedactedBodyChecked(entry, preBody)
	var certifiedBody *preRedactedProxyLogBody
	if usedPreBody {
		certifiedBody = preBody
	}
	insertProxyLogWithPreRedactedBody(redacted, didRedact, certifiedBody)
}

func applyUpstreamUsage(logIDs []string, estOrigTotal, estCompTotal, realPromptTokens int) {
	applyUpstreamUsageDetails(logIDs, estOrigTotal, estCompTotal, proxyUpstreamUsage{PromptTokens: realPromptTokens})
}

func applyUpstreamUsageDetails(logIDs []string, estOrigTotal, estCompTotal int, usage proxyUpstreamUsage) {
	if usage.PromptTokens <= 0 {
		return
	}
	proxyMetrics.upstreamPromptTokensTotal.Add(uint64(usage.PromptTokens))
	if usage.CachedTokens > 0 {
		proxyMetrics.upstreamCachedTokensTotal.Add(uint64(usage.CachedTokens))
	}
	if usage.CacheCreationTokens > 0 {
		proxyMetrics.upstreamCacheCreationTokensTotal.Add(uint64(usage.CacheCreationTokens))
	}
	if len(logIDs) == 0 {
		return
	}
	if logRedactAsync.Load() && logRedactQueue != nil {
		idsCopy := append([]string(nil), logIDs...)
		evBytes := approxProxyLogIDsBytes(idsCopy, "")
		if logRedactQueueBytes.Add(evBytes) <= maxAsyncLogQueueBytes {
			select {
			case logRedactQueue <- proxyLogEvent{
				kind:          proxyLogEventUsage,
				logIDs:        idsCopy,
				estOrigTotal:  estOrigTotal,
				estCompTotal:  estCompTotal,
				upstreamUsage: usage,
				reservedBytes: evBytes,
			}:
				return
			default: // 队列满时释放配额并退回同步路径，绝不阻塞请求
				logRedactQueueBytes.Add(-evBytes)
			}
		} else {
			logRedactQueueBytes.Add(-evBytes)
		}
	}
	applyUpstreamUsageSync(logIDs, estOrigTotal, estCompTotal, usage)
}

func markProxyLogsUpstreamOutcome(logIDs []string, decision, note string) {
	markProxyLogsUpstreamOutcomeWithStatus(logIDs, decision, note, 0)
}

func markProxyLogsUpstreamOutcomeWithStatus(logIDs []string, decision, note string, upstreamStatus int) {
	if len(logIDs) == 0 || (decision == "" && upstreamStatus <= 0) {
		return
	}
	if logRedactAsync.Load() && logRedactQueue != nil {
		idsCopy := append([]string(nil), logIDs...)
		evBytes := approxProxyLogIDsBytes(idsCopy, note)
		if logRedactQueueBytes.Add(evBytes) <= maxAsyncLogQueueBytes {
			select {
			case logRedactQueue <- proxyLogEvent{
				kind:            proxyLogEventOutcome,
				logIDs:          idsCopy,
				outcomeDecision: decision,
				outcomeNote:     note,
				outcomeStatus:   upstreamStatus,
				reservedBytes:   evBytes,
			}:
				return
			default:
				logRedactQueueBytes.Add(-evBytes)
			}
		} else {
			logRedactQueueBytes.Add(-evBytes)
		}
	}
	markProxyLogsUpstreamOutcomeWithStatusSync(logIDs, decision, note, upstreamStatus)
}

func markProxyLogsUpstreamOutcomeSync(logIDs []string, decision, note string) {
	markProxyLogsUpstreamOutcomeWithStatusSync(logIDs, decision, note, 0)
}

func markProxyLogsUpstreamOutcomeWithStatusSync(logIDs []string, decision, note string, upstreamStatus int) {
	if len(logIDs) == 0 || (decision == "" && upstreamStatus <= 0) {
		return
	}
	if len(logIDs) == 1 {
		targetID := logIDs[0]
		logsMutex.Lock()
		matched := false
		for i := range proxyLogs {
			if proxyLogs[i].ID == targetID {
				matched = true
				applyOutcomeToProxyLog(&proxyLogs[i], decision, note, upstreamStatus)
			}
		}
		if !matched {
			prev := pendingLogOutcomes[targetID]
			if decision != "" {
				prev.decision = decision
				prev.note = note
			}
			if upstreamStatus > 0 {
				prev.upstreamStatus = upstreamStatus
			}
			stashPendingLogUpdate(pendingLogOutcomes, &pendingLogOutcomeOrder, targetID, prev)
			compactPendingLogOrder(pendingLogOutcomes, &pendingLogOutcomeOrder)
		}
		updateProxyAuditHistoryOutcome(logIDs, decision, note, upstreamStatus)
		logsMutex.Unlock()
		return
	}
	idSet := make(map[string]bool, len(logIDs))
	for _, id := range logIDs {
		idSet[id] = true
	}
	logsMutex.Lock()
	matched := make(map[string]bool, len(logIDs))
	for i := range proxyLogs {
		id := proxyLogs[i].ID
		if !idSet[id] {
			continue
		}
		matched[id] = true
		applyOutcomeToProxyLog(&proxyLogs[i], decision, note, upstreamStatus)
	}
	// If an async append for an ID is still in flight on logRedactQueue, stash the
	// terminal outcome so insertProxyLog applies it atomically when the entry lands.
	// Use FIFO eviction of the oldest unmatched ID so recent in-flight entries are never wiped.
	for id := range idSet {
		if matched[id] {
			continue
		}
		prev := pendingLogOutcomes[id]
		if decision != "" {
			prev.decision = decision
			prev.note = note
		}
		if upstreamStatus > 0 {
			prev.upstreamStatus = upstreamStatus
		}
		stashPendingLogUpdate(pendingLogOutcomes, &pendingLogOutcomeOrder, id, prev)
	}
	compactPendingLogOrder(pendingLogOutcomes, &pendingLogOutcomeOrder)
	updateProxyAuditHistoryOutcome(logIDs, decision, note, upstreamStatus)
	logsMutex.Unlock()
}

type inspectorUpdatePayload struct {
	RequestID     string
	ClientName    string
	UpstreamModel string
	Mode          string
	ReasonCode    telemetry.ReasonCode
	ReasonLabel   string
	ReasonDetail  string
	BlockReasons  []telemetry.BlockReason
	WhyAdopted    []string
	Stages        []telemetry.StageTiming
	Metering      *telemetry.MeteringDetail

	cloned    bool
	sanitized bool
	redacted  bool
}

var (
	pendingLogInspectors     = make(map[string]inspectorUpdatePayload)
	pendingLogInspectorOrder []string
)

// cloneInspectorPayloadOnce detaches mutable caller slices/pointers once per request into
// exact-capacity read-only slices so multi-block requests (e.g. 80 MCP tools) share them
// in O(1) across all sibling ProxyLog entries without O(B^2) deep copies.
func cloneInspectorPayloadOnce(upd inspectorUpdatePayload) inspectorUpdatePayload {
	if upd.cloned {
		return upd
	}
	if len(upd.BlockReasons) > 0 {
		br := make([]telemetry.BlockReason, len(upd.BlockReasons))
		copy(br, upd.BlockReasons)
		upd.BlockReasons = br[:len(br):len(br)]
	} else {
		upd.BlockReasons = nil
	}
	if len(upd.WhyAdopted) > 0 {
		wa := make([]string, len(upd.WhyAdopted))
		copy(wa, upd.WhyAdopted)
		upd.WhyAdopted = wa[:len(wa):len(wa)]
	} else {
		upd.WhyAdopted = nil
	}
	if len(upd.Stages) > 0 {
		upd.Stages = cloneStagesImmutable(upd.Stages)
	} else {
		upd.Stages = nil
	}
	if upd.Metering != nil {
		mCopy := *upd.Metering
		upd.Metering = &mCopy
	}
	upd.cloned = true
	return upd
}

// sanitizeInspectorUpdatePayload clones upd into exact-capacity read-only slices (once)
// and redacts secrets/URL credentials across all inspector, stage, and validation attempt
// fields with zero extra allocations on clean strings while preserving sibling slice sharing.
func sanitizeInspectorUpdatePayload(upd inspectorUpdatePayload) inspectorUpdatePayload {
	if upd.sanitized && upd.cloned {
		return upd
	}
	redacted := upd.redacted
	if !upd.cloned {
		upd = cloneInspectorPayloadOnce(upd)
		if s, changed := redactSecretText(upd.ClientName); changed {
			upd.ClientName = s
			redacted = true
		}
		if s, changed := redactSecretText(upd.UpstreamModel); changed {
			upd.UpstreamModel = s
			redacted = true
		}
		if s, changed := redactSecretText(upd.ReasonLabel); changed {
			upd.ReasonLabel = s
			redacted = true
		}
		if s, changed := redactSecretText(upd.ReasonDetail); changed {
			upd.ReasonDetail = truncateProxyLogText(s, maxProxyLogTextBytes)
			redacted = true
		} else if len(upd.ReasonDetail) > maxProxyLogTextBytes {
			upd.ReasonDetail = truncateProxyLogText(upd.ReasonDetail, maxProxyLogTextBytes)
		}
		for i := range upd.BlockReasons {
			if s, changed := redactSecretText(upd.BlockReasons[i].Role); changed {
				upd.BlockReasons[i].Role = truncateProxyLogText(s, maxProxyLogRoleBytes)
				redacted = true
			}
			if s, changed := redactSecretText(upd.BlockReasons[i].ReasonLabel); changed {
				upd.BlockReasons[i].ReasonLabel = s
				redacted = true
			}
		}
		for i := range upd.WhyAdopted {
			if s, changed := redactSecretText(upd.WhyAdopted[i]); changed {
				upd.WhyAdopted[i] = s
				redacted = true
			}
		}
		for i := range upd.Stages {
			st := &upd.Stages[i]
			if s, changed := redactSecretText(st.Detail); changed {
				st.Detail = s
				redacted = true
			}
			for j := range st.Evidence {
				if s, changed := redactSecretText(st.Evidence[j]); changed {
					st.Evidence[j] = s
					redacted = true
				}
			}
			for j := range st.Attempts {
				att := &st.Attempts[j]
				if s, changed := redactSecretText(att.Detail); changed {
					att.Detail = s
					redacted = true
				}
				for k := range att.Issues {
					if s, changed := redactSecretText(att.Issues[k]); changed {
						att.Issues[k] = s
						redacted = true
					}
				}
			}
		}
		upd.sanitized = true
		upd.redacted = redacted
		return upd
	}

	// Already cloned & potentially shared with unredacted ProxyLog (logRedactEnabled == false):
	// copy-on-write only when a secret actually matches so we never mutate shared slices.
	if s, changed := redactSecretText(upd.ClientName); changed {
		upd.ClientName = s
		redacted = true
	}
	if s, changed := redactSecretText(upd.UpstreamModel); changed {
		upd.UpstreamModel = s
		redacted = true
	}
	if s, changed := redactSecretText(upd.ReasonLabel); changed {
		upd.ReasonLabel = s
		redacted = true
	}
	if s, changed := redactSecretText(upd.ReasonDetail); changed {
		upd.ReasonDetail = truncateProxyLogText(s, maxProxyLogTextBytes)
		redacted = true
	} else if len(upd.ReasonDetail) > maxProxyLogTextBytes {
		upd.ReasonDetail = truncateProxyLogText(upd.ReasonDetail, maxProxyLogTextBytes)
	}
	if br, changed := redactBlockReasonsCOW(upd.BlockReasons); changed {
		upd.BlockReasons = br
		redacted = true
	}
	if wa, changed := redactStringsCOW(upd.WhyAdopted); changed {
		upd.WhyAdopted = wa
		redacted = true
	}
	if st, changed := redactStagesCOW(upd.Stages); changed {
		upd.Stages = st
		redacted = true
	}
	upd.sanitized = true
	upd.redacted = redacted
	return upd
}

func applyInspectorToProxyLog(entry *ProxyLog, upd inspectorUpdatePayload) {
	if entry == nil {
		return
	}
	if isLogRedactEnabled() {
		upd = sanitizeInspectorUpdatePayload(upd)
	} else if !upd.cloned {
		upd = cloneInspectorPayloadOnce(upd)
	}
	if upd.RequestID != "" {
		entry.RequestID = upd.RequestID
	}
	if upd.ClientName != "" {
		entry.ClientName = upd.ClientName
	}
	if upd.UpstreamModel != "" {
		entry.UpstreamModel = upd.UpstreamModel
	}
	if upd.Mode != "" {
		entry.Mode = upd.Mode
	}
	if upd.ReasonCode != "" && (entry.ReasonCode == "" || entry.ReasonCode == telemetry.ReasonPassthroughPolicy || upd.ReasonCode == telemetry.ReasonUpstreamError) {
		entry.ReasonCode = upd.ReasonCode
		entry.ReasonLabel = upd.ReasonLabel
		if upd.ReasonDetail != "" {
			entry.ReasonDetail = upd.ReasonDetail
		}
	}
	if len(upd.BlockReasons) > 0 {
		entry.BlockReasons = upd.BlockReasons
	}
	if len(upd.WhyAdopted) > 0 {
		entry.WhyAdopted = upd.WhyAdopted
	}
	if len(upd.Stages) > 0 {
		entry.Stages = upd.Stages
	}
	if upd.Metering != nil {
		entry.Metering = upd.Metering
	}
	if upd.redacted {
		entry.Redacted = true
	}
}

func enrichProxyLogsInspector(logIDs []string, upd inspectorUpdatePayload) {
	if len(logIDs) == 0 {
		return
	}
	var sharedUpd inspectorUpdatePayload
	if isLogRedactEnabled() {
		sharedUpd = sanitizeInspectorUpdatePayload(upd)
		if sharedUpd.redacted {
			proxyMetrics.redactMatchedTotal.Add(1)
		}
	} else {
		sharedUpd = cloneInspectorPayloadOnce(upd)
	}
	if len(logIDs) == 1 {
		targetID := logIDs[0]
		if targetID == "" {
			return
		}
		logsMutex.Lock()
		matched := false
		for i := range proxyLogs {
			if proxyLogs[i].ID == targetID {
				matched = true
				applyInspectorToProxyLog(&proxyLogs[i], sharedUpd)
			}
		}
		if !matched {
			stashPendingLogUpdate(pendingLogInspectors, &pendingLogInspectorOrder, targetID, sharedUpd)
			compactPendingLogOrder(pendingLogInspectors, &pendingLogInspectorOrder)
		}
		updateProxyAuditHistoryInspector(logIDs, sharedUpd)
		logsMutex.Unlock()
		return
	}
	idSet := make(map[string]bool, len(logIDs))
	for _, id := range logIDs {
		if id != "" {
			idSet[id] = true
		}
	}
	if len(idSet) == 0 {
		return
	}
	logsMutex.Lock()
	matched := make(map[string]bool, len(idSet))
	for i := range proxyLogs {
		id := proxyLogs[i].ID
		if !idSet[id] {
			continue
		}
		matched[id] = true
		applyInspectorToProxyLog(&proxyLogs[i], sharedUpd)
	}
	for id := range idSet {
		if !matched[id] {
			stashPendingLogUpdate(pendingLogInspectors, &pendingLogInspectorOrder, id, sharedUpd)
		}
	}
	compactPendingLogOrder(pendingLogInspectors, &pendingLogInspectorOrder)
	updateProxyAuditHistoryInspector(logIDs, sharedUpd)
	logsMutex.Unlock()
}

func applyUpstreamUsageSync(logIDs []string, estOrigTotal, estCompTotal int, usage proxyUpstreamUsage) {
	if usage.PromptTokens <= 0 || len(logIDs) == 0 {
		return
	}

	// The provider reports the whole forwarded request, including tool schemas,
	// message framing and possibly multimodal input. The original request was not
	// sent to the provider, so its cost and actual savings are unknown.
	usageTag := fmt.Sprintf("上游实际输入 %d tok（整次请求）；文本估算 %d→%d tok", usage.PromptTokens, estOrigTotal, estCompTotal)
	if usage.CachedTokens > 0 {
		usageTag += fmt.Sprintf(" (缓存命中 %d tok)", usage.CachedTokens)
	}
	u := pendingLogUsageUpdate{
		estOrigTotal: estOrigTotal,
		estCompTotal: estCompTotal,
		usage:        usage,
		usageTag:     usageTag,
	}

	if len(logIDs) == 1 {
		targetID := logIDs[0]
		logsMutex.Lock()
		matched := false
		for i := range proxyLogs {
			if proxyLogs[i].ID == targetID {
				matched = true
				applyUsageToProxyLog(&proxyLogs[i], u)
			}
		}
		if !matched {
			stashPendingLogUpdate(pendingLogUsage, &pendingLogUsageOrder, targetID, u)
			compactPendingLogOrder(pendingLogUsage, &pendingLogUsageOrder)
		}
		updateProxyAuditHistoryUsage(logIDs, estOrigTotal, estCompTotal, usage)
		logsMutex.Unlock()
		return
	}

	idSet := make(map[string]bool, len(logIDs))
	for _, id := range logIDs {
		idSet[id] = true
	}

	logsMutex.Lock()
	matched := make(map[string]bool, len(logIDs))
	for i := range proxyLogs {
		id := proxyLogs[i].ID
		if !idSet[id] {
			continue
		}
		matched[id] = true
		applyUsageToProxyLog(&proxyLogs[i], u)
	}
	for id := range idSet {
		if matched[id] {
			continue
		}
		stashPendingLogUpdate(pendingLogUsage, &pendingLogUsageOrder, id, u)
	}
	compactPendingLogOrder(pendingLogUsage, &pendingLogUsageOrder)
	updateProxyAuditHistoryUsage(logIDs, estOrigTotal, estCompTotal, usage)
	logsMutex.Unlock()
}

type proxyPromptSegment struct {
	role string
	text string
}

func appendPromptSegment(out *[]proxyPromptSegment, role, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	*out = append(*out, proxyPromptSegment{role: role, text: text})
}

func collectPromptTextFromContent(role string, content any, out *[]proxyPromptSegment) {
	switch c := content.(type) {
	case string:
		appendPromptSegment(out, role, c)
	case []any:
		for _, part := range c {
			pm, ok := part.(map[string]any)
			if !ok {
				continue
			}
			pt, _ := pm["type"].(string)
			if pt == "text" || pt == "input_text" {
				if txt, ok := pm["text"].(string); ok {
					appendPromptSegment(out, role, txt)
				}
			}
		}
	}
}

func formatPromptSegment(seg proxyPromptSegment) string {
	return "[" + seg.role + "]\n" + seg.text
}

func extractProxyPromptSegments(protocol string, payload map[string]any) (primary []proxyPromptSegment, fallback []proxyPromptSegment) {
	if payload == nil {
		return nil, nil
	}
	switch protocol {
	case "anthropic":
		collectPromptTextFromContent("system", payload["system"], &primary)
		if msgs, ok := payload["messages"].([]any); ok {
			for _, m := range msgs {
				mm, ok := m.(map[string]any)
				if !ok {
					continue
				}
				role, _ := mm["role"].(string)
				if role != "user" {
					continue
				}
				collectPromptTextFromContent("user", mm["content"], &primary)
				if parts, ok := mm["content"].([]any); ok {
					for _, part := range parts {
						if pm, ok := part.(map[string]any); ok && pm["type"] == "tool_result" {
							collectPromptTextFromContent("tool_result", pm["content"], &fallback)
						}
					}
				}
			}
		}
	case "gemini":
		for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
			if sysObj, ok := payload[sysKey].(map[string]any); ok {
				if parts, ok := sysObj["parts"].([]any); ok {
					for _, rawPart := range parts {
						if pm, ok := rawPart.(map[string]any); ok {
							if txt, ok := geminiPartIsText(pm); ok {
								appendPromptSegment(&primary, "system", txt)
							}
						}
					}
				}
			}
		}
		if contents, ok := payload["contents"].([]any); ok {
			for _, rawItem := range contents {
				im, ok := rawItem.(map[string]any)
				if !ok {
					continue
				}
				role, _ := im["role"].(string)
				if role != "" && role != "user" {
					continue
				}
				if parts, ok := im["parts"].([]any); ok {
					for _, rawPart := range parts {
						pm, ok := rawPart.(map[string]any)
						if !ok {
							continue
						}
						if txt, ok := geminiPartIsText(pm); ok {
							appendPromptSegment(&primary, "user", txt)
							continue
						}
						fnResp, ok := pm["functionResponse"].(map[string]any)
						if !ok {
							fnResp, ok = pm["function_response"].(map[string]any)
						}
						if ok {
							if respObj, ok := fnResp["response"].(map[string]any); ok {
								if raw, err := json.Marshal(respObj); err == nil {
									appendPromptSegment(&fallback, "tool_result", string(raw))
								}
							}
						}
					}
				}
			}
		}
	default: // openai (/v1/chat/completions & /v1/responses)
		if instr, ok := payload["instructions"].(string); ok {
			appendPromptSegment(&primary, "system", instr)
		}
		switch inputVal := payload["input"].(type) {
		case string:
			appendPromptSegment(&primary, "user", inputVal)
		case []any:
			for _, item := range inputVal {
				im, ok := item.(map[string]any)
				if !ok {
					continue
				}
				itemType, _ := im["type"].(string)
				if isResponsesToolOutputType(itemType) || itemType == "mcp_call" {
					collectPromptTextFromContent("tool_result", im["output"], &fallback)
					if outArr, ok := im["output"].([]any); ok {
						for _, elem := range outArr {
							if em, ok := elem.(map[string]any); ok {
								for _, streamKey := range []string{"stdout", "stderr"} {
									if s, ok := em[streamKey].(string); ok {
										appendPromptSegment(&fallback, "tool_result", s)
									}
								}
							}
						}
					}
					continue
				}
				if itemType != "" && itemType != "message" {
					continue
				}
				role, _ := im["role"].(string)
				if role == "system" || role == "developer" || role == "user" {
					collectPromptTextFromContent(role, im["content"], &primary)
				}
			}
		}
		if msgs, ok := payload["messages"].([]any); ok {
			for _, m := range msgs {
				mm, ok := m.(map[string]any)
				if !ok {
					continue
				}
				role, _ := mm["role"].(string)
				switch role {
				case "system", "developer", "user":
					collectPromptTextFromContent(role, mm["content"], &primary)
				case "tool":
					collectPromptTextFromContent("tool_result", mm["content"], &fallback)
				}
			}
		}
	}
	return primary, fallback
}

// extractProxyPromptSnapshot extracts a bounded, human-readable snapshot of the
// incoming prompt text from a structured proxy request so passthrough / cache-protected
// requests still appear in 「透明代理 → 拦截记录」 with original vs forwarded text.
func extractProxyPromptSnapshot(protocol string, payload map[string]any) (string, string) {
	if payload == nil {
		return "request", "(空请求体)"
	}
	primary, fallback := extractProxyPromptSegments(protocol, payload)

	segs := primary
	if len(segs) == 0 {
		segs = fallback
	}
	if len(segs) == 0 {
		return "request", "(本次请求不包含可展示的文本提示词，例如仅含图片或工具调用结构)"
	}

	role := segs[0].role
	for _, s := range segs[1:] {
		if s.role != role {
			role = "request"
			break
		}
	}
	if len(segs) == 1 {
		return role, segs[0].text
	}

	// Build a head+tail bounded snapshot within maxProxyLogTextBytes so long
	// multi-turn sessions retain both leading instructions and latest user turns.
	const sep = "\n\n"
	totalLen := 0
	for i, s := range segs {
		if i > 0 {
			totalLen += len(sep)
		}
		totalLen += len(s.role) + 3 + len(s.text)
	}
	if totalLen <= maxProxyLogTextBytes {
		var b strings.Builder
		b.Grow(totalLen)
		for i, s := range segs {
			if i > 0 {
				b.WriteString(sep)
			}
			b.WriteString(formatPromptSegment(s))
		}
		return role, b.String()
	}

	headBudget := maxProxyLogTextBytes / 2
	tailBudget := maxProxyLogTextBytes - headBudget - 128
	var headParts []string
	headUsed := 0
	headEnd := 0
	for headEnd < len(segs)-1 {
		part := formatPromptSegment(segs[headEnd])
		extra := len(part)
		if len(headParts) > 0 {
			extra += len(sep)
		}
		if headUsed+extra > headBudget {
			if len(headParts) == 0 {
				headParts = append(headParts, truncateProxyLogText(part, headBudget))
				headEnd++
			}
			break
		}
		headParts = append(headParts, part)
		headUsed += extra
		headEnd++
	}

	var tailPartsRev []string
	tailUsed := 0
	tailStart := len(segs)
	for tailStart > headEnd {
		part := formatPromptSegment(segs[tailStart-1])
		extra := len(part)
		if len(tailPartsRev) > 0 {
			extra += len(sep)
		}
		if tailUsed+extra > tailBudget {
			if len(tailPartsRev) == 0 {
				tailPartsRev = append(tailPartsRev, truncateProxyLogText(part, tailBudget))
				tailStart--
			}
			break
		}
		tailPartsRev = append(tailPartsRev, part)
		tailUsed += extra
		tailStart--
	}

	var parts []string
	parts = append(parts, headParts...)
	if omitted := tailStart - headEnd; omitted > 0 {
		parts = append(parts, fmt.Sprintf("...[中间省略 %d 条历史文本块]...", omitted))
	}
	for i := len(tailPartsRev) - 1; i >= 0; i-- {
		parts = append(parts, tailPartsRev[i])
	}
	return role, strings.Join(parts, sep)
}

func isPayloadCacheProtected(protocol string, payload map[string]any, skipCache bool) bool {
	if !skipCache || payload == nil {
		return false
	}
	if protocol == "gemini" {
		if s, ok := payload["cachedContent"].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
		if s, ok := payload["cached_content"].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
		return false
	}
	if hasCacheControl(payload) {
		return true
	}
	if protocol == "openai" && hasOpenAIPromptCacheKey(payload) {
		return true
	}
	if sysSlice, ok := payload["system"].([]any); ok {
		for _, block := range sysSlice {
			if bm, ok := block.(map[string]any); ok && hasCacheControl(bm) {
				return true
			}
		}
	}
	for _, listKey := range []string{"messages", "input", "tools"} {
		if items, ok := payload[listKey].([]any); ok {
			for _, item := range items {
				if im, ok := item.(map[string]any); ok && messageHasCacheControl(im) {
					return true
				}
			}
		}
	}
	return false
}

func payloadHasDeveloperMessage(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	for _, listKey := range []string{"messages", "input"} {
		if items, ok := payload[listKey].([]any); ok {
			for _, item := range items {
				if im, ok := item.(map[string]any); ok {
					if role, _ := im["role"].(string); role == "developer" {
						return true
					}
				}
			}
		}
	}
	return false
}

func detectProxyPassthroughReason(protocol string, payload map[string]any, blocks []proxyTextBlock, skipCache, compressDeveloper, budgetExceeded, circuitOpen bool, policy proxyPolicySnapshot) (decision, strategy, reason string) {
	if budgetExceeded {
		return "budget_timeout", "budget_timeout", "编译预算耗尽，已回退原文并直通上游"
	}
	if isPayloadCacheProtected(protocol, payload, skipCache) {
		return "kept_original", "cache_protected", "已开启「保护 cache_control / prompt_cache_key」：为避免破坏上游 Prompt Cache 前缀，已保留原文直通（如需压缩可在代理策略中关闭该选项）"
	}
	if circuitOpen {
		msg := "编译熔断器处于 OPEN 状态，已跳过编译并保留原文直通（请检查模型配置后点击「立即恢复编译」）"
		if lastErr, _ := compilerCB.Status()["last_error"].(string); lastErr != "" {
			msg += "；最近错误：" + lastErr
		}
		return "kept_original", "circuit_open", msg
	}
	nonLocalCount := 0
	shortCount := 0
	nonProseCount := 0
	for _, b := range blocks {
		if b.localOnly {
			continue
		}
		nonLocalCount++
		blockMinRunes := b.minRunes
		if blockMinRunes <= 0 {
			blockMinRunes = policy.MinRunes
		}
		if utf8.RuneCountInString(strings.TrimSpace(b.text)) < blockMinRunes {
			shortCount++
		} else if policy.SkipNonProse && isNonProsePayload(b.text) {
			nonProseCount++
		}
	}
	if nonLocalCount > 0 && shortCount == nonLocalCount {
		return "kept_original", "short_prompt", fmt.Sprintf("提示词长度低于最小压缩阈值（%d 字符），已保留原文直通", policy.MinRunes)
	}
	if nonLocalCount > 0 && shortCount+nonProseCount == nonLocalCount {
		return "kept_original", "non_prose", "纯 JSON 或代码块载荷，本地跳过编译并保留原文直通"
	}
	if !compressDeveloper && payloadHasDeveloperMessage(payload) {
		return "kept_original", "developer_skipped", "请求包含 developer 角色消息且当前未开启「压缩 developer」，已保留原文直通"
	}
	if len(blocks) == 0 {
		if primary, _ := extractProxyPromptSegments(protocol, payload); len(primary) > 0 {
			allShort := true
			for _, seg := range primary {
				if utf8.RuneCountInString(strings.TrimSpace(seg.text)) >= policy.MinRunes {
					allShort = false
					break
				}
			}
			if allShort {
				return "kept_original", "short_prompt", fmt.Sprintf("提示词长度低于最小压缩阈值（%d 字符），已保留原文直通", policy.MinRunes)
			}
		}
	}
	if len(blocks) > 0 {
		return "kept_original", "passthrough", "历史工具输出无需瘦身或无可省空间，已保留原文直通"
	}
	return "kept_original", "passthrough", "本次请求无满足压缩条件的文本块，已保留原文直通"
}
