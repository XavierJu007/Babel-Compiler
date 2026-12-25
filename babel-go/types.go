package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// ModelRate configures optional per-model USD pricing per 1M tokens on a Profile.
type ModelRate struct {
	InputUSDPer1M     float64 `json:"input_usd_per_1m"`
	OutputUSDPer1M    float64 `json:"output_usd_per_1m,omitempty"`
	CacheReadDiscount float64 `json:"cache_read_discount,omitempty"`
}

// ModelRateMap maps model (or protocol:model) keys to per-model USD rates.
type ModelRateMap map[string]ModelRate

// UpstreamRouteTarget configures a single primary or fallback upstream destination
// for an UpstreamRoute. Empty APIKey preserves the caller's auth headers unchanged;
// Babel NEVER borrows the Role-2 compiler API key for upstream routing.
type UpstreamRouteTarget struct {
	URL            string `json:"url"`
	APIKey         string `json:"api_key,omitempty"`         // optional: "" forwards client auth; supports "env:VAR" or secret; NEVER borrows Role-2 compiler key!
	ModelRewrite   string `json:"model_rewrite,omitempty"`   // optional target model rewrite (e.g. "anthropic/claude-sonnet-4")
	TargetProtocol string `json:"target_protocol,omitempty"` // optional cross-protocol target: "" (same-protocol) | "openai" | "anthropic" | "gemini"
}

// UpstreamRoute defines a model-glob + protocol routing rule with ordered
// pre-first-byte failover targets.
type UpstreamRoute struct {
	ID           string                `json:"id"`
	Name         string                `json:"name"`
	Protocol     string                `json:"protocol"`      // "openai" | "anthropic" | "gemini" | "responses" | "*"
	ModelPattern string                `json:"model_pattern"` // glob pattern e.g. "claude-*", "gpt-5*", "qwen*", "*"
	Primary      UpstreamRouteTarget   `json:"primary"`
	Fallbacks    []UpstreamRouteTarget `json:"fallbacks,omitempty"`
	Enabled      bool                  `json:"enabled"`
}

// SafeUpstreamRouteTarget is the redacted API/CLI representation of an
// UpstreamRouteTarget. It never exposes plaintext API keys.
type SafeUpstreamRouteTarget struct {
	URL              string `json:"url"`
	ModelRewrite     string `json:"model_rewrite,omitempty"`
	TargetProtocol   string `json:"target_protocol,omitempty"`
	APIKeyConfigured bool   `json:"api_key_configured"`
	APIKeyMasked     string `json:"api_key_masked,omitempty"`
	APIKeySource     string `json:"api_key_source,omitempty"` // "env" | "inline" | "client_passthrough"
	APIKeyEnvRef     string `json:"api_key_env_ref,omitempty"`
}

// SafeUpstreamRoute is the redacted API/CLI representation of an UpstreamRoute.
type SafeUpstreamRoute struct {
	ID           string                    `json:"id"`
	Name         string                    `json:"name"`
	Protocol     string                    `json:"protocol"`
	ModelPattern string                    `json:"model_pattern"`
	Primary      SafeUpstreamRouteTarget   `json:"primary"`
	Fallbacks    []SafeUpstreamRouteTarget `json:"fallbacks,omitempty"`
	Enabled      bool                      `json:"enabled"`
}

// UpstreamRouteTargetInput represents an incoming target payload from POST /api/config
// or POST /api/routes/test.
type UpstreamRouteTargetInput struct {
	URL                string `json:"url"`
	APIKey             string `json:"api_key,omitempty"`
	KeepExistingAPIKey bool   `json:"keep_existing_api_key,omitempty"`
	ClearAPIKey        bool   `json:"clear_api_key,omitempty"`
	ModelRewrite       string `json:"model_rewrite,omitempty"`
	TargetProtocol     string `json:"target_protocol,omitempty"`
}

// UpstreamRouteInput represents an incoming route payload from POST /api/config
// or POST /api/routes/test.
type UpstreamRouteInput struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Protocol     string                     `json:"protocol"`
	ModelPattern string                     `json:"model_pattern"`
	Primary      UpstreamRouteTargetInput   `json:"primary"`
	Fallbacks    []UpstreamRouteTargetInput `json:"fallbacks,omitempty"`
	Enabled      bool                       `json:"enabled"`
}

// RouteTestCandidate describes a single resolved target in POST /api/routes/test
// and `babel route test` output without ever exposing any credentials.
type RouteTestCandidate struct {
	URL            string `json:"url"`
	ModelRewrite   string `json:"model_rewrite,omitempty"`
	TargetProtocol string `json:"target_protocol,omitempty"`
	AuthMode       string `json:"auth_mode"` // "client_passthrough" | "route_env" | "route_inline"
	Role           string `json:"role"`      // "primary" | "fallback"
}

// RouteTestResponse is the dry-run routing simulation result returned by
// POST /api/routes/test and `babel route test --json`.
type RouteTestResponse struct {
	Matched    bool                 `json:"matched"`
	RouteID    string               `json:"route_id,omitempty"`
	RouteName  string               `json:"route_name"`
	Candidates []RouteTestCandidate `json:"candidates"`
}

// MCPToolPolicy configures deterministic MCP tool pruning and optional
// dynamic tool injection for a Profile.
type MCPToolPolicy struct {
	BlockedServers  []string `json:"blocked_servers,omitempty"`   // e.g. ["mcp__playwright", "mcp__linear"]
	BlockedTools    []string `json:"blocked_tools,omitempty"`     // glob patterns e.g. "mcp__github__delete_*"
	AllowedServers  []string `json:"allowed_servers,omitempty"`   // always-keep override
	DynamicMode     string   `json:"dynamic_mode,omitempty"`      // "" | "off" (default) | "monotonic" | "per_turn"
	MaxDynamicTools int      `json:"max_dynamic_tools,omitempty"` // default 24 when dynamic_mode != off (range 4..200)
}

type Profile struct {
	Name              string          `json:"name"`
	APIKey            string          `json:"api_key"`
	BaseURL           string          `json:"base_url"` // Exact compiler/validation POST URL; legacy field name retained.
	Model             string          `json:"model"`
	UpstreamURL       string          `json:"upstream_url"`
	UpstreamOpenAI    string          `json:"upstream_openai,omitempty"`
	UpstreamAnthropic string          `json:"upstream_anthropic,omitempty"`
	UpstreamGemini    string          `json:"upstream_gemini,omitempty"`
	UpstreamRoutes    []UpstreamRoute `json:"upstream_routes,omitempty"`
	MCPToolPolicy     MCPToolPolicy   `json:"mcp_tool_policy,omitempty"`
	TokenEncoding     string `json:"token_encoding,omitempty"`
	ValidationMode    string `json:"validation_mode,omitempty"`
	ReaderProfile     string `json:"reader_profile,omitempty"`
	// AuditProfile 指定 compare 校验与 blind 对照使用的方案；留空沿用编译方案。
	AuditProfile string `json:"audit_profile,omitempty"`
	// FallbackProfile 指定主编译方案发生高并发溢出、限流或熔断时自动切换的备用编译方案。
	FallbackProfile string `json:"fallback_profile,omitempty"`
	// StrategyPreset 保存压缩策略预设：local_only | balanced | custom。
	StrategyPreset string `json:"strategy_preset,omitempty"`
	// DisableThinking / ReasoningEffort 只在显式配置时注入请求体，
	// 默认保持字节级不变的请求，避免非标准字段被严格端点拒绝。
	DisableThinking bool   `json:"disable_thinking,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// 可选费率配置（美元/百万 Token 与上游缓存读取折扣率 [0..1]），仅用于本地估算 ROI。
	CompilerInputUSDPer1M  float64       `json:"compiler_input_usd_per_1m,omitempty"`
	CompilerOutputUSDPer1M float64       `json:"compiler_output_usd_per_1m,omitempty"`
	ConsumerInputUSDPer1M  float64       `json:"consumer_input_usd_per_1m,omitempty"`
	CacheReadDiscount      float64       `json:"cache_read_discount,omitempty"`
	ModelRates             *ModelRateMap `json:"model_rates,omitempty"`
}

// UpstreamProfile is the decoupled product view of the user's target model provider.
type UpstreamProfile struct {
	OpenAIURL             string   `json:"openai_url"`
	AnthropicURL          string   `json:"anthropic_url"`
	GeminiURL             string   `json:"gemini_url"`
	FallbackURL           string   `json:"fallback_url"`
	ConfiguredProtocols   []string `json:"configured_protocols"`
	ConsumerInputUSDPer1M float64  `json:"consumer_input_usd_per_1m"`
	CacheReadDiscount     float64  `json:"cache_read_discount"`
}

// CompilerProfile is the decoupled product view of Babel's compression/validation model.
type CompilerProfile struct {
	Name                   string  `json:"name"`
	BaseURL                string  `json:"base_url"`
	Model                  string  `json:"model"`
	Configured             bool    `json:"configured"`
	HasAPIKey              bool    `json:"has_api_key"`
	APIKeyMasked           string  `json:"api_key_masked,omitempty"`
	ValidationMode         string  `json:"validation_mode"`
	ReaderProfile          string  `json:"reader_profile"`
	AuditProfile           string  `json:"audit_profile"`
	FallbackProfile        string  `json:"fallback_profile"`
	DisableThinking        bool    `json:"disable_thinking"`
	ReasoningEffort        string  `json:"reasoning_effort"`
	CompilerInputUSDPer1M  float64 `json:"compiler_input_usd_per_1m"`
	CompilerOutputUSDPer1M float64 `json:"compiler_output_usd_per_1m"`
}

type Config struct {
	ActiveProfile string             `json:"active_profile"`
	Profiles      map[string]Profile `json:"profiles"`
	APIKey        string             `json:"api_key,omitempty"`
	BaseURL       string             `json:"base_url,omitempty"`
	Model         string             `json:"model,omitempty"`
	UpstreamURL   string             `json:"upstream_url,omitempty"`
}

type Dialect struct {
	Name       string `json:"name"`
	Label      string `json:"label"`
	Prompt     string `json:"prompt"`
	Guidance   string `json:"-"` // Untrusted domain data; never part of the system message.
	PromptHash string `json:"prompt_hash"`
	Source     string `json:"source"`
	FilePath   string `json:"file_path"`
}

type CompileReq struct {
	Text             string   `json:"text"`
	Mode             string   `json:"mode,omitempty"` // Deprecated: legacy builtin aliases resolve to mixed.
	Domains          []string `json:"domains,omitempty"`
	Verify           bool     `json:"verify"`
	StrictGate       bool     `json:"strict_gate"`
	NoCache          bool     `json:"no_cache"`
	RequiredKeywords []string `json:"required_keywords"`
	Profile          string   `json:"profile,omitempty"`
	APIKey           string   `json:"api_key,omitempty"`
	BaseURL          string   `json:"base_url,omitempty"` // Exact POST URL override; never an inferred route.
	Model            string   `json:"model,omitempty"`
	Strategy         string   `json:"strategy,omitempty"`
	ParallelChunks   bool     `json:"parallel_chunks,omitempty"`
	TokenEncoding    string   `json:"token_encoding,omitempty"`
	ValidationMode   string   `json:"validation_mode,omitempty"`
	ReaderProfile    *string  `json:"reader_profile,omitempty"`
	AuditProfile     *string  `json:"audit_profile,omitempty"`
	FallbackProfile  *string  `json:"fallback_profile,omitempty"`
	DisableThinking  *bool    `json:"disable_thinking,omitempty"`
	ReasoningEffort  *string  `json:"reasoning_effort,omitempty"`
	// AutoRepairLiterals 仅由代理热路径/显式开关启用：本地字面量不变量失败时做至多 1 次定向修复，修复后仍须通过完整语义校验。
	AutoRepairLiterals bool `json:"auto_repair_literals,omitempty"`
	// SkipAuditIfNotShorter 仅供代理路径：候选不短于原文时无需再跑模型审计。
	SkipAuditIfNotShorter bool `json:"-"`
	// allowEnvKeyOverride 仅在本地 CLI 进程直接调用时允许临时参数使用 env:VAR 引用；
	// HTTP API 请求始终禁用请求级 env: 覆盖，防止跨接口读取任意进程环境变量。
	allowEnvKeyOverride bool
	// proxyPath 标记请求来自 /v1/* 透明代理，用于启用校验缓存等代理专属优化。
	proxyPath bool
	// preparedDialect / preparedCacheKey / preparedConfig / preparedProfile
	// 由代理热路径算好后成对透传，避免重复 loadConfig/组合词典，并保证缓存键与凭据快照严格一致。
	preparedDialect  *Dialect
	preparedCacheKey string
	preparedConfig   *Config
	preparedProfile  *Profile
}

// ValidationResult and ValidationError are aliased directly to internal/verification.
type (
	ValidationResult = verification.ValidationResult
	ValidationError  = verification.ValidationError
)

type CompileResp struct {
	Compiled       string           `json:"compiled"`
	Dialect        string           `json:"dialect"`
	Audit          string           `json:"audit,omitempty"`
	CacheHit       bool             `json:"cache_hit"`
	Strategy       string           `json:"strategy,omitempty"`
	Reason         string           `json:"reason,omitempty"`
	ElapsedMs      int64            `json:"elapsed_ms"`
	AdoptedChunks  int              `json:"adopted_chunks,omitempty"`
	FallbackChunks int              `json:"fallback_chunks,omitempty"`
	TotalChunks    int              `json:"total_chunks,omitempty"`
	Validation     ValidationResult `json:"validation"`
	Stats      struct {
		OriginalChars       int    `json:"original_chars"`
		CompiledChars       int    `json:"compiled_chars"`
		OriginalTokens      int    `json:"original_tokens"`
		CompiledTokens      int    `json:"compiled_tokens"`
		CompressionRatio    string `json:"compression_ratio"`
		MeasurementKind     string `json:"measurement_kind"`
		MeasurementSource   string `json:"measurement_source"`
		MeasurementScope    string `json:"measurement_scope"`
		MeasurementEncoding string `json:"measurement_encoding"`
		MeasurementVersion  string `json:"measurement_version"`
	} `json:"stats"`
}

type CacheEntry struct {
	Compiled string `json:"compiled"`
	// Audit is read only for compatibility with old cache files. It is never trusted.
	Audit      string `json:"audit,omitempty"`
	Model      string `json:"model"`
	Mode       string `json:"mode"`
	CreatedAt  string `json:"created_at"`
	LastAccess int64  `json:"last_access"`
}

type ProxyLog struct {
	ID                  string   `json:"id"`
	Timestamp           string   `json:"timestamp"`
	Protocol            string   `json:"protocol"`
	Dialect             string   `json:"dialect"`
	Domains             []string `json:"domains,omitempty"`
	Decision            string   `json:"decision,omitempty"`
	Reason              string   `json:"reason,omitempty"`
	Role                string   `json:"role"`
	Original            string   `json:"original"`
	Compiled            string   `json:"compiled"`
	Ratio               string   `json:"ratio"`
	CacheHit            bool     `json:"cache_hit"`
	Redacted            bool     `json:"redacted"`
	RealPromptTokens            int      `json:"real_prompt_tokens,omitempty"`
	UpstreamStatus              int      `json:"upstream_status,omitempty"`
	UpstreamCachedTokens        int      `json:"upstream_cached_tokens,omitempty"`
	UpstreamCacheCreationTokens int      `json:"upstream_cache_creation_tokens,omitempty"`
	EstOrigTokens               int      `json:"est_orig_tokens,omitempty"`
	RealBillingRatio            string   `json:"real_billing_ratio,omitempty"`
	MeasurementKind     string   `json:"measurement_kind,omitempty"`
	MeasurementEncoding string   `json:"measurement_encoding,omitempty"`
	ValidationMethod    string   `json:"validation_method,omitempty"`
	ElapsedMs           int64    `json:"elapsed_ms,omitempty"`
	Strategy            string   `json:"strategy,omitempty"`
	OriginalChars       int                      `json:"original_chars,omitempty"`
	CompiledChars       int                      `json:"compiled_chars,omitempty"`
	BodyEvicted         bool                     `json:"body_evicted,omitempty"`
	TextOmitted         bool                     `json:"text_omitted,omitempty"`
	RequestID           string                   `json:"request_id,omitempty"`
	ClientName          string                   `json:"client_name,omitempty"`
	UpstreamModel       string                   `json:"upstream_model,omitempty"`
	UpstreamRoute       string                   `json:"upstream_route,omitempty"`
	UpstreamFailovers   int                      `json:"upstream_failovers,omitempty"`
	TranslatedProtocol  string                   `json:"translated_protocol,omitempty"`
	TierRouted          string                   `json:"tier_routed,omitempty"`
	GuardAlert          string                   `json:"guard_alert,omitempty"`
	MCPFilteredTools    int                      `json:"mcp_filtered_tools,omitempty"`
	Mode                string                   `json:"mode,omitempty"` // live | dry_run | passthrough
	ReasonCode          telemetry.ReasonCode     `json:"reason_code,omitempty"`
	ReasonLabel         string                   `json:"reason_label,omitempty"`
	ReasonDetail        string                   `json:"reason_detail,omitempty"`
	BlockReasons        []telemetry.BlockReason  `json:"block_reasons,omitempty"`
	WhyAdopted          []string                 `json:"why_adopted,omitempty"`
	Stages              []telemetry.StageTiming  `json:"stages,omitempty"`
	Metering            *telemetry.MeteringDetail `json:"metering,omitempty"`
	origHash            string
	compHash            string
}

// ==================== 编译器故障熔断器 ====================

const circuitBreakerMaxTargets = 64

type cbTargetState struct {
	failures     int
	openedAt     time.Time
	halfOpenBusy bool
	probeID      uint64
	lastError    string
	lastUsed     int64
}

type CircuitBreaker struct {
	mu            sync.RWMutex
	threshold     int
	cooldown      time.Duration
	unkeyed       cbTargetState
	unkeyedSeeded bool
	targets       map[string]*cbTargetState
	activeKey     string
	seq           int64
}

func sanitizeCircuitError(reason string) string {
	trimmed := strings.TrimSpace(redactSecrets(redactURLQuerySecret(reason)))
	if trimmed == "" {
		return ""
	}
	trimmed = strings.Join(strings.Fields(trimmed), " ")
	runes := []rune(trimmed)
	if len(runes) > 220 {
		return string(runes[:220]) + "..."
	}
	return trimmed
}

func newCircuitBreaker(threshold int, cooldown time.Duration) *CircuitBreaker {
	return &CircuitBreaker{threshold: threshold, cooldown: cooldown}
}

func (cb *CircuitBreaker) stateForReadLocked(targetKey string) *cbTargetState {
	if targetKey == "" {
		targetKey = cb.activeKey
	}
	if targetKey != "" && cb.targets != nil {
		if st, ok := cb.targets[targetKey]; ok {
			return st
		}
	}
	if cb.unkeyedSeeded && len(cb.targets) == 0 {
		return &cb.unkeyed
	}
	if targetKey == "" {
		return &cb.unkeyed
	}
	return nil
}

func (cb *CircuitBreaker) ensureStateLocked(targetKey string) *cbTargetState {
	if targetKey == "" {
		targetKey = cb.activeKey
	}
	if targetKey == "" {
		return &cb.unkeyed
	}
	if cb.targets == nil {
		cb.targets = make(map[string]*cbTargetState)
	}
	if st, ok := cb.targets[targetKey]; ok {
		cb.seq++
		st.lastUsed = cb.seq
		return st
	}
	var st *cbTargetState
	if cb.unkeyedSeeded && len(cb.targets) == 0 {
		migrated := cb.unkeyed
		cb.unkeyed = cbTargetState{}
		cb.unkeyedSeeded = false
		st = &migrated
	} else {
		if len(cb.targets) >= circuitBreakerMaxTargets {
			var oldestKey string
			var oldestSeq int64
			first := true
			for k, v := range cb.targets {
				if k == cb.activeKey {
					continue
				}
				if first || v.lastUsed < oldestSeq {
					oldestKey = k
					oldestSeq = v.lastUsed
					first = false
				}
			}
			if first {
				for k, v := range cb.targets {
					if first || v.lastUsed < oldestSeq {
						oldestKey = k
						oldestSeq = v.lastUsed
						first = false
					}
				}
			}
			if oldestKey != "" {
				delete(cb.targets, oldestKey)
			}
		}
		st = &cbTargetState{}
	}
	cb.seq++
	st.lastUsed = cb.seq
	cb.targets[targetKey] = st
	if cb.activeKey == "" {
		cb.activeKey = targetKey
	}
	return st
}

func (cb *CircuitBreaker) Allow() bool {
	allowed, _ := cb.Acquire()
	return allowed
}

// IsOpen 只读快判：熔断器正处于冷却窗口内、会直接拒绝请求时返回 true。
// 它不占用半开探针，因此可以在排队/建连之前提前短路。
func (cb *CircuitBreaker) IsOpen() bool {
	return cb.IsOpenTarget("")
}

func (cb *CircuitBreaker) IsOpenTarget(targetKey string) bool {
	cb.mu.RLock()
	defer cb.mu.RUnlock()
	st := cb.stateForReadLocked(targetKey)
	if st == nil {
		return false
	}
	return st.failures >= cb.threshold && time.Since(st.openedAt) < cb.cooldown
}

// CanAdmit 只读快判：当熔断器处于 OPEN 冷却期或 HALF-OPEN 已有探针在途时返回 false，
// 避免并发请求持续入队/刷日志后又被 Acquire() 立即丢弃。
func (cb *CircuitBreaker) CanAdmit() bool {
	return cb.CanAdmitTarget("")
}

func (cb *CircuitBreaker) CanAdmitTarget(targetKey string) bool {
	cb.mu.RLock()
	defer cb.mu.RUnlock()
	st := cb.stateForReadLocked(targetKey)
	if st == nil || st.failures < cb.threshold {
		return true
	}
	if time.Since(st.openedAt) < cb.cooldown {
		return false
	}
	return !st.halfOpenBusy
}

func (cb *CircuitBreaker) Acquire() (bool, uint64) {
	return cb.AcquireTarget("")
}

func (cb *CircuitBreaker) AcquireTarget(targetKey string) (bool, uint64) {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	key := targetKey
	if key == "" {
		key = cb.activeKey
	}
	if key != "" && cb.activeKey == "" {
		cb.activeKey = key
	}
	var st *cbTargetState
	if key != "" {
		if cb.unkeyedSeeded && len(cb.targets) == 0 {
			st = cb.ensureStateLocked(key)
		} else if cb.targets != nil {
			st = cb.targets[key]
		}
	} else {
		st = &cb.unkeyed
	}
	if st == nil || st.failures < cb.threshold {
		return true, 0
	}
	if time.Since(st.openedAt) < cb.cooldown {
		return false, 0
	}
	if !st.halfOpenBusy {
		st.halfOpenBusy = true
		st.probeID++
		cb.seq++
		st.lastUsed = cb.seq
		return true, st.probeID
	}
	return false, 0
}

func (cb *CircuitBreaker) RecordSuccess() {
	cb.RecordSuccessTarget("")
}

func (cb *CircuitBreaker) RecordSuccessTarget(targetKey string) {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	key := targetKey
	if key == "" {
		key = cb.activeKey
	}
	if key != "" && cb.activeKey == "" {
		cb.activeKey = key
	}
	if key == "" {
		cb.unkeyed = cbTargetState{}
		cb.unkeyedSeeded = false
		return
	}
	if cb.unkeyedSeeded && len(cb.targets) == 0 {
		cb.unkeyed = cbTargetState{}
		cb.unkeyedSeeded = false
	}
	if cb.targets != nil {
		if st, ok := cb.targets[key]; ok {
			st.failures = 0
			st.halfOpenBusy = false
			st.openedAt = time.Time{}
			st.lastError = ""
			cb.seq++
			st.lastUsed = cb.seq
		}
	}
}

func (cb *CircuitBreaker) RecordFailure() {
	cb.RecordFailureWithReason("")
}

func (cb *CircuitBreaker) RecordFailureWithReason(reason string) {
	cb.RecordFailureWithReasonTarget("", reason)
}

func (cb *CircuitBreaker) RecordFailureWithReasonTarget(targetKey, reason string) {
	safeReason := sanitizeCircuitError(reason)
	cb.mu.Lock()
	defer cb.mu.Unlock()
	key := targetKey
	if key == "" {
		key = cb.activeKey
	}
	var st *cbTargetState
	if key == "" {
		st = &cb.unkeyed
		cb.unkeyedSeeded = true
	} else {
		st = cb.ensureStateLocked(key)
	}
	st.halfOpenBusy = false
	st.failures++
	if safeReason != "" {
		st.lastError = safeReason
	}
	if st.failures >= cb.threshold {
		st.openedAt = time.Now()
	}
}

// A caller cancellation says nothing about service health. Release a possible
// half-open probe without counting a failure or clearing previous failures.
func (cb *CircuitBreaker) ReleaseProbe(probeID uint64) {
	cb.ReleaseProbeTarget("", probeID)
}

func (cb *CircuitBreaker) ReleaseProbeTarget(targetKey string, probeID uint64) {
	if probeID == 0 {
		return
	}
	cb.mu.Lock()
	defer cb.mu.Unlock()
	st := cb.stateForReadLocked(targetKey)
	if st != nil && st.halfOpenBusy && probeID == st.probeID {
		st.halfOpenBusy = false
	}
}

func (cb *CircuitBreaker) Reset() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.unkeyed = cbTargetState{}
	cb.unkeyedSeeded = false
	cb.targets = nil
	cb.activeKey = ""
}

func compilerCBTargetKey(p Profile) string {
	eff := effectiveCompilerProfile(p)
	endpoint := compilerRequestURL(eff.BaseURL)
	credHash := emptyStringSHA256
	if resolvedKey := resolveAPIKeyBestEffort(eff.APIKey); resolvedKey != "" {
		credHash = sha256Hex(resolvedKey)
	}
	return endpoint + "\x00" + eff.Model + "\x00" + credHash
}

// SyncTarget selects the active primary target key (e.g. for /healthz, /api/logs,
// and config hot-reload) WITHOUT wiping circuit-breaker state tracked for other targets.
func (cb *CircuitBreaker) SyncTarget(targetKey string) {
	if targetKey == "" {
		return
	}
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if cb.unkeyedSeeded && len(cb.targets) == 0 {
		migrated := cb.unkeyed
		cb.unkeyed = cbTargetState{}
		cb.unkeyedSeeded = false
		cb.seq++
		migrated.lastUsed = cb.seq
		cb.targets = map[string]*cbTargetState{targetKey: &migrated}
	}
	cb.activeKey = targetKey
	if cb.targets != nil {
		if st, ok := cb.targets[targetKey]; ok {
			cb.seq++
			st.lastUsed = cb.seq
		}
	}
}

func (cb *CircuitBreaker) Status() map[string]any {
	return cb.StatusForTarget("")
}

func (cb *CircuitBreaker) StatusForTarget(targetKey string) map[string]any {
	cb.mu.RLock()
	defer cb.mu.RUnlock()
	st := cb.stateForReadLocked(targetKey)
	failures := 0
	state := "CLOSED"
	remainingSec := 0
	lastError := ""
	if st != nil {
		failures = st.failures
		lastError = st.lastError
		if st.failures >= cb.threshold {
			elapsed := time.Since(st.openedAt)
			if elapsed < cb.cooldown {
				state = "OPEN"
				remainingSec = int((cb.cooldown - elapsed).Seconds()) + 1
			} else {
				state = "HALF-OPEN"
			}
		}
	}
	out := map[string]any{
		"state":         state,
		"failures":      failures,
		"threshold":     cb.threshold,
		"remaining_sec": remainingSec,
	}
	if lastError != "" {
		out["last_error"] = lastError
	}
	return out
}

// ==================== Singleflight 防缓存击穿 ====================

type flightCall struct {
	done    chan struct{}
	res     CompileResp
	err     error
	waiters int // Joined followers, protected by flightGroup.mu.
	active  int // Callers still waiting, protected by flightGroup.mu.
	cancel  context.CancelFunc
}

type flightGroup struct {
	mu    sync.Mutex
	calls map[string]*flightCall
}

func (g *flightGroup) Do(ctx context.Context, key string, fn func(context.Context) (CompileResp, error)) (CompileResp, bool, error) {
	if err := ctx.Err(); err != nil {
		return CompileResp{}, false, err
	}
	g.mu.Lock()
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return CompileResp{}, false, err
	}
	if g.calls == nil {
		g.calls = make(map[string]*flightCall)
	}
	c, shared := g.calls[key]
	if shared {
		c.waiters++
		c.active++
	} else {
		generationCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		c = &flightCall{done: make(chan struct{}), active: 1, cancel: cancel}
		g.calls[key] = c
		go func() {
			c.res, c.err = fn(generationCtx)
			g.mu.Lock()
			// A canceled flight may already have been replaced under this key.
			if g.calls[key] == c {
				delete(g.calls, key)
			}
			g.mu.Unlock()
			close(c.done)
		}()
	}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		c.active--
		if c.active == 0 {
			// An individual caller cannot cancel work another caller still
			// needs. Once nobody is waiting, stop generation and any repair.
			c.cancel()
			if g.calls[key] == c {
				delete(g.calls, key)
			}
		}
		g.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return CompileResp{}, shared, ctx.Err()
	case <-c.done:
		return c.res, shared, c.err
	}
}

// ==================== 全局编译并发信号量 ====================

type backgroundWarmupPriorityCtxKey struct{}

// withBackgroundWarmupPriority marks ctx as background warmup work so semaphore
// acquisition yields to waiting foreground proxy requests and respects foreground slot reserves.
func withBackgroundWarmupPriority(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, backgroundWarmupPriorityCtxKey{}, true)
}

func isBackgroundWarmupPriority(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(backgroundWarmupPriorityCtxKey{}).(bool)
	return v
}

// compileSemaphore 限制同时进行「编译 + 审计」的文本块数量。
// 队列满或等待超时的调用方会退回原文，而不是无限排队拖垮上游配额。
type compileSemaphore struct {
	slots             chan struct{}
	bgMu              sync.Mutex
	fgWaiting         atomic.Int64
	reserveForeground int
}

func newCompileSemaphore(limit int) *compileSemaphore {
	if limit <= 0 {
		limit = 16
	}
	reserve := 0
	if limit >= 2 {
		reserve = limit / 4
		if reserve < 1 {
			reserve = 1
		}
		if reserve >= limit {
			reserve = limit - 1
		}
	}
	return &compileSemaphore{
		slots:             make(chan struct{}, limit),
		reserveForeground: reserve,
	}
}

// Acquire 在 queueTimeout 内尝试获取一个槽位，或直到 ctx 结束。
// 返回 (release, acquired, canceled)：canceled 表示被调用方取消，acquired=false
// 且 canceled=false 表示队列超时，调用方应保留原文继续。
func (s *compileSemaphore) Acquire(ctx context.Context, queueTimeout time.Duration) (func(), bool, bool) {
	return s.AcquireWithPriority(ctx, queueTimeout, isBackgroundWarmupPriority(ctx))
}

func (s *compileSemaphore) tryAcquireBackgroundSlot() (func(), bool) {
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if s.fgWaiting.Load() > 0 || cap(s.slots)-len(s.slots) <= s.reserveForeground {
		return nil, false
	}
	select {
	case s.slots <- struct{}{}:
		return s.releaseFunc(), true
	default:
		return nil, false
	}
}

// AcquireWithPriority allows foreground callers full slot access with priority waiting,
// while background warmups yield when foreground requests wait or capacity reaches reserveForeground.
func (s *compileSemaphore) AcquireWithPriority(ctx context.Context, queueTimeout time.Duration, background bool) (func(), bool, bool) {
	if ctx != nil && ctx.Err() != nil {
		return nil, false, true
	}
	if s == nil || cap(s.slots) == 0 {
		return func() {}, true, false
	}
	if background {
		if rel, ok := s.tryAcquireBackgroundSlot(); ok {
			return rel, true, false
		}
		if queueTimeout <= 0 {
			return nil, false, false
		}
		waitStart := time.Now()
		deadline := waitStart.Add(queueTimeout)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		var doneCh <-chan struct{}
		if ctx != nil {
			doneCh = ctx.Done()
		}
		for {
			if time.Now().After(deadline) {
				perfMetrics.warmupQueueWaitMS.Add(uint64(time.Since(waitStart).Milliseconds()))
				return nil, false, false
			}
			select {
			case <-doneCh:
				perfMetrics.warmupQueueWaitMS.Add(uint64(time.Since(waitStart).Milliseconds()))
				return nil, false, true
			case <-ticker.C:
				if rel, ok := s.tryAcquireBackgroundSlot(); ok {
					perfMetrics.warmupQueueWaitMS.Add(uint64(time.Since(waitStart).Milliseconds()))
					return rel, true, false
				}
			}
		}
	}

	select {
	case s.slots <- struct{}{}:
		return s.releaseFunc(), true, false
	default:
	}
	if queueTimeout <= 0 {
		return nil, false, false
	}
	waitStart := time.Now()
	s.fgWaiting.Add(1)
	defer s.fgWaiting.Add(-1)
	perfMetrics.foregroundWaitingTotal.Add(1)
	timer := time.NewTimer(queueTimeout)
	defer timer.Stop()
	var doneCh <-chan struct{}
	if ctx != nil {
		doneCh = ctx.Done()
	}
	select {
	case s.slots <- struct{}{}:
		perfMetrics.foregroundQueueWaitMS.Add(uint64(time.Since(waitStart).Milliseconds()))
		return s.releaseFunc(), true, false
	case <-doneCh:
		perfMetrics.foregroundQueueWaitMS.Add(uint64(time.Since(waitStart).Milliseconds()))
		return nil, false, true
	case <-timer.C:
		perfMetrics.foregroundQueueWaitMS.Add(uint64(time.Since(waitStart).Milliseconds()))
		return nil, false, false
	}
}

func (s *compileSemaphore) releaseFunc() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			<-s.slots
		})
	}
}

func (s *compileSemaphore) Status() map[string]int {
	if s == nil {
		return map[string]int{"in_flight": 0, "limit": 0, "fg_waiting": 0, "reserved_foreground": 0}
	}
	return map[string]int{
		"in_flight":           len(s.slots),
		"limit":               cap(s.slots),
		"fg_waiting":          int(s.fgWaiting.Load()),
		"reserved_foreground": s.reserveForeground,
	}
}

// envPositiveInt 读取正整数环境变量；未设置或非法时回退默认值。
func envPositiveInt(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

const (
	maxCacheEntries = 2000
	// 高并发网关下 50 条会把一次多块编译的日志互相挤掉，保留 500 条便于回溯。
	maxLogs = 500

	defaultProxyMaxConcurrency   = 16
	defaultProxyBlockConcurrency = 8
	defaultProxyQueueTimeoutMS   = 5000
)

var (
	cacheMutex    sync.RWMutex
	diskCache     = make(map[string]CacheEntry)
	compileFlight flightGroup

	compilerCB         = newCircuitBreaker(3, 60*time.Second)
	fallbackCompilerCB = newCircuitBreaker(3, 60*time.Second)

	proxyCompileSem          = newCompileSemaphore(envPositiveInt("BABEL_PROXY_MAX_CONCURRENCY", defaultProxyMaxConcurrency))
	proxyBlockConcurrency    = envPositiveInt("BABEL_PROXY_BLOCK_CONCURRENCY", defaultProxyBlockConcurrency)
	proxyCompileQueueTimeout = time.Duration(envPositiveInt("BABEL_PROXY_QUEUE_TIMEOUT_MS", defaultProxyQueueTimeoutMS)) * time.Millisecond

	redactMutex      sync.RWMutex
	logRedactEnabled = true

	logsMutex sync.RWMutex
	proxyLogs []ProxyLog
)

func isLogRedactEnabled() bool {
	redactMutex.RLock()
	defer redactMutex.RUnlock()
	return logRedactEnabled
}

func setLogRedactEnabled(v bool) {
	redactMutex.Lock()
	defer redactMutex.Unlock()
	logRedactEnabled = v
}
