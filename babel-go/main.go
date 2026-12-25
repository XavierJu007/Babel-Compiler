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
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Release builds set these with -ldflags. Source builds remain identifiable.
var version = "dev"
var commit = "unknown"

type cliSaveConfigOpts struct {
	profileName            string
	baseURL                string
	apiKey                 string
	model                  string
	tokenEncoding          string
	validationMode         string
	readerOverride         *string
	auditOverride          *string
	fallbackOverride       *string
	disableThinking        *bool
	reasoningEffort        *string
	upstreamURL            *string
	upstreamOpenAI         *string
	upstreamAnthropic      *string
	upstreamGemini         *string
	compilerInputPriceUSD  *float64
	compilerOutputPriceUSD *float64
	consumerInputPriceUSD  *float64
	cacheReadDiscount      *float64
	strategyPreset         *string
	quiet                  bool
	jsonOut                bool
}

func main() {
	stat, err := os.Stdin.Stat()
	stdinIsTTY := err != nil || (stat.Mode()&os.ModeCharDevice) != 0
	if code := runCLI(os.Args[1:], os.Stdin, stdinIsTTY, os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

type cliGlobalFlags struct {
	colorSet    bool
	colorMode   string
	langSet     bool
	lang        string
	configSet   bool
	configPath  string
	showHelp    bool
	showVersion bool
	shortV      bool
	runUpdate   bool
}

func isValidLangFlagValue(v string) bool {
	lower := strings.ToLower(strings.TrimSpace(v))
	return strings.HasPrefix(lower, "zh") || strings.HasPrefix(lower, "en")
}

func isOnlyVersionTailArgs(rest []string) bool {
	seenJSON := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--json" || a == "-json":
			seenJSON = true
		case !seenJSON && (a == "--no-color" || a == "-no-color" || a == "--color" || a == "-color"):
		case !seenJSON && (a == "--lang" || a == "-lang" || a == "--config" || a == "-config"):
			i++
		case !seenJSON && (strings.HasPrefix(a, "--lang=") || strings.HasPrefix(a, "-lang=") ||
			strings.HasPrefix(a, "--config=") || strings.HasPrefix(a, "-config=")):
		default:
			return false
		}
	}
	return true
}

func parseLeadingGlobalFlags(args []string) (cliGlobalFlags, []string, error) {
	var gf cliGlobalFlags
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == "--no-color" || arg == "-no-color":
			gf.colorSet = true
			gf.colorMode = "never"
			i++
		case arg == "--color" || arg == "-color":
			if gf.colorMode != "never" {
				gf.colorSet = true
				gf.colorMode = "always"
			}
			i++
		case arg == "--lang" || arg == "-lang":
			if i+1 >= len(args) {
				return gf, nil, fmt.Errorf("%s", cliText("--lang 需要参数值（zh 或 en）", "--lang requires a value (zh or en)"))
			}
			val := strings.TrimSpace(args[i+1])
			if !isValidLangFlagValue(val) {
				return gf, nil, fmt.Errorf("%s: %q", cliText("无效的 --lang 参数（仅支持 zh / en）", "invalid --lang value (expected zh or en)"), val)
			}
			gf.langSet = true
			gf.lang = val
			i += 2
		case strings.HasPrefix(arg, "--lang=") || strings.HasPrefix(arg, "-lang="):
			_, val, _ := strings.Cut(arg, "=")
			val = strings.TrimSpace(val)
			if !isValidLangFlagValue(val) {
				return gf, nil, fmt.Errorf("%s: %q", cliText("无效的 --lang 参数（仅支持 zh / en）", "invalid --lang value (expected zh or en)"), val)
			}
			gf.langSet = true
			gf.lang = val
			i++
		case arg == "--config" || arg == "-config":
			if i+1 >= len(args) {
				return gf, nil, fmt.Errorf("%s", cliText("--config 需要指定配置文件路径", "--config requires a config file path"))
			}
			val := strings.TrimSpace(args[i+1])
			if val == "" {
				return gf, nil, fmt.Errorf("%s", cliText("--config 路径不能为空", "--config path cannot be empty"))
			}
			gf.configSet = true
			gf.configPath = val
			i += 2
		case strings.HasPrefix(arg, "--config=") || strings.HasPrefix(arg, "-config="):
			_, val, _ := strings.Cut(arg, "=")
			val = strings.TrimSpace(val)
			if val == "" {
				return gf, nil, fmt.Errorf("%s", cliText("--config 路径不能为空", "--config path cannot be empty"))
			}
			gf.configSet = true
			gf.configPath = val
			i++
		case arg == "-h" || arg == "--help" || arg == "-help":
			if gf.runUpdate || gf.showVersion {
				return gf, args[i:], nil
			}
			gf.showHelp = true
			i++
		case arg == "-V" || arg == "--version" || arg == "-version":
			if gf.runUpdate {
				return gf, args[i:], nil
			}
			gf.showVersion = true
			i++
		case arg == "--update" || arg == "-update":
			gf.runUpdate = true
			i++
		case arg == "-v":
			// Bare "-v" (or "-v --json") prints version on TTY/empty stdin;
			// piped non-empty stdin or "-v <text>" / "-v -f ..." stays legacy verify.
			if isOnlyVersionTailArgs(args[i+1:]) {
				gf.shortV = true
				i++
				continue
			}
			return gf, args[i:], nil
		default:
			return gf, args[i:], nil
		}
	}
	return gf, args[i:], nil
}

var cliKnownSubcommands = []string{
	"init",
	"install",
	"uninstall",
	"upgrade",
	"daemon",
	"status",
	"ledger",
	"stats",
	"serve",
	"top",
	"sessions",
	"rules",
	"report",
	"route",
	"guard",
	"xray",
	"statusline",
	"config",
	"cache",
	"version",
	"help",
	"completion",
	"wrap",
	"mcp",
	"mcp-filter",
	"service",
	"doctor",
	"analyze",
	"prewarm",
	"eval",
	"update",
	"daemons",
}

func levenshteinDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 0
			if ra[i-1] != rb[j-1] {
				cost = 1
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			best := del
			if ins < best {
				best = ins
			}
			if sub < best {
				best = sub
			}
			curr[j] = best
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}

func suggestKnownSubcommand(token string) string {
	lower := strings.ToLower(strings.TrimSpace(token))
	if lower == "" || strings.ContainsAny(lower, " \t\r\n") {
		return ""
	}
	bestCmd := ""
	bestDist := 3
	for _, cmd := range cliKnownSubcommands {
		maxDist := 2
		if len(cmd) <= 3 {
			maxDist = 1
		}
		d := levenshteinDistance(lower, cmd)
		if d <= maxDist && d < bestDist {
			bestDist = d
			bestCmd = cmd
		}
	}
	return bestCmd
}

func runCLI(args []string, stdin io.Reader, stdinIsTTY bool, stdout, stderr io.Writer) int {
	gf, rest, gfErr := parseLeadingGlobalFlags(args)
	if gfErr != nil {
		fmt.Fprintf(stderr, "[Error] %v\n", gfErr)
		return 2
	}

	prevColorMode := currentCLIColorMode()
	prevLocaleOverride := currentCLILocaleOverride()
	prevConfigOverride := currentConfigPathOverride()
	if gf.colorSet {
		setCLIColorMode(gf.colorMode)
		defer setCLIColorMode(prevColorMode)
	}
	if gf.langSet {
		setCLILocale(gf.lang)
		defer setCLILocale(string(prevLocaleOverride))
	}
	if gf.configSet {
		setConfigPathOverride(gf.configPath)
		defer setConfigPathOverride(prevConfigOverride)
	}

	if gf.showHelp {
		printRootHelp(stdout, stderr)
		return 0
	}
	if gf.showVersion {
		return runCLIVersion(rest, stdout, stderr)
	}
	if gf.shortV {
		if !stdinIsTTY && stdin != nil {
			b, err := io.ReadAll(stdin)
			if err != nil {
				return writeCLIError(stderr, stdout, false, fmt.Sprintf("%s: %v", cliText("读取标准输入失败", "failed to read stdin"), err))
			}
			if len(strings.TrimSpace(string(b))) > 0 {
				stdin = bytes.NewReader(b)
				rest = append([]string{"-v"}, rest...)
				goto legacyParse
			}
		}
		return runCLIVersion(rest, stdout, stderr)
	}
	if gf.runUpdate {
		return runUpgradeCommand(rest, stdout, stderr)
	}

	if len(rest) == 0 {
		if !stdinIsTTY && stdin != nil {
			b, err := io.ReadAll(stdin)
			if err != nil {
				return writeCLIError(stderr, stdout, false, fmt.Sprintf("%s: %v", cliText("读取标准输入失败", "failed to read stdin"), err))
			}
			if len(strings.TrimSpace(string(b))) > 0 {
				stdin = bytes.NewReader(b)
				goto legacyParse
			}
		}
		printRootHelp(stdout, stderr)
		return 0
	}

	switch rest[0] {
	case "init":
		return runInitCommand(rest[1:], stdin, stdout, stderr)
	case "install":
		return runInstallCommand(rest[1:], stdin, stdout, stderr)
	case "uninstall":
		return runUninstallCommand(rest[1:], stdin, stdout, stderr)
	case "upgrade", "update":
		return runUpgradeCommand(rest[1:], stdout, stderr)
	case "daemon", "daemons":
		return runDaemonCommand(rest[1:], stdin, stdout, stderr)
	case "status":
		return runStatusCommand(rest[1:], stdout, stderr)
	case "ledger", "stats":
		return runCLILedger(rest[1:], stdout, stderr)
	case "serve":
		return runCLIServe(rest[1:], stdout, stderr)
	case "top":
		return runCLITop(rest[1:], stdin, stdout, stderr)
	case "sessions":
		return runCLISessions(rest[1:], stdout, stderr)
	case "rules":
		return runCLIRules(rest[1:], stdout, stderr)
	case "report":
		return runCLIReport(rest[1:], stdout, stderr)
	case "route":
		return runCLIRoute(rest[1:], stdout, stderr)
	case "guard":
		return runCLIGuard(rest[1:], stdout, stderr)
	case "xray":
		return runCLIXRay(rest[1:], stdout, stderr)
	case "statusline":
		return runCLIStatusline(rest[1:], stdin, stdout, stderr)
	case "config":
		return runCLIConfig(rest[1:], stdout, stderr)
	case "cache":
		return runCLICache(rest[1:], stdout, stderr)
	case "version":
		return runCLIVersion(rest[1:], stdout, stderr)
	case "help":
		return runCLIHelp(rest[1:], stdout, stderr)
	case "completion":
		return runCLICompletionCmd(rest[1:], stdout, stderr)
	case "wrap":
		return runCLIWrap(rest[1:], stdin, stdout, stderr)
	case "mcp":
		return runCLIMCP(rest[1:], stdin, stdout, stderr)
	case "mcp-filter":
		return runCLIMCPFilter(rest[1:], stdout, stderr)
	case "service":
		return runCLIService(rest[1:], stdout, stderr)
	case "doctor":
		return runCLIDoctor(rest[1:], stdout, stderr)
	case "analyze":
		return runCLIAnalyze(rest[1:], stdin, stdinIsTTY, stdout, stderr)
	case "prewarm":
		return runCLIPrewarm(rest[1:], stdout, stderr)
	case "eval":
		return runCLIEval(rest[1:], stdin, stdinIsTTY, stdout, stderr)
	}

	if !strings.HasPrefix(rest[0], "-") && !strings.ContainsAny(rest[0], " \t\r\n") {
		suggestion := suggestKnownSubcommand(rest[0])
		looksLikeSubcmdWithFlags := len(rest) >= 2 && strings.HasPrefix(rest[1], "-")
		looksLikeSubcmdTypo := len(rest) == 1 && suggestion != ""
		if looksLikeSubcmdWithFlags || looksLikeSubcmdTypo {
			fmt.Fprintf(stderr, "[Error] %s: %q\n", cliText("未知命令", "unknown command"), rest[0])
			if suggestion != "" {
				fmt.Fprintf(stderr, "%s\n", fmt.Sprintf(cliText("你是不是想输入 '%s'？", "Did you mean '%s'?"), suggestion))
			}
			fmt.Fprintln(stderr, cliText("运行 'babel --help' 查看全部可用命令。", "Run 'babel --help' to see available commands."))
			return 2
		}
	}

legacyParse:
	args = rest
	fs := flag.NewFlagSet("babel", flag.ContinueOnError)
	fs.SetOutput(stderr)

	showVersion := fs.Bool("version", false, cliText("显示版本、提交和构建平台后退出", "Show version, commit, and build platform and exit"))
	serveAddr := fs.String("serve", "", cliText("指定 Web/API/代理服务地址（默认 127.0.0.1:8080；填 0.0.0.0:18080 或 :18080 可开启局域网访问；也可通过 BABEL_SERVE_ADDR 设置）", "Web/API/proxy listen address (default 127.0.0.1:8080; use 0.0.0.0:18080 or :18080 for LAN; also BABEL_SERVE_ADDR)"))
	lanMode := fs.Bool("lan", false, cliText("快捷开启局域网监听（等同于 -serve 0.0.0.0:<可用端口>，方便无桌面 Linux 或局域网设备打开控制台）", "Listen on LAN (0.0.0.0:<port>) for headless Linux or LAN devices"))
	appMode := fs.Bool("app", false, cliText("以桌面应用模式启动并自动打开浏览器", "Start in desktop app mode and open browser"))
	profileName := fs.String("profile", "", cliText("指定使用的已保存配置方案名称", "Saved profile name to use"))
	mode := fs.String("m", defaultDialectName, cliText("已弃用，仅兼容旧内置名称；当前固定使用混合表达，无需指定", "Deprecated legacy flag; mixed expression is always used"))
	domains := fs.String("domains", "", cliText("组合领域名称，以逗号分隔 (如 application-security,api-contract)", "Comma-separated domain pack names (e.g. application-security,api-contract)"))
	listDialects := fs.Bool("list-dialects", false, cliText("已弃用，显示唯一固定表达策略并退出", "Deprecated; print the fixed expression strategy and exit"))
	listDomains := fs.Bool("list-domains", false, cliText("列出所有已加载的领域表达库并退出", "List all loaded domain packs and exit"))
	listProfiles := fs.Bool("list-profiles", false, cliText("列出所有已保存模型配置方案（密钥脱敏）并退出", "List all saved model profiles (keys masked) and exit"))
	clearCache := fs.Bool("clear-cache", false, cliText("清空磁盘编译缓存、内存校验缓存与负缓存", "Clear disk compile cache, validation cache, and negative cache"))
	proxyStatus := fs.Bool("proxy-status", false, cliText("查询运行中的代理 /healthz 状态与吞吐统计（配合 -serve 指定地址，默认 127.0.0.1:8080）", "Query running proxy /healthz status and metrics (use -serve to target custom addr)"))
	verify := fs.Bool("v", false, cliText("开启原文与候选的语义对照审计", "Enable semantic comparison audit"))
	strictGate := fs.Bool("gate", false, cliText("严格检查：无法通过本次审计时返回错误", "Strict gate: return error if semantic audit fails"))
	noCache := fs.Bool("no-cache", false, cliText("跳过缓存读写，强制重新编译", "Skip cache read/write and force recompile"))
	quiet := fs.Bool("q", false, cliText("静默模式，仅输出纯文本", "Quiet mode; output compiled text only"))
	file := fs.String("f", "", cliText("从文件读取输入", "Read input from file"))
	outputPath := fs.String("o", "", cliText("将编译结果或 -json 载荷以无 BOM UTF-8 原子写入指定文件（失败时不写盘）", "Atomically write compiled output or -json payload as UTF-8 without BOM"))
	globPattern := fs.String("glob", "", cliText("批量匹配输入文件（支持 ** 递归），需配合 -out-dir 输出到目标目录", "Batch match input files (supports ** recursion); requires -out-dir"))
	outDir := fs.String("out-dir", "", cliText("配合 -glob 使用的批量输出目录（按相对路径写盘）", "Output directory for -glob batch compilation"))
	showDiff := fs.Bool("diff", false, cliText("在 stderr 输出紧凑行级对照 diff（保持 stdout 纯净供管道复用）", "Print compact unified line diff to stderr (keeps stdout clean)"))
	completionShell := fs.String("completion", "", cliText("输出指定 Shell 的命令自动补全脚本并退出：bash | zsh | fish | powershell", "Print shell completion script and exit: bash | zsh | fish | powershell"))
	apiKey := fs.String("api-key", "", cliText("指定 API Key", "Compiler API key or env:VAR reference"))
	baseURL := fs.String("base-url", "", cliText("指定编译/校验请求 URL（以 /v1 或主机根结尾时自动补全 /chat/completions，其它完整路径按原样发送）", "Compiler/validator request URL (auto-appends /chat/completions on /v1 or host root)"))
	model := fs.String("model", "", cliText("指定编译器模型名称", "Compiler model name"))
	strategy := fs.String("strategy", "auto", cliText("编译策略：auto 自动快路径 | local / local_fast 仅本地无损(<1ms，零 LLM) | deep 强制模型编译", "Compile strategy: auto | local / local_fast (<1ms zero-LLM) | deep"))
	parallelChunks := fs.Bool("parallel-chunks", false, cliText("开启多段落并行分块编译（降低长文耗时）", "Enable parallel chunked compilation for long inputs"))
	disableThinking := fs.Bool("disable-thinking", false, cliText("关闭模型思考/推理模式以压低延迟（如 deepseek-flash 发送 thinking.type=disabled）", "Disable model thinking/reasoning to reduce latency"))
	reasoningEffort := fs.String("reasoning-effort", "", cliText("低推理档位：none | minimal | low（留空继承方案）", "Low reasoning effort: none | minimal | low (blank inherits profile)"))
	tokenEncoding := fs.String("token-encoding", "", cliText("消费文本计数编码：estimate | cl100k_base | o200k_base（留空继承方案）", "Token counting encoding: estimate | cl100k_base | o200k_base"))
	validationMode := fs.String("validation-mode", "", cliText("验证模式：compare 原文对照 | blind 独立阅读后对照（配合 -v/-gate）", "Validation mode: compare | blind (with -v/-gate)"))
	readerName := fs.String("reader-profile", "", cliText("blind 阅读器的已保存方案（显式空值使用编译方案）", "Saved profile for blind reader (empty uses compile profile)"))
	auditProfileName := fs.String("audit-profile", "", cliText("语义校验方案名称（显式空值沿用编译方案）", "Saved profile for semantic audit (empty uses compile profile)"))
	fallbackProfileName := fs.String("fallback-profile", "", cliText("高并发溢出/熔断时的备用编译方案名称（显式空值禁用）", "Fallback compiler profile on overflow/circuit open (empty disables)"))
	upstreamURL := fs.String("upstream-url", "", cliText("透明代理默认上游基址（配合 -save-config 持久化，或配合 -serve 作为会话覆盖）", "Default transparent proxy upstream base URL"))
	upstreamOpenAI := fs.String("upstream-openai", "", cliText("OpenAI (/v1/chat/completions, /v1/responses) 专属上游基址", "OpenAI (/v1/chat/completions, /v1/responses) upstream base URL"))
	upstreamAnthropic := fs.String("upstream-anthropic", "", cliText("Anthropic (/v1/messages) 专属上游基址", "Anthropic (/v1/messages) upstream base URL"))
	upstreamGemini := fs.String("upstream-gemini", "", cliText("Gemini (/v1beta/models/*) 专属上游基址", "Gemini (/v1beta/models/*) upstream base URL"))
	dryRunFlag := fs.Bool("dry-run", false, cliText("开启代理 Dry-Run 观察模式（配合 -serve/-app：仅测算可省 Token，原样转发原文）", "Enable proxy Dry-Run observation mode (forward unchanged, measure savings)"))
	compileBudgetFlag := fs.String("compile-budget", "", cliText("代理单请求编译预算，如 5s / 10s / off（配合 -serve/-app 会话覆盖）", "Per-request proxy compile budget, e.g. 5s / 10s / off"))
	asyncWarmupFlag := fs.Bool("async-warmup", true, cliText("开启代理后台异步预热（配合 -serve/-app，可用 -async-warmup=false 关闭）", "Enable background async warmup (-async-warmup=false to disable)"))
	localFastFlag := fs.Bool("local-fast", true, cliText("开启代理本地无损快路径（配合 -serve/-app，可用 -local-fast=false 关闭）", "Enable local lossless fast path (-local-fast=false to disable)"))
	skipCacheControlFlag := fs.Bool("skip-cache-control", false, cliText("跳过含 cache_control / prompt_cache_key / cachedContent 的上游缓存前缀（-serve 服务端默认开启，可用 -skip-cache-control=false 关闭）", "Protect upstream cache prefixes (cache_control / prompt_cache_key / cachedContent)"))
	compressDevFlag := fs.Bool("compress-developer", false, cliText("允许代理压缩 developer 角色消息（配合 -serve/-app）", "Allow proxy compression of developer-role messages"))
	compressToolsFlag := fs.Bool("compress-tool-results", true, cliText("开启代理历史 tool_result <1ms 本地无损瘦身（配合 -serve/-app，可用 -compress-tool-results=false 关闭）", "Enable <1ms local compaction of historical tool results"))
	proxyDomainsFlag := fs.String("proxy-domains", "", cliText("代理默认领域（未带 X-Babel-Domains 请求头时生效，如 auto、coding-agent 或 off）", "Default proxy domains when X-Babel-Domains header is absent (auto, coding-agent, off)"))
	toolResultKeepFlag := fs.Int("tool-result-keep", 2, cliText("代理历史工具输出保留最近未压缩轮次（0..20，配合 -serve/-app）", "Recent tool-result turns to keep uncompressed (0..20)"))
	compInPriceFlag := fs.Float64("compiler-input-price", 0, cliText("编译模型输入单价（USD / 1M tok，配合 -save-config 计算加权 ROI）", "Compiler input price (USD / 1M tokens) for ROI accounting"))
	compOutPriceFlag := fs.Float64("compiler-output-price", 0, cliText("编译模型输出单价（USD / 1M tok，配合 -save-config）", "Compiler output price (USD / 1M tokens)"))
	consInPriceFlag := fs.Float64("consumer-input-price", 0, cliText("下游消费模型输入单价（USD / 1M tok，配合 -save-config）", "Consumer input price (USD / 1M tokens)"))
	cacheDiscountFlag := fs.Float64("cache-read-discount", 0, cliText("上游 Prompt Cache 命中折扣系数 [0..1]（配合 -save-config，如 0.9）", "Upstream prompt-cache read discount factor [0..1] (e.g. 0.9)"))
	jsonOut := fs.Bool("json", false, cliText("以 JSON 格式输出编译、探测、验证、状态或列表结果，便于脚本/CI 消费", "Output structured JSON for scripts/CI"))
	probe := fs.Bool("probe", false, cliText("探测当前或指定配置方案的模型连通性与首响延迟后退出", "Probe compiler model connectivity and latency and exit"))
	validateCandidate := fs.String("validate-candidate", "", cliText("待验证候选文本文件路径（与位置参数/-f/stdin 中的原文执行独立语义门禁验证，不重新生成）", "Candidate file to validate against original input without recompiling"))
	saveCfg := fs.Bool("save-config", false, cliText("保存当前参数为配置方案", "Save current flags as a config profile"))

	fs.Usage = func() {
		fmt.Fprint(stderr, cliText(
			"用法: babel [参数] [文本]  |  babel <子命令> [参数]\n\n常用工作流:\n"+
				"  babel init                                         交互式或 --yes 快速初始化配置向导\n"+
				"  babel serve [host:port] [--dry-run]                启动本地透明代理与 Web 控制台\n"+
				"  babel wrap -- claude                               自动复用或拉起代理并运行 Claude/Codex/Gemini CLI\n"+
				"  babel status [--json]                              查看运行中代理状态、指标与 ROI\n"+
				"  babel doctor [-serve addr] [-probe] [-json]        只读体检配置、凭据、缓存与代理状态\n"+
				"  babel analyze [-f 文件|-glob 模式] [-json]          零 LLM 诊断 Token 构成与本地压缩潜力\n"+
				"  babel -f prompt.md -gate -o prompt.babel.txt      默认 auto 策略编译并严格校验，原子写盘\n"+
				"  babel -glob 'prompts/**/*.md' -out-dir dist -gate  递归批量编译目录并在任一失败时退出非零\n\n运行 'babel --help' 查看全部子命令。\n\n兼容旧版编译参数:\n",
			"Usage: babel [flags] [text]  |  babel <command> [args]\n\nCommon workflows:\n"+
				"  babel init                                         Interactive or --yes setup wizard\n"+
				"  babel serve [host:port] [--dry-run]                Start local transparent proxy & Web console\n"+
				"  babel wrap -- claude                               Reuse or launch proxy and run Claude/Codex/Gemini CLI\n"+
				"  babel status [--json]                              Inspect running proxy status, metrics & ROI\n"+
				"  babel doctor [-serve addr] [-probe] [-json]        Read-only health check for config, keys, cache & proxy\n"+
				"  babel analyze [-f file|-glob pattern] [-json]      Zero-LLM token composition & local compression analysis\n"+
				"  babel -f prompt.md -gate -o prompt.babel.txt      Compile with auto strategy, strict gate & atomic write\n"+
				"  babel -glob 'prompts/**/*.md' -out-dir dist -gate  Batch compile directory recursively\n\nRun 'babel --help' for all subcommands.\n\nLegacy compile flags:\n",
		))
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
		serveProvided               bool
		strategyProvided            bool
		readerOverride              *string
		auditOverride               *string
		fallbackOverride            *string
		disableThinkingOverride     *bool
		reasoningEffortOverride     *string
		upstreamURLOverride         *string
		upstreamOpenAIOverride      *string
		upstreamAnthropicOverride   *string
		upstreamGeminiOverride      *string
		dryRunOverride              *bool
		compileBudgetOverride       *string
		asyncWarmupOverride         *bool
		localFastOverride           *bool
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
		fmt.Fprintf(stderr, "[%s] %v\n", cliText("领域加载", "domains"), domainLoadErr)
	}

	if *listDomains {
		domainsList := listSortedDomains()
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"domains": domainsList})
			return 0
		}
		for _, d := range domainsList {
			fmt.Fprintf(stdout, "%-22s | %-20s | %d %s | [%s] %s\n", d.Name, d.Label, len(d.Entries), cliText("词条", "entries"), d.Source, d.FilePath)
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
		return runCLIListProfiles(*jsonOut, stdout, stderr)
	}

	if *proxyStatus {
		return runCLIProxyStatus(*serveAddr, *jsonOut, stdout, stderr)
	}

	if *saveCfg {
		if code := saveCLIConfig(cliSaveConfigOpts{
			profileName:            *profileName,
			baseURL:                *baseURL,
			apiKey:                 *apiKey,
			model:                  *model,
			tokenEncoding:          *tokenEncoding,
			validationMode:         *validationMode,
			readerOverride:         readerOverride,
			auditOverride:          auditOverride,
			fallbackOverride:       fallbackOverride,
			disableThinking:        disableThinkingOverride,
			reasoningEffort:        reasoningEffortOverride,
			upstreamURL:            upstreamURLOverride,
			upstreamOpenAI:         upstreamOpenAIOverride,
			upstreamAnthropic:      upstreamAnthropicOverride,
			upstreamGemini:         upstreamGeminiOverride,
			compilerInputPriceUSD:  compInPriceOverride,
			compilerOutputPriceUSD: compOutPriceOverride,
			consumerInputPriceUSD:  consInPriceOverride,
			cacheReadDiscount:      cacheDiscountOverride,
			quiet:                  *quiet,
			jsonOut:                *jsonOut,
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
				fmt.Fprintf(stdout, cliText("[+] 已清空 %d 条运行缓存（%s）\n", "[+] Cleared %d runtime cache entries (%s)\n"), cleared, cacheFilePath())
			}
			return 0
		}
		if !*quiet && !*jsonOut {
			fmt.Fprintf(stderr, cliText("[+] 已清空 %d 条运行缓存（%s）\n", "[+] Cleared %d runtime cache entries (%s)\n"), cleared, cacheFilePath())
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
			return writeCLIError(stderr, stdout, *jsonOut, cliText("请通过位置参数、-f 文件或标准输入提供待验证原文", "provide original text via positional args, -f file, or stdin"))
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
			return writeCLIError(stderr, stdout, *jsonOut, cliText("请通过位置参数、-f 文件或标准输入提供编译文本", "provide input text via positional args, -f file, or stdin"))
		}
		printRootHelp(stdout, stderr)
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
			if ratio := formatCLICompileRatio(res); ratio != "" {
				fmt.Fprintf(stderr, "--- %s [%s]: %s ---\n", cliText("计量", "Metrics"), meta, ratio)
			}
			if gate := formatCLICompileGate(res); gate != "" {
				fmt.Fprintf(stderr, "--- %s: %s ---\n", cliText("门禁", "Gate"), gate)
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
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("序列化 JSON 失败", "failed to marshal JSON"), encErr))
			}
			outBytes = buf.Bytes()
		} else {
			outBytes = []byte(res.Compiled)
		}
		if writeErr := writeCLIOutputFile(outTarget, outBytes); writeErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("写入输出文件失败", "failed to write output file"), writeErr))
		}
		if !*quiet && !*jsonOut {
			fmt.Fprintf(stderr, cliText("[+] 编译结果已写入 %s\n", "[+] Compiled output written to %s\n"), outTarget)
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
		fmt.Fprintf(stderr, "\n--- %s [%s]: %s [Cache: %s] ---\n", cliText("计量", "Metrics"), meta, formatCLICompileRatio(res), cacheTag)
		if gate := formatCLICompileGate(res); gate != "" {
			fmt.Fprintf(stderr, "--- %s: %s ---\n", cliText("门禁", "Gate"), gate)
		}
	}
	return 0
}

func formatCLICompileRatio(res CompileResp) string {
	if currentCLILocale() != localeEN {
		return res.Stats.CompressionRatio
	}
	if res.Stats.CompressionRatio == "" && res.Stats.OriginalTokens == 0 && res.Stats.CompiledTokens == 0 {
		return ""
	}
	label := "estimated"
	if res.Stats.MeasurementKind == "exact" {
		label = "exact: " + firstNonEmpty(res.Stats.MeasurementEncoding, "tiktoken")
	}
	direction, percent := "saved ", 0.0
	if res.Stats.OriginalTokens > 0 {
		percent = (1.0 - float64(res.Stats.CompiledTokens)/float64(res.Stats.OriginalTokens)) * 100
	}
	if percent < 0 {
		direction, percent = "increased ", -percent
	}
	return fmt.Sprintf("Text Tokens (%s) %d->%d (%s%.1f%%)", label, res.Stats.OriginalTokens, res.Stats.CompiledTokens, direction, percent)
}

func formatCLICompileGate(res CompileResp) string {
	if currentCLILocale() != localeEN {
		return res.Audit
	}
	if res.Audit == "" && res.Validation.Status == "" {
		return ""
	}
	if res.Strategy == "local_fast" || res.Strategy == "local" || res.Validation.Method == "local_lossless" {
		return "[PASS] local lossless compaction (<1ms, zero LLM calls)"
	}
	method := firstNonEmpty(strings.TrimSpace(res.Validation.Method), "validator")
	switch strings.ToLower(strings.TrimSpace(res.Validation.Status)) {
	case "passed":
		return fmt.Sprintf("[PASS] validation passed (method=%s)", method)
	case "failed":
		return fmt.Sprintf("[FAIL] validation failed (method=%s, issues=%d)", method, len(res.Validation.Issues))
	case "error":
		return fmt.Sprintf("[ERROR] validation error (method=%s, issues=%d)", method, len(res.Validation.Issues))
	case "skipped":
		return fmt.Sprintf("[SKIP] validation skipped (method=%s)", method)
	default:
		if strings.HasPrefix(res.Audit, "[PASS]") {
			return "[PASS] gate passed"
		}
		if strings.HasPrefix(res.Audit, "[FAIL]") {
			return "[FAIL] gate failed"
		}
		return "[INFO] gate completed"
	}
}

// loadCLIConfigChecked loads the active config file strictly when it exists on disk.
// When the file does not exist, it returns the default in-memory config with exists=false and err=nil.
// When the file exists (or is a symlink/directory/unreadable) and cannot be parsed, it returns exists=true and the error.
func loadCLIConfigChecked() (cfg Config, cfgPath string, exists bool, err error) {
	cfgPath = configPath()
	cfg, loadErr := loadConfigFromDiskChecked(cfgPath)
	if loadErr != nil {
		if errors.Is(loadErr, os.ErrNotExist) {
			return cfg, cfgPath, false, nil
		}
		return Config{}, cfgPath, true, loadErr
	}
	return cfg, cfgPath, true, nil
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
			return "", true, fmt.Errorf("%s: %w", cliText("读取文件失败", "failed to read file"), err)
		}
		return string(b), true, nil
	}
	if !stdinIsTTY && stdin != nil {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return "", true, fmt.Errorf("%s: %w", cliText("读取标准输入失败", "failed to read stdin"), err)
		}
		return string(b), true, nil
	}
	return "", false, nil
}

func saveCLIConfig(opts cliSaveConfigOpts, stdout, stderr io.Writer) int {
	cfg, err := loadConfigForWrite()
	if err != nil {
		return writeCLIError(stderr, stdout, opts.jsonOut, fmt.Sprintf("%s: %v", cliText("保存失败", "save failed"), err))
	}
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
		return writeCLIError(stderr, stdout, opts.jsonOut, fmt.Sprintf("%s: %v", cliText("保存失败", "save failed"), err))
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
		return writeCLIError(stderr, stdout, opts.jsonOut, err.Error())
	}
	upstreamsToValidate := []string{p.UpstreamOpenAI, p.UpstreamAnthropic, p.UpstreamGemini}
	if opts.upstreamURL != nil {
		upstreamsToValidate = append(upstreamsToValidate, p.UpstreamURL)
	}
	for _, rawUp := range upstreamsToValidate {
		if rawUp != "" {
			if err := validateOutboundURL(rawUp); err != nil {
				return writeCLIError(stderr, stdout, opts.jsonOut, fmt.Sprintf("%s: %v", cliText("协议上游地址无效", "invalid upstream URL"), err))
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
			return writeCLIError(stderr, stdout, opts.jsonOut, err.Error())
		}
		p.ReasoningEffort = normalizeReasoningEffort(*opts.reasoningEffort)
	}
	if opts.strategyPreset != nil {
		trimmedPreset := strings.TrimSpace(*opts.strategyPreset)
		if err := validateStrategyPreset(trimmedPreset); err != nil {
			return writeCLIError(stderr, stdout, opts.jsonOut, err.Error())
		}
		if trimmedPreset == "" {
			p.StrategyPreset = ""
		} else {
			p.StrategyPreset = normalizeStrategyPreset(trimmedPreset)
		}
	}
	if err := validateTokenEncoding(p.TokenEncoding); err != nil {
		return writeCLIError(stderr, stdout, opts.jsonOut, err.Error())
	}
	if err := validateValidationMode(p.ValidationMode); err != nil {
		return writeCLIError(stderr, stdout, opts.jsonOut, err.Error())
	}
	if p.ReaderProfile != "" {
		if _, exists := cfg.Profiles[p.ReaderProfile]; !exists {
			return writeCLIError(stderr, stdout, opts.jsonOut, fmt.Sprintf("%s: %s", cliText("阅读器配置方案不存在", "reader profile not found"), p.ReaderProfile))
		}
	}
	if p.AuditProfile != "" {
		if _, exists := cfg.Profiles[p.AuditProfile]; !exists {
			return writeCLIError(stderr, stdout, opts.jsonOut, fmt.Sprintf("%s: %s", cliText("校验配置方案不存在", "audit profile not found"), p.AuditProfile))
		}
	}
	if p.FallbackProfile != "" {
		if _, exists := cfg.Profiles[p.FallbackProfile]; !exists {
			return writeCLIError(stderr, stdout, opts.jsonOut, fmt.Sprintf("%s: %s", cliText("备用编译方案不存在", "fallback profile not found"), p.FallbackProfile))
		}
	}
	cfg.Profiles[name] = p
	cfg.ActiveProfile = name
	if err := writeConfigFile(cfg); err != nil {
		return writeCLIError(stderr, stdout, opts.jsonOut, fmt.Sprintf("%s: %v", cliText("保存失败", "save failed"), err))
	}
	if !opts.quiet && !opts.jsonOut {
		fmt.Fprintf(stderr, cliText("[+] 配置方案 [%s] 已保存至 %s\n", "[+] Profile [%s] saved to %s\n"), name, configPath())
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
			fmt.Fprintln(stderr, cliText("提示: 首响超过 2000ms，可尝试开启 -disable-thinking 以压低思考延迟", "Hint: first response exceeded 2000ms; consider enabling -disable-thinking to reduce reasoning latency"))
		}
		return 0
	}
	fmt.Fprintf(stderr, "[FAIL] %s (%dms | %s)\n", probeRes.Detail, probeRes.LatencyMS, probeRes.TargetURL)
	if probeRes.Hint != "" {
		fmt.Fprintf(stderr, "%s: %s\n", cliText("提示", "Hint"), probeRes.Hint)
	}
	return 1
}

func runCLIValidateCandidate(orig, candidatePath string, req CompileReq, jsonOut bool, stdout, stderr io.Writer) int {
	if strings.TrimSpace(orig) == "" || !utf8.ValidString(orig) {
		return writeCLIError(stderr, stdout, jsonOut, cliText("原文必须是非空 UTF-8 文本", "original text must be non-empty UTF-8"))
	}
	candBytes, err := readBoundedRegularFile(candidatePath, maxCLIGlobFileBytes)
	if err != nil {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("%s: %v", cliText("读取候选文件失败", "failed to read candidate file"), err))
	}
	candidate := string(candBytes)
	if strings.TrimSpace(candidate) == "" || !utf8.ValidString(candidate) {
		return writeCLIError(stderr, stdout, jsonOut, cliText("候选文本必须是非空 UTF-8 文本", "candidate text must be non-empty UTF-8"))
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
	if ratio := formatCLICompileRatio(statsCarrier); ratio != "" {
		fmt.Fprintf(outW, " | %s", ratio)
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
	StrategyPreset    string `json:"strategy_preset,omitempty"`
}

func buildCLIProfileInfo(name string, p Profile, activeName string) cliProfileInfo {
	return cliProfileInfo{
		Name:              name,
		Active:            name == activeName,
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
		StrategyPreset:    strings.TrimSpace(p.StrategyPreset),
	}
}

func runCLIListProfiles(jsonOut bool, stdout, stderr io.Writer) int {
	cfg, cfgPath, _, cfgErr := loadCLIConfigChecked()
	if cfgErr != nil {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf(
			cliText("无法读取或解析配置文件 %s: %v", "failed to load/parse config file %s: %v"),
			cfgPath, cfgErr,
		))
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	items := make([]cliProfileInfo, 0, len(names))
	for _, name := range names {
		items = append(items, buildCLIProfileInfo(name, cfg.Profiles[name], cfg.ActiveProfile))
	}
	if jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"active_profile": cfg.ActiveProfile,
			"config_path":    cfgPath,
			"profiles":       items,
		})
		return 0
	}
	fmt.Fprintf(stdout, cliText("配置文件: %s (当前激活: %s)\n", "Config file: %s (active: %s)\n"), cfgPath, cfg.ActiveProfile)
	for _, it := range items {
		marker := " "
		if it.Active {
			marker = "*"
		}
		keyLabel := cliText("(未设置)", "(unset)")
		if it.HasAPIKey {
			keyLabel = it.APIKeyMasked
		}
		upstreamLabel := cliText("(未设共享默认，按协议上游路由)", "(no shared default; uses per-protocol upstreams)")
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
		fmt.Fprintf(stderr, cliText("[OFFLINE] 代理未在 %s 运行: %v\n", "[OFFLINE] Proxy is not running at %s: %v\n"), targetURL, err)
		return 1
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("%s: %v", cliText("读取 /healthz 响应失败", "failed to read /healthz response"), readErr))
	}
	if resp.StatusCode != http.StatusOK {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf(cliText("健康检查返回 HTTP %d: %s", "health check returned HTTP %d: %s"), resp.StatusCode, strings.TrimSpace(string(bodyBytes))))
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
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("%s: %v", cliText("解析 /healthz JSON 失败", "failed to parse /healthz JSON"), err))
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
		upstreamDisplay = cliText("(未设共享默认，按协议上游路由)", "(no shared default; uses per-protocol upstreams)")
	}

	fmt.Fprintf(stdout, cliText("[OK] Babel 代理运行中: http://%s (%s / %s)\n", "[OK] Babel proxy running: http://%s (%s / %s)\n"), dialAddr, status.Status, firstNonEmpty(status.Version, "dev"))
	if status.Listen.Mode == "lan" {
		if len(status.Listen.LANURLs) > 0 {
			fmt.Fprintf(stdout, cliText("  局域网地址: %s (监听 %s)\n", "  LAN URLs: %s (listening %s)\n"), strings.Join(status.Listen.LANURLs, " · "), status.Listen.Addr)
		} else if status.Listen.Addr != "" {
			fmt.Fprintf(stdout, cliText("  监听模式: lan (%s)\n", "  Listen mode: lan (%s)\n"), status.Listen.Addr)
		}
	}
	if status.Profile.Name != "" || status.Profile.Model != "" {
		fmt.Fprintf(stdout, cliText("  生效方案: %s | model=%s | disable_thinking=%t | encoding=%s\n", "  Profile: %s | model=%s | disable_thinking=%t | encoding=%s\n"),
			firstNonEmpty(status.Profile.Name, "default"), status.Profile.Model, status.Profile.DisableThinking, status.Profile.TokenEncoding)
		fmt.Fprintf(stdout, cliText("  代理上游: %s\n", "  Upstream: %s\n"), upstreamDisplay)
		if status.Profile.UpstreamOpenAI != "" || status.Profile.UpstreamAnthropic != "" || status.Profile.UpstreamGemini != "" {
			defLabel := cliText("(默认)", "(default)")
			fmt.Fprintf(stdout, cliText("  协议路由: openai=%s | anthropic=%s | gemini=%s\n", "  Protocol routes: openai=%s | anthropic=%s | gemini=%s\n"),
				firstNonEmpty(status.Profile.UpstreamOpenAI, defLabel),
				firstNonEmpty(status.Profile.UpstreamAnthropic, defLabel),
				firstNonEmpty(status.Profile.UpstreamGemini, defLabel))
		}
	}
	fmt.Fprintf(stdout, cliText("  熔断/并发: %s (%d/%d) | 并发 %d/%d | 缓存 %d 条 (%d B)\n", "  Circuit/Conc: %s (%d/%d) | in_flight %d/%d | cache %d entries (%d B)\n"),
		status.Circuit.State, status.Circuit.Failures, status.Circuit.Threshold,
		status.Concurrency.InFlight, status.Concurrency.Limit,
		status.Cache.Entries, status.Cache.Bytes)
	fmt.Fprintf(stdout, cliText("  编译延迟: P50=%dms | P95=%dms | Max=%dms | <=2s达标=%.1f%% (%d/%d)\n", "  Compile latency: P50=%dms | P95=%dms | Max=%dms | <=2s=%.1f%% (%d/%d)\n"),
		status.Metrics["compile_ms_p50"], status.Metrics["compile_ms_p95"], status.Metrics["compile_ms_max"],
		slaPct, under2s, samples)
	fmt.Fprintf(stdout, cliText(
		"  代理吞吐: 请求=%d | 采用=%d (实省 %d/%d tok, -%.1f%%) | Dry-Run命中=%d (预省 %d) | 缓存命中=%d (块命中=%d) | 前缀保护=%d | 上游错误=%d\n",
		"  Proxy metrics: reqs=%d | adopted=%d (saved %d/%d tok, -%.1f%%) | dry_run_hits=%d (est %d) | cache_hits=%d (chunk=%d) | prefix_protected=%d | upstream_errors=%d\n",
	),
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
		fmt.Fprintf(stdout, cliText("  分角色节省: %s\n", "  Role savings: %s\n"), strings.Join(roleParts, " | "))
	}
	fmt.Fprintf(stdout, cliText(
		"  ROI 账本: 编译消耗=%d tok (%d 次) | 净节省=%+d tok (已回本=%t) | 上游输入=%d tok (缓存读=%d, 缓存写=%d)\n",
		"  ROI ledger: compiler=%d tok (%d calls) | net_saved=%+d tok (break_even=%t) | upstream_prompt=%d tok (cache_read=%d, cache_write=%d)\n",
	),
		status.ROI.CompilerTotalTokens, status.ROI.CompilerCalls,
		status.ROI.NetSavedTokens, status.ROI.BreakEvenReached,
		status.ROI.UpstreamPromptTokens, status.ROI.UpstreamCachedTokens, status.ROI.UpstreamCacheCreationTokens)
	if status.ROI.PricingConfigured {
		multText := "free/inf"
		if status.ROI.ROIMultiple != nil {
			multText = fmt.Sprintf("%.2fx", *status.ROI.ROIMultiple)
		}
		fmt.Fprintf(stdout, cliText(
			"  美元 ROI: 编译成本=$%.6f | 消费毛省=$%.6f | 缓存折省=$%.6f | 净省=$%+.6f (倍数=%s, 回本=%t)\n",
			"  USD ROI: compiler=$%.6f | gross_saved=$%.6f | cache_saved=$%.6f | net=$%+.6f (multiple=%s, break_even=%t)\n",
		),
			status.ROI.CompilerCostUSD, status.ROI.ConsumerGrossSavedUSD,
			status.ROI.UpstreamCacheSavedUSD, status.ROI.NetSavedUSD,
			multText, status.ROI.CostBreakEvenReached)
	}
	fmt.Fprintf(stdout, cliText(
		"  当前策略: dry_run=%t | budget=%s | async_warmup=%t | local_fast=%t | skip_cache_control=%t | compress_dev=%t | compress_tools=%t\n",
		"  Policy: dry_run=%t | budget=%s | async_warmup=%t | local_fast=%t | skip_cache_control=%t | compress_dev=%t | compress_tools=%t\n",
	),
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

// ==================== Subcommand-First CLI Commands & Rich Help ====================

func runCLIVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("version", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel version 不接受额外位置参数", "babel version does not accept positional arguments"), fs.Args())
		return 2
	}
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

func runCLICompletionCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("completion", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("completion", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, cliText("用法: babel completion <bash|zsh|fish|powershell>", "Usage: babel completion <bash|zsh|fish|powershell>"))
		return 2
	}
	script, err := renderCLICompletion(fs.Arg(0))
	if err != nil {
		return writeCLIError(stderr, stdout, false, err.Error())
	}
	fmt.Fprint(stdout, script)
	return 0
}

func runCLIHelp(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printRootHelp(stdout, stderr)
		return 0
	}
	topic := strings.ToLower(strings.TrimSpace(args[0]))
	if topic == "-h" || topic == "--help" || topic == "-help" {
		printRootHelp(stdout, stderr)
		return 0
	}
	if !printSubcommandHelp(topic, stdout, stderr) {
		fmt.Fprintf(stderr, "[Error] %s: %q\n%s\n",
			cliText("未知命令帮助主题", "unknown help topic"),
			args[0],
			cliText("运行 'babel --help' 查看全部命令。", "Run 'babel --help' to see all available commands."),
		)
		return 2
	}
	return 0
}

type helpEntry struct {
	name string
	zh   string
	en   string
}

type helpGroup struct {
	zhTitle string
	enTitle string
	entries []helpEntry
}

func printRootHelp(stdout, stderr io.Writer) {
	ui := newCLIUI(stdout, stderr)
	ver := firstNonEmpty(strings.TrimSpace(version), "dev")
	fmt.Fprintf(stdout, "%s %s — %s\n\n",
		ui.Bold("Babel Compiler"),
		ui.Dim("("+ver+")"),
		cliText("本地透明 LLM 提示词压缩代理与语义编译器", "Transparent local LLM prompt-compression proxy & semantic compiler"),
	)
	fmt.Fprintf(stdout, "%s\n", ui.Bold(cliText("用法:", "Usage:")))
	fmt.Fprintf(stdout, "  babel %s\n", ui.Cyan("[global options] <command> [args]"))
	fmt.Fprintf(stdout, "  babel %s\n\n", ui.Dim("[compile flags] [text | -f <file> | stdin]"))

	groups := []helpGroup{
		{
			zhTitle: "快速开始",
			enTitle: "Quick Start",
			entries: []helpEntry{
				{"init", "交互式（或 --yes）初始化向导：配置上游、策略预设与编译模型", "Interactive or --yes setup wizard for upstreams, preset & compiler"},
				{"serve", "启动本地透明代理与 Web 控制台（默认 127.0.0.1:8080）", "Start local transparent proxy & Web console (default 127.0.0.1:8080)"},
				{"wrap", "自动复用/拉起代理并启动编程 CLI（babel wrap -- claude）", "Run a coding CLI behind Babel proxy (babel wrap -- claude)"},
			},
		},
		{
			zhTitle: "代理与运行态",
			enTitle: "Proxy & Runtime",
			entries: []helpEntry{
				{"status", "查看代理运行状态、指标、ROI 与版本更新提示", "Show running proxy status, metrics, ROI & update notice"},
				{"top", "纯 Go 实时终端驾驶舱：动态查看节省、延迟、僵尸 MCP 与护栏告警（--once 单帧模式）", "Pure-Go live terminal cockpit for savings, latency, zombie MCPs & guardrail alerts (--once)"},
				{"sessions", "查看智能体会话时间线、上下文水位与预计剩余轮次（--range / --json）", "Inspect coding-agent session timelines, context watermarks & turns remaining (--range / --json)"},
				{"rules", "查看、初始化或测试项目级压缩规则（.babelrules.json / .babelignore）", "Inspect, scaffold, or test workspace compression rules (.babelrules.json / .babelignore)"},
				{"report", "导出脱敏成本与节省周报（Markdown / JSON；支持 -o 写盘与离线回退）", "Export redacted savings report (Markdown / JSON; supports -o atomic write & offline fallback)"},
				{"ledger", "查看代理成本与节省账本（别名 stats；支持 --range/--json/--csv 与离线回退）", "Show proxy cost ledger & savings ROI (alias stats; --range/--json/--csv, offline fallback)"},
				{"daemon", "列出或停止本机运行中的 Babel 代理实例（list / stop）", "List or stop running local Babel proxy daemons (list / stop)"},
				{"route", "管理多上游智能路由、跨协议转换与首字节前故障转移规则（list / add / remove / test）", "Manage multi-upstream routes, cross-protocol translation & pre-first-byte failover (list / add / remove / test)"},
				{"guard", "管理防失控护栏（死循环检测、USD 预算）与显式快模型分流（status / set / reset）", "Manage runaway-loop & USD budget guardrails and opt-in fast-tier routing (status / set / reset)"},
				{"mcp-filter", "管理 MCP 工具主动屏蔽与按需动态注入策略（list / block / unblock / mode）", "Manage active MCP tool pruning & dynamic injection policy (list / block / unblock / mode)"},
				{"service", "生成、安装或卸载用户级系统后台服务（print / install / uninstall）", "Print, install, or uninstall OS background service unit"},
			},
		},
		{
			zhTitle: "编程智能体集成",
			enTitle: "Coding Agents",
			entries: []helpEntry{
				{"install", "自动接入 Claude Code / Codex / Gemini / OpenCode 等客户端（支持 --mcp）", "Wire Babel proxy (or --mcp) into Claude/Codex/Gemini/OpenCode"},
				{"uninstall", "恢复客户端原始配置并可选移除 Babel 二进制", "Restore original agent configs & optionally remove Babel binary"},
				{"mcp", "以 stdio JSON-RPC 2.0 模式运行 MCP Server", "Run stdio JSON-RPC 2.0 MCP server for coding agents"},
			},
		},
		{
			zhTitle: "工具与维护",
			enTitle: "Tools & Maintenance",
			entries: []helpEntry{
				{"doctor", "只读体检配置、密钥引用、缓存、代理与版本状态", "Read-only health check for config, keys, cache, proxy & updates"},
				{"analyze", "零 LLM 分析 Token 构成、本地压缩潜力与推荐领域", "Zero-LLM token breakdown, lossless headroom & domain suggestions"},
				{"prewarm", "预编译工作区提示词文件以填充持久化缓存（消除首轮冷启动）", "Precompile workspace prompt files into persistent cache (eliminates Turn-1 cold miss)"},
				{"eval", "运行原文 vs 压缩提示词 A/B 保真对比（支持 --live 上游双臂实测）", "Run Original vs Compiled prompt A/B fidelity eval (--live for 2-arm upstream test)"},
				{"config", "查看或修改配置与方案（show / path / set / profiles / domains）", "Inspect or update config & profiles (show / path / set / profiles / domains)"},
				{"cache", "查看或清空编译与校验缓存（stats / clear）", "Inspect or clear compile & validation caches (stats / clear)"},
				{"upgrade", "检查并自动升级 Babel 到最新版本（别名 update / --update）", "Self-update Babel binary to latest release (alias update / --update)"},
				{"completion", "生成 Shell 自动补全脚本（bash | zsh | fish | powershell）", "Generate shell completion script (bash | zsh | fish | powershell)"},
				{"version", "显示版本号、提交哈希与构建平台（支持 --json）", "Print version, commit & build platform (--json)"},
				{"help", "查看指定子命令的详细用法（babel help <command>）", "Show detailed help for a command (babel help <command>)"},
			},
		},
		{
			zhTitle: "全局选项",
			enTitle: "Global Options",
			entries: []helpEntry{
				{"--config <path>", "指定配置文件路径（优先于 BABEL_CONFIG）", "Use a specific config file (overrides BABEL_CONFIG)"},
				{"--lang <zh|en>", "指定 CLI 显示语言（zh 或 en，优先于 BABEL_LANG）", "Force CLI language (zh or en, overrides BABEL_LANG)"},
				{"--color", "强制开启彩色输出", "Force ANSI color output"},
				{"--no-color", "禁用彩色输出（优先于 --color / FORCE_COLOR）", "Disable ANSI color output (overrides --color / FORCE_COLOR)"},
				{"-v, -V, --version", "显示版本信息后退出", "Show version and exit"},
				{"--update", "等同于 babel upgrade", "Alias for babel upgrade"},
				{"-h, --help", "显示此帮助信息", "Show this help message"},
			},
		},
	}

	for _, g := range groups {
		fmt.Fprintf(stdout, "%s\n", ui.Bold(cliText(g.zhTitle, g.enTitle)+":"))
		for _, e := range g.entries {
			label := fmt.Sprintf("%-19s", e.name)
			if strings.HasPrefix(e.name, "-") {
				fmt.Fprintf(stdout, "  %s  %s\n", ui.Dim(label), cliText(e.zh, e.en))
			} else {
				fmt.Fprintf(stdout, "  %s  %s\n", ui.Cyan(label), cliText(e.zh, e.en))
			}
		}
		fmt.Fprintln(stdout)
	}

	fmt.Fprintf(stdout, "%s\n", ui.Dim(cliText(
		"提示: 运行 'babel help <命令>' 或 'babel <命令> --help' 查看详细说明；兼容全部旧版单横杠编译参数（详见 'babel help compile'）。",
		"Tip: Run 'babel help <command>' or 'babel <command> --help' for details. Legacy compile flags remain supported ('babel help compile').",
	)))
}

func printSubcommandHelp(topic string, stdout, stderr io.Writer) bool {
	ui := newCLIUI(stdout, stderr)
	printTopic := func(usage, zhDesc, enDesc string, lines [][2]string, examples []string) {
		fmt.Fprintf(stdout, "%s  %s\n\n", ui.Bold(usage), cliText(zhDesc, enDesc))
		if len(lines) > 0 {
			fmt.Fprintf(stdout, "%s\n", ui.Bold(cliText("选项 / 子动作:", "Options / Actions:")))
			for _, pair := range lines {
				fmt.Fprintf(stdout, "  %s  %s\n", ui.Cyan(fmt.Sprintf("%-26s", pair[0])), pair[1])
			}
			fmt.Fprintln(stdout)
		}
		if len(examples) > 0 {
			fmt.Fprintf(stdout, "%s\n", ui.Bold(cliText("示例:", "Examples:")))
			for _, ex := range examples {
				fmt.Fprintf(stdout, "  %s\n", ui.Dim(ex))
			}
		}
	}

	switch strings.ToLower(strings.TrimSpace(topic)) {
	case "init":
		printTopic(
			"babel init [flags]",
			"交互式或 --yes 零配置初始化上游地址、策略预设与编译模型。",
			"Interactive or --yes setup wizard for upstreams, strategy preset, and compiler model.",
			[][2]string{
				{"--yes, -y", cliText("非交互模式，接受检测到的默认上游与预设", "Non-interactive mode accepting detected/official defaults")},
				{"--preset <name>", cliText("策略预设：local_only | instant | balanced | custom", "Strategy preset: local_only | instant | balanced | custom")},
				{"--serve <addr>", cliText("默认代理监听地址（默认 127.0.0.1:8080）", "Target proxy address (default 127.0.0.1:8080)")},
				{"--profile <name>", cliText("要写入的配置方案名称（默认当前激活方案或 default）", "Profile name to update (default: active profile or \"default\")")},
				{"--upstream-anthropic <url>", cliText("Anthropic 上游地址", "Anthropic upstream base URL")},
				{"--upstream-openai <url>", cliText("OpenAI 上游地址", "OpenAI upstream base URL")},
				{"--upstream-gemini <url>", cliText("Gemini 上游地址", "Gemini upstream base URL")},
				{"--compiler-url <url>", cliText("编译器模型请求地址", "Compiler model endpoint URL")},
				{"--compiler-model <name>", cliText("编译器模型名称", "Compiler model name")},
				{"--compiler-key <key>", cliText("编译器 API Key 或 env:VAR_NAME 引用", "Compiler API key or env:VAR_NAME reference")},
				{"--skip-probe", cliText("跳过编译器连通性探测", "Skip compiler connectivity probe")},
				{"--json", cliText("以 JSON 格式输出结果", "Output machine-readable JSON")},
			},
			[]string{"babel init", "babel init --yes --preset local_only", "babel init --yes --preset instant"},
		)
		return true
	case "serve":
		printTopic(
			"babel serve [host:port] [flags]",
			"启动本地透明代理与 Web 控制台服务。",
			"Start the local transparent proxy and embedded Web console.",
			[][2]string{
				{"--addr <host:port>", cliText("监听地址（默认 127.0.0.1:8080 或 BABEL_SERVE_ADDR）", "Listen address (default 127.0.0.1:8080 or BABEL_SERVE_ADDR)")},
				{"--lan", cliText("开启局域网监听（0.0.0.0:<port>）", "Listen on LAN (0.0.0.0:<port>)")},
				{"--open, --app", cliText("启动后自动在浏览器打开 Web 控制台", "Open the Web console in your browser automatically")},
				{"--dry-run", cliText("以 Dry-Run 观察模式启动（仅测算节省，原样转发）", "Start in Dry-Run observation mode (forward unchanged)")},
				{"--passthrough", cliText("以 Passthrough 透传模式启动（零改写）", "Start in Passthrough mode (zero prompt rewrites)")},
				{"--profile <name>", cliText("指定会话生效的模型配置方案", "Use a specific saved profile for this session")},
				{"--preset <name>", cliText("指定会话策略预设：local_only | instant | balanced | custom", "Session strategy preset: local_only | instant | balanced | custom")},
				{"-q, --quiet", cliText("静默终端流水线日志", "Silence per-request terminal logs")},
			},
			[]string{"babel serve", "babel serve 127.0.0.1:8081 --dry-run", "babel serve --lan --preset local_only"},
		)
		return true
	case "status":
		printTopic(
			"babel status [-serve addr] [--json]",
			"查看本地代理实例运行状态、指标、ROI 与缓存版本更新提示。",
			"Show running local proxy daemons, metrics, ROI summary, and cached update status.",
			[][2]string{
				{"-serve <addr>", cliText("指定目标代理地址（默认 127.0.0.1:8080）", "Target proxy address (default 127.0.0.1:8080)")},
				{"--json", cliText("输出 JSON 结构化状态", "Output structured JSON")},
			},
			[]string{"babel status", "babel status --json"},
		)
		return true
	case "ledger", "stats":
		printTopic(
			"babel ledger [--range 1h|24h|7d] [--serve addr] [--json | --csv]",
			"查看代理成本账本、Token 实际节省、净美元 ROI、Top 客户端/模型/协议与未压缩原因分布（别名: babel stats；代理离线时自动只读回退到本地账本）。",
			"Inspect proxy cost ledger, actual token savings, net USD ROI, top clients/models/protocols, and why-not-compressed breakdown (alias: babel stats; falls back read-only to local ledger file when proxy is offline).",
			[][2]string{
				{"--range <1h|24h|7d>", cliText("统计时间窗口（默认 24h）", "Time window (default 24h)")},
				{"--serve <addr>", cliText("本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)")},
				{"--json", cliText("输出与 /api/ledger 对齐的结构化 JSON", "Output structured JSON matching /api/ledger")},
				{"--csv", cliText("输出带 UTF-8 BOM 与公式注入防护的 CSV", "Output UTF-8 BOM CSV with formula-injection protection")},
			},
			[]string{"babel ledger", "babel stats --range 7d", "babel ledger --json", "babel ledger --range 1h --csv > ledger.csv"},
		)
		return true
	case "daemon", "daemons":
		printTopic(
			"babel daemon [list | stop <pid|addr|all>] [--json]",
			"管理本机运行中的 Babel 代理守护进程并检测版本漂移。",
			"List or stop running local Babel proxy daemons and inspect version drift.",
			[][2]string{
				{"list", cliText("列出所有存活的本地 Babel 代理进程（默认动作）", "List all live local Babel proxy daemons (default)")},
				{"stop [target]", cliText("优雅停止指定 PID、地址或 all 代理进程", "Gracefully stop matching PID, address, or all daemons")},
				{"--json", cliText("输出 JSON 列表", "Output JSON")},
			},
			[]string{"babel daemon", "babel daemon list --json", "babel daemon stop all"},
		)
		return true
	case "install":
		printTopic(
			"babel install [flags]",
			"自动将 Babel 透明代理（或 --mcp）可逆地接入本机编程智能体客户端。",
			"Reversibly wire Babel proxy (or --mcp) into detected coding agents.",
			[][2]string{
				{"--target <id,...|auto|all>", cliText("目标客户端：claude, codex, gemini, opencode, shell, cursor", "Targets: claude, codex, gemini, opencode, shell, cursor")},
				{"--mcp", cliText("同时注册 babel mcp 服务器配置", "Also register babel mcp server entry")},
				{"--proxy-only", cliText("仅配置透明代理地址，不注册 MCP", "Wire proxy base URL only")},
				{"--print-config <id>", cliText("仅输出配置片段到 stdout，不写入磁盘", "Print config snippet to stdout without touching disk")},
				{"--refresh", cliText("仅刷新已接入目标的配置", "Refresh already-configured targets only")},
				{"--serve <addr>", cliText("代理地址（默认 127.0.0.1:8080）", "Proxy address (default 127.0.0.1:8080)")},
				{"--yes, -y", cliText("非交互确认", "Non-interactive confirmation")},
				{"--json", cliText("输出 JSON 结果", "Output JSON")},
			},
			[]string{"babel install", "babel install --target claude,codex --yes", "babel install --print-config claude"},
		)
		return true
	case "uninstall":
		printTopic(
			"babel uninstall [flags]",
			"恢复编程智能体原始上游配置、清理标记块，并可选卸载 Babel 二进制。",
			"Restore original agent configs, strip Babel blocks, and optionally remove the binary.",
			[][2]string{
				{"--target <id,...|all>", cliText("指定要卸载恢复的客户端（默认 all）", "Targets to restore (default all)")},
				{"--keep-cli", cliText("保留 babel 二进制，仅撤销客户端接入", "Keep the babel binary; only undo agent wiring")},
				{"--yes, -y", cliText("非交互确认", "Non-interactive confirmation")},
				{"--json", cliText("输出 JSON 结果", "Output JSON")},
			},
			[]string{"babel uninstall --keep-cli", "babel uninstall --yes"},
		)
		return true
	case "upgrade", "update":
		printTopic(
			"babel upgrade [version] [flags]",
			"检查并从 GitHub Releases 自动下载、校验 SHA256 并原子升级 Babel。",
			"Check for updates and self-update Babel with SHA256 verification and atomic swap.",
			[][2]string{
				{"--check", cliText("仅检查是否有新版本，不执行下载替换", "Check for a newer release without installing")},
				{"-f, --force", cliText("强制重新安装或覆盖当前版本", "Force reinstall even if already up to date")},
				{"--no-refresh", cliText("升级后跳过已接入客户端配置刷新", "Skip post-upgrade install --refresh")},
				{"--json", cliText("输出 JSON 结果", "Output JSON")},
			},
			[]string{"babel upgrade --check", "babel upgrade", "babel --update"},
		)
		return true
	case "config":
		printTopic(
			"babel config <show|path|set|profiles|domains> [flags]",
			"查看或修改 Babel 配置文件、模型方案与领域表达库。",
			"Inspect or modify Babel config, saved profiles, and loaded domain packs.",
			[][2]string{
				{"show [--profile P] [--json]", cliText("查看当前生效配置文件与方案摘要（密钥脱敏）", "Show resolved config path and active profile (keys masked)")},
				{"path [--json]", cliText("打印当前生效配置文件路径", "Print resolved config file path")},
				{"set [flags]", cliText("更新并保存方案字段（--profile/--base-url/--api-key/--model/--preset/--upstream-*）", "Update and save profile fields (--profile/--base-url/--api-key/--model/--preset/--upstream-*)")},
				{"profiles [--json]", cliText("列出所有已保存模型配置方案", "List all saved model profiles")},
				{"domains [--json]", cliText("列出所有已加载的领域表达库", "List all loaded domain packs")},
			},
			[]string{
				"babel config path",
				"babel config show --json",
				"babel config set --profile main --model deepseek-chat --upstream-anthropic https://api.anthropic.com",
				"babel config profiles",
			},
		)
		return true
	case "cache":
		printTopic(
			"babel cache <stats|clear> [flags]",
			"查看编译/校验磁盘缓存统计或清空全部运行期缓存。",
			"Inspect disk cache statistics or clear runtime compile and validation caches.",
			[][2]string{
				{"stats [--json]", cliText("只读查看编译缓存与校验缓存路径、体积与条目数（默认）", "Read-only cache path, size, and entry stats (default)")},
				{"clear [--json] [-q]", cliText("清空磁盘编译缓存、内存校验缓存与负缓存", "Clear disk compile cache, validation cache, and negative cache")},
			},
			[]string{"babel cache stats", "babel cache clear --json"},
		)
		return true
	case "wrap":
		printTopic(
			"babel wrap [proxy flags] -- <command> [args...]",
			"自动复用已有代理或拉起临时代理，并注入 *_BASE_URL 运行目标 CLI。",
			"Reuse a running proxy or launch an ephemeral one and execute a CLI behind Babel.",
			[][2]string{
				{"-serve <addr>", cliText("指定已有代理地址（默认 127.0.0.1:8080）", "Target running proxy address (default 127.0.0.1:8080)")},
				{"-profile <name>", cliText("临时代理使用的模型方案", "Profile for ephemeral proxy")},
				{"--preset <name>", cliText("临时代理策略预设：local_only | instant | balanced（启动隔离临时代理）", "Strategy preset for ephemeral proxy: local_only | instant | balanced (forces isolated ephemeral proxy)")},
				{"--tool-result-distill <m>", cliText("历史工具输出蒸馏模式：off | epoch | aggressive（启动隔离临时代理）", "Historical tool-result distillation: off | epoch | aggressive (forces isolated ephemeral proxy)")},
				{"-dry-run", cliText("以 Dry-Run 模式运行临时代理", "Start ephemeral proxy in Dry-Run mode")},
			},
			[]string{
				"babel wrap -- claude",
				"babel wrap --preset local_only --tool-result-distill off -- claude",
				"babel wrap -serve 127.0.0.1:8081 -- codex",
			},
		)
		return true
	case "doctor":
		printTopic(
			"babel doctor [-profile P] [-serve addr] [-probe] [-json]",
			"只读诊断配置、密钥引用、思考开关、上游路由、缓存、运行代理、版本更新与进程漂移。",
			"Read-only diagnostics for config, credentials, upstreams, caches, proxy, updates, and daemon drift.",
			[][2]string{
				{"-profile <name>", cliText("指定待体检方案", "Profile to inspect")},
				{"-serve <addr>", cliText("探测指定代理地址", "Probe a specific local proxy address")},
				{"-probe", cliText("发送最小 1-token 编译模型探测请求", "Run a minimal live compiler probe")},
				{"-json", cliText("输出结构化 JSON 体检报告", "Output structured JSON report")},
			},
			[]string{"babel doctor", "babel doctor -probe -json"},
		)
		return true
	case "analyze":
		printTopic(
			"babel analyze [-f file | -glob pattern] [-encoding enc] [-profile P] [-json]",
			"零 LLM / 零密钥离线分析提示词 Token 构成、本地压缩潜力与推荐领域。",
			"Zero-LLM offline analysis of token composition, lossless headroom, and domain packs.",
			[][2]string{
				{"-f <file>", cliText("分析指定文件", "Analyze a file")},
				{"-glob <pattern>", cliText("批量分析匹配文件", "Analyze files matching glob")},
				{"-encoding <enc>", cliText("计数编码：estimate | cl100k_base | o200k_base", "Token encoding: estimate | cl100k_base | o200k_base")},
				{"-profile <name>", cliText("可选配置方案名称（继承编码与美元单价，无需 API Key）", "Optional profile name (inherits encoding and USD pricing; no API key required)")},
				{"-json", cliText("输出 JSON 报告", "Output JSON report")},
			},
			[]string{"babel analyze -f prompt.md", "babel analyze -glob 'prompts/**/*.md' -json"},
		)
		return true
	case "prewarm":
		printTopic(
			"babel prewarm [files...] [flags]",
			"预编译工作区提示词文件并写入持久化磁盘缓存，消除代理首轮冷透传。",
			"Precompile workspace prompt files into the persistent compile cache to eliminate Turn-1 cold passthrough.",
			[][2]string{
				{"--profile <name>", cliText("指定编译配置方案名称", "Compiler profile name")},
				{"--domain <name>", cliText("领域（如 code、general、auto、coding-agent；默认 auto）", "Domain(s): code, general, auto, coding-agent (default: auto)")},
				{"--dry-run", cliText("仅扫描文件与检查缓存状态，不调用编译模型", "Discover files and inspect cache hits without calling LLM")},
				{"--max-files <N>", cliText("最多处理文件数（默认 16，上限 128）", "Maximum files to process (default 16, max 128)")},
				{"--json", cliText("输出结构化 JSON 摘要", "Output structured JSON summary")},
			},
			[]string{
				"babel prewarm",
				"babel prewarm --dry-run --json",
				"babel prewarm --domain code AGENTS.md CLAUDE.md",
			},
		)
		return true
	case "eval":
		printTopic(
			"babel eval [--live] --file <prompt.md> [--question <q>] [flags]",
			"运行原文与压缩后提示词的 A/B 保真对比（--live 模式向 Role-1 上游发双臂独立请求，绝不借用编译模型 Key）。",
			"Run Original vs Compiled A/B fidelity comparison (--live sends two independent Role-1 upstream requests; never borrows compiler key).",
			[][2]string{
				{"--live", cliText("向上游发送原文/压缩双臂请求，测算回复重合度与净美元差额", "Run live 2-arm upstream comparison and compute overlap & net USD delta")},
				{"--file, -f <path>", cliText("待评估提示词文件路径（也可通过管道传入 stdin）", "Prompt file to evaluate (or pipe stdin)")},
				{"--question, -q <text>", cliText("同时发给原文臂与压缩臂的测试问题", "Question sent to both Original and Compiled arms")},
				{"--profile <name>", cliText("指定 Role-2 编译方案名称", "Role-2 compiler profile name")},
				{"--domain <name>", cliText("领域（如 code、general、auto）", "Domain(s): code, general, auto")},
				{"--upstream-protocol <p>", cliText("Role-1 上游协议：openai | anthropic | gemini", "Role-1 upstream protocol: openai | anthropic | gemini")},
				{"--upstream-url <url>", cliText("Role-1 上游地址覆盖", "Role-1 upstream base URL override")},
				{"--upstream-model <m>", cliText("Role-1 上游模型名称", "Role-1 upstream model name")},
				{"--upstream-key-env <VAR>", cliText("读取 Role-1 上游 Key 的环境变量名（默认 BABEL_EVAL_UPSTREAM_KEY）", "Env var name holding Role-1 upstream key (default BABEL_EVAL_UPSTREAM_KEY)")},
				{"--json", cliText("输出结构化 JSON 对比结果", "Output structured JSON result")},
			},
			[]string{
				"babel eval --file CLAUDE.md --json",
				"BABEL_EVAL_UPSTREAM_KEY=$OPENAI_API_KEY babel eval --live --file CLAUDE.md --question 'List all forbidden git commands'",
			},
		)
		return true
	case "service":
		printTopic(
			"babel service <print|install|uninstall> [flags]",
			"生成、安装或卸载用户级系统后台代理服务（launchd / systemd / Task Scheduler）。",
			"Print, install, or uninstall a user-level OS background proxy service.",
			[][2]string{
				{"print", cliText("仅打印服务单元内容，不写盘", "Print generated unit file without writing")},
				{"install", cliText("写入用户级后台服务单元并给出启用命令", "Write user-level background service unit")},
				{"uninstall", cliText("移除用户级后台服务单元", "Remove installed user-level service unit")},
				{"-serve <addr>", cliText("服务监听地址（默认 127.0.0.1:8080；可设为 0.0.0.0:18080 开启局域网访问）", "Listen address (default 127.0.0.1:8080; use 0.0.0.0:18080 for LAN)")},
				{"-profile <name>", cliText("默认使用的模型配置方案名称", "Optional default model profile name")},
				{"-dry-run", cliText("以 Dry-Run 观察模式启动透明代理", "Start proxy in Dry-Run observation mode")},
				{"-compile-budget <dur>", cliText("单请求编译预算（如 5s / 10s / off）", "Per-request compile budget (e.g. 5s / 10s / off)")},
				{"-proxy-domains <list>", cliText("透明代理默认领域（auto / coding-agent / off）", "Default proxy domains (auto, coding-agent, or off)")},
				{"-tool-result-keep <n>", cliText("历史工具输出保留最近未压缩轮次（0..20）", "Recent tool-result turns to keep uncompressed (0..20)")},
				{"-upstream-* <url>", cliText("可选上游基址（-upstream-url / -openai / -anthropic / -gemini）", "Optional upstream base URL (-upstream-url / -openai / -anthropic / -gemini)")},
				{"-os <target>", cliText("目标系统：darwin | linux | windows", "Target OS: darwin | linux | windows")},
				{"-bin <path>", cliText("指定 babel 可执行文件路径", "Optional path to babel executable")},
				{"-home <dir>", cliText("覆盖用户主目录路径", "Optional user home directory override")},
			},
			[]string{"babel service print", "babel service install -serve 127.0.0.1:8080 -profile main"},
		)
		return true
	case "mcp":
		printTopic(
			"babel mcp [-profile P] [-strategy auto|local|local_fast|deep] [-timeout 60s] [--stdio]",
			"以 stdio JSON-RPC 2.0 模式运行 MCP Server，向编程智能体暴露编译/分析/验证/状态工具。",
			"Run the stdio JSON-RPC 2.0 MCP server exposing compile, analyze, validate, and proxy status tools.",
			[][2]string{
				{"-profile <name>", cliText("指定默认编译配置方案", "Default profile for MCP compile/validate calls")},
				{"-strategy <mode>", cliText("编译策略：auto | local | local_fast | deep", "Compile strategy: auto | local | local_fast | deep")},
				{"-timeout <dur>", cliText("单次工具调用默认超时上限（默认 60s，上限 10m）", "Default per-call timeout for MCP compile/validate tools (default 60s, max 10m)")},
				{"--stdio", cliText("强制以 stdio 模式启动（跳过交互 TTY 引导提示）", "Force stdio mode even on interactive TTY")},
			},
			[]string{"babel mcp", "babel mcp -profile main -timeout 60s", "babel install --mcp --target claude"},
		)
		return true
	case "mcp-filter":
		printTopic(
			"babel mcp-filter <list|block|unblock|mode> [args] [flags]",
			"配置 MCP 僵尸工具主动屏蔽规则与按需动态工具注入模式（local_only / passthrough 下严格停用，始终保留 builtin 与历史已调用工具）。",
			"Configure active MCP tool pruning and dynamic just-in-time tool injection (no-op in local_only/passthrough; always pins builtin & already-called tools).",
			[][2]string{
				{"list [--profile p] [--json]", cliText("查看当前配置方案的 MCP 过滤与动态注入策略", "Inspect active MCP filter & dynamic injection policy")},
				{"block <server> [--profile p]", cliText("屏蔽指定 MCP 服务（禁止屏蔽 builtin）", "Block an MCP server namespace (cannot block builtin)")},
				{"unblock <server> [--profile p]", cliText("解除指定 MCP 服务屏蔽", "Unblock a previously blocked MCP server")},
				{"mode <off|monotonic|per_turn>", cliText("设置动态注入模式（支持 --max-tools 4..200，默认 24）", "Set dynamic mode: off | monotonic | per_turn (supports --max-tools 4..200, default 24)")},
			},
			[]string{
				"babel mcp-filter list --json",
				"babel mcp-filter block mcp__playwright",
				"babel mcp-filter unblock mcp__playwright",
				"babel mcp-filter mode monotonic --max-tools 24",
			},
		)
		return true
	case "completion":
		printTopic(
			"babel completion <bash|zsh|fish|powershell>",
			"输出指定 Shell 的上下文感知自动补全脚本（bash | zsh | fish | powershell）。",
			"Generate context-aware shell completion script (bash | zsh | fish | powershell).",
			[][2]string{
				{"bash", cliText("输出 Bash 补全脚本", "Bash completion script")},
				{"zsh", cliText("输出 Zsh 补全脚本", "Zsh completion script")},
				{"fish", cliText("输出 Fish 补全脚本", "Fish completion script")},
				{"powershell", cliText("输出 PowerShell 补全脚本", "PowerShell completion script")},
			},
			[]string{"babel completion zsh > ~/.zsh/completions/_babel", "eval \"$(babel completion bash)\""},
		)
		return true
	case "route":
		printTopic(
			"babel route <list|add|remove|test> [flags]",
			"管理多上游模型路由、跨协议流式转换（--target-protocol）与首字节前故障转移规则（不借用编译模型密钥）。",
			"Manage multi-upstream model routing rules, cross-protocol streaming translation (--target-protocol) & pre-first-byte failover (never borrows compiler key).",
			[][2]string{
				{"list [--profile p] [--json]", cliText("列出当前配置方案的全部上游路由（密钥已脱敏）", "List saved upstream routes for the profile (keys redacted)")},
				{"add --name n --protocol p --model glob --url u", cliText("新增路由规则（支持 --target-protocol openai|anthropic|gemini、--fallback 重复指定、--api-key env:VAR、--model-rewrite）", "Add route (--target-protocol openai|anthropic|gemini, repeatable --fallback, --api-key env:VAR, --model-rewrite)")},
				{"remove <id-or-name>", cliText("按 ID 或名称移除指定路由规则", "Remove a route by ID or name")},
				{"test --protocol p --model m [--json]", cliText("离线模拟路由匹配并预览主备目标链", "Dry-run route matching and preview primary/fallback chain")},
			},
			[]string{
				"babel route list --json",
				"babel route add --name claude-to-ds --protocol anthropic --model 'claude-*' --url https://api.deepseek.com/v1 --target-protocol openai --model-rewrite deepseek-chat --api-key env:DEEPSEEK_API_KEY",
				"babel route test --protocol anthropic --model claude-sonnet-4 --json",
				"babel route remove claude-to-ds",
			},
		)
		return true
	case "guard":
		printGuardUsage(stdout)
		return true
	case "top":
		printTopic(
			"babel top [--serve host:port] [--range 1h|24h|7d] [--interval 1s] [--once] [--no-color]",
			"零外部依赖纯 Go 终端实时驾驶舱：展示实时节省、延迟、活跃会话水位、僵尸 MCP 热点、护栏花费/告警与最近请求，支持按键切换窗口与代理模式。",
			"Zero-dependency pure-Go terminal cockpit showing live savings, latency, session watermarks, zombie MCPs, guardrail spend/alerts, and recent requests.",
			[][2]string{
				{"--serve <host:port>", cliText("本地环回代理地址（默认 BABEL_SERVE_ADDR 或 127.0.0.1:8080）", "Loopback proxy address (default BABEL_SERVE_ADDR or 127.0.0.1:8080)")},
				{"--range <1h|24h|7d>", cliText("初始统计窗口（默认 24h）", "Initial stats window (default 24h)")},
				{"--interval <dur>", cliText("刷新周期（默认 1s，最小 250ms）", "Refresh interval (default 1s, min 250ms)")},
				{"--once", cliText("渲染单帧后立即退出（适合脚本与 CI）", "Render a single frame and exit 0 (great for scripts/CI)")},
				{"--no-color", cliText("禁用 ANSI 颜色输出", "Disable ANSI colors")},
			},
			[]string{"babel top", "babel top --once --no-color", "babel top --serve 127.0.0.1:8081 --range 1h"},
		)
		return true
	case "sessions":
		printTopic(
			"babel sessions [--range 1h|24h|7d] [--serve host:port] [--json]",
			"查看按隐私安全会话指纹聚合的智能体会话时间线、上下文窗口水位、预计剩余轮次、缓存命中率与快模型分流占比。",
			"Inspect coding-agent session timelines, context window utilization, estimated turns remaining, cache hit rate, and fast-tier share.",
			[][2]string{
				{"--range <1h|24h|7d>", cliText("统计窗口（默认 24h）", "Time window (default 24h)")},
				{"--serve <host:port>", cliText("本地环回代理地址（默认 127.0.0.1:8080）", "Loopback proxy address (default 127.0.0.1:8080)")},
				{"--json", cliText("输出与 /api/sessions 对齐的 JSON", "Output JSON matching /api/sessions")},
			},
			[]string{"babel sessions", "babel sessions --range 1h", "babel sessions --json"},
		)
		return true
	case "rules":
		printTopic(
			"babel rules <show|init|test> [flags]",
			"管理项目工作区声明式压缩规则（.babelrules.json 与 .babelignore），按路径、工具名或角色控制原文保留、跳过蒸馏、骨架或激进折叠。",
			"Manage workspace declarative compression rules (.babelrules.json & .babelignore) by path, tool, or role.",
			[][2]string{
				{"show [--dir path] [--json]", cliText("查看当前工作区已加载的规则与忽略模式", "Inspect loaded rules & ignore patterns in workspace")},
				{"init [--dir path] [--force]", cliText("原子生成示例 .babelrules.json 与 .babelignore", "Atomically scaffold starter .babelrules.json & .babelignore")},
				{"test --path p [--tool t] [--role r]", cliText("测试指定文件/工具/角色命中的规则与生效动作", "Evaluate which rule matches a path, tool, or role")},
			},
			[]string{"babel rules show", "babel rules init", "babel rules test --path migrations/001.sql --tool read_file --json"},
		)
		return true
	case "report":
		printTopic(
			"babel report [--range 7d|24h|1h] [--format md|json] [-o file] [--serve host:port]",
			"导出 100% 密钥/用户名/原始提示词脱敏的成本与节省周报（支持在线查询与离线回退，适合团队分享）。",
			"Export a 100% secret- and PII-redacted savings & ROI report in Markdown or JSON (live proxy with offline fallback).",
			[][2]string{
				{"--range <7d|24h|1h>", cliText("统计窗口（默认 7d）", "Report window (default 7d)")},
				{"--format <md|json>", cliText("输出格式：md 或 json（默认 md）", "Output format: md or json (default md)")},
				{"-o <file>", cliText("原子写入指定文件（权限 0600，拒绝符号链接）", "Atomically write to file (mode 0600, symlink-rejected)")},
				{"--serve <host:port>", cliText("本地环回代理地址（默认 127.0.0.1:8080）", "Loopback proxy address (default 127.0.0.1:8080)")},
			},
			[]string{"babel report", "babel report --range 7d -o weekly-savings.md", "babel report --format json"},
		)
		return true
	case "xray":
		printTopic(
			"babel xray [--range 1h|24h|7d] [--serve host:port] [--json]",
			"查看上下文 Token 构成、MCP 僵尸工具榜、重复读文件热点与减脂建议。",
			"Inspect context token composition, zombie MCP tool servers, repeated file-read hotspots, and savings tips.",
			[][2]string{
				{"--range <1h|24h|7d>", cliText("统计时间窗口（默认 24h）", "Time range window (default 24h)")},
				{"--serve <host:port>", cliText("本地代理地址（默认 127.0.0.1:8080，离线自动回退快照）", "Loopback proxy address (default 127.0.0.1:8080; offline snapshot fallback)")},
				{"--json", cliText("输出与 /api/xray 对齐的 JSON 报告", "Output JSON report matching /api/xray")},
			},
			[]string{"babel xray", "babel xray --range 7d", "babel xray --json"},
		)
		return true
	case "statusline":
		printTopic(
			"babel statusline [--format claude|shell|json] [--range 1h|24h|7d] [--serve host:port]",
			"毫秒级输出实时省下 Token/金额的状态栏片段（适用于 Claude Code statusLine 与 Shell Prompt）。",
			"Sub-15ms live savings statusline snippet for Claude Code statusLine and shell prompts.",
			[][2]string{
				{"--format <claude|shell|json>", cliText("输出格式（默认 shell；Claude Code 接入请用 claude）", "Output format (default shell; use claude for Claude Code statusLine)")},
				{"--range <1h|24h|7d>", cliText("统计窗口（默认 24h）", "Range window (default 24h)")},
				{"--serve <host:port>", cliText("本地代理地址（默认 127.0.0.1:8080，绝不阻塞退出码恒为 0）", "Loopback proxy address (default 127.0.0.1:8080; never blocks, always exits 0)")},
			},
			[]string{"babel statusline --format claude", "babel install --target claude --statusline"},
		)
		return true
	case "version":
		printTopic(
			"babel version [--json]",
			"打印当前 Babel 版本号、提交哈希与运行平台信息。",
			"Print Babel version, commit hash, and platform metadata.",
			[][2]string{
				{"--json", cliText("输出 JSON 格式版本信息", "Output version metadata as JSON")},
			},
			[]string{"babel version", "babel version --json", "babel -V"},
		)
		return true
	case "help":
		printTopic(
			"babel help [command]",
			"查看 Babel 总体帮助或指定子命令的详细用法说明。",
			"Show top-level Babel help or detailed usage for a specific subcommand.",
			[][2]string{
				{"<command>", cliText("任意子命令名（如 init、serve、doctor、wrap、compile）", "Any subcommand name (e.g. init, serve, doctor, wrap, compile)")},
			},
			[]string{"babel help", "babel help serve", "babel help doctor", "babel help compile"},
		)
		return true
	case "compile", "flags":
		printTopic(
			"babel [legacy compile flags] [text | -f <file> | stdin]",
			"单条或批量提示词语义编译与门禁校验（保留全部旧版单横杠参数兼容）。",
			"Compile and validate prompts via CLI flags (full legacy single-dash flag compatibility).",
			[][2]string{
				{"-f <file>", cliText("从文件读取输入原文", "Read input prompt from file")},
				{"-o <file>", cliText("将编译结果原子写入目标文件", "Atomically write compiled output to file")},
				{"-glob <pat> -out-dir <dir>", cliText("递归批量编译匹配文件并保持目录结构", "Batch compile files matching glob into output directory")},
				{"-strategy <mode>", cliText("编译策略：auto | local / local_fast | deep", "Strategy: auto | local / local_fast | deep")},
				{"-v / -gate", cliText("开启语义对照审计 / 严格门禁（失败退出非零）", "Enable semantic audit / strict gate (non-zero on failure)")},
				{"-validate-candidate <file>", cliText("对既有候选文件执行独立门禁校验", "Validate an existing candidate file without regenerating")},
				{"-diff", cliText("在 stderr 输出紧凑行级对照 diff", "Print compact unified line diff to stderr")},
				{"-save-config / -probe", cliText("保存配置方案 / 探测模型连通性", "Save config profile / probe compiler endpoint")},
				{"-serve / -lan / -app", cliText("旧版代理服务启动参数（推荐改用 babel serve）", "Legacy server launch flags (prefer babel serve)")},
				{"-proxy-status / -list-profiles", cliText("旧版状态查询与方案列表参数", "Legacy proxy status & profile listing flags")},
				{"-completion <shell>", cliText("旧版补全参数：bash | zsh | fish | powershell", "Legacy completion flag: bash | zsh | fish | powershell")},
				{"-json / -q", cliText("JSON 输出 / 静默模式", "JSON output / quiet mode")},
			},
			[]string{
				"babel -f prompt.md -strategy local -o prompt.babel.txt",
				"babel -glob 'prompts/**/*.md' -out-dir dist -gate",
			},
		)
		return true
	default:
		return false
	}
}

type cliServePlan struct {
	opts        serverStartOpts
	passthrough bool
	preset      string
}

var cliServeRunner = executeCLIServePlan

// reorderFlagsBeforePositionals allows Go's flag.FlagSet to parse flags placed
// after positional arguments (e.g. `babel serve 127.0.0.1:8081 --dry-run`).
func reorderFlagsBeforePositionals(args []string, valueFlags map[string]bool) []string {
	var flags, positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flags = append(flags, arg)
			if !strings.Contains(arg, "=") {
				name := strings.TrimLeft(arg, "-")
				if valueFlags[name] && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	return append(flags, positionals...)
}

func runCLIServe(args []string, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"addr": true, "profile": true, "preset": true,
		"upstream-url": true, "upstream-openai": true, "upstream-anthropic": true, "upstream-gemini": true,
		"compile-budget": true, "proxy-domains": true, "tool-result-keep": true, "reasoning-effort": true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	addrFlag := fs.String("addr", "", "listen address")
	lanFlag := fs.Bool("lan", false, "LAN listen mode")
	openFlag := fs.Bool("open", false, "open browser")
	appFlag := fs.Bool("app", false, "desktop app mode (open browser)")
	dryRunFlag := fs.Bool("dry-run", false, "dry-run mode")
	passthroughFlag := fs.Bool("passthrough", false, "passthrough mode")
	profileFlag := fs.String("profile", "", "profile name")
	presetFlag := fs.String("preset", "", "strategy preset")
	quietFlag := fs.Bool("quiet", false, "quiet logs")
	qFlag := fs.Bool("q", false, "quiet logs")
	upstreamURL := fs.String("upstream-url", "", "default upstream URL")
	upstreamOpenAI := fs.String("upstream-openai", "", "OpenAI upstream URL")
	upstreamAnthropic := fs.String("upstream-anthropic", "", "Anthropic upstream URL")
	upstreamGemini := fs.String("upstream-gemini", "", "Gemini upstream URL")
	disableThinking := fs.Bool("disable-thinking", false, "disable thinking")
	reasoningEffort := fs.String("reasoning-effort", "", "reasoning effort")
	compileBudget := fs.String("compile-budget", "", "compile budget")
	asyncWarmup := fs.Bool("async-warmup", true, "async warmup")
	localFast := fs.Bool("local-fast", true, "local fast path")
	skipCacheControl := fs.Bool("skip-cache-control", true, "skip cache control")
	compressDev := fs.Bool("compress-developer", false, "compress developer messages")
	compressTools := fs.Bool("compress-tool-results", true, "compress tool results")
	proxyDomains := fs.String("proxy-domains", "", "default proxy domains")
	toolResultKeep := fs.Int("tool-result-keep", 2, "recent tool results to keep")
	watchPrewarmFlag := fs.Bool("watch-prewarm", false, "watch workspace prompt files and auto-prewarm cache")

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("serve", stdout, stderr)
			return 0
		}
		return 2
	}

	var (
		addrSet           bool
		dryRunSet         bool
		upstreamURLPtr    *string
		upstreamOpenAIPtr *string
		upstreamAnthPtr   *string
		upstreamGeminiPtr *string
		disableThinkPtr   *bool
		reasonPtr         *string
		budgetPtr         *string
		asyncPtr          *bool
		localFastPtr      *bool
		skipCachePtr      *bool
		compressDevPtr    *bool
		compressToolsPtr  *bool
		domainsPtr        *string
		toolKeepPtr       *int
	)
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "addr":
			addrSet = true
		case "dry-run":
			dryRunSet = true
		case "upstream-url":
			upstreamURLPtr = upstreamURL
		case "upstream-openai":
			upstreamOpenAIPtr = upstreamOpenAI
		case "upstream-anthropic":
			upstreamAnthPtr = upstreamAnthropic
		case "upstream-gemini":
			upstreamGeminiPtr = upstreamGemini
		case "disable-thinking":
			disableThinkPtr = disableThinking
		case "reasoning-effort":
			reasonPtr = reasoningEffort
		case "compile-budget":
			budgetPtr = compileBudget
		case "async-warmup":
			asyncPtr = asyncWarmup
		case "local-fast":
			localFastPtr = localFast
		case "skip-cache-control":
			skipCachePtr = skipCacheControl
		case "compress-developer":
			compressDevPtr = compressDev
		case "compress-tool-results":
			compressToolsPtr = compressTools
		case "proxy-domains":
			domainsPtr = proxyDomains
		case "tool-result-keep":
			toolKeepPtr = toolResultKeep
		}
	})

	if fs.NArg() > 1 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel serve 最多接受一个位置地址参数 [host:port]", "babel serve accepts at most one positional [host:port] argument"), fs.Args())
		return 2
	}
	if fs.NArg() == 1 && addrSet {
		fmt.Fprintln(stderr, "[Error] "+cliText("不能同时指定 --addr 与位置参数 [host:port]", "cannot specify both --addr and positional [host:port]"))
		return 2
	}
	if *dryRunFlag && *passthroughFlag {
		fmt.Fprintln(stderr, "[Error] "+cliText("--dry-run 与 --passthrough 不能同时开启", "--dry-run and --passthrough are mutually exclusive"))
		return 2
	}

	preset := strings.TrimSpace(*presetFlag)
	if preset != "" {
		if err := validateStrategyPreset(preset); err != nil {
			fmt.Fprintf(stderr, "[Error] %v\n", err)
			return 2
		}
	}

	rawAddr := strings.TrimSpace(*addrFlag)
	serveProvided := addrSet
	if fs.NArg() == 1 {
		rawAddr = strings.TrimSpace(fs.Arg(0))
		serveProvided = true
	}
	preferred := resolveCLIServePreferredAddr(rawAddr, serveProvided, *lanFlag)

	var dryRunOverride *bool
	if dryRunSet {
		v := *dryRunFlag
		dryRunOverride = &v
	}

	plan := cliServePlan{
		opts: serverStartOpts{
			PreferredAddr:        preferred,
			LANMode:              *lanFlag,
			AutoOpen:             *openFlag || *appFlag,
			Quiet:                *quietFlag || *qFlag,
			DefaultProfile:       strings.TrimSpace(*profileFlag),
			UpstreamURL:          upstreamURLPtr,
			UpstreamOpenAI:       upstreamOpenAIPtr,
			UpstreamAnthropic:    upstreamAnthPtr,
			UpstreamGemini:       upstreamGeminiPtr,
			DisableThinking:      disableThinkPtr,
			ReasoningEffort:      reasonPtr,
			DryRun:               dryRunOverride,
			CompileBudget:        budgetPtr,
			AsyncWarmup:          asyncPtr,
			LocalFastPath:        localFastPtr,
			SkipCacheControl:     skipCachePtr,
			CompressDeveloper:    compressDevPtr,
			CompressToolResults:  compressToolsPtr,
			DefaultDomains:       domainsPtr,
			ToolResultKeepRecent: toolKeepPtr,
			StrategyPreset:       preset,
			Passthrough:          *passthroughFlag,
			WatchPrewarm:         *watchPrewarmFlag,
		},
		passthrough: *passthroughFlag,
		preset:      preset,
	}

	initDiskCache()
	_, _ = reloadDomains()

	if err := cliServeRunner(plan, stdout, stderr); err != nil {
		return writeCLIError(stderr, stdout, false, err.Error())
	}
	return 0
}

func applyServeRuntimePolicy(preset string, passthrough bool) error {
	var patches []sourcedValidatedPatch
	var normPreset string
	if trimmed := strings.TrimSpace(preset); trimmed != "" {
		norm, vPreset, hasPatch, err := resolveStrategyPresetPatchWithPrecedence(trimmed)
		if err != nil {
			return err
		}
		normPreset = norm
		if hasPatch {
			patches = append(patches, sourcedValidatedPatch{patch: vPreset, source: "preset:" + norm})
		}
	}
	if passthrough {
		modeStr := "passthrough"
		vMode, err := validateProxyPolicyPatch(proxyPolicyPatch{ProxyMode: &modeStr})
		if err != nil {
			return err
		}
		patches = append(patches, sourcedValidatedPatch{patch: vMode, source: "cli_flag"})
	}
	if len(patches) > 0 || normPreset != "" {
		publishProxyPolicyAtomically(normPreset, patches...)
	}
	return nil
}

func executeCLIServePlan(plan cliServePlan, stdout, stderr io.Writer) error {
	if !plan.passthrough && strings.TrimSpace(plan.preset) == "" {
		return startServerWithOptions(plan.opts)
	}
	opts := plan.opts
	if strings.TrimSpace(opts.StrategyPreset) == "" {
		opts.StrategyPreset = plan.preset
	}
	if plan.passthrough {
		opts.Passthrough = true
	}
	actualAddr, shutdown, errCh, err := startEmbeddedProxyServer(opts)
	if err != nil {
		return err
	}
	defer shutdown()

	manualStopCh := make(chan struct{})
	var manualOnce sync.Once
	restoreShutdown := setServerShutdownFunc(func() {
		manualOnce.Do(func() { close(manualStopCh) })
	})
	defer restoreShutdown()

	localURL, lanURLs, nonLoopback, _ := describeListenEndpoints(actualAddr)
	if !plan.opts.Quiet {
		ui := newCLIUI(stdout, stderr)
		snap := snapshotProxyPolicy()
		ui.Intro(cliText("Babel 透明代理已启动", "Babel transparent proxy ready"))
		ui.StepDone(fmt.Sprintf("%s: %s (mode=%s)", cliText("监听地址", "Listen"), actualAddr, snap.ProxyMode))
		if nonLoopback && len(lanURLs) > 0 {
			ui.Info(fmt.Sprintf("%s: %s", cliText("局域网地址", "LAN URLs"), strings.Join(lanURLs, " · ")))
		}
		if plan.preset != "" {
			ui.Info(fmt.Sprintf("%s: %s", cliText("策略预设", "Strategy preset"), normalizeStrategyPreset(plan.preset)))
		}
		ui.Info(fmt.Sprintf("%s: %s", cliText("Web 控制台", "Web Console"), localURL))
		ui.Info(fmt.Sprintf("%s: %s", cliText("配置文件", "Config"), configPath()))
	}

	if plan.opts.AutoOpen && !isHeadlessLinux() {
		openBrowser(localURL)
	}

	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("%s: %w", cliText("服务异常退出", "server exited unexpectedly"), err)
		}
	case <-manualStopCh:
	case <-sigCtx.Done():
	}
	return nil
}

func runCLIConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runCLIConfigShow(nil, stdout, stderr)
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printSubcommandHelp("config", stdout, stderr)
		return 0
	case "show":
		return runCLIConfigShow(args[1:], stdout, stderr)
	case "path":
		return runCLIConfigPath(args[1:], stdout, stderr)
	case "set":
		return runCLIConfigSet(args[1:], stdout, stderr)
	case "profiles":
		return runCLIConfigProfiles(args[1:], stdout, stderr)
	case "domains":
		return runCLIConfigDomains(args[1:], stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runCLIConfigShow(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "[Error] %s: %q (%s: show | path | set | profiles | domains)\n",
			cliText("未知 config 子命令", "unknown config subcommand"),
			args[0],
			cliText("可用动作", "available"),
		)
		return 2
	}
}

func runCLIConfigPath(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config path", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("config", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel config path 不接受额外参数", "babel config path accepts no positional arguments"), fs.Args())
		return 2
	}
	p := configPath()
	info, err := os.Stat(p)
	exists := err == nil && !info.IsDir()
	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"config_path": p,
			"exists":      exists,
		})
		return 0
	}
	fmt.Fprintln(stdout, p)
	return 0
}

func runCLIConfigShow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	profileName := fs.String("profile", "", "profile name")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("config", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("babel config show 不接受额外参数", "babel config show accepts no positional arguments"), fs.Args()))
		return 2
	}
	cfg, cfgPath, exists, cfgErr := loadCLIConfigChecked()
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
	info := buildCLIProfileInfo(p.Name, p, cfg.ActiveProfile)

	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"config_path":    cfgPath,
			"config_exists":  exists,
			"active_profile": cfg.ActiveProfile,
			"profiles_count": len(cfg.Profiles),
			"profile":        info,
		})
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	ui.Intro(cliText("Babel 配置摘要", "Babel Configuration"))
	ui.Info(fmt.Sprintf("%s: %s", cliText("配置文件", "Config file"), cfgPath))
	ui.Info(fmt.Sprintf("%s: %s (%s=%d)", cliText("当前方案", "Active profile"), info.Name, cliText("方案总数", "total"), len(cfg.Profiles)))
	keyDesc := cliText("(未设置)", "(not set)")
	if info.HasAPIKey {
		keyDesc = info.APIKeyMasked
	}
	ui.Info(fmt.Sprintf("%s: %s | %s=%s | key=%s", cliText("编译模型", "Compiler"), info.Model, cliText("地址", "url"), info.BaseURL, keyDesc))
	ui.Info(fmt.Sprintf("%s: openai=%s | anthropic=%s | gemini=%s",
		cliText("协议上游", "Upstreams"),
		firstNonEmpty(info.UpstreamOpenAI, info.UpstreamURL, cliText("(未配置)", "(unset)")),
		firstNonEmpty(info.UpstreamAnthropic, info.UpstreamURL, cliText("(未配置)", "(unset)")),
		firstNonEmpty(info.UpstreamGemini, info.UpstreamURL, cliText("(未配置)", "(unset)")),
	))
	presetDesc := firstNonEmpty(info.StrategyPreset, "compat_default")
	ui.Info(fmt.Sprintf("%s: preset=%s | encoding=%s | validation=%s | disable_thinking=%t",
		cliText("策略参数", "Settings"), presetDesc, info.TokenEncoding, info.ValidationMode, info.DisableThinking))
	return 0
}

func runCLIConfigSet(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	profileName := fs.String("profile", "", "profile name")
	baseURL := fs.String("base-url", "", "compiler URL")
	apiKey := fs.String("api-key", "", "API key or env:VAR")
	model := fs.String("model", "", "compiler model")
	tokenEncoding := fs.String("token-encoding", "", "token encoding")
	validationMode := fs.String("validation-mode", "", "validation mode")
	readerName := fs.String("reader-profile", "", "reader profile")
	auditProfile := fs.String("audit-profile", "", "audit profile")
	fallbackProfile := fs.String("fallback-profile", "", "fallback profile")
	disableThinking := fs.Bool("disable-thinking", false, "disable thinking")
	reasoningEffort := fs.String("reasoning-effort", "", "reasoning effort")
	upstreamURL := fs.String("upstream-url", "", "default upstream URL")
	upstreamOpenAI := fs.String("upstream-openai", "", "OpenAI upstream URL")
	upstreamAnthropic := fs.String("upstream-anthropic", "", "Anthropic upstream URL")
	upstreamGemini := fs.String("upstream-gemini", "", "Gemini upstream URL")
	compInPrice := fs.Float64("compiler-input-price", 0, "compiler input USD/1M")
	compOutPrice := fs.Float64("compiler-output-price", 0, "compiler output USD/1M")
	consInPrice := fs.Float64("consumer-input-price", 0, "consumer input USD/1M")
	cacheDiscount := fs.Float64("cache-read-discount", 0, "cache read discount")
	preset := fs.String("preset", "", "strategy preset")
	quiet := fs.Bool("q", false, "quiet")
	quietLong := fs.Bool("quiet", false, "quiet")
	jsonOut := fs.Bool("json", false, "JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("config", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("babel config set 不接受位置参数", "babel config set does not accept positional arguments"), fs.Args()))
		return 2
	}

	opts := cliSaveConfigOpts{
		profileName:    *profileName,
		baseURL:        *baseURL,
		apiKey:         *apiKey,
		model:          *model,
		tokenEncoding:  *tokenEncoding,
		validationMode: *validationMode,
		quiet:          *quiet || *quietLong,
		jsonOut:        *jsonOut,
	}
	mutated := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "profile", "base-url", "api-key", "model", "token-encoding", "validation-mode":
			mutated = true
		case "reader-profile":
			mutated = true
			opts.readerOverride = readerName
		case "audit-profile":
			mutated = true
			opts.auditOverride = auditProfile
		case "fallback-profile":
			mutated = true
			opts.fallbackOverride = fallbackProfile
		case "disable-thinking":
			mutated = true
			opts.disableThinking = disableThinking
		case "reasoning-effort":
			mutated = true
			opts.reasoningEffort = reasoningEffort
		case "upstream-url":
			mutated = true
			opts.upstreamURL = upstreamURL
		case "upstream-openai":
			mutated = true
			opts.upstreamOpenAI = upstreamOpenAI
		case "upstream-anthropic":
			mutated = true
			opts.upstreamAnthropic = upstreamAnthropic
		case "upstream-gemini":
			mutated = true
			opts.upstreamGemini = upstreamGemini
		case "compiler-input-price":
			mutated = true
			opts.compilerInputPriceUSD = compInPrice
		case "compiler-output-price":
			mutated = true
			opts.compilerOutputPriceUSD = compOutPrice
		case "consumer-input-price":
			mutated = true
			opts.consumerInputPriceUSD = consInPrice
		case "cache-read-discount":
			mutated = true
			opts.cacheReadDiscount = cacheDiscount
		case "preset":
			mutated = true
			opts.strategyPreset = preset
		}
	})
	if !mutated {
		writeCLIError(stderr, stdout, *jsonOut, cliText("babel config set 至少需要一个配置项参数（例如 --model、--preset 或 --upstream-anthropic）", "babel config set requires at least one setting flag (e.g. --model, --preset, or --upstream-anthropic)"))
		return 2
	}
	code := saveCLIConfig(opts, stdout, stderr)
	if code == 0 && *jsonOut {
		cfg := loadConfig()
		p := getActiveProfile(cfg, opts.profileName)
		_ = writeCLIJSON(stdout, map[string]any{
			"status":         "ok",
			"config_path":    configPath(),
			"active_profile": cfg.ActiveProfile,
			"profile":        buildCLIProfileInfo(p.Name, p, cfg.ActiveProfile),
		})
	}
	return code
}

func runCLIConfigProfiles(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config profiles", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("config", stdout, stderr)
			return 0
		}
		return 2
	}
	return runCLIListProfiles(*jsonOut, stdout, stderr)
}

func runCLIConfigDomains(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config domains", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("config", stdout, stderr)
			return 0
		}
		return 2
	}
	_, _ = reloadDomains()
	domainsList := listSortedDomains()
	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{"domains": domainsList})
		return 0
	}
	for _, d := range domainsList {
		fmt.Fprintf(stdout, "%-22s | %-20s | %d %s | [%s] %s\n", d.Name, d.Label, len(d.Entries), cliText("词条", "entries"), d.Source, d.FilePath)
	}
	return 0
}

func runCLICache(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runCLICacheStats(nil, stdout, stderr)
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printSubcommandHelp("cache", stdout, stderr)
		return 0
	case "stats":
		return runCLICacheStats(args[1:], stdout, stderr)
	case "clear":
		return runCLICacheClear(args[1:], stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runCLICacheStats(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "[Error] %s: %q (%s: stats | clear)\n",
			cliText("未知 cache 子命令", "unknown cache subcommand"),
			args[0],
			cliText("可用动作", "available"),
		)
		return 2
	}
}

func runCLICacheStats(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cache stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("cache", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel cache stats 不接受额外参数", "babel cache stats accepts no positional arguments"), fs.Args())
		return 2
	}

	compilePath := cacheFilePath()
	valPath := validationCacheFilePath()
	var compileBytes int64
	var compileExists bool
	var compileEntries int
	if fi, err := os.Stat(compilePath); err == nil && !fi.IsDir() {
		compileExists = true
		compileBytes = fi.Size()
		if data, rErr := readBoundedRegularFile(compilePath, maxCacheBytesLimit()*2); rErr == nil {
			var parsed map[string]json.RawMessage
			if json.Unmarshal(data, &parsed) == nil {
				compileEntries = len(parsed)
			}
		}
	}
	var valBytes int64
	var valExists bool
	if fi, err := os.Stat(valPath); err == nil && !fi.IsDir() {
		valExists = true
		valBytes = fi.Size()
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"compile_cache_path":      compilePath,
			"compile_cache_exists":    compileExists,
			"compile_cache_entries":   compileEntries,
			"compile_cache_bytes":     compileBytes,
			"validation_cache_path":   valPath,
			"validation_cache_exists": valExists,
			"validation_cache_bytes":  valBytes,
			"max_cache_bytes":         maxCacheBytesLimit(),
		})
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	ui.Intro(cliText("Babel 缓存状态", "Babel Cache Stats"))
	ui.Info(fmt.Sprintf("%s: %s (%d %s, %d B)",
		cliText("编译缓存", "Compile cache"), compilePath, compileEntries, cliText("条", "entries"), compileBytes))
	ui.Info(fmt.Sprintf("%s: %s (%d B)",
		cliText("校验缓存", "Validation cache"), valPath, valBytes))
	ui.Info(fmt.Sprintf("%s: %d MiB",
		cliText("缓存上限", "Max budget"), maxCacheBytesLimit()/(1024*1024)))
	return 0
}

func runCLICacheClear(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cache clear", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, "output JSON")
	quiet := fs.Bool("q", false, "quiet")
	quietLong := fs.Bool("quiet", false, "quiet")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("cache", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel cache clear 不接受额外参数", "babel cache clear accepts no positional arguments"), fs.Args())
		return 2
	}

	initDiskCache()
	cleared := clearAllRuntimeCaches()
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
	if !*quiet && !*quietLong {
		ui := newCLIUI(stdout, stderr)
		ui.StepDone(cliText(
			fmt.Sprintf("已清空 %d 条运行缓存（%s）", cleared, cacheFilePath()),
			fmt.Sprintf("Cleared %d cached entries (%s)", cleared, cacheFilePath()),
		))
	}
	return 0
}
