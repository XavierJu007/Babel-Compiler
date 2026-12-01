package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	maxProxyLogTextBytes = 64 * 1024
	maxProxyLogRoleBytes = 128
)

func truncateProxyLogText(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n...[truncated]"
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

func containsASCIIFold(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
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

var secretPatterns = []struct {
	re         *regexp.Regexp
	repl       string
	maybeMatch func(string) bool
}{
	{
		re:         regexp.MustCompile(`\bsk-(?:ant-|proj-)?[a-zA-Z0-9_-]{16,}\b`),
		repl:       `sk-***[REDACTED]`,
		maybeMatch: func(s string) bool { return strings.Contains(s, "sk-") },
	},
	{
		re:         regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		repl:       `AKIA***[REDACTED]`,
		maybeMatch: func(s string) bool { return strings.Contains(s, "AKIA") },
	},
	{
		re:         regexp.MustCompile(`\bgh[pousr]_[a-zA-Z0-9]{20,}\b`),
		repl:       `gh*_***[REDACTED]`,
		maybeMatch: func(s string) bool { return strings.Contains(s, "gh") && strings.Contains(s, "_") },
	},
	{
		re:         regexp.MustCompile(`\beyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\b`),
		repl:       `eyJ***[JWT_REDACTED]`,
		maybeMatch: func(s string) bool { return strings.Contains(s, "eyJ") && strings.Contains(s, ".") },
	},
	{
		re:         regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}\b`),
		repl:       `AIza***[REDACTED]`,
		maybeMatch: func(s string) bool { return strings.Contains(s, "AIza") },
	},
	{
		re:         regexp.MustCompile(`(?i)([?&]key=)[^&\s"']+`),
		repl:       `${1}***[REDACTED]`,
		maybeMatch: func(s string) bool { return containsASCIIFold(s, "key=") },
	},
	{
		re:         regexp.MustCompile(`(?i)(\bBearer\s+)[a-zA-Z0-9._\-+/=]{12,}`),
		repl:       `${1}***[REDACTED]`,
		maybeMatch: func(s string) bool { return containsASCIIFold(s, "bearer") },
	},
	{
		re:   regexp.MustCompile(`(?i)((?:api[_-]?key|secret[_-]?key|password|passwd|pwd|access[_-]?token|auth[_-]?token)\s*[:=]\s*["']?)[a-zA-Z0-9._\-+/=!@#$%^&*]{6,}(["']?)`),
		repl: `${1}***[REDACTED]${2}`,
		maybeMatch: func(s string) bool {
			return strings.IndexAny(s, ":=") >= 0 &&
				(containsASCIIFold(s, "key") || containsASCIIFold(s, "pass") || containsASCIIFold(s, "pwd") || containsASCIIFold(s, "token"))
		},
	},
}

func redactSecrets(text string) string {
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

type proxyLogEvent struct {
	kind            proxyLogEventKind
	entry           ProxyLog
	logIDs          []string
	estOrigTotal    int
	estCompTotal    int
	upstreamUsage   proxyUpstreamUsage
	outcomeDecision string
	outcomeNote     string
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
					insertProxyLog(redactProxyLog(ev.entry))
				case proxyLogEventUsage:
					applyUpstreamUsageSync(ev.logIDs, ev.estOrigTotal, ev.estCompTotal, ev.upstreamUsage)
				case proxyLogEventOutcome:
					markProxyLogsUpstreamOutcomeSync(ev.logIDs, ev.outcomeDecision, ev.outcomeNote)
				case proxyLogEventClear:
					logsMutex.Lock()
					proxyLogs = nil
					pendingLogOutcomes = map[string]pendingLogOutcome{}
					pendingLogOutcomeOrder = nil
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

func clearProxyLogs() {
	if logRedactAsync.Load() && logRedactQueue != nil {
		done := make(chan struct{})
		logRedactQueue <- proxyLogEvent{kind: proxyLogEventClear, done: done}
		<-done
		return
	}
	logsMutex.Lock()
	proxyLogs = nil
	pendingLogOutcomes = map[string]pendingLogOutcome{}
	pendingLogOutcomeOrder = nil
	logsMutex.Unlock()
}

func drainAsyncLogRedaction(timeout time.Duration) {
	if !logRedactAsync.Load() || logRedactQueue == nil {
		return
	}
	done := make(chan struct{})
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

func redactProxyLog(entry ProxyLog) ProxyLog {
	if !isLogRedactEnabled() {
		entry.Original = truncateProxyLogText(entry.Original, maxProxyLogTextBytes)
		entry.Compiled = truncateProxyLogText(entry.Compiled, maxProxyLogTextBytes)
		entry.Reason = truncateProxyLogText(entry.Reason, maxProxyLogTextBytes)
		return entry
	}
	redactedOrig := redactSecrets(entry.Original)
	redactedComp := redactedOrig
	if entry.Compiled != entry.Original {
		redactedComp = redactSecrets(entry.Compiled)
	}
	if redactedOrig != entry.Original || redactedComp != entry.Compiled {
		entry.Redacted = true
		proxyMetrics.redactMatchedTotal.Add(1)
	}
	entry.Original = truncateProxyLogText(redactedOrig, maxProxyLogTextBytes)
	entry.Compiled = truncateProxyLogText(redactedComp, maxProxyLogTextBytes)
	entry.Reason = truncateProxyLogText(redactSecrets(entry.Reason), maxProxyLogTextBytes)
	return entry
}

type pendingLogOutcome struct {
	decision string
	note     string
}

const maxPendingLogOutcomes = 4096

var (
	pendingLogOutcomes     = map[string]pendingLogOutcome{}
	pendingLogOutcomeOrder []string
)

func applyOutcomeToProxyLog(entry *ProxyLog, decision, note string) {
	if entry == nil || decision == "" {
		return
	}
	if entry.Decision == "adopted" || entry.Decision == "local_fast" || entry.Decision == "dry_run_would_adopt" {
		entry.Decision = decision
		if note != "" {
			if entry.Reason != "" {
				entry.Reason = truncateProxyLogText(entry.Reason+"；"+note, maxProxyLogTextBytes)
			} else {
				entry.Reason = truncateProxyLogText(note, maxProxyLogTextBytes)
			}
		}
	}
}

func insertProxyLog(entry ProxyLog) {
	entry.Role = truncateProxyLogText(entry.Role, maxProxyLogRoleBytes)
	entry.Original = truncateProxyLogText(entry.Original, maxProxyLogTextBytes)
	entry.Compiled = truncateProxyLogText(entry.Compiled, maxProxyLogTextBytes)
	entry.Reason = truncateProxyLogText(entry.Reason, maxProxyLogTextBytes)
	logsMutex.Lock()
	defer logsMutex.Unlock()
	if pending, ok := pendingLogOutcomes[entry.ID]; ok {
		delete(pendingLogOutcomes, entry.ID)
		applyOutcomeToProxyLog(&entry, pending.decision, pending.note)
	}
	// 原地移位：单次追加不分配新切片，避免高并发下反复复制整段日志。
	if len(proxyLogs) < maxLogs {
		proxyLogs = append(proxyLogs, ProxyLog{})
	}
	copy(proxyLogs[1:], proxyLogs[:len(proxyLogs)-1])
	proxyLogs[0] = entry
}

func appendProxyLog(entry ProxyLog) {
	entry.Role = truncateProxyLogText(entry.Role, maxProxyLogRoleBytes)
	if logRedactAsync.Load() && logRedactQueue != nil {
		evBytes := approxProxyLogEventBytes(entry)
		if logRedactQueueBytes.Add(evBytes) > maxAsyncLogQueueBytes {
			// In-flight byte budget exceeded: retain sanitized metadata without
			// blocking the request thread on synchronous regex redaction or hoarding raw text.
			logRedactQueueBytes.Add(-evBytes)
			entry.Original = ""
			entry.Compiled = ""
			entry.Reason = truncateProxyLogText(entry.Reason, maxProxyLogTextBytes)
			evBytes = approxProxyLogEventBytes(entry)
			if logRedactQueueBytes.Add(evBytes) > maxAsyncLogQueueBytes {
				logRedactQueueBytes.Add(-evBytes)
				proxyMetrics.redactSyncFallbackTotal.Add(1)
				insertProxyLog(redactProxyLog(entry))
				return
			}
		}
		select {
		case logRedactQueue <- proxyLogEvent{kind: proxyLogEventAppend, entry: entry, reservedBytes: evBytes}:
			proxyMetrics.redactAsyncTotal.Add(1)
			return
		default: // 队列满时释放字节配额并退回同步路径，绝不阻塞请求
			logRedactQueueBytes.Add(-evBytes)
			proxyMetrics.redactSyncFallbackTotal.Add(1)
		}
	}
	insertProxyLog(redactProxyLog(entry))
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
	if len(logIDs) == 0 || decision == "" {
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
	markProxyLogsUpstreamOutcomeSync(logIDs, decision, note)
}

func markProxyLogsUpstreamOutcomeSync(logIDs []string, decision, note string) {
	if len(logIDs) == 0 || decision == "" {
		return
	}
	idSet := make(map[string]bool, len(logIDs))
	for _, id := range logIDs {
		idSet[id] = true
	}
	logsMutex.Lock()
	defer logsMutex.Unlock()
	matched := make(map[string]bool, len(logIDs))
	for i := range proxyLogs {
		id := proxyLogs[i].ID
		if !idSet[id] {
			continue
		}
		matched[id] = true
		applyOutcomeToProxyLog(&proxyLogs[i], decision, note)
	}
	// If an async append for an ID is still in flight on logRedactQueue, stash the
	// terminal outcome so insertProxyLog applies it atomically when the entry lands.
	// Use FIFO eviction of the oldest unmatched ID so recent in-flight entries are never wiped.
	for id := range idSet {
		if matched[id] {
			continue
		}
		if _, exists := pendingLogOutcomes[id]; !exists {
			for len(pendingLogOutcomes) >= maxPendingLogOutcomes && len(pendingLogOutcomeOrder) > 0 {
				oldest := pendingLogOutcomeOrder[0]
				pendingLogOutcomeOrder = pendingLogOutcomeOrder[1:]
				delete(pendingLogOutcomes, oldest)
			}
			pendingLogOutcomeOrder = append(pendingLogOutcomeOrder, id)
		}
		pendingLogOutcomes[id] = pendingLogOutcome{decision: decision, note: note}
	}
	if len(pendingLogOutcomeOrder) > maxPendingLogOutcomes*2 {
		compacted := pendingLogOutcomeOrder[:0]
		for _, id := range pendingLogOutcomeOrder {
			if _, ok := pendingLogOutcomes[id]; ok {
				compacted = append(compacted, id)
			}
		}
		pendingLogOutcomeOrder = compacted
	}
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

	idSet := make(map[string]bool, len(logIDs))
	for _, id := range logIDs {
		idSet[id] = true
	}

	logsMutex.Lock()
	defer logsMutex.Unlock()
	for i := range proxyLogs {
		if idSet[proxyLogs[i].ID] {
			proxyLogs[i].RealPromptTokens = usage.PromptTokens
			proxyLogs[i].UpstreamCachedTokens = usage.CachedTokens
			proxyLogs[i].UpstreamCacheCreationTokens = usage.CacheCreationTokens
			proxyLogs[i].EstOrigTokens = estOrigTotal
			proxyLogs[i].RealBillingRatio = usageTag
		}
	}
}
