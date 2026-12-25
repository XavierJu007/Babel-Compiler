package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	xraySnapshotFileName    = "xray_snapshot.json"
	xrayPersistDebounce     = 2 * time.Second
	maxXRayScanDepth        = 16
	maxXRayJSONArgsParseLen = 16 * 1024
)

var proxyXRayTracker = telemetry.NewXRayTracker(telemetry.DefaultMaxXRayEvents)

func resetProxyXRayTracker() {
	proxyXRayTracker.Reset()
}

func xraySnapshotFilePath() string {
	dir, err := babelRuntimeDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, xraySnapshotFileName)
}

func loadProxyXRaySnapshot() error {
	path := xraySnapshotFilePath()
	if path == "" {
		return nil
	}
	return proxyXRayTracker.Load(path)
}

func flushProxyXRaySnapshot() error {
	if !isStatePersistenceWritable() {
		return nil
	}
	path := xraySnapshotFilePath()
	if path == "" {
		return nil
	}
	return proxyXRayTracker.Flush(path)
}

type xrayDefinedToolEntry struct {
	server   string
	toolName string
	tokens   int64
}

func precomputeXRayTools(tools []any) []xrayDefinedToolEntry {
	if len(tools) == 0 {
		return nil
	}
	sc := newXRayPayloadScanner()
	sc.scanToolsArray(tools)
	if len(sc.servers) == 0 {
		return nil
	}
	out := make([]xrayDefinedToolEntry, 0, len(tools))
	for _, acc := range sc.servers {
		names := sortedMapKeys(acc.definedNames)
		totalCount := len(names) + acc.definedCount
		if totalCount <= 0 {
			continue
		}
		perTool := acc.tokens / int64(totalCount)
		rem := acc.tokens - perTool*int64(totalCount)
		for i, name := range names {
			tok := perTool
			if i == 0 {
				tok += rem
			}
			out = append(out, xrayDefinedToolEntry{server: acc.server, toolName: name, tokens: tok})
		}
		for i := 0; i < acc.definedCount; i++ {
			tok := perTool
			if len(names) == 0 && i == 0 {
				tok += rem
			}
			out = append(out, xrayDefinedToolEntry{server: acc.server, toolName: "", tokens: tok})
		}
	}
	return out
}

// recordProxyXRaySnapshot performs a fast (<0.3ms) privacy-safe structural scan of a proxy
// request payload across OpenAI Chat, OpenAI Responses, Anthropic, and Gemini, recording only
// token composition, MCP tool-server usage counters, and sanitized file-read hotspots.
func recordProxyXRaySnapshot(protocol, model string, payload map[string]any, totalTokens, savedTokens int64, coldPassthrough bool, fileSavedByPath map[string]int64) {
	recordProxyXRaySnapshotWithPrecomputedTools(protocol, model, payload, nil, totalTokens, savedTokens, coldPassthrough, fileSavedByPath, false)
}

func recordProxyXRaySnapshotWithPrecomputedTools(protocol, model string, payload map[string]any, precomputedTools []xrayDefinedToolEntry, totalTokens, savedTokens int64, coldPassthrough bool, fileSavedByPath map[string]int64, postMutated bool) {
	evt := buildProxyXRayEventWithPrecomputedTools(protocol, model, payload, precomputedTools, totalTokens, savedTokens, coldPassthrough, fileSavedByPath, postMutated, time.Now().UTC())
	proxyXRayTracker.Record(evt)
	if isStatePersistenceWritable() {
		if snapPath := xraySnapshotFilePath(); snapPath != "" {
			proxyXRayTracker.ScheduleSave(snapPath, xrayPersistDebounce)
		}
	}
}

// handleAPIXRay serves GET /api/xray?range=1h|24h|7d with weak revision ETag and
// Vary: Authorization, X-Babel-Auth-Token consistent with /api/ledger.
func handleAPIXRay(w http.ResponseWriter, r *http.Request) {
	if !authorizeAPIAuthToken(r) {
		writeUnauthorizedAPI(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET"})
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
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "range 仅支持 1h / 24h / 7d"})
		return
	}
	var revBuf [128]byte
	rev := append(revBuf[:0], "xray|"...)
	rev = append(rev, serverInstanceID...)
	rev = append(rev, '|')
	rev = append(rev, rangeKey...)
	rev = append(rev, '|')
	rev = strconv.AppendInt(rev, winStart, 10)
	rev = append(rev, '|')
	rev = strconv.AppendInt(rev, winEnd, 10)
	rev = append(rev, '|')
	rev = strconv.AppendUint(rev, proxyXRayTracker.Revision(), 10)
	writeJSONWithRevisionETag(w, r, string(rev), func() (any, error) {
		return proxyXRayTracker.Snapshot(rangeKey, now), nil
	})
}

type xrayServerScanAcc struct {
	server       string
	definedNames map[string]struct{}
	calledNames  map[string]struct{}
	definedCount int
	callCount    int64
	tokens       int64
}

type xrayFileScanAcc struct {
	path        string
	readCount   int64
	totalTokens int64
	savedTokens int64
}

type xrayPayloadScanner struct {
	homeDir          string
	comp             telemetry.XRayComposition
	servers          map[string]*xrayServerScanAcc
	files            map[string]*xrayFileScanAcc
	callIDToTool     map[string]string
	callIDToFilePath map[string]string
	fifoFilePaths    map[string][]string
}

func newXRayPayloadScanner() *xrayPayloadScanner {
	home, _ := os.UserHomeDir()
	return &xrayPayloadScanner{
		homeDir: home,
		servers: make(map[string]*xrayServerScanAcc, 8),
		files:   make(map[string]*xrayFileScanAcc, 8),
	}
}

func (s *xrayPayloadScanner) getServer(server string) *xrayServerScanAcc {
	server = redactXRayText(server)
	if server == "" {
		server = "builtin"
	}
	acc := s.servers[server]
	if acc == nil {
		acc = &xrayServerScanAcc{server: server}
		s.servers[server] = acc
	}
	return acc
}

func (s *xrayPayloadScanner) recordDefinedTool(server, toolName string, tokens int64) {
	acc := s.getServer(server)
	cleanTool := redactXRayText(toolName)
	if cleanTool != "" {
		if acc.definedNames == nil {
			acc.definedNames = make(map[string]struct{}, 8)
		}
		acc.definedNames[cleanTool] = struct{}{}
	} else {
		acc.definedCount++
	}
	acc.tokens += tokens
	s.comp.ToolSchemas += tokens
}

func (s *xrayPayloadScanner) recordCalledTool(callID, serverOverride, toolName string, rawArgs any) string {
	rawTrimmedName := strings.TrimSpace(toolName)
	cleanName := redactXRayText(rawTrimmedName)
	server := redactXRayText(serverOverride)
	if server == "" {
		server = classifyXRayToolServer(rawTrimmedName)
	}
	if cleanName != "" || serverOverride != "" {
		acc := s.getServer(server)
		acc.callCount++
		if cleanName != "" {
			if acc.calledNames == nil {
				acc.calledNames = make(map[string]struct{}, 4)
			}
			acc.calledNames[cleanName] = struct{}{}
		}
	}
	if callID != "" && rawTrimmedName != "" {
		if s.callIDToTool == nil {
			s.callIDToTool = make(map[string]string, 16)
		}
		s.callIDToTool[callID] = rawTrimmedName
	}
	var sanitizedPath string
	if isFileReadToolName(rawTrimmedName) && rawArgs != nil {
		if rawPath := extractXRayFilePathFromArgs(rawArgs); rawPath != "" {
			sanitizedPath = sanitizeXRayFilePath(rawPath, s.homeDir)
		}
		if callID != "" {
			if sanitizedPath != "" {
				if s.callIDToFilePath == nil {
					s.callIDToFilePath = make(map[string]string, 8)
				}
				s.callIDToFilePath[callID] = sanitizedPath
			}
		} else if rawTrimmedName != "" {
			key := strings.ToLower(rawTrimmedName)
			if s.fifoFilePaths == nil {
				s.fifoFilePaths = make(map[string][]string, 4)
			}
			s.fifoFilePaths[key] = append(s.fifoFilePaths[key], sanitizedPath)
		}
	}
	return sanitizedPath
}

func (s *xrayPayloadScanner) recordToolResult(callID, toolName, explicitPath string, tokens int64, forceShell bool) {
	if tokens < 0 {
		tokens = 0
	}
	effectiveTool := strings.TrimSpace(toolName)
	if effectiveTool == "" && callID != "" && s.callIDToTool != nil {
		effectiveTool = s.callIDToTool[callID]
	}

	filePath := explicitPath
	if filePath == "" {
		if callID != "" && s.callIDToFilePath != nil {
			filePath = s.callIDToFilePath[callID]
		} else if effectiveTool != "" && s.fifoFilePaths != nil {
			key := strings.ToLower(effectiveTool)
			if q := s.fifoFilePaths[key]; len(q) > 0 {
				filePath = q[0]
				s.fifoFilePaths[key] = q[1:]
			}
		}
	}

	switch {
	case filePath != "":
		s.comp.FileReads += tokens
		fAcc := s.files[filePath]
		if fAcc == nil {
			fAcc = &xrayFileScanAcc{path: filePath}
			s.files[filePath] = fAcc
		}
		fAcc.readCount++
		fAcc.totalTokens += tokens
	case isFileReadToolName(effectiveTool):
		s.comp.FileReads += tokens
	case forceShell || isShellToolName(effectiveTool):
		s.comp.ShellLogs += tokens
	default:
		s.comp.Conversation += tokens
	}
}

func buildProxyXRayEvent(protocol, model string, payload map[string]any, totalTokens, savedTokens int64, coldPassthrough bool, fileSavedByPath map[string]int64, now time.Time) telemetry.XRayEvent {
	return buildProxyXRayEventWithPrecomputedTools(protocol, model, payload, nil, totalTokens, savedTokens, coldPassthrough, fileSavedByPath, false, now)
}

func buildProxyXRayEventWithPrecomputedTools(protocol, model string, payload map[string]any, precomputedTools []xrayDefinedToolEntry, totalTokens, savedTokens int64, coldPassthrough bool, fileSavedByPath map[string]int64, postMutated bool, now time.Time) telemetry.XRayEvent {
	proto := normalizeXRayProtocol(protocol, payload)
	sc := newXRayPayloadScanner()

	if len(payload) > 0 {
		switch proto {
		case "anthropic":
			sc.scanAnthropic(payload)
		case "responses":
			sc.scanResponses(payload)
		case "gemini":
			sc.scanGemini(payload)
		default:
			sc.scanOpenAIChat(payload)
		}
	}
	if len(precomputedTools) > 0 && payload["tools"] == nil {
		for _, entry := range precomputedTools {
			sc.recordDefinedTool(entry.server, entry.toolName, entry.tokens)
		}
	}

	// Merge per-file saved tokens (sanitizing caller keys identically so paths match 1:1).
	if len(fileSavedByPath) > 0 {
		for rawPath, saved := range fileSavedByPath {
			if saved <= 0 {
				continue
			}
			sanPath := sanitizeXRayFilePath(rawPath, sc.homeDir)
			if sanPath == "" {
				continue
			}
			fAcc := sc.files[sanPath]
			if fAcc == nil {
				fAcc = &xrayFileScanAcc{
					path:        sanPath,
					readCount:   1,
					totalTokens: saved,
				}
				sc.files[sanPath] = fAcc
				if postMutated {
					sc.comp.FileReads += saved
				}
			} else if postMutated {
				// Payload was already compacted in-place, so scanned tokens reflect remaining size;
				// add saved back to reconstruct pre-compaction file tokens accurately.
				fAcc.totalTokens += saved
				sc.comp.FileReads += saved
			}
			fAcc.savedTokens += saved
			if fAcc.totalTokens < fAcc.savedTokens {
				fAcc.totalTokens = fAcc.savedTokens
			}
		}
	}

	// Reconcile structural composition sum with caller's totalTokens cleanly, and align
	// per-server schema tokens & per-file read tokens to the reconciled bucket totals so
	// MCP table sums match composition.tool_schemas and file hotspots align with composition.file_reads.
	rawComp := sc.comp
	comp := reconcileXRayComposition(rawComp, totalTokens)
	if rawComp.ToolSchemas > 0 && comp.ToolSchemas != rawComp.ToolSchemas && len(sc.servers) > 0 {
		scaleServerTokensToTotal(sc.servers, rawComp.ToolSchemas, comp.ToolSchemas)
	}
	if rawComp.FileReads > 0 && comp.FileReads != rawComp.FileReads && len(sc.files) > 0 {
		scaleFileTokensToTotal(sc.files, rawComp.FileReads, comp.FileReads)
	}
	finalTotal := totalTokens
	if finalTotal <= 0 {
		finalTotal = comp.Total()
	}
	finalSaved := savedTokens
	if finalSaved < 0 {
		finalSaved = 0
	}
	if finalTotal > 0 && finalSaved > finalTotal {
		finalSaved = finalTotal
	}

	var mcpSamples []telemetry.XRayMCPServerSample
	if len(sc.servers) > 0 {
		mcpSamples = make([]telemetry.XRayMCPServerSample, 0, len(sc.servers))
		for _, acc := range sc.servers {
			defNames := sortedMapKeys(acc.definedNames)
			callNames := sortedMapKeys(acc.calledNames)
			defCount := acc.definedCount + len(defNames)
			mcpSamples = append(mcpSamples, telemetry.XRayMCPServerSample{
				Server:           acc.server,
				DefinedToolNames: defNames,
				CalledToolNames:  callNames,
				DefinedTools:     defCount,
				CalledTools:      len(callNames),
				CallCount:        acc.callCount,
				Tokens:           acc.tokens,
			})
		}
		sort.Slice(mcpSamples, func(i, j int) bool {
			return mcpSamples[i].Server < mcpSamples[j].Server
		})
	}

	var fileSamples []telemetry.XRayFileReadSample
	if len(sc.files) > 0 {
		fileSamples = make([]telemetry.XRayFileReadSample, 0, len(sc.files))
		for _, fAcc := range sc.files {
			sav := fAcc.savedTokens
			if sav > fAcc.totalTokens {
				sav = fAcc.totalTokens
			}
			fileSamples = append(fileSamples, telemetry.XRayFileReadSample{
				Path:        fAcc.path,
				ReadCount:   fAcc.readCount,
				TotalTokens: fAcc.totalTokens,
				SavedTokens: sav,
			})
		}
		sort.Slice(fileSamples, func(i, j int) bool {
			return fileSamples[i].Path < fileSamples[j].Path
		})
	}

	return telemetry.XRayEvent{
		Timestamp:       now.UTC(),
		Protocol:        proto,
		Model:           redactXRayText(model),
		TotalTokens:     finalTotal,
		SavedTokens:     finalSaved,
		Composition:     comp,
		MCPServers:      mcpSamples,
		FileReads:       fileSamples,
		ColdPassthrough: coldPassthrough,
	}
}

func normalizeXRayProtocol(protocol string, payload map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "anthropic", "claude":
		return "anthropic"
	case "responses", "openai_responses":
		return "responses"
	case "gemini", "google":
		return "gemini"
	case "openai", "chat":
		if payload != nil {
			if _, hasInput := payload["input"]; hasInput {
				if _, hasMessages := payload["messages"]; !hasMessages {
					return "responses"
				}
			}
		}
		return "openai"
	}
	if payload != nil {
		if _, ok := payload["contents"]; ok {
			return "gemini"
		}
		if _, hasInput := payload["input"]; hasInput {
			if _, hasMessages := payload["messages"]; !hasMessages {
				return "responses"
			}
		}
		if _, ok := payload["system"]; ok {
			return "anthropic"
		}
	}
	return "openai"
}

func (s *xrayPayloadScanner) scanToolsArray(tools []any) {
	for _, rawTool := range tools {
		tm, ok := rawTool.(map[string]any)
		if !ok {
			continue
		}
		tok := fastBytesToTokens(estimateAnyJSONBytes(tm, 0))
		toolType, _ := tm["type"].(string)

		// OpenAI Chat: {"type": "function", "function": {"name": "...", ...}}
		if fnMap, ok := tm["function"].(map[string]any); ok {
			name, _ := fnMap["name"].(string)
			s.recordDefinedTool(classifyXRayToolServer(name), name, tok)
			continue
		}

		// OpenAI Responses MCP tool: {"type": "mcp", "server_label": "...", "allowed_tools": [...]}
		if strings.EqualFold(toolType, "mcp") {
			serverLabel, _ := tm["server_label"].(string)
			server := normalizeMCPServerLabel(serverLabel)
			allowed := extractAllowedMCPToolNames(tm["allowed_tools"])
			if len(allowed) > 0 {
				perTool := tok / int64(len(allowed))
				rem := tok - perTool*int64(len(allowed))
				for idx, name := range allowed {
					t := perTool
					if idx == 0 {
						t += rem
					}
					s.recordDefinedTool(server, name, t)
				}
			} else {
				s.recordDefinedTool(server, "", tok)
			}
			continue
		}

		// Anthropic / Responses function tool: {"name": "...", ...}
		if name, _ := tm["name"].(string); strings.TrimSpace(name) != "" {
			s.recordDefinedTool(classifyXRayToolServer(name), name, tok)
			continue
		}

		// Gemini functionDeclarations / function_declarations nested inside tools[]
		if decls := extractGeminiFunctionDeclarations(tm); len(decls) > 0 {
			for _, rawDecl := range decls {
				dm, ok := rawDecl.(map[string]any)
				if !ok {
					continue
				}
				name, _ := dm["name"].(string)
				dTok := fastBytesToTokens(estimateAnyJSONBytes(dm, 0))
				s.recordDefinedTool(classifyXRayToolServer(name), name, dTok)
			}
			continue
		}

		// Builtin hosted tools (e.g. local_shell, web_search, code_interpreter).
		if strings.TrimSpace(toolType) != "" {
			s.recordDefinedTool("builtin", toolType, tok)
		} else if tok > 0 {
			s.comp.ToolSchemas += tok
		}
	}
}

func extractAllowedMCPToolNames(raw any) []string {
	switch v := raw.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if name, ok := item.(string); ok && strings.TrimSpace(name) != "" {
				out = append(out, strings.TrimSpace(name))
			}
		}
		return out
	case map[string]any:
		if arr, ok := v["tool_names"].([]any); ok {
			return extractAllowedMCPToolNames(arr)
		}
	}
	return nil
}

func extractGeminiFunctionDeclarations(tm map[string]any) []any {
	if decls, ok := tm["functionDeclarations"].([]any); ok {
		return decls
	}
	if decls, ok := tm["function_declarations"].([]any); ok {
		return decls
	}
	return nil
}

func (s *xrayPayloadScanner) scanOpenAIChat(payload map[string]any) {
	if tools, ok := payload["tools"].([]any); ok {
		s.scanToolsArray(tools)
	}
	// Legacy OpenAI functions[] array.
	if fns, ok := payload["functions"].([]any); ok {
		s.scanToolsArray(fns)
	}
	msgs, ok := payload["messages"].([]any)
	if !ok {
		return
	}
	for _, rawMsg := range msgs {
		mm, ok := rawMsg.(map[string]any)
		if !ok {
			continue
		}
		role, _ := mm["role"].(string)
		switch role {
		case "system", "developer":
			s.comp.SystemPrompt += fastBytesToTokens(estimateAnyJSONBytes(mm["content"], 0))
		case "assistant":
			s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(mm["content"], 0))
			if toolCalls, ok := mm["tool_calls"].([]any); ok {
				for _, rawTC := range toolCalls {
					tc, ok := rawTC.(map[string]any)
					if !ok {
						continue
					}
					callID, _ := tc["id"].(string)
					if fn, ok := tc["function"].(map[string]any); ok {
						name, _ := fn["name"].(string)
						s.recordCalledTool(callID, "", name, fn["arguments"])
					}
					s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(tc, 0))
				}
			}
			if fnCall, ok := mm["function_call"].(map[string]any); ok {
				name, _ := fnCall["name"].(string)
				s.recordCalledTool("", "", name, fnCall["arguments"])
				s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(fnCall, 0))
			}
		case "tool", "function":
			callID, _ := mm["tool_call_id"].(string)
			name, _ := mm["name"].(string)
			tok := fastBytesToTokens(estimateAnyJSONBytes(mm["content"], 0))
			s.recordToolResult(callID, name, "", tok, false)
		default:
			s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(mm["content"], 0))
		}
	}
}

func (s *xrayPayloadScanner) scanResponses(payload map[string]any) {
	if instr := payload["instructions"]; instr != nil {
		s.comp.SystemPrompt += fastBytesToTokens(estimateAnyJSONBytes(instr, 0))
	}
	if tools, ok := payload["tools"].([]any); ok {
		s.scanToolsArray(tools)
	}
	switch inp := payload["input"].(type) {
	case string:
		s.comp.Conversation += fastBytesToTokens(int64(len(inp)))
	case []any:
		for _, rawItem := range inp {
			im, ok := rawItem.(map[string]any)
			if !ok {
				s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(rawItem, 0))
				continue
			}
			itemType, _ := im["type"].(string)
			switch itemType {
			case "function_call", "custom_tool_call":
				callID := responsesToolCallID(im)
				name, _ := im["name"].(string)
				rawArgs := im["arguments"]
				if rawArgs == nil {
					rawArgs = im["input"]
				}
				s.recordCalledTool(callID, "", name, rawArgs)
				s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(im, 0))
			case "local_shell_call", "shell_call":
				callID := responsesToolCallID(im)
				toolName := "shell"
				if itemType == "local_shell_call" {
					toolName = "local_shell"
				}
				s.recordCalledTool(callID, "builtin", toolName, im["action"])
				s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(im, 0))
			case "apply_patch_call":
				callID := responsesToolCallID(im)
				s.recordCalledTool(callID, "builtin", "apply_patch", im["operation"])
				s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(im, 0))
			case "function_call_output", "custom_tool_call_output":
				callID, _ := im["call_id"].(string)
				name, _ := im["name"].(string)
				tok := fastBytesToTokens(estimateAnyJSONBytes(im["output"], 0))
				s.recordToolResult(callID, name, "", tok, false)
			case "local_shell_call_output", "shell_call_output":
				callID, _ := im["call_id"].(string)
				tok := fastBytesToTokens(estimateAnyJSONBytes(im["output"], 0))
				s.recordToolResult(callID, "shell", "", tok, true)
			case "apply_patch_call_output":
				tok := fastBytesToTokens(estimateAnyJSONBytes(im["output"], 0))
				s.comp.Conversation += tok
			case "mcp_call":
				serverLabel, _ := im["server_label"].(string)
				name, _ := im["name"].(string)
				server := ""
				if strings.TrimSpace(serverLabel) != "" {
					server = normalizeMCPServerLabel(serverLabel)
				}
				callID := responsesToolCallID(im)
				explicitPath := s.recordCalledTool(callID, server, name, im["arguments"])
				if out := im["output"]; out != nil {
					outTok := fastBytesToTokens(estimateAnyJSONBytes(out, 0))
					s.recordToolResult(callID, name, explicitPath, outTok, false)
				}
				if args := im["arguments"]; args != nil {
					s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(args, 0))
				}
			default:
				role, _ := im["role"].(string)
				if role == "system" || role == "developer" {
					s.comp.SystemPrompt += fastBytesToTokens(estimateAnyJSONBytes(im["content"], 0))
				} else {
					s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(im, 0))
				}
			}
		}
	}
}

func (s *xrayPayloadScanner) scanAnthropic(payload map[string]any) {
	if sys := payload["system"]; sys != nil {
		s.comp.SystemPrompt += fastBytesToTokens(estimateAnyJSONBytes(sys, 0))
	}
	if tools, ok := payload["tools"].([]any); ok {
		s.scanToolsArray(tools)
	}
	msgs, ok := payload["messages"].([]any)
	if !ok {
		return
	}
	for _, rawMsg := range msgs {
		mm, ok := rawMsg.(map[string]any)
		if !ok {
			continue
		}
		switch content := mm["content"].(type) {
		case string:
			s.comp.Conversation += fastBytesToTokens(int64(len(content)))
		case []any:
			for _, rawPart := range content {
				pm, ok := rawPart.(map[string]any)
				if !ok {
					s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(rawPart, 0))
					continue
				}
				partType, _ := pm["type"].(string)
				switch partType {
				case "tool_use":
					callID, _ := pm["id"].(string)
					name, _ := pm["name"].(string)
					s.recordCalledTool(callID, "", name, pm["input"])
					s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(pm, 0))
				case "tool_result":
					callID, _ := pm["tool_use_id"].(string)
					tok := fastBytesToTokens(estimateAnyJSONBytes(pm["content"], 0))
					s.recordToolResult(callID, "", "", tok, false)
				default:
					s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(pm, 0))
				}
			}
		}
	}
}

func (s *xrayPayloadScanner) scanGemini(payload map[string]any) {
	if sys, ok := payload["systemInstruction"]; ok && sys != nil {
		s.comp.SystemPrompt += fastBytesToTokens(estimateAnyJSONBytes(sys, 0))
	} else if sys, ok := payload["system_instruction"]; ok && sys != nil {
		s.comp.SystemPrompt += fastBytesToTokens(estimateAnyJSONBytes(sys, 0))
	}
	if tools, ok := payload["tools"].([]any); ok {
		s.scanToolsArray(tools)
	}
	contents, ok := payload["contents"].([]any)
	if !ok {
		return
	}
	for _, rawContent := range contents {
		cm, ok := rawContent.(map[string]any)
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
			if fc, ok := pm["functionCall"].(map[string]any); ok {
				callID, _ := fc["id"].(string)
				name, _ := fc["name"].(string)
				s.recordCalledTool(callID, "", name, fc["args"])
				s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(fc, 0))
				continue
			}
			if fc, ok := pm["function_call"].(map[string]any); ok {
				callID, _ := fc["id"].(string)
				name, _ := fc["name"].(string)
				s.recordCalledTool(callID, "", name, fc["args"])
				s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(fc, 0))
				continue
			}
			if fr, ok := pm["functionResponse"].(map[string]any); ok {
				callID, _ := fr["id"].(string)
				name, _ := fr["name"].(string)
				tok := fastBytesToTokens(estimateAnyJSONBytes(fr["response"], 0) + estimateAnyJSONBytes(fr["parts"], 0))
				s.recordToolResult(callID, name, "", tok, false)
				continue
			}
			if fr, ok := pm["function_response"].(map[string]any); ok {
				callID, _ := fr["id"].(string)
				name, _ := fr["name"].(string)
				tok := fastBytesToTokens(estimateAnyJSONBytes(fr["response"], 0) + estimateAnyJSONBytes(fr["parts"], 0))
				s.recordToolResult(callID, name, "", tok, false)
				continue
			}
			s.comp.Conversation += fastBytesToTokens(estimateAnyJSONBytes(pm, 0))
		}
	}
}

// classifyXRayToolServer classifies a tool name into its server namespace:
// `mcp__<server>__*` -> `mcp__<server>`, `<server>.<tool>` -> `<server>`, else `builtin`.
func classifyXRayToolServer(toolName string) string {
	name := strings.TrimSpace(toolName)
	if name == "" {
		return "builtin"
	}
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "mcp__") {
		rest := name[5:]
		if idx := strings.Index(rest, "__"); idx > 0 {
			return "mcp__" + redactXRayText(rest[:idx])
		}
		if rest != "" {
			return "mcp__" + redactXRayText(rest)
		}
		return "builtin"
	}
	if dot := strings.IndexByte(name, '.'); dot > 0 && dot < len(name)-1 {
		return redactXRayText(name[:dot])
	}
	return "builtin"
}

func normalizeMCPServerLabel(label string) string {
	clean := strings.TrimSpace(label)
	if clean == "" {
		return "builtin"
	}
	if strings.HasPrefix(strings.ToLower(clean), "mcp__") {
		return "mcp__" + redactXRayText(clean[5:])
	}
	return "mcp__" + redactXRayText(clean)
}

func isShellToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	switch lower {
	case "bash", "sh", "zsh", "shell", "local_shell", "run_command", "run_shell_command",
		"execute_command", "exec_command", "terminal", "run_terminal_cmd", "execute_bash",
		"powershell", "cmd", "exec":
		return true
	}
	for _, suf := range []string{
		".bash", "__bash", ".shell", "__shell",
		".run_command", "__run_command", ".run_shell_command", "__run_shell_command",
		".execute_command", "__execute_command", ".exec_command", "__exec_command",
		".terminal", "__terminal",
	} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

func extractXRayFilePathFromArgs(rawArgs any) string {
	var argsMap map[string]any
	switch a := rawArgs.(type) {
	case map[string]any:
		argsMap = a
	case string:
		trimmed := strings.TrimSpace(a)
		if len(trimmed) < 2 || trimmed[0] != '{' || len(trimmed) > maxXRayJSONArgsParseLen {
			return ""
		}
		if err := json.Unmarshal([]byte(trimmed), &argsMap); err != nil {
			return ""
		}
	case json.RawMessage:
		trimmed := bytes.TrimSpace(a)
		if len(trimmed) < 2 || trimmed[0] != '{' || len(trimmed) > maxXRayJSONArgsParseLen {
			return ""
		}
		if err := json.Unmarshal(trimmed, &argsMap); err != nil {
			return ""
		}
	default:
		return ""
	}
	for _, key := range []string{"path", "file_path", "target_file", "AbsolutePath", "filepath", "filename", "file"} {
		if s, ok := argsMap[key].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// redactXRayText scrubs credentials (API keys, tokens, URL userinfo/query secrets)
// from X-Ray telemetry labels before recording into XRayEvent / snapshots.
// It also checks "__"-delimited segments (such as mcp__<server>__<tool>) because
// '_' is a regex word character and would otherwise suppress \b secret boundaries.
func redactXRayText(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	res := redactSecrets(redactURLQuerySecretFast(trimmed))
	if !strings.Contains(res, "__") {
		return res
	}
	var b strings.Builder
	changed := false
	rest := res
	for {
		idx := strings.Index(rest, "__")
		var seg string
		if idx < 0 {
			seg = rest
		} else {
			seg = rest[:idx]
		}
		redSeg := redactSecrets(redactURLQuerySecretFast(seg))
		if redSeg != seg && !changed {
			b.Grow(len(res))
			b.WriteString(res[:len(res)-len(rest)])
			changed = true
		}
		if changed {
			b.WriteString(redSeg)
			if idx >= 0 {
				b.WriteString("__")
			}
		}
		if idx < 0 {
			break
		}
		rest = rest[idx+2:]
	}
	if changed {
		return b.String()
	}
	return res
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isValidURLScheme(scheme string) bool {
	if len(scheme) == 0 {
		return false
	}
	for i := 0; i < len(scheme); i++ {
		c := scheme[i]
		if i == 0 {
			if !isASCIILetter(c) {
				return false
			}
			continue
		}
		if !isASCIILetter(c) && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// stripURLSchemeAuthority removes ANY <scheme>://[userinfo@]host[:port] authority
// (including file://localhost, https://user:pass@host/...) and leaves only the
// path component so credentials and hosts never leak into X-Ray file paths.
func stripURLSchemeAuthority(s string) (string, bool) {
	stripped := false
	for iter := 0; iter < 4; iter++ {
		idx := strings.Index(s, "://")
		if idx <= 0 || !isValidURLScheme(s[:idx]) {
			break
		}
		scheme := strings.ToLower(s[:idx])
		rest := s[idx+3:]
		stripped = true
		if rest == "" {
			return "", true
		}
		// file:///path/to/file has an empty authority and starts directly with '/'.
		if rest[0] == '/' {
			s = rest
			continue
		}
		// Windows file://C:/path/to/file (drive letter immediately after file://).
		if scheme == "file" && len(rest) >= 3 && isASCIILetter(rest[0]) && rest[1] == ':' && rest[2] == '/' {
			s = rest
			continue
		}
		slashIdx := strings.IndexByte(rest, '/')
		if slashIdx < 0 {
			return "", true
		}
		s = rest[slashIdx:]
	}
	return s, stripped
}

func collapseConsecutiveSlashes(s string) string {
	if !strings.Contains(s, "//") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSlash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '/' {
			if prevSlash {
				continue
			}
			prevSlash = true
		} else {
			prevSlash = false
		}
		b.WriteByte(c)
	}
	return b.String()
}

func canonicalizeXRayPathParts(slashPath string) []string {
	rawParts := strings.Split(slashPath, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." {
			continue
		}
		if len(p) == 2 && unicode.IsLetter(rune(p[0])) && p[1] == ':' {
			continue
		}
		if p == ".." {
			if len(parts) > 0 {
				parts = parts[:len(parts)-1]
			}
			continue
		}
		parts = append(parts, p)
	}
	return parts
}

func stripOSMountPrefixes(parts []string) []string {
	for len(parts) > 0 {
		switch {
		case len(parts) >= 3 &&
			strings.EqualFold(parts[0], "system") &&
			strings.EqualFold(parts[1], "volumes") &&
			strings.EqualFold(parts[2], "data"):
			parts = parts[3:]
		case strings.EqualFold(parts[0], "private"):
			parts = parts[1:]
		case len(parts) >= 3 &&
			strings.EqualFold(parts[0], "mnt") &&
			len(parts[1]) == 1 && isASCIILetter(parts[1][0]) &&
			(strings.EqualFold(parts[2], "users") || strings.EqualFold(parts[2], "home")):
			parts = parts[2:]
		case len(parts) >= 3 &&
			strings.EqualFold(parts[0], "volumes") &&
			(strings.EqualFold(parts[2], "users") || strings.EqualFold(parts[2], "home")):
			parts = parts[2:]
		default:
			return parts
		}
	}
	return parts
}

func hasPathPrefixParts(parts, prefix []string) bool {
	if len(prefix) == 0 || len(parts) < len(prefix) {
		return false
	}
	for i := range prefix {
		if parts[i] != prefix[i] {
			return false
		}
	}
	return true
}

func stripAnyUserHomePrefixParts(parts []string) ([]string, bool) {
	if len(parts) == 0 {
		return nil, false
	}
	if strings.EqualFold(parts[0], "users") || strings.EqualFold(parts[0], "home") {
		if len(parts) >= 2 {
			return parts[2:], true
		}
		return nil, true
	}
	if strings.EqualFold(parts[0], "root") {
		return parts[1:], true
	}
	return nil, false
}

func truncateUTF8SuffixBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// sanitizeXRayFilePath removes URL authorities/userinfo, usernames, home directory prefixes,
// macOS APFS/private prefixes, deep host prefixes, and API key patterns so zero personal
// identifiers, credentials, or OS path secrets leak into X-Ray telemetry or snapshots.
func sanitizeXRayFilePath(raw, homeDir string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.Trim(s, `"'`)
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ReplaceAll(s, "\\", "/")
	var cleaned strings.Builder
	cleaned.Grow(min(len(s), 256))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		cleaned.WriteRune(r)
	}
	s = strings.TrimSpace(cleaned.String())
	if s == "" {
		return ""
	}

	// 1. Strip ANY <scheme>://[userinfo@]host authority before path extraction.
	var hadScheme bool
	s, hadScheme = stripURLSchemeAuthority(s)
	if s == "" {
		return ""
	}

	// 2. Collapse repeated slashes (e.g. "//Users/alice/notes.md" -> "/Users/alice/notes.md").
	s = collapseConsecutiveSlashes(s)

	// 3. Canonicalize path segments (drop empty/dot/drive segments, resolve "..").
	isAbs := hadScheme || strings.HasPrefix(s, "/") || (len(s) >= 2 && unicode.IsLetter(rune(s[0])) && s[1] == ':')
	parts := canonicalizeXRayPathParts(s)
	if len(parts) == 0 {
		return ""
	}

	fromHome := false
	if !isAbs && parts[0] == "~" {
		fromHome = true
		parts = parts[1:]
	}

	// 4. For absolute paths, strip macOS APFS (/System/Volumes/Data) & /private prefixes
	//    BEFORE matching runtime homeDir or stripping users/<user>/ & home/<user>/.
	if isAbs {
		parts = stripOSMountPrefixes(parts)
		if !fromHome {
			normHome := collapseConsecutiveSlashes(strings.ReplaceAll(strings.TrimSpace(homeDir), "\\", "/"))
			if normHome != "" {
				homeParts := stripOSMountPrefixes(canonicalizeXRayPathParts(normHome))
				if hasPathPrefixParts(parts, homeParts) {
					parts = parts[len(homeParts):]
					fromHome = true
				}
			}
		}
		if !fromHome {
			if rest, ok := stripAnyUserHomePrefixParts(parts); ok {
				parts = rest
				fromHome = true
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}

	var out string
	switch {
	case fromHome:
		if len(parts) <= 3 {
			out = "~/" + strings.Join(parts, "/")
		} else {
			out = "~/.../" + strings.Join(parts[len(parts)-2:], "/")
		}
	case isAbs:
		if len(parts) > 3 {
			parts = parts[len(parts)-3:]
		}
		out = strings.Join(parts, "/")
	default:
		if len(parts) > 3 {
			parts = parts[len(parts)-3:]
		}
		out = strings.Join(parts, "/")
	}
	out = redactXRayText(out)
	out = truncateUTF8SuffixBytes(out, 160)
	return out
}

func estimateAnyJSONBytes(v any, depth int) int64 {
	if v == nil || depth > maxXRayScanDepth {
		return 0
	}
	switch val := v.(type) {
	case string:
		return int64(len(val))
	case []any:
		var total int64
		for _, item := range val {
			total += 2 + estimateAnyJSONBytes(item, depth+1)
		}
		return total
	case map[string]any:
		var total int64
		for k, elem := range val {
			total += int64(len(k)) + 4 + estimateAnyJSONBytes(elem, depth+1)
		}
		return total
	case json.Number:
		return int64(len(val))
	case json.RawMessage:
		return int64(len(val))
	case []byte:
		return int64(len(val))
	case float64, int, int64, bool:
		return 6
	default:
		return 8
	}
}

func fastBytesToTokens(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return (n + 3) / 4
}

func reconcileXRayComposition(comp telemetry.XRayComposition, totalTokens int64) telemetry.XRayComposition {
	sum := comp.Total()
	if totalTokens <= 0 {
		return comp
	}
	if sum <= 0 {
		comp.Conversation = totalTokens
		return comp
	}
	if sum == totalTokens {
		return comp
	}
	buckets := [5]*int64{
		&comp.SystemPrompt,
		&comp.ToolSchemas,
		&comp.FileReads,
		&comp.ShellLogs,
		&comp.Conversation,
	}
	var scaledSum int64
	largestIdx := 4
	var largestOrig int64 = -1
	for i, ptr := range buckets {
		orig := *ptr
		if orig > largestOrig {
			largestOrig = orig
			largestIdx = i
		}
		scaled := (orig * totalTokens) / sum
		*ptr = scaled
		scaledSum += scaled
	}
	if diff := totalTokens - scaledSum; diff != 0 {
		*buckets[largestIdx] += diff
	}
	return comp
}

func scaleServerTokensToTotal(servers map[string]*xrayServerScanAcc, rawTotal, targetTotal int64) {
	if rawTotal <= 0 || targetTotal <= 0 || len(servers) == 0 {
		return
	}
	var sumRaw int64
	var largest *xrayServerScanAcc
	for _, acc := range servers {
		if acc.tokens > 0 {
			sumRaw += acc.tokens
			if largest == nil || acc.tokens > largest.tokens || (acc.tokens == largest.tokens && acc.server < largest.server) {
				largest = acc
			}
		}
	}
	if sumRaw <= 0 || largest == nil {
		return
	}
	var scaledSum int64
	for _, acc := range servers {
		if acc.tokens <= 0 {
			continue
		}
		acc.tokens = (acc.tokens * targetTotal) / rawTotal
		scaledSum += acc.tokens
	}
	// Only fold rounding residual when servers cover the full ToolSchemas bucket.
	if sumRaw == rawTotal {
		if diff := targetTotal - scaledSum; diff != 0 {
			largest.tokens += diff
		}
	}
}

func scaleFileTokensToTotal(files map[string]*xrayFileScanAcc, rawTotal, targetTotal int64) {
	if rawTotal <= 0 || targetTotal <= 0 || len(files) == 0 {
		return
	}
	var sumRaw int64
	var largest *xrayFileScanAcc
	for _, acc := range files {
		if acc.totalTokens > 0 {
			sumRaw += acc.totalTokens
			if largest == nil || acc.totalTokens > largest.totalTokens || (acc.totalTokens == largest.totalTokens && acc.path < largest.path) {
				largest = acc
			}
		}
	}
	if sumRaw <= 0 || largest == nil {
		return
	}
	var scaledSum int64
	for _, acc := range files {
		if acc.totalTokens <= 0 {
			continue
		}
		acc.totalTokens = (acc.totalTokens * targetTotal) / rawTotal
		if acc.totalTokens < acc.savedTokens {
			acc.totalTokens = acc.savedTokens
		}
		scaledSum += acc.totalTokens
	}
	if sumRaw == rawTotal {
		if diff := targetTotal - scaledSum; diff > 0 {
			largest.totalTokens += diff
		}
	}
}

func sortedMapKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
