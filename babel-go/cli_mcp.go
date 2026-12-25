package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
)

const (
	mcpDefaultProtocolVersion = "2024-11-05"
	mcpDefaultCallTimeout     = 60 * time.Second
	mcpMaxCallTimeout         = 600 * time.Second
	maxMCPLineBytes           = maxLocalJSONBodyBytes
	maxMCPDiscardBytes        = 32 * 1024 * 1024
	maxMCPTextBytes           = 4 * 1024 * 1024
	maxMCPIdentifierBytes     = 128
	maxMCPAddrBytes           = 256
	maxMCPDomainItems         = 16
	maxMCPKeywordItems        = 128
	maxMCPKeywordBytes        = 512
	maxMCPErrorRunes          = 400
	mcpServerInstructions = "Babel compiles and compacts verbose prompts/specs while preserving code blocks, file paths, identifiers, CLI flags, numbers, and JSON literals verbatim. " +
		"Read resources babel://domains and babel://config/summary to inspect loaded domain dictionaries and active configuration. " +
		"Use babel_analyze (zero LLM cost) first to inspect token composition and pick a strategy; " +
		"use babel_compile (strategy=local for <1ms lossless compaction without an LLM, or auto/deep for semantic compilation); " +
		"use babel_preview_compaction to preview <1ms local compaction, cross-turn code-block dedup, and tool_result distillation on text, multimodal content[], or multi-turn messages[]; " +
		"use babel_validate to check semantic fidelity between original and compiled text; " +
		"use babel_doctor to run local health/config/NO_PROXY diagnostics; " +
		"use babel_proxy_status and babel_proxy_ledger to inspect the local transparent proxy health and token-savings ROI."
)

var isMCPStdinTTY = defaultIsMCPStdinTTY

func defaultIsMCPStdinTTY(r io.Reader) bool {
	f, ok := r.(interface{ Stat() (os.FileInfo, error) })
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if devNull, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, devNull) {
		return false
	}
	return true
}

func writeMCPTTYGuidance(w io.Writer) {
	fmt.Fprintln(w, cliText(
		"Babel MCP 服务端基于 stdio JSON-RPC 2.0，供 Coding Agent 自动拉起，无需在交互终端手动输入。",
		"Babel MCP Server (stdio JSON-RPC 2.0) — designed for coding agents, not interactive terminal input.",
	))
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, cliText("快速接入:", "Quick setup:"))
	fmt.Fprintln(w, cliText(
		"  babel install --mcp                         自动配置当前已安装的 Coding Agent MCP",
		"  babel install --mcp                         Auto-configure MCP for detected coding agents",
	))
	fmt.Fprintln(w, cliText(
		"  babel install --print-config claude --mcp   打印 Claude Code / Desktop 的 MCP 配置片段",
		"  babel install --print-config claude --mcp   Print the Claude Code / Desktop MCP config snippet",
	))
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, cliText("强制启动 stdio 服务:", "Force stdio server mode:"))
	fmt.Fprintln(w, "  babel mcp --stdio")
}

func isMCPCompilerNotConfiguredText(msg string) bool {
	return strings.Contains(msg, "未设置 API Key") || strings.Contains(msg, "未设置或为空")
}

func isMCPValidationCompilerUnconfigured(res ValidationResult) bool {
	if res.Status != "error" {
		return false
	}
	for _, iss := range res.Issues {
		if isMCPCompilerNotConfiguredText(iss) {
			return true
		}
	}
	for _, st := range res.Stages {
		for _, iss := range st.Issues {
			if isMCPCompilerNotConfiguredText(iss) {
				return true
			}
		}
	}
	return false
}

func readBoundedMCPLine(r *bufio.Reader, limit int) (line []byte, tooLarge bool, err error) {
	return readBoundedMCPLineWithMaxDiscard(r, limit, maxMCPDiscardBytes)
}

func readBoundedMCPLineWithMaxDiscard(r *bufio.Reader, limit, maxDiscard int) (line []byte, tooLarge bool, err error) {
	if limit <= 0 {
		limit = maxMCPLineBytes
	}
	if maxDiscard <= 0 {
		maxDiscard = maxMCPDiscardBytes
	}
	var buf []byte
	discarded := 0
	for {
		chunk, sliceErr := r.ReadSlice('\n')
		if !tooLarge {
			if len(buf)+len(chunk) > limit {
				tooLarge = true
				discarded = len(buf) + len(chunk)
				buf = nil
			} else if len(buf) == 0 && sliceErr == nil {
				line = append([]byte(nil), chunk...)
				return line, false, nil
			} else if len(chunk) > 0 {
				buf = append(buf, chunk...)
			}
		} else {
			discarded += len(chunk)
		}
		if tooLarge && discarded >= maxDiscard {
			return nil, true, fmt.Errorf("MCP 输入帧超出最大丢弃上限 (%d 字节)，终止会话", maxDiscard)
		}
		if sliceErr == nil {
			return buf, tooLarge, nil
		}
		if errors.Is(sliceErr, bufio.ErrBufferFull) {
			continue
		}
		return buf, tooLarge, sliceErr
	}
}

type mcpJSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpJSONRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func runCLIMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	defaultProfile := fs.String("profile", "", cliText("指定默认模型配置方案名称", "Default profile name for MCP compile/validate calls"))
	defaultStrategy := fs.String("strategy", "auto", cliText("默认编译策略：auto | local | local_fast | deep", "Default compile strategy: auto | local | local_fast | deep"))
	defaultTimeout := fs.Duration("timeout", mcpDefaultCallTimeout, cliText("单次 MCP 编译/校验工具调用默认超时上限（如 60s，最大 10m）", "Default per-call timeout for MCP compile/validate tools (e.g. 60s, max 10m)"))
	forceStdio := fs.Bool("stdio", false, cliText("强制以 stdio JSON-RPC 模式启动（跳过交互式终端 TTY 检测）", "Force stdio JSON-RPC mode even on interactive TTY"))
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("mcp", stdout, stderr)
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "[Error] "+cliText("babel mcp 不接受多余位置参数", "babel mcp accepts no positional arguments"))
		return 2
	}
	if err := validateMCPIdentifier("profile", *defaultProfile, maxMCPIdentifierBytes); err != nil {
		fmt.Fprintf(stderr, "[Error] %v\n", err)
		return 2
	}
	normStrategy := normalizeMCPCompileStrategy(*defaultStrategy)
	if normStrategy == "" {
		fmt.Fprintf(stderr, cliText(
			"[Error] 无效编译策略 %q；仅支持 auto / local / local_fast / deep\n",
			"[Error] invalid compile strategy %q; expected auto, local, local_fast, or deep\n",
		), *defaultStrategy)
		return 2
	}
	if *defaultTimeout <= 0 || *defaultTimeout > mcpMaxCallTimeout {
		fmt.Fprintf(stderr, cliText(
			"[Error] -timeout 必须大于 0 且不超过 %s\n",
			"[Error] -timeout must be > 0 and <= %s\n",
		), mcpMaxCallTimeout)
		return 2
	}
	if !*forceStdio && isMCPStdinTTY(stdin) {
		writeMCPTTYGuidance(stderr)
		return 0
	}

	initDiskCache()
	_, _ = reloadDomains()

	reader := bufio.NewReaderSize(stdin, 64*1024)
	profName := strings.TrimSpace(*defaultProfile)
	for {
		lineBytes, tooLarge, readErr := readBoundedMCPLine(reader, maxMCPLineBytes)
		if tooLarge {
			if err := writeMCPJSONLine(stdout, &mcpJSONRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &mcpRPCError{Code: -32600, Message: fmt.Sprintf("invalid request: line exceeds %d byte limit", maxMCPLineBytes)},
			}); err != nil {
				fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("写入 MCP 响应失败", "failed to write MCP response"), err)
				return 1
			}
		} else if len(bytes.TrimSpace(lineBytes)) > 0 {
			resp := handleMCPLineWithTimeout(lineBytes, profName, normStrategy, *defaultTimeout)
			if resp != nil {
				if err := writeMCPJSONLine(stdout, resp); err != nil {
					fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("写入 MCP 响应失败", "failed to write MCP response"), err)
					return 1
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			fmt.Fprintf(stderr, "[Error] %s: %v\n", cliText("读取 MCP 输入失败", "failed to read MCP input"), readErr)
			return 1
		}
	}
	return 0
}

func writeMCPJSONLine(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func normalizeMCPCompileStrategy(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "local_fast" {
		return "local"
	}
	return normalizeCompileStrategy(trimmed)
}

func sanitizeMCPText(raw string, maxRunes int) string {
	cleaned := redactSecrets(redactURLQuerySecret(raw))
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if r < 0x20 || r == 0x7f {
			if r == '\n' || r == '\t' {
				b.WriteRune(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if maxRunes > 0 {
		out = truncateRunes(out, maxRunes)
	}
	return out
}

func sanitizeMCPError(err error) string {
	if err == nil {
		return ""
	}
	sanitized := sanitizeOutboundError(err)
	if sanitized == nil {
		return ""
	}
	return sanitizeMCPText(sanitized.Error(), maxMCPErrorRunes)
}

func sanitizeMCPLoopbackAddrError(rawAddr string, err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	trimmed := strings.TrimSpace(rawAddr)
	if trimmed != "" {
		if safeAddr := sanitizeDoctorProbeAddr(trimmed); safeAddr != "" && safeAddr != trimmed {
			msg = strings.ReplaceAll(msg, trimmed, safeAddr)
		}
	}
	return sanitizeMCPText(msg, maxMCPErrorRunes)
}

func isValidMCPRequestID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	if trimmed[0] == '"' {
		var s string
		return json.Unmarshal(trimmed, &s) == nil
	}
	if trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9') {
		var n json.Number
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&n); err != nil {
			return false
		}
		var trailing any
		return dec.Decode(&trailing) == io.EOF
	}
	return false
}

func validateMCPIdentifier(field, val string, maxBytes int) error {
	if !utf8.ValidString(val) {
		return fmt.Errorf("%s must be valid UTF-8", field)
	}
	if len(val) > maxBytes {
		return fmt.Errorf("%s exceeds %d byte limit", field, maxBytes)
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s contains invalid control characters", field)
		}
	}
	return nil
}

func validateMCPDomains(domains []string) error {
	if len(domains) > maxMCPDomainItems {
		return fmt.Errorf("domains exceeds %d item limit", maxMCPDomainItems)
	}
	for _, raw := range domains {
		if err := validateMCPIdentifier("domains[]", raw, 64); err != nil {
			return err
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return fmt.Errorf("domains[] must not contain empty values")
		}
		if strings.EqualFold(trimmed, "auto") {
			continue
		}
		if !validDomainName(trimmed) {
			return fmt.Errorf("invalid domain name %q", truncateRunes(trimmed, 40))
		}
	}
	return nil
}

func validateMCPKeywords(keywords []string) error {
	if len(keywords) > maxMCPKeywordItems {
		return fmt.Errorf("required_keywords exceeds %d item limit", maxMCPKeywordItems)
	}
	for _, kw := range keywords {
		if !utf8.ValidString(kw) {
			return fmt.Errorf("required_keywords[] must be valid UTF-8")
		}
		if len(kw) > maxMCPKeywordBytes {
			return fmt.Errorf("required_keywords[] item exceeds %d byte limit", maxMCPKeywordBytes)
		}
		for _, r := range kw {
			if r < 0x20 && r != '\t' || r == 0x7f {
				return fmt.Errorf("required_keywords[] contains invalid control characters")
			}
		}
	}
	return nil
}

func validateMCPTextBound(label, text string, emptyMsg string) string {
	if strings.TrimSpace(text) == "" {
		return emptyMsg
	}
	if !utf8.ValidString(text) {
		return fmt.Sprintf("%s必须是有效 UTF-8 文本", label)
	}
	if len(text) > maxMCPTextBytes {
		return fmt.Sprintf("%s超过 %d 字节上限", label, maxMCPTextBytes)
	}
	return ""
}

func isValidMCPProtocolVersion(v string) bool {
	if len(v) == 0 || len(v) > 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

func handleMCPLine(rawLine []byte, defaultProfile, defaultStrategy string) *mcpJSONRPCResponse {
	return handleMCPLineWithTimeout(rawLine, defaultProfile, defaultStrategy, mcpDefaultCallTimeout)
}

func handleMCPLineWithTimeout(rawLine []byte, defaultProfile, defaultStrategy string, defaultTimeout time.Duration) *mcpJSONRPCResponse {
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 {
		return nil
	}
	if !json.Valid(trimmed) {
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &mcpRPCError{Code: -32700, Message: "Parse error: invalid JSON"},
		}
	}
	if trimmed[0] != '{' {
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &mcpRPCError{Code: -32600, Message: "Invalid Request: expected a JSON object"},
		}
	}
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawObj); err != nil {
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &mcpRPCError{Code: -32600, Message: "Invalid Request: expected a JSON object"},
		}
	}

	rawID, hasID := rawObj["id"]
	isNotification := !hasID
	respID := json.RawMessage("null")
	if hasID {
		if !isValidMCPRequestID(rawID) {
			return &mcpJSONRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &mcpRPCError{Code: -32600, Message: "Invalid Request: id must be a string, number, or null"},
			}
		}
		respID = rawID
	}

	var jsonrpcVer string
	if rawVer, ok := rawObj["jsonrpc"]; !ok || json.Unmarshal(rawVer, &jsonrpcVer) != nil || jsonrpcVer != "2.0" {
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      respID,
			Error:   &mcpRPCError{Code: -32600, Message: `Invalid Request: jsonrpc must be "2.0"`},
		}
	}

	var method string
	if rawMethod, ok := rawObj["method"]; !ok || json.Unmarshal(rawMethod, &method) != nil || strings.TrimSpace(method) == "" {
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      respID,
			Error:   &mcpRPCError{Code: -32600, Message: "Invalid Request: method must be a non-empty string"},
		}
	}

	if isNotification {
		return nil
	}

	req := mcpJSONRPCRequest{
		JSONRPC: jsonrpcVer,
		ID:      respID,
		Method:  method,
		Params:  rawObj["params"],
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(bytes.TrimSpace(req.Params)) > 0 {
			_ = json.Unmarshal(req.Params, &p)
		}
		protoVer := mcpDefaultProtocolVersion
		if candidate := strings.TrimSpace(p.ProtocolVersion); isValidMCPProtocolVersion(candidate) {
			protoVer = candidate
		}
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protoVer,
				"capabilities": map[string]any{
					"tools":     map[string]any{"listChanged": false},
					"resources": map[string]any{"subscribe": false, "listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    "babel-compiler",
					"version": version,
				},
				"instructions": mcpServerInstructions,
			},
		}
	case "ping":
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}
	case "tools/list":
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": mcpToolDefinitions(),
			},
		}
	case "tools/call":
		res, rpcErr := handleMCPToolsCallWithTimeout(req.Params, defaultProfile, defaultStrategy, defaultTimeout)
		if rpcErr != nil {
			return &mcpJSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   rpcErr,
			}
		}
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}
	case "resources/list":
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"resources": mcpResourceDefinitions(),
			},
		}
	case "resources/read":
		res, rpcErr := handleMCPResourcesRead(req.Params, defaultProfile)
		if rpcErr != nil {
			return &mcpJSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   rpcErr,
			}
		}
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}
	default:
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", sanitizeMCPText(req.Method, 80))},
		}
	}
}

func mcpToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "babel_compile",
			"description": "Compile a prompt or specification into high-density self-explanatory Babel output without any private codebook or legend.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"text"},
				"properties": map[string]any{
					"text":                 map[string]any{"type": "string", "description": "Source prompt or specification text"},
					"strategy":             map[string]any{"type": "string", "enum": []string{"auto", "local", "local_fast", "deep"}},
					"domains":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": `Optional domain dictionaries or ["auto"] for automatic prompt domain matching`},
					"required_keywords":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"verify":               map[string]any{"type": "boolean"},
					"strict_gate":          map[string]any{"type": "boolean"},
					"parallel_chunks":      map[string]any{"type": "boolean"},
					"no_cache":             map[string]any{"type": "boolean"},
					"auto_repair_literals": map[string]any{"type": "boolean"},
					"token_encoding":       map[string]any{"type": "string", "enum": []string{"estimate", "cl100k_base", "o200k_base"}},
					"profile":              map[string]any{"type": "string"},
					"validation_mode":      map[string]any{"type": "string", "enum": []string{"compare", "blind"}},
					"reader_profile":       map[string]any{"type": "string"},
					"audit_profile":        map[string]any{"type": "string"},
					"disable_thinking":     map[string]any{"type": "boolean"},
					"reasoning_effort":     map[string]any{"type": "string", "enum": []string{"default", "none", "minimal", "low"}},
					"timeout_sec":          map[string]any{"type": "number", "description": "Optional per-call timeout in seconds (default 60, max 600)"},
				},
			},
		},
		{
			"name":        "babel_analyze",
			"description": "Zero-LLM pre-flight prompt analysis: token count, protected literals ratio, lossless fast-path savings, recommended strategy, and suggested domain dictionaries.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"text"},
				"properties": map[string]any{
					"text":           map[string]any{"type": "string", "description": "Prompt text to inspect"},
					"token_encoding": map[string]any{"type": "string", "enum": []string{"estimate", "cl100k_base", "o200k_base"}},
					"profile":        map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "babel_validate",
			"description": "Validate semantic preservation between an original prompt and a compiled candidate without re-compiling.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"original", "candidate"},
				"properties": map[string]any{
					"original":          map[string]any{"type": "string"},
					"candidate":         map[string]any{"type": "string"},
					"required_keywords": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"token_encoding":    map[string]any{"type": "string", "enum": []string{"estimate", "cl100k_base", "o200k_base"}},
					"validation_mode":   map[string]any{"type": "string", "enum": []string{"compare", "blind"}},
					"profile":           map[string]any{"type": "string"},
					"reader_profile":    map[string]any{"type": "string"},
					"audit_profile":     map[string]any{"type": "string"},
					"disable_thinking":  map[string]any{"type": "boolean"},
					"reasoning_effort":  map[string]any{"type": "string", "enum": []string{"default", "none", "minimal", "low"}},
					"timeout_sec":       map[string]any{"type": "number", "description": "Optional per-call timeout in seconds (default 60, max 600)"},
				},
			},
		},
		{
			"name":        "babel_proxy_status",
			"description": "Query /healthz telemetry, latency percentiles, and optional /api/ledger summary from a verified local loopback Babel transparent proxy.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"addr": map[string]any{"type": "string", "description": "Loopback host:port (defaults to BABEL_SERVE_ADDR or 127.0.0.1:8080)"},
				},
			},
		},
		{
			"name":        "babel_doctor",
			"description": "Run local read-only Babel health checks across config, credentials, upstreams, proxy instance proof, and NO_PROXY.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"addr":    map[string]any{"type": "string", "description": "Optional loopback host:port to probe"},
					"profile": map[string]any{"type": "string", "description": "Optional profile name to inspect"},
					"probe":   map[string]any{"type": "boolean", "description": "When true, also send a minimal 1-token compiler connectivity probe"},
				},
			},
		},
		{
			"name":        "babel_proxy_ledger",
			"description": "Query /api/ledger from a verified local loopback Babel proxy for actual token savings, Dry-Run potential savings, and net USD ROI.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"addr":  map[string]any{"type": "string", "description": "Loopback host:port (defaults to BABEL_SERVE_ADDR or 127.0.0.1:8080)"},
					"range": map[string]any{"type": "string", "enum": []string{"1h", "24h", "7d"}, "description": "Time window (default 24h)"},
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Optional max ledger entries"},
				},
			},
		},
		{
			"name":        "babel_preview_compaction",
			"description": "Preview Babel's <1ms deterministic local compaction, cross-turn code-block deduplication, and tool_result distillation on text, multimodal content[], or multi-turn messages[] without calling any upstream or compiler LLM (strictly read-only).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"text": map[string]any{"type": "string", "description": "Single prompt or tool-output string to preview"},
					"role": map[string]any{"type": "string", "description": "Optional role for text or content input (default: user)"},
					"content": map[string]any{
						"description": "String or array of OpenAI/Anthropic/Responses/Gemini content blocks (non-text/image/thinking blocks preserved untouched)",
					},
					"messages": map[string]any{
						"type":        "array",
						"description": "Multi-turn array of {role, content} (string or multimodal content[]), Gemini {role, parts}, or Responses function_call_output items",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"role":         map[string]any{"type": "string"},
								"type":         map[string]any{"type": "string"},
								"content":      map[string]any{"description": "String or array of multimodal content blocks"},
								"parts":        map[string]any{"type": "array", "description": "Optional Gemini parts array"},
								"output":       map[string]any{"type": "string"},
								"call_id":      map[string]any{"type": "string"},
								"tool_call_id": map[string]any{"type": "string"},
								"name":         map[string]any{"type": "string"},
							},
						},
					},
					"token_encoding":           map[string]any{"type": "string", "enum": []string{"estimate", "cl100k_base", "o200k_base"}},
					"tool_result_distill":      map[string]any{"type": "string", "enum": []string{"off", "epoch", "aggressive"}},
					"keep_recent_tool_results": map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
					"required_keywords":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
	}
}

func makeMCPToolResult(payload any, isError bool) map[string]any {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		fallback, _ := json.Marshal(map[string]string{"error": sanitizeMCPError(err)})
		buf.Reset()
		buf.Write(fallback)
		isError = true
	}
	text := strings.TrimSpace(buf.String())
	return map[string]any{
		"content": []map[string]any{
			{
				"type": "text",
				"text": text,
			},
		},
		"isError": isError,
	}
}

func decodeMCPToolArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON data")
	}
	return nil
}

func resolveMCPCallTimeout(requestedSec float64, defaultTimeout time.Duration) (time.Duration, error) {
	if math.IsNaN(requestedSec) || math.IsInf(requestedSec, 0) {
		return 0, fmt.Errorf("timeout_sec must be finite")
	}
	if requestedSec < 0 || requestedSec > mcpMaxCallTimeout.Seconds() {
		return 0, fmt.Errorf("timeout_sec must be between 0 and %.0f seconds", mcpMaxCallTimeout.Seconds())
	}
	if requestedSec == 0 {
		if defaultTimeout <= 0 || defaultTimeout > mcpMaxCallTimeout {
			return mcpDefaultCallTimeout, nil
		}
		return defaultTimeout, nil
	}
	dur := time.Duration(requestedSec * float64(time.Second))
	if dur < 10*time.Millisecond {
		return 0, fmt.Errorf("timeout_sec must be at least 0.01 seconds when specified")
	}
	return dur, nil
}

func validateOptionalMCPProfileRef(field string, raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	if err := validateMCPIdentifier(field, *raw, maxMCPIdentifierBytes); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(*raw)
	return &trimmed, nil
}

func validateOptionalMCPReasoningEffort(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	if err := validateMCPIdentifier("reasoning_effort", *raw, 32); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(*raw)
	if err := validateReasoningEffort(trimmed); err != nil {
		return nil, err
	}
	return &trimmed, nil
}

func handleMCPToolsCall(rawParams json.RawMessage, defaultProfile, defaultStrategy string) (map[string]any, *mcpRPCError) {
	return handleMCPToolsCallWithTimeout(rawParams, defaultProfile, defaultStrategy, mcpDefaultCallTimeout)
}

func handleMCPToolsCallWithTimeout(rawParams json.RawMessage, defaultProfile, defaultStrategy string, defaultTimeout time.Duration) (map[string]any, *mcpRPCError) {
	if len(bytes.TrimSpace(rawParams)) == 0 {
		return nil, &mcpRPCError{Code: -32602, Message: "invalid params: missing params object"}
	}
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		return nil, &mcpRPCError{Code: -32602, Message: "invalid params: expected name and arguments"}
	}

	switch params.Name {
	case "babel_compile":
		var a struct {
			Text               string   `json:"text"`
			Strategy           string   `json:"strategy"`
			Domains            []string `json:"domains"`
			RequiredKeywords   []string `json:"required_keywords"`
			Verify             bool     `json:"verify"`
			StrictGate         bool     `json:"strict_gate"`
			ParallelChunks     bool     `json:"parallel_chunks"`
			NoCache            bool     `json:"no_cache"`
			AutoRepairLiterals bool     `json:"auto_repair_literals"`
			TokenEncoding      string   `json:"token_encoding"`
			Profile            string   `json:"profile"`
			ValidationMode     string   `json:"validation_mode"`
			ReaderProfile      *string  `json:"reader_profile"`
			AuditProfile       *string  `json:"audit_profile"`
			DisableThinking    *bool    `json:"disable_thinking"`
			ReasoningEffort    *string  `json:"reasoning_effort"`
			TimeoutSec         float64  `json:"timeout_sec"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(err))}
		}
		callTimeout, timeoutErr := resolveMCPCallTimeout(a.TimeoutSec, defaultTimeout)
		if timeoutErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(timeoutErr))}
		}
		for _, chk := range []struct {
			field string
			val   string
		}{
			{"strategy", a.Strategy},
			{"token_encoding", a.TokenEncoding},
			{"profile", a.Profile},
			{"validation_mode", a.ValidationMode},
		} {
			if err := validateMCPIdentifier(chk.field, chk.val, maxMCPIdentifierBytes); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(err))}
			}
		}
		if err := validateMCPDomains(a.Domains); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPKeywords(a.RequiredKeywords); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(err))}
		}
		readerPtr, readerErr := validateOptionalMCPProfileRef("reader_profile", a.ReaderProfile)
		if readerErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(readerErr))}
		}
		auditPtr, auditErr := validateOptionalMCPProfileRef("audit_profile", a.AuditProfile)
		if auditErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(auditErr))}
		}
		effortPtr, effortErr := validateOptionalMCPReasoningEffort(a.ReasoningEffort)
		if effortErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(effortErr))}
		}
		if strings.TrimSpace(a.TokenEncoding) != "" {
			if err := validateTokenEncoding(strings.TrimSpace(a.TokenEncoding)); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(err))}
			}
		}
		if strings.TrimSpace(a.ValidationMode) != "" {
			if err := validateValidationMode(strings.TrimSpace(a.ValidationMode)); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %s", sanitizeMCPError(err))}
			}
		}
		rawStrategy := firstNonEmpty(strings.TrimSpace(a.Strategy), defaultStrategy)
		strategy := normalizeMCPCompileStrategy(rawStrategy)
		if strategy == "" {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: unsupported strategy %q", sanitizeMCPText(rawStrategy, 40))}
		}
		if strings.TrimSpace(a.Text) == "" {
			return makeMCPToolResult(map[string]any{
				"status":   "noop",
				"reason":   "empty_text",
				"compiled": a.Text,
				"strategy": "passthrough",
				"message":  "编译文本为空，已原样跳过。请传入非空提示词、规范文档或格式化 JSON。",
				"hint":     "Pass non-empty prompt/spec text to babel_compile, or call babel_analyze first to inspect token savings.",
			}, false), nil
		}
		if textErr := validateMCPTextBound("编译文本", a.Text, "编译文本不能为空"); textErr != "" {
			return makeMCPToolResult(map[string]any{"error": textErr}, true), nil
		}
		profile := firstNonEmpty(strings.TrimSpace(a.Profile), defaultProfile)
		req := CompileReq{
			Text:               a.Text,
			Mode:               defaultDialectName,
			Domains:            a.Domains,
			RequiredKeywords:   a.RequiredKeywords,
			Verify:             a.Verify,
			StrictGate:         a.StrictGate,
			ParallelChunks:     a.ParallelChunks,
			NoCache:            a.NoCache,
			AutoRepairLiterals: a.AutoRepairLiterals,
			TokenEncoding:      strings.TrimSpace(a.TokenEncoding),
			Profile:            profile,
			Strategy:           strategy,
			ValidationMode:     strings.TrimSpace(a.ValidationMode),
			ReaderProfile:      readerPtr,
			AuditProfile:       auditPtr,
			DisableThinking:    a.DisableThinking,
			ReasoningEffort:    effortPtr,
		}
		callCtx, cancel := context.WithTimeout(context.Background(), callTimeout)
		res, err := doCompileContext(callCtx, req)
		cancel()
		if err != nil {
			if isMCPCompilerNotConfiguredText(err.Error()) {
				if strategy == "deep" {
					return makeMCPToolResult(map[string]any{
						"error":               sanitizeMCPError(err),
						"compiler_configured": false,
						"strategy":            strategy,
						"hint":                `strategy="deep" requires a configured compiler LLM API key. Run "babel init" or "babel -profile main -api-key <key> -save-config", or pass strategy="auto" / "local".`,
					}, true), nil
				}
				enc := strings.TrimSpace(a.TokenEncoding)
				if enc == "" {
					cfg := loadConfig()
					if p, pErr := resolveCompileProfile(cfg, CompileReq{Profile: profile}); pErr == nil {
						enc = p.TokenEncoding
					}
				}
				comp, _, _, changed := localCompressDeterministic(a.Text, enc, a.RequiredKeywords)
				localStrat := "passthrough"
				summary := "未配置编译模型 API Key，已降级为原样直通（<1ms，零 LLM 调用）。"
				if changed {
					localStrat = "local_fast"
					summary = "未配置编译模型 API Key，已自动降级为本地无损压缩（<1ms，零 LLM 调用）。"
				}
				var fallbackResp CompileResp
				if built, buildErr := buildLocalFastCompileResp(a.Text, comp, defaultDialectName, enc, localStrat, summary, false); buildErr == nil {
					fallbackResp = built
				} else {
					fallbackResp = CompileResp{Compiled: comp, Dialect: defaultDialectName, Strategy: localStrat}
				}
				return makeMCPToolResult(map[string]any{
					"status":              "local_fallback",
					"compiler_configured": false,
					"compiled":            fallbackResp.Compiled,
					"dialect":             fallbackResp.Dialect,
					"strategy":            fallbackResp.Strategy,
					"stats":               fallbackResp.Stats,
					"validation":          fallbackResp.Validation,
					"detail":              sanitizeMCPError(err),
					"hint":                "No compiler LLM API key is configured; applied <1ms lossless local fallback instead. Pass strategy=\"local\" for offline compaction, or run `babel init` / `babel -profile main -api-key <key> -save-config` to enable LLM compilation.",
				}, false), nil
			}
			payload := map[string]any{"error": sanitizeMCPError(err)}
			if res.Compiled != "" || res.Validation.Status != "" {
				payload["compiled"] = res.Compiled
				payload["dialect"] = res.Dialect
				payload["strategy"] = res.Strategy
				payload["elapsed_ms"] = res.ElapsedMs
				payload["validation"] = res.Validation
				payload["stats"] = res.Stats
			}
			return makeMCPToolResult(payload, true), nil
		}
		return makeMCPToolResult(res, false), nil

	case "babel_analyze":
		var a struct {
			Text          string `json:"text"`
			TokenEncoding string `json:"token_encoding"`
			Profile       string `json:"profile"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_analyze: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("token_encoding", a.TokenEncoding, maxMCPIdentifierBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_analyze: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("profile", a.Profile, maxMCPIdentifierBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_analyze: %s", sanitizeMCPError(err))}
		}
		if strings.TrimSpace(a.TokenEncoding) != "" {
			if err := validateTokenEncoding(strings.TrimSpace(a.TokenEncoding)); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_analyze: %s", sanitizeMCPError(err))}
			}
		}
		if strings.TrimSpace(a.Text) == "" {
			return makeMCPToolResult(map[string]any{
				"status":               "empty",
				"recommended_strategy": "passthrough",
				"original_tokens":      0,
				"message":              "分析文本为空，无需压缩。请传入非空提示词或工具输出文本。",
				"hint":                 "Pass non-empty text to babel_analyze for zero-LLM token breakdown and strategy recommendation.",
			}, false), nil
		}
		if textErr := validateMCPTextBound("分析文本", a.Text, "分析文本不能为空"); textErr != "" {
			return makeMCPToolResult(map[string]any{"error": textErr}, true), nil
		}
		var profilePtr *Profile
		var profileWarning string
		profName := firstNonEmpty(strings.TrimSpace(a.Profile), defaultProfile)
		if profName != "" || strings.TrimSpace(a.TokenEncoding) == "" {
			cfg := loadConfig()
			if prof, profErr := resolveCompileProfile(cfg, CompileReq{Profile: profName}); profErr == nil {
				profilePtr = &prof
			} else if strings.TrimSpace(a.Profile) != "" {
				profileWarning = sanitizeMCPError(profErr)
			}
		}
		analysis, err := analyzePrompt(a.Text, strings.TrimSpace(a.TokenEncoding), profilePtr)
		if err != nil {
			return makeMCPToolResult(map[string]any{"error": sanitizeMCPError(err)}, true), nil
		}
		if profileWarning != "" {
			return makeMCPToolResult(map[string]any{
				"status":   "profile_fallback",
				"warning":  profileWarning,
				"analysis": analysis,
				"hint":     "Requested profile was not found; ran zero-LLM analysis with default token encoding instead.",
			}, false), nil
		}
		return makeMCPToolResult(analysis, false), nil

	case "babel_validate":
		var a struct {
			Original         string   `json:"original"`
			Candidate        string   `json:"candidate"`
			RequiredKeywords []string `json:"required_keywords"`
			TokenEncoding    string   `json:"token_encoding"`
			ValidationMode   string   `json:"validation_mode"`
			Profile          string   `json:"profile"`
			ReaderProfile    *string  `json:"reader_profile"`
			AuditProfile     *string  `json:"audit_profile"`
			DisableThinking  *bool    `json:"disable_thinking"`
			ReasoningEffort  *string  `json:"reasoning_effort"`
			TimeoutSec       float64  `json:"timeout_sec"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(err))}
		}
		callTimeout, timeoutErr := resolveMCPCallTimeout(a.TimeoutSec, defaultTimeout)
		if timeoutErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(timeoutErr))}
		}
		for _, chk := range []struct {
			field string
			val   string
		}{
			{"token_encoding", a.TokenEncoding},
			{"validation_mode", a.ValidationMode},
			{"profile", a.Profile},
		} {
			if err := validateMCPIdentifier(chk.field, chk.val, maxMCPIdentifierBytes); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(err))}
			}
		}
		if err := validateMCPKeywords(a.RequiredKeywords); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(err))}
		}
		readerPtr, readerErr := validateOptionalMCPProfileRef("reader_profile", a.ReaderProfile)
		if readerErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(readerErr))}
		}
		auditPtr, auditErr := validateOptionalMCPProfileRef("audit_profile", a.AuditProfile)
		if auditErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(auditErr))}
		}
		effortPtr, effortErr := validateOptionalMCPReasoningEffort(a.ReasoningEffort)
		if effortErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(effortErr))}
		}
		if strings.TrimSpace(a.TokenEncoding) != "" {
			if err := validateTokenEncoding(strings.TrimSpace(a.TokenEncoding)); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(err))}
			}
		}
		if strings.TrimSpace(a.ValidationMode) != "" {
			if err := validateValidationMode(strings.TrimSpace(a.ValidationMode)); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %s", sanitizeMCPError(err))}
			}
		}
		if strings.TrimSpace(a.Original) == "" || strings.TrimSpace(a.Candidate) == "" {
			return makeMCPToolResult(map[string]any{
				"status":  "skipped",
				"reason":  "empty_input",
				"message": "原文和候选文本均需为非空内容才能执行语义校验。",
				"hint":    "Provide both non-empty 'original' and 'candidate' strings to babel_validate.",
			}, false), nil
		}
		if textErr := validateMCPTextBound("原文", a.Original, "原文和候选必须是非空 UTF-8 文本"); textErr != "" {
			return makeMCPToolResult(map[string]any{"error": textErr}, true), nil
		}
		if textErr := validateMCPTextBound("候选文本", a.Candidate, "原文和候选必须是非空 UTF-8 文本"); textErr != "" {
			return makeMCPToolResult(map[string]any{"error": textErr}, true), nil
		}
		profile := firstNonEmpty(strings.TrimSpace(a.Profile), defaultProfile)
		req := CompileReq{
			Text:             a.Original,
			RequiredKeywords: a.RequiredKeywords,
			TokenEncoding:    strings.TrimSpace(a.TokenEncoding),
			ValidationMode:   strings.TrimSpace(a.ValidationMode),
			Profile:          profile,
			ReaderProfile:    readerPtr,
			AuditProfile:     auditPtr,
			DisableThinking:  a.DisableThinking,
			ReasoningEffort:  effortPtr,
		}
		startedAt := time.Now()
		callCtx, cancel := context.WithTimeout(context.Background(), callTimeout)
		result, _, err := validateCandidateContext(callCtx, req, a.Candidate)
		cancel()
		if err != nil {
			if isMCPCompilerNotConfiguredText(err.Error()) {
				return makeMCPToolResult(map[string]any{
					"status":              "local_only",
					"compiler_configured": false,
					"detail":              sanitizeMCPError(err),
					"hint":                "LLM semantic audit requires a configured compiler/auditor API key. Run `babel init` or `babel -profile main -api-key <key> -save-config`.",
				}, false), nil
			}
			return makeMCPToolResult(map[string]any{"error": sanitizeMCPError(err)}, true), nil
		}
		encoding := ""
		cfg := loadConfig()
		if p, profErr := resolveCompileProfile(cfg, req); profErr == nil {
			encoding = p.TokenEncoding
		}
		var statsCarrier CompileResp
		statsCarrier.Compiled = a.Candidate
		_ = fillCompileStats(&statsCarrier, a.Original, encoding)
		if isMCPValidationCompilerUnconfigured(result) {
			return makeMCPToolResult(map[string]any{
				"status":              "local_only",
				"compiler_configured": false,
				"validation":          result,
				"elapsed_ms":          time.Since(startedAt).Milliseconds(),
				"stats":               statsCarrier.Stats,
				"hint":                "Deterministic local literal/structure checks passed, but LLM semantic audit requires a configured compiler/auditor API key. Run `babel init` or `babel -profile main -api-key <key> -save-config`.",
			}, false), nil
		}
		return makeMCPToolResult(map[string]any{
			"validation": result,
			"elapsed_ms": time.Since(startedAt).Milliseconds(),
			"stats":      statsCarrier.Stats,
		}, result.Status == "error"), nil

	case "babel_proxy_status":
		var a struct {
			Addr string `json:"addr"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_proxy_status: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("addr", a.Addr, maxMCPAddrBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_proxy_status: %s", sanitizeMCPError(err))}
		}
		rawAddr := firstNonEmpty(strings.TrimSpace(a.Addr), strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), "127.0.0.1:8080")
		host, port, err := loopbackListenAddress(rawAddr)
		if err != nil {
			return makeMCPToolResult(map[string]any{"error": sanitizeMCPLoopbackAddrError(rawAddr, err)}, true), nil
		}
		listenAddr := net.JoinHostPort(host, port)
		targetURL := "http://" + listenAddr + "/healthz"
		verifiedAddr, _, alive := checkRunningBabelProxyWithToken(listenAddr)
		if !alive {
			return makeMCPToolResult(map[string]any{
				"status":         "offline",
				"running":        false,
				"instance_proof": false,
				"target":         targetURL,
				"hint":           fmt.Sprintf("No verified Babel transparent proxy is running at %s. Start it with `babel -serve %s` or `babel daemon start`, or use `babel_compile` / `babel_analyze` offline with strategy=local.", listenAddr, listenAddr),
			}, false), nil
		}
		client := newLocalProbeHTTPClient(verifiedAddr, 5*time.Second)
		resp, err := client.Get("http://" + verifiedAddr + "/healthz")
		if err != nil {
			return makeMCPToolResult(map[string]any{
				"status":  "offline",
				"running": false,
				"target":  targetURL,
				"detail":  sanitizeMCPError(err),
				"hint":    fmt.Sprintf("Babel transparent proxy is not reachable at %s.", listenAddr),
			}, false), nil
		}
		defer resp.Body.Close()
		bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if readErr != nil {
			return makeMCPToolResult(map[string]any{
				"error": fmt.Sprintf("读取 /healthz 响应失败: %s", sanitizeMCPError(readErr)),
			}, true), nil
		}
		if resp.StatusCode != http.StatusOK {
			return makeMCPToolResult(map[string]any{
				"error": fmt.Sprintf("健康检查返回 HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200)),
			}, true), nil
		}
		var payload map[string]any
		if err := json.Unmarshal(bodyBytes, &payload); err != nil {
			return makeMCPToolResult(map[string]any{
				"error": fmt.Sprintf("解析 /healthz JSON 失败: %s", sanitizeMCPError(err)),
			}, true), nil
		}
		payload["instance_proof"] = true
		if ledgerDoc, _, lErr := fetchVerifiedProxyLedger(verifiedAddr, "24h", 0); lErr == nil && ledgerDoc != nil {
			payload["ledger"] = ledgerDoc
		}
		return makeMCPToolResult(payload, false), nil

	case "babel_doctor":
		var a struct {
			Addr    string `json:"addr"`
			Profile string `json:"profile"`
			Probe   bool   `json:"probe"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_doctor: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("addr", a.Addr, maxMCPAddrBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_doctor: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("profile", a.Profile, maxMCPIdentifierBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_doctor: %s", sanitizeMCPError(err))}
		}
		docArgs := []string{"-json"}
		if p := firstNonEmpty(strings.TrimSpace(a.Profile), defaultProfile); p != "" {
			docArgs = append(docArgs, "-profile", p)
		}
		if addr := strings.TrimSpace(a.Addr); addr != "" {
			host, port, err := loopbackListenAddress(addr)
			if err != nil {
				return makeMCPToolResult(map[string]any{"error": sanitizeMCPLoopbackAddrError(addr, err)}, true), nil
			}
			docArgs = append(docArgs, "-serve", net.JoinHostPort(host, port))
		}
		if a.Probe {
			docArgs = append(docArgs, "-probe")
		}
		var outBuf, errBuf bytes.Buffer
		_ = runCLIDoctor(docArgs, &outBuf, &errBuf)
		var report doctorReport
		if err := json.Unmarshal(outBuf.Bytes(), &report); err != nil {
			return makeMCPToolResult(map[string]any{
				"error": fmt.Sprintf("failed to parse doctor report: %s", sanitizeMCPText(firstNonEmpty(errBuf.String(), outBuf.String(), err.Error()), 300)),
			}, true), nil
		}
		report.Summary = sanitizeMCPText(report.Summary, 0)
		for i := range report.Checks {
			report.Checks[i].Summary = sanitizeMCPText(report.Checks[i].Summary, 0)
			if report.Checks[i].Detail != "" {
				report.Checks[i].Detail = sanitizeMCPText(report.Checks[i].Detail, 0)
			}
			if report.Checks[i].Hint != "" {
				report.Checks[i].Hint = sanitizeMCPText(report.Checks[i].Hint, 0)
			}
			if report.Checks[i].FixCmd != "" {
				report.Checks[i].FixCmd = sanitizeMCPText(report.Checks[i].FixCmd, 0)
			}
		}
		return makeMCPToolResult(report, false), nil

	case "babel_proxy_ledger":
		var a struct {
			Addr  string `json:"addr"`
			Range string `json:"range"`
			Limit int    `json:"limit"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_proxy_ledger: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("addr", a.Addr, maxMCPAddrBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_proxy_ledger: %s", sanitizeMCPError(err))}
		}
		rng := firstNonEmpty(strings.TrimSpace(a.Range), "24h")
		switch rng {
		case "1h", "24h", "7d":
		default:
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_proxy_ledger: unsupported range %q", sanitizeMCPText(rng, 20))}
		}
		if a.Limit < 0 || a.Limit > 200 {
			return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_proxy_ledger: limit must be between 0 and 200"}
		}
		rawAddr := firstNonEmpty(strings.TrimSpace(a.Addr), strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), "127.0.0.1:8080")
		host, port, err := loopbackListenAddress(rawAddr)
		if err != nil {
			return makeMCPToolResult(map[string]any{"error": sanitizeMCPLoopbackAddrError(rawAddr, err)}, true), nil
		}
		listenAddr := net.JoinHostPort(host, port)
		verifiedAddr, _, alive := checkRunningBabelProxyWithToken(listenAddr)
		if !alive {
			return makeMCPToolResult(map[string]any{
				"status":         "offline",
				"running":        false,
				"instance_proof": false,
				"target":         "http://" + listenAddr + "/api/ledger",
				"hint":           fmt.Sprintf("No verified Babel transparent proxy is running at %s. Start it with `babel -serve %s`.", listenAddr, listenAddr),
			}, false), nil
		}
		ledgerDoc, statusCode, err := fetchVerifiedProxyLedger(verifiedAddr, rng, a.Limit)
		if err != nil {
			hint := ""
			if statusCode == http.StatusUnauthorized {
				hint = "Proxy /api/ledger requires BABEL_AUTH_TOKEN to be set in the environment."
			}
			res := map[string]any{"error": sanitizeMCPError(err)}
			if hint != "" {
				res["hint"] = hint
			}
			return makeMCPToolResult(res, true), nil
		}
		ledgerDoc["instance_proof"] = true
		return makeMCPToolResult(ledgerDoc, false), nil

	case "babel_preview_compaction":
		if len(params.Arguments) > maxMCPTextBytes {
			return makeMCPToolResult(map[string]any{"error": fmt.Sprintf("total preview content exceeds %d bytes", maxMCPTextBytes)}, true), nil
		}
		if err := validateMCPJSONBounds(params.Arguments, maxMCPJSONDepth, maxMCPJSONNodes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
		}
		var a struct {
			Text                  *string           `json:"text"`
			Role                  string            `json:"role"`
			Content               json.RawMessage   `json:"content"`
			Messages              []json.RawMessage `json:"messages"`
			TokenEncoding         string            `json:"token_encoding"`
			ToolResultDistill     string            `json:"tool_result_distill"`
			KeepRecentToolResults *int              `json:"keep_recent_tool_results"`
			RequiredKeywords      []string          `json:"required_keywords"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
		}
		hasText := a.Text != nil
		hasContent := len(bytes.TrimSpace(a.Content)) > 0 && !bytes.Equal(bytes.TrimSpace(a.Content), []byte("null"))
		hasMessages := a.Messages != nil
		inputModes := 0
		if hasText {
			inputModes++
		}
		if hasContent {
			inputModes++
		}
		if hasMessages {
			inputModes++
		}
		if inputModes == 0 {
			return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: one of text, content, or messages is required"}
		}
		if inputModes > 1 {
			return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: specify only one of text, content, or messages"}
		}
		if hasMessages && len(a.Messages) == 0 {
			return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: messages must be a non-empty array"}
		}
		if len(a.Messages) > 512 {
			return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: messages exceeds 512 items"}
		}
		if err := validateMCPIdentifier("role", a.Role, maxMCPIdentifierBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("token_encoding", a.TokenEncoding, maxMCPIdentifierBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPIdentifier("tool_result_distill", a.ToolResultDistill, maxMCPIdentifierBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
		}
		if err := validateMCPKeywords(a.RequiredKeywords); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
		}
		enc := strings.TrimSpace(a.TokenEncoding)
		if enc != "" {
			if err := validateTokenEncoding(enc); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
			}
		} else {
			cfg := loadConfig()
			if p, pErr := resolveCompileProfile(cfg, CompileReq{Profile: defaultProfile}); pErr == nil {
				enc = p.TokenEncoding
			}
		}
		distillMode := firstNonEmpty(strings.TrimSpace(a.ToolResultDistill), "epoch")
		switch distillMode {
		case "off", "epoch", "aggressive":
		default:
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: unsupported tool_result_distill %q", sanitizeMCPText(distillMode, 32))}
		}
		keepRecent := 2
		if !hasMessages {
			keepRecent = 0
		}
		if a.KeepRecentToolResults != nil {
			if *a.KeepRecentToolResults < 0 || *a.KeepRecentToolResults > 100 {
				return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: keep_recent_tool_results must be between 0 and 100"}
			}
			keepRecent = *a.KeepRecentToolResults
		}

		parsedInput, rpcErr, toolErr := parseMCPPreviewInput(a.Text, a.Role, a.Content, a.Messages)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if toolErr != "" {
			return makeMCPToolResult(map[string]any{"error": sanitizeMCPText(toolErr, maxMCPErrorRunes)}, true), nil
		}
		return makeMCPToolResult(runMCPPreviewCompactionInput(parsedInput, enc, distillMode, keepRecent, a.RequiredKeywords), false), nil

	default:
		return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", sanitizeMCPText(params.Name, 80))}
	}
}

const (
	maxMCPPreviewBlocks = 2048
	maxMCPJSONDepth     = 64
	maxMCPJSONNodes     = 4096
)

func validateMCPJSONBounds(raw []byte, maxDepth, maxNodes int) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	depth := 0
	nodes := 0
	inObject := make([]bool, maxDepth+1)
	expectKey := make([]bool, maxDepth+1)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				if depth > 0 && inObject[depth] {
					expectKey[depth] = true
				}
				depth++
				if depth > maxDepth {
					return fmt.Errorf("JSON nesting depth exceeds %d limit", maxDepth)
				}
				inObject[depth] = (delim == '{')
				expectKey[depth] = (delim == '{')
				nodes++
				if nodes > maxNodes {
					return fmt.Errorf("JSON node count exceeds %d limit", maxNodes)
				}
			case '}', ']':
				depth--
			}
			continue
		}
		if depth > 0 && inObject[depth] && expectKey[depth] {
			expectKey[depth] = false
			continue
		}
		if depth > 0 && inObject[depth] {
			expectKey[depth] = true
		}
		nodes++
		if nodes > maxNodes {
			return fmt.Errorf("JSON node count exceeds %d limit", maxNodes)
		}
	}
}

type mcpPreviewInputMode string

const (
	mcpPreviewModeText     mcpPreviewInputMode = "text"
	mcpPreviewModeContent  mcpPreviewInputMode = "content"
	mcpPreviewModeMessages mcpPreviewInputMode = "messages"
)

type mcpPreviewParsedMessage struct {
	Index      int
	Role       string
	CallID     string
	ToolName   string
	RawType    string // e.g. "function_call_output"
	HasContent bool
	ContentVal any // string or []any (cloned)
	HasParts   bool
	PartsVal   []any // cloned Gemini parts
	HasOutput  bool
	OutputVal  string
	Blocks     []*mcpPreviewBlock
}

type mcpPreviewBlock struct {
	GlobalIdx        int
	MsgIdx           int
	BlockIdx         int
	SubBlockIdx      int
	Role             string
	BlockType        string
	IsToolResult     bool
	PreservedNonText bool
	CallID           string
	ToolName         string
	OrigText         string
	CompText         string
	OrigTokens       int
	CompTokens       int
	Changed          bool
	Method           string
	applyCompacted   func(compacted string)
}

type mcpPreviewParsedInput struct {
	Mode     mcpPreviewInputMode
	Messages []*mcpPreviewParsedMessage
	Blocks   []*mcpPreviewBlock
}

func isMCPToolRole(role string) bool {
	r := strings.TrimSpace(role)
	return strings.EqualFold(r, "tool") || strings.EqualFold(r, "tool_result")
}

func sanitizeMCPMultilineText(raw string) string {
	cleaned := redactSecrets(redactURLQuerySecret(raw))
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if r < 0x20 || r == 0x7f {
			if r == '\n' || r == '\t' {
				b.WriteRune(r)
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func redactMCPJSONValue(v any) any {
	nodes := 0
	return redactMCPJSONValueBounded(v, 0, &nodes)
}

func redactMCPJSONValueBounded(v any, depth int, nodes *int) any {
	if depth > maxMCPJSONDepth {
		return "[max_depth_exceeded]"
	}
	*nodes++
	if *nodes > maxMCPJSONNodes {
		return "[max_nodes_exceeded]"
	}
	switch x := v.(type) {
	case string:
		return sanitizeMCPMultilineText(x)
	case []any:
		out := make([]any, 0, len(x))
		for _, item := range x {
			if *nodes >= maxMCPJSONNodes {
				out = append(out, "[max_nodes_exceeded]")
				break
			}
			out = append(out, redactMCPJSONValueBounded(item, depth+1, nodes))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			safeKey := sanitizeMCPText(k, 0)
			if *nodes >= maxMCPJSONNodes {
				out[safeKey] = "[max_nodes_exceeded]"
				break
			}
			out[safeKey] = redactMCPJSONValueBounded(val, depth+1, nodes)
		}
		return out
	default:
		return v
	}
}

func parseMCPPreviewInput(textPtr *string, role string, rawContent json.RawMessage, rawMessages []json.RawMessage) (*mcpPreviewParsedInput, *mcpRPCError, string) {
	if len(rawContent) > maxMCPTextBytes {
		return nil, nil, fmt.Sprintf("total preview content exceeds %d bytes", maxMCPTextBytes)
	}
	if len(rawMessages) > 0 {
		rawSum := 0
		for _, rm := range rawMessages {
			rawSum += len(rm)
			if rawSum > maxMCPTextBytes {
				return nil, nil, fmt.Sprintf("total preview content exceeds %d bytes", maxMCPTextBytes)
			}
		}
	}
	parsed := &mcpPreviewParsedInput{}
	totalBytes := 0

	addTextCheck := func(label, s string) string {
		if !utf8.ValidString(s) {
			return fmt.Sprintf("%s must be valid UTF-8", label)
		}
		totalBytes += len(s)
		if totalBytes > maxMCPTextBytes {
			return fmt.Sprintf("total preview content exceeds %d bytes", maxMCPTextBytes)
		}
		return ""
	}
	addBlock := func(msg *mcpPreviewParsedMessage, blk *mcpPreviewBlock) *mcpRPCError {
		if len(parsed.Blocks) >= maxMCPPreviewBlocks {
			return &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: content exceeds %d blocks", maxMCPPreviewBlocks)}
		}
		blk.GlobalIdx = len(parsed.Blocks)
		parsed.Blocks = append(parsed.Blocks, blk)
		msg.Blocks = append(msg.Blocks, blk)
		return nil
	}

	addPreserved := func(msg *mcpPreviewParsedMessage, bIdx, subIdx int, blkRole, blkType string) *mcpRPCError {
		return addBlock(msg, &mcpPreviewBlock{
			MsgIdx:           msg.Index,
			BlockIdx:         bIdx,
			SubBlockIdx:      subIdx,
			Role:             blkRole,
			BlockType:        blkType,
			PreservedNonText: true,
			Method:           "preserved_non_text",
		})
	}
	addTextSlot := func(msg *mcpPreviewParsedMessage, bIdx, subIdx int, blkRole, blkType string, isTool bool, callID, toolName, label, txt string, apply func(string)) (*mcpRPCError, string) {
		if tErr := addTextCheck(label, txt); tErr != "" {
			return nil, tErr
		}
		return addBlock(msg, &mcpPreviewBlock{
			MsgIdx:         msg.Index,
			BlockIdx:       bIdx,
			SubBlockIdx:    subIdx,
			Role:           blkRole,
			BlockType:      blkType,
			IsToolResult:   isTool,
			CallID:         strings.TrimSpace(callID),
			ToolName:       strings.TrimSpace(toolName),
			OrigText:       txt,
			applyCompacted: apply,
		}), ""
	}

	parseBlocksArray := func(msg *mcpPreviewParsedMessage, items []any, labelPrefix string) (*mcpRPCError, string) {
		msgRoleIsTool := isMCPToolRole(msg.Role)
		for bIdx, rawItem := range items {
			partMap, ok := rawItem.(map[string]any)
			if !ok {
				return &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s[%d] must be a JSON object", labelPrefix, bIdx)}, ""
			}
			lowerType := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", partMap["type"])))
			if partMap["type"] == nil {
				lowerType = ""
			}

			// 1. Explicit non-text / image / thinking / signed / tool-call blocks are preserved untouched.
			if thoughtFlag, ok := partMap["thought"].(bool); ok && thoughtFlag {
				if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, "thought"); rpcErr != nil {
					return rpcErr, ""
				}
				continue
			}
			preservedGeminiKey := ""
			for _, k := range []string{
				"thoughtSignature", "thought_signature",
				"inlineData", "inline_data",
				"fileData", "file_data",
				"functionCall", "function_call",
				"executableCode", "executable_code",
				"codeExecutionResult", "code_execution_result",
			} {
				if _, exists := partMap[k]; exists {
					preservedGeminiKey = k
					break
				}
			}
			if preservedGeminiKey != "" {
				if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, preservedGeminiKey); rpcErr != nil {
					return rpcErr, ""
				}
				continue
			}

			// 2. Gemini functionResponse / function_response part.
			fnRespKey := "functionResponse"
			fnResp, hasFnResp := partMap[fnRespKey].(map[string]any)
			if !hasFnResp {
				fnRespKey = "function_response"
				fnResp, hasFnResp = partMap[fnRespKey].(map[string]any)
			}
			if hasFnResp {
				fnName, _ := fnResp["name"].(string)
				if respMap, ok := fnResp["response"].(map[string]any); ok {
					matchedField := false
					for _, fieldKey := range []string{"output", "result", "content"} {
						if txt, ok := respMap[fieldKey].(string); ok {
							matchedField = true
							targetMap, k := respMap, fieldKey
							if rpcErr, tErr := addTextSlot(msg, bIdx, -1, "tool_result", fnRespKey, true, "", fnName, fmt.Sprintf("%s[%d].%s.response.%s", labelPrefix, bIdx, fnRespKey, fieldKey), txt, func(c string) {
								targetMap[k] = c
							}); rpcErr != nil || tErr != "" {
								return rpcErr, tErr
							}
						}
					}
					if matchedField {
						continue
					}
				}
				if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, fnRespKey); rpcErr != nil {
					return rpcErr, ""
				}
				continue
			}
			if _, exists := partMap["functionResponse"]; exists {
				if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, "functionResponse"); rpcErr != nil {
					return rpcErr, ""
				}
				continue
			}
			if _, exists := partMap["function_response"]; exists {
				if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, "function_response"); rpcErr != nil {
					return rpcErr, ""
				}
				continue
			}

			// 3. OpenAI / Anthropic / Responses typed blocks.
			switch lowerType {
			case "text", "input_text", "output_text":
				txt, ok := partMap["text"].(string)
				if !ok {
					if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, lowerType); rpcErr != nil {
						return rpcErr, ""
					}
					continue
				}
				target := partMap
				if rpcErr, tErr := addTextSlot(msg, bIdx, -1, msg.Role, lowerType, msgRoleIsTool, msg.CallID, msg.ToolName, fmt.Sprintf("%s[%d].text", labelPrefix, bIdx), txt, func(c string) {
					target["text"] = c
				}); rpcErr != nil || tErr != "" {
					return rpcErr, tErr
				}

			case "tool_result":
				callID, _ := partMap["tool_use_id"].(string)
				if callID == "" {
					callID, _ = partMap["call_id"].(string)
				}
				toolName, _ := partMap["name"].(string)
				switch tc := partMap["content"].(type) {
				case string:
					target := partMap
					if rpcErr, tErr := addTextSlot(msg, bIdx, -1, "tool_result", "tool_result", true, callID, toolName, fmt.Sprintf("%s[%d].content", labelPrefix, bIdx), tc, func(c string) {
						target["content"] = c
					}); rpcErr != nil || tErr != "" {
						return rpcErr, tErr
					}
				case []any:
					for subIdx, rawSub := range tc {
						subMap, ok := rawSub.(map[string]any)
						if !ok {
							if rpcErr := addPreserved(msg, bIdx, subIdx, "tool_result", "tool_result:non_object"); rpcErr != nil {
								return rpcErr, ""
							}
							continue
						}
						subType := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", subMap["type"])))
						if (subType == "text" || subType == "input_text" || subType == "output_text") && subMap["text"] != nil {
							if txt, ok := subMap["text"].(string); ok {
								targetSub := subMap
								if rpcErr, tErr := addTextSlot(msg, bIdx, subIdx, "tool_result", "tool_result:"+subType, true, callID, toolName, fmt.Sprintf("%s[%d].content[%d].text", labelPrefix, bIdx, subIdx), txt, func(c string) {
									targetSub["text"] = c
								}); rpcErr != nil || tErr != "" {
									return rpcErr, tErr
								}
								continue
							}
						}
						if subType == "" || subType == "<nil>" {
							subType = "non_text"
						}
						if rpcErr := addPreserved(msg, bIdx, subIdx, "tool_result", "tool_result:"+subType); rpcErr != nil {
							return rpcErr, ""
						}
					}
				default:
					if rpcErr := addPreserved(msg, bIdx, -1, "tool_result", "tool_result"); rpcErr != nil {
						return rpcErr, ""
					}
				}

			case "function_call_output":
				callID, _ := partMap["call_id"].(string)
				toolName, _ := partMap["name"].(string)
				if outStr, ok := partMap["output"].(string); ok {
					target := partMap
					if rpcErr, tErr := addTextSlot(msg, bIdx, -1, "tool_result", "function_call_output", true, callID, toolName, fmt.Sprintf("%s[%d].output", labelPrefix, bIdx), outStr, func(c string) {
						target["output"] = c
					}); rpcErr != nil || tErr != "" {
						return rpcErr, tErr
					}
				} else if rpcErr := addPreserved(msg, bIdx, -1, "tool_result", "function_call_output"); rpcErr != nil {
					return rpcErr, ""
				}

			case "":
				// Gemini plain text part: {"text": "..."}
				if txt, ok := partMap["text"].(string); ok {
					target := partMap
					if rpcErr, tErr := addTextSlot(msg, bIdx, -1, msg.Role, "text", msgRoleIsTool, msg.CallID, msg.ToolName, fmt.Sprintf("%s[%d].text", labelPrefix, bIdx), txt, func(c string) {
						target["text"] = c
					}); rpcErr != nil || tErr != "" {
						return rpcErr, tErr
					}
				} else if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, "non_text"); rpcErr != nil {
					return rpcErr, ""
				}

			default:
				// image, image_url, input_image, document, thinking, redacted_thinking, tool_use, audio, video, etc.
				if rpcErr := addPreserved(msg, bIdx, -1, msg.Role, lowerType); rpcErr != nil {
					return rpcErr, ""
				}
			}
		}
		return nil, ""
	}

	if textPtr != nil {
		parsed.Mode = mcpPreviewModeText
		r := firstNonEmpty(strings.TrimSpace(role), "user")
		txt := *textPtr
		if tErr := addTextCheck("text", txt); tErr != "" {
			return nil, nil, tErr
		}
		msg := &mcpPreviewParsedMessage{
			Index:      0,
			Role:       r,
			HasContent: true,
			ContentVal: txt,
		}
		parsed.Messages = append(parsed.Messages, msg)
		if rpcErr := addBlock(msg, &mcpPreviewBlock{
			MsgIdx:       0,
			BlockIdx:     0,
			SubBlockIdx:  -1,
			Role:         r,
			BlockType:    "text",
			IsToolResult: isMCPToolRole(r),
			OrigText:     txt,
			applyCompacted: func(c string) {
				msg.ContentVal = c
			},
		}); rpcErr != nil {
			return nil, rpcErr, ""
		}
		return parsed, nil, ""
	}

	if len(bytes.TrimSpace(rawContent)) > 0 && !bytes.Equal(bytes.TrimSpace(rawContent), []byte("null")) {
		parsed.Mode = mcpPreviewModeContent
		r := firstNonEmpty(strings.TrimSpace(role), "user")
		trimmed := bytes.TrimSpace(rawContent)
		msg := &mcpPreviewParsedMessage{
			Index:      0,
			Role:       r,
			HasContent: true,
		}
		parsed.Messages = append(parsed.Messages, msg)
		if trimmed[0] == '"' {
			var s string
			if err := json.Unmarshal(trimmed, &s); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: invalid content string: %s", sanitizeMCPError(err))}, ""
			}
			if tErr := addTextCheck("content", s); tErr != "" {
				return nil, nil, tErr
			}
			msg.ContentVal = s
			if rpcErr := addBlock(msg, &mcpPreviewBlock{
				MsgIdx:       0,
				BlockIdx:     0,
				SubBlockIdx:  -1,
				Role:         r,
				BlockType:    "text",
				IsToolResult: isMCPToolRole(r),
				OrigText:     s,
				applyCompacted: func(c string) {
					msg.ContentVal = c
				},
			}); rpcErr != nil {
				return nil, rpcErr, ""
			}
			return parsed, nil, ""
		}
		if trimmed[0] == '[' {
			var arr []any
			if err := json.Unmarshal(trimmed, &arr); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: invalid content array: %s", sanitizeMCPError(err))}, ""
			}
			msg.ContentVal = arr
			if rpcErr, tErr := parseBlocksArray(msg, arr, "content"); rpcErr != nil || tErr != "" {
				return nil, rpcErr, tErr
			}
			return parsed, nil, ""
		}
		return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: content must be a string or an array of content blocks"}, ""
	}

	parsed.Mode = mcpPreviewModeMessages
	for i, rawMsg := range rawMessages {
		trimmed := bytes.TrimSpace(rawMsg)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d] must be a JSON object", i)}, ""
		}
		var mObj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &mObj); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d] decode failed: %s", i, sanitizeMCPError(err))}, ""
		}
		var msgRole, msgType, callID, toolCallID, name string
		if raw, ok := mObj["role"]; ok {
			_ = json.Unmarshal(raw, &msgRole)
		}
		if raw, ok := mObj["type"]; ok {
			_ = json.Unmarshal(raw, &msgType)
		}
		if raw, ok := mObj["call_id"]; ok {
			_ = json.Unmarshal(raw, &callID)
		}
		if raw, ok := mObj["tool_call_id"]; ok {
			_ = json.Unmarshal(raw, &toolCallID)
		}
		if raw, ok := mObj["name"]; ok {
			_ = json.Unmarshal(raw, &name)
		}
		msgRole = strings.TrimSpace(msgRole)
		msgType = strings.TrimSpace(msgType)
		effectiveCallID := firstNonEmpty(strings.TrimSpace(callID), strings.TrimSpace(toolCallID))
		if msgRole == "" && strings.EqualFold(msgType, "function_call_output") {
			msgRole = "tool"
		}
		if msgRole == "" {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d].role must be non-empty", i)}, ""
		}
		if err := validateMCPIdentifier(fmt.Sprintf("messages[%d].role", i), msgRole, maxMCPIdentifierBytes); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}, ""
		}

		msg := &mcpPreviewParsedMessage{
			Index:    i,
			Role:     msgRole,
			CallID:   effectiveCallID,
			ToolName: strings.TrimSpace(name),
			RawType:  msgType,
		}
		parsed.Messages = append(parsed.Messages, msg)

		// OpenAI Responses top-level function_call_output item
		if strings.EqualFold(msgType, "function_call_output") {
			if rawOut, ok := mObj["output"]; ok {
				var outStr string
				if err := json.Unmarshal(rawOut, &outStr); err != nil {
					return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d].output must be a string", i)}, ""
				}
				if tErr := addTextCheck(fmt.Sprintf("messages[%d].output", i), outStr); tErr != "" {
					return nil, nil, tErr
				}
				msg.HasOutput = true
				msg.OutputVal = outStr
				targetMsg := msg
				if rpcErr := addBlock(msg, &mcpPreviewBlock{
					MsgIdx:       i,
					BlockIdx:     0,
					SubBlockIdx:  -1,
					Role:         msgRole,
					BlockType:    "function_call_output",
					IsToolResult: true,
					CallID:       effectiveCallID,
					ToolName:     msg.ToolName,
					OrigText:     outStr,
					applyCompacted: func(c string) {
						targetMsg.OutputVal = c
					},
				}); rpcErr != nil {
					return nil, rpcErr, ""
				}
				continue
			}
		}

		// Gemini parts[] message
		if rawParts, ok := mObj["parts"]; ok && len(bytes.TrimSpace(rawParts)) > 0 && !bytes.Equal(bytes.TrimSpace(rawParts), []byte("null")) {
			var parts []any
			if err := json.Unmarshal(rawParts, &parts); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d].parts must be an array", i)}, ""
			}
			msg.HasParts = true
			msg.PartsVal = parts
			if rpcErr, tErr := parseBlocksArray(msg, parts, fmt.Sprintf("messages[%d].parts", i)); rpcErr != nil || tErr != "" {
				return nil, rpcErr, tErr
			}
			continue
		}

		// Standard OpenAI / Anthropic content (string or array of blocks)
		rawMsgContent, hasMsgContent := mObj["content"]
		if !hasMsgContent || len(bytes.TrimSpace(rawMsgContent)) == 0 || bytes.Equal(bytes.TrimSpace(rawMsgContent), []byte("null")) {
			msg.HasContent = true
			msg.ContentVal = ""
			targetMsg := msg
			if rpcErr := addBlock(msg, &mcpPreviewBlock{
				MsgIdx:       i,
				BlockIdx:     0,
				SubBlockIdx:  -1,
				Role:         msgRole,
				BlockType:    "text",
				IsToolResult: isMCPToolRole(msgRole),
				CallID:       effectiveCallID,
				ToolName:     msg.ToolName,
				OrigText:     "",
				applyCompacted: func(c string) {
					targetMsg.ContentVal = c
				},
			}); rpcErr != nil {
				return nil, rpcErr, ""
			}
			continue
		}
		cTrim := bytes.TrimSpace(rawMsgContent)
		msg.HasContent = true
		if cTrim[0] == '"' {
			var s string
			if err := json.Unmarshal(cTrim, &s); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d].content invalid string: %s", i, sanitizeMCPError(err))}, ""
			}
			if tErr := addTextCheck(fmt.Sprintf("messages[%d].content", i), s); tErr != "" {
				return nil, nil, tErr
			}
			msg.ContentVal = s
			targetMsg := msg
			if rpcErr := addBlock(msg, &mcpPreviewBlock{
				MsgIdx:       i,
				BlockIdx:     0,
				SubBlockIdx:  -1,
				Role:         msgRole,
				BlockType:    "text",
				IsToolResult: isMCPToolRole(msgRole),
				CallID:       effectiveCallID,
				ToolName:     msg.ToolName,
				OrigText:     s,
				applyCompacted: func(c string) {
					targetMsg.ContentVal = c
				},
			}); rpcErr != nil {
				return nil, rpcErr, ""
			}
			continue
		}
		if cTrim[0] == '[' {
			var arr []any
			if err := json.Unmarshal(cTrim, &arr); err != nil {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d].content invalid array: %s", i, sanitizeMCPError(err))}, ""
			}
			msg.ContentVal = arr
			if rpcErr, tErr := parseBlocksArray(msg, arr, fmt.Sprintf("messages[%d].content", i)); rpcErr != nil || tErr != "" {
				return nil, rpcErr, tErr
			}
			continue
		}
		return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d].content must be a string or an array", i)}, ""
	}
	return parsed, nil, ""
}

func fetchVerifiedProxyLedger(verifiedAddr, rng string, limit int) (map[string]any, int, error) {
	bodyBytes, statusCode, err := fetchVerifiedProxyLedgerRaw(verifiedAddr, rng, limit)
	if err != nil {
		return nil, statusCode, err
	}
	var doc map[string]any
	if err := json.Unmarshal(bodyBytes, &doc); err != nil {
		return nil, statusCode, err
	}
	return doc, statusCode, nil
}

func mcpPreviewMethodRank(method string) int {
	switch method {
	case "code_block_dedup":
		return 6
	case "distill_tool_result":
		return 5
	case "local_fast":
		return 4
	case "kept_recent_tool_result":
		return 3
	case "code_block_anchor":
		return 2
	case "preserved_non_text":
		return 1
	default:
		return 0
	}
}

func runMCPPreviewCompactionInput(parsed *mcpPreviewParsedInput, encoding, distillMode string, keepRecent int, requiredKeywords []string) map[string]any {
	startedAt := time.Now()

	// 1. Identify logical tool-result message turns to protect the newest keepRecent turns.
	var toolMsgIndices []int
	for _, msg := range parsed.Messages {
		hasToolBlk := false
		for _, blk := range msg.Blocks {
			if blk.IsToolResult {
				hasToolBlk = true
				break
			}
		}
		if hasToolBlk {
			toolMsgIndices = append(toolMsgIndices, msg.Index)
		}
	}
	keepSet := make(map[int]bool, keepRecent)
	if keepRecent > 0 && len(toolMsgIndices) > 0 {
		start := len(toolMsgIndices) - keepRecent
		if start < 0 {
			start = 0
		}
		for _, idx := range toolMsgIndices[start:] {
			keepSet[idx] = true
		}
	}

	// 2. Run cross-turn code-block deduplication (matching live proxy compression.DeduplicateCodeBlocksAcrossTurns).
	codeDedupRewritten := make(map[*mcpPreviewBlock]string)
	codeDedupAnchors := make(map[*mcpPreviewBlock]bool)
	codeDedupFolds := 0
	if len(parsed.Messages) >= 2 || len(parsed.Blocks) >= 2 {
		dedupBlocks := make([]*mcpPreviewBlock, 0, len(parsed.Blocks))
		turns := make([]compression.CodeBlockTurn, 0, len(parsed.Blocks))
		for _, blk := range parsed.Blocks {
			if blk.PreservedNonText || blk.OrigText == "" {
				continue
			}
			roleLower := strings.ToLower(strings.TrimSpace(blk.Role))
			isSystemAnchor := roleLower == "system" || roleLower == "developer"
			mutable := !isSystemAnchor && !(blk.IsToolResult && keepSet[blk.MsgIdx])
			slotGroup := len(turns) + 1
			dedupBlocks = append(dedupBlocks, blk)
			turns = append(turns, compression.CodeBlockTurn{
				Text:                blk.OrigText,
				TurnIndex:           blk.MsgIdx + 1,
				SlotGroup:           slotGroup,
				CallID:              blk.CallID,
				ToolName:            blk.ToolName,
				Mutable:             mutable,
				ImmutableAnchorOnly: isSystemAnchor,
			})
		}
		if len(turns) >= 2 {
			dedupRes := compression.DeduplicateCodeBlocksAcrossTurns(turns, false)
			adoptedVictims := make(map[int]bool, len(dedupRes.Rewritten))
			for k, rewritten := range dedupRes.Rewritten {
				if k < 0 || k >= len(dedupBlocks) {
					continue
				}
				blk := dedupBlocks[k]
				if len(rewritten) >= len(blk.OrigText) {
					continue
				}
				origTok := countProxyTokens(blk.OrigText, encoding)
				compTok := countProxyTokens(rewritten, encoding)
				if origTok > 0 && compTok < origTok {
					codeDedupRewritten[blk] = rewritten
					adoptedVictims[k] = true
				}
			}
			for _, fold := range dedupRes.Folds {
				if adoptedVictims[fold.TurnIdx] {
					codeDedupFolds++
					if fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < len(dedupBlocks) {
						codeDedupAnchors[dedupBlocks[fold.AnchorTurnIdx]] = true
					}
				}
			}
		}
	}

	// 3. Compact each block deterministically (<1ms, zero LLM, strictly read-only) and redact secrets.
	outBlocks := make([]map[string]any, 0, len(parsed.Blocks))
	totalOrig := 0
	totalComp := 0

	for _, blk := range parsed.Blocks {
		if blk.PreservedNonText {
			blk.Method = "preserved_non_text"
			outBlocks = append(outBlocks, map[string]any{
				"index":              blk.GlobalIdx,
				"message_index":      blk.MsgIdx,
				"block_index":        blk.BlockIdx,
				"role":               sanitizeMCPText(blk.Role, 64),
				"block_type":         sanitizeMCPText(blk.BlockType, 64),
				"preserved_non_text": true,
				"orig_tokens":        0,
				"comp_tokens":        0,
				"saved_tokens":       0,
				"saved_pct":          0.0,
				"changed":            false,
				"method":             blk.Method,
			})
			continue
		}

		comp := blk.OrigText
		origTok, compTok := 0, 0
		changed := false
		method := "passthrough"

		if blk.IsToolResult && keepSet[blk.MsgIdx] {
			origTok = countProxyTokens(blk.OrigText, encoding)
			compTok = origTok
			method = "kept_recent_tool_result"
		} else if rewritten, ok := codeDedupRewritten[blk]; ok {
			origTok = countProxyTokens(blk.OrigText, encoding)
			compTok = countProxyTokens(rewritten, encoding)
			comp = rewritten
			changed = true
			method = "code_block_dedup"
		} else if codeDedupAnchors[blk] {
			origTok = countProxyTokens(blk.OrigText, encoding)
			compTok = origTok
			method = "code_block_anchor"
		} else if blk.IsToolResult && distillMode != "off" {
			dOut, dOrig, dComp, dChanged := distillToolResultDeterministic(blk.OrigText, encoding, distillMode)
			if dChanged && strings.TrimSpace(dOut) != "" && dComp < dOrig {
				comp, origTok, compTok, changed = dOut, dOrig, dComp, true
				method = "distill_tool_result"
			} else {
				lOut, lOrig, lComp, lChanged := localCompressToolResult(blk.OrigText, encoding, requiredKeywords)
				if lChanged && strings.TrimSpace(lOut) != "" && lComp < lOrig {
					comp, origTok, compTok, changed = lOut, lOrig, lComp, true
					method = "local_fast"
				} else {
					origTok = dOrig
					if origTok <= 0 {
						origTok = countProxyTokens(blk.OrigText, encoding)
					}
					compTok = origTok
				}
			}
		} else if blk.IsToolResult {
			lOut, lOrig, lComp, lChanged := localCompressToolResult(blk.OrigText, encoding, requiredKeywords)
			if lChanged && strings.TrimSpace(lOut) != "" && lComp < lOrig {
				comp, origTok, compTok, changed = lOut, lOrig, lComp, true
				method = "local_fast"
			} else {
				origTok = lOrig
				if origTok <= 0 {
					origTok = countProxyTokens(blk.OrigText, encoding)
				}
				compTok = origTok
			}
		} else {
			lOut, lOrig, lComp, lChanged := localCompressDeterministic(blk.OrigText, encoding, requiredKeywords)
			if lChanged && strings.TrimSpace(lOut) != "" && lComp < lOrig {
				comp, origTok, compTok, changed = lOut, lOrig, lComp, true
				method = "local_fast"
			} else {
				origTok = lOrig
				if origTok <= 0 {
					origTok = countProxyTokens(blk.OrigText, encoding)
				}
				compTok = origTok
			}
		}

		safeComp := sanitizeMCPMultilineText(comp)
		blk.CompText = safeComp
		blk.OrigTokens = origTok
		blk.CompTokens = compTok
		blk.Changed = changed
		blk.Method = method
		if blk.applyCompacted != nil {
			blk.applyCompacted(safeComp)
		}

		savedBlk := origTok - compTok
		blkPct := 0.0
		if origTok > 0 {
			blkPct = math.Round((float64(savedBlk)*100.0/float64(origTok))*100) / 100
		}
		totalOrig += origTok
		totalComp += compTok

		blockEntry := map[string]any{
			"index":              blk.GlobalIdx,
			"message_index":      blk.MsgIdx,
			"block_index":        blk.BlockIdx,
			"role":               sanitizeMCPText(blk.Role, 64),
			"block_type":         sanitizeMCPText(blk.BlockType, 64),
			"preserved_non_text": false,
			"orig_tokens":        origTok,
			"comp_tokens":        compTok,
			"saved_tokens":       savedBlk,
			"saved_pct":          blkPct,
			"changed":            changed,
			"method":             method,
			"preview":            sanitizeMCPText(safeComp, 240),
		}
		if blk.SubBlockIdx >= 0 {
			blockEntry["sub_block_index"] = blk.SubBlockIdx
		}
		outBlocks = append(outBlocks, blockEntry)
	}

	// 4. Reconstruct redacted message summaries (preserving backward-compatible messages[] shape).
	outMsgs := make([]map[string]any, 0, len(parsed.Messages))
	for _, msg := range parsed.Messages {
		msgOrig, msgComp := 0, 0
		msgChanged := false
		msgMethod := "passthrough"
		for _, blk := range msg.Blocks {
			msgOrig += blk.OrigTokens
			msgComp += blk.CompTokens
			if blk.Changed {
				msgChanged = true
			}
			if mcpPreviewMethodRank(blk.Method) > mcpPreviewMethodRank(msgMethod) {
				msgMethod = blk.Method
			}
		}
		msgSaved := msgOrig - msgComp
		msgPct := 0.0
		if msgOrig > 0 {
			msgPct = math.Round((float64(msgSaved)*100.0/float64(msgOrig))*100) / 100
		}
		mOut := map[string]any{
			"index":            msg.Index,
			"role":             sanitizeMCPText(msg.Role, 64),
			"original_tokens":  msgOrig,
			"orig_tokens":      msgOrig,
			"compacted_tokens": msgComp,
			"comp_tokens":      msgComp,
			"saved_tokens":     msgSaved,
			"saved_pct":        msgPct,
			"changed":          msgChanged,
			"method":           msgMethod,
		}
		if msg.HasOutput {
			mOut["type"] = sanitizeMCPText(msg.RawType, 64)
			if msg.CallID != "" {
				mOut["call_id"] = sanitizeMCPText(msg.CallID, 128)
			}
			mOut["output"] = sanitizeMCPMultilineText(msg.OutputVal)
			mOut["content"] = sanitizeMCPMultilineText(msg.OutputVal)
		} else if msg.HasParts {
			mOut["parts"] = redactMCPJSONValue(msg.PartsVal)
		} else {
			mOut["content"] = redactMCPJSONValue(msg.ContentVal)
		}
		outMsgs = append(outMsgs, mOut)
	}

	saved := totalOrig - totalComp
	pct := 0.0
	if totalOrig > 0 {
		pct = math.Round((float64(saved)*100.0/float64(totalOrig))*100) / 100
	}
	res := map[string]any{
		"token_encoding":           normalizeTokenEncoding(encoding),
		"tool_result_distill":      distillMode,
		"keep_recent_tool_results": keepRecent,
		"orig_tokens":              totalOrig,
		"original_tokens":          totalOrig,
		"comp_tokens":              totalComp,
		"compacted_tokens":         totalComp,
		"saved_tokens":             saved,
		"saved_pct":                pct,
		"savings_pct":              pct,
		"code_block_dedup_folds":   codeDedupFolds,
		"elapsed_ms":               time.Since(startedAt).Milliseconds(),
		"blocks":                   outBlocks,
		"messages":                 outMsgs,
	}
	if parsed.Mode == mcpPreviewModeText && len(outMsgs) == 1 {
		res["compacted"] = outMsgs[0]["content"]
	}
	if parsed.Mode == mcpPreviewModeContent && len(outMsgs) == 1 {
		res["content"] = outMsgs[0]["content"]
	}
	return res
}

func mcpResourceDefinitions() []map[string]any {
	return []map[string]any{
		{
			"uri":         "babel://domains",
			"name":        "Babel Domain Dictionaries",
			"description": "Loaded built-in and custom domain dictionaries with entry counts and sample keywords.",
			"mimeType":    "application/json",
		},
		{
			"uri":         "babel://config/summary",
			"name":        "Babel Config Summary",
			"description": "Active profile, strategy preset, and masked upstream/compiler configuration.",
			"mimeType":    "application/json",
		},
	}
}

func handleMCPResourcesRead(rawParams json.RawMessage, defaultProfile string) (map[string]any, *mcpRPCError) {
	if len(bytes.TrimSpace(rawParams)) == 0 {
		return nil, &mcpRPCError{Code: -32602, Message: "invalid params: missing params object"}
	}
	var p struct {
		URI string `json:"uri"`
	}
	if err := decodeMCPToolArgs(rawParams, &p); err != nil || strings.TrimSpace(p.URI) == "" {
		return nil, &mcpRPCError{Code: -32602, Message: "invalid params: expected non-empty uri"}
	}
	uri := strings.TrimSpace(p.URI)
	switch uri {
	case "babel://domains":
		packs := listSortedDomains()
		items := make([]map[string]any, 0, len(packs))
		for _, pack := range packs {
			kwSeen := make(map[string]bool)
			var keywords []string
			for _, e := range pack.Entries {
				for _, kw := range e.UseWhen {
					kw = strings.TrimSpace(kw)
					if kw != "" && !kwSeen[kw] {
						kwSeen[kw] = true
						keywords = append(keywords, kw)
						if len(keywords) >= 12 {
							break
						}
					}
				}
				if len(keywords) >= 12 {
					break
				}
			}
			items = append(items, map[string]any{
				"name":        pack.Name,
				"label":       pack.Label,
				"version":     pack.Version,
				"source":      pack.Source,
				"entry_count": len(pack.Entries),
				"keywords":    keywords,
			})
		}
		raw, _ := json.MarshalIndent(map[string]any{
			"count":   len(items),
			"domains": items,
		}, "", "  ")
		return map[string]any{
			"contents": []map[string]any{
				{
					"uri":      uri,
					"mimeType": "application/json",
					"text":     string(raw),
				},
			},
		}, nil

	case "babel://config/summary":
		cfg := loadConfig()
		activeName := firstNonEmpty(strings.TrimSpace(defaultProfile), strings.TrimSpace(cfg.ActiveProfile), "default")
		prof := getActiveProfile(cfg, activeName)
		profileNames := make([]string, 0, len(cfg.Profiles))
		for name := range cfg.Profiles {
			profileNames = append(profileNames, name)
		}
		raw, _ := json.MarshalIndent(map[string]any{
			"active_profile":  activeName,
			"config_path":     configPath(),
			"strategy_preset": resolveConfiguredPreset(prof.StrategyPreset),
			"token_encoding":  normalizeTokenEncoding(prof.TokenEncoding),
			"validation_mode": normalizeValidationMode(prof.ValidationMode),
			"profiles":        profileNames,
			"compiler": map[string]any{
				"model":          prof.Model,
				"base_url":       sanitizeURLCredentialsForDisplay(prof.BaseURL),
				"api_key_masked": maskKey(prof.APIKey),
				"has_api_key":    strings.TrimSpace(prof.APIKey) != "",
			},
			"upstreams": map[string]any{
				"url":       sanitizeURLCredentialsForDisplay(prof.UpstreamURL),
				"openai":    sanitizeURLCredentialsForDisplay(prof.UpstreamOpenAI),
				"anthropic": sanitizeURLCredentialsForDisplay(prof.UpstreamAnthropic),
				"gemini":    sanitizeURLCredentialsForDisplay(prof.UpstreamGemini),
			},
		}, "", "  ")
		return map[string]any{
			"contents": []map[string]any{
				{
					"uri":      uri,
					"mimeType": "application/json",
					"text":     string(raw),
				},
			},
		}, nil

	default:
		return nil, &mcpRPCError{Code: -32002, Message: fmt.Sprintf("resource not found: %s", sanitizeMCPText(uri, 120))}
	}
}
