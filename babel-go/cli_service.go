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
	"strings"
)

func runCLIService(args []string, stdout, stderr io.Writer) int {
	usage := func(w io.Writer) {
		fmt.Fprintf(w, "用法: babel service <print|install|uninstall> [-serve 127.0.0.1:8080] [-profile 方案] [-dry-run] [-os darwin|linux|windows]\n\n")
		fmt.Fprintf(w, "生成、写入或卸载用户级后台服务单元（launchd / systemd --user / Windows 任务计划），仅允许本机环回监听。\n")
	}
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "-help" {
		usage(stdout)
		return 0
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	switch action {
	case "print", "install", "uninstall":
	default:
		fmt.Fprintf(stderr, "[Error] 未知 service 子命令 %q；请使用 print、install 或 uninstall\n", args[0])
		usage(stderr)
		return 2
	}

	fs := flag.NewFlagSet("babel service", flag.ContinueOnError)
	fs.SetOutput(stderr)
	serveAddr := fs.String("serve", "127.0.0.1:8080", "服务监听地址（仅允许环回地址）")
	profileName := fs.String("profile", "", "可选：默认使用的模型配置方案名称")
	dryRun := fs.Bool("dry-run", false, "可选：以 Dry-Run 观察模式启动透明代理")
	targetOS := fs.String("os", runtime.GOOS, "目标系统：darwin | linux | windows")
	binOverride := fs.String("bin", "", "可选：babel 可执行文件路径（默认取当前程序路径）")
	homeOverride := fs.String("home", "", "可选：用户主目录覆盖路径")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "[Error] babel service 不接受多余位置参数")
		return 2
	}

	host, port, err := loopbackListenAddress(strings.TrimSpace(*serveAddr))
	if err != nil {
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 1
	}
	listenAddr := net.JoinHostPort(host, port)

	for _, field := range []struct {
		name string
		val  string
	}{
		{"-profile", *profileName},
		{"-bin", *binOverride},
		{"-home", *homeOverride},
	} {
		if strings.ContainsAny(field.val, "\r\n\x00") {
			fmt.Fprintf(stderr, "[Error] %s 包含非法控制字符\n", field.name)
			return 1
		}
	}

	prof := strings.TrimSpace(*profileName)
	binPath := strings.TrimSpace(*binOverride)
	if binPath == "" {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			fmt.Fprintf(stderr, "[Error] 无法确定 babel 可执行文件路径: %v\n", exeErr)
			return 1
		}
		binPath = exe
	}
	homeDir := strings.TrimSpace(*homeOverride)
	if homeDir == "" {
		dir, homeErr := os.UserHomeDir()
		if homeErr != nil {
			fmt.Fprintf(stderr, "[Error] 无法获取用户主目录: %v\n", homeErr)
			return 1
		}
		homeDir = dir
	}

	osName := strings.ToLower(strings.TrimSpace(*targetOS))
	if osName == "macos" {
		osName = "darwin"
	}
	spec, err := buildServiceSpec(osName, homeDir, binPath, listenAddr, prof, *dryRun)
	if err != nil {
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 1
	}

	switch action {
	case "print":
		fmt.Fprint(stdout, spec.content)
		return 0
	case "install":
		if spec.extraDir != "" {
			if err := os.MkdirAll(spec.extraDir, 0755); err != nil {
				fmt.Fprintf(stderr, "[Error] 创建目录失败: %v\n", err)
				return 1
			}
		}
		if err := os.MkdirAll(filepath.Dir(spec.unitPath), 0755); err != nil {
			fmt.Fprintf(stderr, "[Error] 创建服务配置目录失败: %v\n", err)
			return 1
		}
		if err := os.WriteFile(spec.unitPath, []byte(spec.content), 0644); err != nil {
			fmt.Fprintf(stderr, "[Error] 写入服务文件失败: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "[OK] 已写入用户级服务文件: %s\n", spec.unitPath)
		fmt.Fprintf(stdout, "启用命令:\n  %s\n", spec.enableHint)
		return 0
	case "uninstall":
		removed := false
		if err := os.Remove(spec.unitPath); err == nil {
			removed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "[Error] 删除服务文件失败: %v\n", err)
			return 1
		}
		if removed {
			fmt.Fprintf(stdout, "[OK] 已删除服务文件: %s\n", spec.unitPath)
		} else {
			fmt.Fprintf(stdout, "[OK] 未找到已安装的服务文件: %s\n", spec.unitPath)
		}
		fmt.Fprintf(stdout, "停止/卸载命令:\n  %s\n", spec.disableHint)
		return 0
	default:
		return 2
	}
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

func quoteSystemdArg(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\"'\\$") {
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`).Replace(s)
		return `"` + escaped + `"`
	}
	return s
}

func quotePowerShellSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func buildServiceSpec(osName, homeDir, binPath, listenAddr, profile string, dryRun bool) (serviceSpec, error) {
	execArgs := []string{"-serve", listenAddr}
	if profile != "" {
		execArgs = append(execArgs, "-profile", profile)
	}
	if dryRun {
		execArgs = append(execArgs, "-dry-run")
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
			enableHint:  fmt.Sprintf("launchctl bootstrap gui/$(id -u) %q", plistSlash),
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
		psScript := fmt.Sprintf("# Babel Compiler user-level proxy launcher (%s)\n& %s %s\n",
			listenAddr, quotePowerShellSingle(binPath), strings.Join(argExprs, " "))
		return serviceSpec{
			unitPath:    scriptPath,
			content:     psScript,
			enableHint:  fmt.Sprintf(`schtasks /Create /TN "BabelProxy" /SC ONLOGON /RL LIMITED /TR "powershell.exe -NoProfile -ExecutionPolicy Bypass -WindowStyle Hidden -File \"%s\"" /F`, scriptPath),
			disableHint: `schtasks /Delete /TN "BabelProxy" /F`,
		}, nil

	default:
		return serviceSpec{}, fmt.Errorf("不支持的操作系统 %q；请使用 darwin、linux 或 windows", osName)
	}
}
