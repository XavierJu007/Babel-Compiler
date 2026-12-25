package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

type instanceProofRecord struct {
	Addr       string `json:"addr"`
	PID        int    `json:"pid"`
	Token      string `json:"token"`
	Version    string `json:"version,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Executable string `json:"executable,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
}

var (
	activeInstanceTokensMu sync.RWMutex
	activeInstanceTokens   = map[string]string{}
)

// babelInstanceProofPath anchors wrap instance proofs exclusively in the OS
// user's private home runtime directory — never in a workspace directory or
// alongside an auto-discovered ./babel.config.json.
func babelInstanceProofPath(addr string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("cannot resolve user home directory for instance proof")
	}
	absHome, err := filepath.Abs(home)
	if err != nil {
		return "", err
	}
	return filepath.Join(absHome, ".babel_runtime", "instance-"+sha256Hex(addr)[:24]+".json"), nil
}

func randomHexBytes(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func computeInstanceHMAC(token, challenge string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte(challenge))
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyInstanceHMAC(token, challenge, gotProof string) bool {
	if token == "" || challenge == "" || gotProof == "" {
		return false
	}
	expected := computeInstanceHMAC(token, challenge)
	return hmac.Equal([]byte(strings.ToLower(strings.TrimSpace(gotProof))), []byte(expected))
}

func signInstanceChallenge(localAddr, challenge string) (string, bool) {
	if localAddr == "" || challenge == "" || len(challenge) > 128 {
		return "", false
	}
	activeInstanceTokensMu.RLock()
	token, ok := activeInstanceTokens[localAddr]
	activeInstanceTokensMu.RUnlock()
	if !ok || token == "" {
		return "", false
	}
	return computeInstanceHMAC(token, challenge), true
}

func instanceProofAddrs(addr string) []string {
	addrs := []string{addr}
	seen := map[string]bool{addr: true}
	addUnique := func(candidate string) {
		if candidate != "" && !seen[candidate] {
			seen[candidate] = true
			addrs = append(addrs, candidate)
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addrs
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		addUnique(net.JoinHostPort("0.0.0.0", port))
		addUnique(net.JoinHostPort("::", port))
		addUnique(net.JoinHostPort("127.0.0.1", port))
		addUnique(net.JoinHostPort("::1", port))
	}
	return addrs
}

func registerInstanceProof(addr string) func() {
	token, err := randomHexBytes(32)
	if err != nil {
		return func() {}
	}
	allAddrs := instanceProofAddrs(addr)
	activeInstanceTokensMu.Lock()
	for _, a := range allAddrs {
		activeInstanceTokens[a] = token
	}
	activeInstanceTokensMu.Unlock()

	exePath, _ := os.Executable()
	if len(exePath) > 1024 {
		exePath = ""
	}
	mode := string(snapshotProxyPolicy().ProxyMode)
	if mode == "" {
		mode = "active"
	}
	startedAt := time.Now().UTC().Format(time.RFC3339)

	var createdPaths []string
	for _, a := range allAddrs {
		proofPath, pathErr := babelInstanceProofPath(a)
		if pathErr != nil {
			continue
		}
		dir := filepath.Dir(proofPath)
		dirInfo, lErr := os.Lstat(dir)
		if os.IsNotExist(lErr) {
			if os.MkdirAll(dir, 0700) == nil {
				dirInfo, lErr = os.Lstat(dir)
			}
		}
		// Establish non-symlink directory identity and ownership BEFORE any Chmod or file creation.
		if lErr == nil && dirInfo.IsDir() && dirInfo.Mode()&os.ModeSymlink == 0 && isOwnedByCurrentUser(dirInfo) {
			dirTrusted := true
			if runtime.GOOS != "windows" {
				if dirInfo.Mode().Perm()&0077 != 0 {
					if err := os.Chmod(dir, 0700); err != nil {
						dirTrusted = false
					} else if refreshed, rErr := os.Lstat(dir); rErr != nil || !refreshed.IsDir() || refreshed.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(refreshed) || refreshed.Mode().Perm()&0077 != 0 {
						dirTrusted = false
					}
				}
			}
			if dirTrusted {
				rec := instanceProofRecord{
					Addr:       a,
					PID:        os.Getpid(),
					Token:      token,
					Version:    version,
					Commit:     commit,
					Mode:       mode,
					Executable: exePath,
					StartedAt:  startedAt,
				}
				if data, mErr := json.Marshal(rec); mErr == nil {
					if tmp, cErr := os.CreateTemp(dir, ".instance-*"); cErr == nil {
						tmpName := tmp.Name()
						_, wErr := tmp.Write(data)
						chmodErr := tmp.Chmod(0600)
						closeErr := tmp.Close()
						if wErr == nil && (runtime.GOOS == "windows" || chmodErr == nil) && closeErr == nil {
							if os.Rename(tmpName, proofPath) == nil {
								createdPaths = append(createdPaths, proofPath)
							} else {
								_ = os.Remove(tmpName)
							}
						} else {
							_ = os.Remove(tmpName)
						}
					}
				}
			}
		}
	}
	return func() {
		activeInstanceTokensMu.Lock()
		for _, a := range allAddrs {
			if activeInstanceTokens[a] == token {
				delete(activeInstanceTokens, a)
			}
		}
		activeInstanceTokensMu.Unlock()
		for _, proofPath := range createdPaths {
			if fi, lErr := os.Lstat(proofPath); lErr == nil && fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0 && isOwnedByCurrentUser(fi) {
				_ = os.Remove(proofPath)
			}
		}
	}
}

func readInstanceProofToken(addr string) (string, bool) {
	proofPath, err := babelInstanceProofPath(addr)
	if err != nil {
		return "", false
	}
	dir := filepath.Dir(proofPath)
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(dirInfo) {
		return "", false
	}
	if runtime.GOOS != "windows" && dirInfo.Mode().Perm()&0077 != 0 {
		return "", false
	}
	fileInfo, err := os.Lstat(proofPath)
	if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(fileInfo) {
		return "", false
	}
	if runtime.GOOS != "windows" && fileInfo.Mode().Perm()&0077 != 0 {
		return "", false
	}
	data, err := readBoundedRegularFile(proofPath, 4096)
	if err != nil {
		return "", false
	}
	var rec instanceProofRecord
	if json.Unmarshal(data, &rec) != nil || rec.Addr != addr || len(rec.Token) < 32 {
		return "", false
	}
	return rec.Token, true
}

func checkRunningBabelProxy(rawAddr string) (string, bool) {
	addr, _, ok := checkRunningBabelProxyWithToken(rawAddr)
	return addr, ok
}

func diagnoseOccupiedWrapServePort(rawAddr string, stderr io.Writer) int {
	addr, _, err := localProbeAddress(rawAddr)
	if err != nil || !isLocalProbeAddr(addr) {
		return 0
	}
	conn, dialErr := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if dialErr != nil {
		return 0
	}
	_ = conn.Close()

	client := newLocalProbeHTTPClient(addr, 500*time.Millisecond)
	resp, httpErr := client.Get("http://" + addr + "/healthz")
	isBabelService := false
	if httpErr == nil {
		isBabelService = resp.Header.Get("X-Babel-Service") == "babel-compiler"
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	if isBabelService {
		fmt.Fprintf(stderr, cliText(
			"[Error] 端口 %s 上已在运行一个 Babel 实例，但本机实例身份校验未通过（可能属于其他用户或不同的 HOME/BABEL_RUNTIME_DIR），无法安全复用或重复绑定；请更换 -serve 端口，或省略 -serve 使用隔离临时代理。\n",
			"[Error] A Babel instance is already listening on %s, but instance-proof verification failed (it may belong to another user or a different HOME/BABEL_RUNTIME_DIR); choose another -serve port or omit -serve for an isolated ephemeral proxy.\n",
		), addr)
		return 1
	}
	fmt.Fprintf(stderr, cliText(
		"[Error] 端口 %s 已被其他非 Babel 进程占用，无法复用或启动代理；请更换 -serve 端口（如 127.0.0.1:8081），或省略 -serve 使用隔离临时代理。\n",
		"[Error] Port %s is already occupied by a non-Babel process; choose another -serve port (e.g. 127.0.0.1:8081) or omit -serve for an isolated ephemeral proxy.\n",
	), addr)
	return 1
}

func checkRunningBabelProxyWithToken(rawAddr string) (string, string, bool) {
	addr, boundAddr, err := localProbeAddress(rawAddr)
	if err != nil || !isLocalProbeAddr(addr) {
		return "", "", false
	}
	token, ok := readInstanceProofToken(addr)
	if !ok && boundAddr != addr {
		token, ok = readInstanceProofToken(boundAddr)
	}
	if !ok {
		return "", "", false
	}
	challenge, err := randomHexBytes(16)
	if err != nil {
		return "", "", false
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return "", "", false
	}
	req.Header.Set("X-Babel-Instance-Challenge", challenge)
	client := newLocalProbeHTTPClient(addr, 1500*time.Millisecond)
	resp, err := client.Do(req)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", false
	}
	if resp.Header.Get("X-Babel-Service") != "babel-compiler" {
		return "", "", false
	}
	if !verifyInstanceHMAC(token, challenge, resp.Header.Get("X-Babel-Instance-Proof")) {
		return "", "", false
	}
	var doc struct {
		Status     string         `json:"status"`
		Version    string         `json:"version"`
		ProxySpeed map[string]any `json:"proxy_speed"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&doc) != nil ||
		doc.Status != "ok" || strings.TrimSpace(doc.Version) == "" || doc.ProxySpeed == nil {
		return "", "", false
	}
	return addr, token, true
}

func mergeChildEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			out = append(out, entry)
			continue
		}
		key := entry[:eq]
		skip := false
		for k := range overrides {
			if strings.EqualFold(key, k) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, entry)
		}
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func extractProxyURLHostname(proxyURL string) string {
	u, err := url.Parse(strings.TrimSpace(proxyURL))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Hostname())
}

func appendLoopbackNoProxy(existing string, extraHosts ...string) string {
	var parts []string
	seen := make(map[string]bool)
	hasHost := func(host string) bool {
		norm := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
		return norm != "" && seen[norm]
	}
	for _, raw := range strings.Split(existing, ",") {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if item == "*" {
			return strings.TrimSpace(existing)
		}
		seen[strings.ToLower(strings.Trim(item, "[]"))] = true
		parts = append(parts, item)
	}
	for _, candidate := range append([]string{"127.0.0.1", "localhost"}, extraHosts...) {
		trimmed := strings.TrimSpace(candidate)
		if trimmed == "" || hasHost(trimmed) {
			continue
		}
		seen[strings.ToLower(strings.Trim(trimmed, "[]"))] = true
		parts = append(parts, trimmed)
	}
	return strings.Join(parts, ",")
}

func buildWrapChildEnv(base []string, proxyURL string) []string {
	overrides := map[string]string{
		"OPENAI_BASE_URL":        proxyURL + "/v1",
		"ANTHROPIC_BASE_URL":     proxyURL,
		"GOOGLE_GEMINI_BASE_URL": proxyURL,
		"BABEL_PROXY_URL":        proxyURL,
	}
	hasOutboundProxy := false
	var noProxyUpper, noProxyLower, noProxyOther string
	filtered := make([]string, 0, len(base))
	for _, entry := range base {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			filtered = append(filtered, entry)
			continue
		}
		key, val := entry[:eq], entry[eq+1:]
		if strings.EqualFold(key, "BABEL_AUTH_TOKEN") {
			continue
		}
		filtered = append(filtered, entry)
		if (strings.EqualFold(key, "HTTP_PROXY") || strings.EqualFold(key, "HTTPS_PROXY") || strings.EqualFold(key, "ALL_PROXY")) && strings.TrimSpace(val) != "" {
			hasOutboundProxy = true
		}
		if key == "NO_PROXY" {
			noProxyUpper = val
		} else if key == "no_proxy" {
			noProxyLower = val
		} else if strings.EqualFold(key, "NO_PROXY") {
			noProxyOther = val
		}
	}
	if hasOutboundProxy {
		proxyHost := extractProxyURLHostname(proxyURL)
		overrides["NO_PROXY"] = appendLoopbackNoProxy(firstNonEmpty(noProxyUpper, noProxyLower, noProxyOther), proxyHost)
		if runtime.GOOS != "windows" {
			overrides["no_proxy"] = appendLoopbackNoProxy(firstNonEmpty(noProxyLower, noProxyUpper, noProxyOther), proxyHost)
		}
	}
	return mergeChildEnv(filtered, overrides)
}

func normalizeWrapServeAddr(raw string) string {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") {
		trimmed = trimmed[len("http://"):]
	} else if strings.HasPrefix(lower, "https://") {
		trimmed = trimmed[len("https://"):]
	}
	return strings.TrimSuffix(trimmed, "/")
}

func sharesTerminalForegroundPGID(ttyPGID, selfPGID, childPGID int) bool {
	return ttyPGID > 0 && selfPGID > 0 && childPGID > 0 &&
		ttyPGID == selfPGID && ttyPGID == childPGID
}

func runWrappedChild(child *exec.Cmd) error {
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	if err := child.Start(); err != nil {
		signal.Stop(sigCh)
		return err
	}
	doneCh := make(chan struct{})
	var forwardWG sync.WaitGroup
	forwardWG.Add(1)
	go func() {
		defer forwardWG.Done()
		for {
			select {
			case sig := <-sigCh:
				// Only skip forwarding SIGINT when stdin is a terminal sharing the
				// child's foreground process group (where kernel Ctrl+C already hits it).
				if sig != os.Interrupt || shouldForwardChildInterrupt(child) {
					_ = child.Process.Signal(sig)
				}
			case <-doneCh:
				return
			}
		}
	}()
	runErr := child.Wait()
	signal.Stop(sigCh)
	close(doneCh)
	forwardWG.Wait()
	return runErr
}

// runCLIWrap runs an external interactive CLI (`claude`, `codex`, `gemini`, etc.)
// with OPENAI_BASE_URL, ANTHROPIC_BASE_URL, GOOGLE_GEMINI_BASE_URL and BABEL_PROXY_URL
// wired automatically to a running or ephemeral Babel transparent proxy.
func runCLIWrap(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel wrap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	serveAddr := fs.String("serve", "", cliText("复用运行中的本机代理地址或指定临时代理监听地址（默认自动探测已有 127.0.0.1:8080 或 127.0.0.1:0）", "Reuse a running local proxy address or bind an ephemeral proxy (default: auto-probe 127.0.0.1:8080 or 127.0.0.1:0)"))
	profileName := fs.String("profile", "", cliText("指定使用的已保存配置方案名称", "Saved profile name to use"))
	presetFlag := fs.String("preset", "", cliText("临时代理策略预设：local_only | instant | balanced", "Strategy preset for ephemeral proxy: local_only | instant | balanced"))
	toolResultDistillFlag := fs.String("tool-result-distill", "", cliText("历史工具结果蒸馏模式：off | epoch | aggressive", "Historical tool-result distillation mode: off | epoch | aggressive"))
	upstreamURL := fs.String("upstream-url", "", cliText("透明代理默认上游基址（会话级覆盖）", "Default proxy upstream base URL (session override)"))
	upstreamOpenAI := fs.String("upstream-openai", "", cliText("OpenAI (/v1/*) 专属上游基址（会话级覆盖）", "OpenAI (/v1/*) upstream base URL (session override)"))
	upstreamAnthropic := fs.String("upstream-anthropic", "", cliText("Anthropic (/v1/messages) 专属上游基址（会话级覆盖）", "Anthropic (/v1/messages) upstream base URL (session override)"))
	upstreamGemini := fs.String("upstream-gemini", "", cliText("Gemini (/v1beta/*) 专属上游基址（会话级覆盖）", "Gemini (/v1beta/*) upstream base URL (session override)"))
	disableThinking := fs.Bool("disable-thinking", false, cliText("关闭编译器思考模式（会话级覆盖）", "Disable compiler thinking mode (session override)"))
	reasoningEffort := fs.String("reasoning-effort", "", cliText("低推理档位（none | minimal | low）", "Low reasoning effort (none | minimal | low)"))
	dryRunFlag := fs.Bool("dry-run", false, cliText("开启代理 Dry-Run 观察模式", "Start proxy in Dry-Run observation mode"))
	compileBudgetFlag := fs.String("compile-budget", "", cliText("代理单请求编译预算，如 5s / 10s / off", "Per-request proxy compile budget, e.g. 5s / 10s / off"))
	asyncWarmupFlag := fs.Bool("async-warmup", true, cliText("开启代理后台异步预热", "Enable background async warmup"))
	localFastFlag := fs.Bool("local-fast", true, cliText("开启代理本地无损快路径", "Enable local lossless fast path"))
	skipCacheControlFlag := fs.Bool("skip-cache-control", true, cliText("保护 cache_control / prompt_cache_key / cachedContent 前缀", "Protect cache_control / prompt_cache_key / cachedContent prefixes"))
	compressDevFlag := fs.Bool("compress-developer", false, cliText("允许压缩 developer 角色消息", "Allow compressing developer-role messages"))
	compressToolsFlag := fs.Bool("compress-tool-results", true, cliText("允许代理对历史 tool/tool_result 执行 <1ms 本地无损瘦身（保留最近 2 轮）", "Enable <1ms local compaction of historical tool results"))
	proxyDomainsFlag := fs.String("proxy-domains", "", cliText("临时代理默认领域（如 auto、coding-agent 或 off）", "Default domains for ephemeral proxy (auto, coding-agent, or off)"))
	toolResultKeepFlag := fs.Int("tool-result-keep", 2, cliText("历史工具输出保留最近轮次（0..20）", "Recent tool-result turns to keep uncompressed (0..20)"))
	quiet := fs.Bool("q", false, cliText("静默 wrap 就绪提示与实时代理日志", "Silence wrap banner and session stats"))

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("wrap", stdout, stderr)
			return 0
		}
		return 2
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		printSubcommandHelp("wrap", stderr, stderr)
		return 2
	}

	var (
		presetOverride              *string
		toolResultDistillOverride   *string
		upstreamURLOverride         *string
		upstreamOpenAIOverride      *string
		upstreamAnthropicOverride   *string
		upstreamGeminiOverride      *string
		disableThinkingOverride     *bool
		reasoningEffortOverride     *string
		dryRunOverride              *bool
		compileBudgetOverride       *string
		asyncWarmupOverride         *bool
		localFastOverride           *bool
		skipCacheControlOverride    *bool
		compressDeveloperOverride   *bool
		compressToolResultsOverride *bool
		proxyDomainsOverride        *string
		toolResultKeepOverride      *int
	)
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "preset":
			presetOverride = presetFlag
		case "tool-result-distill":
			toolResultDistillOverride = toolResultDistillFlag
		case "upstream-url":
			upstreamURLOverride = upstreamURL
		case "upstream-openai":
			upstreamOpenAIOverride = upstreamOpenAI
		case "upstream-anthropic":
			upstreamAnthropicOverride = upstreamAnthropic
		case "upstream-gemini":
			upstreamGeminiOverride = upstreamGemini
		case "disable-thinking":
			disableThinkingOverride = disableThinking
		case "reasoning-effort":
			reasoningEffortOverride = reasoningEffort
		case "dry-run":
			dryRunOverride = dryRunFlag
		case "compile-budget":
			compileBudgetOverride = compileBudgetFlag
		case "async-warmup":
			asyncWarmupOverride = asyncWarmupFlag
		case "local-fast":
			localFastOverride = localFastFlag
		case "skip-cache-control":
			skipCacheControlOverride = skipCacheControlFlag
		case "compress-developer":
			compressDeveloperOverride = compressDevFlag
		case "compress-tool-results":
			compressToolResultsOverride = compressToolsFlag
		case "proxy-domains":
			proxyDomainsOverride = proxyDomainsFlag
		case "tool-result-keep":
			toolResultKeepOverride = toolResultKeepFlag
		}
	})

	var normPreset, normDistill string
	if presetOverride != nil {
		var err error
		normPreset, err = validateWrapPreset(*presetOverride)
		if err != nil {
			fmt.Fprintf(stderr, "[Error] %v\n", err)
			return 2
		}
	}
	if toolResultDistillOverride != nil {
		var err error
		normDistill, err = validateWrapToolResultDistill(*toolResultDistillOverride)
		if err != nil {
			fmt.Fprintf(stderr, "[Error] %v\n", err)
			return 2
		}
	}

	initDiskCache()
	_, _ = reloadDomains()

	hasSessionOverrides := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "serve" && f.Name != "q" {
			hasSessionOverrides = true
		}
	})

	cfg := loadConfig()
	activeProf := getActiveProfile(cfg, strings.TrimSpace(*profileName))
	explicitUpstreams := map[string]bool{
		"url":       upstreamURLOverride != nil,
		"openai":    upstreamOpenAIOverride != nil,
		"anthropic": upstreamAnthropicOverride != nil,
		"gemini":    upstreamGeminiOverride != nil,
	}
	normalizedServe := normalizeWrapServeAddr(*serveAddr)
	normalizedEnvServe := normalizeWrapServeAddr(os.Getenv("BABEL_SERVE_ADDR"))

	var derivedUpstreams map[string]string
	if !explicitUpstreams["url"] {
		targetServe := firstNonEmpty(normalizedServe, normalizedEnvServe)
		derivedUpstreams = deriveWrapUpstreams(activeProf, explicitUpstreams, os.Getenv, func(raw string) bool {
			return isBabelWrapLoopbackEnvURL(raw, targetServe)
		})
	}

	var (
		proxyAddr   string
		reusedToken string
		shutdown    func()
		reused      bool
	)
	if normalizedServe != "" {
		if existingAddr, token, alive := checkRunningBabelProxyWithToken(normalizedServe); alive {
			if hasSessionOverrides {
				fmt.Fprintf(stderr, cliText(
					"[Error] 目标代理 %s 已在运行中，不能同时指定会话覆盖参数（如 -preset / -tool-result-distill / -dry-run / -profile / -upstream-*）静默复用；请省略 -serve 以启动隔离临时代理，或移除覆盖参数。\n",
					"[Error] Target proxy %s is already running and cannot be reused with session override flags (e.g. -preset / -tool-result-distill / -dry-run / -profile / -upstream-*); omit -serve to launch an isolated ephemeral proxy, or remove the override flags.\n",
				), existingAddr)
				return 2
			}
			proxyAddr = existingAddr
			reusedToken = token
			reused = true
		} else if conflictCode := diagnoseOccupiedWrapServePort(normalizedServe, stderr); conflictCode != 0 {
			return conflictCode
		}
	} else if !hasSessionOverrides {
		reuseTarget := firstNonEmpty(normalizedEnvServe, defaultWrapReuseAddr)
		if existingAddr, token, alive := checkRunningBabelProxyWithToken(reuseTarget); alive {
			proxyAddr = existingAddr
			reusedToken = token
			reused = true
		}
	} else if (normPreset != "" || normDistill != "") && !*quiet {
		var policyParts []string
		if normPreset != "" {
			policyParts = append(policyParts, "preset="+normPreset)
		}
		if normDistill != "" {
			policyParts = append(policyParts, "tool_result_distill="+normDistill)
		}
		reuseTarget := firstNonEmpty(normalizedEnvServe, defaultWrapReuseAddr)
		if existingAddr, _, alive := checkRunningBabelProxyWithToken(reuseTarget); alive {
			fmt.Fprintf(stderr, cliText(
				"[babel wrap] 提示：已指定策略覆盖 (%s)，将启动独立临时代理（不复用运行中代理 %s）。\n",
				"[babel wrap] Notice: explicit policy override (%s) active; launching an isolated ephemeral proxy instead of reusing %s.\n",
			), strings.Join(policyParts, ", "), existingAddr)
		} else {
			fmt.Fprintf(stderr, cliText(
				"[babel wrap] 提示：已为临时代理应用会话策略覆盖 (%s)。\n",
				"[babel wrap] Notice: applying session policy override (%s) to isolated ephemeral proxy.\n",
			), strings.Join(policyParts, ", "))
		}
	}
	if proxyAddr == "" {
		if v, ok := derivedUpstreams["openai"]; ok && upstreamOpenAIOverride == nil {
			vCopy := v
			upstreamOpenAIOverride = &vCopy
		}
		if v, ok := derivedUpstreams["anthropic"]; ok && upstreamAnthropicOverride == nil {
			vCopy := v
			upstreamAnthropicOverride = &vCopy
		}
		if v, ok := derivedUpstreams["gemini"]; ok && upstreamGeminiOverride == nil {
			vCopy := v
			upstreamGeminiOverride = &vCopy
		}
		listenPref := normalizedServe
		if listenPref == "" {
			listenPref = "127.0.0.1:0"
		}
		restorePolicy := snapshotWrapGlobalProxyPolicy()
		var err error
		proxyAddr, shutdown, _, err = startEmbeddedProxyServer(serverStartOpts{
			PreferredAddr:        listenPref,
			AutoOpen:             false,
			Quiet:                true,
			Ephemeral:            true,
			DefaultProfile:       strings.TrimSpace(*profileName),
			UpstreamURL:          upstreamURLOverride,
			UpstreamOpenAI:       upstreamOpenAIOverride,
			UpstreamAnthropic:    upstreamAnthropicOverride,
			UpstreamGemini:       upstreamGeminiOverride,
			DisableThinking:      disableThinkingOverride,
			ReasoningEffort:      reasoningEffortOverride,
			DryRun:               dryRunOverride,
			CompileBudget:        compileBudgetOverride,
			AsyncWarmup:          asyncWarmupOverride,
			LocalFastPath:        localFastOverride,
			SkipCacheControl:     skipCacheControlOverride,
			CompressDeveloper:    compressDeveloperOverride,
			CompressToolResults:  compressToolResultsOverride,
			DefaultDomains:       proxyDomainsOverride,
			ToolResultKeepRecent: toolResultKeepOverride,
		})
		if err != nil {
			restorePolicy()
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("babel wrap 启动透明代理失败", "babel wrap failed to start proxy"), err)
			return 1
		}
		defer func() {
			shutdown()
			restorePolicy()
		}()
		if normPreset != "" || normDistill != "" {
			if err := applyWrapRuntimePolicy(normPreset, normDistill); err != nil {
				fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("应用临时代理策略失败", "failed to apply wrap proxy policy"), err)
				return 1
			}
		}
	}

	if dAddr, _, dErr := localProbeAddress(proxyAddr); dErr == nil {
		proxyAddr = dAddr
	}
	proxyURL := "http://" + proxyAddr
	beforeStats, hasBeforeStats := fetchWrapProxyStatsVerified(proxyAddr, reusedToken)
	if reused && !hasBeforeStats {
		fmt.Fprintf(stderr, cliText(
			"[Error] 复用目标代理 %s 实例身份校验或健康探针失败，已拒绝启动子进程。\n",
			"[Error] Instance identity or health check failed for target proxy %s; refusing to launch child process.\n",
		), proxyAddr)
		return 1
	}
	if !*quiet {
		modeLabel := cliText("临时内置代理", "ephemeral proxy")
		if reused {
			modeLabel = cliText("复用运行中代理", "reusing proxy")
		}
		statusSuffix := ""
		if hasBeforeStats {
			switch resolveWrapProxyMode(beforeStats) {
			case "dry_run":
				statusSuffix += cliText(" [DRY-RUN 观察模式]", " [DRY-RUN]")
			case "passthrough":
				statusSuffix += cliText(" [PASSTHROUGH 仅透传]", " [PASSTHROUGH]")
			default:
				statusSuffix += " [LIVE]"
			}
			switch beforeStats.PersistenceHealth.Mode {
			case persistenceModeEphemeralReadonly:
				statusSuffix += cliText(" [账本隔离:仅内存]", " [ledger:in-memory]")
			case persistenceModeSecondaryReadonly:
				if beforeStats.PersistenceHealth.OwnerPID > 0 {
					statusSuffix += fmt.Sprintf(cliText(" [账本只读:PID %d]", " [ledger:readonly PID %d]"), beforeStats.PersistenceHealth.OwnerPID)
				} else {
					statusSuffix += cliText(" [账本只读]", " [ledger:readonly]")
				}
			}
			if len(beforeStats.ProxySpeed.DefaultDomains) > 0 {
				statusSuffix += " [domains=" + strings.Join(beforeStats.ProxySpeed.DefaultDomains, ",") + "]"
			}
			if normPreset != "" {
				statusSuffix += " [preset=" + normPreset + "]"
			}
			if normDistill != "" {
				statusSuffix += " [distill=" + firstNonEmpty(beforeStats.ProxySpeed.ToolResultDistill, normDistill) + "]"
			}
		}
		fmt.Fprintf(stderr, "[babel wrap] %s %s%s -> %s\n", modeLabel, proxyURL, statusSuffix, strings.Join(cmdArgs, " "))
		if reused && hasBeforeStats && strings.TrimSpace(beforeStats.Profile.UpstreamURL) == "" {
			profName := firstNonEmpty(strings.TrimSpace(beforeStats.Profile.Name), "default")
			for _, spec := range []struct {
				proto string
				val   string
			}{
				{"openai", beforeStats.Profile.UpstreamOpenAI},
				{"anthropic", beforeStats.Profile.UpstreamAnthropic},
				{"gemini", beforeStats.Profile.UpstreamGemini},
			} {
				if target, ok := derivedUpstreams[spec.proto]; ok && strings.TrimSpace(spec.val) == "" {
					fmt.Fprintf(stderr, cliText(
						"[babel wrap] 提示：复用的代理 %s 未配置 %s 上游，相关客户端请求会被拒绝；可运行 babel -profile %s -upstream-%s %s -save-config 后重启该代理，或先停止它让 wrap 自动启动临时代理。\n",
						"[babel wrap] Hint: reused proxy %s has no %s upstream configured and will reject requests; run `babel -profile %s -upstream-%s %s -save-config` and restart it, or stop it to let wrap launch an ephemeral proxy.\n",
					), proxyAddr, spec.proto, profName, spec.proto, sanitizeURLCredentialsForDisplay(target))
				}
			}
		}
	}

	child := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	child.Stdin = stdin
	child.Stdout = stdout
	child.Stderr = stderr
	child.Env = buildWrapChildEnv(os.Environ(), proxyURL)
	runErr := runWrappedChild(child)
	if !*quiet && hasBeforeStats {
		if afterStats, hasAfterStats := fetchWrapProxyStatsVerified(proxyAddr, reusedToken); hasAfterStats {
			printWrapSessionStats(stderr, beforeStats, afterStats, reused)
		}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return wrapExitCode(exitErr)
		}
		fmt.Fprintf(stderr, cliText("[Error] 启动子进程 %s 失败: %v\n", "[Error] Failed to launch %s: %v\n"), cmdArgs[0], runErr)
		return 1
	}
	return 0
}

var defaultWrapReuseAddr = "127.0.0.1:8080"

func isRunningBabelProxyURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if !isOutboundLoopback(u.Hostname()) {
		return false
	}
	_, alive := checkRunningBabelProxy(u.Host)
	return alive
}

func matchesWrapBabelPort(port, addr string) bool {
	if port == "" || strings.TrimSpace(addr) == "" {
		return false
	}
	_, candidatePort, _, err := serverListenAddress(addr)
	return err == nil && candidatePort != "" && candidatePort != "0" && port == candidatePort
}

// isBabelWrapLoopbackEnvURL returns true when raw points either to a live Babel
// proxy or to a dead loopback port matching Babel's default/target -serve port
// with no live non-Babel upstream listening (e.g., stale shell exports after
// stopping a previous proxy). Live non-Babel relays on other ports (like
// Ollama :11434 or test httptest.Servers) return false and are preserved.
func isBabelWrapLoopbackEnvURL(raw, targetServeAddr string) bool {
	if isRunningBabelProxyURL(raw) {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || !isOutboundLoopback(u.Hostname()) {
		return false
	}
	port := u.Port()
	if port == "" {
		return false
	}
	if !matchesWrapBabelPort(port, defaultWrapReuseAddr) && !matchesWrapBabelPort(port, targetServeAddr) {
		return false
	}
	conn, dialErr := net.DialTimeout("tcp", u.Host, 150*time.Millisecond)
	if dialErr == nil {
		_ = conn.Close()
		return false
	}
	return true
}

// deriveWrapUpstreams 在未显式指定且方案未配置时，沿用子进程原本会访问的上游。
func deriveWrapUpstreams(p Profile, explicit map[string]bool, getenv func(string) string, isBabel func(string) bool) map[string]string {
	out := make(map[string]string)
	hasGlobal := strings.TrimSpace(p.UpstreamURL) != ""
	if hasGlobal || explicit["url"] {
		return out
	}
	pick := func(envKey, fallback string) string {
		if getenv != nil {
			if raw := strings.TrimSpace(getenv(envKey)); raw != "" && (isBabel == nil || !isBabel(raw)) {
				return raw
			}
		}
		return fallback
	}
	if !explicit["openai"] && strings.TrimSpace(p.UpstreamOpenAI) == "" {
		if v := pick("OPENAI_BASE_URL", ""); v != "" {
			out["openai"] = v
		}
	}
	if !explicit["anthropic"] && strings.TrimSpace(p.UpstreamAnthropic) == "" {
		out["anthropic"] = pick("ANTHROPIC_BASE_URL", "https://api.anthropic.com")
	}
	if !explicit["gemini"] && strings.TrimSpace(p.UpstreamGemini) == "" {
		out["gemini"] = pick("GOOGLE_GEMINI_BASE_URL", "https://generativelanguage.googleapis.com")
	}
	return out
}

func validateWrapPreset(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case StrategyPresetLocalOnly:
		return StrategyPresetLocalOnly, nil
	case StrategyPresetInstant:
		return StrategyPresetInstant, nil
	case StrategyPresetBalanced:
		return StrategyPresetBalanced, nil
	default:
		return "", fmt.Errorf(cliText(
			"无效的 --preset 值 %q（仅支持 local_only / instant / balanced）",
			"invalid --preset value %q (expected local_only, instant, or balanced)",
		), raw)
	}
}

func validateWrapToolResultDistill(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "epoch", "aggressive":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", fmt.Errorf(cliText(
			"无效的 --tool-result-distill 值 %q（仅支持 off / epoch / aggressive）",
			"invalid --tool-result-distill value %q (expected off, epoch, or aggressive)",
		), raw)
	}
}

func applyWrapRuntimePolicy(preset, toolResultDistill string) error {
	var patches []sourcedValidatedPatch
	var normPreset string
	if trimmed := strings.TrimSpace(preset); trimmed != "" {
		norm, vPreset, hasPatch, err := resolveStrategyPresetPatchWithPrecedence(trimmed)
		if err != nil {
			return err
		}
		normPreset = norm
		if hasPatch {
			patches = append(patches, sourcedValidatedPatch{patch: vPreset, source: "preset:" + norm})
		}
	}
	if trimmed := strings.TrimSpace(toolResultDistill); trimmed != "" {
		vDistill, err := validateProxyPolicyPatch(proxyPolicyPatch{ToolResultDistill: &trimmed})
		if err != nil {
			return err
		}
		patches = append(patches, sourcedValidatedPatch{patch: vDistill, source: "cli_flag"})
	}
	if len(patches) > 0 || normPreset != "" {
		publishProxyPolicyAtomically(normPreset, patches...)
	}
	return nil
}

// snapshotWrapGlobalProxyPolicy captures all process-global proxy policy state before
// launching an ephemeral `babel wrap` server and returns a restore closure meant to run
// after `shutdown()` completes, preventing ephemeral sessions from leaking policy state.
func snapshotWrapGlobalProxyPolicy() func() {
	proxyPolicyMu.RLock()
	oldDryRun := proxyDryRun
	oldProxyMode := proxyMode
	oldSkipCache := proxySkipCacheControl
	oldValPersist := proxyValidationCachePersist
	oldCompressDev := proxyCompressDeveloper
	oldCompressTools := proxyCompressToolResults
	oldLocalFast := proxyLocalFastPath
	oldDistill := proxyToolResultDistill
	oldBudget := proxyCompileBudget
	oldWarmup := proxyAsyncWarmup
	oldMinHits := proxyWarmupUserMinHits
	oldRevision := proxyPolicyRevision
	oldMinRunes := proxyMinRunes
	oldSkipNonProse := proxySkipNonProse
	oldValCacheTTL := proxyValidationCacheTTL
	oldNegCacheTTL := proxyNegativeCacheTTL
	oldAutoRepairLiterals := proxyAutoRepairLiterals
	oldCompressToolDescs := proxyCompressToolDescriptions
	oldSlimToolDescs := proxySlimToolDescriptions
	oldAdaptiveBudgetTokens := proxyAdaptiveBudgetTokens
	oldBypassPrefixCacheGuard := proxyBypassPrefixCacheGuard
	oldEnableCodeBlockDedup := proxyEnableCodeBlockDedup
	oldDefaultDomains := append([]string(nil), proxyDefaultDomains...)
	oldToolResultKeepRecent := proxyToolResultKeepRecent
	oldWarmupWorkers := proxyWarmupWorkers

	oldOverrideSources := make(map[string]string, len(proxyPolicyOverrideSources))
	for k, v := range proxyPolicyOverrideSources {
		oldOverrideSources[k] = v
	}
	oldCLIOverrides := make(map[string]bool, len(proxyCLIPolicyOverrides))
	for k, v := range proxyCLIPolicyOverrides {
		oldCLIOverrides[k] = v
	}
	proxyPolicyMu.RUnlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			proxyPolicyMu.Lock()
			proxyDryRun = oldDryRun
			proxyMode = oldProxyMode
			proxySkipCacheControl = oldSkipCache
			proxyValidationCachePersist = oldValPersist
			proxyCompressDeveloper = oldCompressDev
			proxyCompressToolResults = oldCompressTools
			proxyLocalFastPath = oldLocalFast
			proxyToolResultDistill = oldDistill
			proxyCompileBudget = oldBudget
			proxyAsyncWarmup = oldWarmup
			proxyWarmupUserMinHits = oldMinHits
			proxyPolicyOverrideSources = oldOverrideSources
			proxyCLIPolicyOverrides = oldCLIOverrides
			proxyPolicyRevision = oldRevision
			proxyMinRunes = oldMinRunes
			proxySkipNonProse = oldSkipNonProse
			proxyValidationCacheTTL = oldValCacheTTL
			proxyNegativeCacheTTL = oldNegCacheTTL
			proxyAutoRepairLiterals = oldAutoRepairLiterals
			proxyCompressToolDescriptions = oldCompressToolDescs
			proxySlimToolDescriptions = oldSlimToolDescs
			proxyAdaptiveBudgetTokens = oldAdaptiveBudgetTokens
			proxyBypassPrefixCacheGuard = oldBypassPrefixCacheGuard
			proxyEnableCodeBlockDedup = oldEnableCodeBlockDedup
			proxyDefaultDomains = oldDefaultDomains
			proxyToolResultKeepRecent = oldToolResultKeepRecent
			proxyWarmupWorkers = oldWarmupWorkers
			restoredSnap := snapshotProxyPolicyLocked()
			restoredOverrides := copyPublicOverrideSourcesLocked()
			proxyPolicyMu.Unlock()

			dryRunLab.SyncMode(restoredSnap.ProxyMode, time.Now())
			effProf, _ := resolveEffectiveServerProfile(loadConfig())
			dryRunLab.SyncPresetWithMeta(
				computeEffectivePreset(resolveActiveRuntimePreset(restoredSnap, effProf), restoredOverrides),
				restoredSnap.Revision,
				effectivePolicyDigest(restoredSnap),
			)
		})
	}
}

type wrapProxyStats struct {
	ProxyMode       string `json:"proxy_mode"`
	EffectivePreset string `json:"effective_preset"`
	Profile         struct {
		Name              string `json:"name"`
		Model             string `json:"model"`
		UpstreamURL       string `json:"upstream_url"`
		UpstreamOpenAI    string `json:"upstream_openai"`
		UpstreamAnthropic string `json:"upstream_anthropic"`
		UpstreamGemini    string `json:"upstream_gemini"`
	} `json:"profile"`
	ProxySpeed struct {
		DryRun            bool     `json:"dry_run"`
		ProxyMode         string   `json:"proxy_mode"`
		SkipCacheControl  bool     `json:"skip_cache_control"`
		DefaultDomains    []string `json:"default_domains"`
		ToolResultKeep    int      `json:"tool_result_keep_recent"`
		ToolResultDistill string   `json:"tool_result_distill"`
	} `json:"proxy_speed"`
	PersistenceHealth struct {
		Status    string `json:"status"`
		Mode      string `json:"mode"`
		Writable  *bool  `json:"writable,omitempty"`
		OwnerPID  int    `json:"owner_pid,omitempty"`
		OwnerAddr string `json:"owner_addr,omitempty"`
	} `json:"persistence_health"`
	Circuit struct {
		State    string `json:"state"`
		Failures int    `json:"failures"`
	} `json:"circuit"`
	Metrics struct {
		RequestsTotal            int64  `json:"requests_total"`
		AdoptedTotal             int64  `json:"adopted_total"`
		AdoptedOrigTokensTotal   int64  `json:"adopted_orig_tokens_total"`
		AdoptedSavedTokensTotal  int64  `json:"adopted_saved_tokens_total"`
		ToolResultCompactedTotal int64  `json:"tool_result_compacted_total"`
		CompileMsP95             uint64 `json:"compile_ms_p95"`
	} `json:"metrics"`
	ROI struct {
		PricingConfigured   bool    `json:"pricing_configured"`
		CompilerTotalTokens int64   `json:"compiler_total_tokens"`
		NetSavedTokens      int64   `json:"net_saved_tokens"`
		NetSavedUSD         float64 `json:"net_saved_usd"`
	} `json:"roi"`
}

func resolveWrapProxyMode(stats wrapProxyStats) string {
	raw := firstNonEmpty(strings.TrimSpace(stats.ProxyMode), strings.TrimSpace(stats.ProxySpeed.ProxyMode))
	if raw != "" {
		if norm, err := normalizeProxyMode(raw); err == nil {
			return string(norm)
		}
	}
	if stats.ProxySpeed.DryRun {
		return "dry_run"
	}
	return "active"
}

func formatCLIProxyModeBadge(mode string) string {
	switch mode {
	case "dry_run":
		return "DRY-RUN"
	case "passthrough":
		return "PASSTHROUGH"
	default:
		return "LIVE"
	}
}

func fetchWrapProxyStats(addr string) (wrapProxyStats, bool) {
	return fetchWrapProxyStatsVerified(addr, "")
}

func fetchWrapProxyStatsVerified(addr, expectedToken string) (wrapProxyStats, bool) {
	var stats wrapProxyStats
	addr = strings.TrimSpace(addr)
	if addr == "" || !isLocalProbeAddr(addr) {
		return stats, false
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return stats, false
	}
	challenge := ""
	if expectedToken != "" {
		challenge, err = randomHexBytes(16)
		if err != nil {
			return stats, false
		}
		req.Header.Set("X-Babel-Instance-Challenge", challenge)
	}
	client := newLocalProbeHTTPClient(addr, 500*time.Millisecond)
	resp, err := client.Do(req)
	if err != nil {
		return stats, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Babel-Service") != "babel-compiler" {
		return stats, false
	}
	if expectedToken != "" && !verifyInstanceHMAC(expectedToken, challenge, resp.Header.Get("X-Babel-Instance-Proof")) {
		return stats, false
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&stats); err != nil {
		return stats, false
	}
	return stats, true
}

func nonNegDelta(after, before int64) int64 {
	if after <= before {
		return 0
	}
	return after - before
}

func printWrapSessionStats(stderr io.Writer, before, after wrapProxyStats, reused bool) {
	reqs := nonNegDelta(after.Metrics.RequestsTotal, before.Metrics.RequestsTotal)
	if reqs == 0 {
		return
	}
	adopted := nonNegDelta(after.Metrics.AdoptedTotal, before.Metrics.AdoptedTotal)
	origTok := nonNegDelta(after.Metrics.AdoptedOrigTokensTotal, before.Metrics.AdoptedOrigTokensTotal)
	savedTok := nonNegDelta(after.Metrics.AdoptedSavedTokensTotal, before.Metrics.AdoptedSavedTokensTotal)
	toolCompacted := nonNegDelta(after.Metrics.ToolResultCompactedTotal, before.Metrics.ToolResultCompactedTotal)
	compilerTok := nonNegDelta(after.ROI.CompilerTotalTokens, before.ROI.CompilerTotalTokens)
	netSavedTok := after.ROI.NetSavedTokens - before.ROI.NetSavedTokens

	fmt.Fprintf(stderr, cliText(
		"[babel wrap] 会话统计: 请求 %d | 采用 %d | 工具瘦身 %d | 原文->节省 %d->%d tok | 编译消耗 %d tok | 净节省 %d tok",
		"[babel wrap] Session stats: reqs %d | adopted %d | tool_compacted %d | orig->saved %d->%d tok | compiler %d tok | net_saved %d tok",
	), reqs, adopted, toolCompacted, origTok, savedTok, compilerTok, netSavedTok)
	if after.ROI.PricingConfigured {
		netSavedUSD := after.ROI.NetSavedUSD - before.ROI.NetSavedUSD
		fmt.Fprintf(stderr, cliText(" (净 ROI $%.4f)", " (net ROI $%.4f)"), netSavedUSD)
	}
	if reused {
		fmt.Fprint(stderr, cliText(" [共享代理期间增量]", " [shared proxy delta]"))
	}
	fmt.Fprintln(stderr)
}
