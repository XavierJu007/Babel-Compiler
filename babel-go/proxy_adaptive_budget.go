package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
)

const (
	defaultAdaptiveBudgetTokens    = 48000
	minAdaptiveBudgetTokens        = 8000
	maxAdaptiveBudgetTokens        = 1000000
	envProxySlimToolDescriptions   = "BABEL_PROXY_SLIM_TOOL_DESCRIPTIONS"
	envProxyAdaptiveBudgetTokens   = "BABEL_PROXY_ADAPTIVE_BUDGET_TOKENS"
	envProxyBypassPrefixCacheGuard = "BABEL_PROXY_BYPASS_PREFIX_CACHE_GUARD"
)

func validateAdaptiveBudgetTokens(v int) error {
	if v == 0 || (v >= minAdaptiveBudgetTokens && v <= maxAdaptiveBudgetTokens) {
		return nil
	}
	return fmt.Errorf("自适应上下文预算阈值须为 0（关闭）或在 %d 至 %d 之间", minAdaptiveBudgetTokens, maxAdaptiveBudgetTokens)
}

func parseAdaptiveBudgetTokensEnv(raw string) int {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	switch trimmed {
	case "", "0", "off", "false", "no":
		return 0
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil || validateAdaptiveBudgetTokens(v) != nil {
		return 0
	}
	return v
}

func resolveRequestSlimToolDescriptions(r *http.Request, pol proxyPolicySnapshot) bool {
	defaultVal := pol.SlimToolDescriptions
	if r != nil {
		if raw := strings.TrimSpace(r.Header.Get("X-Babel-Slim-Tool-Descriptions")); raw != "" {
			return parseProxyBool(raw, defaultVal)
		}
	}
	return defaultVal
}

func resolveRequestAdaptiveBudgetTokens(r *http.Request, pol proxyPolicySnapshot) int {
	defaultVal := pol.AdaptiveBudgetTokens
	if r != nil {
		if raw := strings.TrimSpace(r.Header.Get("X-Babel-Adaptive-Budget-Tokens")); raw != "" {
			trimmed := strings.ToLower(raw)
			if trimmed == "0" || trimmed == "off" || trimmed == "false" || trimmed == "no" {
				return 0
			}
			if v, err := strconv.Atoi(trimmed); err == nil && validateAdaptiveBudgetTokens(v) == nil {
				return v
			}
		}
	}
	return defaultVal
}

func resolveRequestBypassPrefixCacheGuard(r *http.Request, pol proxyPolicySnapshot, isLocalOnly, passthroughMode bool) bool {
	if isLocalOnly || passthroughMode {
		return false
	}
	defaultVal := pol.BypassPrefixCacheGuard
	if r != nil {
		if raw := strings.TrimSpace(r.Header.Get("X-Babel-Bypass-Prefix-Cache-Guard")); raw != "" {
			return parseProxyBool(raw, defaultVal)
		}
	}
	return defaultVal
}

type adaptiveBudgetDecision struct {
	Active               bool
	EstimatedTokens      int
	ThresholdTokens      int
	OriginalDistillMode  string
	EffectiveDistillMode string
	OriginalKeepRecent   int
	EffectiveKeepRecent  int
}

var (
	base64DataMarkerBytes = []byte(";base64,")
	base64TypeMarkerBytes = []byte(`"base64"`)
)

func isBase64Byte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '+' || b == '/' || b == '=' || b == '-' || b == '_'
}

// estimateProxyPayloadTokensFast computes a <0.5ms zero-allocation approximate input token
// count from a raw JSON proxy request body, skipping long inline base64 binary blobs so
// image/audio payloads do not falsely trip text context-budget escalation.
func estimateProxyPayloadTokensFast(rawBody []byte) int {
	n := len(rawBody)
	if n == 0 {
		return 0
	}
	hasBase64Hint := bytes.Contains(rawBody, base64DataMarkerBytes) || bytes.Contains(rawBody, base64TypeMarkerBytes)
	var asciiBytes int
	var cjkChars int
	var otherNonASCII int

	for i := 0; i < n; {
		b := rawBody[i]
		// Skip large inline base64 payloads (>= 256 contiguous base64 chars after `;base64,` or `"data":"`).
		if hasBase64Hint && b == ';' && i+8 < n && bytes.Equal(rawBody[i:i+8], base64DataMarkerBytes) {
			j := i + 8
			for j < n && isBase64Byte(rawBody[j]) {
				j++
			}
			if j-(i+8) >= 256 {
				asciiBytes += 8
				i = j
				continue
			}
		}
		if hasBase64Hint && b == '"' && i+7 < n && rawBody[i+1] == 'd' && rawBody[i+2] == 'a' && rawBody[i+3] == 't' && rawBody[i+4] == 'a' && rawBody[i+5] == '"' {
			j := i + 6
			for j < n && (rawBody[j] == ' ' || rawBody[j] == '\t' || rawBody[j] == ':' || rawBody[j] == '\n' || rawBody[j] == '\r') {
				j++
			}
			if j < n && rawBody[j] == '"' {
				valStart := j + 1
				k := valStart
				for k < n && isBase64Byte(rawBody[k]) {
					k++
				}
				if k-valStart >= 512 && k < n && rawBody[k] == '"' {
					asciiBytes += 8
					i = k + 1
					continue
				}
			}
		}
		if b < 0x80 {
			asciiBytes++
			i++
			continue
		}
		// UTF-8 multibyte lead byte.
		switch {
		case b >= 0xE0 && b <= 0xEF && i+2 < n:
			// CJK Unified Ideographs occupy UTF-8 lead bytes 0xE4..0xE9.
			if b >= 0xE4 && b <= 0xE9 {
				cjkChars++
			} else {
				otherNonASCII++
			}
			i += 3
		case b >= 0xC2 && b <= 0xDF && i+1 < n:
			otherNonASCII++
			i += 2
		case b >= 0xF0 && b <= 0xF4 && i+3 < n:
			otherNonASCII++
			i += 4
		default:
			otherNonASCII++
			i++
		}
	}
	return asciiBytes/4 + (cjkChars*29)/20 + (otherNonASCII*6)/5
}

// evaluateAdaptiveBudget decides whether the request crosses the configured adaptive
// context budget threshold and returns escalated distillation parameters while strictly
// keeping local_only, passthrough, and tool_result_distill=off untouched.
func evaluateAdaptiveBudget(rawBody []byte, thresholdTokens int, distillMode string, keepRecent int, isLocalOnly, passthroughMode bool) adaptiveBudgetDecision {
	dec := adaptiveBudgetDecision{
		ThresholdTokens:      thresholdTokens,
		OriginalDistillMode:  distillMode,
		EffectiveDistillMode: distillMode,
		OriginalKeepRecent:   keepRecent,
		EffectiveKeepRecent:  keepRecent,
	}
	if passthroughMode || isLocalOnly || thresholdTokens <= 0 || distillMode == "" || distillMode == "off" {
		return dec
	}
	// O(1) size pre-check: fewer raw bytes than thresholdTokens cannot contain >= thresholdTokens tokens.
	if len(rawBody) < thresholdTokens {
		return dec
	}
	est := estimateProxyPayloadTokensFast(rawBody)
	dec.EstimatedTokens = est
	if est < thresholdTokens {
		return dec
	}
	dec.Active = true
	if dec.EffectiveKeepRecent > 2 {
		dec.EffectiveKeepRecent = 2
	}
	if dec.EffectiveDistillMode == "epoch" {
		dec.EffectiveDistillMode = "aggressive"
	}
	return dec
}

type toolDescSlimResult struct {
	SlimmedCount int
	BytesOrig    int
	BytesSlimmed int
	BytesSaved   int
	TokensOrig   int
	TokensSaved  int
	Changed      bool
}

func firstToolSchemaMap(holder map[string]any, keys ...string) map[string]any {
	if holder == nil {
		return nil
	}
	for _, k := range keys {
		if m, ok := holder[k].(map[string]any); ok && m != nil {
			return m
		}
	}
	return nil
}

func slimToolHolderDescription(ctx context.Context, holder map[string]any, schema map[string]any, encoding string, res *toolDescSlimResult) {
	if holder == nil || (ctx != nil && ctx.Err() != nil) {
		return
	}
	if desc, ok := holder["description"].(string); ok && len(desc) >= 140 {
		if slimmed, changed := compression.SlimToolDescription(desc, schema); changed {
			origTok := countProxyTokensContext(ctx, desc, encoding)
			compTok := countProxyTokensContext(ctx, slimmed, encoding)
			if origTok > 0 && compTok < origTok {
				holder["description"] = slimmed
				res.SlimmedCount++
				res.BytesOrig += len(desc)
				res.BytesSlimmed += len(slimmed)
				res.BytesSaved += len(desc) - len(slimmed)
				res.TokensOrig += origTok
				res.TokensSaved += origTok - compTok
				res.Changed = true
			}
		}
	}
	// After slimming the top-level tool description against the full original schema,
	// also slim any verbose (>=140 char) property descriptions inside schema["properties"]
	// without touching any structural keys (strict, required, additionalProperties, enum, etc.).
	if schema == nil {
		return
	}
	if props, ok := schema["properties"].(map[string]any); ok && len(props) > 0 {
		for _, rawProp := range props {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			propMap, ok := rawProp.(map[string]any)
			if !ok || propMap == nil {
				continue
			}
			pDesc, ok := propMap["description"].(string)
			if !ok || len(pDesc) < 140 {
				continue
			}
			if slimmed, changed := compression.SlimToolDescription(pDesc, nil); changed {
				origTok := countProxyTokensContext(ctx, pDesc, encoding)
				compTok := countProxyTokensContext(ctx, slimmed, encoding)
				if origTok > 0 && compTok < origTok {
					propMap["description"] = slimmed
					res.SlimmedCount++
					res.BytesOrig += len(pDesc)
					res.BytesSlimmed += len(slimmed)
					res.BytesSaved += len(pDesc) - len(slimmed)
					res.TokensOrig += origTok
					res.TokensSaved += origTok - compTok
					res.Changed = true
				}
			}
		}
	}
}

// applyDeterministicToolDescSlimming deterministically slims verbose MCP/OpenAPI/FastMCP
// tool descriptions in place across OpenAI Chat, OpenAI Responses, Anthropic, and Gemini
// payloads while strictly respecting cache_control prefix protection and never modifying
// structural schema fields (including strict: true schemas).
func applyDeterministicToolDescSlimming(payload map[string]any, protocol string, skipCacheControl bool) toolDescSlimResult {
	return applyDeterministicToolDescSlimmingWithEncoding(context.Background(), payload, protocol, skipCacheControl, "")
}

func applyDeterministicToolDescSlimmingWithEncoding(ctx context.Context, payload map[string]any, protocol string, skipCacheControl bool, encoding string) toolDescSlimResult {
	var res toolDescSlimResult
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return res
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return res
	}
	lastCachedIdx := -1
	if skipCacheControl {
		lastCachedIdx = lastCachedToolIndex(tools)
	}
	for i := lastCachedIdx + 1; i < len(tools); i++ {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		toolMap, ok := tools[i].(map[string]any)
		if !ok || toolMap == nil {
			continue
		}
		// 1. OpenAI Chat Completions: {type:"function", function:{name, description, parameters}}
		if fnMap, ok := toolMap["function"].(map[string]any); ok && fnMap != nil {
			schema := firstToolSchemaMap(fnMap, "parameters", "parametersJsonSchema", "parameters_json_schema")
			slimToolHolderDescription(ctx, fnMap, schema, encoding, &res)
			continue
		}
		// 2. Gemini: {functionDeclarations:[{name, description, parameters}]} or snake_case
		handledGemini := false
		for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
			if decls, ok := toolMap[declKey].([]any); ok && len(decls) > 0 {
				handledGemini = true
				for _, rawDecl := range decls {
					if ctx != nil && ctx.Err() != nil {
						break
					}
					if declMap, ok := rawDecl.(map[string]any); ok && declMap != nil {
						schema := firstToolSchemaMap(declMap, "parameters", "parametersJsonSchema", "parameters_json_schema")
						slimToolHolderDescription(ctx, declMap, schema, encoding, &res)
					}
				}
			}
		}
		if handledGemini {
			continue
		}
		// 3. Anthropic ({name, description, input_schema}) & OpenAI Responses ({type:"function", name, description, parameters})
		schema := firstToolSchemaMap(toolMap, "input_schema", "parameters", "parametersJsonSchema", "parameters_json_schema")
		slimToolHolderDescription(ctx, toolMap, schema, encoding, &res)
	}
	return res
}
