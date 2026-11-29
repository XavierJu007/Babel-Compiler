package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"unicode/utf8"
)

// PromptAnalysis summarizes pre-flight, zero-LLM cost characteristics of a prompt.
type PromptAnalysis struct {
	OriginalTokens          int                `json:"original_tokens"`
	OriginalChars           int                `json:"original_chars"`
	Lines                   int                `json:"lines"`
	MeasurementKind         string             `json:"measurement_kind"`
	MeasurementEncoding     string             `json:"measurement_encoding"`
	Language                string             `json:"language"` // en | zh | mixed
	ProtectedTokens         int                `json:"protected_tokens"`
	ProseTokens             int                `json:"prose_tokens"`
	ProtectedRatio          float64            `json:"protected_ratio"`
	LocalFastTokens         int                `json:"local_fast_tokens"`
	LocalFastSavedTokens    int                `json:"local_fast_saved_tokens"`
	LocalFastSavedPct       float64            `json:"local_fast_saved_pct"`
	LocalFastChanged        bool               `json:"local_fast_changed"`
	RecommendedStrategy     string             `json:"recommended_strategy"` // passthrough | local_fast | llm_compile | llm_parallel
	Reasons                 []string           `json:"reasons"`
	SuggestedDomains        []DomainSuggestion `json:"suggested_domains,omitempty"`
	EstimatedBreakEvenTurns int                `json:"estimated_break_even_turns"`
	BreakEvenBasis          string             `json:"break_even_basis,omitempty"`
}

func detectAnalysisLanguage(text string) string {
	if isEnglishOnlySource(text) {
		return "en"
	}
	for _, r := range text {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return "mixed"
		}
	}
	return "zh"
}

func extractProtectedTextAndMeasure(text, encoding string) (int, int, float64, int) {
	origCount, err := measureTokens(text, encoding)
	if err != nil || origCount.Tokens <= 0 {
		return 0, 0, 0, 0
	}
	mask := buildLocalProtectionMask(text)
	if len(mask) != len(text) {
		mask = make([]bool, len(text))
	}

	// Mark standalone multi-line embedded JSON blocks as protected structural content.
	inFence := false
	for i := 0; i < len(text); {
		rel := strings.IndexByte(text[i:], '\n')
		lineEnd := len(text)
		nextLine := len(text)
		if rel >= 0 {
			lineEnd = i + rel
			nextLine = lineEnd + 1
		}
		trimmed := strings.TrimSpace(strings.TrimSuffix(text[i:lineEnd], "\r"))
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			i = nextLine
			continue
		}
		if !inFence {
			ws := i
			for ws < lineEnd && (text[ws] == ' ' || text[ws] == '\t') {
				ws++
			}
			if ws < lineEnd && (text[ws] == '{' || text[ws] == '[') {
				if jsonEnd, ok := scanBalancedJSONEnd(text, ws); ok {
					candidate := text[ws:jsonEnd]
					if json.Valid([]byte(candidate)) {
						for k := ws; k < jsonEnd && k < len(mask); k++ {
							mask[k] = true
						}
						i = jsonEnd
						continue
					}
				}
			}
		}
		i = nextLine
	}

	var protectedSegs []string
	segStart := -1
	for i, on := range mask {
		if on && segStart < 0 {
			segStart = i
		} else if !on && segStart >= 0 {
			seg := strings.TrimSpace(text[segStart:i])
			if seg != "" {
				protectedSegs = append(protectedSegs, seg)
			}
			segStart = -1
		}
	}
	if segStart >= 0 {
		if seg := strings.TrimSpace(text[segStart:]); seg != "" {
			protectedSegs = append(protectedSegs, seg)
		}
	}

	protTok := 0
	if len(protectedSegs) > 0 {
		if protCount, mErr := measureTokens(strings.Join(protectedSegs, "\n"), encoding); mErr == nil {
			protTok = protCount.Tokens
		}
	}
	if protTok > origCount.Tokens {
		protTok = origCount.Tokens
	}
	proseTok := origCount.Tokens - protTok
	ratio := math.Round(float64(protTok)/float64(origCount.Tokens)*1000.0) / 1000.0
	return origCount.Tokens, protTok, ratio, proseTok
}

func estimateBreakEvenTurns(origTok, proseTok int, strat string, p *Profile) (int, string) {
	if strat == "passthrough" || strat == "local_fast" {
		return 0, "零 LLM 成本，无需回本轮次"
	}
	if proseTok <= 0 {
		proseTok = origTok
	}
	compIn := float64(origTok + 550)
	compOut := math.Max(30, float64(origTok)*0.75)
	expectedSavedPerTurn := math.Max(10, float64(proseTok)*0.28)

	compInPrice, compOutPrice, consPrice := 0.14, 0.28, 3.0
	basis := "按参考单价 (编 $0.14/$0.28 -> 消 $3.0/1M) 与预估散文节省(~28%)估算"
	if p != nil && (p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0 || p.ConsumerInputUSDPer1M > 0) {
		if p.ConsumerInputUSDPer1M <= 0 {
			turns := int(math.Ceil((compIn + compOut) / expectedSavedPerTurn))
			if turns < 1 {
				turns = 1
			}
			return turns, "当前方案未填消费单价，按净 Token 盈亏比与预估散文节省(~28%)估算"
		}
		compInPrice = p.CompilerInputUSDPer1M
		compOutPrice = p.CompilerOutputUSDPer1M
		consPrice = p.ConsumerInputUSDPer1M
		basis = "按当前方案美元单价与预估散文压缩率(~28%)估算"
	}
	compileCost := compIn*compInPrice + compOut*compOutPrice
	savedPerTurn := expectedSavedPerTurn * consPrice
	if savedPerTurn <= 0 {
		return 1, basis
	}
	turns := int(math.Ceil(compileCost / savedPerTurn))
	if turns < 1 {
		turns = 1
	}
	return turns, basis
}

// analyzePrompt computes deterministic token composition, Tier-0/0.5 lossless savings,
// recommended compile strategy, domain suggestions, and break-even estimate with zero LLM calls.
func analyzePrompt(text, encoding string, p *Profile) (PromptAnalysis, error) {
	if strings.TrimSpace(text) == "" {
		return PromptAnalysis{}, fmt.Errorf("分析文本不能为空")
	}
	enc := strings.TrimSpace(encoding)
	if enc == "" && p != nil {
		enc = p.TokenEncoding
	}
	enc = normalizeTokenEncoding(enc)

	origCount, err := measureTokens(text, enc)
	if err != nil {
		return PromptAnalysis{}, &TokenMeasurementError{Encoding: enc, Err: err}
	}
	origTok := origCount.Tokens
	origChars := utf8.RuneCountInString(text)
	lines := strings.Count(text, "\n") + 1

	_, protTok, protRatio, proseTok := extractProtectedTextAndMeasure(text, enc)

	_, _, localTok, localChanged := localCompressDeterministic(text, enc, nil)
	if !localChanged && (strings.Contains(text, "\x1b") || strings.Contains(text, "\r")) {
		_, _, toolTok, toolChanged := localCompressToolResult(text, enc, nil)
		if toolChanged && toolTok < origTok {
			localTok = toolTok
			localChanged = true
		}
	}
	if !localChanged || localTok >= origTok {
		localTok = origTok
		localChanged = false
	}
	localSaved := origTok - localTok
	localPct := 0.0
	if origTok > 0 && localSaved > 0 {
		localPct = math.Round(float64(localSaved)/float64(origTok)*1000.0) / 10.0
	}

	suggestions := suggestDomainsForText(text, 2)
	isNonProse := isNonProsePayload(text)
	trimmedRunes := utf8.RuneCountInString(strings.TrimSpace(text))
	willParallel := shouldCompileInChunks(CompileReq{Text: text, Strategy: "deep", ParallelChunks: true})

	strat := "llm_compile"
	var reasons []string
	switch {
	case isNonProse:
		if localChanged {
			strat = "local_fast"
			reasons = append(reasons, fmt.Sprintf("识别为纯 JSON/结构化载荷，本地无损压缩可立即节省 %d tok (-%.1f%%)", localSaved, localPct))
		} else {
			strat = "passthrough"
			reasons = append(reasons, "识别为紧凑非散文载荷（代码围栏或已紧凑 JSON），建议原样直通 (<1ms)")
		}
	case trimmedRunes < autoMinLLMRunes || origTok < autoMinLLMTokens:
		if localChanged {
			strat = "local_fast"
			reasons = append(reasons, fmt.Sprintf("短文本 (<%d 字或 <%d tok) 存在冗余格式，推荐 local_fast (<1ms) 节省 %d tok", autoMinLLMRunes, autoMinLLMTokens, localSaved))
		} else {
			strat = "passthrough"
			reasons = append(reasons, fmt.Sprintf("短文本 (<%d 字或 <%d tok) 低于 LLM 压缩收益阈值，建议原样直通避免膨胀与往返耗时", autoMinLLMRunes, autoMinLLMTokens))
		}
	case protRatio >= 0.65 && proseTok < 35:
		if localChanged {
			strat = "local_fast"
			reasons = append(reasons, fmt.Sprintf("高字面量占比 (%.1f%% 为代码/路径/JSON，散文仅 %d tok)，推荐 local_fast (<1ms)", protRatio*100, proseTok))
		} else {
			strat = "passthrough"
			reasons = append(reasons, fmt.Sprintf("高字面量占比 (%.1f%% 为不可改写结构，散文仅 %d tok)，不建议调用 LLM", protRatio*100, proseTok))
		}
	default:
		if willParallel {
			strat = "llm_parallel"
			reasons = append(reasons, "长文本超过并行分块阈值，推荐并行语义编译并配合缓存复用")
		} else {
			strat = "llm_compile"
			reasons = append(reasons, fmt.Sprintf("可压缩散文 %d tok，适合高密度巴别语编译", proseTok))
		}
		if protRatio >= 0.65 {
			reasons = append(reasons, fmt.Sprintf("注意: %.1f%% 内容属于受保护字面量（代码/路径/JSON），LLM 净降幅上限主要受散文占比约束", protRatio*100))
		}
		if localChanged {
			reasons = append(reasons, fmt.Sprintf("仅本地无损预清理即可先省 %d tok (-%.1f%%)", localSaved, localPct))
		}
	}

	turns, basis := estimateBreakEvenTurns(origTok, proseTok, strat, p)
	return PromptAnalysis{
		OriginalTokens:          origTok,
		OriginalChars:           origChars,
		Lines:                   lines,
		MeasurementKind:         origCount.Kind,
		MeasurementEncoding:     origCount.Encoding,
		Language:                detectAnalysisLanguage(text),
		ProtectedTokens:         protTok,
		ProseTokens:             proseTok,
		ProtectedRatio:          protRatio,
		LocalFastTokens:         localTok,
		LocalFastSavedTokens:    localSaved,
		LocalFastSavedPct:       localPct,
		LocalFastChanged:        localChanged,
		RecommendedStrategy:     strat,
		Reasons:                 reasons,
		SuggestedDomains:        suggestions,
		EstimatedBreakEvenTurns: turns,
		BreakEvenBasis:          basis,
	}, nil
}

func runCLIAnalyze(args []string, stdin io.Reader, stdinIsTTY bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	fs.SetOutput(stderr)

	file := fs.String("f", "", "从文件读取待分析文本")
	globPattern := fs.String("glob", "", "批量扫描匹配文件（支持 ** 递归）")
	encoding := fs.String("encoding", "", "Token 计数编码：estimate | cl100k_base | o200k_base")
	profileName := fs.String("profile", "", "可选配置方案名称（仅用于继承编码和美元单价，不需要 API Key）")
	jsonOut := fs.Bool("json", false, "以结构化 JSON 输出分析报告")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "用法: babel analyze [-f 文件 | -glob 模式 | 文本] [-encoding cl100k_base|o200k_base] [-profile 方案] [-json]\n\n零 LLM 调用、无需 API Key，快速评估 Token 构成、受保护字面量占比、本地无损空间、推荐策略与领域词典。\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	var profilePtr *Profile
	if strings.TrimSpace(*profileName) != "" || strings.TrimSpace(*encoding) == "" {
		cfg := loadConfig()
		if prof, err := resolveCompileProfile(cfg, CompileReq{Profile: strings.TrimSpace(*profileName)}); err == nil {
			profilePtr = &prof
		} else if strings.TrimSpace(*profileName) != "" {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
	}

	if pattern := strings.TrimSpace(*globPattern); pattern != "" {
		if strings.TrimSpace(*file) != "" || fs.NArg() > 0 {
			return writeCLIError(stderr, stdout, *jsonOut, "-glob 不能与 -f 或位置文本同时使用")
		}
		matches, err := expandCLIGlob(pattern)
		if err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("解析 -glob 失败: %v", err))
		}
		if len(matches) == 0 {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("未匹配到任何文件: %s", pattern))
		}
		type globAnalysisItem struct {
			File     string          `json:"file"`
			Error    string          `json:"error,omitempty"`
			Analysis *PromptAnalysis `json:"analysis,omitempty"`
		}
		items := make([]globAnalysisItem, 0, len(matches))
		totalOrig, totalLocalSaved := 0, 0
		domainCounts := map[string]int{}
		failed := 0
		for _, m := range matches {
			rawBytes, readErr := os.ReadFile(m.fullPath)
			if readErr != nil {
				failed++
				items = append(items, globAnalysisItem{File: m.relPath, Error: readErr.Error()})
				continue
			}
			a, aErr := analyzePrompt(string(rawBytes), *encoding, profilePtr)
			if aErr != nil {
				failed++
				items = append(items, globAnalysisItem{File: m.relPath, Error: aErr.Error()})
				continue
			}
			totalOrig += a.OriginalTokens
			totalLocalSaved += a.LocalFastSavedTokens
			for _, d := range a.SuggestedDomains {
				domainCounts[d.Name]++
			}
			items = append(items, globAnalysisItem{File: m.relPath, Analysis: &a})
		}
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"total_files":             len(matches),
				"failed":                  failed,
				"total_original_tokens":   totalOrig,
				"total_local_fast_saved":  totalLocalSaved,
				"suggested_domain_counts": domainCounts,
				"files":                   items,
			})
		} else {
			fmt.Fprintf(stdout, "Babel Analyze 批量诊断 (%d 文件)\n", len(matches))
			for _, item := range items {
				if item.Error != "" {
					fmt.Fprintf(stdout, "  [ERR] %-32s %s\n", item.File, item.Error)
					continue
				}
				a := item.Analysis
				domNames := "common"
				if len(a.SuggestedDomains) > 0 {
					var names []string
					for _, d := range a.SuggestedDomains {
						names = append(names, d.Name)
					}
					domNames = strings.Join(names, ",")
				}
				fmt.Fprintf(stdout, "  %-32s %5d tok | 保护%4.0f%% | 本地-%d tok | 建议:%-12s | 领域:%s\n",
					item.File, a.OriginalTokens, a.ProtectedRatio*100, a.LocalFastSavedTokens, a.RecommendedStrategy, domNames)
			}
			fmt.Fprintf(stdout, "\n汇总: 原文 %d tok | 零成本本地可即省 %d tok\n", totalOrig, totalLocalSaved)
		}
		if failed > 0 {
			return 1
		}
		return 0
	}

	var input string
	switch {
	case strings.TrimSpace(*file) != "":
		rawBytes, readErr := os.ReadFile(*file)
		if readErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("无法读取文件 %s: %v", *file, readErr))
		}
		input = string(rawBytes)
	case fs.NArg() > 0:
		input = strings.Join(fs.Args(), " ")
	case !stdinIsTTY:
		rawBytes, readErr := io.ReadAll(stdin)
		if readErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("读取 stdin 失败: %v", readErr))
		}
		input = string(rawBytes)
	default:
		fs.Usage()
		return 2
	}

	res, err := analyzePrompt(input, *encoding, profilePtr)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, res)
		return 0
	}

	fmt.Fprintf(stdout, "Babel Analyze 压缩潜力诊断 (0 LLM / 0 API Key)\n")
	fmt.Fprintf(stdout, "  文本规模: %d tok [%s/%s] · %d 字符 · %d 行 · 语言 %s\n",
		res.OriginalTokens, res.MeasurementEncoding, res.MeasurementKind, res.OriginalChars, res.Lines, res.Language)
	fmt.Fprintf(stdout, "  结构构成: 受保护字面量 %d tok (%.1f%%) | 可压缩散文 %d tok\n",
		res.ProtectedTokens, res.ProtectedRatio*100, res.ProseTokens)
	if res.LocalFastChanged {
		fmt.Fprintf(stdout, "  本地无损: %d -> %d tok (确定性节省 %d tok, -%.1f%%)\n",
			res.OriginalTokens, res.LocalFastTokens, res.LocalFastSavedTokens, res.LocalFastSavedPct)
	} else {
		fmt.Fprintf(stdout, "  本地无损: 0 tok（无冗余空白、注释或未紧凑 JSON）\n")
	}
	fmt.Fprintf(stdout, "  推荐策略: %s\n", res.RecommendedStrategy)
	for _, r := range res.Reasons {
		fmt.Fprintf(stdout, "    - %s\n", r)
	}
	if res.EstimatedBreakEvenTurns > 0 {
		fmt.Fprintf(stdout, "  预估回本: 约 %d 轮复用 (%s)\n", res.EstimatedBreakEvenTurns, res.BreakEvenBasis)
	} else {
		fmt.Fprintf(stdout, "  预估回本: 0 轮 (%s)\n", res.BreakEvenBasis)
	}
	if len(res.SuggestedDomains) > 0 {
		var tags []string
		var names []string
		for _, d := range res.SuggestedDomains {
			tags = append(tags, fmt.Sprintf("%s(score=%d)", d.Name, d.Score))
			names = append(names, d.Name)
		}
		fmt.Fprintf(stdout, "  推荐领域: %s (可传 -domains %s 或 -domains auto)\n",
			strings.Join(tags, ", "), strings.Join(names, ","))
	} else {
		fmt.Fprintf(stdout, "  推荐领域: common（基础公共逻辑）\n")
	}
	return 0
}
