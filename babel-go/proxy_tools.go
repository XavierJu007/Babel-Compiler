package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const minToolResultCompressRunes = 80

func appendProxyToolResultBlock(blocks *[]proxyTextBlock, text string, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithEncoding(blocks, text, "", apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithEncoding(blocks *[]proxyTextBlock, text, encoding string, apply func(string), estOrig, estComp *int) {
	if utf8.RuneCountInString(strings.TrimSpace(text)) < minToolResultCompressRunes {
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
	if utf8.RuneCountInString(strings.TrimSpace(text)) < snapshotProxyPolicy().MinRunes {
		t := countProxyTokens(text, encoding)
		*estOrig += t
		*estComp += t
		return
	}
	*blocks = append(*blocks, proxyTextBlock{
		role:        role,
		text:        text,
		reqKeywords: reqKeywords,
		apply:       apply,
	})
}

const maxSchemaTraversalDepth = 16

// Only description strings are eligible for compilation. Schema keywords,
// property names, enum values and all other protocol data keep their values.
func collectSchemaBlocks(toolLabel string, node map[string]any, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepth(toolLabel, node, "", 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksWithEncoding(toolLabel string, node map[string]any, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepth(toolLabel, node, encoding, 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksDepth(toolLabel string, node map[string]any, encoding string, depth int, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	if node == nil || depth > maxSchemaTraversalDepth {
		return
	}
	if desc, ok := node["description"].(string); ok {
		target := node
		appendProxyTextBlockWithEncoding(blocks, toolLabel, desc, encoding, nil, func(v string) { target["description"] = v }, estOrig, estComp)
	}
	if props, ok := node["properties"].(map[string]any); ok {
		for propName, propVal := range props {
			if propMap, ok := propVal.(map[string]any); ok {
				collectSchemaBlocksDepth(toolLabel+"."+propName, propMap, encoding, depth+1, blocks, estOrig, estComp)
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		collectSchemaBlocksDepth(toolLabel+"[]", items, encoding, depth+1, blocks, estOrig, estComp)
	}
	if prefixItems, ok := node["prefixItems"].([]any); ok {
		for i, item := range prefixItems {
			if itemMap, ok := item.(map[string]any); ok {
				collectSchemaBlocksDepth(fmt.Sprintf("%s[%d]", toolLabel, i), itemMap, encoding, depth+1, blocks, estOrig, estComp)
			}
		}
	}
	if addProps, ok := node["additionalProperties"].(map[string]any); ok {
		collectSchemaBlocksDepth(toolLabel+".*", addProps, encoding, depth+1, blocks, estOrig, estComp)
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := node[keyword].([]any); ok {
			for i, v := range variants {
				if vMap, ok := v.(map[string]any); ok {
					collectSchemaBlocksDepth(fmt.Sprintf("%s.%s[%d]", toolLabel, keyword, i), vMap, encoding, depth+1, blocks, estOrig, estComp)
				}
			}
		}
	}
	for _, defsKey := range []string{"$defs", "definitions"} {
		if defs, ok := node[defsKey].(map[string]any); ok {
			for defName, defVal := range defs {
				if defMap, ok := defVal.(map[string]any); ok {
					collectSchemaBlocksDepth(toolLabel+"."+defsKey+"."+defName, defMap, encoding, depth+1, blocks, estOrig, estComp)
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
	if parts, ok := msgMap["content"].([]any); ok {
		for _, part := range parts {
			if partMap, ok := part.(map[string]any); ok && hasCacheControl(partMap) {
				return true
			}
		}
	}
	return false
}

func estimateSchemaDescriptionTokens(node map[string]any, depth int, estOrig, estComp *int) {
	estimateSchemaDescriptionTokensWithEncoding(node, "", depth, estOrig, estComp)
}

func estimateSchemaDescriptionTokensWithEncoding(node map[string]any, encoding string, depth int, estOrig, estComp *int) {
	if node == nil || depth > maxSchemaTraversalDepth {
		return
	}
	if desc, ok := node["description"].(string); ok {
		t := countProxyTokens(desc, encoding)
		*estOrig += t
		*estComp += t
	}
	if props, ok := node["properties"].(map[string]any); ok {
		for _, propVal := range props {
			if propMap, ok := propVal.(map[string]any); ok {
				estimateSchemaDescriptionTokensWithEncoding(propMap, encoding, depth+1, estOrig, estComp)
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		estimateSchemaDescriptionTokensWithEncoding(items, encoding, depth+1, estOrig, estComp)
	}
	if prefixItems, ok := node["prefixItems"].([]any); ok {
		for _, item := range prefixItems {
			if itemMap, ok := item.(map[string]any); ok {
				estimateSchemaDescriptionTokensWithEncoding(itemMap, encoding, depth+1, estOrig, estComp)
			}
		}
	}
	if addProps, ok := node["additionalProperties"].(map[string]any); ok {
		estimateSchemaDescriptionTokensWithEncoding(addProps, encoding, depth+1, estOrig, estComp)
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := node[keyword].([]any); ok {
			for _, v := range variants {
				if vMap, ok := v.(map[string]any); ok {
					estimateSchemaDescriptionTokensWithEncoding(vMap, encoding, depth+1, estOrig, estComp)
				}
			}
		}
	}
	for _, defsKey := range []string{"$defs", "definitions"} {
		if defs, ok := node[defsKey].(map[string]any); ok {
			for _, defVal := range defs {
				if defMap, ok := defVal.(map[string]any); ok {
					estimateSchemaDescriptionTokensWithEncoding(defMap, encoding, depth+1, estOrig, estComp)
				}
			}
		}
	}
}

func estimateToolsDescriptionsTokens(tools []any, estOrig, estComp *int) {
	estimateToolsDescriptionsTokensWithEncoding(tools, "", estOrig, estComp)
}

func estimateToolsDescriptionsTokensWithEncoding(tools []any, encoding string, estOrig, estComp *int) {
	for _, item := range tools {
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
				estimateSchemaDescriptionTokensWithEncoding(params, encoding, 0, estOrig, estComp)
			}
			continue
		}
		if desc, ok := toolMap["description"].(string); ok {
			t := countProxyTokens(desc, encoding)
			*estOrig += t
			*estComp += t
		}
		if schema, ok := toolMap["input_schema"].(map[string]any); ok {
			estimateSchemaDescriptionTokensWithEncoding(schema, encoding, 0, estOrig, estComp)
		}
		if params, ok := toolMap["parameters"].(map[string]any); ok {
			estimateSchemaDescriptionTokensWithEncoding(params, encoding, 0, estOrig, estComp)
		}
	}
}

func collectToolsBlocksWithOptions(tools []any, skipCacheControl bool, blocks *[]proxyTextBlock, estOrig, estComp *int) bool {
	return collectToolsBlocksWithEncoding(tools, skipCacheControl, "", blocks, estOrig, estComp)
}

func collectToolsBlocksWithEncoding(tools []any, skipCacheControl bool, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) bool {
	lastCachedIdx := -1
	if skipCacheControl {
		// In Anthropic prompt caching, placing cache_control on tool[k] caches the
		// entire tools[0..k] prefix; mutating any earlier tool busts that prefix.
		for i, item := range tools {
			if toolMap, ok := item.(map[string]any); ok && hasCacheControl(toolMap) {
				lastCachedIdx = i
			}
		}
	}
	for i, item := range tools {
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
			label := "tool:" + fnName
			if desc, ok := fnMap["description"].(string); ok {
				target := fnMap
				appendProxyTextBlockWithEncoding(blocks, label, desc, encoding, nil, func(v string) { target["description"] = v }, estOrig, estComp)
			}
			if params, ok := fnMap["parameters"].(map[string]any); ok {
				collectSchemaBlocksWithEncoding(label, params, encoding, blocks, estOrig, estComp)
			}
			continue
		}

		toolName, _ := toolMap["name"].(string)
		if toolName == "" {
			toolName = "unknown"
		}
		label := "tool:" + toolName
		if desc, ok := toolMap["description"].(string); ok {
			target := toolMap
			appendProxyTextBlockWithEncoding(blocks, label, desc, encoding, nil, func(v string) { target["description"] = v }, estOrig, estComp)
		}
		if schema, ok := toolMap["input_schema"].(map[string]any); ok {
			collectSchemaBlocksWithEncoding(label, schema, encoding, blocks, estOrig, estComp)
		}
		// OpenAI Responses API uses flat function tools with top-level "parameters".
		if params, ok := toolMap["parameters"].(map[string]any); ok {
			collectSchemaBlocksWithEncoding(label, params, encoding, blocks, estOrig, estComp)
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
	if protocol == "anthropic" {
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
	return measurePrunedToolsSavingsWithEncoding(tools, cloneFirst, skipCacheControl, "")
}

func measurePrunedToolsSavingsWithEncoding(tools []any, cloneFirst, skipCacheControl bool, encoding string) (int, bool) {
	if len(tools) == 0 || !hasPrunableToolsListSchemas(tools, skipCacheControl) {
		return 0, false
	}
	beforeRaw, beforeErr := json.Marshal(tools)
	targetTools := tools
	if cloneFirst {
		if beforeErr != nil {
			return 0, false
		}
		dec := json.NewDecoder(bytes.NewReader(beforeRaw))
		dec.UseNumber()
		var cloned []any
		if err := dec.Decode(&cloned); err != nil {
			return 0, false
		}
		targetTools = cloned
	}
	if !pruneToolsListSchemas(targetTools, skipCacheControl) {
		return 0, false
	}
	savedTokens := 0
	if beforeErr == nil {
		if afterRaw, afterErr := json.Marshal(targetTools); afterErr == nil {
			diff := countProxyTokens(string(beforeRaw), encoding) - countProxyTokens(string(afterRaw), encoding)
			if diff > 0 {
				savedTokens = diff
			}
		}
	}
	return savedTokens, true
}

func compactUnprotectedToolSchemas(protocol string, payload map[string]any, skipCacheControl bool) (int, bool) {
	return compactUnprotectedToolSchemasWithEncoding(protocol, payload, skipCacheControl, "")
}

func compactUnprotectedToolSchemasWithEncoding(protocol string, payload map[string]any, skipCacheControl bool, encoding string) (int, bool) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, false
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0, false
	}
	return measurePrunedToolsSavingsWithEncoding(tools, false, skipCacheControl, encoding)
}

func estimateUnprotectedToolSchemasSavings(protocol string, payload map[string]any, skipCacheControl bool) int {
	return estimateUnprotectedToolSchemasSavingsWithEncoding(protocol, payload, skipCacheControl, "")
}

func estimateUnprotectedToolSchemasSavingsWithEncoding(protocol string, payload map[string]any, skipCacheControl bool, encoding string) int {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0
	}
	saved, _ := measurePrunedToolsSavingsWithEncoding(tools, true, skipCacheControl, encoding)
	return saved
}
