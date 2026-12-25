package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type doctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // pass | warn | fail | skip
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
	Hint    string `json:"hint,omitempty"`
	FixCmd  string `json:"fix_cmd,omitempty"`
}

type doctorReport struct {
	OK         bool          `json:"ok"`
	Summary    string        `json:"summary"`
	Profile    string        `json:"profile,omitempty"`
	ConfigPath string        `json:"config_path,omitempty"`
	Checks     []doctorCheck `json:"checks"`
}

// runCLIDoctor performs a strictly read-only health check across configuration,
// credentials (without exposing secrets), outbound endpoints, caches, proxy, and optional probe.
func runCLIDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	profileName := fs.String("profile", "", cliText("指定要体检的模型配置方案（默认当前激活方案）", "Profile to inspect (default: active profile)"))
	serveAddr := fs.String("serve", "", cliText("探测运行中的本地透明代理 /healthz 地址（默认读取 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Local proxy /healthz address to probe (default: BABEL_SERVE_ADDR or 127.0.0.1:8080)"))
	probe := fs.Bool("probe", false, cliText("发送最小 1-token 上游请求校验连通性与鉴权", "Send a minimal 1-token compiler probe request to verify connectivity and auth"))
	jsonOut := fs.Bool("json", false, cliText("以结构化 JSON 格式输出体检结果", "Output structured JSON report"))

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("doctor", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel doctor 不接受多余位置参数", "babel doctor accepts no positional arguments"), fs.Args())
		return 2
	}

	explicitServe := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "serve" {
			explicitServe = true
		}
	})

	cfg, cfgPath, cfgExists, cfgLoadErr := loadCLIConfigChecked()
	reqProfile := strings.TrimSpace(*profileName)
	var (
		prof       Profile
		resolveErr error
	)
	if cfgLoadErr != nil {
		resolveErr = cfgLoadErr
	} else {
		prof, resolveErr = resolveCompileProfile(cfg, CompileReq{Profile: reqProfile})
		if resolveErr != nil {
			// If resolution failed solely because fallback_profile is broken, keep
			// inspecting the active profile so config/credential/url/probe stay accurate
			// and linked_profiles can emit an advisory warning for fallback_profile.
			emptyFallback := ""
			if clearProf, clearErr := resolveCompileProfile(cfg, CompileReq{
				Profile:         reqProfile,
				FallbackProfile: &emptyFallback,
			}); clearErr == nil {
				origFallback := getActiveProfile(cfg, reqProfile).FallbackProfile
				prof = clearProf
				prof.FallbackProfile = origFallback
				resolveErr = nil
			}
		}
	}

	var checks []doctorCheck

	// 1. config
	if cfgLoadErr != nil {
		checks = append(checks, doctorCheck{
			Name:    "config",
			Status:  "fail",
			Summary: fmt.Sprintf(cliText("配置文件 %s 解析或读取失败", "Failed to load/parse config file %s"), cfgPath),
			Detail:  cfgLoadErr.Error(),
			Hint:    cliText("请修复损坏的 JSON，或备份后移除配置文件并重新运行 `babel init`。", "Fix the malformed JSON, or back up and remove the config file and re-run `babel init`."),
			FixCmd:  "babel config path",
		})
	} else if resolveErr != nil {
		checks = append(checks, doctorCheck{
			Name:    "config",
			Status:  "fail",
			Summary: fmt.Sprintf(cliText("配置方案 [%s] 解析失败", "Failed to resolve profile [%s]"), strings.TrimSpace(*profileName)),
			Detail:  resolveErr.Error(),
			Hint:    cliText("检查 babel -list-profiles 中的已有方案名称，或保存新配置方案。", "Inspect existing profiles via `babel config profiles` or save a new profile."),
			FixCmd:  "babel -list-profiles",
		})
	} else if !cfgExists && strings.TrimSpace(prof.APIKey) == "" {
		checks = append(checks, doctorCheck{
			Name:    "config",
			Status:  "warn",
			Summary: fmt.Sprintf(cliText("未发现配置文件 %s（当前回退默认内存配置）", "Config file not found at %s (using default in-memory config)"), cfgPath),
			Hint:    cliText("保存至少一个模型方案，或通过环境变量 BABEL_API_KEY / BABEL_BASE_URL 提供参数。", "Run `babel init` or save a profile, or set BABEL_API_KEY / BABEL_BASE_URL."),
			FixCmd:  "babel -save-config -profile default -base-url https://api.openai.com/v1 -model gpt-4o-mini -api-key env:BABEL_API_KEY",
		})
	} else {
		checks = append(checks, doctorCheck{
			Name:    "config",
			Status:  "pass",
			Summary: fmt.Sprintf(cliText("已加载方案 [%s] (model=%s, encoding=%s)", "Loaded profile [%s] (model=%s, encoding=%s)"), prof.Name, prof.Model, normalizeTokenEncoding(prof.TokenEncoding)),
			Detail:  cfgPath,
		})
	}

	// 2. credential (never prints plaintext API key)
	credFailed := false
	switch {
	case cfgLoadErr != nil:
		credFailed = true
		checks = append(checks, doctorCheck{
			Name:    "credential",
			Status:  "skip",
			Summary: cliText("配置文件损坏，跳过凭据检查", "Config file failed to load; skipped credential check"),
		})
	case resolveErr != nil:
		credFailed = true
		checks = append(checks, doctorCheck{
			Name:    "credential",
			Status:  "fail",
			Summary: cliText("无法校验证书：目标配置方案不存在", "Cannot check credentials: target profile not found"),
		})
	case strings.TrimSpace(prof.APIKey) == "":
		if !*probe && normalizeStrategyPreset(prof.StrategyPreset) == StrategyPresetLocalOnly {
			checks = append(checks, doctorCheck{
				Name:   "credential",
				Status: "pass",
				Summary: cliText(
					fmt.Sprintf("方案 [%s] 使用 local_only 模式，无需编译模型 API Key（零密钥 <1ms 本地压缩）", prof.Name),
					fmt.Sprintf("Profile [%s] uses local_only mode; no compiler API key required (zero-key <1ms local compaction)", prof.Name),
				),
				Hint: cliText(
					"随时可补充编译模型 API Key 并切换到 balanced 预设开启语义压缩。",
					"Add a compiler API key and switch to balanced anytime to enable semantic LLM compression.",
				),
			})
		} else {
			credFailed = true
			checks = append(checks, doctorCheck{
				Name:    "credential",
				Status:  "fail",
				Summary: fmt.Sprintf(cliText("方案 [%s] 未设置 API Key", "Profile [%s] has no compiler API key configured"), prof.Name),
				Hint:    cliText("推荐使用 env:VAR_NAME 间接引用环境变量，避免明文密钥落盘。", "Prefer env:VAR_NAME to reference an environment variable instead of storing plaintext keys."),
				FixCmd:  fmt.Sprintf("babel -save-config -profile %s -api-key env:BABEL_API_KEY", prof.Name),
			})
		}
	case isEnvSecretRef(prof.APIKey):
		ref := strings.TrimSpace(prof.APIKey)
		varName := strings.TrimPrefix(ref, "env:")
		if !envSecretRefPattern.MatchString(varName) {
			credFailed = true
			checks = append(checks, doctorCheck{
				Name:    "credential",
				Status:  "fail",
				Summary: cliText("环境变量引用 env:<invalid> 格式无效", "Environment variable reference env:<invalid> has invalid syntax"),
				Detail:  cliText("格式应为 env:VAR_NAME（仅支持字母、数字与下划线）", "Expected syntax env:VAR_NAME (letters, digits, and underscores only)"),
				Hint:    cliText("请更新配置为合法的 env:VAR_NAME 引用，切勿将明文密钥直接写在 env: 后。", "Update the config to a valid env:VAR_NAME reference; never place a plaintext key after env:."),
			})
		} else if resolvedKey, keyErr := resolveAPIKeyValue(ref); keyErr != nil {
			credFailed = true
			checks = append(checks, doctorCheck{
				Name:    "credential",
				Status:  "fail",
				Summary: fmt.Sprintf(cliText("环境变量引用 %s 未就绪", "Environment variable reference %s is not set"), ref),
				Detail:  keyErr.Error(),
				Hint:    cliText("在当前终端导出对应环境变量后重试，或更新配置的 env:VAR_NAME 引用。", "Export the referenced environment variable in your shell and retry, or update the env:VAR_NAME reference."),
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:    "credential",
				Status:  "pass",
				Summary: fmt.Sprintf(cliText("凭据引用 %s 已解析（有效长度 %d）", "Credential reference %s resolved (length %d)"), ref, len(resolvedKey)),
			})
		}
	default:
		checks = append(checks, doctorCheck{
			Name:    "credential",
			Status:  "pass",
			Summary: fmt.Sprintf(cliText("已配置直接密钥 (%s)", "Direct API key configured (%s)"), maskKey(prof.APIKey)),
			Hint:    cliText("安全建议：可改用 env:BABEL_API_KEY 避免密钥写入配置文件。", "Security tip: use env:BABEL_API_KEY instead of storing a plaintext key in the config file."),
		})
	}

	// 3. compiler_url + thinking control
	urlFailed := false
	if cfgLoadErr != nil {
		urlFailed = true
		checks = append(checks, doctorCheck{
			Name:    "compiler_url",
			Status:  "skip",
			Summary: cliText("配置文件损坏，跳过编译网关 URL 检查", "Config file failed to load; skipped compiler URL check"),
		})
	} else if resolveErr != nil {
		urlFailed = true
		checks = append(checks, doctorCheck{
			Name:    "compiler_url",
			Status:  "fail",
			Summary: cliText("无法校验编译网关 URL：目标配置方案不存在", "Cannot check compiler URL: target profile not found"),
		})
	} else {
		effProf := effectiveCompilerProfile(prof)
		targetURL := compilerRequestURL(effProf.BaseURL)
		safeTargetURL := sanitizeURLForDisplay(targetURL)
		if err := validateOutboundURL(targetURL); err != nil {
			urlFailed = true
			checks = append(checks, doctorCheck{
				Name:    "compiler_url",
				Status:  "fail",
				Summary: fmt.Sprintf(cliText("编译目标 URL 未通过出站安全校验: %s", "Compiler target URL failed outbound security check: %s"), safeTargetURL),
				Detail:  err.Error(),
				Hint:    cliText("仅允许 http/https 公网目标或显式环回测试地址。", "Only http/https public endpoints or explicit loopback test addresses are allowed."),
			})
		} else if isDeepSeekModel(effProf.Model) && !effProf.DisableThinking && strings.TrimSpace(effProf.ReasoningEffort) == "" {
			checks = append(checks, doctorCheck{
				Name:    "compiler_url",
				Status:  "warn",
				Summary: fmt.Sprintf(cliText("编译目标 %s (%s) 未关闭思考模式", "Compiler target %s (%s) has thinking mode enabled"), safeTargetURL, effProf.Model),
				Hint:    cliText("DeepSeek 模型建议开启 disable_thinking（或 -reasoning-effort none）以避免长推理延迟与预算耗尽 502。", "Enable disable_thinking (or -reasoning-effort none) on DeepSeek models to avoid long reasoning latency."),
				FixCmd:  fmt.Sprintf("babel -save-config -profile %s -disable-thinking", prof.Name),
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:    "compiler_url",
				Status:  "pass",
				Summary: fmt.Sprintf(cliText("编译网关就绪 %s (model=%s, disable_thinking=%t)", "Compiler endpoint ready %s (model=%s, disable_thinking=%t)"), safeTargetURL, effProf.Model, effProf.DisableThinking),
			})
		}
	}

	// 4. linked_profiles (audit_profile / reader_profile)
	checks = append(checks, checkDoctorLinkedProfiles(cfg, strings.TrimSpace(*profileName), prof, resolveErr))

	// 5. upstreams & cross_protocol_routes
	checks = append(checks, checkDoctorUpstreams(prof, resolveErr))
	checks = append(checks, checkDoctorCrossProtocolRoutes(prof, resolveErr))

	// 6. pricing
	if resolveErr != nil {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "skip",
			Summary: cliText("方案未解析，跳过 ROI 单价检查", "Profile unresolved; skipped ROI pricing check"),
		})
	} else if err := validateProfilePricing(prof.CompilerInputUSDPer1M, prof.CompilerOutputUSDPer1M, prof.ConsumerInputUSDPer1M, prof.CacheReadDiscount); err != nil {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "fail",
			Summary: cliText("模型费率或缓存折扣参数非法", "Invalid model pricing or cache discount settings"),
			Detail:  err.Error(),
			Hint:    cliText("单价须 >= 0，cache_read_discount 须在 [0, 1] 区间内。", "Prices must be >= 0 and cache_read_discount must be within [0, 1]."),
		})
	} else if prof.CompilerInputUSDPer1M > 0 || prof.CompilerOutputUSDPer1M > 0 || prof.ConsumerInputUSDPer1M > 0 {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "pass",
			Summary: fmt.Sprintf(cliText("已配置美元 ROI 单价 (comp=%.3g/%.3g, cons=%.3g, cache_disc=%.2g)", "USD ROI pricing configured (comp=%.3g/%.3g, cons=%.3g, cache_disc=%.2g)"), prof.CompilerInputUSDPer1M, prof.CompilerOutputUSDPer1M, prof.ConsumerInputUSDPer1M, prof.CacheReadDiscount),
		})
	} else {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "pass",
			Summary: cliText("未配置 USD 单价（可选，仍统计精确净 Token 节省）", "USD pricing not configured (optional; net token savings are still tracked)"),
		})
	}

	// 6. caches & state_files (strictly read-only stat + JSON integrity check)
	checks = append(checks, checkDoctorCaches())
	checks = append(checks, checkDoctorStateFiles())

	// 7. proxy (/healthz, /api/* auth, and non-loopback BABEL_AUTH_TOKEN advisory) + guardrails
	proxyChecks, liveGuardrails, hasLiveGuardrails := checkDoctorProxyWithAuthAndGuardrails(*serveAddr, explicitServe)
	checks = append(checks, proxyChecks...)
	checks = append(checks, checkDoctorGuardrails(prof, resolveErr, liveGuardrails, hasLiveGuardrails))

	// 8. version_update & daemon_drift (non-blocking informational/warning checks)
	checks = append(checks, checkDoctorVersionUpdate(context.Background(), version))
	checks = append(checks, checkDoctorDaemonDrift(version))

	// 9. optional -probe
	if !*probe {
		checks = append(checks, doctorCheck{
			Name:    "probe",
			Status:  "skip",
			Summary: cliText("未启用最小连通性探测（加 -probe 可校验上游推理接口与鉴权）", "Live compiler probe skipped (pass -probe to verify endpoint connectivity and auth)"),
		})
	} else if credFailed || urlFailed {
		checks = append(checks, doctorCheck{
			Name:    "probe",
			Status:  "fail",
			Summary: cliText("前置凭据或编译网关 URL 检查失败，跳过上游 -probe", "Prerequisite credential or compiler URL check failed; skipped -probe"),
		})
	} else {
		res := probeProfileContext(context.Background(), prof)
		if res.OK {
			detail := fmt.Sprintf("URL=%s", res.TargetURL)
			if res.ProviderModel != "" {
				detail += fmt.Sprintf(" provider_model=%s", res.ProviderModel)
			}
			checks = append(checks, doctorCheck{
				Name:    "probe",
				Status:  "pass",
				Summary: fmt.Sprintf(cliText("上游探测成功 (%dms, model=%s)", "Compiler probe passed (%dms, model=%s)"), res.LatencyMS, res.Model),
				Detail:  detail,
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:    "probe",
				Status:  "fail",
				Summary: fmt.Sprintf(cliText("上游探测失败 (%dms, HTTP %d)", "Compiler probe failed (%dms, HTTP %d)"), res.LatencyMS, res.StatusCode),
				Detail:  res.Detail,
				Hint:    res.Hint,
			})
		}
	}

	passCount, warnCount, failCount, skipCount := 0, 0, 0, 0
	for _, c := range checks {
		switch c.Status {
		case "pass":
			passCount++
		case "warn":
			warnCount++
		case "fail":
			failCount++
		case "skip":
			skipCount++
		}
	}

	summary := fmt.Sprintf(
		cliText("%d 通过 · %d 警告 · %d 失败 · %d 跳过", "%d passed · %d warnings · %d failed · %d skipped"),
		passCount, warnCount, failCount, skipCount,
	)
	report := doctorReport{
		OK:         failCount == 0,
		Summary:    summary,
		Profile:    prof.Name,
		ConfigPath: cfgPath,
		Checks:     checks,
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		fmt.Fprintf(stdout, cliText("Babel Doctor 体检报告 (%s)\n", "Babel Doctor Report (%s)\n"), summary)
		for _, c := range checks {
			badge := "[" + strings.ToUpper(c.Status) + "]"
			fmt.Fprintf(stdout, "  %-6s %-13s %s\n", badge, c.Name, c.Summary)
			if c.Detail != "" {
				fmt.Fprintf(stdout, "         %s: %s\n", cliText("详情", "Detail"), c.Detail)
			}
			if c.Hint != "" {
				fmt.Fprintf(stdout, "         %s: %s\n", cliText("建议", "Hint"), c.Hint)
			}
			if c.FixCmd != "" {
				fmt.Fprintf(stdout, "         %s: %s\n", cliText("修复", "Fix"), c.FixCmd)
			}
		}
	}

	if failCount > 0 {
		return 1
	}
	return 0
}

func checkDoctorUpstreams(prof Profile, resolveErr error) doctorCheck {
	if resolveErr != nil {
		return doctorCheck{
			Name:    "upstreams",
			Status:  "skip",
			Summary: cliText("方案未解析，跳过代理上游检查", "Profile unresolved; skipped proxy upstream check"),
		}
	}
	candidates := []struct {
		label string
		val   string
	}{
		{"upstream_url", strings.TrimSpace(prof.UpstreamURL)},
		{"upstream_openai", strings.TrimSpace(prof.UpstreamOpenAI)},
		{"upstream_anthropic", strings.TrimSpace(prof.UpstreamAnthropic)},
		{"upstream_gemini", strings.TrimSpace(prof.UpstreamGemini)},
	}
	var configured []string
	var invalid []string
	for _, item := range candidates {
		if item.val == "" {
			continue
		}
		safeVal := sanitizeURLForDisplay(item.val)
		if err := validateOutboundURL(item.val); err != nil {
			invalid = append(invalid, fmt.Sprintf("%s=%s (%v)", item.label, safeVal, err))
		} else {
			configured = append(configured, fmt.Sprintf("%s=%s", item.label, safeVal))
		}
	}
	if len(invalid) > 0 {
		return doctorCheck{
			Name:    "upstreams",
			Status:  "fail",
			Summary: cliText("存在未通过安全校验的代理上游 URL", "Proxy upstream URL failed outbound security check"),
			Detail:  strings.Join(invalid, "; "),
		}
	}
	// Compute actual per-protocol routing readiness matching proxy adapters so one
	// configured protocol never implies all other protocols are ready.
	// Keep 显式配置 / 需覆盖 markers stable across locales (documented contract in AGENTS.md).
	var routeStates []string
	defaultUp := strings.TrimSpace(prof.UpstreamURL)
	openaiUp := strings.TrimSpace(prof.UpstreamOpenAI)
	if openaiUp == "" {
		openaiUp = defaultUp
	}
	if openaiUp != "" {
		routeStates = append(routeStates, fmt.Sprintf("openai-chat=显式配置(%s)", sanitizeURLForDisplay(openaiUp)))
		routeStates = append(routeStates, fmt.Sprintf("openai-responses=显式配置(%s)", sanitizeURLForDisplay(openaiUp)))
	} else {
		routeStates = append(routeStates, "openai-chat=需覆盖(-upstream-openai 或 X-Upstream-BaseURL)")
		routeStates = append(routeStates, "openai-responses=需覆盖(-upstream-openai 或 X-Upstream-BaseURL)")
	}
	anthUp := strings.TrimSpace(prof.UpstreamAnthropic)
	if anthUp == "" {
		anthUp = defaultUp
	}
	if anthUp != "" {
		routeStates = append(routeStates, fmt.Sprintf("anthropic=显式配置(%s)", sanitizeURLForDisplay(anthUp)))
	} else {
		routeStates = append(routeStates, "anthropic=需覆盖(-upstream-anthropic 或 X-Upstream-BaseURL)")
	}
	gemUp := strings.TrimSpace(prof.UpstreamGemini)
	if gemUp == "" {
		gemUp = defaultUp
	}
	if gemUp != "" {
		routeStates = append(routeStates, fmt.Sprintf("gemini=显式配置(%s)", sanitizeURLForDisplay(gemUp)))
	} else {
		routeStates = append(routeStates, "gemini=需覆盖(-upstream-gemini 或 X-Upstream-BaseURL)")
	}
	routeDetail := strings.Join(routeStates, "; ")
	if len(configured) == 0 {
		return doctorCheck{
			Name:    "upstreams",
			Status:  "pass",
			Summary: cliText("未固定方案级上游 URL（按协议回退/覆盖路由）", "No profile-level upstream URLs configured (requires per-protocol config or header override)"),
			Detail:  routeDetail,
		}
	}
	return doctorCheck{
		Name:    "upstreams",
		Status:  "pass",
		Summary: fmt.Sprintf(cliText("代理上游策略有效 (%s)", "Proxy upstream policy valid (%s)"), strings.Join(configured, ", ")),
		Detail:  routeDetail,
	}
}

func checkDoctorCrossProtocolRoutes(prof Profile, resolveErr error) doctorCheck {
	if resolveErr != nil {
		return doctorCheck{
			Name:    "cross_protocol_routes",
			Status:  "skip",
			Summary: cliText("方案未解析，跳过跨协议路由检查", "Profile unresolved; skipped cross-protocol routes check"),
		}
	}

	type crossTargetRef struct {
		routeIdx int
		route    UpstreamRoute
		role     string
		target   UpstreamRouteTarget
	}
	var refs []crossTargetRef
	for i, route := range prof.UpstreamRoutes {
		if strings.TrimSpace(route.Primary.TargetProtocol) != "" {
			refs = append(refs, crossTargetRef{routeIdx: i, route: route, role: "primary", target: route.Primary})
		}
		for j, fb := range route.Fallbacks {
			if strings.TrimSpace(fb.TargetProtocol) != "" {
				refs = append(refs, crossTargetRef{routeIdx: i, route: route, role: fmt.Sprintf("fallback#%d", j+1), target: fb})
			}
		}
	}
	if len(refs) == 0 {
		return doctorCheck{
			Name:    "cross_protocol_routes",
			Status:  "pass",
			Summary: cliText("未配置跨协议路由（所有上游沿用同协议透传）", "No cross-protocol routes configured (all upstreams use same-protocol passthrough)"),
		}
	}

	var (
		activeTargets        int
		validDescs           []string
		activeProblems       []string
		disabledProblems     []string
		missingEnvVars       []string
		seenMissingEnv       = make(map[string]bool)
		hasActiveNonEnvIssue bool
		hasDisNonEnvIssue    bool
	)
	recordProblem := func(enabled, isEnvOnly bool, msg string) {
		if enabled {
			activeProblems = append(activeProblems, msg)
			if !isEnvOnly {
				hasActiveNonEnvIssue = true
			}
		} else {
			disabledProblems = append(disabledProblems, msg)
			if !isEnvOnly {
				hasDisNonEnvIssue = true
			}
		}
	}

	for _, ref := range refs {
		if ref.route.Enabled {
			activeTargets++
		}
		routeName := firstNonEmpty(sanitizeRouteLogName(ref.route.Name), sanitizeRouteLogName(ref.route.ID), fmt.Sprintf("route#%d", ref.routeIdx+1))
		label := fmt.Sprintf("%s[%s]", routeName, ref.role)
		if !ref.route.Enabled {
			label += "(disabled)"
		}

		targetOK := true
		rawTargetProto := strings.TrimSpace(ref.target.TargetProtocol)
		targetProto, protoErr := normalizeRouteTargetProtocol(rawTargetProto)
		if protoErr != nil {
			targetOK = false
			recordProblem(ref.route.Enabled, false, fmt.Sprintf("%s target_protocol=%q: %s", label, sanitizeGuardLabel(rawTargetProto, 32), redactSecrets(protoErr.Error())))
		}

		rawURL := strings.TrimSpace(ref.target.URL)
		safeURL := redactSecrets(sanitizeURLForDisplay(rawURL))
		if rawURL == "" {
			targetOK = false
			recordProblem(ref.route.Enabled, false, fmt.Sprintf(cliText("%s 上游 URL 为空", "%s upstream URL is empty"), label))
		} else if err := validateOutboundURL(rawURL); err != nil {
			targetOK = false
			recordProblem(ref.route.Enabled, false, fmt.Sprintf(cliText("%s URL 未通过出站安全校验 (%s: %s)", "%s URL failed outbound security check (%s: %s)"), label, safeURL, redactSecrets(redactURLQuerySecret(err.Error()))))
		}

		effProto := effectiveCandidateProtocol(ref.route.Protocol, targetProto)
		if protoErr != nil {
			effProto = strings.ToLower(rawTargetProto)
		}
		if _, err := validateRouteModelRewrite(ref.target.ModelRewrite, effProto); err != nil {
			targetOK = false
			recordProblem(ref.route.Enabled, false, fmt.Sprintf(cliText("%s model_rewrite 非法 (%s)", "%s invalid model_rewrite (%s)"), label, redactSecrets(err.Error())))
		}

		authDesc := "client_passthrough"
		trimmedKey := strings.TrimSpace(ref.target.APIKey)
		if trimmedKey != "" {
			if isEnvSecretRef(trimmedKey) {
				varName := strings.TrimPrefix(trimmedKey, "env:")
				if !envSecretRefPattern.MatchString(varName) {
					authDesc = "env:<invalid>"
					targetOK = false
					recordProblem(ref.route.Enabled, false, fmt.Sprintf(cliText("%s 凭据引用 env:<invalid> 格式无效（格式应为 env:VAR_NAME）", "%s credential ref env:<invalid> has invalid syntax (expected env:VAR_NAME)"), label))
				} else {
					authDesc = trimmedKey
					if _, keyErr := resolveAPIKeyValue(trimmedKey); keyErr != nil {
						targetOK = false
						recordProblem(ref.route.Enabled, true, fmt.Sprintf(cliText("%s 凭据引用 %s 未就绪 (%s)", "%s credential ref %s unresolved (%s)"), label, trimmedKey, redactSecrets(keyErr.Error())))
						if !seenMissingEnv[varName] {
							seenMissingEnv[varName] = true
							missingEnvVars = append(missingEnvVars, varName)
						}
					}
				}
			} else {
				authDesc = "inline_key"
			}
		}

		if targetOK {
			inProto := firstNonEmpty(strings.TrimSpace(ref.route.Protocol), "*")
			desc := fmt.Sprintf("%s: %s->%s %s (auth=%s", label, inProto, targetProto, safeURL, authDesc)
			if rw := strings.TrimSpace(ref.target.ModelRewrite); rw != "" {
				desc += ", rewrite=" + sanitizeGuardLabel(rw, 64)
			}
			desc += ")"
			validDescs = append(validDescs, desc)
		}
	}

	buildFixCmd := func(hasNonEnv bool) string {
		if len(missingEnvVars) > 0 && !hasNonEnv {
			return fmt.Sprintf("export %s=<your-api-key>", missingEnvVars[0])
		}
		if len(missingEnvVars) > 0 && hasNonEnv {
			return fmt.Sprintf("export %s=<your-api-key> && babel route list", missingEnvVars[0])
		}
		return "babel route list"
	}

	if len(activeProblems) > 0 {
		allProblems := append(append([]string(nil), activeProblems...), disabledProblems...)
		return doctorCheck{
			Name:    "cross_protocol_routes",
			Status:  "fail",
			Summary: fmt.Sprintf(cliText("存在 %d 处启用的跨协议路由配置异常", "%d active cross-protocol route issue(s) found"), len(activeProblems)),
			Detail:  strings.Join(allProblems, "; "),
			Hint:    cliText("使用 `babel route list` 检查跨协议路由 URL、target_protocol、model_rewrite 及 env:VAR 环境变量。", "Run `babel route list` to fix cross-protocol URLs, target_protocol, model_rewrite, and export any missing env:VAR credentials."),
			FixCmd:  buildFixCmd(hasActiveNonEnvIssue),
		}
	}
	if len(disabledProblems) > 0 {
		return doctorCheck{
			Name:    "cross_protocol_routes",
			Status:  "warn",
			Summary: fmt.Sprintf(cliText("已禁用跨协议路由存在 %d 处配置异常（%d 个启用目标正常）", "%d issue(s) in disabled cross-protocol routes (%d active target(s) valid)"), len(disabledProblems), activeTargets),
			Detail:  strings.Join(disabledProblems, "; "),
			Hint:    cliText("启用这些路由前请先修复 URL / model_rewrite 或导出对应 env:VAR 环境变量。", "Fix disabled cross-protocol route URLs, model_rewrite, or missing env:VAR credentials before enabling them."),
			FixCmd:  buildFixCmd(hasDisNonEnvIssue),
		}
	}
	return doctorCheck{
		Name:    "cross_protocol_routes",
		Status:  "pass",
		Summary: fmt.Sprintf(cliText("跨协议路由就绪（共 %d 个目标，%d 个启用）", "Cross-protocol routes ready (%d target(s), %d active)"), len(refs), activeTargets),
		Detail:  strings.Join(validDescs, "; "),
	}
}

func checkDoctorLinkedProfiles(cfg Config, requestedName string, prof Profile, resolveErr error) doctorCheck {
	targetProf := prof
	if resolveErr != nil {
		rawName := strings.TrimSpace(requestedName)
		if rawName == "" {
			rawName = strings.TrimSpace(cfg.ActiveProfile)
		}
		rawProf, exists := cfg.Profiles[rawName]
		if !exists {
			return doctorCheck{
				Name:    "linked_profiles",
				Status:  "skip",
				Summary: cliText("方案未解析，跳过关联方案检查", "Profile unresolved; skipped linked profiles check"),
			}
		}
		rawProf.Name = rawName
		targetProf = rawProf
	}
	type linkedRef struct {
		field string
		name  string
		fatal bool
	}
	var refs []linkedRef
	if ap := strings.TrimSpace(targetProf.AuditProfile); ap != "" && ap != targetProf.Name {
		refs = append(refs, linkedRef{"audit_profile", ap, true})
	}
	if rp := strings.TrimSpace(targetProf.ReaderProfile); rp != "" && rp != targetProf.Name {
		refs = append(refs, linkedRef{"reader_profile", rp, true})
	}
	if fp := strings.TrimSpace(targetProf.FallbackProfile); fp != "" && fp != targetProf.Name {
		refs = append(refs, linkedRef{"fallback_profile", fp, false})
	}
	if len(refs) == 0 {
		return doctorCheck{
			Name:    "linked_profiles",
			Status:  "pass",
			Summary: cliText("未引用独立 audit_profile / reader_profile / fallback_profile（沿用主编译方案）", "No separate audit_profile / reader_profile / fallback_profile referenced (uses primary profile)"),
		}
	}

	var verified []string
	var fatalProblems []string
	var fallbackProblems []string
	addProblem := func(fatal bool, msg string) {
		if fatal {
			fatalProblems = append(fatalProblems, msg)
		} else {
			fallbackProblems = append(fallbackProblems, msg)
		}
	}
	for _, ref := range refs {
		sec, ok := cfg.Profiles[ref.name]
		if !ok {
			addProblem(ref.fatal, fmt.Sprintf(cliText("%s=%s 不存在", "%s=%s not found"), ref.field, ref.name))
			continue
		}
		sec.Name = ref.name
		apiKey := strings.TrimSpace(sec.APIKey)
		if apiKey == "" {
			addProblem(ref.fatal, fmt.Sprintf(cliText("%s=%s 未设置 API Key", "%s=%s has no API key"), ref.field, ref.name))
			continue
		}
		if isEnvSecretRef(apiKey) {
			varName := strings.TrimPrefix(apiKey, "env:")
			if !envSecretRefPattern.MatchString(varName) {
				addProblem(ref.fatal, fmt.Sprintf(cliText("%s=%s 凭据引用 env:<invalid> 格式无效（格式应为 env:VAR_NAME）", "%s=%s credential ref env:<invalid> has invalid syntax (expected env:VAR_NAME)"), ref.field, ref.name))
				continue
			}
			if _, err := resolveAPIKeyValue(apiKey); err != nil {
				addProblem(ref.fatal, fmt.Sprintf(cliText("%s=%s 凭据引用 %s 未就绪 (%v)", "%s=%s credential ref %s unresolved (%v)"), ref.field, ref.name, apiKey, err))
				continue
			}
		}
		targetURL := compilerRequestURL(effectiveCompilerProfile(sec).BaseURL)
		if err := validateOutboundURL(targetURL); err != nil {
			addProblem(ref.fatal, fmt.Sprintf(cliText("%s=%s 目标 URL 未通过出站安全校验: %s (%v)", "%s=%s target URL failed outbound security check: %s (%v)"), ref.field, ref.name, sanitizeURLForDisplay(targetURL), err))
			continue
		}
		verified = append(verified, fmt.Sprintf("%s=%s (model=%s)", ref.field, ref.name, sec.Model))
	}
	if len(fatalProblems) > 0 {
		allProblems := append(append([]string(nil), fatalProblems...), fallbackProblems...)
		return doctorCheck{
			Name:    "linked_profiles",
			Status:  "fail",
			Summary: cliText("关联的 audit_profile / reader_profile 配置存在异常", "Linked audit_profile / reader_profile configuration has errors"),
			Detail:  strings.Join(allProblems, "; "),
			Hint:    cliText("检查引用方案名是否存在、对应 env:VAR 环境变量是否导出以及 base_url 是否有效。", "Verify referenced profile names exist, env:VAR variables are exported, and base_url is valid."),
		}
	}
	if len(fallbackProblems) > 0 {
		fixCmd := ""
		if targetProf.Name != "" {
			fixCmd = fmt.Sprintf(`babel -save-config -profile %s -fallback-profile ""`, targetProf.Name)
		}
		return doctorCheck{
			Name:    "linked_profiles",
			Status:  "warn",
			Summary: cliText("备用编译方案 fallback_profile 配置存在异常（主编译方案仍可用）", "Fallback compiler profile has issues (primary profile remains usable)"),
			Detail:  strings.Join(fallbackProblems, "; "),
			Hint:    cliText("补全 fallback_profile 方案及其 API Key，或清空 fallback_profile 停用自动溢出分流。", "Fix the fallback_profile configuration and API key, or clear fallback_profile to disable spillover."),
			FixCmd:  fixCmd,
		}
	}
	return doctorCheck{
		Name:    "linked_profiles",
		Status:  "pass",
		Summary: fmt.Sprintf(cliText("关联方案就绪 (%s)", "Linked profiles ready (%s)"), strings.Join(verified, ", ")),
	}
}

const maxDoctorCacheInspectBytes int64 = 64 * 1024 * 1024

func inspectBoundedJSONFileReadOnly(label, path string, limit int64, checkWritable bool) (string, string) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Sprintf(cliText("%s: 未创建 (%s)", "%s: not created (%s)"), label, path), ""
		}
		return fmt.Sprintf(cliText("%s: 不可读取 (%s: %v)", "%s: unreadable (%s: %v)"), label, path, err), fmt.Sprintf(cliText("%s stat 失败", "%s stat failed"), label)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Sprintf(cliText("%s: 符号链接存在安全风险 (%s)", "%s: symlink poses security risk (%s)"), label, path), fmt.Sprintf(cliText("%s 路径为符号链接", "%s path is a symlink"), label)
	}
	if info.IsDir() {
		return fmt.Sprintf(cliText("%s: 异常目录占用 (%s)", "%s: unexpected directory (%s)"), label, path), fmt.Sprintf(cliText("%s 路径是目录而非文件", "%s path is a directory, not a file"), label)
	}
	if checkWritable && runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if !isOwnedByCurrentUser(info) {
			return fmt.Sprintf(cliText("%s: 文件非当前用户所有 (%s, perm=%04o)", "%s: file not owned by current user (%s, perm=%04o)"), label, path, info.Mode().Perm()), fmt.Sprintf(cliText("%s 缺少写权限（非当前用户所有）", "%s lacks write permission (not owned by current user)"), label)
		}
		if info.Mode().Perm()&0200 == 0 {
			return fmt.Sprintf(cliText("%s: 文件不可写 (%s, perm=%04o)", "%s: file is not writable (%s, perm=%04o)"), label, path, info.Mode().Perm()), fmt.Sprintf(cliText("%s 缺少写权限", "%s lacks write permission"), label)
		}
	}
	if limit > maxDoctorCacheInspectBytes {
		limit = maxDoctorCacheInspectBytes
	}
	if info.Size() > limit {
		return fmt.Sprintf(cliText("%s: %d B (%s)（超过校验上限，已跳过完整性校验）", "%s: %d B (%s) (exceeds inspection limit; integrity check skipped)"), label, info.Size(), path), ""
	}
	if info.Size() > 0 {
		data, readErr := readBoundedRegularFile(path, limit)
		if readErr != nil {
			if strings.Contains(readErr.Error(), "上限") {
				return fmt.Sprintf(cliText("%s: %d B (%s)（超过校验上限，已跳过完整性校验）", "%s: %d B (%s) (exceeds inspection limit; integrity check skipped)"), label, info.Size(), path), ""
			}
			return fmt.Sprintf(cliText("%s: 读取失败 (%v)", "%s: read failed (%v)"), label, readErr), fmt.Sprintf(cliText("%s 读取失败", "%s read failed"), label)
		}
		if len(strings.TrimSpace(string(data))) > 0 && !json.Valid(data) {
			return fmt.Sprintf(cliText("%s: JSON 已损坏 (%s, %d B)", "%s: corrupted JSON (%s, %d B)"), label, path, info.Size()), fmt.Sprintf(cliText("%s JSON 校验失败", "%s JSON validation failed"), label)
		}
	}
	return fmt.Sprintf("%s: %d B (%s)", label, info.Size(), path), ""
}

func inspectCacheFileReadOnly(label, path string) (string, string) {
	return inspectBoundedJSONFileReadOnly(label, path, maxCacheBytesLimit(), false)
}

func inspectStateDirReadOnly(dir string) (string, string) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	info, statErr := os.Stat(absDir)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return fmt.Sprintf(cliText("目录不存在 (%s)", "directory missing (%s)"), absDir), fmt.Sprintf(cliText("状态目录不存在 (%s)", "state directory missing (%s)"), absDir)
		}
		return fmt.Sprintf(cliText("目录不可访问 (%s: %v)", "directory inaccessible (%s: %v)"), absDir, statErr), fmt.Sprintf(cliText("状态目录不可访问 (%s)", "state directory inaccessible (%s)"), absDir)
	}
	if !info.IsDir() {
		return fmt.Sprintf(cliText("路径不是目录 (%s)", "path is not a directory (%s)"), absDir), fmt.Sprintf(cliText("状态路径不是目录 (%s)", "state path is not a directory (%s)"), absDir)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if !isOwnedByCurrentUser(info) {
			return fmt.Sprintf(cliText("目录非当前用户所有 (%s, perm=%04o)", "directory not owned by current user (%s, perm=%04o)"), absDir, info.Mode().Perm()), fmt.Sprintf(cliText("状态目录缺少写权限（非当前用户所有: %s）", "state directory lacks write permission (not owned by current user: %s)"), absDir)
		}
		if info.Mode().Perm()&0200 == 0 {
			return fmt.Sprintf(cliText("目录不可写 (%s, perm=%04o)", "directory not writable (%s, perm=%04o)"), absDir, info.Mode().Perm()), fmt.Sprintf(cliText("状态目录缺少写权限 (%s)", "state directory lacks write permission (%s)"), absDir)
		}
	}
	return fmt.Sprintf(cliText("目录可写 (%s)", "directory writable (%s)"), absDir), ""
}

func checkDoctorStateFiles() doctorCheck {
	histPath := auditHistoryFilePath()
	savPath := savingsFilePath()

	seenDirs := make(map[string]bool)
	var dirDescs []string
	var warns []string
	for _, p := range []string{histPath, savPath} {
		d := filepath.Dir(p)
		if absD, err := filepath.Abs(d); err == nil {
			d = absD
		}
		if seenDirs[d] {
			continue
		}
		seenDirs[d] = true
		desc, warn := inspectStateDirReadOnly(d)
		dirDescs = append(dirDescs, desc)
		if warn != "" {
			warns = append(warns, warn)
		}
	}

	histDesc, histWarn := inspectBoundedJSONFileReadOnly(cliText("历史记录", "audit_history"), histPath, maxAuditHistoryMaxBytesCap*2, true)
	savDesc, savWarn := inspectBoundedJSONFileReadOnly(cliText("节省趋势", "savings"), savPath, 8<<20, true)
	ledgerDesc, ledgerWarn := inspectBoundedJSONFileReadOnly(cliText("成本账本", "cost_ledger"), ledgerFilePath(), 32<<20, true)
	if histWarn != "" {
		warns = append(warns, histWarn)
	}
	if savWarn != "" {
		warns = append(warns, savWarn)
	}
	if ledgerWarn != "" {
		warns = append(warns, ledgerWarn)
	}
	detail := strings.Join(append(dirDescs, histDesc, savDesc, ledgerDesc), " | ")
	if len(warns) > 0 {
		return doctorCheck{
			Name:    "state_files",
			Status:  "warn",
			Summary: strings.Join(warns, "; "),
			Detail:  detail,
			Hint:    cliText("请确认状态文件目录存在且当前用户具备写权限；若 .babel_audit_history.json 或 .babel_savings.json 已损坏，可备份后移除。", "Verify the state directory exists and is writable; back up and remove any corrupted .babel_audit_history.json or .babel_savings.json."),
		}
	}
	return doctorCheck{
		Name:    "state_files",
		Status:  "pass",
		Summary: cliText("状态文件目录可写且持久化文件健康", "State directory is writable and persistent files are healthy"),
		Detail:  detail,
	}
}

func checkDoctorCaches() doctorCheck {
	compileDesc, compileWarn := inspectCacheFileReadOnly(cliText("编译缓存", "compile_cache"), cacheFilePath())
	valDesc, valWarn := inspectCacheFileReadOnly(cliText("校验缓存", "validation_cache"), validationCacheFilePath())
	var warns []string
	if compileWarn != "" {
		warns = append(warns, compileWarn)
	}
	if valWarn != "" {
		warns = append(warns, valWarn)
	}
	if len(warns) > 0 {
		return doctorCheck{
			Name:    "caches",
			Status:  "warn",
			Summary: strings.Join(warns, "; "),
			Detail:  compileDesc + " | " + valDesc,
			Hint:    cliText("可执行 babel -clear-cache 安全清理损坏缓存。", "Run `babel cache clear` (or `babel -clear-cache`) to safely reset corrupted caches."),
			FixCmd:  "babel -clear-cache",
		}
	}
	return doctorCheck{
		Name:    "caches",
		Status:  "pass",
		Summary: cliText("本机缓存健康", "Local caches healthy"),
		Detail:  compileDesc + " | " + valDesc,
	}
}

func probeDoctorProxyAPIAuth(normAddr string) (int, error) {
	if !isLocalProbeAddr(normAddr) {
		return 0, fmt.Errorf(cliText("拒绝向非本机地址 %s 发送管理接口鉴权探测", "refusing to send management auth probe to non-local address %s"), normAddr)
	}
	tok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN"))
	if tok != "" {
		if _, _, verified := checkRunningBabelProxyWithToken(normAddr); !verified {
			return 0, fmt.Errorf(cliText("未通过本地 Babel 实例证明校验，拒绝向 %s 发送 BABEL_AUTH_TOKEN", "local Babel instance proof verification failed; refusing to send BABEL_AUTH_TOKEN to %s"), normAddr)
		}
	}
	return probeDoctorProxyAPIAuthWithVerified(normAddr, tok != "")
}

func probeDoctorProxyAPIAuthWithVerified(normAddr string, attachToken bool) (int, error) {
	if !isLocalProbeAddr(normAddr) {
		return 0, fmt.Errorf(cliText("拒绝向非本机地址 %s 发送管理接口鉴权探测", "refusing to send management auth probe to non-local address %s"), normAddr)
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+normAddr+"/api/config", nil)
	if err != nil {
		return 0, err
	}
	if attachToken {
		if tok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN")); tok != "" {
			req.Header.Set("X-Babel-Auth-Token", tok)
		}
	}
	client := newLocalProbeHTTPClient(normAddr, 500*time.Millisecond)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return resp.StatusCode, nil
}

func checkDoctorProxyAuth(trimmedAddr string, nonLoopback, proxyRunning bool, normAddr string, proofVerified bool) *doctorCheck {
	authToken := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN"))
	if proxyRunning {
		if authToken != "" && !proofVerified {
			return &doctorCheck{
				Name:    "proxy_auth",
				Status:  "warn",
				Summary: fmt.Sprintf(cliText("目标 http://%s 未通过本机实例证明校验，已拒绝发送 BABEL_AUTH_TOKEN", "Target http://%s failed local instance proof verification; refused to send BABEL_AUTH_TOKEN"), normAddr),
				Detail:  fmt.Sprintf(cliText("GET http://%s/healthz 缺少有效的 X-Babel-Instance-Proof", "GET http://%s/healthz lacks a valid X-Babel-Instance-Proof"), normAddr),
				Hint:    cliText("请确认该端口由当前用户下的 Babel 实例监听（防止伪造 /healthz 窃取 BABEL_AUTH_TOKEN）；若代理以其他系统用户运行，可切换同用户启动后再检。", "Ensure this port is owned by a Babel instance started by the current user before sending BABEL_AUTH_TOKEN."),
			}
		}
		statusCode, probeErr := probeDoctorProxyAPIAuthWithVerified(normAddr, proofVerified)
		if probeErr == nil && statusCode == http.StatusUnauthorized {
			return &doctorCheck{
				Name:    "proxy_auth",
				Status:  "warn",
				Summary: cliText("运行中代理的管理接口 /api/* 返回 401（需要有效的 BABEL_AUTH_TOKEN）", "Running proxy management API /api/* returned 401 (valid BABEL_AUTH_TOKEN required)"),
				Detail:  fmt.Sprintf("GET http://%s/api/config -> HTTP 401", normAddr),
				Hint:    cliText("代理已启用 BABEL_AUTH_TOKEN 保护；请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试（不影响 /v1/* 与 /v1beta/* 代理转发）。", "Export the matching BABEL_AUTH_TOKEN in your shell and retry (does not affect /v1/* or /v1beta/* proxy forwarding)."),
				FixCmd:  cliText("export BABEL_AUTH_TOKEN=<你的管理口令>", "export BABEL_AUTH_TOKEN=<your-management-token>"),
			}
		}
		if nonLoopback && authToken == "" {
			return &doctorCheck{
				Name:    "proxy_auth",
				Status:  "warn",
				Summary: fmt.Sprintf(cliText("非环回监听 (%s) 未启用 BABEL_AUTH_TOKEN 管理鉴权", "Non-loopback listener (%s) is running without BABEL_AUTH_TOKEN"), trimmedAddr),
				Hint:    cliText("局域网或 0.0.0.0 监听下建议设置 BABEL_AUTH_TOKEN 保护 /api/* 管理接口（不影响 /v1/* 与 /v1beta/* 代理转发）。", "Set BABEL_AUTH_TOKEN on LAN / 0.0.0.0 listeners to protect /api/* management endpoints."),
				FixCmd:  cliText("export BABEL_AUTH_TOKEN=<随机高熵口令>", "export BABEL_AUTH_TOKEN=<high-entropy-token>"),
			}
		}
		if probeErr == nil && statusCode == http.StatusOK {
			if authToken != "" {
				return &doctorCheck{
					Name:    "proxy_auth",
					Status:  "pass",
					Summary: cliText("管理接口 /api/* 鉴权已通过 (BABEL_AUTH_TOKEN)", "Management API /api/* authentication passed (BABEL_AUTH_TOKEN)"),
					Detail:  fmt.Sprintf("GET http://%s/api/config -> HTTP 200", normAddr),
				}
			}
			return &doctorCheck{
				Name:    "proxy_auth",
				Status:  "pass",
				Summary: cliText("环回管理接口 /api/* 可达（未启用 BABEL_AUTH_TOKEN）", "Loopback management API /api/* reachable (BABEL_AUTH_TOKEN not set)"),
			}
		}
		return nil
	}

	if nonLoopback && authToken == "" {
		return &doctorCheck{
			Name:    "proxy_auth",
			Status:  "warn",
			Summary: fmt.Sprintf(cliText("非环回监听 (%s) 未配置 BABEL_AUTH_TOKEN", "Non-loopback listener (%s) has no BABEL_AUTH_TOKEN configured"), trimmedAddr),
			Hint:    cliText("启动 0.0.0.0 / 局域网代理前建议设置 BABEL_AUTH_TOKEN 保护 /api/* 管理接口（不影响 /v1/* 与 /v1beta/* 代理转发）。", "Set BABEL_AUTH_TOKEN before starting a 0.0.0.0 / LAN proxy to protect /api/* management endpoints."),
			FixCmd:  cliText("export BABEL_AUTH_TOKEN=<随机高熵口令>", "export BABEL_AUTH_TOKEN=<high-entropy-token>"),
		}
	}
	if authToken != "" {
		return &doctorCheck{
			Name:    "proxy_auth",
			Status:  "pass",
			Summary: cliText("已配置 BABEL_AUTH_TOKEN（待代理启动后校验 /api/*）", "BABEL_AUTH_TOKEN configured (will verify /api/* once proxy is running)"),
		}
	}
	return nil
}

func sanitizeDoctorProbeAddr(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		return redactSecrets(sanitizeURLForDisplay(trimmed))
	}
	cleaned := redactSecrets(redactURLQuerySecret(trimmed))
	if at := strings.LastIndexByte(cleaned, '@'); at >= 0 {
		cleaned = "***[REDACTED]" + cleaned[at:]
	}
	return cleaned
}

type doctorProxyHealthz struct {
	wrapProxyStats
	GuardrailHealthSummary
}

func fetchDoctorProxyHealthzVerified(addr, expectedToken string) (doctorProxyHealthz, bool) {
	var out doctorProxyHealthz
	addr = strings.TrimSpace(addr)
	if addr == "" || !isLocalProbeAddr(addr) {
		return out, false
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return out, false
	}
	challenge := ""
	if expectedToken != "" {
		challenge, err = randomHexBytes(16)
		if err != nil {
			return out, false
		}
		req.Header.Set("X-Babel-Instance-Challenge", challenge)
	}
	client := newLocalProbeHTTPClient(addr, 500*time.Millisecond)
	resp, err := client.Do(req)
	if err != nil {
		return out, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Babel-Service") != "babel-compiler" {
		return out, false
	}
	if expectedToken != "" && !verifyInstanceHMAC(expectedToken, challenge, resp.Header.Get("X-Babel-Instance-Proof")) {
		return out, false
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&out); err != nil {
		return out, false
	}
	return out, true
}

func checkDoctorProxyWithAuth(rawAddr string, explicitServe bool) []doctorCheck {
	checks, _, _ := checkDoctorProxyWithAuthAndGuardrails(rawAddr, explicitServe)
	return checks
}

func checkDoctorProxyWithAuthAndGuardrails(rawAddr string, explicitServe bool) ([]doctorCheck, GuardrailHealthSummary, bool) {
	trimmed := strings.TrimSpace(rawAddr)
	if trimmed == "" && !explicitServe {
		trimmed = strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR"))
	}
	if trimmed == "" {
		trimmed = "127.0.0.1:8080"
	}
	origAddr := trimmed
	if strings.HasPrefix(strings.ToLower(trimmed), "http://") {
		trimmed = strings.TrimSuffix(trimmed[len("http://"):], "/")
	}
	normAddr, _, err := localProbeAddress(trimmed)
	if err != nil {
		safeAddr := sanitizeDoctorProbeAddr(origAddr)
		detail := err.Error()
		if trimmed != "" && safeAddr != "" && safeAddr != trimmed {
			detail = strings.ReplaceAll(detail, trimmed, safeAddr)
		}
		if origAddr != "" && safeAddr != "" && safeAddr != origAddr {
			detail = strings.ReplaceAll(detail, origAddr, safeAddr)
		}
		detail = redactSecrets(redactURLQuerySecret(detail))
		return []doctorCheck{{
			Name:    "proxy",
			Status:  "fail",
			Summary: fmt.Sprintf(cliText("代理探测地址非法: %s", "Invalid proxy probe address: %s"), safeAddr),
			Detail:  detail,
			Hint:    cliText("请填写本机环回地址（如 127.0.0.1:8080）、通配地址（0.0.0.0:18080）或局域网私有 IP。", "Use a local loopback address (e.g. 127.0.0.1:8080), wildcard (0.0.0.0:18080), or private LAN IP."),
		}}, GuardrailHealthSummary{}, false
	}
	_, _, nonLoopback, _ := serverListenAddress(trimmed)

	var (
		hz            doctorProxyHealthz
		ok            bool
		proofVerified bool
	)
	if verifiedAddr, instanceToken, verified := checkRunningBabelProxyWithToken(trimmed); verified {
		if s, sOK := fetchDoctorProxyHealthzVerified(verifiedAddr, instanceToken); sOK {
			hz = s
			ok = true
			proofVerified = true
		}
	} else {
		hz, ok = fetchDoctorProxyHealthzVerified(normAddr, "")
	}

	if ok {
		stats := hz.wrapProxyStats
		mode := formatCLIProxyModeBadge(resolveWrapProxyMode(stats))
		domainsDesc := "off"
		if len(stats.ProxySpeed.DefaultDomains) > 0 {
			domainsDesc = strings.Join(stats.ProxySpeed.DefaultDomains, ",")
		}
		cbState := firstNonEmpty(stats.Circuit.State, "CLOSED")
		persistDesc := firstNonEmpty(stats.PersistenceHealth.Mode, "primary_owner")
		if stats.PersistenceHealth.Mode == persistenceModeSecondaryReadonly && stats.PersistenceHealth.OwnerPID > 0 {
			persistDesc = fmt.Sprintf("secondary_readonly(owner_pid=%d)", stats.PersistenceHealth.OwnerPID)
		}
		detail := fmt.Sprintf("domains=%s, tool_result_keep=%d, p95=%dms, circuit=%s, persistence=%s",
			domainsDesc, stats.ProxySpeed.ToolResultKeep, stats.Metrics.CompileMsP95, cbState, persistDesc)
		summary := fmt.Sprintf(
			cliText("本地代理运行中 [%s] http://%s (方案=%s, 请求=%d, 采用=%d, 净节省=%d tok)", "Local proxy running [%s] http://%s (profile=%s, reqs=%d, adopted=%d, net_saved=%d tok)"),
			mode, normAddr, firstNonEmpty(stats.Profile.Name, "default"),
			stats.Metrics.RequestsTotal, stats.Metrics.AdoptedTotal, stats.ROI.NetSavedTokens)
		proxyChk := doctorCheck{
			Name:    "proxy",
			Status:  "pass",
			Summary: summary,
			Detail:  detail,
		}
		if cbState != "CLOSED" {
			proxyChk.Status = "warn"
			proxyChk.Hint = fmt.Sprintf(cliText(
				"编译熔断器处于 %s 状态，代理将暂回退原文转发；可执行 POST /api/logs {\"action\":\"reset_circuit\"} 手动重置。",
				"Compiler circuit breaker is %s; proxy passes traffic through until reset via POST /api/logs {\"action\":\"reset_circuit\"}.",
			), cbState)
		}
		if !proofVerified {
			proxyChk.Status = "warn"
			if proxyChk.Hint == "" {
				proxyChk.Hint = cliText(
					"响应 /healthz 的进程未通过本机实例 HMAC 证明校验（可能是非当前用户启动的服务或伪造监听器）。",
					"The listener responding to /healthz failed local instance HMAC proof verification (may belong to another user or an untrusted process).",
				)
			}
		}
		out := []doctorCheck{proxyChk}
		if authChk := checkDoctorProxyAuth(trimmed, nonLoopback, true, normAddr, proofVerified); authChk != nil {
			out = append(out, *authChk)
		}
		return out, hz.GuardrailHealthSummary, true
	}

	var proxyChk doctorCheck
	if explicitServe {
		proxyChk = doctorCheck{
			Name:    "proxy",
			Status:  "fail",
			Summary: fmt.Sprintf(cliText("指定的本地代理未响应 http://%s/healthz", "Specified local proxy did not respond at http://%s/healthz"), normAddr),
			Hint:    cliText("请确认对应端口的服务已启动，或检查端口号是否正确。", "Verify Babel is running on that port or check the configured address."),
			FixCmd:  fmt.Sprintf("babel -serve %s", normAddr),
		}
	} else {
		proxyChk = doctorCheck{
			Name:    "proxy",
			Status:  "warn",
			Summary: fmt.Sprintf(cliText("未检测到运行中默认代理 http://%s（按需启动或使用 babel wrap）", "No running default proxy at http://%s (start with `babel serve` or use `babel wrap`)"), normAddr),
			Hint:    cliText("若需常驻后台透明代理可手动启动，或直接运行 babel wrap -- <cli>。", "Start a persistent proxy with `babel serve` or launch a session via `babel wrap -- <cli>`."),
			FixCmd:  fmt.Sprintf("babel -serve %s", normAddr),
		}
	}
	out := []doctorCheck{proxyChk}
	if authChk := checkDoctorProxyAuth(trimmed, nonLoopback, false, normAddr, false); authChk != nil {
		out = append(out, *authChk)
	}
	return out, GuardrailHealthSummary{}, false
}

// inspectRawGuardrailsFastUpstream reads the raw on-disk tier_routing.fast_upstream_url
// (strictly read-only) so doctor still catches invalid/SSRF URLs that
// loadGuardrailsConfigFile's best-effort sanitizer silently clears.
func inspectRawGuardrailsFastUpstream(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || checkRuntimeDirNotSymlink(filepath.Dir(trimmed)) != nil {
		return ""
	}
	data, err := readBoundedRegularFile(trimmed, maxGuardrailsFileBytes)
	if err != nil {
		return ""
	}
	clean, _ := stripUTF8BOMBytes(data)
	var raw struct {
		TierRouting *struct {
			FastUpstreamURL string `json:"fast_upstream_url"`
		} `json:"tier_routing"`
	}
	if json.Unmarshal(clean, &raw) != nil || raw.TierRouting == nil {
		return ""
	}
	return strings.TrimSpace(raw.TierRouting.FastUpstreamURL)
}

func collectDoctorConfiguredUpstreams(prof Profile) []string {
	var urls []string
	add := func(raw string) {
		if u := strings.TrimSpace(raw); u != "" {
			urls = append(urls, u)
		}
	}
	add(prof.UpstreamURL)
	add(prof.UpstreamOpenAI)
	add(prof.UpstreamAnthropic)
	add(prof.UpstreamGemini)
	for _, r := range prof.UpstreamRoutes {
		if !r.Enabled {
			continue
		}
		targetProto := strings.TrimSpace(r.Primary.TargetProtocol)
		if targetProto != "" && !strings.EqualFold(targetProto, strings.TrimSpace(r.Protocol)) {
			continue
		}
		add(r.Primary.URL)
	}
	return urls
}

func checkDoctorGuardrails(prof Profile, resolveErr error, liveGuard GuardrailHealthSummary, hasLive bool) doctorCheck {
	path := guardrailsConfigFilePath()
	gCfg, tCfg, exists, loadErr := loadGuardrailsConfigFile(path)

	rawFastUpstream := ""
	if exists && loadErr == nil {
		rawFastUpstream = inspectRawGuardrailsFastUpstream(path)
	}

	var (
		warns   []string
		hints   []string
		details []string
		fixCmd  string
	)
	setFixCmd := func(cmd string) {
		if fixCmd == "" {
			fixCmd = cmd
		}
	}

	if loadErr != nil {
		warns = append(warns, fmt.Sprintf(cliText("guardrails 配置文件异常 (%s)", "guardrails config file invalid (%s)"), redactSecrets(loadErr.Error())))
		hints = append(hints, cliText("请检查 ~/.babel_runtime/guardrails.json 权限或 JSON 格式，或执行 `babel guard reset --all` 重置。", "Check ~/.babel_runtime/guardrails.json permissions/JSON, or run `babel guard reset --all`."))
		setFixCmd("babel guard reset --all")
	}

	// Build concise telemetry detail parts.
	if gCfg.LoopDetectionEnabled {
		loopMode := "warn_only"
		if gCfg.LoopHardStop {
			loopMode = "hard_stop"
		}
		details = append(details, fmt.Sprintf("loop=on(threshold=%d,window=%ds,mode=%s)", gCfg.LoopThreshold, gCfg.LoopWindowSeconds, loopMode))
	} else {
		details = append(details, "loop=off")
	}
	budgetMode := "warn_only"
	if gCfg.BudgetHardStop {
		budgetMode = "hard_stop"
	}
	details = append(details, fmt.Sprintf("budget(1h=%s,24h=%s,mode=%s)", formatGuardBudgetLimit(gCfg.HourlyBudgetUSD), formatGuardBudgetLimit(gCfg.DailyBudgetUSD), budgetMode))

	tierEnabled := tCfg.Enabled || (hasLive && liveGuard.TierRoutingEnabled)
	fastModel := strings.TrimSpace(tCfg.FastModel)
	fastUpstreamURL := strings.TrimSpace(tCfg.FastUpstreamURL)
	if rawFastUpstream != "" {
		fastUpstreamURL = rawFastUpstream
	}
	if tierEnabled {
		details = append(details, fmt.Sprintf("tier_routing=on(fast_model=%s,max_tokens=%d)", firstNonEmpty(sanitizeGuardLabel(fastModel, 64), "<empty>"), tCfg.MaxPromptTokens))
	} else {
		details = append(details, "tier_routing=off")
	}
	if hasLive {
		details = append(details, fmt.Sprintf("live(alerts=%d,spend_1h=$%.4f,spend_24h=$%.4f,tier_routing=%t)",
			liveGuard.GuardrailAlertsTotal, liveGuard.HourlySpendUSD, liveGuard.DailySpendUSD, liveGuard.TierRoutingEnabled))
		if liveGuard.LatestGuardrailAlert != nil {
			details = append(details, fmt.Sprintf("latest_alert=%s(%s)",
				sanitizeGuardLabel(liveGuard.LatestGuardrailAlert.Kind, 32),
				sanitizeGuardLabel(liveGuard.LatestGuardrailAlert.Severity, 16)))
		}
	}
	if exists {
		details = append(details, "config="+path)
	} else {
		details = append(details, "config=defaults")
	}

	// Live alert check (warn with fix_cmd="babel guard status").
	if hasLive && liveGuard.GuardrailAlertsTotal > 0 {
		warns = append(warns, fmt.Sprintf(
			cliText("运行中代理已触发 %d 次护栏告警", "Running proxy recorded %d guardrail alert(s)"),
			liveGuard.GuardrailAlertsTotal,
		))
		hints = append(hints, cliText("运行 `babel guard status` 查看近期告警详情，确认后可用 `babel guard reset --alerts-only` 清除计数。", "Run `babel guard status` to inspect alerts, then `babel guard reset --alerts-only` to clear acknowledged alerts."))
		fixCmd = "babel guard status"
	}

	// Validate opt-in tier_routing configuration.
	if tierEnabled && fastModel == "" {
		warns = append(warns, cliText("已启用 tier_routing 但 fast_model 为空", "tier_routing is enabled but fast_model is empty"))
		hints = append(hints, cliText("请指定 --fast-model（如 gpt-4o-mini / claude-haiku-4-5），或关闭 tier_routing。", "Set --fast-model (e.g. gpt-4o-mini / claude-haiku-4-5) or disable tier_routing."))
		setFixCmd("babel guard set --fast-model <model-id>")
	}
	if fastUpstreamURL != "" {
		safeFastURL := redactSecrets(sanitizeURLForDisplay(fastUpstreamURL))
		if urlErr := validateOutboundURL(fastUpstreamURL); urlErr != nil {
			warns = append(warns, fmt.Sprintf(
				cliText("tier_routing fast_upstream_url 未通过出站安全校验 (%s: %s)", "tier_routing fast_upstream_url failed outbound security check (%s: %s)"),
				safeFastURL, redactSecrets(redactURLQuerySecret(urlErr.Error())),
			))
			hints = append(hints, cliText("请修正或清空 fast_upstream_url（仅允许合法 http/https 公网或本机环回地址）。", "Fix or clear fast_upstream_url (only valid public HTTPS or loopback addresses are allowed)."))
			setFixCmd(`babel guard set --fast-upstream-url ""`)
		} else if resolveErr == nil {
			configuredUpstreams := collectDoctorConfiguredUpstreams(prof)
			if len(configuredUpstreams) > 0 {
				sameOrigin := false
				for _, up := range configuredUpstreams {
					if sameUpstreamTargetOrigin(up, fastUpstreamURL) {
						sameOrigin = true
						break
					}
				}
				if !sameOrigin {
					warns = append(warns, fmt.Sprintf(
						cliText("tier_routing fast_upstream_url (%s) 与全部已配置上游不同源", "tier_routing fast_upstream_url (%s) is cross-origin with all configured upstreams"),
						safeFastURL,
					))
					hints = append(hints, cliText("Babel 强制同源凭据隔离（same-origin credential isolation），运行时不会向不同源的 fast_upstream_url 转发调用方凭据；请清空 fast_upstream_url 或与主上游保持同源。", "Babel enforces same-origin credential isolation and refuses cross-origin fast_upstream_url routing; clear fast_upstream_url or align its origin with a configured upstream."))
					setFixCmd(`babel guard set --fast-upstream-url ""`)
				}
			}
		}
	}

	if len(warns) > 0 {
		return doctorCheck{
			Name:    "guardrails",
			Status:  "warn",
			Summary: strings.Join(warns, "; "),
			Detail:  strings.Join(details, ", "),
			Hint:    strings.Join(hints, " "),
			FixCmd:  fixCmd,
		}
	}

	loopState := cliText("开启", "on")
	if !gCfg.LoopDetectionEnabled {
		loopState = cliText("关闭", "off")
	}
	tierState := cliText("关闭", "off")
	if tierEnabled {
		tierState = cliText("开启", "on")
	}
	summary := fmt.Sprintf(
		cliText("护栏就绪（循环检测=%s, 预算 1h=%s/24h=%s, 复杂度降级=%s）", "Guardrails ready (loop=%s, budget 1h=%s/24h=%s, tier_routing=%s)"),
		loopState, formatGuardBudgetLimit(gCfg.HourlyBudgetUSD), formatGuardBudgetLimit(gCfg.DailyBudgetUSD), tierState,
	)
	if hasLive {
		summary = fmt.Sprintf(
			cliText("护栏就绪（循环检测=%s, 预算 1h=%s/24h=%s, 复杂度降级=%s, 实时告警=%d）", "Guardrails ready (loop=%s, budget 1h=%s/24h=%s, tier_routing=%s, live_alerts=%d)"),
			loopState, formatGuardBudgetLimit(gCfg.HourlyBudgetUSD), formatGuardBudgetLimit(gCfg.DailyBudgetUSD), tierState, liveGuard.GuardrailAlertsTotal,
		)
	}
	return doctorCheck{
		Name:    "guardrails",
		Status:  "pass",
		Summary: summary,
		Detail:  strings.Join(details, ", "),
	}
}

func checkDoctorProxy(rawAddr string, explicitServe bool) doctorCheck {
	return checkDoctorProxyWithAuth(rawAddr, explicitServe)[0]
}

func checkDoctorVersionUpdate(ctx context.Context, currentVer string) doctorCheck {
	trimmed := strings.TrimSpace(currentVer)
	if trimmed == "" || strings.EqualFold(trimmed, "dev") {
		return doctorCheck{
			Name:    "version_update",
			Status:  "pass",
			Summary: cliText("当前为开发构建 (dev)，跳过版本更新检查", "Development build (dev); update check skipped"),
		}
	}
	res := checkCachedUpdate(ctx, trimmed)
	if res.UpdateAvailable {
		return doctorCheck{
			Name:   "version_update",
			Status: "warn",
			Summary: cliText(
				fmt.Sprintf("发现新版本 %s（当前 %s）", res.LatestVersion, trimmed),
				fmt.Sprintf("New version available: %s (current %s)", res.LatestVersion, trimmed),
			),
			Hint:   cliText("运行 babel upgrade 自动下载并校验更新。", "Run babel upgrade to self-update with SHA256 verification."),
			FixCmd: "babel upgrade",
		}
	}
	if res.Err != "" {
		return doctorCheck{
			Name:    "version_update",
			Status:  "skip",
			Summary: cliText("无法检查版本更新（离线或网络受限，已跳过）", "Unable to check for updates (offline or unreachable; skipped)"),
			Detail:  res.Err,
		}
	}
	if strings.TrimSpace(res.LatestVersion) == "" {
		return doctorCheck{
			Name:   "version_update",
			Status: "pass",
			Summary: cliText(
				fmt.Sprintf("已跳过自动更新检查（当前 %s）", trimmed),
				fmt.Sprintf("Automatic update check disabled (current %s)", trimmed),
			),
		}
	}
	return doctorCheck{
		Name:   "version_update",
		Status: "pass",
		Summary: cliText(
			fmt.Sprintf("当前版本 %s 已是最新（最新 %s）", trimmed, res.LatestVersion),
			fmt.Sprintf("Up to date (%s; latest %s)", trimmed, res.LatestVersion),
		),
	}
}

func checkDoctorDaemonDrift(currentVer string) doctorCheck {
	daemons := discoverLiveDaemons(currentVer)
	var drifted []string
	for _, d := range daemons {
		if d.VersionDrift {
			drifted = append(drifted, fmt.Sprintf("PID=%d addr=%s version=%s", d.PID, firstNonEmpty(d.Addr, "unknown"), firstNonEmpty(d.Version, "unknown")))
		}
	}
	if len(drifted) > 0 {
		return doctorCheck{
			Name:   "daemon_drift",
			Status: "warn",
			Summary: cliText(
				fmt.Sprintf("检测到 %d 个运行中代理存在版本漂移（当前 CLI %s）", len(drifted), firstNonEmpty(strings.TrimSpace(currentVer), "dev")),
				fmt.Sprintf("%d running proxy daemon(s) have version drift (current CLI %s)", len(drifted), firstNonEmpty(strings.TrimSpace(currentVer), "dev")),
			),
			Detail: strings.Join(drifted, "; "),
			Hint:   cliText("重启旧版本后台代理以切换至新版本二进制。", "Restart outdated background proxy daemons to run the current binary."),
			FixCmd: daemonDriftRestartCmd(daemons),
		}
	}
	if len(daemons) > 0 {
		return doctorCheck{
			Name:   "daemon_drift",
			Status: "pass",
			Summary: cliText(
				fmt.Sprintf("检测到 %d 个运行中本地代理实例，版本一致", len(daemons)),
				fmt.Sprintf("%d running local proxy daemon(s), version in sync", len(daemons)),
			),
		}
	}
	return doctorCheck{
		Name:    "daemon_drift",
		Status:  "pass",
		Summary: cliText("未发现版本漂移的本地代理实例", "No local proxy daemons with version drift"),
	}
}
