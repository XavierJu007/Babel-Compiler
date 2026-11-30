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
	if different := exactFields(row, "schema_version", "id", "protocol", "description", "annotation_status", "turns"); len(different) != 0 {
		return nil, fmt.Errorf("proxy session fields differ: %v", different)
	}
	if ver, ok := integer(row["schema_version"]); !ok || ver != 1 {
		return nil, fmt.Errorf("schema_version must be 1")
	}
	if !nonempty(row["id"]) || !caseIDPattern.MatchString(textValue(row["id"])) {
		return nil, fmt.Errorf("invalid session id")
	}
	proto := textValue(row["protocol"])
	if proto != "openai" && proto != "anthropic" {
		return nil, fmt.Errorf("unsupported session protocol %q (want openai or anthropic)", proto)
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

	sessions, datasetSHA, err := LoadProxySessions(o.sessions)
	if err != nil {
		return fail(err)
	}
	known := map[string]bool{}
	totalTurns := 0
	protoCounts := Record{"openai": int64(0), "anthropic": int64(0)}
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
		for _, k := range []string{"endpoint", "mock-upstream", "upstream", "profile", "dry-run", "max-requests", "consumer-input-price"} {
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
	for _, p := range array(m["content"]) {
		if pm := object(p); pm != nil && mapHasCacheControl(pm) {
			return true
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

func computeProtectedPrefixHash(protocol string, payload Record) (string, int, bool) {
	if payload == nil {
		return "", 0, false
	}
	tools := array(payload["tools"])
	msgs := array(payload["messages"])

	switch protocol {
	case "anthropic":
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
			obj := Record{"tools": tools, "system": payload["system"], "messages": msgs[:lastCachedMsg+1]}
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
			h, size := canonicalSHA256(Record{"tools": tools, "system_messages": sysMsgs})
			return h, size, true
		}
		if lastCachedMsg >= 0 {
			h, size := canonicalSHA256(Record{"tools": tools, "messages": msgs[:lastCachedMsg+1]})
			return h, size, true
		}
		if lastCachedTool >= 0 {
			h, size := canonicalSHA256(Record{"tools": tools[:lastCachedTool+1]})
			return h, size, true
		}
		return "", 0, false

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
		if strings.HasSuffix(r.URL.Path, "/messages") {
			proto = "anthropic"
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
		if proto == "anthropic" {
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
			return
		}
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
	CacheHitTotal            int64
	CachePrefixProtected     int64
	CompilerTotalTokens      int64
	NetSavedTokens           int64
	PricingConfigured        bool
	CompilerCostUSD          float64
	NetSavedUSD              float64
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
	if err != nil {
		return snap, false
	}
	metrics := object(rec["metrics"])
	roi := object(rec["roi"])
	snap.RequestsTotal, _ = integer(metrics["requests_total"])
	snap.AdoptedTotal, _ = integer(metrics["adopted_total"])
	snap.AdoptedSavedTokensTotal, _ = integer(metrics["adopted_saved_tokens_total"])
	snap.ToolResultCompactedTotal, _ = integer(metrics["tool_result_compacted_total"])
	snap.CacheHitTotal, _ = integer(metrics["cache_hit_total"])
	snap.CachePrefixProtected, _ = integer(metrics["cache_prefix_protected_total"])
	snap.CompilerTotalTokens, _ = integer(roi["compiler_total_tokens"])
	snap.NetSavedTokens, _ = integer(roi["net_saved_tokens"])
	snap.PricingConfigured, _ = roi["pricing_configured"].(bool)
	if v, ok := reportNumber(roi["compiler_cost_usd"]); ok {
		snap.CompilerCostUSD = v
	}
	if v, ok := reportNumber(roi["net_saved_usd"]); ok {
		snap.NetSavedUSD = v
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
		totalForwardedBytes    int64
		totalOriginalTokens    int64
		totalSavedTokens       int64
		cumulativeSavedUSD     float64
		breakEvenTurn          int
		compileMS              []float64
		globalTurnIdx          int
	)

	roundUSD := func(v float64) float64 {
		return math.Round(v*1e6) / 1e6
	}

	for _, sess := range sessions {
		sessionID := textValue(sess["id"])
		protocol := textValue(sess["protocol"])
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
			if protocol == "anthropic" {
				targetPath = "/v1/messages"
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
			if protocol == "anthropic" {
				req.Header.Set("x-api-key", "sk-replay-upstream-placeholder")
				req.Header.Set("anthropic-version", "2023-06-01")
			} else {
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

			reqStart := time.Now()
			resp, reqErr := client.Do(req)
			roundtripMS := math.Round(time.Since(reqStart).Seconds()*1000*100) / 100

			var babelStatus string
			var httpStatus int
			var hdrOrigTok, hdrSavedTok int64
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
				savedHdr := strings.TrimSpace(resp.Header.Get("X-Babel-Saved-Tokens"))
				if o.dryRun {
					if dr := strings.TrimSpace(resp.Header.Get("X-Babel-Dry-Run-Saved-Tokens")); dr != "" {
						savedHdr = dr
					}
				}
				if v, err := strconv.ParseInt(savedHdr, 10, 64); err == nil && v > 0 {
					hdrSavedTok = v
				}
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
				_ = resp.Body.Close()
			}

			if httpStatus != http.StatusOK && respErr == "" {
				respErr = fmt.Sprintf("http_%d", httpStatus)
				if babelStatus == "" {
					babelStatus = "error"
				}
			}

			if respErr != "" {
				errorTurns++
			} else {
				switch babelStatus {
				case "adopted":
					adoptedTurns++
				case "dry-run-hit":
					dryRunHitTurns++
				default:
					passthroughTurns++
				}
			}

			totalOriginalTokens += hdrOrigTok
			totalSavedTokens += hdrSavedTok

			forwardedBytes := int64(len(rawBytes))
			prefixChecked := false
			prefixPreserved := true
			prefixReason := ""
			var mockCachedTokens int

			if mockUp != nil {
				if obs, ok := mockUp.popObservation(sessionID, turnNum); ok {
					forwardedBytes = int64(obs.forwardedBytes)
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
			totalForwardedBytes += forwardedBytes

			if !expectStable && !origHasPrefix {
				hasPrevForwardedPrefix = false
				prevForwardedPrefix = ""
			}

			var curNetTokens int64
			var curNetUSD float64
			if hasBeforeHealth {
				if snap, ok := fetchReplayProxyHealth(client, o.endpoint); ok {
					curNetTokens = (snap.AdoptedSavedTokensTotal - beforeHealth.AdoptedSavedTokensTotal) -
						(snap.CompilerTotalTokens - beforeHealth.CompilerTotalTokens)
					if snap.PricingConfigured {
						curNetUSD = roundUSD(snap.NetSavedUSD - beforeHealth.NetSavedUSD)
					} else if o.consumerInputPrice > 0 {
						gross := float64(snap.AdoptedSavedTokensTotal-beforeHealth.AdoptedSavedTokensTotal) * o.consumerInputPrice / 1e6
						cacheBonus := float64(mockCachedTokens) * o.consumerInputPrice * o.cacheReadDiscount / 1e6
						curNetUSD = roundUSD(gross + cacheBonus - (snap.CompilerCostUSD - beforeHealth.CompilerCostUSD))
					}
					if breakEvenTurn == 0 {
						if o.consumerInputPrice > 0 || snap.PricingConfigured {
							if snap.AdoptedSavedTokensTotal > beforeHealth.AdoptedSavedTokensTotal && curNetUSD >= 0 {
								breakEvenTurn = globalTurnIdx
							}
						} else if snap.AdoptedSavedTokensTotal > beforeHealth.AdoptedSavedTokensTotal && curNetTokens >= 0 {
							breakEvenTurn = globalTurnIdx
						}
					}
				}
			}
			if !hasBeforeHealth && o.consumerInputPrice > 0 && hdrSavedTok > 0 {
				cumulativeSavedUSD = roundUSD(cumulativeSavedUSD + float64(hdrSavedTok)*o.consumerInputPrice/1e6)
				curNetUSD = cumulativeSavedUSD
				if breakEvenTurn == 0 {
					breakEvenTurn = globalTurnIdx
				}
			} else {
				cumulativeSavedUSD = curNetUSD
			}

			obsRec := Record{
				"record_type":          "observation",
				"operation":            "proxy_replay_live",
				"session_id":           sessionID,
				"protocol":             protocol,
				"turn":                 turnNum,
				"http_status":          httpStatus,
				"babel_status":         babelStatus,
				"compile_ms":           hdrCompileMS,
				"roundtrip_ms":         roundtripMS,
				"raw_bytes":            len(rawBytes),
				"forwarded_bytes":      forwardedBytes,
				"header_orig_tokens":   hdrOrigTok,
				"header_saved_tokens":  hdrSavedTok,
				"mock_cached_tokens":   mockCachedTokens,
				"cache_prefix_checked": prefixChecked,
				"cache_prefix_ok":      prefixPreserved,
				"cumulative_net_tok":   curNetTokens,
				"cumulative_net_usd":   curNetUSD,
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

	var savedRatio any
	if totalRawBytes > 0 {
		savedRatio = math.Round(float64(totalRawBytes-totalForwardedBytes)/float64(totalRawBytes)*10000) / 100
	}

	var healthDelta any
	afterHealth, hasAfterHealth := fetchReplayProxyHealth(client, o.endpoint)
	if hasBeforeHealth && hasAfterHealth {
		deltaCompilerCost := roundUSD(afterHealth.CompilerCostUSD - beforeHealth.CompilerCostUSD)
		deltaSavedTok := afterHealth.AdoptedSavedTokensTotal - beforeHealth.AdoptedSavedTokensTotal
		deltaCompilerTok := afterHealth.CompilerTotalTokens - beforeHealth.CompilerTotalTokens
		deltaNetTok := deltaSavedTok - deltaCompilerTok
		var deltaNetUSD float64
		if afterHealth.PricingConfigured {
			deltaNetUSD = roundUSD(afterHealth.NetSavedUSD - beforeHealth.NetSavedUSD)
		} else if o.consumerInputPrice > 0 {
			deltaNetUSD = roundUSD(float64(deltaSavedTok)*o.consumerInputPrice/1e6 - deltaCompilerCost)
		}
		cumulativeSavedUSD = deltaNetUSD
		healthDelta = Record{
			"requests_total":               afterHealth.RequestsTotal - beforeHealth.RequestsTotal,
			"adopted_total":                afterHealth.AdoptedTotal - beforeHealth.AdoptedTotal,
			"adopted_saved_tokens_total":   deltaSavedTok,
			"tool_result_compacted_total":  afterHealth.ToolResultCompactedTotal - beforeHealth.ToolResultCompactedTotal,
			"cache_hit_total":              afterHealth.CacheHitTotal - beforeHealth.CacheHitTotal,
			"cache_prefix_protected_total": afterHealth.CachePrefixProtected - beforeHealth.CachePrefixProtected,
			"compiler_total_tokens":        deltaCompilerTok,
			"net_saved_tokens":             deltaNetTok,
			"net_saved_usd":                deltaNetUSD,
		}
	}

	var breakEvenVal any
	if breakEvenTurn > 0 {
		breakEvenVal = breakEvenTurn
	}

	summary := Record{
		"record_type":             "summary",
		"operation":               "proxy_replay_summary",
		"sessions":                len(sessions),
		"total_turns":             executedTurns,
		"skipped_by_budget":       skippedByBudget,
		"adopted_turns":           adoptedTurns,
		"dry_run_hit_turns":       dryRunHitTurns,
		"passthrough_turns":       passthroughTurns,
		"error_turns":             errorTurns,
		"cache_prefix_checks":     cachePrefixChecks,
		"cache_prefix_violations": cachePrefixViolations,
		"compile_latency_ms":      computeLatencyStats(compileMS),
		"total_raw_bytes":         totalRawBytes,
		"total_forwarded_bytes":   totalForwardedBytes,
		"total_original_tokens":   totalOriginalTokens,
		"total_saved_tokens":      totalSavedTokens,
		"total_saved_ratio":       savedRatio,
		"cumulative_net_saved_usd": cumulativeSavedUSD,
		"break_even_turn":         breakEvenVal,
		"proxy_healthz_delta":     healthDelta,
	}
	return summary, writeRecord(writer, summary)
}
