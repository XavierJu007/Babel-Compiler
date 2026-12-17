package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type installCommandReport struct {
	OK                  bool                 `json:"ok"`
	Mode                string               `json:"mode"` // "install" | "refresh"
	ServeAddr           string               `json:"serve_addr"`
	StatePath           string               `json:"state_path"`
	Results             []targetActionResult `json:"results"`
	SavedBabelUpstreams []backedUpUpstream   `json:"saved_babel_upstreams,omitempty"`
	DaemonRunning       bool                 `json:"daemon_running"`
	DaemonAddr          string               `json:"daemon_addr,omitempty"`
	DaemonPID           int                  `json:"daemon_pid,omitempty"`
	Notices             []string             `json:"notices,omitempty"`
	Warnings            []string             `json:"warnings,omitempty"`
}

type cliBinaryRemovalReport struct {
	Status string `json:"status"` // "kept" | "removed" | "package_manager" | "source_checkout" | "manual_required"
	Path   string `json:"path,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

type uninstallCommandReport struct {
	OK        bool                    `json:"ok"`
	StatePath string                  `json:"state_path"`
	Results   []targetActionResult    `json:"results"`
	CLIBinary *cliBinaryRemovalReport `json:"cli_binary,omitempty"`
	Warnings  []string                `json:"warnings,omitempty"`
}

func resolveInstallServeAddr(raw string, explicit bool) (string, error) {
	candidate := strings.TrimSpace(raw)
	if !explicit && candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR"))
	}
	if candidate == "" {
		candidate = defaultInstallServeAddr
	}
	if containsASCIIControl(candidate) {
		return "", fmt.Errorf(cliText("--serve 包含非法控制字符", "--serve contains illegal control characters"))
	}
	dialAddr, _, err := localProbeAddress(candidate)
	if err != nil {
		return "", err
	}
	return dialAddr, nil
}

func resolveInstallBabelBin() string {
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && strings.TrimSpace(resolved) != "" {
			return resolved
		}
		return exe
	}
	return "babel"
}

func newDefaultInstallContext(serveAddr string) (installContext, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return installContext{}, fmt.Errorf(cliText("无法获取用户主目录: %v", "cannot resolve user home directory: %v"), err)
	}
	return installContext{
		HomeDir:    home,
		ServeAddr:  serveAddr,
		BabelBin:   resolveInstallBabelBin(),
		RuntimeDir: filepath.Join(home, ".babel_runtime"),
		Env:        os.Getenv,
	}, nil
}

func validTargetIDList() string {
	targets := allAgentTargets()
	ids := make([]string, len(targets))
	for i, t := range targets {
		ids[i] = t.ID()
	}
	return strings.Join(ids, ", ")
}

func parseInstallTargetsFlag(spec string, ctx installContext, mcpFlag bool) (selected []agentTarget, notices []string, err error) {
	norm := strings.ToLower(strings.TrimSpace(spec))
	if norm == "" || norm == "auto" {
		for _, t := range allAgentTargets() {
			det := t.Detect(ctx)
			if !det.Installed {
				continue
			}
			if isOptInTarget(t) {
				continue
			}
			if !t.SupportsProxy() && !mcpFlag {
				if t.ID() == "cursor" {
					notices = append(notices, cliText(
						"检测到 Cursor：由于 Cursor 通过云端路由自定义 Base URL，无法访问本机 127.0.0.1，已跳过代理注入（如需 MCP 工具请运行 `babel install --target cursor --mcp`）。",
						"Detected Cursor: Cursor routes custom base URLs through Cursor cloud and cannot reach 127.0.0.1; skipped proxy wiring (run `babel install --target cursor --mcp` for MCP).",
					))
				}
				continue
			}
			selected = append(selected, t)
		}
		return selected, notices, nil
	}
	if norm == "all" {
		return allAgentTargets(), nil, nil
	}
	seen := make(map[string]bool)
	for _, part := range strings.Split(norm, ",") {
		id := strings.TrimSpace(part)
		if id == "" {
			continue
		}
		if seen[id] {
			continue
		}
		t, ok := findAgentTarget(id)
		if !ok {
			return nil, nil, fmt.Errorf(
				cliText("未知目标 %q（可选: auto, all, %s）", "unknown target %q (available: auto, all, %s)"),
				id, validTargetIDList(),
			)
		}
		seen[id] = true
		selected = append(selected, t)
	}
	if len(selected) == 0 {
		return nil, nil, fmt.Errorf(
			cliText("--target 不能为空（可选: auto, all, %s）", "--target cannot be empty (available: auto, all, %s)"),
			validTargetIDList(),
		)
	}
	return selected, nil, nil
}

func sameCanonicalBaseURL(a, b string) bool {
	na := strings.TrimRight(strings.TrimSpace(a), "/")
	nb := strings.TrimRight(strings.TrimSpace(b), "/")
	return na != "" && strings.EqualFold(na, nb)
}

func officialUpstreamForProtocol(proto string) string {
	switch proto {
	case "anthropic":
		return officialAnthropicUpstream
	case "openai":
		return officialOpenAIUpstream
	case "gemini":
		return officialGeminiUpstream
	default:
		return ""
	}
}

func shouldSeedBabelUpstream(existing, candidate, officialDefault string) bool {
	if strings.TrimSpace(existing) == "" {
		return true
	}
	if officialDefault != "" &&
		sameCanonicalBaseURL(existing, officialDefault) &&
		!sameCanonicalBaseURL(candidate, officialDefault) {
		return true
	}
	return false
}

func persistBackedUpUpstreamsToConfig(backedUp []backedUpUpstream) ([]backedUpUpstream, []string, error) {
	if len(backedUp) == 0 {
		return nil, nil, nil
	}
	cfg, err := loadConfigForWrite()
	if err != nil {
		return nil, nil, err
	}
	prof := getActiveProfile(cfg, "")
	if prof.Name == "" {
		prof.Name = "default"
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}

	var saved []backedUpUpstream
	savedIdxByProto := make(map[string]int)
	var notices []string
	seenNotice := make(map[string]bool)

	applyProto := func(proto, candidate string, field *string) {
		official := officialUpstreamForProtocol(proto)
		existing := strings.TrimSpace(*field)
		if shouldSeedBabelUpstream(existing, candidate, official) {
			*field = candidate
			item := backedUpUpstream{Protocol: proto, URL: sanitizeURLCredentialsForDisplay(candidate)}
			if idx, ok := savedIdxByProto[proto]; ok {
				saved[idx] = item
			} else {
				savedIdxByProto[proto] = len(saved)
				saved = append(saved, item)
			}
			return
		}
		if official != "" &&
			!sameCanonicalBaseURL(candidate, official) &&
			!sameCanonicalBaseURL(existing, candidate) {
			noticeKey := proto + "|" + existing + "|" + candidate
			if !seenNotice[noticeKey] {
				seenNotice[noticeKey] = true
				notices = append(notices, fmt.Sprintf(
					cliText(
						"Babel 配置已包含自定义 %s 上游 (%s)，已保留未覆盖；Agent 原配置 (%s) 已备份到 install-state.json。",
						"Babel config already has a custom %s upstream (%s); kept it unchanged (previous agent URL %s is backed up in install-state.json).",
					),
					proto, sanitizeURLCredentialsForDisplay(existing), sanitizeURLCredentialsForDisplay(candidate),
				))
			}
		}
	}

	for _, b := range backedUp {
		u := strings.TrimSpace(b.URL)
		if u == "" || isLoopbackURL(u) {
			continue
		}
		if err := validateOutboundURL(u); err != nil {
			continue
		}
		switch b.Protocol {
		case "anthropic":
			applyProto("anthropic", u, &prof.UpstreamAnthropic)
		case "openai":
			applyProto("openai", u, &prof.UpstreamOpenAI)
		case "gemini":
			applyProto("gemini", u, &prof.UpstreamGemini)
		}
	}
	if len(saved) == 0 {
		return nil, notices, nil
	}
	cfg.Profiles[prof.Name] = prof
	if strings.TrimSpace(cfg.ActiveProfile) == "" {
		cfg.ActiveProfile = prof.Name
	}
	if err := writeConfigFile(cfg); err != nil {
		return nil, notices, err
	}
	return saved, notices, nil
}

func sanitizeBackedUpUpstreamsForDisplay(items []backedUpUpstream) []backedUpUpstream {
	if len(items) == 0 {
		return items
	}
	out := make([]backedUpUpstream, len(items))
	for i, item := range items {
		out[i] = backedUpUpstream{
			Protocol: item.Protocol,
			URL:      sanitizeURLCredentialsForDisplay(item.URL),
		}
	}
	return out
}

func mergeSavedUpstreams(dst, src []backedUpUpstream) []backedUpUpstream {
	for _, item := range src {
		replaced := false
		for i := range dst {
			if dst[i].Protocol == item.Protocol {
				dst[i] = item
				replaced = true
				break
			}
		}
		if !replaced {
			dst = append(dst, item)
		}
	}
	return dst
}

func acquireInstallStateLock(homeDir string) (func(), error) {
	lockPath := filepath.Join(homeDir, ".babel_runtime", ".install-state.lock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		lock, owner, ok := acquireStateDirLock(lockPath, "babel-install", "")
		if ok {
			return lock.Release, nil
		}
		if time.Now().After(deadline) {
			if owner.PID > 0 {
				return nil, fmt.Errorf(
					cliText("另一个 babel install/uninstall 进程 (PID %d) 正在修改安装状态，请稍后重试", "another babel install/uninstall process (PID %d) holds the install state lock; retry shortly"),
					owner.PID,
				)
			}
			return nil, fmt.Errorf(cliText("无法获取安装状态锁 (%s)", "failed to acquire install state lock (%s)"), lockPath)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func daemonMatchesServeAddr(daemonAddr, targetServeAddr string) bool {
	dHost, dPort, dErr := net.SplitHostPort(strings.TrimSpace(daemonAddr))
	tHost, tPort, tErr := net.SplitHostPort(strings.TrimSpace(targetServeAddr))
	if dErr != nil || tErr != nil || dPort != tPort {
		return false
	}
	if strings.EqualFold(dHost, tHost) {
		return true
	}
	dIP := net.ParseIP(dHost)
	tIP := net.ParseIP(tHost)
	dIsLocalhost := strings.EqualFold(dHost, "localhost")
	tIsLocalhost := strings.EqualFold(tHost, "localhost")

	// Wildcard listeners: 0.0.0.0 serves IPv4 (and localhost); :: serves IPv6/IPv4 (dual-stack) and localhost.
	if dIP != nil && dIP.IsUnspecified() {
		if dIP.To4() != nil {
			return tIsLocalhost || (tIP != nil && tIP.To4() != nil)
		}
		return tIsLocalhost || tIP != nil
	}
	// localhost resolves to loopback, so allow matching loopback listeners on either family.
	if dIsLocalhost && (tIP != nil && tIP.IsLoopback()) {
		return true
	}
	if tIsLocalhost && (dIP != nil && dIP.IsLoopback()) {
		return true
	}
	// Explicit IPv4/IPv6 loopback addresses must match exactly (e.g. 127.0.0.1 != ::1, 127.0.0.1 != 127.0.0.2).
	if dIP != nil && tIP != nil && dIP.IsLoopback() && tIP.IsLoopback() {
		return dIP.Equal(tIP)
	}
	return false
}

func findLiveDaemonForServeAddr(serveAddr string) (daemonInstanceInfo, bool) {
	daemons := discoverLiveDaemons(version)
	for _, d := range daemons {
		if !d.Alive {
			continue
		}
		if daemonMatchesServeAddr(d.Addr, serveAddr) {
			return d, true
		}
	}
	return daemonInstanceInfo{}, false
}

func promptConfirmYesNo(r *bufio.Reader, out io.Writer, prompt string, defaultYes bool) bool {
	hint := "[y/N]"
	if defaultYes {
		hint = "[Y/n]"
	}
	fmt.Fprintf(out, "%s %s ", prompt, hint)
	line, err := r.ReadString('\n')
	if err != nil && len(line) == 0 {
		return defaultYes
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans == "" {
		return defaultYes
	}
	return ans == "y" || ans == "yes"
}

func printInstallUsage(w io.Writer) {
	fmt.Fprint(w, cliText(
		`用法: babel install [选项]

将已安装的编程 Agent（Claude Code / Codex CLI / Gemini CLI / OpenCode / Shell / Cursor）接入本地 Babel 透明代理与可选 MCP 服务。
所有修改均在 ~/.babel_runtime/install-state.json 中保留原始配置备份，可通过 babel uninstall 完整还原。

选项:
  --target <auto|all|csv>   选择接入目标（默认 auto；可选: claude, codex, gemini, opencode, shell, cursor）
  --mcp                     同时注册 Babel MCP 服务器（babel mcp）
  --proxy-only              仅接入透明代理地址（默认）
  --serve <addr>            Babel 本地代理监听地址（默认 127.0.0.1:8080）
  --refresh                 仅刷新 ~/.babel_runtime/install-state.json 中已配置的目标
  --print-config <id>       仅向 stdout 打印目标配置片段，不写任何文件
  --yes, -y                 非交互自动确认
  --json                    以 JSON 格式输出结果
  -h, --help                显示帮助信息
`,
		`Usage: babel install [options]

Wire installed coding agents (Claude Code / Codex CLI / Gemini CLI / OpenCode / Shell / Cursor) to Babel's local transparent proxy and optional MCP server.
Every overwritten upstream URL is backed up in ~/.babel_runtime/install-state.json and cleanly restored by `+"`babel uninstall`"+`.

Options:
  --target <auto|all|csv>   Targets to configure (default: auto; ids: claude, codex, gemini, opencode, shell, cursor)
  --mcp                     Also register Babel MCP server (babel mcp)
  --proxy-only              Wire transparent proxy base URL only (default)
  --serve <addr>            Local Babel proxy address (default: 127.0.0.1:8080)
  --refresh                 Refresh only targets already recorded in ~/.babel_runtime/install-state.json
  --print-config <id>       Print config snippet for <id> to stdout with zero filesystem writes
  --yes, -y                 Skip interactive confirmation
  --json                    Emit structured JSON to stdout
  -h, --help                Show help
`,
	))
}

func printUninstallUsage(w io.Writer) {
	fmt.Fprint(w, cliText(
		`用法: babel uninstall [选项]

安全还原由 babel install 修改的 Agent 配置（恢复原中转站/上游 URL 或删除新增字段），清理 MCP 配置与状态记录。

选项:
  --target <all|csv>        选择卸载目标（默认 all；可选: claude, codex, gemini, opencode, shell, cursor）
  --keep-cli                保留 babel 可执行文件本身，仅解除 Agent 配置接入
  --yes, -y                 非交互自动确认
  --json                    以 JSON 格式输出结果
  -h, --help                显示帮助信息
`,
		`Usage: babel uninstall [options]

Cleanly restore agent configurations modified by `+"`babel install`"+` (restoring backed-up relay URLs or removing Babel-added keys, MCP entries, and marker blocks).

Options:
  --target <all|csv>        Targets to uninstall (default: all; ids: claude, codex, gemini, opencode, shell, cursor)
  --keep-cli                Keep the babel CLI binary; only unwire agent configurations
  --yes, -y                 Skip interactive confirmation
  --json                    Emit structured JSON to stdout
  -h, --help                Show help
`,
	))
}

// runInstallCommand executes `babel install`.
func runInstallCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			printInstallUsage(stdout)
			return 0
		}
	}

	fs := flag.NewFlagSet("babel install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetFlag := fs.String("target", "auto", "auto | all | csv")
	mcpFlag := fs.Bool("mcp", false, "also install MCP server entry")
	proxyOnlyFlag := fs.Bool("proxy-only", false, "wire proxy base URL only")
	yesFlag := fs.Bool("yes", false, "non-interactive confirmation")
	fs.BoolVar(yesFlag, "y", false, "non-interactive confirmation")
	printConfigID := fs.String("print-config", "", "print config snippet without writing files")
	refreshFlag := fs.Bool("refresh", false, "refresh already-configured targets only")
	serveFlag := fs.String("serve", "", "local Babel proxy address")
	jsonOut := fs.Bool("json", false, "JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printInstallUsage(stdout)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel install 不接受多余位置参数", "unexpected positional arguments"), fs.Args())
		return 2
	}

	explicitServe := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "serve" {
			explicitServe = true
		}
	})

	if *mcpFlag && *proxyOnlyFlag {
		return writeCLIError(stderr, stdout, *jsonOut, cliText(
			"--mcp 与 --proxy-only 不能同时指定",
			"--mcp and --proxy-only cannot be used together",
		))
	}

	serveAddr, err := resolveInstallServeAddr(*serveFlag, explicitServe)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}
	ctx, err := newDefaultInstallContext(serveAddr)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}

	// --print-config <id>: strictly read-only, zero filesystem writes!
	if pid := strings.TrimSpace(*printConfigID); pid != "" {
		t, ok := findAgentTarget(pid)
		if !ok {
			fmt.Fprintf(stderr, "[Error] %s\n", fmt.Sprintf(
				cliText("未知目标 %q（可选: %s）", "unknown target %q (available: %s)"),
				pid, validTargetIDList(),
			))
			return 2
		}
		snippet := t.PrintConfig(ctx, installOpts{
			Proxy: t.SupportsProxy(),
			MCP:   *mcpFlag || !t.SupportsProxy(),
		})
		fmt.Fprint(stdout, snippet)
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	releaseLock, lockErr := acquireInstallStateLock(ctx.HomeDir)
	if lockErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, lockErr.Error())
	}
	defer releaseLock()

	statePath := installStatePathForHome(ctx.HomeDir)
	st, stateExists, stErr := loadInstallStateForHome(ctx.HomeDir)
	if stErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("读取安装状态失败 (%s): %v", "failed to read install state (%s): %v"),
			statePath, stErr,
		))
	}

	// --refresh: ONLY refresh targets already recorded in install-state.json.
	if *refreshFlag {
		if !stateExists || len(st.Targets) == 0 {
			rep := installCommandReport{
				OK:        true,
				Mode:      "refresh",
				ServeAddr: serveAddr,
				StatePath: statePath,
				Results:   []targetActionResult{},
				Notices: []string{cliText(
					"当前无已记录的 Agent 接入目标，无需刷新。",
					"No configured install targets recorded in install-state.json; nothing to refresh.",
				)},
			}
			if *jsonOut {
				_ = writeCLIJSON(stdout, rep)
				return 0
			}
			ui.Info(rep.Notices[0])
			return 0
		}
		if _, cfgErr := loadConfigForWrite(); cfgErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
				cliText("读取现有 Babel 配置失败（已中止刷新）: %v", "failed to load Babel config (aborting refresh): %v"), cfgErr,
			))
		}
		if !*jsonOut {
			ui.Intro(cliText("Babel — 刷新已接入的编程 Agent", "Babel — Refresh Configured Coding Agents"))
		}

		var results []targetActionResult
		var savedUpstreams []backedUpUpstream
		var upstreamNotices []string
		anyProxyApplied := false
		effectiveServeAddr := serveAddr
		if !explicitServe && strings.TrimSpace(st.ServeAddr) != "" {
			effectiveServeAddr = st.ServeAddr
		}
		st.ServeAddr = effectiveServeAddr

		for _, t := range allAgentTargets() {
			prior, ok := st.Targets[t.ID()]
			if !ok {
				continue
			}
			tCtx := ctx
			if !explicitServe && strings.TrimSpace(prior.ServeAddr) != "" {
				tCtx.ServeAddr = prior.ServeAddr
			} else {
				tCtx.ServeAddr = effectiveServeAddr
			}
			priorCopy := prior
			res, rErr := t.Refresh(tCtx, installOpts{
				Proxy:      priorCopy.ProxyInstalled,
				MCP:        priorCopy.MCPInstalled,
				Refresh:    true,
				PriorState: &priorCopy,
			})
			if rErr != nil {
				if !*jsonOut {
					ui.StepErr(fmt.Sprintf("%s: %v", t.DisplayName(), rErr))
				}
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", t.ID(), rErr))
			}
			if res.NewState != nil {
				st.Targets[t.ID()] = *res.NewState
				if err := saveInstallStateForHome(ctx.HomeDir, st); err != nil {
					return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
						cliText("保存安装状态失败: %v", "failed to save install state: %v"), err,
					))
				}
			}
			if len(res.BackedUp) > 0 {
				saved, uNotices, upErr := persistBackedUpUpstreamsToConfig(res.BackedUp)
				if upErr != nil {
					return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
						cliText("保存原上游地址到 Babel 配置失败: %v", "failed to save backed-up upstream to Babel config: %v"), upErr,
					))
				}
				savedUpstreams = mergeSavedUpstreams(savedUpstreams, saved)
				upstreamNotices = append(upstreamNotices, uNotices...)
			}
			res.BackedUp = sanitizeBackedUpUpstreamsForDisplay(res.BackedUp)
			if res.ProxyApplied {
				anyProxyApplied = true
			}
			results = append(results, res)
			if !*jsonOut {
				printTargetInstallLine(ui, res)
			}
		}

		if err := saveInstallStateForHome(ctx.HomeDir, st); err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
				cliText("保存安装状态失败: %v", "failed to save install state: %v"), err,
			))
		}
		if !*jsonOut {
			for _, n := range upstreamNotices {
				ui.Info(n)
			}
		}

		rep := installCommandReport{
			OK:                  true,
			Mode:                "refresh",
			ServeAddr:           effectiveServeAddr,
			StatePath:           statePath,
			Results:             results,
			SavedBabelUpstreams: savedUpstreams,
			Notices:             upstreamNotices,
		}
		applyInstallDaemonCheck(&rep, effectiveServeAddr, anyProxyApplied, ui, *jsonOut)
		if *jsonOut {
			_ = writeCLIJSON(stdout, rep)
			return 0
		}
		ui.Outro(cliText("刷新完成", "Refresh complete"))
		return 0
	}

	// Normal `babel install` flow.
	selected, notices, err := parseInstallTargetsFlag(*targetFlag, ctx, *mcpFlag)
	if err != nil {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"ok": false, "error": err.Error()})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 2
	}

	if len(selected) == 0 {
		rep := installCommandReport{
			OK:        true,
			Mode:      "install",
			ServeAddr: serveAddr,
			StatePath: statePath,
			Results:   []targetActionResult{},
			Notices: append(notices, cliText(
				"未检测到已安装的编程 Agent（Claude Code / Codex CLI / Gemini CLI / OpenCode）。可用 `babel install --target <id>` 手动指定，或用 `babel install --target shell` 写入 Shell 环境变量。",
				"No supported coding agents detected (Claude Code / Codex CLI / Gemini CLI / OpenCode). Specify `--target <id>`, `--target shell`, or `--print-config <id>`.",
			)),
		}
		if *jsonOut {
			_ = writeCLIJSON(stdout, rep)
			return 0
		}
		ui.Intro(cliText("Babel — 接入编程 Agent", "Babel — Wire Coding Agents"))
		for _, n := range rep.Notices {
			ui.Info(n)
		}
		ui.Outro(cliText("未做任何修改", "No changes made"))
		return 0
	}

	if !*jsonOut {
		ui.Intro(cliText("Babel — 接入编程 Agent", "Babel — Wire Coding Agents"))
		for _, n := range notices {
			ui.Info(n)
		}
	}

	// Interactive TTY confirmation unless --yes or --json.
	if !*yesFlag && !*jsonOut && isTerminalReader(stdin) && stdin != nil {
		names := make([]string, len(selected))
		for i, t := range selected {
			names[i] = fmt.Sprintf("%s (%s)", t.DisplayName(), t.ID())
		}
		modeDesc := cliText("透明代理 Base URL", "transparent proxy base URL")
		if *mcpFlag {
			modeDesc = cliText("透明代理 Base URL + MCP 服务", "transparent proxy base URL + MCP server")
		}
		ui.Note(cliText("将要配置以下目标", "Targets to configure"),
			fmt.Sprintf("%s\n%s: %s\n%s: http://%s",
				strings.Join(names, ", "),
				cliText("接入方式", "Mode"), modeDesc,
				cliText("代理地址", "Proxy"), serveAddr,
			))
		reader := bufio.NewReader(stdin)
		if !promptConfirmYesNo(reader, stdout, cliText("确认写入以上配置？", "Proceed with writing these configurations?"), true) {
			ui.Outro(cliText("已取消，未修改任何文件", "Cancelled; no files modified"))
			return 0
		}
	}

	// Preflight Babel config before mutating any agent files so malformed ~/.babel_config.json
	// fails cleanly without partially wiring agents or consuming their original relay backups.
	if _, cfgErr := loadConfigForWrite(); cfgErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("读取现有 Babel 配置失败（已中止安装）: %v", "failed to load Babel config (aborting before modifying agent files): %v"), cfgErr,
		))
	}

	var results []targetActionResult
	var savedUpstreams []backedUpUpstream
	var upstreamNotices []string
	anyProxyApplied := false
	st.ServeAddr = serveAddr

	for _, t := range selected {
		var priorPtr *targetInstallState
		if existing, ok := st.Targets[t.ID()]; ok {
			copyVal := existing
			priorPtr = &copyVal
		}
		opts := installOpts{
			Proxy:      true,
			MCP:        *mcpFlag,
			PriorState: priorPtr,
		}
		res, iErr := t.Install(ctx, opts)
		if iErr != nil {
			if !*jsonOut {
				ui.StepErr(fmt.Sprintf("%s: %v", t.DisplayName(), iErr))
			}
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", t.ID(), iErr))
		}
		if res.NewState != nil {
			st.Targets[t.ID()] = *res.NewState
			// Save incrementally so a failure on a subsequent target never loses this target's backup.
			if err := saveInstallStateForHome(ctx.HomeDir, st); err != nil {
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
					cliText("保存安装状态失败: %v", "failed to save install state: %v"), err,
				))
			}
		}
		if len(res.BackedUp) > 0 {
			saved, uNotices, upErr := persistBackedUpUpstreamsToConfig(res.BackedUp)
			if upErr != nil {
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
					cliText("保存原有中转站上游地址失败: %v", "failed to save backed-up upstream to Babel config: %v"), upErr,
				))
			}
			savedUpstreams = append(savedUpstreams, saved...)
			upstreamNotices = append(upstreamNotices, uNotices...)
		}
		res.BackedUp = sanitizeBackedUpUpstreamsForDisplay(res.BackedUp)
		if res.ProxyApplied {
			anyProxyApplied = true
		}
		results = append(results, res)
		if !*jsonOut {
			printTargetInstallLine(ui, res)
		}
	}

	if err := saveInstallStateForHome(ctx.HomeDir, st); err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("保存安装状态失败: %v", "failed to save install state: %v"), err,
		))
	}
	notices = append(notices, upstreamNotices...)
	if !*jsonOut {
		for _, s := range savedUpstreams {
			ui.StepDone(fmt.Sprintf(
				cliText("已保留原 %s 上游到 Babel 配置: %s", "Preserved existing %s upstream in Babel config: %s"),
				s.Protocol, sanitizeURLCredentialsForDisplay(s.URL),
			))
		}
		for _, n := range upstreamNotices {
			ui.Info(n)
		}
	}

	rep := installCommandReport{
		OK:                  true,
		Mode:                "install",
		ServeAddr:           serveAddr,
		StatePath:           statePath,
		Results:             results,
		SavedBabelUpstreams: savedUpstreams,
		Notices:             notices,
	}
	applyInstallDaemonCheck(&rep, serveAddr, anyProxyApplied, ui, *jsonOut)

	if *jsonOut {
		_ = writeCLIJSON(stdout, rep)
		return 0
	}
	ui.Outro(cliText(
		"接入完成（随时可用 `babel uninstall` 完整还原）",
		"Install complete (run `babel uninstall` anytime to restore cleanly)",
	))
	return 0
}

func printTargetInstallLine(ui *cliUI, res targetActionResult) {
	switch res.Status {
	case "skipped":
		ui.StepWarn(fmt.Sprintf("%s (%s): %s", res.DisplayName, res.TargetID, cliText("已跳过", "skipped")))
	default:
		var parts []string
		if res.ProxyApplied {
			parts = append(parts, "proxy")
		}
		if res.MCPApplied {
			parts = append(parts, "mcp")
		}
		files := strings.Join(res.ConfigFiles, ", ")
		ui.StepDone(fmt.Sprintf("%s (%s) [%s] -> %s", res.DisplayName, res.TargetID, strings.Join(parts, "+"), files))
	}
	for _, note := range res.Notes {
		ui.Info("  " + note)
	}
}

func applyInstallDaemonCheck(rep *installCommandReport, serveAddr string, anyProxyApplied bool, ui *cliUI, jsonOut bool) {
	if !anyProxyApplied {
		return
	}
	daemon, running := findLiveDaemonForServeAddr(serveAddr)
	if running {
		rep.DaemonRunning = true
		rep.DaemonAddr = daemon.Addr
		rep.DaemonPID = daemon.PID
		if !jsonOut {
			ui.StepDone(fmt.Sprintf(
				cliText("本地 Babel 代理已在运行 (%s, PID %d)", "Local Babel proxy daemon is running (%s, PID %d)"),
				daemon.Addr, daemon.PID,
			))
		}
		return
	}
	serveCmd := "babel serve"
	if serveAddr != defaultInstallServeAddr {
		serveCmd = fmt.Sprintf("babel serve --addr %s", serveAddr)
	}
	warn := cliText(
		fmt.Sprintf("未检测到运行在 %s 的 Babel 本地代理；请先启动 `%s` 或安装后台服务 `babel service install`，否则编程 Agent 请求会遇到 connection refused。", serveAddr, serveCmd),
		fmt.Sprintf("No running Babel proxy daemon detected on %s; start `%s` or run `babel service install` before using your coding agent to avoid connection refused.", serveAddr, serveCmd),
	)
	rep.Warnings = append(rep.Warnings, warn)
	if !jsonOut {
		ui.StepWarn(warn)
	}
}

// ==================== babel uninstall ====================

func classifyExecutableForRemoval(exePath string) (kind string, resolvedPath string, hint string) {
	cleaned := strings.TrimSpace(exePath)
	if cleaned == "" {
		return "source_checkout", "", cliText("无法定位可执行文件路径", "cannot determine executable path")
	}
	if eval, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(eval) != "" {
		cleaned = eval
	}
	slash := strings.ReplaceAll(filepath.ToSlash(cleaned), "\\", "/")
	lowerSlash := strings.ToLower(slash)

	if strings.Contains(slash, "/Cellar/babel") ||
		strings.Contains(slash, "/opt/homebrew/") ||
		strings.Contains(slash, "/home/linuxbrew/") ||
		strings.Contains(slash, "/usr/local/Cellar/babel") {
		return "homebrew", cleaned, "brew uninstall babel-compiler"
	}
	if strings.Contains(lowerSlash, "/scoop/apps/babel-compiler/") {
		return "scoop", cleaned, "scoop uninstall babel-compiler"
	}
	// Never delete dev builds, go test binaries, or binaries inside a git/Go source checkout.
	base := strings.ToLower(filepath.Base(cleaned))
	if version == "dev" || strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") ||
		strings.Contains(lowerSlash, "/go-build") {
		return "source_checkout", cleaned, cliText(
			"检测到开发/源码构建二进制，已跳过删除（避免误删工作区构建产物）。",
			"Detected dev/source build binary; skipping binary removal.",
		)
	}
	dir := filepath.Dir(cleaned)
	for i := 0; i < 6; i++ {
		if pathExists(filepath.Join(dir, ".git")) || pathExists(filepath.Join(dir, "go.mod")) {
			return "source_checkout", cleaned, cliText(
				"检测到二进制位于 Git/Go 源码仓库内，已安全跳过删除。",
				"Binary resides inside a Git/Go source checkout; skipping binary removal.",
			)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "standalone", cleaned, ""
}

// runUninstallCommand executes `babel uninstall`.
func runUninstallCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			printUninstallUsage(stdout)
			return 0
		}
	}

	fs := flag.NewFlagSet("babel uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetFlag := fs.String("target", "all", "all | csv")
	yesFlag := fs.Bool("yes", false, "non-interactive confirmation")
	fs.BoolVar(yesFlag, "y", false, "non-interactive confirmation")
	keepCLI := fs.Bool("keep-cli", false, "keep babel CLI binary")
	jsonOut := fs.Bool("json", false, "JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUninstallUsage(stdout)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel uninstall 不接受多余位置参数", "unexpected positional arguments"), fs.Args())
		return 2
	}

	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("无法获取用户主目录: %v", "cannot resolve user home directory: %v"), err,
		))
	}
	releaseLock, lockErr := acquireInstallStateLock(home)
	if lockErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, lockErr.Error())
	}
	defer releaseLock()

	statePath := installStatePathForHome(home)
	st, _, stErr := loadInstallStateForHome(home)
	if stErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("读取安装状态失败 (%s): %v", "failed to read install state (%s): %v"),
			statePath, stErr,
		))
	}

	serveAddr := strings.TrimSpace(st.ServeAddr)
	if serveAddr == "" {
		serveAddr = defaultInstallServeAddr
	}
	ctx := installContext{
		HomeDir:    home,
		ServeAddr:  serveAddr,
		BabelBin:   resolveInstallBabelBin(),
		RuntimeDir: filepath.Join(home, ".babel_runtime"),
		Env:        os.Getenv,
	}

	targetNorm := strings.ToLower(strings.TrimSpace(*targetFlag))
	isAll := targetNorm == "" || targetNorm == "all"
	var selected []agentTarget
	if isAll {
		if len(st.Targets) > 0 {
			for _, t := range allAgentTargets() {
				if _, ok := st.Targets[t.ID()]; ok {
					selected = append(selected, t)
				}
			}
		} else {
			// Best-effort safe cleanup across detected targets even if install-state.json was removed.
			for _, t := range allAgentTargets() {
				if t.Detect(ctx).Installed {
					selected = append(selected, t)
				}
			}
		}
	} else {
		seen := make(map[string]bool)
		for _, part := range strings.Split(targetNorm, ",") {
			id := strings.TrimSpace(part)
			if id == "" || seen[id] {
				continue
			}
			t, ok := findAgentTarget(id)
			if !ok {
				msg := fmt.Sprintf(
					cliText("未知目标 %q（可选: all, %s）", "unknown target %q (available: all, %s)"),
					id, validTargetIDList(),
				)
				if *jsonOut {
					_ = writeCLIJSON(stdout, map[string]any{"ok": false, "error": msg})
					return 2
				}
				fmt.Fprintf(stderr, "[Error] %s\n", msg)
				return 2
			}
			seen[id] = true
			selected = append(selected, t)
		}
	}

	ui := newCLIUI(stdout, stderr)
	if !*jsonOut {
		ui.Intro(cliText("Babel — 还原编程 Agent 配置", "Babel — Uninstall Agent Wiring"))
	}

	var reader *bufio.Reader
	if isTerminalReader(stdin) && stdin != nil {
		reader = bufio.NewReader(stdin)
	}

	if !*yesFlag && !*jsonOut && reader != nil && len(selected) > 0 {
		names := make([]string, len(selected))
		for i, t := range selected {
			names[i] = fmt.Sprintf("%s (%s)", t.DisplayName(), t.ID())
		}
		ui.Note(cliText("将要还原以下目标", "Targets to uninstall"), strings.Join(names, ", "))
		if !promptConfirmYesNo(reader, stdout, cliText("确认还原以上配置？", "Proceed with uninstalling these configurations?"), true) {
			ui.Outro(cliText("已取消，未修改任何文件", "Cancelled; no files modified"))
			return 0
		}
	}

	var results []targetActionResult
	for _, t := range selected {
		var priorPtr *targetInstallState
		if existing, ok := st.Targets[t.ID()]; ok {
			copyVal := existing
			priorPtr = &copyVal
		}
		tCtx := ctx
		if priorPtr != nil && strings.TrimSpace(priorPtr.ServeAddr) != "" {
			tCtx.ServeAddr = priorPtr.ServeAddr
		}
		res, uErr := t.Uninstall(tCtx, uninstallOpts{PriorState: priorPtr})
		if uErr != nil {
			if !*jsonOut {
				ui.StepErr(fmt.Sprintf("%s: %v", t.DisplayName(), uErr))
			}
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", t.ID(), uErr))
		}
		delete(st.Targets, t.ID())
		if err := saveInstallStateForHome(home, st); err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
				cliText("更新安装状态失败: %v", "failed to update install state: %v"), err,
			))
		}
		results = append(results, res)
		if !*jsonOut {
			if res.Status == "uninstalled" {
				ui.StepDone(fmt.Sprintf("%s (%s) -> %s", res.DisplayName, res.TargetID, strings.Join(res.ConfigFiles, ", ")))
			} else {
				ui.Info(fmt.Sprintf("%s (%s): %s", res.DisplayName, res.TargetID, cliText("未发现需清理的 Babel 配置", "no Babel wiring found")))
			}
			for _, note := range res.Notes {
				ui.Info("  " + note)
			}
		}
	}

	if err := saveInstallStateForHome(home, st); err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("更新安装状态失败: %v", "failed to update install state: %v"), err,
		))
	}

	var binReport *cliBinaryRemovalReport
	if isAll && !*keepCLI {
		exePath, _ := os.Executable()
		kind, resolved, hint := classifyExecutableForRemoval(exePath)
		switch kind {
		case "homebrew", "scoop":
			binReport = &cliBinaryRemovalReport{Status: "package_manager", Path: resolved, Hint: hint}
			if !*jsonOut {
				ui.Info(fmt.Sprintf(
					cliText("如需同时卸载 babel CLI，请运行: %s", "To also remove the babel CLI binary, run: %s"),
					hint,
				))
			}
		case "source_checkout":
			binReport = &cliBinaryRemovalReport{Status: "source_checkout", Path: resolved, Hint: hint}
			if !*jsonOut {
				ui.Info(hint)
			}
		case "standalone":
			if runtime.GOOS == "windows" {
				removeHint := fmt.Sprintf(`Remove-Item -Force %q`, resolved)
				binReport = &cliBinaryRemovalReport{Status: "manual_required", Path: resolved, Hint: removeHint}
				if !*jsonOut {
					ui.Info(fmt.Sprintf(
						cliText("Windows 无法删除运行中的 exe，退出后可手动执行: %s", "Windows cannot unlink a running executable; remove it manually with: %s"),
						removeHint,
					))
				}
			} else {
				shouldRemove := *yesFlag
				if !shouldRemove && !*jsonOut && reader != nil {
					shouldRemove = promptConfirmYesNo(reader, stdout, fmt.Sprintf(
						cliText("是否同时删除独立安装的 babel 二进制 (%s)？", "Also remove standalone babel binary (%s)?"),
						resolved,
					), false)
				}
				if shouldRemove {
					if rmErr := os.Remove(resolved); rmErr != nil {
						binReport = &cliBinaryRemovalReport{Status: "kept", Path: resolved, Hint: rmErr.Error()}
						if !*jsonOut {
							ui.StepWarn(fmt.Sprintf(cliText("删除二进制失败 (%s): %v", "Failed to remove binary (%s): %v"), resolved, rmErr))
						}
					} else {
						binReport = &cliBinaryRemovalReport{Status: "removed", Path: resolved}
						if !*jsonOut {
							ui.StepDone(fmt.Sprintf(cliText("已删除独立安装的二进制: %s", "Removed standalone binary: %s"), resolved))
						}
					}
				} else {
					binReport = &cliBinaryRemovalReport{
						Status: "kept",
						Path:   resolved,
						Hint:   fmt.Sprintf("rm %s", resolved),
					}
					if !*jsonOut {
						ui.Info(fmt.Sprintf(cliText("已保留 babel 二进制 (%s)；如需删除可执行: rm %s", "Kept babel binary (%s); remove anytime with: rm %s"), resolved, resolved))
					}
				}
			}
		}
	} else if *keepCLI {
		binReport = &cliBinaryRemovalReport{Status: "kept"}
	}

	rep := uninstallCommandReport{
		OK:        true,
		StatePath: statePath,
		Results:   results,
		CLIBinary: binReport,
	}
	if *jsonOut {
		_ = writeCLIJSON(stdout, rep)
		return 0
	}
	if len(results) == 0 {
		ui.Info(cliText("未发现已接入的 Agent 目标。", "No wired agent targets found."))
	}
	ui.Outro(cliText("卸载还原完成", "Uninstall complete"))
	return 0
}
