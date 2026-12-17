package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

type TokenMeasurementError struct {
	Encoding string
	Err      error
}

func (e *TokenMeasurementError) Error() string {
	return fmt.Sprintf("Token 计数不可用（%s）: %v", e.Encoding, e.Err)
}

func (e *TokenMeasurementError) Unwrap() error { return e.Err }

func normalizeValidationMode(mode string) string {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return "compare"
	}
	return mode
}

func validateValidationMode(mode string) error {
	switch normalizeValidationMode(mode) {
	case "compare", "blind":
		return nil
	default:
		return fmt.Errorf("未知验证模式 %q；仅支持 compare 或 blind", mode)
	}
}

// normalizeReasoningEffort 收敛到受支持的低延迟取值；空串表示不注入该字段。
func normalizeReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "default":
		return ""
	case "none", "minimal", "low":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

func validateReasoningEffort(effort string) error {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "default", "none", "minimal", "low":
		return nil
	default:
		return fmt.Errorf("未知 reasoning_effort %q；仅支持 none / minimal / low", effort)
	}
}

func validateProfilePricing(compIn, compOut, consIn, cacheDiscount float64) error {
	for _, field := range []struct {
		name string
		val  float64
	}{
		{"compiler_input_usd_per_1m", compIn},
		{"compiler_output_usd_per_1m", compOut},
		{"consumer_input_usd_per_1m", consIn},
		{"cache_read_discount", cacheDiscount},
	} {
		if math.IsNaN(field.val) || math.IsInf(field.val, 0) || field.val < 0 {
			return fmt.Errorf("费率参数 %s 必须为非负有限数字", field.name)
		}
	}
	if cacheDiscount > 1 {
		return fmt.Errorf("cache_read_discount 必须在 [0, 1] 之间")
	}
	return nil
}

func isOfficialDeepSeekHost(baseURL string) bool {
	u, err := url.Parse(compilerRequestURL(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "deepseek.com" || strings.HasSuffix(host, ".deepseek.com")
}

func isOfficialOpenAIOnlyHost(baseURL string) bool {
	u, err := url.Parse(compilerRequestURL(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "openai.com" || strings.HasSuffix(host, ".openai.com") ||
		host == "generativelanguage.googleapis.com"
}

func isDeepSeekModel(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "deepseek")
}

// applyThinkingControls 按目标服务端协议注入无思考/低推理控制字段。
// 默认未配置时保持请求体零改动；
// - 官方 DeepSeek 域名（api.deepseek.com）仅发送 `thinking: {"type":"disabled"}`，避免与 reasoning_effort 冲突 400；
// - 官方 OpenAI / Gemini OpenAI-compat 域名仅发送 `reasoning_effort`，避免非标准扩展字段触发 400；
// - 本地/第三方兼容网关上的 DeepSeek 模型仅发送 reasoning_effort（关闭思考时为 "none"）与 thinking.type:"disabled"，
//   不发送 enable_thinking / chat_template_kwargs，防止严格 DeepSeek 上游节点返回 400 触发路由重试；
// - 其他非 DeepSeek 模型保持全量兼容字段（reasoning_effort + enable_thinking + chat_template_kwargs + thinking）。
func applyThinkingControls(reqBody map[string]any, p Profile) {
	effort := normalizeReasoningEffort(p.ReasoningEffort)
	if !p.DisableThinking && effort == "" {
		return
	}
	if isOfficialDeepSeekHost(p.BaseURL) {
		if p.DisableThinking || effort == "none" {
			reqBody["thinking"] = map[string]any{"type": "disabled"}
			return
		}
		reqBody["reasoning_effort"] = effort
		return
	}
	effortValue := effort
	if effortValue == "" && p.DisableThinking {
		effortValue = "none"
	}
	if isOfficialOpenAIOnlyHost(p.BaseURL) {
		if effortValue != "" {
			reqBody["reasoning_effort"] = effortValue
		}
		return
	}
	if effortValue != "" {
		reqBody["reasoning_effort"] = effortValue
	}
	if isDeepSeekModel(p.Model) {
		if p.DisableThinking && (effort == "" || effort == "none") {
			reqBody["thinking"] = map[string]any{"type": "disabled"}
		}
		return
	}
	if p.DisableThinking {
		reqBody["enable_thinking"] = false
		reqBody["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
		if effort == "" || effort == "none" {
			reqBody["thinking"] = map[string]any{"type": "disabled"}
		}
	}
}

// Explicit names must never fall back to another account/model. Empty names
// retain the existing active-profile behavior for backwards compatibility.
func resolveCompileProfile(cfg Config, req CompileReq) (Profile, error) {
	name := strings.TrimSpace(req.Profile)
	if name != "" {
		if _, exists := cfg.Profiles[name]; !exists {
			return Profile{}, fmt.Errorf("配置方案不存在: %s", name)
		}
	}
	p := getActiveProfile(cfg, name)
	var err error
	if req.allowEnvKeyOverride {
		p, err = applyCompilerCredentials(p, req.BaseURL, req.APIKey)
	} else {
		p, err = applyRequestCompilerCredentials(p, req.BaseURL, req.APIKey)
	}
	if err != nil {
		return Profile{}, err
	}
	if req.Model != "" {
		p.Model = req.Model
	}
	if req.TokenEncoding != "" {
		p.TokenEncoding = req.TokenEncoding
	}
	if req.ValidationMode != "" {
		p.ValidationMode = req.ValidationMode
	}
	if req.ReaderProfile != nil {
		p.ReaderProfile = strings.TrimSpace(*req.ReaderProfile)
	}
	if req.AuditProfile != nil {
		p.AuditProfile = strings.TrimSpace(*req.AuditProfile)
	}
	if req.FallbackProfile != nil {
		p.FallbackProfile = strings.TrimSpace(*req.FallbackProfile)
	}
	if req.DisableThinking != nil {
		p.DisableThinking = *req.DisableThinking
	}
	if req.ReasoningEffort != nil {
		if err := validateReasoningEffort(*req.ReasoningEffort); err != nil {
			return Profile{}, err
		}
		p.ReasoningEffort = *req.ReasoningEffort
	}
	if err := validateCompileStrategy(req.Strategy); err != nil {
		return Profile{}, err
	}
	if err := validateReasoningEffort(p.ReasoningEffort); err != nil {
		return Profile{}, err
	}
	p.TokenEncoding = normalizeTokenEncoding(p.TokenEncoding)
	p.ValidationMode = normalizeValidationMode(p.ValidationMode)
	p.ReasoningEffort = normalizeReasoningEffort(p.ReasoningEffort)
	if err := validateTokenEncoding(p.TokenEncoding); err != nil {
		return Profile{}, err
	}
	if err := validateValidationMode(p.ValidationMode); err != nil {
		return Profile{}, err
	}
	if p.ValidationMode == "blind" {
		if _, err := resolveReaderProfile(cfg, p); err != nil {
			return Profile{}, err
		}
	}
	if _, err := resolveAuditProfile(cfg, p, p.AuditProfile); err != nil {
		return Profile{}, err
	}
	if req.FallbackProfile != nil {
		if _, _, err := resolveFallbackProfile(cfg, p); err != nil {
			return Profile{}, err
		}
	}
	return effectiveCompilerProfile(p), nil
}

func resolveReaderProfile(cfg Config, comparator Profile) (Profile, error) {
	name := strings.TrimSpace(comparator.ReaderProfile)
	if name == "" {
		return comparator, nil
	}
	reader, ok := cfg.Profiles[name]
	if !ok {
		return Profile{}, fmt.Errorf("阅读器配置方案不存在: %s", name)
	}
	reader.Name = name
	return effectiveCompilerProfile(reader), nil
}

// resolveAuditProfile 解析校验/对照所用方案：显式名 > 编译方案上的 audit_profile
// > 编译方案本身。名字必须存在，绝不静默回退到别的账号。
func resolveAuditProfile(cfg Config, compilerProfile Profile, override string) (Profile, error) {
	name := strings.TrimSpace(override)
	if name == "" {
		name = strings.TrimSpace(compilerProfile.AuditProfile)
	}
	if name == "" {
		return compilerProfile, nil
	}
	auditor, ok := cfg.Profiles[name]
	if !ok {
		return Profile{}, fmt.Errorf("校验配置方案不存在: %s", name)
	}
	auditor.Name = name
	return effectiveCompilerProfile(auditor), nil
}

// resolveFallbackProfile 解析备用/溢出编译方案：留空或指向自身表示未配置；
// 若指向不存在的方案名则显式报错，绝不静默借用别的账号。
func resolveFallbackProfile(cfg Config, primary Profile) (Profile, bool, error) {
	name := strings.TrimSpace(primary.FallbackProfile)
	if name == "" || name == strings.TrimSpace(primary.Name) {
		return Profile{}, false, nil
	}
	fb, ok := cfg.Profiles[name]
	if !ok {
		return Profile{}, false, fmt.Errorf("备用编译方案不存在: %s", name)
	}
	fb.Name = name
	return effectiveCompilerProfile(fb), true, nil
}

type serverRuntimeOverridesState struct {
	defaultProfile    string
	upstreamURL       *string
	upstreamOpenAI    *string
	upstreamAnthropic *string
	upstreamGemini    *string
	disableThinking   *bool
	reasoningEffort   *string
}

var (
	serverRuntimeMu        sync.RWMutex
	serverRuntimeOverrides serverRuntimeOverridesState
)

func cloneOptionalStringPtr(src *string) *string {
	if src == nil {
		return nil
	}
	v := strings.TrimSpace(*src)
	return &v
}

func cloneOptionalBoolPtr(src *bool) *bool {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

// setServerRuntimeOverrides configures session-scoped defaults applied when
// running -serve / -app with CLI flags (-profile / -upstream-url / -disable-thinking / -reasoning-effort),
// without mutating babel.config.json on disk.
func setServerRuntimeOverrides(defaultProfile string, upstreamURL *string, disableThinking *bool, reasoningEffort *string) {
	setServerRuntimeOverridesWithUpstreams(defaultProfile, upstreamURL, nil, nil, nil, disableThinking, reasoningEffort)
}

func setServerRuntimeOverridesWithUpstreams(defaultProfile string, upstreamURL, upstreamOpenAI, upstreamAnthropic, upstreamGemini *string, disableThinking *bool, reasoningEffort *string) {
	serverRuntimeMu.Lock()
	serverRuntimeOverrides = serverRuntimeOverridesState{
		defaultProfile:    strings.TrimSpace(defaultProfile),
		upstreamURL:       cloneOptionalStringPtr(upstreamURL),
		upstreamOpenAI:    cloneOptionalStringPtr(upstreamOpenAI),
		upstreamAnthropic: cloneOptionalStringPtr(upstreamAnthropic),
		upstreamGemini:    cloneOptionalStringPtr(upstreamGemini),
		disableThinking:   cloneOptionalBoolPtr(disableThinking),
		reasoningEffort:   cloneOptionalStringPtr(reasoningEffort),
	}
	serverRuntimeMu.Unlock()
}

func resetServerRuntimeOverrides() {
	serverRuntimeMu.Lock()
	serverRuntimeOverrides = serverRuntimeOverridesState{}
	serverRuntimeMu.Unlock()
	clearCLIPolicyOverrides()
}

func snapshotServerRuntimeOverrides() serverRuntimeOverridesState {
	serverRuntimeMu.RLock()
	defer serverRuntimeMu.RUnlock()
	return serverRuntimeOverridesState{
		defaultProfile:    serverRuntimeOverrides.defaultProfile,
		upstreamURL:       cloneOptionalStringPtr(serverRuntimeOverrides.upstreamURL),
		upstreamOpenAI:    cloneOptionalStringPtr(serverRuntimeOverrides.upstreamOpenAI),
		upstreamAnthropic: cloneOptionalStringPtr(serverRuntimeOverrides.upstreamAnthropic),
		upstreamGemini:    cloneOptionalStringPtr(serverRuntimeOverrides.upstreamGemini),
		disableThinking:   cloneOptionalBoolPtr(serverRuntimeOverrides.disableThinking),
		reasoningEffort:   cloneOptionalStringPtr(serverRuntimeOverrides.reasoningEffort),
	}
}

func applyRuntimeUpstreamOverrides(p Profile, ovr serverRuntimeOverridesState) Profile {
	if ovr.upstreamURL != nil && strings.TrimSpace(*ovr.upstreamURL) != "" {
		p.UpstreamURL = strings.TrimSpace(*ovr.upstreamURL)
	}
	if ovr.upstreamOpenAI != nil && strings.TrimSpace(*ovr.upstreamOpenAI) != "" {
		p.UpstreamOpenAI = strings.TrimSpace(*ovr.upstreamOpenAI)
	}
	if ovr.upstreamAnthropic != nil && strings.TrimSpace(*ovr.upstreamAnthropic) != "" {
		p.UpstreamAnthropic = strings.TrimSpace(*ovr.upstreamAnthropic)
	}
	if ovr.upstreamGemini != nil && strings.TrimSpace(*ovr.upstreamGemini) != "" {
		p.UpstreamGemini = strings.TrimSpace(*ovr.upstreamGemini)
	}
	return p
}

func resolveEffectiveServerProfile(cfg Config) (Profile, string) {
	ovr := snapshotServerRuntimeOverrides()
	p := getActiveProfile(cfg, ovr.defaultProfile)
	if ovr.disableThinking != nil {
		p.DisableThinking = *ovr.disableThinking
	}
	if ovr.reasoningEffort != nil {
		p.ReasoningEffort = *ovr.reasoningEffort
	}
	p = applyRuntimeUpstreamOverrides(p, ovr)
	p.TokenEncoding = normalizeTokenEncoding(p.TokenEncoding)
	p.ValidationMode = normalizeValidationMode(p.ValidationMode)
	p.ReasoningEffort = normalizeReasoningEffort(p.ReasoningEffort)
	p = effectiveCompilerProfile(p)
	return p, strings.TrimSpace(p.UpstreamURL)
}

func resolveProxyProfile(r *http.Request, cfg Config) (Profile, error) {
	ovr := snapshotServerRuntimeOverrides()
	req := CompileReq{
		Profile:        strings.TrimSpace(r.Header.Get("X-Babel-Profile")),
		TokenEncoding:  r.Header.Get("X-Babel-Token-Encoding"),
		ValidationMode: r.Header.Get("X-Babel-Validation-Mode"),
	}
	if req.Profile == "" && ovr.defaultProfile != "" {
		req.Profile = ovr.defaultProfile
	}
	if ovr.disableThinking != nil {
		v := *ovr.disableThinking
		req.DisableThinking = &v
	}
	if ovr.reasoningEffort != nil {
		v := *ovr.reasoningEffort
		req.ReasoningEffort = &v
	}
	if values, ok := r.Header[http.CanonicalHeaderKey("X-Babel-Reader-Profile")]; ok {
		value := strings.Join(values, ",")
		req.ReaderProfile = &value
	}
	if values, ok := r.Header[http.CanonicalHeaderKey("X-Babel-Audit-Profile")]; ok {
		value := strings.Join(values, ",")
		req.AuditProfile = &value
	}
	p, err := resolveCompileProfile(cfg, req)
	if err != nil {
		return Profile{}, err
	}
	p = applyRuntimeUpstreamOverrides(p, ovr)
	return p, nil
}

type proxyRequestProfileOverrides struct {
	tokenEncoding  string
	validationMode string
	readerProfile  *string
	auditProfile   *string
}

type proxyRequestOverridesCtxKey struct{}

func extractProxyRequestProfileOverrides(r *http.Request) proxyRequestProfileOverrides {
	if r == nil {
		return proxyRequestProfileOverrides{}
	}
	var ovr proxyRequestProfileOverrides
	if v := strings.TrimSpace(r.Header.Get("X-Babel-Token-Encoding")); v != "" {
		ovr.tokenEncoding = normalizeTokenEncoding(v)
	}
	if v := strings.TrimSpace(r.Header.Get("X-Babel-Validation-Mode")); v != "" {
		ovr.validationMode = normalizeValidationMode(v)
	}
	if values, ok := r.Header[http.CanonicalHeaderKey("X-Babel-Reader-Profile")]; ok {
		v := strings.TrimSpace(strings.Join(values, ","))
		ovr.readerProfile = &v
	}
	if values, ok := r.Header[http.CanonicalHeaderKey("X-Babel-Audit-Profile")]; ok {
		v := strings.TrimSpace(strings.Join(values, ","))
		ovr.auditProfile = &v
	}
	return ovr
}

func withProxyRequestProfileOverrides(ctx context.Context, ovr proxyRequestProfileOverrides) context.Context {
	if ovr.tokenEncoding == "" && ovr.validationMode == "" && ovr.readerProfile == nil && ovr.auditProfile == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, proxyRequestOverridesCtxKey{}, ovr)
}

func proxyRequestProfileOverridesFromContext(ctx context.Context) proxyRequestProfileOverrides {
	if ctx == nil {
		return proxyRequestProfileOverrides{}
	}
	ovr, _ := ctx.Value(proxyRequestOverridesCtxKey{}).(proxyRequestProfileOverrides)
	return ovr
}

func applyProxyRequestProfileOverrides(target Profile, ovr proxyRequestProfileOverrides) Profile {
	if ovr.tokenEncoding != "" {
		target.TokenEncoding = ovr.tokenEncoding
	}
	if ovr.validationMode != "" {
		target.ValidationMode = ovr.validationMode
	}
	if ovr.readerProfile != nil {
		target.ReaderProfile = *ovr.readerProfile
	}
	if ovr.auditProfile != nil {
		target.AuditProfile = *ovr.auditProfile
	}
	return target
}
