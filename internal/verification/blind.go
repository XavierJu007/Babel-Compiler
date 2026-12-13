package verification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// RunBlind executes the 3-stage blind validation pipeline:
// 1. local_checks (deterministic literal/numeric/modal guards)
// 2. reader (independent candidate-only extraction + grounding checks)
// 3. comparator (original vs reading audit)
func RunBlind(ctx context.Context, reader, comparator Caller, readerPrompt, comparatorPrompt, orig, candidate string, required []string) ValidationResult {
	if ctx == nil {
		ctx = context.Background()
	}
	result := NewResult("not_run", "blind_read")
	result.PolicyVersion = BlindPolicyVersion
	readerModel := ""
	if reader != nil {
		readerModel = reader.ModelName()
	}
	compModel := ""
	if comparator != nil {
		compModel = comparator.ModelName()
	}
	result.Stages = []ValidationStage{
		{Name: "local_checks", Status: "not_run", PolicyVersion: PolicyVersion, Issues: []string{}},
		{Name: "reader", Status: "not_run", Model: readerModel, PolicyVersion: "blind-reader-v1", Issues: []string{}},
		{Name: "comparator", Status: "not_run", Model: compModel, PolicyVersion: "blind-comparator-v1", Issues: []string{}},
	}
	finish := func(stage int, status string, issues ...string) ValidationResult {
		result.Status = status
		result.Issues = append([]string{}, issues...)
		result.Stages[stage].Status = status
		result.Stages[stage].Issues = append([]string{}, issues...)
		return result
	}
	if err := ctx.Err(); err != nil {
		return finish(0, "error", err.Error())
	}
	if strings.TrimSpace(orig) == "" || strings.TrimSpace(candidate) == "" || !utf8.ValidString(orig) || !utf8.ValidString(candidate) {
		return finish(0, "failed", "原文和候选必须是非空 UTF-8 文本")
	}
	if issues := CheckDeterministicInvariants(orig, candidate, required); len(issues) > 0 {
		return finish(0, "failed", issues...)
	}
	result.Stages[0].Status = "completed"

	if err := ctx.Err(); err != nil {
		return finish(1, "error", "独立阅读服务异常: "+err.Error())
	}
	if reader == nil {
		return finish(1, "error", "独立阅读服务异常: 未提供阅读器调用器")
	}
	readerInput, _ := json.Marshal(struct {
		Candidate string `json:"candidate"`
	}{candidate})
	started := time.Now()
	raw, err := reader.Call(ctx, readerPrompt, string(readerInput), 0.0, 0)
	result.Stages[1].DurationMS = time.Since(started).Milliseconds()
	if err != nil {
		return finish(1, "error", "独立阅读服务异常: "+err.Error())
	}
	reading, err := ParseBlindReading(raw)
	if err != nil {
		return finish(1, "error", "独立阅读响应格式错误: "+err.Error())
	}
	result.Stages[1].Reading = &reading
	if issues := CheckBlindReadingGrounding(reading, candidate); len(issues) > 0 {
		return finish(1, "failed", issues...)
	}
	result.Stages[1].Status = "completed"

	if err := ctx.Err(); err != nil {
		return finish(2, "error", "独立阅读对照服务异常: "+err.Error())
	}
	if comparator == nil {
		return finish(2, "error", "独立阅读对照服务异常: 未提供对照器调用器")
	}
	comparatorInput, _ := json.Marshal(struct {
		Original string       `json:"original"`
		Reading  BlindReading `json:"reading"`
	}{orig, reading})
	started = time.Now()
	raw, err = comparator.Call(ctx, comparatorPrompt, string(comparatorInput), 0.0, 2048)
	result.Stages[2].DurationMS = time.Since(started).Milliseconds()
	if err != nil {
		return finish(2, "error", "独立阅读对照服务异常: "+err.Error())
	}
	passed, issues, err := ParseAuditResult(raw)
	if err != nil {
		return finish(2, "error", "独立阅读对照响应格式错误: "+err.Error())
	}
	if !passed {
		if len(issues) == 0 {
			issues = []string{"独立阅读对照未通过，未提供具体原因"}
		}
		return finish(2, "failed", issues...)
	}
	return finish(2, "passed")
}

var jsonNullBytes = []byte("null")

func isJSONNull(data []byte) bool {
	return bytes.Equal(bytes.TrimSpace(data), jsonNullBytes)
}

type optString struct{ val string }

func (o *optString) UnmarshalJSON(data []byte) error {
	if isJSONNull(data) {
		return fmt.Errorf("字符串字段不可为 null")
	}
	return json.Unmarshal(data, &o.val)
}

type optBool struct{ val bool }

func (o *optBool) UnmarshalJSON(data []byte) error {
	if isJSONNull(data) {
		return fmt.Errorf("布尔字段不可为 null")
	}
	return json.Unmarshal(data, &o.val)
}

type optStringSlice struct{ val []string }

func (o *optStringSlice) UnmarshalJSON(data []byte) error {
	if isJSONNull(data) {
		return fmt.Errorf("字符串数组字段不可为 null")
	}
	var items []*string
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	if items == nil {
		return fmt.Errorf("字符串数组字段不可为 null")
	}
	out := make([]string, len(items))
	for i, p := range items {
		if p == nil {
			return fmt.Errorf("数组元素不可为 null")
		}
		out[i] = *p
	}
	o.val = out
	return nil
}

type optQuantitySlice struct{ val []blindQuantityWire }

func (o *optQuantitySlice) UnmarshalJSON(data []byte) error {
	if isJSONNull(data) {
		return fmt.Errorf("quantities 不可为 null")
	}
	var items []*blindQuantityWire
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	if items == nil {
		return fmt.Errorf("quantities 不可为 null")
	}
	out := make([]blindQuantityWire, len(items))
	for i, p := range items {
		if p == nil {
			return fmt.Errorf("quantities[%d] 不可为 null", i)
		}
		out[i] = *p
	}
	o.val = out
	return nil
}

type blindReadingWire struct {
	SchemaVersion *int                  `json:"schema_version"`
	Entities      optStringSlice        `json:"entities"`
	Relations     *[]*blindRelationWire `json:"relations"`
	Ambiguities   optStringSlice        `json:"ambiguities"`
}

type blindRelationWire struct {
	Subject    optString        `json:"subject"`
	Relation   *string          `json:"relation"`
	Object     optString        `json:"object"`
	Conditions optStringSlice   `json:"conditions"`
	Scope      optString        `json:"scope"`
	Modality   *string          `json:"modality"`
	Negated    optBool          `json:"negated"`
	Quantities optQuantitySlice `json:"quantities"`
	Evidence   *string          `json:"evidence"`
}

type blindQuantityWire struct {
	Value      *string   `json:"value"`
	Unit       optString `json:"unit"`
	Comparison optString `json:"comparison"`
	AppliesTo  *string   `json:"applies_to"`
}

func unwrapSingleJSONFence(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "```") || !strings.HasSuffix(trimmed, "```") {
		return trimmed
	}
	nl := strings.IndexByte(trimmed, '\n')
	if nl < 0 || nl >= len(trimmed)-3 {
		return trimmed
	}
	lang := strings.TrimSpace(trimmed[3:nl])
	if lang != "" && !strings.EqualFold(lang, "json") {
		return trimmed
	}
	inner := strings.TrimSuffix(trimmed[nl+1:], "```")
	for rest := inner; rest != ""; {
		line := rest
		if next := strings.IndexByte(rest, '\n'); next >= 0 {
			line = rest[:next]
			rest = rest[next+1:]
		} else {
			rest = ""
		}
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			return trimmed
		}
	}
	return strings.TrimSpace(inner)
}

// ParseBlindReading strictly parses and validates the schema-1 JSON output of the blind reader.
func ParseBlindReading(raw string) (BlindReading, error) {
	var result BlindReading
	if len(raw) > 256*1024 || !utf8.ValidString(raw) {
		return result, fmt.Errorf("响应过大或不是有效 UTF-8")
	}
	unwrapped := unwrapSingleJSONFence(raw)
	if !strings.HasPrefix(unwrapped, "{") {
		return result, fmt.Errorf("响应必须是 JSON 对象")
	}
	checker := json.NewDecoder(strings.NewReader(unwrapped))
	if err := checkBlindJSONKeys(checker, 0); err != nil {
		return result, err
	}
	if _, err := checker.Token(); err != io.EOF {
		return result, fmt.Errorf("响应包含多余内容")
	}
	decoder := json.NewDecoder(strings.NewReader(unwrapped))
	decoder.DisallowUnknownFields()
	var wire blindReadingWire
	if err := decoder.Decode(&wire); err != nil {
		return result, err
	}
	if wire.SchemaVersion == nil || *wire.SchemaVersion != 1 || wire.Relations == nil {
		return result, fmt.Errorf("必须提供 schema_version=1 与 relations，且不可为 null")
	}
	entities := wire.Entities.val
	if entities == nil {
		entities = []string{}
	}
	ambiguities := wire.Ambiguities.val
	if ambiguities == nil {
		ambiguities = []string{}
	}
	if err := checkBlindStrings(entities, 256); err != nil {
		return result, fmt.Errorf("entities: %w", err)
	}
	if err := checkBlindStrings(ambiguities, 256); err != nil {
		return result, fmt.Errorf("ambiguities: %w", err)
	}
	if len(*wire.Relations) > 256 {
		return result, fmt.Errorf("relations 超过 256 项")
	}
	result = BlindReading{1, entities, make([]BlindRelation, 0, len(*wire.Relations)), ambiguities}
	for i, r := range *wire.Relations {
		if r == nil {
			return BlindReading{}, fmt.Errorf("relations[%d] 不可为 null", i)
		}
		if r.Relation == nil || r.Modality == nil || r.Evidence == nil {
			return BlindReading{}, fmt.Errorf("relations[%d] 缺少必填字段或包含 null", i)
		}
		if strings.TrimSpace(*r.Relation) == "" || strings.TrimSpace(*r.Evidence) == "" {
			return BlindReading{}, fmt.Errorf("relations[%d] 的 relation/evidence 必须为非空字符串", i)
		}
		switch *r.Modality {
		case "fact", "obligation", "prohibition", "permission", "recommendation", "negative_recommendation", "exemption", "capability", "uncertain", "unknown":
		default:
			return BlindReading{}, fmt.Errorf("relations[%d] 的 modality 无效", i)
		}
		conditions := r.Conditions.val
		if conditions == nil {
			conditions = []string{}
		}
		if err := checkBlindStrings(conditions, 64); err != nil {
			return BlindReading{}, fmt.Errorf("relations[%d].conditions: %w", i, err)
		}
		if len(r.Quantities.val) > 64 {
			return BlindReading{}, fmt.Errorf("relations[%d].quantities 超过 64 项", i)
		}
		relation := BlindRelation{
			Subject: r.Subject.val, Relation: *r.Relation, Object: r.Object.val,
			Conditions: conditions, Scope: r.Scope.val, Modality: *r.Modality,
			Negated: r.Negated.val, Quantities: make([]BlindQuantity, 0, len(r.Quantities.val)), Evidence: *r.Evidence,
		}
		for j, q := range r.Quantities.val {
			if q.Value == nil || q.AppliesTo == nil || strings.TrimSpace(*q.Value) == "" || strings.TrimSpace(*q.AppliesTo) == "" {
				return BlindReading{}, fmt.Errorf("relations[%d].quantities[%d] 缺少必填字段、包含 null 或为空", i, j)
			}
			relation.Quantities = append(relation.Quantities, BlindQuantity{
				Value: *q.Value, Unit: q.Unit.val, Comparison: q.Comparison.val, AppliesTo: *q.AppliesTo,
			})
		}
		result.Relations = append(result.Relations, relation)
	}
	return result, nil
}

func checkBlindStrings(values []string, limit int) error {
	if len(values) > limit {
		return fmt.Errorf("数组超过 %d 项", limit)
	}
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("数组元素必须为非空字符串")
		}
	}
	return nil
}

func blindJSONKeyBit(key string) uint32 {
	switch key {
	case "schema_version":
		return 1 << 0
	case "entities":
		return 1 << 1
	case "relations":
		return 1 << 2
	case "ambiguities":
		return 1 << 3
	case "subject":
		return 1 << 4
	case "relation":
		return 1 << 5
	case "object":
		return 1 << 6
	case "conditions":
		return 1 << 7
	case "scope":
		return 1 << 8
	case "modality":
		return 1 << 9
	case "negated":
		return 1 << 10
	case "quantities":
		return 1 << 11
	case "evidence":
		return 1 << 12
	case "value":
		return 1 << 13
	case "unit":
		return 1 << 14
	case "comparison":
		return 1 << 15
	case "applies_to":
		return 1 << 16
	default:
		return 0
	}
}

func checkBlindJSONKeys(decoder *json.Decoder, depth int) error {
	if depth > 32 {
		return fmt.Errorf("JSON 嵌套过深")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		var seen uint32
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("JSON 包含重复或无效字段: %v", keyToken)
			}
			bit := blindJSONKeyBit(key)
			if bit == 0 {
				return fmt.Errorf("JSON 包含未知字段: %s", key)
			}
			if seen&bit != 0 {
				return fmt.Errorf("JSON 包含重复或无效字段: %v", keyToken)
			}
			seen |= bit
			if err := checkBlindJSONKeys(decoder, depth+1); err != nil {
				return err
			}
		}
		if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
			return fmt.Errorf("JSON 对象未正确结束")
		}
	case json.Delim('['):
		for decoder.More() {
			if err := checkBlindJSONKeys(decoder, depth+1); err != nil {
				return err
			}
		}
		if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
			return fmt.Errorf("JSON 数组未正确结束")
		}
	}
	return nil
}

func candidateContainsEntityNormalized(candidate, lowerCand, noBackticksCand, entity string) bool {
	if strings.Contains(candidate, entity) {
		return true
	}
	clean := strings.Trim(strings.TrimSpace(entity), "`\"'")
	if clean == "" {
		return false
	}
	if strings.Contains(candidate, clean) {
		return true
	}
	lowerClean := strings.ToLower(clean)
	if strings.Contains(lowerCand, lowerClean) {
		return true
	}
	noBackticksClean := strings.ReplaceAll(lowerClean, "`", "")
	return noBackticksClean != "" && strings.Contains(noBackticksCand, noBackticksClean)
}

// CheckBlindReadingGrounding verifies that every entity, evidence excerpt, modality, and quantity
// in a BlindReading is grounded literally in the candidate text.
func CheckBlindReadingGrounding(reading BlindReading, candidate string) []string {
	issues := []string{}
	if len(reading.Relations) == 0 {
		issues = append(issues, "阅读器未提取任何关系")
	}
	for _, ambiguity := range reading.Ambiguities {
		issues = append(issues, "独立阅读存在未决歧义: "+ambiguity)
	}
	var lowerCand, noBackticksCand string
	var lowerReady bool
	for _, entity := range reading.Entities {
		if strings.Contains(candidate, entity) {
			continue
		}
		clean := strings.Trim(strings.TrimSpace(entity), "`\"'")
		if clean == "" {
			issues = append(issues, "阅读器列出了候选中不存在的实体名称: "+entity)
			continue
		}
		if strings.Contains(candidate, clean) {
			continue
		}
		if !lowerReady {
			lowerCand = strings.ToLower(candidate)
			noBackticksCand = strings.ReplaceAll(lowerCand, "`", "")
			lowerReady = true
		}
		if !candidateContainsEntityNormalized(candidate, lowerCand, noBackticksCand, entity) {
			issues = append(issues, "阅读器列出了候选中不存在的实体名称: "+entity)
		}
	}
	for i, relation := range reading.Relations {
		if !strings.Contains(candidate, relation.Evidence) {
			issues = append(issues, fmt.Sprintf("关系 %d 的引文不在候选中", i+1))
			continue
		}
		if relation.Modality == "unknown" {
			issues = append(issues, fmt.Sprintf("关系 %d 的模态尚未确定", i+1))
		}
		action := NormalizeClause(relation.Relation + relation.Object)
		kind := relation.Modality
		if kind == "fact" && relation.Negated {
			kind = "factual_negation"
		}
		var normSubject string
		var normSubjectReady bool
		compatible, conflict := false, false
		for _, clause := range ConstraintClauses(relation.Evidence) {
			if clause.Body != action || clause.Kind == "ambiguous" || !clause.ScopeKnown || !unambiguousBlindMarker(clause.Marker) {
				continue
			}
			if len(relation.Conditions) > 0 || relation.Scope != "" {
				continue
			}
			if clause.Scope != "" {
				if !normSubjectReady {
					normSubject = NormalizeClause(relation.Subject)
					normSubjectReady = true
				}
				if clause.Scope != normSubject {
					continue
				}
			}
			if clause.Kind == kind || clause.Kind == "factual_negation" && relation.Negated {
				compatible = true
			} else {
				conflict = true
			}
		}
		if conflict && !compatible {
			issues = append(issues, fmt.Sprintf("关系 %d 的模态/否定与同一动作的引文冲突", i+1))
		}
		var evidenceNumSet map[string]struct{}
		for _, quantity := range relation.Quantities {
			found := strings.Contains(relation.Evidence, quantity.Value)
			if numbers := NumberOccurrences(quantity.Value); len(numbers) == 1 && numbers[0].Value == quantity.Value {
				if evidenceNumSet == nil {
					evNums := NumberOccurrences(relation.Evidence)
					evidenceNumSet = make(map[string]struct{}, len(evNums))
					for _, num := range evNums {
						evidenceNumSet[num.Value] = struct{}{}
					}
				}
				_, found = evidenceNumSet[quantity.Value]
			}
			if !found || !strings.Contains(relation.Evidence, quantity.Unit) || !strings.Contains(relation.Evidence, quantity.Comparison) {
				issues = append(issues, fmt.Sprintf("关系 %d 的数值、单位或比较词无对应字面引文", i+1))
			}
		}
	}
	return issues
}

func unambiguousBlindMarker(marker string) bool {
	switch strings.ToLower(strings.Join(strings.Fields(marker), " ")) {
	case "must", "shall", "must not", "shall not", "should", "should not", "not required to",
		"禁止", "不得", "严禁", "不允许", "允许", "必须", "务必", "应当", "须", "建议", "尚未", "未曾", "无需", "不必", "不得不", "不能不":
		return true
	default:
		return false
	}
}
