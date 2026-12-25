package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	defaultTopInterval = time.Second
	minTopInterval     = 250 * time.Millisecond
	defaultTopWidth    = 100
	defaultTopHeight   = 30
	minTopWidth        = 40
	minTopHeight       = 12
	topProbeTimeout    = 2 * time.Second
	topMaxSessionRows  = 3
	topMaxZombieRows   = 4
	topMaxRequestRows  = 8
)

// topGuardrailAlert mirrors /api/guardrails and /healthz latest_guardrail_alert payloads.
type topGuardrailAlert struct {
	ID          string  `json:"id,omitempty"`
	Timestamp   string  `json:"timestamp,omitempty"`
	Kind        string  `json:"kind,omitempty"`
	Severity    string  `json:"severity,omitempty"`
	Protocol    string  `json:"protocol,omitempty"`
	Model       string  `json:"model,omitempty"`
	Detail      string  `json:"detail,omitempty"`
	RepeatCount int     `json:"repeat_count,omitempty"`
	SpendUSD    float64 `json:"spend_usd,omitempty"`
	LimitUSD    float64 `json:"limit_usd,omitempty"`
}

type topGuardrailsResponse struct {
	HourlySpendUSD float64             `json:"hourly_spend_usd"`
	DailySpendUSD  float64             `json:"daily_spend_usd"`
	AlertsTotal    int64               `json:"alerts_total"`
	RecentAlerts   []topGuardrailAlert `json:"recent_alerts"`
	TierRouting    *struct {
		Enabled   bool   `json:"enabled"`
		FastModel string `json:"fast_model"`
	} `json:"tier_routing,omitempty"`
}

type topLatencySummary struct {
	Samples uint64  `json:"samples"`
	Avg     float64 `json:"avg,omitempty"`
	P50     uint64  `json:"p50"`
	P95     uint64  `json:"p95"`
	P99     uint64  `json:"p99"`
	Max     uint64  `json:"max"`
}

type topHealthzResponse struct {
	Status           string `json:"status"`
	Version          string `json:"version"`
	ProxyMode        string `json:"proxy_mode"`
	PolicyMode       string `json:"policy_mode"`
	EffectivePreset  string `json:"effective_preset"`
	StrategyPreset   string `json:"strategy_preset"`
	ConfiguredPreset string `json:"configured_preset"`
	ProxySpeed       *struct {
		DryRun    bool   `json:"dry_run"`
		ProxyMode string `json:"proxy_mode"`
	} `json:"proxy_speed"`
	Circuit *struct {
		State string `json:"state"`
	} `json:"circuit"`
	Metrics *struct {
		RequestsTotal           uint64 `json:"requests_total"`
		AdoptedTotal            uint64 `json:"adopted_total"`
		AdoptedOrigTokensTotal  uint64 `json:"adopted_orig_tokens_total"`
		AdoptedSavedTokensTotal uint64 `json:"adopted_saved_tokens_total"`
		CompileMsP50            uint64 `json:"compile_ms_p50"`
		CompileMsP95            uint64 `json:"compile_ms_p95"`
		CompileMsMax            uint64 `json:"compile_ms_max"`
	} `json:"metrics"`
	Perf *struct {
		ProxyAddedLatencyMs *topLatencySummary `json:"proxy_added_latency_ms"`
		CompilerLatencyMs   *topLatencySummary `json:"compiler_latency_ms"`
	} `json:"perf"`
	LedgerROI *struct {
		Requests                  int64   `json:"requests"`
		AdoptedRequests           int64   `json:"adopted_requests"`
		ProxyFullOrigTokens       int64   `json:"proxy_full_orig_tokens"`
		AdoptedSavedTokens        int64   `json:"adopted_saved_tokens"`
		FullTrafficSavingsRatePct float64 `json:"full_traffic_savings_rate_pct"`
		NetSavedUSD               float64 `json:"net_saved_usd"`
		PricingConfigured         bool    `json:"pricing_configured"`
	} `json:"ledger_roi"`
	GuardrailAlertsTotal   int64              `json:"guardrail_alerts_total"`
	LatestGuardrailAlert   *topGuardrailAlert `json:"latest_guardrail_alert"`
	HourlySpendUSD         float64            `json:"hourly_spend_usd"`
	DailySpendUSD          float64            `json:"daily_spend_usd"`
	TierRoutingEnabled     bool               `json:"tier_routing_enabled"`
	ActiveSessions         int                `json:"active_sessions"`
	SessionWatermarkAlerts int                `json:"session_watermark_alerts"`
}

type topLogEntry struct {
	ID                 string                    `json:"id"`
	RequestID          string                    `json:"request_id,omitempty"`
	Timestamp          string                    `json:"timestamp"`
	Protocol           string                    `json:"protocol"`
	UpstreamModel      string                    `json:"upstream_model,omitempty"`
	Model              string                    `json:"model,omitempty"`
	UpstreamRoute      string                    `json:"upstream_route,omitempty"`
	TranslatedProtocol string                    `json:"translated_protocol,omitempty"`
	TierRouted         string                    `json:"tier_routed,omitempty"`
	GuardAlert         string                    `json:"guard_alert,omitempty"`
	Decision           string                    `json:"decision,omitempty"`
	ReasonCode         string                    `json:"reason_code,omitempty"`
	ReasonLabel        string                    `json:"reason_label,omitempty"`
	Ratio              string                    `json:"ratio,omitempty"`
	Mode               string                    `json:"mode,omitempty"`
	UpstreamStatus     int                       `json:"upstream_status,omitempty"`
	ElapsedMs          int64                     `json:"elapsed_ms,omitempty"`
	SavedTokens        int64                     `json:"saved_tokens,omitempty"`
	Metering           *telemetry.MeteringDetail `json:"metering,omitempty"`
}

type topLogsResponse struct {
	Logs []topLogEntry `json:"logs"`
}

type topSnapshot struct {
	FetchedAt time.Time
	Addr      string
	Range     string

	Online       bool
	Unverified   bool
	AuthRequired bool
	SourceNote   string

	Version      string
	ProxyMode    string // active | dry_run | passthrough
	Preset       string
	CircuitState string

	// KPI strip
	Requests             int64
	AdoptedRequests      int64
	AdoptedPct           float64
	OrigTokens           int64
	SavedTokens          int64
	SavingsRatePct       float64
	DryRunSavedTokens    int64
	DryRunSavingsRatePct float64
	PricingConfigured    bool
	NetSavedUSD          float64
	AvgLatencyMs         float64
	HasAvgLatency        bool
	P95LatencyMs         uint64
	HasP95Latency        bool
	HourlySpendUSD       float64
	DailySpendUSD        float64
	HasGuardSpend        bool

	// Guardrails
	GuardrailsAvailable bool
	GuardrailAlerts     int64
	LatestAlert         *topGuardrailAlert

	// Active Sessions & Context Watermark (top 3)
	SessionsAvailable bool
	SessionsTotal     int
	ActiveSessions    int
	WatermarkAlerts   int
	TopSessions       []telemetry.SessionSummary

	// Zombie MCP Servers (top 4)
	XRayAvailable bool
	ZombieMCPs    []telemetry.XRayMCPServer

	// Recent live requests (latest 8)
	RecentLogs []topLogEntry
}

// runTopCLI executes `babel top` against standard stdio.
func runTopCLI(args []string) int {
	return runCLITop(args, os.Stdin, os.Stdout, os.Stderr)
}

// runCLITop executes `babel top` with injectable stdio streams for main.go and tests.
func runCLITop(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}

	valueFlags := map[string]bool{
		"serve":    true,
		"range":    true,
		"interval": true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel top", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	serveFlag := fs.String("serve", "", cliText("本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Local loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)"))
	rangeFlag := fs.String("range", "24h", cliText("统计时间窗口：1h | 24h | 7d", "Time window: 1h | 24h | 7d"))
	intervalFlag := fs.Duration("interval", defaultTopInterval, cliText("自动刷新周期（默认 1s，最小 250ms）", "Refresh interval (default 1s, min 250ms)"))
	onceFlag := fs.Bool("once", false, cliText("仅渲染单帧并退出（适合脚本与 CI）", "Render a single clean frame and exit 0"))
	noColorFlag := fs.Bool("no-color", false, cliText("禁用 ANSI 颜色输出", "Disable ANSI color output"))

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printTopUsage(stdout)
			return 0
		}
		return 2
	}

	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s\n", fmt.Sprintf(
			cliText("babel top 不接受多余位置参数: %v", "babel top does not accept positional arguments: %v"),
			fs.Args(),
		))
		return 2
	}

	rng := strings.ToLower(strings.TrimSpace(*rangeFlag))
	switch rng {
	case "1h", "24h", "7d":
	default:
		fmt.Fprintf(stderr, "[Error] %s\n", fmt.Sprintf(
			cliText("无效的 --range 值 %q（仅支持 1h / 24h / 7d）", "invalid --range value %q (expected 1h, 24h, or 7d)"),
			*rangeFlag,
		))
		return 2
	}

	interval := *intervalFlag
	if interval <= 0 {
		fmt.Fprintf(stderr, "[Error] %s\n", cliText("无效的 --interval 值（必须大于 0）", "invalid --interval duration (must be > 0)"))
		return 2
	}
	if interval < minTopInterval {
		interval = minTopInterval
	}

	rawAddr := firstNonEmpty(strings.TrimSpace(*serveFlag), strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), defaultWrapReuseAddr)
	host, port, addrErr := loopbackListenAddress(rawAddr)
	if addrErr != nil {
		if currentCLILocale() == localeEN {
			safeAddr := sanitizeDoctorProbeAddr(rawAddr)
			fmt.Fprintf(stderr, "[Error] invalid --serve loopback address %q (expected loopback host:port such as 127.0.0.1:8080 or [::1]:8080)\n", safeAddr)
		} else {
			safeErr := sanitizeMCPLoopbackAddrError(rawAddr, addrErr)
			fmt.Fprintf(stderr, "[Error] 无效的 --serve 环回地址: %s\n", safeErr)
		}
		return 2
	}
	listenAddr := net.JoinHostPort(host, port)

	isOutTTY := isTerminalWriter(stdout)
	isInTTY := isTerminalReader(stdin)
	interactiveTTY := isOutTTY && isInTTY

	colorEnabled := !*noColorFlag && resolveColorEnabled(isOutTTY)
	asciiOnly := strings.EqualFold(strings.TrimSpace(os.Getenv("BABEL_ASCII")), "1") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("BABEL_ASCII")), "true") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")

	ctrl := &topController{
		listenAddr: listenAddr,
		rng:        rng,
		interval:   interval,
		color:      colorEnabled,
		asciiOnly:  asciiOnly,
		fetchFn:    fetchTopSnapshot,
		setModeFn:  updateVerifiedProxyMode,
		sizeFn: func() (int, int) {
			return detectTopTerminalSize(stdin, stdout)
		},
	}

	if *onceFlag {
		ctrl.refresh()
		w, h := ctrl.sizeFn()
		_, _ = io.WriteString(stdout, renderTopFrame(ctrl.snap, topRenderOpts{
			Width:     w,
			Height:    h,
			Color:     ctrl.color,
			ASCIIOnly: ctrl.asciiOnly,
			Once:      true,
			StatusMsg: ctrl.statusMsg,
		}))
		return 0
	}

	return ctrl.runInteractive(stdin, stdout, interactiveTTY)
}

func printTopUsage(w io.Writer) {
	fmt.Fprintln(w, cliText(
		"用法: babel top [--serve host:port] [--range 1h|24h|7d] [--interval 1s] [--once] [--no-color]\n\n"+
			"纯 Go 实时终端驾驶舱：监控代理状态、KPI 节省与净 ROI、护栏告警、僵尸 MCP 服务及实时请求流。\n"+
			"交互快捷键: [1/2/3] 切换窗口(1h/24h/7d)  [m] 切换代理模式  [r] 立即刷新  [q] 退出",
		"Usage: babel top [--serve host:port] [--range 1h|24h|7d] [--interval 1s] [--once] [--no-color]\n\n"+
			"Pure-Go interactive terminal cockpit: live proxy KPIs, Net USD ROI, guardrail alerts, zombie MCP servers, and live requests.\n"+
			"Keys: [1/2/3] switch range (1h/24h/7d)  [m] cycle proxy mode  [r] refresh  [q] quit",
	))
}

// ==================== Controller & Interactive Loop ====================

type topController struct {
	listenAddr string
	rng        string
	interval   time.Duration
	color      bool
	asciiOnly  bool

	snap      topSnapshot
	statusMsg string

	fetchFn   func(listenAddr, rng string) topSnapshot
	setModeFn func(listenAddr, mode string) (string, error)
	sizeFn    func() (int, int)
}

func (c *topController) refresh() {
	if c.fetchFn != nil {
		c.snap = c.fetchFn(c.listenAddr, c.rng)
	}
}

func nextTopProxyMode(current string) string {
	switch strings.ToLower(strings.TrimSpace(current)) {
	case "active":
		return "dry_run"
	case "dry_run":
		return "passthrough"
	case "passthrough":
		return "active"
	default:
		return "active"
	}
}

// handleKey processes a single keystroke and returns (shouldQuit, shouldRedraw).
func (c *topController) handleKey(b byte) (quit bool, redraw bool) {
	switch b {
	case 'q', 'Q', 0x03, 0x04: // q, Q, Ctrl+C, Ctrl+D
		return true, false
	case '1':
		c.rng = "1h"
		c.statusMsg = "窗口: 1h"
		c.refresh()
		return false, true
	case '2':
		c.rng = "24h"
		c.statusMsg = "窗口: 24h"
		c.refresh()
		return false, true
	case '3':
		c.rng = "7d"
		c.statusMsg = "窗口: 7d"
		c.refresh()
		return false, true
	case 'r', 'R':
		c.statusMsg = "已刷新"
		c.refresh()
		return false, true
	case 'm', 'M':
		if !c.snap.Online {
			c.statusMsg = "离线状态无法切换模式"
			return false, true
		}
		targetMode := nextTopProxyMode(c.snap.ProxyMode)
		if c.setModeFn != nil {
			applied, err := c.setModeFn(c.listenAddr, targetMode)
			if err != nil {
				c.statusMsg = "切换模式失败: " + sanitizeTopCell(err.Error())
				return false, true
			}
			if applied != "" {
				targetMode = applied
			}
		}
		c.statusMsg = "已切换模式: " + targetMode
		c.refresh()
		if c.snap.Online && targetMode != "" {
			c.snap.ProxyMode = targetMode
		}
		return false, true
	default:
		return false, false
	}
}

type topEscapeKeyState int

const (
	topKeyStateNormal topEscapeKeyState = iota
	topKeyStateEsc
	topKeyStateCSI
	topKeyStateSS3
	topKeyStateOSC
	topKeyStateOSCEsc
)

// topEscapeKeyFilter parses and discards ANSI terminal escape sequences (CSI, SS3, OSC)
// from raw TTY input so pressing Home/Insert/Delete/Arrow/F-keys or mouse scroll can
// never accidentally dispatch embedded bytes like '1', '2', '3', 'm', 'q', or 'r'.
type topEscapeKeyFilter struct {
	state  topEscapeKeyState
	seqLen int
}

func (f *topEscapeKeyFilter) Feed(b byte) (byte, bool) {
	// Always pass Ctrl+C / Ctrl+D straight through regardless of parser state.
	if b == 0x03 || b == 0x04 {
		f.state = topKeyStateNormal
		f.seqLen = 0
		return b, true
	}
	switch f.state {
	case topKeyStateNormal:
		if b == 0x1b {
			f.state = topKeyStateEsc
			f.seqLen = 0
			return 0, false
		}
		return b, true

	case topKeyStateEsc:
		switch b {
		case '[':
			f.state = topKeyStateCSI
			f.seqLen = 0
			return 0, false
		case 'O':
			f.state = topKeyStateSS3
			f.seqLen = 0
			return 0, false
		case ']':
			f.state = topKeyStateOSC
			f.seqLen = 0
			return 0, false
		case 0x1b:
			// Repeated ESC stays in ESC state.
			return 0, false
		default:
			// Bare ESC followed by a regular key (e.g. Esc then 'q'): treat ESC as no-op and deliver the key.
			f.state = topKeyStateNormal
			f.seqLen = 0
			return b, true
		}

	case topKeyStateCSI:
		if b == 0x1b {
			f.state = topKeyStateEsc
			f.seqLen = 0
			return 0, false
		}
		if b >= 0x40 && b <= 0x7e {
			// Final CSI byte: sequence complete, discard it.
			f.state = topKeyStateNormal
			f.seqLen = 0
			return 0, false
		}
		if b >= 0x20 && b <= 0x3f {
			f.seqLen++
			if f.seqLen > 64 {
				f.state = topKeyStateNormal
				f.seqLen = 0
			}
			return 0, false
		}
		// Unexpected control byte aborts malformed CSI sequence cleanly.
		f.state = topKeyStateNormal
		f.seqLen = 0
		return 0, false

	case topKeyStateSS3:
		if b == 0x1b {
			f.state = topKeyStateEsc
			f.seqLen = 0
			return 0, false
		}
		// SS3 consumes a single final byte (\x1bO.) and returns to normal.
		f.state = topKeyStateNormal
		f.seqLen = 0
		return 0, false

	case topKeyStateOSC:
		if b == 0x07 {
			// BEL terminates OSC cleanly.
			f.state = topKeyStateNormal
			f.seqLen = 0
			return 0, false
		}
		if b == 0x1b {
			f.state = topKeyStateOSCEsc
			return 0, false
		}
		f.seqLen++
		if f.seqLen > 512 {
			f.state = topKeyStateNormal
			f.seqLen = 0
		}
		return 0, false

	case topKeyStateOSCEsc:
		switch b {
		case '\\':
			// ST (\x1b\\) terminates OSC cleanly.
			f.state = topKeyStateNormal
			f.seqLen = 0
			return 0, false
		case '[':
			f.state = topKeyStateCSI
			f.seqLen = 0
			return 0, false
		case 'O':
			f.state = topKeyStateSS3
			f.seqLen = 0
			return 0, false
		case ']':
			f.state = topKeyStateOSC
			f.seqLen = 0
			return 0, false
		default:
			f.state = topKeyStateNormal
			f.seqLen = 0
			return b, true
		}
	}
	f.state = topKeyStateNormal
	f.seqLen = 0
	return b, true
}

func (c *topController) runInteractive(stdin io.Reader, stdout io.Writer, interactiveTTY bool) int {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	var restoreRaw func()
	if interactiveTTY {
		if f, ok := stdin.(*os.File); ok {
			restoreRaw = enterUnixRawMode(f)
		}
	}
	var restoreOnce sync.Once
	restoreTerminal := func() {
		restoreOnce.Do(func() {
			if interactiveTTY {
				_, _ = io.WriteString(stdout, "\x1b[?25h\x1b[?1049l")
			}
			if restoreRaw != nil {
				restoreRaw()
			}
		})
	}
	defer restoreTerminal()

	if interactiveTTY {
		// Enter ANSI alternate screen and hide cursor.
		_, _ = io.WriteString(stdout, "\x1b[?1049h\x1b[?25l")
	}

	draw := func() {
		w, h := defaultTopWidth, defaultTopHeight
		if c.sizeFn != nil {
			w, h = c.sizeFn()
		}
		frame := renderTopFrame(c.snap, topRenderOpts{
			Width:     w,
			Height:    h,
			Color:     c.color,
			ASCIIOnly: c.asciiOnly,
			Once:      false,
			StatusMsg: c.statusMsg,
		})
		if interactiveTTY {
			_, _ = io.WriteString(stdout, "\x1b[H\x1b[2J"+frame)
		} else {
			_, _ = io.WriteString(stdout, frame)
		}
	}

	c.refresh()
	draw()

	if stdin == nil {
		return 0
	}

	keyCh := make(chan byte, 16)
	eofCh := make(chan struct{})
	go func() {
		defer close(eofCh)
		var filter topEscapeKeyFilter
		var buf [32]byte
		for {
			n, err := stdin.Read(buf[:])
			for i := 0; i < n; i++ {
				if key, ok := filter.Feed(buf[i]); ok {
					keyCh <- key
				}
			}
			if err != nil {
				return
			}
		}
	}()

	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	for {
		select {
		case <-sigCh:
			return 0
		case b := <-keyCh:
			quit, redraw := c.handleKey(b)
			if quit {
				return 0
			}
			if redraw {
				draw()
			}
		case <-eofCh:
			// Drain any queued keystrokes before exiting cleanly on non-TTY EOF.
			for {
				select {
				case b := <-keyCh:
					quit, redraw := c.handleKey(b)
					if quit {
						return 0
					}
					if redraw {
						draw()
					}
				default:
					return 0
				}
			}
		case <-ticker.C:
			c.refresh()
			draw()
		}
	}
}

// ==================== Unix TTY Raw Mode & Terminal Size (Pure Go, CGO_ENABLED=0) ====================

func enterUnixRawMode(f *os.File) func() {
	if runtime.GOOS == "windows" || f == nil {
		return nil
	}
	saveCmd := exec.Command("stty", "-g")
	saveCmd.Stdin = f
	savedBytes, err := saveCmd.Output()
	if err != nil {
		return nil
	}
	saved := strings.TrimSpace(string(savedBytes))
	if saved == "" {
		return nil
	}
	// Non-canonical mode with no echo; keep ISIG so Ctrl+C also signals SIGINT cleanly.
	rawCmd := exec.Command("stty", "-icanon", "-echo", "min", "1", "time", "0")
	rawCmd.Stdin = f
	if err := rawCmd.Run(); err != nil {
		return nil
	}
	return func() {
		restoreCmd := exec.Command("stty", saved)
		restoreCmd.Stdin = f
		_ = restoreCmd.Run()
	}
}

func detectTopTerminalSize(stdin io.Reader, stdout io.Writer) (int, int) {
	width := defaultTopWidth
	height := defaultTopHeight

	if runtime.GOOS != "windows" {
		var ttyFile *os.File
		if f, ok := stdout.(*os.File); ok && isTerminalFile(f) {
			ttyFile = f
		} else if f, ok := stdin.(*os.File); ok && isTerminalFile(f) {
			ttyFile = f
		}
		if ttyFile != nil {
			cmd := exec.Command("stty", "size")
			cmd.Stdin = ttyFile
			if out, err := cmd.Output(); err == nil {
				fields := strings.Fields(strings.TrimSpace(string(out)))
				if len(fields) == 2 {
					if r, err1 := strconv.Atoi(fields[0]); err1 == nil && r > 0 {
						height = r
					}
					if c, err2 := strconv.Atoi(fields[1]); err2 == nil && c > 0 {
						width = c
					}
				}
			}
		}
	}

	// Allow COLUMNS/LINES env overrides when non-TTY or when stty reports 0x0.
	if width == defaultTopWidth {
		if cols, err := strconv.Atoi(strings.TrimSpace(os.Getenv("COLUMNS"))); err == nil && cols > 0 {
			width = cols
		}
	}
	if height == defaultTopHeight {
		if rows, err := strconv.Atoi(strings.TrimSpace(os.Getenv("LINES"))); err == nil && rows > 0 {
			height = rows
		}
	}

	if width < minTopWidth {
		width = minTopWidth
	}
	if height < minTopHeight {
		height = minTopHeight
	}
	return width, height
}

// ==================== Verified Loopback Polling & Offline Fallback ====================

type topHealthProbeState int

const (
	topProbeOffline topHealthProbeState = iota
	topProbeUnverified
	topProbeVerified
)

// probeVerifiedTopHealthz verifies the loopback Babel instance proof (HMAC-SHA256)
// on /healthz BEFORE any management endpoint receives BABEL_AUTH_TOKEN.
func probeVerifiedTopHealthz(rawAddr string) (verifiedAddr string, hz topHealthzResponse, state topHealthProbeState) {
	dialAddr, boundAddr, err := localProbeAddress(rawAddr)
	if err != nil || !isLocalProbeAddr(dialAddr) {
		return "", topHealthzResponse{}, topProbeOffline
	}

	token, hasToken := readInstanceProofToken(dialAddr)
	if !hasToken && boundAddr != dialAddr {
		token, hasToken = readInstanceProofToken(boundAddr)
	}

	challenge, err := randomHexBytes(16)
	if err != nil {
		return "", topHealthzResponse{}, topProbeOffline
	}

	req, err := http.NewRequest(http.MethodGet, "http://"+dialAddr+"/healthz", nil)
	if err != nil {
		return "", topHealthzResponse{}, topProbeOffline
	}
	req.Header.Set("X-Babel-Instance-Challenge", challenge)

	client := newLocalProbeHTTPClient(dialAddr, topProbeTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return "", topHealthzResponse{}, topProbeOffline
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	_ = resp.Body.Close()
	if readErr != nil {
		return "", topHealthzResponse{}, topProbeUnverified
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Babel-Service") != "babel-compiler" {
		return "", topHealthzResponse{}, topProbeUnverified
	}
	if !hasToken || !verifyInstanceHMAC(token, challenge, resp.Header.Get("X-Babel-Instance-Proof")) {
		return "", topHealthzResponse{}, topProbeUnverified
	}
	if json.Unmarshal(body, &hz) != nil || hz.Status != "ok" {
		return "", topHealthzResponse{}, topProbeUnverified
	}
	return dialAddr, hz, topProbeVerified
}

func fetchVerifiedTopJSON(verifiedAddr, pathAndQuery string, maxBytes int64) ([]byte, int, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+verifiedAddr+pathAndQuery, nil)
	if err != nil {
		return nil, 0, err
	}
	if authTok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN")); authTok != "" {
		req.Header.Set("X-Babel-Auth-Token", authTok)
		req.Header.Set("Authorization", "Bearer "+authTok)
	}
	client := newLocalProbeHTTPClient(verifiedAddr, topProbeTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return body, resp.StatusCode, fmt.Errorf("%s returned HTTP %d", pathAndQuery, resp.StatusCode)
	}
	return body, resp.StatusCode, nil
}

// updateVerifiedProxyMode re-verifies HMAC instance proof right before posting to /api/logs.
func updateVerifiedProxyMode(listenAddr, targetMode string) (string, error) {
	verifiedAddr, _, state := probeVerifiedTopHealthz(listenAddr)
	if state != topProbeVerified {
		return "", fmt.Errorf("未通过本地代理实例校验")
	}
	bodyBytes, err := json.Marshal(map[string]any{
		"action":     "update_policy",
		"proxy_mode": targetMode,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+verifiedAddr+"/api/logs", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if authTok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN")); authTok != "" {
		req.Header.Set("X-Babel-Auth-Token", authTok)
		req.Header.Set("Authorization", "Bearer "+authTok)
	}
	client := newLocalProbeHTTPClient(verifiedAddr, topProbeTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode == http.StatusUnauthorized {
		return "", fmt.Errorf("HTTP 401（需设置 BABEL_AUTH_TOKEN）")
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		ProxyMode string `json:"proxy_mode"`
	}
	if json.Unmarshal(rawResp, &parsed) == nil && strings.TrimSpace(parsed.ProxyMode) != "" {
		return strings.TrimSpace(parsed.ProxyMode), nil
	}
	return targetMode, nil
}

func resolveHealthzProxyMode(hz topHealthzResponse) string {
	raw := firstNonEmpty(strings.TrimSpace(hz.ProxyMode), strings.TrimSpace(hz.PolicyMode))
	if raw == "" && hz.ProxySpeed != nil {
		raw = strings.TrimSpace(hz.ProxySpeed.ProxyMode)
	}
	switch strings.ToLower(raw) {
	case "active", "dry_run", "passthrough":
		return strings.ToLower(raw)
	default:
		if hz.ProxySpeed != nil && hz.ProxySpeed.DryRun {
			return "dry_run"
		}
		return "active"
	}
}

func resolveHealthzPreset(hz topHealthzResponse) string {
	raw := strings.ToLower(firstNonEmpty(
		strings.TrimSpace(hz.EffectivePreset),
		strings.TrimSpace(hz.StrategyPreset),
		strings.TrimSpace(hz.ConfiguredPreset),
	))
	switch raw {
	case "balanced", "instant", "local_only", "custom":
		return raw
	default:
		return "balanced"
	}
}

func fetchTopSnapshot(listenAddr, rng string) topSnapshot {
	snap := topSnapshot{
		FetchedAt: time.Now(),
		Addr:      listenAddr,
		Range:     rng,
		ProxyMode: "active",
		Preset:    "balanced",
	}

	verifiedAddr, hz, state := probeVerifiedTopHealthz(listenAddr)
	if state != topProbeVerified {
		snap.Online = false
		snap.Unverified = (state == topProbeUnverified)
		populateTopOfflineFallback(&snap, rng)
		return snap
	}

	snap.Online = true
	snap.Addr = verifiedAddr
	snap.Version = strings.TrimSpace(hz.Version)
	snap.ProxyMode = resolveHealthzProxyMode(hz)
	snap.Preset = resolveHealthzPreset(hz)
	if hz.Circuit != nil {
		snap.CircuitState = strings.ToLower(strings.TrimSpace(hz.Circuit.State))
	}

	// Seed baseline metrics & optional v4.0.0 guardrail summary from /healthz.
	if hz.Metrics != nil {
		snap.Requests = int64(hz.Metrics.RequestsTotal)
		snap.AdoptedRequests = int64(hz.Metrics.AdoptedTotal)
		snap.OrigTokens = int64(hz.Metrics.AdoptedOrigTokensTotal)
		snap.SavedTokens = int64(hz.Metrics.AdoptedSavedTokensTotal)
		if hz.Metrics.CompileMsP95 > 0 {
			snap.P95LatencyMs = hz.Metrics.CompileMsP95
			snap.HasP95Latency = true
		}
		if hz.Metrics.CompileMsP50 > 0 {
			snap.AvgLatencyMs = float64(hz.Metrics.CompileMsP50)
			snap.HasAvgLatency = true
		}
	}
	if hz.Perf != nil && hz.Perf.ProxyAddedLatencyMs != nil && hz.Perf.ProxyAddedLatencyMs.Samples > 0 {
		lat := hz.Perf.ProxyAddedLatencyMs
		snap.P95LatencyMs = lat.P95
		snap.HasP95Latency = true
		if lat.Avg > 0 {
			snap.AvgLatencyMs = lat.Avg
			snap.HasAvgLatency = true
		} else {
			snap.AvgLatencyMs = float64(lat.P50)
			snap.HasAvgLatency = true
		}
	}
	if hz.LedgerROI != nil {
		snap.Requests = hz.LedgerROI.Requests
		snap.AdoptedRequests = hz.LedgerROI.AdoptedRequests
		snap.OrigTokens = hz.LedgerROI.ProxyFullOrigTokens
		snap.SavedTokens = hz.LedgerROI.AdoptedSavedTokens
		snap.SavingsRatePct = hz.LedgerROI.FullTrafficSavingsRatePct
		snap.PricingConfigured = hz.LedgerROI.PricingConfigured
		snap.NetSavedUSD = hz.LedgerROI.NetSavedUSD
	}
	if hz.GuardrailAlertsTotal > 0 || hz.LatestGuardrailAlert != nil || hz.HourlySpendUSD > 0 || hz.DailySpendUSD > 0 {
		snap.GuardrailsAvailable = true
		snap.GuardrailAlerts = hz.GuardrailAlertsTotal
		snap.LatestAlert = hz.LatestGuardrailAlert
		snap.HourlySpendUSD = hz.HourlySpendUSD
		snap.DailySpendUSD = hz.DailySpendUSD
		snap.HasGuardSpend = true
	}
	if hz.ActiveSessions > 0 || hz.SessionWatermarkAlerts > 0 {
		snap.ActiveSessions = hz.ActiveSessions
		snap.WatermarkAlerts = hz.SessionWatermarkAlerts
	}

	// Fan out authenticated management fetches concurrently AFTER HMAC proof succeeded.
	var (
		ledgerBytes []byte
		ledgerCode  int
		ledgerErr   error

		xrayBytes []byte
		xrayCode  int
		xrayErr   error

		logsBytes []byte
		logsCode  int
		logsErr   error

		guardBytes []byte
		guardCode  int
		guardErr   error

		sessionsBytes []byte
		sessionsCode  int
		sessionsErr   error
	)

	var wg sync.WaitGroup
	wg.Add(5)
	go func() {
		defer wg.Done()
		ledgerBytes, ledgerCode, ledgerErr = fetchVerifiedProxyLedgerRaw(verifiedAddr, rng, 20)
	}()
	go func() {
		defer wg.Done()
		xrayBytes, xrayCode, xrayErr = fetchVerifiedProxyXRayRaw(verifiedAddr, rng)
	}()
	go func() {
		defer wg.Done()
		logsBytes, logsCode, logsErr = fetchVerifiedTopJSON(verifiedAddr, fmt.Sprintf("/api/logs?limit=%d", topMaxRequestRows), 2<<20)
	}()
	go func() {
		defer wg.Done()
		guardBytes, guardCode, guardErr = fetchVerifiedTopJSON(verifiedAddr, "/api/guardrails", 256*1024)
	}()
	go func() {
		defer wg.Done()
		sessionsBytes, sessionsCode, sessionsErr = fetchVerifiedTopJSON(verifiedAddr, fmt.Sprintf("/api/sessions?range=%s", rng), 2<<20)
	}()
	wg.Wait()

	if ledgerCode == http.StatusUnauthorized || xrayCode == http.StatusUnauthorized || logsCode == http.StatusUnauthorized || guardCode == http.StatusUnauthorized || sessionsCode == http.StatusUnauthorized {
		snap.AuthRequired = true
	}

	if ledgerErr == nil {
		var led cliLedgerPayload
		if json.Unmarshal(ledgerBytes, &led) == nil {
			normalizeCLILedgerPayloadSlices(&led, rng)
			snap.Requests = led.ProxyActual.Requests
			snap.AdoptedRequests = led.ProxyActual.AdoptedRequests
			snap.OrigTokens = led.ProxyActual.TotalOrigTokens
			snap.SavedTokens = led.ProxyActual.SavedTokens
			snap.SavingsRatePct = led.ProxyActual.FullTrafficSavingsRatePct
			if snap.SavingsRatePct == 0 && snap.OrigTokens > 0 && snap.SavedTokens > 0 {
				snap.SavingsRatePct = telemetry.RoundPct(float64(snap.SavedTokens) * 100.0 / float64(snap.OrigTokens))
			}
			snap.DryRunSavedTokens = led.DryRunPotential.PotentialSavedTokens
			snap.DryRunSavingsRatePct = led.DryRunPotential.PotentialSavingsRatePct
			snap.PricingConfigured = led.Summary.PricingConfigured
			snap.NetSavedUSD = led.Summary.NetSavedUSD
		}
	}

	if xrayErr == nil {
		var rep telemetry.XRayReport
		if json.Unmarshal(xrayBytes, &rep) == nil {
			normalizeCLIXRayReport(&rep, rng)
			snap.XRayAvailable = true
			snap.ZombieMCPs = extractTopZombieMCPs(rep.MCPServers, topMaxZombieRows)
		}
	}

	if logsErr == nil {
		var lresp topLogsResponse
		if json.Unmarshal(logsBytes, &lresp) == nil {
			if len(lresp.Logs) > topMaxRequestRows {
				lresp.Logs = lresp.Logs[:topMaxRequestRows]
			}
			snap.RecentLogs = lresp.Logs
			applyLatencyFallbackFromLogs(&snap)
		}
	}

	// /api/guardrails is optional on older servers; merge cleanly if HTTP 200.
	if guardErr == nil && guardCode == http.StatusOK {
		var gresp topGuardrailsResponse
		if json.Unmarshal(guardBytes, &gresp) == nil {
			snap.GuardrailsAvailable = true
			snap.HourlySpendUSD = gresp.HourlySpendUSD
			snap.DailySpendUSD = gresp.DailySpendUSD
			snap.HasGuardSpend = true
			if gresp.AlertsTotal > snap.GuardrailAlerts {
				snap.GuardrailAlerts = gresp.AlertsTotal
			} else if gresp.AlertsTotal == 0 && len(gresp.RecentAlerts) == 0 {
				snap.GuardrailAlerts = 0
				snap.LatestAlert = nil
			}
			if len(gresp.RecentAlerts) > 0 {
				latest := pickLatestGuardrailAlert(gresp.RecentAlerts)
				snap.LatestAlert = &latest
				if snap.GuardrailAlerts == 0 {
					snap.GuardrailAlerts = int64(len(gresp.RecentAlerts))
				}
			}
		}
	}

	// /api/sessions is optional on older servers (404 tolerated cleanly); merge if HTTP 200.
	if sessionsErr == nil && sessionsCode == http.StatusOK {
		var srep telemetry.SessionReport
		if json.Unmarshal(sessionsBytes, &srep) == nil {
			normalizeCLISessionReport(&srep, rng)
			snap.SessionsAvailable = true
			snap.SessionsTotal = srep.SessionsTotal
			snap.ActiveSessions = srep.ActiveSessions
			snap.WatermarkAlerts = srep.WatermarkAlerts
			snap.TopSessions = extractTopSessions(srep.Sessions, topMaxSessionRows)
		}
	}

	finalizeTopRates(&snap)
	return snap
}

func populateTopOfflineFallback(snap *topSnapshot, rng string) {
	now := time.Now()
	// Offline cost ledger snapshot
	lPath := ledgerFilePath()
	if info, err := os.Lstat(lPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
		if store.Load(lPath) == nil {
			if rep, err := store.QueryReport(rng, now); err == nil {
				snap.Requests = rep.ProxyActual.Requests
				snap.AdoptedRequests = rep.ProxyActual.AdoptedRequests
				snap.OrigTokens = rep.ProxyActual.TotalOrigTokens
				snap.SavedTokens = rep.ProxyActual.SavedTokens
				snap.SavingsRatePct = rep.ProxyActual.FullTrafficSavingsRatePct
				snap.DryRunSavedTokens = rep.DryRunPotential.PotentialSavedTokens
				snap.DryRunSavingsRatePct = rep.DryRunPotential.PotentialSavingsRatePct
				snap.PricingConfigured = rep.NetSavings.PricingConfigured
				snap.NetSavedUSD = rep.NetSavings.NetSavedUSD
				if rep.ProxyActual.Requests > 0 || rep.DryRunPotential.Requests > 0 {
					snap.SourceNote = "已加载本地离线账本快照"
				}
			}
		}
	}
	// Offline X-Ray snapshot
	xPath := xraySnapshotFilePath()
	if xPath != "" {
		if info, err := os.Lstat(xPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			tracker := telemetry.NewXRayTracker(telemetry.DefaultMaxXRayEvents)
			if tracker.Load(xPath) == nil {
				rep := tracker.Snapshot(rng, now)
				normalizeCLIXRayReport(&rep, rng)
				snap.XRayAvailable = rep.RequestsAnalyzed > 0
				snap.ZombieMCPs = extractTopZombieMCPs(rep.MCPServers, topMaxZombieRows)
			}
		}
	}
	finalizeTopRates(snap)
}

func finalizeTopRates(snap *topSnapshot) {
	if snap.Requests > 0 {
		adopted := snap.AdoptedRequests
		if adopted > snap.Requests {
			adopted = snap.Requests
		}
		snap.AdoptedPct = telemetry.RoundPct(float64(adopted) * 100.0 / float64(snap.Requests))
	}
	if snap.SavingsRatePct == 0 && snap.OrigTokens > 0 && snap.SavedTokens > 0 {
		snap.SavingsRatePct = telemetry.RoundPct(float64(snap.SavedTokens) * 100.0 / float64(snap.OrigTokens))
	}
}

func applyLatencyFallbackFromLogs(snap *topSnapshot) {
	if len(snap.RecentLogs) == 0 {
		return
	}
	var samples []int64
	var sum int64
	for _, entry := range snap.RecentLogs {
		if entry.ElapsedMs > 0 {
			samples = append(samples, entry.ElapsedMs)
			sum += entry.ElapsedMs
		}
	}
	if len(samples) == 0 {
		return
	}
	if !snap.HasAvgLatency {
		snap.AvgLatencyMs = float64(sum) / float64(len(samples))
		snap.HasAvgLatency = true
	}
	if !snap.HasP95Latency {
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		idx := int(math.Ceil(0.95*float64(len(samples)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(samples) {
			idx = len(samples) - 1
		}
		snap.P95LatencyMs = uint64(samples[idx])
		snap.HasP95Latency = true
	}
}

func pickLatestGuardrailAlert(alerts []topGuardrailAlert) topGuardrailAlert {
	best := alerts[0]
	bestTS, bestOK := parseGuardrailAlertTime(best.Timestamp)
	for _, a := range alerts[1:] {
		ts, ok := parseGuardrailAlertTime(a.Timestamp)
		if ok && (!bestOK || ts.After(bestTS)) {
			best = a
			bestTS = ts
			bestOK = true
		}
	}
	return best
}

func parseGuardrailAlertTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func extractTopZombieMCPs(servers []telemetry.XRayMCPServer, limit int) []telemetry.XRayMCPServer {
	zombies := make([]telemetry.XRayMCPServer, 0, len(servers))
	for _, s := range servers {
		if s.IsZombie {
			zombies = append(zombies, s)
		}
	}
	sort.Slice(zombies, func(i, j int) bool {
		if zombies[i].AvgTokensPerTurn != zombies[j].AvgTokensPerTurn {
			return zombies[i].AvgTokensPerTurn > zombies[j].AvgTokensPerTurn
		}
		if zombies[i].WastedTokens != zombies[j].WastedTokens {
			return zombies[i].WastedTokens > zombies[j].WastedTokens
		}
		return zombies[i].Server < zombies[j].Server
	})
	if limit > 0 && len(zombies) > limit {
		zombies = zombies[:limit]
	}
	return zombies
}

func sessionWatermarkRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case telemetry.WatermarkCritical:
		return 2
	case telemetry.WatermarkWarn:
		return 1
	default:
		return 0
	}
}

func extractTopSessions(sessions []telemetry.SessionSummary, limit int) []telemetry.SessionSummary {
	if len(sessions) == 0 {
		return nil
	}
	ranked := make([]telemetry.SessionSummary, len(sessions))
	copy(ranked, sessions)
	sort.Slice(ranked, func(i, j int) bool {
		ri := sessionWatermarkRank(ranked[i].WatermarkLevel)
		rj := sessionWatermarkRank(ranked[j].WatermarkLevel)
		if ri != rj {
			return ri > rj
		}
		ti, okI := parseGuardrailAlertTime(ranked[i].LastSeenAt)
		tj, okJ := parseGuardrailAlertTime(ranked[j].LastSeenAt)
		if okI && okJ && !ti.Equal(tj) {
			return ti.After(tj)
		}
		if ranked[i].WindowUtilizationPct != ranked[j].WindowUtilizationPct {
			return ranked[i].WindowUtilizationPct > ranked[j].WindowUtilizationPct
		}
		return ranked[i].SessionID < ranked[j].SessionID
	})
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return ranked
}

// ==================== ANSI Dashboard Rendering & Width Clamping ====================

type topRenderOpts struct {
	Width     int
	Height    int
	Color     bool
	ASCIIOnly bool
	Once      bool
	StatusMsg string
}

type topStyle struct {
	color bool
}

func (s topStyle) wrap(code, text string) string {
	if !s.color || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s topStyle) bold(t string) string      { return s.wrap("1", t) }
func (s topStyle) dim(t string) string       { return s.wrap("2", t) }
func (s topStyle) green(t string) string     { return s.wrap("32", t) }
func (s topStyle) boldGreen(t string) string { return s.wrap("1;32", t) }
func (s topStyle) amber(t string) string     { return s.wrap("33", t) }
func (s topStyle) boldAmber(t string) string { return s.wrap("1;33", t) }
func (s topStyle) red(t string) string       { return s.wrap("31", t) }
func (s topStyle) boldRed(t string) string   { return s.wrap("1;31", t) }
func (s topStyle) cyan(t string) string      { return s.wrap("36", t) }
func (s topStyle) boldCyan(t string) string  { return s.wrap("1;36", t) }

func renderTopFrame(snap topSnapshot, opts topRenderOpts) string {
	width := opts.Width
	if width < minTopWidth {
		width = defaultTopWidth
	}
	height := opts.Height
	if height < minTopHeight {
		height = defaultTopHeight
	}

	st := topStyle{color: opts.Color}
	divChar := "─"
	okGlyph := "✓"
	warnGlyph := "▲"
	arrowGlyph := "→"
	if opts.ASCIIOnly {
		divChar = "-"
		okGlyph = "OK"
		warnGlyph = "!"
		arrowGlyph = "->"
	}
	divider := st.dim(strings.Repeat(divChar, width))

	lines := make([]string, 0, 28)
	addLine := func(s string) {
		lines = append(lines, clampANSILine(s, width))
	}

	// 1. Header Bar: BABEL TOP · v<ver> · <addr> · [ACTIVE|DRY-RUN|PASSTHROUGH] · Preset: <preset> · Range: [1h|24h|7d]
	ver := formatTopVersion(snap.Version)
	modeBadge := formatTopModeBadge(snap, st)
	presetLabel := sanitizeTopCell(firstNonEmpty(snap.Preset, "balanced"))
	if !snap.Online {
		presetLabel = "--"
	}
	rngBadge := "[" + firstNonEmpty(snap.Range, "24h") + "]"
	headerParts := []string{
		st.boldCyan("BABEL TOP"),
		st.dim(ver),
		sanitizeTopCell(snap.Addr),
		modeBadge,
		"Preset: " + presetLabel,
		"Range: " + st.bold(rngBadge),
	}
	if snap.Online && snap.CircuitState == "open" {
		headerParts = append(headerParts, st.boldRed("[CB:OPEN]"))
	}
	addLine(strings.Join(headerParts, " · "))
	addLine(divider)

	// 2. KPI Strip: Requests · Adopted % · Saved Tokens · Net USD ROI · Avg/P95 Latency · Guardrail Spend (1h/24h)
	kpiReq := fmt.Sprintf("Requests: %s", st.bold(formatXRayInt(snap.Requests)))
	kpiAdopted := fmt.Sprintf("Adopted: %s", st.bold(fmt.Sprintf("%.1f%% (%d)", snap.AdoptedPct, snap.AdoptedRequests)))
	kpiSaved := formatTopKPISaved(snap, st)
	kpiROI := formatTopKPIROI(snap, st)
	kpiLat := formatTopKPILatency(snap, st)
	kpiSpend := formatTopKPISpend(snap, st)

	if width >= 84 {
		col1 := width / 3
		col2 := width / 3
		addLine(padRightVisible(kpiReq, col1) + padRightVisible(kpiAdopted, col2) + kpiSaved)
		addLine(padRightVisible(kpiROI, col1) + padRightVisible(kpiLat, col2) + kpiSpend)
	} else {
		col := width / 2
		addLine(padRightVisible(kpiReq, col) + kpiAdopted)
		addLine(padRightVisible(kpiSaved, col) + kpiROI)
		addLine(padRightVisible(kpiLat, col) + kpiSpend)
	}
	addLine(divider)

	// 3. Guardrail Alerts Strip
	addLine(formatTopGuardrailStrip(snap, st, okGlyph, warnGlyph))
	if snap.AuthRequired {
		addLine(st.amber(warnGlyph + " 管理接口返回 HTTP 401：请导出与服务端一致的 BABEL_AUTH_TOKEN 以查看完整账本/日志/护栏"))
	}
	addLine(divider)

	// 4. Active Sessions & Context Watermark Strip (Top 3)
	for _, sLine := range formatTopSessionsStrip(snap, width, opts.ASCIIOnly, st) {
		addLine(sLine)
	}
	addLine(divider)

	// 5. Top Zombie MCP Servers (Top 4)
	addLine(st.bold(fmt.Sprintf("TOP ZOMBIE MCP SERVERS (Top %d · %s)", topMaxZombieRows, firstNonEmpty(snap.Range, "24h"))))
	if len(snap.ZombieMCPs) == 0 {
		if !snap.Online && !snap.XRayAvailable {
			addLine("  " + st.dim("离线模式 · 暂无本地 X-Ray 僵尸 MCP 数据"))
		} else if !snap.XRayAvailable {
			addLine("  " + st.dim("暂无 MCP 上下文透视数据"))
		} else {
			addLine("  " + st.green(okGlyph+" 无僵尸 MCP 服务（已定义工具均在活跃使用中）"))
		}
	} else {
		srvW := clampInt(width-46, 14, 30)
		addLine(st.dim(fmt.Sprintf("  %s  %s  %s  %s",
			padRightVisible("SERVER", srvW),
			padLeftVisible("UNUSED/DEF", 10),
			padLeftVisible("WASTED/TURN", 14),
			padLeftVisible("TOTAL WASTED", 12),
		)))
		for _, srv := range snap.ZombieMCPs {
			unused := srv.UnusedTools
			if unused == 0 && srv.DefinedTools > srv.CalledTools {
				unused = srv.DefinedTools - srv.CalledTools
			}
			srvName := truncateDisplayWidth(sanitizeTopCell(srv.Server), srvW, opts.ASCIIOnly)
			unusedStr := fmt.Sprintf("%d/%d", unused, srv.DefinedTools)
			perTurnStr := formatXRayInt(srv.AvgTokensPerTurn) + " tok"
			totalStr := formatXRayInt(srv.WastedTokens) + " tok"
			row := fmt.Sprintf("  %s  %s  %s  %s",
				st.amber(padRightVisible(srvName, srvW)),
				padLeftVisible(unusedStr, 10),
				st.boldAmber(padLeftVisible(perTurnStr, 14)),
				st.dim(padLeftVisible(totalStr, 12)),
			)
			addLine(row)
		}
	}
	addLine(divider)

	// 5. Recent Live Requests (up to 8; trimmed if interactive viewport is very short)
	maxReqRows := topMaxRequestRows
	if !opts.Once {
		remaining := height - len(lines) - 4 // section header + table header + footer divider + footer
		if remaining < 1 {
			remaining = 1
		}
		if remaining < maxReqRows {
			maxReqRows = remaining
		}
	}

	addLine(st.bold(fmt.Sprintf("RECENT LIVE REQUESTS (Latest %d)", topMaxRequestRows)))
	if !snap.Online {
		if snap.Unverified {
			addLine("  " + st.red(warnGlyph+" 端口 "+sanitizeTopCell(snap.Addr)+" 未通过 Babel 本地实例 HMAC 校验（拒绝发送鉴权凭据）"))
		} else {
			addLine("  " + st.dim("离线模式：未检测到运行中的 Babel 代理 ("+sanitizeTopCell(snap.Addr)+") · 运行 `babel serve` 启动实时监控"))
		}
		if snap.SourceNote != "" {
			addLine("  " + st.dim(snap.SourceNote))
		}
	} else if len(snap.RecentLogs) == 0 {
		addLine("  " + st.dim("暂无实时代理请求 · 请从客户端发送请求"))
	} else {
		timeW := 8
		protoW := 9
		savedW := 9
		statusW := 13
		rem := width - (2 + timeW + 1 + protoW + 1 + savedW + 1 + statusW + 2)
		if rem < 16 {
			rem = 16
		}
		modelW := rem / 2
		tagW := rem - modelW
		if modelW > 24 {
			tagW += modelW - 24
			modelW = 24
		}
		if tagW > 26 {
			tagW = 26
		}

		addLine(st.dim(fmt.Sprintf("  %s %s %s %s %s %s",
			padRightVisible("TIME", timeW),
			padRightVisible("PROTO", protoW),
			padRightVisible("MODEL", modelW),
			padRightVisible("TAG", tagW),
			padLeftVisible("SAVED", savedW),
			padRightVisible("STATUS", statusW),
		)))

		shown := snap.RecentLogs
		if len(shown) > maxReqRows {
			shown = shown[:maxReqRows]
		}
		for _, entry := range shown {
			tStr := formatTopLogTime(entry.Timestamp)
			protoStr := truncateDisplayWidth(sanitizeTopCell(firstNonEmpty(entry.Protocol, "-")), protoW, opts.ASCIIOnly)
			modelStr := truncateDisplayWidth(sanitizeTopCell(firstNonEmpty(entry.UpstreamModel, entry.Model, "-")), modelW, opts.ASCIIOnly)
			tagRaw, tagKind := formatTopLogTag(entry, arrowGlyph)
			tagStr := padRightVisible(truncateDisplayWidth(tagRaw, tagW, opts.ASCIIOnly), tagW)
			switch tagKind {
			case "guard":
				tagStr = st.boldRed(tagStr)
			case "translate":
				tagStr = st.cyan(tagStr)
			case "tier":
				tagStr = st.amber(tagStr)
			case "route":
				tagStr = st.dim(tagStr)
			default:
				tagStr = st.dim(tagStr)
			}
			savedText, savedPositive := formatTopLogSaved(entry)
			savedCell := padLeftVisible(truncateDisplayWidth(savedText, savedW, opts.ASCIIOnly), savedW)
			if savedPositive {
				savedCell = st.green(savedCell)
			} else {
				savedCell = st.dim(savedCell)
			}
			statusRaw, statusTone := formatTopLogStatus(entry)
			statusCell := padRightVisible(truncateDisplayWidth(statusRaw, statusW, opts.ASCIIOnly), statusW)
			switch statusTone {
			case "green":
				statusCell = st.green(statusCell)
			case "amber":
				statusCell = st.amber(statusCell)
			case "red":
				statusCell = st.red(statusCell)
			default:
				statusCell = st.dim(statusCell)
			}

			addLine(fmt.Sprintf("  %s %s %s %s %s %s",
				st.dim(padRightVisible(tStr, timeW)),
				padRightVisible(protoStr, protoW),
				padRightVisible(modelStr, modelW),
				tagStr,
				savedCell,
				statusCell,
			))
		}
	}

	// 6. Footer Controls
	addLine(divider)
	footerLeft := "[1/2/3] 窗口  [m] 切换模式  [r] 刷新  [q] 退出"
	footerRight := ""
	if strings.TrimSpace(opts.StatusMsg) != "" {
		footerRight = sanitizeTopCell(opts.StatusMsg)
	} else if !snap.FetchedAt.IsZero() {
		footerRight = "更新 " + snap.FetchedAt.Format("15:04:05")
	}
	leftW := displayWidth(footerLeft)
	rightW := displayWidth(footerRight)
	if footerRight != "" && leftW+2+rightW <= width {
		gap := width - leftW - rightW
		addLine(st.bold(footerLeft) + strings.Repeat(" ", gap) + st.dim(footerRight))
	} else {
		addLine(st.bold(footerLeft))
	}

	return strings.Join(lines, "\n") + "\n"
}

func formatTopVersion(raw string) string {
	v := sanitizeTopCell(raw)
	if v == "" {
		return "v?"
	}
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return "v" + v[1:]
	}
	return "v" + v
}

func formatTopModeBadge(snap topSnapshot, st topStyle) string {
	if !snap.Online {
		if snap.Unverified {
			return st.boldRed("[UNVERIFIED]")
		}
		return st.boldRed("[OFFLINE]")
	}
	switch strings.ToLower(strings.TrimSpace(snap.ProxyMode)) {
	case "dry_run":
		return st.boldAmber("[DRY-RUN]")
	case "passthrough":
		return st.dim("[PASSTHROUGH]")
	default:
		return st.boldGreen("[ACTIVE]")
	}
}

func formatTopKPISaved(snap topSnapshot, st topStyle) string {
	if snap.ProxyMode == "dry_run" && snap.SavedTokens == 0 && snap.DryRunSavedTokens > 0 {
		return fmt.Sprintf("Saved: %s", st.boldAmber(fmt.Sprintf("Dry -%s (%.1f%%)", formatCompactTokens(snap.DryRunSavedTokens), snap.DryRunSavingsRatePct)))
	}
	if snap.SavedTokens > 0 {
		return fmt.Sprintf("Saved: %s", st.boldGreen(fmt.Sprintf("-%s (%.1f%%)", formatCompactTokens(snap.SavedTokens), snap.SavingsRatePct)))
	}
	return fmt.Sprintf("Saved: %s", st.dim("0 tok (0.0%)"))
}

func formatTopKPIROI(snap topSnapshot, st topStyle) string {
	if !snap.PricingConfigured {
		return "Net ROI: " + st.dim("-- (unpriced)")
	}
	if math.IsNaN(snap.NetSavedUSD) || math.IsInf(snap.NetSavedUSD, 0) {
		return "Net ROI: " + st.dim("--")
	}
	formatted := fmt.Sprintf("$%+.4f", snap.NetSavedUSD)
	if snap.NetSavedUSD >= 0 {
		return "Net ROI: " + st.boldGreen(formatted)
	}
	return "Net ROI: " + st.boldRed(formatted)
}

func formatTopKPILatency(snap topSnapshot, st topStyle) string {
	if !snap.HasAvgLatency && !snap.HasP95Latency {
		return "Avg/P95: " + st.dim("--")
	}
	avgPart := "--"
	if snap.HasAvgLatency {
		avgPart = fmt.Sprintf("%.0fms", snap.AvgLatencyMs)
	}
	p95Part := "--"
	if snap.HasP95Latency {
		p95Part = fmt.Sprintf("%dms", snap.P95LatencyMs)
	}
	return fmt.Sprintf("Avg/P95: %s / %s", st.bold(avgPart), st.bold(p95Part))
}

func formatTopKPISpend(snap topSnapshot, st topStyle) string {
	if !snap.HasGuardSpend {
		return "Guard Spend: " + st.dim("--")
	}
	return fmt.Sprintf("Guard Spend: %s", st.bold(fmt.Sprintf("$%.2f/1h · $%.2f/24h", snap.HourlySpendUSD, snap.DailySpendUSD)))
}

func formatTopGuardrailStrip(snap topSnapshot, st topStyle, okGlyph, warnGlyph string) string {
	if snap.GuardrailAlerts > 0 || snap.LatestAlert != nil {
		count := snap.GuardrailAlerts
		if count <= 0 {
			count = 1
		}
		sev := "WARN"
		isBlocked := false
		kind := "guardrail"
		model := ""
		detail := ""
		if snap.LatestAlert != nil {
			if rawSev := strings.ToLower(strings.TrimSpace(snap.LatestAlert.Severity)); rawSev == "blocked" || rawSev == "block" {
				sev = "BLOCKED"
				isBlocked = true
			} else if rawSev != "" {
				sev = strings.ToUpper(sanitizeTopCell(rawSev))
			}
			if k := sanitizeTopCell(snap.LatestAlert.Kind); k != "" {
				kind = k
			}
			model = sanitizeTopCell(snap.LatestAlert.Model)
			detail = sanitizeTopCell(snap.LatestAlert.Detail)
		}
		parts := []string{fmt.Sprintf("%s 护栏告警 (%d)", warnGlyph, count), "[" + sev + "] " + kind}
		if model != "" {
			parts = append(parts, model)
		}
		if detail != "" {
			parts = append(parts, detail)
		}
		msg := strings.Join(parts, " · ")
		if isBlocked {
			return st.boldRed(msg)
		}
		return st.boldAmber(msg)
	}
	return st.green(okGlyph + " 护栏正常 · 无死循环/超预算告警")
}

func formatTopSessionsStrip(snap topSnapshot, width int, asciiOnly bool, st topStyle) []string {
	title := st.bold("ACTIVE SESSIONS & CONTEXT WATERMARK")
	if len(snap.TopSessions) == 0 {
		if !snap.Online {
			return []string{title + " · " + st.dim("离线模式 · 暂无实时会话")}
		}
		if !snap.SessionsAvailable && snap.ActiveSessions > 0 {
			alertStr := fmt.Sprintf("Alerts: %d", snap.WatermarkAlerts)
			if snap.WatermarkAlerts > 0 {
				alertStr = st.boldAmber(alertStr)
			}
			return []string{fmt.Sprintf("%s · Active: %s · %s", title, st.bold(strconv.Itoa(snap.ActiveSessions)), alertStr)}
		}
		if !snap.SessionsAvailable {
			return []string{title + " · " + st.dim("暂无会话水位数据")}
		}
		return []string{title + " · " + st.dim("暂无活跃会话 ("+firstNonEmpty(snap.Range, "24h")+")")}
	}

	alertsLabel := fmt.Sprintf("Alerts: %d", snap.WatermarkAlerts)
	if snap.WatermarkAlerts > 0 {
		hasCrit := false
		for _, s := range snap.TopSessions {
			if strings.EqualFold(strings.TrimSpace(s.WatermarkLevel), telemetry.WatermarkCritical) {
				hasCrit = true
				break
			}
		}
		if hasCrit {
			alertsLabel = st.boldRed(alertsLabel)
		} else {
			alertsLabel = st.boldAmber(alertsLabel)
		}
	} else {
		alertsLabel = st.dim(alertsLabel)
	}

	header := fmt.Sprintf("%s (Active: %s · %s · Top %d)",
		title,
		st.bold(strconv.Itoa(snap.ActiveSessions)),
		alertsLabel,
		topMaxSessionRows,
	)

	shown := snap.TopSessions
	if len(shown) > topMaxSessionRows {
		shown = shown[:topMaxSessionRows]
	}

	out := make([]string, 0, 1+len(shown))
	out = append(out, header)
	for _, s := range shown {
		lvl := strings.ToLower(strings.TrimSpace(s.WatermarkLevel))
		var badge string
		switch lvl {
		case telemetry.WatermarkCritical:
			badge = st.boldRed("[CRIT]")
		case telemetry.WatermarkWarn:
			badge = st.boldAmber("[WARN]")
		default:
			badge = st.green("[OK]  ")
		}

		client := sanitizeTopCell(firstNonEmpty(s.ClientName, s.Protocol, "session"))
		model := sanitizeTopCell(firstNonEmpty(s.Model, "-"))
		sid := sanitizeTopCell(s.SessionID)
		labelRaw := client + " · " + model
		if client == "" || client == "-" {
			labelRaw = firstNonEmpty(sid, model, "session")
		}

		utilRaw := fmt.Sprintf("%5.1f%%", s.WindowUtilizationPct)
		var utilStyled string
		switch lvl {
		case telemetry.WatermarkCritical:
			utilStyled = st.boldRed(utilRaw)
		case telemetry.WatermarkWarn:
			utilStyled = st.boldAmber(utilRaw)
		default:
			utilStyled = st.green(utilRaw)
		}

		remRaw := "-- left"
		if s.EstimatedTurnsRemaining > 99 {
			remRaw = ">99t left"
		} else if s.EstimatedTurnsRemaining >= 0 {
			remRaw = fmt.Sprintf("~%dt left", s.EstimatedTurnsRemaining)
		}
		remStyled := st.dim(padLeftVisible(remRaw, 9))
		if s.EstimatedTurnsRemaining >= 0 && s.EstimatedTurnsRemaining <= 2 {
			remStyled = st.boldRed(padLeftVisible(remRaw, 9))
		} else if s.EstimatedTurnsRemaining >= 0 && s.EstimatedTurnsRemaining <= 5 {
			remStyled = st.boldAmber(padLeftVisible(remRaw, 9))
		}

		switch {
		case width >= 84:
			ctxStr := formatCompactTokensShort(s.LatestContextTokens) + "/" + formatCompactTokensShort(s.ContextWindowTokens)
			bar := renderContextUtilBar(s.WindowUtilizationPct, 8, asciiOnly)
			// Fixed cols: "  " (2) + badge (6) + " " (1) + "  " (2) + bar (10) + " " (1) + util (6) + " " (1) + ctx (14) + "  " (2) + rem (9) = 54
			labelW := clampInt(width-54, 14, 34)
			labelCell := padRightVisible(truncateDisplayWidth(labelRaw, labelW, asciiOnly), labelW)
			out = append(out, fmt.Sprintf("  %s %s  %s %s %s  %s",
				badge,
				labelCell,
				st.dim(bar),
				utilStyled,
				st.dim(padLeftVisible(ctxStr, 14)),
				remStyled,
			))
		case width >= 64:
			bar := renderContextUtilBar(s.WindowUtilizationPct, 6, asciiOnly)
			// Fixed cols: "  " (2) + badge (6) + " " (1) + "  " (2) + bar (8) + " " (1) + util (6) + "  " (2) + rem (9) = 37
			labelW := clampInt(width-37, 12, 28)
			labelCell := padRightVisible(truncateDisplayWidth(labelRaw, labelW, asciiOnly), labelW)
			out = append(out, fmt.Sprintf("  %s %s  %s %s  %s",
				badge,
				labelCell,
				st.dim(bar),
				utilStyled,
				remStyled,
			))
		default:
			// Narrow terminal (<64 cols): badge + label + util% + turns left.
			// Fixed cols: "  " (2) + badge (6) + " " (1) + " " (1) + util (6) + " " (1) + rem (9) = 26
			labelW := clampInt(width-26, 8, 24)
			labelCell := padRightVisible(truncateDisplayWidth(labelRaw, labelW, asciiOnly), labelW)
			out = append(out, fmt.Sprintf("  %s %s %s %s",
				badge,
				labelCell,
				utilStyled,
				remStyled,
			))
		}
	}
	return out
}

func formatTopLogTime(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "--:--:--"
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.Local().Format("15:04:05")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Local().Format("15:04:05")
	}
	if idx := strings.IndexByte(s, 'T'); idx >= 0 && len(s) >= idx+9 {
		return sanitizeTopCell(s[idx+1 : idx+9])
	}
	if len(s) >= 8 {
		return sanitizeTopCell(s[len(s)-8:])
	}
	return sanitizeTopCell(s)
}

func formatTopLogTag(entry topLogEntry, arrowGlyph string) (string, string) {
	if g := sanitizeTopCell(entry.GuardAlert); g != "" {
		return "guard:" + g, "guard"
	}
	if tr := sanitizeTopCell(entry.TranslatedProtocol); tr != "" {
		tr = strings.ReplaceAll(tr, "->", arrowGlyph)
		return tr, "translate"
	}
	if tier := sanitizeTopCell(entry.TierRouted); tier != "" {
		if idx := strings.Index(tier, "->"); idx >= 0 && idx+2 < len(tier) {
			return "tier:" + tier[idx+2:], "tier"
		}
		return "tier:" + tier, "tier"
	}
	if rt := sanitizeTopCell(entry.UpstreamRoute); rt != "" {
		return "route:" + rt, "route"
	}
	return "-", "none"
}

func formatTopLogSaved(entry topLogEntry) (string, bool) {
	saved := entry.SavedTokens
	if entry.Metering != nil && entry.Metering.SavedTokens != 0 {
		saved = entry.Metering.SavedTokens
	}
	if saved > 0 {
		if entry.Mode == "dry_run" {
			return "Dry -" + formatXRayInt(saved), false
		}
		return "-" + formatXRayInt(saved), true
	}
	return "0", false
}

func formatTopLogStatus(entry topLogEntry) (string, string) {
	codePrefix := ""
	if entry.UpstreamStatus > 0 {
		codePrefix = strconv.Itoa(entry.UpstreamStatus) + " "
	}
	dec := strings.ToLower(strings.TrimSpace(entry.Decision))
	reason := strings.ToLower(strings.TrimSpace(entry.ReasonCode))

	if entry.UpstreamStatus >= 400 || dec == "blocked" || strings.Contains(reason, "error") {
		defaultLbl := "error"
		if entry.GuardAlert != "" && entry.UpstreamStatus == http.StatusTooManyRequests {
			defaultLbl = "blocked"
		}
		label := firstNonEmpty(sanitizeTopCell(entry.Decision), defaultLbl)
		return codePrefix + label, "red"
	}
	if entry.Mode == "dry_run" || dec == "dry-run-hit" || reason == "dry_run" {
		return codePrefix + "dry-run", "amber"
	}
	if dec == "adopted" || dec == "local" || dec == "cache" || dec == "compiled" || strings.HasPrefix(reason, "adopted") {
		return codePrefix + "adopted", "green"
	}
	if dec != "" {
		return codePrefix + sanitizeTopCell(dec), "dim"
	}
	if entry.UpstreamStatus >= 200 && entry.UpstreamStatus < 300 {
		return codePrefix + "ok", "green"
	}
	return "passthrough", "dim"
}

// ==================== ANSI-Safe Sanitization & Unicode Display Width ====================

// sanitizeTopCell strips ANSI CSI/OSC sequences, secrets, and C0/C1 control chars so untrusted
// fields can never corrupt terminal layout or inject escape sequences.
func sanitizeTopCell(raw string) string {
	s := redactSecrets(redactURLQuerySecret(raw))
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i++
			if i < len(s) && s[i] == '[' {
				i++
				for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
					i++
				}
				if i < len(s) {
					i++
				}
				continue
			}
			if i < len(s) && s[i] == ']' {
				i++
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
				continue
			}
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && sz == 1 {
			i++
			continue
		}
		i += sz
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			if r == '\n' || r == '\r' || r == '\t' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
}

func runeDisplayWidth(r rune) int {
	if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	// East Asian Wide & Fullwidth ranges (CJK, Hangul, Kana, fullwidth punctuation).
	switch {
	case r >= 0x1100 && r <= 0x115F,
		r == 0x2329 || r == 0x232A,
		r >= 0x2E80 && r <= 0x303E,
		r >= 0x3040 && r <= 0xA4CF,
		r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE10 && r <= 0xFE19,
		r >= 0xFE30 && r <= 0xFE6F,
		r >= 0xFF00 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1FAFF,
		r >= 0x20000 && r <= 0x3FFFD:
		return 2
	default:
		return 1
	}
}

// displayWidth computes the visible terminal column width of s, ignoring ANSI CSI SGR escapes.
func displayWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		w += runeDisplayWidth(r)
	}
	return w
}

// clampANSILine clamps a possibly ANSI-styled single line to at most maxWidth visible columns,
// preserving valid UTF-8 and closing any open ANSI SGR escape cleanly.
func clampANSILine(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if displayWidth(s) <= maxWidth {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	cur := 0
	hasANSI := false
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			start := i
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			if i < len(s) {
				i++
			}
			b.WriteString(s[start:i])
			hasANSI = true
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		rw := runeDisplayWidth(r)
		if cur+rw > maxWidth {
			break
		}
		b.WriteString(s[i : i+sz])
		cur += rw
		i += sz
	}
	if hasANSI {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

func truncateDisplayWidth(s string, maxWidth int, asciiOnly bool) string {
	if maxWidth <= 0 {
		return ""
	}
	if displayWidth(s) <= maxWidth {
		return s
	}
	if asciiOnly {
		if maxWidth <= 3 {
			return clampANSILine(s, maxWidth)
		}
		return clampANSILine(s, maxWidth-3) + "..."
	}
	if maxWidth == 1 {
		return clampANSILine(s, 1)
	}
	return clampANSILine(s, maxWidth-1) + "…"
}

func padRightVisible(s string, width int) string {
	s = clampANSILine(s, width)
	w := displayWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

func padLeftVisible(s string, width int) string {
	s = clampANSILine(s, width)
	w := displayWidth(s)
	if w >= width {
		return s
	}
	return strings.Repeat(" ", width-w) + s
}
