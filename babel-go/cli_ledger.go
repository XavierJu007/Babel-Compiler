package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

type cliLedgerPayload struct {
	Source            string                             `json:"source"` // "live_proxy" | "offline_ledger"
	Target            string                             `json:"target,omitempty"`
	LedgerPath        string                             `json:"ledger_path,omitempty"`
	Empty             bool                               `json:"empty,omitempty"`
	Range             string                             `json:"range"`
	Summary           telemetry.NetSavingsMetrics        `json:"summary"`
	ProxyActual       telemetry.ProxyActualMetrics       `json:"proxy_actual"`
	CompilerWorkbench telemetry.CompilerWorkbenchMetrics `json:"compiler_workbench"`
	DryRunPotential   telemetry.DryRunPotentialMetrics   `json:"dry_run_potential"`
	Breakdowns        telemetry.LedgerBreakdowns         `json:"breakdowns"`
	WhyNotCompressed  []telemetry.ReasonDistributionRow  `json:"why_not_compressed"`
	Coverage          telemetry.LedgerCoverage           `json:"coverage"`
	RecentEntries     []telemetry.LedgerEntry            `json:"recent_entries"`
}

type cliLedgerProtocolRow struct {
	Protocol        string
	Requests        int64
	AdoptedRequests int64
	OrigTokens      int64
	SavedTokens     int64
	SavingsRatePct  float64
}

func runCLILedger(args []string, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"range": true,
		"serve": true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel ledger", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	rangeFlag := fs.String("range", "24h", cliText("统计时间窗口：1h | 24h | 7d", "Time window: 1h | 24h | 7d"))
	serveFlag := fs.String("serve", "", cliText("本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Local loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)"))
	jsonOut := fs.Bool("json", false, cliText("输出与 /api/ledger 对齐的结构化 JSON", "Output structured JSON matching /api/ledger"))
	csvOut := fs.Bool("csv", false, cliText("输出带 UTF-8 BOM 与公式注入防护的 CSV", "Output UTF-8 BOM CSV with formula-injection protection"))

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("ledger", stdout, stderr)
			return 0
		}
		return 2
	}

	writeUsageErr := func(msg string) int {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"error": msg})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %s\n", msg)
		return 2
	}

	if fs.NArg() > 0 {
		return writeUsageErr(fmt.Sprintf(
			cliText("babel ledger 不接受多余位置参数: %v", "babel ledger does not accept positional arguments: %v"),
			fs.Args(),
		))
	}
	if *jsonOut && *csvOut {
		return writeUsageErr(cliText("--json 与 --csv 不能同时指定", "--json and --csv cannot be used together"))
	}

	rng := strings.ToLower(strings.TrimSpace(*rangeFlag))
	switch rng {
	case "1h", "24h", "7d":
	default:
		return writeUsageErr(fmt.Sprintf(
			cliText("无效的 --range 值 %q（仅支持 1h / 24h / 7d）", "invalid --range value %q (expected 1h, 24h, or 7d)"),
			*rangeFlag,
		))
	}

	rawAddr := firstNonEmpty(strings.TrimSpace(*serveFlag), strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), defaultWrapReuseAddr)
	host, port, addrErr := loopbackListenAddress(rawAddr)
	if addrErr != nil {
		if currentCLILocale() == localeEN {
			safeAddr := sanitizeDoctorProbeAddr(rawAddr)
			return writeUsageErr(fmt.Sprintf("invalid --serve loopback address %q (expected loopback host:port such as 127.0.0.1:8080 or [::1]:8080)", safeAddr))
		}
		safeErr := sanitizeMCPLoopbackAddrError(rawAddr, addrErr)
		return writeUsageErr(fmt.Sprintf("无效的 --serve 环回地址: %s", safeErr))
	}
	listenAddr := net.JoinHostPort(host, port)

	payload, fetchErr := loadCLILedgerSnapshot(listenAddr, rng)
	if fetchErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fetchErr.Error())
	}

	if *jsonOut {
		if err := writeCLIJSON(stdout, payload); err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		return 0
	}
	if *csvOut {
		csvData, err := renderCLILedgerCSV(payload)
		if err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		_, _ = io.WriteString(stdout, csvData)
		return 0
	}

	renderCLILedgerHuman(stdout, stderr, listenAddr, payload)
	return 0
}

func loadCLILedgerSnapshot(listenAddr, rng string) (cliLedgerPayload, error) {
	if verifiedAddr, _, alive := checkRunningBabelProxyWithToken(listenAddr); alive {
		rawDoc, statusCode, err := fetchVerifiedProxyLedgerRaw(verifiedAddr, rng, 200)
		if err != nil {
			if statusCode == http.StatusUnauthorized {
				return cliLedgerPayload{}, fmt.Errorf("%s", cliText(
					"运行中代理的 /api/ledger 返回 HTTP 401，请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试",
					"running proxy /api/ledger returned HTTP 401; export the matching BABEL_AUTH_TOKEN and retry",
				))
			}
			return cliLedgerPayload{}, fmt.Errorf("%s: %s", cliText("查询运行中代理账本失败", "failed to query live proxy ledger"), sanitizeMCPError(err))
		}
		var payload cliLedgerPayload
		if err := json.Unmarshal(rawDoc, &payload); err != nil {
			return cliLedgerPayload{}, fmt.Errorf("%s: %v", cliText("解析 /api/ledger 响应失败", "failed to decode /api/ledger response"), err)
		}
		normalizeCLILedgerPayloadSlices(&payload, rng)
		payload.Source = "live_proxy"
		payload.Target = fmt.Sprintf("http://%s/api/ledger?range=%s", verifiedAddr, rng)
		payload.Empty = isCLILedgerPayloadEmpty(payload)
		return payload, nil
	}

	// Offline read-only fallback against the persisted local cost ledger file.
	path := ledgerFilePath()
	store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	now := time.Now()
	if _, statErr := os.Lstat(path); statErr != nil {
		if !os.IsNotExist(statErr) {
			return cliLedgerPayload{}, fmt.Errorf("%s (%s): %v", cliText("读取本地账本文件失败", "failed to stat local ledger file"), path, statErr)
		}
	} else {
		if loadErr := store.Load(path); loadErr != nil {
			return cliLedgerPayload{}, fmt.Errorf("%s (%s): %v", cliText("加载本地账本文件失败", "failed to load local ledger file"), path, loadErr)
		}
	}

	rep, err := store.QueryReport(rng, now)
	if err != nil {
		return cliLedgerPayload{}, err
	}
	payload := cliLedgerPayload{
		Source:            "offline_ledger",
		LedgerPath:        path,
		Range:             rep.Range,
		Summary:           rep.NetSavings,
		ProxyActual:       rep.ProxyActual,
		CompilerWorkbench: rep.CompilerWorkbench,
		DryRunPotential:   rep.DryRunPotential,
		Breakdowns:        rep.Breakdowns,
		WhyNotCompressed:  rep.WhyNotCompressed,
		Coverage:          rep.Coverage,
		RecentEntries:     store.QueryRecent(200),
	}
	normalizeCLILedgerPayloadSlices(&payload, rng)
	payload.Empty = isCLILedgerPayloadEmpty(payload)
	return payload, nil
}

func fetchVerifiedProxyLedgerRaw(verifiedAddr, rng string, limit int) ([]byte, int, error) {
	u := fmt.Sprintf("http://%s/api/ledger?range=%s", verifiedAddr, rng)
	if limit > 0 {
		u += fmt.Sprintf("&limit=%d", limit)
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	if authTok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN")); authTok != "" {
		req.Header.Set("X-Babel-Auth-Token", authTok)
		req.Header.Set("Authorization", "Bearer "+authTok)
	}
	client := newLocalProbeHTTPClient(verifiedAddr, 5*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("/api/ledger returned HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200))
	}
	return bodyBytes, resp.StatusCode, nil
}

func normalizeCLILedgerPayloadSlices(p *cliLedgerPayload, fallbackRange string) {
	if p.Range == "" {
		p.Range = fallbackRange
	}
	if p.Summary.Currency == "" {
		p.Summary.Currency = "USD"
	}
	if p.Breakdowns.ByClient == nil {
		p.Breakdowns.ByClient = []telemetry.ClientBreakdownRow{}
	}
	if p.Breakdowns.ByUpstreamModel == nil {
		p.Breakdowns.ByUpstreamModel = []telemetry.ModelBreakdownRow{}
	}
	if p.Breakdowns.ByStrategy == nil {
		p.Breakdowns.ByStrategy = []telemetry.StrategyBreakdownRow{}
	}
	if p.WhyNotCompressed == nil {
		p.WhyNotCompressed = []telemetry.ReasonDistributionRow{}
	}
	if p.RecentEntries == nil {
		p.RecentEntries = []telemetry.LedgerEntry{}
	}
}

func isCLILedgerPayloadEmpty(p cliLedgerPayload) bool {
	return p.Coverage.TotalProxyRequests == 0 &&
		p.ProxyActual.Requests == 0 &&
		p.CompilerWorkbench.Events == 0 &&
		p.DryRunPotential.Requests == 0 &&
		len(p.RecentEntries) == 0
}

func aggregateCLILedgerProtocols(p cliLedgerPayload) []cliLedgerProtocolRow {
	acc := make(map[string]*cliLedgerProtocolRow)
	winStart := p.Coverage.EffectiveStart
	winEnd := p.Coverage.EffectiveEnd
	for _, entry := range p.RecentEntries {
		if entry.Mode != "" && entry.Mode != "live" {
			continue
		}
		if winStart > 0 && entry.UnixTS > 0 && entry.UnixTS < winStart {
			continue
		}
		if winEnd > 0 && entry.UnixTS > 0 && entry.UnixTS > winEnd {
			continue
		}
		proto := strings.TrimSpace(entry.Protocol)
		if proto == "" {
			proto = "unknown"
		}
		row := acc[proto]
		if row == nil {
			row = &cliLedgerProtocolRow{Protocol: proto}
			acc[proto] = row
		}
		row.Requests++
		if entry.UpstreamOK && !entry.Unmetered {
			row.OrigTokens += entry.OriginalTokens
			row.SavedTokens += entry.SavedTokens
			if entry.SavedTokens > 0 {
				row.AdoptedRequests++
			}
		}
	}
	out := make([]cliLedgerProtocolRow, 0, len(acc))
	for _, row := range acc {
		if row.OrigTokens > 0 {
			row.SavingsRatePct = telemetry.RoundPct(float64(row.SavedTokens) * 100.0 / float64(row.OrigTokens))
		}
		out = append(out, *row)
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
	return out
}

// neutralizeLedgerCSVFormula neutralizes Excel/Sheets/LibreOffice formula-injection payloads
// covering leading =, +, -, @, |, \t, \r, \n (including when preceded by whitespace).
func neutralizeLedgerCSVFormula(value string) string {
	if value == "" {
		return ""
	}
	switch value[0] {
	case '\t', '\r', '\n':
		return "'" + value
	}
	trimmed := strings.TrimLeftFunc(value, unicode.IsSpace)
	if trimmed != "" {
		switch trimmed[0] {
		case '=', '+', '-', '@', '|':
			return "'" + value
		}
	}
	return value
}

func sanitizeLedgerCSVCell(value string) string {
	if value == "" {
		return ""
	}
	redacted := redactSecrets(redactURLQuerySecret(value))
	return neutralizeLedgerCSVFormula(redacted)
}

func renderCLILedgerCSV(p cliLedgerPayload) (string, error) {
	var buf bytes.Buffer
	buf.WriteString(utf8BOM)
	cw := csv.NewWriter(&buf)

	writeRow := func(cells ...string) error {
		safe := make([]string, len(cells))
		for i, c := range cells {
			safe[i] = sanitizeLedgerCSVCell(c)
		}
		return cw.Write(safe)
	}

	if err := cw.Write([]string{
		"section",
		"key",
		"label",
		"requests",
		"adopted_requests",
		"orig_tokens",
		"saved_tokens",
		"rate_pct",
		"gross_saved_usd",
		"operating_cost_usd",
		"net_saved_usd",
		"detail",
	}); err != nil {
		return "", err
	}

	i64 := func(v int64) string { return strconv.FormatInt(v, 10) }
	pct := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	usd := func(v float64) string { return fmt.Sprintf("%.6f", v) }

	totalOpUSD := p.Summary.TotalOperatingCostUSD
	if totalOpUSD == 0 && (p.Summary.CompilerCostUSD > 0 || p.Summary.ValidatorCostUSD > 0) {
		totalOpUSD = p.Summary.CompilerCostUSD + p.Summary.ValidatorCostUSD
	}

	_ = writeRow(
		"summary",
		"net_savings",
		fmt.Sprintf("net_savings (%s)", p.Range),
		i64(p.ProxyActual.Requests),
		i64(p.ProxyActual.AdoptedRequests),
		i64(p.ProxyActual.TotalOrigTokens),
		i64(p.ProxyActual.SavedTokens),
		pct(p.Summary.NetCostReductionPct),
		usd(p.Summary.ProxyGrossSavedUSD),
		usd(totalOpUSD),
		usd(p.Summary.NetSavedUSD),
		fmt.Sprintf("source=%s;precision=%s;currency=%s;orig_cost_usd=%s;operating_cost_complete=%t;unknown_operating_cost_calls=%d",
			p.Source,
			firstNonEmpty(p.Summary.MeteringPrecision, "estimated"),
			firstNonEmpty(p.Summary.Currency, "USD"),
			usd(p.Summary.OriginalEstimatedCostUSD),
			p.Summary.OperatingCostComplete,
			p.Summary.UnknownOperatingCostCalls,
		),
	)
	_ = writeRow(
		"summary",
		"proxy_actual",
		"proxy_actual",
		i64(p.ProxyActual.Requests),
		i64(p.ProxyActual.AdoptedRequests),
		i64(p.ProxyActual.TotalOrigTokens),
		i64(p.ProxyActual.SavedTokens),
		pct(p.ProxyActual.FullTrafficSavingsRatePct),
		"",
		"",
		"",
		fmt.Sprintf("hit_only_pct=%s;passthrough_requests=%d",
			pct(p.ProxyActual.HitOnlyCompressionRatePct),
			p.ProxyActual.PassthroughRequests,
		),
	)
	_ = writeRow(
		"summary",
		"compiler_workbench",
		"compiler_workbench",
		i64(p.CompilerWorkbench.Events),
		"",
		i64(p.CompilerWorkbench.OrigTokens),
		i64(p.CompilerWorkbench.ReducedTokens),
		pct(p.CompilerWorkbench.AvgReductionPct),
		"",
		"",
		"",
		"independent_from_proxy_actual",
	)
	_ = writeRow(
		"summary",
		"dry_run_potential",
		"dry_run_potential",
		i64(p.DryRunPotential.Requests),
		i64(p.DryRunPotential.WouldAdoptRequests),
		i64(p.DryRunPotential.OrigTokens),
		i64(p.DryRunPotential.PotentialSavedTokens),
		pct(p.DryRunPotential.PotentialSavingsRatePct),
		"",
		usd(p.DryRunPotential.EstimatedCompilerCostUSD),
		"",
		"observation_only",
	)
	_ = writeRow(
		"summary",
		"upstream_cache_saved_usd",
		"upstream_cache_saved_usd",
		"",
		"",
		"",
		"",
		"",
		usd(p.Summary.UpstreamCacheSavedUSD),
		"",
		"",
		"not_attributed_to_babel_net_savings",
	)
	_ = writeRow(
		"coverage",
		"metering_coverage",
		"metering_coverage",
		i64(p.Coverage.TotalProxyRequests),
		i64(p.Coverage.MeteredRequests),
		"",
		"",
		pct(p.Coverage.MeteringCoveragePct),
		"",
		"",
		"",
		fmt.Sprintf("unmetered=%d;complete=%t;legacy_v1=%t;dropped=%d",
			p.Coverage.UnmeteredRequests,
			p.Coverage.Complete,
			p.Coverage.ContainsLegacyV1Data,
			p.Coverage.DroppedEntries,
		),
	)

	for _, row := range p.WhyNotCompressed {
		_ = writeRow(
			"why_not_compressed",
			string(row.Code),
			localizedLedgerReasonLabel(row.Code, row.Label),
			i64(row.Count),
			"",
			i64(row.OrigTokens),
			"0",
			pct(row.SharePct),
			"",
			"",
			"",
			"",
		)
	}
	for _, row := range p.Breakdowns.ByClient {
		_ = writeRow(
			"by_client",
			row.Key,
			"client",
			i64(row.Requests),
			i64(row.AdoptedRequests),
			i64(row.OrigTokens),
			i64(row.SavedTokens),
			pct(row.SavingsRatePct),
			"",
			"",
			usd(row.NetSavedUSD),
			"",
		)
	}
	for _, row := range p.Breakdowns.ByUpstreamModel {
		opCost := row.CompilerCostUSD + row.ValidatorCostUSD
		_ = writeRow(
			"by_upstream_model",
			row.Key,
			"upstream_model",
			i64(row.Requests),
			i64(row.AdoptedRequests),
			i64(row.OrigTokens),
			i64(row.SavedTokens),
			pct(row.SavingsRatePct),
			usd(row.GrossSavedUSD),
			usd(opCost),
			usd(row.NetSavedUSD),
			"",
		)
	}
	for _, row := range aggregateCLILedgerProtocols(p) {
		_ = writeRow(
			"by_protocol",
			row.Protocol,
			"protocol",
			i64(row.Requests),
			i64(row.AdoptedRequests),
			i64(row.OrigTokens),
			i64(row.SavedTokens),
			pct(row.SavingsRatePct),
			"",
			"",
			"",
			"",
		)
	}
	for _, row := range p.Breakdowns.ByStrategy {
		_ = writeRow(
			"by_strategy",
			row.Key,
			"strategy",
			i64(row.Requests),
			"",
			i64(row.OrigTokens),
			i64(row.SavedTokens),
			pct(row.SavingsRatePct),
			"",
			"",
			"",
			"",
		)
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func localizedLedgerReasonLabel(code telemetry.ReasonCode, rawLabel string) string {
	if currentCLILocale() != localeEN {
		if strings.TrimSpace(rawLabel) != "" {
			return rawLabel
		}
		label, _ := telemetry.ReasonMeta(code)
		return label
	}
	switch code {
	case telemetry.ReasonAdoptedLocal:
		return "local_compaction"
	case telemetry.ReasonAdoptedCache:
		return "cache_hit"
	case telemetry.ReasonAdoptedLLM:
		return "llm_compile"
	case telemetry.ReasonAdoptedDistill:
		return "tool_distill"
	case telemetry.ReasonDryRun:
		return "dry_run"
	case telemetry.ReasonTooShort:
		return "too_short"
	case telemetry.ReasonFirstSeenWarmup:
		return "first_seen_warmup"
	case telemetry.ReasonUpstreamCachePrefixGuard:
		return "cache_prefix_guard"
	case telemetry.ReasonCandidateLongerOrLowGain:
		return "candidate_longer_or_low_gain"
	case telemetry.ReasonValidationFailedFallback:
		return "validation_failed_fallback"
	case telemetry.ReasonBudgetTimeout:
		return "budget_timeout"
	case telemetry.ReasonCompilerUnconfigured:
		return "compiler_unconfigured"
	case telemetry.ReasonCircuitOpen:
		return "circuit_open"
	case telemetry.ReasonRateLimited:
		return "rate_limited"
	case telemetry.ReasonCompilerError:
		return "compiler_error"
	case telemetry.ReasonWarmupCooldown:
		return "warmup_cooldown"
	case telemetry.ReasonWarmupQueueFull:
		return "warmup_queue_full"
	case telemetry.ReasonAuditFormatError:
		return "audit_format_error"
	case telemetry.ReasonNonProseSkipped:
		return "non_prose_skipped"
	case telemetry.ReasonOversize:
		return "oversize"
	case telemetry.ReasonUpstreamError:
		return "upstream_error"
	case telemetry.ReasonPassthroughPolicy:
		return "passthrough_policy"
	default:
		if strings.TrimSpace(string(code)) != "" {
			return string(code)
		}
		return "passthrough"
	}
}

func renderCLILedgerHuman(stdout, stderr io.Writer, listenAddr string, p cliLedgerPayload) {
	ui := newCLIUI(stdout, stderr)
	sourceDesc := cliText("运行中代理", "live_proxy") + " (" + firstNonEmpty(p.Target, "http://"+listenAddr) + ")"
	if p.Source == "offline_ledger" {
		sourceDesc = cliText("离线账本快照", "offline_ledger") + " (" + p.LedgerPath + ")"
	}
	ui.Intro(fmt.Sprintf("%s [%s]", cliText("Babel 成本与节省账本", "Babel Cost Ledger"), p.Range))
	ui.Info(fmt.Sprintf("%s: %s", cliText("数据来源", "Source"), sourceDesc))

	if p.Empty {
		if p.Source == "offline_ledger" {
			ui.StepWarn(fmt.Sprintf(
				cliText(
					"未在 %s 检测到运行中的 Babel 代理，且 %s 窗口内暂无持久化账本记录。",
					"No verified Babel proxy is running at %s, and no ledger records exist in the %s window.",
				),
				listenAddr, p.Range,
			))
			ui.Info(cliText(
				"提示: 运行 `babel serve` 或 `babel wrap -- claude` 发送请求后即可查看实时节省与 ROI。",
				"Tip: Start `babel serve` or `babel wrap -- claude` and send traffic to record live savings and ROI.",
			))
			return
		}
		ui.Info(fmt.Sprintf(
			cliText("%s 窗口内暂无已记录请求。", "No recorded requests in the %s window yet."),
			p.Range,
		))
		return
	}

	// Coverage & Metered requests
	covLine := fmt.Sprintf(
		cliText("已计量请求: %d / %d (覆盖率 %.1f%%", "Metered requests: %d / %d (coverage %.1f%%"),
		p.Coverage.MeteredRequests, p.Coverage.TotalProxyRequests, p.Coverage.MeteringCoveragePct,
	)
	if p.Coverage.UnmeteredRequests > 0 {
		covLine += fmt.Sprintf(cliText(", 未计量 %d", ", unmetered %d"), p.Coverage.UnmeteredRequests)
	}
	covLine += ")"
	ui.Info(covLine)
	if p.Coverage.ContainsLegacyV1Data {
		ui.StepWarn(cliText(
			"包含旧版 savings-v1 / ledger-v1 历史数据，部分细粒度归因可能不完整。",
			"Includes legacy v1 ledger data; some granular attribution fields may be incomplete.",
		))
	}

	// Actual proxy savings
	ui.Info(fmt.Sprintf(
		cliText(
			"实际代理节省: -%d / %d tok (全流量 %.2f%% | 命中 %d/%d 次, 命中压缩 %.2f%% | 透传 %d 次)",
			"Actual proxy savings: -%d / %d tok (full-traffic %.2f%% | adopted %d/%d, hit-only %.2f%% | passthrough %d)",
		),
		p.ProxyActual.SavedTokens,
		p.ProxyActual.TotalOrigTokens,
		p.ProxyActual.FullTrafficSavingsRatePct,
		p.ProxyActual.AdoptedRequests,
		p.ProxyActual.Requests,
		p.ProxyActual.HitOnlyCompressionRatePct,
		p.ProxyActual.PassthroughRequests,
	))

	if p.DryRunPotential.Requests > 0 {
		ui.Info(fmt.Sprintf(
			cliText(
				"Dry-Run 潜在节省: -%d / %d tok (%.2f%%, 观察请求 %d 次)",
				"Dry-Run potential: -%d / %d tok (%.2f%% across %d observed requests)",
			),
			p.DryRunPotential.PotentialSavedTokens,
			p.DryRunPotential.OrigTokens,
			p.DryRunPotential.PotentialSavingsRatePct,
			p.DryRunPotential.Requests,
		))
	}
	if p.CompilerWorkbench.Events > 0 {
		ui.Info(fmt.Sprintf(
			cliText(
				"编译台文本缩减: -%d / %d tok (%.2f%%, %d 次，独立于代理账本)",
				"Compiler workbench reduction: -%d / %d tok (%.2f%%, %d runs, separate from proxy)",
			),
			p.CompilerWorkbench.ReducedTokens,
			p.CompilerWorkbench.OrigTokens,
			p.CompilerWorkbench.AvgReductionPct,
			p.CompilerWorkbench.Events,
		))
	}

	// Net USD ROI
	if p.Summary.PricingConfigured {
		totalOp := p.Summary.TotalOperatingCostUSD
		if totalOp == 0 && (p.Summary.CompilerCostUSD > 0 || p.Summary.ValidatorCostUSD > 0) {
			totalOp = p.Summary.CompilerCostUSD + p.Summary.ValidatorCostUSD
		}
		ui.Info(fmt.Sprintf(
			cliText(
				"净美元 ROI: $%+.6f (%.2f%%) | 毛节省 $%.6f | 编译+校验支出 $%.6f (编译 $%.6f + 校验 $%.6f)",
				"Net USD ROI: $%+.6f (%.2f%%) | gross saved $%.6f | operating cost $%.6f (compiler $%.6f + validator $%.6f)",
			),
			p.Summary.NetSavedUSD,
			p.Summary.NetCostReductionPct,
			p.Summary.ProxyGrossSavedUSD,
			totalOp,
			p.Summary.CompilerCostUSD,
			p.Summary.ValidatorCostUSD,
		))
		if p.Summary.UpstreamCacheSavedUSD > 0 {
			ui.Info(fmt.Sprintf(
				cliText(
					"上游缓存折省 (参考项，未计入 Babel 净省): $%.6f",
					"Upstream cache savings (reference only, excluded from Babel net ROI): $%.6f",
				),
				p.Summary.UpstreamCacheSavedUSD,
			))
		}
		if p.Summary.UnknownOperatingCostCalls > 0 || (!p.Summary.OperatingCostComplete && p.Summary.PricingBasis == telemetry.PricingBasisPartialUnknown) {
			ui.StepWarn(fmt.Sprintf(
				cliText(
					"注意: 有 %d 次编译/校验模型调用缺少单价，上述净美元 ROI 为上限估计值（请通过 `babel config set --compiler-input-price ...` 补齐单价）。",
					"Notice: %d compiler/validator calls lacked USD pricing; Net USD ROI above is an upper bound (configure pricing via `babel config set --compiler-input-price ...`).",
				),
				p.Summary.UnknownOperatingCostCalls,
			))
		}
	} else {
		ui.Info(cliText(
			"净美元 ROI: 未配置模型单价（仍精确统计 Token 节省；可通过 `babel config set --consumer-input-price ...` 启用 USD ROI）",
			"Net USD ROI: pricing not configured (token savings still tracked; set rates via `babel config set --consumer-input-price ...`)",
		))
	}

	const maxTopRows = 5
	// Top Clients
	if len(p.Breakdowns.ByClient) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("主要客户端 (Top Clients):", "Top Clients:")))
		limit := min(maxTopRows, len(p.Breakdowns.ByClient))
		for _, row := range p.Breakdowns.ByClient[:limit] {
			fmt.Fprintf(stdout, "  %-22s  reqs=%-4d adopted=%-4d saved=-%-8d (%5.1f%%)  net=$%+.6f\n",
				truncateRunes(redactSecrets(row.Key), 22), row.Requests, row.AdoptedRequests, row.SavedTokens, row.SavingsRatePct, row.NetSavedUSD)
		}
	}
	// Top Models
	if len(p.Breakdowns.ByUpstreamModel) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("主要上游模型 (Top Models):", "Top Models:")))
		limit := min(maxTopRows, len(p.Breakdowns.ByUpstreamModel))
		for _, row := range p.Breakdowns.ByUpstreamModel[:limit] {
			fmt.Fprintf(stdout, "  %-28s  reqs=%-4d saved=-%-8d (%5.1f%%)  net=$%+.6f\n",
				truncateRunes(redactSecrets(row.Key), 28), row.Requests, row.SavedTokens, row.SavingsRatePct, row.NetSavedUSD)
		}
	}
	// Top Protocols
	if protos := aggregateCLILedgerProtocols(p); len(protos) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("协议分布 (Top Protocols):", "Top Protocols:")))
		limit := min(maxTopRows, len(protos))
		for _, row := range protos[:limit] {
			fmt.Fprintf(stdout, "  %-16s  reqs=%-4d adopted=%-4d saved=-%-8d (%5.1f%%)\n",
				truncateRunes(redactSecrets(row.Protocol), 16), row.Requests, row.AdoptedRequests, row.SavedTokens, row.SavingsRatePct)
		}
	}
	// Top Why Not Compressed
	if len(p.WhyNotCompressed) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("未压缩原因分布 (Why Not Compressed):", "Top Why-Not-Compressed Reasons:")))
		limit := min(maxTopRows, len(p.WhyNotCompressed))
		for _, row := range p.WhyNotCompressed[:limit] {
			lbl := localizedLedgerReasonLabel(row.Code, row.Label)
			fmt.Fprintf(stdout, "  %-28s  %-18s  count=%-4d (%5.1f%%)  orig=%d tok\n",
				truncateRunes(string(row.Code), 28),
				truncateRunes(redactSecrets(lbl), 18),
				row.Count,
				row.SharePct,
				row.OrigTokens,
			)
		}
	}
}
