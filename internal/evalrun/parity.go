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
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	fixtures "github.com/XavierJu007/Babel-Compiler/eval"
)

type parityOptions struct {
	cases            string
	live             bool
	endpoint         string
	profile          string
	consumerEndpoint string
	consumerModel    string
	consumerKeyEnv   string
	strategy         string
	tokenEncoding    string
	caseIDs          []string
	limit            int
	concurrency      int
	maxRequests      int
	timeout          time.Duration
	output           string
}

func validateParityCase(value any) (Record, error) {
	row := object(value)
	if row == nil {
		return nil, fmt.Errorf("parity case must be an object")
	}
	if different := exactFields(row, "schema_version", "id", "category", "language", "domains",
		"annotation_status", "system_prompt", "user_input", "expected_checks"); len(different) != 0 {
		return nil, fmt.Errorf("parity case fields differ: %v", different)
	}
	if version, ok := integer(row["schema_version"]); !ok || version != 1 {
		return nil, fmt.Errorf("schema_version must be 1")
	}
	if !nonempty(row["id"]) || !caseIDPattern.MatchString(textValue(row["id"])) {
		return nil, fmt.Errorf("invalid case id")
	}
	if !nonempty(row["category"]) {
		return nil, fmt.Errorf("category must be nonempty")
	}
	if lang := textValue(row["language"]); lang != "zh" && lang != "en" {
		return nil, fmt.Errorf("language must be zh or en")
	}
	if err := validateTextList(row["domains"], "domains", true); err != nil {
		return nil, err
	}
	if textValue(row["annotation_status"]) != AnnotationStatus {
		return nil, fmt.Errorf("unsupported annotation status")
	}
	if !nonempty(row["system_prompt"]) || !nonempty(row["user_input"]) {
		return nil, fmt.Errorf("system_prompt and user_input must be nonempty")
	}
	checks := object(row["expected_checks"])
	if checks == nil {
		return nil, fmt.Errorf("expected_checks must be an object")
	}
	hasCheck := false
	for key, val := range checks {
		switch key {
		case "must_contain_all", "must_contain_any", "must_not_contain":
			if err := validateTextList(val, key, true); err != nil {
				return nil, err
			}
			hasCheck = true
		case "json_fields":
			fields := object(val)
			if len(fields) == 0 {
				return nil, fmt.Errorf("json_fields must be a nonempty object")
			}
			hasCheck = true
		case "json_only":
			b, ok := val.(bool)
			if !ok {
				return nil, fmt.Errorf("%s must be a boolean", key)
			}
			if b {
				hasCheck = true
			}
		case "exact_case":
			if _, ok := val.(bool); !ok {
				return nil, fmt.Errorf("%s must be a boolean", key)
			}
		default:
			return nil, fmt.Errorf("unsupported expected_checks field %q", key)
		}
	}
	if !hasCheck {
		return nil, fmt.Errorf("expected_checks must declare at least one check")
	}
	return row, nil
}

// LoadParityCases reads and validates downstream task parity cases.
func LoadParityCases(path string) ([]Record, string, error) {
	raw := fixtures.ParityCases
	filename := "parity_cases.jsonl"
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
			row, err = validateParityCase(row)
		}
		if err == nil && ids[textValue(row["id"])] {
			err = fmt.Errorf("duplicate case id")
		}
		if err != nil {
			return nil, "", fmt.Errorf("%s:%d: %w", filename, number+1, err)
		}
		rows = append(rows, row)
		ids[textValue(row["id"])] = true
	}
	if len(rows) == 0 {
		return nil, "", fmt.Errorf("parity case file is empty")
	}
	hash := sha256.Sum256(raw)
	return rows, hex.EncodeToString(hash[:]), nil
}

func containsParityText(haystack, lowerHaystack, needle string, exactCase bool) bool {
	if exactCase {
		return strings.Contains(haystack, needle)
	}
	return strings.Contains(lowerHaystack, strings.ToLower(needle))
}

// EvaluateParityChecks validates a consumer LLM answer against deterministic expected checks.
func EvaluateParityChecks(checks Record, responseText string) []string {
	var failures []string
	exactCase, _ := checks["exact_case"].(bool)
	var lower string
	if !exactCase {
		lower = strings.ToLower(responseText)
	}
	if req := array(checks["must_contain_all"]); len(req) > 0 {
		for _, item := range req {
			needle := textValue(item)
			if !containsParityText(responseText, lower, needle, exactCase) {
				failures = append(failures, "missing_required:"+needle)
			}
		}
	}
	if anyList := array(checks["must_contain_any"]); len(anyList) > 0 {
		matched := false
		for _, item := range anyList {
			if containsParityText(responseText, lower, textValue(item), exactCase) {
				matched = true
				break
			}
		}
		if !matched {
			failures = append(failures, "missing_any_required")
		}
	}
	if forbid := array(checks["must_not_contain"]); len(forbid) > 0 {
		for _, item := range forbid {
			needle := textValue(item)
			if containsParityText(responseText, lower, needle, exactCase) {
				failures = append(failures, "forbidden_present:"+needle)
			}
		}
	}
	jsonOnly, _ := checks["json_only"].(bool)
	expectedFields := object(checks["json_fields"])
	if jsonOnly || len(expectedFields) > 0 {
		var parsed Record
		if jsonOnly {
			trimmed := strings.TrimSpace(responseText)
			if trimmed != "" {
				if rec, err := DecodeRecord([]byte(trimmed)); err == nil && rec != nil {
					parsed = rec
				}
			}
			if parsed == nil {
				failures = append(failures, "non_pure_json_response")
			}
		} else {
			parsed = extractJSONObject(responseText)
			if parsed == nil {
				failures = append(failures, "invalid_json_response")
			}
		}
		if parsed != nil && len(expectedFields) > 0 {
			keys := make([]string, 0, len(expectedFields))
			for k := range expectedFields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				actual, exists := parsed[k]
				if !exists {
					failures = append(failures, "json_missing:"+k)
					continue
				}
				if !jsonFieldMatchesWithCase(expectedFields[k], actual, exactCase) {
					failures = append(failures, "json_mismatch:"+k)
				}
			}
		}
	}
	return failures
}

func extractJSONObject(raw string) Record {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if rec, err := DecodeRecord([]byte(trimmed)); err == nil && rec != nil {
		return rec
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '{' {
			continue
		}
		depth := 0
		inString := false
		escaped := false
		for j := i; j < len(trimmed); j++ {
			ch := trimmed[j]
			if inString {
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == '"' {
					inString = false
				}
				continue
			}
			if ch == '"' {
				inString = true
			} else if ch == '{' {
				depth++
			} else if ch == '}' {
				depth--
				if depth == 0 {
					if rec, err := DecodeRecord([]byte(trimmed[i : j+1])); err == nil && rec != nil {
						return rec
					}
					break
				}
			}
		}
	}
	return nil
}

func jsonFieldMatches(expected, actual any) bool {
	return jsonFieldMatchesWithCase(expected, actual, false)
}

func jsonFieldMatchesWithCase(expected, actual any, exactCase bool) bool {
	if expNum, ok := reportNumber(expected); ok {
		actNum, actOK := reportNumber(actual)
		return actOK && math.Abs(expNum-actNum) <= 1e-9
	}
	switch exp := expected.(type) {
	case bool:
		act, ok := actual.(bool)
		return ok && exp == act
	case string:
		act, ok := actual.(string)
		if !ok {
			return false
		}
		if exactCase {
			return exp == act
		}
		return strings.EqualFold(strings.TrimSpace(exp), strings.TrimSpace(act))
	default:
		expBytes, expErr := json.Marshal(expected)
		actBytes, actErr := json.Marshal(actual)
		return expErr == nil && actErr == nil && bytes.Equal(expBytes, actBytes)
	}
}

func validateConsumerChatEndpoint(raw string) (string, error) {
	cleaned, err := validateEndpoint(raw)
	if err != nil {
		return "", fmt.Errorf("--consumer-endpoint invalid: %w", err)
	}
	parsed, _ := url.Parse(cleaned)
	p := strings.TrimRight(parsed.Path, "/")
	switch {
	case strings.HasSuffix(p, "/chat/completions"):
		return cleaned, nil
	case strings.HasSuffix(p, "/v1"):
		return cleaned + "/chat/completions", nil
	default:
		return cleaned + "/v1/chat/completions", nil
	}
}

func requestConsumerChat(chatURL, model, apiKey, systemPrompt, userInput string, timeout time.Duration) (int, Record, string) {
	client, closeIdle := newDirectHTTPClient(timeout)
	defer closeIdle()
	return requestConsumerChatWithClient(client, chatURL, model, apiKey, systemPrompt, userInput)
}

func requestConsumerChatWithClient(client *http.Client, chatURL, model, apiKey, systemPrompt, userInput string) (int, Record, string) {
	payload := Record{
		"model":       model,
		"temperature": 0,
		"max_tokens":  512,
		"messages": []Record{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userInput},
		},
	}
	var data bytes.Buffer
	if err := writeRecord(&data, payload); err != nil {
		return 0, Record{"response_error": "invalid_request"}, ""
	}
	req, err := http.NewRequest(http.MethodPost, chatURL, &data)
	if err != nil {
		return 0, Record{"response_error": "transport_error"}, ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return 0, Record{"response_error": "transport_error"}, ""
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return resp.StatusCode, Record{"response_error": "transport_error"}, ""
	}
	if len(raw) > maxResponseBytes {
		return resp.StatusCode, Record{"response_error": "response_too_large"}, ""
	}
	body, err := DecodeRecord(raw)
	if err != nil {
		return resp.StatusCode, Record{"response_error": "invalid_json"}, ""
	}
	return resp.StatusCode, body, extractConsumerMessageText(body)
}

func extractConsumerMessageText(body Record) string {
	choices := array(body["choices"])
	if len(choices) == 0 {
		return ""
	}
	first := object(choices[0])
	if first == nil {
		return ""
	}
	msg := object(first["message"])
	if msg == nil {
		return ""
	}
	if s, ok := msg["content"].(string); ok {
		return s
	}
	if parts := array(msg["content"]); len(parts) > 0 {
		var sb strings.Builder
		for _, part := range parts {
			m := object(part)
			if m != nil && nonempty(m["text"]) {
				sb.WriteString(textValue(m["text"]))
			}
		}
		return sb.String()
	}
	return ""
}

func parityCLI(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("babel-eval parity", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var o parityOptions
	var ids repeatedIDs
	flags.StringVar(&o.cases, "cases", "", "optional parity JSONL case file; default uses bundled parity cases")
	flags.BoolVar(&o.live, "live", false, "run live downstream parity evaluation")
	flags.StringVar(&o.endpoint, "endpoint", "", "Babel base URL, required for --live")
	flags.StringVar(&o.profile, "profile", "", "saved Babel compiler profile, required for --live")
	flags.StringVar(&o.consumerEndpoint, "consumer-endpoint", "", "consumer OpenAI-compatible endpoint URL, required for --live")
	flags.StringVar(&o.consumerModel, "consumer-model", "", "downstream LLM model name, required for --live")
	flags.StringVar(&o.consumerKeyEnv, "consumer-key-env", "", "environment variable holding consumer API key, required for --live")
	flags.StringVar(&o.strategy, "strategy", "", "optional compile strategy: auto, local, local_fast or deep")
	flags.StringVar(&o.tokenEncoding, "token-encoding", "", "estimate, cl100k_base or o200k_base")
	flags.Var(&ids, "case-id", "include this case ID; repeatable")
	flags.IntVar(&o.limit, "limit", 16, "maximum cases for --live, in file order")
	flags.IntVar(&o.concurrency, "concurrency", 1, "concurrent case workers for --live parity (1..8)")
	flags.IntVar(&o.maxRequests, "max-requests", 0, "explicit workload HTTP request budget for --live; no retries (does not cap downstream model calls)")
	seconds := flags.Float64("timeout", 60, "timeout for each HTTP request, in seconds")
	flags.StringVar(&o.output, "output", "", "new JSONL output file; required for --live")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "evaluation error:", err)
		return 1
	}
	if flags.NArg() != 0 {
		return fail(fmt.Errorf("unexpected positional arguments"))
	}
	if o.limit <= 0 || *seconds <= 0 || math.IsNaN(*seconds) || math.IsInf(*seconds, 0) ||
		*seconds >= float64(int64(^uint64(0)>>1))/float64(time.Second) {
		return fail(fmt.Errorf("--limit and --timeout must be positive and finite"))
	}
	if o.concurrency < 1 || o.concurrency > 8 {
		return fail(fmt.Errorf("--concurrency must be between 1 and 8"))
	}
	o.timeout = time.Duration(*seconds * float64(time.Second))
	if o.timeout <= 0 {
		return fail(fmt.Errorf("--timeout must be at least one nanosecond"))
	}
	if o.tokenEncoding != "" && o.tokenEncoding != "estimate" && o.tokenEncoding != "cl100k_base" && o.tokenEncoding != "o200k_base" {
		return fail(fmt.Errorf("unsupported --token-encoding"))
	}
	o.strategy = strings.ToLower(strings.TrimSpace(o.strategy))
	if o.strategy == "local_fast" {
		o.strategy = "local"
	}
	if o.strategy != "" && o.strategy != "auto" && o.strategy != "local" && o.strategy != "deep" {
		return fail(fmt.Errorf("unsupported --strategy"))
	}
	o.caseIDs = ids

	rows, datasetSHA, err := LoadParityCases(o.cases)
	if err != nil {
		return fail(err)
	}
	selectedIDs := make(map[string]bool, len(o.caseIDs))
	for _, id := range o.caseIDs {
		selectedIDs[id] = true
	}
	knownIDs := make(map[string]bool, len(rows))
	for _, c := range rows {
		knownIDs[textValue(c["id"])] = true
	}
	for id := range selectedIDs {
		if !knownIDs[id] {
			return fail(fmt.Errorf("unknown --case-id: %s", id))
		}
	}

	if !o.live {
		datasetName := "parity_cases.jsonl"
		if o.cases != "" {
			datasetName = filepath.Base(o.cases)
		}
		langs, cats := map[string]int{}, map[string]int{}
		for _, r := range rows {
			langs[textValue(r["language"])]++
			cats[textValue(r["category"])]++
		}
		summary := Record{
			"record_type":       "summary",
			"operation":         "parity_offline_check",
			"dataset":           datasetName,
			"dataset_sha256":    datasetSHA,
			"cases_total":       len(rows),
			"languages":         langs,
			"categories":        cats,
			"annotation_status": AnnotationStatus,
			"network_requests":  0,
		}
		if o.output != "" {
			if _, err := writeNewJSONLOutput(o.output, func(w io.Writer) (Record, error) {
				return summary, writeRecord(w, summary)
			}); err != nil {
				return fail(err)
			}
		}
		if err := writeRecord(stdout, summary); err != nil {
			return fail(err)
		}
		return 0
	}

	if strings.TrimSpace(o.endpoint) == "" || strings.TrimSpace(o.profile) == "" {
		return fail(fmt.Errorf("--live requires explicit --endpoint and --profile"))
	}
	if strings.TrimSpace(o.consumerEndpoint) == "" || strings.TrimSpace(o.consumerModel) == "" || strings.TrimSpace(o.consumerKeyEnv) == "" {
		return fail(fmt.Errorf("--live requires explicit --consumer-endpoint, --consumer-model, and --consumer-key-env"))
	}
	if o.maxRequests <= 0 {
		return fail(fmt.Errorf("--live requires positive --max-requests"))
	}
	if o.output == "" {
		return fail(fmt.Errorf("--live requires --output"))
	}
	babelEndpoint, err := validateEndpoint(o.endpoint)
	if err != nil {
		return fail(err)
	}
	o.endpoint = babelEndpoint
	consumerChatURL, err := validateConsumerChatEndpoint(o.consumerEndpoint)
	if err != nil {
		return fail(err)
	}
	consumerKey := strings.TrimSpace(os.Getenv(o.consumerKeyEnv))
	if consumerKey == "" {
		return fail(fmt.Errorf("environment variable %s is unset or empty", o.consumerKeyEnv))
	}

	var selected []Record
	for _, r := range rows {
		if len(selectedIDs) == 0 || selectedIDs[textValue(r["id"])] {
			selected = append(selected, r)
			if len(selected) == o.limit {
				break
			}
		}
	}
	summary, err := writeNewJSONLOutput(o.output, func(w io.Writer) (Record, error) {
		return runLiveParity(o, consumerChatURL, consumerKey, selected, datasetSHA, w)
	})
	if err != nil {
		return fail(err)
	}
	if err := writeRecord(stdout, summary); err != nil {
		return fail(err)
	}
	compileErrs, _ := integer(summary["compile_errors"])
	consumerErrs, _ := integer(summary["consumer_errors"])
	if compileErrs > 0 || consumerErrs > 0 {
		return 2
	}
	return 0
}

type parityCaseOutcome struct {
	rec              Record
	compileElapsedMS float64
	hasCompileSample bool
	origTokens       int64
	compiledTokens   int64
	hasTokenCounts   bool
	skippedBudget    int64
	compileErrors    int64
	consumerErrors   int64
	origPassed       bool
	compiledPassed   bool
	parityStatus     string
}

func runLiveParity(o parityOptions, consumerChatURL, consumerKey string, cases []Record, datasetSHA string, writer io.Writer) (Record, error) {
	if o.concurrency <= 0 {
		o.concurrency = 1
	}
	ids := make([]string, 0, len(cases))
	for _, c := range cases {
		ids = append(ids, textValue(c["id"]))
	}
	manifest := Record{
		"record_type":       "manifest",
		"format_version":    1,
		"started_at_utc":    time.Now().UTC().Format(time.RFC3339Nano),
		"annotation_status": AnnotationStatus,
		"dataset_sha256":    datasetSHA,
		"operation":         "parity_live",
		"endpoint":          o.endpoint,
		"profile":           o.profile,
		"consumer_endpoint": consumerChatURL,
		"consumer_model":    o.consumerModel,
		"consumer_key_env":  o.consumerKeyEnv,
		"strategy":          o.strategy,
		"token_encoding":    o.tokenEncoding,
		"concurrency":       o.concurrency,
		"planned_requests":  3 * len(cases),
		"max_requests":      o.maxRequests,
		"selected_case_ids": ids,
	}
	if err := writeRecord(writer, manifest); err != nil {
		return nil, err
	}

	var requestsUsed atomic.Int64
	reserveRequest := func() bool {
		for {
			cur := requestsUsed.Load()
			if cur >= int64(o.maxRequests) {
				return false
			}
			if requestsUsed.CompareAndSwap(cur, cur+1) {
				return true
			}
		}
	}

	client, closeIdle := newDirectHTTPClient(o.timeout)
	defer closeIdle()

	runOneCase := func(c Record) parityCaseOutcome {
		checks := object(c["expected_checks"])
		sysPrompt := textValue(c["system_prompt"])
		userInput := textValue(c["user_input"])

		rec := Record{
			"record_type":   "observation",
			"operation":     "parity_live",
			"case_id":       c["id"],
			"category":      c["category"],
			"language":      c["language"],
			"parity_status": "incomplete",
		}
		out := parityCaseOutcome{
			rec:          rec,
			parityStatus: "incomplete",
		}

		// Stage 1: compile system_prompt via Babel
		var compiledText string
		var compileOK bool
		if !reserveRequest() {
			out.skippedBudget += 3
			rec["compile"] = Record{"result": "not_run", "skip_reason": "budget_exhausted"}
			rec["baseline"] = Record{"result": "not_run", "skip_reason": "budget_exhausted"}
			rec["compiled_run"] = Record{"result": "not_run", "skip_reason": "budget_exhausted"}
			return out
		}
		compilePayload := Record{
			"text":        sysPrompt,
			"profile":     o.profile,
			"mode":        "mixed",
			"domains":     c["domains"],
			"verify":      false,
			"strict_gate": false,
			"no_cache":    true,
		}
		if o.strategy != "" {
			compilePayload["strategy"] = o.strategy
		}
		if o.tokenEncoding != "" {
			compilePayload["token_encoding"] = o.tokenEncoding
		}
		cStart := time.Now()
		cStatus, cBody := requestJSONWithClient(client, o.endpoint+"/api/compile", compilePayload)
		cElapsed := elapsed(cStart)
		out.compileElapsedMS = cElapsed * 1000.0
		out.hasCompileSample = true
		compileOK = cStatus == http.StatusOK && nonempty(cBody["compiled"])
		compileStage := Record{
			"http_status":     httpStatus(cStatus),
			"elapsed_seconds": cElapsed,
			"result":          "error",
		}
		if compileOK {
			compileStage["result"] = "api_success"
			compiledText = textValue(cBody["compiled"])
			if nonempty(cBody["strategy"]) {
				compileStage["strategy"] = cBody["strategy"]
			}
			if st := object(cBody["stats"]); st != nil {
				rec["stats"] = st
				origT, ok1 := integer(st["original_tokens"])
				compT, ok2 := integer(st["compiled_tokens"])
				if ok1 && ok2 && origT > 0 && compT >= 0 {
					out.origTokens = origT
					out.compiledTokens = compT
					out.hasTokenCounts = true
				}
			}
		} else {
			out.compileErrors++
		}
		rec["compile"] = compileStage

		// Stage 2: baseline consumer call (original system_prompt)
		var origDone, origPassed bool
		if !reserveRequest() {
			out.skippedBudget += 2
			rec["baseline"] = Record{"result": "not_run", "skip_reason": "budget_exhausted"}
			rec["compiled_run"] = Record{"result": "not_run", "skip_reason": "budget_exhausted"}
			return out
		}
		bStart := time.Now()
		bStatus, bBody, bText := requestConsumerChatWithClient(client, consumerChatURL, o.consumerModel, consumerKey, sysPrompt, userInput)
		bElapsed := elapsed(bStart)
		if bStatus == http.StatusOK && bText != "" {
			origDone = true
			fails := EvaluateParityChecks(checks, bText)
			origPassed = len(fails) == 0
			out.origPassed = origPassed
			rec["baseline"] = Record{
				"http_status":     bStatus,
				"elapsed_seconds": bElapsed,
				"passed":          origPassed,
				"failures":        fails,
				"usage":           bBody["usage"],
				"answer":          bText,
			}
		} else {
			out.consumerErrors++
			rec["baseline"] = Record{
				"http_status":     httpStatus(bStatus),
				"elapsed_seconds": bElapsed,
				"passed":          false,
				"error":           "consumer_request_failed",
			}
		}

		// Stage 3: compiled consumer call
		var compDone, compPassed bool
		if !compileOK {
			rec["compiled_run"] = Record{"result": "not_run", "skip_reason": "compile_unavailable"}
		} else if !reserveRequest() {
			out.skippedBudget++
			rec["compiled_run"] = Record{"result": "not_run", "skip_reason": "budget_exhausted"}
		} else {
			kStart := time.Now()
			kStatus, kBody, kText := requestConsumerChatWithClient(client, consumerChatURL, o.consumerModel, consumerKey, compiledText, userInput)
			kElapsed := elapsed(kStart)
			if kStatus == http.StatusOK && kText != "" {
				compDone = true
				fails := EvaluateParityChecks(checks, kText)
				compPassed = len(fails) == 0
				out.compiledPassed = compPassed
				rec["compiled_run"] = Record{
					"http_status":     kStatus,
					"elapsed_seconds": kElapsed,
					"passed":          compPassed,
					"failures":        fails,
					"usage":           kBody["usage"],
					"answer":          kText,
				}
			} else {
				out.consumerErrors++
				rec["compiled_run"] = Record{
					"http_status":     httpStatus(kStatus),
					"elapsed_seconds": kElapsed,
					"passed":          false,
					"error":           "consumer_request_failed",
				}
			}
		}

		if origDone && compDone {
			switch {
			case origPassed && compPassed:
				out.parityStatus = "preserved_pass"
			case !origPassed && compPassed:
				out.parityStatus = "improved_pass"
			case origPassed && !compPassed:
				out.parityStatus = "regressed"
			default:
				out.parityStatus = "both_failed"
			}
			rec["parity_status"] = out.parityStatus
		}
		return out
	}

	outcomes := make([]parityCaseOutcome, len(cases))
	workers := o.concurrency
	if workers > len(cases) {
		workers = len(cases)
	}
	if workers <= 1 {
		for i, c := range cases {
			outcomes[i] = runOneCase(c)
		}
	} else {
		var nextIdx atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(cases) {
						return
					}
					outcomes[idx] = runOneCase(cases[idx])
				}
			}()
		}
		wg.Wait()
	}

	var compileMS []float64
	var origTokTotal, compiledTokTotal int64
	var pairedOrigTokTotal, pairedCompiledTokTotal int64
	var compileErrors, consumerErrors, skippedBudget int64
	var origPassedAll, compiledPassedAll int64
	var preservedCount, improvedCount, regressedCount, bothFailedCount, incompleteCount int64

	for _, out := range outcomes {
		if out.hasCompileSample {
			compileMS = append(compileMS, out.compileElapsedMS)
		}
		if out.hasTokenCounts {
			origTokTotal += out.origTokens
			compiledTokTotal += out.compiledTokens
		}
		skippedBudget += out.skippedBudget
		compileErrors += out.compileErrors
		consumerErrors += out.consumerErrors
		if out.origPassed {
			origPassedAll++
		}
		if out.compiledPassed {
			compiledPassedAll++
		}
		isCompletePair := false
		switch out.parityStatus {
		case "preserved_pass":
			preservedCount++
			isCompletePair = true
		case "improved_pass":
			improvedCount++
			isCompletePair = true
		case "regressed":
			regressedCount++
			isCompletePair = true
		case "both_failed":
			bothFailedCount++
			isCompletePair = true
		default:
			incompleteCount++
		}
		if isCompletePair && out.hasTokenCounts {
			pairedOrigTokTotal += out.origTokens
			pairedCompiledTokTotal += out.compiledTokens
		}
		if err := writeRecord(writer, out.rec); err != nil {
			return nil, err
		}
	}

	requests := requestsUsed.Load()
	evaluatedPairs := preservedCount + improvedCount + regressedCount + bothFailedCount
	// Paired pass rates use only complete evaluated pairs so incomplete single-sided
	// runs can never push orig_pass_rate or compiled_pass_rate above 100%.
	pairedOrigPassed := preservedCount + regressedCount
	pairedCompiledPassed := preservedCount + improvedCount
	var origRate, compiledRate, parityRate, sameOrBetterRate, savingsPct any
	if evaluatedPairs > 0 {
		origRate = float64(pairedOrigPassed) / float64(evaluatedPairs)
		compiledRate = float64(pairedCompiledPassed) / float64(evaluatedPairs)
		sameOrBetterRate = float64(preservedCount+improvedCount) / float64(evaluatedPairs)
	}
	if pairedOrigPassed > 0 {
		parityRate = float64(preservedCount) / float64(pairedOrigPassed)
	}
	if pairedOrigTokTotal > 0 {
		savingsPct = math.Round(float64(pairedOrigTokTotal-pairedCompiledTokTotal)/float64(pairedOrigTokTotal)*10000) / 100
	}

	summary := Record{
		"record_type":                 "summary",
		"operation":                   "parity_live",
		"cases":                       len(cases),
		"evaluated_pairs":             evaluatedPairs,
		"requests":                    requests,
		"skipped_by_budget":           skippedBudget,
		"compile_errors":              compileErrors,
		"consumer_errors":             consumerErrors,
		"orig_passed":                 pairedOrigPassed,
		"compiled_passed":             pairedCompiledPassed,
		"orig_passed_all":             origPassedAll,
		"compiled_passed_all":         compiledPassedAll,
		"preserved_pass":              preservedCount,
		"improved_pass":               improvedCount,
		"regressed":                   regressedCount,
		"both_failed":                 bothFailedCount,
		"incomplete":                  incompleteCount,
		"orig_pass_rate":              origRate,
		"compiled_pass_rate":          compiledRate,
		"parity_preserved_rate":       parityRate,
		"same_or_better_rate":         sameOrBetterRate,
		"original_tokens_total":       origTokTotal,
		"compiled_tokens_total":       compiledTokTotal,
		"paired_original_tokens":      pairedOrigTokTotal,
		"paired_compiled_tokens":      pairedCompiledTokTotal,
		"effective_savings_tokens":    pairedOrigTokTotal - pairedCompiledTokTotal,
		"effective_token_savings_pct": savingsPct,
		"compile_latency":             computeLatencyStats(compileMS),
	}
	return summary, writeRecord(writer, summary)
}
