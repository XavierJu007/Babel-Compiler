package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	minToolResultCompressRunes = 80
	maxProxyCollectedBlocks    = 256
	maxToolLabelBytes          = 128
)

func capToolLabel(label string) string {
	if len(label) <= maxToolLabelBytes {
		return strings.Clone(label)
	}
	cut := maxToolLabelBytes
	for cut > 0 && !utf8.RuneStart(label[cut]) {
		cut--
	}
	return strings.Clone(label[:cut])
}

func appendToolLabelSegment(parent, seg string) string {
	if len(parent) >= maxToolLabelBytes {
		return capToolLabel(parent)
	}
	rem := maxToolLabelBytes - len(parent)
	if len(seg) > rem {
		cut := rem
		for cut > 0 && !utf8.RuneStart(seg[cut]) {
			cut--
		}
		seg = seg[:cut]
	}
	return strings.Clone(parent + seg)
}

type logicalToolTurn struct {
	indices     []int
	isToolBatch bool
}

// protectedIndicesFromLogicalTurns protects the last keepRecent logical conversation
// turns (grouping parallel tool-call results into 1 logical turn so batches are never
// split). When keepRecent >= 2, it additionally protects the single most recent
// tool-result batch even if trailing regular messages follow it; keepRecent == 1
// protects strictly the final logical turn, and keepRecent == 0 disables turn
// protection while keeping cache_control prefix protection intact.
func protectedIndicesFromLogicalTurns(turns []logicalToolTurn, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(turns) == 0 {
		return nil
	}
	protected := make(map[int]bool)
	start := len(turns) - keepRecent
	if start < 0 {
		start = 0
	}
	for i := start; i < len(turns); i++ {
		for _, idx := range turns[i].indices {
			protected[idx] = true
		}
	}
	if keepRecent >= 2 {
		for i := len(turns) - 1; i >= 0; i-- {
			if turns[i].isToolBatch {
				for _, idx := range turns[i].indices {
					protected[idx] = true
				}
				break
			}
		}
	}
	return protected
}

func protectedOpenAIChatToolIndices(msgs []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(msgs) == 0 {
		return nil
	}
	turns := make([]logicalToolTurn, 0, len(msgs))
	pendingBatchByID := make(map[string]int)
	batchTurnIdx := make(map[int]int)
	nextBatchID := 0
	for i, raw := range msgs {
		msgMap, ok := raw.(map[string]any)
		if !ok {
			turns = append(turns, logicalToolTurn{indices: []int{i}})
			continue
		}
		role, _ := msgMap["role"].(string)
		switch role {
		case "assistant":
			if toolCalls, ok := msgMap["tool_calls"].([]any); ok && len(toolCalls) > 0 {
				nextBatchID++
				for _, tc := range toolCalls {
					if tcMap, ok := tc.(map[string]any); ok {
						if id, ok := tcMap["id"].(string); ok && id != "" {
							pendingBatchByID[id] = nextBatchID
						}
					}
				}
			}
			turns = append(turns, logicalToolTurn{indices: []int{i}})
		case "tool":
			callID, _ := msgMap["tool_call_id"].(string)
			if callID != "" {
				if bg, ok := pendingBatchByID[callID]; ok {
					if tIdx, exists := batchTurnIdx[bg]; exists {
						turns[tIdx].indices = append(turns[tIdx].indices, i)
						continue
					}
					batchTurnIdx[bg] = len(turns)
					turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
					continue
				}
			}
			if len(turns) > 0 && turns[len(turns)-1].isToolBatch {
				turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
			} else {
				turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
			}
		default:
			turns = append(turns, logicalToolTurn{indices: []int{i}})
		}
	}
	return protectedIndicesFromLogicalTurns(turns, keepRecent)
}

func protectedResponsesToolIndices(items []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(items) == 0 {
		return nil
	}
	turns := make([]logicalToolTurn, 0, len(items))
	pendingBatchByID := make(map[string]int)
	batchTurnIdx := make(map[int]int)
	nextBatchID := 0
	inCallRun := false
	for i, raw := range items {
		itemMap, ok := raw.(map[string]any)
		if !ok {
			inCallRun = false
			turns = append(turns, logicalToolTurn{indices: []int{i}})
			continue
		}
		itemType, _ := itemMap["type"].(string)
		switch itemType {
		case "function_call":
			if !inCallRun {
				nextBatchID++
				inCallRun = true
				turns = append(turns, logicalToolTurn{indices: []int{i}})
			} else {
				turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
			}
			if cid, ok := itemMap["call_id"].(string); ok && cid != "" {
				pendingBatchByID[cid] = nextBatchID
			}
		case "function_call_output":
			inCallRun = false
			cid, _ := itemMap["call_id"].(string)
			if cid != "" {
				if bg, ok := pendingBatchByID[cid]; ok {
					if tIdx, exists := batchTurnIdx[bg]; exists {
						turns[tIdx].indices = append(turns[tIdx].indices, i)
						continue
					}
					batchTurnIdx[bg] = len(turns)
					turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
					continue
				}
			}
			if len(turns) > 0 && turns[len(turns)-1].isToolBatch {
				turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
			} else {
				turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
			}
		default:
			inCallRun = false
			turns = append(turns, logicalToolTurn{indices: []int{i}})
		}
	}
	return protectedIndicesFromLogicalTurns(turns, keepRecent)
}

func protectedAnthropicToolIndices(msgs []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(msgs) == 0 {
		return nil
	}
	turns := make([]logicalToolTurn, 0, len(msgs))
	pendingBatchByID := make(map[string]int)
	batchTurnIdx := make(map[int]int)
	nextBatchID := 0
	for i, raw := range msgs {
		msgMap, ok := raw.(map[string]any)
		if !ok {
			turns = append(turns, logicalToolTurn{indices: []int{i}})
			continue
		}
		role, _ := msgMap["role"].(string)
		parts, hasParts := msgMap["content"].([]any)
		if role == "assistant" && hasParts {
			created := false
			for _, part := range parts {
				if pm, ok := part.(map[string]any); ok && pm["type"] == "tool_use" {
					if id, ok := pm["id"].(string); ok && id != "" {
						if !created {
							nextBatchID++
							created = true
						}
						pendingBatchByID[id] = nextBatchID
					}
				}
			}
			turns = append(turns, logicalToolTurn{indices: []int{i}})
			continue
		}
		if role == "user" && hasParts {
			hasToolResult := false
			matchedBatch := 0
			for _, part := range parts {
				if pm, ok := part.(map[string]any); ok && pm["type"] == "tool_result" {
					hasToolResult = true
					if tid, ok := pm["tool_use_id"].(string); ok && tid != "" {
						if bg, exists := pendingBatchByID[tid]; exists {
							matchedBatch = bg
						}
					}
				}
			}
			if hasToolResult {
				if matchedBatch > 0 {
					if tIdx, exists := batchTurnIdx[matchedBatch]; exists {
						turns[tIdx].indices = append(turns[tIdx].indices, i)
						continue
					}
					batchTurnIdx[matchedBatch] = len(turns)
					turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
					continue
				}
				if len(turns) > 0 && turns[len(turns)-1].isToolBatch {
					turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
				} else {
					turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
				}
				continue
			}
		}
		turns = append(turns, logicalToolTurn{indices: []int{i}})
	}
	return protectedIndicesFromLogicalTurns(turns, keepRecent)
}

func protectedGeminiToolIndices(contents []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(contents) == 0 {
		return nil
	}
	turns := make([]logicalToolTurn, 0, len(contents))
	pendingBatchByID := make(map[string]int)
	batchTurnIdx := make(map[int]int)
	nextBatchID := 0
	for i, raw := range contents {
		itemMap, ok := raw.(map[string]any)
		if !ok {
			turns = append(turns, logicalToolTurn{indices: []int{i}})
			continue
		}
		role, _ := itemMap["role"].(string)
		parts, _ := itemMap["parts"].([]any)
		if role == "model" {
			created := false
			for _, part := range parts {
				pm, ok := part.(map[string]any)
				if !ok {
					continue
				}
				fc, ok := pm["functionCall"].(map[string]any)
				if !ok {
					fc, ok = pm["function_call"].(map[string]any)
				}
				if ok {
					if id, ok := fc["id"].(string); ok && id != "" {
						if !created {
							nextBatchID++
							created = true
						}
						pendingBatchByID[id] = nextBatchID
					}
				}
			}
			turns = append(turns, logicalToolTurn{indices: []int{i}})
			continue
		}
		hasFnResp := false
		matchedBatch := 0
		for _, part := range parts {
			pm, ok := part.(map[string]any)
			if !ok {
				continue
			}
			fr, ok := pm["functionResponse"].(map[string]any)
			if !ok {
				fr, ok = pm["function_response"].(map[string]any)
			}
			if ok {
				hasFnResp = true
				if id, ok := fr["id"].(string); ok && id != "" {
					if bg, exists := pendingBatchByID[id]; exists {
						matchedBatch = bg
					}
				}
			}
		}
		if hasFnResp {
			if matchedBatch > 0 {
				if tIdx, exists := batchTurnIdx[matchedBatch]; exists {
					turns[tIdx].indices = append(turns[tIdx].indices, i)
					continue
				}
				batchTurnIdx[matchedBatch] = len(turns)
				turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
				continue
			}
			if len(turns) > 0 && turns[len(turns)-1].isToolBatch {
				turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
			} else {
				turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
			}
			continue
		}
		turns = append(turns, logicalToolTurn{indices: []int{i}})
	}
	return protectedIndicesFromLogicalTurns(turns, keepRecent)
}

func appendProxyToolResultBlock(blocks *[]proxyTextBlock, text string, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithEncoding(blocks, text, "", apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithEncoding(blocks *[]proxyTextBlock, text, encoding string, apply func(string), estOrig, estComp *int) {
	if len(*blocks) >= maxProxyCollectedBlocks || utf8.RuneCountInString(strings.TrimSpace(text)) < minToolResultCompressRunes {
		t := countProxyTokens(text, encoding)
		*estOrig += t
		*estComp += t
		return
	}
	*blocks = append(*blocks, proxyTextBlock{
		role:      "tool_result",
		text:      text,
		apply:     apply,
		localOnly: true,
	})
}

// appendProxyTextBlock 只把够长的文本加入编译队列；短文本按原文计入统计。
func appendProxyTextBlock(blocks *[]proxyTextBlock, role, text string, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	appendProxyTextBlockWithEncoding(blocks, role, text, "", reqKeywords, apply, estOrig, estComp)
}

func appendProxyTextBlockWithEncoding(blocks *[]proxyTextBlock, role, text, encoding string, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	if len(*blocks) >= maxProxyCollectedBlocks || utf8.RuneCountInString(strings.TrimSpace(text)) < snapshotProxyPolicy().MinRunes {
		t := countProxyTokens(text, encoding)
		*estOrig += t
		*estComp += t
		return
	}
	*blocks = append(*blocks, proxyTextBlock{
		role:        capToolLabel(role),
		text:        text,
		reqKeywords: reqKeywords,
		apply:       apply,
	})
}

const maxSchemaTraversalDepth = 16

// Only description strings are eligible for compilation. Schema keywords,
// property names, enum values and all other protocol data keep their values.
func collectSchemaBlocks(toolLabel string, node map[string]any, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepth(context.Background(), toolLabel, node, "", 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksWithEncoding(toolLabel string, node map[string]any, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepth(context.Background(), toolLabel, node, encoding, 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksWithContext(ctx context.Context, toolLabel string, node map[string]any, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepth(ctx, toolLabel, node, encoding, 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksDepth(ctx context.Context, toolLabel string, node map[string]any, encoding string, depth int, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	if node == nil || depth > maxSchemaTraversalDepth || len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
		return
	}
	toolLabel = capToolLabel(toolLabel)
	if desc, ok := node["description"].(string); ok {
		target := node
		appendProxyTextBlockWithEncoding(blocks, toolLabel, desc, encoding, nil, func(v string) { target["description"] = v }, estOrig, estComp)
	}
	if props, ok := node["properties"].(map[string]any); ok {
		for propName, propVal := range props {
			if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
				return
			}
			if propMap, ok := propVal.(map[string]any); ok {
				collectSchemaBlocksDepth(ctx, appendToolLabelSegment(toolLabel, "."+propName), propMap, encoding, depth+1, blocks, estOrig, estComp)
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		collectSchemaBlocksDepth(ctx, appendToolLabelSegment(toolLabel, "[]"), items, encoding, depth+1, blocks, estOrig, estComp)
	}
	if prefixItems, ok := node["prefixItems"].([]any); ok {
		for i, item := range prefixItems {
			if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
				return
			}
			if itemMap, ok := item.(map[string]any); ok {
				collectSchemaBlocksDepth(ctx, appendToolLabelSegment(toolLabel, fmt.Sprintf("[%d]", i)), itemMap, encoding, depth+1, blocks, estOrig, estComp)
			}
		}
	}
	if addProps, ok := node["additionalProperties"].(map[string]any); ok {
		collectSchemaBlocksDepth(ctx, appendToolLabelSegment(toolLabel, ".*"), addProps, encoding, depth+1, blocks, estOrig, estComp)
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := node[keyword].([]any); ok {
			for i, v := range variants {
				if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
					return
				}
				if vMap, ok := v.(map[string]any); ok {
					collectSchemaBlocksDepth(ctx, appendToolLabelSegment(toolLabel, fmt.Sprintf(".%s[%d]", keyword, i)), vMap, encoding, depth+1, blocks, estOrig, estComp)
				}
			}
		}
	}
	for _, defsKey := range []string{"$defs", "definitions"} {
		if defs, ok := node[defsKey].(map[string]any); ok {
			for defName, defVal := range defs {
				if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
					return
				}
				if defMap, ok := defVal.(map[string]any); ok {
					collectSchemaBlocksDepth(ctx, appendToolLabelSegment(toolLabel, "."+defsKey+"."+defName), defMap, encoding, depth+1, blocks, estOrig, estComp)
				}
			}
		}
	}
}

func hasCacheControl(m map[string]any) bool {
	if m == nil {
		return false
	}
	v, ok := m["cache_control"]
	return ok && v != nil
}

func messageHasCacheControl(msgMap map[string]any) bool {
	if hasCacheControl(msgMap) {
		return true
	}
	for _, field := range []string{"content", "output"} {
		if parts, ok := msgMap[field].([]any); ok {
			for _, part := range parts {
				if partMap, ok := part.(map[string]any); ok && hasCacheControl(partMap) {
					return true
				}
			}
		}
	}
	return false
}

func estimateSchemaDescriptionTokens(node map[string]any, depth int, estOrig, estComp *int) {
	estimateSchemaDescriptionTokensWithContext(context.Background(), node, "", depth, estOrig, estComp)
}

func estimateSchemaDescriptionTokensWithEncoding(node map[string]any, encoding string, depth int, estOrig, estComp *int) {
	estimateSchemaDescriptionTokensWithContext(context.Background(), node, encoding, depth, estOrig, estComp)
}

func estimateSchemaDescriptionTokensWithContext(ctx context.Context, node map[string]any, encoding string, depth int, estOrig, estComp *int) {
	if node == nil || depth > maxSchemaTraversalDepth || (ctx != nil && ctx.Err() != nil) {
		return
	}
	if desc, ok := node["description"].(string); ok {
		t := countProxyTokens(desc, encoding)
		*estOrig += t
		*estComp += t
	}
	if props, ok := node["properties"].(map[string]any); ok {
		for _, propVal := range props {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			if propMap, ok := propVal.(map[string]any); ok {
				estimateSchemaDescriptionTokensWithContext(ctx, propMap, encoding, depth+1, estOrig, estComp)
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		estimateSchemaDescriptionTokensWithContext(ctx, items, encoding, depth+1, estOrig, estComp)
	}
	if prefixItems, ok := node["prefixItems"].([]any); ok {
		for _, item := range prefixItems {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			if itemMap, ok := item.(map[string]any); ok {
				estimateSchemaDescriptionTokensWithContext(ctx, itemMap, encoding, depth+1, estOrig, estComp)
			}
		}
	}
	if addProps, ok := node["additionalProperties"].(map[string]any); ok {
		estimateSchemaDescriptionTokensWithContext(ctx, addProps, encoding, depth+1, estOrig, estComp)
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := node[keyword].([]any); ok {
			for _, v := range variants {
				if ctx != nil && ctx.Err() != nil {
					return
				}
				if vMap, ok := v.(map[string]any); ok {
					estimateSchemaDescriptionTokensWithContext(ctx, vMap, encoding, depth+1, estOrig, estComp)
				}
			}
		}
	}
	for _, defsKey := range []string{"$defs", "definitions"} {
		if defs, ok := node[defsKey].(map[string]any); ok {
			for _, defVal := range defs {
				if ctx != nil && ctx.Err() != nil {
					return
				}
				if defMap, ok := defVal.(map[string]any); ok {
					estimateSchemaDescriptionTokensWithContext(ctx, defMap, encoding, depth+1, estOrig, estComp)
				}
			}
		}
	}
}

func estimateToolsDescriptionsTokens(tools []any, estOrig, estComp *int) {
	estimateToolsDescriptionsTokensWithContext(context.Background(), tools, "", estOrig, estComp)
}

func estimateToolsDescriptionsTokensWithEncoding(tools []any, encoding string, estOrig, estComp *int) {
	estimateToolsDescriptionsTokensWithContext(context.Background(), tools, encoding, estOrig, estComp)
}

func estimateToolsDescriptionsTokensWithContext(ctx context.Context, tools []any, encoding string, estOrig, estComp *int) {
	for _, item := range tools {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		toolMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if fnMap, ok := toolMap["function"].(map[string]any); ok {
			if desc, ok := fnMap["description"].(string); ok {
				t := countProxyTokens(desc, encoding)
				*estOrig += t
				*estComp += t
			}
			if params, ok := fnMap["parameters"].(map[string]any); ok {
				estimateSchemaDescriptionTokensWithContext(ctx, params, encoding, 0, estOrig, estComp)
			}
			continue
		}
		if desc, ok := toolMap["description"].(string); ok {
			t := countProxyTokens(desc, encoding)
			*estOrig += t
			*estComp += t
		}
		if schema, ok := toolMap["input_schema"].(map[string]any); ok {
			estimateSchemaDescriptionTokensWithContext(ctx, schema, encoding, 0, estOrig, estComp)
		}
		if params, ok := toolMap["parameters"].(map[string]any); ok {
			estimateSchemaDescriptionTokensWithContext(ctx, params, encoding, 0, estOrig, estComp)
		}
	}
}

func collectToolsBlocksWithOptions(tools []any, skipCacheControl bool, blocks *[]proxyTextBlock, estOrig, estComp *int) bool {
	return collectToolsBlocksWithEncoding(tools, skipCacheControl, "", blocks, estOrig, estComp)
}

func collectToolsBlocksWithEncoding(tools []any, skipCacheControl bool, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) bool {
	return collectToolsBlocksWithContext(context.Background(), tools, skipCacheControl, encoding, blocks, estOrig, estComp)
}

func collectToolsBlocksWithContext(ctx context.Context, tools []any, skipCacheControl bool, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) bool {
	lastCachedIdx := -1
	if skipCacheControl {
		// In Anthropic prompt caching, placing cache_control on tool[k] caches the
		// entire tools[0..k] prefix; mutating any earlier tool busts that prefix.
		for i, item := range tools {
			if ctx != nil && ctx.Err() != nil {
				return lastCachedIdx >= 0
			}
			if toolMap, ok := item.(map[string]any); ok && hasCacheControl(toolMap) {
				lastCachedIdx = i
			}
		}
	}
	for i, item := range tools {
		if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
			break
		}
		if i <= lastCachedIdx {
			continue
		}
		toolMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if fnMap, ok := toolMap["function"].(map[string]any); ok {
			fnName, _ := fnMap["name"].(string)
			if fnName == "" {
				fnName = "unknown"
			}
			label := appendToolLabelSegment("tool:", fnName)
			if desc, ok := fnMap["description"].(string); ok {
				target := fnMap
				appendProxyTextBlockWithEncoding(blocks, label, desc, encoding, nil, func(v string) { target["description"] = v }, estOrig, estComp)
			}
			if params, ok := fnMap["parameters"].(map[string]any); ok {
				collectSchemaBlocksWithContext(ctx, label, params, encoding, blocks, estOrig, estComp)
			}
			continue
		}

		toolName, _ := toolMap["name"].(string)
		if toolName == "" {
			toolName = "unknown"
		}
		label := appendToolLabelSegment("tool:", toolName)
		if desc, ok := toolMap["description"].(string); ok {
			target := toolMap
			appendProxyTextBlockWithEncoding(blocks, label, desc, encoding, nil, func(v string) { target["description"] = v }, estOrig, estComp)
		}
		if schema, ok := toolMap["input_schema"].(map[string]any); ok {
			collectSchemaBlocksWithContext(ctx, label, schema, encoding, blocks, estOrig, estComp)
		}
		// OpenAI Responses API uses flat function tools with top-level "parameters".
		if params, ok := toolMap["parameters"].(map[string]any); ok {
			collectSchemaBlocksWithContext(ctx, label, params, encoding, blocks, estOrig, estComp)
		}
	}
	return lastCachedIdx >= 0
}

func collectToolsBlocks(tools []any, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	_ = collectToolsBlocksWithOptions(tools, false, blocks, estOrig, estComp)
}

func isToolSchemaCacheProtected(protocol string, payload map[string]any, skipCacheControl bool) bool {
	if payload == nil || !skipCacheControl {
		return false
	}
	if hasOpenAIPromptCacheKey(payload) {
		return true
	}
	if protocol == "openai" {
		if msgs, ok := payload["messages"].([]any); ok {
			for _, m := range msgs {
				if msgMap, ok := m.(map[string]any); ok && messageHasCacheControl(msgMap) {
					return true
				}
			}
		}
		if inputs, ok := payload["input"].([]any); ok {
			for _, item := range inputs {
				if itemMap, ok := item.(map[string]any); ok && messageHasCacheControl(itemMap) {
					return true
				}
			}
		}
	}
	if protocol == "anthropic" {
		if hasCacheControl(payload) {
			return true
		}
		if sysSlice, ok := payload["system"].([]any); ok {
			for _, block := range sysSlice {
				if blockMap, ok := block.(map[string]any); ok && hasCacheControl(blockMap) {
					return true
				}
			}
		}
		if msgs, ok := payload["messages"].([]any); ok {
			for _, m := range msgs {
				if msgMap, ok := m.(map[string]any); ok && messageHasCacheControl(msgMap) {
					return true
				}
			}
		}
	}
	if protocol == "gemini" {
		cc, _ := payload["cachedContent"].(string)
		if cc == "" {
			cc, _ = payload["cached_content"].(string)
		}
		if strings.TrimSpace(cc) != "" {
			return true
		}
	}
	return false
}

func visitToolsListSchemas(tools []any, skipCacheControl, stopOnFirst bool, fn func(map[string]any) bool) bool {
	lastCachedIdx := -1
	if skipCacheControl {
		for i, item := range tools {
			if toolMap, ok := item.(map[string]any); ok && hasCacheControl(toolMap) {
				lastCachedIdx = i
			}
		}
	}
	matched := false
	check := func(schema map[string]any) bool {
		if schema != nil && fn(schema) {
			matched = true
			return stopOnFirst
		}
		return false
	}
	for i, rawTool := range tools {
		if i <= lastCachedIdx {
			continue
		}
		toolMap, ok := rawTool.(map[string]any)
		if !ok {
			continue
		}
		if fnMap, ok := toolMap["function"].(map[string]any); ok {
			if params, ok := fnMap["parameters"].(map[string]any); ok && check(params) {
				return true
			}
		}
		if schema, ok := toolMap["input_schema"].(map[string]any); ok && check(schema) {
			return true
		}
		if params, ok := toolMap["parameters"].(map[string]any); ok && check(params) {
			return true
		}
		for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
			if decls, ok := toolMap[declKey].([]any); ok {
				for _, rawDecl := range decls {
					if declMap, ok := rawDecl.(map[string]any); ok {
						if params, ok := declMap["parameters"].(map[string]any); ok && check(params) {
							return true
						}
					}
				}
			}
		}
	}
	return matched
}

func hasPrunableToolsListSchemas(tools []any, skipCacheControl bool) bool {
	return visitToolsListSchemas(tools, skipCacheControl, true, hasPrunableJSONSchema)
}

func pruneToolsListSchemas(tools []any, skipCacheControl bool) bool {
	return visitToolsListSchemas(tools, skipCacheControl, false, compactJSONSchemaLossless)
}

func measurePrunedToolsSavings(tools []any, cloneFirst, skipCacheControl bool) (int, bool) {
	_, saved, ok := measurePrunedToolsTotalsWithEncoding(tools, cloneFirst, skipCacheControl, "")
	return saved, ok
}

func measurePrunedToolsSavingsWithEncoding(tools []any, cloneFirst, skipCacheControl bool, encoding string) (int, bool) {
	_, saved, ok := measurePrunedToolsTotalsWithEncoding(tools, cloneFirst, skipCacheControl, encoding)
	return saved, ok
}

func measurePrunedToolsTotalsWithEncoding(tools []any, cloneFirst, skipCacheControl bool, encoding string) (origTokens int, savedTokens int, ok bool) {
	if len(tools) == 0 || !hasPrunableToolsListSchemas(tools, skipCacheControl) {
		return 0, 0, false
	}
	beforeRaw, beforeErr := json.Marshal(tools)
	if beforeErr != nil {
		return 0, 0, false
	}
	// Always prune on a cloned copy first and commit back to caller's slice only
	// after verifying positive token savings, so zero-gain or errored measurements
	// never mutate the outbound request or falsely mark it adopted.
	dec := json.NewDecoder(bytes.NewReader(beforeRaw))
	dec.UseNumber()
	var cloned []any
	if err := dec.Decode(&cloned); err != nil || len(cloned) != len(tools) {
		return 0, 0, false
	}
	if !pruneToolsListSchemas(cloned, skipCacheControl) {
		return 0, 0, false
	}
	afterRaw, afterErr := json.Marshal(cloned)
	if afterErr != nil {
		return 0, 0, false
	}
	beforeTok := countProxyTokens(string(beforeRaw), encoding)
	afterTok := countProxyTokens(string(afterRaw), encoding)
	savedTok := beforeTok - afterTok
	if savedTok <= 0 {
		return 0, 0, false
	}
	if !cloneFirst {
		copy(tools, cloned)
	}
	return beforeTok, savedTok, true
}

func compactUnprotectedToolSchemas(protocol string, payload map[string]any, skipCacheControl bool) (int, bool) {
	_, saved, ok := compactUnprotectedToolSchemasWithTotals(protocol, payload, skipCacheControl, "")
	return saved, ok
}

func compactUnprotectedToolSchemasWithEncoding(protocol string, payload map[string]any, skipCacheControl bool, encoding string) (int, bool) {
	_, saved, ok := compactUnprotectedToolSchemasWithTotals(protocol, payload, skipCacheControl, encoding)
	return saved, ok
}

func compactUnprotectedToolSchemasWithTotals(protocol string, payload map[string]any, skipCacheControl bool, encoding string) (int, int, bool) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, 0, false
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0, 0, false
	}
	return measurePrunedToolsTotalsWithEncoding(tools, false, skipCacheControl, encoding)
}

func estimateUnprotectedToolSchemasSavings(protocol string, payload map[string]any, skipCacheControl bool) int {
	_, saved := estimateUnprotectedToolSchemasTotals(protocol, payload, skipCacheControl, "")
	return saved
}

func estimateUnprotectedToolSchemasSavingsWithEncoding(protocol string, payload map[string]any, skipCacheControl bool, encoding string) int {
	_, saved := estimateUnprotectedToolSchemasTotals(protocol, payload, skipCacheControl, encoding)
	return saved
}

func estimateUnprotectedToolSchemasTotals(protocol string, payload map[string]any, skipCacheControl bool, encoding string) (int, int) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, 0
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0, 0
	}
	orig, saved, ok := measurePrunedToolsTotalsWithEncoding(tools, true, skipCacheControl, encoding)
	if !ok {
		return 0, 0
	}
	return orig, saved
}
