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

type cliSessionsPayload struct {
	Source string `json:"source"` // "live_proxy" | "offline" | "unverified"
	Online bool   `json:"online"`
	Target string `json:"target,omitempty"`
	Note   string `json:"note,omitempty"`
	telemetry.SessionReport
}

// runSessionsCLI executes `babel sessions` against os.Stdout/os.Stderr.
func runSessionsCLI(args []string) int {
	return runCLISessions(args, os.Stdout, os.Stderr)
}

// runCLISessions implements `babel sessions [--range 1h|24h|7d] [--serve host:port] [--json]`
// with injectable stdout/stderr streams for main.go and tests.
func runCLISessions(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}

	valueFlags := map[string]bool{
		"range": true,
		"serve": true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	rangeFlag := fs.String("range", "24h", cliText("统计时间窗口：1h | 24h | 7d", "Time window: 1h | 24h | 7d"))
	serveFlag := fs.String("serve", "", cliText("本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Local loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)"))
	jsonOut := fs.Bool("json", false, cliText("输出与 /api/sessions 对齐的结构化 JSON", "Output structured JSON matching /api/sessions"))

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSessionsUsage(stdout)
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
			cliText("babel sessions 不接受多余位置参数: %v", "babel sessions does not accept positional arguments: %v"),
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

	payload, fetchErr := loadCLISessionsReport(listenAddr, rng)
	if fetchErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fetchErr.Error())
	}

	if *jsonOut {
		if err := writeCLIJSON(stdout, payload); err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		return 0
	}

	renderCLISessionsHuman(stdout, stderr, listenAddr, payload)
	return 0
}

func printSessionsUsage(w io.Writer) {
	fmt.Fprintln(w, cliText(
		"用法: babel sessions [--range 1h|24h|7d] [--serve host:port] [--json]\n\n查看活跃 Coding Agent 会话的上下文窗口占用率、水位预警（OK/WARN/CRIT）、预计剩余轮次、缓存命中率、快模型分流率及已节省 Token。",
		"Usage: babel sessions [--range 1h|24h|7d] [--serve host:port] [--json]\n\nInspect active Coding Agent sessions: context window utilization, watermark alerts (OK/WARN/CRIT), estimated turns remaining, cache hit %, fast-tier %, and saved tokens.",
	))
}

func loadCLISessionsReport(listenAddr, rng string) (cliSessionsPayload, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	emptyRep := telemetry.SessionReport{
		Range:     rng,
		Sessions:  []telemetry.SessionSummary{},
		UpdatedAt: nowStr,
	}

	// Strictly verify loopback HMAC instance proof BEFORE sending BABEL_AUTH_TOKEN.
	verifiedAddr, _, state := probeVerifiedTopHealthz(listenAddr)
	if state != topProbeVerified {
		src := "offline"
		if state == topProbeUnverified {
			src = "unverified"
		}
		return cliSessionsPayload{
			Source:        src,
			Online:        false,
			SessionReport: emptyRep,
		}, nil
	}

	rawDoc, statusCode, err := fetchVerifiedProxySessionsRaw(verifiedAddr, rng)
	if err != nil {
		if statusCode == http.StatusUnauthorized {
			return cliSessionsPayload{}, fmt.Errorf("%s", cliText(
				"运行中代理的 /api/sessions 返回 HTTP 401，请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试",
				"running proxy /api/sessions returned HTTP 401; export the matching BABEL_AUTH_TOKEN and retry",
			))
		}
		if statusCode == http.StatusNotFound {
			return cliSessionsPayload{
				Source:        "live_proxy",
				Online:        true,
				Target:        fmt.Sprintf("http://%s/api/sessions?range=%s", verifiedAddr, rng),
				Note:          cliText("当前运行的代理版本尚未启用 /api/sessions 接口", "running proxy version does not expose /api/sessions yet"),
				SessionReport: emptyRep,
			}, nil
		}
		return cliSessionsPayload{}, fmt.Errorf("%s: %s", cliText("查询运行中代理会话遥测失败", "failed to query live proxy sessions"), sanitizeMCPError(err))
	}

	var rep telemetry.SessionReport
	if decErr := json.Unmarshal(rawDoc, &rep); decErr != nil {
		return cliSessionsPayload{}, fmt.Errorf("%s: %v", cliText("解析 /api/sessions 响应失败", "failed to decode /api/sessions response"), decErr)
	}
	normalizeCLISessionReport(&rep, rng)
	return cliSessionsPayload{
		Source:        "live_proxy",
		Online:        true,
		Target:        fmt.Sprintf("http://%s/api/sessions?range=%s", verifiedAddr, rng),
		SessionReport: rep,
	}, nil
}

func fetchVerifiedProxySessionsRaw(verifiedAddr, rng string) ([]byte, int, error) {
	u := fmt.Sprintf("http://%s/api/sessions?range=%s", verifiedAddr, rng)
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
		return nil, resp.StatusCode, fmt.Errorf("/api/sessions returned HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200))
	}
	return bodyBytes, resp.StatusCode, nil
}

func normalizeCLISessionReport(rep *telemetry.SessionReport, fallbackRange string) {
	if rep.Range == "" {
		rep.Range = fallbackRange
	}
	if rep.Sessions == nil {
		rep.Sessions = []telemetry.SessionSummary{}
	}
	for i := range rep.Sessions {
		if rep.Sessions[i].Points == nil {
			rep.Sessions[i].Points = []telemetry.SessionTurnPoint{}
		}
	}
}

func renderCLISessionsHuman(stdout, stderr io.Writer, listenAddr string, p cliSessionsPayload) {
	ui := newCLIUI(stdout, stderr)
	ui.Intro(fmt.Sprintf("%s [%s]", cliText("Babel 会话时间线与上下文水位 (Agent Sessions)", "Babel Agent Sessions & Context Watermark"), p.Range))

	if !p.Online {
		if p.Source == "unverified" {
			ui.StepWarn(fmt.Sprintf(
				cliText(
					"端口 %s 未通过 Babel 本地实例 HMAC 校验（已拒绝发送鉴权凭据）。",
					"Listener at %s failed Babel local instance HMAC verification (auth credentials were not sent).",
				),
				sanitizeTopCell(listenAddr),
			))
			return
		}
		ui.StepWarn(fmt.Sprintf(
			cliText(
				"未在 %s 检测到运行中的 Babel 代理（离线状态暂无实时会话）。",
				"No verified Babel proxy is running at %s (live session telemetry requires an active proxy).",
			),
			sanitizeTopCell(listenAddr),
		))
		ui.Info(cliText(
			"提示: 运行 `babel serve` 或 `babel wrap -- claude` 发送请求后即可查看会话上下文水位。",
			"Tip: Start `babel serve` or `babel wrap -- claude` and send traffic to track session context watermarks.",
		))
		return
	}

	ui.Info(fmt.Sprintf("%s: %s", cliText("数据来源", "Source"), cliText("运行中代理", "live_proxy")+" ("+firstNonEmpty(p.Target, "http://"+listenAddr)+")"))
	if p.Note != "" {
		ui.StepWarn(p.Note)
		return
	}

	ui.Info(fmt.Sprintf(
		cliText(
			"活跃会话 (15m): %d | 窗口总会话: %d | 水位预警: %d",
			"Active sessions (15m): %d | Total sessions: %d | Watermark alerts: %d",
		),
		p.ActiveSessions,
		p.SessionsTotal,
		p.WatermarkAlerts,
	))

	if len(p.Sessions) == 0 {
		ui.Info(fmt.Sprintf(
			cliText("%s 窗口内暂无活跃 Coding Agent 会话。", "No Coding Agent sessions recorded in the %s window yet."),
			p.Range,
		))
		return
	}

	asciiOnly := !ui.unicode
	fmt.Fprintf(stdout, "\n  %-12s  %-12s  %-18s  %5s  %-18s  %-4s  %6s  %6s  %5s  %9s\n",
		"SESSION", "CLIENT", "MODEL", "TURNS", "CONTEXT UTIL", "LVL", "LEFT", "CACHE", "FAST", "SAVED")

	for _, s := range p.Sessions {
		sid := padRightVisible(truncateDisplayWidth(sanitizeTopCell(s.SessionID), 12, asciiOnly), 12)
		client := padRightVisible(truncateDisplayWidth(sanitizeTopCell(firstNonEmpty(s.ClientName, s.Protocol, "Unknown")), 12, asciiOnly), 12)
		model := padRightVisible(truncateDisplayWidth(sanitizeTopCell(firstNonEmpty(s.Model, "-")), 18, asciiOnly), 18)

		bar := renderContextUtilBar(s.WindowUtilizationPct, 10, asciiOnly)
		utilCell := fmt.Sprintf("%s %5.1f%%", bar, s.WindowUtilizationPct)

		badgeCell := formatCLISessionWatermarkBadge(s.WatermarkLevel, ui)

		leftStr := formatSessionTurnsRemaining(s.EstimatedTurnsRemaining)
		cacheStr := fmt.Sprintf("%.0f%%", s.CacheHitRatePct)
		fastStr := fmt.Sprintf("%.0f%%", s.FastTierRatePct)
		savedStr := "0"
		if s.TotalSavedTokens > 0 {
			savedStr = "-" + formatCompactTokensShort(s.TotalSavedTokens)
		}

		fmt.Fprintf(stdout, "  %s  %s  %s  %5d  %-18s  %s  %6s  %6s  %5s  %9s\n",
			sid,
			client,
			model,
			s.Turns,
			utilCell,
			badgeCell,
			leftStr,
			cacheStr,
			fastStr,
			savedStr,
		)
	}
}

func renderContextUtilBar(utilPct float64, width int, asciiOnly bool) string {
	if width <= 0 {
		width = 10
	}
	clamped := utilPct
	if clamped < 0 {
		clamped = 0
	}
	if clamped > 100 {
		clamped = 100
	}
	filled := int((clamped/100.0)*float64(width) + 0.5)
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	fillCh := "█"
	emptyCh := "░"
	if asciiOnly {
		fillCh = "#"
		emptyCh = "."
	}
	return "[" + strings.Repeat(fillCh, filled) + strings.Repeat(emptyCh, width-filled) + "]"
}

func formatCLISessionWatermarkBadge(level string, ui *cliUI) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case telemetry.WatermarkCritical:
		return ui.Red(ui.Bold("CRIT"))
	case telemetry.WatermarkWarn:
		return ui.Yellow(ui.Bold("WARN"))
	default:
		return ui.Green("OK  ")
	}
}

func formatSessionTurnsRemaining(rem int) string {
	if rem < 0 {
		return "--"
	}
	return fmt.Sprintf("~%dt", rem)
}

func formatCompactTokensShort(tokens int64) string {
	if tokens < 0 {
		tokens = 0
	}
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(tokens)/1_000_000.0)
	case tokens >= 1_000:
		return fmt.Sprintf("%.1fk", float64(tokens)/1_000.0)
	default:
		return fmt.Sprintf("%d", tokens)
	}
}
