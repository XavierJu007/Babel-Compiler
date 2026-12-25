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
		"use babel_preview_compaction to preview <1ms local + tool_result distillation on messages[]; " +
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
			"description": "Preview Babel's <1ms deterministic local compaction and tool_result distillation on a messages[] array without calling any upstream or compiler LLM.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"messages"},
				"properties": map[string]any{
					"messages": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"role", "content"},
							"properties": map[string]any{
								"role":    map[string]any{"type": "string"},
								"content": map[string]any{"type": "string"},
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
		var a struct {
			Messages              []mcpPreviewMessage `json:"messages"`
			TokenEncoding         string              `json:"token_encoding"`
			ToolResultDistill     string              `json:"tool_result_distill"`
			KeepRecentToolResults *int                `json:"keep_recent_tool_results"`
			RequiredKeywords      []string            `json:"required_keywords"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: %s", sanitizeMCPError(err))}
		}
		if len(a.Messages) == 0 {
			return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: messages must be a non-empty array"}
		}
		if len(a.Messages) > 512 {
			return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: messages exceeds 512 items"}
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
		if a.KeepRecentToolResults != nil {
			if *a.KeepRecentToolResults < 0 || *a.KeepRecentToolResults > 100 {
				return nil, &mcpRPCError{Code: -32602, Message: "invalid arguments for babel_preview_compaction: keep_recent_tool_results must be between 0 and 100"}
			}
			keepRecent = *a.KeepRecentToolResults
		}
		totalBytes := 0
		for i, m := range a.Messages {
			if strings.TrimSpace(m.Role) == "" {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_preview_compaction: messages[%d].role must be non-empty", i)}
			}
			if !utf8.ValidString(m.Content) {
				return makeMCPToolResult(map[string]any{"error": fmt.Sprintf("messages[%d].content must be valid UTF-8", i)}, true), nil
			}
			totalBytes += len(m.Content)
			if totalBytes > maxMCPTextBytes {
				return makeMCPToolResult(map[string]any{"error": fmt.Sprintf("total message content exceeds %d bytes", maxMCPTextBytes)}, true), nil
			}
		}
		return makeMCPToolResult(runMCPPreviewCompaction(a.Messages, enc, distillMode, keepRecent, a.RequiredKeywords), false), nil

	default:
		return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", sanitizeMCPText(params.Name, 80))}
	}
}

type mcpPreviewMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func fetchVerifiedProxyLedger(verifiedAddr, rng string, limit int) (map[string]any, int, error) {
	u := fmt.Sprintf("http://%s/api/ledger?range=%s", verifiedAddr, rng)
	if limit > 0 {
		u += fmt.Sprintf("&limit=%d", limit)
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	if authTok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN")); authTok != "" {
		req.Header.Set("X-Babel-Auth-Token", authTok)
		req.Header.Set("Authorization", "Bearer "+authTok)
	}
	client := newLocalProbeHTTPClient(verifiedAddr, 5*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("/api/ledger returned HTTP %d: %s", resp.StatusCode, sanitizeMCPText(string(bodyBytes), 200))
	}
	var doc map[string]any
	if err := json.Unmarshal(bodyBytes, &doc); err != nil {
		return nil, resp.StatusCode, err
	}
	return doc, resp.StatusCode, nil
}

func runMCPPreviewCompaction(messages []mcpPreviewMessage, encoding, distillMode string, keepRecent int, requiredKeywords []string) map[string]any {
	startedAt := time.Now()
	var toolIndices []int
	for i, m := range messages {
		if strings.EqualFold(strings.TrimSpace(m.Role), "tool") || strings.EqualFold(strings.TrimSpace(m.Role), "tool_result") {
			toolIndices = append(toolIndices, i)
		}
	}
	keepSet := make(map[int]bool, keepRecent)
	if keepRecent > 0 && len(toolIndices) > 0 {
		start := len(toolIndices) - keepRecent
		if start < 0 {
			start = 0
		}
		for _, idx := range toolIndices[start:] {
			keepSet[idx] = true
		}
	}

	outMsgs := make([]map[string]any, 0, len(messages))
	totalOrig := 0
	totalComp := 0
	for i, m := range messages {
		isTool := strings.EqualFold(strings.TrimSpace(m.Role), "tool") || strings.EqualFold(strings.TrimSpace(m.Role), "tool_result")
		comp := m.Content
		origTok, compTok := 0, 0
		changed := false
		method := "passthrough"

		if isTool && keepSet[i] {
			origTok = countProxyTokens(m.Content, encoding)
			compTok = origTok
			method = "kept_recent_tool_result"
		} else if isTool && distillMode != "off" {
			dOut, dOrig, dComp, dChanged := distillToolResultDeterministic(m.Content, encoding, distillMode)
			if dChanged && strings.TrimSpace(dOut) != "" && dComp < dOrig {
				comp, origTok, compTok, changed = dOut, dOrig, dComp, true
				method = "distill_tool_result"
			} else {
				lOut, lOrig, lComp, lChanged := localCompressToolResult(m.Content, encoding, requiredKeywords)
				if lChanged && strings.TrimSpace(lOut) != "" && lComp < lOrig {
					comp, origTok, compTok, changed = lOut, lOrig, lComp, true
					method = "local_fast"
				} else {
					origTok = dOrig
					if origTok <= 0 {
						origTok = countProxyTokens(m.Content, encoding)
					}
					compTok = origTok
				}
			}
		} else {
			lOut, lOrig, lComp, lChanged := localCompressDeterministic(m.Content, encoding, requiredKeywords)
			if lChanged && strings.TrimSpace(lOut) != "" && lComp < lOrig {
				comp, origTok, compTok, changed = lOut, lOrig, lComp, true
				method = "local_fast"
			} else {
				origTok = lOrig
				if origTok <= 0 {
					origTok = countProxyTokens(m.Content, encoding)
				}
				compTok = origTok
			}
		}
		if isTool && keepSet[i] && !changed {
			method = "kept_recent_tool_result"
		}
		totalOrig += origTok
		totalComp += compTok
		outMsgs = append(outMsgs, map[string]any{
			"index":            i,
			"role":             m.Role,
			"content":          comp,
			"original_tokens":  origTok,
			"compacted_tokens": compTok,
			"saved_tokens":     origTok - compTok,
			"changed":          changed,
			"method":           method,
		})
	}
	saved := totalOrig - totalComp
	pct := 0.0
	if totalOrig > 0 {
		pct = float64(saved) * 100.0 / float64(totalOrig)
	}
	return map[string]any{
		"token_encoding":           normalizeTokenEncoding(encoding),
		"tool_result_distill":      distillMode,
		"keep_recent_tool_results": keepRecent,
		"original_tokens":          totalOrig,
		"compacted_tokens":         totalComp,
		"saved_tokens":             saved,
		"savings_pct":              math.Round(pct*100) / 100,
		"elapsed_ms":               time.Since(startedAt).Milliseconds(),
		"messages":                 outMsgs,
	}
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
