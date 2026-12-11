package main

import (
	"bytes"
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
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Release builds set these with -ldflags. Source builds remain identifiable.
var version = "dev"
var commit = "unknown"

type cliSaveConfigOpts struct {
	profileName       string
	baseURL           string
	apiKey            string
	model             string
	tokenEncoding     string
	validationMode    string
	readerOverride    *string
	auditOverride     *string
	fallbackOverride  *string
	disableThinking   *bool
	reasoningEffort   *string
	upstreamURL       *string
	upstreamOpenAI    *string
	upstreamAnthropic      *string
	upstreamGemini         *string
	compilerInputPriceUSD  *float64
	compilerOutputPriceUSD *float64
	consumerInputPriceUSD  *float64
	cacheReadDiscount      *float64
	quiet                  bool
	jsonOut           bool
}

func main() {
	stat, err := os.Stdin.Stat()
	stdinIsTTY := err != nil || (stat.Mode()&os.ModeCharDevice) != 0
	if code := runCLI(os.Args[1:], os.Stdin, stdinIsTTY, os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

func runCLI(args []string, stdin io.Reader, stdinIsTTY bool, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "wrap" {
		return runCLIWrap(args[1:], stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "mcp" {
		return runCLIMCP(args[1:], stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "service" {
		return runCLIService(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "doctor" {
		return runCLIDoctor(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "analyze" {
		return runCLIAnalyze(args[1:], stdin, stdinIsTTY, stdout, stderr)
	}
	fs := flag.NewFlagSet("babel", flag.ContinueOnError)
	fs.SetOutput(stderr)

	showVersion := fs.Bool("version", false, "显示版本、提交和构建平台后退出")
	serveAddr := fs.String("serve", "", "指定 Web/API/代理服务地址（默认 127.0.0.1:8080；填 0.0.0.0:18080 或 :18080 可开启局域网访问；也可通过 BABEL_SERVE_ADDR 设置）")
	lanMode := fs.Bool("lan", false, "快捷开启局域网监听（等同于 -serve 0.0.0.0:<可用端口>，方便无桌面 Linux 或局域网设备打开控制台）")
	appMode := fs.Bool("app", false, "以桌面应用模式启动并自动打开浏览器")
	profileName := fs.String("profile", "", "指定使用的已保存配置方案名称")
	mode := fs.String("m", defaultDialectName, "已弃用，仅兼容旧内置名称；当前固定使用混合表达，无需指定")
	domains := fs.String("domains", "", "组合领域名称，以逗号分隔 (如 application-security,api-contract)")
	listDialects := fs.Bool("list-dialects", false, "已弃用，显示唯一固定表达策略并退出")
	listDomains := fs.Bool("list-domains", false, "列出所有已加载的领域表达库并退出")
	listProfiles := fs.Bool("list-profiles", false, "列出所有已保存模型配置方案（密钥脱敏）并退出")
	clearCache := fs.Bool("clear-cache", false, "清空磁盘编译缓存、内存校验缓存与负缓存")
	proxyStatus := fs.Bool("proxy-status", false, "查询运行中的代理 /healthz 状态与吞吐统计（配合 -serve 指定地址，默认 127.0.0.1:8080）")
	verify := fs.Bool("v", false, "开启原文与候选的语义对照审计")
	strictGate := fs.Bool("gate", false, "严格检查：无法通过本次审计时返回错误")
	noCache := fs.Bool("no-cache", false, "跳过缓存读写，强制重新编译")
	quiet := fs.Bool("q", false, "静默模式，仅输出纯文本")
	file := fs.String("f", "", "从文件读取输入")
	outputPath := fs.String("o", "", "将编译结果或 -json 载荷以无 BOM UTF-8 原子写入指定文件（失败时不写盘）")
	globPattern := fs.String("glob", "", "批量匹配输入文件（支持 ** 递归），需配合 -out-dir 输出到目标目录")
	outDir := fs.String("out-dir", "", "配合 -glob 使用的批量输出目录（按相对路径写盘）")
	showDiff := fs.Bool("diff", false, "在 stderr 输出紧凑行级对照 diff（保持 stdout 纯净供管道复用）")
	completionShell := fs.String("completion", "", "输出指定 Shell 的命令自动补全脚本并退出：bash | zsh | fish | powershell")
	apiKey := fs.String("api-key", "", "指定 API Key")
	baseURL := fs.String("base-url", "", "指定编译/校验请求 URL（以 /v1 或主机根结尾时自动补全 /chat/completions，其它完整路径按原样发送）")
	model := fs.String("model", "", "指定编译器模型名称")
	strategy := fs.String("strategy", "auto", "编译策略：auto 自动快路径 | local / local_fast 仅本地无损(<1ms，零 LLM) | deep 强制模型编译")
	parallelChunks := fs.Bool("parallel-chunks", false, "开启多段落并行分块编译（降低长文耗时）")
	disableThinking := fs.Bool("disable-thinking", false, "关闭模型思考/推理模式以压低延迟（如 deepseek-flash 发送 thinking.type=disabled）")
	reasoningEffort := fs.String("reasoning-effort", "", "低推理档位：none | minimal | low（留空继承方案）")
	tokenEncoding := fs.String("token-encoding", "", "消费文本计数编码：estimate | cl100k_base | o200k_base（留空继承方案）")
	validationMode := fs.String("validation-mode", "", "验证模式：compare 原文对照 | blind 独立阅读后对照（配合 -v/-gate）")
	readerName := fs.String("reader-profile", "", "blind 阅读器的已保存方案（显式空值使用编译方案）")
	auditProfileName := fs.String("audit-profile", "", "语义校验方案名称（显式空值沿用编译方案）")
	fallbackProfileName := fs.String("fallback-profile", "", "高并发溢出/熔断时的备用编译方案名称（显式空值禁用）")
	upstreamURL := fs.String("upstream-url", "", "透明代理默认上游基址（配合 -save-config 持久化，或配合 -serve 作为会话覆盖）")
	upstreamOpenAI := fs.String("upstream-openai", "", "OpenAI (/v1/chat/completions, /v1/responses) 专属上游基址")
	upstreamAnthropic := fs.String("upstream-anthropic", "", "Anthropic (/v1/messages) 专属上游基址")
	upstreamGemini := fs.String("upstream-gemini", "", "Gemini (/v1beta/models/*) 专属上游基址")
	dryRunFlag := fs.Bool("dry-run", false, "开启代理 Dry-Run 观察模式（配合 -serve/-app：仅测算可省 Token，原样转发原文）")
	compileBudgetFlag := fs.String("compile-budget", "", "代理单请求编译预算，如 5s / 10s / off（配合 -serve/-app 会话覆盖）")
	asyncWarmupFlag := fs.Bool("async-warmup", true, "开启代理后台异步预热（配合 -serve/-app，可用 -async-warmup=false 关闭）")
	localFastFlag := fs.Bool("local-fast", true, "开启代理本地无损快路径（配合 -serve/-app，可用 -local-fast=false 关闭）")
	skipCacheControlFlag := fs.Bool("skip-cache-control", false, "跳过含 cache_control / prompt_cache_key / cachedContent 的上游缓存前缀（-serve 服务端默认开启，可用 -skip-cache-control=false 关闭）")
	compressDevFlag := fs.Bool("compress-developer", false, "允许代理压缩 developer 角色消息（配合 -serve/-app）")
	compressToolsFlag := fs.Bool("compress-tool-results", true, "开启代理历史 tool_result <1ms 本地无损瘦身（配合 -serve/-app，可用 -compress-tool-results=false 关闭）")
	proxyDomainsFlag := fs.String("proxy-domains", "", "代理默认领域（未带 X-Babel-Domains 请求头时生效，如 auto、coding-agent 或 off）")
	toolResultKeepFlag := fs.Int("tool-result-keep", 2, "代理历史工具输出保留最近未压缩轮次（0..20，配合 -serve/-app）")
	compInPriceFlag := fs.Float64("compiler-input-price", 0, "编译模型输入单价（USD / 1M tok，配合 -save-config 计算加权 ROI）")
	compOutPriceFlag := fs.Float64("compiler-output-price", 0, "编译模型输出单价（USD / 1M tok，配合 -save-config）")
	consInPriceFlag := fs.Float64("consumer-input-price", 0, "下游消费模型输入单价（USD / 1M tok，配合 -save-config）")
	cacheDiscountFlag := fs.Float64("cache-read-discount", 0, "上游 Prompt Cache 命中折扣系数 [0..1]（配合 -save-config，如 0.9）")
	jsonOut := fs.Bool("json", false, "以 JSON 格式输出编译、探测、验证、状态或列表结果，便于脚本/CI 消费")
	probe := fs.Bool("probe", false, "探测当前或指定配置方案的模型连通性与首响延迟后退出")
	validateCandidate := fs.String("validate-candidate", "", "待验证候选文本文件路径（与位置参数/-f/stdin 中的原文执行独立语义门禁验证，不重新生成）")
	saveCfg := fs.Bool("save-config", false, "保存当前参数为配置方案")

	fs.Usage = func() {
		fmt.Fprintf(stderr, "用法: babel [参数] [文本]  |  babel wrap [代理参数] -- <命令> [参数...]  |  babel mcp [-profile 方案]  |  babel service <print|install|uninstall>  |  babel doctor [-probe]  |  babel analyze [-f 文件]\n\n常用工作流:\n")
		fmt.Fprintf(stderr, "  babel wrap -- claude                               自动拉起/复用透明代理并启动 Claude Code/Codex/Gemini CLI\n")
		fmt.Fprintf(stderr, "  babel mcp [-profile P] [-strategy auto|local|local_fast|deep] 以 stdio JSON-RPC 2.0 MCP Server 模式暴露编译/验证/分析/状态工具\n")
		fmt.Fprintf(stderr, "  babel service print|install|uninstall              生成或安装本机环回用户级后台服务单元\n")
		fmt.Fprintf(stderr, "  babel doctor [-serve addr] [-probe] [-json]        只读体检配置、env:KEY 凭据、思考开关、缓存与代理状态\n")
		fmt.Fprintf(stderr, "  babel analyze [-f 文件|-glob 模式] [-json]          零 LLM/零密钥诊断 Token 构成、本地压缩潜力与推荐领域\n")
		fmt.Fprintf(stderr, "  babel -f prompt.md -gate -o prompt.babel.txt      默认 auto 策略编译并严格校验，原子写盘\n")
		fmt.Fprintf(stderr, "  babel -glob 'prompts/**/*.md' -out-dir dist -gate  递归批量编译目录并在任一失败时退出非零\n")
		fmt.Fprintf(stderr, "  babel -serve 127.0.0.1:8080 -profile myprof -dry-run  启动透明代理（会话覆盖配置，观察模式）\n")
		fmt.Fprintf(stderr, "  babel -proxy-status -serve 127.0.0.1:8080          查看代理实时健康状态、SLA 与 ROI 账本\n")
		fmt.Fprintf(stderr, "  babel -list-profiles [-json]                       列出所有已保存模型方案（支持 env:VAR 密钥引用）\n")
		fmt.Fprintf(stderr, "  babel -clear-cache                                 清空运行期磁盘与内存缓存\n\n全部参数:\n")
		fs.PrintDefaults()
	}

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

	if strings.TrimSpace(*completionShell) != "" {
		script, err := renderCLICompletion(*completionShell)
		if err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
		fmt.Fprint(stdout, script)
		return 0
	}

	initDiskCache()
	_, domainLoadErr := reloadDomains()

	var (
		serveProvided             bool
		strategyProvided          bool
		readerOverride            *string
		auditOverride             *string
		fallbackOverride          *string
		disableThinkingOverride   *bool
		reasoningEffortOverride   *string
		upstreamURLOverride       *string
		upstreamOpenAIOverride    *string
		upstreamAnthropicOverride *string
		upstreamGeminiOverride    *string
		dryRunOverride            *bool
		compileBudgetOverride     *string
		asyncWarmupOverride       *bool
		localFastOverride         *bool
		skipCacheControlOverride    *bool
		compressDeveloperOverride   *bool
		compressToolResultsOverride *bool
		proxyDomainsOverride        *string
		toolResultKeepOverride      *int
		compInPriceOverride         *float64
		compOutPriceOverride        *float64
		consInPriceOverride         *float64
		cacheDiscountOverride       *float64
	)
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "serve":
			serveProvided = true
		case "strategy":
			strategyProvided = true
		case "reader-profile":
			readerOverride = readerName
		case "audit-profile":
			auditOverride = auditProfileName
		case "fallback-profile":
			fallbackOverride = fallbackProfileName
		case "disable-thinking":
			disableThinkingOverride = disableThinking
		case "reasoning-effort":
			reasoningEffortOverride = reasoningEffort
		case "upstream-url":
			upstreamURLOverride = upstreamURL
		case "upstream-openai":
			upstreamOpenAIOverride = upstreamOpenAI
		case "upstream-anthropic":
			upstreamAnthropicOverride = upstreamAnthropic
		case "upstream-gemini":
			upstreamGeminiOverride = upstreamGemini
		case "dry-run":
			dryRunOverride = dryRunFlag
		case "compile-budget":
			compileBudgetOverride = compileBudgetFlag
		case "async-warmup":
			asyncWarmupOverride = asyncWarmupFlag
		case "local-fast":
			localFastOverride = localFastFlag
		case "skip-cache-control":
			skipCacheControlOverride = skipCacheControlFlag
		case "compress-developer":
			compressDeveloperOverride = compressDevFlag
		case "compress-tool-results":
			compressToolResultsOverride = compressToolsFlag
		case "proxy-domains":
			proxyDomainsOverride = proxyDomainsFlag
		case "tool-result-keep":
			toolResultKeepOverride = toolResultKeepFlag
		case "compiler-input-price":
			compInPriceOverride = compInPriceFlag
		case "compiler-output-price":
			compOutPriceOverride = compOutPriceFlag
		case "consumer-input-price":
			consInPriceOverride = consInPriceFlag
		case "cache-read-discount":
			cacheDiscountOverride = cacheDiscountFlag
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

	if *listProfiles {
		return runCLIListProfiles(*jsonOut, stdout)
	}

	if *proxyStatus {
		return runCLIProxyStatus(*serveAddr, *jsonOut, stdout, stderr)
	}

	if *saveCfg {
		if code := saveCLIConfig(cliSaveConfigOpts{
			profileName:       *profileName,
			baseURL:           *baseURL,
			apiKey:            *apiKey,
			model:             *model,
			tokenEncoding:     *tokenEncoding,
			validationMode:    *validationMode,
			readerOverride:    readerOverride,
			auditOverride:     auditOverride,
			fallbackOverride:  fallbackOverride,
			disableThinking:   disableThinkingOverride,
			reasoningEffort:   reasoningEffortOverride,
			upstreamURL:       upstreamURLOverride,
			upstreamOpenAI:         upstreamOpenAIOverride,
			upstreamAnthropic:      upstreamAnthropicOverride,
			upstreamGemini:         upstreamGeminiOverride,
			compilerInputPriceUSD:  compInPriceOverride,
			compilerOutputPriceUSD: compOutPriceOverride,
			consumerInputPriceUSD:  consInPriceOverride,
			cacheReadDiscount:      cacheDiscountOverride,
			quiet:                  *quiet,
			jsonOut:           *jsonOut,
		}, stdout, stderr); code != 0 {
			return code
		}
		if !serveProvided && !*appMode && !*probe && !*clearCache && *validateCandidate == "" && *file == "" && fs.NArg() == 0 {
			return 0
		}
	}

	if *clearCache {
		cleared := clearAllRuntimeCaches()
		if !serveProvided && !*appMode && !*probe && *validateCandidate == "" && *file == "" && fs.NArg() == 0 {
			if *jsonOut {
				_ = writeCLIJSON(stdout, map[string]any{
					"status":          "ok",
					"cleared_entries": cleared,
					"cache_count":     0,
					"cache_bytes":     0,
					"cache_path":      cacheFilePath(),
				})
				return 0
			}
			if !*quiet {
				fmt.Fprintf(stdout, "[+] 已清空 %d 条运行缓存（%s）\n", cleared, cacheFilePath())
			}
			return 0
		}
		if !*quiet && !*jsonOut {
			fmt.Fprintf(stderr, "[+] 已清空 %d 条运行缓存（%s）\n", cleared, cacheFilePath())
		}
	}

	if *probe {
		return runCLIProbe(CompileReq{
			Profile:             *profileName,
			APIKey:              *apiKey,
			BaseURL:             *baseURL,
			Model:               *model,
			DisableThinking:     disableThinkingOverride,
			ReasoningEffort:     reasoningEffortOverride,
			allowEnvKeyOverride: true,
		}, *quiet, *jsonOut, stdout, stderr)
	}

	buildServerOpts := func(autoOpen bool) serverStartOpts {
		preferred := resolveCLIServePreferredAddr(*serveAddr, serveProvided, *lanMode)
		return serverStartOpts{
			PreferredAddr:        preferred,
			LANMode:              *lanMode,
			AutoOpen:             autoOpen,
			Quiet:                *quiet,
			DefaultProfile:       strings.TrimSpace(*profileName),
			UpstreamURL:          upstreamURLOverride,
			UpstreamOpenAI:       upstreamOpenAIOverride,
			UpstreamAnthropic:    upstreamAnthropicOverride,
			UpstreamGemini:       upstreamGeminiOverride,
			DisableThinking:      disableThinkingOverride,
			ReasoningEffort:      reasoningEffortOverride,
			DryRun:               dryRunOverride,
			CompileBudget:        compileBudgetOverride,
			AsyncWarmup:          asyncWarmupOverride,
			LocalFastPath:        localFastOverride,
			SkipCacheControl:     skipCacheControlOverride,
			CompressDeveloper:    compressDeveloperOverride,
			CompressToolResults:  compressToolResultsOverride,
			DefaultDomains:       proxyDomainsOverride,
			ToolResultKeepRecent: toolResultKeepOverride,
		}
	}

	if serveProvided || *appMode || *lanMode {
		if err := startServerWithOptions(buildServerOpts(*appMode)); err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
		return 0
	}

	if strings.TrimSpace(*globPattern) != "" {
		var domainNames []string
		if strings.TrimSpace(*domains) != "" {
			domainNames = strings.Split(*domains, ",")
		}
		baseReq := CompileReq{
			Mode:                *mode,
			Domains:             domainNames,
			Verify:              *verify,
			StrictGate:          *strictGate,
			NoCache:             *noCache,
			Profile:             *profileName,
			APIKey:              *apiKey,
			BaseURL:             *baseURL,
			Model:               *model,
			Strategy:            *strategy,
			ParallelChunks:      *parallelChunks,
			TokenEncoding:       *tokenEncoding,
			ValidationMode:      *validationMode,
			ReaderProfile:       readerOverride,
			AuditProfile:        auditOverride,
			DisableThinking:     disableThinkingOverride,
			ReasoningEffort:     reasoningEffortOverride,
			allowEnvKeyOverride: true,
		}
		return runCLIGlobBatch(*globPattern, *outDir, baseReq, *quiet, *jsonOut, stdout, stderr)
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
			Text:                input,
			Profile:             *profileName,
			APIKey:              *apiKey,
			BaseURL:             *baseURL,
			Model:               *model,
			TokenEncoding:       *tokenEncoding,
			ValidationMode:      *validationMode,
			ReaderProfile:       readerOverride,
			AuditProfile:        auditOverride,
			DisableThinking:     disableThinkingOverride,
			ReasoningEffort:     reasoningEffortOverride,
			allowEnvKeyOverride: true,
		}, *jsonOut, stdout, stderr)
	}

	if !hasInput {
		if *jsonOut || strategyProvided || *verify || *strictGate || *parallelChunks || strings.TrimSpace(*outputPath) != "" {
			return writeCLIError(stderr, stdout, *jsonOut, "请通过位置参数、-f 文件或标准输入提供编译文本")
		}
		if err := startServerWithOptions(buildServerOpts(true)); err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
		return 0
	}

	var domainNames []string
	if strings.TrimSpace(*domains) != "" {
		domainNames = strings.Split(*domains, ",")
	}
	compileReq := CompileReq{
		Text:                input,
		Mode:                *mode,
		Domains:             domainNames,
		Verify:              *verify,
		StrictGate:          *strictGate,
		NoCache:             *noCache,
		Profile:             *profileName,
		APIKey:              *apiKey,
		BaseURL:             *baseURL,
		Model:               *model,
		Strategy:            *strategy,
		ParallelChunks:      *parallelChunks,
		TokenEncoding:       *tokenEncoding,
		ValidationMode:      *validationMode,
		ReaderProfile:       readerOverride,
		AuditProfile:        auditOverride,
		DisableThinking:     disableThinkingOverride,
		ReasoningEffort:     reasoningEffortOverride,
		allowEnvKeyOverride: true,
	}
	res, err := compileCLISingleRequestWithRecovery(compileReq, *quiet, *jsonOut, stderr)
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
		if res.Compiled != "" {
			meta := fmt.Sprintf("%s | %dms", res.Dialect, res.ElapsedMs)
			if res.Strategy != "" {
				meta = fmt.Sprintf("%s | %s | %dms", res.Dialect, res.Strategy, res.ElapsedMs)
			}
			if res.Stats.CompressionRatio != "" {
				fmt.Fprintf(stderr, "--- 计量 [%s]: %s ---\n", meta, res.Stats.CompressionRatio)
			}
			if res.Audit != "" {
				fmt.Fprintf(stderr, "--- 门禁: %s ---\n", res.Audit)
			}
		}
		return 1
	}

	outTarget := strings.TrimSpace(*outputPath)
	if outTarget != "" {
		var outBytes []byte
		if *jsonOut {
			var buf bytes.Buffer
			if encErr := writeCLIJSON(&buf, res); encErr != nil {
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("序列化 JSON 失败: %v", encErr))
			}
			outBytes = buf.Bytes()
		} else {
			outBytes = []byte(res.Compiled)
		}
		if writeErr := writeCLIOutputFile(outTarget, outBytes); writeErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("写入输出文件失败: %v", writeErr))
		}
		if !*quiet && !*jsonOut {
			fmt.Fprintf(stderr, "[+] 编译结果已写入 %s\n", outTarget)
		}
	} else {
		if *jsonOut {
			_ = writeCLIJSON(stdout, res)
			return 0
		}
		fmt.Fprintln(stdout, res.Compiled)
	}

	if *jsonOut {
		return 0
	}

	if *showDiff {
		fmt.Fprint(stderr, renderUnifiedLineDiff(input, res.Compiled, res))
	}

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

func resolveCLIServePreferredAddr(serveFlag string, serveProvided, lanMode bool) string {
	preferred := strings.TrimSpace(serveFlag)
	if !serveProvided && !lanMode && preferred == "" {
		preferred = strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR"))
	}
	return preferred
}

func readCLIInput(args []string, filePath string, stdin io.Reader, stdinIsTTY bool) (string, bool, error) {
	if len(args) > 0 {
		return strings.Join(args, " "), true, nil
	}
	if filePath != "" {
		b, err := readBoundedRegularFile(filePath, maxCLIGlobFileBytes)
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
	if opts.upstreamOpenAI != nil {
		p.UpstreamOpenAI = strings.TrimSpace(*opts.upstreamOpenAI)
	}
	if opts.upstreamAnthropic != nil {
		p.UpstreamAnthropic = strings.TrimSpace(*opts.upstreamAnthropic)
	}
	if opts.upstreamGemini != nil {
		p.UpstreamGemini = strings.TrimSpace(*opts.upstreamGemini)
	}
	if opts.compilerInputPriceUSD != nil {
		p.CompilerInputUSDPer1M = *opts.compilerInputPriceUSD
	}
	if opts.compilerOutputPriceUSD != nil {
		p.CompilerOutputUSDPer1M = *opts.compilerOutputPriceUSD
	}
	if opts.consumerInputPriceUSD != nil {
		p.ConsumerInputUSDPer1M = *opts.consumerInputPriceUSD
	}
	if opts.cacheReadDiscount != nil {
		p.CacheReadDiscount = *opts.cacheReadDiscount
	}
	if err := validateProfilePricing(p.CompilerInputUSDPer1M, p.CompilerOutputUSDPer1M, p.ConsumerInputUSDPer1M, p.CacheReadDiscount); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	upstreamsToValidate := []string{p.UpstreamOpenAI, p.UpstreamAnthropic, p.UpstreamGemini}
	if opts.upstreamURL != nil {
		upstreamsToValidate = append(upstreamsToValidate, p.UpstreamURL)
	}
	for _, rawUp := range upstreamsToValidate {
		if rawUp != "" {
			if err := validateOutboundURL(rawUp); err != nil {
				fmt.Fprintf(stderr, "[Error] 协议上游地址无效: %v\n", err)
				return 1
			}
		}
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
	if opts.fallbackOverride != nil {
		p.FallbackProfile = strings.TrimSpace(*opts.fallbackOverride)
		if p.FallbackProfile == name {
			p.FallbackProfile = ""
		}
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
	if p.FallbackProfile != "" {
		if _, exists := cfg.Profiles[p.FallbackProfile]; !exists {
			fmt.Fprintf(stderr, "备用编译方案不存在: %s\n", p.FallbackProfile)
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
	candBytes, err := readBoundedRegularFile(candidatePath, maxCLIGlobFileBytes)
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

type cliProfileInfo struct {
	Name              string `json:"name"`
	Active            bool   `json:"active"`
	Model             string `json:"model"`
	BaseURL           string `json:"base_url"`
	UpstreamURL       string `json:"upstream_url,omitempty"`
	UpstreamOpenAI    string `json:"upstream_openai,omitempty"`
	UpstreamAnthropic string `json:"upstream_anthropic,omitempty"`
	UpstreamGemini    string `json:"upstream_gemini,omitempty"`
	APIKeyMasked      string `json:"api_key_masked"`
	HasAPIKey         bool   `json:"has_api_key"`
	TokenEncoding     string `json:"token_encoding"`
	ValidationMode    string `json:"validation_mode"`
	DisableThinking   bool   `json:"disable_thinking"`
	ReasoningEffort   string `json:"reasoning_effort,omitempty"`
	AuditProfile      string `json:"audit_profile,omitempty"`
	ReaderProfile     string `json:"reader_profile,omitempty"`
	FallbackProfile   string `json:"fallback_profile,omitempty"`
}

func runCLIListProfiles(jsonOut bool, stdout io.Writer) int {
	cfg := loadConfig()
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	items := make([]cliProfileInfo, 0, len(names))
	for _, name := range names {
		p := cfg.Profiles[name]
		items = append(items, cliProfileInfo{
			Name:              name,
			Active:            name == cfg.ActiveProfile,
			Model:             firstNonEmpty(strings.TrimSpace(p.Model), "gpt-4o-mini"),
			BaseURL:           sanitizeURLCredentialsForDisplay(compilerRequestURL(p.BaseURL)),
			UpstreamURL:       sanitizeURLCredentialsForDisplay(strings.TrimSpace(p.UpstreamURL)),
			UpstreamOpenAI:    sanitizeURLCredentialsForDisplay(strings.TrimSpace(p.UpstreamOpenAI)),
			UpstreamAnthropic: sanitizeURLCredentialsForDisplay(strings.TrimSpace(p.UpstreamAnthropic)),
			UpstreamGemini:    sanitizeURLCredentialsForDisplay(strings.TrimSpace(p.UpstreamGemini)),
			APIKeyMasked:      maskKey(p.APIKey),
			HasAPIKey:         p.APIKey != "",
			TokenEncoding:     normalizeTokenEncoding(p.TokenEncoding),
			ValidationMode:    normalizeValidationMode(p.ValidationMode),
			DisableThinking:   p.DisableThinking,
			ReasoningEffort:   normalizeReasoningEffort(p.ReasoningEffort),
			AuditProfile:      strings.TrimSpace(p.AuditProfile),
			ReaderProfile:     strings.TrimSpace(p.ReaderProfile),
			FallbackProfile:   strings.TrimSpace(p.FallbackProfile),
		})
	}
	if jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"active_profile": cfg.ActiveProfile,
			"config_path":    configPath(),
			"profiles":       items,
		})
		return 0
	}
	fmt.Fprintf(stdout, "配置文件: %s (当前激活: %s)\n", configPath(), cfg.ActiveProfile)
	for _, it := range items {
		marker := " "
		if it.Active {
			marker = "*"
		}
		keyLabel := "(未设置)"
		if it.HasAPIKey {
			keyLabel = it.APIKeyMasked
		}
		upstreamLabel := "(同 compiler base_url)"
		if it.UpstreamURL != "" {
			upstreamLabel = it.UpstreamURL
		}
		fmt.Fprintf(stdout, "%s %-16s | model=%s | encoding=%s | disable_thinking=%t | key=%s\n",
			marker, it.Name, it.Model, it.TokenEncoding, it.DisableThinking, keyLabel)
		fmt.Fprintf(stdout, "    compiler=%s | upstream=%s", it.BaseURL, upstreamLabel)
		if it.UpstreamOpenAI != "" {
			fmt.Fprintf(stdout, " | openai=%s", it.UpstreamOpenAI)
		}
		if it.UpstreamAnthropic != "" {
			fmt.Fprintf(stdout, " | anthropic=%s", it.UpstreamAnthropic)
		}
		if it.UpstreamGemini != "" {
			fmt.Fprintf(stdout, " | gemini=%s", it.UpstreamGemini)
		}
		if it.ReasoningEffort != "" {
			fmt.Fprintf(stdout, " | reasoning_effort=%s", it.ReasoningEffort)
		}
		if it.AuditProfile != "" {
			fmt.Fprintf(stdout, " | audit=%s", it.AuditProfile)
		}
		if it.FallbackProfile != "" {
			fmt.Fprintf(stdout, " | fallback=%s", it.FallbackProfile)
		}
		fmt.Fprintln(stdout)
	}
	return 0
}

func runCLIProxyStatus(serveAddr string, jsonOut bool, stdout, stderr io.Writer) int {
	rawAddr := strings.TrimSpace(serveAddr)
	if rawAddr == "" {
		rawAddr = firstNonEmpty(strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), "127.0.0.1:8080")
	}
	dialAddr, _, err := localProbeAddress(rawAddr)
	if err != nil {
		return writeCLIError(stderr, stdout, jsonOut, err.Error())
	}
	targetURL := "http://" + dialAddr + "/healthz"
	client := newLocalProbeHTTPClient(dialAddr, 5*time.Second)
	resp, err := client.Get(targetURL)
	if err != nil {
		if jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"status": "offline",
				"target": targetURL,
				"error":  err.Error(),
			})
			return 1
		}
		fmt.Fprintf(stderr, "[OFFLINE] 代理未在 %s 运行: %v\n", targetURL, err)
		return 1
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("读取 /healthz 响应失败: %v", readErr))
	}
	if resp.StatusCode != http.StatusOK {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("健康检查返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes))))
	}
	if jsonOut {
		var raw map[string]any
		if json.Unmarshal(bodyBytes, &raw) == nil {
			_ = writeCLIJSON(stdout, raw)
			return 0
		}
		fmt.Fprintln(stdout, strings.TrimSpace(string(bodyBytes)))
		return 0
	}

	var status struct {
		Status  string `json:"status"`
		Version string `json:"version"`
		Listen  struct {
			Addr    string   `json:"addr"`
			Mode    string   `json:"mode"`
			LANURLs []string `json:"lan_urls"`
		} `json:"listen"`
		Profile struct {
			Name              string `json:"name"`
			Model             string `json:"model"`
			DisableThinking   bool   `json:"disable_thinking"`
			ReasoningEffort   string `json:"reasoning_effort"`
			TokenEncoding     string `json:"token_encoding"`
			UpstreamURL       string `json:"upstream_url"`
			UpstreamOpenAI    string `json:"upstream_openai"`
			UpstreamAnthropic string `json:"upstream_anthropic"`
			UpstreamGemini    string `json:"upstream_gemini"`
		} `json:"profile"`
		Circuit struct {
			State        string `json:"state"`
			Failures     int    `json:"failures"`
			Threshold    int    `json:"threshold"`
			RemainingSec int    `json:"remaining_sec"`
		} `json:"circuit"`
		Concurrency struct {
			InFlight int `json:"in_flight"`
			Limit    int `json:"limit"`
		} `json:"concurrency"`
		Cache struct {
			Entries int   `json:"entries"`
			Bytes   int64 `json:"bytes"`
		} `json:"cache"`
		ProxySpeed struct {
			DryRun              bool   `json:"dry_run"`
			CompileBudget       string `json:"compile_budget"`
			AsyncWarmup         bool   `json:"async_warmup"`
			LocalFastPath       bool   `json:"local_fast_path"`
			SkipCacheControl    bool   `json:"skip_cache_control"`
			CompressDeveloper   bool   `json:"compress_developer"`
			CompressToolResults bool   `json:"compress_tool_results"`
			ValidationTTL       string `json:"validation_cache_ttl"`
		} `json:"proxy_speed"`
		ROI struct {
			AdoptedSavedTokens          uint64   `json:"adopted_saved_tokens"`
			CompilerCalls               uint64   `json:"compiler_calls"`
			CompilerTotalTokens         uint64   `json:"compiler_total_tokens"`
			NetSavedTokens              int64    `json:"net_saved_tokens"`
			UpstreamPromptTokens        uint64   `json:"upstream_prompt_tokens"`
			UpstreamCachedTokens        uint64   `json:"upstream_cached_tokens"`
			UpstreamCacheCreationTokens uint64   `json:"upstream_cache_creation_tokens"`
			BreakEvenReached            bool     `json:"break_even_reached"`
			PricingConfigured           bool     `json:"pricing_configured"`
			CompilerCostUSD             float64  `json:"compiler_cost_usd"`
			ConsumerGrossSavedUSD       float64  `json:"consumer_gross_saved_usd"`
			UpstreamCacheSavedUSD       float64  `json:"upstream_cache_saved_usd"`
			NetSavedUSD                 float64  `json:"net_saved_usd"`
			ROIMultiple                 *float64 `json:"roi_multiple"`
			CostBreakEvenReached        bool     `json:"cost_break_even_reached"`
		} `json:"roi"`
		Metrics   map[string]uint64 `json:"metrics"`
		Breakdown struct {
			ByRole map[string]struct {
				OrigTokens   uint64 `json:"orig_tokens"`
				SavedTokens  uint64 `json:"saved_tokens"`
				AdoptedCount uint64 `json:"adopted_count"`
			} `json:"by_role"`
		} `json:"breakdown"`
	}
	if err := json.Unmarshal(bodyBytes, &status); err != nil {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("解析 /healthz JSON 失败: %v", err))
	}

	samples := status.Metrics["compile_samples_total"]
	under2s := status.Metrics["compile_under_2s_total"]
	slaPct := 0.0
	if samples > 0 {
		slaPct = float64(under2s) * 100.0 / float64(samples)
	}
	origTok := status.Metrics["adopted_orig_tokens_total"]
	savedTok := status.Metrics["adopted_saved_tokens_total"]
	savedPct := 0.0
	if origTok > 0 {
		savedPct = float64(savedTok) * 100.0 / float64(origTok)
	}
	upstreamDisplay := status.Profile.UpstreamURL
	if upstreamDisplay == "" {
		upstreamDisplay = "(默认沿用编译器 base_url)"
	}

	fmt.Fprintf(stdout, "[OK] Babel 代理运行中: http://%s (%s / %s)\n", dialAddr, status.Status, firstNonEmpty(status.Version, "dev"))
	if status.Listen.Mode == "lan" {
		if len(status.Listen.LANURLs) > 0 {
			fmt.Fprintf(stdout, "  局域网地址: %s (监听 %s)\n", strings.Join(status.Listen.LANURLs, " · "), status.Listen.Addr)
		} else if status.Listen.Addr != "" {
			fmt.Fprintf(stdout, "  监听模式: lan (%s)\n", status.Listen.Addr)
		}
	}
	if status.Profile.Name != "" || status.Profile.Model != "" {
		fmt.Fprintf(stdout, "  生效方案: %s | model=%s | disable_thinking=%t | encoding=%s\n",
			firstNonEmpty(status.Profile.Name, "default"), status.Profile.Model, status.Profile.DisableThinking, status.Profile.TokenEncoding)
		fmt.Fprintf(stdout, "  代理上游: %s\n", upstreamDisplay)
		if status.Profile.UpstreamOpenAI != "" || status.Profile.UpstreamAnthropic != "" || status.Profile.UpstreamGemini != "" {
			fmt.Fprintf(stdout, "  协议路由: openai=%s | anthropic=%s | gemini=%s\n",
				firstNonEmpty(status.Profile.UpstreamOpenAI, "(默认)"),
				firstNonEmpty(status.Profile.UpstreamAnthropic, "(默认)"),
				firstNonEmpty(status.Profile.UpstreamGemini, "(默认)"))
		}
	}
	fmt.Fprintf(stdout, "  熔断/并发: %s (%d/%d) | 并发 %d/%d | 缓存 %d 条 (%d B)\n",
		status.Circuit.State, status.Circuit.Failures, status.Circuit.Threshold,
		status.Concurrency.InFlight, status.Concurrency.Limit,
		status.Cache.Entries, status.Cache.Bytes)
	fmt.Fprintf(stdout, "  编译延迟: P50=%dms | P95=%dms | Max=%dms | <=2s达标=%.1f%% (%d/%d)\n",
		status.Metrics["compile_ms_p50"], status.Metrics["compile_ms_p95"], status.Metrics["compile_ms_max"],
		slaPct, under2s, samples)
	fmt.Fprintf(stdout, "  代理吞吐: 请求=%d | 采用=%d (实省 %d/%d tok, -%.1f%%) | Dry-Run命中=%d (预省 %d) | 缓存命中=%d (块命中=%d) | 前缀保护=%d | 上游错误=%d\n",
		status.Metrics["requests_total"], status.Metrics["adopted_total"],
		savedTok, origTok, savedPct,
		status.Metrics["dry_run_would_adopt_total"], status.Metrics["dry_run_potential_saved_tokens_total"],
		status.Metrics["cache_hit_total"], status.Metrics["chunk_cache_hit_total"],
		status.Metrics["cache_prefix_protected_total"], status.Metrics["upstream_error_total"])
	var roleParts []string
	for _, rName := range []string{"system", "tools", "tool_result", "user"} {
		if rc, ok := status.Breakdown.ByRole[rName]; ok && rc.SavedTokens > 0 {
			roleParts = append(roleParts, fmt.Sprintf("%s=-%d tok(%d)", rName, rc.SavedTokens, rc.AdoptedCount))
		}
	}
	if len(roleParts) > 0 {
		fmt.Fprintf(stdout, "  分角色节省: %s\n", strings.Join(roleParts, " | "))
	}
	fmt.Fprintf(stdout, "  ROI 账本: 编译消耗=%d tok (%d 次) | 净节省=%+d tok (已回本=%t) | 上游输入=%d tok (缓存读=%d, 缓存写=%d)\n",
		status.ROI.CompilerTotalTokens, status.ROI.CompilerCalls,
		status.ROI.NetSavedTokens, status.ROI.BreakEvenReached,
		status.ROI.UpstreamPromptTokens, status.ROI.UpstreamCachedTokens, status.ROI.UpstreamCacheCreationTokens)
	if status.ROI.PricingConfigured {
		multText := "free/inf"
		if status.ROI.ROIMultiple != nil {
			multText = fmt.Sprintf("%.2fx", *status.ROI.ROIMultiple)
		}
		fmt.Fprintf(stdout, "  美元 ROI: 编译成本=$%.6f | 消费毛省=$%.6f | 缓存折省=$%.6f | 净省=$%+.6f (倍数=%s, 回本=%t)\n",
			status.ROI.CompilerCostUSD, status.ROI.ConsumerGrossSavedUSD,
			status.ROI.UpstreamCacheSavedUSD, status.ROI.NetSavedUSD,
			multText, status.ROI.CostBreakEvenReached)
	}
	fmt.Fprintf(stdout, "  当前策略: dry_run=%t | budget=%s | async_warmup=%t | local_fast=%t | skip_cache_control=%t | compress_dev=%t | compress_tools=%t\n",
		status.ProxySpeed.DryRun, status.ProxySpeed.CompileBudget,
		status.ProxySpeed.AsyncWarmup, status.ProxySpeed.LocalFastPath,
		status.ProxySpeed.SkipCacheControl, status.ProxySpeed.CompressDeveloper,
		status.ProxySpeed.CompressToolResults)
	return 0
}

func writeCLIOutputFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".babel-out-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0644); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
