package verification

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// ParseAuditResult accepts strictly {"pass": bool, "missing": string[]}.
// Free-form text, missing/null fields, duplicate keys, unknown fields, and trailing data fail.
func ParseAuditResult(raw string) (bool, []string, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return false, nil, fmt.Errorf("审计响应必须是 JSON 对象")
	}
	seen := make(map[string]bool)
	var pass bool
	var missing []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return false, nil, err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return false, nil, fmt.Errorf("审计响应包含重复或无效字段")
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false, nil, err
		}
		switch key {
		case "pass":
			if string(value) != "true" && string(value) != "false" {
				return false, nil, fmt.Errorf("pass 必须是 boolean")
			}
			pass = string(value) == "true"
		case "missing":
			var entries []json.RawMessage
			if len(value) == 0 || value[0] != '[' || json.Unmarshal(value, &entries) != nil {
				return false, nil, fmt.Errorf("missing 必须是 string[]")
			}
			missing = []string{}
			for _, entry := range entries {
				var issue string
				if len(entry) == 0 || entry[0] != '"' || json.Unmarshal(entry, &issue) != nil || strings.TrimSpace(issue) == "" {
					return false, nil, fmt.Errorf("missing 必须包含非空字符串")
				}
				missing = append(missing, issue)
			}
		default:
			return false, nil, fmt.Errorf("审计响应包含未知字段: %s", key)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return false, nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return false, nil, fmt.Errorf("审计响应包含多余内容")
	}
	if !seen["pass"] || !seen["missing"] {
		return false, nil, fmt.Errorf("审计响应缺少 pass 或 missing")
	}
	return pass && len(missing) == 0, missing, nil
}

// RunCompare executes deterministic local guards followed by an LLM comparison check.
func RunCompare(ctx context.Context, caller Caller, gatePrompt, orig, comp string, requiredKeywords []string) ValidationResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return NewResult("error", "llm_compare", err.Error())
	}
	if failures := CheckDeterministicInvariants(orig, comp, requiredKeywords); len(failures) > 0 {
		return NewResult("failed", "local_checks", failures...)
	}
	if caller == nil {
		return NewResult("error", "llm_compare", "未提供校验模型调用器")
	}
	data, _ := json.Marshal(map[string]string{"original": orig, "candidate": comp})
	raw, err := caller.Call(ctx, gatePrompt, string(data), 0.0, 2048)
	if err != nil {
		return NewResult("error", "llm_compare", err.Error())
	}
	passed, issues, err := ParseAuditResult(raw)
	if err != nil {
		return NewResult("error", "llm_compare", "审计响应格式错误: "+err.Error())
	}
	if !passed {
		if len(issues) == 0 {
			issues = []string{"审计未通过，未提供具体原因"}
		}
		return NewResult("failed", "llm_compare", issues...)
	}
	return NewResult("passed", "llm_compare")
}
