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
	"strings"
	"time"
)

const (
	mcpDefaultProtocolVersion = "2024-11-05"
	mcpDefaultCallTimeout     = 60 * time.Second
	mcpMaxCallTimeout         = 600 * time.Second
	maxMCPLineBytes           = maxLocalJSONBodyBytes
	maxMCPDiscardBytes        = 32 * 1024 * 1024
)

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
	defaultProfile := fs.String("profile", "", "指定默认模型配置方案名称")
	defaultStrategy := fs.String("strategy", "auto", "默认编译策略：auto | local | deep")
	defaultTimeout := fs.Duration("timeout", mcpDefaultCallTimeout, "单次 MCP 编译/校验工具调用默认超时上限（如 60s，最大 10m）")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "用法: babel mcp [-profile 方案] [-strategy auto|local|deep] [-timeout 60s]\n\n")
		fmt.Fprintf(stderr, "以标准输入/输出（stdio）JSON-RPC 2.0 MCP Server 模式运行，暴露工具：\n")
		fmt.Fprintf(stderr, "  babel_compile       语义编译原文（支持 auto/local/deep 与严格门禁）\n")
		fmt.Fprintf(stderr, "  babel_analyze       零 LLM 成本诊断 Token 构成、本地无损压缩空间与推荐领域\n")
		fmt.Fprintf(stderr, "  babel_validate      独立校验原文与候选文本的语义保真度\n")
		fmt.Fprintf(stderr, "  babel_proxy_status  查询本机环回地址透明代理的 /healthz 状态与 ROI 账本\n\n参数:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "[Error] babel mcp 不接受多余位置参数")
		return 2
	}
	normStrategy := normalizeCompileStrategy(*defaultStrategy)
	if normStrategy == "" {
		fmt.Fprintf(stderr, "[Error] 无效编译策略 %q；仅支持 auto / local / deep\n", *defaultStrategy)
		return 2
	}
	if *defaultTimeout <= 0 || *defaultTimeout > mcpMaxCallTimeout {
		fmt.Fprintf(stderr, "[Error] -timeout 必须大于 0 且不超过 %s\n", mcpMaxCallTimeout)
		return 2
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
				fmt.Fprintf(stderr, "[Error] 写入 MCP 响应失败: %v\n", err)
				return 1
			}
		} else if len(bytes.TrimSpace(lineBytes)) > 0 {
			resp := handleMCPLineWithTimeout(lineBytes, profName, normStrategy, *defaultTimeout)
			if resp != nil {
				if err := writeMCPJSONLine(stdout, resp); err != nil {
					fmt.Fprintf(stderr, "[Error] 写入 MCP 响应失败: %v\n", err)
					return 1
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			fmt.Fprintf(stderr, "[Error] 读取 MCP 输入失败: %v\n", readErr)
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

func handleMCPLine(rawLine []byte, defaultProfile, defaultStrategy string) *mcpJSONRPCResponse {
	return handleMCPLineWithTimeout(rawLine, defaultProfile, defaultStrategy, mcpDefaultCallTimeout)
}

func handleMCPLineWithTimeout(rawLine []byte, defaultProfile, defaultStrategy string, defaultTimeout time.Duration) *mcpJSONRPCResponse {
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 {
		return nil
	}
	var req mcpJSONRPCRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &mcpRPCError{Code: -32700, Message: fmt.Sprintf("invalid JSON: %v", err)},
		}
	}
	isNotification := len(bytes.TrimSpace(req.ID)) == 0
	if strings.TrimSpace(req.Method) == "" {
		if isNotification {
			return nil
		}
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpRPCError{Code: -32600, Message: "invalid request: missing method"},
		}
	}
	if isNotification {
		return nil
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(bytes.TrimSpace(req.Params)) > 0 {
			_ = json.Unmarshal(req.Params, &p)
		}
		protoVer := firstNonEmpty(strings.TrimSpace(p.ProtocolVersion), mcpDefaultProtocolVersion)
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protoVer,
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    "babel-compiler",
					"version": version,
				},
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
	default:
		return &mcpJSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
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
					"text":            map[string]any{"type": "string", "description": "Source prompt or specification text"},
					"strategy":        map[string]any{"type": "string", "enum": []string{"auto", "local", "deep"}},
					"domains":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": `Optional domain dictionaries or ["auto"] for automatic prompt domain matching`},
					"verify":          map[string]any{"type": "boolean"},
					"strict_gate":     map[string]any{"type": "boolean"},
					"parallel_chunks": map[string]any{"type": "boolean"},
					"no_cache":        map[string]any{"type": "boolean"},
					"profile":         map[string]any{"type": "string"},
					"validation_mode": map[string]any{"type": "string", "enum": []string{"compare", "blind"}},
					"timeout_sec":     map[string]any{"type": "number", "description": "Optional per-call timeout in seconds (default 60, max 600)"},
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
					"validation_mode":   map[string]any{"type": "string", "enum": []string{"compare", "blind"}},
					"profile":           map[string]any{"type": "string"},
					"timeout_sec":       map[string]any{"type": "number", "description": "Optional per-call timeout in seconds (default 60, max 600)"},
				},
			},
		},
		{
			"name":        "babel_proxy_status",
			"description": "Query /healthz telemetry, latency percentiles, and ROI ledger from a local loopback Babel transparent proxy.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"addr": map[string]any{"type": "string", "description": "Loopback host:port (defaults to 127.0.0.1:8080)"},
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
		fallback, _ := json.Marshal(map[string]string{"error": err.Error()})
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
			Text           string   `json:"text"`
			Strategy       string   `json:"strategy"`
			Domains        []string `json:"domains"`
			Verify         bool     `json:"verify"`
			StrictGate     bool     `json:"strict_gate"`
			ParallelChunks bool     `json:"parallel_chunks"`
			NoCache        bool     `json:"no_cache"`
			Profile        string   `json:"profile"`
			ValidationMode string   `json:"validation_mode"`
			TimeoutSec     float64  `json:"timeout_sec"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %v", err)}
		}
		callTimeout, timeoutErr := resolveMCPCallTimeout(a.TimeoutSec, defaultTimeout)
		if timeoutErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_compile: %v", timeoutErr)}
		}
		if strings.TrimSpace(a.Text) == "" {
			return makeMCPToolResult(map[string]any{"error": "编译文本不能为空"}, true), nil
		}
		strategy := firstNonEmpty(strings.TrimSpace(a.Strategy), defaultStrategy)
		profile := firstNonEmpty(strings.TrimSpace(a.Profile), defaultProfile)
		req := CompileReq{
			Text:           a.Text,
			Mode:           defaultDialectName,
			Domains:        a.Domains,
			Verify:         a.Verify,
			StrictGate:     a.StrictGate,
			ParallelChunks: a.ParallelChunks,
			NoCache:        a.NoCache,
			Profile:        profile,
			Strategy:       strategy,
			ValidationMode: strings.TrimSpace(a.ValidationMode),
		}
		callCtx, cancel := context.WithTimeout(context.Background(), callTimeout)
		res, err := doCompileContext(callCtx, req)
		cancel()
		if err != nil {
			payload := map[string]any{"error": err.Error()}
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
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_analyze: %v", err)}
		}
		var profilePtr *Profile
		profName := firstNonEmpty(strings.TrimSpace(a.Profile), defaultProfile)
		if profName != "" || strings.TrimSpace(a.TokenEncoding) == "" {
			cfg := loadConfig()
			if prof, profErr := resolveCompileProfile(cfg, CompileReq{Profile: profName}); profErr == nil {
				profilePtr = &prof
			} else if strings.TrimSpace(a.Profile) != "" {
				return makeMCPToolResult(map[string]any{"error": profErr.Error()}, true), nil
			}
		}
		analysis, err := analyzePrompt(a.Text, a.TokenEncoding, profilePtr)
		if err != nil {
			return makeMCPToolResult(map[string]any{"error": err.Error()}, true), nil
		}
		return makeMCPToolResult(analysis, false), nil

	case "babel_validate":
		var a struct {
			Original         string   `json:"original"`
			Candidate        string   `json:"candidate"`
			RequiredKeywords []string `json:"required_keywords"`
			ValidationMode   string   `json:"validation_mode"`
			Profile          string   `json:"profile"`
			TimeoutSec       float64  `json:"timeout_sec"`
		}
		if err := decodeMCPToolArgs(params.Arguments, &a); err != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %v", err)}
		}
		callTimeout, timeoutErr := resolveMCPCallTimeout(a.TimeoutSec, defaultTimeout)
		if timeoutErr != nil {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_validate: %v", timeoutErr)}
		}
		profile := firstNonEmpty(strings.TrimSpace(a.Profile), defaultProfile)
		req := CompileReq{
			Text:             a.Original,
			RequiredKeywords: a.RequiredKeywords,
			ValidationMode:   strings.TrimSpace(a.ValidationMode),
			Profile:          profile,
		}
		startedAt := time.Now()
		callCtx, cancel := context.WithTimeout(context.Background(), callTimeout)
		result, _, err := validateCandidateContext(callCtx, req, a.Candidate)
		cancel()
		if err != nil {
			return makeMCPToolResult(map[string]any{"error": err.Error()}, true), nil
		}
		encoding := ""
		cfg := loadConfig()
		if p, profErr := resolveCompileProfile(cfg, req); profErr == nil {
			encoding = p.TokenEncoding
		}
		var statsCarrier CompileResp
		statsCarrier.Compiled = a.Candidate
		_ = fillCompileStats(&statsCarrier, a.Original, encoding)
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
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for babel_proxy_status: %v", err)}
		}
		rawAddr := firstNonEmpty(strings.TrimSpace(a.Addr), "127.0.0.1:8080")
		host, port, err := loopbackListenAddress(rawAddr)
		if err != nil {
			return makeMCPToolResult(map[string]any{"error": err.Error()}, true), nil
		}
		targetURL := "http://" + net.JoinHostPort(host, port) + "/healthz"
		client := newOutboundHTTPClient(5 * time.Second)
		resp, err := client.Get(targetURL)
		if err != nil {
			return makeMCPToolResult(map[string]any{
				"status": "offline",
				"target": targetURL,
				"error":  err.Error(),
			}, true), nil
		}
		defer resp.Body.Close()
		bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if readErr != nil {
			return makeMCPToolResult(map[string]any{
				"error": fmt.Sprintf("读取 /healthz 响应失败: %v", readErr),
			}, true), nil
		}
		if resp.StatusCode != http.StatusOK {
			return makeMCPToolResult(map[string]any{
				"error": fmt.Sprintf("健康检查返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes))),
			}, true), nil
		}
		var payload map[string]any
		if err := json.Unmarshal(bodyBytes, &payload); err != nil {
			return makeMCPToolResult(map[string]any{
				"error": fmt.Sprintf("解析 /healthz JSON 失败: %v", err),
			}, true), nil
		}
		return makeMCPToolResult(payload, false), nil

	default:
		return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", params.Name)}
	}
}
