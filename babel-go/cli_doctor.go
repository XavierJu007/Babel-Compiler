package main

import (
	"context"
	"encoding/json"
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

	profileName := fs.String("profile", "", "指定要体检的模型配置方案（默认当前激活方案）")
	serveAddr := fs.String("serve", "", "探测运行中的本地透明代理 /healthz 地址（默认读取 BABEL_SERVE_ADDR 或 127.0.0.1:8080）")
	probe := fs.Bool("probe", false, "发送最小 1-token 上游请求校验连通性与鉴权")
	jsonOut := fs.Bool("json", false, "以结构化 JSON 格式输出体检结果")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "用法: babel doctor [-profile 方案] [-serve 127.0.0.1:8080] [-probe] [-json]\n\n只读诊断本机配置、密钥引用、思考开关、上游策略、磁盘缓存与运行中代理。\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] babel doctor 不接受多余位置参数: %v\n", fs.Args())
		return 2
	}

	explicitServe := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "serve" {
			explicitServe = true
		}
	})

	cfgPath := configPath()
	cfgInfo, cfgStatErr := os.Stat(cfgPath)
	cfgExists := cfgStatErr == nil && !cfgInfo.IsDir()
	cfg := loadConfig()
	reqProfile := strings.TrimSpace(*profileName)
	prof, resolveErr := resolveCompileProfile(cfg, CompileReq{Profile: reqProfile})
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

	var checks []doctorCheck

	// 1. config
	if resolveErr != nil {
		checks = append(checks, doctorCheck{
			Name:    "config",
			Status:  "fail",
			Summary: fmt.Sprintf("配置方案 [%s] 解析失败", strings.TrimSpace(*profileName)),
			Detail:  resolveErr.Error(),
			Hint:    "检查 babel -list-profiles 中的已有方案名称，或保存新配置方案。",
			FixCmd:  "babel -list-profiles",
		})
	} else if !cfgExists && strings.TrimSpace(prof.APIKey) == "" {
		checks = append(checks, doctorCheck{
			Name:    "config",
			Status:  "warn",
			Summary: fmt.Sprintf("未发现配置文件 %s（当前回退默认内存配置）", cfgPath),
			Hint:    "保存至少一个模型方案，或通过环境变量 BABEL_API_KEY / BABEL_BASE_URL 提供参数。",
			FixCmd:  "babel -save-config -profile default -base-url https://api.openai.com/v1 -model gpt-4o-mini -api-key env:BABEL_API_KEY",
		})
	} else {
		checks = append(checks, doctorCheck{
			Name:    "config",
			Status:  "pass",
			Summary: fmt.Sprintf("已加载方案 [%s] (model=%s, encoding=%s)", prof.Name, prof.Model, normalizeTokenEncoding(prof.TokenEncoding)),
			Detail:  cfgPath,
		})
	}

	// 2. credential (never prints plaintext API key)
	credFailed := false
	switch {
	case resolveErr != nil:
		credFailed = true
		checks = append(checks, doctorCheck{
			Name:    "credential",
			Status:  "fail",
			Summary: "无法校验证书：目标配置方案不存在",
		})
	case strings.TrimSpace(prof.APIKey) == "":
		credFailed = true
		checks = append(checks, doctorCheck{
			Name:    "credential",
			Status:  "fail",
			Summary: fmt.Sprintf("方案 [%s] 未设置 API Key", prof.Name),
			Hint:    "推荐使用 env:VAR_NAME 间接引用环境变量，避免明文密钥落盘。",
			FixCmd:  fmt.Sprintf("babel -save-config -profile %s -api-key env:BABEL_API_KEY", prof.Name),
		})
	case isEnvSecretRef(prof.APIKey):
		resolvedKey, keyErr := resolveAPIKeyValue(prof.APIKey)
		ref := strings.TrimSpace(prof.APIKey)
		if keyErr != nil {
			credFailed = true
			checks = append(checks, doctorCheck{
				Name:    "credential",
				Status:  "fail",
				Summary: fmt.Sprintf("环境变量引用 %s 未就绪", ref),
				Detail:  keyErr.Error(),
				Hint:    "在当前终端导出对应环境变量后重试，或更新配置的 env:VAR_NAME 引用。",
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:    "credential",
				Status:  "pass",
				Summary: fmt.Sprintf("凭据引用 %s 已解析（有效长度 %d）", ref, len(resolvedKey)),
			})
		}
	default:
		checks = append(checks, doctorCheck{
			Name:    "credential",
			Status:  "pass",
			Summary: fmt.Sprintf("已配置直接密钥 (%s)", maskKey(prof.APIKey)),
			Hint:    "安全建议：可改用 env:BABEL_API_KEY 避免密钥写入配置文件。",
		})
	}

	// 3. compiler_url + thinking control
	urlFailed := false
	if resolveErr != nil {
		urlFailed = true
		checks = append(checks, doctorCheck{
			Name:    "compiler_url",
			Status:  "fail",
			Summary: "无法校验编译网关 URL：目标配置方案不存在",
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
				Summary: fmt.Sprintf("编译目标 URL 未通过出站安全校验: %s", safeTargetURL),
				Detail:  err.Error(),
				Hint:    "仅允许 http/https 公网目标或显式环回测试地址。",
			})
		} else if isDeepSeekModel(effProf.Model) && !effProf.DisableThinking && strings.TrimSpace(effProf.ReasoningEffort) == "" {
			checks = append(checks, doctorCheck{
				Name:    "compiler_url",
				Status:  "warn",
				Summary: fmt.Sprintf("编译目标 %s (%s) 未关闭思考模式", safeTargetURL, effProf.Model),
				Hint:    "DeepSeek 模型建议开启 disable_thinking（或 -reasoning-effort none）以避免长推理延迟与预算耗尽 502。",
				FixCmd:  fmt.Sprintf("babel -save-config -profile %s -disable-thinking", prof.Name),
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:    "compiler_url",
				Status:  "pass",
				Summary: fmt.Sprintf("编译网关就绪 %s (model=%s, disable_thinking=%t)", safeTargetURL, effProf.Model, effProf.DisableThinking),
			})
		}
	}

	// 4. linked_profiles (audit_profile / reader_profile)
	checks = append(checks, checkDoctorLinkedProfiles(cfg, strings.TrimSpace(*profileName), prof, resolveErr))

	// 5. upstreams
	checks = append(checks, checkDoctorUpstreams(prof, resolveErr))

	// 5. pricing
	if resolveErr != nil {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "skip",
			Summary: "方案未解析，跳过 ROI 单价检查",
		})
	} else if err := validateProfilePricing(prof.CompilerInputUSDPer1M, prof.CompilerOutputUSDPer1M, prof.ConsumerInputUSDPer1M, prof.CacheReadDiscount); err != nil {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "fail",
			Summary: "模型费率或缓存折扣参数非法",
			Detail:  err.Error(),
			Hint:    "单价须 >= 0，cache_read_discount 须在 [0, 1] 区间内。",
		})
	} else if prof.CompilerInputUSDPer1M > 0 || prof.CompilerOutputUSDPer1M > 0 || prof.ConsumerInputUSDPer1M > 0 {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "pass",
			Summary: fmt.Sprintf("已配置美元 ROI 单价 (comp=%.3g/%.3g, cons=%.3g, cache_disc=%.2g)", prof.CompilerInputUSDPer1M, prof.CompilerOutputUSDPer1M, prof.ConsumerInputUSDPer1M, prof.CacheReadDiscount),
		})
	} else {
		checks = append(checks, doctorCheck{
			Name:    "pricing",
			Status:  "pass",
			Summary: "未配置 USD 单价（可选，仍统计精确净 Token 节省）",
		})
	}

	// 6. caches & state_files (strictly read-only stat + JSON integrity check)
	checks = append(checks, checkDoctorCaches())
	checks = append(checks, checkDoctorStateFiles())

	// 7. proxy (/healthz, /api/* auth, and non-loopback BABEL_AUTH_TOKEN advisory)
	checks = append(checks, checkDoctorProxyWithAuth(*serveAddr, explicitServe)...)

	// 8. version_update & daemon_drift (non-blocking informational/warning checks)
	checks = append(checks, checkDoctorVersionUpdate(context.Background(), version))
	checks = append(checks, checkDoctorDaemonDrift(version))

	// 9. optional -probe
	if !*probe {
		checks = append(checks, doctorCheck{
			Name:    "probe",
			Status:  "skip",
			Summary: "未启用最小连通性探测（加 -probe 可校验上游推理接口与鉴权）",
		})
	} else if credFailed || urlFailed {
		checks = append(checks, doctorCheck{
			Name:    "probe",
			Status:  "fail",
			Summary: "前置凭据或编译网关 URL 检查失败，跳过上游 -probe",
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
				Summary: fmt.Sprintf("上游探测成功 (%dms, model=%s)", res.LatencyMS, res.Model),
				Detail:  detail,
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:    "probe",
				Status:  "fail",
				Summary: fmt.Sprintf("上游探测失败 (%dms, HTTP %d)", res.LatencyMS, res.StatusCode),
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

	summary := fmt.Sprintf("%d 通过 · %d 警告 · %d 失败 · %d 跳过", passCount, warnCount, failCount, skipCount)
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
		fmt.Fprintf(stdout, "Babel Doctor 体检报告 (%s)\n", summary)
		for _, c := range checks {
			badge := "[" + strings.ToUpper(c.Status) + "]"
			fmt.Fprintf(stdout, "  %-6s %-13s %s\n", badge, c.Name, c.Summary)
			if c.Detail != "" {
				fmt.Fprintf(stdout, "         详情: %s\n", c.Detail)
			}
			if c.Hint != "" {
				fmt.Fprintf(stdout, "         建议: %s\n", c.Hint)
			}
			if c.FixCmd != "" {
				fmt.Fprintf(stdout, "         修复: %s\n", c.FixCmd)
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
			Summary: "方案未解析，跳过代理上游检查",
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
			Summary: "存在未通过安全校验的代理上游 URL",
			Detail:  strings.Join(invalid, "; "),
		}
	}
	// Compute actual per-protocol routing readiness matching proxy adapters so one
	// configured protocol never implies all other protocols are ready.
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
			Summary: "未固定方案级上游 URL（按协议回退/覆盖路由）",
			Detail:  routeDetail,
		}
	}
	return doctorCheck{
		Name:    "upstreams",
		Status:  "pass",
		Summary: fmt.Sprintf("代理上游策略有效 (%s)", strings.Join(configured, ", ")),
		Detail:  routeDetail,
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
				Summary: "方案未解析，跳过关联方案检查",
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
			Summary: "未引用独立 audit_profile / reader_profile / fallback_profile（沿用主编译方案）",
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
			addProblem(ref.fatal, fmt.Sprintf("%s=%s 不存在", ref.field, ref.name))
			continue
		}
		sec.Name = ref.name
		apiKey := strings.TrimSpace(sec.APIKey)
		if apiKey == "" {
			addProblem(ref.fatal, fmt.Sprintf("%s=%s 未设置 API Key", ref.field, ref.name))
			continue
		}
		if isEnvSecretRef(apiKey) {
			if _, err := resolveAPIKeyValue(apiKey); err != nil {
				addProblem(ref.fatal, fmt.Sprintf("%s=%s 凭据引用 %s 未就绪 (%v)", ref.field, ref.name, apiKey, err))
				continue
			}
		}
		targetURL := compilerRequestURL(effectiveCompilerProfile(sec).BaseURL)
		if err := validateOutboundURL(targetURL); err != nil {
			addProblem(ref.fatal, fmt.Sprintf("%s=%s 目标 URL 未通过出站安全校验: %s (%v)", ref.field, ref.name, sanitizeURLForDisplay(targetURL), err))
			continue
		}
		verified = append(verified, fmt.Sprintf("%s=%s (model=%s)", ref.field, ref.name, sec.Model))
	}
	if len(fatalProblems) > 0 {
		allProblems := append(append([]string(nil), fatalProblems...), fallbackProblems...)
		return doctorCheck{
			Name:    "linked_profiles",
			Status:  "fail",
			Summary: "关联的 audit_profile / reader_profile 配置存在异常",
			Detail:  strings.Join(allProblems, "; "),
			Hint:    "检查引用方案名是否存在、对应 env:VAR 环境变量是否导出以及 base_url 是否有效。",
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
			Summary: "备用编译方案 fallback_profile 配置存在异常（主编译方案仍可用）",
			Detail:  strings.Join(fallbackProblems, "; "),
			Hint:    "补全 fallback_profile 方案及其 API Key，或清空 fallback_profile 停用自动溢出分流。",
			FixCmd:  fixCmd,
		}
	}
	return doctorCheck{
		Name:    "linked_profiles",
		Status:  "pass",
		Summary: fmt.Sprintf("关联方案就绪 (%s)", strings.Join(verified, ", ")),
	}
}

const maxDoctorCacheInspectBytes int64 = 64 * 1024 * 1024

func inspectBoundedJSONFileReadOnly(label, path string, limit int64, checkWritable bool) (string, string) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Sprintf("%s: 未创建 (%s)", label, path), ""
		}
		return fmt.Sprintf("%s: 不可读取 (%s: %v)", label, path, err), fmt.Sprintf("%s stat 失败", label)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Sprintf("%s: 符号链接存在安全风险 (%s)", label, path), fmt.Sprintf("%s 路径为符号链接", label)
	}
	if info.IsDir() {
		return fmt.Sprintf("%s: 异常目录占用 (%s)", label, path), fmt.Sprintf("%s 路径是目录而非文件", label)
	}
	if checkWritable && runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if !isOwnedByCurrentUser(info) {
			return fmt.Sprintf("%s: 文件非当前用户所有 (%s, perm=%04o)", label, path, info.Mode().Perm()), fmt.Sprintf("%s 缺少写权限（非当前用户所有）", label)
		}
		if info.Mode().Perm()&0200 == 0 {
			return fmt.Sprintf("%s: 文件不可写 (%s, perm=%04o)", label, path, info.Mode().Perm()), fmt.Sprintf("%s 缺少写权限", label)
		}
	}
	if limit > maxDoctorCacheInspectBytes {
		limit = maxDoctorCacheInspectBytes
	}
	if info.Size() > limit {
		return fmt.Sprintf("%s: %d B (%s)（超过校验上限，已跳过完整性校验）", label, info.Size(), path), ""
	}
	if info.Size() > 0 {
		data, readErr := readBoundedRegularFile(path, limit)
		if readErr != nil {
			if strings.Contains(readErr.Error(), "上限") {
				return fmt.Sprintf("%s: %d B (%s)（超过校验上限，已跳过完整性校验）", label, info.Size(), path), ""
			}
			return fmt.Sprintf("%s: 读取失败 (%v)", label, readErr), fmt.Sprintf("%s 读取失败", label)
		}
		if len(strings.TrimSpace(string(data))) > 0 && !json.Valid(data) {
			return fmt.Sprintf("%s: JSON 已损坏 (%s, %d B)", label, path, info.Size()), fmt.Sprintf("%s JSON 校验失败", label)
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
			return fmt.Sprintf("目录不存在 (%s)", absDir), fmt.Sprintf("状态目录不存在 (%s)", absDir)
		}
		return fmt.Sprintf("目录不可访问 (%s: %v)", absDir, statErr), fmt.Sprintf("状态目录不可访问 (%s)", absDir)
	}
	if !info.IsDir() {
		return fmt.Sprintf("路径不是目录 (%s)", absDir), fmt.Sprintf("状态路径不是目录 (%s)", absDir)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if !isOwnedByCurrentUser(info) {
			return fmt.Sprintf("目录非当前用户所有 (%s, perm=%04o)", absDir, info.Mode().Perm()), fmt.Sprintf("状态目录缺少写权限（非当前用户所有: %s）", absDir)
		}
		if info.Mode().Perm()&0200 == 0 {
			return fmt.Sprintf("目录不可写 (%s, perm=%04o)", absDir, info.Mode().Perm()), fmt.Sprintf("状态目录缺少写权限 (%s)", absDir)
		}
	}
	return fmt.Sprintf("目录可写 (%s)", absDir), ""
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

	histDesc, histWarn := inspectBoundedJSONFileReadOnly("历史记录", histPath, maxAuditHistoryMaxBytesCap*2, true)
	savDesc, savWarn := inspectBoundedJSONFileReadOnly("节省趋势", savPath, 8<<20, true)
	ledgerDesc, ledgerWarn := inspectBoundedJSONFileReadOnly("成本账本", ledgerFilePath(), 32<<20, true)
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
			Hint:    "请确认状态文件目录存在且当前用户具备写权限；若 .babel_audit_history.json 或 .babel_savings.json 已损坏，可备份后移除。",
		}
	}
	return doctorCheck{
		Name:    "state_files",
		Status:  "pass",
		Summary: "状态文件目录可写且持久化文件健康",
		Detail:  detail,
	}
}

func checkDoctorCaches() doctorCheck {
	compileDesc, compileWarn := inspectCacheFileReadOnly("编译缓存", cacheFilePath())
	valDesc, valWarn := inspectCacheFileReadOnly("校验缓存", validationCacheFilePath())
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
			Hint:    "可执行 babel -clear-cache 安全清理损坏缓存。",
			FixCmd:  "babel -clear-cache",
		}
	}
	return doctorCheck{
		Name:    "caches",
		Status:  "pass",
		Summary: "本机缓存健康",
		Detail:  compileDesc + " | " + valDesc,
	}
}

func probeDoctorProxyAPIAuth(normAddr string) (int, error) {
	if !isLocalProbeAddr(normAddr) {
		return 0, fmt.Errorf("拒绝向非本机地址 %s 发送管理接口鉴权探测", normAddr)
	}
	tok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN"))
	if tok != "" {
		if _, _, verified := checkRunningBabelProxyWithToken(normAddr); !verified {
			return 0, fmt.Errorf("未通过本地 Babel 实例证明校验，拒绝向 %s 发送 BABEL_AUTH_TOKEN", normAddr)
		}
	}
	return probeDoctorProxyAPIAuthWithVerified(normAddr, tok != "")
}

func probeDoctorProxyAPIAuthWithVerified(normAddr string, attachToken bool) (int, error) {
	if !isLocalProbeAddr(normAddr) {
		return 0, fmt.Errorf("拒绝向非本机地址 %s 发送管理接口鉴权探测", normAddr)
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
				Summary: fmt.Sprintf("目标 http://%s 未通过本机实例证明校验，已拒绝发送 BABEL_AUTH_TOKEN", normAddr),
				Detail:  fmt.Sprintf("GET http://%s/healthz 缺少有效的 X-Babel-Instance-Proof", normAddr),
				Hint:    "请确认该端口由当前用户下的 Babel 实例监听（防止伪造 /healthz 窃取 BABEL_AUTH_TOKEN）；若代理以其他系统用户运行，可切换同用户启动后再检。",
			}
		}
		statusCode, probeErr := probeDoctorProxyAPIAuthWithVerified(normAddr, proofVerified)
		if probeErr == nil && statusCode == http.StatusUnauthorized {
			return &doctorCheck{
				Name:    "proxy_auth",
				Status:  "warn",
				Summary: "运行中代理的管理接口 /api/* 返回 401（需要有效的 BABEL_AUTH_TOKEN）",
				Detail:  fmt.Sprintf("GET http://%s/api/config -> HTTP 401", normAddr),
				Hint:    "代理已启用 BABEL_AUTH_TOKEN 保护；请在当前终端导出与服务端一致的 BABEL_AUTH_TOKEN 后重试（不影响 /v1/* 与 /v1beta/* 代理转发）。",
				FixCmd:  "export BABEL_AUTH_TOKEN=<你的管理口令>",
			}
		}
		if nonLoopback && authToken == "" {
			return &doctorCheck{
				Name:    "proxy_auth",
				Status:  "warn",
				Summary: fmt.Sprintf("非环回监听 (%s) 未启用 BABEL_AUTH_TOKEN 管理鉴权", trimmedAddr),
				Hint:    "局域网或 0.0.0.0 监听下建议设置 BABEL_AUTH_TOKEN 保护 /api/* 管理接口（不影响 /v1/* 与 /v1beta/* 代理转发）。",
				FixCmd:  "export BABEL_AUTH_TOKEN=<随机高熵口令>",
			}
		}
		if probeErr == nil && statusCode == http.StatusOK {
			if authToken != "" {
				return &doctorCheck{
					Name:    "proxy_auth",
					Status:  "pass",
					Summary: "管理接口 /api/* 鉴权已通过 (BABEL_AUTH_TOKEN)",
					Detail:  fmt.Sprintf("GET http://%s/api/config -> HTTP 200", normAddr),
				}
			}
			return &doctorCheck{
				Name:    "proxy_auth",
				Status:  "pass",
				Summary: "环回管理接口 /api/* 可达（未启用 BABEL_AUTH_TOKEN）",
			}
		}
		return nil
	}

	if nonLoopback && authToken == "" {
		return &doctorCheck{
			Name:    "proxy_auth",
			Status:  "warn",
			Summary: fmt.Sprintf("非环回监听 (%s) 未配置 BABEL_AUTH_TOKEN", trimmedAddr),
			Hint:    "启动 0.0.0.0 / 局域网代理前建议设置 BABEL_AUTH_TOKEN 保护 /api/* 管理接口（不影响 /v1/* 与 /v1beta/* 代理转发）。",
			FixCmd:  "export BABEL_AUTH_TOKEN=<随机高熵口令>",
		}
	}
	if authToken != "" {
		return &doctorCheck{
			Name:    "proxy_auth",
			Status:  "pass",
			Summary: "已配置 BABEL_AUTH_TOKEN（待代理启动后校验 /api/*）",
		}
	}
	return nil
}

func checkDoctorProxyWithAuth(rawAddr string, explicitServe bool) []doctorCheck {
	trimmed := strings.TrimSpace(rawAddr)
	if trimmed == "" && !explicitServe {
		trimmed = strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR"))
	}
	if trimmed == "" {
		trimmed = "127.0.0.1:8080"
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "http://") {
		trimmed = strings.TrimSuffix(trimmed[len("http://"):], "/")
	}
	normAddr, _, err := localProbeAddress(trimmed)
	if err != nil {
		return []doctorCheck{{
			Name:    "proxy",
			Status:  "fail",
			Summary: fmt.Sprintf("代理探测地址非法: %s", rawAddr),
			Detail:  err.Error(),
			Hint:    "请填写本机环回地址（如 127.0.0.1:8080）、通配地址（0.0.0.0:18080）或局域网私有 IP。",
		}}
	}
	_, _, nonLoopback, _ := serverListenAddress(trimmed)

	var (
		stats         wrapProxyStats
		ok            bool
		proofVerified bool
	)
	if verifiedAddr, instanceToken, verified := checkRunningBabelProxyWithToken(trimmed); verified {
		if s, sOK := fetchWrapProxyStatsVerified(verifiedAddr, instanceToken); sOK {
			stats = s
			ok = true
			proofVerified = true
		}
	} else {
		stats, ok = fetchWrapProxyStats(normAddr)
	}

	if ok {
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
		summary := fmt.Sprintf("本地代理运行中 [%s] http://%s (方案=%s, 请求=%d, 采用=%d, 净节省=%d tok)",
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
			proxyChk.Hint = fmt.Sprintf("编译熔断器处于 %s 状态，代理将暂回退原文转发；可执行 POST /api/logs {\"action\":\"reset_circuit\"} 手动重置。", cbState)
		}
		if !proofVerified {
			proxyChk.Status = "warn"
			if proxyChk.Hint == "" {
				proxyChk.Hint = "响应 /healthz 的进程未通过本机实例 HMAC 证明校验（可能是非当前用户启动的服务或伪造监听器）。"
			}
		}
		out := []doctorCheck{proxyChk}
		if authChk := checkDoctorProxyAuth(trimmed, nonLoopback, true, normAddr, proofVerified); authChk != nil {
			out = append(out, *authChk)
		}
		return out
	}

	var proxyChk doctorCheck
	if explicitServe {
		proxyChk = doctorCheck{
			Name:    "proxy",
			Status:  "fail",
			Summary: fmt.Sprintf("指定的本地代理未响应 http://%s/healthz", normAddr),
			Hint:    "请确认对应端口的服务已启动，或检查端口号是否正确。",
			FixCmd:  fmt.Sprintf("babel -serve %s", normAddr),
		}
	} else {
		proxyChk = doctorCheck{
			Name:    "proxy",
			Status:  "warn",
			Summary: fmt.Sprintf("未检测到运行中默认代理 http://%s（按需启动或使用 babel wrap）", normAddr),
			Hint:    "若需常驻后台透明代理可手动启动，或直接运行 babel wrap -- <cli>。",
			FixCmd:  fmt.Sprintf("babel -serve %s", normAddr),
		}
	}
	out := []doctorCheck{proxyChk}
	if authChk := checkDoctorProxyAuth(trimmed, nonLoopback, false, normAddr, false); authChk != nil {
		out = append(out, *authChk)
	}
	return out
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
			FixCmd: "babel daemon stop && babel serve",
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
