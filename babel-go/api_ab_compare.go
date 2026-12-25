package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	abEvalUpstreamTimeout     = 60 * time.Second
	abEvalMaxCompletionTokens = 1024
)

type abEvalRequest struct {
	Text             string `json:"text"`
	Domain           string `json:"domain,omitempty"`
	Profile          string `json:"profile,omitempty"`
	Question         string `json:"question,omitempty"`
	UpstreamProtocol string `json:"upstream_protocol,omitempty"` // "openai" | "anthropic" | "gemini"
	UpstreamURL      string `json:"upstream_url,omitempty"`
	UpstreamModel    string `json:"upstream_model,omitempty"`
	UpstreamAPIKey   string `json:"upstream_api_key,omitempty"` // in-memory only, NEVER persisted or logged
	RunUpstream      bool   `json:"run_upstream,omitempty"`
}

type abEvalValidation struct {
	Status  string   `json:"status"`
	Method  string   `json:"method,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Issues  []string `json:"issues,omitempty"`
}

type abEvalResponse struct {
	Original             string            `json:"original"`
	Compiled             string            `json:"compiled"`
	OrigTokens           int               `json:"orig_tokens"`
	CompTokens           int               `json:"comp_tokens"`
	SavedTokens          int               `json:"saved_tokens"`
	SavedPct             float64           `json:"saved_pct"`
	CompileMs            int64             `json:"compile_ms"`
	AdoptedChunks        int               `json:"adopted_chunks,omitempty"`
	FallbackChunks       int               `json:"fallback_chunks,omitempty"`
	TotalChunks          int               `json:"total_chunks,omitempty"`
	Validation           *abEvalValidation `json:"validation,omitempty"`
	UpstreamRan          bool              `json:"upstream_ran"`
	UpstreamError        string            `json:"upstream_error,omitempty"`
	OrigReply            string            `json:"orig_reply,omitempty"`
	CompReply            string            `json:"comp_reply,omitempty"`
	OrigLatencyMs        *int64            `json:"orig_latency_ms,omitempty"`
	CompLatencyMs        *int64            `json:"comp_latency_ms,omitempty"`
	OrigPromptTokens     *int              `json:"orig_prompt_tokens,omitempty"`
	CompPromptTokens     *int              `json:"comp_prompt_tokens,omitempty"`
	OrigCompletionTokens *int              `json:"orig_completion_tokens,omitempty"`
	CompCompletionTokens *int              `json:"comp_completion_tokens,omitempty"`
	OverlapScore         *float64          `json:"overlap_score,omitempty"`
	NetUSDDelta          *float64          `json:"net_usd_delta,omitempty"`
}

type abEvalExecOpts struct {
	HTTPRequest         *http.Request
	UpstreamKey         string // optional pre-resolved key (CLI reads env var; never logged/persisted)
	AllowEnvKeyFallback bool   // HTTP path: only fall back to BABEL_EVAL_UPSTREAM_KEY on server-configured origin
	AllowEmptyKey       bool
}

func upstreamCredentialOrigin(raw string, stripUser bool) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	if !stripUser && u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		if scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port, true
}

func sameUpstreamCredentialOrigin(configuredBase, overrideURL string) bool {
	cfgOrigin, cfgOK := upstreamCredentialOrigin(configuredBase, true)
	ovOrigin, ovOK := upstreamCredentialOrigin(overrideURL, false)
	return cfgOK && ovOK && cfgOrigin == ovOrigin
}

type abEvalUpstreamArmResult struct {
	Reply            string
	LatencyMs        int64
	PromptTokens     int
	CompletionTokens int
	Err              error
}

func sanitizeABEvalError(msg, secretKey string) string {
	clean := redactSecrets(redactURLQuerySecret(strings.TrimSpace(msg)))
	if k := strings.TrimSpace(secretKey); k != "" {
		clean = strings.ReplaceAll(clean, k, "[REDACTED]")
	}
	return clean
}

// handleCompileABEval handles POST /api/compile/ab-eval for the Web Console A/B Fidelity Lab.
func handleCompileABEval(w http.ResponseWriter, r *http.Request) {
	if !authorizeAPIAuthToken(r) {
		writeUnauthorizedAPI(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 POST"})
		return
	}

	var req abEvalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "无效 JSON 请求"})
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "待对比提示词 text 不能为空"})
		return
	}
	if !utf8.ValidString(req.Text) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "text 不是有效的 UTF-8 文本"})
		return
	}
	// HTTP endpoint must never accept env:VAR references for arbitrary env var disclosure.
	if isEnvSecretRef(strings.TrimSpace(req.UpstreamAPIKey)) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "HTTP 接口不允许传入 env:VAR 引用，请直接提供临时明文 upstream_api_key 或在服务端设置 BABEL_EVAL_UPSTREAM_KEY"})
		return
	}

	upstreamKey := strings.TrimSpace(req.UpstreamAPIKey)
	allowEnvKeyFallback := upstreamKey == ""
	// Clear secret from struct immediately so it cannot accidentally be inspected later.
	req.UpstreamAPIKey = ""

	res, statusCode, err := executeABEval(proxyForwardContext(r), req, abEvalExecOpts{
		HTTPRequest:         r,
		UpstreamKey:         upstreamKey,
		AllowEnvKeyFallback: allowEnvKeyFallback,
	})
	if err != nil {
		if statusCode <= 0 {
			statusCode = http.StatusBadRequest
		}
		w.WriteHeader(statusCode)
		detail := sanitizeABEvalError(err.Error(), upstreamKey)
		if allowEnvKeyFallback {
			detail = sanitizeABEvalError(detail, os.Getenv("BABEL_EVAL_UPSTREAM_KEY"))
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": detail})
		return
	}
	_ = json.NewEncoder(w).Encode(res)
}

func executeABEval(ctx context.Context, req abEvalRequest, opts abEvalExecOpts) (abEvalResponse, int, error) {
	if strings.TrimSpace(req.Text) == "" {
		return abEvalResponse{}, http.StatusBadRequest, fmt.Errorf("待对比提示词 text 不能为空")
	}
	if !utf8.ValidString(req.Text) {
		return abEvalResponse{}, http.StatusBadRequest, fmt.Errorf("text 不是有效的 UTF-8 文本")
	}

	domains, domErr := parseDomainFlagList(req.Domain, nil)
	if domErr != nil {
		return abEvalResponse{}, http.StatusBadRequest, domErr
	}

	cfg := loadConfig()
	prof, profErr := resolveCompileProfile(cfg, CompileReq{Profile: strings.TrimSpace(req.Profile)})
	if profErr != nil {
		return abEvalResponse{}, http.StatusBadRequest, profErr
	}

	compileStarted := time.Now()
	tracker := newRequestUsageTracker(compileStarted)
	compileCtx := withModelCallOrigin(withRequestUsageTracker(ctx, tracker), modelCallOriginManualWorkbench, "", "")

	compileReq := CompileReq{
		Profile:               prof.Name,
		Text:                  req.Text,
		Domains:               domains,
		Strategy:              "deep",
		ParallelChunks:        true,
		Verify:                true,
		StrictGate:            false,
		AutoRepairLiterals:    true,
		SkipAuditIfNotShorter: true,
	}
	compileRes, compileErr := doCompileContext(compileCtx, compileReq)
	if compileErr != nil {
		status := http.StatusBadGateway
		var valErr *ValidationError
		if errors.As(compileErr, &valErr) {
			if valErr.Validation.Status == "failed" {
				status = http.StatusUnprocessableEntity
			}
		} else if strings.Contains(compileErr.Error(), "未设置 API Key") || strings.Contains(compileErr.Error(), "配置方案不存在") {
			status = http.StatusBadRequest
		}
		return abEvalResponse{}, status, compileErr
	}

	origTok := compileRes.Stats.OriginalTokens
	compTok := compileRes.Stats.CompiledTokens
	if origTok <= 0 {
		if m, err := measureTokens(req.Text, prof.TokenEncoding); err == nil {
			origTok = m.Tokens
		}
	}
	if compTok <= 0 && compileRes.Compiled != "" {
		if m, err := measureTokens(compileRes.Compiled, prof.TokenEncoding); err == nil {
			compTok = m.Tokens
		}
	}
	savedTok := origTok - compTok
	if savedTok < 0 {
		savedTok = 0
	}
	savedPct := 0.0
	if origTok > 0 {
		savedPct = telemetry.RoundPct(float64(savedTok) / float64(origTok) * 100)
	}

	var valInfo *abEvalValidation
	if compileRes.Validation.Status != "" {
		valInfo = &abEvalValidation{
			Status:  compileRes.Validation.Status,
			Method:  compileRes.Validation.Method,
			Summary: validationSummary(compileRes.Validation),
			Issues:  append([]string(nil), compileRes.Validation.Issues...),
		}
	}

	out := abEvalResponse{
		Original:       req.Text,
		Compiled:       compileRes.Compiled,
		OrigTokens:     origTok,
		CompTokens:     compTok,
		SavedTokens:    savedTok,
		SavedPct:       savedPct,
		CompileMs:      compileRes.ElapsedMs,
		AdoptedChunks:  compileRes.AdoptedChunks,
		FallbackChunks: compileRes.FallbackChunks,
		TotalChunks:    compileRes.TotalChunks,
		Validation:     valInfo,
		UpstreamRan:    false,
	}

	obs := tracker.snapshotObservations()
	compilerCostUSD := obs.compilerCostUSD + obs.validatorCostUSD

	if !req.RunUpstream {
		if delta, ok := computeABEvalNetUSDDelta(prof, strings.TrimSpace(req.UpstreamProtocol), strings.TrimSpace(req.UpstreamModel), savedTok, compilerCostUSD); ok {
			out.NetUSDDelta = &delta
		}
		return out, http.StatusOK, nil
	}

	// Step 2: Optional 2-arm live Role-1 upstream comparison (NEVER borrowing Role-2 compiler key!).
	protoRaw := strings.TrimSpace(req.UpstreamProtocol)
	if protoRaw == "" {
		protoRaw = "openai"
	}
	kind := protocol.NormalizeKind(protoRaw)
	if kind != protocol.KindOpenAI && kind != protocol.KindResponses && kind != protocol.KindAnthropic && kind != protocol.KindGemini {
		out.UpstreamError = "upstream_protocol 仅支持 openai / anthropic / gemini"
		return out, http.StatusOK, nil
	}

	upstreamOverride := strings.TrimSpace(req.UpstreamURL)
	switch kind {
	case protocol.KindOpenAI, protocol.KindResponses:
		if upstreamOverride != "" && upstreamOverride == sanitizeURLCredentialsForDisplay(prof.UpstreamOpenAI) {
			upstreamOverride = prof.UpstreamOpenAI
		}
	case protocol.KindAnthropic:
		if upstreamOverride != "" && upstreamOverride == sanitizeURLCredentialsForDisplay(prof.UpstreamAnthropic) {
			upstreamOverride = prof.UpstreamAnthropic
		}
	case protocol.KindGemini:
		if upstreamOverride != "" && upstreamOverride == sanitizeURLCredentialsForDisplay(prof.UpstreamGemini) {
			upstreamOverride = prof.UpstreamGemini
		}
	}

	// Strictly resolve Role-1 upstream URL — NEVER fall back to prof.BaseURL (Role-2 compiler URL).
	configuredBase := resolveProfileUpstreamBaseForTest(prof, kind, "")
	baseURL := resolveProfileUpstreamBaseForTest(prof, kind, upstreamOverride)
	if baseURL == "" {
		out.UpstreamError = fmt.Sprintf("未配置 %s 上游地址（Babel 绝不会回退使用编译模型地址）", kind)
		return out, http.StatusOK, nil
	}

	upstreamKey := strings.TrimSpace(opts.UpstreamKey)
	envKeyWithheld := false
	if upstreamKey == "" && opts.AllowEnvKeyFallback {
		envKey := strings.TrimSpace(os.Getenv("BABEL_EVAL_UPSTREAM_KEY"))
		if envKey != "" {
			rawReqURL := strings.TrimSpace(req.UpstreamURL)
			if rawReqURL == "" || sameUpstreamCredentialOrigin(configuredBase, rawReqURL) {
				upstreamKey = envKey
			} else {
				envKeyWithheld = true
			}
		}
	}

	targetURL, model, buildErr := buildUpstreamProbeTarget(kind, baseURL, strings.TrimSpace(req.UpstreamModel))
	if buildErr != nil {
		out.UpstreamError = sanitizeABEvalError(buildErr.Error(), upstreamKey)
		return out, http.StatusOK, nil
	}
	if err := validateOutboundURL(targetURL); err != nil {
		out.UpstreamError = "上游地址未通过出站安全校验: " + sanitizeABEvalError(err.Error(), upstreamKey)
		return out, http.StatusOK, nil
	}
	if opts.HTTPRequest != nil && isProxySelfTarget(opts.HTTPRequest, targetURL) {
		out.UpstreamError = "上游地址指向当前 Babel 自身监听地址，已拒绝循环调用"
		return out, http.StatusOK, nil
	}

	parsedTarget, parseErr := url.Parse(targetURL)
	if parseErr != nil {
		out.UpstreamError = "上游地址解析失败: " + sanitizeABEvalError(parseErr.Error(), upstreamKey)
		return out, http.StatusOK, nil
	}
	if upstreamKey == "" && !opts.AllowEmptyKey && !isOutboundLoopback(parsedTarget.Hostname()) {
		if envKeyWithheld {
			out.UpstreamError = "自定义 upstream_url 与服务端配置上游源（scheme+host+port）不一致，必须显式提供 upstream_api_key（绝不会向任意地址发送服务端 BABEL_EVAL_UPSTREAM_KEY）"
		} else {
			out.UpstreamError = "执行远端上游对比需要提供 upstream_api_key 或设置环境变量 BABEL_EVAL_UPSTREAM_KEY（Babel 绝不会借用编译模型 Key）"
		}
		return out, http.StatusOK, nil
	}

	question := strings.TrimSpace(req.Question)
	if question == "" {
		if isEnglishOnlySource(req.Text) {
			question = "List the key rules, hard constraints, forbidden actions, and required verification steps from the instructions above."
		} else {
			question = "请列出上述规则中的核心要求、硬性约束、禁止事项与必须执行的验证步骤。"
		}
	}

	upCtx, cancel := context.WithTimeout(withActiveServerSelfLoopGuard(ctx), abEvalUpstreamTimeout)
	defer cancel()

	var armA, armB abEvalUpstreamArmResult
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		armA = callABEvalUpstreamArm(upCtx, kind, targetURL, model, upstreamKey, req.Text, question, prof.TokenEncoding)
	}()
	go func() {
		defer wg.Done()
		armB = callABEvalUpstreamArm(upCtx, kind, targetURL, model, upstreamKey, compileRes.Compiled, question, prof.TokenEncoding)
	}()
	wg.Wait()

	if armA.Err != nil || armB.Err != nil {
		var parts []string
		if armA.Err != nil {
			parts = append(parts, "Arm A(原文): "+sanitizeABEvalError(armA.Err.Error(), upstreamKey))
		}
		if armB.Err != nil {
			parts = append(parts, "Arm B(压缩): "+sanitizeABEvalError(armB.Err.Error(), upstreamKey))
		}
		out.UpstreamError = strings.Join(parts, "；")
		return out, http.StatusOK, nil
	}

	out.UpstreamRan = true
	out.OrigReply = armA.Reply
	out.CompReply = armB.Reply
	origLat := armA.LatencyMs
	compLat := armB.LatencyMs
	out.OrigLatencyMs = &origLat
	out.CompLatencyMs = &compLat
	origPT := armA.PromptTokens
	compPT := armB.PromptTokens
	out.OrigPromptTokens = &origPT
	out.CompPromptTokens = &compPT
	if armA.CompletionTokens > 0 || armB.CompletionTokens > 0 {
		origCT := armA.CompletionTokens
		compCT := armB.CompletionTokens
		out.OrigCompletionTokens = &origCT
		out.CompCompletionTokens = &compCT
	}
	overlap := computeReplyOverlapScore(armA.Reply, armB.Reply)
	out.OverlapScore = &overlap

	savedPromptTok := savedTok
	if armA.PromptTokens > 0 && armB.PromptTokens > 0 {
		savedPromptTok = armA.PromptTokens - armB.PromptTokens
	}
	if delta, ok := computeABEvalNetUSDDelta(prof, string(kind), model, savedPromptTok, compilerCostUSD); ok {
		out.NetUSDDelta = &delta
	}
	return out, http.StatusOK, nil
}

func computeABEvalNetUSDDelta(prof Profile, proto, upstreamModel string, savedPromptTokens int, compilerCostUSD float64) (float64, bool) {
	snap, _ := resolveConsumerPricingSnapshot(prof, proto, upstreamModel)
	consumerRate := snap.ConsumerInputUSDPer1M
	if consumerRate <= 0 && strings.TrimSpace(upstreamModel) != "" {
		if mp, ok := estimateModelPricing(upstreamModel); ok && mp.InputUSDPer1M > 0 {
			consumerRate = mp.InputUSDPer1M
		}
	}
	if consumerRate <= 0 && compilerCostUSD <= 0 {
		return 0, false
	}
	grossSavedUSD := float64(savedPromptTokens) * consumerRate / 1e6
	net := grossSavedUSD - compilerCostUSD
	if math.IsNaN(net) || math.IsInf(net, 0) {
		return 0, false
	}
	return math.Round(net*1e6) / 1e6, true
}

func callABEvalUpstreamArm(ctx context.Context, kind protocol.Kind, targetURL, model, apiKey, systemContext, question, encoding string) abEvalUpstreamArmResult {
	var body []byte
	var err error
	switch kind {
	case protocol.KindAnthropic:
		body, err = json.Marshal(map[string]any{
			"model":       model,
			"max_tokens":  abEvalMaxCompletionTokens,
			"temperature": 0,
			"system":      systemContext,
			"messages":    []map[string]any{{"role": "user", "content": question}},
		})
	case protocol.KindGemini:
		body, err = json.Marshal(map[string]any{
			"systemInstruction": map[string]any{
				"parts": []map[string]any{{"text": systemContext}},
			},
			"contents": []map[string]any{
				{"role": "user", "parts": []map[string]any{{"text": question}}},
			},
			"generationConfig": map[string]any{
				"temperature":     0,
				"maxOutputTokens": abEvalMaxCompletionTokens,
			},
		})
	case protocol.KindResponses:
		body, err = json.Marshal(map[string]any{
			"model":             model,
			"instructions":      systemContext,
			"input":             question,
			"temperature":       0,
			"max_output_tokens": abEvalMaxCompletionTokens,
		})
	default:
		body, err = json.Marshal(map[string]any{
			"model":       model,
			"temperature": 0,
			"max_tokens":  abEvalMaxCompletionTokens,
			"messages": []map[string]any{
				{"role": "system", "content": systemContext},
				{"role": "user", "content": question},
			},
		})
	}
	if err != nil {
		return abEvalUpstreamArmResult{Err: err}
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return abEvalUpstreamArmResult{Err: sanitizeOutboundError(err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if kind == protocol.KindAnthropic {
		httpReq.Header.Set("anthropic-version", "2023-06-01")
	}
	if apiKey != "" {
		switch kind {
		case protocol.KindAnthropic:
			httpReq.Header.Set("x-api-key", apiKey)
		case protocol.KindGemini:
			httpReq.Header.Set("x-goog-api-key", apiKey)
		default:
			httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}

	started := time.Now()
	resp, err := newOutboundHTTPClient(abEvalUpstreamTimeout).Do(httpReq)
	latency := time.Since(started).Milliseconds()
	if err != nil {
		return abEvalUpstreamArmResult{LatencyMs: latency, Err: sanitizeOutboundError(err)}
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxModelResponseBytes+1))
	if readErr != nil {
		return abEvalUpstreamArmResult{LatencyMs: latency, Err: fmt.Errorf("读取上游响应失败: %w", readErr)}
	}
	if len(raw) > maxModelResponseBytes {
		return abEvalUpstreamArmResult{LatencyMs: latency, Err: fmt.Errorf("上游响应超过 %d 字节上限", maxModelResponseBytes)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return abEvalUpstreamArmResult{
			LatencyMs: latency,
			Err:       fmt.Errorf("上游返回 HTTP %d: %s", resp.StatusCode, sanitizeABEvalError(redactUpstreamErrorExcerpt(raw), apiKey)),
		}
	}

	reply, promptTok, compTok, parseErr := parseABEvalUpstreamResponse(kind, raw)
	if parseErr != nil {
		return abEvalUpstreamArmResult{LatencyMs: latency, Err: parseErr}
	}
	if promptTok <= 0 {
		if m, mErr := measureTokens(systemContext+"\n"+question, encoding); mErr == nil {
			promptTok = m.Tokens
		}
	}
	if compTok <= 0 && reply != "" {
		if m, mErr := measureTokens(reply, encoding); mErr == nil {
			compTok = m.Tokens
		}
	}
	return abEvalUpstreamArmResult{
		Reply:            reply,
		LatencyMs:        latency,
		PromptTokens:     promptTok,
		CompletionTokens: compTok,
	}
}

func parseABEvalUpstreamResponse(kind protocol.Kind, raw []byte) (reply string, promptTok int, compTok int, err error) {
	switch kind {
	case protocol.KindAnthropic:
		var doc struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return "", 0, 0, fmt.Errorf("解析 Anthropic 响应失败: %v", err)
		}
		var sb strings.Builder
		for _, blk := range doc.Content {
			if blk.Text != "" {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(blk.Text)
			}
		}
		return strings.TrimSpace(sb.String()), doc.Usage.InputTokens, doc.Usage.OutputTokens, nil

	case protocol.KindGemini:
		var doc struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
			UsageMetadata struct {
				PromptTokenCount     int `json:"promptTokenCount"`
				CandidatesTokenCount int `json:"candidatesTokenCount"`
			} `json:"usageMetadata"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Candidates) == 0 {
			return "", 0, 0, fmt.Errorf("解析 Gemini 响应失败")
		}
		var sb strings.Builder
		for _, part := range doc.Candidates[0].Content.Parts {
			if part.Text != "" {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(part.Text)
			}
		}
		return strings.TrimSpace(sb.String()), doc.UsageMetadata.PromptTokenCount, doc.UsageMetadata.CandidatesTokenCount, nil

	case protocol.KindResponses:
		var doc struct {
			OutputText string `json:"output_text"`
			Output     []struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return "", 0, 0, fmt.Errorf("解析 OpenAI Responses 响应失败: %v", err)
		}
		txt := strings.TrimSpace(doc.OutputText)
		if txt == "" {
			var sb strings.Builder
			for _, item := range doc.Output {
				for _, c := range item.Content {
					if c.Text != "" {
						if sb.Len() > 0 {
							sb.WriteByte('\n')
						}
						sb.WriteString(c.Text)
					}
				}
			}
			txt = strings.TrimSpace(sb.String())
		}
		return txt, doc.Usage.InputTokens, doc.Usage.OutputTokens, nil

	default:
		var doc struct {
			Choices []struct {
				Message struct {
					Content any `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Choices) == 0 {
			return "", 0, 0, fmt.Errorf("解析 OpenAI 响应失败")
		}
		var txt string
		switch c := doc.Choices[0].Message.Content.(type) {
		case string:
			txt = strings.TrimSpace(c)
		case []any:
			var sb strings.Builder
			for _, part := range c {
				if m, ok := part.(map[string]any); ok {
					if t, ok := m["text"].(string); ok && t != "" {
						if sb.Len() > 0 {
							sb.WriteByte('\n')
						}
						sb.WriteString(t)
					}
				}
			}
			txt = strings.TrimSpace(sb.String())
		}
		return txt, doc.Usage.PromptTokens, doc.Usage.CompletionTokens, nil
	}
}

// computeReplyOverlapScore computes a deterministic bilingual lexical + structural
// similarity score in [0.0, 1.0] between Arm A (original) and Arm B (compiled) replies.
func computeReplyOverlapScore(a, b string) float64 {
	ta := strings.TrimSpace(a)
	tb := strings.TrimSpace(b)
	if ta == tb {
		return 1.0
	}
	if ta == "" || tb == "" {
		return 0.0
	}
	lexA := extractEvalLexicalTokens(ta)
	lexB := extractEvalLexicalTokens(tb)
	lexScore := diceOverlap(lexA, lexB)

	techA := extractEvalStructuralTokens(ta)
	techB := extractEvalStructuralTokens(tb)

	linesA := countNonEmptyLines(ta)
	linesB := countNonEmptyLines(tb)
	lineRatio := 1.0
	if linesA > 0 && linesB > 0 {
		if linesA < linesB {
			lineRatio = float64(linesA) / float64(linesB)
		} else {
			lineRatio = float64(linesB) / float64(linesA)
		}
	}

	var score float64
	if len(techA) > 0 || len(techB) > 0 {
		techScore := diceOverlap(techA, techB)
		score = 0.55*lexScore + 0.35*techScore + 0.10*lineRatio
	} else {
		score = 0.85*lexScore + 0.15*lineRatio
	}
	if score < 0 {
		score = 0
	}
	if score > 1 {
		score = 1
	}
	return math.Round(score*10000) / 10000
}

func extractEvalLexicalTokens(s string) map[string]bool {
	out := make(map[string]bool)
	var asciiBuf strings.Builder
	var cjkRun []rune
	flushASCII := func() {
		if asciiBuf.Len() > 0 {
			out[strings.ToLower(asciiBuf.String())] = true
			asciiBuf.Reset()
		}
	}
	flushCJK := func() {
		for i, r := range cjkRun {
			out[string(r)] = true
			if i+1 < len(cjkRun) {
				out[string([]rune{r, cjkRun[i+1]})] = true
			}
		}
		cjkRun = cjkRun[:0]
	}
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			asciiBuf.WriteRune(r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r):
			flushASCII()
			cjkRun = append(cjkRun, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

func extractEvalStructuralTokens(s string) map[string]bool {
	out := make(map[string]bool)
	for tok := range technicalTokens(s) {
		out[strings.ToLower(tok)] = true
	}
	for _, cl := range codeLiterals(s) {
		if trimmed := strings.TrimSpace(cl.body); trimmed != "" {
			out[strings.ToLower(trimmed)] = true
		}
	}
	return out
}

func diceOverlap(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1.0
	}
	if len(a) == 0 || len(b) == 0 {
		return 0.0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	return (2.0 * float64(inter)) / float64(len(a)+len(b))
}

func countNonEmptyLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}
