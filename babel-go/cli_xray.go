package main

import (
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

type cliXRayPayload struct {
	Source       string `json:"source"` // "live_proxy" | "offline_snapshot"
	Target       string `json:"target,omitempty"`
	SnapshotPath string `json:"snapshot_path,omitempty"`
	telemetry.XRayReport
}

// runXRayCLI executes `babel xray` against os.Stdout/os.Stderr.
func runXRayCLI(args []string) int {
	return runCLIXRay(args, os.Stdout, os.Stderr)
}

// runCLIXRay executes `babel xray` with injectable stdout/stderr streams for main.go and tests.
func runCLIXRay(args []string, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"range": true,
		"serve": true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel xray", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	rangeFlag := fs.String("range", "24h", cliText("统计时间窗口：1h | 24h | 7d", "Time window: 1h | 24h | 7d"))
	serveFlag := fs.String("serve", "", cliText("本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Local loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)"))
	jsonOut := fs.Bool("json", false, cliText("输出与 /api/xray 对齐的结构化 JSON", "Output structured JSON matching /api/xray"))

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printXRayUsage(stdout)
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
			cliText("babel xray 不接受多余位置参数: %v", "babel xray does not accept positional arguments: %v"),
			fs.Args(),
		))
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

	payload, fetchErr := loadCLIXRayReport(listenAddr, rng)
	if fetchErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fetchErr.Error())
	}

	if *jsonOut {
		if err := writeCLIJSON(stdout, payload); err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		return 0
	}

	renderCLIXRayHuman(stdout, stderr, listenAddr, payload)
	return 0
}

func printXRayUsage(w io.Writer) {
	fmt.Fprintln(w, cliText(
		"用法: babel xray [--range 1h|24h|7d] [--serve host:port] [--json]\n\n透视上下文 Token 构成、MCP 僵尸工具、高频重复读文件与减脂建议（在线优先查询 /api/xray，离线自动读取本地脱敏快照）。",
		"Usage: babel xray [--range 1h|24h|7d] [--serve host:port] [--json]\n\nInspect context token composition, zombie MCP servers, file-read hotspots, and reduction recommendations (queries live /api/xray with seamless offline snapshot fallback).",
	))
}

func loadCLIXRayReport(listenAddr, rng string) (cliXRayPayload, error) {
	if verifiedAddr, _, alive := checkRunningBabelProxyWithToken(listenAddr); alive {
		rawDoc, statusCode, err := fetchVerifiedProxyXRayRaw(verifiedAddr, rng)
		if err != nil {
			if statusCode == http.StatusUnauthorized {
				return cliXRayPayload{}, fmt.Errorf("%s", cliText(
					"运行中代理的 /api/xray 返回 HTTP 401，请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试",
					"running proxy /api/xray returned HTTP 401; export the matching BABEL_AUTH_TOKEN and retry",
				))
			}
			return cliXRayPayload{}, fmt.Errorf("%s: %s", cliText("查询运行中代理 X-Ray 失败", "failed to query live proxy X-Ray"), sanitizeMCPError(err))
		}
		var rep telemetry.XRayReport
		if err := json.Unmarshal(rawDoc, &rep); err != nil {
			return cliXRayPayload{}, fmt.Errorf("%s: %v", cliText("解析 /api/xray 响应失败", "failed to decode /api/xray response"), err)
		}
		normalizeCLIXRayReport(&rep, rng)
		return cliXRayPayload{
			Source:     "live_proxy",
			Target:     fmt.Sprintf("http://%s/api/xray?range=%s", verifiedAddr, rng),
			XRayReport: rep,
		}, nil
	}

	// Offline fallback against ~/.babel_runtime/xray_snapshot.json.
	snapPath := xraySnapshotFilePath()
	tracker := telemetry.NewXRayTracker(telemetry.DefaultMaxXRayEvents)
	if snapPath != "" {
		if _, statErr := os.Lstat(snapPath); statErr != nil {
			if !os.IsNotExist(statErr) {
				return cliXRayPayload{}, fmt.Errorf("%s (%s): %v", cliText("读取本地 X-Ray 快照失败", "failed to stat offline X-Ray snapshot"), snapPath, statErr)
			}
		} else {
			if loadErr := tracker.Load(snapPath); loadErr != nil {
				return cliXRayPayload{}, fmt.Errorf("%s (%s): %v", cliText("加载本地 X-Ray 快照失败", "failed to load offline X-Ray snapshot"), snapPath, loadErr)
			}
		}
	}
	rep := tracker.Snapshot(rng, time.Now())
	normalizeCLIXRayReport(&rep, rng)
	return cliXRayPayload{
		Source:       "offline_snapshot",
		SnapshotPath: snapPath,
		XRayReport:   rep,
	}, nil
}

func fetchVerifiedProxyXRayRaw(verifiedAddr, rng string) ([]byte, int, error) {
	u := fmt.Sprintf("http://%s/api/xray?range=%s", verifiedAddr, rng)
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
		return nil, resp.StatusCode, fmt.Errorf("/api/xray returned HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200))
	}
	return bodyBytes, resp.StatusCode, nil
}

func normalizeCLIXRayReport(rep *telemetry.XRayReport, fallbackRange string) {
	if rep.Range == "" {
		rep.Range = fallbackRange
	}
	if rep.MCPServers == nil {
		rep.MCPServers = []telemetry.XRayMCPServer{}
	}
	if rep.FileHotspots == nil {
		rep.FileHotspots = []telemetry.XRayFileHotspot{}
	}
	if rep.Recommendations == nil {
		rep.Recommendations = []telemetry.XRayRecommendation{}
	}
}

func renderCLIXRayHuman(stdout, stderr io.Writer, listenAddr string, p cliXRayPayload) {
	ui := newCLIUI(stdout, stderr)
	sourceDesc := cliText("运行中代理", "live_proxy") + " (" + firstNonEmpty(p.Target, "http://"+listenAddr) + ")"
	if p.Source == "offline_snapshot" {
		sourceDesc = cliText("离线脱敏快照", "offline_snapshot") + " (" + p.SnapshotPath + ")"
	}
	ui.Intro(fmt.Sprintf("%s [%s]", cliText("Babel 上下文膨胀透视 (Context X-Ray)", "Babel Context Bloat X-Ray"), p.Range))
	ui.Info(fmt.Sprintf("%s: %s", cliText("数据来源", "Source"), sourceDesc))

	if p.RequestsAnalyzed == 0 {
		if p.Source == "offline_snapshot" {
			ui.StepWarn(fmt.Sprintf(
				cliText(
					"未在 %s 检测到运行中的 Babel 代理，且 %s 窗口内暂无离线 X-Ray 快照记录。",
					"No verified Babel proxy is running at %s, and no offline X-Ray records exist in the %s window.",
				),
				listenAddr, p.Range,
			))
			ui.Info(cliText(
				"提示: 启动 `babel serve` 或 `babel wrap -- claude` 发送请求后即可查看上下文膨胀透视。",
				"Tip: Start `babel serve` or `babel wrap -- claude` and send traffic to populate Context X-Ray telemetry.",
			))
			return
		}
		ui.Info(fmt.Sprintf(
			cliText("%s 窗口内暂无可分析的代理请求。", "No proxy requests analyzed in the %s window yet."),
			p.Range,
		))
		return
	}

	var savePct float64
	if p.TotalTokens > 0 {
		savePct = float64(p.SavedTokens) * 100.0 / float64(p.TotalTokens)
	}
	ui.Info(fmt.Sprintf(
		cliText(
			"分析请求: %d 次 | 上下文总量: %s tok | 已节省: -%s tok (%.1f%%)",
			"Requests analyzed: %d | Total context: %s tok | Saved: -%s tok (%.1f%%)",
		),
		p.RequestsAnalyzed,
		formatXRayInt(p.TotalTokens),
		formatXRayInt(p.SavedTokens),
		savePct,
	))

	// Composition breakdown.
	compTotal := p.Composition.Total()
	fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("上下文 Token 构成 (Composition):", "Context Token Composition:")))
	type compRow struct {
		label string
		tok   int64
	}
	compRows := []compRow{
		{cliText("系统提示词 (System Prompt)", "System Prompt"), p.Composition.SystemPrompt},
		{cliText("工具定义 (Tool Schemas)", "Tool Schemas / MCP"), p.Composition.ToolSchemas},
		{cliText("文件读取 (File Reads)", "File Reads"), p.Composition.FileReads},
		{cliText("终端日志 (Shell Logs)", "Shell Logs"), p.Composition.ShellLogs},
		{cliText("对话历史 (Conversation)", "Conversation"), p.Composition.Conversation},
	}
	for _, r := range compRows {
		var pct float64
		if compTotal > 0 {
			pct = float64(r.tok) * 100.0 / float64(compTotal)
		}
		fmt.Fprintf(stdout, "  %-28s  %10s tok  (%5.1f%%)\n", r.label, formatXRayInt(r.tok), pct)
	}

	// MCP Servers table.
	if len(p.MCPServers) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("MCP / 工具命名空间 (MCP Servers):", "MCP / Tool Namespaces:")))
		fmt.Fprintf(stdout, "  %-24s  %5s  %5s  %6s  %9s  %10s  %s\n",
			"SERVER", "DEF", "USED", "CALLS", "AVG/TURN", "WASTED", "STATUS")
		for _, srv := range p.MCPServers {
			status := "active"
			if srv.IsZombie {
				status = ui.Yellow("ZOMBIE")
			} else if srv.Server == "builtin" {
				status = "builtin"
			}
			fmt.Fprintf(stdout, "  %-24s  %5d  %5d  %6d  %9s  %10s  %s\n",
				truncateRunes(redactSecrets(srv.Server), 24),
				srv.DefinedTools,
				srv.CalledTools,
				srv.CallCount,
				formatXRayInt(srv.AvgTokensPerTurn),
				formatXRayInt(srv.WastedTokens),
				status,
			)
		}
	}

	// File-read hotspots table.
	if len(p.FileHotspots) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("高频重复读取文件 (File Hotspots):", "Repeated File-Read Hotspots:")))
		fmt.Fprintf(stdout, "  %-34s  %5s  %10s  %10s  %10s\n",
			"PATH", "READS", "TOTAL", "SAVED", "REMAINING")
		for _, h := range p.FileHotspots {
			fmt.Fprintf(stdout, "  %-34s  %5d  %10s  %10s  %10s\n",
				truncateRunes(redactSecrets(h.Path), 34),
				h.ReadCount,
				formatXRayInt(h.TotalTokens),
				formatXRayInt(h.SavedTokens),
				formatXRayInt(h.RemainingTokens),
			)
		}
	}

	// Recommendations.
	if len(p.Recommendations) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", ui.Bold(cliText("减脂建议 (Recommendations):", "Actionable Recommendations:")))
		for _, rec := range p.Recommendations {
			sev := strings.ToUpper(strings.TrimSpace(rec.Severity))
			if sev == "" {
				sev = "INFO"
			}
			title, detail := localizeXRayRecommendation(rec)
			fmt.Fprintf(stdout, "  [%s] %s (~%s tok/turn)\n", sev, title, formatXRayInt(rec.EstSavedTokensPerTurn))
			if detail != "" {
				fmt.Fprintf(stdout, "         %s\n", detail)
			}
			if strings.TrimSpace(rec.ActionCommand) != "" {
				fmt.Fprintf(stdout, "         -> %s\n", rec.ActionCommand)
			}
		}
	}
}

func localizeXRayRecommendation(rec telemetry.XRayRecommendation) (string, string) {
	if currentCLILocale() != localeEN {
		return rec.Title, rec.Detail
	}
	switch rec.Category {
	case "mcp_zombie":
		srv := strings.TrimPrefix(rec.ID, "disable-zombie-mcp:")
		return fmt.Sprintf("Disable unused MCP server %s", srv),
			fmt.Sprintf("Defined tools had 0 calls in the active window (~%s tok/turn overhead).", formatXRayInt(rec.EstSavedTokensPerTurn))
	case "file_reread":
		path := strings.TrimPrefix(rec.ID, "file-reread:")
		return fmt.Sprintf("Reduce repeated reads of %s", path),
			fmt.Sprintf("File was read repeatedly in the active window; use narrower line ranges or epoch tool distillation (~%s tok/turn).", formatXRayInt(rec.EstSavedTokensPerTurn))
	case "cold_passthrough":
		return "Prewarm project prompts to avoid cold passthrough",
			"Cold-start requests passed through uncompressed; run `babel prewarm` to warm AGENTS.md / CLAUDE.md cache."
	case "shell_bloat":
		return "Trim verbose shell logs to curb context bloat",
			fmt.Sprintf("Shell output accounts for a large context share (~%s tok/turn saveable with filtering or epoch distillation).", formatXRayInt(rec.EstSavedTokensPerTurn))
	default:
		return rec.ID, ""
	}
}

func formatXRayInt(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := fmt.Sprintf("%d", v)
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
