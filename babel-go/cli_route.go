package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

type cliRouteStringSliceFlag []string

func (s *cliRouteStringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *cliRouteStringSliceFlag) Set(val string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return fmt.Errorf("%s", cliText("--fallback 不能为空", "--fallback cannot be empty"))
	}
	*s = append(*s, trimmed)
	return nil
}

func runCLIRoute(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runCLIRouteList(nil, stdout, stderr)
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printSubcommandHelp("route", stdout, stderr)
		return 0
	case "list", "ls":
		return runCLIRouteList(args[1:], stdout, stderr)
	case "add":
		return runCLIRouteAdd(args[1:], stdout, stderr)
	case "remove", "rm", "delete":
		return runCLIRouteRemove(args[1:], stdout, stderr)
	case "test":
		return runCLIRouteTest(args[1:], stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runCLIRouteList(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "[Error] %s: %q (%s: list | add | remove | test)\n",
			cliText("未知 route 子命令", "unknown route subcommand"),
			args[0],
			cliText("可用动作", "available"),
		)
		return 2
	}
}

func runCLIRouteList(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{"profile": true})
	fs := flag.NewFlagSet("route list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	profileName := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("route", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("babel route list 不接受多余位置参数", "babel route list accepts no positional arguments"), fs.Args()))
		return 2
	}
	cfg, cfgPath, _, cfgErr := loadCLIConfigChecked()
	if cfgErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("无法读取或解析配置文件 %s: %v", "failed to load/parse config file %s: %v"),
			cfgPath, cfgErr,
		))
	}
	target := strings.TrimSpace(*profileName)
	if target != "" {
		if _, ok := cfg.Profiles[target]; !ok {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s", cliText("配置方案不存在", "profile not found"), target))
		}
	}
	p := getActiveProfile(cfg, target)
	safeRoutes := buildSafeUpstreamRoutes(p.UpstreamRoutes)
	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"config_path": cfgPath,
			"profile":     p.Name,
			"routes":      safeRoutes,
		})
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	ui.Intro(fmt.Sprintf("%s [%s] (%d)", cliText("上游路由规则", "Upstream Routes"), p.Name, len(safeRoutes)))
	if len(safeRoutes) == 0 {
		ui.Info(cliText(
			"当前未配置自定义路由，所有请求按协议默认上游转发。使用 `babel route add --name ... --protocol ... --model ... --url ...` 新增。",
			"No custom routes configured; requests use default per-protocol upstreams. Use `babel route add` to create one.",
		))
		return 0
	}
	for i, r := range safeRoutes {
		state := cliText("启用", "ON")
		if !r.Enabled {
			state = cliText("停用", "OFF")
		}
		authDesc := r.Primary.APIKeySource
		if r.Primary.APIKeyMasked != "" {
			authDesc += " (" + r.Primary.APIKeyMasked + ")"
		}
		fmt.Fprintf(stdout, "%2d. [%s] %-18s | id=%-16s | proto=%-9s | model=%s\n",
			i+1, state, r.Name, r.ID, r.Protocol, r.ModelPattern)
		fmt.Fprintf(stdout, "    primary: %s [auth=%s]", r.Primary.URL, authDesc)
		if r.Primary.TargetProtocol != "" {
			fmt.Fprintf(stdout, " [target=%s]", r.Primary.TargetProtocol)
		}
		if r.Primary.ModelRewrite != "" {
			fmt.Fprintf(stdout, " [rewrite=%s]", r.Primary.ModelRewrite)
		}
		fmt.Fprintln(stdout)
		for j, fb := range r.Fallbacks {
			fbAuth := fb.APIKeySource
			if fb.APIKeyMasked != "" {
				fbAuth += " (" + fb.APIKeyMasked + ")"
			}
			fmt.Fprintf(stdout, "    fallback#%d: %s [auth=%s]", j+1, fb.URL, fbAuth)
			if fb.TargetProtocol != "" {
				fmt.Fprintf(stdout, " [target=%s]", fb.TargetProtocol)
			}
			if fb.ModelRewrite != "" {
				fmt.Fprintf(stdout, " [rewrite=%s]", fb.ModelRewrite)
			}
			fmt.Fprintln(stdout)
		}
	}
	return 0
}

func runCLIRouteAdd(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"id":              true,
		"name":            true,
		"protocol":        true,
		"target-protocol": true,
		"model":           true,
		"url":             true,
		"fallback":        true,
		"api-key":         true,
		"model-rewrite":   true,
		"profile":         true,
	})
	fs := flag.NewFlagSet("route add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	idFlag := fs.String("id", "", "optional unique route ID")
	nameFlag := fs.String("name", "", "route display name")
	protoFlag := fs.String("protocol", "", "protocol: openai | anthropic | gemini | responses | *")
	targetProtoFlag := fs.String("target-protocol", "", "optional cross-protocol target: openai | anthropic | gemini")
	modelFlag := fs.String("model", "", "model glob pattern (e.g. claude-*, gpt-5*, *)")
	urlFlag := fs.String("url", "", "primary upstream URL")
	var fallbacks cliRouteStringSliceFlag
	fs.Var(&fallbacks, "fallback", "fallback upstream URL (repeatable)")
	apiKeyFlag := fs.String("api-key", "", "optional route primary API key or env:VAR (empty forwards client auth)")
	modelRewriteFlag := fs.String("model-rewrite", "", "optional target model rewrite for primary")
	disabledFlag := fs.Bool("disabled", false, "create route in disabled state")
	profileFlag := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("route", stdout, stderr)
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
		return writeUsageErr(fmt.Sprintf("%s: %v", cliText("babel route add 不接受位置参数", "babel route add does not accept positional arguments"), fs.Args()))
	}

	proto, err := normalizeRouteProtocol(*protoFlag)
	if err != nil {
		return writeUsageErr(err.Error())
	}
	targetProto, err := normalizeRouteTargetProtocol(*targetProtoFlag)
	if err != nil {
		return writeUsageErr(err.Error())
	}
	pattern, err := validateRouteModelPattern(*modelFlag)
	if err != nil {
		return writeUsageErr(err.Error())
	}
	primaryURL := strings.TrimSpace(*urlFlag)
	if primaryURL == "" {
		return writeUsageErr(cliText("必须通过 --url 指定主上游地址", "--url is required"))
	}
	if err := validateOutboundURL(primaryURL); err != nil {
		return writeUsageErr(fmt.Sprintf("%s: %v", cliText("主上游地址无效", "invalid primary URL"), err))
	}
	modelRewrite, err := validateRouteModelRewrite(*modelRewriteFlag, effectiveCandidateProtocol(proto, targetProto))
	if err != nil {
		return writeUsageErr(err.Error())
	}
	apiKeyVal, err := validateRouteTargetAPIKeyValue(*apiKeyFlag, false)
	if err != nil {
		return writeUsageErr(err.Error())
	}
	if len(fallbacks) > maxFallbacksPerRoute {
		return writeUsageErr(fmt.Sprintf(cliText("最多配置 %d 个备用上游目标", "at most %d fallback targets allowed"), maxFallbacksPerRoute))
	}
	var fbTargets []UpstreamRouteTarget
	for i, fbURL := range fallbacks {
		if err := validateOutboundURL(fbURL); err != nil {
			return writeUsageErr(fmt.Sprintf(cliText("第 %d 个备用地址无效: %v", "invalid fallback #%d URL: %v"), i+1, err))
		}
		fbTargets = append(fbTargets, UpstreamRouteTarget{URL: fbURL})
	}

	name := strings.TrimSpace(*nameFlag)
	id := strings.TrimSpace(*idFlag)
	if name == "" && id == "" {
		return writeUsageErr(cliText("必须通过 --name 指定路由名称", "--name is required"))
	}
	if id != "" && (containsControlChars(id) || len([]rune(id)) > maxRouteIDRunes) {
		return writeUsageErr(fmt.Sprintf(cliText("路由 ID 非法或超过 %d 字符", "invalid route ID or exceeds %d chars"), maxRouteIDRunes))
	}
	if name != "" && (containsControlChars(name) || len([]rune(name)) > maxRouteNameRunes) {
		return writeUsageErr(fmt.Sprintf(cliText("路由名称非法或超过 %d 字符", "invalid route name or exceeds %d chars"), maxRouteNameRunes))
	}

	configMutationMutex.Lock()
	defer configMutationMutex.Unlock()

	cfg, err := loadConfigForWrite()
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("读取配置失败", "failed to load config"), err))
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
	if len(prof.UpstreamRoutes) >= maxUpstreamRoutesPerProfile {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("单个配置方案最多支持 %d 条路由规则", "at most %d routes per profile"), maxUpstreamRoutesPerProfile))
	}

	usedIDs := make(map[string]bool, len(prof.UpstreamRoutes))
	for _, r := range prof.UpstreamRoutes {
		usedIDs[strings.TrimSpace(r.ID)] = true
	}
	if id == "" {
		id = generateUpstreamRouteID(name, usedIDs)
	} else if usedIDs[id] {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("路由 ID %q 已存在", "route ID %q already exists"), id))
	}
	if name == "" {
		name = id
	}

	newRoute := UpstreamRoute{
		ID:           id,
		Name:         name,
		Protocol:     proto,
		ModelPattern: pattern,
		Primary: UpstreamRouteTarget{
			URL:            primaryURL,
			APIKey:         apiKeyVal,
			ModelRewrite:   modelRewrite,
			TargetProtocol: targetProto,
		},
		Fallbacks: fbTargets,
		Enabled:   !*disabledFlag,
	}
	prof.UpstreamRoutes = append(prof.UpstreamRoutes, newRoute)
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	cfg.Profiles[profName] = prof
	if cfg.ActiveProfile == "" {
		cfg.ActiveProfile = profName
	}
	if err := writeConfigFile(cfg); err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("保存配置失败", "failed to save config"), err))
	}

	safeRoute := buildSafeUpstreamRoutes([]UpstreamRoute{newRoute})[0]
	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"status":      "ok",
			"config_path": configPath(),
			"profile":     profName,
			"route":       safeRoute,
		})
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	ui.StepDone(fmt.Sprintf(
		cliText("已添加路由 [%s] (id=%s | %s | %s → %s | fallbacks=%d)", "Added route [%s] (id=%s | %s | %s -> %s | fallbacks=%d)"),
		safeRoute.Name, safeRoute.ID, safeRoute.Protocol, safeRoute.ModelPattern, safeRoute.Primary.URL, len(safeRoute.Fallbacks),
	))
	return 0
}

func runCLIRouteRemove(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{"profile": true})
	fs := flag.NewFlagSet("route remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	profileFlag := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("route", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		msg := cliText("用法: babel route remove <id-or-name> [--profile <name>] [--json]", "Usage: babel route remove <id-or-name> [--profile <name>] [--json]")
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"error": msg})
			return 2
		}
		fmt.Fprintln(stderr, msg)
		return 2
	}
	targetKey := strings.TrimSpace(fs.Arg(0))
	if targetKey == "" {
		return writeCLIError(stderr, stdout, *jsonOut, cliText("请提供要移除的路由 ID 或名称", "route ID or name cannot be empty"))
	}

	configMutationMutex.Lock()
	defer configMutationMutex.Unlock()

	cfg, err := loadConfigForWrite()
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("读取配置失败", "failed to load config"), err))
	}
	profName := strings.TrimSpace(*profileFlag)
	if profName == "" {
		profName = firstNonEmpty(strings.TrimSpace(cfg.ActiveProfile), "default")
	}
	prof, exists := cfg.Profiles[profName]
	if !exists {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s", cliText("配置方案不存在", "profile not found"), profName))
	}

	matchIdx := -1
	for i, r := range prof.UpstreamRoutes {
		if strings.TrimSpace(r.ID) == targetKey {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		for i, r := range prof.UpstreamRoutes {
			if strings.EqualFold(strings.TrimSpace(r.Name), targetKey) {
				matchIdx = i
				break
			}
		}
	}
	if matchIdx < 0 {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("未找到匹配的路由规则: %q", "route not found: %q"), targetKey))
	}

	removed := prof.UpstreamRoutes[matchIdx]
	prof.UpstreamRoutes = append(prof.UpstreamRoutes[:matchIdx], prof.UpstreamRoutes[matchIdx+1:]...)
	cfg.Profiles[profName] = prof
	if err := writeConfigFile(cfg); err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("保存配置失败", "failed to save config"), err))
	}

	safeRemoved := buildSafeUpstreamRoutes([]UpstreamRoute{removed})[0]
	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"status":          "ok",
			"config_path":     configPath(),
			"profile":         profName,
			"removed":         safeRemoved,
			"remaining_count": len(prof.UpstreamRoutes),
		})
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	ui.StepDone(fmt.Sprintf(
		cliText("已移除路由 [%s] (id=%s)，剩余 %d 条规则", "Removed route [%s] (id=%s); %d route(s) remaining"),
		safeRemoved.Name, safeRemoved.ID, len(prof.UpstreamRoutes),
	))
	return 0
}

func runCLIRouteTest(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"protocol": true,
		"model":    true,
		"profile":  true,
	})
	fs := flag.NewFlagSet("route test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	protoFlag := fs.String("protocol", "", "protocol: openai | anthropic | gemini | responses")
	modelFlag := fs.String("model", "", "model name to test")
	profileFlag := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("route", stdout, stderr)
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
		return writeUsageErr(fmt.Sprintf("%s: %v", cliText("babel route test 不接受位置参数", "babel route test does not accept positional arguments"), fs.Args()))
	}
	proto, err := normalizeRouteTestProtocol(*protoFlag)
	if err != nil {
		return writeUsageErr(err.Error())
	}
	model := strings.TrimSpace(*modelFlag)
	if containsControlChars(model) {
		return writeUsageErr(cliText("model 包含非法控制字符", "model contains illegal control characters"))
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
	res := evaluateRouteTest(proto, model, p)

	if *jsonOut {
		_ = writeCLIJSON(stdout, res)
		return 0
	}
	ui := newCLIUI(stdout, stderr)
	if res.Matched {
		ui.StepDone(fmt.Sprintf(
			cliText("命中路由: %s (id=%s | protocol=%s | model=%s)", "Matched route: %s (id=%s | protocol=%s | model=%s)"),
			res.RouteName, res.RouteID, proto, model,
		))
	} else {
		ui.Info(fmt.Sprintf(
			cliText("未命中自定义路由，回退至 %s (protocol=%s | model=%s)", "No custom route matched; falling back to %s (protocol=%s | model=%s)"),
			res.RouteName, proto, model,
		))
	}
	if len(res.Candidates) == 0 {
		ui.StepWarn(cliText("未配置对应协议的默认上游，代理将返回 HTTP 400。", "No default upstream configured for this protocol; proxy will return HTTP 400."))
		return 0
	}
	for i, c := range res.Candidates {
		fmt.Fprintf(stdout, "  %d. [%-8s] %s [auth=%s]", i+1, c.Role, c.URL, c.AuthMode)
		if c.TargetProtocol != "" {
			fmt.Fprintf(stdout, " [target=%s]", c.TargetProtocol)
		}
		if c.ModelRewrite != "" {
			fmt.Fprintf(stdout, " [rewrite=%s]", c.ModelRewrite)
		}
		fmt.Fprintln(stdout)
	}
	return 0
}
