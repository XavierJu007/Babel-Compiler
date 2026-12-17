package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type serviceSpecOptions struct {
	OSName            string
	HomeDir           string
	BinPath           string
	ConfigPath        string
	ListenAddr        string
	Profile           string
	DryRun            bool
	ProxyDomains      string
	ToolResultKeep    int
	ToolResultKeepSet bool
	CompileBudget     string
	UpstreamURL       string
	UpstreamOpenAI    string
	UpstreamAnthropic string
	UpstreamGemini    string
}

func runCLIService(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printSubcommandHelp("service", stderr, stderr)
		return 2
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "-help" {
		printSubcommandHelp("service", stdout, stderr)
		return 0
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	switch action {
	case "print", "install", "uninstall":
	default:
		fmt.Fprintf(stderr, cliText(
			"[Error] 未知 service 子命令 %q；请使用 print、install 或 uninstall\n",
			"[Error] unknown service subcommand %q; expected print, install, or uninstall\n",
		), args[0])
		printSubcommandHelp("service", stderr, stderr)
		return 2
	}

	fs := flag.NewFlagSet("babel service", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	serveAddr := fs.String("serve", "127.0.0.1:8080", cliText("服务监听地址（默认 127.0.0.1:8080；可设为 0.0.0.0:18080 或本机局域网 IP 开启局域网访问）", "Listen address (default 127.0.0.1:8080; use 0.0.0.0:18080 or LAN IP for LAN access)"))
	profileName := fs.String("profile", "", cliText("可选：默认使用的模型配置方案名称", "Optional default model profile name"))
	dryRun := fs.Bool("dry-run", false, cliText("可选：以 Dry-Run 观察模式启动透明代理", "Optional: start proxy in Dry-Run observation mode"))
	proxyDomains := fs.String("proxy-domains", "", cliText("可选：透明代理默认领域（如 auto、coding-agent 或 off）", "Optional default proxy domains (auto, coding-agent, or off)"))
	toolResultKeep := fs.Int("tool-result-keep", 2, cliText("可选：历史工具输出保留最近未压缩轮次（0..20）", "Optional recent tool-result turns to keep uncompressed (0..20)"))
	compileBudget := fs.String("compile-budget", "", cliText("可选：代理单请求编译预算（如 5s / 10s / off）", "Optional per-request compile budget (e.g. 5s / 10s / off)"))
	upstreamURL := fs.String("upstream-url", "", cliText("可选：透明代理默认上游基址", "Optional default upstream base URL"))
	upstreamOpenAI := fs.String("upstream-openai", "", cliText("可选：OpenAI 专属上游基址", "Optional OpenAI upstream base URL"))
	upstreamAnthropic := fs.String("upstream-anthropic", "", cliText("可选：Anthropic 专属上游基址", "Optional Anthropic upstream base URL"))
	upstreamGemini := fs.String("upstream-gemini", "", cliText("可选：Gemini 专属上游基址", "Optional Gemini upstream base URL"))
	targetOS := fs.String("os", runtime.GOOS, cliText("目标系统：darwin | linux | windows", "Target OS: darwin | linux | windows"))
	binOverride := fs.String("bin", "", cliText("可选：babel 可执行文件路径（默认取当前程序路径）", "Optional path to babel executable (default: current binary)"))
	homeOverride := fs.String("home", "", cliText("可选：用户主目录覆盖路径", "Optional user home directory override"))
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("service", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "[Error] "+cliText("babel service 不接受多余位置参数", "babel service accepts no positional arguments"))
		return 2
	}

	explicitServe := false
	toolResultKeepSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "serve":
			explicitServe = true
		case "tool-result-keep":
			toolResultKeepSet = true
		}
	})

	host, port, nonLoopback, err := serverListenAddress(strings.TrimSpace(*serveAddr))
	if err != nil {
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 1
	}
	if port == "0" {
		fmt.Fprintln(stderr, "[Error] "+cliText("后台服务必须使用固定端口，不能使用随机端口 0（例如 127.0.0.1:8080）", "background service requires a fixed port; ephemeral port 0 is not allowed (e.g. 127.0.0.1:8080)"))
		return 1
	}
	listenAddr := net.JoinHostPort(host, port)

	for _, field := range []struct {
		name string
		val  string
	}{
		{"-profile", *profileName},
		{"-proxy-domains", *proxyDomains},
		{"-compile-budget", *compileBudget},
		{"-upstream-url", *upstreamURL},
		{"-upstream-openai", *upstreamOpenAI},
		{"-upstream-anthropic", *upstreamAnthropic},
		{"-upstream-gemini", *upstreamGemini},
		{"-bin", *binOverride},
		{"-home", *homeOverride},
	} {
		if containsASCIIControl(field.val) {
			fmt.Fprintf(stderr, "[Error] %s %s\n", field.name, cliText("包含非法控制字符", "contains illegal control characters"))
			return 1
		}
	}

	if toolResultKeepSet && (*toolResultKeep < 0 || *toolResultKeep > 20) {
		fmt.Fprintln(stderr, "[Error] "+cliText("-tool-result-keep 必须位于 0..20 区间", "-tool-result-keep must be between 0 and 20"))
		return 1
	}

	trimmedDomains := strings.TrimSpace(*proxyDomains)
	if trimmedDomains != "" {
		if _, err := parseProxyDefaultDomains(trimmedDomains); err != nil {
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("-proxy-domains 无效", "invalid -proxy-domains"), err)
			return 1
		}
	}

	trimmedBudget := strings.TrimSpace(*compileBudget)
	if trimmedBudget != "" {
		if err := validateServiceCompileBudget(trimmedBudget); err != nil {
			fmt.Fprintf(stderr, "[Error] %v\n", err)
			return 1
		}
	}

	for _, up := range []struct {
		flagName string
		raw      string
	}{
		{"-upstream-url", strings.TrimSpace(*upstreamURL)},
		{"-upstream-openai", strings.TrimSpace(*upstreamOpenAI)},
		{"-upstream-anthropic", strings.TrimSpace(*upstreamAnthropic)},
		{"-upstream-gemini", strings.TrimSpace(*upstreamGemini)},
	} {
		if up.raw == "" {
			continue
		}
		if err := validateOutboundURL(up.raw); err != nil {
			fmt.Fprintf(stderr, "[Error] %s %s: %v\n", up.flagName, cliText("URL 未通过出站安全校验", "URL failed outbound security check"), err)
			return 1
		}
	}

	osName := strings.ToLower(strings.TrimSpace(*targetOS))
	if osName == "macos" {
		osName = "darwin"
	}

	prof := strings.TrimSpace(*profileName)
	binPath := strings.TrimSpace(*binOverride)
	if binPath == "" {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("无法确定 babel 可执行文件路径", "cannot determine babel executable path"), exeErr)
			return 1
		}
		binPath = exe
	} else if osName == "darwin" || osName == "linux" {
		if !strings.HasPrefix(binPath, "/") {
			if runtime.GOOS != "windows" {
				absBin, absErr := filepath.Abs(binPath)
				if absErr != nil {
					fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("无法解析 -bin 绝对路径", "cannot resolve absolute -bin path"), absErr)
					return 1
				}
				binPath = absBin
			}
			if !strings.HasPrefix(binPath, "/") {
				fmt.Fprintf(stderr, "[Error] %s\n", cliText("-bin 在 macOS/Linux 服务中必须是绝对路径", "-bin must be an absolute path for darwin/linux service units"))
				return 1
			}
		}
	}

	homeOverrideTrimmed := strings.TrimSpace(*homeOverride)
	homeDir := homeOverrideTrimmed
	if homeDir == "" {
		dir, homeErr := os.UserHomeDir()
		if homeErr != nil {
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("无法获取用户主目录", "cannot resolve user home directory"), homeErr)
			return 1
		}
		homeDir = dir
	}

	configPathArg := ""
	if homeOverrideTrimmed == "" {
		if cfgOverride := strings.TrimSpace(currentConfigPathOverride()); cfgOverride != "" {
			if containsASCIIControl(cfgOverride) {
				fmt.Fprintf(stderr, "[Error] --config %s\n", cliText("包含非法控制字符", "contains illegal control characters"))
				return 1
			}
			cfgOverride = expandConfigHomePrefix(cfgOverride)
			if (osName == "darwin" || osName == "linux") && !strings.HasPrefix(cfgOverride, "/") && runtime.GOOS != "windows" {
				if absCfg, absErr := filepath.Abs(cfgOverride); absErr == nil {
					cfgOverride = absCfg
				}
			} else if osName == "windows" && runtime.GOOS == "windows" && !filepath.IsAbs(cfgOverride) {
				if absCfg, absErr := filepath.Abs(cfgOverride); absErr == nil {
					cfgOverride = absCfg
				}
			}
			configPathArg = cfgOverride
		}
	}

	spec, err := buildServiceSpec(serviceSpecOptions{
		OSName:            osName,
		HomeDir:           homeDir,
		BinPath:           binPath,
		ConfigPath:        configPathArg,
		ListenAddr:        listenAddr,
		Profile:           prof,
		DryRun:            *dryRun,
		ProxyDomains:      trimmedDomains,
		ToolResultKeep:    *toolResultKeep,
		ToolResultKeepSet: toolResultKeepSet,
		CompileBudget:     trimmedBudget,
		UpstreamURL:       strings.TrimSpace(*upstreamURL),
		UpstreamOpenAI:    strings.TrimSpace(*upstreamOpenAI),
		UpstreamAnthropic: strings.TrimSpace(*upstreamAnthropic),
		UpstreamGemini:    strings.TrimSpace(*upstreamGemini),
	})
	if err != nil {
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 1
	}

	envVars := detectServiceEnvSecretRefs(homeDir, homeOverrideTrimmed != "", prof)

	switch action {
	case "print":
		fmt.Fprint(stdout, spec.content)
		writeServiceEnvVarWarning(stderr, osName, envVars)
		writeServiceRuntimeEnvGuidance(stderr, osName, listenAddr, nonLoopback, explicitServe)
		return 0
	case "install":
		if spec.extraDir != "" {
			if err := os.MkdirAll(spec.extraDir, 0700); err != nil {
				fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("创建目录失败", "failed to create directory"), err)
				return 1
			}
		}
		if err := os.MkdirAll(filepath.Dir(spec.unitPath), 0700); err != nil {
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("创建服务配置目录失败", "failed to create service config directory"), err)
			return 1
		}
		if err := writePrivateFileAtomic(spec.unitPath, []byte(spec.content)); err != nil {
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("写入服务文件失败", "failed to write service unit"), err)
			return 1
		}
		fmt.Fprintf(stdout, "[OK] %s: %s\n", cliText("已写入用户级服务文件", "Wrote user service unit"), spec.unitPath)
		fmt.Fprintf(stdout, "%s:\n  %s\n", cliText("启用命令", "Enable with"), spec.enableHint)
		writeServiceEnvVarWarning(stderr, osName, envVars)
		writeServiceRuntimeEnvGuidance(stderr, osName, listenAddr, nonLoopback, explicitServe)
		return 0
	case "uninstall":
		removed := false
		if err := os.Remove(spec.unitPath); err == nil {
			removed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("删除服务文件失败", "failed to remove service unit"), err)
			return 1
		}
		if removed {
			fmt.Fprintf(stdout, "[OK] %s: %s\n", cliText("已删除服务文件", "Removed service unit"), spec.unitPath)
		} else {
			fmt.Fprintf(stdout, "[OK] %s: %s\n", cliText("未找到已安装的服务文件", "No installed service unit found"), spec.unitPath)
		}
		fmt.Fprintf(stdout, "%s:\n  %s\n", cliText("停止/卸载命令", "Stop/disable with"), spec.disableHint)
		return 0
	default:
		return 2
	}
}

func writePrivateFileAtomic(targetPath string, data []byte) error {
	if info, err := os.Lstat(targetPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s: %s", cliText("拒绝覆盖符号链接目标", "refusing to overwrite symlink target"), targetPath)
	}
	dir := filepath.Dir(targetPath)
	f, err := os.CreateTemp(dir, ".babel-service-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, targetPath)
}

type serviceSpec struct {
	unitPath    string
	extraDir    string
	content     string
	enableHint  string
	disableHint string
}

func serviceXMLEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func containsASCIIControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func quoteSystemdArg(s string) string {
	escaped := strings.ReplaceAll(s, `%`, `%%`)
	if escaped == "" || strings.ContainsAny(escaped, " \t\"'\\$;") {
		escaped = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`).Replace(escaped)
		return `"` + escaped + `"`
	}
	return escaped
}

func quotePOSIXShellSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func quotePowerShellSingle(s string) string {
	replacer := strings.NewReplacer(
		"'", "''",
		"\u2018", "\u2018\u2018",
		"\u2019", "\u2019\u2019",
		"\u201a", "\u201a\u201a",
		"\u201b", "\u201b\u201b",
	)
	return "'" + replacer.Replace(s) + "'"
}

func validateServiceCompileBudget(raw string) error {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch lower {
	case "0", "off", "false", "no":
		return nil
	}
	dur, err := time.ParseDuration(lower)
	if err != nil || dur <= 0 {
		return fmt.Errorf(cliText("-compile-budget 无效 %q（示例：5s、10s 或 off）", "invalid -compile-budget %q (examples: 5s, 10s, or off)"), raw)
	}
	return nil
}

func buildServiceSpec(opts serviceSpecOptions) (serviceSpec, error) {
	osName := opts.OSName
	homeDir := opts.HomeDir
	binPath := opts.BinPath
	listenAddr := opts.ListenAddr

	if (osName == "darwin" || osName == "linux") && binPath != "" && !strings.HasPrefix(binPath, "/") && !filepath.IsAbs(binPath) {
		if runtime.GOOS != "windows" {
			absBin, absErr := filepath.Abs(binPath)
			if absErr != nil {
				return serviceSpec{}, fmt.Errorf("%s: %w", cliText("无法解析 -bin 绝对路径", "cannot resolve absolute -bin path"), absErr)
			}
			binPath = absBin
		}
		if !strings.HasPrefix(binPath, "/") {
			return serviceSpec{}, fmt.Errorf("%s", cliText("-bin 在 macOS/Linux 服务中必须是绝对路径", "-bin must be an absolute path for darwin/linux service units"))
		}
	}

	var execArgs []string
	if opts.ConfigPath != "" {
		execArgs = append(execArgs, "--config", opts.ConfigPath)
	}
	execArgs = append(execArgs, "-serve", listenAddr)
	if opts.Profile != "" {
		execArgs = append(execArgs, "-profile", opts.Profile)
	}
	if opts.DryRun {
		execArgs = append(execArgs, "-dry-run")
	}
	if opts.ProxyDomains != "" {
		execArgs = append(execArgs, "-proxy-domains", opts.ProxyDomains)
	}
	if opts.ToolResultKeepSet {
		execArgs = append(execArgs, "-tool-result-keep", strconv.Itoa(opts.ToolResultKeep))
	}
	if opts.CompileBudget != "" {
		execArgs = append(execArgs, "-compile-budget", opts.CompileBudget)
	}
	if opts.UpstreamURL != "" {
		execArgs = append(execArgs, "-upstream-url", opts.UpstreamURL)
	}
	if opts.UpstreamOpenAI != "" {
		execArgs = append(execArgs, "-upstream-openai", opts.UpstreamOpenAI)
	}
	if opts.UpstreamAnthropic != "" {
		execArgs = append(execArgs, "-upstream-anthropic", opts.UpstreamAnthropic)
	}
	if opts.UpstreamGemini != "" {
		execArgs = append(execArgs, "-upstream-gemini", opts.UpstreamGemini)
	}

	switch osName {
	case "darwin":
		unitPath := filepath.Join(homeDir, "Library", "LaunchAgents", "com.babel-compiler.proxy.plist")
		logDir := filepath.Join(homeDir, "Library", "Logs")
		stdoutLog := filepath.ToSlash(filepath.Join(logDir, "babel-proxy.out.log"))
		stderrLog := filepath.ToSlash(filepath.Join(logDir, "babel-proxy.err.log"))
		binVal := filepath.ToSlash(binPath)

		var progArgs strings.Builder
		fmt.Fprintf(&progArgs, "\t\t<string>%s</string>\n", serviceXMLEscape(binVal))
		for _, arg := range execArgs {
			fmt.Fprintf(&progArgs, "\t\t<string>%s</string>\n", serviceXMLEscape(arg))
		}
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.babel-compiler.proxy</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, progArgs.String(), serviceXMLEscape(stdoutLog), serviceXMLEscape(stderrLog))
		plistSlash := filepath.ToSlash(unitPath)
		return serviceSpec{
			unitPath:    unitPath,
			extraDir:    logDir,
			content:     plist,
			enableHint:  fmt.Sprintf("launchctl bootstrap gui/$(id -u) %s", quotePOSIXShellSingle(plistSlash)),
			disableHint: `launchctl bootout gui/$(id -u)/com.babel-compiler.proxy`,
		}, nil

	case "linux":
		unitPath := filepath.Join(homeDir, ".config", "systemd", "user", "babel-proxy.service")
		var cmdParts []string
		cmdParts = append(cmdParts, quoteSystemdArg(filepath.ToSlash(binPath)))
		for _, arg := range execArgs {
			cmdParts = append(cmdParts, quoteSystemdArg(arg))
		}
		unit := fmt.Sprintf(`[Unit]
Description=Babel Compiler Transparent Proxy (%s)
After=network-online.target

[Service]
Type=simple
EnvironmentFile=-%%h/.config/babel/service.env
ExecStart=%s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, listenAddr, strings.Join(cmdParts, " "))
		return serviceSpec{
			unitPath:    unitPath,
			content:     unit,
			enableHint:  "systemctl --user daemon-reload && systemctl --user enable --now babel-proxy.service",
			disableHint: "systemctl --user disable --now babel-proxy.service",
		}, nil

	case "windows":
		scriptPath := filepath.Join(homeDir, ".babel", "babel-proxy-service.ps1")
		var argExprs []string
		for _, arg := range execArgs {
			argExprs = append(argExprs, quotePowerShellSingle(arg))
		}
		// Prepend UTF-8 BOM so Windows PowerShell 5.1 parses non-ASCII paths cleanly.
		psScript := fmt.Sprintf("\xef\xbb\xbf# Babel Compiler user-level proxy launcher (%s)\n& %s %s\n",
			listenAddr, quotePowerShellSingle(binPath), strings.Join(argExprs, " "))
		// Use a PowerShell-native Register-ScheduledTask command with single-quoted literals
		// so spaces, quotes, $, and %VAR% in scriptPath are never mangled or expanded.
		psFileArg := `'-NoProfile -ExecutionPolicy Bypass -WindowStyle Hidden -File "' + (` + quotePowerShellSingle(scriptPath) + ` -replace '"','\"') + '"'`
		return serviceSpec{
			unitPath:    scriptPath,
			content:     psScript,
			enableHint:  fmt.Sprintf(`Register-ScheduledTask -TaskName 'BabelProxy' -Action (New-ScheduledTaskAction -Execute 'powershell.exe' -Argument (%s)) -Trigger (New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME) -Force`, psFileArg),
			disableHint: `Unregister-ScheduledTask -TaskName 'BabelProxy' -Confirm:$false`,
		}, nil

	default:
		return serviceSpec{}, fmt.Errorf(cliText("不支持的操作系统 %q；请使用 darwin、linux 或 windows", "unsupported OS %q; expected darwin, linux, or windows"), osName)
	}
}

func detectServiceEnvSecretRefs(homeDir string, homeOverridden bool, profileName string) []string {
	var cfg Config
	if homeOverridden {
		var err error
		cfg, err = loadConfigFromDiskChecked(filepath.Join(homeDir, ".babel_config.json"))
		if err != nil {
			return nil
		}
	} else {
		cfg = loadConfig()
	}

	var active Profile
	if profileName != "" {
		p, ok := cfg.Profiles[profileName]
		if !ok {
			return nil
		}
		p.Name = profileName
		active = p
	} else {
		active = getActiveProfile(cfg, "")
	}

	seenProfiles := make(map[string]bool)
	seenVars := make(map[string]bool)
	var collect func(p Profile)
	collect = func(p Profile) {
		if isEnvSecretRef(p.APIKey) {
			varName := strings.TrimPrefix(strings.TrimSpace(p.APIKey), "env:")
			if envSecretRefPattern.MatchString(varName) {
				seenVars[varName] = true
			}
		}
		for _, linked := range []string{p.AuditProfile, p.ReaderProfile, p.FallbackProfile} {
			name := strings.TrimSpace(linked)
			if name == "" || seenProfiles[name] {
				continue
			}
			if sub, ok := cfg.Profiles[name]; ok {
				seenProfiles[name] = true
				collect(sub)
			}
		}
	}
	if active.Name != "" {
		seenProfiles[active.Name] = true
	}
	collect(active)
	if len(seenVars) == 0 {
		return nil
	}
	vars := make([]string, 0, len(seenVars))
	for v := range seenVars {
		vars = append(vars, v)
	}
	sort.Strings(vars)
	return vars
}

func writeServiceEnvVarWarning(w io.Writer, osName string, envVars []string) {
	if len(envVars) == 0 {
		return
	}
	refs := make([]string, len(envVars))
	for i, v := range envVars {
		refs[i] = "env:" + v
	}
	fmt.Fprintf(w, cliText(
		"[Warning] 当前配置使用了环境变量密钥引用 (%s)；后台服务不会自动继承 ~/.zshrc / ~/.bashrc 中的 export，且 Babel 不会把明文密钥写入服务文件。\n",
		"[Warning] Profile uses environment variable key reference(s) (%s); background services do not inherit shell exports from ~/.zshrc or ~/.bashrc, and Babel never writes plaintext keys into service files.\n",
	), strings.Join(refs, ", "))
	switch osName {
	case "darwin":
		for _, v := range envVars {
			fmt.Fprintf(w, cliText(
				"  请先注入环境变量再启动 launchd 服务（当前登录会话有效）：launchctl setenv %s \"<你的密钥>\"\n",
				"  Set the environment variable before loading the launchd service (current login session): launchctl setenv %s \"<your-key>\"\n",
			), v)
		}
	case "linux":
		fmt.Fprint(w, cliText(
			"  请将密钥写入 chmod 600 的 ~/.config/babel/service.env（每行 VAR=VALUE，服务已配置 EnvironmentFile=-%h/.config/babel/service.env），或运行：\n",
			"  Write keys into a chmod 600 ~/.config/babel/service.env file (VAR=VALUE per line; unit uses EnvironmentFile=-%h/.config/babel/service.env), or run:\n",
		))
		for _, v := range envVars {
			fmt.Fprintf(w, cliText(
				"    systemctl --user set-environment %s=\"<你的密钥>\"\n",
				"    systemctl --user set-environment %s=\"<your-key>\"\n",
			), v)
		}
	case "windows":
		for _, v := range envVars {
			fmt.Fprintf(w, cliText(
				"  请运行 setx %s \"<你的密钥>\" 写入用户级环境变量后重启/触发计划任务。\n",
				"  Run setx %s \"<your-key>\" to persist the user environment variable, then restart the scheduled task.\n",
			), v)
		}
	}
}

func writeServiceRuntimeEnvGuidance(w io.Writer, osName, listenAddr string, nonLoopback, explicitServe bool) {
	hasAuthToken := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN")) != ""
	if hasAuthToken {
		fmt.Fprint(w, cliText(
			"[Warning] 当前环境已设置 BABEL_AUTH_TOKEN；后台服务不会自动继承 shell export，且 Babel 不会把管理口令明文写入服务文件。\n",
			"[Warning] BABEL_AUTH_TOKEN is set in your shell; background services do not inherit shell exports, and Babel never writes management tokens into service files.\n",
		))
		switch osName {
		case "darwin":
			fmt.Fprint(w, cliText(
				"  请运行 launchctl setenv BABEL_AUTH_TOKEN \"<你的管理口令>\" 后启动/重启服务。\n",
				"  Run launchctl setenv BABEL_AUTH_TOKEN \"<your-management-token>\" before starting/restarting the service.\n",
			))
		case "linux":
			fmt.Fprint(w, cliText(
				"  请将 BABEL_AUTH_TOKEN=\"<你的管理口令>\" 写入 chmod 600 的 ~/.config/babel/service.env，或运行 systemctl --user set-environment BABEL_AUTH_TOKEN=\"<你的管理口令>\"。\n",
				"  Write BABEL_AUTH_TOKEN=\"<your-management-token>\" into chmod 600 ~/.config/babel/service.env, or run systemctl --user set-environment BABEL_AUTH_TOKEN=\"<your-management-token>\".\n",
			))
		case "windows":
			fmt.Fprint(w, cliText(
				"  请运行 setx BABEL_AUTH_TOKEN \"<你的管理口令>\" 写入用户级环境变量后重启/触发计划任务。\n",
				"  Run setx BABEL_AUTH_TOKEN \"<your-management-token>\" and restart the scheduled task.\n",
			))
		}
	} else if nonLoopback {
		fmt.Fprintf(w, cliText(
			"[Warning] 当前服务监听非环回地址 (%s) 且未检测到 BABEL_AUTH_TOKEN；建议为后台服务配置 BABEL_AUTH_TOKEN 保护 /api/* 管理接口（不影响 /v1/* 与 /v1beta/* 代理转发）。\n",
			"[Warning] Service listens on non-loopback address (%s) without BABEL_AUTH_TOKEN; set BABEL_AUTH_TOKEN to protect /api/* management endpoints (does not affect /v1/* or /v1beta/* traffic).\n",
		), listenAddr)
		switch osName {
		case "darwin":
			fmt.Fprint(w, cliText(
				"  例如：launchctl setenv BABEL_AUTH_TOKEN \"<随机高熵口令>\"\n",
				"  Example: launchctl setenv BABEL_AUTH_TOKEN \"<high-entropy-token>\"\n",
			))
		case "linux":
			fmt.Fprint(w, cliText(
				"  例如写入 chmod 600 的 ~/.config/babel/service.env（BABEL_AUTH_TOKEN=...）或运行 systemctl --user set-environment BABEL_AUTH_TOKEN=\"<随机高熵口令>\"\n",
				"  Example: write BABEL_AUTH_TOKEN=... to chmod 600 ~/.config/babel/service.env or run systemctl --user set-environment BABEL_AUTH_TOKEN=\"<high-entropy-token>\"\n",
			))
		case "windows":
			fmt.Fprint(w, cliText(
				"  例如：setx BABEL_AUTH_TOKEN \"<随机高熵口令>\"\n",
				"  Example: setx BABEL_AUTH_TOKEN \"<high-entropy-token>\"\n",
			))
		}
	}
	if !explicitServe && strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")) != "" {
		fmt.Fprintf(w, cliText(
			"[Info] 当前环境设置了 BABEL_SERVE_ADDR，但服务单元已在启动参数中显式固定 -serve %s；如需更改监听地址请向 babel service 传入 -serve。\n",
			"[Info] BABEL_SERVE_ADDR is set in your shell, but the generated service unit pins -serve %s; pass -serve to `babel service` to change it.\n",
		), listenAddr)
	}
}
