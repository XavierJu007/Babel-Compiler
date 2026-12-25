package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

func runCLIMCPFilter(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runCLIMCPFilterList(nil, stdout, stderr)
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printSubcommandHelp("mcp-filter", stdout, stderr)
		return 0
	case "list", "ls":
		return runCLIMCPFilterList(args[1:], stdout, stderr)
	case "block":
		return runCLIMCPFilterBlockUnblock(args[1:], "block_server", stdout, stderr)
	case "unblock":
		return runCLIMCPFilterBlockUnblock(args[1:], "unblock_server", stdout, stderr)
	case "mode":
		return runCLIMCPFilterMode(args[1:], stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runCLIMCPFilterList(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "[Error] %s: %q (%s: list | block | unblock | mode)\n",
			cliText("未知 mcp-filter 子命令", "unknown mcp-filter subcommand"),
			args[0],
			cliText("可用动作", "available"),
		)
		return 2
	}
}

func runCLIMCPFilterList(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{"profile": true})
	fs := flag.NewFlagSet("mcp-filter list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	profileFlag := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("mcp-filter", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("babel mcp-filter list 不接受多余位置参数", "babel mcp-filter list accepts no positional arguments"), fs.Args()))
		return 2
	}
	cfg, cfgPath, _, cfgErr := loadCLIConfigChecked()
	if cfgErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("无法读取或解析配置文件 %s: %v", "failed to load/parse config file %s: %v"),
			cfgPath, cfgErr,
		))
	}
	target := strings.TrimSpace(*profileFlag)
	if target != "" {
		if _, ok := cfg.Profiles[target]; !ok {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s", cliText("配置方案不存在", "profile not found"), target))
		}
	}
	p := getActiveProfile(cfg, target)
	pol := normalizeMCPToolPolicyForAPI(p.MCPToolPolicy)
	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"config_path":     cfgPath,
			"profile":         p.Name,
			"mcp_tool_policy": pol,
		})
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	ui.Intro(fmt.Sprintf("%s [%s]", cliText("MCP 工具过滤与动态注入策略", "MCP Tool Filter & Dynamic Injection Policy"), p.Name))
	modeLine := pol.DynamicMode
	if pol.DynamicMode != mcpDynamicModeOff {
		maxTools := pol.MaxDynamicTools
		if maxTools <= 0 {
			maxTools = defaultMaxDynamicMCPTools
		}
		modeLine = fmt.Sprintf("%s (max_dynamic_tools=%d)", pol.DynamicMode, maxTools)
	}
	ui.Info(fmt.Sprintf("%s: %s", cliText("动态注入模式", "Dynamic mode"), modeLine))
	if len(pol.BlockedServers) > 0 {
		ui.Info(fmt.Sprintf("%s (%d): %s", cliText("已屏蔽 MCP 服务", "Blocked servers"), len(pol.BlockedServers), strings.Join(pol.BlockedServers, ", ")))
	} else {
		ui.Info(fmt.Sprintf("%s: %s", cliText("已屏蔽 MCP 服务", "Blocked servers"), cliText("(无)", "(none)")))
	}
	if len(pol.BlockedTools) > 0 {
		ui.Info(fmt.Sprintf("%s (%d): %s", cliText("已屏蔽工具模式", "Blocked tools"), len(pol.BlockedTools), strings.Join(pol.BlockedTools, ", ")))
	}
	if len(pol.AllowedServers) > 0 {
		ui.Info(fmt.Sprintf("%s (%d): %s", cliText("白名单常驻服务", "Allowed servers"), len(pol.AllowedServers), strings.Join(pol.AllowedServers, ", ")))
	}
	if !isMCPToolPolicyActive(pol) {
		ui.Info(cliText(
			"当前策略未激活。可使用 `babel mcp-filter block <server>` 屏蔽僵尸 MCP，或 `babel mcp-filter mode monotonic` 开启缓存友好按需注入。",
			"Filter is currently inactive. Use `babel mcp-filter block <server>` to block a zombie MCP server or `babel mcp-filter mode monotonic` for cache-friendly dynamic injection.",
		))
	}
	return 0
}

func runCLIMCPFilterBlockUnblock(args []string, action string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{"profile": true})
	cmdLabel := "mcp-filter block"
	if action == "unblock_server" {
		cmdLabel = "mcp-filter unblock"
	}
	fs := flag.NewFlagSet(cmdLabel, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	profileFlag := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("mcp-filter", stdout, stderr)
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
	if fs.NArg() != 1 {
		if action == "block_server" {
			return writeUsageErr(cliText("用法: babel mcp-filter block <server> [--profile <name>] [--json]", "Usage: babel mcp-filter block <server> [--profile <name>] [--json]"))
		}
		return writeUsageErr(cliText("用法: babel mcp-filter unblock <server> [--profile <name>] [--json]", "Usage: babel mcp-filter unblock <server> [--profile <name>] [--json]"))
	}
	server := strings.TrimSpace(fs.Arg(0))
	if server == "" {
		return writeUsageErr(cliText("MCP 服务名称不能为空", "server name cannot be empty"))
	}
	if containsControlChars(server) || len([]rune(server)) > maxMCPServerNameRunes {
		return writeUsageErr(fmt.Sprintf(cliText("MCP 服务名称非法或超过 %d 字符", "invalid server name or exceeds %d chars"), maxMCPServerNameRunes))
	}
	if action == "block_server" && strings.EqualFold(server, "builtin") {
		return writeUsageErr(cliText("内置工具组 builtin 不允许屏蔽", "builtin server cannot be blocked"))
	}

	configMutationMutex.Lock()
	defer configMutationMutex.Unlock()

	cfg, err := loadConfigForWrite()
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("读取配置失败", "failed to load config"), err))
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	profName := strings.TrimSpace(*profileFlag)
	if profName == "" {
		profName = firstNonEmpty(strings.TrimSpace(cfg.ActiveProfile), "default")
	}
	prof, exists := cfg.Profiles[profName]
	if !exists {
		if strings.TrimSpace(*profileFlag) != "" {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s", cliText("配置方案不存在", "profile not found"), profName))
		}
		prof = defaultProfile()
	}
	prof.Name = profName

	updated, err := applyMCPPolicyMutation(prof.MCPToolPolicy, action, server, nil)
	if err != nil {
		return writeUsageErr(err.Error())
	}
	prof.MCPToolPolicy = updated
	cfg.Profiles[profName] = prof
	if strings.TrimSpace(cfg.ActiveProfile) == "" {
		cfg.ActiveProfile = profName
	}
	if err := writeConfigFile(cfg); err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("保存配置失败", "failed to save config"), err))
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"ok":              true,
			"status":          "ok",
			"config_path":     configPath(),
			"profile":         profName,
			"mcp_tool_policy": updated,
		})
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	if action == "block_server" {
		ui.StepDone(fmt.Sprintf(
			cliText("已在方案 [%s] 中屏蔽 MCP 服务 %s（当前屏蔽 %d 项）", "Profile [%s]: blocked MCP server %s (%d blocked)"),
			profName, server, len(updated.BlockedServers),
		))
	} else {
		ui.StepDone(fmt.Sprintf(
			cliText("已在方案 [%s] 中解除屏蔽 MCP 服务 %s（剩余屏蔽 %d 项）", "Profile [%s]: unblocked MCP server %s (%d blocked remaining)"),
			profName, server, len(updated.BlockedServers),
		))
	}
	return 0
}

func runCLIMCPFilterMode(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"max-tools": true,
		"profile":   true,
	})
	fs := flag.NewFlagSet("mcp-filter mode", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	maxToolsFlag := fs.Int("max-tools", 0, "max dynamically injected MCP tools (4..200, default 24)")
	profileFlag := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("mcp-filter", stdout, stderr)
			return 0
		}
		return 2
	}
	maxToolsSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "max-tools" {
			maxToolsSet = true
		}
	})
	writeUsageErr := func(msg string) int {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"error": msg})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %s\n", msg)
		return 2
	}
	if fs.NArg() != 1 {
		return writeUsageErr(cliText(
			"用法: babel mcp-filter mode <off|monotonic|per_turn> [--max-tools N] [--profile <name>] [--json]",
			"Usage: babel mcp-filter mode <off|monotonic|per_turn> [--max-tools N] [--profile <name>] [--json]",
		))
	}
	mode, err := normalizeMCPDynamicMode(fs.Arg(0))
	if err != nil {
		return writeUsageErr(err.Error())
	}
	if maxToolsSet {
		if mode != mcpDynamicModeOff && *maxToolsFlag == 0 {
			return writeUsageErr(fmt.Sprintf(
				cliText("--max-tools 须介于 %d 与 %d 之间", "--max-tools must be between %d and %d"),
				minMaxDynamicMCPTools, maxMaxDynamicMCPTools,
			))
		}
		if err := validateMCPMaxDynamicTools(*maxToolsFlag); err != nil {
			return writeUsageErr(err.Error())
		}
	}

	configMutationMutex.Lock()
	defer configMutationMutex.Unlock()

	cfg, err := loadConfigForWrite()
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("读取配置失败", "failed to load config"), err))
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	profName := strings.TrimSpace(*profileFlag)
	if profName == "" {
		profName = firstNonEmpty(strings.TrimSpace(cfg.ActiveProfile), "default")
	}
	prof, exists := cfg.Profiles[profName]
	if !exists {
		if strings.TrimSpace(*profileFlag) != "" {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s", cliText("配置方案不存在", "profile not found"), profName))
		}
		prof = defaultProfile()
	}
	prof.Name = profName

	next := normalizeMCPToolPolicyForAPI(prof.MCPToolPolicy)
	next.DynamicMode = mode
	if maxToolsSet {
		next.MaxDynamicTools = *maxToolsFlag
	} else if mode != mcpDynamicModeOff && next.MaxDynamicTools == 0 {
		next.MaxDynamicTools = defaultMaxDynamicMCPTools
	}
	updated, err := validateAndNormalizeMCPToolPolicy(next)
	if err != nil {
		return writeUsageErr(err.Error())
	}
	prof.MCPToolPolicy = updated
	cfg.Profiles[profName] = prof
	if strings.TrimSpace(cfg.ActiveProfile) == "" {
		cfg.ActiveProfile = profName
	}
	if err := writeConfigFile(cfg); err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("保存配置失败", "failed to save config"), err))
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"ok":              true,
			"status":          "ok",
			"config_path":     configPath(),
			"profile":         profName,
			"mcp_tool_policy": updated,
		})
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	if updated.DynamicMode == mcpDynamicModeOff {
		ui.StepDone(fmt.Sprintf(
			cliText("已将方案 [%s] 的 MCP 动态注入模式设为 off", "Profile [%s]: set MCP dynamic injection mode to off"),
			profName,
		))
	} else {
		ui.StepDone(fmt.Sprintf(
			cliText("已将方案 [%s] 的 MCP 动态注入模式设为 %s（max_dynamic_tools=%d）", "Profile [%s]: set MCP dynamic injection mode to %s (max_dynamic_tools=%d)"),
			profName, updated.DynamicMode, updated.MaxDynamicTools,
		))
	}
	return 0
}
