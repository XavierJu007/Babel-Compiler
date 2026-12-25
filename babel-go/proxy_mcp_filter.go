package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	mcpDynamicModeOff           = "off"
	mcpDynamicModeMonotonic     = "monotonic"
	mcpDynamicModePerTurn       = "per_turn"
	defaultMaxDynamicMCPTools   = 24
	minMaxDynamicMCPTools       = 4
	maxMaxDynamicMCPTools       = 200
	maxMCPPolicyListEntries     = 256
	maxMCPServerNameRunes       = 128
	maxMCPToolPatternRunes      = 256
	mcpMonotonicSessionCapacity   = 256
	mcpMonotonicSessionMaxTools   = 256
	mcpMonotonicSessionMaxServers = 64
	mcpMonotonicSessionTTL        = 30 * time.Minute
	maxPendingLogMCPFilterMeta  = 4096
	minMCPServerActivationScore = 15
	maxMCPDeferredHeaderBytes   = 512
	maxMCPQueryExcerptBytes     = 4096
	maxMCPSessionExcerptBytes   = 512
	maxMCPDescScoreBytes        = 240
)

// ==================== Policy Validation & Normalization ====================

func normalizeMCPDynamicMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", mcpDynamicModeOff:
		return mcpDynamicModeOff, nil
	case mcpDynamicModeMonotonic:
		return mcpDynamicModeMonotonic, nil
	case mcpDynamicModePerTurn:
		return mcpDynamicModePerTurn, nil
	default:
		return "", fmt.Errorf("无效的 dynamic_mode %q（仅支持 off / monotonic / per_turn）", raw)
	}
}

func validateMCPMaxDynamicTools(v int) error {
	if v == 0 || (v >= minMaxDynamicMCPTools && v <= maxMaxDynamicMCPTools) {
		return nil
	}
	return fmt.Errorf("max_dynamic_tools 须为 0（默认 %d）或介于 %d 与 %d 之间", defaultMaxDynamicMCPTools, minMaxDynamicMCPTools, maxMaxDynamicMCPTools)
}

func sanitizeMCPPolicyListStrict(items []string, fieldLabel string, maxItemRunes int, rejectBuiltin bool) ([]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, min(len(items), maxMCPPolicyListEntries))
	out := make([]string, 0, min(len(items), maxMCPPolicyListEntries))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if containsControlChars(s) {
			return nil, fmt.Errorf("%s 包含非法控制字符", fieldLabel)
		}
		if len([]rune(s)) > maxItemRunes {
			return nil, fmt.Errorf("%s 单条长度不能超过 %d 字符", fieldLabel, maxItemRunes)
		}
		if rejectBuiltin && strings.EqualFold(s, "builtin") {
			return nil, fmt.Errorf("内置工具组 builtin 不允许屏蔽")
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
		if len(out) > maxMCPPolicyListEntries {
			return nil, fmt.Errorf("%s 最多支持 %d 条规则", fieldLabel, maxMCPPolicyListEntries)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func sanitizeMCPPolicyListBestEffort(items []string, maxItemRunes int, skipBuiltin bool) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, min(len(items), maxMCPPolicyListEntries))
	out := make([]string, 0, min(len(items), maxMCPPolicyListEntries))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" || containsControlChars(s) {
			continue
		}
		if runed := []rune(s); len(runed) > maxItemRunes {
			s = string(runed[:maxItemRunes])
		}
		if skipBuiltin && strings.EqualFold(s, "builtin") {
			continue
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
		if len(out) >= maxMCPPolicyListEntries {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func validateAndNormalizeMCPToolPolicy(in MCPToolPolicy) (MCPToolPolicy, error) {
	mode, err := normalizeMCPDynamicMode(in.DynamicMode)
	if err != nil {
		return MCPToolPolicy{}, err
	}
	if err := validateMCPMaxDynamicTools(in.MaxDynamicTools); err != nil {
		return MCPToolPolicy{}, err
	}
	maxTools := in.MaxDynamicTools
	if mode != mcpDynamicModeOff && maxTools == 0 {
		maxTools = defaultMaxDynamicMCPTools
	}
	blockedServers, err := sanitizeMCPPolicyListStrict(in.BlockedServers, "blocked_servers", maxMCPServerNameRunes, true)
	if err != nil {
		return MCPToolPolicy{}, err
	}
	blockedTools, err := sanitizeMCPPolicyListStrict(in.BlockedTools, "blocked_tools", maxMCPToolPatternRunes, false)
	if err != nil {
		return MCPToolPolicy{}, err
	}
	allowedServers, err := sanitizeMCPPolicyListStrict(in.AllowedServers, "allowed_servers", maxMCPServerNameRunes, false)
	if err != nil {
		return MCPToolPolicy{}, err
	}
	return MCPToolPolicy{
		BlockedServers:  blockedServers,
		BlockedTools:    blockedTools,
		AllowedServers:  allowedServers,
		DynamicMode:     mode,
		MaxDynamicTools: maxTools,
	}, nil
}

func normalizeMCPToolPolicyForAPI(in MCPToolPolicy) MCPToolPolicy {
	mode, err := normalizeMCPDynamicMode(in.DynamicMode)
	if err != nil {
		mode = mcpDynamicModeOff
	}
	maxTools := in.MaxDynamicTools
	if validateMCPMaxDynamicTools(maxTools) != nil {
		maxTools = 0
	}
	if mode != mcpDynamicModeOff && maxTools == 0 {
		maxTools = defaultMaxDynamicMCPTools
	}
	return MCPToolPolicy{
		BlockedServers:  sanitizeMCPPolicyListBestEffort(in.BlockedServers, maxMCPServerNameRunes, true),
		BlockedTools:    sanitizeMCPPolicyListBestEffort(in.BlockedTools, maxMCPToolPatternRunes, false),
		AllowedServers:  sanitizeMCPPolicyListBestEffort(in.AllowedServers, maxMCPServerNameRunes, false),
		DynamicMode:     mode,
		MaxDynamicTools: maxTools,
	}
}

func isMCPToolPolicyActive(p MCPToolPolicy) bool {
	if len(p.BlockedServers) > 0 || len(p.BlockedTools) > 0 {
		return true
	}
	mode := strings.ToLower(strings.TrimSpace(p.DynamicMode))
	return mode == mcpDynamicModeMonotonic || mode == mcpDynamicModePerTurn
}

func removeServerFromList(list []string, target string) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), target) {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func applyMCPPolicyMutation(cur MCPToolPolicy, action, server string, replacement *MCPToolPolicy) (MCPToolPolicy, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	base := normalizeMCPToolPolicyForAPI(cur)
	switch act {
	case "block_server":
		srv := strings.TrimSpace(server)
		if srv == "" {
			return MCPToolPolicy{}, fmt.Errorf("server 不能为空")
		}
		if containsControlChars(srv) || len([]rune(srv)) > maxMCPServerNameRunes {
			return MCPToolPolicy{}, fmt.Errorf("server 名称非法或超过 %d 字符", maxMCPServerNameRunes)
		}
		if strings.EqualFold(srv, "builtin") {
			return MCPToolPolicy{}, fmt.Errorf("内置工具组 builtin 不允许屏蔽")
		}
		base.BlockedServers = append(base.BlockedServers, srv)
		base.AllowedServers = removeServerFromList(base.AllowedServers, srv)
		return validateAndNormalizeMCPToolPolicy(base)
	case "unblock_server":
		srv := strings.TrimSpace(server)
		if srv == "" {
			return MCPToolPolicy{}, fmt.Errorf("server 不能为空")
		}
		if containsControlChars(srv) || len([]rune(srv)) > maxMCPServerNameRunes {
			return MCPToolPolicy{}, fmt.Errorf("server 名称非法或超过 %d 字符", maxMCPServerNameRunes)
		}
		base.BlockedServers = removeServerFromList(base.BlockedServers, srv)
		return validateAndNormalizeMCPToolPolicy(base)
	case "set_policy":
		if replacement == nil {
			return MCPToolPolicy{}, fmt.Errorf("set_policy 必须提供 policy 对象")
		}
		return validateAndNormalizeMCPToolPolicy(*replacement)
	default:
		return MCPToolPolicy{}, fmt.Errorf("无效的 action %q（仅支持 block_server / unblock_server / set_policy）", action)
	}
}

// ==================== HTTP API: POST /api/xray/mcp-policy ====================

type mcpPolicyUpdateRequest struct {
	Action  string         `json:"action"` // "block_server" | "unblock_server" | "set_policy"
	Server  string         `json:"server,omitempty"`
	Policy  *MCPToolPolicy `json:"policy,omitempty"`
	Profile string         `json:"profile,omitempty"`
}

func handleAPIXRayMCPPolicy(w http.ResponseWriter, r *http.Request) {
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
	var req mcpPolicyUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
		return
	}

	configMutationMutex.Lock()
	defer configMutationMutex.Unlock()

	cfg, err := loadConfigForWrite()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "读取配置文件失败: " + err.Error()})
		return
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	profName := strings.TrimSpace(req.Profile)
	var prof Profile
	if profName != "" {
		existing, ok := cfg.Profiles[profName]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": fmt.Sprintf("配置方案不存在: %s", profName)})
			return
		}
		prof = existing
	} else {
		effProf, _ := resolveEffectiveServerProfile(cfg)
		profName = firstNonEmpty(strings.TrimSpace(effProf.Name), strings.TrimSpace(cfg.ActiveProfile), "default")
		if existing, ok := cfg.Profiles[profName]; ok {
			prof = existing
		} else {
			prof = defaultProfile()
		}
	}
	prof.Name = profName

	updated, err := applyMCPPolicyMutation(prof.MCPToolPolicy, req.Action, req.Server, req.Policy)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
		return
	}
	prof.MCPToolPolicy = updated
	cfg.Profiles[profName] = prof
	if strings.TrimSpace(cfg.ActiveProfile) == "" {
		cfg.ActiveProfile = profName
	}
	if err := writeConfigFile(cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "写入配置文件失败: " + err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":              true,
		"mcp_tool_policy": updated,
	})
}

// ==================== ProxyLog MCP Filter Metadata Hydration ====================

var (
	pendingLogMCPFilterMeta      = make(map[string]int)
	pendingLogMCPFilterMetaOrder []string
)

func clearPendingLogMCPFilterMeta() {
	logsMutex.Lock()
	clear(pendingLogMCPFilterMeta)
	pendingLogMCPFilterMetaOrder = nil
	logsMutex.Unlock()
}

func applyMCPFilterMetaToProxyLogs(logIDs []string, filteredCount int) {
	if filteredCount <= 0 || len(logIDs) == 0 {
		return
	}
	idSet := make(map[string]bool, len(logIDs))
	for _, id := range logIDs {
		if id != "" {
			idSet[id] = true
		}
	}
	if len(idSet) == 0 {
		return
	}
	logsMutex.Lock()
	matched := make(map[string]bool, len(idSet))
	for i := range proxyLogs {
		id := proxyLogs[i].ID
		if !idSet[id] {
			continue
		}
		matched[id] = true
		proxyLogs[i].MCPFilteredTools = filteredCount
	}
	for id := range idSet {
		if matched[id] {
			continue
		}
		if _, exists := pendingLogMCPFilterMeta[id]; !exists {
			pendingLogMCPFilterMetaOrder = append(pendingLogMCPFilterMetaOrder, id)
		}
		pendingLogMCPFilterMeta[id] = filteredCount
	}
	for len(pendingLogMCPFilterMeta) > maxPendingLogMCPFilterMeta && len(pendingLogMCPFilterMetaOrder) > 0 {
		evict := pendingLogMCPFilterMetaOrder[0]
		pendingLogMCPFilterMetaOrder = pendingLogMCPFilterMetaOrder[1:]
		delete(pendingLogMCPFilterMeta, evict)
	}
	logsMutex.Unlock()
}

func hydrateProxyLogMCPFilterMetaSingle(entry *ProxyLog) {
	if entry == nil || entry.ID == "" || entry.MCPFilteredTools > 0 {
		return
	}
	logsMutex.RLock()
	n, ok := pendingLogMCPFilterMeta[entry.ID]
	logsMutex.RUnlock()
	if ok && n > 0 {
		entry.MCPFilteredTools = n
	}
}

func hydrateProxyLogMCPFilterMeta(entries []ProxyLog) {
	if len(entries) == 0 {
		return
	}
	logsMutex.RLock()
	if len(pendingLogMCPFilterMeta) == 0 {
		logsMutex.RUnlock()
		return
	}
	for i := range entries {
		if entries[i].MCPFilteredTools > 0 {
			continue
		}
		if n, ok := pendingLogMCPFilterMeta[entries[i].ID]; ok && n > 0 {
			entries[i].MCPFilteredTools = n
		}
	}
	logsMutex.RUnlock()
}

// ==================== Monotonic Session Cache ====================

type mcpMonotonicSessionKey struct {
	hash   [32]byte
	dryRun bool
}

type mcpMonotonicSession struct {
	activatedServers map[string]struct{}
	toolOrder        map[string]int // toolIdentityKey -> strictly increasing activation order (>= 1)
	nextOrder        int
}

func (s *mcpMonotonicSession) activateTool(identityKey string) int {
	if s.toolOrder == nil {
		s.toolOrder = make(map[string]int, 16)
	}
	if ord, exists := s.toolOrder[identityKey]; exists {
		return ord
	}
	if len(s.toolOrder) >= mcpMonotonicSessionMaxTools {
		return 0
	}
	s.nextOrder++
	s.toolOrder[identityKey] = s.nextOrder
	return s.nextOrder
}

func (s *mcpMonotonicSession) activateServer(serverLower string) {
	if serverLower == "" {
		return
	}
	if s.activatedServers == nil {
		s.activatedServers = make(map[string]struct{}, 8)
	}
	if _, exists := s.activatedServers[serverLower]; exists {
		return
	}
	if len(s.activatedServers) >= mcpMonotonicSessionMaxServers {
		return
	}
	s.activatedServers[serverLower] = struct{}{}
}

var (
	mcpMonotonicSessionMu    sync.Mutex
	mcpMonotonicSessionCache = newTTLLRU[mcpMonotonicSessionKey, *mcpMonotonicSession](mcpMonotonicSessionCapacity)
)

func resetMCPMonotonicSessionCache() {
	mcpMonotonicSessionMu.Lock()
	mcpMonotonicSessionCache.Reset()
	mcpMonotonicSessionMu.Unlock()
}

func resetMCPFilterState() {
	resetMCPMonotonicSessionCache()
	clearPendingLogMCPFilterMeta()
}

// ==================== Response Header Sanitization ====================

func sanitizeMCPDeferredServersHeader(servers []string) string {
	if len(servers) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(servers))
	var b strings.Builder
	for _, raw := range servers {
		clean := sanitizeRouteLogName(raw)
		if clean == "" {
			continue
		}
		// Ensure RFC 9110 printable ASCII without commas or whitespace that would break CSV parsing.
		var safe string
		if isPrintableASCII(clean) && !strings.ContainsAny(clean, ", \t") {
			safe = clean
		} else {
			safe = url.PathEscape(clean)
		}
		if safe == "" {
			continue
		}
		key := strings.ToLower(safe)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		addLen := len(safe)
		if b.Len() > 0 {
			addLen++
		}
		if b.Len()+addLen > maxMCPDeferredHeaderBytes {
			break
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(safe)
	}
	return b.String()
}

// ==================== Active MCP Filter Engine ====================

type mcpToolFilterResult struct {
	Changed         bool
	FilteredCount   int
	KeptCount       int
	DeferredServers []string
	TokensOrig      int
	TokensAfter     int
	TokensSaved     int
	Mode            string // "static" | "monotonic" | "per_turn"
}

type mcpToolCandidate struct {
	topIdx            int
	declKey           string // non-empty for Gemini functionDeclarations / function_declarations
	declIdx           int    // >= 0 for Gemini decls, -1 for top-level tools[] entries
	raw               any
	name              string
	nameLower         string
	server            string
	serverLower       string
	description       string
	isMCPHosted       bool
	allowedToolNames  []string
	isCalled          bool
	isAllowedServer   bool
	isBuiltin         bool
	isPinned          bool
	dropped           bool
	activationOrder   int
	updatedHostedTool any // non-nil if Responses type:"mcp" had allowed_tools partially filtered
	partialDropCount  int
}

func (c *mcpToolCandidate) identityKey() string {
	if c.nameLower != "" {
		return c.serverLower + "\x00" + c.nameLower
	}
	return c.serverLower + "\x00#" + fmt.Sprintf("%d:%d", c.topIdx, c.declIdx)
}

type mcpServerGroup struct {
	server       string
	serverLower  string
	candIndices  []int
	firstOrigIdx int
	score        int
}

func matchesAnyMCPToolGlob(patterns []string, toolName string) bool {
	if len(patterns) == 0 || toolName == "" {
		return false
	}
	for _, pat := range patterns {
		if matchModelGlob(pat, toolName) {
			return true
		}
	}
	return false
}

func firstBoundedString(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func extractTextFromContentValue(v any, maxBytes int) string {
	if v == nil || maxBytes <= 0 {
		return ""
	}
	switch val := v.(type) {
	case string:
		return firstBoundedString(strings.TrimSpace(val), maxBytes)
	case []any:
		var b strings.Builder
		for _, item := range val {
			if b.Len() >= maxBytes {
				break
			}
			switch elem := item.(type) {
			case string:
				if t := strings.TrimSpace(elem); t != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(firstBoundedString(t, maxBytes-b.Len()))
				}
			case map[string]any:
				partType, _ := elem["type"].(string)
				// Skip tool_result / binary blobs so file reads never pollute query scoring.
				if partType == "tool_result" || partType == "tool_use" || partType == "image" || partType == "image_url" {
					continue
				}
				if txt, ok := elem["text"].(string); ok {
					if t := strings.TrimSpace(txt); t != "" {
						if b.Len() > 0 {
							b.WriteByte('\n')
						}
						b.WriteString(firstBoundedString(t, maxBytes-b.Len()))
					}
				}
			}
		}
		return b.String()
	case map[string]any:
		if parts, ok := val["parts"].([]any); ok {
			return extractTextFromContentValue(parts, maxBytes)
		}
		if txt, ok := val["text"].(string); ok {
			return firstBoundedString(strings.TrimSpace(txt), maxBytes)
		}
	}
	return ""
}

func extractMCPSystemAndFirstUser(proto string, payload map[string]any) (sysExcerpt, firstUserExcerpt string) {
	switch proto {
	case "anthropic":
		sysExcerpt = extractTextFromContentValue(payload["system"], maxMCPSessionExcerptBytes)
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if role, _ := mm["role"].(string); role == "user" {
					if txt := extractTextFromContentValue(mm["content"], maxMCPSessionExcerptBytes); txt != "" {
						firstUserExcerpt = txt
						break
					}
				}
			}
		}
	case "responses":
		sysExcerpt = extractTextFromContentValue(payload["instructions"], maxMCPSessionExcerptBytes)
		switch inp := payload["input"].(type) {
		case string:
			firstUserExcerpt = firstBoundedString(strings.TrimSpace(inp), maxMCPSessionExcerptBytes)
		case []any:
			for _, raw := range inp {
				im, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := im["role"].(string)
				if sysExcerpt == "" && (role == "system" || role == "developer") {
					sysExcerpt = extractTextFromContentValue(im["content"], maxMCPSessionExcerptBytes)
					continue
				}
				if firstUserExcerpt == "" && role == "user" {
					if txt := extractTextFromContentValue(im["content"], maxMCPSessionExcerptBytes); txt != "" {
						firstUserExcerpt = txt
					}
				}
				if sysExcerpt != "" && firstUserExcerpt != "" {
					break
				}
			}
		}
	case "gemini":
		if sys, ok := payload["systemInstruction"]; ok && sys != nil {
			sysExcerpt = extractTextFromContentValue(sys, maxMCPSessionExcerptBytes)
		} else if sys, ok := payload["system_instruction"]; ok && sys != nil {
			sysExcerpt = extractTextFromContentValue(sys, maxMCPSessionExcerptBytes)
		}
		if contents, ok := payload["contents"].([]any); ok {
			for _, raw := range contents {
				cm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := cm["role"].(string)
				if role == "" || role == "user" {
					if txt := extractGeminiPartsText(cm["parts"], maxMCPSessionExcerptBytes); txt != "" {
						firstUserExcerpt = txt
						break
					}
				}
			}
		}
	default: // openai chat
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := mm["role"].(string)
				if sysExcerpt == "" && (role == "system" || role == "developer") {
					sysExcerpt = extractTextFromContentValue(mm["content"], maxMCPSessionExcerptBytes)
					continue
				}
				if firstUserExcerpt == "" && role == "user" {
					if txt := extractTextFromContentValue(mm["content"], maxMCPSessionExcerptBytes); txt != "" {
						firstUserExcerpt = txt
					}
				}
				if sysExcerpt != "" && firstUserExcerpt != "" {
					break
				}
			}
		}
	}
	return sysExcerpt, firstUserExcerpt
}

func extractGeminiPartsText(rawParts any, maxBytes int) string {
	parts, ok := rawParts.([]any)
	if !ok || len(parts) == 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	for _, rawPart := range parts {
		if b.Len() >= maxBytes {
			break
		}
		pm, ok := rawPart.(map[string]any)
		if !ok {
			continue
		}
		// Skip functionCall / functionResponse payloads.
		if pm["functionCall"] != nil || pm["function_call"] != nil || pm["functionResponse"] != nil || pm["function_response"] != nil {
			continue
		}
		if txt, ok := pm["text"].(string); ok {
			if t := strings.TrimSpace(txt); t != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(firstBoundedString(t, maxBytes-b.Len()))
			}
		}
	}
	return b.String()
}

func computeMCPMonotonicSessionKey(proto string, payload map[string]any, dryRun bool) (mcpMonotonicSessionKey, bool) {
	sysExcerpt, firstUserExcerpt := extractMCPSystemAndFirstUser(proto, payload)
	if sysExcerpt == "" && firstUserExcerpt == "" {
		return mcpMonotonicSessionKey{}, false
	}
	h := sha256.New()
	_, _ = h.Write([]byte(proto))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(sysExcerpt))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(firstUserExcerpt))
	var sum [32]byte
	h.Sum(sum[:0])
	return mcpMonotonicSessionKey{hash: sum, dryRun: dryRun}, true
}

func extractMCPQueryTexts(proto string, payload map[string]any) (recentText string, earlierText string) {
	var userTexts []string
	appendUser := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			userTexts = append(userTexts, s)
		}
	}
	switch proto {
	case "anthropic":
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if role, _ := mm["role"].(string); role == "user" {
					appendUser(extractTextFromContentValue(mm["content"], maxMCPQueryExcerptBytes))
				}
			}
		}
	case "responses":
		switch inp := payload["input"].(type) {
		case string:
			appendUser(firstBoundedString(inp, maxMCPQueryExcerptBytes))
		case []any:
			for _, raw := range inp {
				im, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if role, _ := im["role"].(string); role == "user" {
					appendUser(extractTextFromContentValue(im["content"], maxMCPQueryExcerptBytes))
				}
			}
		}
	case "gemini":
		if contents, ok := payload["contents"].([]any); ok {
			for _, raw := range contents {
				cm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := cm["role"].(string)
				if role == "" || role == "user" {
					appendUser(extractGeminiPartsText(cm["parts"], maxMCPQueryExcerptBytes))
				}
			}
		}
	default: // openai chat
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if role, _ := mm["role"].(string); role == "user" {
					appendUser(extractTextFromContentValue(mm["content"], maxMCPQueryExcerptBytes))
				}
			}
		}
	}
	if len(userTexts) == 0 {
		return "", ""
	}
	recentText = firstBoundedString(userTexts[len(userTexts)-1], maxMCPQueryExcerptBytes)
	if len(userTexts) > 1 {
		var b strings.Builder
		// Collect recent prior user turns backwards up to budget.
		for i := len(userTexts) - 2; i >= 0 && b.Len() < maxMCPQueryExcerptBytes; i-- {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(firstBoundedString(userTexts[i], maxMCPQueryExcerptBytes-b.Len()))
		}
		earlierText = b.String()
	}
	return recentText, earlierText
}

func collectCalledAndPinnedTools(proto string, payload map[string]any) (calledTools map[string]struct{}, calledServers map[string]struct{}, requireAny bool) {
	calledTools = make(map[string]struct{}, 8)
	calledServers = make(map[string]struct{}, 4)
	addTool := func(name string) {
		if trimmed := strings.ToLower(strings.TrimSpace(name)); trimmed != "" {
			calledTools[trimmed] = struct{}{}
		}
	}
	addServer := func(label string) {
		if strings.TrimSpace(label) != "" {
			calledServers[strings.ToLower(normalizeMCPServerLabel(label))] = struct{}{}
		}
	}

	switch proto {
	case "anthropic":
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				parts, ok := mm["content"].([]any)
				if !ok {
					continue
				}
				for _, rawPart := range parts {
					pm, ok := rawPart.(map[string]any)
					if !ok {
						continue
					}
					pt, _ := pm["type"].(string)
					if pt == "tool_use" || pt == "server_tool_use" || pt == "mcp_tool_use" {
						if name, ok := pm["name"].(string); ok {
							addTool(name)
						}
						if srv, ok := pm["server_name"].(string); ok {
							addServer(srv)
						}
					}
				}
			}
		}
	case "responses":
		if items, ok := payload["input"].([]any); ok {
			for _, raw := range items {
				im, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				it, _ := im["type"].(string)
				switch it {
				case "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output":
					if name, ok := im["name"].(string); ok {
						addTool(name)
					}
				case "mcp_call":
					if name, ok := im["name"].(string); ok {
						addTool(name)
					}
					if srv, ok := im["server_label"].(string); ok {
						addServer(srv)
					}
				}
			}
		}
	case "gemini":
		if contents, ok := payload["contents"].([]any); ok {
			for _, raw := range contents {
				cm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				parts, ok := cm["parts"].([]any)
				if !ok {
					continue
				}
				for _, rawPart := range parts {
					pm, ok := rawPart.(map[string]any)
					if !ok {
						continue
					}
					for _, key := range []string{"functionCall", "function_call", "functionResponse", "function_response"} {
						if fc, ok := pm[key].(map[string]any); ok {
							if name, ok := fc["name"].(string); ok {
								addTool(name)
							}
						}
					}
				}
			}
		}
	default: // openai chat
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := mm["role"].(string)
				switch role {
				case "assistant":
					if tcs, ok := mm["tool_calls"].([]any); ok {
						for _, rawTC := range tcs {
							tc, ok := rawTC.(map[string]any)
							if !ok {
								continue
							}
							if fn, ok := tc["function"].(map[string]any); ok {
								if name, ok := fn["name"].(string); ok {
									addTool(name)
								}
							} else if name, ok := tc["name"].(string); ok {
								addTool(name)
							}
						}
					}
					if fnCall, ok := mm["function_call"].(map[string]any); ok {
						if name, ok := fnCall["name"].(string); ok {
							addTool(name)
						}
					}
				case "tool", "function":
					if name, ok := mm["name"].(string); ok {
						addTool(name)
					}
				}
			}
		}
	}

	// Pin any tools explicitly forced by tool_choice / toolConfig so requests remain schema-valid.
	pinToolChoiceItem := func(m map[string]any) {
		if name, ok := m["name"].(string); ok {
			addTool(name)
		}
		if fn, ok := m["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok {
				addTool(name)
			}
		}
		if custom, ok := m["custom"].(map[string]any); ok {
			if name, ok := custom["name"].(string); ok {
				addTool(name)
			}
		}
		if srv, ok := m["server_label"].(string); ok {
			addServer(srv)
		}
	}
	if tc := payload["tool_choice"]; tc != nil {
		switch v := tc.(type) {
		case string:
			lv := strings.ToLower(strings.TrimSpace(v))
			if lv == "required" || lv == "any" {
				requireAny = true
			}
		case map[string]any:
			tType, _ := v["type"].(string)
			lt := strings.ToLower(strings.TrimSpace(tType))
			if lt == "any" || lt == "required" {
				requireAny = true
			}
			pinToolChoiceItem(v)
			if lt == "allowed_tools" {
				if mode, ok := v["mode"].(string); ok {
					lm := strings.ToLower(strings.TrimSpace(mode))
					if lm == "required" || lm == "any" {
						requireAny = true
					}
				}
				if allowed, ok := v["tools"].([]any); ok {
					for _, rawAllowed := range allowed {
						if am, ok := rawAllowed.(map[string]any); ok {
							pinToolChoiceItem(am)
						}
					}
				}
			}
		}
	}
	for _, cfgKey := range []string{"toolConfig", "tool_config"} {
		cfgMap, ok := payload[cfgKey].(map[string]any)
		if !ok {
			continue
		}
		for _, fcKey := range []string{"functionCallingConfig", "function_calling_config"} {
			fcMap, ok := cfgMap[fcKey].(map[string]any)
			if !ok {
				continue
			}
			if mode, ok := fcMap["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "ANY") {
				requireAny = true
			}
			for _, allowKey := range []string{"allowedFunctionNames", "allowed_function_names"} {
				if arr, ok := fcMap[allowKey].([]any); ok {
					for _, elem := range arr {
						if name, ok := elem.(string); ok {
							addTool(name)
						}
					}
				}
			}
		}
	}

	return calledTools, calledServers, requireAny
}

var mcpScorerStopWords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "with": {}, "from": {}, "this": {}, "that": {},
	"into": {}, "onto": {}, "over": {}, "under": {}, "about": {}, "have": {}, "will": {},
	"your": {}, "you": {}, "are": {}, "was": {}, "were": {}, "can": {}, "could": {},
	"should": {}, "would": {}, "please": {}, "help": {}, "want": {}, "need": {}, "make": {},
	"tool": {}, "tools": {}, "use": {}, "using": {}, "used": {}, "get": {}, "set": {},
	"run": {}, "list": {}, "read": {}, "write": {}, "file": {}, "files": {}, "data": {},
	"json": {}, "text": {}, "name": {}, "type": {}, "value": {}, "input": {}, "output": {},
	"string": {}, "object": {}, "array": {}, "boolean": {}, "number": {}, "true": {},
	"false": {}, "null": {}, "optional": {}, "required": {}, "default": {}, "return": {},
	"returns": {}, "parameter": {}, "parameters": {}, "argument": {}, "arguments": {},
	"error": {}, "result": {}, "results": {}, "response": {}, "request": {}, "path": {},
	"url": {}, "mcp": {}, "server": {}, "call": {}, "execute": {}, "check": {}, "show": {},
	"all": {}, "any": {}, "not": {}, "only": {}, "also": {}, "when": {}, "where": {},
	"what": {}, "which": {}, "how": {}, "new": {}, "current": {}, "given": {}, "specified": {},
}

type cjkDomainCue struct {
	cue    string
	tokens []string
}

var mcpCJKDomainCues = []cjkDomainCue{
	{"浏览器", []string{"browser", "playwright", "puppeteer", "page", "navigate"}},
	{"截图", []string{"screenshot", "browser", "playwright", "puppeteer"}},
	{"网页", []string{"browser", "page", "navigate", "playwright", "web"}},
	{"点击", []string{"click", "browser", "playwright"}},
	{"数据库", []string{"database", "sql", "postgres", "mysql", "sqlite", "query", "table"}},
	{"表结构", []string{"schema", "table", "database", "sql", "postgres"}},
	{"工单", []string{"issue", "ticket", "linear", "jira"}},
	{"看板", []string{"linear", "jira", "board", "issue", "sprint"}},
	{"频道", []string{"slack", "discord", "channel", "message"}},
	{"群聊", []string{"slack", "discord", "channel", "message"}},
	{"知识库", []string{"notion", "confluence", "wiki", "doc"}},
	{"设计稿", []string{"figma", "design"}},
	{"日历", []string{"calendar", "event", "meeting"}},
	{"日程", []string{"calendar", "event", "meeting"}},
	{"邮件", []string{"email", "mail", "gmail"}},
	{"仓库", []string{"github", "gitlab", "repo", "repository"}},
	{"合并请求", []string{"github", "gitlab", "pull", "merge"}},
}

func addNormalizedToken(dst map[string]struct{}, raw string, minLen int) {
	if len(raw) < minLen {
		return
	}
	if _, stop := mcpScorerStopWords[raw]; stop {
		return
	}
	dst[raw] = struct{}{}
	// Lightweight English suffix normalization (zero allocations beyond short slice).
	if len(raw) >= 5 {
		if strings.HasSuffix(raw, "ies") && len(raw) >= 6 {
			stem := raw[:len(raw)-3] + "y"
			if _, stop := mcpScorerStopWords[stem]; !stop {
				dst[stem] = struct{}{}
			}
		} else if strings.HasSuffix(raw, "es") && len(raw) >= 5 {
			stem := raw[:len(raw)-2]
			if _, stop := mcpScorerStopWords[stem]; !stop {
				dst[stem] = struct{}{}
			}
		} else if strings.HasSuffix(raw, "s") && !strings.HasSuffix(raw, "ss") {
			stem := raw[:len(raw)-1]
			if _, stop := mcpScorerStopWords[stem]; !stop {
				dst[stem] = struct{}{}
			}
		} else if strings.HasSuffix(raw, "ing") && len(raw) >= 7 {
			stem := raw[:len(raw)-3]
			if _, stop := mcpScorerStopWords[stem]; !stop {
				dst[stem] = struct{}{}
			}
		} else if strings.HasSuffix(raw, "ed") && len(raw) >= 6 {
			stem := raw[:len(raw)-2]
			if _, stop := mcpScorerStopWords[stem]; !stop {
				dst[stem] = struct{}{}
			}
		}
	}
}

// tokenizeASCIIIdentifiers splits s on delimiters and camelCase boundaries, inserting
// both full lowercased words (so brand names like "GitHub" -> "github" match directly)
// and camelCase sub-tokens (so "listIssues" -> "list", "issue") into dst.
func tokenizeASCIIIdentifiers(dst map[string]struct{}, s string, minLen int, includeCJKCues bool) {
	if s == "" {
		return
	}
	var segBuf [64]byte
	var wordBuf [64]byte
	segN := 0
	wordN := 0
	flushSeg := func() {
		if segN >= minLen {
			addNormalizedToken(dst, string(segBuf[:segN]), minLen)
		}
		segN = 0
	}
	flushWord := func() {
		flushSeg()
		if wordN >= minLen {
			addNormalizedToken(dst, string(wordBuf[:wordN]), minLen)
		}
		wordN = 0
	}
	var prev byte
	hasNonASCII := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			hasNonASCII = true
			flushWord()
			prev = 0
			continue
		}
		isUpper := c >= 'A' && c <= 'Z'
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isUpper && !isLower && !isDigit {
			flushWord()
			prev = 0
			continue
		}
		// Split camelCase boundary (e.g. "listIssues" -> "list", "issues"; "GitHub" also emits "github").
		if isUpper && prev >= 'a' && prev <= 'z' && segN > 0 {
			flushSeg()
		}
		if isUpper {
			c = c - 'A' + 'a'
		}
		if segN < len(segBuf) {
			segBuf[segN] = c
			segN++
		}
		if wordN < len(wordBuf) {
			wordBuf[wordN] = c
			wordN++
		}
		prev = s[i]
	}
	flushWord()

	if includeCJKCues && hasNonASCII {
		for _, entry := range mcpCJKDomainCues {
			if strings.Contains(s, entry.cue) {
				for _, tok := range entry.tokens {
					dst[tok] = struct{}{}
				}
			}
		}
	}
}

func mcpServerShortName(serverLower string) string {
	return strings.TrimPrefix(serverLower, "mcp__")
}

func mcpToolLocalName(serverLower, toolName string) string {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if strings.HasPrefix(lower, serverLower+"__") {
		return toolName[len(serverLower)+2:]
	}
	if strings.HasPrefix(lower, serverLower+".") {
		return toolName[len(serverLower)+1:]
	}
	return toolName
}

func scoreMCPServerGroup(srv *mcpServerGroup, cands []mcpToolCandidate, recentTokens, allTokens map[string]struct{}) int {
	if len(allTokens) == 0 {
		return 0
	}
	score := 0
	shortName := mcpServerShortName(srv.serverLower)

	// 1. Direct namespace match (strongest signal).
	if shortName != "" {
		if _, ok := recentTokens[shortName]; ok {
			score += 150
		} else if _, ok := allTokens[shortName]; ok {
			score += 100
		}
		nsToks := make(map[string]struct{}, 4)
		tokenizeASCIIIdentifiers(nsToks, shortName, 3, false)
		for tok := range nsToks {
			if tok == shortName {
				continue
			}
			if _, ok := recentTokens[tok]; ok {
				score += 60
			} else if _, ok := allTokens[tok]; ok {
				score += 40
			}
		}
	}

	// 2. Local tool-name token overlap (deduplicated across server, capped to avoid huge-server bias).
	toolNameHits := make(map[string]struct{}, 8)
	toolNameScore := 0
	descHits := make(map[string]struct{}, 8)
	descScore := 0
	for _, ci := range srv.candIndices {
		c := &cands[ci]
		if c.name != "" && len(toolNameHits) < 8 {
			localName := mcpToolLocalName(srv.serverLower, c.name)
			tToks := make(map[string]struct{}, 8)
			tokenizeASCIIIdentifiers(tToks, localName, 3, false)
			for tok := range tToks {
				if _, seen := toolNameHits[tok]; seen {
					continue
				}
				if _, ok := recentTokens[tok]; ok {
					toolNameHits[tok] = struct{}{}
					toolNameScore += 25
				} else if _, ok := allTokens[tok]; ok {
					toolNameHits[tok] = struct{}{}
					toolNameScore += 15
				}
				if len(toolNameHits) >= 8 {
					break
				}
			}
		}
		if len(c.allowedToolNames) > 0 && len(toolNameHits) < 8 {
			for _, tn := range c.allowedToolNames {
				tToks := make(map[string]struct{}, 4)
				tokenizeASCIIIdentifiers(tToks, tn, 3, false)
				for tok := range tToks {
					if _, seen := toolNameHits[tok]; seen {
						continue
					}
					if _, ok := recentTokens[tok]; ok {
						toolNameHits[tok] = struct{}{}
						toolNameScore += 25
					} else if _, ok := allTokens[tok]; ok {
						toolNameHits[tok] = struct{}{}
						toolNameScore += 15
					}
					if len(toolNameHits) >= 8 {
						break
					}
				}
			}
		}
		if c.description != "" && len(descHits) < 6 {
			dToks := make(map[string]struct{}, 16)
			tokenizeASCIIIdentifiers(dToks, c.description, 4, false)
			for tok := range dToks {
				if _, seen := descHits[tok]; seen {
					continue
				}
				if _, ok := recentTokens[tok]; ok {
					descHits[tok] = struct{}{}
					descScore += 6
				} else if _, ok := allTokens[tok]; ok {
					descHits[tok] = struct{}{}
					descScore += 4
				}
				if len(descHits) >= 6 {
					break
				}
			}
		}
	}

	return score + toolNameScore + descScore
}

func scoreMCPIndividualTool(c *mcpToolCandidate, recentTokens, allTokens map[string]struct{}) int {
	score := 0
	if c.name != "" {
		localName := mcpToolLocalName(c.serverLower, c.name)
		tToks := make(map[string]struct{}, 8)
		tokenizeASCIIIdentifiers(tToks, localName, 3, false)
		for tok := range tToks {
			if _, ok := recentTokens[tok]; ok {
				score += 25
			} else if _, ok := allTokens[tok]; ok {
				score += 15
			}
		}
	}
	if c.description != "" {
		dToks := make(map[string]struct{}, 16)
		tokenizeASCIIIdentifiers(dToks, c.description, 4, false)
		hits := 0
		for tok := range dToks {
			if _, ok := recentTokens[tok]; ok {
				score += 6
				hits++
			} else if _, ok := allTokens[tok]; ok {
				score += 4
				hits++
			}
			if hits >= 6 {
				break
			}
		}
	}
	return score
}

func filterResponsesMCPAllowedTools(toolMap map[string]any, server string, blockedTools []string, calledTools map[string]struct{}) (updated map[string]any, droppedCount int, dropEntireTool bool) {
	rawAllowed, exists := toolMap["allowed_tools"]
	if !exists || rawAllowed == nil || len(blockedTools) == 0 {
		return nil, 0, false
	}
	filterSlice := func(arr []any) ([]any, int) {
		kept := make([]any, 0, len(arr))
		dropped := 0
		for _, elem := range arr {
			name, ok := elem.(string)
			if !ok {
				kept = append(kept, elem)
				continue
			}
			trimmed := strings.TrimSpace(name)
			if trimmed == "" {
				kept = append(kept, elem)
				continue
			}
			low := strings.ToLower(trimmed)
			if _, called := calledTools[low]; called {
				kept = append(kept, elem)
				continue
			}
			prefixed := server + "__" + trimmed
			if _, called := calledTools[strings.ToLower(prefixed)]; called {
				kept = append(kept, elem)
				continue
			}
			if matchesAnyMCPToolGlob(blockedTools, trimmed) || matchesAnyMCPToolGlob(blockedTools, prefixed) {
				dropped++
				continue
			}
			kept = append(kept, elem)
		}
		return kept, dropped
	}

	switch v := rawAllowed.(type) {
	case []any:
		kept, dropped := filterSlice(v)
		if dropped == 0 {
			return nil, 0, false
		}
		if len(kept) == 0 {
			return nil, dropped, true
		}
		cloned := make(map[string]any, len(toolMap))
		for k, val := range toolMap {
			cloned[k] = val
		}
		cloned["allowed_tools"] = kept
		return cloned, dropped, false
	case map[string]any:
		arr, ok := v["tool_names"].([]any)
		if !ok {
			return nil, 0, false
		}
		kept, dropped := filterSlice(arr)
		if dropped == 0 {
			return nil, 0, false
		}
		if len(kept) == 0 {
			return nil, dropped, true
		}
		clonedAllowed := make(map[string]any, len(v))
		for k, val := range v {
			clonedAllowed[k] = val
		}
		clonedAllowed["tool_names"] = kept
		cloned := make(map[string]any, len(toolMap))
		for k, val := range toolMap {
			cloned[k] = val
		}
		cloned["allowed_tools"] = clonedAllowed
		return cloned, dropped, false
	}
	return nil, 0, false
}

// applyMCPToolFilter applies Layer 1 explicit block/allow rules and Layer 2 opt-in
// dynamic injection ("monotonic" or "per_turn") across OpenAI Chat, OpenAI Responses,
// Anthropic, and Gemini payloads while strictly enforcing cache_control prefix protection
// and history-called tool exemption.
func applyMCPToolFilter(
	ctx context.Context,
	payload map[string]any,
	adapterProtocol string,
	policy MCPToolPolicy,
	skipCacheControl bool,
	encoding string,
	dryRun bool,
	knownBeforeTok int,
) mcpToolFilterResult {
	var res mcpToolFilterResult
	if payload == nil || (ctx != nil && ctx.Err() != nil) {
		return res
	}
	normPol := normalizeMCPToolPolicyForAPI(policy)
	if !isMCPToolPolicyActive(normPol) {
		return res
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return res
	}
	// Cache-prefix guard #1: whole-tools protection (prompt_cache_key, cachedContent,
	// top-level cache_control, or system/messages cache_control breakpoints).
	if isToolSchemaCacheProtected(adapterProtocol, payload, skipCacheControl) {
		return res
	}
	// Cache-prefix guard #2: per-tool cache_control breakpoint inside tools[].
	lastCachedIdx := -1
	if skipCacheControl {
		lastCachedIdx = lastCachedToolIndex(tools)
	}
	if lastCachedIdx >= len(tools)-1 {
		return res
	}

	proto := normalizeXRayProtocol(adapterProtocol, payload)
	calledTools, calledServers, requireAnyTool := collectCalledAndPinnedTools(proto, payload)

	blockedServers := make(map[string]struct{}, len(normPol.BlockedServers))
	for _, s := range normPol.BlockedServers {
		if low := strings.ToLower(strings.TrimSpace(s)); low != "" && low != "builtin" {
			blockedServers[low] = struct{}{}
		}
	}
	allowedServers := make(map[string]struct{}, len(normPol.AllowedServers))
	for _, s := range normPol.AllowedServers {
		if low := strings.ToLower(strings.TrimSpace(s)); low != "" {
			allowedServers[low] = struct{}{}
		}
	}
	blockedTools := normPol.BlockedTools

	// Flatten unprotected tools[lastCachedIdx+1:] into inspectable candidates.
	cands := make([]mcpToolCandidate, 0, len(tools)-(lastCachedIdx+1))
	hasGeminiDeclContainers := false
	for i := lastCachedIdx + 1; i < len(tools); i++ {
		rawTool := tools[i]
		tm, ok := rawTool.(map[string]any)
		if !ok || tm == nil {
			cands = append(cands, mcpToolCandidate{
				topIdx: i, declIdx: -1, raw: rawTool,
				server: "builtin", serverLower: "builtin", isBuiltin: true, isPinned: true,
			})
			continue
		}

		// 1. OpenAI Chat: {"type": "function", "function": {"name": "...", "description": "..."}}
		if fnMap, ok := tm["function"].(map[string]any); ok && fnMap != nil {
			name, _ := fnMap["name"].(string)
			name = strings.TrimSpace(name)
			desc, _ := fnMap["description"].(string)
			srv := classifyXRayToolServer(name)
			cands = append(cands, makeToolCandidate(i, "", -1, rawTool, name, srv, desc, false, nil, calledTools, calledServers, allowedServers))
			continue
		}

		// 2. OpenAI Responses hosted MCP tool: {"type": "mcp", "server_label": "...", "allowed_tools": [...]}
		if toolType, _ := tm["type"].(string); strings.EqualFold(toolType, "mcp") {
			serverLabel, _ := tm["server_label"].(string)
			srv := normalizeMCPServerLabel(serverLabel)
			allowedNames := extractAllowedMCPToolNames(tm["allowed_tools"])
			desc, _ := tm["server_description"].(string)
			cands = append(cands, makeToolCandidate(i, "", -1, rawTool, "", srv, desc, true, allowedNames, calledTools, calledServers, allowedServers))
			continue
		}

		// 3. Gemini functionDeclarations / function_declarations nested inside tools[i].
		matchedGemini := false
		for _, declKey := range functionDeclListKeys {
			if decls, ok := tm[declKey].([]any); ok && len(decls) > 0 {
				matchedGemini = true
				hasGeminiDeclContainers = true
				for j, rawDecl := range decls {
					dm, ok := rawDecl.(map[string]any)
					if !ok || dm == nil {
						cands = append(cands, mcpToolCandidate{
							topIdx: i, declKey: declKey, declIdx: j, raw: rawDecl,
							server: "builtin", serverLower: "builtin", isBuiltin: true, isPinned: true,
						})
						continue
					}
					name, _ := dm["name"].(string)
					name = strings.TrimSpace(name)
					desc, _ := dm["description"].(string)
					srv := classifyXRayToolServer(name)
					cands = append(cands, makeToolCandidate(i, declKey, j, rawDecl, name, srv, desc, false, nil, calledTools, calledServers, allowedServers))
				}
			}
		}
		if matchedGemini {
			continue
		}

		// 4. Anthropic / OpenAI Responses flat function tool: {"name": "...", "description": "..."}
		if name, _ := tm["name"].(string); strings.TrimSpace(name) != "" {
			name = strings.TrimSpace(name)
			desc, _ := tm["description"].(string)
			srv := classifyXRayToolServer(name)
			cands = append(cands, makeToolCandidate(i, "", -1, rawTool, name, srv, desc, false, nil, calledTools, calledServers, allowedServers))
			continue
		}

		// 5. Builtin hosted tool (e.g. web_search, local_shell, googleSearch, code_interpreter).
		cands = append(cands, mcpToolCandidate{
			topIdx: i, declIdx: -1, raw: rawTool,
			server: "builtin", serverLower: "builtin", isBuiltin: true, isPinned: true,
		})
	}

	deferredServersSet := make(map[string]struct{}, 4)
	recordDeferred := func(server string) {
		if server != "" && !strings.EqualFold(server, "builtin") {
			deferredServersSet[server] = struct{}{}
		}
	}

	// ==================== Layer 1: Explicit Block / Allow Rules ====================
	for i := range cands {
		c := &cands[i]
		if c.isCalled || c.isBuiltin {
			continue
		}
		if !c.isAllowedServer {
			if _, blocked := blockedServers[c.serverLower]; blocked {
				c.dropped = true
				recordDeferred(c.server)
				continue
			}
		}
		if c.isMCPHosted && len(blockedTools) > 0 {
			if tm, ok := c.raw.(map[string]any); ok {
				updated, droppedN, dropAll := filterResponsesMCPAllowedTools(tm, c.server, blockedTools, calledTools)
				if dropAll {
					c.dropped = true
					recordDeferred(c.server)
					continue
				}
				if droppedN > 0 && updated != nil {
					c.updatedHostedTool = updated
					c.partialDropCount = droppedN
					recordDeferred(c.server)
				}
			}
		} else if c.name != "" && matchesAnyMCPToolGlob(blockedTools, c.name) {
			c.dropped = true
			recordDeferred(c.server)
		}
	}

	// ==================== Layer 2: Opt-In Dynamic Tool Injection ====================
	res.Mode = "static"
	monotonicOrderActive := false
	if normPol.DynamicMode == mcpDynamicModeMonotonic || normPol.DynamicMode == mcpDynamicModePerTurn {
		res.Mode = normPol.DynamicMode
		maxDyn := normPol.MaxDynamicTools
		if maxDyn <= 0 {
			maxDyn = defaultMaxDynamicMCPTools
		}

		// Group surviving unpinned MCP candidates by server namespace.
		serverMap := make(map[string]*mcpServerGroup, 8)
		serverList := make([]*mcpServerGroup, 0, 8)
		for i := range cands {
			c := &cands[i]
			if c.dropped || c.isPinned {
				continue
			}
			grp := serverMap[c.serverLower]
			if grp == nil {
				grp = &mcpServerGroup{
					server:       c.server,
					serverLower:  c.serverLower,
					firstOrigIdx: i,
				}
				serverMap[c.serverLower] = grp
				serverList = append(serverList, grp)
			}
			grp.candIndices = append(grp.candIndices, i)
		}

		// Score servers deterministically against user messages & recent turn text.
		recentText, earlierText := extractMCPQueryTexts(proto, payload)
		recentTokens := make(map[string]struct{}, 32)
		allTokens := make(map[string]struct{}, 64)
		tokenizeASCIIIdentifiers(recentTokens, recentText, 2, true)
		for tok := range recentTokens {
			allTokens[tok] = struct{}{}
		}
		tokenizeASCIIIdentifiers(allTokens, earlierText, 2, true)

		matchedServers := make([]*mcpServerGroup, 0, len(serverList))
		for _, grp := range serverList {
			grp.score = scoreMCPServerGroup(grp, cands, recentTokens, allTokens)
			if grp.score >= minMCPServerActivationScore {
				matchedServers = append(matchedServers, grp)
			}
		}
		sort.Slice(matchedServers, func(i, j int) bool {
			if matchedServers[i].score != matchedServers[j].score {
				return matchedServers[i].score > matchedServers[j].score
			}
			if matchedServers[i].firstOrigIdx != matchedServers[j].firstOrigIdx {
				return matchedServers[i].firstOrigIdx < matchedServers[j].firstOrigIdx
			}
			return matchedServers[i].serverLower < matchedServers[j].serverLower
		})

		if normPol.DynamicMode == mcpDynamicModeMonotonic {
			sessKey, hasSessKey := computeMCPMonotonicSessionKey(proto, payload, dryRun)
			mcpMonotonicSessionMu.Lock()
			var sess *mcpMonotonicSession
			if hasSessKey {
				if existing, hit := mcpMonotonicSessionCache.Get(sessKey); hit && existing != nil {
					sess = existing
				} else {
					sess = &mcpMonotonicSession{
						activatedServers: make(map[string]struct{}, 8),
						toolOrder:        make(map[string]int, 24),
					}
				}
			} else {
				sess = &mcpMonotonicSession{
					activatedServers: make(map[string]struct{}, 8),
					toolOrder:        make(map[string]int, 24),
				}
			}

			// Keep prior activation order stable for any called MCP tools too.
			for i := range cands {
				c := &cands[i]
				if c.dropped || c.isBuiltin || c.isAllowedServer {
					continue
				}
				if c.isCalled {
					c.activationOrder = sess.activateTool(c.identityKey())
				}
			}

			// Step 2a: Retain ALL previously activated unpinned tools first (strictly monotonic: NEVER shrink!).
			selected := make(map[int]bool, maxDyn)
			usedDyn := 0
			for i := range cands {
				c := &cands[i]
				if c.dropped || c.isPinned {
					continue
				}
				idKey := c.identityKey()
				if ord, wasActive := sess.toolOrder[idKey]; wasActive {
					selected[i] = true
					c.activationOrder = ord
					usedDyn++
				} else if _, srvActive := sess.activatedServers[c.serverLower]; srvActive && usedDyn < maxDyn {
					selected[i] = true
					c.activationOrder = sess.activateTool(idKey)
					usedDyn++
				}
			}

			// Step 2b: Union newly matched servers up to maxDyn (append-only activationOrder).
			for _, grp := range matchedServers {
				if usedDyn >= maxDyn {
					break
				}
				unactivated := make([]int, 0, len(grp.candIndices))
				for _, ci := range grp.candIndices {
					if !selected[ci] {
						unactivated = append(unactivated, ci)
					}
				}
				if len(unactivated) == 0 {
					sess.activateServer(grp.serverLower)
					continue
				}
				rem := maxDyn - usedDyn
				if len(unactivated) <= rem {
					for _, ci := range unactivated {
						selected[ci] = true
						cands[ci].activationOrder = sess.activateTool(cands[ci].identityKey())
						usedDyn++
					}
					sess.activateServer(grp.serverLower)
				} else {
					ranked := rankCandidateIndicesByRelevance(unactivated, cands, recentTokens, allTokens)
					for _, ci := range ranked[:rem] {
						selected[ci] = true
						cands[ci].activationOrder = sess.activateTool(cands[ci].identityKey())
						usedDyn++
					}
				}
			}

			if hasSessKey {
				mcpMonotonicSessionCache.Put(sessKey, sess, mcpMonotonicSessionTTL)
			}
			hadAnyActivation := len(sess.toolOrder) > 0
			mcpMonotonicSessionMu.Unlock()

			monotonicOrderActive = hadAnyActivation
			for i := range cands {
				c := &cands[i]
				if c.dropped || c.isPinned {
					continue
				}
				if !selected[i] {
					c.dropped = true
					recordDeferred(c.server)
				}
			}
		} else {
			// "per_turn" mode: select ONLY top-scoring servers for this turn up to maxDyn.
			selected := make(map[int]bool, maxDyn)
			usedDyn := 0
			for _, grp := range matchedServers {
				if usedDyn >= maxDyn {
					break
				}
				rem := maxDyn - usedDyn
				if len(grp.candIndices) <= rem {
					for _, ci := range grp.candIndices {
						selected[ci] = true
						usedDyn++
					}
				} else {
					ranked := rankCandidateIndicesByRelevance(grp.candIndices, cands, recentTokens, allTokens)
					for _, ci := range ranked[:rem] {
						selected[ci] = true
						usedDyn++
					}
				}
			}
			for i := range cands {
				c := &cands[i]
				if c.dropped || c.isPinned {
					continue
				}
				if !selected[i] {
					c.dropped = true
					recordDeferred(c.server)
				}
			}
		}
	}

	// Count drops & kept tools.
	filteredCount := 0
	keptUnprotectedCount := 0
	for i := range cands {
		if cands[i].dropped {
			if cands[i].isMCPHosted && len(cands[i].allowedToolNames) > 0 {
				filteredCount += len(cands[i].allowedToolNames)
			} else {
				filteredCount++
			}
		} else {
			keptUnprotectedCount++
			filteredCount += cands[i].partialDropCount
		}
	}
	protectedCount := lastCachedIdx + 1
	totalKeptCount := protectedCount + keptUnprotectedCount

	// Never leave an empty tool list when tool_choice explicitly requires a tool call.
	if requireAnyTool && totalKeptCount == 0 {
		return res
	}

	// Build updated tools slice (checking whether monotonic ordering changed tool order even if filteredCount == 0).
	newTools, orderChanged := buildFilteredToolsSlice(tools, lastCachedIdx, cands, hasGeminiDeclContainers, monotonicOrderActive)
	if filteredCount == 0 && !orderChanged {
		return res
	}

	beforeTok := knownBeforeTok
	if beforeTok <= 0 {
		beforeTok = measureRawToolSliceTokensContext(ctx, tools, encoding)
	}

	if len(newTools) == 0 {
		delete(payload, "tools")
		// Avoid upstream HTTP 400 when tool_choice / parallel_tool_calls / Gemini toolConfig
		// remain in the payload after all tools were pruned.
		delete(payload, "parallel_tool_calls")
		switch tc := payload["tool_choice"].(type) {
		case string:
			ltc := strings.ToLower(strings.TrimSpace(tc))
			if ltc == "auto" || ltc == "none" {
				delete(payload, "tool_choice")
			}
		case map[string]any:
			tType, _ := tc["type"].(string)
			lt := strings.ToLower(strings.TrimSpace(tType))
			if lt == "auto" || lt == "none" {
				delete(payload, "tool_choice")
			} else if lt == "allowed_tools" {
				mode, _ := tc["mode"].(string)
				lm := strings.ToLower(strings.TrimSpace(mode))
				if lm == "" || lm == "auto" || lm == "none" {
					delete(payload, "tool_choice")
				}
			}
		}
		for _, cfgKey := range []string{"toolConfig", "tool_config"} {
			cfgMap, ok := payload[cfgKey].(map[string]any)
			if !ok || cfgMap == nil {
				continue
			}
			var stripKeys []string
			for _, fcKey := range []string{"functionCallingConfig", "function_calling_config"} {
				fcMap, ok := cfgMap[fcKey].(map[string]any)
				if !ok || fcMap == nil {
					continue
				}
				if mode, ok := fcMap["mode"].(string); ok {
					lm := strings.ToUpper(strings.TrimSpace(mode))
					if lm == "AUTO" || lm == "NONE" {
						stripKeys = append(stripKeys, fcKey)
					}
				}
			}
			if len(stripKeys) == 0 {
				continue
			}
			if len(stripKeys) == len(cfgMap) {
				delete(payload, cfgKey)
			} else {
				cloned := make(map[string]any, len(cfgMap)-len(stripKeys))
				for k, v := range cfgMap {
					skip := false
					for _, sk := range stripKeys {
						if k == sk {
							skip = true
							break
						}
					}
					if !skip {
						cloned[k] = v
					}
				}
				if len(cloned) == 0 {
					delete(payload, cfgKey)
				} else {
					payload[cfgKey] = cloned
				}
			}
		}
	} else {
		payload["tools"] = newTools
	}

	afterTok := measureRawToolsTokensContext(ctx, payload, encoding)
	savedTok := 0
	if filteredCount > 0 && beforeTok > afterTok {
		savedTok = beforeTok - afterTok
	}

	var deferredServers []string
	if len(deferredServersSet) > 0 {
		deferredServers = make([]string, 0, len(deferredServersSet))
		for srv := range deferredServersSet {
			deferredServers = append(deferredServers, srv)
		}
		sort.Strings(deferredServers)
	}

	res.Changed = true
	res.FilteredCount = filteredCount
	res.KeptCount = totalKeptCount
	res.DeferredServers = deferredServers
	res.TokensOrig = beforeTok
	res.TokensAfter = afterTok
	res.TokensSaved = savedTok
	return res
}

func makeToolCandidate(
	topIdx int,
	declKey string,
	declIdx int,
	raw any,
	name string,
	server string,
	desc string,
	isMCPHosted bool,
	allowedToolNames []string,
	calledTools map[string]struct{},
	calledServers map[string]struct{},
	allowedServers map[string]struct{},
) mcpToolCandidate {
	nameLower := strings.ToLower(name)
	serverLower := strings.ToLower(server)
	isBuiltin := serverLower == "builtin"
	_, isAllowed := allowedServers[serverLower]
	isCalled := false
	if nameLower != "" {
		_, isCalled = calledTools[nameLower]
	}
	if !isCalled && isMCPHosted {
		if _, srvCalled := calledServers[serverLower]; srvCalled {
			isCalled = true
		} else {
			for _, tn := range allowedToolNames {
				low := strings.ToLower(tn)
				if _, ok := calledTools[low]; ok {
					isCalled = true
					break
				}
				if _, ok := calledTools[serverLower+"__"+low]; ok {
					isCalled = true
					break
				}
			}
		}
	}
	return mcpToolCandidate{
		topIdx:           topIdx,
		declKey:          declKey,
		declIdx:          declIdx,
		raw:              raw,
		name:             name,
		nameLower:        nameLower,
		server:           server,
		serverLower:      serverLower,
		description:      firstBoundedString(desc, maxMCPDescScoreBytes),
		isMCPHosted:      isMCPHosted,
		allowedToolNames: allowedToolNames,
		isCalled:         isCalled,
		isAllowedServer:  isAllowed,
		isBuiltin:        isBuiltin,
		isPinned:         isBuiltin || isCalled || isAllowed,
	}
}

func rankCandidateIndicesByRelevance(indices []int, cands []mcpToolCandidate, recentTokens, allTokens map[string]struct{}) []int {
	type scored struct {
		idx   int
		score int
	}
	items := make([]scored, len(indices))
	for i, ci := range indices {
		items[i] = scored{
			idx:   ci,
			score: scoreMCPIndividualTool(&cands[ci], recentTokens, allTokens),
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return items[i].idx < items[j].idx
	})
	out := make([]int, len(items))
	for i, it := range items {
		out[i] = it.idx
	}
	return out
}

func sortCandidatesMonotonic(indices []int, cands []mcpToolCandidate) bool {
	if len(indices) <= 1 {
		return false
	}
	origOrder := append([]int(nil), indices...)
	sort.SliceStable(indices, func(i, j int) bool {
		a := &cands[indices[i]]
		b := &cands[indices[j]]
		aStatic := a.isBuiltin || a.isAllowedServer
		bStatic := b.isBuiltin || b.isAllowedServer
		if aStatic != bStatic {
			return aStatic
		}
		if aStatic && bStatic {
			return indices[i] < indices[j]
		}
		if a.activationOrder != b.activationOrder {
			if a.activationOrder == 0 {
				return false
			}
			if b.activationOrder == 0 {
				return true
			}
			return a.activationOrder < b.activationOrder
		}
		return indices[i] < indices[j]
	})
	for i := range indices {
		if indices[i] != origOrder[i] {
			return true
		}
	}
	return false
}

func buildFilteredToolsSlice(tools []any, lastCachedIdx int, cands []mcpToolCandidate, hasGeminiDeclContainers, monotonicOrder bool) ([]any, bool) {
	out := make([]any, 0, len(tools))
	for i := 0; i <= lastCachedIdx && i < len(tools); i++ {
		out = append(out, tools[i])
	}
	orderChanged := false
	if !hasGeminiDeclContainers {
		keptIndices := make([]int, 0, len(cands))
		for i := range cands {
			if !cands[i].dropped {
				keptIndices = append(keptIndices, i)
			}
		}
		if monotonicOrder {
			orderChanged = sortCandidatesMonotonic(keptIndices, cands)
		}
		for _, ci := range keptIndices {
			if cands[ci].updatedHostedTool != nil {
				out = append(out, cands[ci].updatedHostedTool)
			} else {
				out = append(out, cands[ci].raw)
			}
		}
		return out, orderChanged
	}

	// Gemini containers may hold multiple functionDeclarations per top-level tools[i] entry.
	byTop := make(map[int][]int, len(tools)-(lastCachedIdx+1))
	for i := range cands {
		byTop[cands[i].topIdx] = append(byTop[cands[i].topIdx], i)
	}
	for topIdx := lastCachedIdx + 1; topIdx < len(tools); topIdx++ {
		group := byTop[topIdx]
		if len(group) == 0 {
			continue
		}
		if cands[group[0]].declIdx < 0 {
			c := &cands[group[0]]
			if !c.dropped {
				if c.updatedHostedTool != nil {
					out = append(out, c.updatedHostedTool)
				} else {
					out = append(out, c.raw)
				}
			}
			continue
		}
		tm, ok := tools[topIdx].(map[string]any)
		if !ok || tm == nil {
			continue
		}
		byDeclKey := make(map[string][]int, 2)
		for _, ci := range group {
			if !cands[ci].dropped {
				byDeclKey[cands[ci].declKey] = append(byDeclKey[cands[ci].declKey], ci)
			}
		}
		cloned := make(map[string]any, len(tm))
		for k, v := range tm {
			cloned[k] = v
		}
		for _, declKey := range functionDeclListKeys {
			if _, hasKey := cloned[declKey]; !hasKey {
				continue
			}
			keptIdx := byDeclKey[declKey]
			if len(keptIdx) == 0 {
				delete(cloned, declKey)
				continue
			}
			if monotonicOrder && sortCandidatesMonotonic(keptIdx, cands) {
				orderChanged = true
			}
			decls := make([]any, 0, len(keptIdx))
			for _, ci := range keptIdx {
				decls = append(decls, cands[ci].raw)
			}
			cloned[declKey] = decls
		}
		if len(cloned) > 0 {
			out = append(out, cloned)
		}
	}
	return out, orderChanged
}
