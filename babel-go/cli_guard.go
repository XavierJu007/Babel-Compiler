package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// runCLIGuard implements `babel guard <status|set|reset>` with injectable stdout/stderr
// streams for main.go and unit tests.
func runCLIGuard(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runCLIGuardStatus(nil, stdout, stderr)
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printGuardUsage(stdout)
		return 0
	case "status", "show", "ls":
		return runCLIGuardStatus(args[1:], stdout, stderr)
	case "set", "config":
		return runCLIGuardSet(args[1:], stdout, stderr)
	case "reset":
		return runCLIGuardReset(args[1:], stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runCLIGuardStatus(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "[Error] %s: %q (%s: status | set | reset)\n",
			cliText("未知 guard 子命令", "unknown guard subcommand"),
			args[0],
			cliText("可用动作", "available"),
		)
		return 2
	}
}

func printGuardUsage(w io.Writer) {
	fmt.Fprintln(w, cliText(
		`用法: babel guard <status|set|reset> [选项]

管理防失控护栏（死循环检测、小时/日美元预算）与显式开启的复杂度快模型分流。

子命令:
  status [--serve host:port] [--json]
      查看当前护栏配置、近 1 小时 / 24 小时花费与告警记录（在线优先查询 /api/guardrails，离线自动读取本地持久化配置与账本）。

  set [选项] [--serve host:port] [--json]
      更新护栏或快模型分流策略并原子持久化至 ~/.babel_runtime/guardrails.json（若代理在线则即时热生效）：
        --loop-detection on|off      启用或关闭死循环检测（默认 on）
        --loop-threshold N           触发死循环告警的连续重复次数（2..20，默认 4）
        --loop-window N              死循环检测时间窗口秒数（30..3600，默认 300）
        --loop-hard-stop             触发死循环时返回 HTTP 429 硬熔断（默认 false；可用 --loop-hard-stop=false 关闭）
        --hourly-budget USD          近 1 小时花费上限（0 = 不限）
        --daily-budget USD           近 24 小时花费上限（0 = 不限）
        --budget-hard-stop           超预算时返回 HTTP 429 硬熔断（默认 false；可用 --budget-hard-stop=false 关闭）
        --tier-routing on|off        严格显式开启或关闭复杂度自动降级小模型（默认 off）
        --fast-model MODEL           低复杂度短轮次目标快模型（如 claude-haiku-4-5 / gpt-4o-mini / deepseek-chat）
        --fast-upstream-url URL      可选快模型专用上游地址（经出站 SSRF 校验；传 "" 清空）
        --max-prompt-tokens N        允许分流至快模型的最大请求 Token 数（100..16000，默认 1200）
        --skip-if-tools-used         检测到工具调用历史或强制 tool_choice 时跳过分流（默认 true；可用 --skip-if-tools-used=false 关闭）

  reset [--alerts-only] [--serve host:port] [--json]
      默认清空告警并将护栏与快模型分流重置为安全默认值；加 --alerts-only 仅清空告警与循环计数。`,
		`Usage: babel guard <status|set|reset> [options]

Manage runaway-loop detection, hourly/daily USD budget guardrails, and opt-in complexity-aware fast-tier model routing.

Subcommands:
  status [--serve host:port] [--json]
      Show current guardrail config, 1h/24h actual spend, and recent alerts (queries live /api/guardrails with offline fallback).

  set [options] [--serve host:port] [--json]
      Update guardrail or fast-tier routing settings (live-updated on running proxy & persisted atomically to ~/.babel_runtime/guardrails.json):
        --loop-detection on|off      Enable or disable runaway-loop detection (default on)
        --loop-threshold N           Repeated identical failure threshold (2..20, default 4)
        --loop-window N              Loop detection window in seconds (30..3600, default 300)
        --loop-hard-stop             Return HTTP 429 on loop detection (default false; use --loop-hard-stop=false to disable)
        --hourly-budget USD          Hourly USD spend budget limit (0 = unlimited)
        --daily-budget USD           Daily (24h) USD spend budget limit (0 = unlimited)
        --budget-hard-stop           Return HTTP 429 when budget exceeded (default false; use --budget-hard-stop=false to disable)
        --tier-routing on|off        Strictly opt-in fast-tier routing toggle (default off)
        --fast-model MODEL           Target fast model (e.g. claude-haiku-4-5, gpt-4o-mini, deepseek-chat)
        --fast-upstream-url URL      Optional dedicated upstream URL for fast tier (validated via SSRF checks; "" to clear)
        --max-prompt-tokens N        Max prompt tokens eligible for fast tier (100..16000, default 1200)
        --skip-if-tools-used         Skip fast tier when tool calls/results or forced tool_choice exist (default true)

  reset [--alerts-only] [--serve host:port] [--json]
      Reset guardrails & tier routing to safe defaults and clear alerts (or pass --alerts-only to clear alerts only).`,
	))
}

func resolveCLIGuardLoopbackAddr(serveFlag string) (string, error) {
	rawAddr := firstNonEmpty(strings.TrimSpace(serveFlag), strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), defaultWrapReuseAddr)
	host, port, err := loopbackListenAddress(rawAddr)
	if err != nil {
		if currentCLILocale() == localeEN {
			safeAddr := sanitizeDoctorProbeAddr(rawAddr)
			return "", fmt.Errorf("invalid --serve loopback address %q (expected loopback host:port such as 127.0.0.1:8080 or [::1]:8080)", safeAddr)
		}
		safeErr := sanitizeMCPLoopbackAddrError(rawAddr, err)
		return "", fmt.Errorf("无效的 --serve 环回地址: %s", safeErr)
	}
	return net.JoinHostPort(host, port), nil
}

func runCLIGuardStatus(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"serve": true,
	})
	fs := flag.NewFlagSet("babel guard status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	serveFlag := fs.String("serve", "", "local loopback proxy address")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printGuardUsage(stdout)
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
			cliText("babel guard status 不接受多余位置参数: %v", "babel guard status accepts no positional arguments: %v"),
			fs.Args(),
		))
	}
	listenAddr, addrErr := resolveCLIGuardLoopbackAddr(*serveFlag)
	if addrErr != nil {
		return writeUsageErr(addrErr.Error())
	}

	status, source, err := loadCLIGuardStatus(listenAddr)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}
	if *jsonOut {
		if err := writeCLIJSON(stdout, status); err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		return 0
	}
	renderCLIGuardStatusHuman(stdout, stderr, source, status)
	return 0
}

func runCLIGuardSet(args []string, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"loop-detection":    true,
		"loop-threshold":    true,
		"loop-window":       true,
		"hourly-budget":     true,
		"daily-budget":      true,
		"tier-routing":      true,
		"fast-model":        true,
		"fast-upstream-url": true,
		"max-prompt-tokens": true,
		"serve":             true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)
	fs := flag.NewFlagSet("babel guard set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	loopDetectFlag := fs.String("loop-detection", "", "on | off")
	loopThresholdFlag := fs.Int("loop-threshold", 0, "loop repeat threshold (2..20)")
	loopWindowFlag := fs.Int("loop-window", 0, "loop window seconds (30..3600)")
	loopHardStopFlag := fs.Bool("loop-hard-stop", false, "return HTTP 429 on runaway loop")
	hourlyBudgetFlag := fs.Float64("hourly-budget", 0, "hourly USD budget (0 = unlimited)")
	dailyBudgetFlag := fs.Float64("daily-budget", 0, "daily USD budget (0 = unlimited)")
	budgetHardStopFlag := fs.Bool("budget-hard-stop", false, "return HTTP 429 on budget breach")
	tierRoutingFlag := fs.String("tier-routing", "", "on | off")
	fastModelFlag := fs.String("fast-model", "", "fast-tier target model")
	fastUpstreamFlag := fs.String("fast-upstream-url", "", "optional fast-tier upstream URL")
	maxPromptTokensFlag := fs.Int("max-prompt-tokens", 0, "max prompt tokens for fast tier (100..16000)")
	skipToolsFlag := fs.Bool("skip-if-tools-used", true, "skip fast tier when tools are active")
	serveFlag := fs.String("serve", "", "local loopback proxy address")
	jsonOut := fs.Bool("json", false, "output JSON")

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printGuardUsage(stdout)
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
			cliText("babel guard set 不接受位置参数: %v", "babel guard set accepts no positional arguments: %v"),
			fs.Args(),
		))
	}

	visited := make(map[string]bool, 12)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	var gPatch *guardrailConfigPatch
	var tPatch *tierRoutingConfigPatch
	ensureGPatch := func() *guardrailConfigPatch {
		if gPatch == nil {
			gPatch = &guardrailConfigPatch{}
		}
		return gPatch
	}
	ensureTPatch := func() *tierRoutingConfigPatch {
		if tPatch == nil {
			tPatch = &tierRoutingConfigPatch{}
		}
		return tPatch
	}

	if visited["loop-detection"] {
		v, err := parseGuardBoolToggle(*loopDetectFlag)
		if err != nil {
			return writeUsageErr("--loop-detection: " + err.Error())
		}
		ensureGPatch().LoopDetectionEnabled = &v
	}
	if visited["loop-threshold"] {
		v := *loopThresholdFlag
		if v < minLoopThreshold || v > maxLoopThreshold {
			return writeUsageErr(fmt.Sprintf(cliText("--loop-threshold 须介于 %d 与 %d 之间", "--loop-threshold must be between %d and %d"), minLoopThreshold, maxLoopThreshold))
		}
		ensureGPatch().LoopThreshold = &v
	}
	if visited["loop-window"] {
		v := *loopWindowFlag
		if v < minLoopWindowSeconds || v > maxLoopWindowSeconds {
			return writeUsageErr(fmt.Sprintf(cliText("--loop-window 须介于 %d 与 %d 之间", "--loop-window must be between %d and %d"), minLoopWindowSeconds, maxLoopWindowSeconds))
		}
		ensureGPatch().LoopWindowSeconds = &v
	}
	if visited["loop-hard-stop"] {
		v := *loopHardStopFlag
		ensureGPatch().LoopHardStop = &v
	}
	if visited["hourly-budget"] {
		v := *hourlyBudgetFlag
		ensureGPatch().HourlyBudgetUSD = &v
	}
	if visited["daily-budget"] {
		v := *dailyBudgetFlag
		ensureGPatch().DailyBudgetUSD = &v
	}
	if visited["budget-hard-stop"] {
		v := *budgetHardStopFlag
		ensureGPatch().BudgetHardStop = &v
	}
	if visited["tier-routing"] {
		v, err := parseGuardBoolToggle(*tierRoutingFlag)
		if err != nil {
			return writeUsageErr("--tier-routing: " + err.Error())
		}
		ensureTPatch().Enabled = &v
	}
	if visited["fast-model"] {
		v := strings.TrimSpace(*fastModelFlag)
		ensureTPatch().FastModel = &v
	}
	if visited["fast-upstream-url"] {
		v := strings.TrimSpace(*fastUpstreamFlag)
		ensureTPatch().FastUpstreamURL = &v
	}
	if visited["max-prompt-tokens"] {
		v := *maxPromptTokensFlag
		if v < minTierMaxPromptTokens || v > maxTierMaxPromptTokens {
			return writeUsageErr(fmt.Sprintf(cliText("--max-prompt-tokens 须介于 %d 与 %d 之间", "--max-prompt-tokens must be between %d and %d"), minTierMaxPromptTokens, maxTierMaxPromptTokens))
		}
		ensureTPatch().MaxPromptTokens = &v
	}
	if visited["skip-if-tools-used"] {
		v := *skipToolsFlag
		ensureTPatch().SkipIfToolsUsed = &v
	}

	if gPatch == nil && tPatch == nil {
		return writeUsageErr(cliText(
			"请至少指定一个配置项（例如 --loop-threshold 4、--hourly-budget 5 或 --tier-routing on --fast-model gpt-4o-mini）",
			"specify at least one setting (e.g. --loop-threshold 4, --hourly-budget 5, or --tier-routing on --fast-model gpt-4o-mini)",
		))
	}

	// Pre-validate patch values against defaults so invalid inputs exit 2 before touching server/disk.
	if _, err := applyGuardrailConfigPatch(defaultGuardrailConfig(), gPatch); err != nil {
		return writeUsageErr(err.Error())
	}
	if _, err := applyTierRoutingConfigPatch(defaultTierRoutingConfig(), tPatch); err != nil {
		return writeUsageErr(err.Error())
	}

	listenAddr, addrErr := resolveCLIGuardLoopbackAddr(*serveFlag)
	if addrErr != nil {
		return writeUsageErr(addrErr.Error())
	}

	status, source, err := applyCLIGuardMutation(listenAddr, guardrailsAPIUpdateRequest{
		Guardrails:  gPatch,
		TierRouting: tPatch,
	})
	if err != nil {
		var valErr guardrailValidationError
		if errors.As(err, &valErr) {
			return writeUsageErr(err.Error())
		}
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}
	if *jsonOut {
		if err := writeCLIJSON(stdout, status); err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	ui.StepDone(fmt.Sprintf(
		cliText("已保存护栏与快模型分流配置（%s）", "Guardrails & tier-routing configuration saved (%s)"),
		source,
	))
	renderCLIGuardStatusHuman(stdout, stderr, source, status)
	if status.TierRouting.Enabled && strings.TrimSpace(status.TierRouting.FastModel) == "" {
		ui.StepWarn(cliText(
			"已开启 tier_routing，但尚未设置 --fast-model；在指定快模型前分流将保持空操作。",
			"tier_routing is enabled, but --fast-model is empty; routing stays a no-op until a fast model is configured.",
		))
	}
	return 0
}

func runCLIGuardReset(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"serve": true,
	})
	fs := flag.NewFlagSet("babel guard reset", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	alertsOnly := fs.Bool("alerts-only", false, "only clear alerts and loop counters without resetting config")
	serveFlag := fs.String("serve", "", "local loopback proxy address")
	jsonOut := fs.Bool("json", false, "output JSON")

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printGuardUsage(stdout)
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
			cliText("babel guard reset 不接受多余位置参数: %v", "babel guard reset accepts no positional arguments: %v"),
			fs.Args(),
		))
	}
	listenAddr, addrErr := resolveCLIGuardLoopbackAddr(*serveFlag)
	if addrErr != nil {
		return writeUsageErr(addrErr.Error())
	}

	action := "reset_all"
	if *alertsOnly {
		action = "reset_alerts"
	}
	status, source, err := applyCLIGuardMutation(listenAddr, guardrailsAPIUpdateRequest{Action: action})
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}
	if *jsonOut {
		if err := writeCLIJSON(stdout, status); err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	if *alertsOnly {
		ui.StepDone(fmt.Sprintf(cliText("已清空护栏告警与循环计数（%s）", "Cleared guardrail alerts & loop counters (%s)"), source))
	} else {
		ui.StepDone(fmt.Sprintf(cliText("已重置护栏、快模型分流配置及告警记录（%s）", "Reset guardrails, tier-routing config, and alerts (%s)"), source))
	}
	renderCLIGuardStatusHuman(stdout, stderr, source, status)
	return 0
}

// ==================== Live Proxy + Offline Persistence Bridge ====================

func loadCLIGuardStatus(listenAddr string) (GuardrailStatusResponse, string, error) {
	if verifiedAddr, _, alive := checkRunningBabelProxyWithToken(listenAddr); alive {
		rawDoc, statusCode, err := fetchVerifiedProxyGuardrailsRaw(verifiedAddr)
		if err == nil {
			var status GuardrailStatusResponse
			if decErr := json.Unmarshal(rawDoc, &status); decErr != nil {
				return GuardrailStatusResponse{}, "", fmt.Errorf("%s: %v", cliText("解析 /api/guardrails 响应失败", "failed to decode /api/guardrails response"), decErr)
			}
			if status.RecentAlerts == nil {
				status.RecentAlerts = []GuardrailAlert{}
			}
			return status, "live:" + verifiedAddr, nil
		}
		if statusCode == http.StatusUnauthorized {
			return GuardrailStatusResponse{}, "", fmt.Errorf("%s", cliText(
				"运行中代理的 /api/guardrails 返回 HTTP 401，请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试",
				"running proxy /api/guardrails returned HTTP 401; export the matching BABEL_AUTH_TOKEN and retry",
			))
		}
		if statusCode != http.StatusNotFound {
			return GuardrailStatusResponse{}, "", fmt.Errorf("%s: %s", cliText("查询运行中代理护栏状态失败", "failed to query live proxy guardrails"), sanitizeMCPError(err))
		}
		// 404 from older server -> gracefully fall through to offline files.
	}

	return loadOfflineGuardrailStatus()
}

func applyCLIGuardMutation(listenAddr string, req guardrailsAPIUpdateRequest) (GuardrailStatusResponse, string, error) {
	if verifiedAddr, _, alive := checkRunningBabelProxyWithToken(listenAddr); alive {
		rawDoc, statusCode, err := postVerifiedProxyGuardrailsRaw(verifiedAddr, req)
		if err == nil {
			var status GuardrailStatusResponse
			if decErr := json.Unmarshal(rawDoc, &status); decErr != nil {
				return GuardrailStatusResponse{}, "", fmt.Errorf("%s: %v", cliText("解析 /api/guardrails 响应失败", "failed to decode /api/guardrails response"), decErr)
			}
			if status.RecentAlerts == nil {
				status.RecentAlerts = []GuardrailAlert{}
			}
			return status, "live:" + verifiedAddr, nil
		}
		if statusCode == http.StatusUnauthorized {
			return GuardrailStatusResponse{}, "", fmt.Errorf("%s", cliText(
				"运行中代理的 /api/guardrails 返回 HTTP 401，请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试",
				"running proxy /api/guardrails returned HTTP 401; export the matching BABEL_AUTH_TOKEN and retry",
			))
		}
		if statusCode == http.StatusBadRequest {
			return GuardrailStatusResponse{}, "", guardrailValidationError{msg: sanitizeMCPError(err)}
		}
		if statusCode != http.StatusNotFound {
			return GuardrailStatusResponse{}, "", fmt.Errorf("%s: %s", cliText("更新运行中代理护栏配置失败", "failed to update live proxy guardrails"), sanitizeMCPError(err))
		}
	}

	// Offline mutation directly updates ~/.babel_runtime/guardrails.json and in-process state.
	switch req.Action {
	case "reset_alerts":
		proxyGuardrails.resetAlerts()
	case "reset_all":
		if _, _, err := proxyGuardrails.resetAll(true); err != nil {
			return GuardrailStatusResponse{}, "", fmt.Errorf("%s: %v", cliText("重置本地护栏配置失败", "failed to reset local guardrails config"), err)
		}
	default:
		if _, _, err := proxyGuardrails.updateConfig(req.Guardrails, req.TierRouting, true); err != nil {
			return GuardrailStatusResponse{}, "", err
		}
	}
	return loadOfflineGuardrailStatus()
}

func loadOfflineGuardrailStatus() (GuardrailStatusResponse, string, error) {
	path := guardrailsConfigFilePath()
	gCfg, tCfg, _, err := loadGuardrailsConfigFile(path)
	if err != nil {
		return GuardrailStatusResponse{}, "", fmt.Errorf("%s (%s): %v", cliText("读取本地护栏配置失败", "failed to load local guardrails config"), path, err)
	}
	now := time.Now()
	hourlySpend, dailySpend := loadOfflineLedgerSpendsUSD(now)

	// Include any in-process alerts (e.g., unit tests running in-process) alongside persisted config.
	proxyGuardrails.mu.Lock()
	alertsTotal := proxyGuardrails.alertsTotal
	alerts := make([]GuardrailAlert, len(proxyGuardrails.recentAlerts))
	copy(alerts, proxyGuardrails.recentAlerts)
	proxyGuardrails.mu.Unlock()

	src := "offline:" + path
	if path == "" {
		src = "offline"
	}
	return GuardrailStatusResponse{
		Guardrails:     gCfg,
		TierRouting:    tCfg,
		HourlySpendUSD: hourlySpend,
		DailySpendUSD:  dailySpend,
		AlertsTotal:    alertsTotal,
		RecentAlerts:   alerts,
	}, src, nil
}

func loadOfflineLedgerSpendsUSD(now time.Time) (hourlyUSD, dailyUSD float64) {
	// First read persisted offline ledger file if present; if empty/absent, also consult in-process costLedger.
	lPath := ledgerFilePath()
	if _, statErr := os.Lstat(lPath); statErr == nil {
		store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
		if loadErr := store.Load(lPath); loadErr == nil {
			return computeLedgerWindowSpendUSD(store, "1h", now), computeLedgerWindowSpendUSD(store, "24h", now)
		}
	}
	return currentGuardrailSpendsUSD(now)
}

func fetchVerifiedProxyGuardrailsRaw(verifiedAddr string) ([]byte, int, error) {
	u := fmt.Sprintf("http://%s/api/guardrails", verifiedAddr)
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
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("/api/guardrails returned HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200))
	}
	return bodyBytes, resp.StatusCode, nil
}

func postVerifiedProxyGuardrailsRaw(verifiedAddr string, payload guardrailsAPIUpdateRequest) ([]byte, int, error) {
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	u := fmt.Sprintf("http://%s/api/guardrails", verifiedAddr)
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(rawReq))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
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
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode != http.StatusOK {
		var errDoc struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(bodyBytes, &errDoc) == nil && strings.TrimSpace(errDoc.Detail) != "" {
			return nil, resp.StatusCode, errors.New(strings.TrimSpace(errDoc.Detail))
		}
		return nil, resp.StatusCode, fmt.Errorf("/api/guardrails returned HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200))
	}
	return bodyBytes, resp.StatusCode, nil
}

// ==================== Human-Readable CLI Output ====================

func renderCLIGuardStatusHuman(stdout, stderr io.Writer, source string, st GuardrailStatusResponse) {
	ui := newCLIUI(stdout, stderr)
	ui.Intro(fmt.Sprintf("%s [%s]", cliText("防失控护栏 & 复杂度快模型分流", "Guardrails & Fast-Tier Model Routing"), source))

	loopState := cliText("已关闭", "OFF")
	if st.Guardrails.LoopDetectionEnabled {
		mode := cliText("仅告警", "warn-only")
		if st.Guardrails.LoopHardStop {
			mode = cliText("HTTP 429 硬熔断", "HTTP 429 hard-stop")
		}
		loopState = fmt.Sprintf("%s (threshold=%d, window=%ds, %s)", cliText("已启用", "ON"), st.Guardrails.LoopThreshold, st.Guardrails.LoopWindowSeconds, mode)
	}
	ui.Info(fmt.Sprintf("%s: %s", cliText("死循环检测", "Loop detection"), loopState))

	budgetMode := cliText("仅告警", "warn-only")
	if st.Guardrails.BudgetHardStop {
		budgetMode = cliText("HTTP 429 硬熔断", "HTTP 429 hard-stop")
	}
	ui.Info(fmt.Sprintf("%s: 1h $%.4f / %s | 24h $%.4f / %s (%s)",
		cliText("美元预算", "USD budget"),
		st.HourlySpendUSD, formatGuardBudgetLimit(st.Guardrails.HourlyBudgetUSD),
		st.DailySpendUSD, formatGuardBudgetLimit(st.Guardrails.DailyBudgetUSD),
		budgetMode,
	))

	tierState := cliText("已关闭（默认安全模式）", "OFF (default opt-in)")
	if st.TierRouting.Enabled {
		modelLabel := st.TierRouting.FastModel
		if modelLabel == "" {
			modelLabel = cliText("(未指定 fast_model，当前空操作)", "(fast_model unset, no-op)")
		}
		tierState = fmt.Sprintf("%s (fast_model=%s, max_prompt_tokens=%d, skip_if_tools_used=%v)",
			cliText("已启用", "ON"), modelLabel, st.TierRouting.MaxPromptTokens, st.TierRouting.SkipIfToolsUsed)
		if st.TierRouting.FastUpstreamURL != "" {
			tierState += fmt.Sprintf(" [upstream=%s]", sanitizeURLForDisplay(st.TierRouting.FastUpstreamURL))
		}
	}
	ui.Info(fmt.Sprintf("%s: %s", cliText("快模型分流", "Fast-tier routing"), tierState))

	ui.Info(fmt.Sprintf("%s: %d", cliText("累计护栏告警", "Total alerts"), st.AlertsTotal))
	if len(st.RecentAlerts) > 0 {
		limit := min(len(st.RecentAlerts), 5)
		for i := 0; i < limit; i++ {
			a := st.RecentAlerts[i]
			fmt.Fprintf(stdout, "  - [%s][%s] %s %s\n", a.Timestamp, strings.ToUpper(a.Severity), a.Kind, a.Detail)
		}
	}
}
