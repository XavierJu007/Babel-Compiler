package evalrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	fixtures "github.com/XavierJu007/Babel-Compiler/eval"
)

type proxyReplayOptions struct {
	sessions           string
	live               bool
	endpoint           string
	mockUpstream       bool
	upstream           string
	profile            string
	dryRun             bool
	toolResultDistill  string
	sessionIDs         []string
	maxRequests        int
	timeout            time.Duration
	consumerInputPrice float64
	cacheReadDiscount  float64
	output             string
}

func validateProxySession(value any) (Record, error) {
	row := object(value)
	if row == nil {
		return nil, fmt.Errorf("proxy session must be an object")
	}
	for _, required := range []string{"schema_version", "id", "protocol", "description", "annotation_status", "turns"} {
		if _, ok := row[required]; !ok {
			return nil, fmt.Errorf("proxy session missing required field %q", required)
		}
	}
	for field := range row {
		switch field {
		case "schema_version", "id", "protocol", "description", "annotation_status", "turns", "tool_result_distill", "endpoint_path":
		default:
			return nil, fmt.Errorf("proxy session contains unknown field %q", field)
		}
	}
	if ver, ok := integer(row["schema_version"]); !ok || ver != 1 {
		return nil, fmt.Errorf("schema_version must be 1")
	}
	if !nonempty(row["id"]) || !caseIDPattern.MatchString(textValue(row["id"])) {
		return nil, fmt.Errorf("invalid session id")
	}
	proto := textValue(row["protocol"])
	if proto != "openai" && proto != "responses" && proto != "anthropic" && proto != "gemini" {
		return nil, fmt.Errorf("unsupported session protocol %q (want openai, responses, anthropic, or gemini)", proto)
	}
	if distillRaw, hasDistill := row["tool_result_distill"]; hasDistill {
		distillMode := textValue(distillRaw)
		if distillMode != "off" && distillMode != "epoch" && distillMode != "aggressive" {
			return nil, fmt.Errorf("unsupported tool_result_distill %q (want off, epoch, or aggressive)", distillMode)
		}
	}
	if pathRaw, hasPath := row["endpoint_path"]; hasPath {
		ep := textValue(pathRaw)
		if proto != "gemini" || !strings.HasPrefix(ep, "/v1beta/models/") ||
			(!strings.HasSuffix(ep, ":generateContent") && !strings.HasSuffix(ep, ":streamGenerateContent")) {
			return nil, fmt.Errorf("invalid endpoint_path %q for protocol %q", ep, proto)
		}
	}
	if !nonempty(row["description"]) {
		return nil, fmt.Errorf("description must be nonempty")
	}
	if textValue(row["annotation_status"]) != AnnotationStatus {
		return nil, fmt.Errorf("unsupported annotation status")
	}
	turns := array(row["turns"])
	if len(turns) == 0 {
		return nil, fmt.Errorf("turns must be nonempty")
	}
	for i, rawTurn := range turns {
		turn := object(rawTurn)
		if turn == nil {
			return nil, fmt.Errorf("turn %d must be an object", i+1)
		}
		if diff := exactFields(turn, "turn", "expect_cache_prefix_stable", "payload"); len(diff) != 0 {
			return nil, fmt.Errorf("turn %d fields differ: %v", i+1, diff)
		}
		turnNum, ok := integer(turn["turn"])
		if !ok || turnNum != int64(i+1) {
			return nil, fmt.Errorf("turn numbers must be sequential starting at 1 (got %v at index %d)", turn["turn"], i+1)
		}
		if _, ok := turn["expect_cache_prefix_stable"].(bool); !ok {
			return nil, fmt.Errorf("turn %d expect_cache_prefix_stable must be boolean", i+1)
		}
		payload := object(turn["payload"])
		if len(payload) == 0 {
			return nil, fmt.Errorf("turn %d payload must be a nonempty object", i+1)
		}
	}
	return row, nil
}

// LoadProxySessions loads and validates multi-turn transparent proxy replay sessions.
func LoadProxySessions(path string) ([]Record, string, error) {
	raw := fixtures.ProxySessions
	filename := "proxy_sessions.jsonl"
	if path != "" {
		var err error
		raw, err = os.ReadFile(path)
		if err != nil {
			return nil, "", err
		}
		filename = filepath.Base(path)
	}
	if !utf8.Valid(raw) {
		return nil, "", fmt.Errorf("%s: invalid UTF-8", filename)
	}
	lineBreaks := strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n",
		"\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")
	var rows []Record
	ids := make(map[string]bool)
	for number, line := range strings.Split(lineBreaks.Replace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		row, err := DecodeRecord([]byte(line))
		if err == nil {
			row, err = validateProxySession(row)
		}
		if err == nil && ids[textValue(row["id"])] {
			err = fmt.Errorf("duplicate session id")
		}
		if err != nil {
			return nil, "", fmt.Errorf("%s:%d: %w", filename, number+1, err)
		}
		rows = append(rows, row)
		ids[textValue(row["id"])] = true
	}
	if len(rows) == 0 {
		return nil, "", fmt.Errorf("proxy session file is empty")
	}
	hash := sha256.Sum256(raw)
	return rows, hex.EncodeToString(hash[:]), nil
}

func proxyReplayCLI(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("babel-eval proxy-replay", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var o proxyReplayOptions
	var ids repeatedIDs
	var seconds, discount float64
	flags.StringVar(&o.sessions, "sessions", "", "optional JSONL session file; default uses embedded proxy_sessions.jsonl")
	flags.BoolVar(&o.live, "live", false, "enable HTTP execution against a local Babel proxy")
	flags.StringVar(&o.endpoint, "endpoint", "", "Babel proxy base URL (required with --live)")
	flags.BoolVar(&o.mockUpstream, "mock-upstream", false, "start deterministic local loopback mock OpenAI/Anthropic upstream")
	flags.StringVar(&o.upstream, "upstream", "", "explicit upstream base URL (mutually exclusive with --mock-upstream)")
	flags.StringVar(&o.profile, "profile", "", "optional X-Babel-Profile override header")
	flags.BoolVar(&o.dryRun, "dry-run", false, "send X-Babel-Dry-Run: true on every replayed turn")
	flags.StringVar(&o.toolResultDistill, "tool-result-distill", "", "optional X-Babel-Tool-Result-Distill override: off, epoch, or aggressive")
	flags.Var(&ids, "session-id", "include this session ID; repeatable")
	flags.IntVar(&o.maxRequests, "max-requests", 0, "explicit hard HTTP proxy request budget (required for --live)")
	flags.Float64Var(&seconds, "timeout", 30, "timeout per HTTP request in seconds")
	flags.Float64Var(&o.consumerInputPrice, "consumer-input-price", 0, "optional consumer input USD / 1M tokens for ROI calculation")
	flags.Float64Var(&discount, "cache-read-discount", 0.9, "prompt cache read discount [0..1]")
	flags.StringVar(&o.output, "output", "", "new JSONL output file (required for --live)")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "proxy-replay error:", err)
		return 1
	}
	if flags.NArg() != 0 {
		return fail(fmt.Errorf("unexpected positional arguments"))
	}
	provided := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	o.sessionIDs = ids

	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) ||
		seconds >= float64(int64(^uint64(0)>>1))/float64(time.Second) {
		return fail(fmt.Errorf("--timeout must be positive and finite"))
	}
	o.timeout = time.Duration(seconds * float64(time.Second))
	if o.timeout <= 0 {
		return fail(fmt.Errorf("--timeout must be at least one nanosecond"))
	}
	if math.IsNaN(o.consumerInputPrice) || math.IsInf(o.consumerInputPrice, 0) || o.consumerInputPrice < 0 {
		return fail(fmt.Errorf("--consumer-input-price must be >= 0"))
	}
	if math.IsNaN(discount) || math.IsInf(discount, 0) || discount < 0 || discount > 1 {
		return fail(fmt.Errorf("--cache-read-discount must be within [0, 1]"))
	}
	o.cacheReadDiscount = discount
	o.toolResultDistill = strings.ToLower(strings.TrimSpace(o.toolResultDistill))
	if o.toolResultDistill != "" && o.toolResultDistill != "off" && o.toolResultDistill != "epoch" && o.toolResultDistill != "aggressive" {
		return fail(fmt.Errorf("--tool-result-distill must be off, epoch, or aggressive"))
	}

	sessions, datasetSHA, err := LoadProxySessions(o.sessions)
	if err != nil {
		return fail(err)
	}
	known := map[string]bool{}
	totalTurns := 0
	protoCounts := Record{"openai": int64(0), "responses": int64(0), "anthropic": int64(0), "gemini": int64(0)}
	for _, s := range sessions {
		known[textValue(s["id"])] = true
		totalTurns += len(array(s["turns"]))
		increment(protoCounts, textValue(s["protocol"]), 1)
	}
	selectedSet := map[string]bool{}
	for _, id := range o.sessionIDs {
		if !known[id] {
			return fail(fmt.Errorf("--session-id contains an unknown ID: %s", id))
		}
		selectedSet[id] = true
	}

	if !o.live {
		for _, k := range []string{"endpoint", "mock-upstream", "upstream", "profile", "dry-run", "tool-result-distill", "max-requests", "consumer-input-price"} {
			if provided[k] {
				return fail(fmt.Errorf("network/proxy options require --live"))
			}
		}
		summary := Record{
			"operation":         "offline_proxy_replay_structure_check",
			"structure_checks":  "passed",
			"sessions":          len(sessions),
			"total_turns":       totalTurns,
			"protocols":         protoCounts,
			"dataset_sha256":    datasetSHA,
			"annotation_status": AnnotationStatus,
			"network_requests":  0,
			"semantic_accuracy": "not_evaluated",
		}
		if o.output != "" {
			f, err := createOutput(o.output)
			if err != nil {
				return fail(err)
			}
			wErr := writeRecord(f, summary)
			cErr := f.Close()
			if wErr != nil {
				return fail(wErr)
			}
			if cErr != nil {
				return fail(cErr)
			}
		}
		if err := writeRecord(stdout, summary); err != nil {
			return fail(err)
		}
		return 0
	}

	if strings.TrimSpace(o.endpoint) == "" {
		return fail(fmt.Errorf("--live requires --endpoint"))
	}
	if o.mockUpstream == (strings.TrimSpace(o.upstream) != "") {
		return fail(fmt.Errorf("--live requires exactly one of --mock-upstream or --upstream"))
	}
	if o.maxRequests <= 0 {
		return fail(fmt.Errorf("--live requires positive --max-requests"))
	}
	if o.output == "" {
		return fail(fmt.Errorf("--live requires --output"))
	}
	proxyEndpoint, err := validateEndpoint(o.endpoint)
	if err != nil {
		return fail(err)
	}
	o.endpoint = proxyEndpoint
	if strings.TrimSpace(o.upstream) != "" {
		up, err := validateEndpoint(o.upstream)
		if err != nil {
			return fail(fmt.Errorf("--upstream invalid: %w", err))
		}
		o.upstream = up
	}

	var selected []Record
	for _, s := range sessions {
		if len(selectedSet) == 0 || selectedSet[textValue(s["id"])] {
			selected = append(selected, s)
		}
	}

	file, err := createOutput(o.output)
	if err != nil {
		return fail(err)
	}
	summary, runErr := runLiveProxyReplay(o, selected, datasetSHA, file)
	closeErr := file.Close()
	if runErr != nil {
		return fail(runErr)
	}
	if closeErr != nil {
		return fail(closeErr)
	}
	if err := writeRecord(stdout, summary); err != nil {
		return fail(err)
	}
	errTurns, _ := integer(summary["error_turns"])
	violations, _ := integer(summary["cache_prefix_violations"])
	if errTurns > 0 || violations > 0 {
		return 2
	}
	return 0
}

func mapHasCacheControl(m Record) bool {
	if m == nil {
		return false
	}
	v, ok := m["cache_control"]
	return ok && v != nil
}

func messageRecordHasCacheControl(m Record) bool {
	if mapHasCacheControl(m) {
		return true
	}
	for _, field := range []string{"content", "output"} {
		for _, p := range array(m[field]) {
			if pm := object(p); pm != nil && mapHasCacheControl(pm) {
				return true
			}
		}
	}
	return false
}

func canonicalSHA256(value any) (string, int) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", 0
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), len(raw)
}

func sliceMessagePrefixAtLastCacheControl(msg Record) any {
	if msg == nil || mapHasCacheControl(msg) {
		return msg
	}
	field := "content"
	parts := array(msg[field])
	if len(parts) == 0 {
		field = "output"
		parts = array(msg[field])
	}
	if len(parts) == 0 {
		return msg
	}
	lastCachedPart := -1
	for j, part := range parts {
		if pm := object(part); pm != nil && mapHasCacheControl(pm) {
			lastCachedPart = j
		}
	}
	if lastCachedPart < 0 || lastCachedPart == len(parts)-1 {
		return msg
	}
	cloned := make(Record, len(msg))
	for k, v := range msg {
		cloned[k] = v
	}
	cloned[field] = parts[:lastCachedPart+1]
	return cloned
}

func sliceMessagesUpToLastCacheControl(msgs []any, lastCachedMsg int) []any {
	if lastCachedMsg < 0 || lastCachedMsg >= len(msgs) {
		return nil
	}
	out := make([]any, lastCachedMsg+1)
	copy(out, msgs[:lastCachedMsg])
	if lastMap := object(msgs[lastCachedMsg]); lastMap != nil {
		out[lastCachedMsg] = sliceMessagePrefixAtLastCacheControl(lastMap)
	} else {
		out[lastCachedMsg] = msgs[lastCachedMsg]
	}
	return out
}

func computeProtectedPrefixHash(protocol string, payload Record) (string, int, bool) {
	if payload == nil {
		return "", 0, false
	}
	tools := array(payload["tools"])
	msgs := array(payload["messages"])

	switch protocol {
	case "anthropic":
		// Anthropic automatic prompt caching puts top-level cache_control on the
		// request object; production protects cache_control (including ttl), tools,
		// system, and messages wholesale.
		if mapHasCacheControl(payload) {
			obj := Record{
				"cache_control": payload["cache_control"],
				"tools":         tools,
				"system":        payload["system"],
				"messages":      msgs,
			}
			h, size := canonicalSHA256(obj)
			return h, size, true
		}
		lastCachedMsg := -1
		for i, item := range msgs {
			if mm := object(item); mm != nil && messageRecordHasCacheControl(mm) {
				lastCachedMsg = i
			}
		}
		lastCachedSys := -1
		sysArr := array(payload["system"])
		for i, item := range sysArr {
			if bm := object(item); bm != nil && mapHasCacheControl(bm) {
				lastCachedSys = i
			}
		}
		lastCachedTool := -1
		for i, item := range tools {
			if tm := object(item); tm != nil && mapHasCacheControl(tm) {
				lastCachedTool = i
			}
		}
		switch {
		case lastCachedMsg >= 0:
			obj := Record{"tools": tools, "system": payload["system"], "messages": sliceMessagesUpToLastCacheControl(msgs, lastCachedMsg)}
			h, size := canonicalSHA256(obj)
			return h, size, true
		case lastCachedSys >= 0:
			obj := Record{"tools": tools, "system": sysArr[:lastCachedSys+1]}
			h, size := canonicalSHA256(obj)
			return h, size, true
		case lastCachedTool >= 0:
			obj := Record{"tools": tools[:lastCachedTool+1]}
			h, size := canonicalSHA256(obj)
			return h, size, true
		default:
			return "", 0, false
		}

	case "openai":
		lastCachedMsg := -1
		for i, item := range msgs {
			if mm := object(item); mm != nil && messageRecordHasCacheControl(mm) {
				lastCachedMsg = i
			}
		}
		lastCachedTool := -1
		for i, item := range tools {
			if tm := object(item); tm != nil && mapHasCacheControl(tm) {
				lastCachedTool = i
			}
		}
		hasCacheKey := nonempty(payload["prompt_cache_key"]) || nonempty(payload["prompt_cache_retention"])
		if hasCacheKey {
			var sysMsgs []any
			for _, item := range msgs {
				if mm := object(item); mm != nil {
					role := textValue(mm["role"])
					if role == "system" || role == "developer" {
						sysMsgs = append(sysMsgs, mm)
					}
				}
			}
			obj := Record{"tools": tools, "system_messages": sysMsgs}
			if lastCachedMsg >= 0 {
				obj["messages"] = sliceMessagesUpToLastCacheControl(msgs, lastCachedMsg)
			}
			h, size := canonicalSHA256(obj)
			return h, size, true
		}
		if lastCachedMsg >= 0 {
			h, size := canonicalSHA256(Record{"tools": tools, "messages": sliceMessagesUpToLastCacheControl(msgs, lastCachedMsg)})
			return h, size, true
		}
		if lastCachedTool >= 0 {
			h, size := canonicalSHA256(Record{"tools": tools[:lastCachedTool+1]})
			return h, size, true
		}
		return "", 0, false

	case "responses":
		inputs := array(payload["input"])
		lastCachedInput := -1
		for i, item := range inputs {
			if im := object(item); im != nil && messageRecordHasCacheControl(im) {
				lastCachedInput = i
			}
		}
		lastCachedTool := -1
		for i, item := range tools {
			if tm := object(item); tm != nil && mapHasCacheControl(tm) {
				lastCachedTool = i
			}
		}
		hasCacheKey := nonempty(payload["prompt_cache_key"]) || nonempty(payload["prompt_cache_retention"])
		if hasCacheKey || lastCachedInput >= 0 {
			obj := Record{
				"instructions": payload["instructions"],
				"tools":        tools,
			}
			if hasCacheKey {
				var sysItems []any
				for _, item := range inputs {
					if im := object(item); im != nil {
						itemType := textValue(im["type"])
						role := textValue(im["role"])
						if (itemType == "" || itemType == "message") && (role == "system" || role == "developer") {
							sysItems = append(sysItems, im)
						}
					}
				}
				obj["system_items"] = sysItems
			}
			if lastCachedInput >= 0 {
				obj["input"] = sliceMessagesUpToLastCacheControl(inputs, lastCachedInput)
			}
			h, size := canonicalSHA256(obj)
			return h, size, true
		}
		if lastCachedTool >= 0 {
			h, size := canonicalSHA256(Record{"tools": tools[:lastCachedTool+1]})
			return h, size, true
		}
		return "", 0, false

	case "gemini":
		cachedContent := textValue(payload["cachedContent"])
		if cachedContent == "" {
			cachedContent = textValue(payload["cached_content"])
		}
		if strings.TrimSpace(cachedContent) == "" {
			return "", 0, false
		}
		sysObj := payload["systemInstruction"]
		if sysObj == nil {
			sysObj = payload["system_instruction"]
		}
		obj := Record{
			"cachedContent":     cachedContent,
			"systemInstruction": sysObj,
			"tools":             tools,
		}
		h, size := canonicalSHA256(obj)
		return h, size, true

	default:
		return "", 0, false
	}
}

type mockUpstreamTurnObservation struct {
	forwardedBytes      int
	forwardedPrefixHash string
	hasPrefix           bool
	cachedTokens        int
	cacheCreationTokens int
	promptTokens        int
}

type mockProxyReplayUpstream struct {
	mu           sync.Mutex
	server       *httptest.Server
	prevPrefixes map[string]string
	observations map[string]mockUpstreamTurnObservation
}

func newMockProxyReplayUpstream() *mockProxyReplayUpstream {
	m := &mockProxyReplayUpstream{
		prevPrefixes: make(map[string]string),
		observations: make(map[string]mockUpstreamTurnObservation),
	}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		proto := "openai"
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			proto = "anthropic"
		case strings.HasSuffix(r.URL.Path, "/responses"):
			proto = "responses"
		case strings.HasPrefix(r.URL.Path, "/v1beta/models/"):
			proto = "gemini"
		}
		body, decErr := DecodeRecord(raw)
		if decErr != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		sessionID := strings.TrimSpace(r.Header.Get("X-Replay-Session"))
		turnStr := strings.TrimSpace(r.Header.Get("X-Replay-Turn"))
		prefixHash, prefixBytes, hasPrefix := computeProtectedPrefixHash(proto, body)
		totalTok := max(1, len(raw)/4)

		var cachedTok, cacheCreateTok, uncachedPromptTok int
		m.mu.Lock()
		if hasPrefix && sessionID != "" {
			prefixTok := max(1, prefixBytes/4)
			if m.prevPrefixes[sessionID] == prefixHash {
				cachedTok = prefixTok
			} else {
				cacheCreateTok = prefixTok
			}
			m.prevPrefixes[sessionID] = prefixHash
			uncachedPromptTok = max(1, totalTok-cachedTok-cacheCreateTok)
		} else {
			uncachedPromptTok = totalTok
		}
		obs := mockUpstreamTurnObservation{
			forwardedBytes:      len(raw),
			forwardedPrefixHash: prefixHash,
			hasPrefix:           hasPrefix,
			cachedTokens:        cachedTok,
			cacheCreationTokens: cacheCreateTok,
			promptTokens:        totalTok,
		}
		if sessionID != "" && turnStr != "" {
			m.observations[sessionID+"\x00"+turnStr] = obs
		}
		m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch proto {
		case "anthropic":
			_ = json.NewEncoder(w).Encode(Record{
				"id":   "msg_replay_mock",
				"type": "message",
				"role": "assistant",
				"content": []Record{
					{"type": "text", "text": "ok"},
				},
				"usage": Record{
					"input_tokens":                uncachedPromptTok,
					"cache_creation_input_tokens": cacheCreateTok,
					"cache_read_input_tokens":     cachedTok,
					"output_tokens":               12,
				},
			})
		case "responses":
			_ = json.NewEncoder(w).Encode(Record{
				"id":     "resp_replay_mock",
				"object": "response",
				"output": []Record{
					{
						"type":    "message",
						"role":    "assistant",
						"content": []Record{{"type": "output_text", "text": "ok"}},
					},
				},
				"usage": Record{
					"input_tokens": totalTok,
					"input_tokens_details": Record{
						"cached_tokens": cachedTok,
					},
					"output_tokens": 12,
					"total_tokens":  totalTok + 12,
				},
			})
		case "gemini":
			_ = json.NewEncoder(w).Encode(Record{
				"candidates": []Record{
					{"content": Record{"role": "model", "parts": []Record{{"text": "ok"}}}},
				},
				"usageMetadata": Record{
					"promptTokenCount":        totalTok,
					"cachedContentTokenCount": cachedTok,
					"candidatesTokenCount":    12,
					"totalTokenCount":         totalTok + 12,
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(Record{
				"id":     "chatcmpl_replay_mock",
				"object": "chat.completion",
				"choices": []Record{
					{"index": 0, "finish_reason": "stop", "message": Record{"role": "assistant", "content": "ok"}},
				},
				"usage": Record{
					"prompt_tokens":     totalTok,
					"completion_tokens": 12,
					"total_tokens":      totalTok + 12,
					"prompt_tokens_details": Record{
						"cached_tokens": cachedTok,
					},
				},
			})
		}
	}))
	return m
}

func (m *mockProxyReplayUpstream) Close() { m.server.Close() }

func (m *mockProxyReplayUpstream) popObservation(sessionID string, turn int) (mockUpstreamTurnObservation, bool) {
	key := sessionID + "\x00" + strconv.Itoa(turn)
	m.mu.Lock()
	defer m.mu.Unlock()
	obs, ok := m.observations[key]
	delete(m.observations, key)
	return obs, ok
}

type proxyHealthSnapshot struct {
	RequestsTotal            int64
	AdoptedTotal             int64
	AdoptedSavedTokensTotal  int64
	ToolResultCompactedTotal int64
	ToolResultDistilledTotal int64
	CacheHitTotal            int64
	CachePrefixProtected     int64
	CompilerTotalTokens      int64
	NetSavedTokens           int64
	PricingConfigured        bool
	CompilerCostUSD          float64
	NetSavedUSD              float64
	CompilerCostUSDExact     float64
	NetSavedUSDExact         float64
	HasExactCompilerCost     bool
	HasExactNetUSD           bool
}

func fetchReplayProxyHealth(client *http.Client, endpoint string) (proxyHealthSnapshot, bool) {
	var snap proxyHealthSnapshot
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(endpoint, "/")+"/healthz", nil)
	if err != nil {
		return snap, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return snap, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return snap, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return snap, false
	}
	rec, err := DecodeRecord(raw)
	if err != nil || textValue(rec["status"]) != "ok" {
		return snap, false
	}
	metrics := object(rec["metrics"])
	roi := object(rec["roi"])
	if metrics == nil || roi == nil {
		return snap, false
	}
	reqTotal, okReq := integer(metrics["requests_total"])
	adoptedSaved, okSaved := integer(metrics["adopted_saved_tokens_total"])
	compTok, okComp := integer(roi["compiler_total_tokens"])
	netTok, okNet := integer(roi["net_saved_tokens"])
	if !okReq || !okSaved || !okComp || !okNet {
		return snap, false
	}
	snap.RequestsTotal = reqTotal
	snap.AdoptedTotal, _ = integer(metrics["adopted_total"])
	snap.AdoptedSavedTokensTotal = adoptedSaved
	snap.ToolResultCompactedTotal, _ = integer(metrics["tool_result_compacted_total"])
	snap.ToolResultDistilledTotal, _ = integer(metrics["tool_result_distilled_total"])
	snap.CacheHitTotal, _ = integer(metrics["cache_hit_total"])
	snap.CachePrefixProtected, _ = integer(metrics["cache_prefix_protected_total"])
	snap.CompilerTotalTokens = compTok
	snap.NetSavedTokens = netTok
	snap.PricingConfigured, _ = roi["pricing_configured"].(bool)
	if v, ok := reportNumber(roi["compiler_cost_usd"]); ok {
		snap.CompilerCostUSD = v
	}
	if v, ok := reportNumber(roi["compiler_cost_usd_exact"]); ok {
		snap.CompilerCostUSDExact = v
		snap.HasExactCompilerCost = true
	}
	if v, ok := reportNumber(roi["net_saved_usd"]); ok {
		snap.NetSavedUSD = v
	}
	if v, ok := reportNumber(roi["net_saved_usd_exact"]); ok {
		snap.NetSavedUSDExact = v
		snap.HasExactNetUSD = true
	}
	return snap, true
}

func runLiveProxyReplay(o proxyReplayOptions, sessions []Record, datasetSHA string, writer io.Writer) (Record, error) {
	upstreamMode := "external"
	upstreamBase := o.upstream
	var mockUp *mockProxyReplayUpstream
	if o.mockUpstream {
		mockUp = newMockProxyReplayUpstream()
		defer mockUp.Close()
		upstreamMode = "mock_loopback"
		upstreamBase = mockUp.server.URL
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   o.timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	sessionIDs := make([]string, 0, len(sessions))
	plannedTurns := 0
	for _, s := range sessions {
		sessionIDs = append(sessionIDs, textValue(s["id"]))
		plannedTurns += len(array(s["turns"]))
	}

	manifest := Record{
		"record_type":                   "manifest",
		"format_version":                1,
		"started_at_utc":                time.Now().UTC().Format(time.RFC3339Nano),
		"annotation_status":             AnnotationStatus,
		"dataset_sha256":                datasetSHA,
		"operation":                     "proxy_replay_live",
		"endpoint":                      o.endpoint,
		"upstream_mode":                 upstreamMode,
		"profile":                       o.profile,
		"dry_run":                       o.dryRun,
		"tool_result_distill":           o.toolResultDistill,
		"planned_turns":                 plannedTurns,
		"max_requests":                  o.maxRequests,
		"consumer_input_price_per_1m":   o.consumerInputPrice,
		"cache_read_discount":           o.cacheReadDiscount,
		"selected_session_ids":          sessionIDs,
	}
	if err := writeRecord(writer, manifest); err != nil {
		return nil, err
	}

	beforeHealth, hasBeforeHealth := fetchReplayProxyHealth(client, o.endpoint)

	var (
		requestsUsed           int
		skippedByBudget        int
		executedTurns          int
		adoptedTurns           int
		dryRunHitTurns         int
		passthroughTurns       int
		errorTurns             int
		cachePrefixChecks      int
		cachePrefixViolations  int
		totalRawBytes          int64
		observedRawBytes       int64
		totalForwardedBytes    int64
		observedForwardedTurns int
		totalOriginalTokens        int64
		totalSavedTokens           int64
		totalDryRunPotentialTokens int64
		cumulativeSavedUSD         float64
		hasCumulativeNetUSD        bool
		breakEvenTurn              int
		compileMS              []float64
		globalTurnIdx          int
	)

	roundUSD := func(v float64) float64 {
		return math.Round(v*1e6) / 1e6
	}

	for _, sess := range sessions {
		sessionID := textValue(sess["id"])
		protocol := textValue(sess["protocol"])
		sessionDistill := o.toolResultDistill
		if sessionDistill == "" {
			sessionDistill = textValue(sess["tool_result_distill"])
		}
		sessionPath := textValue(sess["endpoint_path"])
		prevForwardedPrefix := ""
		hasPrevForwardedPrefix := false

		for _, rawTurn := range array(sess["turns"]) {
			turn := object(rawTurn)
			turnNum64, _ := integer(turn["turn"])
			turnNum := int(turnNum64)
			expectStable, _ := turn["expect_cache_prefix_stable"].(bool)
			payload := object(turn["payload"])

			if requestsUsed >= o.maxRequests {
				skippedByBudget++
				if err := writeRecord(writer, Record{
					"record_type":   "observation",
					"operation":     "proxy_replay_live",
					"session_id":    sessionID,
					"protocol":      protocol,
					"turn":          turnNum,
					"babel_status":  "skipped_by_budget",
					"cache_checked": false,
				}); err != nil {
					return nil, err
				}
				continue
			}
			requestsUsed++
			globalTurnIdx++
			executedTurns++

			rawBytes, err := json.Marshal(payload)
			if err != nil {
				errorTurns++
				if wErr := writeRecord(writer, Record{
					"record_type":  "observation",
					"operation":    "proxy_replay_live",
					"session_id":   sessionID,
					"protocol":     protocol,
					"turn":         turnNum,
					"babel_status": "error",
					"error":        "encode_payload_failed",
				}); wErr != nil {
					return nil, wErr
				}
				continue
			}
			origPrefixHash, _, origHasPrefix := computeProtectedPrefixHash(protocol, payload)
			totalRawBytes += int64(len(rawBytes))

			targetPath := "/v1/chat/completions"
			switch protocol {
			case "anthropic":
				targetPath = "/v1/messages"
			case "responses":
				targetPath = "/v1/responses"
			case "gemini":
				targetPath = "/v1beta/models/gemini-2.5-flash:generateContent"
				if sessionPath != "" {
					targetPath = sessionPath
				}
			}
			targetURL := strings.TrimRight(o.endpoint, "/") + targetPath

			req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(rawBytes))
			if err != nil {
				errorTurns++
				if wErr := writeRecord(writer, Record{
					"record_type":  "observation",
					"operation":    "proxy_replay_live",
					"session_id":   sessionID,
					"protocol":     protocol,
					"turn":         turnNum,
					"babel_status": "error",
					"error":        "request_build_failed",
				}); wErr != nil {
					return nil, wErr
				}
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			switch protocol {
			case "anthropic":
				req.Header.Set("x-api-key", "sk-replay-upstream-placeholder")
				req.Header.Set("anthropic-version", "2023-06-01")
			case "gemini":
				req.Header.Set("x-goog-api-key", "AIza-replay-upstream-placeholder")
			default:
				req.Header.Set("Authorization", "Bearer sk-replay-upstream-placeholder")
			}
			req.Header.Set("X-Upstream-BaseURL", upstreamBase)
			req.Header.Set("X-Replay-Session", sessionID)
			req.Header.Set("X-Replay-Turn", strconv.Itoa(turnNum))
			if o.profile != "" {
				req.Header.Set("X-Babel-Profile", o.profile)
			}
			if o.dryRun {
				req.Header.Set("X-Babel-Dry-Run", "true")
			}
			if sessionDistill != "" {
				req.Header.Set("X-Babel-Tool-Result-Distill", sessionDistill)
			}

			reqStart := time.Now()
			resp, reqErr := client.Do(req)
			roundtripMS := math.Round(time.Since(reqStart).Seconds()*1000*100) / 100

			var babelStatus string
			var httpStatus int
			var hdrOrigTok, hdrSavedTok, hdrDryRunSavedTok int64
			var hdrCompileMS float64
			var respErr string

			if reqErr != nil {
				respErr = "transport_error"
				babelStatus = "error"
			} else {
				httpStatus = resp.StatusCode
				babelStatus = strings.TrimSpace(resp.Header.Get("X-Babel-Status"))
				if v, err := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("X-Babel-Compile-Ms")), 64); err == nil && v >= 0 {
					hdrCompileMS = v
					compileMS = append(compileMS, v)
				}
				if v, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-Babel-Original-Tokens")), 10, 64); err == nil && v > 0 {
					hdrOrigTok = v
				}
				if v, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-Babel-Saved-Tokens")), 10, 64); err == nil && v > 0 {
					hdrSavedTok = v
				}
				if v, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-Babel-Dry-Run-Saved-Tokens")), 10, 64); err == nil && v > 0 {
					hdrDryRunSavedTok = v
				}
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
				_ = resp.Body.Close()
			}

			isHTTP2xx := httpStatus >= 200 && httpStatus < 300
			if !isHTTP2xx && respErr == "" {
				respErr = fmt.Sprintf("http_%d", httpStatus)
				if babelStatus == "" {
					babelStatus = "error"
				}
			}

			if respErr != "" {
				errorTurns++
				hdrOrigTok = 0
				hdrSavedTok = 0
				hdrDryRunSavedTok = 0
			} else {
				switch babelStatus {
				case "adopted":
					adoptedTurns++
				case "dry-run-hit":
					dryRunHitTurns++
				default:
					passthroughTurns++
				}
				totalOriginalTokens += hdrOrigTok
				totalSavedTokens += hdrSavedTok
				totalDryRunPotentialTokens += hdrDryRunSavedTok
			}

			var forwardedBytesVal any
			prefixChecked := false
			prefixPreserved := true
			prefixReason := ""
			var mockCachedTokens int

			if mockUp != nil {
				if obs, ok := mockUp.popObservation(sessionID, turnNum); ok {
					fb := int64(obs.forwardedBytes)
					forwardedBytesVal = fb
					totalForwardedBytes += fb
					observedRawBytes += int64(len(rawBytes))
					observedForwardedTurns++
					mockCachedTokens = obs.cachedTokens
					if origHasPrefix {
						prefixChecked = true
						cachePrefixChecks++
						if !obs.hasPrefix || obs.forwardedPrefixHash != origPrefixHash {
							prefixPreserved = false
							prefixReason = "protected_prefix_mutated"
						} else if expectStable && hasPrevForwardedPrefix && obs.forwardedPrefixHash != prevForwardedPrefix {
							prefixPreserved = false
							prefixReason = "prefix_drifted_between_turns"
						}
						if !prefixPreserved {
							cachePrefixViolations++
						}
						prevForwardedPrefix = obs.forwardedPrefixHash
						hasPrevForwardedPrefix = true
					}
				} else if origHasPrefix {
					prefixChecked = true
					cachePrefixChecks++
					prefixPreserved = false
					prefixReason = "missing_upstream_observation"
					cachePrefixViolations++
				}
			} else if !origHasPrefix {
				hasPrevForwardedPrefix = false
				prevForwardedPrefix = ""
			}

			if !expectStable && !origHasPrefix {
				hasPrevForwardedPrefix = false
				prevForwardedPrefix = ""
			}

			var curNetTokensVal any
			var curNetUSDVal any
			var upstreamCacheSavedUSD float64
			if mockCachedTokens > 0 && o.consumerInputPrice > 0 {
				upstreamCacheSavedUSD = roundUSD(float64(mockCachedTokens) * o.consumerInputPrice * o.cacheReadDiscount / 1e6)
			}
			if hasBeforeHealth {
				if snap, ok := fetchReplayProxyHealth(client, o.endpoint); ok {
					curNetTokens := (snap.AdoptedSavedTokensTotal - beforeHealth.AdoptedSavedTokensTotal) -
						(snap.CompilerTotalTokens - beforeHealth.CompilerTotalTokens)
					curNetTokensVal = curNetTokens
					var rawNetUSD float64
					hasUSD := false
					deltaCompilerTok := snap.CompilerTotalTokens - beforeHealth.CompilerTotalTokens
					if snap.PricingConfigured {
						if beforeHealth.HasExactNetUSD && snap.HasExactNetUSD {
							rawNetUSD = snap.NetSavedUSDExact - beforeHealth.NetSavedUSDExact
							hasUSD = true
						}
					} else if o.consumerInputPrice > 0 {
						if deltaCompilerTok == 0 || (beforeHealth.HasExactCompilerCost && snap.HasExactCompilerCost) {
							gross := float64(snap.AdoptedSavedTokensTotal-beforeHealth.AdoptedSavedTokensTotal) * o.consumerInputPrice / 1e6
							compCostDelta := 0.0
							if beforeHealth.HasExactCompilerCost && snap.HasExactCompilerCost {
								compCostDelta = snap.CompilerCostUSDExact - beforeHealth.CompilerCostUSDExact
							}
							rawNetUSD = gross - compCostDelta
							hasUSD = true
						}
					}
					if hasUSD {
						curNetUSD := roundUSD(rawNetUSD)
						curNetUSDVal = curNetUSD
						cumulativeSavedUSD = curNetUSD
						hasCumulativeNetUSD = true
					}
					if breakEvenTurn == 0 && !o.dryRun {
						if hasUSD {
							if snap.AdoptedSavedTokensTotal > beforeHealth.AdoptedSavedTokensTotal && rawNetUSD >= 0 {
								breakEvenTurn = globalTurnIdx
							}
						} else if !snap.PricingConfigured && o.consumerInputPrice <= 0 && snap.AdoptedSavedTokensTotal > beforeHealth.AdoptedSavedTokensTotal && curNetTokens >= 0 {
							breakEvenTurn = globalTurnIdx
						}
					}
				}
			}

			obsRec := Record{
				"record_type":              "observation",
				"operation":                "proxy_replay_live",
				"session_id":               sessionID,
				"protocol":                 protocol,
				"turn":                     turnNum,
				"http_status":              httpStatus,
				"babel_status":             babelStatus,
				"compile_ms":               hdrCompileMS,
				"roundtrip_ms":             roundtripMS,
				"raw_bytes":                len(rawBytes),
				"forwarded_bytes":          forwardedBytesVal,
				"header_orig_tokens":       hdrOrigTok,
				"header_saved_tokens":      hdrSavedTok,
				"header_dry_run_potential": hdrDryRunSavedTok,
				"mock_cached_tokens":       mockCachedTokens,
				"upstream_cache_saved_usd": upstreamCacheSavedUSD,
				"cache_prefix_checked":     prefixChecked,
				"cache_prefix_ok":          prefixPreserved,
				"cache_prefix_comparison":  "canonical_json_sha256",
				"cumulative_net_tok":       curNetTokensVal,
				"cumulative_net_usd":       curNetUSDVal,
			}
			if sessionDistill != "" {
				obsRec["tool_result_distill"] = sessionDistill
			}
			if prefixReason != "" {
				obsRec["cache_prefix_issue"] = prefixReason
			}
			if respErr != "" {
				obsRec["error"] = respErr
			}
			if err := writeRecord(writer, obsRec); err != nil {
				return nil, err
			}
		}
	}

	var totalForwardedBytesVal any
	var savedRatio any
	if observedForwardedTurns > 0 {
		totalForwardedBytesVal = totalForwardedBytes
		if observedRawBytes > 0 {
			savedRatio = math.Round(float64(observedRawBytes-totalForwardedBytes)/float64(observedRawBytes)*10000) / 100
		}
	}

	var healthDelta any
	afterHealth, hasAfterHealth := fetchReplayProxyHealth(client, o.endpoint)
	if hasBeforeHealth && hasAfterHealth {
		deltaSavedTok := afterHealth.AdoptedSavedTokensTotal - beforeHealth.AdoptedSavedTokensTotal
		deltaCompilerTok := afterHealth.CompilerTotalTokens - beforeHealth.CompilerTotalTokens
		deltaNetTok := deltaSavedTok - deltaCompilerTok
		var deltaNetUSDVal any
		if afterHealth.PricingConfigured {
			if beforeHealth.HasExactNetUSD && afterHealth.HasExactNetUSD {
				deltaNetUSD := roundUSD(afterHealth.NetSavedUSDExact - beforeHealth.NetSavedUSDExact)
				deltaNetUSDVal = deltaNetUSD
				cumulativeSavedUSD = deltaNetUSD
				hasCumulativeNetUSD = true
			}
		} else if o.consumerInputPrice > 0 {
			if deltaCompilerTok == 0 || (beforeHealth.HasExactCompilerCost && afterHealth.HasExactCompilerCost) {
				compCostDelta := 0.0
				if beforeHealth.HasExactCompilerCost && afterHealth.HasExactCompilerCost {
					compCostDelta = afterHealth.CompilerCostUSDExact - beforeHealth.CompilerCostUSDExact
				}
				deltaNetUSD := roundUSD(float64(deltaSavedTok)*o.consumerInputPrice/1e6 - compCostDelta)
				deltaNetUSDVal = deltaNetUSD
				cumulativeSavedUSD = deltaNetUSD
				hasCumulativeNetUSD = true
			}
		}
		healthDelta = Record{
			"requests_total":               afterHealth.RequestsTotal - beforeHealth.RequestsTotal,
			"adopted_total":                afterHealth.AdoptedTotal - beforeHealth.AdoptedTotal,
			"adopted_saved_tokens_total":   deltaSavedTok,
			"tool_result_compacted_total":  afterHealth.ToolResultCompactedTotal - beforeHealth.ToolResultCompactedTotal,
			"tool_result_distilled_total":  afterHealth.ToolResultDistilledTotal - beforeHealth.ToolResultDistilledTotal,
			"cache_hit_total":              afterHealth.CacheHitTotal - beforeHealth.CacheHitTotal,
			"cache_prefix_protected_total": afterHealth.CachePrefixProtected - beforeHealth.CachePrefixProtected,
			"compiler_total_tokens":        deltaCompilerTok,
			"net_saved_tokens":             deltaNetTok,
			"net_saved_usd":                deltaNetUSDVal,
		}
	}

	var breakEvenVal any
	if breakEvenTurn > 0 {
		breakEvenVal = breakEvenTurn
	}
	var netUSDVal any
	if hasCumulativeNetUSD {
		netUSDVal = cumulativeSavedUSD
	}

	summary := Record{
		"record_type":                  "summary",
		"operation":                    "proxy_replay_summary",
		"sessions":                     len(sessions),
		"total_turns":                  executedTurns,
		"skipped_by_budget":            skippedByBudget,
		"adopted_turns":                adoptedTurns,
		"dry_run_hit_turns":            dryRunHitTurns,
		"passthrough_turns":            passthroughTurns,
		"error_turns":                  errorTurns,
		"cache_prefix_checks":          cachePrefixChecks,
		"cache_prefix_violations":      cachePrefixViolations,
		"cache_prefix_comparison":      "canonical_json_sha256",
		"compile_latency_ms":           computeLatencyStats(compileMS),
		"total_raw_bytes":              totalRawBytes,
		"total_forwarded_bytes":        totalForwardedBytesVal,
		"total_original_tokens":        totalOriginalTokens,
		"total_saved_tokens":           totalSavedTokens,
		"total_dry_run_potential_tok":  totalDryRunPotentialTokens,
		"total_saved_ratio":            savedRatio,
		"cumulative_net_saved_usd":     netUSDVal,
		"break_even_turn":              breakEvenVal,
		"proxy_healthz_delta":          healthDelta,
	}
	return summary, writeRecord(writer, summary)
}
