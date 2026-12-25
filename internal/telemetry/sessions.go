package telemetry

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// DefaultMaxSessions is the default bounded LRU session capacity for SessionTracker.
	DefaultMaxSessions = 128
	// DefaultMaxSessionPoints is the default bounded timeline capacity per session.
	DefaultMaxSessionPoints = 64
	// DefaultSessionActiveWindow defines how recently a session must have been seen to count as active.
	DefaultSessionActiveWindow = 15 * time.Minute

	WatermarkOK       = "ok"
	WatermarkWarn     = "warn"
	WatermarkCritical = "critical"

	watermarkWarnUtilPct     = 70.0
	watermarkCriticalUtilPct = 85.0
	watermarkWarnTurnsLeft   = 5
	watermarkCritTurnsLeft   = 2

	maxSessionLabelRunes = 96
	sessionCompactDrop   = 0.40
)

// SessionTurnInput carries privacy-safe per-turn telemetry fed into SessionTracker.
// Callers must pass only truncated 12-hex SHA-256 IDs (or hashes); raw prompts,
// file contents, and secrets are never accepted or stored.
type SessionTurnInput struct {
	SessionID    string
	ClientName   string
	Protocol     string
	Model        string
	Timestamp    time.Time
	OrigTokens   int64
	SentTokens   int64
	SavedTokens  int64
	CachedTokens int64
	NetSavedUSD  float64
	FastTier     bool
	GuardAlert   bool
	Outcome      string
}

// SessionTurnPoint captures a single turn on a session's context-growth timeline.
type SessionTurnPoint struct {
	Turn         int    `json:"turn"`
	Timestamp    string `json:"timestamp"`
	OrigTokens   int64  `json:"orig_tokens"`
	SentTokens   int64  `json:"sent_tokens"`
	SavedTokens  int64  `json:"saved_tokens"`
	CachedTokens int64  `json:"cached_tokens"`
	FastTier     bool   `json:"fast_tier"`
	GuardAlert   bool   `json:"guard_alert"`
	Outcome      string `json:"outcome"`
}

// SessionSummary aggregates context utilization, growth watermark, caching, fast-tier routing,
// guard alerts, and token/USD savings for one Coding Agent session.
type SessionSummary struct {
	SessionID               string             `json:"session_id"`
	ClientName              string             `json:"client_name"`
	Protocol                string             `json:"protocol"`
	Model                   string             `json:"model"`
	ContextWindowTokens     int64              `json:"context_window_tokens"`
	StartedAt               string             `json:"started_at"`
	LastSeenAt              string             `json:"last_seen_at"`
	Turns                   int                `json:"turns"`
	LatestContextTokens     int64              `json:"latest_context_tokens"`
	PeakContextTokens       int64              `json:"peak_context_tokens"`
	WindowUtilizationPct    float64            `json:"window_utilization_pct"`
	AvgTokensPerTurn        int64              `json:"avg_tokens_per_turn"`
	EstimatedTurnsRemaining int                `json:"estimated_turns_remaining"`
	WatermarkLevel          string             `json:"watermark_level"`
	CacheHitTurns           int                `json:"cache_hit_turns"`
	CacheHitRatePct         float64            `json:"cache_hit_rate_pct"`
	FastTierTurns           int                `json:"fast_tier_turns"`
	FastTierRatePct         float64            `json:"fast_tier_rate_pct"`
	GuardAlertTurns         int                `json:"guard_alert_turns"`
	TotalOriginalTokens     int64              `json:"total_original_tokens"`
	TotalSavedTokens        int64              `json:"total_saved_tokens"`
	SavingsRatePct          float64            `json:"savings_rate_pct"`
	NetSavedUSD             float64            `json:"net_saved_usd"`
	Points                  []SessionTurnPoint `json:"points"`
}

// SessionReport is the aggregated payload returned by GET /api/sessions and `babel sessions --json`.
type SessionReport struct {
	Range           string           `json:"range"`
	SessionsTotal   int              `json:"sessions_total"`
	ActiveSessions  int              `json:"active_sessions"`
	WatermarkAlerts int              `json:"watermark_alerts"`
	Sessions        []SessionSummary `json:"sessions"`
	UpdatedAt       string           `json:"updated_at"`
}

// FormatSessionID formats a 32-byte SHA-256 session fingerprint into a truncated
// 12-hex-char lowercase session identifier.
func FormatSessionID(fp [32]byte) string {
	return hex.EncodeToString(fp[:6])
}

// EstimateModelContextWindow returns the built-in context window size (in tokens)
// for known model families, falling back to 128000 for unrecognized models.
func EstimateModelContextWindow(model string) int64 {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndexByte(m, '/'); idx >= 0 && idx+1 < len(m) {
		m = m[idx+1:]
	}
	switch {
	case strings.HasPrefix(m, "claude-") || strings.Contains(m, ".claude-"):
		return 200000
	case strings.HasPrefix(m, "gpt-5"):
		return 272000
	case strings.HasPrefix(m, "gpt-4.1"):
		return 1047576
	case strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4"):
		return 200000
	case strings.HasPrefix(m, "gpt-4o"):
		return 128000
	case strings.HasPrefix(m, "gemini-2") || strings.HasPrefix(m, "gemini-1.5"):
		return 1048576
	case strings.HasPrefix(m, "deepseek-"):
		return 128000
	default:
		return 128000
	}
}

type sessionTurnRecord struct {
	point       SessionTurnPoint
	ts          time.Time
	netSavedUSD float64
}

type trackedSession struct {
	sessionID  string
	clientName string
	protocol   string
	model      string
	startedAt  time.Time
	lastSeenAt time.Time

	totalTurns                 int
	effectiveTurns             int
	lastEffectiveContextTokens int64
	peakContextTokens          int64
	cacheHitTurns              int
	fastTierTurns              int
	guardAlertTurns            int
	totalOriginalTokens        int64
	totalSavedTokens           int64
	netSavedUSD                float64

	points []sessionTurnRecord
}

// SessionTracker maintains a thread-safe bounded LRU collection of privacy-safe
// Coding Agent session timelines and context-window watermarks.
type SessionTracker struct {
	mu          sync.RWMutex
	maxSessions int
	maxPoints   int
	lru         *list.List
	byID        map[string]*list.Element
}

// NewSessionTracker creates a SessionTracker with DefaultMaxSessions (128)
// and DefaultMaxSessionPoints (64).
func NewSessionTracker() *SessionTracker {
	return NewSessionTrackerWithLimits(DefaultMaxSessions, DefaultMaxSessionPoints)
}

// NewSessionTrackerWithLimits creates a SessionTracker with explicit bounded capacities.
func NewSessionTrackerWithLimits(maxSessions, maxPoints int) *SessionTracker {
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	if maxPoints <= 0 {
		maxPoints = DefaultMaxSessionPoints
	}
	return &SessionTracker{
		maxSessions: maxSessions,
		maxPoints:   maxPoints,
		lru:         list.New(),
		byID:        make(map[string]*list.Element, min(maxSessions, 32)),
	}
}

// Reset clears all tracked sessions.
func (t *SessionTracker) Reset() {
	t.mu.Lock()
	t.lru.Init()
	clear(t.byID)
	t.mu.Unlock()
}

// Len returns the number of currently retained sessions.
func (t *SessionTracker) Len() int {
	t.mu.RLock()
	n := len(t.byID)
	t.mu.RUnlock()
	return n
}

// RecordTurn records a single proxy request turn for a session, maintaining LRU eviction
// and per-session point bounds.
func (t *SessionTracker) RecordTurn(in SessionTurnInput) {
	sid := normalizeSessionID(in.SessionID)
	ts := in.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	} else {
		ts = ts.UTC()
	}

	clientName := sanitizeSessionLabel(in.ClientName, maxSessionLabelRunes)
	proto := strings.ToLower(sanitizeSessionLabel(in.Protocol, 32))
	model := sanitizeSessionLabel(in.Model, maxSessionLabelRunes)
	outcome := strings.ToLower(sanitizeSessionLabel(in.Outcome, 48))

	origTok := max(in.OrigTokens, 0)
	sentTok := max(in.SentTokens, 0)
	savedTok := max(in.SavedTokens, 0)
	if origTok == 0 {
		savedTok = 0
	} else if savedTok > origTok {
		savedTok = origTok
	}
	cachedTok := max(in.CachedTokens, 0)
	netUSD := in.NetSavedUSD
	if math.IsNaN(netUSD) || math.IsInf(netUSD, 0) {
		netUSD = 0
	}

	ctxTok := effectiveTurnContextTokens(sentTok, origTok)
	effective := isEffectiveSessionTurn(outcome, origTok, sentTok)

	t.mu.Lock()
	defer t.mu.Unlock()

	if t.lru == nil {
		t.lru = list.New()
	}
	if t.byID == nil {
		t.byID = make(map[string]*list.Element, min(t.maxSessions, 32))
	}

	var sess *trackedSession
	if elem, ok := t.byID[sid]; ok {
		t.lru.MoveToFront(elem)
		sess = elem.Value.(*trackedSession)
	} else {
		for len(t.byID) >= t.maxSessions {
			oldest := t.lru.Back()
			if oldest == nil {
				break
			}
			oldSess := oldest.Value.(*trackedSession)
			delete(t.byID, oldSess.sessionID)
			t.lru.Remove(oldest)
		}
		sess = &trackedSession{
			sessionID:  sid,
			clientName: "Unknown",
			protocol:   "unknown",
			startedAt:  ts,
			lastSeenAt: ts,
			points:     make([]sessionTurnRecord, 0, min(t.maxPoints, 8)),
		}
		elem := t.lru.PushFront(sess)
		t.byID[sid] = elem
	}

	if clientName != "" && (sess.clientName == "" || sess.clientName == "Unknown" || !strings.EqualFold(clientName, "Unknown")) {
		sess.clientName = clientName
	}
	if proto != "" && (sess.protocol == "" || sess.protocol == "unknown") {
		sess.protocol = proto
	} else if proto != "" && !in.FastTier {
		sess.protocol = proto
	}
	if model != "" && (!in.FastTier || sess.model == "") {
		sess.model = model
	}

	if ts.Before(sess.startedAt) {
		sess.startedAt = ts
	}
	if ts.After(sess.lastSeenAt) {
		sess.lastSeenAt = ts
	}

	sess.totalTurns++
	if in.GuardAlert {
		sess.guardAlertTurns++
	}
	if effective {
		sess.effectiveTurns++
		sess.lastEffectiveContextTokens = ctxTok
		if ctxTok > sess.peakContextTokens {
			sess.peakContextTokens = ctxTok
		}
		if cachedTok > 0 {
			sess.cacheHitTurns++
		}
		if in.FastTier {
			sess.fastTierTurns++
		}
		sess.totalOriginalTokens += origTok
		sess.totalSavedTokens += savedTok
		sess.netSavedUSD += netUSD
	}

	rec := sessionTurnRecord{
		point: SessionTurnPoint{
			Turn:         sess.totalTurns,
			Timestamp:    ts.Format(time.RFC3339),
			OrigTokens:   origTok,
			SentTokens:   sentTok,
			SavedTokens:  savedTok,
			CachedTokens: cachedTok,
			FastTier:     in.FastTier,
			GuardAlert:   in.GuardAlert,
			Outcome:      outcome,
		},
		ts:          ts,
		netSavedUSD: netUSD,
	}

	if len(sess.points) < t.maxPoints {
		sess.points = append(sess.points, rec)
	} else {
		copy(sess.points, sess.points[1:])
		sess.points[len(sess.points)-1] = rec
	}
}

// QueryReport builds a range-filtered SessionReport for "1h", "24h" (default), or "7d".
func (t *SessionTracker) QueryReport(rangeKey string, now time.Time) (SessionReport, error) {
	normRange := strings.ToLower(strings.TrimSpace(rangeKey))
	if normRange == "" {
		normRange = "24h"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	_, _, winStart, winEnd, err := ResolveRangeWindow(normRange, now)
	if err != nil {
		return SessionReport{}, err
	}

	activeCutoff := now.Add(-DefaultSessionActiveWindow)

	t.mu.RLock()
	summaries := make([]SessionSummary, 0, len(t.byID))
	type sortableSummary struct {
		summary  SessionSummary
		lastSeen time.Time
	}
	ranked := make([]sortableSummary, 0, len(t.byID))

	for elem := t.lru.Front(); elem != nil; elem = elem.Next() {
		sess := elem.Value.(*trackedSession)
		summary, lastSeen, ok := buildSessionSummaryInWindow(sess, winStart, winEnd)
		if !ok {
			continue
		}
		ranked = append(ranked, sortableSummary{
			summary:  summary,
			lastSeen: lastSeen,
		})
	}
	t.mu.RUnlock()

	sort.Slice(ranked, func(i, j int) bool {
		if !ranked[i].lastSeen.Equal(ranked[j].lastSeen) {
			return ranked[i].lastSeen.After(ranked[j].lastSeen)
		}
		return ranked[i].summary.SessionID < ranked[j].summary.SessionID
	})

	activeCount := 0
	alertCount := 0
	for _, item := range ranked {
		summaries = append(summaries, item.summary)
		if !item.lastSeen.Before(activeCutoff) {
			activeCount++
		}
		if item.summary.WatermarkLevel == WatermarkWarn || item.summary.WatermarkLevel == WatermarkCritical {
			alertCount++
		}
	}

	return SessionReport{
		Range:           normRange,
		SessionsTotal:   len(summaries),
		ActiveSessions:  activeCount,
		WatermarkAlerts: alertCount,
		Sessions:        summaries,
		UpdatedAt:       now.Format(time.RFC3339),
	}, nil
}

func buildSessionSummaryInWindow(sess *trackedSession, winStart, winEnd int64) (SessionSummary, time.Time, bool) {
	if len(sess.points) == 0 {
		return SessionSummary{}, time.Time{}, false
	}

	filtered := make([]sessionTurnRecord, 0, len(sess.points))
	for _, rec := range sess.points {
		sec := rec.ts.Unix()
		if sec >= winStart && sec < winEnd {
			filtered = append(filtered, rec)
		}
	}
	if len(filtered) == 0 {
		return SessionSummary{}, time.Time{}, false
	}

	// Preserve full cumulative session totals when the entire session falls within the requested window
	// (important once a session exceeds the 64-point timeline retention cap).
	fullSessionInWindow := len(filtered) == len(sess.points) &&
		sess.startedAt.Unix() >= winStart &&
		sess.lastSeenAt.Unix() < winEnd

	var (
		startedAt           time.Time
		lastSeenAt          time.Time
		turns               int
		effectiveTurns      int
		peakContextTokens   int64
		cacheHitTurns       int
		fastTierTurns       int
		guardAlertTurns     int
		totalOriginalTokens int64
		totalSavedTokens    int64
		netSavedUSD         float64
	)

	if fullSessionInWindow {
		startedAt = sess.startedAt
		lastSeenAt = sess.lastSeenAt
		turns = sess.totalTurns
		effectiveTurns = sess.effectiveTurns
		peakContextTokens = sess.peakContextTokens
		cacheHitTurns = sess.cacheHitTurns
		fastTierTurns = sess.fastTierTurns
		guardAlertTurns = sess.guardAlertTurns
		totalOriginalTokens = sess.totalOriginalTokens
		totalSavedTokens = sess.totalSavedTokens
		netSavedUSD = sess.netSavedUSD
	} else {
		startedAt = filtered[0].ts
		lastSeenAt = filtered[0].ts
		turns = len(filtered)
		for _, rec := range filtered {
			if rec.ts.Before(startedAt) {
				startedAt = rec.ts
			}
			if rec.ts.After(lastSeenAt) {
				lastSeenAt = rec.ts
			}
			if rec.point.GuardAlert {
				guardAlertTurns++
			}
			if !isEffectiveSessionTurn(rec.point.Outcome, rec.point.OrigTokens, rec.point.SentTokens) {
				continue
			}
			effectiveTurns++
			ctxTok := effectiveTurnContextTokens(rec.point.SentTokens, rec.point.OrigTokens)
			if ctxTok > peakContextTokens {
				peakContextTokens = ctxTok
			}
			if rec.point.CachedTokens > 0 {
				cacheHitTurns++
			}
			if rec.point.FastTier {
				fastTierTurns++
			}
			totalOriginalTokens += rec.point.OrigTokens
			totalSavedTokens += rec.point.SavedTokens
			netSavedUSD += rec.netSavedUSD
		}
	}

	points := make([]SessionTurnPoint, len(filtered))
	effectivePoints := make([]SessionTurnPoint, 0, len(filtered))
	for i, rec := range filtered {
		points[i] = rec.point
		if isEffectiveSessionTurn(rec.point.Outcome, rec.point.OrigTokens, rec.point.SentTokens) {
			effectivePoints = append(effectivePoints, rec.point)
		}
	}

	var latestContextTokens int64
	if len(effectivePoints) > 0 {
		lastEff := effectivePoints[len(effectivePoints)-1]
		latestContextTokens = effectiveTurnContextTokens(lastEff.SentTokens, lastEff.OrigTokens)
	} else if fullSessionInWindow && sess.lastEffectiveContextTokens > 0 {
		latestContextTokens = sess.lastEffectiveContextTokens
	}
	if latestContextTokens > peakContextTokens {
		peakContextTokens = latestContextTokens
	}

	ctxWindow := EstimateModelContextWindow(sess.model)
	utilPct := 0.0
	if ctxWindow > 0 && latestContextTokens > 0 {
		utilPct = RoundPct(float64(latestContextTokens) * 100.0 / float64(ctxWindow))
	}

	avgGrowthPerTurn, estTurnsRemaining := estimateSessionContextRunway(effectivePoints, ctxWindow, latestContextTokens)
	watermark := classifySessionWatermark(utilPct, estTurnsRemaining)

	cacheHitRatePct := 0.0
	fastTierRatePct := 0.0
	if effectiveTurns > 0 {
		cacheHitRatePct = RoundPct(float64(cacheHitTurns) * 100.0 / float64(effectiveTurns))
		fastTierRatePct = RoundPct(float64(fastTierTurns) * 100.0 / float64(effectiveTurns))
	}

	savingsRatePct := 0.0
	if totalOriginalTokens > 0 && totalSavedTokens > 0 {
		savingsRatePct = RoundPct(float64(totalSavedTokens) * 100.0 / float64(totalOriginalTokens))
	}

	return SessionSummary{
		SessionID:               sess.sessionID,
		ClientName:              sess.clientName,
		Protocol:                sess.protocol,
		Model:                   sess.model,
		ContextWindowTokens:     ctxWindow,
		StartedAt:               startedAt.UTC().Format(time.RFC3339),
		LastSeenAt:              lastSeenAt.UTC().Format(time.RFC3339),
		Turns:                   turns,
		LatestContextTokens:     latestContextTokens,
		PeakContextTokens:       peakContextTokens,
		WindowUtilizationPct:    utilPct,
		AvgTokensPerTurn:        avgGrowthPerTurn,
		EstimatedTurnsRemaining: estTurnsRemaining,
		WatermarkLevel:          watermark,
		CacheHitTurns:           cacheHitTurns,
		CacheHitRatePct:         cacheHitRatePct,
		FastTierTurns:           fastTierTurns,
		FastTierRatePct:         fastTierRatePct,
		GuardAlertTurns:         guardAlertTurns,
		TotalOriginalTokens:     totalOriginalTokens,
		TotalSavedTokens:        totalSavedTokens,
		SavingsRatePct:          savingsRatePct,
		NetSavedUSD:             RoundUSD(netSavedUSD),
		Points:                  points,
	}, lastSeenAt, true
}

func isNonEffectiveSessionOutcome(outcome string) bool {
	switch outcome {
	case "guardrail_blocked", "upstream_error", "canceled", "client_canceled", "failed", "error":
		return true
	default:
		return false
	}
}

func isEffectiveSessionTurn(outcome string, origTok, sentTok int64) bool {
	if isNonEffectiveSessionOutcome(outcome) {
		return false
	}
	return effectiveTurnContextTokens(sentTok, origTok) > 0
}

func effectiveTurnContextTokens(sentTokens, origTokens int64) int64 {
	if sentTokens > 0 {
		return sentTokens
	}
	if origTokens > 0 {
		return origTokens
	}
	return 0
}

// estimateSessionContextRunway computes positive context growth per turn and estimated turns
// remaining before reaching contextWindowTokens. Returns (-1) when not growing or unknown,
// and 0 when latestContextTokens already meets or exceeds the model window.
func estimateSessionContextRunway(points []SessionTurnPoint, contextWindowTokens, latestContextTokens int64) (avgGrowthPerTurn int64, estTurnsRemaining int) {
	if len(points) < 2 {
		if contextWindowTokens > 0 && latestContextTokens >= contextWindowTokens {
			return 0, 0
		}
		return 0, -1
	}

	// Start from the latest post-compaction segment if context sharply dropped (>40%),
	// e.g. after the user ran /compact inside a long agent session.
	startIdx := 0
	for i := 1; i < len(points); i++ {
		prev := effectiveTurnContextTokens(points[i-1].SentTokens, points[i-1].OrigTokens)
		curr := effectiveTurnContextTokens(points[i].SentTokens, points[i].OrigTokens)
		if prev > 0 && float64(prev-curr) > float64(prev)*sessionCompactDrop {
			startIdx = i
		}
	}

	if len(points)-startIdx < 2 {
		if contextWindowTokens > 0 && latestContextTokens >= contextWindowTokens {
			return 0, 0
		}
		return 0, -1
	}

	firstPt := points[startIdx]
	lastPt := points[len(points)-1]
	firstCtx := effectiveTurnContextTokens(firstPt.SentTokens, firstPt.OrigTokens)
	lastCtx := effectiveTurnContextTokens(lastPt.SentTokens, lastPt.OrigTokens)
	delta := lastCtx - firstCtx
	turnSpan := int64(len(points) - 1 - startIdx)

	if delta <= 0 || turnSpan <= 0 {
		if contextWindowTokens > 0 && latestContextTokens >= contextWindowTokens {
			return 0, 0
		}
		return 0, -1
	}

	growth := int64(math.Round(float64(delta) / float64(turnSpan)))
	if growth <= 0 {
		growth = 1
	}

	remaining := contextWindowTokens - latestContextTokens
	if remaining <= 0 {
		return growth, 0
	}
	return growth, int(remaining / growth)
}

func classifySessionWatermark(utilPct float64, estTurnsRemaining int) string {
	if utilPct >= watermarkCriticalUtilPct || (estTurnsRemaining >= 0 && estTurnsRemaining <= watermarkCritTurnsLeft) {
		return WatermarkCritical
	}
	if utilPct >= watermarkWarnUtilPct || (estTurnsRemaining >= 0 && estTurnsRemaining <= watermarkWarnTurnsLeft) {
		return WatermarkWarn
	}
	return WatermarkOK
}

// normalizeSessionID guarantees SessionTracker stores ONLY 12-hex-char SHA-256 IDs
// and never raw prompts, file contents, or arbitrary strings.
func normalizeSessionID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 12 && isASCIIHex(trimmed) {
		return strings.ToLower(trimmed)
	}
	if len(trimmed) == 64 && isASCIIHex(trimmed) {
		return strings.ToLower(trimmed[:12])
	}
	sum := sha256.Sum256([]byte(trimmed))
	return FormatSessionID(sum)
}

func isASCIIHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return len(s) > 0
}

func isSessionBidiOrLineSepRune(r rune) bool {
	switch {
	case r == '\u2028', r == '\u2029', r == '\u200e', r == '\u200f', r == '\u061c', r == '\ufeff':
		return true
	case r >= '\u202a' && r <= '\u202e':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	default:
		return false
	}
}

// sanitizeSessionLabel strips ANSI CSI/OSC sequences, control/bidi/line-sep chars, and bounds rune length.
func sanitizeSessionLabel(raw string, maxRunes int) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxRunes*4))
	runes := 0
	for i := 0; i < len(raw); {
		if raw[i] == 0x1b {
			i++
			if i < len(raw) && raw[i] == '[' {
				i++
				for i < len(raw) && (raw[i] < 0x40 || raw[i] > 0x7e) {
					i++
				}
				if i < len(raw) {
					i++
				}
				continue
			}
			if i < len(raw) && raw[i] == ']' {
				i++
				for i < len(raw) {
					if raw[i] == 0x07 {
						i++
						break
					}
					if raw[i] == 0x1b && i+1 < len(raw) && raw[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
				continue
			}
			continue
		}
		r, sz := utf8.DecodeRuneInString(raw[i:])
		if r == utf8.RuneError && sz == 1 {
			i++
			continue
		}
		i += sz
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isSessionBidiOrLineSepRune(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				if runes < maxRunes {
					b.WriteByte(' ')
					runes++
				}
			}
			continue
		}
		if runes >= maxRunes {
			break
		}
		b.WriteRune(r)
		runes++
	}
	return strings.TrimSpace(b.String())
}
