package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	installStateSchemaVersion = 1
	defaultInstallServeAddr   = "127.0.0.1:8080"
	shellProxyBlockStart      = "# >>> babel-proxy >>>"
	shellProxyBlockEnd        = "# <<< babel-proxy <<<"
)

// installState is persisted at ~/.babel_runtime/install-state.json so every
// install/refresh/uninstall cycle is idempotent and cleanly reversible.
type installState struct {
	Version   int                           `json:"version"`
	ServeAddr string                        `json:"serve_addr,omitempty"`
	UpdatedAt string                        `json:"updated_at,omitempty"`
	Targets   map[string]targetInstallState `json:"targets"`
}

type targetInstallState struct {
	TargetID            string            `json:"target_id"`
	ProxyInstalled      bool              `json:"proxy_installed"`
	MCPInstalled        bool              `json:"mcp_installed"`
	StatuslineInstalled bool              `json:"statusline_installed,omitempty"`
	ServeAddr           string            `json:"serve_addr,omitempty"`
	BabelBin            string            `json:"babel_bin,omitempty"`
	ConfigFiles         []string          `json:"config_files,omitempty"`
	ManagedPaths        map[string]string `json:"managed_paths,omitempty"`
	PreviousValues      map[string]string `json:"previous_values,omitempty"`
	PreviousExisted     map[string]bool   `json:"previous_existed,omitempty"`
	InstalledAt         string            `json:"installed_at,omitempty"`
	UpdatedAt           string            `json:"updated_at,omitempty"`
}

type installContext struct {
	HomeDir    string
	ServeAddr  string // client-reachable host:port, e.g. "127.0.0.1:8080"
	BabelBin   string // resolved path to babel binary
	RuntimeDir string // filepath.Join(HomeDir, ".babel_runtime")
	Env        func(string) string
}

func (c installContext) getenv(key string) string {
	if c.Env != nil {
		return c.Env(key)
	}
	return os.Getenv(key)
}

func (c installContext) proxyBaseURL() string {
	addr := strings.TrimSpace(c.ServeAddr)
	if addr == "" {
		addr = defaultInstallServeAddr
	}
	return "http://" + addr
}

func (c installContext) openAIProxyBaseURL() string {
	return c.proxyBaseURL() + "/v1"
}

func (c installContext) babelCommand() string {
	if b := strings.TrimSpace(c.BabelBin); b != "" {
		return b
	}
	return "babel"
}

type detectResult struct {
	Installed   bool     `json:"installed"`
	Reason      string   `json:"reason,omitempty"`
	ConfigPaths []string `json:"config_paths,omitempty"`
}

type installOpts struct {
	Proxy      bool
	MCP        bool
	Statusline bool
	Refresh    bool
	PriorState *targetInstallState
}

type uninstallOpts struct {
	PriorState *targetInstallState
}

type backedUpUpstream struct {
	Protocol string `json:"protocol"` // "anthropic" | "openai" | "gemini"
	URL      string `json:"url"`
}

type targetActionResult struct {
	TargetID          string              `json:"target_id"`
	DisplayName       string              `json:"display_name"`
	Status            string              `json:"status"` // "installed" | "refreshed" | "uninstalled" | "skipped" | "unchanged"
	ProxyApplied      bool                `json:"proxy_applied,omitempty"`
	MCPApplied        bool                `json:"mcp_applied,omitempty"`
	StatuslineApplied bool                `json:"statusline_applied,omitempty"`
	ConfigFiles       []string            `json:"config_files,omitempty"`
	Notes             []string            `json:"notes,omitempty"`
	BackedUp          []backedUpUpstream  `json:"backed_up_upstreams,omitempty"`
	NewState          *targetInstallState `json:"-"`
}

// agentTarget defines the plugin contract for each supported coding agent / shell surface.
type agentTarget interface {
	ID() string
	DisplayName() string
	Detect(ctx installContext) detectResult
	SupportsProxy() bool
	SupportsMCP() bool
	Install(ctx installContext, opts installOpts) (targetActionResult, error)
	Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error)
	Refresh(ctx installContext, opts installOpts) (targetActionResult, error)
	PrintConfig(ctx installContext, opts installOpts) string
}

// optInTarget can be implemented by targets (like shell profiles) that must not be
// automatically modified by `--target=auto` unless explicitly requested by the user.
type optInTarget interface {
	OptInOnly() bool
}

func isOptInTarget(t agentTarget) bool {
	if opt, ok := t.(optInTarget); ok {
		return opt.OptInOnly()
	}
	return false
}

func allAgentTargets() []agentTarget {
	return []agentTarget{
		&claudeTarget{},
		&codexTarget{},
		&geminiTarget{},
		&opencodeTarget{},
		&shellTarget{},
		&cursorTarget{},
		&claudeDesktopTarget{},
	}
}

func findAgentTarget(id string) (agentTarget, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, t := range allAgentTargets() {
		if t.ID() == norm {
			return t, true
		}
	}
	return nil, false
}

// ==================== State File Helpers ====================

func installStatePathForHome(homeDir string) string {
	return filepath.Join(homeDir, ".babel_runtime", "install-state.json")
}

func loadInstallStateForHome(homeDir string) (installState, bool, error) {
	st := installState{
		Version: installStateSchemaVersion,
		Targets: make(map[string]targetInstallState),
	}
	if strings.TrimSpace(homeDir) == "" {
		return st, false, nil
	}
	path := installStatePathForHome(homeDir)
	data, err := readBoundedRegularFile(path, maxInstallConfigFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, false, nil
		}
		return st, false, err
	}
	data, _ = stripUTF8BOMBytes(data)
	if err := json.Unmarshal(data, &st); err != nil {
		return installState{Version: installStateSchemaVersion, Targets: make(map[string]targetInstallState)}, true, err
	}
	if st.Targets == nil {
		st.Targets = make(map[string]targetInstallState)
	}
	if st.Version == 0 {
		st.Version = installStateSchemaVersion
	}
	return st, true, nil
}

func saveInstallStateForHome(homeDir string, st installState) error {
	path := installStatePathForHome(homeDir)
	if len(st.Targets) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	st.Version = installStateSchemaVersion
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomicWithPerm(path, data, 0600)
}

// hasConfiguredInstallTargets reports whether any coding-agent or shell integration
// is currently recorded in ~/.babel_runtime/install-state.json (strictly read-only).
func hasConfiguredInstallTargets() bool {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return false
	}
	st, exists, err := loadInstallStateForHome(home)
	if err != nil || !exists {
		return false
	}
	return len(st.Targets) > 0
}

// ==================== Shared URL & State Backup Helpers ====================

// isLoopbackURL reports whether raw points to a local loopback/unspecified host
// (127.0.0.0/8, localhost, ::1, 0.0.0.0, ::), used to guard against self-looping
// Babel upstream configuration when re-running init/install.
func isLoopbackURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	if isOutboundLoopback(host) {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		return true
	}
	return false
}

// isLikelyBabelProxyURL reports whether raw looks like a local Babel proxy endpoint
// matching serveAddr's port (or default port 8080 only when serveAddr has no port)
// with path "" or "/v1".
func isLikelyBabelProxyURL(raw, serveAddr string) bool {
	trimmed := strings.TrimSpace(raw)
	if !isLoopbackURL(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" && cleanPath != "/v1" {
		return false
	}
	port := u.Port()
	if port == "" {
		return false
	}
	if _, servePort, err := net.SplitHostPort(strings.TrimSpace(serveAddr)); err == nil && servePort != "" {
		return port == servePort
	}
	return port == "8080"
}

func cloneTargetState(targetID string, prior *targetInstallState) targetInstallState {
	now := time.Now().UTC().Format(time.RFC3339)
	st := targetInstallState{
		TargetID:        targetID,
		ManagedPaths:    make(map[string]string),
		PreviousValues:  make(map[string]string),
		PreviousExisted: make(map[string]bool),
		InstalledAt:     now,
		UpdatedAt:       now,
	}
	if prior != nil {
		st.ProxyInstalled = prior.ProxyInstalled
		st.MCPInstalled = prior.MCPInstalled
		st.StatuslineInstalled = prior.StatuslineInstalled
		st.ServeAddr = prior.ServeAddr
		st.BabelBin = prior.BabelBin
		if len(prior.ConfigFiles) > 0 {
			st.ConfigFiles = append([]string(nil), prior.ConfigFiles...)
		}
		for k, v := range prior.ManagedPaths {
			st.ManagedPaths[k] = v
		}
		for k, v := range prior.PreviousValues {
			st.PreviousValues[k] = v
		}
		for k, v := range prior.PreviousExisted {
			st.PreviousExisted[k] = v
		}
		if prior.InstalledAt != "" {
			st.InstalledAt = prior.InstalledAt
		}
	}
	return st
}

func absPathOrClean(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return abs
	}
	return filepath.Clean(trimmed)
}

func userModifiedProxyNote(field, currentVal string) string {
	return cliText(
		fmt.Sprintf("检测到 %s 已被手动修改为 %s（不再指向 Babel），已保留您的设置未覆盖。", field, sanitizeURLCredentialsForDisplay(currentVal)),
		fmt.Sprintf("%s was manually modified to %s (no longer pointing to Babel); preserved your setting unchanged.", field, sanitizeURLCredentialsForDisplay(currentVal)),
	)
}

func backupJSONMCPEntry(st *targetInstallState, servers map[string]any, priorMCPInstalled bool) {
	if _, alreadyRecorded := st.PreviousExisted["mcp_babel"]; alreadyRecorded {
		return
	}
	if priorMCPInstalled {
		// Legacy state record where Babel already installed MCP before mcp_babel backup tracking existed:
		// never capture Babel's own entry as a user entry.
		st.PreviousExisted["mcp_babel"] = false
		return
	}
	existing, exists := servers["babel"]
	if !exists {
		st.PreviousExisted["mcp_babel"] = false
		return
	}
	if encoded, err := marshalJSONNoEscape(existing); err == nil {
		st.PreviousExisted["mcp_babel"] = true
		st.PreviousValues["mcp_babel"] = encoded
		return
	}
	st.PreviousExisted["mcp_babel"] = false
}

func restoreOrDeleteJSONMCPEntry(obj map[string]any, prior *targetInstallState) bool {
	if prior == nil || !prior.MCPInstalled {
		return false
	}
	rawServers, ok := obj["mcpServers"]
	if !ok {
		return false
	}
	servers, ok := rawServers.(map[string]any)
	if !ok {
		return false
	}
	if prior.PreviousExisted["mcp_babel"] {
		var prev any
		dec := json.NewDecoder(bytes.NewReader([]byte(prior.PreviousValues["mcp_babel"])))
		dec.UseNumber()
		if err := dec.Decode(&prev); err == nil {
			servers["babel"] = prev
			obj["mcpServers"] = servers
			return true
		}
	}
	if _, exists := servers["babel"]; !exists {
		return false
	}
	delete(servers, "babel")
	if len(servers) == 0 && !prior.PreviousExisted["mcp_servers_object"] {
		delete(obj, "mcpServers")
	}
	return true
}

// recordURLBackup preserves the original non-Babel URL for slot idempotently:
// once recorded in PreviousExisted, repeated installs or refreshes NEVER overwrite it.
func recordURLBackup(st *targetInstallState, slot, currentVal string, existed bool, serveAddr, protocol string) *backedUpUpstream {
	if _, alreadyRecorded := st.PreviousExisted[slot]; alreadyRecorded {
		return nil
	}
	trimmed := strings.TrimSpace(currentVal)
	if !existed || trimmed == "" || isLikelyBabelProxyURL(trimmed, serveAddr) {
		st.PreviousExisted[slot] = false
		return nil
	}
	st.PreviousExisted[slot] = true
	st.PreviousValues[slot] = trimmed
	if protocol != "" && !isLoopbackURL(trimmed) {
		return &backedUpUpstream{Protocol: protocol, URL: trimmed}
	}
	return nil
}

func recordExistenceOnce(st *targetInstallState, slot string, existed bool) {
	if _, alreadyRecorded := st.PreviousExisted[slot]; alreadyRecorded {
		return
	}
	st.PreviousExisted[slot] = existed
}

func pathExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

func ensureNestedMap(root map[string]any, key string) (map[string]any, bool, error) {
	if raw, ok := root[key]; ok {
		m, isMap := raw.(map[string]any)
		if !isMap {
			return nil, true, fmt.Errorf("expected JSON object for %q, got %T", key, raw)
		}
		return m, true, nil
	}
	m := make(map[string]any)
	root[key] = m
	return m, false, nil
}

type fileSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

func snapshotFileForRollback(path string) (fileSnapshot, error) {
	snap := fileSnapshot{path: path}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap, nil
		}
		return snap, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return snap, fmt.Errorf("refusing to overwrite symlink: %s", path)
	}
	if !info.Mode().IsRegular() {
		return snap, fmt.Errorf("refusing to overwrite non-regular file: %s", path)
	}
	data, err := readBoundedRegularFile(path, maxInstallConfigFileBytes)
	if err != nil {
		return snap, err
	}
	snap.existed = true
	snap.data = data
	snap.mode = info.Mode().Perm()
	return snap, nil
}

func (s fileSnapshot) restore() error {
	if !s.existed {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeFileAtomicWithPerm(s.path, s.data, s.mode)
}

func readStringKey(m map[string]any, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	raw, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := raw.(string)
	return s, ok
}

func mcpServerEntry(babelBin string) map[string]any {
	return map[string]any{
		"command": babelBin,
		"args":    []string{"mcp"},
	}
}

func refreshTargetDefault(t agentTarget, ctx installContext, opts installOpts) (targetActionResult, error) {
	if opts.PriorState == nil {
		return targetActionResult{
			TargetID:    t.ID(),
			DisplayName: t.DisplayName(),
			Status:      "skipped",
		}, nil
	}
	refreshOpts := installOpts{
		Proxy:      opts.PriorState.ProxyInstalled,
		MCP:        opts.PriorState.MCPInstalled,
		Statusline: opts.PriorState.StatuslineInstalled,
		Refresh:    true,
		PriorState: opts.PriorState,
	}
	if !refreshOpts.Proxy && !refreshOpts.MCP && !refreshOpts.Statusline {
		return targetActionResult{
			TargetID:    t.ID(),
			DisplayName: t.DisplayName(),
			Status:      "skipped",
		}, nil
	}
	res, err := t.Install(ctx, refreshOpts)
	if err == nil && res.Status == "installed" {
		res.Status = "refreshed"
	}
	return res, err
}

// ==================== 1. Claude Code Target ====================

type claudeTarget struct{}

func (t *claudeTarget) ID() string          { return "claude" }
func (t *claudeTarget) DisplayName() string { return "Claude Code" }
func (t *claudeTarget) SupportsProxy() bool { return true }
func (t *claudeTarget) SupportsMCP() bool   { return true }

func (t *claudeTarget) paths(ctx installContext, prior *targetInstallState) (configDir, settingsPath, mcpPath string) {
	customDir := strings.TrimSpace(ctx.getenv("CLAUDE_CONFIG_DIR"))
	if customDir != "" {
		configDir = absPathOrClean(customDir)
		mcpPath = filepath.Join(configDir, ".claude.json")
	} else {
		configDir = absPathOrClean(filepath.Join(ctx.HomeDir, ".claude"))
		mcpPath = absPathOrClean(filepath.Join(ctx.HomeDir, ".claude.json"))
	}
	settingsPath = filepath.Join(configDir, "settings.json")
	if prior != nil {
		if p := strings.TrimSpace(prior.ManagedPaths["settings"]); p != "" {
			settingsPath = absPathOrClean(p)
		}
		if p := strings.TrimSpace(prior.ManagedPaths["mcp"]); p != "" {
			mcpPath = absPathOrClean(p)
		}
	}
	return configDir, settingsPath, mcpPath
}

func (t *claudeTarget) Detect(ctx installContext) detectResult {
	configDir, settingsPath, mcpPath := t.paths(ctx, nil)
	var found []string
	if pathExists(settingsPath) {
		found = append(found, settingsPath)
	}
	if pathExists(mcpPath) {
		found = append(found, mcpPath)
	}
	if len(found) > 0 {
		return detectResult{Installed: true, Reason: "config file found", ConfigPaths: found}
	}
	if pathExists(configDir) {
		return detectResult{Installed: true, Reason: "config directory found", ConfigPaths: []string{settingsPath}}
	}
	return detectResult{Installed: false}
}

func formatClaudeStatuslineCommand(babelBin string) string {
	bin := strings.TrimSpace(babelBin)
	if bin == "" {
		bin = "babel"
	}
	if strings.ContainsAny(bin, " \t'\"$&;|<>()`") {
		if runtime.GOOS == "windows" {
			bin = `"` + strings.ReplaceAll(bin, `"`, `\"`) + `"`
		} else {
			bin = quotePOSIXShellSingle(bin)
		}
	}
	return bin + " statusline --format claude"
}

func claudeStatusLineEntry(babelBin string) map[string]any {
	return map[string]any{
		"type":    "command",
		"command": formatClaudeStatuslineCommand(babelBin),
	}
}

func isBabelStatusLineEntry(raw any, prior *targetInstallState) bool {
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	typ, _ := readStringKey(m, "type")
	cmd, _ := readStringKey(m, "command")
	if strings.TrimSpace(typ) != "command" || strings.TrimSpace(cmd) == "" {
		return false
	}
	if prior != nil && strings.TrimSpace(prior.BabelBin) != "" && cmd == formatClaudeStatuslineCommand(prior.BabelBin) {
		return true
	}
	lower := strings.ToLower(cmd)
	return strings.Contains(lower, "statusline") && strings.Contains(lower, "babel")
}

func backupJSONStatusLine(st *targetInstallState, settingsObj map[string]any, prior *targetInstallState) {
	if _, alreadyRecorded := st.PreviousExisted["status_line"]; alreadyRecorded {
		return
	}
	if prior != nil && prior.StatuslineInstalled {
		st.PreviousExisted["status_line"] = false
		return
	}
	existing, exists := settingsObj["statusLine"]
	if !exists || isBabelStatusLineEntry(existing, prior) {
		st.PreviousExisted["status_line"] = false
		return
	}
	if encoded, err := marshalJSONNoEscape(existing); err == nil {
		st.PreviousExisted["status_line"] = true
		st.PreviousValues["status_line"] = encoded
		return
	}
	st.PreviousExisted["status_line"] = false
}

func (t *claudeTarget) Install(ctx installContext, opts installOpts) (targetActionResult, error) {
	_, settingsPath, mcpPath := t.paths(ctx, opts.PriorState)
	st := cloneTargetState(t.ID(), opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "installed",
	}

	// Preflight-read and validate all files to be edited BEFORE writing anything so a parse
	// or schema error on .claude.json never leaves settings.json modified without saved state.
	var (
		settingsObj     map[string]any
		settingsExisted bool
		envMap          map[string]any
		envExisted      bool
		settingsSnap    fileSnapshot
		mcpObj          map[string]any
		mcpExisted      bool
		servers         map[string]any
		serversExisted  bool
	)
	needSettings := opts.Proxy || opts.Statusline
	if needSettings {
		var err error
		settingsObj, settingsExisted, err = readJSONObjectFile(settingsPath)
		if err != nil {
			return res, err
		}
		if opts.Proxy {
			envMap, envExisted, err = ensureNestedMap(settingsObj, "env")
			if err != nil {
				return res, fmt.Errorf("parse %s: %w", settingsPath, err)
			}
		}
		if opts.MCP {
			settingsSnap, err = snapshotFileForRollback(settingsPath)
			if err != nil {
				return res, err
			}
		}
	}
	if opts.MCP {
		var err error
		mcpObj, mcpExisted, err = readJSONObjectFile(mcpPath)
		if err != nil {
			return res, err
		}
		servers, serversExisted, err = ensureNestedMap(mcpObj, "mcpServers")
		if err != nil {
			return res, fmt.Errorf("parse %s: %w", mcpPath, err)
		}
	}

	wroteSettings := false
	if needSettings {
		recordExistenceOnce(&st, "settings_file", settingsExisted)
		if opts.Proxy {
			recordExistenceOnce(&st, "env_object", envExisted)
			curVal, curExisted := readStringKey(envMap, "ANTHROPIC_BASE_URL")
			if backed := recordURLBackup(&st, "anthropic_base_url", curVal, curExisted, ctx.ServeAddr, "anthropic"); backed != nil {
				res.BackedUp = append(res.BackedUp, *backed)
			}
			envMap["ANTHROPIC_BASE_URL"] = ctx.proxyBaseURL()
			settingsObj["env"] = envMap
			st.ProxyInstalled = true
			st.ServeAddr = ctx.ServeAddr
			res.ProxyApplied = true
		}
		if opts.Statusline {
			backupJSONStatusLine(&st, settingsObj, opts.PriorState)
			settingsObj["statusLine"] = claudeStatusLineEntry(ctx.babelCommand())
			st.StatuslineInstalled = true
			st.BabelBin = ctx.babelCommand()
			res.StatuslineApplied = true
		}
		if err := writeJSONObjectFileAtomic(settingsPath, settingsObj, 0600); err != nil {
			return res, err
		}
		wroteSettings = true
		st.ManagedPaths["settings"] = settingsPath
		res.ConfigFiles = append(res.ConfigFiles, settingsPath)
	}

	if opts.MCP {
		recordExistenceOnce(&st, "mcp_file", mcpExisted)
		recordExistenceOnce(&st, "mcp_servers_object", serversExisted)
		backupJSONMCPEntry(&st, servers, opts.PriorState != nil && opts.PriorState.MCPInstalled)
		servers["babel"] = mcpServerEntry(ctx.babelCommand())
		mcpObj["mcpServers"] = servers
		if err := writeJSONObjectFileAtomic(mcpPath, mcpObj, 0600); err != nil {
			if wroteSettings {
				if rbErr := settingsSnap.restore(); rbErr != nil {
					return res, fmt.Errorf("%w (rollback %s failed: %v)", err, settingsPath, rbErr)
				}
			}
			return res, err
		}
		st.MCPInstalled = true
		st.BabelBin = ctx.babelCommand()
		st.ManagedPaths["mcp"] = mcpPath
		res.MCPApplied = true
		res.ConfigFiles = append(res.ConfigFiles, mcpPath)
	}

	st.ConfigFiles = append([]string(nil), res.ConfigFiles...)
	res.NewState = &st
	return res, nil
}

func (t *claudeTarget) Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error) {
	prior := opts.PriorState
	_, settingsPath, mcpPath := t.paths(ctx, prior)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "unchanged",
	}
	changed := false

	// Restore or remove ANTHROPIC_BASE_URL and/or statusLine in settings.json.
	if pathExists(settingsPath) && (prior == nil || prior.ProxyInstalled || prior.StatuslineInstalled) {
		obj, _, err := readJSONObjectFile(settingsPath)
		if err != nil {
			return res, err
		}
		modified := false
		if prior == nil || prior.ProxyInstalled {
			if rawEnv, ok := obj["env"]; ok {
				if envMap, ok := rawEnv.(map[string]any); ok {
					curVal, hasKey := readStringKey(envMap, "ANTHROPIC_BASE_URL")
					envModified := false
					if prior != nil && prior.ProxyInstalled {
						if hasKey {
							if sameCanonicalBaseURL(curVal, ctx.proxyBaseURL()) {
								if prior.PreviousExisted["anthropic_base_url"] {
									envMap["ANTHROPIC_BASE_URL"] = prior.PreviousValues["anthropic_base_url"]
								} else {
									delete(envMap, "ANTHROPIC_BASE_URL")
								}
								envModified = true
							} else {
								res.Notes = append(res.Notes, userModifiedProxyNote("ANTHROPIC_BASE_URL", curVal))
							}
						}
					} else if hasKey && isLikelyBabelProxyURL(curVal, ctx.ServeAddr) {
						delete(envMap, "ANTHROPIC_BASE_URL")
						envModified = true
					}
					if envModified {
						if len(envMap) == 0 && (prior == nil || !prior.PreviousExisted["env_object"]) {
							delete(obj, "env")
						}
						modified = true
					}
				}
			}
		}

		if prior != nil && prior.StatuslineInstalled {
			if curSL, hasSL := obj["statusLine"]; hasSL {
				if isBabelStatusLineEntry(curSL, prior) {
					if prior.PreviousExisted["status_line"] {
						var prev any
						dec := json.NewDecoder(bytes.NewReader([]byte(prior.PreviousValues["status_line"])))
						dec.UseNumber()
						if err := dec.Decode(&prev); err == nil {
							obj["statusLine"] = prev
							modified = true
						}
					} else {
						delete(obj, "statusLine")
						modified = true
					}
				} else {
					res.Notes = append(res.Notes, cliText(
						"检测到 statusLine 已被手动修改（不再指向 Babel），已保留您的设置未覆盖。",
						"statusLine was manually modified (no longer pointing to Babel); preserved your setting unchanged.",
					))
				}
			}
		} else if prior == nil {
			if curSL, hasSL := obj["statusLine"]; hasSL && isBabelStatusLineEntry(curSL, nil) {
				delete(obj, "statusLine")
				modified = true
			}
		}

		if modified {
			if len(obj) == 0 && prior != nil && !prior.PreviousExisted["settings_file"] {
				if err := os.Remove(settingsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return res, err
				}
			} else if err := writeJSONObjectFileAtomic(settingsPath, obj, 0600); err != nil {
				return res, err
			}
			changed = true
			res.ConfigFiles = append(res.ConfigFiles, settingsPath)
		}
	}

	// Restore or remove mcpServers.babel from .claude.json only if Babel installed MCP.
	if pathExists(mcpPath) && prior != nil && prior.MCPInstalled {
		obj, _, err := readJSONObjectFile(mcpPath)
		if err != nil {
			return res, err
		}
		if restoreOrDeleteJSONMCPEntry(obj, prior) {
			if len(obj) == 0 && !prior.PreviousExisted["mcp_file"] {
				if err := os.Remove(mcpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return res, err
				}
			} else if err := writeJSONObjectFileAtomic(mcpPath, obj, 0600); err != nil {
				return res, err
			}
			changed = true
			res.ConfigFiles = append(res.ConfigFiles, mcpPath)
		}
	}

	if changed {
		res.Status = "uninstalled"
	}
	return res, nil
}

func (t *claudeTarget) Refresh(ctx installContext, opts installOpts) (targetActionResult, error) {
	return refreshTargetDefault(t, ctx, opts)
}

func (t *claudeTarget) PrintConfig(ctx installContext, opts installOpts) string {
	_, settingsPath, mcpPath := t.paths(ctx, nil)
	var b strings.Builder
	showProxy := opts.Proxy || !opts.MCP
	if showProxy || opts.Statusline {
		fmt.Fprintf(&b, "# %s\n", settingsPath)
		settingsSnippet := make(map[string]any)
		if showProxy {
			settingsSnippet["env"] = map[string]any{
				"ANTHROPIC_BASE_URL": ctx.proxyBaseURL(),
			}
		}
		if opts.Statusline {
			settingsSnippet["statusLine"] = claudeStatusLineEntry(ctx.babelCommand())
		}
		snippet, _ := formatJSONValueWithIndent(settingsSnippet, "")
		b.WriteString(snippet)
		b.WriteByte('\n')
	}
	if opts.MCP {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "# %s\n", mcpPath)
		snippet, _ := formatJSONValueWithIndent(map[string]any{
			"mcpServers": map[string]any{
				"babel": mcpServerEntry(ctx.babelCommand()),
			},
		}, "")
		b.WriteString(snippet)
		b.WriteByte('\n')
	}
	return b.String()
}

// ==================== 2. Codex CLI Target ====================

type codexTarget struct{}

func (t *codexTarget) ID() string          { return "codex" }
func (t *codexTarget) DisplayName() string { return "Codex CLI" }
func (t *codexTarget) SupportsProxy() bool { return true }
func (t *codexTarget) SupportsMCP() bool   { return true }

func (t *codexTarget) paths(ctx installContext, prior *targetInstallState) (codexDir, configPath string) {
	if custom := strings.TrimSpace(ctx.getenv("CODEX_HOME")); custom != "" {
		codexDir = absPathOrClean(custom)
	} else {
		codexDir = absPathOrClean(filepath.Join(ctx.HomeDir, ".codex"))
	}
	configPath = filepath.Join(codexDir, "config.toml")
	if prior != nil {
		if p := strings.TrimSpace(prior.ManagedPaths["config"]); p != "" {
			configPath = absPathOrClean(p)
			codexDir = filepath.Dir(configPath)
		}
	}
	return codexDir, configPath
}

func (t *codexTarget) Detect(ctx installContext) detectResult {
	codexDir, configPath := t.paths(ctx, nil)
	if pathExists(configPath) {
		return detectResult{Installed: true, Reason: "config.toml found", ConfigPaths: []string{configPath}}
	}
	if pathExists(codexDir) {
		return detectResult{Installed: true, Reason: "codex directory found", ConfigPaths: []string{configPath}}
	}
	return detectResult{Installed: false}
}

func (t *codexTarget) resolveProxySlot(src string, prior *targetInstallState) (section, key string) {
	if prior != nil && strings.TrimSpace(prior.PreviousValues["codex_proxy_key"]) != "" {
		return prior.PreviousValues["codex_proxy_section"], prior.PreviousValues["codex_proxy_key"]
	}
	if _, ok := tomlGetString(src, "", "openai_base_url"); ok {
		return "", "openai_base_url"
	}
	if prov, ok := tomlGetString(src, "", "model_provider"); ok && strings.TrimSpace(prov) != "" {
		sec := "model_providers." + strings.TrimSpace(prov)
		if tomlHasSection(src, sec) {
			return sec, "base_url"
		}
	}
	return "", "openai_base_url"
}

func (t *codexTarget) Install(ctx installContext, opts installOpts) (targetActionResult, error) {
	_, configPath := t.paths(ctx, opts.PriorState)
	st := cloneTargetState(t.ID(), opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "installed",
	}

	rawBytes, readErr := readBoundedRegularFile(configPath, maxInstallConfigFileBytes)
	fileExisted := true
	if readErr != nil {
		if !errors.Is(readErr, os.ErrNotExist) {
			return res, readErr
		}
		fileExisted = false
		rawBytes = nil
	}
	recordExistenceOnce(&st, "config_file", fileExisted)
	content := string(rawBytes)
	if err := validateTOMLMultilineClosed(content); err != nil {
		return res, fmt.Errorf("parse %s: %w", configPath, err)
	}

	if opts.Proxy {
		section, key := t.resolveProxySlot(content, opts.PriorState)
		if _, recorded := st.PreviousValues["codex_proxy_key"]; !recorded {
			st.PreviousValues["codex_proxy_section"] = section
			st.PreviousValues["codex_proxy_key"] = key
		}
		curVal, curExisted := tomlGetString(content, section, key)
		if backed := recordURLBackup(&st, "openai_base_url", curVal, curExisted, ctx.ServeAddr, "openai"); backed != nil {
			res.BackedUp = append(res.BackedUp, *backed)
		}
		content, _, _ = tomlSetString(content, section, key, ctx.openAIProxyBaseURL())
		st.ProxyInstalled = true
		st.ServeAddr = ctx.ServeAddr
		res.ProxyApplied = true
	}

	if opts.MCP {
		if _, alreadyRecorded := st.PreviousExisted["mcp_babel"]; !alreadyRecorded {
			if opts.PriorState != nil && opts.PriorState.MCPInstalled {
				st.PreviousExisted["mcp_babel"] = false
			} else if body, exists := tomlGetTableBody(content, "mcp_servers.babel"); exists {
				st.PreviousExisted["mcp_babel"] = true
				st.PreviousValues["mcp_babel"] = strings.Join(body, "\n")
			} else {
				st.PreviousExisted["mcp_babel"] = false
			}
		}
		content = tomlUpsertTable(content, "mcp_servers.babel", []string{
			fmt.Sprintf("command = %s", tomlQuoteString(ctx.babelCommand())),
			`args = ["mcp"]`,
		})
		st.MCPInstalled = true
		st.BabelBin = ctx.babelCommand()
		res.MCPApplied = true
	}

	if opts.Proxy || opts.MCP {
		if err := writeFileAtomicWithPerm(configPath, []byte(content), 0600); err != nil {
			return res, err
		}
		st.ManagedPaths["config"] = configPath
		res.ConfigFiles = []string{configPath}
		st.ConfigFiles = []string{configPath}
	}
	res.NewState = &st
	return res, nil
}

func (t *codexTarget) Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error) {
	prior := opts.PriorState
	_, configPath := t.paths(ctx, prior)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "unchanged",
	}
	if !pathExists(configPath) {
		return res, nil
	}
	rawBytes, err := readBoundedRegularFile(configPath, maxInstallConfigFileBytes)
	if err != nil {
		return res, err
	}
	content := string(rawBytes)
	if err := validateTOMLMultilineClosed(content); err != nil {
		return res, fmt.Errorf("parse %s: %w", configPath, err)
	}
	orig := content

	section, key := t.resolveProxySlot(content, prior)
	if prior != nil && prior.ProxyInstalled {
		if curVal, hasKey := tomlGetString(content, section, key); hasKey {
			if sameCanonicalBaseURL(curVal, ctx.openAIProxyBaseURL()) {
				if prior.PreviousExisted["openai_base_url"] {
					content, _, _ = tomlSetString(content, section, key, prior.PreviousValues["openai_base_url"])
				} else {
					content, _ = tomlDeleteKey(content, section, key)
				}
			} else {
				res.Notes = append(res.Notes, userModifiedProxyNote(key, curVal))
			}
		}
	} else if prior == nil {
		if curVal, ok := tomlGetString(content, section, key); ok && isLikelyBabelProxyURL(curVal, ctx.ServeAddr) {
			content, _ = tomlDeleteKey(content, section, key)
		}
	}

	if prior != nil && prior.MCPInstalled {
		if prior.PreviousExisted["mcp_babel"] {
			prevBody := splitLinesPreserveEmpty(prior.PreviousValues["mcp_babel"])
			content = tomlUpsertTable(content, "mcp_servers.babel", prevBody)
		} else {
			content, _ = tomlDeleteTable(content, "mcp_servers.babel")
		}
	}

	if content != orig {
		if strings.TrimSpace(content) == "" && prior != nil && !prior.PreviousExisted["config_file"] {
			if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return res, err
			}
		} else if err := writeFileAtomicWithPerm(configPath, []byte(content), 0600); err != nil {
			return res, err
		}
		res.Status = "uninstalled"
		res.ConfigFiles = []string{configPath}
	}
	return res, nil
}

func (t *codexTarget) Refresh(ctx installContext, opts installOpts) (targetActionResult, error) {
	return refreshTargetDefault(t, ctx, opts)
}

func (t *codexTarget) PrintConfig(ctx installContext, opts installOpts) string {
	_, configPath := t.paths(ctx, nil)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", configPath)
	showProxy := opts.Proxy || !opts.MCP
	if showProxy {
		fmt.Fprintf(&b, "openai_base_url = %s\n", tomlQuoteString(ctx.openAIProxyBaseURL()))
	}
	if opts.MCP {
		if showProxy {
			b.WriteByte('\n')
		}
		b.WriteString("[mcp_servers.babel]\n")
		fmt.Fprintf(&b, "command = %s\n", tomlQuoteString(ctx.babelCommand()))
		b.WriteString("args = [\"mcp\"]\n")
	}
	return b.String()
}

// ==================== 3. Gemini CLI Target ====================

type geminiTarget struct{}

func (t *geminiTarget) ID() string          { return "gemini" }
func (t *geminiTarget) DisplayName() string { return "Gemini CLI" }
func (t *geminiTarget) SupportsProxy() bool { return true }
func (t *geminiTarget) SupportsMCP() bool   { return true }

func (t *geminiTarget) paths(ctx installContext, prior *targetInstallState) (geminiDir, settingsPath, envPath string) {
	if customHome := strings.TrimSpace(ctx.getenv("GEMINI_CLI_HOME")); customHome != "" {
		geminiDir = absPathOrClean(filepath.Join(customHome, ".gemini"))
	} else {
		geminiDir = absPathOrClean(filepath.Join(ctx.HomeDir, ".gemini"))
	}
	settingsPath = filepath.Join(geminiDir, "settings.json")
	envPath = filepath.Join(geminiDir, ".env")
	if prior != nil {
		if p := strings.TrimSpace(prior.ManagedPaths["settings"]); p != "" {
			settingsPath = absPathOrClean(p)
		}
		if p := strings.TrimSpace(prior.ManagedPaths["env"]); p != "" {
			envPath = absPathOrClean(p)
		}
	}
	return geminiDir, settingsPath, envPath
}

func (t *geminiTarget) Detect(ctx installContext) detectResult {
	geminiDir, settingsPath, envPath := t.paths(ctx, nil)
	var found []string
	if pathExists(settingsPath) {
		found = append(found, settingsPath)
	}
	if pathExists(envPath) {
		found = append(found, envPath)
	}
	if len(found) > 0 {
		return detectResult{Installed: true, Reason: "config file found", ConfigPaths: found}
	}
	if pathExists(geminiDir) {
		return detectResult{Installed: true, Reason: "gemini directory found", ConfigPaths: []string{settingsPath}}
	}
	return detectResult{Installed: false}
}

func (t *geminiTarget) Install(ctx installContext, opts installOpts) (targetActionResult, error) {
	_, settingsPath, envPath := t.paths(ctx, opts.PriorState)
	st := cloneTargetState(t.ID(), opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "installed",
	}

	// Preflight-read and validate both .env and settings.json before writing anything.
	var (
		envSnap         fileSnapshot
		settingsObj     map[string]any
		settingsExisted bool
		servers         map[string]any
		serversExisted  bool
	)
	if opts.Proxy {
		var err error
		envSnap, err = snapshotFileForRollback(envPath)
		if err != nil {
			return res, err
		}
	}
	if opts.MCP {
		var err error
		settingsObj, settingsExisted, err = readJSONObjectFile(settingsPath)
		if err != nil {
			return res, err
		}
		servers, serversExisted, err = ensureNestedMap(settingsObj, "mcpServers")
		if err != nil {
			return res, fmt.Errorf("parse %s: %w", settingsPath, err)
		}
	}

	wroteEnv := false
	if opts.Proxy {
		recordExistenceOnce(&st, "env_file", envSnap.existed)
		envSrc := string(envSnap.data)
		curVal, curExisted := dotenvGet(envSrc, "GOOGLE_GEMINI_BASE_URL")
		if backed := recordURLBackup(&st, "gemini_base_url", curVal, curExisted, ctx.ServeAddr, "gemini"); backed != nil {
			res.BackedUp = append(res.BackedUp, *backed)
		}
		updatedEnv, _, _ := dotenvSet(envSrc, "GOOGLE_GEMINI_BASE_URL", ctx.proxyBaseURL())
		if err := writeFileAtomicWithPerm(envPath, []byte(updatedEnv), 0600); err != nil {
			return res, err
		}
		wroteEnv = true
		st.ProxyInstalled = true
		st.ServeAddr = ctx.ServeAddr
		st.ManagedPaths["env"] = envPath
		res.ProxyApplied = true
		res.ConfigFiles = append(res.ConfigFiles, envPath)
		res.Notes = append(res.Notes, cliText(
			fmt.Sprintf("已写入 %s (GOOGLE_GEMINI_BASE_URL)；也可使用 babel install --target shell 或 babel wrap -- gemini", envPath),
			fmt.Sprintf("Wired GOOGLE_GEMINI_BASE_URL in %s; you can also use `babel install --target shell` or `babel wrap -- gemini`", envPath),
		))
	}

	if opts.MCP {
		recordExistenceOnce(&st, "settings_file", settingsExisted)
		recordExistenceOnce(&st, "mcp_servers_object", serversExisted)
		backupJSONMCPEntry(&st, servers, opts.PriorState != nil && opts.PriorState.MCPInstalled)
		servers["babel"] = mcpServerEntry(ctx.babelCommand())
		settingsObj["mcpServers"] = servers
		if err := writeJSONObjectFileAtomic(settingsPath, settingsObj, 0600); err != nil {
			if wroteEnv {
				if rbErr := envSnap.restore(); rbErr != nil {
					return res, fmt.Errorf("%w (rollback %s failed: %v)", err, envPath, rbErr)
				}
			}
			return res, err
		}
		st.MCPInstalled = true
		st.BabelBin = ctx.babelCommand()
		st.ManagedPaths["settings"] = settingsPath
		res.MCPApplied = true
		res.ConfigFiles = append(res.ConfigFiles, settingsPath)
	}

	st.ConfigFiles = append([]string(nil), res.ConfigFiles...)
	res.NewState = &st
	return res, nil
}

func (t *geminiTarget) Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error) {
	prior := opts.PriorState
	_, settingsPath, envPath := t.paths(ctx, prior)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "unchanged",
	}
	changed := false

	// Restore or remove GOOGLE_GEMINI_BASE_URL in ~/.gemini/.env.
	if pathExists(envPath) && (prior == nil || prior.ProxyInstalled) {
		rawBytes, err := readBoundedRegularFile(envPath, maxInstallConfigFileBytes)
		if err != nil {
			return res, err
		}
		envSrc := string(rawBytes)
		updated := envSrc
		modified := false
		if prior != nil && prior.ProxyInstalled {
			if curVal, hasKey := dotenvGet(envSrc, "GOOGLE_GEMINI_BASE_URL"); hasKey {
				if sameCanonicalBaseURL(curVal, ctx.proxyBaseURL()) {
					if prior.PreviousExisted["gemini_base_url"] {
						updated, _, _ = dotenvSet(envSrc, "GOOGLE_GEMINI_BASE_URL", prior.PreviousValues["gemini_base_url"])
						modified = true
					} else {
						updated, modified = dotenvDelete(envSrc, "GOOGLE_GEMINI_BASE_URL")
					}
				} else {
					res.Notes = append(res.Notes, userModifiedProxyNote("GOOGLE_GEMINI_BASE_URL", curVal))
				}
			}
		} else if curVal, ok := dotenvGet(envSrc, "GOOGLE_GEMINI_BASE_URL"); ok && isLikelyBabelProxyURL(curVal, ctx.ServeAddr) {
			updated, modified = dotenvDelete(envSrc, "GOOGLE_GEMINI_BASE_URL")
		}
		if modified {
			if strings.TrimSpace(updated) == "" && prior != nil && !prior.PreviousExisted["env_file"] {
				if err := os.Remove(envPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return res, err
				}
			} else if err := writeFileAtomicWithPerm(envPath, []byte(updated), 0600); err != nil {
				return res, err
			}
			changed = true
			res.ConfigFiles = append(res.ConfigFiles, envPath)
		}
	}

	// Restore or remove mcpServers.babel from ~/.gemini/settings.json only if Babel installed MCP.
	if pathExists(settingsPath) && prior != nil && prior.MCPInstalled {
		obj, _, err := readJSONObjectFile(settingsPath)
		if err != nil {
			return res, err
		}
		if restoreOrDeleteJSONMCPEntry(obj, prior) {
			if len(obj) == 0 && !prior.PreviousExisted["settings_file"] {
				if err := os.Remove(settingsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return res, err
				}
			} else if err := writeJSONObjectFileAtomic(settingsPath, obj, 0600); err != nil {
				return res, err
			}
			changed = true
			res.ConfigFiles = append(res.ConfigFiles, settingsPath)
		}
	}

	if changed {
		res.Status = "uninstalled"
	}
	return res, nil
}

func (t *geminiTarget) Refresh(ctx installContext, opts installOpts) (targetActionResult, error) {
	return refreshTargetDefault(t, ctx, opts)
}

func (t *geminiTarget) PrintConfig(ctx installContext, opts installOpts) string {
	_, settingsPath, envPath := t.paths(ctx, nil)
	var b strings.Builder
	showProxy := opts.Proxy || !opts.MCP
	if showProxy {
		fmt.Fprintf(&b, "# %s (or shell env)\n", envPath)
		fmt.Fprintf(&b, "GOOGLE_GEMINI_BASE_URL=%s\n", ctx.proxyBaseURL())
	}
	if opts.MCP {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "# %s\n", settingsPath)
		snippet, _ := formatJSONValueWithIndent(map[string]any{
			"mcpServers": map[string]any{
				"babel": mcpServerEntry(ctx.babelCommand()),
			},
		}, "")
		b.WriteString(snippet)
		b.WriteByte('\n')
	}
	return b.String()
}

// ==================== 4. OpenCode Target (JSONC-Preserving) ====================

type opencodeTarget struct{}

func (t *opencodeTarget) ID() string          { return "opencode" }
func (t *opencodeTarget) DisplayName() string { return "OpenCode" }
func (t *opencodeTarget) SupportsProxy() bool { return true }
func (t *opencodeTarget) SupportsMCP() bool   { return true }

func (t *opencodeTarget) paths(ctx installContext, prior *targetInstallState) (ocDir, configPath string) {
	xdg := strings.TrimSpace(ctx.getenv("XDG_CONFIG_HOME"))
	if xdg == "" {
		xdg = filepath.Join(ctx.HomeDir, ".config")
	}
	ocDir = absPathOrClean(filepath.Join(xdg, "opencode"))
	if prior != nil {
		if p := strings.TrimSpace(prior.ManagedPaths["config"]); p != "" {
			absP := absPathOrClean(p)
			return filepath.Dir(absP), absP
		}
		if len(prior.ConfigFiles) > 0 && pathExists(prior.ConfigFiles[0]) {
			absP := absPathOrClean(prior.ConfigFiles[0])
			return filepath.Dir(absP), absP
		}
	}
	jsoncPath := filepath.Join(ocDir, "opencode.jsonc")
	jsonPath := filepath.Join(ocDir, "opencode.json")
	if pathExists(jsoncPath) {
		return ocDir, jsoncPath
	}
	if pathExists(jsonPath) {
		return ocDir, jsonPath
	}
	return ocDir, jsonPath
}

func (t *opencodeTarget) Detect(ctx installContext) detectResult {
	ocDir, configPath := t.paths(ctx, nil)
	if pathExists(configPath) {
		return detectResult{Installed: true, Reason: "opencode config found", ConfigPaths: []string{configPath}}
	}
	if pathExists(ocDir) {
		return detectResult{Installed: true, Reason: "opencode directory found", ConfigPaths: []string{configPath}}
	}
	return detectResult{Installed: false}
}

func (t *opencodeTarget) Install(ctx installContext, opts installOpts) (targetActionResult, error) {
	_, configPath := t.paths(ctx, opts.PriorState)
	st := cloneTargetState(t.ID(), opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "installed",
	}

	rawBytes, readErr := readBoundedRegularFile(configPath, maxInstallConfigFileBytes)
	fileExisted := true
	if readErr != nil {
		if !errors.Is(readErr, os.ErrNotExist) {
			return res, readErr
		}
		fileExisted = false
		rawBytes = nil
	}
	recordExistenceOnce(&st, "config_file", fileExisted)
	src := string(rawBytes)

	// Record structural existence once before any edits so uninstall prunes only objects Babel created.
	for _, probe := range []struct {
		slot string
		path []string
	}{
		{"path_provider", []string{"provider"}},
		{"path_provider_openai", []string{"provider", "openai"}},
		{"path_provider_openai_options", []string{"provider", "openai", "options"}},
		{"path_provider_anthropic", []string{"provider", "anthropic"}},
		{"path_provider_anthropic_options", []string{"provider", "anthropic", "options"}},
		{"path_mcp", []string{"mcp"}},
	} {
		exists, err := jsoncHasPath(src, probe.path)
		if err != nil {
			return res, fmt.Errorf("parse %s: %w", configPath, err)
		}
		recordExistenceOnce(&st, probe.slot, exists)
	}

	if opts.Proxy {
		curOpenAI, hadOpenAI, err := jsoncGetString(src, []string{"provider", "openai", "options", "baseURL"})
		if err != nil {
			return res, fmt.Errorf("parse %s: %w", configPath, err)
		}
		if backed := recordURLBackup(&st, "openai_base_url", curOpenAI, hadOpenAI, ctx.ServeAddr, "openai"); backed != nil {
			res.BackedUp = append(res.BackedUp, *backed)
		}
		curAnthropic, hadAnthropic, err := jsoncGetString(src, []string{"provider", "anthropic", "options", "baseURL"})
		if err != nil {
			return res, fmt.Errorf("parse %s: %w", configPath, err)
		}
		if backed := recordURLBackup(&st, "anthropic_base_url", curAnthropic, hadAnthropic, ctx.ServeAddr, "anthropic"); backed != nil {
			res.BackedUp = append(res.BackedUp, *backed)
		}

		src, err = jsoncSetValue(src, []string{"provider", "openai", "options", "baseURL"}, ctx.openAIProxyBaseURL())
		if err != nil {
			return res, err
		}
		src, err = jsoncSetValue(src, []string{"provider", "anthropic", "options", "baseURL"}, ctx.proxyBaseURL())
		if err != nil {
			return res, err
		}
		st.ProxyInstalled = true
		st.ServeAddr = ctx.ServeAddr
		res.ProxyApplied = true
	}

	if opts.MCP {
		if _, alreadyRecorded := st.PreviousExisted["mcp_babel"]; !alreadyRecorded {
			if opts.PriorState != nil && opts.PriorState.MCPInstalled {
				st.PreviousExisted["mcp_babel"] = false
			} else {
				rawMCP, hadMCP, err := jsoncGetRawValue(src, []string{"mcp", "babel"})
				if err != nil {
					return res, fmt.Errorf("parse %s: %w", configPath, err)
				}
				if hadMCP {
					st.PreviousExisted["mcp_babel"] = true
					st.PreviousValues["mcp_babel"] = rawMCP
				} else {
					st.PreviousExisted["mcp_babel"] = false
				}
			}
		}
		var err error
		src, err = jsoncSetValue(src, []string{"mcp", "babel"}, map[string]any{
			"type":    "local",
			"command": []string{ctx.babelCommand(), "mcp"},
			"enabled": true,
		})
		if err != nil {
			return res, err
		}
		st.MCPInstalled = true
		st.BabelBin = ctx.babelCommand()
		res.MCPApplied = true
	}

	if opts.Proxy || opts.MCP {
		// Self-verify valid JSONC before writing to disk.
		stripped, err := stripJSONC(src)
		if err != nil || !json.Valid(stripped) {
			return res, fmt.Errorf("internal validation failed for %s: invalid JSONC output", configPath)
		}
		if err := writeFileAtomicWithPerm(configPath, []byte(src), 0600); err != nil {
			return res, err
		}
		st.ManagedPaths["config"] = configPath
		res.ConfigFiles = []string{configPath}
		st.ConfigFiles = []string{configPath}
	}
	res.NewState = &st
	return res, nil
}

func opencodePruneDepth(prior *targetInstallState, optionsSlot, providerSlot, rootSlot string) int {
	if prior == nil {
		return 0
	}
	depth := 0
	if !prior.PreviousExisted[optionsSlot] {
		depth = 1
		if !prior.PreviousExisted[providerSlot] {
			depth = 2
			if !prior.PreviousExisted[rootSlot] {
				depth = 3
			}
		}
	}
	return depth
}

func (t *opencodeTarget) Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error) {
	_, configPath := t.paths(ctx, opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "unchanged",
	}
	if !pathExists(configPath) {
		return res, nil
	}
	rawBytes, err := readBoundedRegularFile(configPath, maxInstallConfigFileBytes)
	if err != nil {
		return res, err
	}
	src := string(rawBytes)
	orig := src
	prior := opts.PriorState

	// 1. OpenAI baseURL
	openaiPath := []string{"provider", "openai", "options", "baseURL"}
	if prior != nil && prior.ProxyInstalled {
		curVal, hasKey, gErr := jsoncGetString(src, openaiPath)
		if gErr != nil {
			return res, fmt.Errorf("parse %s: %w", configPath, gErr)
		}
		if hasKey {
			if sameCanonicalBaseURL(curVal, ctx.openAIProxyBaseURL()) {
				if prior.PreviousExisted["openai_base_url"] {
					src, err = jsoncSetValue(src, openaiPath, prior.PreviousValues["openai_base_url"])
					if err != nil {
						return res, err
					}
				} else {
					depth := opencodePruneDepth(prior, "path_provider_openai_options", "path_provider_openai", "path_provider")
					src, _, err = jsoncDeleteKey(src, openaiPath, depth)
					if err != nil {
						return res, err
					}
				}
			} else {
				res.Notes = append(res.Notes, userModifiedProxyNote("provider.openai.options.baseURL", curVal))
			}
		}
	} else if prior == nil {
		if curVal, ok, gErr := jsoncGetString(src, openaiPath); gErr == nil && ok && isLikelyBabelProxyURL(curVal, ctx.ServeAddr) {
			src, _, err = jsoncDeleteKey(src, openaiPath, 0)
			if err != nil {
				return res, err
			}
		}
	}

	// 2. Anthropic baseURL
	anthropicPath := []string{"provider", "anthropic", "options", "baseURL"}
	if prior != nil && prior.ProxyInstalled {
		curVal, hasKey, gErr := jsoncGetString(src, anthropicPath)
		if gErr != nil {
			return res, fmt.Errorf("parse %s: %w", configPath, gErr)
		}
		if hasKey {
			if sameCanonicalBaseURL(curVal, ctx.proxyBaseURL()) {
				if prior.PreviousExisted["anthropic_base_url"] {
					src, err = jsoncSetValue(src, anthropicPath, prior.PreviousValues["anthropic_base_url"])
					if err != nil {
						return res, err
					}
				} else {
					depth := opencodePruneDepth(prior, "path_provider_anthropic_options", "path_provider_anthropic", "path_provider")
					src, _, err = jsoncDeleteKey(src, anthropicPath, depth)
					if err != nil {
						return res, err
					}
				}
			} else {
				res.Notes = append(res.Notes, userModifiedProxyNote("provider.anthropic.options.baseURL", curVal))
			}
		}
	} else if prior == nil {
		if curVal, ok, gErr := jsoncGetString(src, anthropicPath); gErr == nil && ok && isLikelyBabelProxyURL(curVal, ctx.ServeAddr) {
			src, _, err = jsoncDeleteKey(src, anthropicPath, 0)
			if err != nil {
				return res, err
			}
		}
	}

	// 3. MCP entry (only touch if Babel installed MCP)
	if prior != nil && prior.MCPInstalled {
		if prior.PreviousExisted["mcp_babel"] {
			src, err = jsoncSetRawValue(src, []string{"mcp", "babel"}, prior.PreviousValues["mcp_babel"])
			if err != nil {
				return res, err
			}
		} else {
			mcpPrune := 0
			if !prior.PreviousExisted["path_mcp"] {
				mcpPrune = 1
			}
			src, _, err = jsoncDeleteKey(src, []string{"mcp", "babel"}, mcpPrune)
			if err != nil {
				return res, err
			}
		}
	}

	if src != orig {
		stripped, sErr := stripJSONC(src)
		if sErr != nil || !json.Valid(stripped) {
			return res, fmt.Errorf("internal validation failed on uninstall for %s: invalid JSONC output", configPath)
		}
		if strings.TrimSpace(string(stripped)) == "{}" && strings.TrimSpace(src) == "{}" && prior != nil && !prior.PreviousExisted["config_file"] {
			if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return res, err
			}
		} else if err := writeFileAtomicWithPerm(configPath, []byte(src), 0600); err != nil {
			return res, err
		}
		res.Status = "uninstalled"
		res.ConfigFiles = []string{configPath}
	}
	return res, nil
}

func (t *opencodeTarget) Refresh(ctx installContext, opts installOpts) (targetActionResult, error) {
	return refreshTargetDefault(t, ctx, opts)
}

func (t *opencodeTarget) PrintConfig(ctx installContext, opts installOpts) string {
	_, configPath := t.paths(ctx, nil)
	var b strings.Builder
	fmt.Fprintf(&b, "// %s\n", configPath)
	doc := make(map[string]any)
	showProxy := opts.Proxy || !opts.MCP
	if showProxy {
		doc["provider"] = map[string]any{
			"openai": map[string]any{
				"options": map[string]any{
					"baseURL": ctx.openAIProxyBaseURL(),
				},
			},
			"anthropic": map[string]any{
				"options": map[string]any{
					"baseURL": ctx.proxyBaseURL(),
				},
			},
		}
	}
	if opts.MCP {
		doc["mcp"] = map[string]any{
			"babel": map[string]any{
				"type":    "local",
				"command": []string{ctx.babelCommand(), "mcp"},
				"enabled": true,
			},
		}
	}
	snippet, _ := formatJSONValueWithIndent(doc, "")
	b.WriteString(snippet)
	b.WriteByte('\n')
	return b.String()
}

// ==================== 5. Shell Profile Target (Opt-In) ====================

type shellTarget struct{}

func (t *shellTarget) ID() string          { return "shell" }
func (t *shellTarget) DisplayName() string { return "Shell Profile (zsh/bash/fish/pwsh)" }
func (t *shellTarget) SupportsProxy() bool { return true }
func (t *shellTarget) SupportsMCP() bool   { return false }
func (t *shellTarget) OptInOnly() bool     { return true }

func (t *shellTarget) shellKind(ctx installContext, profilePath string) string {
	lowerPath := strings.ToLower(strings.TrimSpace(profilePath))
	switch {
	case strings.HasSuffix(lowerPath, ".fish"):
		return "fish"
	case strings.HasSuffix(lowerPath, ".ps1"):
		return "powershell"
	case strings.HasSuffix(lowerPath, ".zshrc"):
		return "zsh"
	case strings.HasSuffix(lowerPath, ".bashrc"):
		return "bash"
	}
	shellBase := strings.ToLower(filepath.Base(strings.TrimSpace(ctx.getenv("SHELL"))))
	switch shellBase {
	case "fish":
		return "fish"
	case "pwsh", "powershell", "pwsh.exe", "powershell.exe":
		return "powershell"
	case "zsh":
		return "zsh"
	case "bash":
		return "bash"
	}
	return "posix"
}

func (t *shellTarget) powershellProfilePath(ctx installContext) string {
	if p := strings.TrimSpace(ctx.getenv("BABEL_PWSH_PROFILE")); p != "" {
		return absPathOrClean(p)
	}
	if runtime.GOOS == "windows" {
		return absPathOrClean(filepath.Join(ctx.HomeDir, "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1"))
	}
	return absPathOrClean(filepath.Join(ctx.HomeDir, ".config", "powershell", "Microsoft.PowerShell_profile.ps1"))
}

func (t *shellTarget) profilePath(ctx installContext, prior *targetInstallState) string {
	if prior != nil {
		if p := strings.TrimSpace(prior.ManagedPaths["profile"]); p != "" {
			return absPathOrClean(p)
		}
		if len(prior.ConfigFiles) > 0 && strings.TrimSpace(prior.ConfigFiles[0]) != "" {
			return absPathOrClean(prior.ConfigFiles[0])
		}
	}
	shellBase := strings.ToLower(filepath.Base(strings.TrimSpace(ctx.getenv("SHELL"))))
	zshrc := absPathOrClean(filepath.Join(ctx.HomeDir, ".zshrc"))
	bashrc := absPathOrClean(filepath.Join(ctx.HomeDir, ".bashrc"))
	fishConfig := absPathOrClean(filepath.Join(ctx.HomeDir, ".config", "fish", "config.fish"))
	psProfile := t.powershellProfilePath(ctx)
	switch shellBase {
	case "zsh":
		return zshrc
	case "bash":
		return bashrc
	case "fish":
		return fishConfig
	case "pwsh", "powershell", "pwsh.exe", "powershell.exe":
		return psProfile
	}
	if pathExists(zshrc) {
		return zshrc
	}
	if pathExists(bashrc) {
		return bashrc
	}
	if pathExists(fishConfig) {
		return fishConfig
	}
	if pathExists(psProfile) {
		return psProfile
	}
	if runtime.GOOS == "windows" {
		return psProfile
	}
	if runtime.GOOS == "darwin" {
		return zshrc
	}
	return bashrc
}

func (t *shellTarget) Detect(ctx installContext) detectResult {
	p := t.profilePath(ctx, nil)
	if pathExists(p) {
		return detectResult{Installed: true, Reason: "shell profile found (opt-in)", ConfigPaths: []string{p}}
	}
	return detectResult{Installed: false}
}

func (t *shellTarget) renderBlockBodyForPath(ctx installContext, profilePath string) string {
	switch t.shellKind(ctx, profilePath) {
	case "fish":
		return strings.Join([]string{
			"# Managed by babel install — run `babel uninstall --target shell` to remove",
			fmt.Sprintf("set -gx ANTHROPIC_BASE_URL %q", ctx.proxyBaseURL()),
			fmt.Sprintf("set -gx OPENAI_BASE_URL %q", ctx.openAIProxyBaseURL()),
			fmt.Sprintf("set -gx GOOGLE_GEMINI_BASE_URL %q", ctx.proxyBaseURL()),
		}, "\n")
	case "powershell":
		return strings.Join([]string{
			"# Managed by babel install — run `babel uninstall --target shell` to remove",
			fmt.Sprintf("$env:ANTHROPIC_BASE_URL = '%s'", strings.ReplaceAll(ctx.proxyBaseURL(), "'", "''")),
			fmt.Sprintf("$env:OPENAI_BASE_URL = '%s'", strings.ReplaceAll(ctx.openAIProxyBaseURL(), "'", "''")),
			fmt.Sprintf("$env:GOOGLE_GEMINI_BASE_URL = '%s'", strings.ReplaceAll(ctx.proxyBaseURL(), "'", "''")),
		}, "\n")
	default:
		return strings.Join([]string{
			"# Managed by babel install — run `babel uninstall --target shell` to remove",
			fmt.Sprintf("export ANTHROPIC_BASE_URL=%q", ctx.proxyBaseURL()),
			fmt.Sprintf("export OPENAI_BASE_URL=%q", ctx.openAIProxyBaseURL()),
			fmt.Sprintf("export GOOGLE_GEMINI_BASE_URL=%q", ctx.proxyBaseURL()),
		}, "\n")
	}
}

func stripShellCommentAndSplitStatements(line string, pwshMode bool) []string {
	var (
		stmts           []string
		inSingle        bool
		inDouble        bool
		afterCloseQuote bool
		atTokenStart    = true
		stmtStart       = 0
	)
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inSingle {
			if pwshMode {
				if c == '\'' {
					if i+1 < len(line) && line[i+1] == '\'' {
						i++
						continue
					}
					inSingle = false
					afterCloseQuote = true
				}
			} else {
				if c == '\\' && i+1 < len(line) {
					i++
					continue
				}
				if c == '\'' {
					inSingle = false
					afterCloseQuote = true
				}
			}
			continue
		}
		if inDouble {
			if pwshMode {
				if c == '`' && i+1 < len(line) {
					i++
					continue
				}
			} else {
				if c == '\\' && i+1 < len(line) {
					i++
					continue
				}
			}
			if c == '"' {
				inDouble = false
				afterCloseQuote = true
			}
			continue
		}
		if !pwshMode && c == '\\' && i+1 < len(line) {
			i++
			atTokenStart = false
			afterCloseQuote = false
			continue
		}
		if pwshMode && c == '`' && i+1 < len(line) {
			i++
			atTokenStart = false
			afterCloseQuote = false
			continue
		}
		switch c {
		case '\'':
			inSingle = true
			atTokenStart = false
			afterCloseQuote = false
		case '"':
			inDouble = true
			atTokenStart = false
			afterCloseQuote = false
		case '#':
			if atTokenStart || (pwshMode && afterCloseQuote) {
				line = line[:i]
				i = len(line)
				break
			}
			atTokenStart = false
			afterCloseQuote = false
		case ';':
			if s := strings.TrimSpace(line[stmtStart:i]); s != "" {
				stmts = append(stmts, s)
			}
			stmtStart = i + 1
			atTokenStart = true
			afterCloseQuote = false
		case ' ', '\t':
			atTokenStart = true
			afterCloseQuote = false
		default:
			atTokenStart = false
			afterCloseQuote = false
		}
	}
	if stmtStart <= len(line) {
		if s := strings.TrimSpace(line[stmtStart:]); s != "" {
			stmts = append(stmts, s)
		}
	}
	return stmts
}

func tokenizeFishCommand(stmt string) []string {
	var (
		tokens   []string
		buf      strings.Builder
		inToken  bool
		inSingle bool
		inDouble bool
	)
	flush := func() {
		if inToken {
			tokens = append(tokens, buf.String())
			buf.Reset()
			inToken = false
		}
	}
	for i := 0; i < len(stmt); i++ {
		c := stmt[i]
		if inSingle {
			if c == '\\' && i+1 < len(stmt) && (stmt[i+1] == '\'' || stmt[i+1] == '\\') {
				buf.WriteByte(stmt[i+1])
				i++
				continue
			}
			if c == '\'' {
				inSingle = false
				continue
			}
			buf.WriteByte(c)
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(stmt) && (stmt[i+1] == '"' || stmt[i+1] == '\\' || stmt[i+1] == '$') {
				buf.WriteByte(stmt[i+1])
				i++
				continue
			}
			if c == '"' {
				inDouble = false
				continue
			}
			buf.WriteByte(c)
			continue
		}
		switch c {
		case ' ', '\t':
			flush()
		case '\'':
			inToken = true
			inSingle = true
		case '"':
			inToken = true
			inDouble = true
		case '\\':
			inToken = true
			if i+1 < len(stmt) {
				i++
				buf.WriteByte(stmt[i])
			}
		default:
			inToken = true
			buf.WriteByte(c)
		}
	}
	flush()
	return tokens
}

func parseFishSetAssignment(stmt, envKey string) (val string, matched bool, erased bool) {
	tokens := tokenizeFishCommand(stmt)
	if len(tokens) < 2 || tokens[0] != "set" {
		return "", false, false
	}
	var (
		isErase bool
		isQuery bool
		idx     = 1
	)
	for ; idx < len(tokens); idx++ {
		tok := tokens[idx]
		if tok == "--" {
			idx++
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			break
		}
		if strings.HasPrefix(tok, "--") {
			switch tok {
			case "--erase":
				isErase = true
			case "--query", "--show", "--names":
				isQuery = true
			}
			continue
		}
		for j := 1; j < len(tok); j++ {
			switch tok[j] {
			case 'e':
				isErase = true
			case 'q', 'S', 'n':
				isQuery = true
			}
		}
	}
	if isQuery || idx >= len(tokens) || tokens[idx] != envKey {
		return "", false, false
	}
	if isErase {
		return "", true, true
	}
	if idx+1 >= len(tokens) {
		return "", true, true
	}
	v := strings.TrimSpace(tokens[idx+1])
	if v == "" {
		return "", true, true
	}
	return v, true, false
}

func unquotePowerShellValue(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		var b strings.Builder
		b.Grow(len(s) - 2)
		for i := 1; i < len(s)-1; i++ {
			if s[i] == '\'' {
				if i+1 < len(s)-1 && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return s
			}
			b.WriteByte(s[i])
		}
		return b.String()
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var b strings.Builder
		b.Grow(len(s) - 2)
		for i := 1; i < len(s)-1; i++ {
			if s[i] == '`' && i+1 < len(s)-1 {
				i++
				b.WriteByte(s[i])
				continue
			}
			if s[i] == '"' {
				return s
			}
			b.WriteByte(s[i])
		}
		return b.String()
	}
	return s
}

func extractShellEnvAssignment(src, envKey string) (string, bool) {
	if val, ok := dotenvGet(src, envKey); ok && strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val), true
	}
	body, _ := stripUTF8BOMString(src)
	var (
		lastVal string
		found   bool
	)
	pwshTarget := "$env:" + envKey
	for _, rawLine := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// PowerShell: $env:KEY = 'VAL' / $Env:KEY = "VAL" (case-insensitive)
		if strings.Contains(strings.ToLower(line), "$env:") {
			for _, stmt := range stripShellCommentAndSplitStatements(line, true) {
				if eq := strings.IndexByte(stmt, '='); eq > 0 {
					left := strings.TrimSpace(stmt[:eq])
					if strings.EqualFold(left, pwshTarget) {
						val := strings.TrimSpace(unquotePowerShellValue(stmt[eq+1:]))
						if val != "" {
							lastVal = val
							found = true
						} else {
							lastVal = ""
							found = false
						}
					}
				}
			}
			continue
		}
		// fish: set -gx KEY "VAL" / set\t-gx KEY 'VAL'; cmd / set -e KEY # comment
		for _, stmt := range stripShellCommentAndSplitStatements(line, false) {
			if strings.HasPrefix(stmt, "set ") || strings.HasPrefix(stmt, "set\t") {
				if val, matched, erased := parseFishSetAssignment(stmt, envKey); matched {
					if erased {
						lastVal = ""
						found = false
					} else {
						lastVal = val
						found = true
					}
				}
			}
		}
	}
	return lastVal, found
}

func scanShellProfileRelays(src string) []backedUpUpstream {
	// Strip any existing managed block first so we only inspect user-authored lines.
	unmanaged, _, err := removeMarkerBlock(src, shellProxyBlockStart, shellProxyBlockEnd)
	if err != nil {
		return nil
	}
	envMap := []struct {
		envKey   string
		protocol string
	}{
		{"ANTHROPIC_BASE_URL", "anthropic"},
		{"OPENAI_BASE_URL", "openai"},
		{"GOOGLE_GEMINI_BASE_URL", "gemini"},
	}
	var out []backedUpUpstream
	for _, item := range envMap {
		if val, ok := extractShellEnvAssignment(unmanaged, item.envKey); ok && strings.TrimSpace(val) != "" && !isLoopbackURL(val) {
			out = append(out, backedUpUpstream{Protocol: item.protocol, URL: strings.TrimSpace(val)})
		}
	}
	return out
}

func (t *shellTarget) Install(ctx installContext, opts installOpts) (targetActionResult, error) {
	rcPath := t.profilePath(ctx, opts.PriorState)
	st := cloneTargetState(t.ID(), opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "installed",
	}
	if !opts.Proxy {
		res.Status = "skipped"
		res.Notes = append(res.Notes, cliText(
			"Shell Profile 仅支持代理环境变量导出，不支持 MCP 配置。",
			"Shell profile only supports proxy environment variables (no MCP config).",
		))
		return res, nil
	}

	rawBytes, readErr := readBoundedRegularFile(rcPath, maxInstallConfigFileBytes)
	fileExisted := true
	if readErr != nil {
		if !errors.Is(readErr, os.ErrNotExist) {
			return res, readErr
		}
		fileExisted = false
		rawBytes = nil
	}
	recordExistenceOnce(&st, "profile_file", fileExisted)
	src := string(rawBytes)

	res.BackedUp = append(res.BackedUp, scanShellProfileRelays(src)...)

	updated, err := upsertMarkerBlock(src, shellProxyBlockStart, shellProxyBlockEnd, t.renderBlockBodyForPath(ctx, rcPath))
	if err != nil {
		return res, err
	}
	if err := writeFileAtomicWithPerm(rcPath, []byte(updated), 0644); err != nil {
		return res, err
	}

	st.ProxyInstalled = true
	st.MCPInstalled = false
	st.ServeAddr = ctx.ServeAddr
	st.ManagedPaths["profile"] = rcPath
	st.ConfigFiles = []string{rcPath}
	res.ProxyApplied = true
	res.ConfigFiles = []string{rcPath}
	if t.shellKind(ctx, rcPath) == "powershell" {
		quotedPS := "'" + strings.ReplaceAll(rcPath, "'", "''") + "'"
		res.Notes = append(res.Notes, cliText(
			fmt.Sprintf("新终端会自动生效；当前终端请执行: . %s", quotedPS),
			fmt.Sprintf("Applies to new shells automatically; reload current shell with: . %s", quotedPS),
		))
	} else {
		quotedRC := quotePOSIXShellSingle(rcPath)
		res.Notes = append(res.Notes, cliText(
			fmt.Sprintf("新终端会自动生效；当前终端请执行: source %s", quotedRC),
			fmt.Sprintf("Applies to new shells automatically; reload current shell with: source %s", quotedRC),
		))
	}
	res.NewState = &st
	return res, nil
}

func (t *shellTarget) Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error) {
	rcPath := t.profilePath(ctx, opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "unchanged",
	}
	if !pathExists(rcPath) {
		return res, nil
	}
	rawBytes, err := readBoundedRegularFile(rcPath, maxInstallConfigFileBytes)
	if err != nil {
		return res, err
	}
	updated, removed, err := removeMarkerBlock(string(rawBytes), shellProxyBlockStart, shellProxyBlockEnd)
	if err != nil {
		return res, fmt.Errorf("parse %s: %w", rcPath, err)
	}
	if !removed {
		return res, nil
	}
	if strings.TrimSpace(updated) == "" && opts.PriorState != nil && !opts.PriorState.PreviousExisted["profile_file"] {
		if err := os.Remove(rcPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return res, err
		}
	} else if err := writeFileAtomicWithPerm(rcPath, []byte(updated), 0644); err != nil {
		return res, err
	}
	res.Status = "uninstalled"
	res.ConfigFiles = []string{rcPath}
	return res, nil
}

func (t *shellTarget) Refresh(ctx installContext, opts installOpts) (targetActionResult, error) {
	return refreshTargetDefault(t, ctx, opts)
}

func (t *shellTarget) PrintConfig(ctx installContext, _ installOpts) string {
	rcPath := t.profilePath(ctx, nil)
	return fmt.Sprintf("# %s\n%s\n%s\n%s\n",
		rcPath,
		shellProxyBlockStart,
		t.renderBlockBodyForPath(ctx, rcPath),
		shellProxyBlockEnd,
	)
}

// ==================== 6. Cursor Target (MCP-Only; Cloud-Routed Proxy Warning) ====================

type cursorTarget struct{}

func (t *cursorTarget) ID() string          { return "cursor" }
func (t *cursorTarget) DisplayName() string { return "Cursor" }
func (t *cursorTarget) SupportsProxy() bool { return false }
func (t *cursorTarget) SupportsMCP() bool   { return true }

func (t *cursorTarget) paths(ctx installContext, prior *targetInstallState) (cursorDir, mcpPath string) {
	cursorDir = absPathOrClean(filepath.Join(ctx.HomeDir, ".cursor"))
	mcpPath = filepath.Join(cursorDir, "mcp.json")
	if prior != nil {
		if p := strings.TrimSpace(prior.ManagedPaths["mcp"]); p != "" {
			mcpPath = absPathOrClean(p)
			cursorDir = filepath.Dir(mcpPath)
		}
	}
	return cursorDir, mcpPath
}

func (t *cursorTarget) Detect(ctx installContext) detectResult {
	cursorDir, mcpPath := t.paths(ctx, nil)
	if pathExists(mcpPath) {
		return detectResult{Installed: true, Reason: "mcp.json found", ConfigPaths: []string{mcpPath}}
	}
	if pathExists(cursorDir) {
		return detectResult{Installed: true, Reason: "cursor directory found", ConfigPaths: []string{mcpPath}}
	}
	return detectResult{Installed: false}
}

func cursorNoProxyExplanation() string {
	return cliText(
		"Cursor 会通过其云端转发自定义 Base URL，无法访问本机 127.0.0.1 代理；仅支持 --mcp 接入本地 MCP 工具。",
		"Cursor routes custom base URLs through Cursor's cloud and cannot reach local 127.0.0.1; only --mcp integration is supported.",
	)
}

func (t *cursorTarget) Install(ctx installContext, opts installOpts) (targetActionResult, error) {
	_, mcpPath := t.paths(ctx, opts.PriorState)
	st := cloneTargetState(t.ID(), opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
	}

	if opts.Proxy {
		res.Notes = append(res.Notes, cursorNoProxyExplanation())
	}
	if !opts.MCP {
		res.Status = "skipped"
		res.Notes = append(res.Notes, cliText(
			"如需在 Cursor 中启用 Babel MCP 工具，请运行: babel install --target cursor --mcp",
			"To enable Babel MCP tools in Cursor, run: babel install --target cursor --mcp",
		))
		return res, nil
	}

	obj, fileExisted, err := readJSONObjectFile(mcpPath)
	if err != nil {
		return res, err
	}
	recordExistenceOnce(&st, "mcp_file", fileExisted)
	servers, serversExisted, err := ensureNestedMap(obj, "mcpServers")
	if err != nil {
		return res, fmt.Errorf("parse %s: %w", mcpPath, err)
	}
	recordExistenceOnce(&st, "mcp_servers_object", serversExisted)
	backupJSONMCPEntry(&st, servers, opts.PriorState != nil && opts.PriorState.MCPInstalled)
	servers["babel"] = mcpServerEntry(ctx.babelCommand())
	obj["mcpServers"] = servers
	if err := writeJSONObjectFileAtomic(mcpPath, obj, 0600); err != nil {
		return res, err
	}

	st.ProxyInstalled = false
	st.MCPInstalled = true
	st.BabelBin = ctx.babelCommand()
	st.ManagedPaths["mcp"] = mcpPath
	st.ConfigFiles = []string{mcpPath}
	res.Status = "installed"
	res.MCPApplied = true
	res.ConfigFiles = []string{mcpPath}
	res.NewState = &st
	return res, nil
}

func (t *cursorTarget) Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error) {
	prior := opts.PriorState
	_, mcpPath := t.paths(ctx, prior)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "unchanged",
	}
	if !pathExists(mcpPath) || prior == nil || !prior.MCPInstalled {
		return res, nil
	}
	obj, _, err := readJSONObjectFile(mcpPath)
	if err != nil {
		return res, err
	}
	if restoreOrDeleteJSONMCPEntry(obj, prior) {
		if len(obj) == 0 && !prior.PreviousExisted["mcp_file"] {
			if err := os.Remove(mcpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return res, err
			}
		} else if err := writeJSONObjectFileAtomic(mcpPath, obj, 0600); err != nil {
			return res, err
		}
		res.Status = "uninstalled"
		res.ConfigFiles = []string{mcpPath}
	}
	return res, nil
}

func (t *cursorTarget) Refresh(ctx installContext, opts installOpts) (targetActionResult, error) {
	return refreshTargetDefault(t, ctx, opts)
}

func (t *cursorTarget) PrintConfig(ctx installContext, _ installOpts) string {
	_, mcpPath := t.paths(ctx, nil)
	var b strings.Builder
	fmt.Fprintf(&b, "// %s\n", cursorNoProxyExplanation())
	fmt.Fprintf(&b, "// %s\n", mcpPath)
	snippet, _ := formatJSONValueWithIndent(map[string]any{
		"mcpServers": map[string]any{
			"babel": mcpServerEntry(ctx.babelCommand()),
		},
	}, "")
	b.WriteString(snippet)
	b.WriteByte('\n')
	return b.String()
}

// ==================== 7. Claude Desktop Target (MCP-Only) ====================

type claudeDesktopTarget struct{}

func (t *claudeDesktopTarget) ID() string          { return "claude-desktop" }
func (t *claudeDesktopTarget) DisplayName() string { return "Claude Desktop" }
func (t *claudeDesktopTarget) SupportsProxy() bool { return false }
func (t *claudeDesktopTarget) SupportsMCP() bool   { return true }

func (t *claudeDesktopTarget) paths(ctx installContext, prior *targetInstallState) (dir, mcpPath string) {
	switch runtime.GOOS {
	case "darwin":
		dir = absPathOrClean(filepath.Join(ctx.HomeDir, "Library", "Application Support", "Claude"))
	case "windows":
		appData := strings.TrimSpace(ctx.getenv("APPDATA"))
		if appData == "" {
			appData = filepath.Join(ctx.HomeDir, "AppData", "Roaming")
		}
		dir = absPathOrClean(filepath.Join(appData, "Claude"))
	default:
		xdg := strings.TrimSpace(ctx.getenv("XDG_CONFIG_HOME"))
		if xdg == "" {
			xdg = filepath.Join(ctx.HomeDir, ".config")
		}
		dir = absPathOrClean(filepath.Join(xdg, "Claude"))
	}
	mcpPath = filepath.Join(dir, "claude_desktop_config.json")
	if prior != nil {
		if p := strings.TrimSpace(prior.ManagedPaths["mcp"]); p != "" {
			mcpPath = absPathOrClean(p)
			dir = filepath.Dir(mcpPath)
		}
	}
	return dir, mcpPath
}

func (t *claudeDesktopTarget) Detect(ctx installContext) detectResult {
	dir, mcpPath := t.paths(ctx, nil)
	if pathExists(mcpPath) {
		return detectResult{Installed: true, Reason: "claude_desktop_config.json found", ConfigPaths: []string{mcpPath}}
	}
	if pathExists(dir) {
		return detectResult{Installed: true, Reason: "Claude Desktop directory found", ConfigPaths: []string{mcpPath}}
	}
	return detectResult{Installed: false}
}

func claudeDesktopNoProxyExplanation() string {
	return cliText(
		"Claude Desktop 桌面端仅支持通过 --mcp 接入本地 Babel MCP 工具，不支持代理环境变量注入。",
		"Claude Desktop supports local Babel MCP tools via --mcp only (proxy env wiring is not supported).",
	)
}

func (t *claudeDesktopTarget) Install(ctx installContext, opts installOpts) (targetActionResult, error) {
	_, mcpPath := t.paths(ctx, opts.PriorState)
	st := cloneTargetState(t.ID(), opts.PriorState)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
	}

	if opts.Proxy {
		res.Notes = append(res.Notes, claudeDesktopNoProxyExplanation())
	}
	if !opts.MCP {
		res.Status = "skipped"
		res.Notes = append(res.Notes, cliText(
			"如需在 Claude Desktop 中启用 Babel MCP 工具，请运行: babel install --target claude-desktop --mcp",
			"To enable Babel MCP tools in Claude Desktop, run: babel install --target claude-desktop --mcp",
		))
		return res, nil
	}

	obj, fileExisted, err := readJSONObjectFile(mcpPath)
	if err != nil {
		return res, err
	}
	recordExistenceOnce(&st, "mcp_file", fileExisted)
	servers, serversExisted, err := ensureNestedMap(obj, "mcpServers")
	if err != nil {
		return res, fmt.Errorf("parse %s: %w", mcpPath, err)
	}
	recordExistenceOnce(&st, "mcp_servers_object", serversExisted)
	backupJSONMCPEntry(&st, servers, opts.PriorState != nil && opts.PriorState.MCPInstalled)
	servers["babel"] = mcpServerEntry(ctx.babelCommand())
	obj["mcpServers"] = servers
	if err := writeJSONObjectFileAtomic(mcpPath, obj, 0600); err != nil {
		return res, err
	}

	st.ProxyInstalled = false
	st.MCPInstalled = true
	st.BabelBin = ctx.babelCommand()
	st.ManagedPaths["mcp"] = mcpPath
	st.ConfigFiles = []string{mcpPath}
	res.Status = "installed"
	res.MCPApplied = true
	res.ConfigFiles = []string{mcpPath}
	res.NewState = &st
	return res, nil
}

func (t *claudeDesktopTarget) Uninstall(ctx installContext, opts uninstallOpts) (targetActionResult, error) {
	prior := opts.PriorState
	_, mcpPath := t.paths(ctx, prior)
	res := targetActionResult{
		TargetID:    t.ID(),
		DisplayName: t.DisplayName(),
		Status:      "unchanged",
	}
	if !pathExists(mcpPath) || prior == nil || !prior.MCPInstalled {
		return res, nil
	}
	obj, _, err := readJSONObjectFile(mcpPath)
	if err != nil {
		return res, err
	}
	if restoreOrDeleteJSONMCPEntry(obj, prior) {
		if len(obj) == 0 && !prior.PreviousExisted["mcp_file"] {
			if err := os.Remove(mcpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return res, err
			}
		} else if err := writeJSONObjectFileAtomic(mcpPath, obj, 0600); err != nil {
			return res, err
		}
		res.Status = "uninstalled"
		res.ConfigFiles = []string{mcpPath}
	}
	return res, nil
}

func (t *claudeDesktopTarget) Refresh(ctx installContext, opts installOpts) (targetActionResult, error) {
	return refreshTargetDefault(t, ctx, opts)
}

func (t *claudeDesktopTarget) PrintConfig(ctx installContext, _ installOpts) string {
	_, mcpPath := t.paths(ctx, nil)
	var b strings.Builder
	fmt.Fprintf(&b, "// %s\n", claudeDesktopNoProxyExplanation())
	fmt.Fprintf(&b, "// %s\n", mcpPath)
	snippet, _ := formatJSONValueWithIndent(map[string]any{
		"mcpServers": map[string]any{
			"babel": mcpServerEntry(ctx.babelCommand()),
		},
	}, "")
	b.WriteString(snippet)
	b.WriteByte('\n')
	return b.String()
}
