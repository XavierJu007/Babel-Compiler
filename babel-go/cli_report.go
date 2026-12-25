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
	"path/filepath"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// runCLIReport implements `babel report [--range 7d|24h|1h] [--format md|json] [-o <path>] [--serve host:port]`.
func runCLIReport(args []string, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"range":  true,
		"format": true,
		"o":      true,
		"output": true,
		"serve":  true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	rangeFlag := fs.String("range", reportDefaultRange, cliText("统计时间窗口：7d | 24h | 1h", "Time window: 7d | 24h | 1h"))
	formatFlag := fs.String("format", "md", cliText("导出格式：md | json", "Output format: md | json"))
	outFlag := fs.String("o", "", cliText("原子写入到指定文件路径（拒绝符号链接，0600 权限，保持 stdout 干净）", "Atomically write report to file path (rejects symlinks, 0600 mode, keeps stdout clean)"))
	outputAliasFlag := fs.String("output", "", cliText("-o 的别名", "Alias for -o"))
	serveFlag := fs.String("serve", "", cliText("本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Local loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)"))

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCLIReportUsage(stdout)
			return 0
		}
		return 2
	}

	outPath := strings.TrimSpace(*outFlag)
	aliasPath := strings.TrimSpace(*outputAliasFlag)
	if outPath != "" && aliasPath != "" && outPath != aliasPath {
		fmt.Fprintf(stderr, "[Error] %s\n", cliText("-o 与 --output 指定了不同路径", "-o and --output specify conflicting paths"))
		return 2
	}
	if outPath == "" {
		outPath = aliasPath
	}

	rawFormat := strings.ToLower(strings.TrimSpace(*formatFlag))
	emitJSONErr := rawFormat == "json" && outPath == ""
	writeUsageErr := func(msg string) int {
		if emitJSONErr {
			_ = writeCLIJSON(stdout, map[string]any{"error": msg})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %s\n", msg)
		return 2
	}

	if fs.NArg() > 0 {
		return writeUsageErr(fmt.Sprintf(
			cliText("babel report 不接受多余位置参数: %v", "babel report does not accept positional arguments: %v"),
			fs.Args(),
		))
	}

	rng, ok := normalizeReportRangeParam(*rangeFlag)
	if !ok {
		return writeUsageErr(fmt.Sprintf(
			cliText("无效的 --range 值 %q（仅支持 7d / 24h / 1h）", "invalid --range value %q (expected 7d, 24h, or 1h)"),
			*rangeFlag,
		))
	}
	formatKey, ok := normalizeReportFormatParam(*formatFlag, "md")
	if !ok {
		return writeUsageErr(fmt.Sprintf(
			cliText("无效的 --format 值 %q（仅支持 md / json）", "invalid --format value %q (expected md or json)"),
			*formatFlag,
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

	payload, source, err := loadCLIReportBytes(listenAddr, rng, formatKey)
	if err != nil {
		return writeCLIError(stderr, stdout, emitJSONErr, err.Error())
	}

	// Ensure UTF-8 without BOM regardless of source.
	payload, _ = stripUTF8BOMBytes(payload)

	if outPath != "" {
		if err := writeReportFileAtomic(outPath, payload); err != nil {
			return writeCLIError(stderr, stdout, false, err.Error())
		}
		fmt.Fprintf(stderr, cliText(
			"已导出脱敏节省报告 (%s, %s, %s) -> %s (%d 字节)\n",
			"Exported redacted savings report (%s, %s, %s) -> %s (%d bytes)\n",
		), rng, formatKey, source, outPath, len(payload))
		return 0
	}

	if _, err := stdout.Write(payload); err != nil {
		return writeCLIError(stderr, stdout, false, err.Error())
	}
	return 0
}

func printCLIReportUsage(w io.Writer) {
	fmt.Fprintln(w, cliText(
		`用法: babel report [--range 7d|24h|1h] [--format md|json] [-o <path>] [--serve host:port]

一键导出可安全分享（已脱敏，零密钥、零原始提示词、零本机用户名）的节省与护栏报告：
  --range 7d|24h|1h   统计时间窗口（默认 7d）
  --format md|json    输出格式：Markdown 或 JSON（默认 md）
  -o <path>           原子写入文件（拒绝符号链接，UTF-8 无 BOM，0600 权限；stdout 保持干净）
  --serve host:port   本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）

在线时优先通过环回 HMAC 实例证明校验后查询 /api/report；离线时自动以只读模式读取本地账本、X-Ray 快照与护栏配置。`,
		`Usage: babel report [--range 7d|24h|1h] [--format md|json] [-o <path>] [--serve host:port]

Export a privacy-redacted savings & guardrails report safe to share in Slack, Notion, GitHub, or PRs (zero API keys, zero raw prompts, zero local usernames):
  --range 7d|24h|1h   Reporting window (default 7d)
  --format md|json    Output format: Markdown or JSON (default md)
  -o <path>           Atomically write to file (rejects symlinks, UTF-8 without BOM, 0600 mode; keeps stdout clean)
  --serve host:port   Local loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)

Queries live loopback HMAC-verified /api/report first, falling back seamlessly to read-only local cost ledger, X-Ray snapshot, and guardrails config when offline.`,
	))
}

func loadCLIReportBytes(listenAddr, rng, formatKey string) ([]byte, string, error) {
	// Strictly verify loopback Babel instance HMAC proof BEFORE sending BABEL_AUTH_TOKEN.
	if verifiedAddr, _, alive := checkRunningBabelProxyWithToken(listenAddr); alive {
		rawDoc, statusCode, err := fetchVerifiedProxyReportRaw(verifiedAddr, rng, formatKey)
		if err == nil {
			if formatKey == "json" {
				var rep SavingsReportSummary
				if decErr := json.Unmarshal(rawDoc, &rep); decErr != nil {
					return nil, "", fmt.Errorf("%s: %v", cliText("解析 /api/report 响应失败", "failed to decode /api/report response"), decErr)
				}
				rep = sanitizeSavingsReportSummary(rep)
				pretty, encErr := encodeReportJSONPretty(rep)
				if encErr != nil {
					return nil, "", encErr
				}
				return pretty, "live_proxy", nil
			}
			cleanMD, _ := stripUTF8BOMBytes(rawDoc)
			if len(cleanMD) > 0 && cleanMD[len(cleanMD)-1] != '\n' {
				cleanMD = append(cleanMD, '\n')
			}
			return cleanMD, "live_proxy", nil
		}
		if statusCode == http.StatusUnauthorized {
			return nil, "", fmt.Errorf("%s", cliText(
				"运行中代理的 /api/report 返回 HTTP 401，请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试",
				"running proxy /api/report returned HTTP 401; export the matching BABEL_AUTH_TOKEN and retry",
			))
		}
		if statusCode != http.StatusNotFound {
			return nil, "", fmt.Errorf("%s: %s", cliText("查询运行中代理节省报告失败", "failed to query live proxy report"), sanitizeMCPError(err))
		}
		// HTTP 404 from an older live Babel binary -> fall through to read-only offline files.
	}

	rep, err := loadCLIReportOffline(rng, time.Now().UTC())
	if err != nil {
		return nil, "", err
	}
	if formatKey == "json" {
		pretty, encErr := encodeReportJSONPretty(rep)
		if encErr != nil {
			return nil, "", encErr
		}
		return pretty, "offline", nil
	}
	md := RenderSavingsReportMarkdown(rep)
	return []byte(md), "offline", nil
}

func fetchVerifiedProxyReportRaw(verifiedAddr, rng, formatKey string) ([]byte, int, error) {
	u := fmt.Sprintf("http://%s/api/report?range=%s&format=%s", verifiedAddr, rng, formatKey)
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
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("/api/report returned HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200))
	}
	return bodyBytes, resp.StatusCode, nil
}

func loadCLIReportOffline(rng string, now time.Time) (SavingsReportSummary, error) {
	// 1. Read-only load of local persisted cost ledger.
	lPath := ledgerFilePath()
	ledgerStore := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	if lPath != "" {
		if info, statErr := os.Lstat(lPath); statErr != nil {
			if !errors.Is(statErr, os.ErrNotExist) {
				return SavingsReportSummary{}, fmt.Errorf("%s (%s): %v", cliText("读取本地账本文件失败", "failed to stat local ledger file"), lPath, statErr)
			}
		} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return SavingsReportSummary{}, fmt.Errorf("%s (%s)", cliText("安全策略拒绝读取符号链接或非普通账本文件", "refusing to read symlink or non-regular ledger file"), lPath)
		} else if loadErr := ledgerStore.Load(lPath); loadErr != nil {
			return SavingsReportSummary{}, fmt.Errorf("%s (%s): %v", cliText("加载本地账本文件失败", "failed to load local ledger file"), lPath, loadErr)
		}
	}

	// 2. Read-only load of local persisted X-Ray snapshot.
	snapPath := xraySnapshotFilePath()
	xrayTracker := telemetry.NewXRayTracker(telemetry.DefaultMaxXRayEvents)
	if snapPath != "" {
		if info, statErr := os.Lstat(snapPath); statErr != nil {
			if !errors.Is(statErr, os.ErrNotExist) {
				return SavingsReportSummary{}, fmt.Errorf("%s (%s): %v", cliText("读取本地 X-Ray 快照失败", "failed to stat offline X-Ray snapshot"), snapPath, statErr)
			}
		} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return SavingsReportSummary{}, fmt.Errorf("%s (%s)", cliText("安全策略拒绝读取符号链接或非普通 X-Ray 快照", "refusing to read symlink or non-regular X-Ray snapshot"), snapPath)
		} else if loadErr := xrayTracker.Load(snapPath); loadErr != nil {
			return SavingsReportSummary{}, fmt.Errorf("%s (%s): %v", cliText("加载本地 X-Ray 快照失败", "failed to load offline X-Ray snapshot"), snapPath, loadErr)
		}
	}

	// 3. Read-only load of local persisted guardrails config + offline ledger spend.
	gPath := guardrailsConfigFilePath()
	_, tCfg, _, gErr := loadGuardrailsConfigFile(gPath)
	if gErr != nil {
		return SavingsReportSummary{}, fmt.Errorf("%s (%s): %v", cliText("读取本地护栏配置失败", "failed to load local guardrails config"), gPath, gErr)
	}
	hourlySpend := computeLedgerWindowSpendUSD(ledgerStore, "1h", now)
	dailySpend := computeLedgerWindowSpendUSD(ledgerStore, "24h", now)
	guardSummary := ReportGuardrailsSummary{
		AlertsTotal:        0,
		HourlySpendUSD:     hourlySpend,
		DailySpendUSD:      dailySpend,
		TierRoutingEnabled: tCfg.Enabled,
	}

	return buildSavingsReportSummary(rng, now, ledgerStore, xrayTracker, ReportSessionSummary{}, guardSummary)
}

func encodeReportJSONPretty(rep SavingsReportSummary) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeReportFileAtomic writes UTF-8 (without BOM) bytes atomically to targetPath with
// strict 0600 permissions while rejecting symlinks on both the target and ancestor dirs.
func writeReportFileAtomic(targetPath string, data []byte) error {
	raw := strings.TrimSpace(targetPath)
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return fmt.Errorf("%s", cliText("无效的输出文件路径", "invalid output file path"))
	}
	if strings.HasSuffix(raw, "/") || strings.HasSuffix(raw, string(filepath.Separator)) {
		return fmt.Errorf("%s: %s", cliText("输出目标不能是目录路径", "output path must be a file, not a directory"), raw)
	}
	cleaned := filepath.Clean(raw)
	if cleaned == "." || cleaned == ".." || cleaned == string(filepath.Separator) {
		return fmt.Errorf("%s: %s", cliText("无效的输出文件路径", "invalid output file path"), raw)
	}

	absTarget, err := filepath.Abs(cleaned)
	if err != nil {
		return err
	}
	parentDir := filepath.Dir(absTarget)

	// Walk existing ancestor directories top-down so symlinked parent directories are rejected
	// (while tolerating macOS OS-managed /var, /tmp, /etc top-level prefixes).
	if err := verifyNoSymlinkAncestors(parentDir, targetPath); err != nil {
		return err
	}

	// Reject existing symlink or non-regular file at the target path (including dangling symlinks).
	if err := verifyReportTargetNotSymlinkOrSpecial(absTarget, targetPath); err != nil {
		return err
	}

	if err := os.MkdirAll(parentDir, 0700); err != nil {
		return err
	}
	// Re-check parent dir after MkdirAll in case of races (allowing macOS OS symlinks like /tmp).
	if info, statErr := os.Lstat(parentDir); statErr != nil {
		return statErr
	} else if info.Mode()&os.ModeSymlink != 0 {
		if !isAllowedOSSymlinkPrefix(parentDir) {
			return fmt.Errorf("%s: %s", cliText("输出父目录不允许符号链接", "output parent directory must not be a symlink"), parentDir)
		}
		realInfo, realErr := os.Stat(parentDir)
		if realErr != nil || !realInfo.IsDir() {
			return fmt.Errorf("%s: %s", cliText("输出父目录不是有效目录", "output parent directory is not a valid directory"), parentDir)
		}
	} else if !info.IsDir() {
		return fmt.Errorf("%s: %s", cliText("输出父路径不是目录", "output parent path is not a directory"), parentDir)
	}

	cleanData, _ := stripUTF8BOMBytes(data)

	f, err := os.CreateTemp(parentDir, ".babel-report-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)

	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(cleanData); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	// Re-verify target right before rename to narrow TOCTOU window.
	if err := verifyReportTargetNotSymlinkOrSpecial(absTarget, targetPath); err != nil {
		return err
	}
	return os.Rename(tmp, absTarget)
}

func verifyReportTargetNotSymlinkOrSpecial(absTarget, displayPath string) error {
	info, err := os.Lstat(absTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s: %s", cliText("安全策略拒绝覆盖符号链接目标", "refusing to overwrite symlink"), displayPath)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s: %s", cliText("安全策略拒绝覆盖非普通文件", "refusing to overwrite non-regular file"), displayPath)
	}
	return nil
}

func verifyNoSymlinkAncestors(absDir, displayPath string) error {
	vol := filepath.VolumeName(absDir)
	rest := strings.TrimPrefix(absDir, vol)
	trimmed := strings.TrimLeft(rest, string(filepath.Separator))
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(trimmed), "/")
	cur := vol + string(filepath.Separator)
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Remaining deeper directories do not exist yet and will be created by MkdirAll.
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if isAllowedOSSymlinkPrefix(cur) {
				continue
			}
			return fmt.Errorf("%s: %s", cliText("安全策略拒绝通过符号链接目录写入", "refusing to write through symlink directory"), displayPath)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: %s", cliText("输出父路径不是目录", "output parent path is not a directory"), cur)
		}
	}
	return nil
}
