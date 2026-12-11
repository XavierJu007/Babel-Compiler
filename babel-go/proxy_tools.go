package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	minToolResultCompressRunes         = 80
	minToolResultDuplicateSavingsBytes = 80
	minToolDescriptionRunes            = 60
	toolResultDistillEpoch             = 4
	maxProxyCollectedBlocks            = 256
	maxToolLabelBytes                  = 128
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

func openAIChatLogicalTurns(msgs []any) []logicalToolTurn {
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
	return turns
}

func protectedOpenAIChatToolIndices(msgs []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(msgs) == 0 {
		return nil
	}
	return protectedIndicesFromLogicalTurns(openAIChatLogicalTurns(msgs), keepRecent)
}

func responsesLogicalTurns(items []any) []logicalToolTurn {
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
	return turns
}

func protectedResponsesToolIndices(items []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(items) == 0 {
		return nil
	}
	return protectedIndicesFromLogicalTurns(responsesLogicalTurns(items), keepRecent)
}

func anthropicLogicalTurns(msgs []any) []logicalToolTurn {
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
	return turns
}

func protectedAnthropicToolIndices(msgs []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(msgs) == 0 {
		return nil
	}
	return protectedIndicesFromLogicalTurns(anthropicLogicalTurns(msgs), keepRecent)
}

func geminiLogicalTurns(contents []any) []logicalToolTurn {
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
	return turns
}

func protectedGeminiToolIndices(contents []any, keepRecent int) map[int]bool {
	if keepRecent <= 0 || len(contents) == 0 {
		return nil
	}
	return protectedIndicesFromLogicalTurns(geminiLogicalTurns(contents), keepRecent)
}

// distillableIndicesFromLogicalTurns selects historical tool batches eligible for
// structural distillation. In "epoch" mode it only freezes batches in completed
// multiples of toolResultDistillEpoch (4 batches) so the upstream prompt-cache prefix
// stays byte-stable for several turns between epoch commits.
func distillableIndicesFromLogicalTurns(turns []logicalToolTurn, protected map[int]bool, lastCachedIdx int, mode string) map[int]bool {
	if (mode != "epoch" && mode != "aggressive") || len(turns) == 0 {
		return nil
	}
	var oldBatches []logicalToolTurn
	for _, turn := range turns {
		if !turn.isToolBatch || len(turn.indices) == 0 {
			continue
		}
		eligible := true
		for _, idx := range turn.indices {
			if idx <= lastCachedIdx || protected[idx] {
				eligible = false
				break
			}
		}
		if eligible {
			oldBatches = append(oldBatches, turn)
		}
	}
	if len(oldBatches) == 0 {
		return nil
	}
	cutoff := len(oldBatches)
	if mode == "epoch" {
		cutoff = (len(oldBatches) / toolResultDistillEpoch) * toolResultDistillEpoch
	}
	if cutoff <= 0 {
		return nil
	}
	distillable := make(map[int]bool, cutoff*2)
	for _, batch := range oldBatches[:cutoff] {
		for _, idx := range batch.indices {
			distillable[idx] = true
		}
	}
	return distillable
}

func toolTurnNumbersFromLogicalTurns(turns []logicalToolTurn) map[int]int {
	if len(turns) == 0 {
		return nil
	}
	out := make(map[int]int)
	toolTurn := 0
	for _, turn := range turns {
		if !turn.isToolBatch {
			continue
		}
		toolTurn++
		for _, idx := range turn.indices {
			out[idx] = toolTurn
		}
	}
	return out
}

type proxyToolResultOccur struct {
	hash        [32]byte
	text        string
	turnIndex   int
	slotGroup   int
	callID      string
	toolName    string
	blockIdx    int
	distillMode string
}

type proxyToolResultTracker struct {
	occurs []proxyToolResultOccur
}

func newProxyToolResultTracker(enabled bool) *proxyToolResultTracker {
	if !enabled {
		return nil
	}
	return &proxyToolResultTracker{}
}

func (t *proxyToolResultTracker) record(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, blockIdx int) {
	if t == nil || len(text) < minToolResultCompressRunes {
		return
	}
	t.occurs = append(t.occurs, proxyToolResultOccur{
		hash:        sha256.Sum256([]byte(text)),
		text:        text,
		turnIndex:   turnIndex,
		slotGroup:   slotGroup,
		callID:      callID,
		toolName:    toolName,
		blockIdx:    blockIdx,
		distillMode: distillMode,
	})
}

func formatDuplicateToolResultTarget(occ proxyToolResultOccur) string {
	switch {
	case occ.callID != "" && occ.turnIndex > 0:
		return fmt.Sprintf("call_id=%s turn=%d", occ.callID, occ.turnIndex)
	case occ.toolName != "" && occ.turnIndex > 0:
		return fmt.Sprintf("tool=%s turn=%d", occ.toolName, occ.turnIndex)
	case occ.turnIndex > 0:
		return fmt.Sprintf("turn=%d", occ.turnIndex)
	case occ.callID != "":
		return fmt.Sprintf("call_id=%s", occ.callID)
	case occ.toolName != "":
		return fmt.Sprintf("tool=%s", occ.toolName)
	default:
		return "later_turn"
	}
}

func (t *proxyToolResultTracker) resolveDuplicates(blocks *[]proxyTextBlock, encoding string) {
	if t == nil || len(t.occurs) < 2 || blocks == nil || len(*blocks) == 0 {
		return
	}
	// Walk newest -> oldest so the newest identical copy is always kept intact,
	// and every older unprotected duplicate outside keep_recent points to it.
	newestByHash := make(map[[32]byte][]int, len(t.occurs))
	for k := len(t.occurs) - 1; k >= 0; k-- {
		occ := t.occurs[k]
		bucket := newestByHash[occ.hash]
		matchedNewest := -1
		for _, candIdx := range bucket {
			if t.occurs[candIdx].text == occ.text {
				matchedNewest = candIdx
				break
			}
		}
		if matchedNewest < 0 {
			newestByHash[occ.hash] = append(bucket, k)
			continue
		}
		if occ.blockIdx < 0 || occ.blockIdx >= len(*blocks) {
			continue
		}
		newest := t.occurs[matchedNewest]
		if newest.turnIndex == occ.turnIndex && newest.slotGroup == occ.slotGroup {
			continue
		}
		targetRef := formatDuplicateToolResultTarget(newest)
		sumHex := hex.EncodeToString(occ.hash[:4])
		lines := strings.Count(occ.text, "\n") + 1
		bytesLen := len(occ.text)
		distilled := occ.distillMode == "epoch" || occ.distillMode == "aggressive"
		var backRef string
		if distilled {
			backRef = fmt.Sprintf("[Babel 历史工具输出蒸馏：与较新 %s 完全重复，已折叠为引用（原 %d 字节 / %d 行，sha256:%s）]",
				targetRef, bytesLen, lines, sumHex)
		} else {
			backRef = fmt.Sprintf("[Babel duplicate tool_result omitted: identical to newer %s (%d bytes, %d lines, sha256:%s)]",
				targetRef, bytesLen, lines, sumHex)
		}
		if len(occ.text)-len(backRef) < minToolResultDuplicateSavingsBytes {
			continue
		}
		origTok := countProxyTokens(occ.text, encoding)
		compTok := countProxyTokens(backRef, encoding)
		if origTok <= 0 || compTok >= origTok {
			continue
		}
		b := &(*blocks)[occ.blockIdx]
		b.precompiled = backRef
		b.precompiledOrigTok = origTok
		b.precompiledCompTok = compTok
		b.precompiledDistilled = distilled
	}
}

func recordProtectedToolContentToTracker(tracker *proxyToolResultTracker, content any, turnIndex, slotGroup int, callID, toolName string) {
	if tracker == nil {
		return
	}
	switch c := content.(type) {
	case string:
		tracker.record(c, turnIndex, slotGroup, callID, toolName, "", -1)
	case []any:
		for _, part := range c {
			if partMap, ok := part.(map[string]any); ok {
				pt, _ := partMap["type"].(string)
				if pt == "text" || pt == "input_text" {
					if txt, ok := partMap["text"].(string); ok {
						tracker.record(txt, turnIndex, slotGroup, callID, toolName, "", -1)
					}
				}
			}
		}
	}
}

func appendProxyToolResultBlock(blocks *[]proxyTextBlock, text string, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithOptions(blocks, text, "", "", apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithEncoding(blocks *[]proxyTextBlock, text, encoding string, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithOptions(blocks, text, encoding, "", apply, estOrig, estComp)
}

func hasAtLeastRunes(s string, minRunes int) bool {
	if minRunes <= 0 {
		return true
	}
	if len(s) < minRunes {
		return false
	}
	if len(s) >= minRunes*utf8.UTFMax {
		return true
	}
	return utf8.RuneCountInString(s) >= minRunes
}

func appendProxyToolResultBlockWithOptions(blocks *[]proxyTextBlock, text, encoding, distillMode string, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithTracker(blocks, nil, text, encoding, distillMode, 0, 0, "", "", apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithTracker(blocks *[]proxyTextBlock, tracker *proxyToolResultTracker, text, encoding, distillMode string, turnIndex, slotGroup int, callID, toolName string, apply func(string), estOrig, estComp *int) {
	blockIdx := -1
	if len(*blocks) < maxProxyCollectedBlocks && hasAtLeastRunes(strings.TrimSpace(text), minToolResultCompressRunes) {
		blockIdx = len(*blocks)
		*blocks = append(*blocks, proxyTextBlock{
			role:        "tool_result",
			text:        text,
			apply:       apply,
			localOnly:   true,
			distillMode: distillMode,
		})
	} else {
		t := countProxyTokens(text, encoding)
		*estOrig += t
		*estComp += t
	}
	tracker.record(text, turnIndex, slotGroup, callID, toolName, distillMode, blockIdx)
}

// appendProxyTextBlock 只把够长的文本加入编译队列；短文本按原文计入统计。
func appendProxyTextBlock(blocks *[]proxyTextBlock, role, text string, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	appendProxyTextBlockWithEncoding(blocks, role, text, "", reqKeywords, apply, estOrig, estComp)
}

func appendProxyTextBlockWithEncoding(blocks *[]proxyTextBlock, role, text, encoding string, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	appendProxyTextBlockWithMinRunes(blocks, role, text, encoding, snapshotProxyPolicy().MinRunes, reqKeywords, apply, estOrig, estComp)
}

func appendProxyTextBlockWithMinRunes(blocks *[]proxyTextBlock, role, text, encoding string, minRunes int, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	if minRunes <= 0 {
		minRunes = snapshotProxyPolicy().MinRunes
	}
	if len(*blocks) >= maxProxyCollectedBlocks || !hasAtLeastRunes(strings.TrimSpace(text), minRunes) {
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
		minRunes:    minRunes,
	})
}

const maxSchemaTraversalDepth = 16

// Only description strings are eligible for compilation. Schema keywords,
// property names, enum values and all other protocol data keep their values.
func collectSchemaBlocks(toolLabel string, node map[string]any, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepthWithMinRunes(context.Background(), toolLabel, node, "", snapshotProxyPolicy().MinRunes, 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksWithEncoding(toolLabel string, node map[string]any, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepthWithMinRunes(context.Background(), toolLabel, node, encoding, snapshotProxyPolicy().MinRunes, 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksWithContext(ctx context.Context, toolLabel string, node map[string]any, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepthWithMinRunes(ctx, toolLabel, node, encoding, snapshotProxyPolicy().MinRunes, 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksWithMinRunes(ctx context.Context, toolLabel string, node map[string]any, encoding string, minRunes int, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepthWithMinRunes(ctx, toolLabel, node, encoding, minRunes, 0, blocks, estOrig, estComp)
}

func collectSchemaBlocksDepth(ctx context.Context, toolLabel string, node map[string]any, encoding string, depth int, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectSchemaBlocksDepthWithMinRunes(ctx, toolLabel, node, encoding, snapshotProxyPolicy().MinRunes, depth, blocks, estOrig, estComp)
}

func collectSchemaBlocksDepthWithMinRunes(ctx context.Context, toolLabel string, node map[string]any, encoding string, minRunes, depth int, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	if node == nil || depth > maxSchemaTraversalDepth || len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
		return
	}
	toolLabel = capToolLabel(toolLabel)
	if desc, ok := node["description"].(string); ok {
		target := node
		appendProxyTextBlockWithMinRunes(blocks, toolLabel, desc, encoding, minRunes, nil, func(v string) { target["description"] = v }, estOrig, estComp)
	}
	if props, ok := node["properties"].(map[string]any); ok {
		for propName, propVal := range props {
			if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
				return
			}
			if propMap, ok := propVal.(map[string]any); ok {
				collectSchemaBlocksDepthWithMinRunes(ctx, appendToolLabelSegment(toolLabel, "."+propName), propMap, encoding, minRunes, depth+1, blocks, estOrig, estComp)
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		collectSchemaBlocksDepthWithMinRunes(ctx, appendToolLabelSegment(toolLabel, "[]"), items, encoding, minRunes, depth+1, blocks, estOrig, estComp)
	}
	if prefixItems, ok := node["prefixItems"].([]any); ok {
		for i, item := range prefixItems {
			if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
				return
			}
			if itemMap, ok := item.(map[string]any); ok {
				collectSchemaBlocksDepthWithMinRunes(ctx, appendToolLabelSegment(toolLabel, fmt.Sprintf("[%d]", i)), itemMap, encoding, minRunes, depth+1, blocks, estOrig, estComp)
			}
		}
	}
	if addProps, ok := node["additionalProperties"].(map[string]any); ok {
		collectSchemaBlocksDepthWithMinRunes(ctx, appendToolLabelSegment(toolLabel, ".*"), addProps, encoding, minRunes, depth+1, blocks, estOrig, estComp)
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := node[keyword].([]any); ok {
			for i, v := range variants {
				if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
					return
				}
				if vMap, ok := v.(map[string]any); ok {
					collectSchemaBlocksDepthWithMinRunes(ctx, appendToolLabelSegment(toolLabel, fmt.Sprintf(".%s[%d]", keyword, i)), vMap, encoding, minRunes, depth+1, blocks, estOrig, estComp)
				}
			}
		}
	}
	for _, defsKey := range []string{"patternProperties", "dependentSchemas", "$defs", "definitions"} {
		if defs, ok := node[defsKey].(map[string]any); ok {
			for defName, defVal := range defs {
				if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
					return
				}
				if defMap, ok := defVal.(map[string]any); ok {
					collectSchemaBlocksDepthWithMinRunes(ctx, appendToolLabelSegment(toolLabel, "."+defsKey+"."+defName), defMap, encoding, minRunes, depth+1, blocks, estOrig, estComp)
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
				partMap, ok := part.(map[string]any)
				if !ok {
					continue
				}
				if hasCacheControl(partMap) {
					return true
				}
				if subParts, ok := partMap["content"].([]any); ok {
					for _, sub := range subParts {
						if subMap, ok := sub.(map[string]any); ok && hasCacheControl(subMap) {
							return true
						}
					}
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
	for _, defsKey := range []string{"patternProperties", "dependentSchemas", "$defs", "definitions"} {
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
		for _, schemaKey := range []string{"input_schema", "parameters", "parametersJsonSchema", "parameters_json_schema"} {
			if schema, ok := toolMap[schemaKey].(map[string]any); ok {
				estimateSchemaDescriptionTokensWithContext(ctx, schema, encoding, 0, estOrig, estComp)
			}
		}
		for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
			if decls, ok := toolMap[declKey].([]any); ok {
				for _, rawDecl := range decls {
					if ctx != nil && ctx.Err() != nil {
						return
					}
					if declMap, ok := rawDecl.(map[string]any); ok {
						if desc, ok := declMap["description"].(string); ok {
							t := countProxyTokens(desc, encoding)
							*estOrig += t
							*estComp += t
						}
						for _, schemaKey := range []string{"parameters", "parametersJsonSchema", "parameters_json_schema"} {
							if params, ok := declMap[schemaKey].(map[string]any); ok {
								estimateSchemaDescriptionTokensWithContext(ctx, params, encoding, 0, estOrig, estComp)
							}
						}
					}
				}
			}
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
	return collectToolsBlocksWithPolicy(ctx, tools, skipCacheControl, false, encoding, blocks, estOrig, estComp)
}

func collectToolsBlocksWithPolicy(ctx context.Context, tools []any, skipCacheControl, compressToolDescs bool, encoding string, blocks *[]proxyTextBlock, estOrig, estComp *int) bool {
	minRunes := snapshotProxyPolicy().MinRunes
	if compressToolDescs && minToolDescriptionRunes < minRunes {
		minRunes = minToolDescriptionRunes
	}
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
				appendProxyTextBlockWithMinRunes(blocks, label, desc, encoding, minRunes, nil, func(v string) { target["description"] = v }, estOrig, estComp)
			}
			if params, ok := fnMap["parameters"].(map[string]any); ok {
				collectSchemaBlocksDepthWithMinRunes(ctx, label, params, encoding, minRunes, 0, blocks, estOrig, estComp)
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
			appendProxyTextBlockWithMinRunes(blocks, label, desc, encoding, minRunes, nil, func(v string) { target["description"] = v }, estOrig, estComp)
		}
		if schema, ok := toolMap["input_schema"].(map[string]any); ok {
			collectSchemaBlocksDepthWithMinRunes(ctx, label, schema, encoding, minRunes, 0, blocks, estOrig, estComp)
		}
		// OpenAI Responses API uses flat function tools with top-level "parameters".
		if params, ok := toolMap["parameters"].(map[string]any); ok {
			collectSchemaBlocksDepthWithMinRunes(ctx, label, params, encoding, minRunes, 0, blocks, estOrig, estComp)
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

func lastCachedToolIndex(tools []any) int {
	lastCachedIdx := -1
	for i, item := range tools {
		if toolMap, ok := item.(map[string]any); ok && hasCacheControl(toolMap) {
			lastCachedIdx = i
		}
	}
	return lastCachedIdx
}

func visitSingleToolSchemas(rawTool any, stopOnFirst bool, fn func(map[string]any) bool) bool {
	toolMap, ok := rawTool.(map[string]any)
	if !ok {
		return false
	}
	matched := false
	check := func(schema map[string]any) bool {
		if schema != nil && fn(schema) {
			matched = true
			return stopOnFirst
		}
		return false
	}
	if fnMap, ok := toolMap["function"].(map[string]any); ok {
		if params, ok := fnMap["parameters"].(map[string]any); ok && check(params) {
			return true
		}
	}
	for _, schemaKey := range []string{"input_schema", "parameters", "parametersJsonSchema", "parameters_json_schema"} {
		if schema, ok := toolMap[schemaKey].(map[string]any); ok && check(schema) {
			return true
		}
	}
	for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
		if decls, ok := toolMap[declKey].([]any); ok {
			for _, rawDecl := range decls {
				if declMap, ok := rawDecl.(map[string]any); ok {
					for _, schemaKey := range []string{"parameters", "parametersJsonSchema", "parameters_json_schema"} {
						if params, ok := declMap[schemaKey].(map[string]any); ok && check(params) {
							return true
						}
					}
				}
			}
		}
	}
	return matched
}

func visitToolsListSchemas(tools []any, skipCacheControl, stopOnFirst bool, fn func(map[string]any) bool) bool {
	startIdx := 0
	if skipCacheControl {
		startIdx = lastCachedToolIndex(tools) + 1
	}
	matched := false
	for i := startIdx; i < len(tools); i++ {
		if visitSingleToolSchemas(tools[i], stopOnFirst, fn) {
			if stopOnFirst {
				return true
			}
			matched = true
		}
	}
	return matched
}

func visitSingleToolTopLevelDescriptions(rawTool any, stopOnFirst, mutate bool) bool {
	toolMap, ok := rawTool.(map[string]any)
	if !ok {
		return false
	}
	matched := false
	handleDesc := func(holder map[string]any) bool {
		if desc, ok := holder["description"].(string); ok {
			if trimmed, changed := localCompactToolDescription(desc); changed {
				if mutate {
					holder["description"] = trimmed
				}
				matched = true
				return stopOnFirst
			}
		}
		return false
	}
	if fnMap, ok := toolMap["function"].(map[string]any); ok {
		if handleDesc(fnMap) {
			return true
		}
	} else if handleDesc(toolMap) {
		return true
	}
	for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
		if decls, ok := toolMap[declKey].([]any); ok {
			for _, rawDecl := range decls {
				if declMap, ok := rawDecl.(map[string]any); ok {
					if handleDesc(declMap) {
						return true
					}
				}
			}
		}
	}
	return matched
}

func visitToolTopLevelDescriptions(tools []any, skipCacheControl, stopOnFirst, mutate bool) bool {
	startIdx := 0
	if skipCacheControl {
		startIdx = lastCachedToolIndex(tools) + 1
	}
	matched := false
	for i := startIdx; i < len(tools); i++ {
		if visitSingleToolTopLevelDescriptions(tools[i], stopOnFirst, mutate) {
			if stopOnFirst {
				return true
			}
			matched = true
		}
	}
	return matched
}

func hasPrunableSingleToolWithOptions(rawTool any, compactDescs bool) bool {
	if compactDescs && visitSingleToolTopLevelDescriptions(rawTool, true, false) {
		return true
	}
	return visitSingleToolSchemas(rawTool, true, func(schema map[string]any) bool {
		return hasPrunableJSONSchemaWithOptions(schema, compactDescs)
	})
}

func pruneSingleToolWithOptions(rawTool any, compactDescs bool) bool {
	mutated := false
	if compactDescs && visitSingleToolTopLevelDescriptions(rawTool, false, true) {
		mutated = true
	}
	if visitSingleToolSchemas(rawTool, false, func(schema map[string]any) bool {
		return compactJSONSchemaLosslessWithOptions(schema, compactDescs)
	}) {
		mutated = true
	}
	return mutated
}

func cloneProxyJSONValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			out[k] = cloneProxyJSONValue(elem)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = cloneProxyJSONValue(elem)
		}
		return out
	default:
		return v
	}
}

func hasPrunableToolsListSchemas(tools []any, skipCacheControl bool) bool {
	return hasPrunableToolsListSchemasWithOptions(tools, skipCacheControl, false)
}

func hasPrunableToolsListSchemasWithOptions(tools []any, skipCacheControl, compactDescs bool) bool {
	if compactDescs && visitToolTopLevelDescriptions(tools, skipCacheControl, true, false) {
		return true
	}
	return visitToolsListSchemas(tools, skipCacheControl, true, func(schema map[string]any) bool {
		return hasPrunableJSONSchemaWithOptions(schema, compactDescs)
	})
}

func pruneToolsListSchemas(tools []any, skipCacheControl bool) bool {
	return pruneToolsListSchemasWithOptions(tools, skipCacheControl, false)
}

func pruneToolsListSchemasWithOptions(tools []any, skipCacheControl, compactDescs bool) bool {
	mutated := false
	if compactDescs && visitToolTopLevelDescriptions(tools, skipCacheControl, false, true) {
		mutated = true
	}
	if visitToolsListSchemas(tools, skipCacheControl, false, func(schema map[string]any) bool {
		return compactJSONSchemaLosslessWithOptions(schema, compactDescs)
	}) {
		mutated = true
	}
	return mutated
}

func measurePrunedToolsSavings(tools []any, cloneFirst, skipCacheControl bool) (int, bool) {
	_, saved, ok := measurePrunedToolsTotalsWithOptions(tools, cloneFirst, skipCacheControl, false, "")
	return saved, ok
}

func measurePrunedToolsSavingsWithEncoding(tools []any, cloneFirst, skipCacheControl bool, encoding string) (int, bool) {
	_, saved, ok := measurePrunedToolsTotalsWithOptions(tools, cloneFirst, skipCacheControl, false, encoding)
	return saved, ok
}

func measurePrunedToolsTotalsWithEncoding(tools []any, cloneFirst, skipCacheControl bool, encoding string) (origTokens int, savedTokens int, ok bool) {
	return measurePrunedToolsTotalsWithOptions(tools, cloneFirst, skipCacheControl, false, encoding)
}

func measurePrunedToolsTotalsWithOptions(tools []any, cloneFirst, skipCacheControl, compactDescs bool, encoding string) (origTokens int, savedTokens int, ok bool) {
	origTokens, savedTokens, _, _, ok = measurePrunedToolsDetailsWithOptions(tools, cloneFirst, skipCacheControl, compactDescs, encoding, false)
	return origTokens, savedTokens, ok
}

func measurePrunedToolsDetailsWithOptions(tools []any, cloneFirst, skipCacheControl, compactDescs bool, encoding string, wantJSON bool) (origTokens int, savedTokens int, beforeJSON string, afterJSON string, ok bool) {
	if len(tools) == 0 {
		return 0, 0, "", "", false
	}
	startIdx := 0
	if skipCacheControl {
		startIdx = lastCachedToolIndex(tools) + 1
	}
	var modifiedIndices []int
	for i := startIdx; i < len(tools); i++ {
		if hasPrunableSingleToolWithOptions(tools[i], compactDescs) {
			modifiedIndices = append(modifiedIndices, i)
		}
	}
	if len(modifiedIndices) == 0 {
		return 0, 0, "", "", false
	}
	// Always prune on cloned tool entries first and commit back to caller's slice only
	// after verifying positive token savings, so zero-gain or errored measurements
	// never mutate the outbound request or falsely mark it adopted.
	if !wantJSON {
		beforeSubset := make([]any, len(modifiedIndices))
		afterSubset := make([]any, len(modifiedIndices))
		for k, idx := range modifiedIndices {
			beforeSubset[k] = tools[idx]
			clonedTool := cloneProxyJSONValue(tools[idx])
			if !pruneSingleToolWithOptions(clonedTool, compactDescs) {
				return 0, 0, "", "", false
			}
			afterSubset[k] = clonedTool
		}
		beforeRaw, beforeErr := marshalProxyValue(beforeSubset)
		if beforeErr != nil {
			return 0, 0, "", "", false
		}
		afterRaw, afterErr := marshalProxyValue(afterSubset)
		if afterErr != nil {
			return 0, 0, "", "", false
		}
		beforeTok := countProxyTokens(string(beforeRaw), encoding)
		afterTok := countProxyTokens(string(afterRaw), encoding)
		savedTok := beforeTok - afterTok
		if savedTok <= 0 {
			return 0, 0, "", "", false
		}
		if !cloneFirst {
			for k, idx := range modifiedIndices {
				tools[idx] = afterSubset[k]
			}
		}
		return beforeTok, savedTok, "", "", true
	}

	beforeRaw, beforeErr := marshalProxyValue(tools)
	if beforeErr != nil {
		return 0, 0, "", "", false
	}
	cloned := make([]any, len(tools))
	copy(cloned, tools)
	for _, idx := range modifiedIndices {
		clonedTool := cloneProxyJSONValue(tools[idx])
		if !pruneSingleToolWithOptions(clonedTool, compactDescs) {
			return 0, 0, "", "", false
		}
		cloned[idx] = clonedTool
	}
	afterRaw, afterErr := marshalProxyValue(cloned)
	if afterErr != nil {
		return 0, 0, "", "", false
	}
	beforeStr := string(beforeRaw)
	afterStr := string(afterRaw)
	beforeTok := countProxyTokens(beforeStr, encoding)
	afterTok := countProxyTokens(afterStr, encoding)
	savedTok := beforeTok - afterTok
	if savedTok <= 0 {
		return 0, 0, "", "", false
	}
	if !cloneFirst {
		copy(tools, cloned)
	}
	return beforeTok, savedTok, beforeStr, afterStr, true
}

func compactUnprotectedToolSchemas(protocol string, payload map[string]any, skipCacheControl bool) (int, bool) {
	_, saved, ok := compactUnprotectedToolSchemasWithOptions(protocol, payload, skipCacheControl, false, "")
	return saved, ok
}

func compactUnprotectedToolSchemasWithEncoding(protocol string, payload map[string]any, skipCacheControl bool, encoding string) (int, bool) {
	_, saved, ok := compactUnprotectedToolSchemasWithOptions(protocol, payload, skipCacheControl, false, encoding)
	return saved, ok
}

func compactUnprotectedToolSchemasWithTotals(protocol string, payload map[string]any, skipCacheControl bool, encoding string) (int, int, bool) {
	return compactUnprotectedToolSchemasWithOptions(protocol, payload, skipCacheControl, false, encoding)
}

func compactUnprotectedToolSchemasWithOptions(protocol string, payload map[string]any, skipCacheControl, compactDescs bool, encoding string) (int, int, bool) {
	origTok, savedTok, _, _, ok := compactUnprotectedToolSchemasDetailsWithOptions(protocol, payload, skipCacheControl, compactDescs, encoding, false)
	return origTok, savedTok, ok
}

func compactUnprotectedToolSchemasDetailsWithOptions(protocol string, payload map[string]any, skipCacheControl, compactDescs bool, encoding string, wantJSON bool) (int, int, string, string, bool) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, 0, "", "", false
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0, 0, "", "", false
	}
	return measurePrunedToolsDetailsWithOptions(tools, false, skipCacheControl, compactDescs, encoding, wantJSON)
}

func estimateUnprotectedToolSchemasSavings(protocol string, payload map[string]any, skipCacheControl bool) int {
	_, saved := estimateUnprotectedToolSchemasTotalsWithOptions(protocol, payload, skipCacheControl, false, "")
	return saved
}

func estimateUnprotectedToolSchemasSavingsWithEncoding(protocol string, payload map[string]any, skipCacheControl bool, encoding string) int {
	_, saved := estimateUnprotectedToolSchemasTotalsWithOptions(protocol, payload, skipCacheControl, false, encoding)
	return saved
}

func estimateUnprotectedToolSchemasTotals(protocol string, payload map[string]any, skipCacheControl bool, encoding string) (int, int) {
	return estimateUnprotectedToolSchemasTotalsWithOptions(protocol, payload, skipCacheControl, false, encoding)
}

func estimateUnprotectedToolSchemasTotalsWithOptions(protocol string, payload map[string]any, skipCacheControl, compactDescs bool, encoding string) (int, int) {
	origTok, savedTok, _ := estimateUnprotectedToolSchemasDetailsWithOptions(protocol, payload, skipCacheControl, compactDescs, encoding, false)
	return origTok, savedTok
}

func estimateUnprotectedToolSchemasDetailsWithOptions(protocol string, payload map[string]any, skipCacheControl, compactDescs bool, encoding string, wantJSON bool) (int, int, string) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, 0, ""
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0, 0, ""
	}
	orig, saved, beforeJSON, _, ok := measurePrunedToolsDetailsWithOptions(tools, true, skipCacheControl, compactDescs, encoding, wantJSON)
	if !ok {
		return 0, 0, ""
	}
	return orig, saved, beforeJSON
}
