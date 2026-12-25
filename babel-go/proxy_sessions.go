package main

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// proxySessions tracks bounded privacy-safe Coding Agent session timelines and context watermarks.
var proxySessions = telemetry.NewSessionTracker()

// resetProxySessionTracker clears in-memory session telemetry (called by isolateProxyState in tests).
func resetProxySessionTracker() {
	proxySessions.Reset()
}

// recordProxySessionTurn records a single proxy request turn into proxySessions using only
// a truncated 12-hex-char SHA-256 session ID and privacy-redacted metadata.
func recordProxySessionTurn(
	sessionFP [32]byte,
	clientName, proto, model string,
	origTokens, sentTokens, savedTokens, cachedTokens int64,
	netSavedUSD float64,
	fastTier, guardAlert bool,
	outcome string,
) {
	fp := sessionFP
	if fp == ([32]byte{}) {
		h := sha256.New()
		_, _ = h.Write([]byte("session-fallback"))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(proto))))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strings.TrimSpace(clientName)))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strings.TrimSpace(model)))
		h.Sum(fp[:0])
	}

	proxySessions.RecordTurn(telemetry.SessionTurnInput{
		SessionID:    telemetry.FormatSessionID(fp),
		ClientName:   redactSecrets(redactURLQuerySecretFast(strings.TrimSpace(clientName))),
		Protocol:     strings.ToLower(strings.TrimSpace(proto)),
		Model:        redactSecrets(redactURLQuerySecretFast(strings.TrimSpace(model))),
		Timestamp:    time.Now().UTC(),
		OrigTokens:   origTokens,
		SentTokens:   sentTokens,
		SavedTokens:  savedTokens,
		CachedTokens: cachedTokens,
		NetSavedUSD:  netSavedUSD,
		FastTier:     fastTier,
		GuardAlert:   guardAlert,
		Outcome:      strings.TrimSpace(outcome),
	})
}

// snapshotSessionReport returns the current session timeline & context watermark report
// for rangeKey ("1h" | "24h" | "7d"; empty defaults to "24h").
func snapshotSessionReport(rangeKey string) (telemetry.SessionReport, error) {
	return proxySessions.QueryReport(rangeKey, time.Now().UTC())
}

// applySessionHealthSummary merges compact session telemetry counts into a /healthz payload map.
func applySessionHealthSummary(healthPayload map[string]any) {
	if healthPayload == nil {
		return
	}
	rep, err := proxySessions.QueryReport("24h", time.Now().UTC())
	if err != nil {
		return
	}
	healthPayload["active_sessions"] = rep.ActiveSessions
	healthPayload["session_watermark_alerts"] = rep.WatermarkAlerts
}

// handleAPISessions serves GET /api/sessions?range=1h|24h|7d (auth-gated with BABEL_AUTH_TOKEN).
func handleAPISessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !authorizeAPIAuthToken(r) {
		writeUnauthorizedAPI(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Vary", "Authorization, X-Babel-Auth-Token")
	w.Header().Set("Cache-Control", "no-store")

	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET"})
		return
	}

	rangeKey := strings.TrimSpace(r.URL.Query().Get("range"))
	if rangeKey == "" {
		rangeKey = "24h"
	}
	rep, err := snapshotSessionReport(rangeKey)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "range 仅支持 1h / 24h / 7d"})
		return
	}
	_ = json.NewEncoder(w).Encode(rep)
}
