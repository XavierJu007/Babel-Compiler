package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/pipeline"
	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

type compilerTestResponse struct {
	ProbeResult
	TestKind string `json:"test_kind"`
}

type upstreamTestRequest struct {
	Protocol    string `json:"protocol"` // openai | anthropic | gemini
	UpstreamURL string `json:"upstream_url"`
	APIKey      string `json:"api_key"`
	Model       string `json:"model"`
	ProfileName string `json:"profile_name"`
}

type upstreamTestResponse struct {
	OK          bool   `json:"ok"`
	TestKind    string `json:"test_kind"`
	Protocol    string `json:"protocol"`
	Configured  bool   `json:"configured"`
	Reachable   bool   `json:"reachable"`
	AuthChecked bool   `json:"auth_checked"`
	StatusCode  int    `json:"status_code,omitempty"`
	LatencyMS   int64  `json:"latency_ms"`
	TargetURL   string `json:"target_url"`
	Model       string `json:"model,omitempty"`
	Detail      string `json:"detail"`
	Hint        string `json:"hint,omitempty"`
}

type proxyChainTestRequest struct {
	Protocol       string `json:"protocol"` // openai | anthropic | gemini
	UpstreamURL    string `json:"upstream_url"`
	UpstreamAPIKey string `json:"upstream_api_key"`
	Model          string `json:"model"`
	ProfileName    string `json:"profile_name"`
	SampleText     string `json:"sample_text"`
	DryRun         *bool  `json:"dry_run"`
}

type proxyChainTestResponse struct {
	OK                 bool                    `json:"ok"`
	TestKind           string                  `json:"test_kind"`
	Protocol           string                  `json:"protocol"`
	UpstreamConfigured bool                    `json:"upstream_configured"`
	UpstreamForwarded  bool                    `json:"upstream_forwarded"`
	UpstreamStatus     int                     `json:"upstream_status,omitempty"`
	TargetURL          string                  `json:"target_url"`
	Model              string                  `json:"model,omitempty"`
	Decision           string                  `json:"decision"`
	ReasonCode         telemetry.ReasonCode    `json:"reason_code"`
	ReasonLabel        string                  `json:"reason_label"`
	OriginalTokens     int                     `json:"original_tokens"`
	CompiledTokens     int                     `json:"compiled_tokens"`
	SavedTokens        int                     `json:"saved_tokens"`
	SavingsPct         float64                 `json:"savings_pct"`
	LatencyMS          int64                   `json:"latency_ms"`
	Stages             []telemetry.StageTiming `json:"stages"`
	Detail             string                  `json:"detail"`
	Hint               string                  `json:"hint,omitempty"`
}

// handleTestCompiler handles POST /api/test/compiler (and /api/config/test).
func handleTestCompiler(w http.ResponseWriter, r *http.Request) {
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

	var req struct {
		ProfileName     string  `json:"profile_name"`
		APIKey          string  `json:"api_key"`
		BaseURL         string  `json:"base_url"`
		Model           string  `json:"model"`
		DisableThinking *bool   `json:"disable_thinking"`
		ReasoningEffort *string `json:"reasoning_effort"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
		return
	}

	cfg := loadConfig()
	name := strings.TrimSpace(req.ProfileName)
	var prof Profile
	if name == "" {
		prof = getActiveProfile(cfg, "")
	} else {
		prof = cfg.Profiles[name]
		prof.Name = name
	}

	effectiveTestBaseURL := req.BaseURL
	if strings.TrimSpace(effectiveTestBaseURL) != "" &&
		strings.TrimSpace(effectiveTestBaseURL) == sanitizeURLCredentialsForDisplay(prof.BaseURL) {
		effectiveTestBaseURL = prof.BaseURL
	}
	updated, err := applyRequestCompilerCredentials(prof, effectiveTestBaseURL, req.APIKey)
	if err != nil {
		_ = json.NewEncoder(w).Encode(compilerTestResponse{
			ProbeResult: ProbeResult{
				OK:     false,
				Detail: err.Error(),
				Hint:   "更换请求地址时，请重新输入该地址对应的明文 API Key；env:VAR 需通过本机 CLI (-save-config) 配置",
			},
			TestKind: "compiler",
		})
		return
	}
	prof = updated
	if model := strings.TrimSpace(req.Model); model != "" {
		prof.Model = model
	}
	if req.DisableThinking != nil {
		prof.DisableThinking = *req.DisableThinking
	}
	if req.ReasoningEffort != nil {
		if err := validateReasoningEffort(*req.ReasoningEffort); err != nil {
			eff := effectiveCompilerProfile(prof)
			_ = json.NewEncoder(w).Encode(compilerTestResponse{
				ProbeResult: ProbeResult{
					OK:        false,
					Detail:    err.Error(),
					Hint:      "reasoning_effort 仅支持 none / minimal / low",
					TargetURL: sanitizeURLCredentialsForDisplay(compilerRequestURL(eff.BaseURL)),
					Model:     strings.TrimSpace(eff.Model),
				},
				TestKind: "compiler",
			})
			return
		}
		prof.ReasoningEffort = normalizeReasoningEffort(*req.ReasoningEffort)
	}

	res := probeProfileContext(r.Context(), prof)
	_ = json.NewEncoder(w).Encode(compilerTestResponse{
		ProbeResult: res,
		TestKind:    "compiler",
	})
}

func resolveProfileUpstreamBaseForTest(prof Profile, kind protocol.Kind, override string) string {
	if raw := strings.TrimSpace(override); raw != "" {
		return raw
	}
	uc := protocol.UpstreamConfig{
		OpenAI:    prof.UpstreamOpenAI,
		Anthropic: prof.UpstreamAnthropic,
		Gemini:    prof.UpstreamGemini,
		Fallback:  prof.UpstreamURL,
	}
	return uc.ResolveBase("", kind)
}

func buildUpstreamProbeTarget(kind protocol.Kind, baseURL, model string) (string, string, error) {
	switch kind {
	case protocol.KindAnthropic:
		if model == "" {
			model = "claude-3-5-haiku-latest"
		}
		return protocol.BuildAnthropicMessagesURL(baseURL), model, nil
	case protocol.KindGemini:
		if model == "" {
			model = "gemini-2.5-flash"
		}
		u, err := protocol.BuildGeminiProxyURL(baseURL, "/v1beta/models/"+model+":generateContent", "")
		return u, model, err
	case protocol.KindResponses:
		if model == "" {
			model = "gpt-4o-mini"
		}
		return protocol.BuildOpenAIResponsesURL(baseURL), model, nil
	default:
		if model == "" {
			model = "gpt-4o-mini"
		}
		return protocol.BuildOpenAICompletionsURL(baseURL), model, nil
	}
}

// handleTestUpstream handles POST /api/test/upstream.
// It tests ONLY the configured (or explicitly supplied) upstream provider without ever using Babel's compiler API key.
func handleTestUpstream(w http.ResponseWriter, r *http.Request) {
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

	var req upstreamTestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
		return
	}

	kind := protocol.NormalizeKind(req.Protocol)
	if kind != protocol.KindOpenAI && kind != protocol.KindResponses && kind != protocol.KindAnthropic && kind != protocol.KindGemini {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "protocol 仅支持 openai / responses / anthropic / gemini"})
		return
	}

	cfg := loadConfig()
	prof := getActiveProfile(cfg, strings.TrimSpace(req.ProfileName))
	if req.ProfileName != "" {
		if saved, ok := cfg.Profiles[strings.TrimSpace(req.ProfileName)]; ok {
			prof = saved
		}
	}

	upstreamOverride := strings.TrimSpace(req.UpstreamURL)
	// Preserve stored URL when caller echoes back display-sanitized URL.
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

	baseURL := resolveProfileUpstreamBaseForTest(prof, kind, upstreamOverride)
	if baseURL == "" {
		hint := fmt.Sprintf("请在「设置 → 接入与上游」填写 %s 上游地址，或运行 babel -profile %s -upstream-%s <URL> -save-config", kind, firstNonEmpty(prof.Name, "default"), string(kind))
		_ = json.NewEncoder(w).Encode(upstreamTestResponse{
			OK:         false,
			TestKind:   "upstream",
			Protocol:   string(kind),
			Configured: false,
			Reachable:  false,
			Detail:     fmt.Sprintf("未配置 %s 上游地址（Babel 不会回退使用编译模型地址）", kind),
			Hint:       hint,
		})
		return
	}

	targetURL, model, err := buildUpstreamProbeTarget(kind, baseURL, strings.TrimSpace(req.Model))
	if err != nil {
		_ = json.NewEncoder(w).Encode(upstreamTestResponse{
			OK:         false,
			TestKind:   "upstream",
			Protocol:   string(kind),
			Configured: true,
			TargetURL:  sanitizeURLCredentialsForDisplay(baseURL),
			Detail:     err.Error(),
		})
		return
	}
	if err := validateOutboundURL(targetURL); err != nil {
		_ = json.NewEncoder(w).Encode(upstreamTestResponse{
			OK:         false,
			TestKind:   "upstream",
			Protocol:   string(kind),
			Configured: true,
			TargetURL:  sanitizeURLCredentialsForDisplay(targetURL),
			Detail:     "上游地址未通过出站安全校验: " + err.Error(),
		})
		return
	}
	if isProxySelfTarget(r, targetURL) {
		_ = json.NewEncoder(w).Encode(upstreamTestResponse{
			OK:         false,
			TestKind:   "upstream",
			Protocol:   string(kind),
			Configured: true,
			TargetURL:  sanitizeURLCredentialsForDisplay(targetURL),
			Detail:     "上游地址指向当前 Babel 自身监听地址，已拒绝循环探测",
		})
		return
	}

	// Never borrow Babel's compiler API key for upstream probes!
	callerKey := strings.TrimSpace(req.APIKey)
	if isEnvSecretRef(callerKey) {
		_ = json.NewEncoder(w).Encode(upstreamTestResponse{
			OK:         false,
			TestKind:   "upstream",
			Protocol:   string(kind),
			Configured: true,
			TargetURL:  sanitizeURLCredentialsForDisplay(targetURL),
			Detail:     "上游测试不允许传入 env:VAR 引用，请直接提供临时明文 Key 或留空仅测连通性",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	var body []byte
	switch kind {
	case protocol.KindAnthropic:
		body, _ = json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 1,
			"messages":   []map[string]any{{"role": "user", "content": "ping"}},
		})
	case protocol.KindGemini:
		body, _ = json.Marshal(map[string]any{
			"contents":         []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "ping"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 1},
		})
	case protocol.KindResponses:
		body, _ = json.Marshal(map[string]any{
			"model":             model,
			"input":             "ping",
			"max_output_tokens": 1,
		})
	default:
		body, _ = json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 1,
			"messages":   []map[string]any{{"role": "user", "content": "ping"}},
		})
	}

	started := time.Now()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		_ = json.NewEncoder(w).Encode(upstreamTestResponse{
			OK:         false,
			TestKind:   "upstream",
			Protocol:   string(kind),
			Configured: true,
			TargetURL:  sanitizeURLCredentialsForDisplay(targetURL),
			Detail:     err.Error(),
		})
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if kind == protocol.KindAnthropic {
		httpReq.Header.Set("anthropic-version", "2023-06-01")
	}
	authChecked := callerKey != ""
	if authChecked {
		switch kind {
		case protocol.KindAnthropic:
			httpReq.Header.Set("x-api-key", callerKey)
		case protocol.KindGemini:
			httpReq.Header.Set("x-goog-api-key", callerKey)
		default:
			httpReq.Header.Set("Authorization", "Bearer "+callerKey)
		}
	}

	resp, err := newOutboundHTTPClient(12 * time.Second).Do(httpReq)
	latency := time.Since(started).Milliseconds()
	if err != nil {
		_ = json.NewEncoder(w).Encode(upstreamTestResponse{
			OK:          false,
			TestKind:    "upstream",
			Protocol:    string(kind),
			Configured:  true,
			Reachable:   false,
			AuthChecked: authChecked,
			LatencyMS:   latency,
			TargetURL:   sanitizeURLCredentialsForDisplay(targetURL),
			Model:       model,
			Detail:      "上游连接失败: " + sanitizeOutboundError(err).Error(),
			Hint:        "请检查网络连通性、代理环境变量以及上游地址是否正确。",
		})
		return
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	res := upstreamTestResponse{
		TestKind:    "upstream",
		Protocol:    string(kind),
		Configured:  true,
		Reachable:   true,
		AuthChecked: authChecked,
		StatusCode:  resp.StatusCode,
		LatencyMS:   latency,
		TargetURL:   sanitizeURLCredentialsForDisplay(targetURL),
		Model:       model,
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		res.OK = true
		res.Detail = fmt.Sprintf("上游连接与鉴权验证通过（HTTP %d，%dms）", resp.StatusCode, latency)
	case !authChecked && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadRequest):
		// Unauthenticated connectivity reachability probe succeeded cleanly!
		res.OK = true
		res.Detail = fmt.Sprintf("上游地址网络可达（HTTP %d，%dms；未携带客户端密钥，仅校验连通性）", resp.StatusCode, latency)
		res.Hint = "客户端通过 Babel 发起请求时会携带自身登录态或 API Key 完成鉴权。"
	default:
		res.OK = false
		res.Detail = fmt.Sprintf("上游返回 HTTP %d: %s", resp.StatusCode, redactUpstreamErrorExcerpt(rawResp))
		res.Hint = "请确认上游地址路径、模型名称或临时提供的上游密钥是否有效。"
	}
	_ = json.NewEncoder(w).Encode(res)
}

// handleTestProxy handles POST /api/test/proxy.
// It exercises the real protocol extraction + local/LLM compression pipeline and upstream route check,
// and optionally forwards to the configured upstream if the caller supplies an upstream_api_key.
func handleTestProxy(w http.ResponseWriter, r *http.Request) {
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

	var req proxyChainTestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
		return
	}

	kind := protocol.NormalizeKind(req.Protocol)
	if kind == "" {
		kind = protocol.KindOpenAI
	}
	if kind != protocol.KindOpenAI && kind != protocol.KindResponses && kind != protocol.KindAnthropic && kind != protocol.KindGemini {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "protocol 仅支持 openai / responses / anthropic / gemini"})
		return
	}

	cfg := loadConfig()
	prof := getActiveProfile(cfg, strings.TrimSpace(req.ProfileName))
	if req.ProfileName != "" {
		if saved, ok := cfg.Profiles[strings.TrimSpace(req.ProfileName)]; ok {
			prof = saved
		}
	}

	baseURL := resolveProfileUpstreamBaseForTest(prof, kind, req.UpstreamURL)
	upstreamConfigured := baseURL != ""
	targetURL := ""
	model := strings.TrimSpace(req.Model)
	if upstreamConfigured {
		var err error
		targetURL, model, err = buildUpstreamProbeTarget(kind, baseURL, model)
		if err != nil {
			_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
				OK:                 false,
				TestKind:           "proxy",
				Protocol:           string(kind),
				UpstreamConfigured: false,
				Detail:             err.Error(),
			})
			return
		}
		if err := validateOutboundURL(targetURL); err != nil {
			_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
				OK:                 false,
				TestKind:           "proxy",
				Protocol:           string(kind),
				UpstreamConfigured: false,
				TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
				Detail:             "上游地址未通过出站安全校验: " + err.Error(),
			})
			return
		}
		if isProxySelfTarget(r, targetURL) {
			_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
				OK:                 false,
				TestKind:           "proxy",
				Protocol:           string(kind),
				UpstreamConfigured: false,
				TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
				Detail:             "上游地址指向当前 Babel 自身监听地址，已拒绝循环测试",
			})
			return
		}
	}

	sample := strings.TrimSpace(req.SampleText)
	if sample == "" {
		sample = "You are a senior software engineering assistant. Please carefully review every single code change, make sure that you always preserve all exact CLI flags such as `--json`, all HTTP endpoints such as `/api/config`, and all numeric limits such as timeout <= 30s and retries >= 3. Never drop error handling or silently swallow errors."
	}

	started := time.Now()
	trace := pipeline.NewStageTrace()

	// Stage 1: Extract blocks using protocol shape.
	tExtract := time.Now()
	origTokens := countProxyTokens(sample, prof.TokenEncoding)
	trace.Record(pipeline.StageExtractBlocks, "ok", time.Since(tExtract), fmt.Sprintf("协议 %s 提取 1 个系统提示词块（%d tok）", kind, origTokens))

	// Stage 2: Local deterministic compression.
	tLocal := time.Now()
	localComp, _, localTok, localChanged := localCompressDeterministic(sample, prof.TokenEncoding, nil)
	localSaved := 0
	if localChanged && localTok > 0 && localTok < origTokens {
		localSaved = origTokens - localTok
		trace.Record(pipeline.StageLocalCompress, "ok", time.Since(tLocal), fmt.Sprintf("本地压缩节省 %d Token", localSaved))
	} else {
		localComp = sample
		localTok = origTokens
		trace.Record(pipeline.StageLocalCompress, "skipped", time.Since(tLocal), "本地压缩无进一步缩减")
	}

	// Stage 3/4/5: Check cache / validate.
	tVal := time.Now()
	issues := checkDeterministicInvariants(sample, localComp, nil)
	valStatus := "ok"
	valDetail := "本地字面量、数值与模态不变量校验通过"
	if len(issues) > 0 {
		valStatus = "fallback"
		valDetail = "不变量校验未通过，回退原文"
		localComp = sample
		localTok = origTokens
		localSaved = 0
	}
	trace.Record(pipeline.StageValidate, valStatus, time.Since(tVal), valDetail)

	isDryRun := snapshotProxyPolicy().DryRun
	if req.DryRun != nil {
		isDryRun = *req.DryRun
	}

	upstreamForwarded := false
	upstreamStatus := 0
	callerKey := strings.TrimSpace(req.UpstreamAPIKey)
	if isEnvSecretRef(callerKey) {
		_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
			OK:                 false,
			TestKind:           "proxy",
			Protocol:           string(kind),
			UpstreamConfigured: upstreamConfigured,
			TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
			Model:              model,
			Detail:             "代理测试不允许传入 env:VAR 引用，请直接提供临时明文 Key 或留空仅测本地压缩与路由",
		})
		return
	}
	if upstreamConfigured && callerKey != "" {
		tFwd := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		forwardedPrompt := localComp
		if isDryRun {
			forwardedPrompt = sample
		}
		var body []byte
		switch kind {
		case protocol.KindAnthropic:
			body, _ = json.Marshal(map[string]any{
				"model":      model,
				"max_tokens": 8,
				"system":     forwardedPrompt,
				"messages":   []map[string]any{{"role": "user", "content": "reply OK"}},
			})
		case protocol.KindGemini:
			body, _ = json.Marshal(map[string]any{
				"systemInstruction": map[string]any{"parts": []map[string]any{{"text": forwardedPrompt}}},
				"contents":          []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "reply OK"}}}},
				"generationConfig":  map[string]any{"maxOutputTokens": 8},
			})
		case protocol.KindResponses:
			body, _ = json.Marshal(map[string]any{
				"model":             model,
				"instructions":      forwardedPrompt,
				"input":             "reply OK",
				"max_output_tokens": 16,
			})
		default:
			body, _ = json.Marshal(map[string]any{
				"model":      model,
				"max_tokens": 8,
				"messages": []map[string]any{
					{"role": "system", "content": forwardedPrompt},
					{"role": "user", "content": "reply OK"},
				},
			})
		}
		fwdReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
		if err == nil {
			fwdReq.Header.Set("Content-Type", "application/json")
			switch kind {
			case protocol.KindAnthropic:
				fwdReq.Header.Set("anthropic-version", "2023-06-01")
				fwdReq.Header.Set("x-api-key", callerKey)
			case protocol.KindGemini:
				fwdReq.Header.Set("x-goog-api-key", callerKey)
			default:
				fwdReq.Header.Set("Authorization", "Bearer "+callerKey)
			}
			if resp, doErr := newOutboundHTTPClient(15 * time.Second).Do(fwdReq); doErr == nil {
				upstreamStatus = resp.StatusCode
				upstreamForwarded = resp.StatusCode >= 200 && resp.StatusCode < 300
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				if upstreamForwarded {
					trace.Record(pipeline.StageUpstreamForward, "ok", time.Since(tFwd), fmt.Sprintf("上游转发完成 HTTP %d", resp.StatusCode))
				} else {
					trace.Record(pipeline.StageUpstreamForward, "failed", time.Since(tFwd), fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode))
				}
			} else {
				trace.Record(pipeline.StageUpstreamForward, "failed", time.Since(tFwd), sanitizeOutboundError(doErr).Error())
			}
		}
	} else if !upstreamConfigured {
		trace.Record(pipeline.StageUpstreamForward, "failed", 0, fmt.Sprintf("未配置 %s 上游地址", kind))
	} else {
		trace.Record(pipeline.StageUpstreamForward, "skipped", 0, "未提供临时上游密钥，仅验证本地压缩流水线与上游路由配置")
	}

	dec := pipeline.ResolveDecision(pipeline.RequestSummaryInput{
		DryRun:             isDryRun,
		Mutated:            localSaved > 0 && !isDryRun,
		HasBlocks:          true,
		OriginalTokens:     origTokens,
		SentTokens:         localTok,
		SavedTokens:        localSaved,
		LocalFastSaved:     localSaved,
		UsedLocal:          localSaved > 0,
		CompilerConfigured: isCompilerConfigured(prof),
		CompileLatency:     time.Since(started),
		Trace:              trace,
	})

	ok := upstreamConfigured && (callerKey == "" || upstreamForwarded)
	detail := fmt.Sprintf("代理链路检查完成：%s（%d → %d tok，节省 %.1f%%）", dec.ReasonLabel, origTokens, localTok, dec.SavingsPct())
	hint := ""
	if !upstreamConfigured {
		detail = fmt.Sprintf("压缩流水线已执行，但未配置 %s 上游地址，实际客户端请求将被 400 拒绝", kind)
		hint = fmt.Sprintf("请先配置 %s 上游地址后再通过客户端接入 Babel。", kind)
	} else if callerKey == "" {
		hint = "如需连同上游模型一起端到端实测，可在测试表单中临时填入该上游的 API Key，或直接从客户端发一条消息。"
	}

	_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
		OK:                 ok,
		TestKind:           "proxy",
		Protocol:           string(kind),
		UpstreamConfigured: upstreamConfigured,
		UpstreamForwarded:  upstreamForwarded,
		UpstreamStatus:     upstreamStatus,
		TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
		Model:              model,
		Decision:           string(dec.Outcome),
		ReasonCode:         dec.Reason,
		ReasonLabel:        dec.ReasonLabel,
		OriginalTokens:     origTokens,
		CompiledTokens:     localTok,
		SavedTokens:        localSaved,
		SavingsPct:         dec.SavingsPct(),
		LatencyMS:          time.Since(started).Milliseconds(),
		Stages:             trace.Stages(),
		Detail:             detail,
		Hint:               hint,
	})
}
