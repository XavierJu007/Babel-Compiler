package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/maphash"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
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
		return label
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
	if len(seg) == 0 {
		return parent
	}
	rem := maxToolLabelBytes - len(parent)
	if len(seg) > rem {
		cut := rem
		for cut > 0 && !utf8.RuneStart(seg[cut]) {
			cut--
		}
		seg = seg[:cut]
	}
	if len(parent) == 0 {
		return capToolLabel(seg)
	}
	return parent + seg
}

func appendCappedUTF8Bytes(dst []byte, s string) []byte {
	if len(dst) >= maxToolLabelBytes || len(s) == 0 {
		return dst
	}
	rem := maxToolLabelBytes - len(dst)
	if len(s) > rem {
		cut := rem
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return append(dst, s...)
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

func isResponsesToolCallType(itemType string) bool {
	switch itemType {
	case "function_call", "local_shell_call", "shell_call", "custom_tool_call", "apply_patch_call":
		return true
	default:
		return false
	}
}

func isResponsesToolOutputType(itemType string) bool {
	switch itemType {
	case "function_call_output", "local_shell_call_output", "shell_call_output", "custom_tool_call_output", "apply_patch_call_output":
		return true
	default:
		return false
	}
}

func responsesToolCallID(itemMap map[string]any) string {
	if cid, ok := itemMap["call_id"].(string); ok && cid != "" {
		return cid
	}
	if id, ok := itemMap["id"].(string); ok && id != "" {
		return id
	}
	return ""
}

func responsesLogicalTurns(items []any) []logicalToolTurn {
	turns := make([]logicalToolTurn, 0, len(items))
	pendingBatchByID := make(map[string]int)
	batchTurnIdx := make(map[int]int)
	nextBatchID := 0
	inCallRun := false
	inMCPBatch := false
	for i, raw := range items {
		itemMap, ok := raw.(map[string]any)
		if !ok {
			inCallRun = false
			inMCPBatch = false
			turns = append(turns, logicalToolTurn{indices: []int{i}})
			continue
		}
		itemType, _ := itemMap["type"].(string)
		switch {
		case itemType == "reasoning":
			// Reasoning items accompany model turns and must neither fragment
			// parallel client tool call/output batches nor erode keep_recent_turns,
			// while closing any prior server-executed mcp_call turn so multi-step
			// remote MCP loops stay separate logical turns.
			inMCPBatch = false
			continue
		case isResponsesToolCallType(itemType):
			inMCPBatch = false
			if !inCallRun {
				nextBatchID++
				inCallRun = true
				turns = append(turns, logicalToolTurn{indices: []int{i}})
			} else {
				turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
			}
			if cid := responsesToolCallID(itemMap); cid != "" {
				pendingBatchByID[cid] = nextBatchID
			}
		case isResponsesToolOutputType(itemType):
			inCallRun = false
			prevWasMCPBatch := inMCPBatch
			inMCPBatch = false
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
			if !prevWasMCPBatch && len(turns) > 0 && turns[len(turns)-1].isToolBatch {
				turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
			} else {
				turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
			}
		case itemType == "mcp_call":
			inCallRun = false
			if inMCPBatch && len(turns) > 0 && turns[len(turns)-1].isToolBatch {
				turns[len(turns)-1].indices = append(turns[len(turns)-1].indices, i)
			} else {
				turns = append(turns, logicalToolTurn{indices: []int{i}, isToolBatch: true})
				inMCPBatch = true
			}
		default:
			inCallRun = false
			inMCPBatch = false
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

// distillableEpochsFromLogicalTurns selects historical tool batches eligible for
// structural distillation and maps each eligible message/input index to its 1-based
// epoch number. In "epoch" mode it only freezes batches in completed multiples of
// toolResultDistillEpoch (4 batches) so the upstream prompt-cache prefix stays
// byte-stable across turns between epoch commits.
func distillableEpochsFromLogicalTurns(turns []logicalToolTurn, protected map[int]bool, lastCachedIdx int, mode string) map[int]int {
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
	distillable := make(map[int]int, cutoff*2)
	for batchIdx, batch := range oldBatches[:cutoff] {
		epochNum := 1
		if mode == "epoch" {
			epochNum = (batchIdx / toolResultDistillEpoch) + 1
		}
		for _, idx := range batch.indices {
			distillable[idx] = epochNum
		}
	}
	return distillable
}

func distillableIndicesFromLogicalTurns(turns []logicalToolTurn, protected map[int]bool, lastCachedIdx int, mode string) map[int]bool {
	epochs := distillableEpochsFromLogicalTurns(turns, protected, lastCachedIdx, mode)
	if len(epochs) == 0 {
		return nil
	}
	distillable := make(map[int]bool, len(epochs))
	for idx := range epochs {
		distillable[idx] = true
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

func isFileReadToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	switch lower {
	case "read_file", "read", "view_file", "get_file_contents", "open_file", "read_file_lines", "read_text_file", "fs_read":
		return true
	}
	return strings.HasSuffix(lower, ".read_file") ||
		strings.HasSuffix(lower, "__read_file") ||
		strings.HasSuffix(lower, "__read_text_file") ||
		strings.HasSuffix(lower, ".read_text_file")
}

const (
	maxFileReadLineArg                  = 1_000_000_000
	fileReadTargetRulePathOnlyStartLine = -1
)

func isFileReadDeltaTarget(t compression.FileReadTarget) bool {
	return t.Path != "" && t.StartLine != fileReadTargetRulePathOnlyStartLine
}

func extractToolRuleFilePathFromArgsMap(argsMap map[string]any) string {
	if len(argsMap) == 0 {
		return ""
	}
	var rawPath string
	for _, key := range []string{"path", "file_path", "filePath", "target_file", "AbsolutePath", "filepath", "filename", "file"} {
		if s, ok := argsMap[key].(string); ok && strings.TrimSpace(s) != "" {
			rawPath = s
			break
		}
	}
	if rawPath == "" {
		return ""
	}
	if norm := compression.NormalizeFileReadPath(rawPath); norm != "" {
		return norm
	}
	trimmed := strings.TrimRight(strings.TrimSpace(rawPath), `/\`)
	if trimmed == "" {
		return ""
	}
	return compression.NormalizeFileReadPath(trimmed)
}

func parseFileReadIntValue(raw any) (int, bool) {
	if raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		if v >= 0 && v <= maxFileReadLineArg && float64(int(v)) == v {
			return int(v), true
		}
	case int:
		if v >= 0 && v <= maxFileReadLineArg {
			return v, true
		}
	case int64:
		if v >= 0 && v <= maxFileReadLineArg {
			return int(v), true
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n >= 0 && n <= maxFileReadLineArg {
			return int(n), true
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 && n <= maxFileReadLineArg {
			return n, true
		}
	}
	return 0, false
}

func isNegOneIntValue(raw any) bool {
	switch v := raw.(type) {
	case float64:
		return v == -1
	case int:
		return v == -1
	case int64:
		return v == -1
	case json.Number:
		n, err := v.Int64()
		return err == nil && n == -1
	case string:
		return strings.TrimSpace(v) == "-1"
	default:
		return false
	}
}

func parseFileReadViewRange(raw any) (startLine, endLine int, ok bool) {
	var elem0, elem1 any
	switch arr := raw.(type) {
	case []any:
		if len(arr) != 2 {
			return 0, 0, false
		}
		elem0, elem1 = arr[0], arr[1]
	case []int:
		if len(arr) != 2 {
			return 0, 0, false
		}
		elem0, elem1 = arr[0], arr[1]
	default:
		return 0, 0, false
	}
	s, sOK := parseFileReadIntValue(elem0)
	if !sOK || s <= 0 {
		return 0, 0, false
	}
	if isNegOneIntValue(elem1) {
		return s, 0, true
	}
	e, eOK := parseFileReadIntValue(elem1)
	if !eOK || e < s {
		return 0, 0, false
	}
	return s, e, true
}

func parseFileReadIntArg(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		raw, exists := m[k]
		if !exists || raw == nil {
			continue
		}
		if v, ok := parseFileReadIntValue(raw); ok {
			return v, true
		}
	}
	return 0, false
}

func parseFileReadTargetFromArgs(toolName string, rawArgs any) (compression.FileReadTarget, bool) {
	if rawArgs == nil {
		return compression.FileReadTarget{}, false
	}
	argsMap, okMap := decodeToolArgsMap(rawArgs)
	if !okMap {
		return compression.FileReadTarget{}, false
	}
	rulePath := extractToolRuleFilePathFromArgsMap(argsMap)
	ruleOnlyTarget := func() compression.FileReadTarget {
		if rulePath == "" {
			return compression.FileReadTarget{}
		}
		return compression.FileReadTarget{
			Path:      rulePath,
			StartLine: fileReadTargetRulePathOnlyStartLine,
		}
	}
	if !isFileReadToolName(toolName) {
		return ruleOnlyTarget(), false
	}

	var rawPath string
	for _, key := range []string{"path", "file_path", "filePath", "target_file", "AbsolutePath", "filepath", "filename", "file"} {
		if s, ok := argsMap[key].(string); ok && strings.TrimSpace(s) != "" {
			rawPath = s
			break
		}
	}
	normPath := compression.NormalizeFileReadPath(rawPath)
	if normPath == "" {
		return ruleOnlyTarget(), false
	}

	// Fail closed whenever a non-offset / tail / filter range key is present so partial or
	// filtered views (e.g. MCP read_text_file {"path": "...", "tail": 40}) are never
	// misclassified as full-file reads starting at line 1, while still preserving the path
	// with fileReadTargetRulePathOnlyStartLine for project-rule matching (.babelignore / preserve_paths).
	for k, raw := range argsMap {
		if raw == nil {
			continue
		}
		if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "tail", "max_lines", "maxlines", "pattern", "symbol", "grep", "query", "regex":
			return ruleOnlyTarget(), false
		}
	}

	// Reject malformed or out-of-range numeric slice parameters instead of silently
	// downgrading to StartLine=0, EndLine=0 (full-file read).
	for _, key := range []string{
		"start_line", "StartLine", "line_start", "from_line", "start", "offset",
		"end_line", "EndLine", "line_end", "to_line", "end",
		"limit", "head",
	} {
		if raw, exists := argsMap[key]; exists && raw != nil {
			if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
				continue
			}
			if _, ok := parseFileReadIntValue(raw); !ok {
				return ruleOnlyTarget(), false
			}
		}
	}

	startLine := 0
	endLine := 0
	if vrRaw, exists := argsMap["view_range"]; exists && vrRaw != nil {
		s, e, ok := parseFileReadViewRange(vrRaw)
		if !ok {
			return ruleOnlyTarget(), false
		}
		startLine, endLine = s, e
	}
	if startLine == 0 {
		if v, ok := parseFileReadIntArg(argsMap, "start_line", "StartLine", "line_start", "from_line", "start", "offset"); ok && v > 0 {
			startLine = v
		}
	}
	if endLine == 0 {
		if v, ok := parseFileReadIntArg(argsMap, "end_line", "EndLine", "line_end", "to_line", "end"); ok && v > 0 {
			endLine = v
		}
	}
	if headVal, ok := parseFileReadIntArg(argsMap, "head"); ok && headVal > 0 {
		if startLine > 1 {
			return ruleOnlyTarget(), false
		}
		startLine = 1
		if endLine == 0 || headVal < endLine {
			endLine = headVal
		}
	}
	if endLine == 0 {
		if lim, ok := parseFileReadIntArg(argsMap, "limit"); ok && lim > 0 {
			if startLine <= 0 {
				startLine = 1
			}
			endLine = startLine + lim - 1
		}
	}
	if startLine > 0 && endLine > 0 && endLine < startLine {
		return ruleOnlyTarget(), false
	}

	return compression.FileReadTarget{
		Path:      normPath,
		StartLine: startLine,
		EndLine:   endLine,
	}, true
}

// toolCallFileTargetIndex maps tool call IDs (and legacy tool-name FIFO queues when
// a protocol call lacks an ID, such as legacy Gemini functionCall) to parsed file-read targets
// (and path-only targets for project-rule matching on filtered or non-read tools).
type toolCallFileTargetIndex struct {
	byCallID   map[string]compression.FileReadTarget
	byToolFIFO map[string][]compression.FileReadTarget
}

func newToolCallFileTargetIndex() *toolCallFileTargetIndex {
	return &toolCallFileTargetIndex{}
}

func (idx *toolCallFileTargetIndex) recordCall(callID, toolName string, rawArgs any) {
	if idx == nil {
		return
	}
	target, ok := parseFileReadTargetFromArgs(toolName, rawArgs)
	if callID != "" {
		if !ok && target.Path == "" {
			return
		}
		if idx.byCallID == nil {
			idx.byCallID = make(map[string]compression.FileReadTarget, 8)
		}
		idx.byCallID[callID] = target
		return
	}
	// Preserve 1-to-1 FIFO order for ID-less calls across all tools (even if a call has no valid path).
	key := strings.ToLower(strings.TrimSpace(toolName))
	if key == "" {
		return
	}
	if idx.byToolFIFO == nil {
		idx.byToolFIFO = make(map[string][]compression.FileReadTarget, 4)
	}
	idx.byToolFIFO[key] = append(idx.byToolFIFO[key], target)
}

func (idx *toolCallFileTargetIndex) lookup(callID, toolName string) compression.FileReadTarget {
	if idx == nil {
		return compression.FileReadTarget{}
	}
	if callID != "" {
		return idx.byCallID[callID]
	}
	if toolName != "" && len(idx.byToolFIFO) > 0 {
		key := strings.ToLower(strings.TrimSpace(toolName))
		if q := idx.byToolFIFO[key]; len(q) > 0 {
			target := q[0]
			idx.byToolFIFO[key] = q[1:]
			return target
		}
	}
	return compression.FileReadTarget{}
}

func normalizeToolShortName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return ""
	}
	if idx := strings.LastIndex(lower, "__"); idx >= 0 {
		lower = lower[idx+2:]
	} else if idx := strings.LastIndexByte(lower, '.'); idx >= 0 {
		lower = lower[idx+1:]
	}
	return lower
}

func isShellCommandToolName(name string) bool {
	switch normalizeToolShortName(name) {
	case "bash", "shell", "local_shell", "run_command", "run_shell_command",
		"execute_command", "exec_command", "terminal", "cmd", "shell_command",
		"run_terminal_cmd", "execute_bash", "run_bash", "sh", "zsh":
		return true
	default:
		return false
	}
}

func isDedicatedSearchToolName(name string) bool {
	switch normalizeToolShortName(name) {
	case "grep", "grep_search", "rg", "glob", "find_by_name":
		return true
	default:
		return false
	}
}

func isDedicatedDirListToolName(name string) bool {
	switch normalizeToolShortName(name) {
	case "list_dir", "list_directory", "directory_tree", "list_files", "ls":
		return true
	default:
		return false
	}
}

func isDedicatedGitDiffToolName(name string) bool {
	return normalizeToolShortName(name) == "git_diff"
}

func isCommandOrSearchToolName(name string) bool {
	return isShellCommandToolName(name) || isDedicatedSearchToolName(name) ||
		isDedicatedDirListToolName(name) || isDedicatedGitDiffToolName(name)
}

func decodeToolArgsMap(rawArgs any) (map[string]any, bool) {
	m, ok := decodeToolArgsMapAllowEmpty(rawArgs)
	return m, ok && len(m) > 0
}

func decodeToolArgsMapAllowEmpty(rawArgs any) (map[string]any, bool) {
	if rawArgs == nil {
		return nil, false
	}
	switch a := rawArgs.(type) {
	case map[string]any:
		return a, true
	case string:
		trimmed := strings.TrimSpace(a)
		if len(trimmed) < 2 || trimmed[0] != '{' {
			return nil, false
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			return nil, false
		}
		return m, true
	case json.RawMessage:
		trimmed := bytes.TrimSpace(a)
		if len(trimmed) < 2 || trimmed[0] != '{' {
			return nil, false
		}
		var m map[string]any
		if err := json.Unmarshal(trimmed, &m); err != nil {
			return nil, false
		}
		return m, true
	default:
		return nil, false
	}
}

func extractCommandArgSlice(raw any) ([]string, bool) {
	switch v := raw.(type) {
	case []string:
		return v, len(v) > 0
	case []any:
		if len(v) == 0 {
			return nil, false
		}
		out := make([]string, 0, len(v))
		for _, elem := range v {
			s, ok := elem.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, len(out) > 0
	default:
		return nil, false
	}
}

func extractToolCwd(argsMap map[string]any) string {
	for _, k := range []string{"cwd", "workdir", "working_directory", "Cwd", "WorkingDirectory", "dir"} {
		if s, ok := argsMap[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func parseCommandTargetFromArgs(toolName string, rawArgs any) (compression.CommandTarget, bool) {
	if !isCommandOrSearchToolName(toolName) {
		return compression.CommandTarget{}, false
	}
	if isDedicatedDirListToolName(toolName) {
		var argsMap map[string]any
		if rawArgs != nil {
			var ok bool
			argsMap, ok = decodeToolArgsMapAllowEmpty(rawArgs)
			if !ok {
				return compression.CommandTarget{}, false
			}
		}
		return compression.ParseDedicatedDirListTarget(toolName, argsMap)
	}
	if isDedicatedGitDiffToolName(toolName) {
		var argsMap map[string]any
		if rawArgs != nil {
			var ok bool
			argsMap, ok = decodeToolArgsMapAllowEmpty(rawArgs)
			if !ok {
				return compression.CommandTarget{}, false
			}
		}
		return compression.ParseDedicatedGitDiffTarget(toolName, argsMap)
	}
	if rawArgs == nil {
		return compression.CommandTarget{}, false
	}
	argsMap, ok := decodeToolArgsMap(rawArgs)
	if !ok {
		return compression.CommandTarget{}, false
	}
	if isDedicatedSearchToolName(toolName) {
		return compression.ParseDedicatedSearchTarget(toolName, argsMap)
	}
	cwd := extractToolCwd(argsMap)
	for _, key := range []string{"command", "cmd", "CommandLine", "command_line", "script"} {
		raw, exists := argsMap[key]
		if !exists || raw == nil {
			continue
		}
		if s, isStr := raw.(string); isStr {
			return compression.ParseShellCommandTarget(s, cwd)
		}
		if arr, isArr := extractCommandArgSlice(raw); isArr {
			return compression.ParseShellCommandArgs(arr, cwd)
		}
		return compression.CommandTarget{}, false
	}
	if rawCmds, exists := argsMap["commands"]; exists && rawCmds != nil {
		// OpenAI Responses `shell_call.action.commands`: only allow single-command batch.
		if arr, isArr := extractCommandArgSlice(rawCmds); isArr && len(arr) == 1 {
			return compression.ParseShellCommandTarget(arr[0], cwd)
		}
	}
	return compression.CommandTarget{}, false
}

func parseResponsesCommandTarget(itemType, toolName string, itemMap map[string]any) (compression.CommandTarget, bool) {
	if itemMap == nil {
		return compression.CommandTarget{}, false
	}
	if itemType == "local_shell_call" || itemType == "shell_call" {
		if action, ok := itemMap["action"].(map[string]any); ok {
			if tgt, okAct := parseCommandTargetFromArgs("local_shell", action); okAct {
				return tgt, true
			}
		}
	}
	rawArgs := itemMap["arguments"]
	if rawArgs == nil {
		rawArgs = itemMap["input"]
	}
	if rawArgs != nil || isDedicatedDirListToolName(toolName) || isDedicatedGitDiffToolName(toolName) {
		return parseCommandTargetFromArgs(toolName, rawArgs)
	}
	return compression.CommandTarget{}, false
}

// toolCallCommandTargetIndex maps tool call IDs (and ID-less FIFO queues for
// legacy Gemini functionCall) to parsed read-only diagnostic CommandTargets.
type toolCallCommandTargetIndex struct {
	byCallID   map[string]compression.CommandTarget
	byToolFIFO map[string][]compression.CommandTarget
}

func newToolCallCommandTargetIndex() *toolCallCommandTargetIndex {
	return &toolCallCommandTargetIndex{}
}

func (idx *toolCallCommandTargetIndex) recordParsed(callID, toolName string, target compression.CommandTarget, ok bool) {
	if idx == nil {
		return
	}
	if callID != "" {
		if !ok {
			return
		}
		if idx.byCallID == nil {
			idx.byCallID = make(map[string]compression.CommandTarget, 8)
		}
		idx.byCallID[callID] = target
		return
	}
	// Preserve 1-to-1 FIFO order for ID-less calls even when a middle call is non-whitelisted.
	key := strings.ToLower(strings.TrimSpace(toolName))
	if idx.byToolFIFO == nil {
		idx.byToolFIFO = make(map[string][]compression.CommandTarget, 4)
	}
	if !ok {
		target = compression.CommandTarget{}
	}
	idx.byToolFIFO[key] = append(idx.byToolFIFO[key], target)
}

func (idx *toolCallCommandTargetIndex) recordCall(callID, toolName string, rawArgs any) {
	if idx == nil || !isCommandOrSearchToolName(toolName) {
		return
	}
	target, ok := parseCommandTargetFromArgs(toolName, rawArgs)
	idx.recordParsed(callID, toolName, target, ok)
}

func (idx *toolCallCommandTargetIndex) recordResponsesCall(callID, itemType, toolName string, itemMap map[string]any) {
	if idx == nil {
		return
	}
	if itemType != "local_shell_call" && itemType != "shell_call" && !isCommandOrSearchToolName(toolName) {
		return
	}
	target, ok := parseResponsesCommandTarget(itemType, toolName, itemMap)
	idx.recordParsed(callID, toolName, target, ok)
}

func (idx *toolCallCommandTargetIndex) lookup(callID, toolName string) compression.CommandTarget {
	if idx == nil {
		return compression.CommandTarget{}
	}
	if callID != "" {
		return idx.byCallID[callID]
	}
	if toolName != "" && len(idx.byToolFIFO) > 0 {
		key := strings.ToLower(strings.TrimSpace(toolName))
		if q := idx.byToolFIFO[key]; len(q) > 0 {
			target := q[0]
			idx.byToolFIFO[key] = q[1:]
			return target
		}
	}
	return compression.CommandTarget{}
}

type proxyToolResultOccur struct {
	sha256Hash             [32]byte
	hasSHA256              bool
	fastHash               uint64
	hasFastHash            bool
	text                   string
	turnIndex              int
	slotGroup              int
	callID                 string
	toolName               string
	fileTarget             compression.FileReadTarget
	cmdTarget              compression.CommandTarget
	blockIdx               int
	distillMode            string
	epoch                  int
	skipDistill            bool
	pendingSkeleton        string
	pendingSkeletonOrigTok int
	pendingSkeletonCompTok int
}

func (o *proxyToolResultOccur) hasPendingSkeleton() bool {
	return o != nil && o.pendingSkeleton != ""
}

func (o *proxyToolResultOccur) getFastHash() uint64 {
	if !o.hasFastHash {
		o.fastHash = maphash.String(localMaphashSeed1, o.text)
		o.hasFastHash = true
	}
	return o.fastHash
}

func (o *proxyToolResultOccur) getSHA256() [32]byte {
	if !o.hasSHA256 {
		o.sha256Hash = sha256SumString(o.text)
		o.hasSHA256 = true
	}
	return o.sha256Hash
}

type toolResultWholeKey struct {
	length   int
	fastHash uint64
}

type proxyToolResultTracker struct {
	distillMode string
	occurs      []proxyToolResultOccur
}

func newProxyToolResultTracker(enabled bool) *proxyToolResultTracker {
	return newProxyToolResultTrackerWithMode(enabled, "")
}

func newProxyToolResultTrackerWithMode(enabled bool, distillMode string) *proxyToolResultTracker {
	if !enabled {
		return nil
	}
	return &proxyToolResultTracker{distillMode: distillMode}
}

func (t *proxyToolResultTracker) record(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, blockIdx int) {
	t.recordWithEpochAndTargets(text, turnIndex, slotGroup, callID, toolName, distillMode, 0, blockIdx, compression.FileReadTarget{}, compression.CommandTarget{})
}

func (t *proxyToolResultTracker) recordWithTarget(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, blockIdx int, target compression.FileReadTarget) {
	t.recordWithEpochAndTargets(text, turnIndex, slotGroup, callID, toolName, distillMode, 0, blockIdx, target, compression.CommandTarget{})
}

func (t *proxyToolResultTracker) recordWithTargets(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, blockIdx int, fileTarget compression.FileReadTarget, cmdTarget compression.CommandTarget) {
	t.recordWithEpochAndTargets(text, turnIndex, slotGroup, callID, toolName, distillMode, 0, blockIdx, fileTarget, cmdTarget)
}

func (t *proxyToolResultTracker) recordWithEpoch(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, epoch, blockIdx int) {
	t.recordWithEpochAndTargets(text, turnIndex, slotGroup, callID, toolName, distillMode, epoch, blockIdx, compression.FileReadTarget{}, compression.CommandTarget{})
}

func (t *proxyToolResultTracker) recordWithEpochAndTarget(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, epoch, blockIdx int, target compression.FileReadTarget) {
	t.recordWithEpochAndTargets(text, turnIndex, slotGroup, callID, toolName, distillMode, epoch, blockIdx, target, compression.CommandTarget{})
}

func (t *proxyToolResultTracker) recordWithEpochAndTargets(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, epoch, blockIdx int, fileTarget compression.FileReadTarget, cmdTarget compression.CommandTarget) {
	t.recordWithEpochTargetsAndRuleMeta(text, turnIndex, slotGroup, callID, toolName, distillMode, epoch, blockIdx, fileTarget, cmdTarget, false, "", 0, 0)
}

func (t *proxyToolResultTracker) recordWithEpochTargetsAndRuleMeta(text string, turnIndex, slotGroup int, callID, toolName, distillMode string, epoch, blockIdx int, fileTarget compression.FileReadTarget, cmdTarget compression.CommandTarget, skipDistill bool, pendingSkeleton string, pendingSkeletonOrigTok, pendingSkeletonCompTok int) {
	if t == nil {
		return
	}
	if !isFileReadDeltaTarget(fileTarget) {
		fileTarget = compression.FileReadTarget{}
	}
	if len(text) < minToolResultCompressRunes && cmdTarget.Kind == "" {
		return
	}
	t.occurs = append(t.occurs, proxyToolResultOccur{
		text:                   text,
		turnIndex:              turnIndex,
		slotGroup:              slotGroup,
		callID:                 callID,
		toolName:               toolName,
		fileTarget:             fileTarget,
		cmdTarget:              cmdTarget,
		blockIdx:               blockIdx,
		distillMode:            distillMode,
		epoch:                  epoch,
		skipDistill:            skipDistill,
		pendingSkeleton:        pendingSkeleton,
		pendingSkeletonOrigTok: pendingSkeletonOrigTok,
		pendingSkeletonCompTok: pendingSkeletonCompTok,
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

func applyDuplicateBackRef(blocks *[]proxyTextBlock, occ, anchor proxyToolResultOccur, anchorIsEarlier bool, encoding string) {
	applyDuplicateBackRefContext(context.Background(), blocks, &occ, &anchor, anchorIsEarlier, encoding)
}

func applyDuplicateBackRefContext(ctx context.Context, blocks *[]proxyTextBlock, occ, anchor *proxyToolResultOccur, anchorIsEarlier bool, encoding string) {
	if occ == nil || anchor == nil || occ.blockIdx < 0 || occ.blockIdx >= len(*blocks) {
		return
	}
	if anchor.turnIndex == occ.turnIndex && anchor.slotGroup == occ.slotGroup {
		return
	}
	targetRef := formatDuplicateToolResultTarget(*anchor)
	var sum [32]byte
	if anchor.text == occ.text {
		sum = anchor.getSHA256()
		if !occ.hasSHA256 {
			occ.sha256Hash = sum
			occ.hasSHA256 = true
		}
	} else {
		sum = occ.getSHA256()
	}
	sumHex := hex.EncodeToString(sum[:4])
	lines := strings.Count(occ.text, "\n") + 1
	bytesLen := len(occ.text)
	distilled := occ.distillMode == "epoch" || occ.distillMode == "aggressive"
	dirZH, dirEN := "较新", "newer"
	if anchorIsEarlier {
		dirZH, dirEN = "较早", "earlier"
	}
	var backRef string
	if distilled {
		backRef = fmt.Sprintf("[Babel 历史工具输出蒸馏：与%s %s 完全重复，已折叠为引用（原 %d 字节 / %d 行，sha256:%s）]",
			dirZH, targetRef, bytesLen, lines, sumHex)
	} else {
		backRef = fmt.Sprintf("[Babel duplicate tool_result omitted: identical to %s %s (%d bytes, %d lines, sha256:%s)]",
			dirEN, targetRef, bytesLen, lines, sumHex)
	}
	if len(occ.text)-len(backRef) < minToolResultDuplicateSavingsBytes {
		return
	}
	origTok := countProxyTokensContext(ctx, occ.text, encoding)
	compTok := countProxyTokensContext(ctx, backRef, encoding)
	if origTok <= 0 || compTok >= origTok {
		return
	}
	b := &(*blocks)[occ.blockIdx]
	b.precompiled = backRef
	b.precompiledOrigTok = origTok
	b.precompiledCompTok = compTok
	b.precompiledDistilled = distilled
	b.precompiledStrategy = "tool_result_dedup"
}

func (t *proxyToolResultTracker) resolveDuplicates(blocks *[]proxyTextBlock, encoding string) {
	t.resolveDuplicatesContext(context.Background(), blocks, encoding)
}

func (t *proxyToolResultTracker) resolveDuplicatesContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string) {
	if t == nil || len(t.occurs) == 0 || blocks == nil || len(*blocks) == 0 {
		return
	}
	if len(t.occurs) < 2 {
		t.applyPendingProjectRuleSkeletons(blocks, nil, nil, nil)
		return
	}
	wholeFolded := make([]bool, len(t.occurs))
	wholeAnchor := make([]bool, len(t.occurs))

	// Pre-filter by text byte length so unique-length tool outputs skip both maphash
	// and SHA-256 completely; SHA-256 is deferred lazily until an exact duplicate folds.
	var dupLengths map[int]bool
	hasAnyDupLen := false
	if len(t.occurs) <= 32 {
		for i := 0; i < len(t.occurs); i++ {
			li := len(t.occurs[i].text)
			for j := i + 1; j < len(t.occurs); j++ {
				if len(t.occurs[j].text) == li {
					if dupLengths == nil {
						dupLengths = make(map[int]bool, 4)
					}
					dupLengths[li] = true
					hasAnyDupLen = true
					break
				}
			}
		}
	} else {
		seenLen := make(map[int]uint8, len(t.occurs))
		for i := range t.occurs {
			l := len(t.occurs[i].text)
			if seenLen[l] == 1 {
				if dupLengths == nil {
					dupLengths = make(map[int]bool, 4)
				}
				dupLengths[l] = true
				hasAnyDupLen = true
			}
			if seenLen[l] < 2 {
				seenLen[l]++
			}
		}
	}

	if t.distillMode == "epoch" {
		// In epoch mode, resolve whole-string and code-block dedup strictly epoch-by-epoch
		// in ascending epoch order (1, 2, ...), ignoring uncommitted/keep_recent turns
		// (epoch <= 0). Each epoch depends ONLY on earlier cache_control prefixes and
		// epochs <= E, so a later epoch can never retroactively revert an earlier epoch's
		// fold and bust the upstream prompt cache.
		committedByEpoch := make(map[int][]int)
		var epochNums []int
		firstCommittedIdx := len(t.occurs)
		for k, occ := range t.occurs {
			if occ.epoch > 0 {
				if k < firstCommittedIdx {
					firstCommittedIdx = k
				}
				if _, exists := committedByEpoch[occ.epoch]; !exists {
					epochNums = append(epochNums, occ.epoch)
				}
				committedByEpoch[occ.epoch] = append(committedByEpoch[occ.epoch], k)
			}
		}
		if len(epochNums) == 0 {
			t.applyPendingProjectRuleSkeletons(blocks, nil, nil, nil)
			return
		}
		sort.Ints(epochNums)

		currentEp := 0
		var probeEpochMutation func(string) compression.EpochTurnMutation
		if ctx == nil || ctx.Err() == nil {
			counter := tokenCounterForEncoding(encoding)
			probeWithMode := func(text, mode string) compression.EpochTurnMutation {
				memoKey := makeToolResultMemoCacheKey(encoding, mode, nil, text)
				toolResultMemoMu.Lock()
				memo, hit := toolResultMemoCache.Get(memoKey)
				toolResultMemoMu.Unlock()
				if hit {
					if !memo.changed {
						return compression.EpochTurnMutation{}
					}
					return compression.EpochTurnMutation{
						WillDistill:      memo.distilled,
						WillLocalCompact: !memo.distilled,
					}
				}
				switch mode {
				case "epoch":
					return compression.ProbeEpochTurnMutation(text, counter)
				case "aggressive":
					if _, _, _, distilled := distillToolResultDeterministic(text, encoding, "aggressive"); distilled {
						return compression.EpochTurnMutation{WillDistill: true}
					}
					if _, _, _, compacted := localCompressToolResult(text, encoding, nil); compacted {
						return compression.EpochTurnMutation{WillLocalCompact: true}
					}
					return compression.EpochTurnMutation{}
				default:
					if _, _, _, compacted := localCompressToolResult(text, encoding, nil); compacted {
						return compression.EpochTurnMutation{WillLocalCompact: true}
					}
					return compression.EpochTurnMutation{}
				}
			}
			probeEpochMutation = func(text string) compression.EpochTurnMutation {
				var modesSeen [3]bool // 0: "", 1: "epoch", 2: "aggressive"
				matchedAny := false
				for _, k := range committedByEpoch[currentEp] {
					occ := &t.occurs[k]
					match := occ.text == text
					if !match && occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled == text {
						match = true
					}
					if !match {
						continue
					}
					matchedAny = true
					if occ.hasPendingSkeleton() {
						return compression.EpochTurnMutation{WillDistill: true}
					}
					switch occ.distillMode {
					case "aggressive":
						modesSeen[2] = true
					case "epoch":
						modesSeen[1] = true
					default:
						modesSeen[0] = true
					}
				}
				if !matchedAny {
					return probeWithMode(text, "epoch")
				}
				var combined compression.EpochTurnMutation
				for _, entry := range []struct {
					seen bool
					mode string
				}{
					{modesSeen[2], "aggressive"},
					{modesSeen[1], "epoch"},
					{modesSeen[0], ""},
				} {
					if !entry.seen {
						continue
					}
					m := probeWithMode(text, entry.mode)
					if m.WillDistill {
						combined.WillDistill = true
					}
					if m.WillLocalCompact {
						combined.WillLocalCompact = true
					}
					if combined.WillDistill && combined.WillLocalCompact {
						break
					}
				}
				return combined
			}
		}

		var epochDedup *compression.CodeBlockEpochDeduper
		if isCodeBlockDedupEnabled() && probeEpochMutation != nil {
			if codeTurns, ok := t.buildCodeBlockTurns(blocks, nil, nil); ok {
				epochDedup = compression.NewCodeBlockEpochDeduperWithMutationProbe(codeTurns, probeEpochMutation)
			}
		}

		var epochDelta *compression.FileReadEpochDeltaResolver
		if probeEpochMutation != nil {
			if fileTurns, ok := t.buildFileReadTurns(blocks, nil, nil, nil, nil); ok {
				epochDelta = compression.NewFileReadEpochDeltaResolverWithMutationProbe(fileTurns, probeEpochMutation)
			}
		}

		var epochCmd *compression.CommandEpochSupersedeResolver
		if cmdTurns, ok := t.buildCommandTurns(blocks, nil, nil, nil, nil, nil); ok {
			epochCmd = compression.NewCommandEpochSupersedeResolver(cmdTurns)
		}

		findWholeAnchor := func(bucket []int, text string) int {
			for _, candIdx := range bucket {
				if t.occurs[candIdx].text == text {
					return candIdx
				}
			}
			return -1
		}

		var wholeAnchorByKey map[toolResultWholeKey][]int
		if hasAnyDupLen {
			wholeAnchorByKey = make(map[toolResultWholeKey][]int)
			// Seed earlier immutable prefix turns (e.g. cache_control-protected turns before
			// the first committed epoch) so committed epochs can fold exact whole-string repeats
			// pointing backward to the frozen cached prefix without ever mutating it.
			for k := 0; k < firstCommittedIdx; k++ {
				occ := &t.occurs[k]
				if occ.blockIdx < 0 && dupLengths[len(occ.text)] {
					key := toolResultWholeKey{length: len(occ.text), fastHash: occ.getFastHash()}
					wholeAnchorByKey[key] = append(wholeAnchorByKey[key], k)
				}
			}
		}
		var deltaSkip, deltaProtected []bool
		if epochDelta != nil {
			deltaSkip = make([]bool, len(t.occurs))
			deltaProtected = make([]bool, len(t.occurs))
		}
		var cmdSkip, cmdProtected []bool
		if epochCmd != nil {
			cmdSkip = make([]bool, len(t.occurs))
			cmdProtected = make([]bool, len(t.occurs))
		}
		var allEpochAnchorUsed map[int]bool
		for _, ep := range epochNums {
			currentEp = ep
			indices := committedByEpoch[ep]
			var epochWholeByKey map[toolResultWholeKey][]int
			var epochWholeCandidates []int

			// 1. Whole-string dedup for epoch ep (newest -> oldest within ep).
			if hasAnyDupLen {
				epochWholeByKey = make(map[toolResultWholeKey][]int, len(indices))
				epochWholeCandidates = make([]int, 0, len(indices))
				for p := len(indices) - 1; p >= 0; p-- {
					k := indices[p]
					occ := &t.occurs[k]
					if !dupLengths[len(occ.text)] {
						continue
					}
					key := toolResultWholeKey{length: len(occ.text), fastHash: occ.getFastHash()}
					matchedAnchor := findWholeAnchor(wholeAnchorByKey[key], occ.text)
					if matchedAnchor < 0 {
						matchedAnchor = findWholeAnchor(epochWholeByKey[key], occ.text)
					}
					if matchedAnchor < 0 {
						if !occ.hasPendingSkeleton() && !(occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "") {
							epochWholeByKey[key] = append(epochWholeByKey[key], k)
							epochWholeCandidates = append(epochWholeCandidates, k)
						}
						continue
					}
					applyDuplicateBackRefContext(ctx, blocks, occ, &t.occurs[matchedAnchor], matchedAnchor < k, encoding)
					if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "" {
						wholeFolded[k] = true
						wholeAnchor[matchedAnchor] = true
					}
				}
			}

			// 2. Code-block dedup for epoch ep (sees only cache_control prefix + epochs 1..ep).
			var adoptedCodeFold map[int]bool
			var codeBlockFolded map[int]bool
			var codeAnchorUsed map[int]bool
			if epochDedup != nil {
				epRes := epochDedup.ResolveEpoch(ep, wholeFolded, wholeAnchor)
				adoptedCodeFold = t.applyCodeBlockDedupResultContext(ctx, blocks, encoding, epRes)
				epochDedup.CommitEpoch(ep, adoptedCodeFold)
				codeBlockFolded, codeAnchorUsed = classifyAdoptedCodeBlockFolds(epRes, adoptedCodeFold, len(t.occurs))
			}

			// 3. Cross-turn file-read delta & same-epoch superseded-read compression for epoch ep.
			var adoptedDeltaFold map[int]bool
			var deltaRes compression.FileReadDeltaResult
			if epochDelta != nil {
				for _, k := range indices {
					if wholeFolded[k] || codeBlockFolded[k] {
						deltaSkip[k] = true
					}
					if wholeAnchor[k] || codeAnchorUsed[k] {
						deltaProtected[k] = true
					}
					if adoptedCodeFold[k] && !codeBlockFolded[k] {
						occ := t.occurs[k]
						if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "" {
							epochDelta.UpdateTurnText(k, (*blocks)[occ.blockIdx].precompiled)
						}
					}
				}
				for aIdx := range codeAnchorUsed {
					deltaProtected[aIdx] = true
					occ := t.occurs[aIdx]
					if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) {
						ab := (*blocks)[occ.blockIdx]
						if ab.precompiled == "" && ab.skipLocalCompress && ab.distillMode == "" {
							epochDelta.MarkLockedVerbatim(aIdx)
						}
					}
				}
				deltaRes = epochDelta.ResolveEpoch(ep, deltaSkip, deltaProtected)
				adoptedDeltaFold = t.applyFileReadDeltaResultContext(ctx, blocks, encoding, deltaRes)
				epochDelta.CommitEpoch(ep, adoptedDeltaFold)
				if len(adoptedDeltaFold) > 0 {
					compression.RevokeCodeBlockEpochAnchors(epochDedup, adoptedDeltaFold)
				}
			}

			// 3b. Same-epoch read-only command/test/git/grep supersession for epoch ep.
			var adoptedCmdFold map[int]bool
			if epochCmd != nil {
				for _, k := range indices {
					if wholeFolded[k] || codeBlockFolded[k] || adoptedDeltaFold[k] {
						cmdSkip[k] = true
					}
					if wholeAnchor[k] || codeAnchorUsed[k] {
						cmdProtected[k] = true
					}
					if adoptedCodeFold[k] && !codeBlockFolded[k] && !adoptedDeltaFold[k] {
						occ := t.occurs[k]
						if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "" {
							epochCmd.UpdateTurnText(k, (*blocks)[occ.blockIdx].precompiled)
						}
					}
				}
				for aIdx := range codeAnchorUsed {
					if aIdx >= 0 && aIdx < len(cmdProtected) {
						cmdProtected[aIdx] = true
					}
				}
				for _, fold := range deltaRes.Folds {
					if adoptedDeltaFold[fold.TurnIdx] && fold.Kind != compression.FileReadDeltaKindSuperseded &&
						fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < len(cmdProtected) {
						cmdProtected[fold.AnchorTurnIdx] = true
					}
				}
				cmdRes := epochCmd.ResolveEpoch(ep, cmdSkip, cmdProtected)
				adoptedCmdFold = t.applyCommandSupersedeResultContext(ctx, blocks, encoding, cmdRes)
				if len(adoptedCmdFold) > 0 {
					compression.RevokeCodeBlockEpochAnchors(epochDedup, adoptedCmdFold)
				}
			}

			// 4. Publish only NON-rewritten canonical turns from epoch ep as whole-string
			// anchors for later epochs (> ep) so later epochs never create dangling/chained
			// whole-string pointers onto a code-block-folded, file-read-delta, or cmd-superseded turn.
			for aIdx := range codeAnchorUsed {
				if allEpochAnchorUsed == nil {
					allEpochAnchorUsed = make(map[int]bool)
				}
				allEpochAnchorUsed[aIdx] = true
			}
			for _, fold := range deltaRes.Folds {
				if adoptedDeltaFold[fold.TurnIdx] && fold.Kind != compression.FileReadDeltaKindSuperseded &&
					fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < len(t.occurs) {
					if allEpochAnchorUsed == nil {
						allEpochAnchorUsed = make(map[int]bool)
					}
					allEpochAnchorUsed[fold.AnchorTurnIdx] = true
				}
			}
			for _, k := range epochWholeCandidates {
				if adoptedCodeFold[k] || adoptedDeltaFold[k] || adoptedCmdFold[k] {
					continue
				}
				occ := &t.occurs[k]
				if occ.hasPendingSkeleton() {
					continue
				}
				key := toolResultWholeKey{length: len(occ.text), fastHash: occ.getFastHash()}
				wholeAnchorByKey[key] = append(wholeAnchorByKey[key], k)
			}
		}
		t.applyPendingProjectRuleSkeletons(blocks, wholeAnchor, allEpochAnchorUsed, nil)
		return
	}
	// Walk newest -> oldest so the newest identical copy is always kept intact,
	// and every older unprotected duplicate outside keep_recent points to it.
	if hasAnyDupLen {
		newestByKey := make(map[toolResultWholeKey][]int, len(t.occurs))
		for k := len(t.occurs) - 1; k >= 0; k-- {
			occ := &t.occurs[k]
			if !dupLengths[len(occ.text)] {
				continue
			}
			key := toolResultWholeKey{length: len(occ.text), fastHash: occ.getFastHash()}
			bucket := newestByKey[key]
			matchedNewest := -1
			for _, candIdx := range bucket {
				if t.occurs[candIdx].text == occ.text {
					matchedNewest = candIdx
					break
				}
			}
			if matchedNewest < 0 {
				if !occ.hasPendingSkeleton() && !(occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "") {
					newestByKey[key] = append(bucket, k)
				}
				continue
			}
			applyDuplicateBackRefContext(ctx, blocks, occ, &t.occurs[matchedNewest], false, encoding)
			if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "" {
				wholeFolded[k] = true
				wholeAnchor[matchedNewest] = true
			}
		}
	}
	adoptedCodeFold, codeBlockFolded, codeAnchorUsed := t.resolveCodeBlockDuplicatesDetailedContext(ctx, blocks, encoding, wholeFolded, wholeAnchor)
	var deltaAnchorUsed map[int]bool
	if t.distillMode == "aggressive" {
		var adoptedDeltaFold map[int]bool
		adoptedDeltaFold, deltaAnchorUsed = t.resolveFileReadDeltasDetailedContext(ctx, blocks, encoding, wholeFolded, wholeAnchor, adoptedCodeFold, codeBlockFolded, codeAnchorUsed)
		t.resolveCommandSupersedesContext(ctx, blocks, encoding, wholeFolded, wholeAnchor, adoptedCodeFold, codeBlockFolded, codeAnchorUsed, adoptedDeltaFold, deltaAnchorUsed)
	}
	t.applyPendingProjectRuleSkeletons(blocks, wholeAnchor, codeAnchorUsed, deltaAnchorUsed)
}

func (t *proxyToolResultTracker) applyPendingProjectRuleSkeletons(blocks *[]proxyTextBlock, wholeAnchor []bool, anchorUsedA, anchorUsedB map[int]bool) {
	if t == nil || blocks == nil || len(*blocks) == 0 {
		return
	}
	for k := range t.occurs {
		occ := &t.occurs[k]
		if !occ.hasPendingSkeleton() || occ.blockIdx < 0 || occ.blockIdx >= len(*blocks) {
			continue
		}
		if (k < len(wholeAnchor) && wholeAnchor[k]) || anchorUsedA[k] || anchorUsedB[k] {
			continue
		}
		b := &(*blocks)[occ.blockIdx]
		if b.precompiled != "" || b.skipLocalCompress {
			continue
		}
		b.precompiled = occ.pendingSkeleton
		b.precompiledOrigTok = occ.pendingSkeletonOrigTok
		b.precompiledCompTok = occ.pendingSkeletonCompTok
		b.precompiledDistilled = true
		b.precompiledStrategy = "project_rule_skeleton"
	}
}

func classifyAdoptedCodeBlockFolds(res compression.CodeBlockDedupResult, adopted map[int]bool, totalTurns int) (codeBlockFolded, anchorUsed map[int]bool) {
	if len(adopted) == 0 || len(res.Folds) == 0 {
		return nil, nil
	}
	for _, fold := range res.Folds {
		if !adopted[fold.TurnIdx] {
			continue
		}
		if !strings.HasPrefix(fold.FilePath, "<") {
			if codeBlockFolded == nil {
				codeBlockFolded = make(map[int]bool)
			}
			codeBlockFolded[fold.TurnIdx] = true
		}
		if fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < totalTurns {
			if anchorUsed == nil {
				anchorUsed = make(map[int]bool)
			}
			anchorUsed[fold.AnchorTurnIdx] = true
		}
	}
	return codeBlockFolded, anchorUsed
}

func (t *proxyToolResultTracker) buildCodeBlockTurns(blocks *[]proxyTextBlock, wholeFolded, wholeAnchor []bool) ([]compression.CodeBlockTurn, bool) {
	firstMutableIdx := len(t.occurs)
	for k, occ := range t.occurs {
		if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) {
			firstMutableIdx = k
			break
		}
	}
	if firstMutableIdx == len(t.occurs) {
		return nil, false
	}

	turns := make([]compression.CodeBlockTurn, len(t.occurs))
	for k, occ := range t.occurs {
		skip := k < len(wholeFolded) && wholeFolded[k]
		protAnchor := k < len(wholeAnchor) && wholeAnchor[k]
		mutable := occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && !skip
		if mutable && (*blocks)[occ.blockIdx].precompiled != "" {
			mutable = false
		}
		turns[k] = compression.CodeBlockTurn{
			Text:                occ.text,
			TurnIndex:           occ.turnIndex,
			SlotGroup:           occ.slotGroup,
			CallID:              occ.callID,
			ToolName:            occ.toolName,
			Mutable:             mutable,
			ImmutableAnchorOnly: k < firstMutableIdx && occ.blockIdx < 0,
			Epoch:               occ.epoch,
			Skip:                skip,
			ProtectedAnchor:     protAnchor,
		}
	}
	return turns, true
}

func (t *proxyToolResultTracker) buildFileReadTurns(blocks *[]proxyTextBlock, wholeFolded, wholeAnchor []bool, adoptedCodeFold, codeBlockFolded map[int]bool) ([]compression.FileReadTurn, bool) {
	firstMutableIdx := len(t.occurs)
	targetCount := 0
	for k, occ := range t.occurs {
		if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && firstMutableIdx == len(t.occurs) {
			firstMutableIdx = k
		}
		if occ.fileTarget.Path != "" {
			targetCount++
		}
	}
	if firstMutableIdx == len(t.occurs) || targetCount < 2 {
		return nil, false
	}

	turns := make([]compression.FileReadTurn, len(t.occurs))
	for k, occ := range t.occurs {
		skip := (k < len(wholeFolded) && wholeFolded[k]) || codeBlockFolded[k]
		protAnchor := k < len(wholeAnchor) && wholeAnchor[k]
		txt := occ.text
		xmlOnlyFolded := adoptedCodeFold[k] && !codeBlockFolded[k]
		if !skip && xmlOnlyFolded && occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "" {
			txt = (*blocks)[occ.blockIdx].precompiled
		}
		mutable := occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && !skip
		if mutable && (*blocks)[occ.blockIdx].precompiled != "" && !xmlOnlyFolded {
			mutable = false
		}
		turns[k] = compression.FileReadTurn{
			Text:                txt,
			Target:              occ.fileTarget,
			TurnIndex:           occ.turnIndex,
			SlotGroup:           occ.slotGroup,
			CallID:              occ.callID,
			ToolName:            occ.toolName,
			Mutable:             mutable,
			ImmutableAnchorOnly: k < firstMutableIdx && occ.blockIdx < 0,
			Epoch:               occ.epoch,
			Skip:                skip,
			ProtectedAnchor:     protAnchor,
		}
	}
	return turns, true
}

func (t *proxyToolResultTracker) resolveCodeBlockDuplicatesContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, wholeFolded, wholeAnchor []bool) {
	_, _, _ = t.resolveCodeBlockDuplicatesDetailedContext(ctx, blocks, encoding, wholeFolded, wholeAnchor)
}

func (t *proxyToolResultTracker) resolveCodeBlockDuplicatesDetailedContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, wholeFolded, wholeAnchor []bool) (adopted, codeBlockFolded, anchorUsed map[int]bool) {
	if t == nil || len(t.occurs) < 2 || blocks == nil || len(*blocks) == 0 || !isCodeBlockDedupEnabled() {
		return nil, nil, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, nil
	}
	turns, ok := t.buildCodeBlockTurns(blocks, wholeFolded, wholeAnchor)
	if !ok {
		return nil, nil, nil
	}
	dedupRes := compression.DeduplicateCodeBlocksAcrossTurns(turns, t.distillMode == "epoch")
	adopted = t.applyCodeBlockDedupResultContext(ctx, blocks, encoding, dedupRes)
	codeBlockFolded, anchorUsed = classifyAdoptedCodeBlockFolds(dedupRes, adopted, len(t.occurs))
	return adopted, codeBlockFolded, anchorUsed
}

func (t *proxyToolResultTracker) resolveFileReadDeltasContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, wholeFolded, wholeAnchor []bool, adoptedCodeFold, codeBlockFolded, codeAnchorUsed map[int]bool) {
	_, _ = t.resolveFileReadDeltasDetailedContext(ctx, blocks, encoding, wholeFolded, wholeAnchor, adoptedCodeFold, codeBlockFolded, codeAnchorUsed)
}

func (t *proxyToolResultTracker) resolveFileReadDeltasDetailedContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, wholeFolded, wholeAnchor []bool, adoptedCodeFold, codeBlockFolded, codeAnchorUsed map[int]bool) (adopted, anchorUsed map[int]bool) {
	if t == nil || len(t.occurs) < 2 || blocks == nil || len(*blocks) == 0 {
		return nil, nil
	}
	if t.distillMode != "epoch" && t.distillMode != "aggressive" {
		return nil, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, nil
	}
	mergedProt := wholeAnchor
	if len(codeAnchorUsed) > 0 {
		mergedProt = make([]bool, len(t.occurs))
		copy(mergedProt, wholeAnchor)
		for aIdx := range codeAnchorUsed {
			if aIdx >= 0 && aIdx < len(mergedProt) {
				mergedProt[aIdx] = true
			}
		}
	}
	turns, ok := t.buildFileReadTurns(blocks, wholeFolded, mergedProt, adoptedCodeFold, codeBlockFolded)
	if !ok {
		return nil, nil
	}
	deltaRes := compression.ResolveFileReadDeltas(turns, t.distillMode == "epoch")
	adopted = t.applyFileReadDeltaResultContext(ctx, blocks, encoding, deltaRes)
	for _, fold := range deltaRes.Folds {
		if adopted[fold.TurnIdx] && fold.Kind != compression.FileReadDeltaKindSuperseded &&
			fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < len(t.occurs) {
			if anchorUsed == nil {
				anchorUsed = make(map[int]bool)
			}
			anchorUsed[fold.AnchorTurnIdx] = true
		}
	}
	return adopted, anchorUsed
}

func (t *proxyToolResultTracker) buildCommandTurns(blocks *[]proxyTextBlock, wholeFolded, wholeAnchor []bool, adoptedCodeFold, codeBlockFolded, adoptedDeltaFold map[int]bool) ([]compression.CommandTurn, bool) {
	hasMutable := false
	targetCount := 0
	for _, occ := range t.occurs {
		if occ.cmdTarget.Kind != "" && occ.cmdTarget.Key != "" {
			targetCount++
			if occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && !occ.skipDistill {
				hasMutable = true
			}
		}
	}
	if !hasMutable || targetCount < 2 {
		return nil, false
	}

	turns := make([]compression.CommandTurn, len(t.occurs))
	for k, occ := range t.occurs {
		skip := (k < len(wholeFolded) && wholeFolded[k]) || codeBlockFolded[k] || adoptedDeltaFold[k]
		protAnchor := k < len(wholeAnchor) && wholeAnchor[k]
		txt := occ.text
		xmlOnlyFolded := adoptedCodeFold[k] && !codeBlockFolded[k] && !adoptedDeltaFold[k]
		if !skip && xmlOnlyFolded && occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && (*blocks)[occ.blockIdx].precompiled != "" {
			txt = (*blocks)[occ.blockIdx].precompiled
		}
		mutable := occ.blockIdx >= 0 && occ.blockIdx < len(*blocks) && !skip && !occ.skipDistill
		if mutable && (*blocks)[occ.blockIdx].precompiled != "" && !xmlOnlyFolded {
			mutable = false
		}
		turns[k] = compression.CommandTurn{
			Text:            txt,
			Target:          occ.cmdTarget,
			TurnIndex:       occ.turnIndex,
			SlotGroup:       occ.slotGroup,
			CallID:          occ.callID,
			ToolName:        occ.toolName,
			Mutable:         mutable,
			Epoch:           occ.epoch,
			Skip:            skip,
			ProtectedAnchor: protAnchor,
		}
	}
	return turns, true
}

func (t *proxyToolResultTracker) resolveCommandSupersedesContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, wholeFolded, wholeAnchor []bool, adoptedCodeFold, codeBlockFolded, codeAnchorUsed, adoptedDeltaFold, deltaAnchorUsed map[int]bool) {
	if t == nil || len(t.occurs) < 2 || blocks == nil || len(*blocks) == 0 {
		return
	}
	if t.distillMode != "epoch" && t.distillMode != "aggressive" {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	mergedProt := wholeAnchor
	if len(codeAnchorUsed) > 0 || len(deltaAnchorUsed) > 0 {
		mergedProt = make([]bool, len(t.occurs))
		copy(mergedProt, wholeAnchor)
		for aIdx := range codeAnchorUsed {
			if aIdx >= 0 && aIdx < len(mergedProt) {
				mergedProt[aIdx] = true
			}
		}
		for aIdx := range deltaAnchorUsed {
			if aIdx >= 0 && aIdx < len(mergedProt) {
				mergedProt[aIdx] = true
			}
		}
	}
	turns, ok := t.buildCommandTurns(blocks, wholeFolded, mergedProt, adoptedCodeFold, codeBlockFolded, adoptedDeltaFold)
	if !ok {
		return
	}
	cmdRes := compression.ResolveCommandSupersedes(turns, t.distillMode == "epoch")
	_ = t.applyCommandSupersedeResultContext(ctx, blocks, encoding, cmdRes)
}

func (t *proxyToolResultTracker) applyCommandSupersedeResultContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, cmdRes compression.CommandSupersedeResult) map[int]bool {
	if len(cmdRes.Rewritten) == 0 {
		return nil
	}
	rewrittenKeys := make([]int, 0, len(cmdRes.Rewritten))
	for k := range cmdRes.Rewritten {
		rewrittenKeys = append(rewrittenKeys, k)
	}
	sort.Ints(rewrittenKeys)

	adoptedVictims := make(map[int]bool, len(rewrittenKeys))
	for _, k := range rewrittenKeys {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		occ := t.occurs[k]
		if occ.blockIdx < 0 || occ.blockIdx >= len(*blocks) || occ.skipDistill {
			continue
		}
		fold := cmdRes.FoldByTurn[k]
		if fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < len(t.occurs) && t.occurs[fold.AnchorTurnIdx].hasPendingSkeleton() {
			continue
		}
		rewritten := cmdRes.Rewritten[k]
		if len(rewritten) >= len(occ.text) {
			continue
		}
		origTok := countProxyTokensContext(ctx, occ.text, encoding)
		compTok := countProxyTokensContext(ctx, rewritten, encoding)
		if origTok <= 0 || compTok >= origTok {
			continue
		}
		b := &(*blocks)[occ.blockIdx]
		if b.precompiled != "" && b.precompiledCompTok > 0 && compTok >= b.precompiledCompTok {
			continue
		}
		// Never lock the newer anchor verbatim: command supersession stubs are self-contained
		// outcome summaries so newer historical runs stay free to distill if needed.
		b.precompiled = rewritten
		b.precompiledOrigTok = origTok
		b.precompiledCompTok = compTok
		b.precompiledDistilled = true
		b.precompiledStrategy = "cmd_supersede"
		adoptedVictims[k] = true
	}
	return adoptedVictims
}

func (t *proxyToolResultTracker) applyFileReadDeltaResultContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, deltaRes compression.FileReadDeltaResult) map[int]bool {
	if len(deltaRes.Rewritten) == 0 {
		return nil
	}
	rewrittenKeys := make([]int, 0, len(deltaRes.Rewritten))
	for k := range deltaRes.Rewritten {
		rewrittenKeys = append(rewrittenKeys, k)
	}
	sort.Ints(rewrittenKeys)

	adoptedVictims := make(map[int]bool, len(rewrittenKeys))
	for _, k := range rewrittenKeys {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		occ := t.occurs[k]
		if occ.blockIdx < 0 || occ.blockIdx >= len(*blocks) {
			continue
		}
		fold := deltaRes.FoldByTurn[k]
		if occ.skipDistill && fold.Kind == compression.FileReadDeltaKindSuperseded {
			continue
		}
		if fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < len(t.occurs) && t.occurs[fold.AnchorTurnIdx].hasPendingSkeleton() {
			continue
		}
		rewritten := deltaRes.Rewritten[k]
		if len(rewritten) >= len(occ.text) {
			continue
		}
		origTok := countProxyTokensContext(ctx, occ.text, encoding)
		compTok := countProxyTokensContext(ctx, rewritten, encoding)
		if origTok <= 0 || compTok >= origTok {
			continue
		}
		b := &(*blocks)[occ.blockIdx]
		if b.precompiled != "" && b.precompiledCompTok > 0 && compTok >= b.precompiledCompTok {
			continue
		}
		strategy := "file_read_delta"
		distilled := fold.Kind == compression.FileReadDeltaKindSuperseded
		if distilled {
			strategy = "superseded_read"
		}
		b.precompiled = rewritten
		b.precompiledOrigTok = origTok
		b.precompiledCompTok = compTok
		b.precompiledDistilled = distilled
		b.precompiledStrategy = strategy
		adoptedVictims[k] = true
	}

	// Keep any mutable anchor referenced by an adopted lossless delta/subrange fold
	// byte-for-byte verbatim so downstream lossy distillation never invalidates line-based
	// references. Superseded-read stubs do NOT depend on verbatim anchor text, so their
	// historical anchors remain free to distill (stacking superseded collapse + distillation).
	// In epoch mode, never retroactively mutate an anchor from an earlier committed epoch.
	for _, fold := range deltaRes.Folds {
		if !adoptedVictims[fold.TurnIdx] {
			continue
		}
		if fold.Kind == compression.FileReadDeltaKindSuperseded {
			continue
		}
		if fold.AnchorTurnIdx < 0 || fold.AnchorTurnIdx >= len(t.occurs) {
			continue
		}
		victimOcc := t.occurs[fold.TurnIdx]
		anchorOcc := t.occurs[fold.AnchorTurnIdx]
		if t.distillMode == "epoch" && anchorOcc.epoch > 0 && victimOcc.epoch > 0 && anchorOcc.epoch != victimOcc.epoch {
			continue
		}
		if anchorOcc.blockIdx >= 0 && anchorOcc.blockIdx < len(*blocks) {
			ab := &(*blocks)[anchorOcc.blockIdx]
			if ab.precompiled == "" {
				ab.distillMode = ""
				ab.skipLocalCompress = true
			}
		}
	}
	return adoptedVictims
}

func (t *proxyToolResultTracker) applyCodeBlockDedupResultContext(ctx context.Context, blocks *[]proxyTextBlock, encoding string, dedupRes compression.CodeBlockDedupResult) map[int]bool {
	if len(dedupRes.Rewritten) == 0 {
		return nil
	}

	rewrittenKeys := make([]int, 0, len(dedupRes.Rewritten))
	for k := range dedupRes.Rewritten {
		rewrittenKeys = append(rewrittenKeys, k)
	}
	sort.Ints(rewrittenKeys)

	// Never adopt a code-block fold whose anchor is scheduled for project_rule_skeleton
	// (otherwise stripping that anchor to a skeleton would leave a dangling back-ref).
	var blockedTurns map[int]bool
	for _, fold := range dedupRes.Folds {
		if fold.AnchorTurnIdx >= 0 && fold.AnchorTurnIdx < len(t.occurs) && t.occurs[fold.AnchorTurnIdx].hasPendingSkeleton() {
			if blockedTurns == nil {
				blockedTurns = make(map[int]bool)
			}
			blockedTurns[fold.TurnIdx] = true
		}
	}

	adoptedVictims := make(map[int]bool, len(rewrittenKeys))
	for _, k := range rewrittenKeys {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if blockedTurns[k] {
			continue
		}
		occ := t.occurs[k]
		if occ.blockIdx < 0 || occ.blockIdx >= len(*blocks) {
			continue
		}
		rewritten := dedupRes.Rewritten[k]
		if len(rewritten) >= len(occ.text) {
			continue
		}
		origTok := countProxyTokensContext(ctx, occ.text, encoding)
		compTok := countProxyTokensContext(ctx, rewritten, encoding)
		if origTok <= 0 || compTok >= origTok {
			continue
		}
		b := &(*blocks)[occ.blockIdx]
		b.precompiled = rewritten
		b.precompiledOrigTok = origTok
		b.precompiledCompTok = compTok
		b.precompiledDistilled = false
		b.precompiledStrategy = "code_block_dedup"
		adoptedVictims[k] = true
	}

	// Ensure any mutable anchor referenced by an adopted code-block fold stays
	// byte-for-byte verbatim (never subsequently truncated by lossy code distillation).
	// In epoch mode, never retroactively mutate an anchor from an earlier committed epoch
	// (earlier epochs are frozen and only expose already-verbatim anchors).
	for _, fold := range dedupRes.Folds {
		if !adoptedVictims[fold.TurnIdx] {
			continue
		}
		if fold.AnchorTurnIdx < 0 || fold.AnchorTurnIdx >= len(t.occurs) {
			continue
		}
		victimOcc := t.occurs[fold.TurnIdx]
		anchorOcc := t.occurs[fold.AnchorTurnIdx]
		if t.distillMode == "epoch" && anchorOcc.epoch > 0 && victimOcc.epoch > 0 && anchorOcc.epoch != victimOcc.epoch {
			continue
		}
		if anchorOcc.blockIdx >= 0 && anchorOcc.blockIdx < len(*blocks) {
			ab := &(*blocks)[anchorOcc.blockIdx]
			if ab.precompiled == "" {
				ab.distillMode = ""
				ab.skipLocalCompress = true
			}
		}
	}
	return adoptedVictims
}

func recordProtectedToolContentToTracker(tracker *proxyToolResultTracker, content any, turnIndex, slotGroup int, callID, toolName string) {
	recordProtectedToolContentToTrackerWithTargets(tracker, content, turnIndex, slotGroup, callID, toolName, compression.FileReadTarget{}, compression.CommandTarget{})
}

func recordProtectedToolContentToTrackerWithTarget(tracker *proxyToolResultTracker, content any, turnIndex, slotGroup int, callID, toolName string, target compression.FileReadTarget) {
	recordProtectedToolContentToTrackerWithTargets(tracker, content, turnIndex, slotGroup, callID, toolName, target, compression.CommandTarget{})
}

func recordProtectedToolContentToTrackerWithTargets(tracker *proxyToolResultTracker, content any, turnIndex, slotGroup int, callID, toolName string, fileTarget compression.FileReadTarget, cmdTarget compression.CommandTarget) {
	if tracker == nil {
		return
	}
	switch c := content.(type) {
	case string:
		tracker.recordWithTargets(c, turnIndex, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
	case []any:
		for _, part := range c {
			if partMap, ok := part.(map[string]any); ok {
				pt, _ := partMap["type"].(string)
				if pt == "text" || pt == "input_text" {
					if txt, ok := partMap["text"].(string); ok {
						tracker.recordWithTargets(txt, turnIndex, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
					}
				} else if pt == "" {
					for _, k := range []string{"stdout", "stderr"} {
						if txt, ok := partMap[k].(string); ok {
							tracker.recordWithTargets(txt, turnIndex, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
						}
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
	appendProxyToolResultBlockWithEpoch(blocks, tracker, text, encoding, distillMode, 0, false, turnIndex, slotGroup, callID, toolName, apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithEpoch(blocks *[]proxyTextBlock, tracker *proxyToolResultTracker, text, encoding, distillMode string, epoch int, skipLocalCompress bool, turnIndex, slotGroup int, callID, toolName string, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithEpochAndTargetContext(context.Background(), blocks, tracker, text, encoding, distillMode, epoch, skipLocalCompress, turnIndex, slotGroup, callID, toolName, compression.FileReadTarget{}, apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithEpochContext(ctx context.Context, blocks *[]proxyTextBlock, tracker *proxyToolResultTracker, text, encoding, distillMode string, epoch int, skipLocalCompress bool, turnIndex, slotGroup int, callID, toolName string, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithEpochAndTargetContext(ctx, blocks, tracker, text, encoding, distillMode, epoch, skipLocalCompress, turnIndex, slotGroup, callID, toolName, compression.FileReadTarget{}, apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithEpochAndTargetContext(ctx context.Context, blocks *[]proxyTextBlock, tracker *proxyToolResultTracker, text, encoding, distillMode string, epoch int, skipLocalCompress bool, turnIndex, slotGroup int, callID, toolName string, target compression.FileReadTarget, apply func(string), estOrig, estComp *int) {
	appendProxyToolResultBlockWithEpochAndTargetsContext(ctx, blocks, tracker, text, encoding, distillMode, epoch, skipLocalCompress, turnIndex, slotGroup, callID, toolName, target, compression.CommandTarget{}, apply, estOrig, estComp)
}

func appendProxyToolResultBlockWithEpochAndTargetsContext(ctx context.Context, blocks *[]proxyTextBlock, tracker *proxyToolResultTracker, text, encoding, distillMode string, epoch int, skipLocalCompress bool, turnIndex, slotGroup int, callID, toolName string, fileTarget compression.FileReadTarget, cmdTarget compression.CommandTarget, apply func(string), estOrig, estComp *int) {
	ruleFilePath := fileTarget.Path
	deltaTarget := fileTarget
	if !isFileReadDeltaTarget(deltaTarget) {
		deltaTarget = compression.FileReadTarget{}
	}
	ruleAction, _, ruleMatched := evaluateProjectRuleForPath(ruleFilePath, toolName, "tool_result")
	if ruleMatched && ruleAction == projectRuleActionPreserve {
		t := countProxyTokensContext(ctx, text, encoding)
		*estOrig += t
		*estComp += t
		tracker.recordWithEpochAndTargets(text, turnIndex, slotGroup, callID, toolName, "", epoch, -1, deltaTarget, cmdTarget)
		return
	}
	skipDistill := false
	wantSkeleton := false
	if ruleMatched {
		switch ruleAction {
		case projectRuleActionSkipDistill:
			distillMode = ""
			skipDistill = true
		case projectRuleActionAggressive:
			if distillMode != "" {
				distillMode = "aggressive"
			}
		case projectRuleActionSkeleton:
			if distillMode != "" {
				wantSkeleton = true
			}
		}
	}
	blockIdx := -1
	var pendingSkel string
	var pendingSkelOrigTok, pendingSkelCompTok int
	if len(*blocks) < maxProxyCollectedBlocks && hasAtLeastRunes(strings.TrimSpace(text), minToolResultCompressRunes) {
		blk := proxyTextBlock{
			role:              "tool_result",
			text:              text,
			apply:             apply,
			localOnly:         true,
			distillMode:       distillMode,
			skipLocalCompress: skipLocalCompress,
			fileTargetPath:    ruleFilePath,
		}
		if wantSkeleton {
			if skel, ok := compression.DistillCodeToSkeleton(text, ruleFilePath); ok && len(skel) < len(text) {
				origTok := countProxyTokensContext(ctx, text, encoding)
				compTok := countProxyTokensContext(ctx, skel, encoding)
				if origTok > 0 && compTok > 0 && compTok < origTok {
					if tracker == nil {
						blk.precompiled = skel
						blk.precompiledOrigTok = origTok
						blk.precompiledCompTok = compTok
						blk.precompiledDistilled = true
						blk.precompiledStrategy = "project_rule_skeleton"
					} else {
						pendingSkel = skel
						pendingSkelOrigTok = origTok
						pendingSkelCompTok = compTok
					}
				}
			}
		}
		blockIdx = len(*blocks)
		*blocks = append(*blocks, blk)
	} else {
		t := countProxyTokensContext(ctx, text, encoding)
		*estOrig += t
		*estComp += t
	}
	if tracker != nil {
		tracker.recordWithEpochTargetsAndRuleMeta(text, turnIndex, slotGroup, callID, toolName, distillMode, epoch, blockIdx, deltaTarget, cmdTarget, skipDistill, pendingSkel, pendingSkelOrigTok, pendingSkelCompTok)
	}
}

// appendProxyTextBlock 只把够长的文本加入编译队列；短文本按原文计入统计。
func appendProxyTextBlock(blocks *[]proxyTextBlock, role, text string, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	appendProxyTextBlockWithEncoding(blocks, role, text, "", reqKeywords, apply, estOrig, estComp)
}

func appendProxyTextBlockWithEncoding(blocks *[]proxyTextBlock, role, text, encoding string, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	appendProxyTextBlockWithMinRunesContext(context.Background(), blocks, role, text, encoding, snapshotProxyPolicy().MinRunes, reqKeywords, apply, estOrig, estComp)
}

func appendProxyTextBlockWithContext(ctx context.Context, blocks *[]proxyTextBlock, role, text, encoding string, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	appendProxyTextBlockWithMinRunesContext(ctx, blocks, role, text, encoding, snapshotProxyPolicy().MinRunes, reqKeywords, apply, estOrig, estComp)
}

func appendProxyTextBlockWithMinRunes(blocks *[]proxyTextBlock, role, text, encoding string, minRunes int, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	appendProxyTextBlockWithMinRunesContext(context.Background(), blocks, role, text, encoding, minRunes, reqKeywords, apply, estOrig, estComp)
}

func appendProxyTextBlockWithMinRunesContext(ctx context.Context, blocks *[]proxyTextBlock, role, text, encoding string, minRunes int, reqKeywords []string, apply func(string), estOrig, estComp *int) {
	if minRunes <= 0 {
		minRunes = snapshotProxyPolicy().MinRunes
	}
	if action, _, matched := evaluateProjectRuleForPath("", "", role); matched && action == projectRuleActionPreserve {
		t := countProxyTokensContext(ctx, text, encoding)
		*estOrig += t
		*estComp += t
		return
	}
	if len(*blocks) >= maxProxyCollectedBlocks || !hasAtLeastRunes(strings.TrimSpace(text), minRunes) {
		t := countProxyTokensContext(ctx, text, encoding)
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

func walkSchemaDescriptionNodes(ctx context.Context, toolLabel string, includeLabel bool, node map[string]any, depth int, shouldStop func() bool, onNode func(label []byte, m map[string]any)) {
	if !includeLabel {
		walkSchemaDescriptionNodesBuf(ctx, nil, false, node, depth, shouldStop, onNode)
		return
	}
	var backing [maxToolLabelBytes]byte
	buf := appendCappedUTF8Bytes(backing[:0], toolLabel)
	walkSchemaDescriptionNodesBuf(ctx, buf, true, node, depth, shouldStop, onNode)
}

func walkSchemaDescriptionNodesBuf(ctx context.Context, labelBuf []byte, includeLabel bool, node map[string]any, depth int, shouldStop func() bool, onNode func(label []byte, m map[string]any)) {
	if node == nil || depth > maxSchemaTraversalDepth || (ctx != nil && ctx.Err() != nil) || (shouldStop != nil && shouldStop()) {
		return
	}
	baseLen := len(labelBuf)
	onNode(labelBuf, node)
	if props, ok := node["properties"].(map[string]any); ok {
		for propName, propVal := range props {
			if (ctx != nil && ctx.Err() != nil) || (shouldStop != nil && shouldStop()) {
				return
			}
			if propMap, ok := propVal.(map[string]any); ok {
				var childBuf []byte
				if includeLabel {
					childBuf = appendCappedUTF8Bytes(appendCappedUTF8Bytes(labelBuf[:baseLen], "."), propName)
				}
				walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, propMap, depth+1, shouldStop, onNode)
			}
		}
	}
	switch items := node["items"].(type) {
	case map[string]any:
		var childBuf []byte
		if includeLabel {
			childBuf = appendCappedUTF8Bytes(labelBuf[:baseLen], "[]")
		}
		walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, items, depth+1, shouldStop, onNode)
	case []any:
		var idxScratch [24]byte
		for i, item := range items {
			if (ctx != nil && ctx.Err() != nil) || (shouldStop != nil && shouldStop()) {
				return
			}
			if itemMap, ok := item.(map[string]any); ok {
				var childBuf []byte
				if includeLabel {
					b := append(idxScratch[:0], '[')
					b = strconv.AppendInt(b, int64(i), 10)
					b = append(b, ']')
					childBuf = appendCappedUTF8Bytes(labelBuf[:baseLen], unsafe.String(unsafe.SliceData(b), len(b)))
				}
				walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, itemMap, depth+1, shouldStop, onNode)
			}
		}
	}
	if prefixItems, ok := node["prefixItems"].([]any); ok {
		var idxScratch [24]byte
		for i, item := range prefixItems {
			if (ctx != nil && ctx.Err() != nil) || (shouldStop != nil && shouldStop()) {
				return
			}
			if itemMap, ok := item.(map[string]any); ok {
				var childBuf []byte
				if includeLabel {
					b := append(idxScratch[:0], '[')
					b = strconv.AppendInt(b, int64(i), 10)
					b = append(b, ']')
					childBuf = appendCappedUTF8Bytes(labelBuf[:baseLen], unsafe.String(unsafe.SliceData(b), len(b)))
				}
				walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, itemMap, depth+1, shouldStop, onNode)
			}
		}
	}
	if addProps, ok := node["additionalProperties"].(map[string]any); ok {
		var childBuf []byte
		if includeLabel {
			childBuf = appendCappedUTF8Bytes(labelBuf[:baseLen], ".*")
		}
		walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, addProps, depth+1, shouldStop, onNode)
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := node[keyword].([]any); ok {
			var idxScratch [32]byte
			for i, v := range variants {
				if (ctx != nil && ctx.Err() != nil) || (shouldStop != nil && shouldStop()) {
					return
				}
				if vMap, ok := v.(map[string]any); ok {
					var childBuf []byte
					if includeLabel {
						b := append(idxScratch[:0], '.')
						b = append(b, keyword...)
						b = append(b, '[')
						b = strconv.AppendInt(b, int64(i), 10)
						b = append(b, ']')
						childBuf = appendCappedUTF8Bytes(labelBuf[:baseLen], unsafe.String(unsafe.SliceData(b), len(b)))
					}
					walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, vMap, depth+1, shouldStop, onNode)
				}
			}
		}
	}
	for _, defsKey := range []string{"patternProperties", "dependentSchemas", "dependencies", "$defs", "definitions"} {
		if defs, ok := node[defsKey].(map[string]any); ok {
			for defName, defVal := range defs {
				if (ctx != nil && ctx.Err() != nil) || (shouldStop != nil && shouldStop()) {
					return
				}
				if defMap, ok := defVal.(map[string]any); ok {
					var childBuf []byte
					if includeLabel {
						childBuf = appendCappedUTF8Bytes(appendCappedUTF8Bytes(appendCappedUTF8Bytes(appendCappedUTF8Bytes(labelBuf[:baseLen], "."), defsKey), "."), defName)
					}
					walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, defMap, depth+1, shouldStop, onNode)
				}
			}
		}
	}
	for _, childKey := range schemaSingleChildKeywords {
		if childMap, ok := node[childKey].(map[string]any); ok {
			if (ctx != nil && ctx.Err() != nil) || (shouldStop != nil && shouldStop()) {
				return
			}
			var childBuf []byte
			if includeLabel {
				childBuf = appendCappedUTF8Bytes(appendCappedUTF8Bytes(labelBuf[:baseLen], "."), childKey)
			}
			walkSchemaDescriptionNodesBuf(ctx, childBuf, includeLabel, childMap, depth+1, shouldStop, onNode)
		}
	}
}

func collectSchemaBlocksDepthWithMinRunes(ctx context.Context, toolLabel string, node map[string]any, encoding string, minRunes, depth int, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	effectiveMinRunes := minRunes
	if effectiveMinRunes <= 0 {
		effectiveMinRunes = snapshotProxyPolicy().MinRunes
	}
	walkSchemaDescriptionNodes(ctx, toolLabel, true, node, depth, func() bool {
		return len(*blocks) >= maxProxyCollectedBlocks
	}, func(label []byte, m map[string]any) {
		desc, ok := m["description"].(string)
		if !ok {
			return
		}
		if len(*blocks) >= maxProxyCollectedBlocks || !hasAtLeastRunes(strings.TrimSpace(desc), effectiveMinRunes) {
			t := countProxyTokensContext(ctx, desc, encoding)
			*estOrig += t
			*estComp += t
			return
		}
		target := m
		appendProxyTextBlockWithMinRunesContext(ctx, blocks, string(label), desc, encoding, effectiveMinRunes, nil, func(v string) { target["description"] = v }, estOrig, estComp)
	})
}

var (
	jsonNullBytes  = []byte("null")
	jsonFalseBytes = []byte("false")
)

func hasCacheControl(m map[string]any) bool {
	if m == nil {
		return false
	}
	v, ok := m["cache_control"]
	if !ok || v == nil {
		return false
	}
	switch cc := v.(type) {
	case bool:
		return cc
	case string:
		return strings.TrimSpace(cc) != ""
	case map[string]any:
		return len(cc) > 0
	case []any:
		return len(cc) > 0
	case json.RawMessage:
		trimmed := bytes.TrimSpace(cc)
		if len(trimmed) == 0 || bytes.Equal(trimmed, jsonNullBytes) || bytes.Equal(trimmed, jsonFalseBytes) {
			return false
		}
		if len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' {
			return len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) > 0
		}
		if len(trimmed) >= 2 && trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']' {
			return len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) > 0
		}
		if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			if decoded, ok := decodeJSONStringToken(trimmed); ok {
				return strings.TrimSpace(decoded) != ""
			}
		}
		return true
	default:
		return true
	}
}

func toolHasCacheControl(item map[string]any) bool {
	if item == nil {
		return false
	}
	if hasCacheControl(item) {
		return true
	}
	if fnMap, ok := item["function"].(map[string]any); ok && hasCacheControl(fnMap) {
		return true
	}
	for _, declKey := range functionDeclListKeys {
		if decls, ok := item[declKey].([]any); ok {
			for _, rawDecl := range decls {
				if declMap, ok := rawDecl.(map[string]any); ok && hasCacheControl(declMap) {
					return true
				}
			}
		}
	}
	return false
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
	if tools, ok := msgMap["tools"].([]any); ok {
		for _, rawTool := range tools {
			if toolMap, ok := rawTool.(map[string]any); ok && toolHasCacheControl(toolMap) {
				return true
			}
		}
	}
	return false
}

var (
	openAIFunctionSchemaKeys  = []string{"parameters"}
	topLevelToolSchemaKeys    = []string{"input_schema", "inputSchema", "parameters", "parametersJsonSchema", "parameters_json_schema"}
	functionDeclListKeys      = []string{"functionDeclarations", "function_declarations"}
	functionDeclSchemaKeys    = []string{"parameters", "parametersJsonSchema", "parameters_json_schema"}
	schemaSingleChildKeywords = []string{
		"not", "if", "then", "else", "contains", "propertyNames",
		"additionalItems", "unevaluatedProperties", "unevaluatedItems", "contentSchema",
	}
	schemaDefBucketKeys = []string{"$defs", "definitions"}
)

func toolLabelForHolder(holder map[string]any) string {
	name, _ := holder["name"].(string)
	if name == "" {
		name = "unknown"
	}
	return appendToolLabelSegment("tool:", name)
}

// walkSingleTool traverses OpenAI Chat (`function`), OpenAI Responses / Anthropic flat tools,
// and Gemini (`functionDeclarations` / `function_declarations`) uniformly. Returning true from
// onDesc or onSchema stops traversal early.
func walkSingleTool(rawTool any, includeLabels bool, onDesc func(label string, holder map[string]any) bool, onSchema func(label string, schema map[string]any) bool) bool {
	toolMap, ok := rawTool.(map[string]any)
	if !ok {
		return false
	}
	if fnMap, ok := toolMap["function"].(map[string]any); ok {
		lbl := ""
		if includeLabels {
			lbl = toolLabelForHolder(fnMap)
		}
		if onDesc != nil {
			if _, ok := fnMap["description"].(string); ok && onDesc(lbl, fnMap) {
				return true
			}
		}
		if onSchema != nil {
			if params, ok := fnMap["parameters"].(map[string]any); ok && onSchema(lbl, params) {
				return true
			}
		}
		return false
	}
	lbl := ""
	if includeLabels {
		lbl = toolLabelForHolder(toolMap)
	}
	if onDesc != nil {
		if _, ok := toolMap["description"].(string); ok && onDesc(lbl, toolMap) {
			return true
		}
	}
	if onSchema != nil {
		for _, schemaKey := range topLevelToolSchemaKeys {
			if schema, ok := toolMap[schemaKey].(map[string]any); ok && onSchema(lbl, schema) {
				return true
			}
		}
	}
	for _, declKey := range functionDeclListKeys {
		if decls, ok := toolMap[declKey].([]any); ok {
			for _, rawDecl := range decls {
				declMap, ok := rawDecl.(map[string]any)
				if !ok {
					continue
				}
				declLbl := ""
				if includeLabels {
					declLbl = toolLabelForHolder(declMap)
				}
				if onDesc != nil {
					if _, ok := declMap["description"].(string); ok && onDesc(declLbl, declMap) {
						return true
					}
				}
				if onSchema != nil {
					for _, schemaKey := range functionDeclSchemaKeys {
						if params, ok := declMap[schemaKey].(map[string]any); ok && onSchema(declLbl, params) {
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
	walkSchemaDescriptionNodes(ctx, "", false, node, depth, nil, func(_ []byte, m map[string]any) {
		if desc, ok := m["description"].(string); ok {
			t := countProxyTokensContext(ctx, desc, encoding)
			*estOrig += t
			*estComp += t
		}
	})
}

func estimateSingleToolDescriptionsTokens(ctx context.Context, rawTool any, encoding string, estOrig, estComp *int) {
	walkSingleTool(rawTool, false, func(_ string, holder map[string]any) bool {
		if ctx != nil && ctx.Err() != nil {
			return true
		}
		if desc, ok := holder["description"].(string); ok {
			t := countProxyTokensContext(ctx, desc, encoding)
			*estOrig += t
			*estComp += t
		}
		return false
	}, func(_ string, schema map[string]any) bool {
		if ctx != nil && ctx.Err() != nil {
			return true
		}
		estimateSchemaDescriptionTokensWithContext(ctx, schema, encoding, 0, estOrig, estComp)
		return ctx != nil && ctx.Err() != nil
	})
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
		estimateSingleToolDescriptionsTokens(ctx, item, encoding, estOrig, estComp)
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
			if toolMap, ok := item.(map[string]any); ok && toolHasCacheControl(toolMap) {
				lastCachedIdx = i
			}
		}
	}
	stopped := func() bool {
		return len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil)
	}
	for i, item := range tools {
		if stopped() {
			break
		}
		if i <= lastCachedIdx {
			estimateSingleToolDescriptionsTokens(ctx, item, encoding, estOrig, estComp)
			continue
		}
		walkSingleTool(item, true, func(label string, holder map[string]any) bool {
			if stopped() {
				return true
			}
			if desc, ok := holder["description"].(string); ok {
				target := holder
				prevLen := len(*blocks)
				appendProxyTextBlockWithMinRunesContext(ctx, blocks, label, desc, encoding, minRunes, nil, func(v string) { target["description"] = v }, estOrig, estComp)
				if tm, ok := item.(map[string]any); ok && len(*blocks) > prevLen {
					if fnMap, ok := tm["function"].(map[string]any); ok && reflect.ValueOf(fnMap).Pointer() == reflect.ValueOf(holder).Pointer() {
						setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("tools"), jsonIdxStep(i), jsonKeyStep("function"), jsonKeyStep("description"))
					} else if reflect.ValueOf(tm).Pointer() == reflect.ValueOf(holder).Pointer() {
						setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("tools"), jsonIdxStep(i), jsonKeyStep("description"))
					}
				}
			}
			return stopped()
		}, func(label string, schema map[string]any) bool {
			if stopped() {
				return true
			}
			collectSchemaBlocksDepthWithMinRunes(ctx, label, schema, encoding, minRunes, 0, blocks, estOrig, estComp)
			return stopped()
		})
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
		if toolMap, ok := item.(map[string]any); ok && toolHasCacheControl(toolMap) {
			lastCachedIdx = i
		}
	}
	return lastCachedIdx
}

func isToolHolderStrict(holder map[string]any) bool {
	if holder == nil {
		return false
	}
	v, ok := holder["strict"].(bool)
	return ok && v
}

func visitSingleToolSchemas(rawTool any, stopOnFirst bool, fn func(map[string]any) bool) bool {
	return visitSingleToolSchemasWithStrict(rawTool, stopOnFirst, func(schema map[string]any, _ bool) bool {
		return fn(schema)
	})
}

func visitSingleToolSchemasWithStrict(rawTool any, stopOnFirst bool, fn func(map[string]any, bool) bool) bool {
	toolMap, ok := rawTool.(map[string]any)
	if !ok {
		return false
	}
	outerStrict := isToolHolderStrict(toolMap)
	matched := false
	if fnMap, ok := toolMap["function"].(map[string]any); ok {
		strict := outerStrict || isToolHolderStrict(fnMap)
		if params, ok := fnMap["parameters"].(map[string]any); ok && params != nil {
			if fn(params, strict) {
				return true
			}
		}
		return false
	}
	for _, schemaKey := range topLevelToolSchemaKeys {
		if schema, ok := toolMap[schemaKey].(map[string]any); ok && schema != nil {
			if fn(schema, outerStrict) {
				matched = true
				if stopOnFirst {
					return true
				}
			}
		}
	}
	for _, declKey := range functionDeclListKeys {
		if decls, ok := toolMap[declKey].([]any); ok {
			for _, rawDecl := range decls {
				declMap, ok := rawDecl.(map[string]any)
				if !ok {
					continue
				}
				declStrict := outerStrict || isToolHolderStrict(declMap)
				for _, schemaKey := range functionDeclSchemaKeys {
					if params, ok := declMap[schemaKey].(map[string]any); ok && params != nil {
						if fn(params, declStrict) {
							matched = true
							if stopOnFirst {
								return true
							}
						}
					}
				}
			}
		}
	}
	return matched
}

func visitToolsListSchemas(tools []any, skipCacheControl, stopOnFirst bool, fn func(map[string]any) bool) bool {
	return visitToolsListSchemasWithStrict(tools, skipCacheControl, stopOnFirst, func(schema map[string]any, _ bool) bool {
		return fn(schema)
	})
}

func visitToolsListSchemasWithStrict(tools []any, skipCacheControl, stopOnFirst bool, fn func(map[string]any, bool) bool) bool {
	startIdx := 0
	if skipCacheControl {
		startIdx = lastCachedToolIndex(tools) + 1
	}
	matched := false
	for i := startIdx; i < len(tools); i++ {
		if visitSingleToolSchemasWithStrict(tools[i], stopOnFirst, fn) {
			if stopOnFirst {
				return true
			}
			matched = true
		}
	}
	return matched
}

func visitSingleToolTopLevelDescriptions(rawTool any, stopOnFirst, mutate bool) bool {
	matched := false
	if walkSingleTool(rawTool, false, func(_ string, holder map[string]any) bool {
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
	}, nil) {
		return true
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

func ensureClonedSchemaMap(orig, cloned map[string]any) map[string]any {
	if cloned != nil {
		return cloned
	}
	out := make(map[string]any, len(orig))
	for k, v := range orig {
		out[k] = v
	}
	return out
}

func unescapeJSONPointerSegment(seg string) string {
	if !strings.ContainsRune(seg, '~') {
		return seg
	}
	seg = strings.ReplaceAll(seg, "~1", "/")
	return strings.ReplaceAll(seg, "~0", "~")
}

type parsedSchemaRefKind uint8

const (
	schemaRefNone parsedSchemaRefKind = iota
	schemaRefRootSelf
	schemaRefDef
	schemaRefAnchor
	schemaRefOtherLocal
	schemaRefExternalOrRelative
	schemaRefUnsafe
)

func parseSchemaRef(ref string) (kind parsedSchemaRefKind, bucket, defName, anchor string) {
	if ref == "" {
		return schemaRefUnsafe, "", "", ""
	}
	if !strings.HasPrefix(ref, "#") {
		return schemaRefExternalOrRelative, "", "", ""
	}
	if ref == "#" {
		return schemaRefRootSelf, "", "", ""
	}
	// RFC 6901 §6: URI percent-decode the fragment ONCE before JSON Pointer '/' splitting
	// and ~1/~0 unescaping (fail-closed on any malformed '%' escape).
	frag := ref[1:]
	if strings.ContainsRune(frag, '%') {
		unescaped, err := url.PathUnescape(frag)
		if err != nil {
			return schemaRefUnsafe, "", "", ""
		}
		frag = unescaped
	}
	if frag == "" {
		return schemaRefUnsafe, "", "", ""
	}
	if strings.HasPrefix(frag, "/") {
		rest := frag[1:]
		var seg0Raw, seg1Raw string
		hasSeg1 := false
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			seg0Raw = rest[:slash]
			tail := rest[slash+1:]
			hasSeg1 = true
			if slash2 := strings.IndexByte(tail, '/'); slash2 >= 0 {
				seg1Raw = tail[:slash2]
			} else {
				seg1Raw = tail
			}
		} else {
			seg0Raw = rest
		}
		seg0 := unescapeJSONPointerSegment(seg0Raw)
		for _, b := range schemaDefBucketKeys {
			if seg0 == b {
				if !hasSeg1 {
					return schemaRefUnsafe, "", "", ""
				}
				return schemaRefDef, b, unescapeJSONPointerSegment(seg1Raw), ""
			}
		}
		return schemaRefOtherLocal, "", "", ""
	}
	if strings.ContainsRune(frag, '/') {
		return schemaRefUnsafe, "", "", ""
	}
	return schemaRefAnchor, "", "", frag
}

func parseLocalSchemaRef(ref string) (bucket, defName, anchor string) {
	kind, b, name, anc := parseSchemaRef(ref)
	switch kind {
	case schemaRefDef:
		return b, name, ""
	case schemaRefAnchor:
		return "", "", anc
	default:
		return "", "", ""
	}
}

func hasDynamicOrRecursiveSchemaKeyword(node map[string]any) bool {
	if _, ok := node["$dynamicRef"]; ok {
		return true
	}
	if _, ok := node["$recursiveRef"]; ok {
		return true
	}
	if _, ok := node["$dynamicAnchor"]; ok {
		return true
	}
	if _, ok := node["$recursiveAnchor"]; ok {
		return true
	}
	return false
}

func forEachChildSubschema(node map[string]any, depth int, skipRootDefs bool, fn func(child map[string]any) bool) (hasOpaqueRaw bool) {
	for _, mapKey := range schemaChildMapKeys {
		if skipRootDefs && depth == 0 && (mapKey == "$defs" || mapKey == "definitions") {
			continue
		}
		switch m := node[mapKey].(type) {
		case map[string]any:
			for _, rawChild := range m {
				switch child := rawChild.(type) {
				case map[string]any:
					if !fn(child) {
						return hasOpaqueRaw
					}
				case json.RawMessage:
					hasOpaqueRaw = true
				}
			}
		case json.RawMessage:
			hasOpaqueRaw = true
		}
	}
	switch deps := node["dependencies"].(type) {
	case map[string]any:
		for _, rawChild := range deps {
			switch child := rawChild.(type) {
			case map[string]any:
				if !fn(child) {
					return hasOpaqueRaw
				}
			case json.RawMessage:
				hasOpaqueRaw = true
			}
		}
	case json.RawMessage:
		hasOpaqueRaw = true
	}
	switch comp := node["components"].(type) {
	case map[string]any:
		switch schemas := comp["schemas"].(type) {
		case map[string]any:
			for _, rawChild := range schemas {
				switch child := rawChild.(type) {
				case map[string]any:
					if !fn(child) {
						return hasOpaqueRaw
					}
				case json.RawMessage:
					hasOpaqueRaw = true
				}
			}
		case json.RawMessage:
			hasOpaqueRaw = true
		}
	case json.RawMessage:
		hasOpaqueRaw = true
	}
	switch items := node["items"].(type) {
	case map[string]any:
		if !fn(items) {
			return hasOpaqueRaw
		}
	case []any:
		for _, rawItem := range items {
			switch itemMap := rawItem.(type) {
			case map[string]any:
				if !fn(itemMap) {
					return hasOpaqueRaw
				}
			case json.RawMessage:
				hasOpaqueRaw = true
			}
		}
	case json.RawMessage:
		hasOpaqueRaw = true
	}
	switch addl := node["additionalProperties"].(type) {
	case map[string]any:
		if !fn(addl) {
			return hasOpaqueRaw
		}
	case json.RawMessage:
		hasOpaqueRaw = true
	}
	for _, singleKey := range schemaSingleChildKeywords {
		switch child := node[singleKey].(type) {
		case map[string]any:
			if !fn(child) {
				return hasOpaqueRaw
			}
		case json.RawMessage:
			hasOpaqueRaw = true
		}
	}
	for _, listKey := range schemaChildListKeys {
		switch list := node[listKey].(type) {
		case []any:
			for _, rawItem := range list {
				switch itemMap := rawItem.(type) {
				case map[string]any:
					if !fn(itemMap) {
						return hasOpaqueRaw
					}
				case json.RawMessage:
					hasOpaqueRaw = true
				}
			}
		case json.RawMessage:
			hasOpaqueRaw = true
		}
	}
	return hasOpaqueRaw
}

func schemaNeedsReachabilityScan(node map[string]any, depth int) (hasDefs, hasAnchor, hasRootID, overflow bool) {
	if node == nil {
		return false, false, false, false
	}
	if depth > maxSchemaTraversalDepth {
		return false, false, false, true
	}
	if depth == 0 {
		for _, k := range schemaDefBucketKeys {
			switch m := node[k].(type) {
			case map[string]any:
				if len(m) > 0 {
					hasDefs = true
				}
			case json.RawMessage:
				overflow = true
			}
		}
		if _, ok := node["$id"]; ok {
			hasRootID = true
		}
	}
	if _, ok := node["$anchor"]; ok {
		hasAnchor = true
	}
	if overflow {
		return hasDefs, hasAnchor, hasRootID, true
	}
	if forEachChildSubschema(node, depth, false, func(child map[string]any) bool {
		_, a, _, ov := schemaNeedsReachabilityScan(child, depth+1)
		if ov {
			overflow = true
			return false
		}
		if a {
			hasAnchor = true
		}
		return true
	}) {
		overflow = true
	}
	return hasDefs, hasAnchor, hasRootID, overflow
}

type schemaReachability struct {
	usedDefs        map[string]map[string]struct{}
	usedAnchors     map[string]struct{}
	skipDefsGC      bool
	skipAnchorPrune bool
	skipRootIDPrune bool
}

func computeSchemaReachability(root map[string]any) *schemaReachability {
	hasDefs, hasAnchor, hasRootID, overflow := schemaNeedsReachabilityScan(root, 0)
	if !hasDefs && !hasAnchor && !hasRootID && !overflow {
		return nil
	}
	r := &schemaReachability{}
	if overflow {
		r.skipDefsGC = true
		r.skipAnchorPrune = true
		r.skipRootIDPrune = true
		return r
	}
	if hasDefs {
		r.usedDefs = make(map[string]map[string]struct{}, 2)
	}
	if hasAnchor {
		r.usedAnchors = make(map[string]struct{})
	}
	type defRef struct {
		bucket string
		name   string
	}
	var anchorOwners map[string]defRef
	defsHasExternalRef := false
	if hasDefs {
		var scanDefMeta func(n map[string]any, d int, owner defRef)
		scanDefMeta = func(n map[string]any, d int, owner defRef) {
			if n == nil {
				return
			}
			if d > maxSchemaTraversalDepth {
				r.skipDefsGC = true
				r.skipAnchorPrune = true
				r.skipRootIDPrune = true
				return
			}
			if _, hasID := n["$id"]; hasID {
				// Nested $id inside $defs changes URI base and can be referenced via relative $ref.
				r.skipDefsGC = true
				r.skipRootIDPrune = true
			}
			if hasDynamicOrRecursiveSchemaKeyword(n) {
				r.skipDefsGC = true
				r.skipAnchorPrune = true
				r.skipRootIDPrune = true
			}
			if rawRef, hasRef := n["$ref"]; hasRef {
				if refStr, ok := rawRef.(string); !ok {
					defsHasExternalRef = true
				} else if kind, _, _, _ := parseSchemaRef(refStr); kind == schemaRefExternalOrRelative || kind == schemaRefUnsafe {
					defsHasExternalRef = true
				}
			}
			if rawAnc, hasAnc := n["$anchor"]; hasAnc {
				anc, ok := rawAnc.(string)
				if !ok || anc == "" {
					r.skipDefsGC = true
					r.skipAnchorPrune = true
				} else {
					if anchorOwners == nil {
						anchorOwners = make(map[string]defRef)
					}
					if prev, dup := anchorOwners[anc]; dup && (prev.bucket != owner.bucket || prev.name != owner.name) {
						r.skipDefsGC = true
						r.skipAnchorPrune = true
					} else {
						anchorOwners[anc] = owner
					}
				}
			}
			if forEachChildSubschema(n, d, false, func(child map[string]any) bool {
				scanDefMeta(child, d+1, owner)
				return true
			}) {
				r.skipDefsGC = true
				r.skipAnchorPrune = true
				r.skipRootIDPrune = true
			}
		}
		for _, bucket := range schemaDefBucketKeys {
			if defs, ok := root[bucket].(map[string]any); ok {
				for defName, rawDef := range defs {
					switch defMap := rawDef.(type) {
					case map[string]any:
						scanDefMeta(defMap, 1, defRef{bucket: bucket, name: defName})
					case json.RawMessage:
						r.skipDefsGC = true
						r.skipAnchorPrune = true
						r.skipRootIDPrune = true
					}
				}
			}
		}
	}

	var worklist []defRef
	enqueue := func(bucket, name string) {
		if !hasDefs {
			return
		}
		defs, ok := root[bucket].(map[string]any)
		if !ok {
			return
		}
		if _, exists := defs[name]; !exists {
			return
		}
		seen := r.usedDefs[bucket]
		if seen == nil {
			seen = make(map[string]struct{})
			r.usedDefs[bucket] = seen
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		worklist = append(worklist, defRef{bucket: bucket, name: name})
	}

	var nonDefAnchors map[string]struct{}
	var referencedAnchors []string
	recordAnchor := func(anchor string) {
		if r.usedAnchors == nil {
			r.usedAnchors = make(map[string]struct{})
		}
		r.usedAnchors[anchor] = struct{}{}
		referencedAnchors = append(referencedAnchors, anchor)
		if owner, ok := anchorOwners[anchor]; ok {
			enqueue(owner.bucket, owner.name)
		}
	}

	handleRef := func(rawRef any) {
		ref, ok := rawRef.(string)
		if !ok {
			r.skipDefsGC = true
			r.skipAnchorPrune = true
			r.skipRootIDPrune = true
			return
		}
		kind, b, name, anc := parseSchemaRef(ref)
		switch kind {
		case schemaRefDef:
			enqueue(b, name)
		case schemaRefAnchor:
			recordAnchor(anc)
		case schemaRefExternalOrRelative:
			// Relative or external $ref may resolve against root $id or target $defs via $id.
			r.skipRootIDPrune = true
			r.skipDefsGC = true
		case schemaRefUnsafe:
			r.skipDefsGC = true
			r.skipAnchorPrune = true
			r.skipRootIDPrune = true
		}
	}

	var scanRefs func(node map[string]any, depth int, skipRootDefs bool)
	scanRefs = func(node map[string]any, depth int, skipRootDefs bool) {
		if node == nil {
			return
		}
		if depth > maxSchemaTraversalDepth {
			r.skipDefsGC = true
			r.skipAnchorPrune = true
			r.skipRootIDPrune = true
			return
		}
		if depth > 0 {
			if _, hasID := node["$id"]; hasID {
				r.skipDefsGC = true
				r.skipRootIDPrune = true
			}
		}
		if hasDynamicOrRecursiveSchemaKeyword(node) {
			r.skipDefsGC = true
			r.skipAnchorPrune = true
			r.skipRootIDPrune = true
		}
		if skipRootDefs {
			if rawAnc, hasAnc := node["$anchor"]; hasAnc {
				if anc, ok := rawAnc.(string); ok && anc != "" {
					if nonDefAnchors == nil {
						nonDefAnchors = make(map[string]struct{})
					}
					nonDefAnchors[anc] = struct{}{}
				}
			}
		}
		if rawRef, hasRef := node["$ref"]; hasRef {
			handleRef(rawRef)
		}
		if disc, ok := node["discriminator"].(map[string]any); ok {
			if mapping, ok := disc["mapping"].(map[string]any); ok {
				for _, rawVal := range mapping {
					handleRef(rawVal)
				}
			}
		}
		if forEachChildSubschema(node, depth, skipRootDefs, func(child map[string]any) bool {
			scanRefs(child, depth+1, skipRootDefs)
			return true
		}) {
			r.skipDefsGC = true
			r.skipAnchorPrune = true
			r.skipRootIDPrune = true
		}
	}

	scanRefs(root, 0, true)
	for len(worklist) > 0 {
		item := worklist[0]
		worklist = worklist[1:]
		if defs, ok := root[item.bucket].(map[string]any); ok {
			if defMap, ok := defs[item.name].(map[string]any); ok {
				scanRefs(defMap, 1, false)
			}
		}
	}

	for _, anc := range referencedAnchors {
		if _, inDefs := anchorOwners[anc]; inDefs {
			continue
		}
		if _, inNonDefs := nonDefAnchors[anc]; inNonDefs {
			continue
		}
		// Anchor target could not be safely resolved -> fail-closed.
		r.skipDefsGC = true
		r.skipAnchorPrune = true
	}
	if r.skipDefsGC && defsHasExternalRef {
		r.skipRootIDPrune = true
	}
	return r
}

func isPrunableSchemaID(node map[string]any, depth int, reach *schemaReachability) bool {
	if depth != 0 {
		return false
	}
	if _, ok := node["$id"]; !ok {
		return false
	}
	if reach != nil && reach.skipRootIDPrune {
		return false
	}
	return true
}

func isNullableSchemaNode(node map[string]any) bool {
	if v, ok := node["nullable"].(bool); ok && v {
		return true
	}
	if t, ok := node["type"].(string); ok && t == "null" {
		return true
	}
	if types, ok := node["type"].([]any); ok {
		for _, item := range types {
			if s, ok := item.(string); ok && s == "null" {
				return true
			}
		}
	}
	for _, comb := range []string{"anyOf", "oneOf"} {
		if branches, ok := node[comb].([]any); ok {
			for _, raw := range branches {
				if bm, ok := raw.(map[string]any); ok {
					if t, ok := bm["type"].(string); ok && t == "null" {
						return true
					}
				}
			}
		}
	}
	return false
}

func isPrunableAnchor(node map[string]any, reach *schemaReachability) bool {
	raw, ok := node["$anchor"]
	if !ok {
		return false
	}
	if reach == nil || reach.skipAnchorPrune {
		return false
	}
	if s, ok := raw.(string); ok {
		if s == "" {
			return true
		}
		_, used := reach.usedAnchors[s]
		return !used
	}
	return false
}

func tokenizeSchemaIdent(s string) ([]string, bool) {
	runes := []rune(s)
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, string(cur))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		if r == '_' || r == '-' || unicode.IsSpace(r) {
			flush()
			continue
		}
		isLetter := unicode.IsLetter(r)
		isDigit := unicode.IsDigit(r)
		if !isLetter && !isDigit {
			return nil, false
		}
		if len(cur) > 0 {
			prev := runes[i-1]
			prevLower := unicode.IsLower(prev)
			prevUpper := unicode.IsUpper(prev)
			prevDigit := unicode.IsDigit(prev)
			currUpper := unicode.IsUpper(r)
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if (prevLower && currUpper) ||
				(prevUpper && currUpper && nextLower) ||
				(prevDigit && isLetter) ||
				(!prevDigit && isDigit) {
				flush()
			}
		}
		cur = append(cur, unicode.ToLower(r))
	}
	flush()
	if len(tokens) == 0 {
		return nil, false
	}
	return tokens, true
}

func isRedundantPropertyTitle(propKey, title string) bool {
	trimmedKey := strings.TrimSpace(propKey)
	trimmedTitle := strings.TrimSpace(title)
	if trimmedKey == "" || trimmedTitle == "" {
		return false
	}
	if strings.EqualFold(trimmedKey, trimmedTitle) {
		return true
	}
	keyTokens, okKey := tokenizeSchemaIdent(trimmedKey)
	if !okKey {
		return false
	}
	titleTokens, okTitle := tokenizeSchemaIdent(trimmedTitle)
	if !okTitle || len(keyTokens) != len(titleTokens) {
		return false
	}
	for i := range keyTokens {
		if keyTokens[i] != titleTokens[i] {
			return false
		}
	}
	return true
}

func isPrunableSchemaTitle(title, propKey string) bool {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return true
	}
	if propKey == "" {
		return false
	}
	return isRedundantPropertyTitle(propKey, trimmed)
}

func pruneJSONSchemaCOW(node map[string]any, depth int, compactDescs bool) (map[string]any, bool) {
	return pruneJSONSchemaCOWWithStrict(node, depth, compactDescs, false)
}

func pruneJSONSchemaCOWWithStrict(node map[string]any, depth int, compactDescs, strict bool) (map[string]any, bool) {
	var reach *schemaReachability
	if depth == 0 {
		reach = computeSchemaReachability(node)
	}
	return pruneJSONSchemaCOWWithReach(node, depth, compactDescs, strict, "", reach)
}

func pruneJSONSchemaCOWWithReach(node map[string]any, depth int, compactDescs, strict bool, propKey string, reach *schemaReachability) (map[string]any, bool) {
	if node == nil || depth > maxSchemaTraversalDepth {
		return node, false
	}
	if isToolHolderStrict(node) {
		strict = true
	}
	var cloned map[string]any
	if desc, ok := node["description"].(string); ok {
		if strings.TrimSpace(desc) == "" {
			cloned = ensureClonedSchemaMap(node, cloned)
			delete(cloned, "description")
		} else if compactDescs {
			if trimmed, changed := localCompactToolDescription(desc); changed {
				cloned = ensureClonedSchemaMap(node, cloned)
				cloned["description"] = trimmed
			}
		}
	}
	if ex, ok := node["examples"].([]any); ok && len(ex) == 0 {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "examples")
	}
	if enumSlice, ok := node["enum"].([]any); ok && len(enumSlice) == 0 {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "enum")
	}
	if defVal, ok := node["default"]; ok && defVal == nil && !isNullableSchemaNode(node) {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "default")
	}
	if title, ok := node["title"].(string); ok && isPrunableSchemaTitle(title, propKey) {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "title")
	}
	if format, ok := node["format"].(string); ok && strings.TrimSpace(format) == "" {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "format")
	}
	if !strict {
		if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
			cloned = ensureClonedSchemaMap(node, cloned)
			delete(cloned, "required")
		}
	}
	if allOf, ok := node["allOf"].([]any); ok && len(allOf) == 0 {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "allOf")
	}
	for _, boolKey := range prunableFalseBoolSchemaKeys {
		if v, ok := node[boolKey].(bool); ok && !v {
			cloned = ensureClonedSchemaMap(node, cloned)
			delete(cloned, boolKey)
		}
	}
	for _, intKey := range prunableZeroIntSchemaKeys {
		if isJSONZeroInt(node[intKey]) {
			cloned = ensureClonedSchemaMap(node, cloned)
			delete(cloned, intKey)
		}
	}
	for _, mapKey := range prunableEmptyMapSchemaKeys {
		if m, ok := node[mapKey].(map[string]any); ok && len(m) == 0 {
			cloned = ensureClonedSchemaMap(node, cloned)
			delete(cloned, mapKey)
		}
	}
	if comment, ok := node["$comment"].(string); ok && strings.TrimSpace(comment) == "" {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "$comment")
	}
	if isPrunableSchemaID(node, depth, reach) {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "$id")
	}
	if isPrunableAnchor(node, reach) {
		cloned = ensureClonedSchemaMap(node, cloned)
		delete(cloned, "$anchor")
	}
	for k := range node {
		if strings.HasPrefix(k, "x-") {
			cloned = ensureClonedSchemaMap(node, cloned)
			delete(cloned, k)
		}
	}

	for _, mapKey := range schemaChildMapKeys {
		if m, ok := node[mapKey].(map[string]any); ok && len(m) > 0 {
			isRootDefBucket := depth == 0 && (mapKey == "$defs" || mapKey == "definitions") && reach != nil && !reach.skipDefsGC
			var usedBucket map[string]struct{}
			if isRootDefBucket {
				usedBucket = reach.usedDefs[mapKey]
			}
			var clonedM map[string]any
			for k, rawChild := range m {
				if isRootDefBucket {
					if _, used := usedBucket[k]; !used {
						clonedM = ensureClonedSchemaMap(m, clonedM)
						delete(clonedM, k)
						continue
					}
				}
				if child, ok := rawChild.(map[string]any); ok {
					childPropKey := ""
					if mapKey == "properties" {
						childPropKey = k
					}
					if nextChild, ch := pruneJSONSchemaCOWWithReach(child, depth+1, compactDescs, strict, childPropKey, reach); ch {
						clonedM = ensureClonedSchemaMap(m, clonedM)
						clonedM[k] = nextChild
					}
				}
			}
			if clonedM != nil {
				cloned = ensureClonedSchemaMap(node, cloned)
				if isRootDefBucket && len(clonedM) == 0 {
					delete(cloned, mapKey)
				} else {
					cloned[mapKey] = clonedM
				}
			}
		}
	}
	if deps, ok := node["dependencies"].(map[string]any); ok && len(deps) > 0 {
		var clonedDeps map[string]any
		for k, rawChild := range deps {
			if child, ok := rawChild.(map[string]any); ok {
				if nextChild, ch := pruneJSONSchemaCOWWithReach(child, depth+1, compactDescs, strict, "", reach); ch {
					clonedDeps = ensureClonedSchemaMap(deps, clonedDeps)
					clonedDeps[k] = nextChild
				}
			}
		}
		if clonedDeps != nil {
			cloned = ensureClonedSchemaMap(node, cloned)
			cloned["dependencies"] = clonedDeps
		}
	}
	switch items := node["items"].(type) {
	case map[string]any:
		if nextItems, ch := pruneJSONSchemaCOWWithReach(items, depth+1, compactDescs, strict, "", reach); ch {
			cloned = ensureClonedSchemaMap(node, cloned)
			cloned["items"] = nextItems
		}
	case []any:
		if len(items) > 0 {
			var clonedItems []any
			for idx, rawItem := range items {
				if itemMap, ok := rawItem.(map[string]any); ok {
					if nextItem, ch := pruneJSONSchemaCOWWithReach(itemMap, depth+1, compactDescs, strict, "", reach); ch {
						if clonedItems == nil {
							clonedItems = make([]any, len(items))
							copy(clonedItems, items)
						}
						clonedItems[idx] = nextItem
					}
				}
			}
			if clonedItems != nil {
				cloned = ensureClonedSchemaMap(node, cloned)
				cloned["items"] = clonedItems
			}
		}
	}
	if addl, ok := node["additionalProperties"].(map[string]any); ok {
		if nextAddl, ch := pruneJSONSchemaCOWWithReach(addl, depth+1, compactDescs, strict, "", reach); ch {
			cloned = ensureClonedSchemaMap(node, cloned)
			cloned["additionalProperties"] = nextAddl
		}
	}
	for _, singleKey := range schemaSingleChildKeywords {
		if child, ok := node[singleKey].(map[string]any); ok {
			if nextChild, ch := pruneJSONSchemaCOWWithReach(child, depth+1, compactDescs, strict, "", reach); ch {
				cloned = ensureClonedSchemaMap(node, cloned)
				cloned[singleKey] = nextChild
			}
		}
	}
	for _, listKey := range schemaChildListKeys {
		if list, ok := node[listKey].([]any); ok && len(list) > 0 {
			var clonedList []any
			for idx, rawItem := range list {
				if itemMap, ok := rawItem.(map[string]any); ok {
					if nextItem, ch := pruneJSONSchemaCOWWithReach(itemMap, depth+1, compactDescs, strict, "", reach); ch {
						if clonedList == nil {
							clonedList = make([]any, len(list))
							copy(clonedList, list)
						}
						clonedList[idx] = nextItem
					}
				}
			}
			if clonedList != nil {
				cloned = ensureClonedSchemaMap(node, cloned)
				cloned[listKey] = clonedList
			}
		}
	}

	if cloned != nil {
		return cloned, true
	}
	return node, false
}

func pruneSingleToolHolderCOW(holder map[string]any, schemaKeys []string, compactDescs, strict bool) (map[string]any, bool) {
	var cloned map[string]any
	if compactDescs {
		if desc, ok := holder["description"].(string); ok {
			if trimmed, changed := localCompactToolDescription(desc); changed {
				cloned = ensureClonedSchemaMap(holder, cloned)
				cloned["description"] = trimmed
			}
		}
	}
	for _, schemaKey := range schemaKeys {
		if schema, ok := holder[schemaKey].(map[string]any); ok {
			if nextSchema, ch := pruneJSONSchemaCOWWithStrict(schema, 0, compactDescs, strict); ch {
				cloned = ensureClonedSchemaMap(holder, cloned)
				cloned[schemaKey] = nextSchema
			}
		}
	}
	if cloned != nil {
		return cloned, true
	}
	return holder, false
}

func pruneSingleToolCOW(rawTool any, compactDescs bool) (any, bool) {
	toolMap, ok := rawTool.(map[string]any)
	if !ok {
		return rawTool, false
	}
	outerStrict := isToolHolderStrict(toolMap)
	if fnMap, ok := toolMap["function"].(map[string]any); ok {
		nextFn, ch := pruneSingleToolHolderCOW(fnMap, openAIFunctionSchemaKeys, compactDescs, outerStrict || isToolHolderStrict(fnMap))
		if !ch {
			return rawTool, false
		}
		clonedTool := ensureClonedSchemaMap(toolMap, nil)
		clonedTool["function"] = nextFn
		return clonedTool, true
	}
	clonedTool, changed := pruneSingleToolHolderCOW(toolMap, topLevelToolSchemaKeys, compactDescs, outerStrict)
	if !changed {
		clonedTool = nil
	}
	for _, declKey := range functionDeclListKeys {
		if decls, ok := toolMap[declKey].([]any); ok {
			var clonedDecls []any
			for idx, rawDecl := range decls {
				declMap, ok := rawDecl.(map[string]any)
				if !ok {
					continue
				}
				if nextDecl, ch := pruneSingleToolHolderCOW(declMap, functionDeclSchemaKeys, compactDescs, outerStrict || isToolHolderStrict(declMap)); ch {
					if clonedDecls == nil {
						clonedDecls = make([]any, len(decls))
						copy(clonedDecls, decls)
					}
					clonedDecls[idx] = nextDecl
				}
			}
			if clonedDecls != nil {
				clonedTool = ensureClonedSchemaMap(toolMap, clonedTool)
				clonedTool[declKey] = clonedDecls
			}
		}
	}
	if clonedTool != nil {
		return clonedTool, true
	}
	return rawTool, false
}

func hasCollectedToolDescriptionBlocks(blocks []proxyTextBlock) bool {
	for _, b := range blocks {
		if strings.HasPrefix(b.role, "tool:") {
			return true
		}
	}
	return false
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

func hasPrunableProxySchemaNode(node map[string]any, depth int, compactDescs bool, reach *schemaReachability) bool {
	return hasPrunableProxySchemaNodeWithOptions(node, depth, compactDescs, false, "", reach)
}

func hasPrunableProxySchemaNodeWithOptions(node map[string]any, depth int, compactDescs, strict bool, propKey string, reach *schemaReachability) bool {
	if node == nil || depth > maxSchemaTraversalDepth {
		return false
	}
	if isToolHolderStrict(node) {
		strict = true
	}
	if desc, ok := node["description"].(string); ok {
		if strings.TrimSpace(desc) == "" {
			return true
		}
		if compactDescs {
			if _, changed := localCompactToolDescription(desc); changed {
				return true
			}
		}
	}
	if ex, ok := node["examples"].([]any); ok && len(ex) == 0 {
		return true
	}
	if enumSlice, ok := node["enum"].([]any); ok && len(enumSlice) == 0 {
		return true
	}
	if defVal, ok := node["default"]; ok && defVal == nil && !isNullableSchemaNode(node) {
		return true
	}
	if title, ok := node["title"].(string); ok && isPrunableSchemaTitle(title, propKey) {
		return true
	}
	if format, ok := node["format"].(string); ok && strings.TrimSpace(format) == "" {
		return true
	}
	if !strict {
		if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
			return true
		}
	}
	if allOf, ok := node["allOf"].([]any); ok && len(allOf) == 0 {
		return true
	}
	for _, boolKey := range prunableFalseBoolSchemaKeys {
		if v, ok := node[boolKey].(bool); ok && !v {
			return true
		}
	}
	for _, intKey := range prunableZeroIntSchemaKeys {
		if isJSONZeroInt(node[intKey]) {
			return true
		}
	}
	for _, mapKey := range prunableEmptyMapSchemaKeys {
		if m, ok := node[mapKey].(map[string]any); ok && len(m) == 0 {
			return true
		}
	}
	if comment, ok := node["$comment"].(string); ok && strings.TrimSpace(comment) == "" {
		return true
	}
	if isPrunableSchemaID(node, depth, reach) {
		return true
	}
	if isPrunableAnchor(node, reach) {
		return true
	}
	for k := range node {
		if strings.HasPrefix(k, "x-") {
			return true
		}
	}
	for _, mapKey := range schemaChildMapKeys {
		if m, ok := node[mapKey].(map[string]any); ok && len(m) > 0 {
			isRootDefBucket := depth == 0 && (mapKey == "$defs" || mapKey == "definitions") && reach != nil && !reach.skipDefsGC
			var usedBucket map[string]struct{}
			if isRootDefBucket {
				usedBucket = reach.usedDefs[mapKey]
			}
			for k, rawChild := range m {
				if isRootDefBucket {
					if _, used := usedBucket[k]; !used {
						return true
					}
				}
				childPropKey := ""
				if mapKey == "properties" {
					childPropKey = k
				}
				if child, ok := rawChild.(map[string]any); ok && hasPrunableProxySchemaNodeWithOptions(child, depth+1, compactDescs, strict, childPropKey, reach) {
					return true
				}
			}
		}
	}
	if deps, ok := node["dependencies"].(map[string]any); ok && len(deps) > 0 {
		for _, rawChild := range deps {
			if child, ok := rawChild.(map[string]any); ok && hasPrunableProxySchemaNodeWithOptions(child, depth+1, compactDescs, strict, "", reach) {
				return true
			}
		}
	}
	switch items := node["items"].(type) {
	case map[string]any:
		if hasPrunableProxySchemaNodeWithOptions(items, depth+1, compactDescs, strict, "", reach) {
			return true
		}
	case []any:
		for _, rawItem := range items {
			if itemMap, ok := rawItem.(map[string]any); ok && hasPrunableProxySchemaNodeWithOptions(itemMap, depth+1, compactDescs, strict, "", reach) {
				return true
			}
		}
	}
	if addl, ok := node["additionalProperties"].(map[string]any); ok && hasPrunableProxySchemaNodeWithOptions(addl, depth+1, compactDescs, strict, "", reach) {
		return true
	}
	for _, singleKey := range schemaSingleChildKeywords {
		if child, ok := node[singleKey].(map[string]any); ok && hasPrunableProxySchemaNodeWithOptions(child, depth+1, compactDescs, strict, "", reach) {
			return true
		}
	}
	for _, listKey := range schemaChildListKeys {
		if list, ok := node[listKey].([]any); ok {
			for _, rawItem := range list {
				if itemMap, ok := rawItem.(map[string]any); ok && hasPrunableProxySchemaNodeWithOptions(itemMap, depth+1, compactDescs, strict, "", reach) {
					return true
				}
			}
		}
	}
	return false
}

func hasPrunableToolsListSchemas(tools []any, skipCacheControl bool) bool {
	return hasPrunableToolsListSchemasWithOptions(tools, skipCacheControl, false)
}

func hasPrunableToolsListSchemasWithOptions(tools []any, skipCacheControl, compactDescs bool) bool {
	if compactDescs && visitToolTopLevelDescriptions(tools, skipCacheControl, true, false) {
		return true
	}
	return visitToolsListSchemasWithStrict(tools, skipCacheControl, true, func(schema map[string]any, strict bool) bool {
		return hasPrunableProxySchemaNodeWithOptions(schema, 0, compactDescs, strict, "", computeSchemaReachability(schema))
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
	if visitToolsListSchemasWithStrict(tools, skipCacheControl, false, func(schema map[string]any, strict bool) bool {
		undoPtr := schemaUndoPool.Get().(*[]schemaUndoEntry)
		undo := (*undoPtr)[:0]
		defer func() {
			clear(undo)
			if cap(undo) <= maxPooledSchemaUndoCap {
				*undoPtr = undo[:0]
				schemaUndoPool.Put(undoPtr)
			}
		}()
		pruneJSONSchemaInPlaceWithStrict(schema, 0, compactDescs, strict, &undo)
		return len(undo) > 0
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

func measureRawToolsTokens(payload map[string]any, encoding string) int {
	return measureRawToolsTokensContext(context.Background(), payload, encoding)
}

func countProxyTokensBytesNoRetain(b []byte, encoding string) int {
	if len(b) == 0 {
		return 0
	}
	return countProxyTokens(unsafe.String(unsafe.SliceData(b), len(b)), encoding)
}

type schemaUndoEntry struct {
	m    map[string]any
	key  string
	prev any
}

const (
	defaultPooledSchemaUndoCap = 256
	maxPooledSchemaUndoCap     = 2048
)

var schemaUndoPool = sync.Pool{
	New: func() any {
		s := make([]schemaUndoEntry, 0, defaultPooledSchemaUndoCap)
		return &s
	},
}

func pruneJSONSchemaInPlace(node map[string]any, depth int, compactDescs bool, undo *[]schemaUndoEntry) {
	pruneJSONSchemaInPlaceWithStrict(node, depth, compactDescs, false, undo)
}

func pruneJSONSchemaInPlaceWithStrict(node map[string]any, depth int, compactDescs, strict bool, undo *[]schemaUndoEntry) {
	var reach *schemaReachability
	if depth == 0 {
		reach = computeSchemaReachability(node)
	}
	pruneJSONSchemaInPlaceWithReach(node, depth, compactDescs, strict, "", reach, undo)
}

func pruneJSONSchemaInPlaceWithReach(node map[string]any, depth int, compactDescs, strict bool, propKey string, reach *schemaReachability, undo *[]schemaUndoEntry) {
	if node == nil || depth > maxSchemaTraversalDepth {
		return
	}
	if !strict && isToolHolderStrict(node) {
		strict = true
	}
	for k, v := range node {
		switch k {
		case "description":
			if desc, ok := v.(string); ok {
				if strings.TrimSpace(desc) == "" {
					*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
					delete(node, k)
				} else if compactDescs {
					if trimmed, changed := localCompactToolDescription(desc); changed {
						*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
						node[k] = trimmed
					}
				}
			}
		case "examples", "enum":
			if s, ok := v.([]any); ok && len(s) == 0 {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		case "default":
			if v == nil && !isNullableSchemaNode(node) {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		case "title":
			if title, ok := v.(string); ok && isPrunableSchemaTitle(title, propKey) {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		case "format", "$comment":
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		case "required":
			if !strict {
				if reqs, ok := v.([]any); ok && len(reqs) == 0 {
					*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
					delete(node, k)
				}
			}
		case "deprecated", "readOnly", "writeOnly", "uniqueItems", "nullable", "exclusiveMinimum", "exclusiveMaximum":
			if b, ok := v.(bool); ok && !b {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		case "minLength", "minItems", "minProperties":
			if isJSONZeroInt(v) {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		case "$id":
			if depth == 0 && (reach == nil || !reach.skipRootIDPrune) {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		case "$anchor":
			if reach != nil && !reach.skipAnchorPrune {
				if s, ok := v.(string); ok {
					if s == "" {
						*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
						delete(node, k)
					} else if _, used := reach.usedAnchors[s]; !used {
						*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
						delete(node, k)
					}
				}
			}
		case "properties":
			if m, ok := v.(map[string]any); ok && len(m) > 0 {
				for childKey, rawChild := range m {
					if child, ok := rawChild.(map[string]any); ok {
						pruneJSONSchemaInPlaceWithReach(child, depth+1, compactDescs, strict, childKey, reach, undo)
					}
				}
			}
		case "$defs", "definitions":
			if m, ok := v.(map[string]any); ok {
				if len(m) == 0 {
					*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
					delete(node, k)
				} else {
					isRootDefBucket := depth == 0 && reach != nil && !reach.skipDefsGC
					var usedBucket map[string]struct{}
					if isRootDefBucket {
						usedBucket = reach.usedDefs[k]
					}
					for defKey, rawChild := range m {
						if isRootDefBucket {
							if _, used := usedBucket[defKey]; !used {
								*undo = append(*undo, schemaUndoEntry{m: m, key: defKey, prev: rawChild})
								delete(m, defKey)
								continue
							}
						}
						if child, ok := rawChild.(map[string]any); ok {
							pruneJSONSchemaInPlaceWithReach(child, depth+1, compactDescs, strict, "", reach, undo)
						}
					}
					if isRootDefBucket && len(m) == 0 {
						*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
						delete(node, k)
					}
				}
			}
		case "patternProperties", "dependentSchemas", "dependencies":
			if m, ok := v.(map[string]any); ok {
				if len(m) == 0 {
					*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
					delete(node, k)
				} else {
					for _, rawChild := range m {
						if child, ok := rawChild.(map[string]any); ok {
							pruneJSONSchemaInPlaceWithReach(child, depth+1, compactDescs, strict, "", reach, undo)
						}
					}
				}
			}
		case "items":
			switch items := v.(type) {
			case map[string]any:
				pruneJSONSchemaInPlaceWithReach(items, depth+1, compactDescs, strict, "", reach, undo)
			case []any:
				for _, rawItem := range items {
					if itemMap, ok := rawItem.(map[string]any); ok {
						pruneJSONSchemaInPlaceWithReach(itemMap, depth+1, compactDescs, strict, "", reach, undo)
					}
				}
			}
		case "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames",
			"additionalItems", "unevaluatedProperties", "unevaluatedItems", "contentSchema":
			if child, ok := v.(map[string]any); ok {
				pruneJSONSchemaInPlaceWithReach(child, depth+1, compactDescs, strict, "", reach, undo)
			}
		case "allOf":
			if list, ok := v.([]any); ok {
				if len(list) == 0 {
					*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
					delete(node, k)
				} else {
					for _, rawItem := range list {
						if itemMap, ok := rawItem.(map[string]any); ok {
							pruneJSONSchemaInPlaceWithReach(itemMap, depth+1, compactDescs, strict, "", reach, undo)
						}
					}
				}
			}
		case "prefixItems", "anyOf", "oneOf":
			if list, ok := v.([]any); ok && len(list) > 0 {
				for _, rawItem := range list {
					if itemMap, ok := rawItem.(map[string]any); ok {
						pruneJSONSchemaInPlaceWithReach(itemMap, depth+1, compactDescs, strict, "", reach, undo)
					}
				}
			}
		default:
			if len(k) >= 2 && k[0] == 'x' && k[1] == '-' {
				*undo = append(*undo, schemaUndoEntry{m: node, key: k, prev: v})
				delete(node, k)
			}
		}
	}
}

func pruneSingleToolHolderInPlace(holder map[string]any, schemaKeys []string, compactDescs, strict bool, undo *[]schemaUndoEntry) {
	if compactDescs {
		if rawDesc, ok := holder["description"]; ok {
			if desc, ok := rawDesc.(string); ok {
				if trimmed, changed := localCompactToolDescription(desc); changed {
					*undo = append(*undo, schemaUndoEntry{m: holder, key: "description", prev: rawDesc})
					holder["description"] = trimmed
				}
			}
		}
	}
	for _, schemaKey := range schemaKeys {
		if schema, ok := holder[schemaKey].(map[string]any); ok {
			pruneJSONSchemaInPlaceWithStrict(schema, 0, compactDescs, strict, undo)
		}
	}
}

func pruneSingleToolInPlace(rawTool any, compactDescs bool, undo *[]schemaUndoEntry) {
	toolMap, ok := rawTool.(map[string]any)
	if !ok {
		return
	}
	outerStrict := isToolHolderStrict(toolMap)
	if fnMap, ok := toolMap["function"].(map[string]any); ok {
		pruneSingleToolHolderInPlace(fnMap, openAIFunctionSchemaKeys, compactDescs, outerStrict || isToolHolderStrict(fnMap), undo)
		return
	}
	pruneSingleToolHolderInPlace(toolMap, topLevelToolSchemaKeys, compactDescs, outerStrict, undo)
	for _, declKey := range functionDeclListKeys {
		if decls, ok := toolMap[declKey].([]any); ok {
			for _, rawDecl := range decls {
				if declMap, ok := rawDecl.(map[string]any); ok {
					pruneSingleToolHolderInPlace(declMap, functionDeclSchemaKeys, compactDescs, outerStrict || isToolHolderStrict(declMap), undo)
				}
			}
		}
	}
}

func rollbackSchemaUndo(undo []schemaUndoEntry) {
	for i := len(undo) - 1; i >= 0; i-- {
		undo[i].m[undo[i].key] = undo[i].prev
	}
}

func measureRawToolSliceTokensContext(ctx context.Context, tools []any, encoding string) int {
	if len(tools) == 0 {
		return 0
	}
	buf, raw, err := marshalProxyValueToPooledBuf(tools)
	if err != nil {
		return 0
	}
	tok := countProxyTokensBytesNoRetain(raw, encoding)
	releaseProxyMarshalBuf(buf)
	return tok
}

func measureRawToolsTokensContext(ctx context.Context, payload map[string]any, encoding string) int {
	if payload == nil {
		return 0
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0
	}
	return measureRawToolSliceTokensContext(ctx, tools, encoding)
}

func compactResponsesMCPListToolsSchemas(
	ctx context.Context,
	payload map[string]any,
	skipCacheControl, compactDescs bool,
	encoding string,
	readOnly bool,
) (origTokens int, savedTokens int, ok bool) {
	if payload == nil {
		return 0, 0, false
	}
	if skipCacheControl && hasOpenAIPromptCacheKey(payload) {
		return 0, 0, false
	}
	inputArr, okInput := payload["input"].([]any)
	if !okInput || len(inputArr) == 0 {
		return 0, 0, false
	}
	lastCachedInputIdx := -1
	if skipCacheControl {
		for i, item := range inputArr {
			if ctx != nil && ctx.Err() != nil {
				return 0, 0, false
			}
			if itemMap, ok := item.(map[string]any); ok && messageHasCacheControl(itemMap) {
				lastCachedInputIdx = i
			}
		}
	}
	for i, item := range inputArr {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		itemMap, okItem := item.(map[string]any)
		if !okItem || itemMap["type"] != "mcp_list_tools" {
			continue
		}
		if skipCacheControl && (i < lastCachedInputIdx || hasCacheControl(itemMap)) {
			continue
		}
		mcpTools, okTools := itemMap["tools"].([]any)
		if !okTools || len(mcpTools) == 0 {
			continue
		}
		oTok, sTok, _, _, prunedTools, okPrune := measurePrunedToolsArtifactCoreWithRaw(
			ctx, mcpTools, readOnly, skipCacheControl, compactDescs, encoding, false, 0, nil, false, !readOnly,
		)
		if !okPrune || sTok <= 0 {
			continue
		}
		if !readOnly && len(prunedTools) > 0 {
			itemMap["tools"] = prunedTools
		}
		origTokens += oTok
		savedTokens += sTok
	}
	return origTokens, savedTokens, savedTokens > 0
}

func measurePrunedToolsDetailsWithOptions(tools []any, cloneFirst, skipCacheControl, compactDescs bool, encoding string, wantJSON bool) (origTokens int, savedTokens int, beforeJSON string, afterJSON string, ok bool) {
	return measurePrunedToolsDetailsWithContext(context.Background(), tools, cloneFirst, skipCacheControl, compactDescs, encoding, wantJSON)
}

func measurePrunedToolsDetailsWithContext(ctx context.Context, tools []any, cloneFirst, skipCacheControl, compactDescs bool, encoding string, wantJSON bool) (origTokens int, savedTokens int, beforeJSON string, afterJSON string, ok bool) {
	origTokens, savedTokens, beforeJSON, afterRaw, _, ok := measurePrunedToolsArtifactCore(ctx, tools, cloneFirst, skipCacheControl, compactDescs, encoding, wantJSON, 0, wantJSON, false)
	if !ok {
		return 0, 0, "", "", false
	}
	if !wantJSON {
		return origTokens, savedTokens, "", "", true
	}
	return origTokens, savedTokens, beforeJSON, string(afterRaw), true
}

func measurePrunedToolsArtifactWithContext(ctx context.Context, tools []any, cloneFirst, skipCacheControl, compactDescs bool, encoding string, wantBeforeJSON bool) (origTokens int, savedTokens int, beforeJSON string, afterRaw []byte, prunedTools []any, ok bool) {
	return measurePrunedToolsArtifactCore(ctx, tools, cloneFirst, skipCacheControl, compactDescs, encoding, wantBeforeJSON, 0, true, true)
}

func measurePrunedToolsArtifactCore(ctx context.Context, tools []any, cloneFirst, skipCacheControl, compactDescs bool, encoding string, wantBeforeJSON bool, knownBeforeTok int, wantAfterRaw, wantPrunedSlice bool) (origTokens int, savedTokens int, beforeJSON string, afterRaw []byte, prunedTools []any, ok bool) {
	return measurePrunedToolsArtifactCoreWithRaw(ctx, tools, cloneFirst, skipCacheControl, compactDescs, encoding, wantBeforeJSON, knownBeforeTok, nil, wantAfterRaw, wantPrunedSlice)
}

func measurePrunedToolsArtifactCoreWithRaw(ctx context.Context, tools []any, cloneFirst, skipCacheControl, compactDescs bool, encoding string, wantBeforeJSON bool, knownBeforeTok int, rawToolsSpan []byte, wantAfterRaw, wantPrunedSlice bool) (origTokens int, savedTokens int, beforeJSON string, afterRaw []byte, prunedTools []any, ok bool) {
	if len(tools) == 0 {
		return 0, 0, "", nil, nil, false
	}
	startIdx := 0
	if skipCacheControl {
		startIdx = lastCachedToolIndex(tools) + 1
	}

	if !cloneFirst {
		if !hasPrunableToolsListSchemasWithOptions(tools, skipCacheControl, compactDescs) {
			return 0, 0, "", nil, nil, false
		}
		var beforeTok int
		if knownBeforeTok > 0 && (!wantBeforeJSON || len(rawToolsSpan) > 0) {
			beforeTok = knownBeforeTok
			if wantBeforeJSON {
				beforeJSON = string(rawToolsSpan)
			}
		} else {
			beforeBuf, beforeBytes, beforeErr := marshalProxyValueToPooledBuf(tools)
			if beforeErr != nil {
				return 0, 0, "", nil, nil, false
			}
			if wantBeforeJSON {
				beforeJSON = string(beforeBytes)
				if knownBeforeTok > 0 {
					beforeTok = knownBeforeTok
				} else {
					beforeTok = countProxyTokensContext(ctx, beforeJSON, encoding)
				}
			} else {
				beforeTok = countProxyTokensBytesNoRetain(beforeBytes, encoding)
			}
			releaseProxyMarshalBuf(beforeBuf)
		}

		undoPtr := schemaUndoPool.Get().(*[]schemaUndoEntry)
		undo := (*undoPtr)[:0]
		defer func() {
			clear(undo)
			if cap(undo) <= maxPooledSchemaUndoCap {
				*undoPtr = undo[:0]
				schemaUndoPool.Put(undoPtr)
			}
		}()
		for i := startIdx; i < len(tools); i++ {
			pruneSingleToolInPlace(tools[i], compactDescs, &undo)
		}
		if len(undo) == 0 {
			return 0, 0, "", nil, nil, false
		}

		afterBuf, afterBytes, afterErr := marshalProxyValueToPooledBuf(tools)
		if afterErr != nil {
			rollbackSchemaUndo(undo)
			return 0, 0, "", nil, nil, false
		}
		afterTok := countProxyTokensBytesNoRetain(afterBytes, encoding)
		savedTok := beforeTok - afterTok
		if savedTok <= 0 {
			releaseProxyMarshalBuf(afterBuf)
			rollbackSchemaUndo(undo)
			return 0, 0, "", nil, nil, false
		}
		if wantAfterRaw {
			afterRaw = make([]byte, len(afterBytes))
			copy(afterRaw, afterBytes)
		}
		releaseProxyMarshalBuf(afterBuf)
		if wantPrunedSlice {
			prunedTools = append([]any(nil), tools...)
		}
		return beforeTok, savedTok, beforeJSON, afterRaw, prunedTools, true
	}

	type prunedEntry struct {
		idx    int
		pruned any
	}
	var modified []prunedEntry
	for i := startIdx; i < len(tools); i++ {
		if prunedTool, changed := pruneSingleToolCOW(tools[i], compactDescs); changed {
			modified = append(modified, prunedEntry{idx: i, pruned: prunedTool})
		}
	}
	if len(modified) == 0 {
		return 0, 0, "", nil, nil, false
	}
	// R4-P2-14: Always measure original & candidate token counts over the FULL tools slice,
	// strictly independent of wantBeforeJSON, so enabling/suppressing diagnostic logging never shifts
	// the request denominator (estOrigTotal / X-Babel-Request-Original-Tokens).
	var beforeTok int
	if knownBeforeTok > 0 && (!wantBeforeJSON || len(rawToolsSpan) > 0) {
		beforeTok = knownBeforeTok
		if wantBeforeJSON {
			beforeJSON = string(rawToolsSpan)
		}
	} else {
		beforeBuf, beforeBytes, beforeErr := marshalProxyValueToPooledBuf(tools)
		if beforeErr != nil {
			return 0, 0, "", nil, nil, false
		}
		if wantBeforeJSON {
			beforeJSON = string(beforeBytes)
			if knownBeforeTok > 0 {
				beforeTok = knownBeforeTok
			} else {
				beforeTok = countProxyTokensContext(ctx, beforeJSON, encoding)
			}
		} else {
			beforeTok = countProxyTokensBytesNoRetain(beforeBytes, encoding)
		}
		releaseProxyMarshalBuf(beforeBuf)
	}
	cloned := make([]any, len(tools))
	copy(cloned, tools)
	for _, entry := range modified {
		cloned[entry.idx] = entry.pruned
	}
	afterBuf, afterBytes, afterErr := marshalProxyValueToPooledBuf(cloned)
	if afterErr != nil {
		return 0, 0, "", nil, nil, false
	}
	afterTok := countProxyTokensBytesNoRetain(afterBytes, encoding)
	savedTok := beforeTok - afterTok
	if savedTok <= 0 {
		releaseProxyMarshalBuf(afterBuf)
		return 0, 0, "", nil, nil, false
	}
	if wantAfterRaw {
		afterRaw = make([]byte, len(afterBytes))
		copy(afterRaw, afterBytes)
	}
	releaseProxyMarshalBuf(afterBuf)
	if wantPrunedSlice {
		prunedTools = cloned
	}
	return beforeTok, savedTok, beforeJSON, afterRaw, prunedTools, true
}

type toolWarmDecodeKey struct {
	toolsHash         [32]byte
	protocol          string
	skipCacheControl  bool
	compressToolDescs bool
	encoding          string
	minRunes          int
	skipNonProse      bool
	localFastPath     bool
	deterministicOnly bool
}

// cachedToolSchemaRedactedLog holds pre-redacted, pre-truncated, pre-hashed
// warm tool-schema log blobs bound to a specific *toolSchemaPruneArtifact pointer.
// Every cached string strictly passes redactSecrets(redactURLQuerySecretFast(...))
// BEFORE maxProxyLogTextBytes truncation so unredacted secrets are never stored
// or emitted on warm cache hits.
type cachedToolSchemaRedactedLog struct {
	art        *toolSchemaPruneArtifact
	liveBody   preRedactedProxyLogBody
	dryRunBody preRedactedProxyLogBody
}

func buildCachedToolSchemaRedactedLog(art *toolSchemaPruneArtifact, rawBefore, rawAfter string) *cachedToolSchemaRedactedLog {
	if art == nil || rawBefore == "" || rawAfter == "" {
		return nil
	}
	redactedBeforeRaw := redactSecrets(redactURLQuerySecretFast(rawBefore))
	beforeChanged := redactedBeforeRaw != rawBefore
	redactedBefore := truncateProxyLogText(redactedBeforeRaw, maxProxyLogTextBytes)
	beforeChars := utf8.RuneCountInString(redactedBefore)
	beforeHash := proxyLogTextHash(redactedBefore)

	var redactedAfterRaw string
	var afterChanged bool
	if rawAfter == rawBefore {
		redactedAfterRaw = redactedBeforeRaw
		afterChanged = beforeChanged
	} else {
		redactedAfterRaw = redactSecrets(redactURLQuerySecretFast(rawAfter))
		afterChanged = redactedAfterRaw != rawAfter
	}

	var redactedAfter string
	var afterChars int
	var afterHash string
	if redactedAfterRaw == redactedBeforeRaw {
		redactedAfter = redactedBefore
		afterChars = beforeChars
		afterHash = beforeHash
	} else {
		redactedAfter = truncateProxyLogText(redactedAfterRaw, maxProxyLogTextBytes)
		if redactedAfter == redactedBefore {
			redactedAfter = redactedBefore
			afterChars = beforeChars
			afterHash = beforeHash
		} else {
			afterChars = utf8.RuneCountInString(redactedAfter)
			afterHash = proxyLogTextHash(redactedAfter)
		}
	}

	return &cachedToolSchemaRedactedLog{
		art: art,
		liveBody: preRedactedProxyLogBody{
			origText:    redactedBefore,
			origHash:    beforeHash,
			origChars:   beforeChars,
			compText:    redactedAfter,
			compHash:    afterHash,
			compChars:   afterChars,
			bodyChanged: beforeChanged || afterChanged,
		},
		dryRunBody: preRedactedProxyLogBody{
			origText:    redactedBefore,
			origHash:    beforeHash,
			origChars:   beforeChars,
			compText:    redactedBefore,
			compHash:    beforeHash,
			compChars:   beforeChars,
			bodyChanged: beforeChanged,
		},
	}
}

type toolWarmDecodeMeta struct {
	origTokens            int
	hadCollectedToolDescs bool
	pruneKey              toolSchemaPruneKey
	xrayTools             []xrayDefinedToolEntry
	redactedLog           atomic.Pointer[cachedToolSchemaRedactedLog]
}

var (
	toolWarmDecodeCache        = newTTLLRU[toolWarmDecodeKey, *toolWarmDecodeMeta](128)
	toolSchemaRedactedLogCache = newTTLLRU[toolSchemaPruneKey, *cachedToolSchemaRedactedLog](128)
)

func resetToolWarmDecodeCache() {
	toolWarmDecodeCache.Reset()
	toolSchemaRedactedLogCache.Reset()
}

func lookupWarmToolsDecodeMeta(key toolWarmDecodeKey) (*toolWarmDecodeMeta, bool) {
	meta, ok := toolWarmDecodeCache.Get(key)
	if !ok || meta == nil || meta.origTokens <= 0 {
		return nil, false
	}
	rawKey := toolRawTokenKey{toolsHash: key.toolsHash, encoding: key.encoding}
	if cachedOrig, rawHit := toolRawTokenCache.Get(rawKey); !rawHit || cachedOrig != meta.origTokens {
		return nil, false
	}
	if key.localFastPath {
		if _, pruneHit := toolSchemaPruneCache.Get(meta.pruneKey); !pruneHit {
			return nil, false
		}
	}
	return meta, true
}

func lookupOrBuildToolSchemaRedactedLog(
	key toolSchemaPruneKey,
	art *toolSchemaPruneArtifact,
	warmMeta *toolWarmDecodeMeta,
	rawToolsSpan []byte,
	tools []any,
	toolsSkipped bool,
	toolsMutatedEarlier bool,
) *cachedToolSchemaRedactedLog {
	if art == nil {
		return nil
	}
	if warmMeta != nil {
		if blob := warmMeta.redactedLog.Load(); blob != nil && blob.art == art {
			return blob
		}
	}
	if blob, ok := toolSchemaRedactedLogCache.Get(key); ok && blob != nil && blob.art == art {
		if warmMeta != nil {
			warmMeta.redactedLog.Store(blob)
		}
		return blob
	}
	rawBefore := art.beforeJSON
	if rawBefore == "" {
		if len(rawToolsSpan) > 0 && !toolsMutatedEarlier {
			rawBefore = string(rawToolsSpan)
		} else if !toolsSkipped && len(tools) > 0 {
			if rawOrig, err := marshalProxyValue(tools); err == nil {
				rawBefore = string(rawOrig)
			}
		}
	}
	if rawBefore == "" || len(art.prunedToolsRaw) == 0 {
		return nil
	}
	blob := buildCachedToolSchemaRedactedLog(art, rawBefore, string(art.prunedToolsRaw))
	if blob == nil {
		return nil
	}
	toolSchemaRedactedLogCache.Put(key, blob, toolSchemaArtifactTTL)
	if warmMeta != nil {
		warmMeta.redactedLog.Store(blob)
	}
	return blob
}

func compactUnprotectedToolSchemasFast(
	ctx context.Context,
	protocol string,
	payload map[string]any,
	skipCacheControl, compactDescs bool,
	encoding string,
	wantJSON bool,
	toolsHash [32]byte,
	rawToolsSpan []byte,
	hasRawSpan bool,
	readOnly bool,
	toolsMutatedEarlier bool,
	knownOrigTok int,
	warmMeta *toolWarmDecodeMeta,
) (origTokens int, savedTokens int, beforeJSON string, afterJSON string, prunedRaw []byte, prunedToolsSlice []any, ok bool) {
	origTokens, savedTokens, beforeJSON, afterJSON, prunedRaw, prunedToolsSlice, _, ok = compactUnprotectedToolSchemasFastWithRedactedLog(
		ctx, protocol, payload, skipCacheControl, compactDescs, encoding, wantJSON, false,
		toolsHash, rawToolsSpan, hasRawSpan, readOnly, toolsMutatedEarlier, knownOrigTok, warmMeta,
	)
	return origTokens, savedTokens, beforeJSON, afterJSON, prunedRaw, prunedToolsSlice, ok
}

func compactUnprotectedToolSchemasFastWithRedactedLog(
	ctx context.Context,
	protocol string,
	payload map[string]any,
	skipCacheControl, compactDescs bool,
	encoding string,
	wantJSON bool,
	wantRedactedLog bool,
	toolsHash [32]byte,
	rawToolsSpan []byte,
	hasRawSpan bool,
	readOnly bool,
	toolsMutatedEarlier bool,
	knownOrigTok int,
	warmMeta *toolWarmDecodeMeta,
) (origTokens int, savedTokens int, beforeJSON string, afterJSON string, prunedRaw []byte, prunedToolsSlice []any, redactedLog *cachedToolSchemaRedactedLog, ok bool) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, 0, "", "", nil, nil, nil, false
	}
	toolsSkipped := warmMeta != nil
	tools, okTools := payload["tools"].([]any)
	if !toolsSkipped && (!okTools || len(tools) == 0) {
		return 0, 0, "", "", nil, nil, nil, false
	}
	canCache := hasRawSpan && !toolsMutatedEarlier && len(rawToolsSpan) > 0 && len(rawToolsSpan) <= maxToolSchemaArtifactRawBytes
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
				return 0, 0, "", "", nil, nil, nil, false
			}
			if !readOnly && !toolsSkipped && len(art.prunedTools) > 0 {
				payload["tools"] = art.prunedTools
			}
			if wantJSON {
				if wantRedactedLog {
					if blob := lookupOrBuildToolSchemaRedactedLog(key, art, warmMeta, rawToolsSpan, tools, toolsSkipped, toolsMutatedEarlier); blob != nil {
						return art.origTokens, art.savedTokens, blob.liveBody.origText, blob.liveBody.compText, art.prunedToolsRaw, art.prunedTools, blob, true
					}
				}
				beforeJSON = art.beforeJSON
				if beforeJSON == "" {
					if len(rawToolsSpan) > 0 && !toolsMutatedEarlier {
						beforeJSON = string(rawToolsSpan)
					} else if !toolsSkipped && len(tools) > 0 {
						if rawOrig, err := marshalProxyValue(tools); err == nil {
							beforeJSON = string(rawOrig)
						}
					}
				}
				afterJSON = string(art.prunedToolsRaw)
			}
			return art.origTokens, art.savedTokens, beforeJSON, afterJSON, art.prunedToolsRaw, art.prunedTools, nil, true
		}
		perfMetrics.toolSchemaArtifactMisses.Add(1)
	}

	if toolsSkipped {
		decoded, err := decodeProxyJSONValue(rawToolsSpan)
		if err != nil {
			return 0, 0, "", "", nil, nil, nil, false
		}
		var okDec bool
		tools, okDec = decoded.([]any)
		if !okDec || len(tools) == 0 {
			return 0, 0, "", "", nil, nil, nil, false
		}
		payload["tools"] = tools
	}

	preOrig := 0
	var rawBeforeSpan []byte
	if !toolsMutatedEarlier {
		if knownOrigTok > 0 {
			preOrig = knownOrigTok
		}
		if hasRawSpan && len(rawToolsSpan) > 0 {
			rawBeforeSpan = rawToolsSpan
		}
	}
	origTok, savedTok, beforeStr, afterRaw, prunedTools, okPrune := measurePrunedToolsArtifactCoreWithRaw(
		ctx, tools, readOnly, skipCacheControl, compactDescs, encoding, wantJSON, preOrig, rawBeforeSpan, true, true,
	)
	if !okPrune || savedTok <= 0 {
		if canCache {
			toolSchemaPruneCache.Put(key, &toolSchemaPruneArtifact{}, toolSchemaArtifactTTL)
		}
		return 0, 0, "", "", nil, nil, nil, false
	}
	if !readOnly {
		payload["tools"] = prunedTools
	}
	if wantJSON {
		afterJSON = string(afterRaw)
	}
	if canCache && len(afterRaw) <= maxToolSchemaArtifactRawBytes {
		cachedBefore := beforeStr
		if len(cachedBefore) > maxToolSchemaBeforeLogBytes {
			cachedBefore = ""
		}
		art := &toolSchemaPruneArtifact{
			origTokens:     origTok,
			savedTokens:    savedTok,
			beforeJSON:     cachedBefore,
			prunedTools:    prunedTools,
			prunedToolsRaw: afterRaw,
		}
		toolSchemaPruneCache.Put(key, art, toolSchemaArtifactTTL)
		if wantJSON && wantRedactedLog && beforeStr != "" && afterJSON != "" {
			redactedLog = buildCachedToolSchemaRedactedLog(art, beforeStr, afterJSON)
			if redactedLog != nil {
				toolSchemaRedactedLogCache.Put(key, redactedLog, toolSchemaArtifactTTL)
			}
		}
	}
	return origTok, savedTok, beforeStr, afterJSON, afterRaw, prunedTools, redactedLog, true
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
	return compactUnprotectedToolSchemasDetailsWithContext(context.Background(), protocol, payload, skipCacheControl, compactDescs, encoding, wantJSON)
}

func compactUnprotectedToolSchemasDetailsWithContext(ctx context.Context, protocol string, payload map[string]any, skipCacheControl, compactDescs bool, encoding string, wantJSON bool) (int, int, string, string, bool) {
	if payload == nil || isToolSchemaCacheProtected(protocol, payload, skipCacheControl) {
		return 0, 0, "", "", false
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) == 0 {
		return 0, 0, "", "", false
	}
	return measurePrunedToolsDetailsWithContext(ctx, tools, false, skipCacheControl, compactDescs, encoding, wantJSON)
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
