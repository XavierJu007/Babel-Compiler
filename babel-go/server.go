package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

var (
	serverInstanceID  = generateServerInstanceID()
	serverSnapshotSeq atomic.Uint64
)

func generateServerInstanceID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("babel-%d-%x", time.Now().UnixNano(), buf)
}

func nextServerSnapshotSeq() uint64 {
	return serverSnapshotSeq.Add(1)
}

func buildListenContext(r *http.Request, listenAddrStr string) map[string]any {
	if listenAddrStr == "" {
		return nil
	}
	localURL, lanURLs, nonLoop, port := describeListenEndpoints(listenAddrStr)
	mode := "loopback"
	if nonLoop {
		mode = "lan"
	}
	isCustomPort := port != "" && port != "8080"

	publicURL := localURL
	if nonLoop && len(lanURLs) > 0 {
		publicURL = lanURLs[0]
	}
	if r != nil && strings.TrimSpace(r.Host) != "" {
		scheme := "http"
		if proto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); proto == "https" && isTrustedReverseProxyRemote(r.RemoteAddr) {
			scheme = "https"
		}
		publicURL = scheme + "://" + strings.TrimSpace(r.Host)
	}

	wrapAddr := listenAddrStr
	if nonLoop && strings.HasPrefix(listenAddrStr, "0.0.0.0:") && port != "" {
		wrapAddr = "127.0.0.1:" + port
	}
	wrapPrefix := "babel wrap"
	doctorCmd := "babel doctor"
	if isCustomPort {
		wrapPrefix = "babel wrap -serve " + wrapAddr
		doctorCmd = "babel doctor -serve " + wrapAddr
	}

	listenInfo := map[string]any{
		"addr":                    listenAddrStr,
		"mode":                    mode,
		"port":                    port,
		"public_url":              publicURL,
		"is_custom_port":          isCustomPort,
		"recommended_wrap_prefix": wrapPrefix,
		"recommended_doctor_cmd":  doctorCmd,
	}
	if len(lanURLs) > 0 {
		listenInfo["lan_urls"] = lanURLs
	}
	return listenInfo
}

func isTrustedReverseProxyRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

var (
	serverShutdownMu sync.Mutex
	serverShutdownFn func()
)

func setServerShutdownFunc(fn func()) func() {
	serverShutdownMu.Lock()
	prev := serverShutdownFn
	serverShutdownFn = fn
	serverShutdownMu.Unlock()
	return func() {
		serverShutdownMu.Lock()
		serverShutdownFn = prev
		serverShutdownMu.Unlock()
	}
}

func isHeadlessLinux() bool {
	return runtime.GOOS == "linux" &&
		strings.TrimSpace(os.Getenv("DISPLAY")) == "" &&
		strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == ""
}

func openBrowser(url string) {
	if isHeadlessLinux() {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err == nil {
		go func() {
			_ = cmd.Wait()
		}()
	}
}

func bindAvailableListener(preferredAddr string) (net.Listener, string, error) {
	return bindAvailableListenerWithLAN(preferredAddr, false)
}

func normalizeBoundListenerAddr(requestedHost string, ln net.Listener) string {
	actual := ln.Addr().String()
	if requestedHost == "0.0.0.0" {
		if _, actualPort, err := net.SplitHostPort(actual); err == nil && actualPort != "" {
			return net.JoinHostPort("0.0.0.0", actualPort)
		}
	}
	return actual
}

func listenNetworkForHost(host string) string {
	if host == "0.0.0.0" {
		// Force IPv4 bind so an occupied IPv4 port fails fast (or gets skipped in
		// auto-port scan) instead of silently binding IPv6-only [::] on macOS/Linux.
		return "tcp4"
	}
	return "tcp"
}

func isAddrInUseError(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	if runtime.GOOS == "windows" {
		const wsaeAddrInUse syscall.Errno = 10048
		if errors.Is(err, wsaeAddrInUse) {
			return true
		}
	}
	return false
}

func bindAvailableListenerWithLAN(preferredAddr string, lan bool) (net.Listener, string, error) {
	if preferredAddr != "" {
		host, port, _, err := serverListenAddress(preferredAddr)
		if err != nil {
			return nil, preferredAddr, err
		}
		listenAddr := net.JoinHostPort(host, port)
		ln, err := net.Listen(listenNetworkForHost(host), listenAddr)
		if err != nil {
			if isAddrInUseError(err) {
				altPort := "8081"
				if port == "8081" {
					altPort = "8082"
				}
				altHost := host
				if altHost == "" {
					altHost = "127.0.0.1"
				}
				altAddr := net.JoinHostPort(altHost, altPort)
				return nil, preferredAddr, fmt.Errorf(
					cliText(
						"端口 %s 已被占用（%w）。请运行 `babel daemon list` 查看已有实例、`babel daemon stop` 停止冲突代理，或改用其他端口如 `babel serve --addr %s`",
						"port %s is already in use (%w). Run `babel daemon list` to inspect running instances, `babel daemon stop` to stop the conflicting proxy, or use another port such as `babel serve --addr %s`",
					),
					listenAddr, err, altAddr,
				)
			}
			return nil, preferredAddr, err
		}
		return ln, normalizeBoundListenerAddr(host, ln), nil
	}
	bindHost := "127.0.0.1"
	if lan {
		bindHost = "0.0.0.0"
	}
	network := listenNetworkForHost(bindHost)
	for port := 8080; port <= 8099; port++ {
		addr := net.JoinHostPort(bindHost, fmt.Sprintf("%d", port))
		if ln, err := net.Listen(network, addr); err == nil {
			return ln, normalizeBoundListenerAddr(bindHost, ln), nil
		}
	}
	return nil, "", fmt.Errorf(
		cliText(
			"8080-8099 端口均被占用，请运行 `babel daemon list` / `babel daemon stop` 清理，或通过 `babel serve --addr %s:<端口>` 手动指定",
			"ports 8080-8099 are all in use; run `babel daemon list` / `babel daemon stop` or pass `babel serve --addr %s:<port>`",
		),
		bindHost,
	)
}

func describeListenEndpoints(actualAddr string) (localURL string, lanURLs []string, nonLoopback bool, port string) {
	host, parsedPort, isNonLoop, err := serverListenAddress(actualAddr)
	if err != nil {
		return "http://" + actualAddr, nil, false, ""
	}
	port = parsedPort
	nonLoopback = isNonLoop
	ip := net.ParseIP(host)
	if ip != nil && ip.IsUnspecified() {
		if ip.To4() != nil {
			localURL = "http://" + net.JoinHostPort("127.0.0.1", port)
		} else {
			localURL = "http://" + net.JoinHostPort("::1", port)
		}
		for _, lanIP := range discoverLANIPv4s() {
			lanURLs = append(lanURLs, "http://"+net.JoinHostPort(lanIP, port))
		}
		return localURL, lanURLs, true, port
	}
	directURL := "http://" + net.JoinHostPort(host, port)
	if isNonLoop {
		return directURL, []string{directURL}, true, port
	}
	return directURL, nil, false, port
}

func writeUnauthorizedAPI(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"detail": "缺少或无效的管理接口鉴权凭据（请通过 Authorization: Bearer 或 X-Babel-Auth-Token 提供 BABEL_AUTH_TOKEN）",
	})
}

func parseETagList(raw string) []string {
	var out []string
	inQuotes := false
	escaped := false
	start := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if c == ',' && !inQuotes {
			if tok := strings.TrimSpace(raw[start:i]); tok != "" {
				out = append(out, tok)
			}
			start = i + 1
		}
	}
	if tok := strings.TrimSpace(raw[start:]); tok != "" {
		out = append(out, tok)
	}
	return out
}

func normalizeWeakETag(tag string) (string, bool) {
	tag = strings.TrimSpace(tag)
	tag = strings.TrimPrefix(tag, "W/")
	if len(tag) >= 2 && tag[0] == '"' && tag[len(tag)-1] == '"' {
		return tag, true
	}
	return "", false
}

func ifNoneMatchMatches(headers []string, currentETag string) bool {
	targetOpaque, ok := normalizeWeakETag(currentETag)
	if !ok {
		return false
	}
	for _, raw := range headers {
		for _, tok := range parseETagList(raw) {
			if tok == "*" {
				return true
			}
			if candOpaque, valid := normalizeWeakETag(tok); valid && candOpaque == targetOpaque {
				return true
			}
		}
	}
	return false
}

func ensureVaryHeaderTokens(h http.Header, tokens ...string) {
	for _, tok := range tokens {
		if !headerContainsToken(h.Values("Vary"), tok) {
			h.Add("Vary", tok)
		}
	}
}

// writeJSONWithWeakETag serializes payload deterministically, emits a weak ETag
// and Vary: Authorization, X-Babel-Auth-Token, and short-circuits with 304 Not Modified (zero body)
// when If-None-Match matches. Callers must enforce auth and method checks first.
func writeJSONWithWeakETag(w http.ResponseWriter, r *http.Request, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "响应序列化失败"})
		return
	}
	data = append(data, '\n')
	sum := sha256.Sum256(data)
	etag := fmt.Sprintf(`W/"%x"`, sum[:])

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", etag)
	ensureVaryHeaderTokens(w.Header(), "Authorization", "X-Babel-Auth-Token")
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// writeJSONWithWeakETagAndSnapshotSeq computes the weak ETag from a single JSON marshal
// of payload (excluding monotonic snapshot_seq and wall-clock server_time_unix so
// unchanged polls still hit HTTP 304 across 1-second boundaries) and splices both fields
// into the already-marshaled buffer on 200 OK instead of marshaling twice.
func writeJSONWithWeakETagAndSnapshotSeq(w http.ResponseWriter, r *http.Request, payload map[string]any, snapSeq uint64, serverTimeUnix int64) {
	etagData, err := json.Marshal(payload)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "响应序列化失败"})
		return
	}
	sum := sha256.Sum256(append(etagData, '\n'))
	etag := fmt.Sprintf(`W/"%x"`, sum[:16])

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", etag)
	ensureVaryHeaderTokens(w.Header(), "Authorization", "X-Babel-Auth-Token")
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	// Splice "server_time_unix":T,"snapshot_seq":N directly into the single marshaled JSON object.
	if len(etagData) >= 2 && etagData[len(etagData)-1] == '}' {
		metaFields := `"server_time_unix":` + strconv.FormatInt(serverTimeUnix, 10) + `,"snapshot_seq":` + strconv.FormatUint(snapSeq, 10)
		var out []byte
		if len(etagData) == 2 {
			out = make([]byte, 0, len(metaFields)+3)
			out = append(out, '{')
			out = append(out, metaFields...)
			out = append(out, '}', '\n')
		} else {
			out = make([]byte, 0, len(etagData)+len(metaFields)+2)
			out = append(out, etagData[:len(etagData)-1]...)
			out = append(out, ',')
			out = append(out, metaFields...)
			out = append(out, '}', '\n')
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
		return
	}
	payload["server_time_unix"] = serverTimeUnix
	payload["snapshot_seq"] = snapSeq
	body, err := json.Marshal(payload)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "响应序列化失败"})
		return
	}
	body = append(body, '\n')
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// writeJSONWithRevisionETag evaluates a lightweight state-revision weak ETag BEFORE running
// expensive aggregation/query/marshaling work, returning 304 Not Modified immediately when matched (PERF-07).
func writeJSONWithRevisionETag(w http.ResponseWriter, r *http.Request, revKey string, buildPayload func() (any, error)) {
	sum := sha256SumString(revKey)
	var etagBuf [36]byte
	etagBuf[0], etagBuf[1], etagBuf[2] = 'W', '/', '"'
	hex.Encode(etagBuf[3:35], sum[:16])
	etagBuf[35] = '"'
	etag := string(etagBuf[:])

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", etag)
	ensureVaryHeaderTokens(w.Header(), "Authorization", "X-Babel-Auth-Token")
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	payload, err := buildPayload()
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "响应序列化失败"})
		return
	}
	data = append(data, '\n')
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func newServerMux() *http.ServeMux {
	resetConfigCache()
	mux := http.NewServeMux()
	for _, path := range posterAssetPaths() {
		mux.HandleFunc(path, servePosterAsset)
	}
	for _, path := range uiAssetPaths() {
		mux.HandleFunc(path, serveUIAsset)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, indexHTML)
	})

	mux.HandleFunc("/api/dialects", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "当前固定使用 mixed 高密度巴别语，不再编辑输出预设；旧预设文件保留但不加载，请使用领域词典维护专业表达"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"dialects": listSortedDialects()})
	})
	mux.HandleFunc("/api/domains", domainAPIHandler)
	mux.HandleFunc("/api/validate", candidateValidationHandler)

	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			cfg := loadConfig()
			safeProfiles := make(map[string]map[string]any)
			for name, prof := range cfg.Profiles {
				safeProfiles[name] = map[string]any{
					"name":                       name,
					"api_key_masked":             maskKey(prof.APIKey),
					"has_api_key":                prof.APIKey != "",
					"base_url":                   sanitizeURLCredentialsForDisplay(prof.BaseURL),
					"model":                      prof.Model,
					"upstream_url":               sanitizeURLCredentialsForDisplay(prof.UpstreamURL),
					"upstream_openai":            sanitizeURLCredentialsForDisplay(prof.UpstreamOpenAI),
					"upstream_anthropic":         sanitizeURLCredentialsForDisplay(prof.UpstreamAnthropic),
					"upstream_gemini":            sanitizeURLCredentialsForDisplay(prof.UpstreamGemini),
					"token_encoding":             normalizeTokenEncoding(prof.TokenEncoding),
					"validation_mode":            normalizeValidationMode(prof.ValidationMode),
					"reader_profile":             prof.ReaderProfile,
					"audit_profile":              prof.AuditProfile,
					"fallback_profile":           prof.FallbackProfile,
					"strategy_preset":            resolveConfiguredPreset(prof.StrategyPreset),
					"disable_thinking":           prof.DisableThinking,
					"reasoning_effort":           prof.ReasoningEffort,
					"compiler_input_usd_per_1m":  prof.CompilerInputUSDPer1M,
					"compiler_output_usd_per_1m": prof.CompilerOutputUSDPer1M,
					"consumer_input_usd_per_1m":  prof.ConsumerInputUSDPer1M,
					"cache_read_discount":        prof.CacheReadDiscount,
					"upstream_profile":           buildUpstreamProfileView(prof, prof.UpstreamURL),
					"compiler_profile":           buildCompilerProfileView(prof),
				}
				if prof.ModelRates != nil && len(*prof.ModelRates) > 0 {
					safeProfiles[name]["model_rates"] = *prof.ModelRates
				}
				if safeRoutes := buildSafeUpstreamRoutes(prof.UpstreamRoutes); len(safeRoutes) > 0 {
					safeProfiles[name]["upstream_routes"] = safeRoutes
				}
				safeProfiles[name]["mcp_tool_policy"] = normalizeMCPToolPolicyForAPI(prof.MCPToolPolicy)
			}
			cacheMutex.RLock()
			cacheCount := len(diskCache)
			cacheBytes := diskCacheBytesLocked()
			cacheMutex.RUnlock()

			effProfile, _ := resolveEffectiveServerProfile(cfg)
			polView := snapshotRuntimePolicyTransparency(effProfile)

			json.NewEncoder(w).Encode(map[string]any{
				"active_profile":    cfg.ActiveProfile,
				"config_path":       configPath(),
				"cache_path":        cacheFilePath(),
				"cache_count":       cacheCount,
				"cache_bytes":       cacheBytes,
				"profiles":          safeProfiles,
				"token_encodings":   supportedTokenEncodings(),
				"validation_modes":  []string{"compare", "blind"},
				"strategy_presets":  supportedStrategyPresets(),
				"configured_preset": polView.ConfiguredPreset,
				"effective_preset":  polView.EffectivePreset,
				"effective_policy":  polView.EffectivePolicy,
				"override_sources":  polView.OverrideSources,
				"policy_revision":   polView.Revision,
			})
			return
		}

		if r.Method == "POST" {
			var req struct {
				Action                 string               `json:"action"`
				ProfileName            string               `json:"profile_name"`
				APIKey                 string               `json:"api_key"`
				BaseURL                *string              `json:"base_url"`
				Model                  string               `json:"model"`
				UpstreamURL            *string              `json:"upstream_url"`
				UpstreamOpenAI         *string              `json:"upstream_openai"`
				UpstreamAnthropic      *string              `json:"upstream_anthropic"`
				UpstreamGemini         *string              `json:"upstream_gemini"`
				TokenEncoding          *string              `json:"token_encoding"`
				ValidationMode         *string              `json:"validation_mode"`
				ReaderProfile          *string              `json:"reader_profile"`
				AuditProfile           *string              `json:"audit_profile"`
				FallbackProfile        *string              `json:"fallback_profile"`
				StrategyPreset         *string              `json:"strategy_preset"`
				DisableThinking        *bool                `json:"disable_thinking"`
				ReasoningEffort        *string              `json:"reasoning_effort"`
				CompilerInputUSDPer1M  *float64             `json:"compiler_input_usd_per_1m"`
				CompilerOutputUSDPer1M *float64             `json:"compiler_output_usd_per_1m"`
				ConsumerInputUSDPer1M  *float64             `json:"consumer_input_usd_per_1m"`
				CacheReadDiscount      *float64              `json:"cache_read_discount"`
				ModelRates             map[string]ModelRate  `json:"model_rates"`
				UpstreamRoutes         *[]UpstreamRouteInput `json:"upstream_routes"`
				MCPToolPolicy          *MCPToolPolicy        `json:"mcp_tool_policy"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
				return
			}

			// 序列化整个读-改-写：并发保存/切换不同方案时不会互相覆盖。
			configMutationMutex.Lock()
			defer configMutationMutex.Unlock()

			cfg := loadConfig()
			prevActive := cfg.ActiveProfile
			name := strings.TrimSpace(req.ProfileName)
			if name == "" {
				name = cfg.ActiveProfile
			}
			if name == "" {
				name = "default"
			}

			switch req.Action {
			case "delete":
				var readers, auditors, fallbacks []string
				for profileName, profile := range cfg.Profiles {
					if profileName == name {
						continue
					}
					if strings.TrimSpace(profile.ReaderProfile) == name {
						readers = append(readers, profileName)
					}
					if strings.TrimSpace(profile.AuditProfile) == name {
						auditors = append(auditors, profileName)
					}
					if strings.TrimSpace(profile.FallbackProfile) == name {
						fallbacks = append(fallbacks, profileName)
					}
				}
				if len(readers) > 0 || len(auditors) > 0 || len(fallbacks) > 0 {
					var details []string
					if len(readers) > 0 {
						sort.Strings(readers)
						details = append(details, "阅读器: "+strings.Join(readers, ", "))
					}
					if len(auditors) > 0 {
						sort.Strings(auditors)
						details = append(details, "校验方案: "+strings.Join(auditors, ", "))
					}
					if len(fallbacks) > 0 {
						sort.Strings(fallbacks)
						details = append(details, "备用编译方案: "+strings.Join(fallbacks, ", "))
					}
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]string{"detail": "该方案仍被引用，请先修改这些方案的设置（" + strings.Join(details, "；") + "）"})
					return
				}
				if len(cfg.Profiles) <= 1 {
					w.WriteHeader(400)
					json.NewEncoder(w).Encode(map[string]string{"detail": "至少保留一个配置方案"})
					return
				}
				delete(cfg.Profiles, name)
				if cfg.ActiveProfile == name {
					for k := range cfg.Profiles {
						cfg.ActiveProfile = k
						break
					}
				}
			case "switch":
				if _, ok := cfg.Profiles[name]; !ok {
					w.WriteHeader(404)
					json.NewEncoder(w).Encode(map[string]string{"detail": "配置方案不存在"})
					return
				}
				cfg.ActiveProfile = name
			case "clear_cache":
				cleared, persistRes := clearAllRuntimeCachesWithResult()
				status := "ok"
				if persistRes.RetryPending {
					status = "partial"
				}
				resp := map[string]any{
					"status":                status,
					"cleared_entries":       cleared,
					"cache_count":           0,
					"cache_bytes":           0,
					"cache_path":            cacheFilePath(),
					"memory_cleared":        persistRes.MemoryCleared,
					"persistence_committed": persistRes.PersistenceCommitted,
					"retry_pending":         persistRes.RetryPending,
				}
				if persistRes.PersistenceMode != "" {
					resp["persistence_mode"] = persistRes.PersistenceMode
				}
				if persistRes.Error != "" {
					resp["error"] = persistRes.Error
				}
				json.NewEncoder(w).Encode(resp)
				return
			default:
				existing := cfg.Profiles[name]
				existing.Name = name
				effectiveBaseURL := ""
				if req.BaseURL != nil {
					effectiveBaseURL = *req.BaseURL
				}
				if strings.TrimSpace(effectiveBaseURL) != "" &&
					strings.TrimSpace(effectiveBaseURL) == sanitizeURLCredentialsForDisplay(existing.BaseURL) {
					effectiveBaseURL = existing.BaseURL
				}
				updated, err := applyHTTPConfigSaveCredentials(existing, effectiveBaseURL, req.APIKey)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
					return
				}
				existing = updated
				if req.Model != "" {
					existing.Model = req.Model
				}
				preserveOrUpdateURL := func(existingVal string, incoming *string) string {
					if incoming == nil {
						return existingVal
					}
					trimmed := strings.TrimSpace(*incoming)
					if trimmed != "" && trimmed == sanitizeURLCredentialsForDisplay(existingVal) {
						return existingVal
					}
					return trimmed
				}
				existing.UpstreamURL = preserveOrUpdateURL(existing.UpstreamURL, req.UpstreamURL)
				existing.UpstreamOpenAI = preserveOrUpdateURL(existing.UpstreamOpenAI, req.UpstreamOpenAI)
				existing.UpstreamAnthropic = preserveOrUpdateURL(existing.UpstreamAnthropic, req.UpstreamAnthropic)
				existing.UpstreamGemini = preserveOrUpdateURL(existing.UpstreamGemini, req.UpstreamGemini)
				if req.TokenEncoding != nil {
					existing.TokenEncoding = normalizeTokenEncoding(*req.TokenEncoding)
				}
				if req.ValidationMode != nil {
					existing.ValidationMode = normalizeValidationMode(*req.ValidationMode)
				}
				if req.ReaderProfile != nil {
					existing.ReaderProfile = strings.TrimSpace(*req.ReaderProfile)
				}
				if req.AuditProfile != nil {
					existing.AuditProfile = strings.TrimSpace(*req.AuditProfile)
				}
				if req.FallbackProfile != nil {
					existing.FallbackProfile = strings.TrimSpace(*req.FallbackProfile)
					if existing.FallbackProfile == name {
						existing.FallbackProfile = ""
					}
				}
				if req.StrategyPreset != nil {
					if err := validateStrategyPreset(*req.StrategyPreset); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
						return
					}
					existing.StrategyPreset = normalizeStrategyPreset(*req.StrategyPreset)
				}
				if req.DisableThinking != nil {
					existing.DisableThinking = *req.DisableThinking
				}
				if req.ReasoningEffort != nil {
					existing.ReasoningEffort = normalizeReasoningEffort(*req.ReasoningEffort)
				}
				if req.CompilerInputUSDPer1M != nil {
					existing.CompilerInputUSDPer1M = *req.CompilerInputUSDPer1M
				}
				if req.CompilerOutputUSDPer1M != nil {
					existing.CompilerOutputUSDPer1M = *req.CompilerOutputUSDPer1M
				}
				if req.ConsumerInputUSDPer1M != nil {
					existing.ConsumerInputUSDPer1M = *req.ConsumerInputUSDPer1M
				}
				if req.CacheReadDiscount != nil {
					existing.CacheReadDiscount = *req.CacheReadDiscount
				}
				if req.ModelRates != nil {
					cleaned := make(map[string]ModelRate, len(req.ModelRates))
					for mk, mr := range req.ModelRates {
						mkTrim := strings.TrimSpace(mk)
						if mkTrim == "" {
							continue
						}
						if err := validateProfilePricing(mr.InputUSDPer1M, mr.OutputUSDPer1M, 0, mr.CacheReadDiscount); err != nil {
							w.WriteHeader(http.StatusBadRequest)
							json.NewEncoder(w).Encode(map[string]string{"detail": fmt.Sprintf("模型费率 %s 无效: %v", mkTrim, err)})
							return
						}
						cleaned[mkTrim] = mr
					}
					if len(cleaned) > 0 {
						m := ModelRateMap(cleaned)
						existing.ModelRates = &m
					} else {
						existing.ModelRates = nil
					}
				}
				if req.UpstreamRoutes != nil {
					mergedRoutes, routeErr := mergeUpstreamRoutesHTTPInput(existing.UpstreamRoutes, *req.UpstreamRoutes, isWorkspaceConfigPath(configPath()))
					if routeErr != nil {
						w.WriteHeader(http.StatusBadRequest)
						json.NewEncoder(w).Encode(map[string]string{"detail": routeErr.Error()})
						return
					}
					existing.UpstreamRoutes = mergedRoutes
				}
				if req.MCPToolPolicy != nil {
					normMCP, mcpErr := validateAndNormalizeMCPToolPolicy(*req.MCPToolPolicy)
					if mcpErr != nil {
						w.WriteHeader(http.StatusBadRequest)
						json.NewEncoder(w).Encode(map[string]string{"detail": mcpErr.Error()})
						return
					}
					existing.MCPToolPolicy = normMCP
				}
				optionErr := validateTokenEncoding(existing.TokenEncoding)
				if optionErr == nil {
					optionErr = validateValidationMode(existing.ValidationMode)
				}
				if optionErr == nil && req.ReasoningEffort != nil {
					optionErr = validateReasoningEffort(*req.ReasoningEffort)
				}
				if optionErr == nil {
					optionErr = validateProfilePricing(existing.CompilerInputUSDPer1M, existing.CompilerOutputUSDPer1M, existing.ConsumerInputUSDPer1M, existing.CacheReadDiscount)
				}
				if optionErr == nil && existing.ReaderProfile != "" {
					if _, exists := cfg.Profiles[existing.ReaderProfile]; !exists {
						optionErr = fmt.Errorf("阅读器配置方案不存在: %s", existing.ReaderProfile)
					}
				}
				if optionErr == nil && existing.AuditProfile != "" {
					if _, exists := cfg.Profiles[existing.AuditProfile]; !exists {
						optionErr = fmt.Errorf("校验配置方案不存在: %s", existing.AuditProfile)
					}
				}
				if optionErr == nil && existing.FallbackProfile != "" {
					if _, exists := cfg.Profiles[existing.FallbackProfile]; !exists {
						optionErr = fmt.Errorf("备用编译方案不存在: %s", existing.FallbackProfile)
					}
				}
				if optionErr == nil && req.BaseURL != nil && strings.TrimSpace(*req.BaseURL) != "" {
					if err := validateOutboundURL(compilerRequestURL(existing.BaseURL)); err != nil {
						optionErr = fmt.Errorf("编译服务地址无效: %v", err)
					}
				}
				if optionErr == nil {
					upstreamsToValidate := []string{existing.UpstreamOpenAI, existing.UpstreamAnthropic, existing.UpstreamGemini}
					if req.UpstreamURL != nil {
						upstreamsToValidate = append(upstreamsToValidate, existing.UpstreamURL)
					}
					for _, rawUp := range upstreamsToValidate {
						if rawUp != "" {
							if err := validateOutboundURL(rawUp); err != nil {
								optionErr = fmt.Errorf("协议上游地址无效: %v", err)
								break
							}
						}
					}
				}
				if optionErr != nil {
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]string{"detail": optionErr.Error()})
					return
				}
				cfg.Profiles[name] = existing
				cfg.ActiveProfile = name
			}

			if err := writeConfigFile(cfg); err != nil {
				w.WriteHeader(500)
				json.NewEncoder(w).Encode(map[string]string{"detail": "写入配置文件失败: " + err.Error()})
				return
			}
			// R2-P2-08: persist FIRST, then publish runtime strategy preset consistently on save, switch, and delete.
			if req.StrategyPreset != nil && req.Action != "delete" && req.Action != "switch" {
				_ = applyStrategyPresetToRuntime(*req.StrategyPreset)
			} else if req.Action == "switch" || (req.Action == "delete" && cfg.ActiveProfile != prevActive) {
				if switchedProf, ok := cfg.Profiles[cfg.ActiveProfile]; ok {
					if strings.TrimSpace(switchedProf.StrategyPreset) != "" {
						_ = applyStrategyPresetToRuntime(normalizeStrategyPreset(switchedProf.StrategyPreset))
					} else {
						publishProxyPolicyAtomically(StrategyPresetCompatDefault)
					}
				}
			}
			effProfile, _ := syncServerCircuitBreakers(cfg)
			polView := snapshotRuntimePolicyTransparency(effProfile)
			json.NewEncoder(w).Encode(map[string]any{
				"status":            "ok",
				"config_path":       configPath(),
				"configured_preset": polView.ConfiguredPreset,
				"effective_preset":  polView.EffectivePreset,
				"effective_policy":  polView.EffectivePolicy,
				"override_sources":  polView.OverrideSources,
				"policy_revision":   polView.Revision,
			})
			return
		}

		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET 与 POST"})
	})

	mux.HandleFunc("/api/config/test", handleTestCompiler)
	mux.HandleFunc("/api/test/compiler", handleTestCompiler)
	mux.HandleFunc("/api/test/upstream", handleTestUpstream)
	mux.HandleFunc("/api/test/proxy", handleTestProxy)
	mux.HandleFunc("/api/routes/test", handleAPIRoutesTest)
	mux.HandleFunc("/api/xray", handleAPIXRay)
	mux.HandleFunc("/api/xray/mcp-policy", handleAPIXRayMCPPolicy)
	mux.HandleFunc("/api/guardrails", handleAPIGuardrails)
	mux.HandleFunc("/api/sessions", handleAPISessions)
	mux.HandleFunc("/api/rules", handleAPIRules)
	mux.HandleFunc("/api/report", handleAPIReport)

	mux.HandleFunc("/api/analyze", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 POST"})
			return
		}
		var req struct {
			Text          string `json:"text"`
			TokenEncoding string `json:"token_encoding"`
			Profile       string `json:"profile"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"detail": "无效JSON"})
			return
		}
		var profilePtr *Profile
		if strings.TrimSpace(req.Profile) != "" || strings.TrimSpace(req.TokenEncoding) == "" {
			cfg := loadConfig()
			if prof, profErr := resolveCompileProfile(cfg, CompileReq{Profile: strings.TrimSpace(req.Profile)}); profErr == nil {
				profilePtr = &prof
			} else if strings.TrimSpace(req.Profile) != "" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"detail": profErr.Error()})
				return
			}
		}
		analysis, err := analyzePrompt(req.Text, req.TokenEncoding, profilePtr)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(analysis)
	})

	mux.HandleFunc("/api/compile", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 POST"})
			return
		}
		var req CompileReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"detail": "无效JSON"})
			return
		}
		manualCtx := withModelCallOrigin(r.Context(), modelCallOriginManualWorkbench, "", "")
		res, err := doCompileContext(manualCtx, req)
		if err != nil {
			recordCompileAuditHistory(req, res, err)
			status := 400
			body := map[string]any{"detail": err.Error()}
			if res.Compiled != "" {
				// A rejected draft is useful for inspection. HTTP status and the
				// failed/error validation remain authoritative for adoption.
				body["compiled"], body["dialect"] = res.Compiled, res.Dialect
				body["cache_hit"], body["stats"] = res.CacheHit, res.Stats
				body["validation"] = newValidation("error", "none", err.Error())
				status = http.StatusBadGateway
			}
			var validationErr *ValidationError
			if errors.As(err, &validationErr) {
				body["validation"] = validationErr.Validation
				if validationErr.Validation.Status == "error" {
					status = http.StatusBadGateway
				} else {
					status = http.StatusUnprocessableEntity
				}
			}
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(body)
			return
		}
		recordCompileSavings(res)
		recordCompileAuditHistory(req, res, nil)
		json.NewEncoder(w).Encode(res)
	})

	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		if !authorizeAPIAuthToken(r) {
			writeUnauthorizedAPI(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "DELETE" {
			clearProxyLogs()
			clearPendingLogRouteMeta()
			clearPendingLogMCPFilterMeta()
			json.NewEncoder(w).Encode(map[string]string{"status": "cleared"})
			return
		}

		if r.Method == "POST" {
			var req struct {
				Action                   string          `json:"action"` // toggle_redact | reset_circuit | update_policy
				Enabled                  bool            `json:"enabled"`
				DryRun                   *bool           `json:"dry_run"`
				ProxyMode                *string         `json:"proxy_mode"`
				SkipCacheControl         *bool           `json:"skip_cache_control"`
				CompressDeveloper        *bool           `json:"compress_developer"`
				CompressToolResults      *bool           `json:"compress_tool_results"`
				AutoRepairLiterals       *bool           `json:"auto_repair_literals"`
				CompressToolDescriptions *bool           `json:"compress_tool_descriptions"`
				SlimToolDescriptions     *bool           `json:"slim_tool_descriptions"`
				AdaptiveBudgetTokens     *int            `json:"adaptive_budget_tokens"`
				BypassPrefixCacheGuard   *bool           `json:"bypass_prefix_cache_guard"`
				ToolResultDistill        json.RawMessage `json:"tool_result_distill"`
				EnableCodeBlockDedup     *bool           `json:"enable_code_block_dedup"`
				AsyncWarmup              *bool           `json:"async_warmup"`
				LocalFastPath            *bool           `json:"local_fast_path"`
				CompileBudget            *string         `json:"compile_budget"`
				WarmupUserMinHits        *int            `json:"warmup_user_min_hits"`
				DefaultDomains           *string         `json:"default_domains"`
				ToolResultKeepRecent     *int            `json:"tool_result_keep_recent"`
				StrategyPreset           *string         `json:"strategy_preset"`
				ExpectedInstanceID       *string         `json:"expected_instance_id"`
				ExpectedPolicyRevision   *uint64         `json:"expected_policy_revision"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
				return
			}
			var (
				hasPublishedPolicy bool
				publishedSnap      proxyPolicySnapshot
				publishedOverrides map[string]string
				publishedPreset    string
				publishedEffPreset string
				publishedLabSum    telemetry.DryRunLabSummary
			)
			switch req.Action {
			case "toggle_redact":
				setLogRedactEnabled(req.Enabled)
			case "reset_circuit":
				compilerCB.Reset()
				fallbackCompilerCB.Reset()
				warmupLimiter.Reset()
			case "update_policy":
				var toolResultDistillPtr *string
				if rawDistill := strings.TrimSpace(string(req.ToolResultDistill)); rawDistill != "" && rawDistill != "null" {
					var asStr string
					var asBool bool
					if json.Unmarshal(req.ToolResultDistill, &asStr) == nil {
						toolResultDistillPtr = &asStr
					} else if json.Unmarshal(req.ToolResultDistill, &asBool) == nil {
						mode := "off"
						if asBool {
							mode = "epoch"
						}
						toolResultDistillPtr = &mode
					} else {
						w.WriteHeader(http.StatusBadRequest)
						json.NewEncoder(w).Encode(map[string]string{"detail": "tool_result_distill 必须是字符串或布尔值"})
						return
					}
				}
				// R2-P2-08: Atomic validate -> persist -> publish order (never mutate runtime before persistence succeeds).
				reqPatch := proxyPolicyPatch{
					DryRun:                   req.DryRun,
					ProxyMode:                req.ProxyMode,
					SkipCacheControl:         req.SkipCacheControl,
					CompressDeveloper:        req.CompressDeveloper,
					CompressToolResults:      req.CompressToolResults,
					AutoRepairLiterals:       req.AutoRepairLiterals,
					CompressToolDescriptions: req.CompressToolDescriptions,
					SlimToolDescriptions:     req.SlimToolDescriptions,
					AdaptiveBudgetTokens:     req.AdaptiveBudgetTokens,
					BypassPrefixCacheGuard:   req.BypassPrefixCacheGuard,
					ToolResultDistill:        toolResultDistillPtr,
					EnableCodeBlockDedup:     req.EnableCodeBlockDedup,
					AsyncWarmup:              req.AsyncWarmup,
					LocalFastPath:            req.LocalFastPath,
					CompileBudget:            req.CompileBudget,
					WarmupUserMinHits:        req.WarmupUserMinHits,
					DefaultDomains:           req.DefaultDomains,
					ToolResultKeepRecent:     req.ToolResultKeepRecent,
				}
				validatedReq, err := validateProxyPolicyPatch(reqPatch)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
					return
				}
				if req.StrategyPreset != nil {
					if err := validateStrategyPreset(*req.StrategyPreset); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
						return
					}
				}
				// A-P2-04 / R5-P1-01 / R6-P1-01: hold configMutationMutex through atomic (instance_id + policy_revision)
				// CAS check -> resolve -> persist -> single atomic runtime publication and capture exact receipt before unlocking.
				configMutationMutex.Lock()
				if req.ExpectedInstanceID != nil || req.ExpectedPolicyRevision != nil {
					currentRev := snapshotProxyPolicy().Revision
					if req.ExpectedInstanceID != nil {
						wantInstanceID := strings.TrimSpace(*req.ExpectedInstanceID)
						if wantInstanceID != serverInstanceID {
							configMutationMutex.Unlock()
							w.WriteHeader(http.StatusConflict)
							json.NewEncoder(w).Encode(map[string]any{
								"error":                "instance_id_mismatch",
								"detail":               fmt.Sprintf("实例标识冲突：期望 instance_id=%q，当前为 %q", wantInstanceID, serverInstanceID),
								"expected_instance_id": wantInstanceID,
								"instance_id":          serverInstanceID,
								"policy_revision":      currentRev,
							})
							return
						}
					}
					if req.ExpectedPolicyRevision != nil && currentRev != *req.ExpectedPolicyRevision {
						configMutationMutex.Unlock()
						w.WriteHeader(http.StatusConflict)
						json.NewEncoder(w).Encode(map[string]any{
							"detail":                   fmt.Sprintf("策略版本冲突：期望 policy_revision=%d，当前为 %d", *req.ExpectedPolicyRevision, currentRev),
							"error":                    "policy_revision_conflict",
							"instance_id":              serverInstanceID,
							"expected_policy_revision": *req.ExpectedPolicyRevision,
							"policy_revision":          currentRev,
						})
						return
					}
				}
				var (
					normPreset string
					patches    []sourcedValidatedPatch
				)
				if req.StrategyPreset != nil {
					var (
						validatedPreset validatedProxyPolicyPatch
						hasPresetPatch  bool
					)
					normPreset, validatedPreset, hasPresetPatch, err = resolveStrategyPresetPatchWithPrecedence(*req.StrategyPreset)
					if err != nil {
						configMutationMutex.Unlock()
						w.WriteHeader(http.StatusBadRequest)
						json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
						return
					}
					cfg := loadConfig()
					activeName := firstNonEmpty(cfg.ActiveProfile, "default")
					var saveErr error
					if prof, ok := cfg.Profiles[activeName]; ok {
						prof.StrategyPreset = normPreset
						cfg.Profiles[activeName] = prof
						saveErr = writeConfigFile(cfg)
					}
					if saveErr != nil {
						configMutationMutex.Unlock()
						w.WriteHeader(http.StatusInternalServerError)
						json.NewEncoder(w).Encode(map[string]string{"detail": "保存策略预设失败: " + saveErr.Error()})
						return
					}
					if hasPresetPatch {
						patches = append(patches, sourcedValidatedPatch{patch: validatedPreset, source: "preset:" + normPreset})
					}
				}
				patches = append(patches, sourcedValidatedPatch{patch: validatedReq, source: "runtime_api"})
				publishedSnap, publishedOverrides = publishProxyPolicyAtomicallyWithSnapshot(normPreset, patches...)
				if normPreset != "" {
					publishedPreset = normPreset
				} else {
					effProfile, _ := resolveEffectiveServerProfile(loadConfig())
					publishedPreset = resolveConfiguredPreset(effProfile.StrategyPreset)
				}
				activePublishedPreset := publishedPreset
				if sp := strings.TrimSpace(publishedSnap.SessionPreset); sp != "" &&
					(publishedSnap.SessionPresetDisk == "" || publishedSnap.SessionPresetDisk == publishedPreset) {
					activePublishedPreset = sp
				}
				publishedEffPreset = computeEffectivePreset(activePublishedPreset, publishedOverrides)
				publishNow := time.Now()
				dryRunLab.SyncMode(publishedSnap.ProxyMode, publishNow)
				dryRunLab.SyncPresetWithMeta(publishedEffPreset, publishedSnap.Revision, effectivePolicyDigest(publishedSnap))
				publishedLabSum = dryRunLab.Summary(publishNow)
				hasPublishedPolicy = true
				configMutationMutex.Unlock()
			}
			now := time.Now()
			snapSeq := nextServerSnapshotSeq()
			var (
				polSnap      proxyPolicySnapshot
				cfgPreset    string
				effPreset    string
				effPolicy    map[string]any
				overrideSrcs map[string]string
				policyRev    uint64
				labSum       telemetry.DryRunLabSummary
			)
			if hasPublishedPolicy {
				polSnap = publishedSnap
				cfgPreset = publishedPreset
				effPreset = publishedEffPreset
				effPolicy = proxySpeedSummaryFromSnapshot(publishedSnap)
				overrideSrcs = publishedOverrides
				policyRev = publishedSnap.Revision
				labSum = publishedLabSum
			} else {
				effProfile, _ := syncServerCircuitBreakers(loadConfig())
				polView := snapshotRuntimePolicyTransparency(effProfile)
				polSnap = polView.Policy
				cfgPreset = polView.ConfiguredPreset
				effPreset = polView.EffectivePreset
				effPolicy = polView.EffectivePolicy
				overrideSrcs = polView.OverrideSources
				policyRev = polView.Revision
				labSum = dryRunLab.Summary(now)
			}
			json.NewEncoder(w).Encode(map[string]any{
				"status":            "ok",
				"instance_id":       serverInstanceID,
				"snapshot_seq":      snapSeq,
				"server_time_unix":  now.Unix(),
				"redact_enabled":    isLogRedactEnabled(),
				"circuit":           compilerCB.Status(),
				"proxy_speed":       effPolicy,
				"proxy_mode":        string(polSnap.ProxyMode),
				"policy_mode":       string(polSnap.ProxyMode),
				"experiment_state":  string(labSum.ExperimentState),
				"strategy_preset":   effPreset,
				"configured_preset": cfgPreset,
				"effective_preset":  effPreset,
				"effective_policy":  effPolicy,
				"override_sources":  overrideSrcs,
				"policy_revision":   policyRev,
				"dry_run_lab":       labSum,
			})
			return
		}

		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET, POST, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET、POST 与 DELETE"})
			return
		}

		q := r.URL.Query()
		if detailID := strings.TrimSpace(q.Get("id")); detailID != "" {
			entry, found := findProxyLogByID(detailID)
			if !found {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"detail": "该拦截记录已过期或不存在"})
				return
			}
			hydrateProxyLogRouteMetaSingle(&entry)
			hydrateProxyLogMCPFilterMetaSingle(&entry)
			writeJSONWithWeakETag(w, r, map[string]any{"log": entry})
			return
		}

		cfgHot := loadConfigHot()
		effProfile, effUpstream := syncServerCircuitBreakers(cfgHot)
		summaryMode := strings.EqualFold(strings.TrimSpace(q.Get("view")), "summary")
		protocolParam := strings.TrimSpace(q.Get("protocol"))
		filterParam := strings.TrimSpace(q.Get("filter"))
		searchParam := strings.TrimSpace(q.Get("q"))
		paginated := summaryMode || q.Get("page") != "" || q.Get("page_size") != "" || protocolParam != "" || filterParam != "" || searchParam != ""

		var (
			list       []ProxyLog
			pagination map[string]any
			storage    map[string]any
		)
		if paginated {
			page := 1
			if rawPage, err := strconv.Atoi(strings.TrimSpace(q.Get("page"))); err == nil && rawPage > 0 {
				page = rawPage
			}
			pageSize := 20
			if rawSize, err := strconv.Atoi(strings.TrimSpace(q.Get("page_size"))); err == nil && rawSize > 0 {
				pageSize = rawSize
			}
			list, pagination, storage = queryProxyLogsWithProtocol(filterParam, protocolParam, searchParam, page, pageSize, summaryMode)
		} else {
			logsMutex.RLock()
			list = make([]ProxyLog, len(proxyLogs))
			copy(list, proxyLogs)
			storage = proxyLogStorageSnapshotLocked()
			logsMutex.RUnlock()
		}
		hydrateProxyLogRouteMeta(list)
		hydrateProxyLogMCPFilterMeta(list)

		now := time.Now()
		snapSeq := nextServerSnapshotSeq()
		polView := snapshotRuntimePolicyTransparency(effProfile)
		polSnap := polView.Policy
		labSum := dryRunLab.Summary(now)
		roiMap, sessionROIMap, ledgerROIMap := buildProxyROISummaries(effProfile)
		resp := map[string]any{
			"instance_id":          polView.InstanceID,
			"compiler_status":      deriveCompilerStatus(effProfile),
			"policy_mode":          string(polSnap.ProxyMode),
			"proxy_mode":           string(polSnap.ProxyMode),
			"experiment_state":     string(labSum.ExperimentState),
			"strategy_preset":      polView.EffectivePreset,
			"configured_preset":    polView.ConfiguredPreset,
			"effective_preset":     polView.EffectivePreset,
			"effective_policy":     polView.EffectivePolicy,
			"override_sources":     polView.OverrideSources,
			"policy_revision":      polView.Revision,
			"dry_run_lab":          labSum,
			"redact_enabled":       isLogRedactEnabled(),
			"circuit":              compilerCB.StatusForTarget(compilerCBTargetKey(effProfile)),
			"concurrency":          proxyCompileSem.Status(),
			"adaptive_concurrency": proxyAdaptiveConcurrencyStatus(),
			"proxy_speed":          polView.EffectivePolicy,
			"metrics":              proxyMetricsSnapshot(),
			"roi":                  roiMap,
			"session_roi":          sessionROIMap,
			"ledger_roi":           ledgerROIMap,
			"persistence_health":   persistenceHealthSnapshot(),
			"breakdown":            proxyBreakdownSnapshot(),
			"storage":              storage,
			"setup": map[string]any{
				"upstream_openai":    sanitizeURLForDisplay(effProfile.UpstreamOpenAI),
				"upstream_anthropic": sanitizeURLForDisplay(effProfile.UpstreamAnthropic),
				"upstream_gemini":    sanitizeURLForDisplay(effProfile.UpstreamGemini),
				"upstream_url":       sanitizeURLForDisplay(effUpstream),
				"compiler_url":       sanitizeURLForDisplay(effProfile.BaseURL),
				"fallback_profile":   strings.TrimSpace(effProfile.FallbackProfile),
				"upstream_profile":   buildUpstreamProfileView(effProfile, effUpstream),
				"compiler_profile":   buildCompilerProfileView(effProfile),
			},
			"logs": list,
		}
		if fbName := strings.TrimSpace(effProfile.FallbackProfile); fbName != "" && fbName != effProfile.Name {
			var fbStatus map[string]any
			if fbProf, hasFB, _ := resolveFallbackProfile(cfgHot, effProfile); hasFB {
				fbStatus = fallbackCompilerCB.StatusForTarget(compilerCBTargetKey(fbProf))
			} else {
				fbStatus = fallbackCompilerCB.Status()
			}
			fbStatus["profile"] = fbName
			resp["fallback_circuit"] = fbStatus
		}
		if pagination != nil {
			resp["pagination"] = pagination
		}
		writeJSONWithWeakETagAndSnapshotSeq(w, r, resp, snapSeq, now.Unix())
	})

	mux.HandleFunc("/api/history", func(w http.ResponseWriter, r *http.Request) {
		if !authorizeAPIAuthToken(r) {
			writeUnauthorizedAPI(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			persistRes := clearAuditHistoryWithResult()
			status := "cleared"
			if persistRes.RetryPending {
				status = "partial"
			}
			resp := map[string]any{
				"status":                status,
				"memory_cleared":        persistRes.MemoryCleared,
				"persistence_committed": persistRes.PersistenceCommitted,
				"retry_pending":         persistRes.RetryPending,
			}
			if persistRes.PersistenceMode != "" {
				resp["persistence_mode"] = persistRes.PersistenceMode
			}
			if persistRes.Error != "" {
				resp["error"] = persistRes.Error
			}
			json.NewEncoder(w).Encode(resp)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET 与 DELETE"})
			return
		}
		q := r.URL.Query()
		if detailID := strings.TrimSpace(q.Get("id")); detailID != "" {
			entry, found := findAuditHistoryByID(detailID)
			if !found {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"detail": "该历史审计记录已过期或不存在"})
				return
			}
			writeJSONWithWeakETag(w, r, map[string]any{"entry": entry})
			return
		}
		summaryMode := strings.EqualFold(strings.TrimSpace(q.Get("view")), "summary")
		page := 1
		if rawPage, err := strconv.Atoi(strings.TrimSpace(q.Get("page"))); err == nil && rawPage > 0 {
			page = rawPage
		}
		pageSize := 20
		if rawSize, err := strconv.Atoi(strings.TrimSpace(q.Get("page_size"))); err == nil && rawSize > 0 {
			pageSize = rawSize
		}
		sourceParam := q.Get("source")
		decisionParam := q.Get("decision")
		protocolParam := q.Get("protocol")
		rangeParam := q.Get("range")
		queryParam := q.Get("q")
		nowUnix := time.Now().Unix()
		winBucket := int64(0)
		if strings.TrimSpace(rangeParam) != "" {
			winBucket = nowUnix / 60
		}
		revKey := fmt.Sprintf("hist|%s|%s|%s|%s|%s|%s|%d|%d|%t|%d|%d|%d|%d|%d",
			serverInstanceID, sourceParam, decisionParam, protocolParam, rangeParam, queryParam,
			page, pageSize, summaryMode, winBucket, auditHistoryRevisionSnapshot(),
			auditHistoryMaxEntries, auditHistoryMaxBytes, auditHistoryRetentionDays)
		writeJSONWithRevisionETag(w, r, revKey, func() (any, error) {
			entries, pagination, summaryStats, storage := queryAuditHistory(
				sourceParam,
				decisionParam,
				protocolParam,
				rangeParam,
				queryParam,
				page,
				pageSize,
				summaryMode,
			)
			return map[string]any{
				"entries":    entries,
				"pagination": pagination,
				"summary":    summaryStats,
				"storage":    storage,
			}, nil
		})
	})

	mux.HandleFunc("/api/savings", func(w http.ResponseWriter, r *http.Request) {
		if !authorizeAPIAuthToken(r) {
			writeUnauthorizedAPI(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET"})
			return
		}
		rangeKey := strings.TrimSpace(r.URL.Query().Get("range"))
		if rangeKey == "" {
			rangeKey = "24h"
		}
		now := time.Now()
		_, _, winStart, winEnd, err := telemetry.ResolveRangeWindow(rangeKey, now)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"detail": "range 仅支持 1h / 24h / 7d"})
			return
		}
		revKey := fmt.Sprintf("sav|%s|%s|%d|%d|%d|%d",
			serverInstanceID, rangeKey, winStart, winEnd, costLedger.Revision(), savingsHistory.revision())
		writeJSONWithRevisionETag(w, r, revKey, func() (any, error) {
			return savingsHistory.queryWithLedger(rangeKey, now, costLedger)
		})
	})

	mux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		if !authorizeAPIAuthToken(r) {
			writeUnauthorizedAPI(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET"})
			return
		}
		q := r.URL.Query()
		if reqID := strings.TrimSpace(q.Get("request_id")); reqID != "" {
			lookup := costLedger.QueryByRequestID(reqID)
			if !lookup.Found {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(lookup)
				return
			}
			writeJSONWithWeakETag(w, r, lookup)
			return
		}
		rangeKey := strings.TrimSpace(q.Get("range"))
		if rangeKey == "" {
			rangeKey = "24h"
		}
		limit := 50
		if rawLimit, err := strconv.Atoi(strings.TrimSpace(q.Get("limit"))); err == nil && rawLimit > 0 {
			limit = clampInt(rawLimit, 1, 200)
		}
		now := time.Now()
		_, _, winStart, winEnd, err := telemetry.ResolveRangeWindow(rangeKey, now)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"detail": "range 仅支持 1h / 24h / 7d"})
			return
		}
		var revBuf [128]byte
		rev := append(revBuf[:0], "led|"...)
		rev = append(rev, serverInstanceID...)
		rev = append(rev, '|')
		rev = append(rev, rangeKey...)
		rev = append(rev, '|')
		rev = strconv.AppendInt(rev, int64(limit), 10)
		rev = append(rev, '|')
		rev = strconv.AppendInt(rev, winStart, 10)
		rev = append(rev, '|')
		rev = strconv.AppendInt(rev, winEnd, 10)
		rev = append(rev, '|')
		rev = strconv.AppendUint(rev, costLedger.Revision(), 10)
		revKey := string(rev)
		writeJSONWithRevisionETag(w, r, revKey, func() (any, error) {
			rep, qErr := costLedger.QueryReport(rangeKey, now)
			if qErr != nil {
				return nil, qErr
			}
			return map[string]any{
				"range":              rep.Range,
				"summary":            rep.NetSavings,
				"proxy_actual":       rep.ProxyActual,
				"compiler_workbench": rep.CompilerWorkbench,
				"dry_run_potential":  rep.DryRunPotential,
				"breakdowns":         rep.Breakdowns,
				"why_not_compressed": rep.WhyNotCompressed,
				"coverage":           rep.Coverage,
				"recent_entries":     costLedger.QueryRecent(limit),
			}, nil
		})
	})

	dryRunLabHandler := func(w http.ResponseWriter, r *http.Request) {
		if !authorizeAPIAuthToken(r) {
			writeUnauthorizedAPI(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		effProfile, _ := resolveEffectiveServerProfile(loadConfig())
		if r.Method == http.MethodGet {
			now := time.Now()
			writeJSONWithWeakETag(w, r, dryRunLab.Snapshot(now))
			return
		}
		if r.Method == http.MethodPost {
			var req struct {
				Action string `json:"action"` // start | reset | stop | enable_compression
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
				return
			}
			now := time.Now()
			action := strings.ToLower(strings.TrimSpace(req.Action))
			var (
				targetMode string
				isStart    bool
				isStop     bool
			)
			switch action {
			case "start":
				targetMode = "dry_run"
				isStart = true
			case "reset":
				// Reset clears experiment counters & sets experiment_state="idle", preserving current proxy_mode.
			case "stop":
				// R2-P1-03: "stop" ends Dry-Run experiment and enters explicit passthrough mode (zero rewrites!).
				targetMode = "passthrough"
				isStop = true
			case "enable_compression":
				// R2-P1-03: explicit user confirmation to activate live compression.
				targetMode = "active"
				isStop = true
			default:
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"detail": "action 仅支持 start / reset / stop / enable_compression"})
				return
			}
			var (
				polSnap proxyPolicySnapshot
				snap    telemetry.DryRunLabState
			)
			if targetMode != "" {
				validated, err := validateProxyPolicyPatch(proxyPolicyPatch{ProxyMode: &targetMode})
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
					return
				}
				// R5-P1-01: serialize Dry-Run Lab policy transitions under configMutationMutex with
				// atomic publication so concurrent update_policy CAS calls can never race.
				configMutationMutex.Lock()
				var overrides map[string]string
				polSnap, overrides = publishProxyPolicyAtomicallyWithSnapshot("", sourcedValidatedPatch{patch: validated, source: "dry_run_lab"})
				effPreset := computeEffectivePreset(resolveActiveRuntimePreset(polSnap, effProfile), overrides)
				digest := effectivePolicyDigest(polSnap)
				if isStart {
					dryRunLab.StartWithPolicy(now, effPreset, polSnap.Revision, digest)
				} else if isStop {
					dryRunLab.Stop(now)
					dryRunLab.SyncMode(polSnap.ProxyMode, now)
				}
				snap = dryRunLab.Snapshot(now)
				configMutationMutex.Unlock()
			} else {
				configMutationMutex.Lock()
				polView := snapshotRuntimePolicyTransparency(effProfile)
				polSnap = polView.Policy
				dryRunLab.Reset(now)
				dryRunLab.SyncMode(polSnap.ProxyMode, now)
				dryRunLab.SyncPresetWithMeta(polView.EffectivePreset, polView.Revision, effectivePolicyDigest(polSnap))
				snap = dryRunLab.Snapshot(now)
				configMutationMutex.Unlock()
			}
			json.NewEncoder(w).Encode(map[string]any{
				"status":           "ok",
				"instance_id":      serverInstanceID,
				"policy_revision":  polSnap.Revision,
				"proxy_mode":       string(polSnap.ProxyMode),
				"experiment_state": string(snap.ExperimentState),
				"lab":              snap,
				"proxy_speed":      proxySpeedSummaryFromSnapshot(polSnap),
			})
			return
		}
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET 与 POST"})
	}
	mux.HandleFunc("/api/dry-run/lab", dryRunLabHandler)
	mux.HandleFunc("/api/dry-run/session", dryRunLabHandler)

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if challenge := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); challenge != "" {
			if listenAddr, ok := r.Context().Value(serverListenAddrCtxKey).(string); ok && listenAddr != "" {
				if proof, ok := signInstanceChallenge(listenAddr, challenge); ok {
					w.Header().Set("X-Babel-Instance-Proof", proof)
				}
			} else if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil {
				if proof, ok := signInstanceChallenge(la.String(), challenge); ok {
					w.Header().Set("X-Babel-Instance-Proof", proof)
				}
			}
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		cacheMutex.RLock()
		cacheCount := len(diskCache)
		cacheBytes := diskCacheBytesLocked()
		cacheMutex.RUnlock()
		cfgHot := loadConfigHot()
		effProfile, effUpstream := syncServerCircuitBreakers(cfgHot)
		now := time.Now()
		snapSeq := nextServerSnapshotSeq()
		polView := snapshotRuntimePolicyTransparency(effProfile)
		polSnap := polView.Policy
		labSum := dryRunLab.Summary(now)
		healthROIMap, healthSessionROIMap, healthLedgerROIMap := buildProxyROISummaries(effProfile)
		healthPayload := map[string]any{
			"status":               "ok",
			"version":              version,
			"instance_id":          polView.InstanceID,
			"snapshot_seq":         snapSeq,
			"server_time_unix":     now.Unix(),
			"compiler_status":      deriveCompilerStatus(effProfile),
			"policy_mode":          string(polSnap.ProxyMode),
			"proxy_mode":           string(polSnap.ProxyMode),
			"experiment_state":     string(labSum.ExperimentState),
			"strategy_preset":      polView.EffectivePreset,
			"configured_preset":    polView.ConfiguredPreset,
			"effective_preset":     polView.EffectivePreset,
			"effective_policy":     polView.EffectivePolicy,
			"override_sources":     polView.OverrideSources,
			"policy_revision":      polView.Revision,
			"upstream_profile":     buildUpstreamProfileView(effProfile, effUpstream),
			"compiler_profile":     buildCompilerProfileView(effProfile),
			"dry_run_lab":          labSum,
			"circuit":              compilerCB.StatusForTarget(compilerCBTargetKey(effProfile)),
			"concurrency":          proxyCompileSem.Status(),
			"adaptive_concurrency": proxyAdaptiveConcurrencyStatus(),
			"proxy_speed":          polView.EffectivePolicy,
			"metrics":              proxyMetricsSnapshot(),
			"perf":                 perfMetricsSnapshot(),
			"roi":                  healthROIMap,
			"session_roi":          healthSessionROIMap,
			"ledger_roi":           healthLedgerROIMap,
			"persistence_health":   persistenceHealthSnapshot(),
			"breakdown":            proxyBreakdownSnapshot(),
			"profile": map[string]any{
				"name":                       effProfile.Name,
				"model":                      effProfile.Model,
				"fallback_profile":           effProfile.FallbackProfile,
				"strategy_preset":            resolveConfiguredPreset(effProfile.StrategyPreset),
				"disable_thinking":           effProfile.DisableThinking,
				"reasoning_effort":           effProfile.ReasoningEffort,
				"token_encoding":             normalizeTokenEncoding(effProfile.TokenEncoding),
				"upstream_url":               sanitizeURLForDisplay(effUpstream),
				"upstream_openai":            sanitizeURLForDisplay(effProfile.UpstreamOpenAI),
				"upstream_anthropic":         sanitizeURLForDisplay(effProfile.UpstreamAnthropic),
				"upstream_gemini":            sanitizeURLForDisplay(effProfile.UpstreamGemini),
				"compiler_input_usd_per_1m":  effProfile.CompilerInputUSDPer1M,
				"compiler_output_usd_per_1m": effProfile.CompilerOutputUSDPer1M,
				"consumer_input_usd_per_1m":  effProfile.ConsumerInputUSDPer1M,
				"cache_read_discount":        effProfile.CacheReadDiscount,
			},
			"cache": map[string]any{
				"entries": cacheCount,
				"bytes":   cacheBytes,
			},
		}
		listenAddrStr, _ := r.Context().Value(serverListenAddrCtxKey).(string)
		if listenAddrStr == "" {
			if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil {
				listenAddrStr = la.String()
			}
		}
		if listenInfo := buildListenContext(r, listenAddrStr); listenInfo != nil {
			healthPayload["listen"] = listenInfo
		}
		if !isUpdateCheckDisabled() {
			if cached, ok := readUpdateCheckCache(); ok && !cached.Failed && isValidReleaseTag(strings.TrimSpace(cached.LatestVersion)) {
				latest := strings.TrimSpace(cached.LatestVersion)
				healthPayload["update_check"] = map[string]any{
					"latest_version":   latest,
					"update_available": isNewerVersion(latest, version),
					"checked_at":       cached.CheckedAt.UTC().Format(time.RFC3339),
				}
			}
		}
	if st := snapshotPrewarmWatcherStatus(); st.Enabled {
		healthPayload["prewarm_watcher"] = st
	}
	applyGuardrailHealthSummary(healthPayload)
	applySessionHealthSummary(healthPayload)
	json.NewEncoder(w).Encode(healthPayload)
	})

	mux.HandleFunc("/api/compile/stream", compileStreamHandler)
	mux.HandleFunc("/api/compile/ab-eval", handleCompileABEval)
	mux.HandleFunc("/api/shutdown", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 POST"})
			return
		}
		serverShutdownMu.Lock()
		fn := serverShutdownFn
		serverShutdownMu.Unlock()
		if fn == nil {
			json.NewEncoder(w).Encode(map[string]string{"status": "no_active_server"})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"status": "shutting_down"})
		time.AfterFunc(80*time.Millisecond, fn)
	})
	mux.HandleFunc("/v1/chat/completions", openAIProxyHandler)
	mux.HandleFunc("/v1/responses", openAIResponsesProxyHandler)
	mux.HandleFunc("/v1/messages", anthropicProxyHandler)
	mux.HandleFunc("/v1/", v1PassthroughProxyHandler)
	mux.HandleFunc("/v1beta/", geminiRouteHandler)

	return mux
}

type serverStartOpts struct {
	PreferredAddr        string
	LANMode              bool
	AutoOpen             bool
	Quiet                bool
	Ephemeral            bool
	DefaultProfile       string
	UpstreamURL          *string
	UpstreamOpenAI       *string
	UpstreamAnthropic    *string
	UpstreamGemini       *string
	DisableThinking      *bool
	ReasoningEffort      *string
	DryRun               *bool
	CompileBudget        *string
	AsyncWarmup          *bool
	LocalFastPath        *bool
	SkipCacheControl     *bool
	CompressDeveloper    *bool
	CompressToolResults  *bool
	DefaultDomains       *string
	ToolResultKeepRecent *int
	StrategyPreset       string
	Passthrough          bool
	WatchPrewarm         bool
}

func startServer(preferredAddr string, autoOpen bool) {
	if err := startServerWithOptions(serverStartOpts{
		PreferredAddr: preferredAddr,
		AutoOpen:      autoOpen,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "[Error] %s: %v\n", cliText("启动失败", "startup failed"), err)
		os.Exit(1)
	}
}

func syncServerCircuitBreakers(cfg Config) (Profile, string) {
	effProfile, effUpstream := resolveEffectiveServerProfile(cfg)
	compilerCB.SyncTarget(compilerCBTargetKey(effProfile))
	if fbProf, hasFB, _ := resolveFallbackProfile(cfg, effProfile); hasFB {
		fallbackCompilerCB.SyncTarget(compilerCBTargetKey(fbProf))
	}
	return effProfile, effUpstream
}

var (
	serverShutdownTimeout = 15 * time.Second
	serverHandlerHook     func(http.Handler) http.Handler
)

func startEmbeddedProxyServer(opts serverStartOpts) (string, func(), <-chan error, error) {
	if profName := strings.TrimSpace(opts.DefaultProfile); profName != "" {
		cfg := loadConfig()
		if _, exists := cfg.Profiles[profName]; !exists {
			return "", nil, nil, fmt.Errorf("配置方案不存在: %s", profName)
		}
	}
	for _, rawUp := range []*string{opts.UpstreamURL, opts.UpstreamOpenAI, opts.UpstreamAnthropic, opts.UpstreamGemini} {
		if rawUp != nil && strings.TrimSpace(*rawUp) != "" {
			if err := validateOutboundURL(strings.TrimSpace(*rawUp)); err != nil {
				return "", nil, nil, fmt.Errorf("上游地址无效: %v", err)
			}
		}
	}
	if opts.ReasoningEffort != nil {
		if err := validateReasoningEffort(*opts.ReasoningEffort); err != nil {
			return "", nil, nil, err
		}
	}
	if opts.CompileBudget != nil {
		if _, err := parseStrictProxyDuration(*opts.CompileBudget); err != nil {
			return "", nil, nil, err
		}
	}
	if opts.DefaultDomains != nil {
		if _, err := parseProxyDefaultDomains(*opts.DefaultDomains); err != nil {
			return "", nil, nil, err
		}
	}
	if opts.ToolResultKeepRecent != nil && (*opts.ToolResultKeepRecent < 0 || *opts.ToolResultKeepRecent > 20) {
		return "", nil, nil, fmt.Errorf("历史工具输出保留轮次须在 0 至 20 之间")
	}
	if cliPreset := strings.TrimSpace(opts.StrategyPreset); cliPreset != "" {
		if err := validateStrategyPreset(cliPreset); err != nil {
			return "", nil, nil, err
		}
	}

	ln, actualAddr, err := bindAvailableListenerWithLAN(opts.PreferredAddr, opts.LANMode)
	if err != nil {
		return "", nil, nil, err
	}
	handler, err := newServerHandler(actualAddr)
	if err != nil {
		_ = ln.Close()
		return "", nil, nil, err
	}
	if serverHandlerHook != nil {
		handler = serverHandlerHook(handler)
	}

	// 服务端模式才启用代理提速默认值；统一按 CLI > env > saved preset > defaults 优先级一次性原子发布。
	configureProxySpeedDefaults()
	savedCfg := loadConfig()
	activeProf := getActiveProfile(savedCfg, strings.TrimSpace(opts.DefaultProfile))
	var startupPatches []sourcedValidatedPatch
	var startupPreset string
	if cliPreset := strings.TrimSpace(opts.StrategyPreset); cliPreset != "" {
		if normalizeStrategyPreset(cliPreset) == StrategyPresetCustom {
			startupPreset = StrategyPresetCustom
		} else if norm, vPreset, hasPatch, pErr := resolveStrategyPresetPatchWithPrecedence(cliPreset); pErr != nil {
			_ = ln.Close()
			return "", nil, nil, pErr
		} else {
			startupPreset = norm
			if hasPatch {
				startupPatches = append(startupPatches, sourcedValidatedPatch{patch: vPreset, source: "preset:" + norm})
			}
		}
	} else if savedPreset := strings.TrimSpace(activeProf.StrategyPreset); savedPreset != "" {
		if normalizeStrategyPreset(savedPreset) == StrategyPresetCustom {
			startupPreset = StrategyPresetCustom
		} else if norm, vPreset, hasPatch, pErr := resolveStrategyPresetPatchWithPrecedence(savedPreset); pErr == nil {
			startupPreset = norm
			if hasPatch {
				startupPatches = append(startupPatches, sourcedValidatedPatch{patch: vPreset, source: "preset:" + norm})
			}
		}
	}
	var proxyModeOverride *string
	if opts.Passthrough {
		modeStr := "passthrough"
		proxyModeOverride = &modeStr
	}
	if proxyModeOverride != nil || opts.DryRun != nil || opts.CompileBudget != nil || opts.AsyncWarmup != nil ||
		opts.LocalFastPath != nil || opts.SkipCacheControl != nil || opts.CompressDeveloper != nil ||
		opts.CompressToolResults != nil || opts.DefaultDomains != nil || opts.ToolResultKeepRecent != nil {
		vCLI, err := validateProxyPolicyPatch(proxyPolicyPatch{
			ProxyMode:            proxyModeOverride,
			DryRun:               opts.DryRun,
			CompileBudget:        opts.CompileBudget,
			AsyncWarmup:          opts.AsyncWarmup,
			LocalFastPath:        opts.LocalFastPath,
			SkipCacheControl:     opts.SkipCacheControl,
			CompressDeveloper:    opts.CompressDeveloper,
			CompressToolResults:  opts.CompressToolResults,
			DefaultDomains:       opts.DefaultDomains,
			ToolResultKeepRecent: opts.ToolResultKeepRecent,
		})
		if err != nil {
			_ = ln.Close()
			return "", nil, nil, err
		}
		startupPatches = append(startupPatches, sourcedValidatedPatch{patch: vCLI, source: "cli_flag"})
	}
	setServerRuntimeOverridesWithUpstreams(opts.DefaultProfile, opts.UpstreamURL, opts.UpstreamOpenAI, opts.UpstreamAnthropic, opts.UpstreamGemini, opts.DisableThinking, opts.ReasoningEffort)
	if len(startupPatches) > 0 || startupPreset != "" {
		publishProxyPolicyAtomically(startupPreset, startupPatches...)
	} else {
		startupView := snapshotRuntimePolicyTransparency(activeProf)
		dryRunLab.SyncMode(startupView.Policy.ProxyMode, time.Now())
		dryRunLab.SyncPresetWithMeta(startupView.EffectivePreset, startupView.Revision, effectivePolicyDigest(startupView.Policy))
	}

	var (
		stateLock           *stateDirLock
		unregisterOwnership = func() {}
		stopCacheFlusher    = func() {}
		startedFlushers     = false
	)
	lockPath := stateLockFilePath()
	if opts.Ephemeral {
		owner := probeStateLockOwner(lockPath)
		unregisterOwnership = registerPersistenceOwnership(
			persistenceModeEphemeralReadonly,
			owner,
			lockPath,
			"babel wrap 临时代理以只读隔离模式运行，不写入或覆盖共享持久化账本、历史与磁盘缓存",
		)
		if proxyValidationCachePersist && !isStatePersistenceWritable() {
			initValidationCacheFromDisk()
		}
	} else {
		var lockMeta stateLockMetadata
		var acquired bool
		stateLock, lockMeta, acquired = acquireStateDirLock(lockPath, serverInstanceID, actualAddr)
		if acquired {
			unregisterOwnership = registerPersistenceOwnership(persistenceModePrimaryOwner, lockMeta, lockPath, "")
			if proxyValidationCachePersist {
				initValidationCacheFromDisk()
			}
			loadSavingsHistory()
			startSavingsFlusher()
			loadAuditHistory()
			startAuditHistoryFlusher()
			_ = loadProxyXRaySnapshot()
			startedFlushers = true
		} else {
			note := "检测到另一运行中的 Babel 实例持有持久化写入锁，当前实例已降级为只读隔离模式（不写回共享账本/历史/缓存）"
			unregisterOwnership = registerPersistenceOwnership(persistenceModeSecondaryReadonly, lockMeta, lockPath, note)
			if proxyValidationCachePersist {
				initValidationCacheFromDisk()
			}
			// Only perform one-shot read-only loads when another OS process owns the lock,
			// never resetting in-memory stores if a primary server lives in the same process.
			persistenceOwnership.mu.RLock()
			hasInProcessPrimary := persistenceOwnership.primaryCount > 0
			persistenceOwnership.mu.RUnlock()
			if !hasInProcessPrimary {
				loadSavingsHistory()
				loadAuditHistory()
				_ = loadProxyXRaySnapshot()
			}
		}
	}

	proxyTerminalLogEnabled.Store(!opts.Quiet)
	prevLogRedactAsync := logRedactAsync.Load()
	startAsyncLogRedaction()
	if startedFlushers {
		stopCacheFlusher = startAsyncCacheFlusher(500 * time.Millisecond)
	}

	baseCtx, cancelBase := context.WithCancel(context.Background())
	var stopPrewarmWatcher func()
	if !opts.Ephemeral && (opts.WatchPrewarm || isWatchPrewarmEnabledByEnv()) {
		stopPrewarmWatcher = startWorkspacePrewarmWatcher(baseCtx, "", strings.TrimSpace(opts.DefaultProfile), 0)
	}
	var activeReqWG sync.WaitGroup
	trackedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		activeReqWG.Add(1)
		defer activeReqWG.Done()
		handler.ServeHTTP(w, r)
	})
	srv := &http.Server{
		Handler:           trackedHandler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB；WriteTimeout 留空以支持长 SSE 流。
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}
	unregisterProof := registerInstanceProof(actualAddr)
	unregisterListenAddr := registerActiveServerListenAddr(actualAddr)
	errCh := make(chan error, 1)
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		errCh <- srv.Serve(ln)
	}()

	var stopOnce sync.Once
	shutdown := func() {
		stopOnce.Do(func() {
			unregisterListenAddr()
			unregisterProof()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
			defer cancel()
			if err := srv.Shutdown(shutdownCtx); err != nil {
				cancelBase()
				_ = srv.Close()
			} else {
				cancelBase()
			}
			<-serveDone
			activeReqWG.Wait()
			shutdownShadowWarmup()
			drainAsyncLogRedaction(30 * time.Second)
			logRedactAsync.Store(prevLogRedactAsync)
			closeAllOutboundIdleConnections()
			sharedLocalProbeTransport.CloseIdleConnections()
			stopCacheFlusher()
			if stopPrewarmWatcher != nil {
				stopPrewarmWatcher()
			}
			if startedFlushers {
				stopSavingsFlusher()
				stopAuditHistoryFlusher()
				_ = flushProxyXRaySnapshot()
			}
			stateLock.Release()
			unregisterOwnership()
			proxyTerminalLogEnabled.Store(false)
			resetServerRuntimeOverrides()
		})
	}
	return actualAddr, shutdown, errCh, nil
}

func writeServerStartupBanner(
	w io.Writer,
	actualAddr, localURL, displayURL, probeAddr string,
	lanURLs []string,
	nonLoopback bool,
	listenPort string,
	effProfile Profile,
	effUpstream string,
	snap proxyPolicySnapshot,
	headlessLinux bool,
) {
	if nonLoopback {
		fmt.Fprintln(w, cliText("[+] Babel-DSL 服务已就绪（局域网监听模式）:", "[+] Babel proxy ready (LAN listen mode):"))
		fmt.Fprintf(w, "    - %s %s\n", cliText("监听地址:      ", "Listen address: "), actualAddr)
		fmt.Fprintf(w, "    - %s %s\n", cliText("本机访问:      ", "Local access:   "), localURL)
		if len(lanURLs) > 0 {
			fmt.Fprintf(w, "    - %s %s\n", cliText("局域网访问:    ", "LAN access:     "), strings.Join(lanURLs, " · "))
		} else if listenPort != "" {
			fmt.Fprintf(w, "    - %s http://<%s>:%s\n", cliText("局域网访问:    ", "LAN access:     "), cliText("本机局域网IP", "LAN-IP"), listenPort)
		}
		fmt.Fprintln(w, cliText(
			"    - [!] 安全提示:   当前已开放非环回监听，同局域网设备可直接访问控制台与代理；请仅在可信内网使用，切勿直接暴露公网。",
			"    - [!] Security:   Listening on a non-loopback interface; devices on the same LAN can reach the console and proxy. Use on trusted networks only, never expose directly to the public internet.",
		))
	} else {
		fmt.Fprintln(w, cliText("[+] Babel-DSL 服务已就绪:", "[+] Babel proxy ready:"))
		fmt.Fprintf(w, "    - %s %s\n", cliText("Web 控制台:    ", "Web console:    "), localURL)
	}
	fmt.Fprintf(w, "    - %s %s/healthz\n", cliText("健康检查:      ", "Health check:   "), displayURL)
	fmt.Fprintf(w, "    - %s %s/v1/chat/completions · %s/v1/responses\n", cliText("OpenAI 代理:   ", "OpenAI proxy:   "), displayURL, displayURL)
	fmt.Fprintf(w, "    - %s %s/v1/messages (%s)\n", cliText("Anthropic 代理:", "Anthropic proxy:"), displayURL, cliText("其余 /v1/* 自动流式透传", "other /v1/* streamed transparently"))
	fmt.Fprintf(w, "    - %s %s/v1beta/models/<model>:generateContent\n", cliText("Gemini 代理:   ", "Gemini proxy:   "), displayURL)
	fmt.Fprintf(w, "    - %s %s\n", cliText("配置文件:      ", "Config file:    "), configPath())
	pMode, pWritable, pOwnerPID, pOwnerAddr, _, _ := currentPersistenceOwnership()
	if pWritable {
		fmt.Fprintf(w, "    - %s %s (%s)\n",
			cliText("持久化作用域:  ", "Persistence:    "),
			firstNonEmpty(pMode, persistenceModePrimaryOwner),
			cliText("账本/历史/缓存可写入", "ledger/history/cache writable"),
		)
	} else {
		ownerDesc := ""
		if pOwnerPID > 0 {
			ownerDesc = fmt.Sprintf(cliText("，主写入实例 PID=%d %s", "; primary owner PID=%d %s"), pOwnerPID, pOwnerAddr)
		}
		fmt.Fprintf(w, "    - %s [!] %s (%s%s)\n",
			cliText("持久化作用域:  ", "Persistence:    "),
			pMode,
			cliText("只读隔离，不写入共享账本/历史/缓存", "read-only isolated; shared ledger/history/cache not written"),
			ownerDesc,
		)
	}
	fmt.Fprintf(w, "    - %s %s (model=%s | disable_thinking=%t | encoding=%s)\n",
		cliText("生效模型方案:  ", "Active profile: "),
		firstNonEmpty(effProfile.Name, "default"), effProfile.Model, effProfile.DisableThinking, normalizeTokenEncoding(effProfile.TokenEncoding))
	openAIUp := firstNonEmpty(sanitizeURLForDisplay(effProfile.UpstreamOpenAI), sanitizeURLForDisplay(effUpstream))
	if openAIUp == "" {
		openAIUp = cliText("[!] 未配置：OpenAI / Codex 等请求会被拒绝（400，请配置 upstream_openai）", "[!] Unset: OpenAI / Codex requests will return HTTP 400 (configure upstream_openai)")
	}
	anthropicUp := firstNonEmpty(sanitizeURLForDisplay(effProfile.UpstreamAnthropic), sanitizeURLForDisplay(effUpstream))
	if anthropicUp == "" {
		anthropicUp = cliText("[!] 未配置：Claude Code 等请求会被拒绝（400）", "[!] Unset: Claude Code requests will return HTTP 400")
	}
	geminiUp := firstNonEmpty(sanitizeURLForDisplay(effProfile.UpstreamGemini), sanitizeURLForDisplay(effUpstream))
	if geminiUp == "" {
		geminiUp = cliText("[!] 未配置：Gemini CLI 等请求会被拒绝（400）", "[!] Unset: Gemini CLI requests will return HTTP 400")
	}
	fmt.Fprintln(w, cliText("    - 代理上游（你的客户端请求最终发往哪里）:", "    - Upstreams (where client requests are forwarded):"))
	fmt.Fprintf(w, "        OpenAI    → %s\n", openAIUp)
	fmt.Fprintf(w, "        Anthropic → %s\n", anthropicUp)
	fmt.Fprintf(w, "        Gemini    → %s\n", geminiUp)
	fmt.Fprintln(w, cliText(
		"    - 接入指南:       docs/usage/proxy-quickstart.md（或 Web「透明代理」→「接入向导」）",
		"    - Quickstart:     docs/usage/proxy-quickstart.md (or Web Proxy -> Setup Wizard)",
	))
	fmt.Fprintln(w, cliText(
		"    - 表达策略:       mixed（高密度巴别语 / 关系·条件·约束）",
		"    - Dialect:        mixed (high-density Babel-DSL / relations, conditions, constraints)",
	))
	fmt.Fprintf(w, "    - %s %s (%s)\n",
		cliText("领域表达目录:  ", "Domains dir:    "),
		globalDomainsDir(),
		cliText("支持 ./domains 覆盖", "overridable via ./domains"),
	)
	fmt.Fprintf(w, "    - %s %s (%s)\n",
		cliText("LRU 缓存池:    ", "LRU cache:      "),
		cacheFilePath(),
		fmt.Sprintf(
			cliText("上限 %d 条 / %d MiB，异步防抖落盘；校验缓存持久化=%t", "limit %d entries / %d MiB, async debounced flush; validation_cache_persist=%t"),
			maxCacheEntries, maxCacheBytesLimit()/(1024*1024), proxyValidationCachePersist,
		),
	)
	fmt.Fprintf(w, "    - %s %s\n",
		cliText("代理并发控制:  ", "Concurrency:    "),
		fmt.Sprintf(
			cliText("全局上限 %d / 单请求块并发 %d / 队列超时 %v", "global limit %d / per-request blocks %d / queue timeout %v"),
			proxyCompileSem.Status()["limit"], proxyBlockConcurrency, proxyCompileQueueTimeout,
		),
	)
	domainSummary := "off"
	if len(snap.DefaultDomains) > 0 {
		domainSummary = strings.Join(snap.DefaultDomains, ",")
	}
	fmt.Fprintf(w, "    - %s %s\n",
		cliText("代理策略:      ", "Proxy policy:   "),
		fmt.Sprintf(
			cliText(
				"Dry-Run %t / 校验缓存 %s / 负缓存 %s / 编译预算 %s / 异步预热 %t (user≥%d次) / 本地快路径 %t / 工具输出瘦身 %t (保留最近%d条 · 蒸馏=%s · 代码去重=%t) / 字面量修复 %t / 工具描述深压 %t / 默认领域 %s / 保护cache_control %t / 最小长度 %d / 跳过非散文 %t",
				"dry_run=%t / val_cache=%s / neg_cache=%s / budget=%s / async_warmup=%t (user>=%d) / local_fast=%t / tool_results=%t (keep_recent=%d, distill=%s, code_dedup=%t) / auto_repair=%t / tool_descs=%t / domains=%s / skip_cache_control=%t / min_runes=%d / skip_non_prose=%t",
			),
			snap.DryRun, proxySpeedDurationLabel(proxyValidationCacheTTL), proxySpeedDurationLabel(proxyNegativeCacheTTL),
			proxySpeedDurationLabel(snap.CompileBudget), snap.AsyncWarmup, snap.WarmupUserMinHits, snap.LocalFastPath, snap.CompressToolResults, snap.ToolResultKeepRecent, snap.ToolResultDistill, snap.EnableCodeBlockDedup, snap.AutoRepairLiterals, snap.CompressToolDescriptions, domainSummary, snap.SkipCacheControl, snap.MinRunes, snap.SkipNonProse,
		),
	)
	fmt.Fprintln(w, cliText("    - 客户端接入示例:", "    - Client env examples:"))
	if runtime.GOOS == "windows" {
		fmt.Fprintf(w, "        $env:OPENAI_BASE_URL=\"%s/v1\"\n", displayURL)
		fmt.Fprintf(w, "        $env:ANTHROPIC_BASE_URL=\"%s\"\n", displayURL)
		fmt.Fprintf(w, "        $env:GOOGLE_GEMINI_BASE_URL=\"%s\"\n", displayURL)
	} else {
		fmt.Fprintf(w, "        export OPENAI_BASE_URL=\"%s/v1\"\n", displayURL)
		fmt.Fprintf(w, "        export ANTHROPIC_BASE_URL=\"%s\"\n", displayURL)
		fmt.Fprintf(w, "        export GOOGLE_GEMINI_BASE_URL=\"%s\"\n", displayURL)
	}
	statusCmd := "babel status"
	if probeAddr != "" && probeAddr != "127.0.0.1:8080" && probeAddr != "localhost:8080" {
		statusCmd = fmt.Sprintf("babel status --serve %s", probeAddr)
	}
	fmt.Fprintf(w, "    - %s %s (%s)\n",
		cliText("终端监测命令:  ", "Status check:   "),
		statusCmd,
		cliText("加 --quiet 可静默请求流水线日志", "pass --quiet to silence request logs"),
	)
	if headlessLinux {
		if nonLoopback {
			fmt.Fprintln(w, cliText(
				"    - 无桌面终端提示: 已跳过自动打开浏览器，请直接从同局域网电脑的浏览器访问上方「局域网访问」地址。",
				"    - Headless note:  Skipped auto-opening a browser; open the LAN access URL above from a browser on the same network.",
			))
		} else if listenPort != "" {
			fmt.Fprintln(w, cliText(
				"    - 无桌面终端提示: 当前仅监听 127.0.0.1；若需从局域网电脑直接打开控制台（免配 SSH 隧道），可改用：",
				"    - Headless note:  Listening on 127.0.0.1 only; to open the console directly over a trusted LAN without an SSH tunnel, run:",
			))
			fmt.Fprintf(w, "        babel serve --addr 0.0.0.0:%s   (%s)\n", listenPort, cliText("或直接执行 babel serve --lan", "or run `babel serve --lan`"))
			fmt.Fprintf(w, "      %s %s:\n", cliText("若需保持仅本机监听，可在本地电脑执行 SSH 转发后打开", "To stay loopback-only, forward the port over SSH and open"), localURL)
			fmt.Fprintf(w, "        ssh -L %s:127.0.0.1:%s <user>@<server-ip>\n", listenPort, listenPort)
		}
	}
}

func startServerWithOptions(opts serverStartOpts) error {
	actualAddr, shutdown, errCh, err := startEmbeddedProxyServer(opts)
	if err != nil {
		return err
	}
	defer shutdown()

	manualStopCh := make(chan struct{})
	var manualOnce sync.Once
	restoreShutdown := setServerShutdownFunc(func() {
		manualOnce.Do(func() { close(manualStopCh) })
	})
	defer restoreShutdown()

	localURL, lanURLs, nonLoopback, listenPort := describeListenEndpoints(actualAddr)
	displayURL := localURL
	if len(lanURLs) > 0 {
		displayURL = lanURLs[0]
	}
	probeAddr := actualAddr
	if dAddr, _, pErr := localProbeAddress(actualAddr); pErr == nil {
		probeAddr = dAddr
	}
	if !opts.Quiet {
		effProfile, effUpstream := syncServerCircuitBreakers(loadConfig())
		snap := snapshotProxyPolicy()
		writeServerStartupBanner(os.Stdout, actualAddr, localURL, displayURL, probeAddr, lanURLs, nonLoopback, listenPort, effProfile, effUpstream, snap, isHeadlessLinux())
	}

	if opts.AutoOpen && !isHeadlessLinux() {
		openBrowser(localURL)
	}

	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf(cliText("服务异常退出: %w", "server exited unexpectedly: %w"), err)
		}
	case <-manualStopCh:
	case <-sigCtx.Done():
	}
	return nil
}
