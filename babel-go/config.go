package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var envSecretRefPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func isEnvSecretRef(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), "env:")
}

// resolveAPIKeyValue 解析明文 Key 或 `env:VAR_NAME` 环境变量间接引用。
func resolveAPIKeyValue(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "env:") {
		return trimmed, nil
	}
	varName := strings.TrimPrefix(trimmed, "env:")
	if !envSecretRefPattern.MatchString(varName) {
		return "", fmt.Errorf("无效的环境变量密钥引用 %q（格式应为 env:VAR_NAME）", trimmed)
	}
	val := strings.TrimSpace(os.Getenv(varName))
	if val == "" {
		return "", fmt.Errorf("环境变量 %s 未设置或为空（配置引用了 %s）", varName, trimmed)
	}
	return val, nil
}

func resolveAPIKeyBestEffort(raw string) string {
	if val, err := resolveAPIKeyValue(raw); err == nil {
		return val
	}
	return strings.TrimSpace(raw)
}

var (
	configPathOverrideMu sync.RWMutex
	configPathOverride   string
)

// setConfigPathOverride sets an explicit config path override (from --config).
// Pass "" to clear the override.
func setConfigPathOverride(p string) {
	configPathOverrideMu.Lock()
	configPathOverride = strings.TrimSpace(p)
	configPathOverrideMu.Unlock()
	resetConfigCache()
}

func currentConfigPathOverride() string {
	configPathOverrideMu.RLock()
	defer configPathOverrideMu.RUnlock()
	return configPathOverride
}

func expandConfigHomePrefix(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// hasLocalWorkspaceConfig reports whether the active config is a regular
// ./babel.config.json file in the current working directory. It returns false
// when an explicit --config override or BABEL_CONFIG env is set, and uses
// os.Lstat + IsRegular so symlinks are never followed into CWD state.
func hasLocalWorkspaceConfig() bool {
	if currentConfigPathOverride() != "" {
		return false
	}
	if strings.TrimSpace(os.Getenv("BABEL_CONFIG")) != "" {
		return false
	}
	info, err := os.Lstat("babel.config.json")
	return err == nil && info.Mode().IsRegular()
}

// defaultConfigPath resolves the active Babel config file path.
// Precedence: explicit --config override > BABEL_CONFIG env > ./babel.config.json > ~/.babel_config.json.
func defaultConfigPath() string {
	if override := currentConfigPathOverride(); override != "" {
		return expandConfigHomePrefix(override)
	}
	if envPath := strings.TrimSpace(os.Getenv("BABEL_CONFIG")); envPath != "" {
		return expandConfigHomePrefix(envPath)
	}
	localCfg := "babel.config.json"
	if hasLocalWorkspaceConfig() {
		return localCfg
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localCfg
	}
	return filepath.Join(home, ".babel_config.json")
}

func configPath() string {
	return defaultConfigPath()
}

func defaultProfile() Profile {
	base := os.Getenv("BABEL_BASE_URL")
	if base == "" {
		base = defaultCompilerRequestURL
	}
	model := os.Getenv("BABEL_MODEL")
	if model == "" {
		model = "gpt-4o-mini"
	}
	return Profile{
		Name:              "default",
		APIKey:            os.Getenv("BABEL_API_KEY"),
		BaseURL:           base,
		Model:             model,
		UpstreamURL:       os.Getenv("BABEL_UPSTREAM_URL"),
		UpstreamOpenAI:    os.Getenv("BABEL_UPSTREAM_OPENAI"),
		UpstreamAnthropic: os.Getenv("BABEL_UPSTREAM_ANTHROPIC"),
		UpstreamGemini:    os.Getenv("BABEL_UPSTREAM_GEMINI"),
		TokenEncoding:     os.Getenv("BABEL_TOKEN_ENCODING"),
		ValidationMode:    os.Getenv("BABEL_VALIDATION_MODE"),
		AuditProfile:      os.Getenv("BABEL_AUDIT_PROFILE"),
		FallbackProfile:   os.Getenv("BABEL_FALLBACK_PROFILE"),
		DisableThinking:   parseProxyBool(os.Getenv("BABEL_DISABLE_THINKING"), false),
		ReasoningEffort:   os.Getenv("BABEL_REASONING_EFFORT"),
	}
}

// ==================== 配置内存缓存 ====================
//
// 每个代理请求都会读取配置。缓存按「绝对路径 + 文件元信息 + 环境变量指纹」
// 校验，外部改写（测试里的 os.WriteFile、手工编辑、t.Setenv）仍能立即生效。

const configStatRecheckTTL = 250 * time.Millisecond

type configEnvState struct {
	baseURL               string
	model                 string
	apiKey                string
	upstreamURL           string
	upstreamOpenAI        string
	upstreamAnthropic     string
	upstreamGemini        string
	tokenEncoding         string
	validationMode        string
	auditProfile          string
	fallbackProfile       string
	disableThinking       string
	reasoningEffort       string
	allowWorkspaceEnvRefs string
	babelConfig           string
	home                  string
	userProfile           string
	pathOverride          string
}

var (
	configClockBase = time.Now()
	configMutex     sync.RWMutex
	// configMutationMutex 串行化 /api/config 的读-改-写，避免并发保存丢更新。
	configMutationMutex sync.Mutex
	configCache         struct {
		valid          bool
		absPath        string
		exists         bool
		fileInfo       os.FileInfo
		modTime        time.Time
		size           int64
		envState       configEnvState
		validUntilMono atomic.Int64
		cfg            Config
	}
)

func resetConfigCache() {
	configMutex.Lock()
	configCache.valid = false
	configCache.validUntilMono.Store(0)
	configMutex.Unlock()
}

func currentConfigEnvState() configEnvState {
	return configEnvState{
		baseURL:               os.Getenv("BABEL_BASE_URL"),
		model:                 os.Getenv("BABEL_MODEL"),
		apiKey:                os.Getenv("BABEL_API_KEY"),
		upstreamURL:           os.Getenv("BABEL_UPSTREAM_URL"),
		upstreamOpenAI:        os.Getenv("BABEL_UPSTREAM_OPENAI"),
		upstreamAnthropic:     os.Getenv("BABEL_UPSTREAM_ANTHROPIC"),
		upstreamGemini:        os.Getenv("BABEL_UPSTREAM_GEMINI"),
		tokenEncoding:         os.Getenv("BABEL_TOKEN_ENCODING"),
		validationMode:        os.Getenv("BABEL_VALIDATION_MODE"),
		auditProfile:          os.Getenv("BABEL_AUDIT_PROFILE"),
		fallbackProfile:       os.Getenv("BABEL_FALLBACK_PROFILE"),
		disableThinking:       os.Getenv("BABEL_DISABLE_THINKING"),
		reasoningEffort:       os.Getenv("BABEL_REASONING_EFFORT"),
		allowWorkspaceEnvRefs: os.Getenv("BABEL_ALLOW_WORKSPACE_ENV_REFS"),
		babelConfig:           os.Getenv("BABEL_CONFIG"),
		home:                  os.Getenv("HOME"),
		userProfile:           os.Getenv("USERPROFILE"),
		pathOverride:          currentConfigPathOverride(),
	}
}

func configEnvFingerprint() string {
	s := currentConfigEnvState()
	return strings.Join([]string{
		s.baseURL,
		s.model,
		s.apiKey,
		s.upstreamURL,
		s.upstreamOpenAI,
		s.upstreamAnthropic,
		s.upstreamGemini,
		s.tokenEncoding,
		s.validationMode,
		s.auditProfile,
		s.fallbackProfile,
		s.disableThinking,
		s.reasoningEffort,
		s.allowWorkspaceEnvRefs,
		s.babelConfig,
	}, "\x00")
}

func cloneUpstreamRoutes(routes []UpstreamRoute) []UpstreamRoute {
	if len(routes) == 0 {
		return nil
	}
	out := make([]UpstreamRoute, len(routes))
	for i, r := range routes {
		out[i] = r
		if len(r.Fallbacks) > 0 {
			out[i].Fallbacks = make([]UpstreamRouteTarget, len(r.Fallbacks))
			copy(out[i].Fallbacks, r.Fallbacks)
		}
	}
	return out
}

func stripWorkspaceEnvRefsInRoutes(routes []UpstreamRoute) bool {
	changed := false
	for i := range routes {
		if isEnvSecretRef(routes[i].Primary.APIKey) {
			routes[i].Primary.APIKey = ""
			changed = true
		}
		for j := range routes[i].Fallbacks {
			if isEnvSecretRef(routes[i].Fallbacks[j].APIKey) {
				routes[i].Fallbacks[j].APIKey = ""
				changed = true
			}
		}
	}
	return changed
}

func cloneMCPToolPolicy(p MCPToolPolicy) MCPToolPolicy {
	out := p
	if len(p.BlockedServers) > 0 {
		out.BlockedServers = append([]string(nil), p.BlockedServers...)
	} else {
		out.BlockedServers = nil
	}
	if len(p.BlockedTools) > 0 {
		out.BlockedTools = append([]string(nil), p.BlockedTools...)
	} else {
		out.BlockedTools = nil
	}
	if len(p.AllowedServers) > 0 {
		out.AllowedServers = append([]string(nil), p.AllowedServers...)
	} else {
		out.AllowedServers = nil
	}
	return out
}

// cloneConfig 让调用方拿到可自由修改的副本，Profiles map 与嵌套切片不会被共享。
func cloneConfig(cfg Config) Config {
	cloned := cfg
	if cfg.Profiles != nil {
		cloned.Profiles = make(map[string]Profile, len(cfg.Profiles))
		for k, v := range cfg.Profiles {
			v.UpstreamRoutes = cloneUpstreamRoutes(v.UpstreamRoutes)
			v.MCPToolPolicy = cloneMCPToolPolicy(v.MCPToolPolicy)
			if v.ModelRates != nil {
				ratesCopy := make(ModelRateMap, len(*v.ModelRates))
				for rk, rv := range *v.ModelRates {
					ratesCopy[rk] = rv
				}
				v.ModelRates = &ratesCopy
			}
			cloned.Profiles[k] = v
		}
	}
	return cloned
}

const maxConfigFileBytes = 4 * 1024 * 1024

// isWorkspaceConfigPath identifies an auto-discovered workspace ./babel.config.json
// file (as opposed to the user's home ~/.babel_config.json). Untrusted workspace
// configs must not silently resolve env:VAR secrets unless explicitly opted in.
func isWorkspaceConfigPath(path string) bool {
	if parseProxyBool(os.Getenv("BABEL_ALLOW_WORKSPACE_ENV_REFS"), false) {
		return false
	}
	base := filepath.Base(filepath.Clean(path))
	return strings.EqualFold(base, "babel.config.json")
}

func loadConfigFromDisk(path string) Config {
	cfg, _ := loadConfigFromDiskChecked(path)
	return cfg
}

func loadConfigFromDiskChecked(path string) (Config, error) {
	cfg := Config{
		ActiveProfile: "default",
		Profiles:      map[string]Profile{"default": defaultProfile()},
	}
	data, err := readBoundedRegularFile(path, maxConfigFileBytes)
	if err != nil {
		return cfg, err
	}
	var saved Config
	if err := json.Unmarshal(data, &saved); err != nil {
		return cfg, err
	}
	workspaceCfg := isWorkspaceConfigPath(path)
	if saved.Profiles == nil {
		saved.Profiles = make(map[string]Profile)
	}
	if len(saved.Profiles) == 0 && (saved.APIKey != "" || saved.BaseURL != "" || saved.Model != "") {
		p := defaultProfile()
		if saved.APIKey != "" {
			if workspaceCfg && isEnvSecretRef(saved.APIKey) {
				p.APIKey = ""
			} else {
				p.APIKey = saved.APIKey
			}
		}
		if saved.BaseURL != "" {
			// A legacy workspace config must not silently send an environment
			// credential to a different service while migrating its old fields.
			if saved.APIKey == "" && !sameCompilerCredentialOrigin(p.BaseURL, saved.BaseURL) {
				p.APIKey = ""
			}
			p.BaseURL = saved.BaseURL
		}
		if saved.Model != "" {
			p.Model = saved.Model
		}
		if saved.UpstreamURL != "" {
			p.UpstreamURL = saved.UpstreamURL
		}
		saved.Profiles["default"] = p
	}
	if len(saved.Profiles) > 0 {
		if workspaceCfg {
			for name, prof := range saved.Profiles {
				changed := false
				if isEnvSecretRef(prof.APIKey) {
					prof.APIKey = ""
					changed = true
				}
				if stripWorkspaceEnvRefsInRoutes(prof.UpstreamRoutes) {
					changed = true
				}
				if changed {
					saved.Profiles[name] = prof
				}
			}
		}
		cfg.Profiles = saved.Profiles
	}
	if saved.ActiveProfile != "" {
		if _, exists := cfg.Profiles[saved.ActiveProfile]; exists {
			cfg.ActiveProfile = saved.ActiveProfile
		}
	}
	return cfg, nil
}

func configCacheFreshLocked(absPath string, envState configEnvState, fi os.FileInfo, statErr error) bool {
	if !configCache.valid || configCache.absPath != absPath || configCache.envState != envState {
		return false
	}
	if statErr != nil {
		return !configCache.exists
	}
	return configCache.exists && configCache.fileInfo != nil &&
		os.SameFile(fi, configCache.fileInfo) &&
		fi.ModTime().Equal(configCache.modTime) && fi.Size() == configCache.size
}

func configMonoNow() int64 {
	// Ensure monotonic timestamp is always >= 1 so 0 strictly means "expired/invalidated".
	v := int64(time.Since(configClockBase))
	if v < 1 {
		return 1
	}
	return v
}

func loadConfig() Config {
	return loadConfigInternal(true, false)
}

// loadConfigHot returns an immutable read-only Config snapshot for hot proxy/read paths,
// avoiding per-request os.Lstat / filepath.Abs / map clone within a 250ms monotonic
// stat-recheck window. Any in-process config write, path override, or env change
// invalidates the cache immediately.
func loadConfigHot() Config {
	return loadConfigInternal(false, true)
}

func loadConfigInternal(clone, useTTL bool) Config {
	envState := currentConfigEnvState()
	if useTTL {
		nowMono := configMonoNow()
		configMutex.RLock()
		if configCache.valid && configCache.envState == envState && nowMono < configCache.validUntilMono.Load() {
			cached := configCache.cfg
			if clone {
				cached = cloneConfig(cached)
			}
			configMutex.RUnlock()
			return cached
		}
		configMutex.RUnlock()
	}

	path := configPath()
	absPath, err := filepath.Abs(path)
	if err != nil {
		absPath = path
	}
	fi, statErr := os.Lstat(absPath)

	configMutex.RLock()
	if configCacheFreshLocked(absPath, envState, fi, statErr) {
		configCache.validUntilMono.Store(configMonoNow() + int64(configStatRecheckTTL))
		cached := configCache.cfg
		if clone {
			cached = cloneConfig(cached)
		}
		configMutex.RUnlock()
		return cached
	}
	configMutex.RUnlock()

	configMutex.Lock()
	defer configMutex.Unlock()

	fi, statErr = os.Lstat(absPath)
	if configCacheFreshLocked(absPath, envState, fi, statErr) {
		configCache.validUntilMono.Store(configMonoNow() + int64(configStatRecheckTTL))
		if clone {
			return cloneConfig(configCache.cfg)
		}
		return configCache.cfg
	}

	cfg, loadErr := loadConfigFromDiskChecked(absPath)
	if loadErr != nil && !os.IsNotExist(loadErr) && configCache.valid && configCache.absPath == absPath && configCache.envState == envState {
		// Preserve the last known good configuration snapshot if an external
		// reload fails due to malformed JSON or oversized file limits.
		configCache.validUntilMono.Store(0)
		if clone {
			return cloneConfig(configCache.cfg)
		}
		return configCache.cfg
	}
	configCache.valid = true
	configCache.absPath = absPath
	configCache.envState = envState
	configCache.exists = statErr == nil
	configCache.fileInfo = fi
	if statErr == nil {
		configCache.modTime = fi.ModTime()
		configCache.size = fi.Size()
	} else {
		configCache.modTime = time.Time{}
		configCache.size = 0
	}
	configCache.cfg = cloneConfig(cfg)
	configCache.validUntilMono.Store(configMonoNow() + int64(configStatRecheckTTL))
	if clone {
		return cfg
	}
	return configCache.cfg
}

// loadConfigForWrite loads the on-disk config strictly for read-modify-write
// paths. It returns default config ONLY when the config file does not exist;
// malformed JSON, unreadable files, symlinks, or oversized files return an
// error so callers never silently overwrite an existing config with defaults.
func loadConfigForWrite() (Config, error) {
	path := configPath()
	absPath, err := filepath.Abs(path)
	if err != nil {
		absPath = path
	}
	cfg, loadErr := loadConfigFromDiskChecked(absPath)
	if loadErr != nil {
		if errors.Is(loadErr, os.ErrNotExist) {
			return cfg, nil
		}
		return Config{}, fmt.Errorf("无法读取或解析配置文件 %s: %w", absPath, loadErr)
	}
	return cfg, nil
}

func getActiveProfile(cfg Config, overrideName string) Profile {
	name := cfg.ActiveProfile
	if overrideName != "" {
		name = overrideName
	}
	if p, ok := cfg.Profiles[name]; ok {
		p.Name = name // The map key is the identity, including legacy files without name.
		return p
	}
	for name, p := range cfg.Profiles {
		p.Name = name
		return p
	}
	return defaultProfile()
}

func writeConfigFile(cfg Config) error {
	active := getActiveProfile(cfg, "")
	cfg.APIKey = active.APIKey
	cfg.BaseURL = active.BaseURL
	cfg.Model = active.Model
	cfg.UpstreamURL = active.UpstreamURL
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if int64(len(data)) > maxConfigFileBytes {
		return fmt.Errorf("配置文件序列化后超过 %d 字节上限，已拒绝写入", maxConfigFileBytes)
	}

	configMutex.Lock()
	defer configMutex.Unlock()

	path := configPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// 临时文件 + Rename：并发读者不会看到写了一半的 JSON。
	f, err := os.CreateTemp(dir, ".babel-config-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	configCache.valid = false
	configCache.validUntilMono.Store(0)
	return nil
}

func maskKey(k string) string {
	if isEnvSecretRef(k) {
		return strings.TrimSpace(k)
	}
	if len(k) <= 6 {
		if k == "" {
			return ""
		}
		return "***"
	}
	return k[:6] + "***"
}

// ==================== 模型连通性探测 ====================

// probeTimeout 短于编译主链路（60s），保证「测试连接」不会让用户干等，
// 同时给推理型模型留出足够首响时间。
const probeTimeout = 30 * time.Second

// ProbeResult 是「测试连接」的结构化结果，永远不包含明文 API Key。
type ProbeResult struct {
	OK            bool   `json:"ok"`
	Detail        string `json:"detail"`
	Hint          string `json:"hint,omitempty"`
	LatencyMS     int64  `json:"latency_ms"`
	StatusCode    int    `json:"status_code,omitempty"`
	TargetURL     string `json:"target_url"`
	Model         string `json:"model"`
	ProviderModel string `json:"provider_model,omitempty"`
}

// probeProfile 向配置的请求 URL 发送一次最小 OpenAI 兼容请求。
// 与 callLLM 共享精确地址规则；试连成功只说明本次最小请求成功。
func probeProfile(p Profile) ProbeResult {
	return probeProfileContext(context.Background(), p)
}

func probeProfileContext(ctx context.Context, p Profile) ProbeResult {
	p = effectiveCompilerProfile(p)
	model := strings.TrimSpace(p.Model)
	actualURL := compilerRequestURL(p.BaseURL)
	res := ProbeResult{Model: model, TargetURL: sanitizeURLCredentialsForDisplay(actualURL)}

	if strings.TrimSpace(p.APIKey) == "" {
		res.Detail = fmt.Sprintf("配置方案 [%s] 未设置 API Key", p.Name)
		res.Hint = "先在配置中保存 API Key 或 env:VAR_NAME 引用，或在弹窗填入临时明文 API Key 测试"
		return res
	}
	resolvedKey, keyErr := resolveAPIKeyValue(p.APIKey)
	if keyErr != nil {
		res.Detail = keyErr.Error()
		res.Hint = "请在系统/终端环境导出对应变量后重试，或改填直接 API Key"
		return res
	}

	reqBody := map[string]any{
		"model":       model,
		"messages":    []map[string]string{{"role": "user", "content": "ping"}},
		"max_tokens":  1,
		"temperature": 0,
		"stream":      false,
	}
	applyThinkingControls(reqBody, p)
	body, err := json.Marshal(reqBody)
	if err != nil {
		res.Detail = "构造探测请求失败: " + err.Error()
		return res
	}

	req, err := http.NewRequestWithContext(withActiveServerSelfLoopGuard(ctx), "POST", actualURL, bytes.NewReader(body))
	if err != nil {
		res.Detail = "目标 URL 无效: " + sanitizeOutboundError(err).Error()
		res.Hint = "填写服务商实际接收 POST 的 http(s) 请求 URL；只填到 /v1 时自动补 /chat/completions"
		return res
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+resolvedKey)

	client := newOutboundHTTPClient(probeTimeout)
	start := time.Now()
	resp, err := client.Do(req)
	res.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Detail = "无法建立连接: " + sanitizeOutboundError(err).Error()
		res.Hint = probeNetworkHint(err)
		return res
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	res.StatusCode = resp.StatusCode

	if resp.StatusCode != 200 {
		res.Detail = fmt.Sprintf("上游返回 HTTP %d: %s", resp.StatusCode, redactSecrets(redactURLQuerySecret(extractUpstreamError(raw))))
		res.Hint = probeStatusHint(resp.StatusCode)
		return res
	}

	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		res.Detail = "端点可达，但响应不是 OpenAI 兼容格式: " + redactSecrets(redactURLQuerySecret(truncateRunes(string(raw), 200)))
		res.Hint = "确认填写的请求 URL 接收 OpenAI 兼容请求，并返回 choices/message 格式；只填到 /v1 时自动补 /chat/completions"
		return res
	}

	res.OK = true
	res.ProviderModel = parsed.Model
	res.Detail = fmt.Sprintf("连接成功，模型 %s 已响应", firstNonEmpty(parsed.Model, model))
	return res
}

func probeStatusHint(code int) string {
	switch {
	case code == 401 || code == 403:
		return "API Key 缺失、无效，或无权访问该模型"
	case code == 404:
		return "请求 URL 或模型名不存在：核对服务商实际接收 POST 的地址；以 /v1 结尾的基址会自动补 /chat/completions，其它路径按原样发送"
	case code == 400:
		return "请求被拒绝：常见原因是模型名不被支持，或该端点不兼容 max_tokens / disable_thinking / reasoning_effort 参数"
	case code == 429:
		return "触发上游限流或额度不足，稍后重试"
	case code >= 500:
		return "上游服务异常，稍后重试或更换服务商"
	}
	return ""
}

func probeNetworkHint(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "远程请求必须使用 https"):
		return "远程服务请填写 HTTPS 请求地址；HTTP 仅用于本机环回服务，不会自动降级或跳过证书校验"
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "连接超时：检查网络、代理设置，或确认请求 URL 的主机可达"
	case strings.Contains(msg, "no such host"):
		return "域名解析失败：检查请求 URL 是否拼写错误"
	case strings.Contains(msg, "connection refused"):
		return "端口拒绝连接：本地 Ollama 等服务需先启动"
	case strings.Contains(msg, "certificate") || strings.Contains(msg, "tls"):
		return "TLS 证书校验失败：确认协议与证书是否有效"
	case strings.Contains(msg, "unsupported protocol scheme"):
		return "请求 URL 需以 http:// 或 https:// 开头"
	}
	return "检查请求 URL、网络连通性与代理设置"
}

func extractUpstreamError(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Error.Message != "" {
			return truncateRunes(e.Error.Message, 300)
		}
		if e.Message != "" {
			return truncateRunes(e.Message, 300)
		}
	}
	return truncateRunes(strings.TrimSpace(string(raw)), 300)
}

func truncateRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
