package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

func checkRunningBabelProxy(rawAddr string) (string, bool) {
	host, port, err := loopbackListenAddress(rawAddr)
	if err != nil {
		return "", false
	}
	addr := net.JoinHostPort(host, port)
	client := newOutboundHTTPClient(1500 * time.Millisecond)
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var doc struct {
		Status string `json:"status"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&doc) != nil || doc.Status != "ok" {
		return "", false
	}
	return addr, true
}

func mergeChildEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			out = append(out, entry)
			continue
		}
		key := entry[:eq]
		skip := false
		for k := range overrides {
			if strings.EqualFold(key, k) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, entry)
		}
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// runCLIWrap runs an external interactive CLI (`claude`, `codex`, `gemini`, etc.)
// with OPENAI_BASE_URL, ANTHROPIC_BASE_URL, GOOGLE_GEMINI_BASE_URL and BABEL_PROXY_URL
// wired automatically to a running or ephemeral Babel transparent proxy.
func runCLIWrap(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel wrap", flag.ContinueOnError)
	fs.SetOutput(stderr)

	serveAddr := fs.String("serve", "", "复用运行中的本机代理地址或指定临时代理监听地址（默认自动探测已有 127.0.0.1:8080 或 127.0.0.1:0）")
	profileName := fs.String("profile", "", "指定使用的已保存配置方案名称")
	upstreamURL := fs.String("upstream-url", "", "透明代理默认上游基址（会话级覆盖）")
	upstreamOpenAI := fs.String("upstream-openai", "", "OpenAI (/v1/*) 专属上游基址（会话级覆盖）")
	upstreamAnthropic := fs.String("upstream-anthropic", "", "Anthropic (/v1/messages) 专属上游基址（会话级覆盖）")
	upstreamGemini := fs.String("upstream-gemini", "", "Gemini (/v1beta/*) 专属上游基址（会话级覆盖）")
	disableThinking := fs.Bool("disable-thinking", false, "关闭编译器思考模式（会话级覆盖）")
	reasoningEffort := fs.String("reasoning-effort", "", "低推理档位（none | minimal | low）")
	dryRunFlag := fs.Bool("dry-run", false, "开启代理 Dry-Run 观察模式")
	compileBudgetFlag := fs.String("compile-budget", "", "代理单请求编译预算，如 5s / 10s / off")
	asyncWarmupFlag := fs.Bool("async-warmup", true, "开启代理后台异步预热")
	localFastFlag := fs.Bool("local-fast", true, "开启代理本地无损快路径")
	skipCacheControlFlag := fs.Bool("skip-cache-control", true, "保护 cache_control / prompt_cache_key / cachedContent 前缀")
	compressDevFlag := fs.Bool("compress-developer", false, "允许压缩 developer 角色消息")
	compressToolsFlag := fs.Bool("compress-tool-results", true, "允许代理对历史 tool/tool_result 执行 <1ms 本地无损瘦身（保留最近 2 轮）")
	proxyDomainsFlag := fs.String("proxy-domains", "", "临时代理默认领域（如 auto、coding-agent 或 off）")
	toolResultKeepFlag := fs.Int("tool-result-keep", 2, "历史工具输出保留最近轮次（0..20）")
	quiet := fs.Bool("q", false, "静默 wrap 就绪提示与实时代理日志")

	fs.Usage = func() {
		fmt.Fprintf(stderr, "用法: babel wrap [代理参数] -- <命令> [命令参数...]\n")
		fmt.Fprintf(stderr, "示例:\n")
		fmt.Fprintf(stderr, "  babel wrap -- claude\n")
		fmt.Fprintf(stderr, "  babel wrap -profile deepseek -dry-run -- codex\n\n参数:\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fs.Usage()
		return 2
	}

	initDiskCache()
	_, _ = reloadDomains()

	var (
		upstreamURLOverride       *string
		upstreamOpenAIOverride    *string
		upstreamAnthropicOverride *string
		upstreamGeminiOverride    *string
		disableThinkingOverride   *bool
		reasoningEffortOverride   *string
		dryRunOverride            *bool
		compileBudgetOverride     *string
		asyncWarmupOverride       *bool
		localFastOverride         *bool
		skipCacheControlOverride    *bool
		compressDeveloperOverride   *bool
		compressToolResultsOverride *bool
		proxyDomainsOverride        *string
		toolResultKeepOverride      *int
	)
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "upstream-url":
			upstreamURLOverride = upstreamURL
		case "upstream-openai":
			upstreamOpenAIOverride = upstreamOpenAI
		case "upstream-anthropic":
			upstreamAnthropicOverride = upstreamAnthropic
		case "upstream-gemini":
			upstreamGeminiOverride = upstreamGemini
		case "disable-thinking":
			disableThinkingOverride = disableThinking
		case "reasoning-effort":
			reasoningEffortOverride = reasoningEffort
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
		}
	})

	hasSessionOverrides := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "serve" && f.Name != "q" {
			hasSessionOverrides = true
		}
	})

	var (
		proxyAddr string
		shutdown  func()
		reused    bool
	)
	if trimmed := strings.TrimSpace(*serveAddr); trimmed != "" {
		if existingAddr, alive := checkRunningBabelProxy(trimmed); alive {
			proxyAddr = existingAddr
			reused = true
		}
	} else if !hasSessionOverrides {
		if existingAddr, alive := checkRunningBabelProxy(defaultWrapReuseAddr); alive {
			proxyAddr = existingAddr
			reused = true
		}
	}
	if proxyAddr == "" {
		listenPref := strings.TrimSpace(*serveAddr)
		if listenPref == "" {
			listenPref = "127.0.0.1:0"
		}
		var err error
		proxyAddr, shutdown, _, err = startEmbeddedProxyServer(serverStartOpts{
			PreferredAddr:     listenPref,
			AutoOpen:          false,
			Quiet:             true,
			DefaultProfile:    strings.TrimSpace(*profileName),
			UpstreamURL:       upstreamURLOverride,
			UpstreamOpenAI:    upstreamOpenAIOverride,
			UpstreamAnthropic: upstreamAnthropicOverride,
			UpstreamGemini:    upstreamGeminiOverride,
			DisableThinking:   disableThinkingOverride,
			ReasoningEffort:   reasoningEffortOverride,
			DryRun:            dryRunOverride,
			CompileBudget:     compileBudgetOverride,
			AsyncWarmup:       asyncWarmupOverride,
			LocalFastPath:     localFastOverride,
			SkipCacheControl:    skipCacheControlOverride,
			CompressDeveloper:    compressDeveloperOverride,
			CompressToolResults:  compressToolResultsOverride,
			DefaultDomains:       proxyDomainsOverride,
			ToolResultKeepRecent: toolResultKeepOverride,
		})
		if err != nil {
			fmt.Fprintf(stderr, "[Error] babel wrap 启动透明代理失败: %v\n", err)
			return 1
		}
		defer shutdown()
	}

	proxyURL := "http://" + proxyAddr
	beforeStats, hasBeforeStats := fetchWrapProxyStats(proxyAddr)
	if !*quiet {
		modeLabel := "临时内置代理"
		if reused {
			modeLabel = "复用运行中代理"
		}
		statusSuffix := ""
		if hasBeforeStats {
			if beforeStats.ProxySpeed.DryRun {
				statusSuffix += " [DRY-RUN 观察模式]"
			} else {
				statusSuffix += " [LIVE]"
			}
			if len(beforeStats.ProxySpeed.DefaultDomains) > 0 {
				statusSuffix += " [domains=" + strings.Join(beforeStats.ProxySpeed.DefaultDomains, ",") + "]"
			}
		}
		fmt.Fprintf(stderr, "[babel wrap] %s %s%s -> %s\n", modeLabel, proxyURL, statusSuffix, strings.Join(cmdArgs, " "))
	}

	child := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	child.Stdin = stdin
	child.Stdout = stdout
	child.Stderr = stderr
	child.Env = mergeChildEnv(os.Environ(), map[string]string{
		"OPENAI_BASE_URL":        proxyURL + "/v1",
		"ANTHROPIC_BASE_URL":     proxyURL,
		"GOOGLE_GEMINI_BASE_URL": proxyURL,
		"BABEL_PROXY_URL":        proxyURL,
	})
	runErr := child.Run()
	if !*quiet && hasBeforeStats {
		if afterStats, hasAfterStats := fetchWrapProxyStats(proxyAddr); hasAfterStats {
			printWrapSessionStats(stderr, beforeStats, afterStats)
		}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(stderr, "[Error] 启动子进程 %s 失败: %v\n", cmdArgs[0], runErr)
		return 1
	}
	return 0
}

var defaultWrapReuseAddr = "127.0.0.1:8080"

type wrapProxyStats struct {
	Profile struct {
		Name  string `json:"name"`
		Model string `json:"model"`
	} `json:"profile"`
	ProxySpeed struct {
		DryRun           bool     `json:"dry_run"`
		SkipCacheControl bool     `json:"skip_cache_control"`
		DefaultDomains   []string `json:"default_domains"`
		ToolResultKeep   int      `json:"tool_result_keep_recent"`
	} `json:"proxy_speed"`
	Circuit struct {
		State    string `json:"state"`
		Failures int    `json:"failures"`
	} `json:"circuit"`
	Metrics struct {
		RequestsTotal            int64  `json:"requests_total"`
		AdoptedTotal             int64  `json:"adopted_total"`
		AdoptedOrigTokensTotal   int64  `json:"adopted_orig_tokens_total"`
		AdoptedSavedTokensTotal  int64  `json:"adopted_saved_tokens_total"`
		ToolResultCompactedTotal int64  `json:"tool_result_compacted_total"`
		CompileMsP95             uint64 `json:"compile_ms_p95"`
	} `json:"metrics"`
	ROI struct {
		PricingConfigured   bool    `json:"pricing_configured"`
		CompilerTotalTokens int64   `json:"compiler_total_tokens"`
		NetSavedTokens      int64   `json:"net_saved_tokens"`
		NetSavedUSD         float64 `json:"net_saved_usd"`
	} `json:"roi"`
}

func fetchWrapProxyStats(addr string) (wrapProxyStats, bool) {
	var stats wrapProxyStats
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return stats, false
	}
	client := &http.Client{
		Timeout:   500 * time.Millisecond,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		return stats, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return stats, false
	}
	if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
		return stats, false
	}
	return stats, true
}

func nonNegDelta(after, before int64) int64 {
	if after <= before {
		return 0
	}
	return after - before
}

func printWrapSessionStats(stderr io.Writer, before, after wrapProxyStats) {
	reqs := nonNegDelta(after.Metrics.RequestsTotal, before.Metrics.RequestsTotal)
	if reqs == 0 {
		return
	}
	adopted := nonNegDelta(after.Metrics.AdoptedTotal, before.Metrics.AdoptedTotal)
	origTok := nonNegDelta(after.Metrics.AdoptedOrigTokensTotal, before.Metrics.AdoptedOrigTokensTotal)
	savedTok := nonNegDelta(after.Metrics.AdoptedSavedTokensTotal, before.Metrics.AdoptedSavedTokensTotal)
	toolCompacted := nonNegDelta(after.Metrics.ToolResultCompactedTotal, before.Metrics.ToolResultCompactedTotal)
	compilerTok := nonNegDelta(after.ROI.CompilerTotalTokens, before.ROI.CompilerTotalTokens)
	netSavedTok := after.ROI.NetSavedTokens - before.ROI.NetSavedTokens

	fmt.Fprintf(stderr, "[babel wrap] 会话统计: 请求 %d | 采用 %d | 工具瘦身 %d | 原文->节省 %d->%d tok | 编译消耗 %d tok | 净节省 %d tok",
		reqs, adopted, toolCompacted, origTok, savedTok, compilerTok, netSavedTok)
	if after.ROI.PricingConfigured {
		netSavedUSD := after.ROI.NetSavedUSD - before.ROI.NetSavedUSD
		fmt.Fprintf(stderr, " (净 ROI $%.4f)", netSavedUSD)
	}
	fmt.Fprintln(stderr)
}
