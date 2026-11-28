package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// Release builds set these with -ldflags. Source builds remain identifiable.
var version = "dev"
var commit = "unknown"

type cliSaveConfigOpts struct {
	profileName     string
	baseURL         string
	apiKey          string
	model           string
	tokenEncoding   string
	validationMode  string
	readerOverride  *string
	auditOverride   *string
	disableThinking *bool
	reasoningEffort *string
	upstreamURL     *string
	quiet           bool
	jsonOut         bool
}

func main() {
	stat, err := os.Stdin.Stat()
	stdinIsTTY := err != nil || (stat.Mode()&os.ModeCharDevice) != 0
	if code := runCLI(os.Args[1:], os.Stdin, stdinIsTTY, os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

func runCLI(args []string, stdin io.Reader, stdinIsTTY bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel", flag.ContinueOnError)
	fs.SetOutput(stderr)

	showVersion := fs.Bool("version", false, "显示版本、提交和构建平台后退出")
	serveAddr := fs.String("serve", "", "指定 Web/API/代理服务地址 (留空则自动探测可用端口)")
	appMode := fs.Bool("app", false, "以桌面应用模式启动并自动打开浏览器")
	profileName := fs.String("profile", "", "指定使用的已保存配置方案名称")
	mode := fs.String("m", defaultDialectName, "已弃用，仅兼容旧内置名称；当前固定使用混合表达，无需指定")
	domains := fs.String("domains", "", "组合领域名称，以逗号分隔 (如 application-security,api-contract)")
	listDialects := fs.Bool("list-dialects", false, "已弃用，显示唯一固定表达策略并退出")
	listDomains := fs.Bool("list-domains", false, "列出所有已加载的领域表达库并退出")
	verify := fs.Bool("v", false, "开启原文与候选的语义对照审计")
	strictGate := fs.Bool("gate", false, "严格检查：无法通过本次审计时返回错误")
	noCache := fs.Bool("no-cache", false, "跳过缓存读写，强制重新编译")
	quiet := fs.Bool("q", false, "静默模式，仅输出纯文本")
	file := fs.String("f", "", "从文件读取输入")
	apiKey := fs.String("api-key", "", "指定 API Key")
	baseURL := fs.String("base-url", "", "指定编译/校验请求 URL（以 /v1 或主机根结尾时自动补全 /chat/completions，其它完整路径按原样发送）")
	model := fs.String("model", "", "指定编译器模型名称")
	strategy := fs.String("strategy", "", "编译策略：auto 自动快路径 | local 仅本地无损(<1ms，零 LLM) | deep 强制模型编译（留空保持默认）")
	parallelChunks := fs.Bool("parallel-chunks", false, "开启多段落并行分块编译（降低长文耗时）")
	disableThinking := fs.Bool("disable-thinking", false, "关闭模型思考/推理模式以压低延迟（如 deepseek-flash 发送 thinking.type=disabled）")
	reasoningEffort := fs.String("reasoning-effort", "", "低推理档位：none | minimal | low（留空继承方案）")
	tokenEncoding := fs.String("token-encoding", "", "消费文本计数编码：estimate | cl100k_base | o200k_base（留空继承方案）")
	validationMode := fs.String("validation-mode", "", "验证模式：compare 原文对照 | blind 独立阅读后对照（配合 -v/-gate）")
	readerName := fs.String("reader-profile", "", "blind 阅读器的已保存方案（显式空值使用编译方案）")
	auditProfileName := fs.String("audit-profile", "", "语义校验方案名称（显式空值沿用编译方案）")
	upstreamURL := fs.String("upstream-url", "", "透明代理默认上游地址（配合 -save-config 保存）")
	jsonOut := fs.Bool("json", false, "以 JSON 格式输出编译、探测、验证或列表结果，便于脚本/CI 消费")
	probe := fs.Bool("probe", false, "探测当前或指定配置方案的模型连通性与首响延迟后退出")
	validateCandidate := fs.String("validate-candidate", "", "待验证候选文本文件路径（与位置参数/-f/stdin 中的原文执行独立语义门禁验证，不重新生成）")
	saveCfg := fs.Bool("save-config", false, "保存当前参数为配置方案")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *showVersion {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"version":    version,
				"commit":     commit,
				"goos":       runtime.GOOS,
				"goarch":     runtime.GOARCH,
				"go_version": runtime.Version(),
			})
			return 0
		}
		fmt.Fprintf(stdout, "Babel %s (%s, %s/%s, %s)\n", version, commit, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return 0
	}

	initDiskCache()
	_, domainLoadErr := reloadDomains()

	var (
		readerOverride          *string
		auditOverride           *string
		disableThinkingOverride *bool
		reasoningEffortOverride *string
		upstreamURLOverride     *string
	)
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "reader-profile":
			readerOverride = readerName
		case "audit-profile":
			auditOverride = auditProfileName
		case "disable-thinking":
			disableThinkingOverride = disableThinking
		case "reasoning-effort":
			reasoningEffortOverride = reasoningEffort
		case "upstream-url":
			upstreamURLOverride = upstreamURL
		}
	})

	if domainLoadErr != nil && !*quiet && !*jsonOut {
		fmt.Fprintf(stderr, "[领域加载] %v\n", domainLoadErr)
	}

	if *listDomains {
		domainsList := listSortedDomains()
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"domains": domainsList})
			return 0
		}
		for _, d := range domainsList {
			fmt.Fprintf(stdout, "%-22s | %-20s | %d 词条 | [%s] %s\n", d.Name, d.Label, len(d.Entries), d.Source, d.FilePath)
		}
		return 0
	}

	if *listDialects {
		dialectsList := listSortedDialects()
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"dialects": dialectsList})
			return 0
		}
		for _, d := range dialectsList {
			fmt.Fprintf(stdout, "%-14s | %-28s | [%s] %s\n", d.Name, d.Label, d.Source, d.FilePath)
		}
		return 0
	}

	if *saveCfg {
		if code := saveCLIConfig(cliSaveConfigOpts{
			profileName:     *profileName,
			baseURL:         *baseURL,
			apiKey:          *apiKey,
			model:           *model,
			tokenEncoding:   *tokenEncoding,
			validationMode:  *validationMode,
			readerOverride:  readerOverride,
			auditOverride:   auditOverride,
			disableThinking: disableThinkingOverride,
			reasoningEffort: reasoningEffortOverride,
			upstreamURL:     upstreamURLOverride,
			quiet:           *quiet,
			jsonOut:         *jsonOut,
		}, stdout, stderr); code != 0 {
			return code
		}
		if *serveAddr == "" && !*appMode && !*probe && *validateCandidate == "" && *file == "" && fs.NArg() == 0 {
			return 0
		}
	}

	if *probe {
		return runCLIProbe(CompileReq{
			Profile:         *profileName,
			APIKey:          *apiKey,
			BaseURL:         *baseURL,
			Model:           *model,
			DisableThinking: disableThinkingOverride,
			ReasoningEffort: reasoningEffortOverride,
		}, *quiet, *jsonOut, stdout, stderr)
	}

	if *serveAddr != "" {
		startServer(*serveAddr, false)
		return 0
	}
	if *appMode {
		startServer("", true)
		return 0
	}

	input, hasInput, err := readCLIInput(fs.Args(), *file, stdin, stdinIsTTY)
	if err != nil {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"error": err.Error()})
			return 1
		}
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 1
	}

	if strings.TrimSpace(*validateCandidate) != "" {
		if !hasInput {
			return writeCLIError(stderr, stdout, *jsonOut, "请通过位置参数、-f 文件或标准输入提供待验证原文")
		}
		return runCLIValidateCandidate(input, *validateCandidate, CompileReq{
			Text:            input,
			Profile:         *profileName,
			APIKey:          *apiKey,
			BaseURL:         *baseURL,
			Model:           *model,
			TokenEncoding:   *tokenEncoding,
			ValidationMode:  *validationMode,
			ReaderProfile:   readerOverride,
			AuditProfile:    auditOverride,
			DisableThinking: disableThinkingOverride,
			ReasoningEffort: reasoningEffortOverride,
		}, *jsonOut, stdout, stderr)
	}

	if !hasInput {
		if *jsonOut || strings.TrimSpace(*strategy) != "" || *verify || *strictGate || *parallelChunks {
			return writeCLIError(stderr, stdout, *jsonOut, "请通过位置参数、-f 文件或标准输入提供编译文本")
		}
		startServer("", true)
		return 0
	}

	var domainNames []string
	if strings.TrimSpace(*domains) != "" {
		domainNames = strings.Split(*domains, ",")
	}
	res, err := doCompile(CompileReq{
		Text:            input,
		Mode:            *mode,
		Domains:         domainNames,
		Verify:          *verify,
		StrictGate:      *strictGate,
		NoCache:         *noCache,
		Profile:         *profileName,
		APIKey:          *apiKey,
		BaseURL:         *baseURL,
		Model:           *model,
		Strategy:        *strategy,
		ParallelChunks:  *parallelChunks,
		TokenEncoding:   *tokenEncoding,
		ValidationMode:  *validationMode,
		ReaderProfile:   readerOverride,
		AuditProfile:    auditOverride,
		DisableThinking: disableThinkingOverride,
		ReasoningEffort: reasoningEffortOverride,
	})
	if err != nil {
		if *jsonOut {
			payload := map[string]any{"error": err.Error()}
			if res.Compiled != "" {
				payload["compiled"] = res.Compiled
				payload["dialect"] = res.Dialect
				payload["strategy"] = res.Strategy
				payload["elapsed_ms"] = res.ElapsedMs
				payload["validation"] = res.Validation
				payload["stats"] = res.Stats
			}
			_ = writeCLIJSON(stdout, payload)
			return 1
		}
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 1
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, res)
		return 0
	}

	fmt.Fprintln(stdout, res.Compiled)
	if !*quiet {
		cacheTag := "MISS"
		if res.CacheHit {
			cacheTag = "HIT"
		}
		meta := fmt.Sprintf("%s | %dms", res.Dialect, res.ElapsedMs)
		if res.Strategy != "" {
			meta = fmt.Sprintf("%s | %s | %dms", res.Dialect, res.Strategy, res.ElapsedMs)
		}
		fmt.Fprintf(stderr, "\n--- 计量 [%s]: %s [Cache: %s] ---\n", meta, res.Stats.CompressionRatio, cacheTag)
		if res.Audit != "" {
			fmt.Fprintf(stderr, "--- 门禁: %s ---\n", res.Audit)
		}
	}
	return 0
}

func writeCLIJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeCLIError(stderr, stdout io.Writer, jsonOut bool, msg string) int {
	if jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{"error": msg})
		return 1
	}
	fmt.Fprintf(stderr, "[Error] %s\n", msg)
	return 1
}

func readCLIInput(args []string, filePath string, stdin io.Reader, stdinIsTTY bool) (string, bool, error) {
	if len(args) > 0 {
		return strings.Join(args, " "), true, nil
	}
	if filePath != "" {
		b, err := os.ReadFile(filePath)
		if err != nil {
			return "", true, fmt.Errorf("读取文件失败: %w", err)
		}
		return string(b), true, nil
	}
	if !stdinIsTTY && stdin != nil {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return "", true, fmt.Errorf("读取标准输入失败: %w", err)
		}
		return string(b), true, nil
	}
	return "", false, nil
}

func saveCLIConfig(opts cliSaveConfigOpts, stdout, stderr io.Writer) int {
	cfg := loadConfig()
	name := strings.TrimSpace(opts.profileName)
	if name == "" {
		name = cfg.ActiveProfile
	}
	if name == "" {
		name = "default"
	}
	p := cfg.Profiles[name]
	p.Name = name
	updated, err := applyCompilerCredentials(p, opts.baseURL, opts.apiKey)
	if err != nil {
		fmt.Fprintf(stderr, "[Error] 保存失败: %v\n", err)
		return 1
	}
	p = updated
	if opts.model != "" {
		p.Model = opts.model
	}
	if opts.upstreamURL != nil {
		p.UpstreamURL = strings.TrimSpace(*opts.upstreamURL)
	}
	if opts.tokenEncoding != "" {
		p.TokenEncoding = normalizeTokenEncoding(opts.tokenEncoding)
	}
	if opts.validationMode != "" {
		p.ValidationMode = normalizeValidationMode(opts.validationMode)
	}
	if opts.readerOverride != nil {
		p.ReaderProfile = strings.TrimSpace(*opts.readerOverride)
	}
	if opts.auditOverride != nil {
		p.AuditProfile = strings.TrimSpace(*opts.auditOverride)
	}
	if opts.disableThinking != nil {
		p.DisableThinking = *opts.disableThinking
	}
	if opts.reasoningEffort != nil {
		if err := validateReasoningEffort(*opts.reasoningEffort); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		p.ReasoningEffort = normalizeReasoningEffort(*opts.reasoningEffort)
	}
	if err := validateTokenEncoding(p.TokenEncoding); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := validateValidationMode(p.ValidationMode); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if p.ReaderProfile != "" {
		if _, exists := cfg.Profiles[p.ReaderProfile]; !exists {
			fmt.Fprintf(stderr, "阅读器配置方案不存在: %s\n", p.ReaderProfile)
			return 1
		}
	}
	if p.AuditProfile != "" {
		if _, exists := cfg.Profiles[p.AuditProfile]; !exists {
			fmt.Fprintf(stderr, "校验配置方案不存在: %s\n", p.AuditProfile)
			return 1
		}
	}
	cfg.Profiles[name] = p
	cfg.ActiveProfile = name
	if err := writeConfigFile(cfg); err != nil {
		fmt.Fprintf(stderr, "[Error] 保存失败: %v\n", err)
		return 1
	}
	if !opts.quiet && !opts.jsonOut {
		fmt.Fprintf(stderr, "[+] 配置方案 [%s] 已保存至 %s\n", name, configPath())
	}
	return 0
}

func runCLIProbe(req CompileReq, quiet, jsonOut bool, stdout, stderr io.Writer) int {
	cfg := loadConfig()
	p, err := resolveCompileProfile(cfg, req)
	if err != nil {
		if jsonOut {
			_ = writeCLIJSON(stdout, ProbeResult{OK: false, Detail: err.Error()})
			return 1
		}
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 1
	}
	probeRes := probeProfileContext(context.Background(), p)
	if jsonOut {
		_ = writeCLIJSON(stdout, probeRes)
		if probeRes.OK {
			return 0
		}
		return 1
	}
	if probeRes.OK {
		fmt.Fprintf(stdout, "[OK] %s (%dms | %s | %s)\n", probeRes.Detail, probeRes.LatencyMS, firstNonEmpty(probeRes.ProviderModel, probeRes.Model), probeRes.TargetURL)
		if probeRes.LatencyMS > 2000 && !p.DisableThinking && !quiet {
			fmt.Fprintln(stderr, "提示: 首响超过 2000ms，可尝试开启 -disable-thinking 以压低思考延迟")
		}
		return 0
	}
	fmt.Fprintf(stderr, "[FAIL] %s (%dms | %s)\n", probeRes.Detail, probeRes.LatencyMS, probeRes.TargetURL)
	if probeRes.Hint != "" {
		fmt.Fprintf(stderr, "提示: %s\n", probeRes.Hint)
	}
	return 1
}

func runCLIValidateCandidate(orig, candidatePath string, req CompileReq, jsonOut bool, stdout, stderr io.Writer) int {
	if strings.TrimSpace(orig) == "" || !utf8.ValidString(orig) {
		return writeCLIError(stderr, stdout, jsonOut, "原文必须是非空 UTF-8 文本")
	}
	candBytes, err := os.ReadFile(candidatePath)
	if err != nil {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("读取候选文件失败: %v", err))
	}
	candidate := string(candBytes)
	if strings.TrimSpace(candidate) == "" || !utf8.ValidString(candidate) {
		return writeCLIError(stderr, stdout, jsonOut, "候选文本必须是非空 UTF-8 文本")
	}
	cfg := loadConfig()
	p, err := resolveCompileProfile(cfg, req)
	if err != nil {
		return writeCLIError(stderr, stdout, jsonOut, err.Error())
	}
	auditor, err := resolveAuditProfile(cfg, p, "")
	if err != nil {
		return writeCLIError(stderr, stdout, jsonOut, err.Error())
	}
	startedAt := time.Now()
	var result ValidationResult
	if p.ValidationMode == "blind" {
		reader, err := resolveReaderProfile(cfg, p)
		if err != nil {
			return writeCLIError(stderr, stdout, jsonOut, err.Error())
		}
		result = runBlindValidationContext(context.Background(), reader, auditor, orig, candidate, req.RequiredKeywords)
	} else {
		result = runValidationContext(context.Background(), auditor, orig, candidate, req.RequiredKeywords)
	}
	elapsedMs := time.Since(startedAt).Milliseconds()
	var statsCarrier CompileResp
	statsCarrier.Compiled = candidate
	_ = fillCompileStats(&statsCarrier, orig, p.TokenEncoding)

	if jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"validation": result,
			"elapsed_ms": elapsedMs,
			"stats":      statsCarrier.Stats,
		})
		if result.Status == "passed" {
			return 0
		}
		return 1
	}

	statusTag := "[FAIL]"
	outW := stderr
	if result.Status == "passed" {
		statusTag = "[PASS]"
		outW = stdout
	} else if result.Status == "error" {
		statusTag = "[ERROR]"
	}
	fmt.Fprintf(outW, "%s method=%s elapsed=%dms", statusTag, result.Method, elapsedMs)
	if statsCarrier.Stats.CompressionRatio != "" {
		fmt.Fprintf(outW, " | %s", statsCarrier.Stats.CompressionRatio)
	}
	fmt.Fprintln(outW)
	for _, issue := range result.Issues {
		fmt.Fprintf(outW, "  - %s\n", issue)
	}
	if result.Status == "passed" {
		return 0
	}
	return 1
}
