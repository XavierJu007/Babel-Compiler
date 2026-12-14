package main

import (
	"context"
	"crypto/sha256"
	"time"
)

const (
	toolSchemaArtifactTTL         = 10 * time.Minute
	maxToolSchemaArtifactRawBytes = 512 * 1024
	maxToolSchemaBeforeLogBytes   = 128 * 1024
)

type toolRawTokenKey struct {
	toolsHash [32]byte
	encoding  string
}

type toolSchemaPruneKey struct {
	toolsHash        [32]byte
	protocol         string
	skipCacheControl bool
	compactDescs     bool
	encoding         string
}

type toolSchemaPruneArtifact struct {
	origTokens     int
	savedTokens    int
	beforeJSON     string
	prunedTools    []any
	prunedToolsRaw []byte
}

var (
	toolRawTokenCache    = newTTLLRU[toolRawTokenKey, int](256)
	toolSchemaPruneCache = newTTLLRU[toolSchemaPruneKey, *toolSchemaPruneArtifact](128)
)

func resetToolSchemaArtifactCache() {
	toolRawTokenCache.Reset()
	toolSchemaPruneCache.Reset()
}

// measureRawToolsTokensCached measures payload["tools"] tokens using a raw-span
// SHA-256 artifact cache so repeated multi-turn MCP tool catalogs avoid full JSON
// marshaling and tokenization on every turn.
func measureRawToolsTokensCached(ctx context.Context, payload map[string]any, rawBody []byte, encoding string) (origTok int, toolsHash [32]byte, start, end int, hasSpan bool) {
	if payload == nil {
		return 0, [32]byte{}, 0, 0, false
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0, [32]byte{}, 0, 0, false
	}
	start, end, hasSpan = locateTopLevelJSONFieldSpan(rawBody, "tools")
	if !hasSpan {
		return measureRawToolsTokensContext(ctx, payload, encoding), [32]byte{}, 0, 0, false
	}
	toolsHash = sha256.Sum256(rawBody[start:end])
	if end-start > maxToolSchemaArtifactRawBytes {
		return measureRawToolsTokensContext(ctx, payload, encoding), toolsHash, start, end, true
	}
	key := toolRawTokenKey{
		toolsHash: toolsHash,
		encoding:  normalizeTokenEncoding(encoding),
	}
	if cached, ok := toolRawTokenCache.Get(key); ok && cached > 0 {
		return cached, toolsHash, start, end, true
	}
	tok := measureRawToolsTokensContext(ctx, payload, encoding)
	if tok > 0 {
		toolRawTokenCache.Put(key, tok, toolSchemaArtifactTTL)
	}
	return tok, toolsHash, start, end, true
}

// compactUnprotectedToolSchemasCached reuses derived pruned tool slices and compact
// JSON bytes across repeated tool catalogs while preserving Dry-Run immutability and
// exact 1:1 token accounting.
func compactUnprotectedToolSchemasCached(
	ctx context.Context,
	protocol string,
	payload map[string]any,
	skipCacheControl, compactDescs bool,
	encoding string,
	wantJSON bool,
	toolsHash [32]byte,
	hasRawSpan bool,
	rawSpanBytes int,
	readOnly bool,
	toolsMutatedEarlier bool,
) (origTokens int, savedTokens int, beforeJSON string, afterJSON string, prunedRaw []byte, ok bool) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, 0, "", "", nil, false
	}
	tools, okTools := payload["tools"].([]any)
	if !okTools || len(tools) == 0 {
		return 0, 0, "", "", nil, false
	}
	canCache := hasRawSpan && !toolsMutatedEarlier && rawSpanBytes > 0 && rawSpanBytes <= maxToolSchemaArtifactRawBytes
	var key toolSchemaPruneKey
	if canCache {
		key = toolSchemaPruneKey{
			toolsHash:        toolsHash,
			protocol:         protocol,
			skipCacheControl: skipCacheControl,
			compactDescs:     compactDescs,
			encoding:         normalizeTokenEncoding(encoding),
		}
		if art, hit := toolSchemaPruneCache.Get(key); hit && art != nil {
			perfMetrics.toolSchemaArtifactHits.Add(1)
			if art.savedTokens <= 0 {
				return 0, 0, "", "", nil, false
			}
			if !readOnly && len(art.prunedTools) > 0 {
				payload["tools"] = art.prunedTools
			}
			if wantJSON {
				beforeJSON = art.beforeJSON
				if beforeJSON == "" {
					if rawOrig, err := marshalProxyValue(tools); err == nil {
						beforeJSON = string(rawOrig)
					}
				}
				afterJSON = string(art.prunedToolsRaw)
			}
			return art.origTokens, art.savedTokens, beforeJSON, afterJSON, art.prunedToolsRaw, true
		}
		perfMetrics.toolSchemaArtifactMisses.Add(1)
	}

	origTok, savedTok, beforeStr, afterRaw, prunedTools, okPrune := measurePrunedToolsArtifactWithContext(
		ctx, tools, readOnly, skipCacheControl, compactDescs, encoding, wantJSON,
	)
	if !okPrune || savedTok <= 0 {
		if canCache {
			toolSchemaPruneCache.Put(key, &toolSchemaPruneArtifact{}, toolSchemaArtifactTTL)
		}
		return 0, 0, "", "", nil, false
	}
	if !readOnly {
		payload["tools"] = prunedTools
	}
	if canCache && len(afterRaw) <= maxToolSchemaArtifactRawBytes {
		cachedBefore := beforeStr
		if len(cachedBefore) > maxToolSchemaBeforeLogBytes {
			cachedBefore = ""
		}
		toolSchemaPruneCache.Put(key, &toolSchemaPruneArtifact{
			origTokens:     origTok,
			savedTokens:    savedTok,
			beforeJSON:     cachedBefore,
			prunedTools:    prunedTools,
			prunedToolsRaw: afterRaw,
		}, toolSchemaArtifactTTL)
	}
	if wantJSON {
		afterJSON = string(afterRaw)
	}
	return origTok, savedTok, beforeStr, afterJSON, afterRaw, true
}
