package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	reportDefaultRange = "7d"
	reportMaxTopItems  = 5
	reportMaxFieldLen  = 160
)

// ReportSessionSummary carries aggregate agent-session and context-watermark metrics
// into the redacted savings report.
type ReportSessionSummary struct {
	SessionsTotal   int `json:"sessions_total"`
	ActiveSessions  int `json:"active_sessions"`
	WatermarkAlerts int `json:"watermark_alerts"`
}

// reportSessionSummaryProvider defaults directly to snapshotSessionReport;
// guarded by reportSessionSummaryProviderMu so concurrent server initialization,
// report reads, and test overrides are race-free.
var (
	reportSessionSummaryProviderMu sync.RWMutex
	reportSessionSummaryProvider   func(rangeKey string) ReportSessionSummary = defaultReportSessionSummaryProvider
)

func defaultReportSessionSummaryProvider(rangeKey string) ReportSessionSummary {
	rep, err := snapshotSessionReport(rangeKey)
	if err != nil {
		return ReportSessionSummary{}
	}
	return ReportSessionSummary{
		SessionsTotal:   rep.SessionsTotal,
		ActiveSessions:  rep.ActiveSessions,
		WatermarkAlerts: rep.WatermarkAlerts,
	}
}

func setReportSessionSummaryProvider(fn func(rangeKey string) ReportSessionSummary) func() {
	reportSessionSummaryProviderMu.Lock()
	prev := reportSessionSummaryProvider
	reportSessionSummaryProvider = fn
	reportSessionSummaryProviderMu.Unlock()
	return func() {
		reportSessionSummaryProviderMu.Lock()
		reportSessionSummaryProvider = prev
		reportSessionSummaryProviderMu.Unlock()
	}
}

// ReportKPISummary holds the executive KPI rollup for a report window.
type ReportKPISummary struct {
	Requests          int64   `json:"requests"`
	AdoptedRequests   int64   `json:"adopted_requests"`
	AdoptionRatePct   float64 `json:"adoption_rate_pct"`
	OriginalTokens    int64   `json:"original_tokens"`
	SavedTokens       int64   `json:"saved_tokens"`
	SavingsRatePct    float64 `json:"savings_rate_pct"`
	GrossSavedUSD     float64 `json:"gross_saved_usd"`
	OperatingCostUSD  float64 `json:"operating_cost_usd"`
	NetSavedUSD       float64 `json:"net_saved_usd"`
	PricingConfigured bool    `json:"pricing_configured"`
}

// ReportClientRow summarizes savings for one top client in the report window.
type ReportClientRow struct {
	Client          string  `json:"client"`
	Requests        int64   `json:"requests"`
	AdoptedRequests int64   `json:"adopted_requests"`
	OriginalTokens  int64   `json:"original_tokens"`
	SavedTokens     int64   `json:"saved_tokens"`
	SavingsRatePct  float64 `json:"savings_rate_pct"`
	NetSavedUSD     float64 `json:"net_saved_usd"`
}

// ReportModelRow summarizes savings & USD ROI for one top upstream model.
type ReportModelRow struct {
	Model            string  `json:"model"`
	Requests         int64   `json:"requests"`
	AdoptedRequests  int64   `json:"adopted_requests"`
	OriginalTokens   int64   `json:"original_tokens"`
	SavedTokens      int64   `json:"saved_tokens"`
	SavingsRatePct   float64 `json:"savings_rate_pct"`
	GrossSavedUSD    float64 `json:"gross_saved_usd"`
	OperatingCostUSD float64 `json:"operating_cost_usd"`
	NetSavedUSD      float64 `json:"net_saved_usd"`
}

// ReportProtocolRow summarizes savings for one top protocol.
type ReportProtocolRow struct {
	Protocol        string  `json:"protocol"`
	Requests        int64   `json:"requests"`
	AdoptedRequests int64   `json:"adopted_requests"`
	OriginalTokens  int64   `json:"original_tokens"`
	SavedTokens     int64   `json:"saved_tokens"`
	SavingsRatePct  float64 `json:"savings_rate_pct"`
}

// ReportZombieMCPRow highlights an unused MCP server wasting prompt schema tokens.
type ReportZombieMCPRow struct {
	Server       string `json:"server"`
	UnusedTools  int    `json:"unused_tools"`
	WastedTokens int64  `json:"wasted_tokens"`
}

// ReportFileHotspotRow summarizes a privacy-redacted frequently re-read file path.
type ReportFileHotspotRow struct {
	Path            string `json:"path"`
	ReadCount       int64  `json:"read_count"`
	TotalTokens     int64  `json:"total_tokens"`
	SavedTokens     int64  `json:"saved_tokens"`
	RemainingTokens int64  `json:"remaining_tokens"`
}

// ReportGuardrailsSummary summarizes runaway-loop & USD spend guardrails plus fast-tier routing.
type ReportGuardrailsSummary struct {
	AlertsTotal        int64   `json:"alerts_total"`
	HourlySpendUSD     float64 `json:"hourly_spend_usd"`
	DailySpendUSD      float64 `json:"daily_spend_usd"`
	TierRoutingEnabled bool    `json:"tier_routing_enabled"`
}

// SavingsReportSummary is the privacy-redacted export contract for GET /api/report and `babel report`.
type SavingsReportSummary struct {
	GeneratedAt     string                  `json:"generated_at"`
	Range           string                  `json:"range"`
	Version         string                  `json:"version"`
	Summary         ReportKPISummary        `json:"summary"`
	TopClients      []ReportClientRow       `json:"top_clients"`
	TopModels       []ReportModelRow        `json:"top_models"`
	TopProtocols    []ReportProtocolRow     `json:"top_protocols"`
	TopZombieMCPs   []ReportZombieMCPRow    `json:"top_zombie_mcps"`
	TopFileHotspots []ReportFileHotspotRow  `json:"top_file_hotspots"`
	Sessions        ReportSessionSummary    `json:"sessions"`
	Guardrails      ReportGuardrailsSummary `json:"guardrails"`
}

var (
	reportExtraSecretPatterns = []struct {
		re   *regexp.Regexp
		repl string
	}{
		{
			re:   regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}\b`),
			repl: `xox-***[REDACTED]`,
		},
		{
			re:   regexp.MustCompile(`\bglpat-[0-9A-Za-z_-]{12,}\b`),
			repl: `glpat-***[REDACTED]`,
		},
		{
			re:   regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{16,}\b`),
			repl: `key_***[REDACTED]`,
		},
		{
			re:   regexp.MustCompile(`(?is)-----BEGIN [A-Z0-9 -]*PRIVATE KEY(?: BLOCK)?-----(?:.*?-----END [A-Z0-9 -]*PRIVATE KEY(?: BLOCK)?-----|.*)`),
			repl: `[PRIVATE_KEY_REDACTED]`,
		},
	}

	reportUnixUserPathRE = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9/])(?:[A-Za-z]:)?(?:/[^/\s"'\\,:;()\[\]{}|<>]+)*/(?:Users|home)/[^/\s"'\\,:;()\[\]{}|<>]+`)
	reportUnixUserSegRE  = regexp.MustCompile(`(?i)/(?:Users|home)/[^/\s"'\\,:;()\[\]{}|<>]+`)
	reportWinUserPathRE  = regexp.MustCompile(`(?i)(?:[A-Za-z]:)?(?:\\[^\\\s"'/,:;()\[\]{}|<>]+)*\\Users\\[^\\\s"'/,:;()\[\]{}|<>]+`)
	reportTildeUserRE    = regexp.MustCompile(`(^|[^A-Za-z0-9])~[A-Za-z0-9._-]+/`)
	reportANSICSIRegex   = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	reportANSIOSCRegex   = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

func normalizeReportRangeParam(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return reportDefaultRange, true
	}
	switch v {
	case "1h", "24h", "7d":
		return v, true
	default:
		return "", false
	}
}

func normalizeReportFormatParam(raw, defaultFormat string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return defaultFormat, true
	}
	switch v {
	case "json", "md":
		return v, true
	default:
		return "", false
	}
}

// handleAPIReport serves GET /api/report?range=7d|24h|1h&format=md|json.
func handleAPIReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ensureVaryHeaderTokens(w.Header(), "Authorization", "X-Babel-Auth-Token")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if !authorizeAPIAuthToken(r) {
		writeUnauthorizedAPI(w)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET"})
		return
	}

	q := r.URL.Query()
	rangeKey, ok := normalizeReportRangeParam(q.Get("range"))
	if !ok {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "range 仅支持 1h / 24h / 7d"})
		return
	}
	formatKey, ok := normalizeReportFormatParam(q.Get("format"), "json")
	if !ok {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "format 仅支持 md / json"})
		return
	}

	rep, err := buildLiveSavingsReportSummary(rangeKey, time.Now().UTC())
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "生成节省报告失败"})
		return
	}

	if formatKey == "md" {
		md := RenderSavingsReportMarkdown(rep)
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="babel-savings-report-%s.md"`, rangeKey))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(md))
		return
	}

	data, err := json.Marshal(rep)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "报告序列化失败"})
		return
	}
	data = append(data, '\n')
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func getReportSessionSummary(rangeKey string) ReportSessionSummary {
	reportSessionSummaryProviderMu.RLock()
	provider := reportSessionSummaryProvider
	reportSessionSummaryProviderMu.RUnlock()
	if provider == nil {
		return ReportSessionSummary{}
	}
	sum := provider(rangeKey)
	if sum.SessionsTotal < 0 {
		sum.SessionsTotal = 0
	}
	if sum.ActiveSessions < 0 {
		sum.ActiveSessions = 0
	}
	if sum.WatermarkAlerts < 0 {
		sum.WatermarkAlerts = 0
	}
	return sum
}

func buildLiveSavingsReportSummary(rangeKey string, now time.Time) (SavingsReportSummary, error) {
	gs := snapshotGuardrailHealthSummary()
	guard := ReportGuardrailsSummary{
		AlertsTotal:        gs.GuardrailAlertsTotal,
		HourlySpendUSD:     telemetry.RoundUSD(gs.HourlySpendUSD),
		DailySpendUSD:      telemetry.RoundUSD(gs.DailySpendUSD),
		TierRoutingEnabled: gs.TierRoutingEnabled,
	}
	sessions := getReportSessionSummary(rangeKey)
	return buildSavingsReportSummary(rangeKey, now, costLedger, proxyXRayTracker, sessions, guard)
}

func buildSavingsReportSummary(
	rangeKey string,
	now time.Time,
	ledger *telemetry.MemoryLedgerStore,
	xray *telemetry.XRayTracker,
	sessions ReportSessionSummary,
	guardrails ReportGuardrailsSummary,
) (SavingsReportSummary, error) {
	normRange, ok := normalizeReportRangeParam(rangeKey)
	if !ok {
		return SavingsReportSummary{}, fmt.Errorf("range 仅支持 1h / 24h / 7d")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	homeDir, _ := os.UserHomeDir()

	ver := sanitizeReportTextField(version, homeDir)
	if ver == "" {
		ver = "dev"
	}

	if sessions.SessionsTotal < 0 {
		sessions.SessionsTotal = 0
	}
	if sessions.ActiveSessions < 0 {
		sessions.ActiveSessions = 0
	}
	if sessions.WatermarkAlerts < 0 {
		sessions.WatermarkAlerts = 0
	}
	if guardrails.AlertsTotal < 0 {
		guardrails.AlertsTotal = 0
	}
	guardrails.HourlySpendUSD = telemetry.RoundUSD(guardrails.HourlySpendUSD)
	guardrails.DailySpendUSD = telemetry.RoundUSD(guardrails.DailySpendUSD)

	out := SavingsReportSummary{
		GeneratedAt:     now.Format(time.RFC3339),
		Range:           normRange,
		Version:         ver,
		TopClients:      []ReportClientRow{},
		TopModels:       []ReportModelRow{},
		TopProtocols:    []ReportProtocolRow{},
		TopZombieMCPs:   []ReportZombieMCPRow{},
		TopFileHotspots: []ReportFileHotspotRow{},
		Sessions:        sessions,
		Guardrails:      guardrails,
	}

	if ledger != nil {
		lRep, err := ledger.QueryReport(normRange, now)
		if err != nil {
			return SavingsReportSummary{}, err
		}
		var adoptionRatePct float64
		if lRep.ProxyActual.Requests > 0 {
			adoptionRatePct = telemetry.RoundPct(float64(lRep.ProxyActual.AdoptedRequests) * 100.0 / float64(lRep.ProxyActual.Requests))
			if adoptionRatePct > 100 {
				adoptionRatePct = 100
			}
		}
		opCost := lRep.NetSavings.TotalOperatingCostUSD
		if opCost == 0 && (lRep.NetSavings.CompilerCostUSD > 0 || lRep.NetSavings.ValidatorCostUSD > 0) {
			opCost = lRep.NetSavings.CompilerCostUSD + lRep.NetSavings.ValidatorCostUSD
		}
		out.Summary = ReportKPISummary{
			Requests:          lRep.ProxyActual.Requests,
			AdoptedRequests:   lRep.ProxyActual.AdoptedRequests,
			AdoptionRatePct:   adoptionRatePct,
			OriginalTokens:    lRep.ProxyActual.TotalOrigTokens,
			SavedTokens:       lRep.ProxyActual.SavedTokens,
			SavingsRatePct:    lRep.ProxyActual.FullTrafficSavingsRatePct,
			GrossSavedUSD:     telemetry.RoundUSD(lRep.NetSavings.ProxyGrossSavedUSD),
			OperatingCostUSD:  telemetry.RoundUSD(opCost),
			NetSavedUSD:       telemetry.RoundUSD(lRep.NetSavings.NetSavedUSD),
			PricingConfigured: lRep.NetSavings.PricingConfigured,
		}
		out.TopClients = buildReportTopClients(lRep.Breakdowns.ByClient, homeDir)
		out.TopModels = buildReportTopModels(lRep.Breakdowns.ByUpstreamModel, homeDir)
		out.TopProtocols = buildReportTopProtocols(ledger, lRep.Start, lRep.End, homeDir)
	}

	if xray != nil {
		xRep := xray.Snapshot(normRange, now)
		out.TopZombieMCPs = buildReportTopZombieMCPs(xRep.MCPServers, homeDir)
		out.TopFileHotspots = buildReportTopFileHotspots(xRep.FileHotspots, homeDir)
	}

	return out, nil
}

func buildReportTopClients(rows []telemetry.ClientBreakdownRow, homeDir string) []ReportClientRow {
	if len(rows) == 0 {
		return []ReportClientRow{}
	}
	merged := make(map[string]*ReportClientRow, len(rows))
	for _, r := range rows {
		key := sanitizeReportTextField(r.Key, homeDir)
		if key == "" {
			key = "Unknown"
		}
		acc := merged[key]
		if acc == nil {
			acc = &ReportClientRow{Client: key}
			merged[key] = acc
		}
		acc.Requests += r.Requests
		acc.AdoptedRequests += r.AdoptedRequests
		acc.OriginalTokens += r.OrigTokens
		acc.SavedTokens += r.SavedTokens
		acc.NetSavedUSD += r.NetSavedUSD
	}
	out := make([]ReportClientRow, 0, len(merged))
	for _, acc := range merged {
		if acc.OriginalTokens > 0 {
			acc.SavingsRatePct = telemetry.RoundPct(float64(acc.SavedTokens) * 100.0 / float64(acc.OriginalTokens))
		}
		acc.NetSavedUSD = telemetry.RoundUSD(acc.NetSavedUSD)
		out = append(out, *acc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		if out[i].SavedTokens != out[j].SavedTokens {
			return out[i].SavedTokens > out[j].SavedTokens
		}
		return out[i].Client < out[j].Client
	})
	if len(out) > reportMaxTopItems {
		out = out[:reportMaxTopItems]
	}
	return out
}

func buildReportTopModels(rows []telemetry.ModelBreakdownRow, homeDir string) []ReportModelRow {
	if len(rows) == 0 {
		return []ReportModelRow{}
	}
	merged := make(map[string]*ReportModelRow, len(rows))
	for _, r := range rows {
		key := sanitizeReportTextField(r.Key, homeDir)
		if key == "" {
			key = "unknown"
		}
		acc := merged[key]
		if acc == nil {
			acc = &ReportModelRow{Model: key}
			merged[key] = acc
		}
		acc.Requests += r.Requests
		acc.AdoptedRequests += r.AdoptedRequests
		acc.OriginalTokens += r.OrigTokens
		acc.SavedTokens += r.SavedTokens
		acc.GrossSavedUSD += r.GrossSavedUSD
		acc.OperatingCostUSD += r.CompilerCostUSD + r.ValidatorCostUSD
		acc.NetSavedUSD += r.NetSavedUSD
	}
	out := make([]ReportModelRow, 0, len(merged))
	for _, acc := range merged {
		if acc.OriginalTokens > 0 {
			acc.SavingsRatePct = telemetry.RoundPct(float64(acc.SavedTokens) * 100.0 / float64(acc.OriginalTokens))
		}
		acc.GrossSavedUSD = telemetry.RoundUSD(acc.GrossSavedUSD)
		acc.OperatingCostUSD = telemetry.RoundUSD(acc.OperatingCostUSD)
		acc.NetSavedUSD = telemetry.RoundUSD(acc.NetSavedUSD)
		out = append(out, *acc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		if out[i].SavedTokens != out[j].SavedTokens {
			return out[i].SavedTokens > out[j].SavedTokens
		}
		return out[i].Model < out[j].Model
	})
	if len(out) > reportMaxTopItems {
		out = out[:reportMaxTopItems]
	}
	return out
}

func buildReportTopProtocols(ledger *telemetry.MemoryLedgerStore, winStart, winEnd int64, homeDir string) []ReportProtocolRow {
	if ledger == nil {
		return []ReportProtocolRow{}
	}
	n := ledger.Count()
	if n <= 0 {
		return []ReportProtocolRow{}
	}
	entries := ledger.QueryRecent(n)
	merged := make(map[string]*ReportProtocolRow, 8)
	for _, e := range entries {
		if e.UnixTS < winStart || e.UnixTS >= winEnd {
			continue
		}
		if e.Mode == "dry_run" {
			continue
		}
		if !e.UpstreamOK {
			continue
		}
		if e.Unmetered || (e.OriginalTokens <= 0 && (e.Outcome == "bypass" || e.Outcome == "oversize")) {
			continue
		}
		proto := sanitizeReportTextField(e.Protocol, homeDir)
		if proto == "" {
			proto = "unknown"
		}
		acc := merged[proto]
		if acc == nil {
			acc = &ReportProtocolRow{Protocol: proto}
			merged[proto] = acc
		}
		orig := e.OriginalTokens
		if orig < 0 {
			orig = 0
		}
		saved := e.SavedTokens
		if saved < 0 {
			saved = 0
		}
		if orig > 0 && saved > orig {
			saved = orig
		}
		acc.Requests++
		acc.OriginalTokens += orig
		acc.SavedTokens += saved
		if saved > 0 {
			acc.AdoptedRequests++
		}
	}
	out := make([]ReportProtocolRow, 0, len(merged))
	for _, acc := range merged {
		if acc.OriginalTokens > 0 {
			acc.SavingsRatePct = telemetry.RoundPct(float64(acc.SavedTokens) * 100.0 / float64(acc.OriginalTokens))
		}
		out = append(out, *acc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SavedTokens != out[j].SavedTokens {
			return out[i].SavedTokens > out[j].SavedTokens
		}
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].Protocol < out[j].Protocol
	})
	if len(out) > reportMaxTopItems {
		out = out[:reportMaxTopItems]
	}
	return out
}

func buildReportTopZombieMCPs(servers []telemetry.XRayMCPServer, homeDir string) []ReportZombieMCPRow {
	if len(servers) == 0 {
		return []ReportZombieMCPRow{}
	}
	merged := make(map[string]*ReportZombieMCPRow, len(servers))
	for _, srv := range servers {
		if !srv.IsZombie {
			continue
		}
		name := sanitizeReportTextField(srv.Server, homeDir)
		if name == "" || strings.EqualFold(name, "builtin") {
			continue
		}
		acc := merged[name]
		if acc == nil {
			acc = &ReportZombieMCPRow{Server: name}
			merged[name] = acc
		}
		unused := srv.UnusedTools
		if unused <= 0 && srv.DefinedTools > 0 {
			unused = srv.DefinedTools
		}
		if unused > acc.UnusedTools {
			acc.UnusedTools = unused
		}
		if srv.WastedTokens > 0 {
			acc.WastedTokens += srv.WastedTokens
		}
	}
	out := make([]ReportZombieMCPRow, 0, len(merged))
	for _, acc := range merged {
		out = append(out, *acc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WastedTokens != out[j].WastedTokens {
			return out[i].WastedTokens > out[j].WastedTokens
		}
		if out[i].UnusedTools != out[j].UnusedTools {
			return out[i].UnusedTools > out[j].UnusedTools
		}
		return out[i].Server < out[j].Server
	})
	if len(out) > reportMaxTopItems {
		out = out[:reportMaxTopItems]
	}
	return out
}

func buildReportTopFileHotspots(hotspots []telemetry.XRayFileHotspot, homeDir string) []ReportFileHotspotRow {
	if len(hotspots) == 0 {
		return []ReportFileHotspotRow{}
	}
	merged := make(map[string]*ReportFileHotspotRow, len(hotspots))
	for _, h := range hotspots {
		p := sanitizeReportFilePath(h.Path, homeDir)
		if p == "" {
			continue
		}
		acc := merged[p]
		if acc == nil {
			acc = &ReportFileHotspotRow{Path: p}
			merged[p] = acc
		}
		acc.ReadCount += max(int64(0), h.ReadCount)
		acc.TotalTokens += max(int64(0), h.TotalTokens)
		acc.SavedTokens += max(int64(0), h.SavedTokens)
	}
	out := make([]ReportFileHotspotRow, 0, len(merged))
	for _, acc := range merged {
		if acc.SavedTokens > acc.TotalTokens {
			acc.SavedTokens = acc.TotalTokens
		}
		acc.RemainingTokens = acc.TotalTokens - acc.SavedTokens
		out = append(out, *acc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		if out[i].ReadCount != out[j].ReadCount {
			return out[i].ReadCount > out[j].ReadCount
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > reportMaxTopItems {
		out = out[:reportMaxTopItems]
	}
	return out
}

// ==================== Strict Privacy Redaction & Markdown Escaping ====================

func isBidiOrLineSepRune(r rune) bool {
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

func stripReportControlChars(s string) string {
	if s == "" {
		return ""
	}
	// Strip ANSI escape sequences before removing remaining control runes.
	if strings.IndexByte(s, 0x1b) >= 0 {
		s = reportANSIOSCRegex.ReplaceAllString(s, "")
		s = reportANSICSIRegex.ReplaceAllString(s, "")
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || r == '\v' || r == '\f' || r == '\u2028' || r == '\u2029' {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if unicode.IsControl(r) || isBidiOrLineSepRune(r) || !utf8.ValidRune(r) {
			continue
		}
		if r == ' ' {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func applyReportExtraSecretPatterns(s string) string {
	res := s
	for _, pat := range reportExtraSecretPatterns {
		res = pat.re.ReplaceAllString(res, pat.repl)
	}
	return res
}

func scrubReportExtraSecrets(s string) string {
	res := redactXRayText(s)
	res = applyReportExtraSecretPatterns(res)
	if !strings.Contains(res, "__") {
		return res
	}
	segs := strings.Split(res, "__")
	changed := false
	for i, seg := range segs {
		redSeg := applyReportExtraSecretPatterns(seg)
		if redSeg != seg {
			segs[i] = redSeg
			changed = true
		}
	}
	if !changed {
		return res
	}
	return strings.Join(segs, "__")
}

func collectReportHomeDirs(homeDir string) []string {
	var rawDirs []string
	if h := strings.TrimSpace(homeDir); h != "" {
		rawDirs = append(rawDirs, h)
	}
	if h := strings.TrimSpace(os.Getenv("HOME")); h != "" {
		rawDirs = append(rawDirs, h)
	}
	if h := strings.TrimSpace(os.Getenv("USERPROFILE")); h != "" {
		rawDirs = append(rawDirs, h)
	}
	if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
		rawDirs = append(rawDirs, strings.TrimSpace(h))
	}
	seen := make(map[string]struct{}, len(rawDirs)*4)
	out := make([]string, 0, len(rawDirs)*4)
	addVariant := func(v string) {
		if len(v) <= 1 {
			return
		}
		key := strings.ToLower(v)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	addDir := func(dir string) {
		hd := strings.TrimSpace(dir)
		if len(hd) <= 1 {
			return
		}
		addVariant(strings.TrimRight(strings.ReplaceAll(hd, "\\", "/"), "/"))
		addVariant(strings.TrimRight(strings.ReplaceAll(hd, "/", "\\"), "\\"))
	}
	for _, d := range rawDirs {
		addDir(d)
		if resolved, err := filepath.EvalSymlinks(d); err == nil && resolved != "" {
			addDir(resolved)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func isReportPathDelimRune(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '/', '\\', '"', '\'', ',', ':', ';', '(', ')', '[', ']', '{', '}', '|', '<', '>', '=':
		return true
	default:
		return false
	}
}

func isReportPathSepRune(r rune) bool {
	return r == '/' || r == '\\'
}

func runesEqualFold(a, b []rune) bool {
	for i := range a {
		if a[i] != b[i] && unicode.ToLower(a[i]) != unicode.ToLower(b[i]) {
			return false
		}
	}
	return true
}

func replaceReportHomeDirFold(s, homePrefix string) string {
	if s == "" || homePrefix == "" {
		return s
	}
	oldRunes := []rune(homePrefix)
	sRunes := []rune(s)
	if len(sRunes) < len(oldRunes) {
		return s
	}
	var b strings.Builder
	changed := false
	for i := 0; i < len(sRunes); {
		end := i + len(oldRunes)
		if end <= len(sRunes) && runesEqualFold(sRunes[i:end], oldRunes) {
			leftOK := i == 0 || (!unicode.IsLetter(sRunes[i-1]) && !unicode.IsDigit(sRunes[i-1]))
			rightOK := end == len(sRunes) || isReportPathDelimRune(sRunes[end])
			if leftOK && rightOK {
				if !changed {
					b.Grow(len(s))
					for j := 0; j < i; j++ {
						b.WriteRune(sRunes[j])
					}
					changed = true
				}
				b.WriteByte('~')
				i = end
				continue
			}
		}
		if changed {
			b.WriteRune(sRunes[i])
		}
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

func scrubReportHostUsernameSegments(s string) string {
	if !strings.ContainsAny(s, `/\`) {
		return s
	}
	var usernames []string
	for _, envName := range []string{"USER", "USERNAME", "LOGNAME"} {
		u := strings.TrimSpace(os.Getenv(envName))
		if len(u) < 2 {
			continue
		}
		dup := false
		for _, existing := range usernames {
			if strings.EqualFold(existing, u) {
				dup = true
				break
			}
		}
		if !dup {
			usernames = append(usernames, u)
		}
	}
	if len(usernames) == 0 {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	changed := false
	for i := 0; i < len(runes); {
		if isReportPathDelimRune(runes[i]) {
			if changed {
				b.WriteRune(runes[i])
			}
			i++
			continue
		}
		start := i
		for i < len(runes) && !isReportPathDelimRune(runes[i]) {
			i++
		}
		hasSep := (start > 0 && isReportPathSepRune(runes[start-1])) || (i < len(runes) && isReportPathSepRune(runes[i]))
		matched := false
		if hasSep {
			seg := string(runes[start:i])
			for _, u := range usernames {
				if strings.EqualFold(seg, u) {
					matched = true
					break
				}
			}
		}
		if matched {
			if !changed {
				b.Grow(len(s))
				for j := 0; j < start; j++ {
					b.WriteRune(runes[j])
				}
				changed = true
			}
			b.WriteString("<user>")
		} else if changed {
			for j := start; j < i; j++ {
				b.WriteRune(runes[j])
			}
		}
	}
	if !changed {
		return s
	}
	return b.String()
}

func scrubReportUserPaths(s, homeDir string) string {
	if s == "" {
		return ""
	}
	res := s
	for _, hd := range collectReportHomeDirs(homeDir) {
		res = replaceReportHomeDirFold(res, hd)
	}
	res = reportUnixUserPathRE.ReplaceAllString(res, "${1}~")
	res = reportUnixUserSegRE.ReplaceAllString(res, "/~")
	res = reportWinUserPathRE.ReplaceAllString(res, "~")
	res = reportTildeUserRE.ReplaceAllString(res, "${1}~/")
	res = scrubReportHostUsernameSegments(res)
	return res
}

// sanitizeReportTextField scrubs API keys, URL credentials, local usernames/home paths,
// ANSI escapes, control/bidi characters, and bounds length for JSON & Markdown export.
func sanitizeReportTextField(raw, homeDir string) string {
	clean := stripReportControlChars(raw)
	if clean == "" {
		return ""
	}
	clean = scrubReportExtraSecrets(clean)
	clean = scrubReportUserPaths(clean, homeDir)
	clean = scrubReportExtraSecrets(clean)
	clean = stripReportControlChars(clean)
	if utf8.RuneCountInString(clean) > reportMaxFieldLen {
		clean = truncateRunes(clean, reportMaxFieldLen)
	}
	return clean
}

// sanitizeReportFilePath guarantees file-read hotspot paths contain zero API keys,
// zero URL authorities, zero local usernames, and zero control/bidi characters.
func sanitizeReportFilePath(raw, homeDir string) string {
	clean := stripReportControlChars(raw)
	if clean == "" {
		return ""
	}
	clean = scrubReportUserPaths(clean, homeDir)
	san := sanitizeXRayFilePath(clean, homeDir)
	if san == "" {
		return ""
	}
	san = scrubReportUserPaths(san, homeDir)
	san = scrubReportExtraSecrets(san)
	san = stripReportControlChars(san)
	if utf8.RuneCountInString(san) > reportMaxFieldLen {
		san = truncateRunes(san, reportMaxFieldLen)
	}
	return san
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// escapeMarkdownTableCell neutralizes Markdown, GFM table, HTML, image/link, emphasis,
// and bare-URL autolink injection while keeping safe identifiers (e.g. mcp__playwright,
// claude-sonnet-4-5, ~/.../proxy.go) crisp and legible.
func escapeMarkdownTableCell(s string) string {
	if s == "" {
		return "-"
	}
	tildeCount := strings.Count(s, "~")
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i := 0; i < len(s); {
		c := s[i]
		if c == '_' {
			j := i
			for j < len(s) && s[j] == '_' {
				j++
			}
			// CommonMark §6.2 & Slack do not treat strictly intraword underscores as emphasis.
			intraword := i > 0 && j < len(s) && isASCIIAlphaNum(s[i-1]) && isASCIIAlphaNum(s[j])
			for k := i; k < j; k++ {
				if !intraword {
					b.WriteByte('\\')
				}
				b.WriteByte('_')
			}
			i = j
			continue
		}
		switch c {
		case '\\', '|', '`', '[', ']', '(', ')', '!', '*', '#':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '~':
			// Single leading "~/" path cannot pair as strikethrough or code fence; escape 2+ tildes or any non-leading tilde.
			if tildeCount > 1 || i != 0 || i+1 >= len(s) || s[i+1] != '/' {
				b.WriteByte('\\')
			}
			b.WriteByte('~')
		case ':':
			// Break GFM bare-URL autolinking (https://evil.com -> https\://evil.com).
			if i+2 < len(s) && s[i+1] == '/' && s[i+2] == '/' {
				b.WriteByte('\\')
			}
			b.WriteByte(':')
		case '.':
			// Break GFM extended www. autolinking (www.evil.com -> www\.evil.com).
			if i >= 3 && strings.EqualFold(s[i-3:i], "www") && (i == 3 || !isASCIIAlphaNum(s[i-4])) && i+1 < len(s) && isASCIIAlphaNum(s[i+1]) {
				b.WriteByte('\\')
			}
			b.WriteByte('.')
		case '@':
			// Break GFM bare email autolinking (user@host -> user\@host).
			b.WriteByte('\\')
			b.WriteByte('@')
		default:
			b.WriteByte(c)
		}
		i++
	}
	return b.String()
}

func formatReportMDText(raw, fallback, homeDir string) string {
	clean := sanitizeReportTextField(raw, homeDir)
	if clean == "" {
		clean = fallback
	}
	return escapeMarkdownTableCell(clean)
}

func formatReportMDPath(raw, homeDir string) string {
	clean := sanitizeReportFilePath(raw, homeDir)
	if clean == "" {
		return "-"
	}
	return escapeMarkdownTableCell(clean)
}

func formatReportUSD(v float64, signed bool) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0
	}
	v = telemetry.RoundUSD(v)
	if v == 0 {
		v = 0 // avoid -0.0000
	}
	if signed {
		if v < 0 {
			return fmt.Sprintf("-$%.4f", -v)
		}
		return fmt.Sprintf("+$%.4f", v)
	}
	if v < 0 {
		return fmt.Sprintf("-$%.4f", -v)
	}
	return fmt.Sprintf("$%.4f", v)
}

func safeReportPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return telemetry.RoundPct(v)
}

// sanitizeSavingsReportSummary enforces defense-in-depth scrubbing and non-nil slices
// on any SavingsReportSummary (including structs decoded from external JSON or tests).
func sanitizeSavingsReportSummary(rep SavingsReportSummary) SavingsReportSummary {
	homeDir, _ := os.UserHomeDir()
	out := rep
	if r, ok := normalizeReportRangeParam(out.Range); ok {
		out.Range = r
	} else {
		out.Range = sanitizeReportTextField(out.Range, homeDir)
		if out.Range == "" {
			out.Range = reportDefaultRange
		}
	}
	out.GeneratedAt = sanitizeReportTextField(out.GeneratedAt, homeDir)
	if out.GeneratedAt == "" {
		out.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	}
	out.Version = sanitizeReportTextField(out.Version, homeDir)
	if out.Version == "" {
		out.Version = "dev"
	}

	out.TopClients = make([]ReportClientRow, 0, min(len(rep.TopClients), reportMaxTopItems))
	for i, c := range rep.TopClients {
		if i >= reportMaxTopItems {
			break
		}
		c.Client = sanitizeReportTextField(c.Client, homeDir)
		if c.Client == "" {
			c.Client = "Unknown"
		}
		out.TopClients = append(out.TopClients, c)
	}

	out.TopModels = make([]ReportModelRow, 0, min(len(rep.TopModels), reportMaxTopItems))
	for i, m := range rep.TopModels {
		if i >= reportMaxTopItems {
			break
		}
		m.Model = sanitizeReportTextField(m.Model, homeDir)
		if m.Model == "" {
			m.Model = "unknown"
		}
		out.TopModels = append(out.TopModels, m)
	}

	out.TopProtocols = make([]ReportProtocolRow, 0, min(len(rep.TopProtocols), reportMaxTopItems))
	for i, p := range rep.TopProtocols {
		if i >= reportMaxTopItems {
			break
		}
		p.Protocol = sanitizeReportTextField(p.Protocol, homeDir)
		if p.Protocol == "" {
			p.Protocol = "unknown"
		}
		out.TopProtocols = append(out.TopProtocols, p)
	}

	out.TopZombieMCPs = make([]ReportZombieMCPRow, 0, min(len(rep.TopZombieMCPs), reportMaxTopItems))
	for i, z := range rep.TopZombieMCPs {
		if i >= reportMaxTopItems {
			break
		}
		z.Server = sanitizeReportTextField(z.Server, homeDir)
		if z.Server == "" {
			continue
		}
		out.TopZombieMCPs = append(out.TopZombieMCPs, z)
	}

	out.TopFileHotspots = make([]ReportFileHotspotRow, 0, min(len(rep.TopFileHotspots), reportMaxTopItems))
	for i, h := range rep.TopFileHotspots {
		if i >= reportMaxTopItems {
			break
		}
		h.Path = sanitizeReportFilePath(h.Path, homeDir)
		if h.Path == "" {
			continue
		}
		out.TopFileHotspots = append(out.TopFileHotspots, h)
	}
	return out
}

// RenderSavingsReportMarkdown renders a clean, executive-ready, privacy-redacted Markdown
// report safe for direct sharing in Slack, Notion, GitHub issues, and pull requests.
func RenderSavingsReportMarkdown(rep SavingsReportSummary) string {
	homeDir, _ := os.UserHomeDir()
	clean := sanitizeSavingsReportSummary(rep)

	rng := escapeMarkdownTableCell(clean.Range)
	genAt := escapeMarkdownTableCell(clean.GeneratedAt)
	ver := escapeMarkdownTableCell(clean.Version)

	var b strings.Builder
	b.Grow(2048)

	fmt.Fprintf(&b, "# Babel Savings Report (%s)\n\n", rng)
	fmt.Fprintf(&b, "> Generated: %s · Babel %s · Privacy-redacted (zero raw prompts, API keys, or local usernames)\n\n", genAt, ver)

	// 1. Executive KPI Summary
	b.WriteString("## Key Performance Indicators\n\n")
	b.WriteString("| Metric | Value |\n")
	b.WriteString("| --- | ---: |\n")
	fmt.Fprintf(&b, "| Metered Requests | %s |\n", formatXRayInt(clean.Summary.Requests))
	fmt.Fprintf(&b, "| Adopted Requests | %s (%.1f%%) |\n", formatXRayInt(clean.Summary.AdoptedRequests), safeReportPct(clean.Summary.AdoptionRatePct))
	fmt.Fprintf(&b, "| Original Prompt Tokens | %s |\n", formatXRayInt(clean.Summary.OriginalTokens))
	fmt.Fprintf(&b, "| Saved Prompt Tokens | %s (%.1f%%) |\n", formatXRayInt(clean.Summary.SavedTokens), safeReportPct(clean.Summary.SavingsRatePct))
	if clean.Summary.PricingConfigured {
		fmt.Fprintf(&b, "| Gross Saved (USD) | %s |\n", formatReportUSD(clean.Summary.GrossSavedUSD, false))
		fmt.Fprintf(&b, "| Operating Cost (USD) | %s |\n", formatReportUSD(clean.Summary.OperatingCostUSD, false))
		fmt.Fprintf(&b, "| Net Saved (USD) | %s |\n", formatReportUSD(clean.Summary.NetSavedUSD, true))
	} else {
		b.WriteString("| Gross Saved (USD) | Not configured |\n")
		b.WriteString("| Operating Cost (USD) | Not configured |\n")
		b.WriteString("| Net Saved (USD) | Not configured |\n")
	}
	b.WriteByte('\n')

	// 2. Top Models
	b.WriteString("## Top Models\n\n")
	if len(clean.TopModels) == 0 {
		b.WriteString("_No metered model traffic recorded in this window._\n\n")
	} else {
		b.WriteString("| Model | Requests | Adopted | Original Tokens | Saved Tokens | Savings Rate | Net Saved (USD) |\n")
		b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, m := range clean.TopModels {
			usdCell := "N/A"
			if clean.Summary.PricingConfigured || m.GrossSavedUSD != 0 || m.OperatingCostUSD != 0 || m.NetSavedUSD != 0 {
				usdCell = formatReportUSD(m.NetSavedUSD, true)
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %.1f%% | %s |\n",
				formatReportMDText(m.Model, "unknown", homeDir),
				formatXRayInt(m.Requests),
				formatXRayInt(m.AdoptedRequests),
				formatXRayInt(m.OriginalTokens),
				formatXRayInt(m.SavedTokens),
				safeReportPct(m.SavingsRatePct),
				usdCell,
			)
		}
		b.WriteByte('\n')
	}

	// 3. Top Clients
	b.WriteString("## Top Clients\n\n")
	if len(clean.TopClients) == 0 {
		b.WriteString("_No metered client traffic recorded in this window._\n\n")
	} else {
		b.WriteString("| Client | Requests | Adopted | Original Tokens | Saved Tokens | Savings Rate | Net Saved (USD) |\n")
		b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, c := range clean.TopClients {
			usdCell := "N/A"
			if clean.Summary.PricingConfigured || c.NetSavedUSD != 0 {
				usdCell = formatReportUSD(c.NetSavedUSD, true)
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %.1f%% | %s |\n",
				formatReportMDText(c.Client, "Unknown", homeDir),
				formatXRayInt(c.Requests),
				formatXRayInt(c.AdoptedRequests),
				formatXRayInt(c.OriginalTokens),
				formatXRayInt(c.SavedTokens),
				safeReportPct(c.SavingsRatePct),
				usdCell,
			)
		}
		b.WriteByte('\n')
	}

	// 4. Top Protocols
	b.WriteString("## Top Protocols\n\n")
	if len(clean.TopProtocols) == 0 {
		b.WriteString("_No protocol breakdown recorded in this window._\n\n")
	} else {
		b.WriteString("| Protocol | Requests | Adopted | Original Tokens | Saved Tokens | Savings Rate |\n")
		b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")
		for _, p := range clean.TopProtocols {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %.1f%% |\n",
				formatReportMDText(p.Protocol, "unknown", homeDir),
				formatXRayInt(p.Requests),
				formatXRayInt(p.AdoptedRequests),
				formatXRayInt(p.OriginalTokens),
				formatXRayInt(p.SavedTokens),
				safeReportPct(p.SavingsRatePct),
			)
		}
		b.WriteByte('\n')
	}

	// 5. Top Zombie MCP Savings Opportunities
	b.WriteString("## Top Zombie MCP Savings Opportunities\n\n")
	if len(clean.TopZombieMCPs) == 0 {
		b.WriteString("_No zombie MCP servers detected in this window._\n\n")
	} else {
		b.WriteString("| MCP Server | Unused Tools | Wasted Tokens |\n")
		b.WriteString("| --- | ---: | ---: |\n")
		var totalWasted int64
		for _, z := range clean.TopZombieMCPs {
			totalWasted += z.WastedTokens
			fmt.Fprintf(&b, "| %s | %d | %s |\n",
				formatReportMDText(z.Server, "unknown", homeDir),
				z.UnusedTools,
				formatXRayInt(z.WastedTokens),
			)
		}
		fmt.Fprintf(&b, "\n_Reclaim up to %s wasted schema tokens by blocking unused servers via `babel mcp-filter block <server>`._\n\n", formatXRayInt(totalWasted))
	}

	// 6. Top Repeated File-Read Hotspots
	b.WriteString("## Top Repeated File-Read Hotspots\n\n")
	if len(clean.TopFileHotspots) == 0 {
		b.WriteString("_No repeated file-read hotspots recorded in this window._\n\n")
	} else {
		b.WriteString("| Redacted Path | Reads | Total Tokens | Saved Tokens | Remaining Tokens |\n")
		b.WriteString("| --- | ---: | ---: | ---: | ---: |\n")
		for _, h := range clean.TopFileHotspots {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n",
				formatReportMDPath(h.Path, homeDir),
				formatXRayInt(h.ReadCount),
				formatXRayInt(h.TotalTokens),
				formatXRayInt(h.SavedTokens),
				formatXRayInt(h.RemainingTokens),
			)
		}
		b.WriteByte('\n')
	}

	// 7. Session Watermark Summary
	b.WriteString("## Session Watermark Summary\n\n")
	b.WriteString("| Metric | Value |\n")
	b.WriteString("| --- | ---: |\n")
	fmt.Fprintf(&b, "| Total Sessions | %d |\n", clean.Sessions.SessionsTotal)
	fmt.Fprintf(&b, "| Active Sessions | %d |\n", clean.Sessions.ActiveSessions)
	fmt.Fprintf(&b, "| Watermark Alerts | %d |\n\n", clean.Sessions.WatermarkAlerts)

	// 8. Guardrail Protection Status
	b.WriteString("## Guardrail Protection Status\n\n")
	b.WriteString("| Metric | Value |\n")
	b.WriteString("| --- | ---: |\n")
	fmt.Fprintf(&b, "| Guardrail Alerts | %s |\n", formatXRayInt(clean.Guardrails.AlertsTotal))
	fmt.Fprintf(&b, "| Hourly Spend (USD) | %s |\n", formatReportUSD(clean.Guardrails.HourlySpendUSD, false))
	fmt.Fprintf(&b, "| Daily Spend (USD) | %s |\n", formatReportUSD(clean.Guardrails.DailySpendUSD, false))
	tierStatus := "Disabled"
	if clean.Guardrails.TierRoutingEnabled {
		tierStatus = "Enabled"
	}
	fmt.Fprintf(&b, "| Fast-Tier Routing | %s |\n", tierStatus)

	return b.String()
}
