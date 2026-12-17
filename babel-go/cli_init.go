package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	officialAnthropicUpstream = "https://api.anthropic.com"
	officialOpenAIUpstream    = "https://api.openai.com/v1"
	officialGeminiUpstream    = "https://generativelanguage.googleapis.com"

	defaultDeepSeekCompilerURL   = "https://api.deepseek.com/chat/completions"
	defaultDeepSeekCompilerModel = "deepseek-chat"
	defaultOpenAICompilerURL     = "https://api.openai.com/v1/chat/completions"
	defaultOpenAICompilerModel   = "gpt-4o-mini"
	defaultOllamaCompilerURL     = "http://127.0.0.1:11434/v1/chat/completions"
)

// ollamaTagsEndpoint is package-scoped so unit tests can point it to a local httptest server.
var ollamaTagsEndpoint = "http://127.0.0.1:11434/api/tags"

type initDetectedAgent struct {
	ID            string   `json:"id"`
	DisplayName   string   `json:"display_name"`
	SupportsProxy bool     `json:"supports_proxy"`
	SupportsMCP   bool     `json:"supports_mcp"`
	ConfigPaths   []string `json:"config_paths,omitempty"`
}

type initUpstreamsReport struct {
	Anthropic       string            `json:"anthropic"`
	OpenAI          string            `json:"openai"`
	Gemini          string            `json:"gemini"`
	PreservedRelays map[string]string `json:"preserved_relays,omitempty"`
	IgnoredLoopback []string          `json:"ignored_loopback_env,omitempty"`
}

type initCompilerReport struct {
	Configured      bool   `json:"configured"`
	BaseURL         string `json:"base_url,omitempty"`
	Model           string `json:"model,omitempty"`
	APIKeyMasked    string `json:"api_key_masked,omitempty"`
	DisableThinking bool   `json:"disable_thinking,omitempty"`
}

type initCommandReport struct {
	OK                   bool                `json:"ok"`
	ConfigPath           string              `json:"config_path"`
	Profile              string              `json:"profile"`
	ServeAddr            string              `json:"serve_addr"`
	StrategyPreset       string              `json:"strategy_preset"`
	Upstreams            initUpstreamsReport `json:"upstreams"`
	Compiler             initCompilerReport  `json:"compiler"`
	Probe                *ProbeResult        `json:"probe,omitempty"`
	DetectedOllamaModels []string            `json:"detected_ollama_models,omitempty"`
	DetectedAgents       []initDetectedAgent `json:"detected_agents,omitempty"`
	NextSteps            []string            `json:"next_steps"`
}

type envUpstreamDetection struct {
	Anthropic       string
	OpenAI          string
	Gemini          string
	IgnoredLoopback []string
}

func detectEnvUpstreams(getenv func(string) string) envUpstreamDetection {
	if getenv == nil {
		getenv = os.Getenv
	}
	var out envUpstreamDetection
	inspect := func(envKey string, dst *string) {
		raw := strings.TrimSpace(getenv(envKey))
		if raw == "" {
			return
		}
		if isLoopbackURL(raw) {
			out.IgnoredLoopback = append(out.IgnoredLoopback, envKey)
			return
		}
		if err := validateOutboundURL(raw); err != nil {
			return
		}
		*dst = raw
	}
	inspect("ANTHROPIC_BASE_URL", &out.Anthropic)
	inspect("OPENAI_BASE_URL", &out.OpenAI)
	inspect("GOOGLE_GEMINI_BASE_URL", &out.Gemini)
	return out
}

// probeLocalOllama probes local Ollama's /api/tags with a strict 400ms timeout
// without traversing outbound HTTP_PROXY/HTTPS_PROXY.
func probeLocalOllama(endpoint string) []string {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return nil
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" || !isOutboundLoopback(u.Hostname()) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
	if err != nil {
		return nil
	}
	client := newLocalProbeHTTPClient(u.Host, 400*time.Millisecond)
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil
	}
	var payload struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	models := make([]string, 0, len(payload.Models))
	for _, m := range payload.Models {
		if name := strings.TrimSpace(m.Name); name != "" {
			models = append(models, name)
		}
	}
	return models
}

func detectInstalledAgents(ctx installContext) []initDetectedAgent {
	var detected []initDetectedAgent
	for _, t := range allAgentTargets() {
		if isOptInTarget(t) {
			continue
		}
		det := t.Detect(ctx)
		if !det.Installed {
			continue
		}
		detected = append(detected, initDetectedAgent{
			ID:            t.ID(),
			DisplayName:   t.DisplayName(),
			SupportsProxy: t.SupportsProxy(),
			SupportsMCP:   t.SupportsMCP(),
			ConfigPaths:   det.ConfigPaths,
		})
	}
	return detected
}

func printInitUsage(w io.Writer) {
	fmt.Fprint(w, cliText(
		`用法: babel init [选项]

引导式（或 --yes 零交互）初始化 Babel 透明代理配置：自动检测现有中转站环境变量、本地 Ollama 与已安装编程 Agent，
安全保存上游地址与策略预设到配置文件（默认 ~/.babel_config.json，0600 原子写入）。

选项:
  --yes, -y                     非交互零配置模式（自动采用检测到的中转站或官方默认上游）
  --preset <local_only|balanced> 压缩策略预设（配置编译模型时默认 balanced，否则默认 local_only）
  --serve <addr>                目标代理监听地址（默认 127.0.0.1:8080）
  --profile <name>              要写入的配置方案名称（默认当前激活方案或 default）
  --upstream-anthropic <url>    Anthropic 上游基址（默认自动保留中转站或 https://api.anthropic.com）
  --upstream-openai <url>       OpenAI 上游基址（默认自动保留中转站或 https://api.openai.com/v1）
  --upstream-gemini <url>       Gemini 上游基址（默认自动保留中转站或 https://generativelanguage.googleapis.com）
  --compiler-url <url>          可选：编译模型 OpenAI 兼容请求 URL
  --compiler-model <model>      可选：编译模型名称（如 deepseek-chat / gpt-4o-mini / qwen2.5:7b）
  --compiler-key <key|env:VAR>  可选：编译模型 API Key 或 env:VAR_NAME 引用（绝不回显明文）
  --skip-probe                  跳过编译模型连通性探测
  --json                        以 JSON 格式输出结果
  -h, --help                    显示帮助信息
`,
		`Usage: babel init [options]

Interactive (or zero-config --yes) setup wizard for Babel: auto-detects relay env vars (ignoring loopback self-loops),
local Ollama, and installed coding agents, then atomically saves configuration (0600) to the resolved config path.

Options:
  --yes, -y                     Non-interactive zero-config mode
  --preset <local_only|balanced> Strategy preset (defaults to balanced if compiler configured, else local_only)
  --serve <addr>                Target local proxy address (default: 127.0.0.1:8080)
  --profile <name>              Profile name to update (default: active profile or "default")
  --upstream-anthropic <url>    Anthropic upstream base URL
  --upstream-openai <url>       OpenAI upstream base URL
  --upstream-gemini <url>       Gemini upstream base URL
  --compiler-url <url>          Optional compiler OpenAI-compatible Chat Completions URL
  --compiler-model <model>      Optional compiler model name (e.g. deepseek-chat, gpt-4o-mini, qwen2.5:7b)
  --compiler-key <key|env:VAR>  Optional compiler API key or env:VAR_NAME reference (never printed)
  --skip-probe                  Skip compiler connectivity probe
  --json                        Emit structured JSON to stdout
  -h, --help                    Show help
`,
	))
}

func resolveUpstreamDefault(flagVal, envVal, savedVal, officialDefault, serveAddr string) (resolved string, preservedFrom string) {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v, ""
	}
	if v := strings.TrimSpace(envVal); v != "" && !isLoopbackURL(v) {
		if !strings.EqualFold(strings.TrimRight(v, "/"), strings.TrimRight(officialDefault, "/")) {
			return v, "env"
		}
		return v, ""
	}
	if v := strings.TrimSpace(savedVal); v != "" && !isLikelyBabelProxyURL(v, serveAddr) && !isLoopbackURL(v) {
		if !strings.EqualFold(strings.TrimRight(v, "/"), strings.TrimRight(officialDefault, "/")) {
			return v, "config"
		}
		return v, ""
	}
	return officialDefault, ""
}

func validateInitUpstreamURL(protoName, raw, serveAddr string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf(cliText("%s 上游地址不能为空", "%s upstream URL cannot be empty"), protoName)
	}
	if err := validateOutboundURL(trimmed); err != nil {
		return fmt.Errorf(cliText("%s 上游地址无效: %v", "invalid %s upstream URL: %v"), protoName, err)
	}
	if isLikelyBabelProxyURL(trimmed, serveAddr) {
		return fmt.Errorf(
			cliText("%s 上游地址 (%s) 指向 Babel 本地监听地址 (%s)，会导致回环死循环", "%s upstream URL (%s) points to Babel's own listen address (%s) and would self-loop"),
			protoName, sanitizeURLForDisplay(trimmed), serveAddr,
		)
	}
	return nil
}

type initWizardChoices struct {
	AnthropicUpstream string
	OpenAIUpstream    string
	GeminiUpstream    string
	Preset            string
	CompilerURL       string
	CompilerModel     string
	CompilerKey       string
	CompilerTouched   bool
}

func promptLineWithDefault(r *bufio.Reader, out io.Writer, label, current, displayDefault string) string {
	if displayDefault != "" {
		fmt.Fprintf(out, "  %s [%s]: ", label, displayDefault)
	} else {
		fmt.Fprintf(out, "  %s: ", label)
	}
	line, err := r.ReadString('\n')
	if err != nil && len(line) == 0 {
		return current
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return current
	}
	return trimmed
}

func runInitInteractivePrompts(
	r *bufio.Reader,
	out io.Writer,
	ui *cliUI,
	choices *initWizardChoices,
	ollamaModels []string,
	presetExplicit bool,
	compilerFlagsProvided bool,
) {
	// Step 2: Upstreams confirmation/customization.
	ui.Step(cliText("上游服务商配置（直接回车保留检测/默认地址）", "Upstream provider URLs (press Enter to keep detected/default URLs)"))
	ui.Note(cliText("当前上游地址", "Resolved upstreams"), fmt.Sprintf(
		"Anthropic: %s\nOpenAI:    %s\nGemini:    %s",
		sanitizeURLCredentialsForDisplay(choices.AnthropicUpstream),
		sanitizeURLCredentialsForDisplay(choices.OpenAIUpstream),
		sanitizeURLCredentialsForDisplay(choices.GeminiUpstream),
	))
	if promptConfirmYesNo(r, out, cliText("需要修改上游地址（例如填写中转站 URL）吗？", "Customize any upstream URL (e.g. relay/proxy URL)?"), false) {
		choices.AnthropicUpstream = promptLineWithDefault(r, out, "Anthropic base URL", choices.AnthropicUpstream, sanitizeURLCredentialsForDisplay(choices.AnthropicUpstream))
		choices.OpenAIUpstream = promptLineWithDefault(r, out, "OpenAI base URL", choices.OpenAIUpstream, sanitizeURLCredentialsForDisplay(choices.OpenAIUpstream))
		choices.GeminiUpstream = promptLineWithDefault(r, out, "Gemini base URL", choices.GeminiUpstream, sanitizeURLCredentialsForDisplay(choices.GeminiUpstream))
	}

	// Step 3: Strategy & Compiler Model (skip if user already explicitly supplied flags).
	if presetExplicit || compilerFlagsProvided {
		return
	}

	ui.Step(cliText("压缩策略与可选编译模型", "Compression strategy & optional compiler model"))
	type menuOption struct {
		label string
		kind  string // "local_only" | "deepseek" | "openai" | "ollama" | "custom"
	}
	options := []menuOption{
		{
			kind: "local_only",
			label: cliText(
				"local_only — 零密钥 <1ms 本地无损压实与代码去重（推荐快速零成本起步）",
				"local_only — Zero-key <1ms lossless local compaction & dedup (zero extra LLM cost)",
			),
		},
		{
			kind: "deepseek",
			label: cliText(
				"balanced (DeepSeek) — deepseek-chat（推荐：低成本语义压缩，自动关闭思考模式）",
				"balanced (DeepSeek) — deepseek-chat (recommended low-cost semantic compression, thinking disabled)",
			),
		},
		{
			kind: "openai",
			label: cliText(
				"balanced (OpenAI) — gpt-4o-mini",
				"balanced (OpenAI) — gpt-4o-mini",
			),
		},
	}
	if len(ollamaModels) > 0 {
		options = append(options, menuOption{
			kind: "ollama",
			label: fmt.Sprintf(cliText(
				"balanced (本地 Ollama) — %s（免费本机模型）",
				"balanced (Local Ollama) — %s (free local model)",
			), ollamaModels[0]),
		})
	}
	options = append(options, menuOption{
		kind: "custom",
		label: cliText(
			"balanced (自定义) — 填写任意 OpenAI 兼容编译端点",
			"balanced (Custom) — any OpenAI-compatible Chat Completions endpoint",
		),
	})

	defaultChoice := "1"
	if choices.Preset == StrategyPresetBalanced && choices.CompilerKey != "" {
		defaultChoice = "2"
	}
	var menuBody strings.Builder
	for i, opt := range options {
		fmt.Fprintf(&menuBody, "[%d] %s\n", i+1, opt.label)
	}
	ui.Note(cliText("选择模式", "Choose mode"), menuBody.String())

	selIdx := 1
	if defIdx, err := strconv.Atoi(defaultChoice); err == nil && defIdx >= 1 && defIdx <= len(options) {
		selIdx = defIdx
	}
	const maxMenuAttempts = 5
	for attempt := 0; attempt < maxMenuAttempts; attempt++ {
		fmt.Fprintf(out, "  %s [%s]: ", cliText("输入序号", "Select option"), defaultChoice)
		line, readErr := r.ReadString('\n')
		if readErr != nil && len(line) == 0 {
			break
		}
		selStr := strings.TrimSpace(line)
		if selStr == "" {
			break
		}
		if parsed, convErr := strconv.Atoi(selStr); convErr == nil && parsed >= 1 && parsed <= len(options) {
			selIdx = parsed
			break
		}
		ui.StepWarn(fmt.Sprintf(
			cliText("无效选项 %q，请输入 1-%d（直接回车使用默认 [%s]）", "Invalid selection %q; enter 1-%d (or press Enter for [%s])"),
			selStr, len(options), defaultChoice,
		))
		if readErr != nil {
			break
		}
	}
	picked := options[selIdx-1].kind
	switch picked {
	case "local_only":
		choices.Preset = StrategyPresetLocalOnly
	case "deepseek":
		choices.Preset = StrategyPresetBalanced
		choices.CompilerURL = defaultDeepSeekCompilerURL
		choices.CompilerModel = defaultDeepSeekCompilerModel
		defaultKey := firstNonEmpty(choices.CompilerKey, "env:DEEPSEEK_API_KEY")
		choices.CompilerKey = promptLineWithDefault(r, out, cliText("DeepSeek API Key（推荐填 env:DEEPSEEK_API_KEY）", "DeepSeek API key (env:DEEPSEEK_API_KEY recommended)"), defaultKey, maskKey(defaultKey))
		choices.CompilerTouched = true
	case "openai":
		choices.Preset = StrategyPresetBalanced
		choices.CompilerURL = defaultOpenAICompilerURL
		choices.CompilerModel = defaultOpenAICompilerModel
		defaultKey := firstNonEmpty(choices.CompilerKey, "env:OPENAI_API_KEY")
		choices.CompilerKey = promptLineWithDefault(r, out, cliText("OpenAI API Key（推荐填 env:OPENAI_API_KEY）", "OpenAI API key (env:OPENAI_API_KEY recommended)"), defaultKey, maskKey(defaultKey))
		choices.CompilerTouched = true
	case "ollama":
		choices.Preset = StrategyPresetBalanced
		choices.CompilerURL = defaultOllamaCompilerURL
		choices.CompilerModel = promptLineWithDefault(r, out, cliText("Ollama 模型名", "Ollama model"), ollamaModels[0], ollamaModels[0])
		choices.CompilerKey = "ollama"
		choices.CompilerTouched = true
	case "custom":
		choices.Preset = StrategyPresetBalanced
		defaultURL := firstNonEmpty(choices.CompilerURL, defaultOpenAICompilerURL)
		defaultModel := firstNonEmpty(choices.CompilerModel, defaultOpenAICompilerModel)
		defaultKey := firstNonEmpty(choices.CompilerKey, "env:BABEL_API_KEY")
		choices.CompilerURL = promptLineWithDefault(r, out, cliText("编译模型请求 URL", "Compiler request URL"), defaultURL, sanitizeURLCredentialsForDisplay(defaultURL))
		choices.CompilerModel = promptLineWithDefault(r, out, cliText("编译模型名称", "Compiler model name"), defaultModel, defaultModel)
		choices.CompilerKey = promptLineWithDefault(r, out, cliText("API Key 或 env:VAR_NAME", "API key or env:VAR_NAME"), defaultKey, maskKey(defaultKey))
		choices.CompilerTouched = true
	}
}

// runInitCommand executes `babel init`.
func runInitCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			printInitUsage(stdout)
			return 0
		}
	}

	fs := flag.NewFlagSet("babel init", flag.ContinueOnError)
	fs.SetOutput(stderr)

	yesFlag := fs.Bool("yes", false, "non-interactive zero-config")
	fs.BoolVar(yesFlag, "y", false, "non-interactive zero-config")
	presetFlag := fs.String("preset", "", "local_only | balanced")
	serveFlag := fs.String("serve", "", "target Babel serve address")
	profileFlag := fs.String("profile", "", "profile name")
	upstreamAnthropicFlag := fs.String("upstream-anthropic", "", "Anthropic upstream URL")
	upstreamOpenAIFlag := fs.String("upstream-openai", "", "OpenAI upstream URL")
	upstreamGeminiFlag := fs.String("upstream-gemini", "", "Gemini upstream URL")
	compilerURLFlag := fs.String("compiler-url", "", "compiler request URL")
	compilerModelFlag := fs.String("compiler-model", "", "compiler model name")
	compilerKeyFlag := fs.String("compiler-key", "", "compiler API key or env:VAR")
	skipProbeFlag := fs.Bool("skip-probe", false, "skip compiler connectivity probe")
	jsonOut := fs.Bool("json", false, "JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printInitUsage(stdout)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel init 不接受多余位置参数", "unexpected positional arguments"), fs.Args())
		return 2
	}

	explicitServe := false
	presetExplicit := false
	compilerFlagsProvided := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "serve":
			explicitServe = true
		case "preset":
			presetExplicit = true
		case "compiler-url", "compiler-model", "compiler-key":
			compilerFlagsProvided = true
		}
	})

	if presetExplicit {
		if err := validateStrategyPreset(*presetFlag); err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
	}

	serveAddr, err := resolveInstallServeAddr(*serveFlag, explicitServe)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}

	ui := newCLIUI(stdout, stderr)
	if !*jsonOut {
		ui.Intro(cliText("Babel — 初始化透明代理配置", "Babel — Setup Wizard"))
	}

	// 1. Auto-detect environment (relays, local Ollama, installed coding agents).
	envDet := detectEnvUpstreams(os.Getenv)
	ollamaModels := probeLocalOllama(ollamaTagsEndpoint)

	var detectedAgents []initDetectedAgent
	if ctx, ctxErr := newDefaultInstallContext(serveAddr); ctxErr == nil {
		detectedAgents = detectInstalledAgents(ctx)
	}

	if !*jsonOut {
		var envParts []string
		relayCount := 0
		if envDet.Anthropic != "" {
			relayCount++
		}
		if envDet.OpenAI != "" {
			relayCount++
		}
		if envDet.Gemini != "" {
			relayCount++
		}
		if relayCount > 0 {
			envParts = append(envParts, fmt.Sprintf(cliText("%d 个上游环境变量", "%d upstream env var(s)"), relayCount))
		}
		if len(envDet.IgnoredLoopback) > 0 {
			envParts = append(envParts, fmt.Sprintf(
				cliText("已忽略 %d 个本机回环地址(%s)防自循环", "ignored %d loopback env var(s) (%s) to avoid self-loop"),
				len(envDet.IgnoredLoopback), strings.Join(envDet.IgnoredLoopback, ", "),
			))
		}
		if len(ollamaModels) > 0 {
			envParts = append(envParts, fmt.Sprintf(cliText("本地 Ollama (%d 个模型)", "local Ollama (%d model(s))"), len(ollamaModels)))
		}
		if len(detectedAgents) > 0 {
			ids := make([]string, len(detectedAgents))
			for i, a := range detectedAgents {
				ids[i] = a.DisplayName
			}
			envParts = append(envParts, fmt.Sprintf(cliText("编程 Agent: %s", "coding agents: %s"), strings.Join(ids, ", ")))
		}
		if len(envParts) == 0 {
			envParts = append(envParts, cliText("干净环境（将使用官方上游默认配置）", "clean environment (using official default upstreams)"))
		}
		ui.StepDone(fmt.Sprintf("%s: %s", cliText("环境检测完成", "Environment detected"), strings.Join(envParts, " · ")))
	}

	// Load existing config strictly for write so malformed JSON is never overwritten with defaults.
	cfg, cfgErr := loadConfigForWrite()
	if cfgErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("读取现有配置文件失败（已拒绝覆盖）: %v", "failed to load existing config (refusing to overwrite): %v"), cfgErr,
		))
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	profName := strings.TrimSpace(*profileFlag)
	if profName == "" {
		profName = strings.TrimSpace(cfg.ActiveProfile)
	}
	if profName == "" {
		profName = "default"
	}
	prof, exists := cfg.Profiles[profName]
	if !exists {
		prof = defaultProfile()
	}
	prof.Name = profName

	// 2. Resolve upstreams (CLI flag > non-loopback env > saved non-loopback > official default).
	preservedRelays := make(map[string]string)
	anthURL, anthSrc := resolveUpstreamDefault(*upstreamAnthropicFlag, envDet.Anthropic, prof.UpstreamAnthropic, officialAnthropicUpstream, serveAddr)
	if anthSrc != "" {
		preservedRelays["anthropic"] = sanitizeURLCredentialsForDisplay(anthURL)
	}
	openaiURL, openaiSrc := resolveUpstreamDefault(*upstreamOpenAIFlag, envDet.OpenAI, prof.UpstreamOpenAI, officialOpenAIUpstream, serveAddr)
	if openaiSrc != "" {
		preservedRelays["openai"] = sanitizeURLCredentialsForDisplay(openaiURL)
	}
	geminiURL, geminiSrc := resolveUpstreamDefault(*upstreamGeminiFlag, envDet.Gemini, prof.UpstreamGemini, officialGeminiUpstream, serveAddr)
	if geminiSrc != "" {
		preservedRelays["gemini"] = sanitizeURLCredentialsForDisplay(geminiURL)
	}

	compilerURL := strings.TrimSpace(*compilerURLFlag)
	compilerModel := strings.TrimSpace(*compilerModelFlag)
	compilerKey := strings.TrimSpace(*compilerKeyFlag)
	hasExistingCompiler := strings.TrimSpace(prof.APIKey) != ""

	resolvedPreset := StrategyPresetLocalOnly
	if presetExplicit {
		resolvedPreset = normalizeStrategyPreset(*presetFlag)
	} else if compilerFlagsProvided || hasExistingCompiler {
		resolvedPreset = StrategyPresetBalanced
	}

	choices := initWizardChoices{
		AnthropicUpstream: anthURL,
		OpenAIUpstream:    openaiURL,
		GeminiUpstream:    geminiURL,
		Preset:            resolvedPreset,
		CompilerURL:       firstNonEmpty(compilerURL, prof.BaseURL),
		CompilerModel:     firstNonEmpty(compilerModel, prof.Model),
		CompilerKey:       firstNonEmpty(compilerKey, prof.APIKey),
		CompilerTouched:   compilerFlagsProvided,
	}

	// Interactive wizard when stdin is a TTY and neither --yes nor --json is set.
	if !*yesFlag && !*jsonOut && isTerminalReader(stdin) && stdin != nil {
		reader := bufio.NewReader(stdin)
		runInitInteractivePrompts(reader, stdout, ui, &choices, ollamaModels, presetExplicit, compilerFlagsProvided)
	}

	// Validate upstreams strictly (including anti-self-loop).
	for _, check := range []struct {
		name string
		val  string
	}{
		{"Anthropic", choices.AnthropicUpstream},
		{"OpenAI", choices.OpenAIUpstream},
		{"Gemini", choices.GeminiUpstream},
	} {
		if err := validateInitUpstreamURL(check.name, check.val, serveAddr); err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
	}

	prof.UpstreamAnthropic = strings.TrimSpace(choices.AnthropicUpstream)
	prof.UpstreamOpenAI = strings.TrimSpace(choices.OpenAIUpstream)
	prof.UpstreamGemini = strings.TrimSpace(choices.GeminiUpstream)
	prof.StrategyPreset = normalizeStrategyPreset(choices.Preset)

	// Apply compiler configuration if supplied via flags or interactive wizard.
	if choices.CompilerTouched {
		targetBaseURL := strings.TrimSpace(choices.CompilerURL)
		targetKey := strings.TrimSpace(choices.CompilerKey)
		if targetBaseURL != "" {
			if err := validateOutboundURL(compilerRequestURL(targetBaseURL)); err != nil {
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
					cliText("编译模型 URL 未通过出站安全校验: %v", "compiler URL failed outbound security check: %v"), err,
				))
			}
		}
		updatedProf, credErr := applyCompilerCredentials(prof, targetBaseURL, targetKey)
		if credErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, credErr.Error())
		}
		prof = updatedProf
		if m := strings.TrimSpace(choices.CompilerModel); m != "" {
			prof.Model = m
		}
		if isDeepSeekModel(prof.Model) {
			prof.DisableThinking = true
		}
	} else if prof.StrategyPreset == StrategyPresetBalanced && isDeepSeekModel(prof.Model) {
		prof.DisableThinking = true
	}

	compilerConfigured := strings.TrimSpace(prof.APIKey) != "" && strings.TrimSpace(prof.BaseURL) != ""

	// 4. Optional connectivity probe (never loses saved config on failure).
	var probeRes *ProbeResult
	if !*skipProbeFlag && prof.StrategyPreset != StrategyPresetLocalOnly && compilerConfigured {
		if !*jsonOut {
			ui.Step(fmt.Sprintf(
				cliText("正在探测编译模型连通性 (%s)...", "Probing compiler model connectivity (%s)..."),
				sanitizeURLCredentialsForDisplay(compilerRequestURL(prof.BaseURL)),
			))
		}
		probeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		res := probeProfileContext(probeCtx, prof)
		cancel()
		probeRes = &res
		if !*jsonOut {
			if res.OK {
				ui.StepDone(fmt.Sprintf(
					cliText("编译模型探测成功: %s (%dms)", "Compiler probe succeeded: %s (%dms)"),
					firstNonEmpty(res.ProviderModel, res.Model), res.LatencyMS,
				))
			} else {
				ui.StepWarn(fmt.Sprintf(
					cliText("编译模型探测未通过（配置仍会正常保存）: %s", "Compiler probe failed (config will still be saved): %s"),
					res.Detail,
				))
				if res.Hint != "" {
					ui.Info("  " + res.Hint)
				}
			}
		}
	}

	// 5. Atomic save (0600) to defaultConfigPath() via config.go's writeConfigFile.
	cfg.Profiles[profName] = prof
	cfg.ActiveProfile = profName
	if err := writeConfigFile(cfg); err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("保存配置失败: %v", "failed to save config: %v"), err,
		))
	}
	cfgPath := defaultConfigPath()

	// 6. Build actionable next steps.
	serveCmd := "babel serve"
	installCmd := "babel install"
	serviceCmd := "babel service install"
	wrapCmd := "babel wrap -- claude"
	if serveAddr != defaultInstallServeAddr {
		serveCmd = fmt.Sprintf("babel serve --addr %s", serveAddr)
		installCmd = fmt.Sprintf("babel install --serve %s", serveAddr)
		serviceCmd = fmt.Sprintf("babel service install -serve %s", serveAddr)
		wrapCmd = fmt.Sprintf("babel wrap -serve %s -- claude", serveAddr)
	}
	nextSteps := []string{serveCmd, installCmd, serviceCmd, wrapCmd}

	rep := initCommandReport{
		OK:             true,
		ConfigPath:     cfgPath,
		Profile:        profName,
		ServeAddr:      serveAddr,
		StrategyPreset: prof.StrategyPreset,
		Upstreams: initUpstreamsReport{
			Anthropic:       sanitizeURLCredentialsForDisplay(prof.UpstreamAnthropic),
			OpenAI:          sanitizeURLCredentialsForDisplay(prof.UpstreamOpenAI),
			Gemini:          sanitizeURLCredentialsForDisplay(prof.UpstreamGemini),
			PreservedRelays: preservedRelays,
			IgnoredLoopback: envDet.IgnoredLoopback,
		},
		Compiler: initCompilerReport{
			Configured:      compilerConfigured,
			BaseURL:         sanitizeURLCredentialsForDisplay(compilerRequestURL(prof.BaseURL)),
			Model:           prof.Model,
			APIKeyMasked:    maskKey(prof.APIKey),
			DisableThinking: prof.DisableThinking,
		},
		Probe:                probeRes,
		DetectedOllamaModels: ollamaModels,
		DetectedAgents:       detectedAgents,
		NextSteps:            nextSteps,
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, rep)
		return 0
	}

	ui.StepDone(fmt.Sprintf(
		cliText("上游地址已保存: Anthropic=%s | OpenAI=%s | Gemini=%s", "Upstreams saved: Anthropic=%s | OpenAI=%s | Gemini=%s"),
		rep.Upstreams.Anthropic, rep.Upstreams.OpenAI, rep.Upstreams.Gemini,
	))
	if compilerConfigured {
		ui.StepDone(fmt.Sprintf(
			cliText("策略预设 [%s] · 编译模型: %s (%s, key=%s)", "Strategy preset [%s] · Compiler: %s (%s, key=%s)"),
			prof.StrategyPreset, prof.Model, rep.Compiler.BaseURL, rep.Compiler.APIKeyMasked,
		))
	} else if prof.StrategyPreset == StrategyPresetLocalOnly {
		ui.StepDone(fmt.Sprintf(
			cliText("策略预设 [%s]（零密钥 <1ms 本地压缩；随时可补充编译模型升级到 balanced）", "Strategy preset [%s] (zero-key <1ms local compaction; add a compiler model anytime for balanced)"),
			prof.StrategyPreset,
		))
	} else {
		ui.StepWarn(fmt.Sprintf(
			cliText("策略预设 [%s]（未配置编译模型 API Key；当前仅启用本地压缩与工具去重，可运行 `babel config set --api-key env:VAR` 补全）", "Strategy preset [%s] (no compiler API key configured; local compaction & dedup active until you add a compiler key via `babel config set --api-key env:VAR`)"),
			prof.StrategyPreset,
		))
	}
	ui.StepDone(fmt.Sprintf(cliText("配置已原子写入: %s (profile=%s)", "Config saved atomically: %s (profile=%s)"), cfgPath, profName))

	var nextBody strings.Builder
	if len(detectedAgents) > 0 {
		names := make([]string, len(detectedAgents))
		for i, a := range detectedAgents {
			names[i] = fmt.Sprintf("%s (%s)", a.DisplayName, a.ID)
		}
		fmt.Fprintf(&nextBody, "%s: %s\n\n", cliText("检测到的编程 Agent", "Detected coding agents"), strings.Join(names, ", "))
	}
	fmt.Fprintf(&nextBody, "1. %s   %s\n", ui.Cyan(serveCmd), ui.Dim(cliText("# 启动本地透明代理与控制台", "# Start local proxy & web console")))
	fmt.Fprintf(&nextBody, "2. %s   %s\n", ui.Cyan(installCmd), ui.Dim(cliText("# 一键接入已检测的编程 Agent（可逆）", "# Wire detected coding agents (reversible)")))
	fmt.Fprintf(&nextBody, "3. %s   %s\n", ui.Cyan(serviceCmd), ui.Dim(cliText("# 可选：注册开机自启后台服务", "# Optional: install background service")))
	fmt.Fprintf(&nextBody, "4. %s   %s", ui.Cyan(wrapCmd), ui.Dim(cliText("# 或按会话零改动包装启动 CLI", "# Or launch a single wrapped CLI session")))
	ui.Note(cliText("下一步", "Next steps"), nextBody.String())
	ui.Outro(cliText("Babel 初始化完成", "Babel init complete"))
	return 0
}
