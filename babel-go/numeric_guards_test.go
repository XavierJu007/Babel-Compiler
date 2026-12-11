package main

import (
	"bufio"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestNumericGuardThresholdGraphReordering(t *testing.T) {
	// The zh-threshold-range evaluation fixture uses a left numeric operand for
	// the lower bound and a right numeric operand for the upper bound.
	const source = "报销金额大于或等于5000元且小于10000元时，必须由部门主管审批；金额等于10000元时由财务总监审批。"
	const candidate = "5000 元 <= 报销金额 < 10000 元：须部门主管审批；报销金额 = 10000 元：须财务总监审批。"
	if failures := checkDeterministicInvariants(source, candidate, nil); len(failures) != 0 {
		t.Fatalf("ordinary graph reordering rejected: %v\nsource numbers: %+v\ncandidate numbers: %+v", failures, numberOccurrences(source), numberOccurrences(candidate))
	}
	for _, mutation := range []string{
		"5000 元 < 报销金额 < 10000 元：须部门主管审批；金额 = 10000 元：须财务总监审批。",
		"5000 千元 <= 报销金额 < 10000 千元：须部门主管审批；金额 = 10000 千元：须财务总监审批。",
	} {
		if failures := checkDeterministicInvariants(source, mutation, nil); len(failures) == 0 {
			t.Fatalf("known boundary/unit mutation accepted locally: %s", mutation)
		}
	}
}

func TestNumericGuardPublicOperandOrders(t *testing.T) {
	for _, tc := range []struct{ source, candidate string }{
		{"count >= 5", "5 <= count"},
		{"count ≥ 5", "5 ≤ count"},
		{"5 < count", "count > 5"},
		{"count <= -5", "-5 >= count"},
		{"count > +5", "+5 < count"},
		{"count != 5", "5 != count"},
		{"duration <= 30 seconds", "30 seconds >= duration"},
		{"amount is greater than or equal to 5", "5 <= amount"},
		{"amount is less than or equal to 5", "5 >= amount"},
		{"-5 <= count < +5", "+5 > count >= -5"},
		// Unit scope and operator phrasing are not determined by this lexer.
		{"超时 30 秒", "超时（秒）: 30"},
		{"count >= 5", "count 的闭区间下界：5"},
		{"count >= 5", "闭区间下界：5 -> count"},
		{"count is not less than 5", "count >= 5"},
		{"金额不能大于5000元", "金额 <= 5000 元"},
		{"not (5 < x)", "x <= 5"},
	} {
		t.Run(tc.source+" to "+tc.candidate, func(t *testing.T) {
			if failures := checkDeterministicInvariants(tc.source, tc.candidate, nil); len(failures) != 0 {
				t.Fatalf("reordered/unknown relationship must reach model review: %v", failures)
			}
		})
	}
}

func TestNumericGuardRetainsExactAdjacentValues(t *testing.T) {
	got := numberOccurrences("5,5,50 -5,+5,-5")
	want := []numberOccurrence{{Value: "5"}, {Value: "5"}, {Value: "50"}, {Value: "-5"}, {Value: "+5"}, {Value: "-5"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v; want %+v", got, want)
	}
	for _, tc := range []struct{ source, candidate string }{
		{"Wait 5 seconds", "Wait 50 seconds"},
		{"states: 5,5,50", "states: 5,5"},
		{"offset >= -5", "-5 > offset"},
		{"offset >= -5", "offset >= 5"},
		{"count >= 5", "5 < count"},
		{"duration <= 30 seconds", "30 minutes >= duration"},
		{"x >= 5; y < 5", "5 <= x; 5 <= y"},
	} {
		t.Run(tc.source+" to "+tc.candidate, func(t *testing.T) {
			if failures := checkDeterministicInvariants(tc.source, tc.candidate, nil); len(failures) == 0 {
				t.Fatal("known numeric mutation was not rejected")
			}
		})
	}
}

func TestNumericGuardUnknownIsStillCompared(t *testing.T) {
	var calls atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeModelContent(w, `{"pass":false,"missing":["模型仍须检查数值绑定及条件范围"]}`)
	}))
	defer service.Close()
	p := Profile{APIKey: "test", BaseURL: service.URL, Model: "test-model"}
	result := runValidation(p, "count >= 5", "count 的闭区间下界：5", nil)
	if calls.Load() != 1 || result.Method != "llm_compare" || result.Status != "failed" {
		t.Fatalf("unknown numeric relation must reach the model, never pass locally: calls=%d result=%+v", calls.Load(), result)
	}
}

func TestNumericGuardReorderingReachesBlindReaderAndComparator(t *testing.T) {
	const source = "报销金额大于或等于5000元且小于10000元时，必须由部门主管审批；金额等于10000元时由财务总监审批。"
	const lowerRange = "5000 元 <= 报销金额 < 10000 元：须部门主管审批"
	const equality = "报销金额 = 10000 元：须财务总监审批。"
	const candidate = lowerRange + "；" + equality
	reading := BlindReading{
		SchemaVersion: 1, Entities: []string{"报销金额", "部门主管", "财务总监"}, Ambiguities: []string{},
		Relations: []BlindRelation{
			{Subject: "部门主管", Relation: "审批", Object: "报销金额", Conditions: []string{"5000 元 <= 报销金额 < 10000 元"}, Modality: "obligation", Evidence: lowerRange,
				Quantities: []BlindQuantity{{Value: "5000", Unit: "元", Comparison: "<=", AppliesTo: "报销金额"}, {Value: "10000", Unit: "元", Comparison: "<", AppliesTo: "报销金额"}}},
			{Subject: "财务总监", Relation: "审批", Object: "报销金额", Conditions: []string{"报销金额 = 10000 元"}, Modality: "obligation", Evidence: equality,
				Quantities: []BlindQuantity{{Value: "10000", Unit: "元", Comparison: "=", AppliesTo: "报销金额"}}},
		},
	}
	var readerCalls, comparatorCalls atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
			t.Error("invalid validation request")
			http.Error(w, "invalid request", 400)
			return
		}
		switch body.Messages[0].Content {
		case blindReaderPrompt:
			readerCalls.Add(1)
			writeModelContent(w, blindReadingJSON(t, reading))
		case blindComparatorPrompt:
			comparatorCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
		default:
			t.Error("unexpected validation stage")
			http.Error(w, "unexpected stage", 400)
		}
	}))
	defer service.Close()
	p := Profile{APIKey: "test", BaseURL: service.URL, Model: "test-model"}
	result := runBlindValidation(p, p, source, candidate, nil)
	if readerCalls.Load() != 1 || comparatorCalls.Load() != 1 || result.Status != "passed" {
		t.Fatalf("numeric helper broke blind grounding: reader=%d comparator=%d result=%+v", readerCalls.Load(), comparatorCalls.Load(), result)
	}
}

func TestNumericGuardRateUnits(t *testing.T) {
	source := "已知的系统限流阈值为每秒 20 次请求，超过按指数退避，最长等待 120 秒。"
	for _, equiv := range []string{
		"限流阈值20req/s，超限指数退避≤120s。",
		"限流阈值 20 qps，超限指数退避<=120秒。",
		"限流阈值 20次/s，超限指数退避<=120s。",
		"限流阈值 20次/秒，超限指数退避<=120s。",
	} {
		if failures := checkDeterministicInvariants(source, equiv, nil); len(failures) != 0 {
			t.Fatalf("equivalent rate expression rejected: %q -> %v\nsource: %+v\ncand: %+v",
				equiv, failures, numberOccurrences(source), numberOccurrences(equiv))
		}
	}
	for _, mutated := range []string{
		"限流阈值10req/s，超限指数退避≤120s。",
		"限流阈值20分钟，超限指数退避≤120s。",
	} {
		if failures := checkDeterministicInvariants(source, mutated, nil); len(failures) == 0 {
			t.Fatalf("mutated rate/unit unexpectedly passed: %q", mutated)
		}
	}
}

func TestNumericGuardHardenedUnitsAndOperators(t *testing.T) {
	for _, tc := range []struct{ name, source, equiv, mutated string }{
		{
			name:    "celsius vs fahrenheit",
			source:  "温度 >= -5.0 °C 且未超过 40 ℃。",
			equiv:   "温度≥-5.0℃∧温度<=40°C。",
			mutated: "温度 >= -5.0 °F 且未超过 40 °C。",
		},
		{
			name:    "binary byte units KiB vs MiB",
			source:  "单块大小不得低于 64 KiB 且不高于 16 MiB。",
			equiv:   "块大小: >=64KiB ∧ <=16MiB。",
			mutated: "块大小: >=64MiB ∧ <=16MiB。",
		},
		{
			name:    "calendar durations weeks months years",
			source:  "保留快照至少 2 周、日志 6 个月、审计归档 3 年。",
			equiv:   "快照>=2weeks; 日志=6months; 归档=3years。",
			mutated: "快照>=2months; 日志=6months; 归档=3years。",
		},
		{
			name:    "chinese and english comparison phrases",
			source:  "超时未超过 30 秒，成功率高于 95%，延迟低于 200ms。",
			equiv:   "超时<=30s, 成功率>95%, 延迟<200ms。",
			mutated: "超时<30s, 成功率>95%, 延迟<200ms。",
		},
		{
			name:    "english no more than / no less than / more than",
			source:  "Allow no more than 5 retries, no less than 2 approvals, and reject payloads more than 10 MiB.",
			equiv:   "retries<=5; approvals>=2; payload>10MiB->reject.",
			mutated: "retries<5; approvals>=2; payload>10MiB->reject.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.equiv, nil); len(issues) != 0 {
				t.Fatalf("equivalent numeric rewrite rejected: %v", issues)
			}
			if issues := checkDeterministicInvariants(tc.source, tc.mutated, nil); len(issues) == 0 {
				t.Fatalf("mutated numeric unit/operator escaped local check: %q -> %q", tc.source, tc.mutated)
			}
		})
	}
}

func TestNumericGuardBilingualOperatorsRatesBytes3DAndBackticks(t *testing.T) {
	for _, tc := range []struct{ name, source, equiv, mutated string }{
		{
			name:    "bu dayu operator",
			source:  "金额不大于 100 元。",
			equiv:   "金额<=100元。",
			mutated: "金额 > 100 元。",
		},
		{
			name:    "bu xiaoyu operator",
			source:  "金额不小于 100 元。",
			equiv:   "金额>=100元。",
			mutated: "金额 < 100 元。",
		},
		{
			name:    "bu de chao guo operator",
			source:  "总超时时间不得超过 30 秒。",
			equiv:   "总超时<=30s。",
			mutated: "总超时 > 30 s。",
		},
		{
			name:    "zui duo operator",
			source:  "最多 3 次尝试。",
			equiv:   "<=3次尝试。",
			mutated: "至少 3 次尝试。",
		},
		{
			name:    "per second with intervening verb",
			source:  "每秒允许 50 次请求。",
			equiv:   "50req/s。",
			mutated: "50req/min。",
		},
		{
			name:    "per minute vs per hour",
			source:  "每分钟不超过 3 次。",
			equiv:   "<=3次/min。",
			mutated: "每小时不超过 3 次。",
		},
		{
			name:    "rate unit slash min vs slash h",
			source:  "限流3次/min。",
			equiv:   "限流3rpm。",
			mutated: "限流3次/h。",
		},
		{
			name:    "bytes vs B equivalence",
			source:  "请求体不超过 10 bytes。",
			equiv:   "请求体<=10 B。",
			mutated: "请求体<=10 KiB。",
		},
		{
			name:    "3D not folded to days",
			source:  "上传 3D模型。",
			equiv:   "upload 3D model.",
			mutated: "上传 3天模型。",
		},
		{
			name:    "backticked subjects swap",
			source:  "配置 `connect_timeout` <= 5s 且 `read_timeout` <= 30s。",
			equiv:   "`connect_timeout`<=5s ∧ `read_timeout`<=30s。",
			mutated: "`connect_timeout`<=30s ∧ `read_timeout`<=5s。",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.equiv, nil); len(issues) != 0 {
				t.Fatalf("equivalent numeric expression rejected: %v\nsrc=%+v\neq=%+v", issues, numberOccurrences(tc.source), numberOccurrences(tc.equiv))
			}
			if issues := checkDeterministicInvariants(tc.source, tc.mutated, nil); len(issues) == 0 {
				t.Fatalf("mutated numeric expression escaped check: %q -> %q", tc.source, tc.mutated)
			}
		})
	}
}

var (
	legacyStandaloneNumRegex          = regexp.MustCompile(`[+-]?\d+(?:\.\d+)*(?:[eE][+-]?\d+)?%?`)
	legacyNumberUnitRegex             = regexp.MustCompile(`(?i)^\s*(milliseconds?|seconds?|minutes?|hours?|days?|weeks?|months?|years?|bytes?|reqs/s|req/s|ops/s|reqs/min|req/min|reqs/h|req/h|次/秒|次/s|次/分钟|次/min|次/小时|次/h|次/天|次/d|kbps|mbps|gbps|bps|qps|rps|tps|rpm|fps|khz|mhz|ghz|reqs|req|hz|px|pt|rem|em|ms|min|sec|kib|mib|gib|tib|kb|mb|gb|tb|usd|cny|rmb|eur|gbp|jpy|°c|°f|℃|℉|s|h|d|b|毫秒|分钟|小时|字节|个月|周|年|秒|天|次|(?:千|万|亿)?元)`)
	legacyPerSecondPrefixRE           = regexp.MustCompile(`(?i)(?:每秒|per\s+second|/\s*s)$`)
	legacyNumberOperatorRegex         = regexp.MustCompile(`(?i)([<>=!≤≥≠+\-]+|大于(?:或)?等于|小于(?:或)?等于|不低于|不少于|不小于|至少|未超过|不得超过|不超过|不高于|不大于|至多|最多|超过|高于|大于|低于|小于|等于|\b(?:at\s+least|at\s+most|no\s+less\s+than|no\s+more\s+than|greater\s+than(?:\s+or\s+equal\s+to)?|less\s+than(?:\s+or\s+equal\s+to)?|more\s+than|fewer\s+than))\s*$`)
	legacyNumberTrailingOperatorRegex = regexp.MustCompile(`^\s*([<>=!≤≥≠+\-]+)`)
)

func legacyMatchNumberOperator(before string) (op string, opStart int, trimEnd int, ok bool) {
	trimEnd = len(before)
	for trimEnd > 0 && isRE2Space(before[trimEnd-1]) {
		trimEnd--
	}
	if trimEnd == 0 {
		return "", -1, 0, false
	}
	if idx := legacyNumberOperatorRegex.FindStringSubmatchIndex(before[:trimEnd]); len(idx) >= 4 {
		return before[idx[2]:idx[3]], idx[2], trimEnd, true
	}
	return "", -1, trimEnd, false
}

func legacyMatchTrailingNumberOperator(after string) string {
	if m := legacyNumberTrailingOperatorRegex.FindStringSubmatch(after); len(m) > 1 {
		return m[1]
	}
	return ""
}

func legacyNormalizeNumberOperator(op string) string {
	switch strings.ToLower(strings.Join(strings.Fields(op), " ")) {
	case "≥", "不低于", "不少于", "不小于", "至少", "大于等于", "大于或等于", "at least", "no less than", "greater than or equal to":
		return ">="
	case "≤", "未超过", "不得超过", "不超过", "不高于", "不大于", "至多", "最多", "小于等于", "小于或等于", "at most", "no more than", "less than or equal to":
		return "<="
	case "≠":
		return "!="
	case "超过", "高于", "大于", "greater than", "more than":
		return ">"
	case "低于", "小于", "less than", "fewer than":
		return "<"
	case "等于", "==":
		return "="
	case ">=", "<=", "!=", ">", "<", "=":
		return op
	default:
		return ""
	}
}

func legacyAdjacentNumberOperatorWithLoc(before, after string) (op string, opStart int, trimEnd int) {
	left, right := "", ""
	scopePrefix := before
	var rawOp string
	var hasOp bool
	rawOp, opStart, trimEnd, hasOp = legacyMatchNumberOperator(before)
	if hasOp {
		left = legacyNormalizeNumberOperator(rawOp)
		scopePrefix = strings.TrimSuffix(strings.TrimSpace(before), rawOp)
	}
	if trailing := legacyMatchTrailingNumberOperator(after); trailing != "" {
		right = reverseNumberOperator(legacyNormalizeNumberOperator(trailing))
	}
	if left == "" && right == "" {
		return "", opStart, trimEnd
	}
	if numberNegationUncertain(scopePrefix) {
		return "", opStart, trimEnd
	}
	scopePrefix = localClausePrefix(scopePrefix)
	if scopePrefix != "" {
		for offset := 0; offset < len(scopePrefix); {
			loc := legacyConstraintMarkerRegex.FindStringIndex(scopePrefix[offset:])
			if loc == nil {
				break
			}
			marker := scopePrefix[offset+loc[0] : offset+loc[1]]
			switch legacyConstraintKind(marker) {
			case "prohibition", "factual_negation", "negative_recommendation", "exemption", "ambiguous":
				return "", opStart, trimEnd
			}
			if loc[1] == 0 {
				offset++
			} else {
				offset += loc[1]
			}
		}
	}
	if left != "" && right != "" && left != right {
		return "", opStart, trimEnd
	}
	if left != "" {
		return left, opStart, trimEnd
	}
	return right, opStart, trimEnd
}

func legacyNormalizeNumberUnit(unit string) string {
	if unit == "B" {
		return "byte"
	}
	switch strings.ToLower(unit) {
	case "millisecond", "milliseconds", "ms", "毫秒":
		return "ms"
	case "second", "seconds", "sec", "s", "秒":
		return "s"
	case "minute", "minutes", "min", "分钟":
		return "min"
	case "hour", "hours", "h", "小时":
		return "h"
	case "day", "days", "d", "天":
		return "d"
	case "week", "weeks", "周":
		return "week"
	case "month", "months", "个月":
		return "month"
	case "year", "years", "年":
		return "year"
	case "byte", "bytes", "字节":
		return "byte"
	case "kib":
		return "KiB"
	case "mib":
		return "MiB"
	case "gib":
		return "GiB"
	case "tib":
		return "TiB"
	case "°c", "℃":
		return "°C"
	case "°f", "℉":
		return "°F"
	case "req/s", "reqs/s", "qps", "rps", "次/秒", "次/s":
		return "req/s"
	case "req/min", "reqs/min", "rpm", "次/分钟", "次/min":
		return "req/min"
	case "req/h", "reqs/h", "次/小时", "次/h":
		return "req/h"
	case "次/天", "次/d":
		return "req/d"
	default:
		return unit
	}
}

func legacyNumberOccurrences(s string) []numberOccurrence {
	if !hasASCIIDigit(s) {
		return nil
	}
	locs := legacyStandaloneNumRegex.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return nil
	}
	var labels [][2]int
	if hasPotentialNumberedOutline(s) {
		labels = structuralNumberSpans(s)
	}
	var result []numberOccurrence
	labelIdx := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		for labelIdx < len(labels) && labels[labelIdx][1] <= start {
			labelIdx++
		}
		if labelIdx < len(labels) && start >= labels[labelIdx][0] && end <= labels[labelIdx][1] {
			continue
		}
		if start > 0 && (s[start] == '-' || s[start] == '+') && s[start-1] >= '0' && s[start-1] <= '9' {
			start++
		}
		if start > 0 && isASCIIIdentifier(s[start-1]) {
			continue
		}
		unit, unitEnd := "", end
		unitLimit := end + 32
		if unitLimit >= len(s) {
			unitLimit = len(s)
		} else {
			for unitLimit > end && !utf8.RuneStart(s[unitLimit]) {
				unitLimit--
			}
		}
		unitAdjacent := false
		if idx := legacyNumberUnitRegex.FindStringSubmatchIndex(s[end:unitLimit]); len(idx) >= 4 {
			unit = s[end+idx[2] : end+idx[3]]
			unitEnd = end + idx[1]
			unitAdjacent = idx[2] == 0
			if unitEnd < len(s) && isASCIIIdentifier(s[unitEnd]) {
				unit = ""
				unitEnd = end
				unitAdjacent = false
			}
		}
		if end < len(s) && isASCIIIdentifier(s[end]) && unit == "" {
			continue
		}
		prefixStart := 0
		if start > maxNumericWindowBytes {
			prefixStart = start - maxNumericWindowBytes
			for prefixStart < start && !utf8.RuneStart(s[prefixStart]) {
				prefixStart++
			}
		}
		suffixEnd := len(s)
		if unitEnd+maxNumericWindowBytes < suffixEnd {
			suffixEnd = unitEnd + maxNumericWindowBytes
			for suffixEnd > unitEnd && !utf8.RuneStart(s[suffixEnd]) {
				suffixEnd--
			}
		}
		prefix := s[prefixStart:start]
		suffix := s[unitEnd:suffixEnd]
		op, opStart, trimEnd := legacyAdjacentNumberOperatorWithLoc(prefix, suffix)
		subject := adjacentNumberSubjectWithLoc(prefix, op, opStart)
		normUnit := legacyNormalizeNumberUnit(unit)
		if unitAdjacent && unit == "D" {
			if unitEnd < len(s) {
				r, _ := utf8.DecodeRuneInString(s[unitEnd:])
				if unicode.Is(unicode.Han, r) || (r >= 'A' && r <= 'Z') || unicode.IsSpace(r) {
					normUnit = "D"
				}
			}
		}
		if normUnit == "次" {
			localPrefix := localClausePrefix(prefix)
			var prefixTrimmed string
			trailingNonASCII := false
			if trimEnd > 0 && prefix[trimEnd-1] >= utf8.RuneSelf {
				if r, _ := utf8.DecodeLastRuneInString(prefix[:trimEnd]); unicode.IsSpace(r) {
					trailingNonASCII = true
				}
			}
			if trailingNonASCII {
				prefixTrimmed = strings.TrimSpace(legacyNumberOperatorRegex.ReplaceAllString(strings.TrimSpace(prefix), ""))
			} else if opStart >= 0 {
				prefixTrimmed = strings.TrimSpace(prefix[:opStart])
			} else {
				prefixTrimmed = strings.TrimSpace(prefix)
			}
			switch {
			case strings.Contains(localPrefix, "每秒") || strings.Contains(localPrefix, "每s") || legacyPerSecondPrefixRE.MatchString(prefixTrimmed):
				normUnit = "req/s"
			case strings.Contains(localPrefix, "每分钟") || strings.Contains(localPrefix, "每分") || strings.Contains(localPrefix, "每min"):
				normUnit = "req/min"
			case strings.Contains(localPrefix, "每小时") || strings.Contains(localPrefix, "每h"):
				normUnit = "req/h"
			}
		}
		result = append(result, numberOccurrence{Value: s[start:end], Operator: op, Unit: normUnit, Subject: subject})
	}
	return result
}

func assertNumericGuardsParity(t *testing.T, label, s string) {
	t.Helper()
	gotSpans := appendStandaloneNumberSpans(nil, s)
	rawRegexSpans := legacyStandaloneNumRegex.FindAllStringIndex(s, -1)
	var wantSpans [][2]int
	for _, r := range rawRegexSpans {
		wantSpans = append(wantSpans, [2]int{r[0], r[1]})
	}
	if !reflect.DeepEqual(gotSpans, wantSpans) {
		t.Fatalf("standalone number spans mismatch (%s) for %q:\n got=%v\nwant=%v", label, s, gotSpans, wantSpans)
	}

	got := numberOccurrences(s)
	want := legacyNumberOccurrences(s)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("numberOccurrences parity mismatch (%s) for %q:\n got=%+v\nwant=%+v", label, s, got, want)
	}
}

func TestNumericGuardsScannerDifferentialParity(t *testing.T) {
	edgeInputs := []string{
		"",
		"plain English text without numbers.",
		"纯中文文本，没有数字。",
		"5,5,50 -5,+5,-5 +-5 1..2 1e+2.3 1.5E-3 5%% 5. 127.0.0.1 v2.1",
		"不大于 100 元; 不小于 100 元; 不得超过 30 秒; 最多 3 次; 至多 5 次; 至少 2 次; 大于或等于 5000 元; 小于或等于 10000 元。",
		"xno less than 5; xno more than 5; AT\t\nLEAST 5; Greater  Than\nOr\tEqual\nTo 5; Less Than Or Equal To 5; fewer than 3.",
		"5<=+x; 5≤+x; x+≤5; 5 --- x; 5 <= x; x <= 5; 5 >= x; 5 != x; x == 5; ¬(x >= 5); 金额不能大于5000元。",
		"每秒允许 50 次请求; per second >= 10 次; per\t\nsecond 20 次; / s 15 次; 每s 30 次; 每分钟 3 次; 每min 4 次; 每小时 5 次; 每h 6 次。",
		"3 次/min; 3 次/分钟; 3 次/h; 3 次/小时; 3 次/s; 3 次/秒; 3 次/d; 3 次/天; 20 req/min; 20 reqs/min; 20 reqs/s; 20 reqs/h; 20 ops/s。",
		"10 B; 10 bytes; 10 byte; 10字节; 10 gbp; 10 gb; 10 gbps; 10 GiB; 10 KiB; 10 MiB; 10 TiB; 3D模型; 3D model; 3d; 3天模型。",
		"-5.0 °C; 40 ℃; 100 °F; 100 ℉; 100 ms; 10 milliseconds; 2 weeks; 6 months; 3 years; 10 万元; 5 亿元; 2 千元; 1 元。",
		"配置 `connect_timeout` <= 5s 且 `read_timeout` <= 30s；限流每秒 <=\u3000 20 次；x\v<= 5。",
		buildRealCodingAgentSystemPrompt(),
	}
	for i, s := range edgeInputs {
		assertNumericGuardsParity(t, "edge-"+string(rune('0'+i%10)), s)
	}
	for _, h := range buildRealCodingAgentToolHistory() {
		assertNumericGuardsParity(t, "history-"+h.ID, h.Output)
	}

	f, err := os.Open(filepath.Join("..", "eval", "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var c evalBenchmarkCase
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("decode case: %v", err)
		}
		assertNumericGuardsParity(t, c.ID+"/source", c.Source)
		assertNumericGuardsParity(t, c.ID+"/valid", c.ValidCandidate)
		for _, m := range c.InvalidCandidates {
			assertNumericGuardsParity(t, c.ID+"/"+m.ID, m.Text)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}

	rng := rand.New(rand.NewSource(20261213))
	alphabet := []string{
		"0", "1", "5", "20", "100", ".", "+", "-", "e", "E", "%", " ", "\t", "\n", "\u3000", "\v",
		"<=", ">=", "!=", "==", "<", ">", "=", "≤", "≥", "≠",
		"不大于", "不小于", "不得超过", "不超过", "未超过", "不低于", "不少于", "不高于", "最多", "至多", "至少", "大于或等于", "小于或等于", "超过", "高于", "低于", "等于",
		"at", "least", "most", "no", "less", "more", "fewer", "than", "greater", "or", "equal", "to", "xno",
		"B", "b", "bytes", "byte", "KiB", "MiB", "GiB", "gbp", "gb", "gbps", "D", "d", "3D", "ms", "s", "min", "h", "sec", "seconds",
		"次/min", "次/分钟", "次/小时", "次/h", "次/s", "次/秒", "次/d", "次/天", "req/min", "reqs/s", "ops/s", "每秒", "每s", "每min", "每分钟", "每h", "每小时", "per", "second", "/", "次",
		"°C", "°F", "℃", "℉", "万元", "元", "模型", "`connect_timeout`", "`read_timeout`", "退款额", "不", "禁止", "¬", "(", ")", "，", "；",
	}
	for iter := 0; iter < 3000; iter++ {
		var b strings.Builder
		toks := 4 + rng.Intn(28)
		for k := 0; k < toks; k++ {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		assertNumericGuardsParity(t, "fuzz", b.String())
	}
}

