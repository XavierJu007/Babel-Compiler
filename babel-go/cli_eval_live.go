package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

func isValidEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if i == 0 {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false
			}
			continue
		}
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func runCLIEval(args []string, stdin io.Reader, stdinIsTTY bool, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"file":              true,
		"f":                 true,
		"question":          true,
		"q":                 true,
		"profile":           true,
		"domain":            true,
		"upstream-protocol": true,
		"upstream-url":      true,
		"upstream-model":    true,
		"upstream-key-env":  true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	liveFlag := fs.Bool("live", false, cliText("向上游发送原文/压缩双臂请求进行真实 A/B 保真对比", "Send independent Original vs Compiled requests to upstream for live A/B fidelity comparison"))
	fileFlag := fs.String("file", "", cliText("待评估提示词文件路径（也可通过管道传入 stdin）", "Prompt file path to evaluate (or pipe via stdin)"))
	fileShort := fs.String("f", "", cliText("--file 简写", "Shorthand for --file"))
	questionFlag := fs.String("question", "", cliText("同时发给原文臂与压缩臂的测试问题", "Evaluation question sent to both Original and Compiled arms"))
	questionShort := fs.String("q", "", cliText("--question 简写", "Shorthand for --question"))
	profileFlag := fs.String("profile", "", cliText("指定 Role-2 编译配置方案名称", "Role-2 compiler profile name"))
	domainFlag := fs.String("domain", "", cliText("领域（如 code、general、auto、coding-agent）", "Domain(s): code, general, auto, coding-agent"))
	upstreamProtoFlag := fs.String("upstream-protocol", "openai", cliText("Role-1 上游协议：openai | anthropic | gemini", "Role-1 upstream protocol: openai | anthropic | gemini"))
	upstreamURLFlag := fs.String("upstream-url", "", cliText("Role-1 上游基址覆盖（留空读取方案配置，绝不回退编译地址）", "Role-1 upstream base URL override (never falls back to compiler URL)"))
	upstreamModelFlag := fs.String("upstream-model", "", cliText("Role-1 上游模型名称", "Role-1 upstream model name"))
	upstreamKeyEnvFlag := fs.String("upstream-key-env", "", cliText("存放 Role-1 上游 API Key 的环境变量名（默认 BABEL_EVAL_UPSTREAM_KEY，绝不打印密钥）", "Environment variable name holding Role-1 upstream API key (default BABEL_EVAL_UPSTREAM_KEY; never printed)"))
	jsonOut := fs.Bool("json", false, cliText("输出结构化 JSON 对比结果", "Output structured JSON result"))

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("eval", stdout, stderr)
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
		return writeUsageErr(fmt.Sprintf(
			cliText("babel eval 不接受多余位置参数: %v（请使用 --file 指定输入文件）", "babel eval does not accept positional arguments: %v (use --file to specify prompt file)"),
			fs.Args(),
		))
	}

	inputPath := strings.TrimSpace(*fileFlag)
	if inputPath == "" {
		inputPath = strings.TrimSpace(*fileShort)
	}
	var text string
	if inputPath != "" {
		data, readErr := readBoundedRegularFile(inputPath, maxCLIGlobFileBytes)
		if readErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("读取提示词文件失败", "failed to read prompt file"), readErr))
		}
		if !utf8.Valid(data) {
			return writeCLIError(stderr, stdout, *jsonOut, cliText("提示词文件不是有效 UTF-8 文本", "prompt file is not valid UTF-8"))
		}
		text = string(data)
	} else if !stdinIsTTY && stdin != nil {
		data, readErr := io.ReadAll(io.LimitReader(stdin, maxCLIGlobFileBytes+1))
		if readErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("读取标准输入失败", "failed to read stdin"), readErr))
		}
		if int64(len(data)) > maxCLIGlobFileBytes {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("标准输入超过 %d 字节上限", "stdin exceeds %d byte limit"), maxCLIGlobFileBytes))
		}
		if !utf8.Valid(data) {
			return writeCLIError(stderr, stdout, *jsonOut, cliText("标准输入不是有效 UTF-8 文本", "stdin is not valid UTF-8"))
		}
		text = string(data)
	}

	if strings.TrimSpace(text) == "" {
		return writeUsageErr(cliText("请通过 --file <prompt.md> 或管道 stdin 提供待评估提示词", "provide a prompt via --file <prompt.md> or piped stdin"))
	}

	envVarName := strings.TrimSpace(*upstreamKeyEnvFlag)
	if envVarName != "" && !isValidEnvVarName(envVarName) {
		return writeUsageErr(fmt.Sprintf(cliText("无效的 --upstream-key-env 环境变量名: %q", "invalid --upstream-key-env variable name: %q"), envVarName))
	}
	var upstreamKey string
	if *liveFlag {
		if envVarName != "" {
			upstreamKey = strings.TrimSpace(os.Getenv(envVarName))
			if upstreamKey == "" {
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
					cliText("环境变量 %s 未设置或为空（Babel 绝不会借用编译模型 Key）", "environment variable %s is unset or empty (Babel never borrows the compiler API key)"),
					envVarName,
				))
			}
		} else {
			upstreamKey = strings.TrimSpace(os.Getenv("BABEL_EVAL_UPSTREAM_KEY"))
		}
	}

	question := strings.TrimSpace(*questionFlag)
	if question == "" {
		question = strings.TrimSpace(*questionShort)
	}

	initDiskCache()
	_, _ = reloadDomains()

	evalReq := abEvalRequest{
		Text:             text,
		Domain:           strings.TrimSpace(*domainFlag),
		Profile:          strings.TrimSpace(*profileFlag),
		Question:         question,
		UpstreamProtocol: strings.TrimSpace(*upstreamProtoFlag),
		UpstreamURL:      strings.TrimSpace(*upstreamURLFlag),
		UpstreamModel:    strings.TrimSpace(*upstreamModelFlag),
		RunUpstream:      *liveFlag,
	}

	res, _, evalErr := executeABEval(context.Background(), evalReq, abEvalExecOpts{
		UpstreamKey: upstreamKey,
	})
	if evalErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, sanitizeABEvalError(evalErr.Error(), upstreamKey))
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, res)
		if *liveFlag && res.UpstreamError != "" {
			return 1
		}
		return 0
	}

	renderCLIEvalReport(stdout, stderr, evalReq, res)
	if *liveFlag && res.UpstreamError != "" {
		return 1
	}
	return 0
}

func renderCLIEvalReport(stdout, stderr io.Writer, req abEvalRequest, res abEvalResponse) {
	ui := newCLIUI(stdout, stderr)
	title := cliText("Babel 语义编译 A/B 评估", "Babel Semantic Compile A/B Eval")
	if req.RunUpstream {
		title = cliText("Babel 真实 A/B 保真对比（Live Eval）", "Babel Live A/B Fidelity Comparison")
	}
	ui.Intro(title)
	fmt.Fprintf(stdout, "  %-18s %d -> %d (%s %d, %.1f%%)\n",
		cliText("提示词 Token:", "Prompt tokens:"),
		res.OrigTokens, res.CompTokens,
		cliText("省", "saved"), res.SavedTokens, res.SavedPct,
	)
	fmt.Fprintf(stdout, "  %-18s %dms\n", cliText("编译耗时:", "Compile latency:"), res.CompileMs)
	if res.TotalChunks >= 2 {
		fmt.Fprintf(stdout, "  %-18s %d/%d (%s=%d)\n",
			cliText("分块采纳:", "Chunk adoption:"),
			res.AdoptedChunks, res.TotalChunks,
			cliText("回退原文", "fallback"), res.FallbackChunks,
		)
	}
	if res.Validation != nil {
		fmt.Fprintf(stdout, "  %-18s %s (%s)\n",
			cliText("语义校验:", "Validation:"),
			res.Validation.Status, firstNonEmpty(res.Validation.Method, "none"),
		)
	}
	if res.NetUSDDelta != nil {
		fmt.Fprintf(stdout, "  %-18s $%.6f\n", cliText("预估净 USD 节省:", "Est. net USD delta:"), *res.NetUSDDelta)
	}

	if !req.RunUpstream {
		return
	}

	fmt.Fprintln(stdout)
	if res.UpstreamError != "" {
		fmt.Fprintf(stderr, "[Error] %s: %s\n", cliText("上游 A/B 对比未完成", "Upstream A/B comparison failed"), res.UpstreamError)
		return
	}
	if res.OverlapScore != nil {
		fmt.Fprintf(stdout, "  %-18s %.1f%%\n", cliText("回复保真重合度:", "Reply overlap:"), *res.OverlapScore*100)
	}
	if res.OrigLatencyMs != nil && res.CompLatencyMs != nil {
		fmt.Fprintf(stdout, "  %-18s Arm A=%dms | Arm B=%dms\n",
			cliText("上游响应耗时:", "Upstream latency:"), *res.OrigLatencyMs, *res.CompLatencyMs)
	}
	if res.OrigPromptTokens != nil && res.CompPromptTokens != nil {
		fmt.Fprintf(stdout, "  %-18s Arm A=%d | Arm B=%d\n",
			cliText("上游实计输入:", "Upstream prompt:"), *res.OrigPromptTokens, *res.CompPromptTokens)
	}
	fmt.Fprintf(stdout, "\n--- Arm A (%s) ---\n%s\n", cliText("原文回复", "Original Reply"), res.OrigReply)
	fmt.Fprintf(stdout, "\n--- Arm B (%s) ---\n%s\n", cliText("压缩回复", "Compiled Reply"), res.CompReply)
}
