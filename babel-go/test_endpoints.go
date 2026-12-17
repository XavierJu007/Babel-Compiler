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

type proxyProbeStage struct {
	Name       string  `json:"name"`
	Label      string  `json:"label"`
	Status     string  `json:"status"` // passed | failed | skipped | not_tested
	DurationMs float64 `json:"duration_ms"`
	Detail     string  `json:"detail,omitempty"`
}

type proxyChainTestResponse struct {
	OK                 bool                    `json:"ok"`
	Status             string                  `json:"status"` // passed | partial | failed | not_tested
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
	ProbeStages        []proxyProbeStage       `json:"probe_stages,omitempty"`
	Detail             string                  `json:"detail"`
	Hint               string                  `json:"hint,omitempty"`
}

type probeResponseRecorder struct {
	header     http.Header
	statusCode int
	body       bytes.Buffer
}

func newProbeResponseRecorder() *probeResponseRecorder {
	return &probeResponseRecorder{
		header:     make(http.Header),
		statusCode: http.StatusOK,
	}
}

func (p *probeResponseRecorder) Header() http.Header { return p.header }

func (p *probeResponseRecorder) WriteHeader(code int) { p.statusCode = code }

func (p *probeResponseRecorder) Write(b []byte) (int, error) {
	const maxCapture = 64 * 1024
	if p.body.Len() < maxCapture {
		rem := maxCapture - p.body.Len()
		if len(b) < rem {
			rem = len(b)
		}
		p.body.Write(b[:rem])
	}
	return len(b), nil
}

func (p *probeResponseRecorder) Flush() {}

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

	res := probeProfileContext(proxyForwardContext(r), prof)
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

	ctx, cancel := context.WithTimeout(withActiveServerSelfLoopGuard(proxyForwardContext(r)), 12*time.Second)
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

	baseURL := resolveProfileUpstreamBaseForTest(prof, kind, upstreamOverride)
	upstreamConfigured := baseURL != ""
	targetURL := ""
	model := strings.TrimSpace(req.Model)
	if upstreamConfigured {
		var err error
		targetURL, model, err = buildUpstreamProbeTarget(kind, baseURL, model)
		if err != nil {
			_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
				OK:                 false,
				Status:             "failed",
				TestKind:           "proxy",
				Protocol:           string(kind),
				UpstreamConfigured: false,
				ProbeStages: []proxyProbeStage{
					{Name: "upstream_config", Label: "上游配置格式", Status: "failed", Detail: err.Error()},
					{Name: "local_compression", Label: "本地压缩策略", Status: "not_tested"},
					{Name: "local_validation", Label: "本地验证", Status: "not_tested"},
					{Name: "compiler_call", Label: "编译模型调用", Status: "not_tested"},
					{Name: "live_upstream_request", Label: "实际上游请求", Status: "not_tested"},
				},
				Detail: err.Error(),
			})
			return
		}
		if err := validateOutboundURL(targetURL); err != nil {
			detail := "上游地址未通过出站安全校验: " + err.Error()
			_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
				OK:                 false,
				Status:             "failed",
				TestKind:           "proxy",
				Protocol:           string(kind),
				UpstreamConfigured: false,
				TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
				ProbeStages: []proxyProbeStage{
					{Name: "upstream_config", Label: "上游配置格式", Status: "failed", Detail: detail},
					{Name: "local_compression", Label: "本地压缩策略", Status: "not_tested"},
					{Name: "local_validation", Label: "本地验证", Status: "not_tested"},
					{Name: "compiler_call", Label: "编译模型调用", Status: "not_tested"},
					{Name: "live_upstream_request", Label: "实际上游请求", Status: "not_tested"},
				},
				Detail: detail,
			})
			return
		}
		if isProxySelfTarget(r, targetURL) {
			detail := "上游地址指向当前 Babel 自身监听地址，已拒绝循环测试"
			_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
				OK:                 false,
				Status:             "failed",
				TestKind:           "proxy",
				Protocol:           string(kind),
				UpstreamConfigured: false,
				TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
				ProbeStages: []proxyProbeStage{
					{Name: "upstream_config", Label: "上游配置格式", Status: "failed", Detail: detail},
					{Name: "local_compression", Label: "本地压缩策略", Status: "not_tested"},
					{Name: "local_validation", Label: "本地验证", Status: "not_tested"},
					{Name: "compiler_call", Label: "编译模型调用", Status: "not_tested"},
					{Name: "live_upstream_request", Label: "实际上游请求", Status: "not_tested"},
				},
				Detail: detail,
			})
			return
		}
	}

	callerKey := strings.TrimSpace(req.UpstreamAPIKey)
	if isEnvSecretRef(callerKey) {
		detail := "代理测试不允许传入 env:VAR 引用，请直接提供临时明文 Key 或留空仅测本地压缩与路由"
		_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
			OK:                 false,
			Status:             "failed",
			TestKind:           "proxy",
			Protocol:           string(kind),
			UpstreamConfigured: upstreamConfigured,
			TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
			Model:              model,
			ProbeStages: []proxyProbeStage{
				{Name: "upstream_config", Label: "上游配置格式", Status: "failed", Detail: detail},
				{Name: "local_compression", Label: "本地压缩策略", Status: "not_tested"},
				{Name: "local_validation", Label: "本地验证", Status: "not_tested"},
				{Name: "compiler_call", Label: "编译模型调用", Status: "not_tested"},
				{Name: "live_upstream_request", Label: "实际上游请求", Status: "not_tested"},
			},
			Detail: detail,
		})
		return
	}

	sample := strings.TrimSpace(req.SampleText)
	if sample == "" {
		sample = "You are a senior software engineering assistant. Please carefully review every single code change, make sure that you always preserve all exact CLI flags such as `--json`, all HTTP endpoints such as `/api/config`, and all numeric limits such as timeout <= 30s and retries >= 3. Never drop error handling or silently swallow errors."
	}

	started := time.Now()
	isDryRun := snapshotProxyPolicy().DryRun
	if req.DryRun != nil {
		isDryRun = *req.DryRun
	}

	// R2-P1-06: When caller supplies an upstream_api_key AND upstream is configured,
	// route the synthetic protocol request through the REAL local proxy pipeline end-to-end
	// (never bypassing handleStructuredProxy and never leaking Babel's compiler API key).
	if upstreamConfigured && callerKey != "" {
		var (
			proxyPath string
			body      []byte
			handlerFn http.HandlerFunc
		)
		switch kind {
		case protocol.KindAnthropic:
			proxyPath = "/v1/messages"
			body, _ = json.Marshal(map[string]any{
				"model":      model,
				"max_tokens": 8,
				"system":     sample,
				"messages":   []map[string]any{{"role": "user", "content": "reply OK"}},
			})
			handlerFn = anthropicProxyHandler
		case protocol.KindGemini:
			proxyPath = "/v1beta/models/" + model + ":generateContent"
			body, _ = json.Marshal(map[string]any{
				"systemInstruction": map[string]any{"parts": []map[string]any{{"text": sample}}},
				"contents":          []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "reply OK"}}}},
				"generationConfig":  map[string]any{"maxOutputTokens": 8},
			})
			handlerFn = geminiRouteHandler
		case protocol.KindResponses:
			proxyPath = "/v1/responses"
			body, _ = json.Marshal(map[string]any{
				"model":             model,
				"instructions":      sample,
				"input":             "reply OK",
				"max_output_tokens": 16,
			})
			handlerFn = openAIResponsesProxyHandler
		default:
			proxyPath = "/v1/chat/completions"
			body, _ = json.Marshal(map[string]any{
				"model":      model,
				"max_tokens": 8,
				"messages": []map[string]any{
					{"role": "system", "content": sample},
					{"role": "user", "content": "reply OK"},
				},
			})
			handlerFn = openAIProxyHandler
		}

		ctx, cancel := context.WithTimeout(withActiveServerSelfLoopGuard(proxyForwardContext(r)), 20*time.Second)
		defer cancel()
		probeCap := &proxyProbeCapture{upstreamURL: baseURL}
		ctx = withProxyProbeCapture(ctx, probeCap)

		internalReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1"+proxyPath, bytes.NewReader(body))
		if err != nil {
			_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
				OK:                 false,
				Status:             "failed",
				TestKind:           "proxy",
				Protocol:           string(kind),
				UpstreamConfigured: true,
				TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
				Model:              model,
				Detail:             err.Error(),
			})
			return
		}
		internalReq.Host = r.Host
		internalReq.Header.Set("Content-Type", "application/json")
		if profName := strings.TrimSpace(req.ProfileName); profName != "" {
			internalReq.Header.Set("X-Babel-Profile", profName)
		}
		if req.DryRun != nil {
			if *req.DryRun {
				internalReq.Header.Set("X-Babel-Dry-Run", "true")
			} else {
				internalReq.Header.Set("X-Babel-Dry-Run", "false")
			}
		}
		switch kind {
		case protocol.KindAnthropic:
			internalReq.Header.Set("anthropic-version", "2023-06-01")
			internalReq.Header.Set("x-api-key", callerKey)
		case protocol.KindGemini:
			internalReq.Header.Set("x-goog-api-key", callerKey)
		default:
			internalReq.Header.Set("Authorization", "Bearer "+callerKey)
		}

		rec := newProbeResponseRecorder()
		abortedMidStream := false
		func() {
			defer func() {
				if rv := recover(); rv != nil {
					if rv == http.ErrAbortHandler {
						abortedMidStream = true
						return
					}
					panic(rv)
				}
			}()
			handlerFn(rec, internalReq)
		}()

		probeCap.mu.Lock()
		completed := probeCap.completed
		evt := probeCap.event
		decision := probeCap.decision
		probeCap.mu.Unlock()

		findStage := func(name string) (telemetry.StageTiming, bool) {
			for _, st := range evt.Stages {
				if st.Name == name {
					return st, true
				}
			}
			return telemetry.StageTiming{}, false
		}
		mapStageStatus := func(st telemetry.StageTiming, found bool) string {
			if !found {
				return "not_tested"
			}
			switch st.Status {
			case "passed", "ok", "reused_validation":
				return "passed"
			case "failed", "fallback", "reused_rejection":
				return "failed"
			case "skipped", "not_applicable":
				return "skipped"
			default:
				return "not_tested"
			}
		}

		localSt, hasLocal := findStage(pipeline.StageLocalCompress)
		valSt, hasVal := findStage(pipeline.StageValidate)
		llmSt, hasLLM := findStage(pipeline.StageLLMCompile)
		upSt, _ := findStage(pipeline.StageUpstreamForward)

		upstreamStatus := evt.UpstreamStatus
		if upstreamStatus == 0 {
			upstreamStatus = rec.statusCode
		}
		upstreamForwarded := !abortedMidStream && completed && evt.UpstreamOK
		if !completed {
			upstreamForwarded = !abortedMidStream && rec.statusCode >= 200 && rec.statusCode < 300
		}

		localProbeStatus := mapStageStatus(localSt, hasLocal)
		valProbeStatus := mapStageStatus(valSt, hasVal)
		llmProbeStatus := mapStageStatus(llmSt, hasLLM)
		if hasLLM && !llmSt.Executed && llmProbeStatus == "skipped" {
			llmProbeStatus = "not_tested"
		}
		upProbeStatus := "failed"
		upProbeDetail := upSt.Detail
		if upstreamForwarded {
			upProbeStatus = "passed"
			if upProbeDetail == "" {
				upProbeDetail = fmt.Sprintf("上游端到端转发完成 HTTP %d", upstreamStatus)
			}
		} else if upProbeDetail == "" {
			if abortedMidStream {
				upProbeDetail = fmt.Sprintf("上游响应中途中断 HTTP %d", upstreamStatus)
			} else {
				upProbeDetail = fmt.Sprintf("上游转发失败 HTTP %d", upstreamStatus)
			}
		}

		probeStages := []proxyProbeStage{
			{Name: "upstream_config", Label: "上游配置格式", Status: "passed", Detail: fmt.Sprintf("已解析目标上游 %s", sanitizeURLCredentialsForDisplay(targetURL))},
			{Name: "local_compression", Label: "本地压缩策略", Status: localProbeStatus, DurationMs: localSt.DurationMs, Detail: localSt.Detail},
			{Name: "local_validation", Label: "本地验证", Status: valProbeStatus, DurationMs: valSt.DurationMs, Detail: valSt.Detail},
			{Name: "compiler_call", Label: "编译模型调用", Status: llmProbeStatus, DurationMs: llmSt.DurationMs, Detail: llmSt.Detail},
			{Name: "live_upstream_request", Label: "实际上游请求", Status: upProbeStatus, DurationMs: upSt.DurationMs, Detail: upProbeDetail},
		}

		anyExecutedFailed := !upstreamForwarded
		for _, ps := range probeStages {
			if ps.Status == "failed" {
				anyExecutedFailed = true
				break
			}
		}

		status := "passed"
		ok := true
		if anyExecutedFailed {
			status = "failed"
			ok = false
		}

		origTok := int(evt.OriginalTokens)
		savedTok := int(evt.SavedTokens)
		compTok := origTok - savedTok
		if compTok < 0 {
			compTok = 0
		}
		savingsPct := 0.0
		if origTok > 0 && savedTok > 0 {
			savingsPct = telemetry.RoundPct(float64(savedTok) * 100 / float64(origTok))
		}
		if decision == "" {
			decision = evt.Outcome
		}

		detail := fmt.Sprintf("端到端代理链路验证通过：%s（%d → %d tok，节省 %.1f%%，上游 HTTP %d）", evt.ReasonLabel, origTok, compTok, savingsPct, upstreamStatus)
		hint := ""
		if !ok {
			if !upstreamForwarded {
				detail = fmt.Sprintf("本地代理流水线已执行，但上游转发失败（HTTP %d）", upstreamStatus)
				hint = "请检查上游 API Key、模型名称与上游服务状态。"
			} else {
				detail = fmt.Sprintf("上游已响应 HTTP %d，但代理流水线内存在未通过的校验/编译阶段", upstreamStatus)
			}
		}

		_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
			OK:                 ok,
			Status:             status,
			TestKind:           "proxy",
			Protocol:           string(kind),
			UpstreamConfigured: true,
			UpstreamForwarded:  upstreamForwarded,
			UpstreamStatus:     upstreamStatus,
			TargetURL:          sanitizeURLCredentialsForDisplay(targetURL),
			Model:              model,
			Decision:           decision,
			ReasonCode:         evt.ReasonCode,
			ReasonLabel:        evt.ReasonLabel,
			OriginalTokens:     origTok,
			CompiledTokens:     compTok,
			SavedTokens:        savedTok,
			SavingsPct:         savingsPct,
			LatencyMS:          time.Since(started).Milliseconds(),
			Stages:             evt.Stages,
			ProbeStages:        probeStages,
			Detail:             detail,
			Hint:               hint,
		})
		return
	}

	// Local-only policy & pipeline probe (no upstream API key supplied, or upstream unconfigured).
	trace := pipeline.NewStageTrace()

	// Stage 1: Extract blocks using protocol shape.
	tExtract := time.Now()
	origTokens := countProxyTokens(sample, prof.TokenEncoding)
	trace.RecordObservation(pipeline.StageObservation{
		Stage:    pipeline.StageExtractBlocks,
		Executed: true,
		Status:   pipeline.StageStatusPassed,
		Duration: time.Since(tExtract),
		Detail:   fmt.Sprintf("协议 %s 提取 1 个系统提示词块（%d tok）", kind, origTokens),
	})

	// Stage 2: Local deterministic compression.
	tLocal := time.Now()
	localComp, _, localTok, localChanged := localCompressDeterministic(sample, prof.TokenEncoding, nil)
	localDur := time.Since(tLocal)
	localSaved := 0
	localStageStatus := pipeline.StageStatusSkipped
	localDetail := "本地压缩无进一步缩减"
	if localChanged && localTok > 0 && localTok < origTokens {
		localSaved = origTokens - localTok
		localStageStatus = pipeline.StageStatusPassed
		localDetail = fmt.Sprintf("本地压缩节省 %d Token", localSaved)
	} else {
		localComp = sample
		localTok = origTokens
	}
	trace.RecordObservation(pipeline.StageObservation{
		Stage:    pipeline.StageLocalCompress,
		Executed: true,
		Status:   localStageStatus,
		Duration: localDur,
		Method:   "local_fast",
		Detail:   localDetail,
	})

	// Stage 3: Local deterministic invariant validation.
	tVal := time.Now()
	issues := checkDeterministicInvariants(sample, localComp, nil)
	valDur := time.Since(tVal)
	valStageStatus := pipeline.StageStatusPassed
	valDetail := "本地保护器校验通过（字面量/数值/模态不变量，未调用语义审计模型）"
	valEvidence := []string{"本地确定性保护器校验通过", "未调用语义审计模型"}
	if len(issues) > 0 {
		valStageStatus = pipeline.StageStatusFailed
		valDetail = "不变量校验未通过，已回退原文"
		valEvidence = issues
		localComp = sample
		localTok = origTokens
		localSaved = 0
	}
	trace.RecordObservation(pipeline.StageObservation{
		Stage:    pipeline.StageValidate,
		Executed: true,
		Status:   valStageStatus,
		Duration: valDur,
		Method:   "local_guards",
		Detail:   valDetail,
		Evidence: valEvidence,
	})

	// Stage 4: Compiler & Upstream (explicitly NOT executed without upstream key).
	trace.RecordObservation(pipeline.StageObservation{
		Stage:    pipeline.StageLLMCompile,
		Executed: false,
		Status:   pipeline.StageStatusNotApplicable,
		Detail:   "本地策略检查未触发编译模型调用",
	})
	if !upstreamConfigured {
		trace.RecordObservation(pipeline.StageObservation{
			Stage:    pipeline.StageUpstreamForward,
			Executed: false,
			Status:   pipeline.StageStatusFailed,
			Detail:   fmt.Sprintf("未配置 %s 上游地址", kind),
		})
	} else {
		trace.RecordObservation(pipeline.StageObservation{
			Stage:    pipeline.StageUpstreamForward,
			Executed: false,
			Status:   pipeline.StageStatusSkipped,
			Detail:   "未提供上游 API Key，尚未完成上游端到端实测",
		})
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

	upCfgStage := proxyProbeStage{
		Name:   "upstream_config",
		Label:  "上游配置格式",
		Status: "passed",
		Detail: fmt.Sprintf("上游目标配置有效：%s", sanitizeURLCredentialsForDisplay(targetURL)),
	}
	liveUpStage := proxyProbeStage{
		Name:   "live_upstream_request",
		Label:  "实际上游请求",
		Status: "not_tested",
		Detail: "未提供上游 API Key，未向真实上游发送请求",
	}
	if !upstreamConfigured {
		upCfgStage.Status = "failed"
		upCfgStage.Detail = fmt.Sprintf("未配置 %s 上游地址", kind)
		liveUpStage.Status = "failed"
		liveUpStage.Detail = fmt.Sprintf("未配置 %s 上游地址，实际客户端请求将被 HTTP 400 拒绝", kind)
	}

	localProbeSt := "skipped"
	if localSaved > 0 {
		localProbeSt = "passed"
	}
	valProbeSt := "passed"
	if len(issues) > 0 {
		valProbeSt = "failed"
	}

	probeStages := []proxyProbeStage{
		upCfgStage,
		{Name: "local_compression", Label: "本地压缩策略", Status: localProbeSt, DurationMs: float64(localDur) / float64(time.Millisecond), Detail: localDetail},
		{Name: "local_validation", Label: "本地验证", Status: valProbeSt, DurationMs: float64(valDur) / float64(time.Millisecond), Detail: valDetail},
		{Name: "compiler_call", Label: "编译模型调用", Status: "not_tested", Detail: "本次本地链路检查未触发编译模型调用"},
		liveUpStage,
	}

	status := "partial"
	detail := "本地策略检查通过，尚未完成上游端到端验证"
	hint := "如需完成真实上游端到端实测，可在测试表单中临时填入该上游的 API Key，或直接从客户端发送一条消息。"
	if !upstreamConfigured {
		status = "failed"
		detail = fmt.Sprintf("压缩流水线已执行，但未配置 %s 上游地址，实际客户端请求将被 400 拒绝", kind)
		hint = fmt.Sprintf("请先配置 %s 上游地址后再通过客户端接入 Babel。", kind)
	} else if len(issues) > 0 {
		status = "failed"
		detail = "本地保护器不变量校验未通过，未完成代理链路验证"
		hint = "请检查输入文本中的受保护字面量与本地压缩规则。"
	}

	_ = json.NewEncoder(w).Encode(proxyChainTestResponse{
		OK:                 false,
		Status:             status,
		TestKind:           "proxy",
		Protocol:           string(kind),
		UpstreamConfigured: upstreamConfigured,
		UpstreamForwarded:  false,
		UpstreamStatus:     0,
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
		ProbeStages:        probeStages,
		Detail:             detail,
		Hint:               hint,
	})
}
