package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type daemonInstanceInfo struct {
	PID            int       `json:"pid"`
	Addr           string    `json:"addr"`
	Version        string    `json:"version,omitempty"`
	Commit         string    `json:"commit,omitempty"`
	Mode           string    `json:"mode,omitempty"`
	Executable     string    `json:"executable,omitempty"`
	StartedAt      time.Time `json:"started_at,omitempty"`
	Alive          bool      `json:"alive"`
	HealthVerified bool      `json:"health_verified"`
	VersionDrift   bool      `json:"version_drift"`
	RecordPath     string    `json:"record_path,omitempty"`
}

type daemonHealthSummary struct {
	Addr             string  `json:"addr"`
	Status           string  `json:"status"`
	Version          string  `json:"version,omitempty"`
	ProxyMode        string  `json:"proxy_mode,omitempty"`
	CircuitState     string  `json:"circuit_state,omitempty"`
	RequestsTotal    uint64  `json:"requests_total"`
	AdoptedTotal     uint64  `json:"adopted_total"`
	SavedTokensTotal uint64  `json:"saved_tokens_total"`
	CompileMsP95     uint64  `json:"compile_ms_p95"`
	NetSavedTokens   int64   `json:"net_saved_tokens"`
	NetSavedUSD      float64 `json:"net_saved_usd,omitempty"`
	PricingReady     bool    `json:"pricing_configured,omitempty"`
}

// Package-level hooks for deterministic unit testing.
var (
	daemonProcessAliveFunc  = isProcessAlive
	daemonProcessVerifyFunc = isBabelProcess
	daemonTerminateFunc     = terminateProcessGraceful
	daemonIsInteractiveFunc = isTerminalReader
	daemonNowFunc           = time.Now
	daemonStopWaitTimeout   = 3 * time.Second
	daemonHealthProbeLimit  = 300 * time.Millisecond
)

func verifyDaemonProcess(pid int, expectedExec string) bool {
	if reflect.ValueOf(daemonProcessVerifyFunc).Pointer() != reflect.ValueOf(isBabelProcess).Pointer() {
		return daemonProcessVerifyFunc(pid, expectedExec)
	}
	if reflect.ValueOf(daemonProcessAliveFunc).Pointer() != reflect.ValueOf(isProcessAlive).Pointer() {
		return daemonProcessAliveFunc(pid)
	}
	return daemonProcessVerifyFunc(pid, expectedExec)
}

func normalizeExecutablePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, " (deleted)")
	return strings.TrimSpace(s)
}

func executableBasename(p string) string {
	s := normalizeExecutablePath(p)
	if s == "" {
		return ""
	}
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	return s
}

func equalExecutablePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func isBabelBinaryName(name string) bool {
	base := strings.ToLower(executableBasename(name))
	if base == "" {
		return false
	}
	switch base {
	case "babel", "babel.exe", "babel-compiler", "babel-compiler.exe", "babel-go.test", "babel-go.test.exe":
		return true
	}
	return strings.HasPrefix(base, "babel.exe.old-") || strings.HasPrefix(base, "babel.old-")
}

func matchesBabelExecutable(actual, expectedExec string) bool {
	actualNorm := normalizeExecutablePath(actual)
	if actualNorm == "" {
		return false
	}
	if isBabelBinaryName(actualNorm) {
		return true
	}
	expNorm := normalizeExecutablePath(expectedExec)
	if expNorm == "" {
		return false
	}
	cleanActual := filepath.Clean(actualNorm)
	cleanExp := filepath.Clean(expNorm)
	if equalExecutablePath(cleanActual, cleanExp) {
		return true
	}
	if evalActual, err1 := filepath.EvalSymlinks(cleanActual); err1 == nil {
		if evalExp, err2 := filepath.EvalSymlinks(cleanExp); err2 == nil {
			if equalExecutablePath(filepath.Clean(evalActual), filepath.Clean(evalExp)) {
				return true
			}
		}
	}
	if !strings.ContainsAny(actualNorm, `/\`) {
		if equalExecutablePath(actualNorm, executableBasename(expNorm)) {
			return true
		}
	}
	return false
}

func babelRuntimeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("cannot resolve user home directory")
	}
	absHome, err := filepath.Abs(home)
	if err != nil {
		return "", err
	}
	return filepath.Join(absHome, ".babel_runtime"), nil
}

func isDaemonVersionDrifted(instVer, currentVer string) bool {
	instVer = strings.TrimSpace(instVer)
	currentVer = strings.TrimSpace(currentVer)
	return instVer != "" &&
		currentVer != "" &&
		!strings.EqualFold(currentVer, "dev") &&
		normalizeSemver(instVer) != normalizeSemver(currentVer)
}

func daemonDriftRestartCmd(allDaemons []daemonInstanceInfo) string {
	if len(allDaemons) > 1 {
		return "babel daemon stop all && babel serve"
	}
	return "babel daemon stop && babel serve"
}

func daemonAddrPriority(addr string) int {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return 10
	}
	switch host {
	case "127.0.0.1":
		return 0
	case "::1":
		return 1
	case "0.0.0.0":
		return 3
	case "::":
		return 4
	default:
		return 2
	}
}

func probeDaemonHealthz(rawAddr, expectedToken string, timeout time.Duration) (*daemonHealthSummary, bool) {
	dialAddr, _, err := localProbeAddress(strings.TrimSpace(rawAddr))
	if err != nil || !isLocalProbeAddr(dialAddr) {
		return nil, false
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+dialAddr+"/healthz", nil)
	if err != nil {
		return nil, false
	}
	challenge := ""
	if expectedToken != "" {
		challenge, err = randomHexBytes(16)
		if err != nil {
			return nil, false
		}
		req.Header.Set("X-Babel-Instance-Challenge", challenge)
	}
	client := newLocalProbeHTTPClient(dialAddr, timeout)
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Babel-Service") != "babel-compiler" {
		return nil, false
	}
	if expectedToken != "" && !verifyInstanceHMAC(expectedToken, challenge, resp.Header.Get("X-Babel-Instance-Proof")) {
		return nil, false
	}
	var doc struct {
		Status     string `json:"status"`
		Version    string `json:"version"`
		ProxyMode  string `json:"proxy_mode"`
		ProxySpeed struct {
			DryRun    bool   `json:"dry_run"`
			ProxyMode string `json:"proxy_mode"`
		} `json:"proxy_speed"`
		Circuit struct {
			State string `json:"state"`
		} `json:"circuit"`
		Metrics map[string]uint64 `json:"metrics"`
		ROI     struct {
			NetSavedTokens    int64   `json:"net_saved_tokens"`
			NetSavedUSD       float64 `json:"net_saved_usd"`
			PricingConfigured bool    `json:"pricing_configured"`
		} `json:"roi"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&doc); err != nil {
		return nil, false
	}
	if doc.Status != "ok" {
		return nil, false
	}
	mode := firstNonEmpty(strings.TrimSpace(doc.ProxyMode), strings.TrimSpace(doc.ProxySpeed.ProxyMode))
	if mode == "" {
		if doc.ProxySpeed.DryRun {
			mode = "dry_run"
		} else {
			mode = "active"
		}
	}
	return &daemonHealthSummary{
		Addr:             dialAddr,
		Status:           doc.Status,
		Version:          strings.TrimSpace(doc.Version),
		ProxyMode:        mode,
		CircuitState:     strings.TrimSpace(doc.Circuit.State),
		RequestsTotal:    doc.Metrics["requests_total"],
		AdoptedTotal:     doc.Metrics["adopted_total"],
		SavedTokensTotal: doc.Metrics["adopted_saved_tokens_total"],
		CompileMsP95:     doc.Metrics["compile_ms_p95"],
		NetSavedTokens:   doc.ROI.NetSavedTokens,
		NetSavedUSD:      doc.ROI.NetSavedUSD,
		PricingReady:     doc.ROI.PricingConfigured,
	}, true
}

// discoverLiveDaemons scans ~/.babel_runtime/instance-*.json, removes stale records
// for dead PIDs, enriches active daemons via /healthz when reachable, and computes VersionDrift.
func discoverLiveDaemons(currentVer string) []daemonInstanceInfo {
	dir, err := babelRuntimeDir()
	if err != nil {
		return []daemonInstanceInfo{}
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(dirInfo) {
		return []daemonInstanceInfo{}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []daemonInstanceInfo{}
	}

	type candidate struct {
		rec         instanceProofRecord
		recordPath  string
		recordPaths []string
		modTime     time.Time
	}
	dedup := make(map[string]candidate)

	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "instance-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		fi, lErr := os.Lstat(fullPath)
		if lErr != nil || !fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(fi) {
			continue
		}
		data, rErr := readBoundedRegularFile(fullPath, 4096)
		if rErr != nil {
			continue
		}
		var rec instanceProofRecord
		if json.Unmarshal(data, &rec) != nil || rec.PID <= 0 {
			continue
		}
		if !daemonProcessAliveFunc(rec.PID) {
			_ = os.Remove(fullPath)
			continue
		}
		key := fmt.Sprintf("%d|%s", rec.PID, rec.Token)
		if rec.Token == "" {
			key = fmt.Sprintf("%d|%s", rec.PID, rec.Addr)
		}
		cand := candidate{
			rec:         rec,
			recordPath:  fullPath,
			recordPaths: []string{fullPath},
			modTime:     fi.ModTime().UTC(),
		}
		if prev, exists := dedup[key]; !exists {
			dedup[key] = cand
		} else if daemonAddrPriority(rec.Addr) < daemonAddrPriority(prev.rec.Addr) {
			cand.recordPaths = append(prev.recordPaths, fullPath)
			dedup[key] = cand
		} else {
			prev.recordPaths = append(prev.recordPaths, fullPath)
			dedup[key] = prev
		}
	}

	result := make([]daemonInstanceInfo, 0, len(dedup))
	for _, cand := range dedup {
		rec := cand.rec
		startedAt := cand.modTime
		if rawStart := strings.TrimSpace(rec.StartedAt); rawStart != "" {
			if parsed, pErr := time.Parse(time.RFC3339, rawStart); pErr == nil {
				startedAt = parsed.UTC()
			}
		}
		instVer := strings.TrimSpace(rec.Version)
		instMode := strings.TrimSpace(rec.Mode)
		healthVerified := false
		if health, ok := probeDaemonHealthz(rec.Addr, rec.Token, daemonHealthProbeLimit); ok {
			healthVerified = strings.TrimSpace(rec.Token) != ""
			if instVer == "" && health.Version != "" {
				instVer = health.Version
			}
			if health.ProxyMode != "" {
				instMode = health.ProxyMode
			}
		}
		if !healthVerified && !verifyDaemonProcess(rec.PID, rec.Executable) {
			for _, p := range cand.recordPaths {
				_ = os.Remove(p)
			}
			continue
		}
		if instMode == "" {
			instMode = "active"
		}
		result = append(result, daemonInstanceInfo{
			PID:            rec.PID,
			Addr:           strings.TrimSpace(rec.Addr),
			Version:        instVer,
			Commit:         strings.TrimSpace(rec.Commit),
			Mode:           instMode,
			Executable:     strings.TrimSpace(rec.Executable),
			StartedAt:      startedAt,
			Alive:          true,
			HealthVerified: healthVerified,
			VersionDrift:   isDaemonVersionDrifted(instVer, currentVer),
			RecordPath:     cand.recordPath,
		})
	}

	sort.Slice(result, func(i, j int) bool {
		if !result[i].StartedAt.Equal(result[j].StartedAt) {
			return result[i].StartedAt.Before(result[j].StartedAt)
		}
		if result[i].Addr != result[j].Addr {
			return result[i].Addr < result[j].Addr
		}
		return result[i].PID < result[j].PID
	})
	return result
}

func removeInstanceRecordsForPID(pid int) {
	if pid <= 0 {
		return
	}
	dir, err := babelRuntimeDir()
	if err != nil {
		return
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(dirInfo) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "instance-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		fi, lErr := os.Lstat(fullPath)
		if lErr != nil || !fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(fi) {
			continue
		}
		data, rErr := readBoundedRegularFile(fullPath, 4096)
		if rErr != nil {
			continue
		}
		var rec instanceProofRecord
		if json.Unmarshal(data, &rec) == nil && rec.PID == pid {
			_ = os.Remove(fullPath)
		}
	}
}

func formatDaemonUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int64(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	remSecs := secs % 60
	if mins < 60 {
		return fmt.Sprintf("%dm%ds", mins, remSecs)
	}
	hours := mins / 60
	remMins := mins % 60
	if hours < 24 {
		return fmt.Sprintf("%dh%dm", hours, remMins)
	}
	days := hours / 24
	remHours := hours % 24
	return fmt.Sprintf("%dd%dh", days, remHours)
}

func daemonMatchesTarget(d daemonInstanceInfo, target string) bool {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return false
	}
	if pid, err := strconv.Atoi(trimmed); err == nil && pid > 0 {
		return d.PID == pid
	}
	norm := trimmed
	if strings.HasPrefix(strings.ToLower(norm), "http://") {
		norm = strings.TrimSuffix(norm[len("http://"):], "/")
	}
	if strings.EqualFold(d.Addr, norm) {
		return true
	}
	if strings.HasPrefix(norm, ":") {
		_, dPort, err := net.SplitHostPort(d.Addr)
		if err == nil && ":"+dPort == norm {
			return true
		}
	}
	if dialTarget, boundTarget, err := localProbeAddress(norm); err == nil {
		if d.Addr == dialTarget || d.Addr == boundTarget {
			return true
		}
		if dDial, dBound, dErr := localProbeAddress(d.Addr); dErr == nil {
			if dDial == dialTarget || dBound == boundTarget {
				return true
			}
		}
	}
	return false
}

func runDaemonCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := func(w io.Writer) {
		fmt.Fprintln(w, cliText(
			"用法: babel daemon [list|stop] [参数]",
			"Usage: babel daemon [list|stop] [options]",
		))
		fmt.Fprintln(w, cliText(
			"\n子命令:\n  list [--json]                   列出本机运行中的 Babel 代理守护进程\n  stop [pid|addr|all] [--json]    平滑停止匹配的本机 Babel 代理守护进程",
			"\nSubcommands:\n  list [--json]                   List active local Babel proxy daemons\n  stop [pid|addr|all] [--json]    Gracefully stop matching local Babel proxy daemon(s)",
		))
	}

	if len(args) == 0 {
		return runDaemonListCommand(nil, stdout, stderr)
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printSubcommandHelp("daemon", stdout, stderr)
		return 0
	case "list", "ls":
		return runDaemonListCommand(args[1:], stdout, stderr)
	case "stop":
		return runDaemonStopCommand(args[1:], stdin, stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runDaemonListCommand(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "[Error] %s: %q\n", cliText("未知 daemon 子命令", "unknown daemon subcommand"), args[0])
		usage(stderr)
		return 2
	}
}

func runDaemonListCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel daemon list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, cliText("以 JSON 格式输出", "Output machine-readable JSON"))
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("daemon", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("不接受多余位置参数: %v", "unexpected positional arguments: %v"), fs.Args()))
	}

	daemons := discoverLiveDaemons(version)
	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"current_version": version,
			"count":           len(daemons),
			"daemons":         daemons,
		})
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	ui.Intro(cliText("本机 Babel 代理守护进程", "Local Babel Proxy Daemons"))
	if len(daemons) == 0 {
		ui.Info(cliText("当前未检测到运行中的本机 Babel 代理。", "No running local Babel proxy daemons found."))
		ui.Note(cliText("启动方式", "How to start"), "babel serve\nbabel service install")
		ui.Outro(cliText("0 个运行中实例", "0 running daemons"))
		return 0
	}

	now := daemonNowFunc().UTC()
	var lines []string
	lines = append(lines, fmt.Sprintf("%-22s  %-8s  %-18s  %-11s  %s", "ADDR", "PID", "VERSION", "MODE", "UPTIME"))
	hasDrift := false
	for _, d := range daemons {
		verText := firstNonEmpty(d.Version, "unknown")
		verCol := fmt.Sprintf("%-18s", verText)
		if d.VersionDrift {
			hasDrift = true
			badge := cliText("[版本漂移]", "[drift]")
			verCol = fmt.Sprintf("%-18s", verText+" "+badge)
			if ui.ColorEnabled() {
				verCol = verText + " " + ui.Yellow(badge)
			}
		}
		uptime := "-"
		if !d.StartedAt.IsZero() {
			uptime = formatDaemonUptime(now.Sub(d.StartedAt))
		}
		lines = append(lines, fmt.Sprintf("%-22s  %-8d  %s  %-11s  %s",
			d.Addr, d.PID, verCol, firstNonEmpty(d.Mode, "active"), uptime))
	}
	ui.Note(cliText("运行中实例", "Active instances"), strings.Join(lines, "\n"))
	if hasDrift {
		restartCmd := daemonDriftRestartCmd(daemons)
		ui.StepWarn(fmt.Sprintf(cliText(
			"检测到旧版本守护进程；建议执行 `%s` 重启。",
			"Older daemon version detected; restart with `%s`.",
		), restartCmd))
	}
	ui.Outro(fmt.Sprintf(cliText("共 %d 个运行中实例", "%d running daemon(s)"), len(daemons)))
	return 0
}

func stopSingleDaemon(d daemonInstanceInfo) error {
	if d.PID == os.Getpid() {
		return fmt.Errorf("%s", cliText("拒绝向当前进程发送停止信号", "refusing to stop the current babel process"))
	}
	if !d.HealthVerified && !verifyDaemonProcess(d.PID, d.Executable) {
		if d.RecordPath != "" {
			_ = os.Remove(d.RecordPath)
		}
		removeInstanceRecordsForPID(d.PID)
		if !daemonProcessAliveFunc(d.PID) {
			return nil
		}
		return fmt.Errorf(cliText("拒绝向未验证为 Babel 的 PID %d 发送停止信号（已清理过期记录）", "refusing to stop PID %d: live process is not verified as Babel (pruned stale record)"), d.PID)
	}
	if err := daemonTerminateFunc(d.PID); err != nil {
		if !daemonProcessAliveFunc(d.PID) {
			removeInstanceRecordsForPID(d.PID)
			return nil
		}
		return err
	}
	deadline := time.Now().Add(daemonStopWaitTimeout)
	for time.Now().Before(deadline) {
		if !daemonProcessAliveFunc(d.PID) {
			removeInstanceRecordsForPID(d.PID)
			return nil
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !daemonProcessAliveFunc(d.PID) {
		removeInstanceRecordsForPID(d.PID)
		return nil
	}
	return fmt.Errorf(cliText("等待 PID %d 退出超时", "timed out waiting for PID %d to exit"), d.PID)
}

func runDaemonStopCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel daemon stop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, cliText("以 JSON 格式输出", "Output machine-readable JSON"))
	if err := fs.Parse(reorderUpgradeArgs(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("daemon", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 1 {
		msg := cliText("babel daemon stop 最多接受一个目标参数（pid / addr / all）", "babel daemon stop accepts at most one target (pid, addr, or all)")
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"error": msg})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %s\n", msg)
		return 2
	}

	target := ""
	if fs.NArg() == 1 {
		target = strings.TrimSpace(fs.Arg(0))
	}

	daemons := discoverLiveDaemons(version)
	ui := newCLIUI(stdout, stderr)
	if len(daemons) == 0 {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"stopped": []daemonInstanceInfo{},
				"failed":  []map[string]any{},
				"count":   0,
			})
			return 0
		}
		ui.Info(cliText("没有运行中的本机 Babel 代理需要停止。", "No running local Babel daemons to stop."))
		return 0
	}

	var selected []daemonInstanceInfo
	switch {
	case strings.EqualFold(target, "all"):
		selected = daemons
	case target != "":
		for _, d := range daemons {
			if daemonMatchesTarget(d, target) {
				selected = append(selected, d)
			}
		}
		if len(selected) == 0 {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("未找到匹配 %q 的运行中守护进程", "no running daemon matches %q"), target))
		}
	case daemonIsInteractiveFunc(stdin) && !*jsonOut:
		ui.Intro(cliText("停止本机 Babel 代理", "Stop Local Babel Daemon"))
		var lines []string
		for i, d := range daemons {
			lines = append(lines, fmt.Sprintf("[%d] %-22s  PID %-7d  %s (%s)", i+1, d.Addr, d.PID, firstNonEmpty(d.Version, "unknown"), firstNonEmpty(d.Mode, "active")))
		}
		ui.Note(cliText("请选择要停止的实例", "Select daemon to stop"), strings.Join(lines, "\n"))
		fmt.Fprintf(stdout, "%s ", cliText(
			fmt.Sprintf("输入编号 [1-%d]、all 或 q 取消:", len(daemons)),
			fmt.Sprintf("Enter choice [1-%d / all / q]:", len(daemons)),
		))
		reader := bufio.NewReader(stdin)
		line, _ := reader.ReadString('\n')
		choice := strings.TrimSpace(line)
		if choice == "" || strings.EqualFold(choice, "q") || strings.EqualFold(choice, "quit") {
			ui.Info(cliText("已取消。", "Cancelled."))
			return 0
		}
		if strings.EqualFold(choice, "all") {
			selected = daemons
		} else if idx, err := strconv.Atoi(choice); err == nil && idx >= 1 && idx <= len(daemons) {
			selected = []daemonInstanceInfo{daemons[idx-1]}
		} else {
			ui.StepErr(fmt.Sprintf(cliText("无效选择: %q", "Invalid selection: %q"), choice))
			return 2
		}
	default:
		if len(daemons) == 1 {
			selected = daemons
		} else {
			msg := cliText(
				"检测到多个运行中的守护进程，请指定 PID、地址或 `all`（例如: babel daemon stop all）",
				"Multiple daemons are running; specify a PID, address, or `all` (e.g. babel daemon stop all)",
			)
			if *jsonOut {
				_ = writeCLIJSON(stdout, map[string]any{"error": msg, "daemons": daemons})
				return 2
			}
			fmt.Fprintf(stderr, "[Error] %s\n", msg)
			return 2
		}
	}

	stopped := make([]daemonInstanceInfo, 0, len(selected))
	failed := make([]map[string]any, 0)
	for _, d := range selected {
		if err := stopSingleDaemon(d); err != nil {
			failed = append(failed, map[string]any{
				"pid":   d.PID,
				"addr":  d.Addr,
				"error": err.Error(),
			})
			if !*jsonOut {
				ui.StepErr(fmt.Sprintf(cliText("停止 %s (PID %d) 失败: %v", "Failed to stop %s (PID %d): %v"), d.Addr, d.PID, err))
			}
			continue
		}
		stopped = append(stopped, d)
		if !*jsonOut {
			ui.StepDone(fmt.Sprintf(cliText("已停止 %s (PID %d)", "Stopped %s (PID %d)"), d.Addr, d.PID))
		}
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"stopped": stopped,
			"failed":  failed,
			"count":   len(stopped),
		})
	}
	if len(failed) > 0 {
		return 1
	}
	return 0
}

func runStatusCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	serveAddr := fs.String("serve", "", cliText("指定探测的本机代理地址（默认探测全部运行中实例或 127.0.0.1:8080）", "Target local proxy address to probe"))
	jsonOut := fs.Bool("json", false, cliText("以 JSON 格式输出状态", "Output machine-readable JSON"))

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("status", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		msg := fmt.Sprintf(cliText("babel status 不接受多余位置参数: %v", "unexpected positional arguments: %v"), fs.Args())
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"error": msg})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %s\n", msg)
		return 2
	}

	explicitServe := strings.TrimSpace(*serveAddr)
	targetDialAddr := ""
	if explicitServe != "" {
		dialAddr, _, err := localProbeAddress(explicitServe)
		if err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
		targetDialAddr = dialAddr
	}

	// 1. Passive cached update check (non-blocking, honors DO_NOT_TRACK / BABEL_NO_UPDATE_CHECK).
	upd := checkCachedUpdate(context.Background(), version)

	// 2. Active config summary (never prints API keys).
	cfg, cfgPath, cfgExists, cfgErr := loadCLIConfigChecked()
	var (
		prof               Profile
		preset             string
		compilerConfigured bool
		upstreams          map[string]string
	)
	if cfgErr == nil {
		prof = getActiveProfile(cfg, "")
		preset = resolveConfiguredPreset(prof.StrategyPreset)
		compilerConfigured = strings.TrimSpace(prof.APIKey) != ""
		upstreams = map[string]string{
			"default":   sanitizeURLCredentialsForDisplay(strings.TrimSpace(prof.UpstreamURL)),
			"openai":    sanitizeURLCredentialsForDisplay(strings.TrimSpace(prof.UpstreamOpenAI)),
			"anthropic": sanitizeURLCredentialsForDisplay(strings.TrimSpace(prof.UpstreamAnthropic)),
			"gemini":    sanitizeURLCredentialsForDisplay(strings.TrimSpace(prof.UpstreamGemini)),
		}
	}

	// 3. Discover live daemons & probe /healthz.
	allDaemons := discoverLiveDaemons(version)
	daemons := allDaemons
	if explicitServe != "" {
		filtered := make([]daemonInstanceInfo, 0)
		for _, d := range allDaemons {
			if daemonMatchesTarget(d, explicitServe) {
				filtered = append(filtered, d)
			}
		}
		daemons = filtered
	}

	probeAddr := targetDialAddr
	if probeAddr == "" {
		if len(daemons) > 0 {
			probeAddr = daemons[0].Addr
		} else {
			probeAddr = firstNonEmpty(strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), defaultWrapReuseAddr)
		}
	}

	var health *daemonHealthSummary
	expectedToken, _ := readInstanceProofToken(probeAddr)
	if h, ok := probeDaemonHealthz(probeAddr, expectedToken, 1500*time.Millisecond); ok {
		health = h
	}
	running := len(daemons) > 0 || health != nil

	if *jsonOut {
		cfgPayload := map[string]any{
			"path":   cfgPath,
			"exists": cfgExists,
		}
		if cfgErr != nil {
			cfgPayload["error"] = cfgErr.Error()
		} else {
			cfgPayload["active_profile"] = firstNonEmpty(prof.Name, cfg.ActiveProfile, "default")
			cfgPayload["preset"] = preset
			cfgPayload["compiler_model"] = firstNonEmpty(strings.TrimSpace(prof.Model), "gpt-4o-mini")
			cfgPayload["compiler_configured"] = compilerConfigured
			cfgPayload["upstreams"] = upstreams
		}
		payload := map[string]any{
			"version":     version,
			"commit":      commit,
			"goos":        runtime.GOOS,
			"goarch":      runtime.GOARCH,
			"running":     running,
			"target_addr": probeAddr,
			"update":      upd,
			"config":      cfgPayload,
			"daemons":     daemons,
		}
		if cfgErr != nil {
			payload["error"] = fmt.Sprintf(cliText("无法读取或解析配置文件 %s: %v", "failed to load/parse config file %s: %v"), cfgPath, cfgErr)
		}
		if health != nil {
			payload["health"] = health
		}
		_ = writeCLIJSON(stdout, payload)
		if cfgErr != nil {
			return 1
		}
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	ui.Intro(fmt.Sprintf("Babel %s (%s/%s)", version, runtime.GOOS, runtime.GOARCH))
	if upd.UpdateAvailable {
		ui.StepWarn(fmt.Sprintf(
			cliText("发现新版本: %s -> %s（运行 `babel upgrade` 升级）", "Update available: %s -> %s (run `babel upgrade`)"),
			version, upd.LatestVersion,
		))
	}

	// Config block
	if cfgErr != nil {
		ui.StepErr(fmt.Sprintf(
			cliText("配置文件解析失败 (%s): %v", "Failed to load/parse config (%s): %v"),
			cfgPath, cfgErr,
		))
	} else {
		var cfgLines []string
		cfgStatus := cliText("已加载", "loaded")
		if !cfgExists {
			cfgStatus = cliText("未保存（默认配置）", "default (unsaved)")
		}
		cfgLines = append(cfgLines, fmt.Sprintf("%s: %s (%s)", cliText("配置文件", "Config"), cfgPath, cfgStatus))
		cfgLines = append(cfgLines, fmt.Sprintf("%s: %s  |  %s: %s",
			cliText("当前方案", "Profile"), firstNonEmpty(prof.Name, cfg.ActiveProfile, "default"),
			cliText("策略预设", "Preset"), preset,
		))
		compilerState := cliText("未配置密钥（仅本地无损压缩）", "no key (local-only compaction)")
		if compilerConfigured {
			compilerState = firstNonEmpty(strings.TrimSpace(prof.Model), "gpt-4o-mini")
		}
		cfgLines = append(cfgLines, fmt.Sprintf("%s: %s", cliText("编译模型", "Compiler"), compilerState))

		var upstreamParts []string
		if upstreams["anthropic"] != "" {
			upstreamParts = append(upstreamParts, "anthropic="+upstreams["anthropic"])
		}
		if upstreams["openai"] != "" {
			upstreamParts = append(upstreamParts, "openai="+upstreams["openai"])
		}
		if upstreams["gemini"] != "" {
			upstreamParts = append(upstreamParts, "gemini="+upstreams["gemini"])
		}
		if upstreams["default"] != "" {
			upstreamParts = append(upstreamParts, "default="+upstreams["default"])
		}
		if len(upstreamParts) == 0 {
			cfgLines = append(cfgLines, fmt.Sprintf("%s: %s", cliText("代理上游", "Upstreams"), cliText("未配置（运行 `babel init` 初始化）", "not configured (run `babel init`)")))
		} else {
			cfgLines = append(cfgLines, fmt.Sprintf("%s: %s", cliText("代理上游", "Upstreams"), strings.Join(upstreamParts, " | ")))
		}
		ui.Note(cliText("配置摘要", "Configuration"), strings.Join(cfgLines, "\n"))
	}

	// Daemons & health block
	if running {
		now := daemonNowFunc().UTC()
		if len(daemons) > 0 {
			primary := daemons[0]
			uptime := "-"
			if !primary.StartedAt.IsZero() {
				uptime = formatDaemonUptime(now.Sub(primary.StartedAt))
			}
			statusLine := fmt.Sprintf("http://%s  (PID %d, %s, %s, uptime %s)",
				primary.Addr, primary.PID, firstNonEmpty(primary.Version, "unknown"), firstNonEmpty(primary.Mode, "active"), uptime)
			ui.StepDone(cliText("代理运行中: ", "Proxy running: ") + statusLine)
			var drifted *daemonInstanceInfo
			for i := range daemons {
				if daemons[i].VersionDrift {
					drifted = &daemons[i]
					break
				}
			}
			if drifted != nil {
				restartCmd := daemonDriftRestartCmd(allDaemons)
				ui.StepWarn(fmt.Sprintf(
					cliText("守护进程版本 %s 与当前 CLI %s 不一致，建议重启：%s", "Daemon version %s differs from CLI %s; restart with `%s`"),
					drifted.Version, version, restartCmd,
				))
			}
			for _, extra := range daemons[1:] {
				ui.Info(fmt.Sprintf("  + http://%s (PID %d, %s, %s)", extra.Addr, extra.PID, firstNonEmpty(extra.Version, "unknown"), firstNonEmpty(extra.Mode, "active")))
			}
		} else if health != nil {
			ui.StepDone(fmt.Sprintf("%s http://%s (%s, %s)",
				cliText("代理运行中:", "Proxy running:"),
				health.Addr, firstNonEmpty(health.Version, "unknown"), firstNonEmpty(health.ProxyMode, "active"),
			))
			if isDaemonVersionDrifted(health.Version, version) {
				ui.StepWarn(fmt.Sprintf(
					cliText("运行中代理版本 %s 与当前 CLI %s 不一致，建议重启代理以切换至新版本。", "Running proxy version %s differs from CLI %s; restart the proxy to run the current binary."),
					health.Version, version,
				))
			}
		}
		if health != nil {
			var metricLines []string
			metricLines = append(metricLines, fmt.Sprintf(
				cliText("请求 %d | 采用 %d | 节省 %d tok | P95 %dms | 熔断 %s",
					"Requests %d | Adopted %d | Saved %d tok | P95 %dms | Circuit %s"),
				health.RequestsTotal, health.AdoptedTotal, health.SavedTokensTotal,
				health.CompileMsP95, firstNonEmpty(health.CircuitState, "closed"),
			))
			if health.PricingReady {
				metricLines = append(metricLines, fmt.Sprintf(
					cliText("净节省 %+d tok ($%+.4f)", "Net saved %+d tok ($%+.4f)"),
					health.NetSavedTokens, health.NetSavedUSD,
				))
			} else {
				metricLines = append(metricLines, fmt.Sprintf(
					cliText("净节省 %+d tok", "Net saved %+d tok"),
					health.NetSavedTokens,
				))
			}
			ui.Note(cliText("实时指标", "Live metrics"), strings.Join(metricLines, "\n"))
		}
		if cfgErr != nil {
			ui.Outro(cliText("配置错误", "Config error"))
			return 1
		}
		ui.Outro(cliText("状态正常", "Healthy"))
	} else {
		ui.Info(fmt.Sprintf(cliText("本地代理未在 %s 运行", "Local proxy is not running on %s"), probeAddr))
		ui.Note(cliText("快速启动", "Start proxy"), "babel serve\nbabel wrap -- claude")
		if cfgErr != nil {
			ui.Outro(cliText("配置错误", "Config error"))
			return 1
		}
		ui.Outro(cliText("代理离线", "Offline"))
	}
	return 0
}
