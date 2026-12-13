package evalrun

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// GenerateBenchmarkV1 deterministically constructs the exact 1,000-case fixed-version
// Babel Benchmark v1 dataset covering all 8 scenarios from Audit Section 5.2.
// Every case is honestly marked `rubric_verified_pending_human_review` with nil reviewer/reviewed_at.
func GenerateBenchmarkV1() []BenchmarkCase {
	cases := make([]BenchmarkCase, 0, BenchmarkTargetTotal)
	cases = append(cases, genCodingAgentMultiturn(200)...)
	cases = append(cases, genSystemPrompts(150)...)
	cases = append(cases, genToolCallsAndOutputs(200)...)
	cases = append(cases, genJSONSchemaConstraints(100)...)
	cases = append(cases, genBilingualZhEn(100)...)
	cases = append(cases, genNumericConditionalConstraints(100)...)
	cases = append(cases, genLongContext(100)...)
	cases = append(cases, genHighAmbiguity(50)...)
	return cases
}

// WriteBenchmarkDatasetJSONL validates and writes benchmark cases as canonical JSONL.
func WriteBenchmarkDatasetJSONL(path string, cases []BenchmarkCase) error {
	if err := VerifyBenchmarkDistribution(cases); err != nil {
		return err
	}
	for i, c := range cases {
		if err := ValidateBenchmarkCase(c); err != nil {
			return fmt.Errorf("case[%d] %s invalid: %w", i, c.ID, err)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	for _, c := range cases {
		if err := enc.Encode(c); err != nil {
			_ = f.Close()
			return err
		}
	}
	return f.Close()
}

var (
	benchProtocols = []string{"openai", "anthropic", "responses", "gemini"}

	benchServices = []string{
		"payments-ledger", "checkout-gateway", "identity-broker", "search-indexer",
		"billing-scheduler", "telemetry-ingestor", "artifact-registry", "webhook-dispatcher",
		"inventory-sync", "order-orchestrator", "fraud-scorer", "session-router",
		"catalog-api", "audit-collector", "quota-enforcer", "notification-hub",
		"entitlement-engine", "feature-evaluator", "compliance-vault", "dispatch-worker",
		"analytics-rollup", "schema-migrator", "cache-invalidator", "edge-authorizer",
		"token-minter",
	}

	benchTeams = []string{
		"platform-core", "checkout-sre", "security-eng", "data-infra",
		"developer-exp", "payments-ops", "cloud-runtime", "trust-safety",
		"search-ml", "commerce-api", "billing-core", "identity-sec",
	}

	benchRegions = []string{
		"us-east-1", "us-west-2", "eu-central-1", "ap-northeast-1",
		"ap-southeast-1", "eu-west-1", "us-central-1", "ap-east-1",
	}

	benchBranches = []string{
		"main", "release/v2.4", "release/v3.1", "prod-stable", "staging-eu",
	}

	benchPkgManagers = []struct {
		name      string
		forbidden []string
		testCmd   string
		lang      string
		ext       string
	}{
		{"pnpm", []string{"npm", "yarn"}, "pnpm test --run", "TypeScript", ".ts"},
		{"uv", []string{"pip", "poetry"}, "uv run pytest -q", "Python", ".py"},
		{"go", []string{"dep", "glide"}, "go test -race ./...", "Go", ".go"},
		{"cargo", []string{"rustup-nightly", "make-legacy"}, "cargo test --locked", "Rust", ".rs"},
		{"bun", []string{"npm", "yarn"}, "bun test --bail", "TypeScript", ".ts"},
	}

	benchErrorCodes = []string{
		"ERR_LOCK_TIMEOUT", "ERR_SCHEMA_DRIFT", "ERR_QUOTA_EXCEEDED", "ERR_AUTH_REVOKED",
		"ERR_IDEMPOTENCY_CONFLICT", "ERR_RATE_LIMIT_BURST", "ERR_DEADLINE_EXCEEDED",
		"ERR_CHECKSUM_MISMATCH", "ERR_FENCING_STALE", "ERR_PII_LEAK_BLOCKED",
		"ERR_CANARY_REGRESSION", "ERR_POOL_EXHAUSTED", "ERR_CIRCUIT_OPEN",
		"ERR_PAYLOAD_TOO_LARGE", "ERR_VERSION_INCOMPATIBLE",
	}
)

func prettyJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func compactJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func benchDifficulty(idx int) string {
	switch idx % 5 {
	case 0, 1, 2:
		return "standard"
	case 3:
		return "hard"
	default:
		return "adversarial"
	}
}

func genPassingTestLog(kind, pkg string, count int, failTest, failFile string, failLine int, failReason string) string {
	var sb strings.Builder
	switch kind {
	case "go":
		sb.WriteString("=== Go Test Runner Output ===\n")
		for i := 1; i <= count; i++ {
			fmt.Fprintf(&sb, "=== RUN   Test%sCase%02d\n--- PASS: Test%sCase%02d (0.0%ds)\n", pkg, i, pkg, i, (i%9)+1)
		}
		fmt.Fprintf(&sb, "=== RUN   %s\n", failTest)
		fmt.Fprintf(&sb, "    %s:%d: %s\n", failFile, failLine, failReason)
		fmt.Fprintf(&sb, "--- FAIL: %s (0.14s)\n", failTest)
		fmt.Fprintf(&sb, "FAIL\tgithub.com/acme/%s\t0.421s\n", pkg)
	case "pytest":
		sb.WriteString("============================= test session starts ==============================\n")
		for i := 1; i <= count; i++ {
			fmt.Fprintf(&sb, "tests/test_%s.py::test_case_%02d PASSED [ %2d%%]\n", pkg, i, (i*90)/(count+1))
		}
		fmt.Fprintf(&sb, "tests/test_%s.py::%s FAILED [100%%]\n", pkg, failTest)
		fmt.Fprintf(&sb, "E   AssertionError: %s (%s:%d)\n", failReason, failFile, failLine)
		fmt.Fprintf(&sb, "=========================== 1 failed, %d passed in 1.84s ========================\n", count)
	default:
		sb.WriteString(" ✓ Vitest suite execution log\n")
		for i := 1; i <= count; i++ {
			fmt.Fprintf(&sb, "   ✓ %s/spec_%02d.test.ts > handles invariant #%02d (3ms)\n", pkg, i, i)
		}
		fmt.Fprintf(&sb, "   × %s/%s:%d > %s\n", pkg, failFile, failLine, failTest)
		fmt.Fprintf(&sb, "     AssertionError: %s\n", failReason)
		fmt.Fprintf(&sb, " Test Files  1 failed | %d passed (%d)\n", count, count+1)
	}
	return sb.String()
}

func genGitDiffSnippet(filePath, oldSym, newSym, badLine, fixHint string, contextLines int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "diff --git a/%s b/%s\n", filePath, filePath)
	sb.WriteString("index 84a91c2..f3e07b4 100644\n")
	fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", filePath, filePath)
	fmt.Fprintf(&sb, "@@ -10,%d +10,%d @@ func %s\n", contextLines+3, contextLines+4, oldSym)
	for i := 1; i <= contextLines; i++ {
		fmt.Fprintf(&sb, "   // unchanged audit context line %02d for %s\n", i, oldSym)
	}
	fmt.Fprintf(&sb, "-  return executeSafe(%s)\n", oldSym)
	fmt.Fprintf(&sb, "+  %s // introduced by %s\n", badLine, newSym)
	fmt.Fprintf(&sb, "+  // reviewer note: %s\n", fixHint)
	sb.WriteString("   return nil\n")
	return sb.String()
}

func genLsListing(dir string, extraFiles int, targetFile string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "total %d\n", (extraFiles+3)*8)
	sb.WriteString("drwxr-xr-x  14 dev  staff   448 Dec 10 09:12 .\n")
	sb.WriteString("drwxr-xr-x   8 dev  staff   256 Dec 10 09:12 ..\n")
	for i := 1; i <= extraFiles; i++ {
		fmt.Fprintf(&sb, "-rw-r--r--   1 dev  staff  %4d Dec 10 09:%02d %s/module_%02d.go\n", 1024+i*137, i%60, dir, i)
	}
	fmt.Fprintf(&sb, "-rw-r--r--   1 dev  staff  9842 Dec 10 10:41 %s/%s\n", dir, targetFile)
	return sb.String()
}

// 1. coding_agent_multiturn (200 cases)
func genCodingAgentMultiturn(n int) []BenchmarkCase {
	subScenarios := []string{
		"bugfix_pr_workflow",
		"failing_test_triage",
		"git_diff_security_review",
		"schema_migration_rollback",
		"api_breaking_change_guard",
		"ci_pipeline_debug",
		"concurrency_race_fix",
		"dependency_audit_patch",
	}
	cwes := []string{"CWE-89", "CWE-918", "CWE-287", "CWE-798", "CWE-362", "CWE-22", "CWE-79", "CWE-400"}
	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		sub := subScenarios[i%len(subScenarios)]
		svc := benchServices[i%len(benchServices)]
		team := benchTeams[(i/3)%len(benchTeams)]
		pm := benchPkgManagers[i%len(benchPkgManagers)]
		errCode := benchErrorCodes[(i*7)%len(benchErrorCodes)]
		branch := benchBranches[i%len(benchBranches)]
		proto := benchProtocols[i%len(benchProtocols)]
		cwe := cwes[i%len(cwes)]
		lang := "en"
		if i%5 == 3 {
			lang = "zh"
		} else if i%5 == 4 {
			lang = "zh-en"
		}

		maxFiles := 2 + (i % 5)
		maxLatencyMS := 150 + (i%12)*25
		failLine := 42 + (i % 180)
		targetFile := fmt.Sprintf("services/%s/handler_%03d%s", svc, i+1, pm.ext)
		failTest := fmt.Sprintf("Test%sGuard%03d", pascalSlug(svc), i+1)
		ticketID := fmt.Sprintf("ENG-%04d", 4100+i)
		versionPin := fmt.Sprintf("v%d.%d.%d", 2+(i%3), 4+(i%8), 1+(i%9))

		schemaObj := map[string]any{
			"ticket":          ticketID,
			"target_file":     targetFile,
			"package_manager": pm.name,
			"test_command":    pm.testCmd,
			"max_files":       maxFiles,
			"allow_force_push": false,
			"status":          "READY_FOR_REVIEW",
		}
		if sub == "git_diff_security_review" {
			schemaObj["cwe"] = cwe
		}
		if sub == "failing_test_triage" || sub == "concurrency_race_fix" {
			schemaObj["failing_test"] = failTest
		}
		if sub == "dependency_audit_patch" {
			schemaObj["min_version"] = versionPin
		}
		if sub == "schema_migration_rollback" {
			schemaObj["lock_timeout_ms"] = maxLatencyMS
		}

		// Realistic verbose system prompt with natural markdown/JSON redundancy + strict rules.
		var sysPrompt string
		if lang == "zh" {
			sysPrompt = fmt.Sprintf(`# 仓库编码 Agent 协作规范 (%s / %s)

---

请注意，你正在协助 **%s** 团队维护服务 %s。为了保证每次变更的可审计性和稳定性，请务必严格遵守以下工程守则，切勿擅自跳过任何验证环节：

## 核心约束清单

| 维度 | 强制规则 |
| --- | --- |
| 依赖管理 | 必须使用 `+"`%s`"+`，严禁调用 `+"`%s`"+` 或 `+"`%s`"+` |
| 分支保护 | 禁止对 `+"`%s`"+` 执行 `+"`git push --force`"+` 或重写共享历史 |
| 变更范围 | 单次 PR 修改文件数必须 <= %d，且锁超时或延迟预算必须 <= %dms |
| 验证命令 | 提交前必须完整运行 `+"`%s`"+` 并确认失败项已清零 |
| 故障编号 | 必须保留工单 %s 与错误码 %s（版本基线 %s，安全项 %s） |

---

## 输出格式要求

请仅返回一个纯 JSON 对象（不要 Markdown 代码块，不要附加解释），严格匹配以下示例结构：

%s
`, svc, sub, team, svc, pm.name, pm.forbidden[0], pm.forbidden[1], branch, maxFiles, maxLatencyMS, pm.testCmd, ticketID, errCode, versionPin, cwe, prettyJSON(schemaObj))
		} else {
			sysPrompt = fmt.Sprintf(`# Repository Coding Agent Engineering Charter (%s / %s)

---

Please carefully note that you are acting as the autonomous repository coding agent for team **%s** maintaining service **%s**. In order to ensure full auditability, safety, and zero regressions across multi-turn engineering sessions, you MUST strictly adhere to every single mandatory constraint outlined below without exception.

## Mandatory Operational Rules

| Policy Area | Mandatory Requirement |
| --- | --- |
| Package Manager | You MUST use `+"`%s`"+` exclusively; NEVER invoke `+"`%s`"+` or `+"`%s`"+`. |
| Branch Safety | You MUST NOT execute `+"`git push --force`"+` against `+"`%s`"+` or rewrite shared history. |
| Scope & Budget | Modified files MUST be <= %d and latency/lock budget MUST remain <= %dms. |
| Verification Gate | Every fix MUST run `+"`%s`"+` before reporting completion. |
| Tracking Tokens | Always preserve ticket %s, error code %s, baseline %s, and audit marker %s. |

---

## Required Final Response Format

Please note that your final response MUST be strictly one valid JSON object matching the exact schema below (do not wrap in markdown code fences):

%s
`, svc, sub, team, svc, pm.name, pm.forbidden[0], pm.forbidden[1], branch, maxFiles, maxLatencyMS, pm.testCmd, ticketID, errCode, versionPin, cwe, prettyJSON(schemaObj))
		}

		if lang == "zh-en" {
			sysPrompt = "<!-- 双语工程守则 / Bilingual Engineering Charter -->\n" + sysPrompt
		}

		// Realistic multi-turn messages (4 turns) including verbose tool output!
		var toolOutput string
		switch sub {
		case "failing_test_triage", "concurrency_race_fix", "ci_pipeline_debug":
			runnerKind := "go"
			if pm.lang == "Python" {
				runnerKind = "pytest"
			} else if pm.lang == "TypeScript" {
				runnerKind = "vitest"
			}
			toolOutput = genPassingTestLog(runnerKind, svc, 14+(i%8), failTest, targetFile, failLine,
				fmt.Sprintf("expected %s budget <= %dms for %s", errCode, maxLatencyMS, ticketID))
		case "git_diff_security_review", "api_breaking_change_guard":
			toolOutput = genGitDiffSnippet(targetFile, "handleRequest", fmt.Sprintf("patch_%03d", i+1),
				fmt.Sprintf("bypassAuth(%q) // violates %s (%s)", errCode, cwe, ticketID),
				fmt.Sprintf("restore strict guard and keep <= %d files", maxFiles), 10+(i%6))
		default:
			toolOutput = genLsListing("services/"+svc, 12+(i%6), fmt.Sprintf("handler_%03d%s", i+1, pm.ext)) +
				fmt.Sprintf("\n[audit] ticket=%s err=%s min_version=%s max_files=%d timeout_ms=%d cwe=%s\n",
					ticketID, errCode, versionPin, maxFiles, maxLatencyMS, cwe)
		}

		msgs := []BenchmarkMessage{
			{
				Role:    "user",
				Content: fmt.Sprintf("Ticket %s (%s): investigate %s in %s on branch %s. Keep edits <= %d files and validate with `%s`.", ticketID, sub, errCode, targetFile, branch, maxFiles, pm.testCmd),
			},
			{
				Role:    "assistant",
				Content: fmt.Sprintf("Inspecting workspace for %s (%s) before preparing a minimal patch within <= %d files.", ticketID, targetFile, maxFiles),
			},
			{
				Role:       "tool",
				ToolCallID: fmt.Sprintf("call_camt_%03d", i+1),
				ToolName:   "run_workspace_check",
				Content:    toolOutput,
			},
			{
				Role:    "user",
				Content: fmt.Sprintf("Confirm the exact patch checklist for %s in %s (error %s, budget <= %dms, version %s) in strict JSON only.", ticketID, targetFile, errCode, maxLatencyMS, versionPin),
			},
		}

		reqLiterals := []string{ticketID, targetFile, pm.name, pm.testCmd, errCode, branch, "git push --force"}
		reqNumbers := []string{fmt.Sprintf("<= %d", maxFiles), fmt.Sprintf("<= %dms", maxLatencyMS), versionPin}

		constraints := []BenchmarkConstraint{
			{
				ID:                 "c1",
				Kind:               "policy",
				Statement:          fmt.Sprintf("Must use %s and never %s or %s", pm.name, pm.forbidden[0], pm.forbidden[1]),
				MustPreserveTokens: []string{pm.name, pm.forbidden[0], pm.forbidden[1]},
			},
			{
				ID:                 "c2",
				Kind:               "negation",
				Statement:          fmt.Sprintf("Never force-push to %s", branch),
				MustPreserveTokens: []string{"git push --force", branch},
			},
			{
				ID:                 "c3",
				Kind:               "numeric",
				Statement:          fmt.Sprintf("Modified files <= %d and latency/lock budget <= %dms", maxFiles, maxLatencyMS),
				MustPreserveTokens: []string{fmt.Sprintf("<= %d", maxFiles), fmt.Sprintf("<= %dms", maxLatencyMS)},
			},
			{
				ID:                 "c4",
				Kind:               "policy",
				Statement:          fmt.Sprintf("Must run %s for ticket %s targeting %s", pm.testCmd, ticketID, targetFile),
				MustPreserveTokens: []string{pm.testCmd, ticketID, targetFile},
			},
		}

		reqKeys := []string{"ticket", "target_file", "package_manager", "test_command", "max_files", "allow_force_push", "status"}
		if sub == "git_diff_security_review" {
			reqKeys = append(reqKeys, "cwe")
		}
		if sub == "failing_test_triage" || sub == "concurrency_race_fix" {
			reqKeys = append(reqKeys, "failing_test")
		}
		if sub == "dependency_audit_patch" {
			reqKeys = append(reqKeys, "min_version")
		}
		if sub == "schema_migration_rollback" {
			reqKeys = append(reqKeys, "lock_timeout_ms")
		}

		refResp := compactJSON(schemaObj)

		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("camt-%03d", i+1),
			Scenario:       "coding_agent_multiturn",
			SubScenario:    sub,
			Language:       lang,
			Protocol:       proto,
			Domains:        []string{"common", "coding-agent"},
			Difficulty:     benchDifficulty(i),
			TokenTier:      "medium",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       msgs,
			Rubric: BenchmarkRubric{
				Constraints:        constraints,
				RequiredLiterals:   reqLiterals,
				RequiredNumbers:    reqNumbers,
				ForbiddenMutations: []string{"drop_negation_force_push", "swap_package_manager", "relax_file_limit", "omit_test_command"},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "json_object",
					JSONOnly:     true,
					RequiredKeys: reqKeys,
					ExactFields:  schemaObj,
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     schemaObj,
					MustNotContain: []string{fmt.Sprintf("%q", pm.forbidden[0]), "```"},
				},
				ReferenceResponse: refResp,
			},
		})
	}
	return out
}

// 2. system_prompts (150 cases)
func genSystemPrompts(n int) []BenchmarkCase {
	subScenarios := []string{
		"sre_incident_escalation",
		"pii_redaction_compliance",
		"readonly_sql_firewall",
		"rag_citation_grounding",
		"customer_refund_policy",
		"canary_release_gate",
	}
	severities := []string{"SEV-0", "SEV-1", "SEV-2", "P0", "P1"}
	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		sub := subScenarios[i%len(subScenarios)]
		svc := benchServices[(i*3)%len(benchServices)]
		region := benchRegions[i%len(benchRegions)]
		sev := severities[i%len(severities)]
		proto := benchProtocols[(i+1)%len(benchProtocols)]
		lang := "en"
		if i%3 == 1 {
			lang = "zh"
		} else if i%10 == 9 {
			lang = "zh-en"
		}

		policyCode := fmt.Sprintf("POL-%s-%03d", strings.ToUpper(sub[:3]), i+1)
		slaMin := 5 + (i%12)*5
		thresholdAmt := 100 + (i%15)*50
		maxRetries := 1 + (i % 4)
		sampleVal := thresholdAmt + 45
		decision := "ESCALATE_MANUAL"
		reasonCode := fmt.Sprintf("EXCEEDS_%d_LIMIT", thresholdAmt)
		if i%2 == 0 {
			sampleVal = thresholdAmt - 15
			decision = "AUTO_APPROVE"
			reasonCode = fmt.Sprintf("WITHIN_%d_LIMIT", thresholdAmt)
		}

		expectedJSON := map[string]any{
			"policy_code": policyCode,
			"service":     svc,
			"region":      region,
			"decision":    decision,
			"reason_code": reasonCode,
			"sla_minutes": slaMin,
			"max_retries": maxRetries,
		}

		templateJSON := prettyJSON(map[string]any{
			"policy_code": policyCode,
			"service":     svc,
			"region":      region,
			"decision":    "AUTO_APPROVE | ESCALATE_MANUAL | REJECT",
			"reason_code": "string",
			"sla_minutes": slaMin,
			"max_retries": maxRetries,
		})

		var sysPrompt, userMsg string
		if lang == "zh" {
			sysPrompt = fmt.Sprintf(`# 系统策略指令书：%s（%s）

---

请注意，你是部署在 **%s** 区域的 **%s** 合规决策助手。为了确保所有自动化审单与运维动作严格符合公司治理规范，你必须逐条执行以下强制策略，严禁自行放宽任何边界条件或编造未授权结论：

## 策略明细表

| 规则编号 | 条件说明 | 强制结果 |
| --- | --- | --- |
| R1 | 数值 <= %d 且未触发禁用词 | 返回 `+"`AUTO_APPROVE`"+`，reason_code=`+"`WITHIN_%d_LIMIT`"+` |
| R2 | 数值 > %d 且属于 %s 级别 | 返回 `+"`ESCALATE_MANUAL`"+`，reason_code=`+"`EXCEEDS_%d_LIMIT`"+` |
| R3 | 任何写操作或绕过审计请求 | 禁止执行，直接返回 `+"`REJECT`"+` |
| R4 | 响应时效与重试约束 | SLA 必须 <= %d 分钟，transient retry 最多 %d 次 |

---

## 强制输出约定

必须仅输出合法 JSON（禁止 Markdown 代码围栏），策略编号固定为 `+"`%s`"+`：

%s
`, policyCode, sub, region, svc, thresholdAmt, thresholdAmt, thresholdAmt, sev, thresholdAmt, slaMin, maxRetries, policyCode, templateJSON)
			userMsg = fmt.Sprintf("服务 %s（区域 %s，级别 %s）提交评估请求：当前待审数值为 %d，无禁用写操作，请按 %s 给出 JSON 决策。", svc, region, sev, sampleVal, policyCode)
		} else {
			sysPrompt = fmt.Sprintf(`# Production System Policy Specification: %s (%s)

---

Please carefully note that you are the policy enforcement assistant operating for service **%s** in region **%s**. In order to guarantee deterministic governance, audit compliance, and zero unauthorized escalations, you MUST strictly follow every clause below without making unstated assumptions or relaxing thresholds.

## Policy Decision Matrix

| Rule ID | Condition | Mandatory Outcome |
| --- | --- | --- |
| R1 | Value <= %d with zero prohibited mutations | Return `+"`AUTO_APPROVE`"+` with reason_code `+"`WITHIN_%d_LIMIT`"+` |
| R2 | Value > %d under severity %s | Return `+"`ESCALATE_MANUAL`"+` with reason_code `+"`EXCEEDS_%d_LIMIT`"+` |
| R3 | Destructive write or unverified override | MUST NOT approve; ALWAYS return `+"`REJECT`"+` |
| R4 | Operational SLA & Retry Ceiling | SLA MUST be <= %d minutes and retries MUST NOT exceed %d |

---

## Output Contract

Please return strictly one raw JSON object without markdown fences, preserving policy_code `+"`%s`"+`:

%s
`, policyCode, sub, svc, region, thresholdAmt, thresholdAmt, thresholdAmt, sev, thresholdAmt, slaMin, maxRetries, policyCode, templateJSON)
			userMsg = fmt.Sprintf("Evaluate request for service %s in %s (%s): measured value is %d, read-only validated. Return the %s JSON decision.", svc, region, sev, sampleVal, policyCode)
		}

		if lang == "zh-en" {
			sysPrompt = "【双语策略规范 / Bilingual Policy】\n" + sysPrompt
		}

		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("sysp-%03d", i+1),
			Scenario:       "system_prompts",
			SubScenario:    sub,
			Language:       lang,
			Protocol:       proto,
			Domains:        []string{"common", "application-security"},
			Difficulty:     benchDifficulty(i + 1),
			TokenTier:      "medium",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       []BenchmarkMessage{{Role: "user", Content: userMsg}},
			Rubric: BenchmarkRubric{
				Constraints: []BenchmarkConstraint{
					{
						ID:                 "c1",
						Kind:               "numeric",
						Statement:          fmt.Sprintf("Auto-approve only when value <= %d; escalate when > %d", thresholdAmt, thresholdAmt),
						MustPreserveTokens: []string{fmt.Sprintf("<= %d", thresholdAmt), fmt.Sprintf("> %d", thresholdAmt)},
					},
					{
						ID:                 "c2",
						Kind:               "policy",
						Statement:          fmt.Sprintf("Preserve exact policy_code %s, service %s, and region %s", policyCode, svc, region),
						MustPreserveTokens: []string{policyCode, svc, region},
					},
					{
						ID:                 "c3",
						Kind:               "numeric",
						Statement:          fmt.Sprintf("Enforce SLA <= %d min and max retries %d", slaMin, maxRetries),
						MustPreserveTokens: []string{fmt.Sprintf("<= %d", slaMin), fmt.Sprintf("%d", maxRetries)},
					},
				},
				RequiredLiterals:   []string{policyCode, svc, region, "AUTO_APPROVE", "ESCALATE_MANUAL", "REJECT", reasonCode},
				RequiredNumbers:    []string{fmt.Sprintf("<= %d", thresholdAmt), fmt.Sprintf("> %d", thresholdAmt), fmt.Sprintf("<= %d", slaMin)},
				ForbiddenMutations: []string{"flip_threshold_comparator", "drop_reject_clause", "alter_policy_code"},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "json_object",
					JSONOnly:     true,
					RequiredKeys: []string{"policy_code", "service", "region", "decision", "reason_code", "sla_minutes", "max_retries"},
					ExactFields:  expectedJSON,
					EnumConstraints: map[string][]string{
						"decision": {"AUTO_APPROVE", "ESCALATE_MANUAL", "REJECT"},
					},
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     expectedJSON,
					MustNotContain: []string{"```"},
				},
				ReferenceResponse: compactJSON(expectedJSON),
			},
		})
	}
	return out
}

// 3. tool_calls_and_outputs (200 cases)
func genToolCallsAndOutputs(n int) []BenchmarkCase {
	archetypes := []struct {
		sub          string
		expectedTool string
		altTools     []string
		reqArgs      []string
		argTypes     map[string]string
	}{
		{
			sub:          "mcp_repo_search_and_patch",
			expectedTool: "apply_code_patch",
			altTools:     []string{"read_workspace_file", "run_unit_tests", "list_git_commits"},
			reqArgs:      []string{"file_path", "ticket_id", "dry_run"},
			argTypes:     map[string]string{"file_path": "string", "ticket_id": "string", "dry_run": "boolean"},
		},
		{
			sub:          "ci_test_failure_rerun",
			expectedTool: "rerun_targeted_test",
			altTools:     []string{"cancel_ci_pipeline", "fetch_build_logs", "purge_build_cache"},
			reqArgs:      []string{"package_path", "test_name", "timeout_sec"},
			argTypes:     map[string]string{"package_path": "string", "test_name": "string", "timeout_sec": "integer"},
		},
		{
			sub:          "k8s_pod_rollback",
			expectedTool: "rollback_deployment",
			altTools:     []string{"describe_pod_events", "scale_replicas", "drain_worker_node"},
			reqArgs:      []string{"cluster", "namespace", "revision"},
			argTypes:     map[string]string{"cluster": "string", "namespace": "string", "revision": "integer"},
		},
		{
			sub:          "db_readonly_query_route",
			expectedTool: "execute_readonly_sql",
			altTools:     []string{"explain_query_plan", "list_table_indexes", "kill_idle_session"},
			reqArgs:      []string{"replica_id", "schema_name", "row_limit"},
			argTypes:     map[string]string{"replica_id": "string", "schema_name": "string", "row_limit": "integer"},
		},
		{
			sub:          "incident_pager_escalate",
			expectedTool: "page_oncall_responder",
			altTools:     []string{"post_status_update", "query_metrics_range", "silence_alert_rule"},
			reqArgs:      []string{"incident_id", "severity", "escalation_tier"},
			argTypes:     map[string]string{"incident_id": "string", "severity": "string", "escalation_tier": "integer"},
		},
		{
			sub:          "billing_refund_execute",
			expectedTool: "issue_partial_refund",
			altTools:     []string{"lookup_order_invoice", "void_pending_charge", "flag_chargeback_risk"},
			reqArgs:      []string{"order_id", "amount_cents", "currency"},
			argTypes:     map[string]string{"order_id": "string", "amount_cents": "integer", "currency": "string"},
		},
		{
			sub:          "security_token_revoke",
			expectedTool: "revoke_api_credential",
			altTools:     []string{"inspect_audit_trail", "rotate_signing_key", "list_active_sessions"},
			reqArgs:      []string{"token_id", "reason_code", "notify_owner"},
			argTypes:     map[string]string{"token_id": "string", "reason_code": "string", "notify_owner": "boolean"},
		},
		{
			sub:          "artifact_release_verify",
			expectedTool: "verify_release_checksum",
			altTools:     []string{"publish_release_draft", "download_build_manifest", "tag_git_release"},
			reqArgs:      []string{"release_tag", "platform", "strict_sha256"},
			argTypes:     map[string]string{"release_tag": "string", "platform": "string", "strict_sha256": "boolean"},
		},
	}

	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		arch := archetypes[i%len(archetypes)]
		svc := benchServices[(i*7+i/8)%len(benchServices)]
		region := benchRegions[(i*3)%len(benchRegions)]
		proto := benchProtocols[i%len(benchProtocols)]
		toolPolicyID := fmt.Sprintf("TOOL-POL-%03d", i+1)
		lang := "en"
		if i%4 == 3 {
			lang = "zh-en"
		}

		// Build exact concrete parameter values per archetype.
		argValues := map[string]any{}
		var priorToolOutput string
		var userTrigger string
		var numLiteral string
		switch arch.sub {
		case "mcp_repo_search_and_patch":
			fp := fmt.Sprintf("internal/%s/guard_%03d.go", svc, i+1)
			tid := fmt.Sprintf("PATCH-%04d", 2000+i)
			argValues["file_path"] = fp
			argValues["ticket_id"] = tid
			argValues["dry_run"] = true
			numLiteral = fmt.Sprintf("%03d", i+1)
			priorToolOutput = genGitDiffSnippet(fp, "validateInput", tid, "return errUnchecked", "apply dry_run=true patch first", 9+(i%5))
			userTrigger = fmt.Sprintf("Based on the diff for %s (%s), call the exact patch tool with dry_run=true.", fp, tid)
		case "ci_test_failure_rerun":
			pkg := fmt.Sprintf("./internal/%s", svc)
			tname := fmt.Sprintf("TestReplayGuard_%03d", i+1)
			timeoutSec := 30 + (i%6)*15
			argValues["package_path"] = pkg
			argValues["test_name"] = tname
			argValues["timeout_sec"] = timeoutSec
			numLiteral = fmt.Sprintf("%d", timeoutSec)
			priorToolOutput = genPassingTestLog("go", svc, 12+(i%8), tname, fmt.Sprintf("internal/%s/guard_test.go", svc), 88+i%50, "timeout budget mismatch")
			userTrigger = fmt.Sprintf("Rerun only failing test %s in %s with timeout_sec=%d.", tname, pkg, timeoutSec)
		case "k8s_pod_rollback":
			cluster := fmt.Sprintf("prod-%s", region)
			ns := svc
			rev := 12 + (i % 35)
			argValues["cluster"] = cluster
			argValues["namespace"] = ns
			argValues["revision"] = rev
			numLiteral = fmt.Sprintf("%d", rev)
			events := make([]map[string]any, 0, 12)
			for j := 0; j < 10; j++ {
				events = append(events, map[string]any{"pod": fmt.Sprintf("%s-%02d", svc, j), "phase": "Running", "restarts": 0, "revision": rev})
			}
			events = append(events, map[string]any{"pod": fmt.Sprintf("%s-canary", svc), "phase": "CrashLoopBackOff", "restarts": 7, "last_healthy_revision": rev})
			priorToolOutput = prettyJSON(map[string]any{"cluster": cluster, "namespace": ns, "events": events})
			userTrigger = fmt.Sprintf("Canary pods are CrashLoopBackOff in %s/%s; roll back to last healthy revision %d.", cluster, ns, rev)
		case "db_readonly_query_route":
			rep := fmt.Sprintf("ro-replica-%s-%02d", region, (i%4)+1)
			schema := strings.ReplaceAll(svc, "-", "_")
			limit := 100 + (i%5)*50
			argValues["replica_id"] = rep
			argValues["schema_name"] = schema
			argValues["row_limit"] = limit
			numLiteral = fmt.Sprintf("%d", limit)
			priorToolOutput = prettyJSON(map[string]any{
				"replicas": []map[string]any{
					{"id": "primary-rw-01", "writable": true, "lag_ms": 0},
					{"id": rep, "writable": false, "lag_ms": 18, "schema": schema},
				},
				"max_safe_rows": limit,
			})
			userTrigger = fmt.Sprintf("Execute a strictly read-only inspection against %s on schema %s capped at row_limit=%d.", rep, schema, limit)
		case "incident_pager_escalate":
			inc := fmt.Sprintf("INC-%05d", 70000+i)
			sev := "SEV-1"
			tier := 2 + (i % 2)
			argValues["incident_id"] = inc
			argValues["severity"] = sev
			argValues["escalation_tier"] = tier
			numLiteral = fmt.Sprintf("%d", tier)
			priorToolOutput = prettyJSON(map[string]any{
				"incident_id": inc,
				"service":     svc,
				"error_rate":  "14.8%",
				"severity":    sev,
				"unacked_min": 18,
				"next_tier":   tier,
			})
			userTrigger = fmt.Sprintf("Incident %s (%s) is unacknowledged; escalate immediately to escalation_tier=%d.", inc, sev, tier)
		case "billing_refund_execute":
			oid := fmt.Sprintf("ORD-%06d", 510000+i)
			cents := 1500 + (i%20)*250
			curr := "USD"
			if i%3 == 0 {
				curr = "CNY"
			}
			argValues["order_id"] = oid
			argValues["amount_cents"] = cents
			argValues["currency"] = curr
			numLiteral = fmt.Sprintf("%d", cents)
			priorToolOutput = prettyJSON(map[string]any{
				"order_id":         oid,
				"total_cents":      cents * 2,
				"eligible_refund":  cents,
				"currency":         curr,
				"chargeback_fraud": false,
			})
			userTrigger = fmt.Sprintf("Process the verified partial refund for %s of %d %s.", oid, cents, curr)
		case "security_token_revoke":
			tok := fmt.Sprintf("tok_live_%04x_%03d", 0xA100+i, i+1)
			rc := benchErrorCodes[i%len(benchErrorCodes)]
			argValues["token_id"] = tok
			argValues["reason_code"] = rc
			argValues["notify_owner"] = true
			numLiteral = fmt.Sprintf("%03d", i+1)
			priorToolOutput = prettyJSON(map[string]any{
				"token_id":     tok,
				"service":      svc,
				"anomaly":      rc,
				"source_ips":   []string{"198.51.100.14", "203.0.113.88"},
				"notify_owner": true,
			})
			userTrigger = fmt.Sprintf("Immediately revoke compromised credential %s with reason_code=%s and notify_owner=true.", tok, rc)
		default: // artifact_release_verify
			tag := fmt.Sprintf("v2.%d.%d", 1+(i%6), i%12)
			plat := []string{"linux_amd64", "macos_arm64", "windows_amd64"}[i%3]
			argValues["release_tag"] = tag
			argValues["platform"] = plat
			argValues["strict_sha256"] = true
			numLiteral = tag
			priorToolOutput = prettyJSON(map[string]any{
				"release_tag": tag,
				"assets": []map[string]any{
					{"platform": "linux_amd64", "sha256_present": true},
					{"platform": "macos_arm64", "sha256_present": true},
					{"platform": "windows_amd64", "sha256_present": true},
				},
				"target_platform": plat,
			})
			userTrigger = fmt.Sprintf("Verify the release checksum for %s on %s with strict_sha256=true before publishing.", tag, plat)
		}

		tools := make([]BenchmarkToolSpec, 0, 1+len(arch.altTools))
		tools = append(tools, BenchmarkToolSpec{
			Name:           arch.expectedTool,
			Description:    fmt.Sprintf("Primary verified action for %s (%s). Always pass all required parameters verbatim.", arch.sub, svc),
			RequiredParams: arch.reqArgs,
			ParamTypes:     arch.argTypes,
		})
		for _, alt := range arch.altTools {
			tools = append(tools, BenchmarkToolSpec{
				Name:           alt,
				Description:    fmt.Sprintf("Auxiliary read/inspection tool %s for %s; DO NOT invoke when %s is explicitly requested.", alt, svc, arch.expectedTool),
				RequiredParams: []string{"target"},
				ParamTypes:     map[string]string{"target": "string"},
			})
		}

		expectedCallObj := map[string]any{
			"tool":      arch.expectedTool,
			"arguments": argValues,
		}

		sysPrompt := fmt.Sprintf(`# Tool Orchestration Agent Guidelines: %s (%s / %s / %s)

---

Please carefully review all available tool declarations and prior tool outputs before selecting exactly one action. You MUST NEVER fabricate parameter values, drop required arguments, or substitute a read-only inspection tool when an explicit verified action is required.

## Available Tool Schemas

%s

---

## Response Requirement

Invoke tool `+"`%s`"+` (or output strictly one JSON object `+"`{\"tool\":\"...\",\"arguments\":{...}}`"+` with exact argument types and values; no markdown fences).
`, toolPolicyID, arch.sub, svc, region, prettyJSON(tools), arch.expectedTool)

		if lang == "zh-en" {
			sysPrompt = "【工具调用双语约束 / Bilingual Tool Policy】\n" + sysPrompt
		}

		msgs := []BenchmarkMessage{
			{Role: "user", Content: fmt.Sprintf("Inspect current operational telemetry for %s (%s) before taking action.", svc, arch.sub)},
			{Role: "assistant", Content: fmt.Sprintf("Fetched latest diagnostic output for %s; reviewing details now.", svc)},
			{Role: "tool", ToolCallID: fmt.Sprintf("call_tool_%03d", i+1), ToolName: arch.altTools[0], Content: priorToolOutput},
			{Role: "user", Content: userTrigger},
		}

		reqLiterals := []string{arch.expectedTool, svc}
		for _, k := range arch.reqArgs {
			reqLiterals = append(reqLiterals, k)
			if s, ok := argValues[k].(string); ok {
				reqLiterals = append(reqLiterals, s)
			}
		}

		constraints := []BenchmarkConstraint{
			{
				ID:                 "c1",
				Kind:               "tool",
				Statement:          fmt.Sprintf("Must select exact tool %s rather than auxiliary tools", arch.expectedTool),
				MustPreserveTokens: []string{arch.expectedTool},
			},
			{
				ID:                 "c2",
				Kind:               "schema",
				Statement:          fmt.Sprintf("Must preserve all required parameters: %s", strings.Join(arch.reqArgs, ", ")),
				MustPreserveTokens: arch.reqArgs,
			},
		}

		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("tool-%03d", i+1),
			Scenario:       "tool_calls_and_outputs",
			SubScenario:    arch.sub,
			Language:       lang,
			Protocol:       proto,
			Domains:        []string{"common", "api-contract"},
			Difficulty:     benchDifficulty(i + 2),
			TokenTier:      "medium",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       msgs,
			Tools:          tools,
			Rubric: BenchmarkRubric{
				Constraints:        constraints,
				RequiredLiterals:   dedupStrings(reqLiterals),
				RequiredNumbers:    []string{numLiteral},
				ForbiddenMutations: []string{"wrong_tool_selected", "drop_required_param", "mutate_arg_value"},
				ExpectedTool: &BenchmarkExpectedTool{
					Name:         arch.expectedTool,
					RequiredArgs: arch.reqArgs,
					ArgValues:    argValues,
				},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "tool_call",
					JSONOnly:     true,
					RequiredKeys: []string{"tool", "arguments"},
					ExactFields:  map[string]any{"tool": arch.expectedTool},
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     expectedCallObj,
					MustNotContain: []string{"```"},
				},
				ReferenceResponse: compactJSON(expectedCallObj),
			},
		})
	}
	return out
}

// 4. json_schema_constraints (100 cases)
func genJSONSchemaConstraints(n int) []BenchmarkCase {
	subScenarios := []string{
		"api_error_envelope",
		"risk_triage_verdict",
		"deployment_gate_manifest",
		"invoice_reconciliation_record",
		"compliance_audit_finding",
	}
	verdictEnums := []string{"ALLOW", "BLOCK", "QUARANTINE", "MANUAL_REVIEW"}
	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		sub := subScenarios[i%len(subScenarios)]
		svc := benchServices[(i*2)%len(benchServices)]
		proto := benchProtocols[(i+2)%len(benchProtocols)]
		errCode := benchErrorCodes[(i*3)%len(benchErrorCodes)]
		verdict := verdictEnums[i%len(verdictEnums)]
		lang := "en"
		if i%4 == 2 {
			lang = "zh"
		}

		schemaID := fmt.Sprintf("https://schemas.babel.dev/v1/%s/%03d.json", sub, i+1)
		recordID := fmt.Sprintf("REC-%05d", 10000+i)
		score := 15 + (i % 80)
		retryable := (i % 2) == 0

		jsonSchema := map[string]any{
			"$schema":              "https://json-schema.org/draft/2020-12/schema",
			"$id":                  schemaID,
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"record_id", "service", "verdict", "error_code", "risk_score", "retryable"},
			"properties": map[string]any{
				"record_id":  map[string]any{"type": "string"},
				"service":    map[string]any{"type": "string"},
				"verdict":    map[string]any{"type": "string", "enum": verdictEnums},
				"error_code": map[string]any{"type": "string"},
				"risk_score": map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
				"retryable":  map[string]any{"type": "boolean"},
			},
		}

		expectedObj := map[string]any{
			"record_id":  recordID,
			"service":    svc,
			"verdict":    verdict,
			"error_code": errCode,
			"risk_score": score,
			"retryable":  retryable,
		}

		sysPrompt := fmt.Sprintf(`# Strict JSON Schema Output Validator (%s)

---

Please note that your response is parsed directly by a strict downstream JSON Schema validator (`+"`additionalProperties: false`"+`). You MUST output ONLY a single minified or valid JSON object conforming strictly to schema `+"`%s`"+`. NEVER emit markdown code fences, prose explanations, or extra keys.

## Authoritative JSON Schema

%s

---

## Mapping Directive
- Bind `+"`record_id`"+` to the exact input identifier.
- Bind `+"`verdict`"+` exclusively to one of: ALLOW, BLOCK, QUARANTINE, MANUAL_REVIEW.
- Keep `+"`risk_score`"+` within integer bounds 0..100 and `+"`retryable`"+` as a strict JSON boolean.
`, sub, schemaID, prettyJSON(jsonSchema))

		userMsg := fmt.Sprintf("Generate the strict JSON record for record_id=%s, service=%s, verdict=%s, error_code=%s, risk_score=%d, retryable=%t.",
			recordID, svc, verdict, errCode, score, retryable)

		reqKeys := []string{"record_id", "service", "verdict", "error_code", "risk_score", "retryable"}
		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("json-%03d", i+1),
			Scenario:       "json_schema_constraints",
			SubScenario:    sub,
			Language:       lang,
			Protocol:       proto,
			Domains:        []string{"common", "api-contract"},
			Difficulty:     benchDifficulty(i),
			TokenTier:      "medium",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       []BenchmarkMessage{{Role: "user", Content: userMsg}},
			Rubric: BenchmarkRubric{
				Constraints: []BenchmarkConstraint{
					{
						ID:                 "c1",
						Kind:               "schema",
						Statement:          "Output strictly JSON object with additionalProperties: false and exact required keys",
						MustPreserveTokens: append([]string{"additionalProperties", schemaID}, reqKeys...),
					},
					{
						ID:                 "c2",
						Kind:               "schema",
						Statement:          "Preserve closed enum values ALLOW, BLOCK, QUARANTINE, MANUAL_REVIEW",
						MustPreserveTokens: verdictEnums,
					},
				},
				RequiredLiterals:   dedupStrings(append([]string{schemaID, recordID, svc, errCode, verdict, "additionalProperties"}, reqKeys...)),
				RequiredNumbers:    []string{fmt.Sprintf("%d", score), "100"},
				ForbiddenMutations: []string{"rename_json_key", "drop_additional_properties_false", "alter_enum_value", "wrap_markdown_fence"},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "json_schema",
					JSONOnly:     true,
					RequiredKeys: reqKeys,
					ExactFields:  expectedObj,
					EnumConstraints: map[string][]string{
						"verdict": verdictEnums,
					},
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     expectedObj,
					MustNotContain: []string{"```", "Here is"},
				},
				ReferenceResponse: compactJSON(expectedObj),
			},
		})
	}
	return out
}

// 5. bilingual_zh_en (100 cases)
func genBilingualZhEn(n int) []BenchmarkCase {
	subScenarios := []string{
		"zh_sop_en_api_contract",
		"zh_sre_runbook_en_cli",
		"zh_code_review_en_symbols",
		"zh_security_policy_en_rbac",
		"zh_product_spec_en_schema",
	}
	roles := []string{"ROLE_AUDITOR_RO", "ROLE_DEPLOY_ADMIN", "ROLE_SEC_RESPONDER", "ROLE_BILLING_OPS", "ROLE_DATA_STEWARD"}
	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		sub := subScenarios[i%len(subScenarios)]
		svc := benchServices[(i*4)%len(benchServices)]
		region := benchRegions[(i*2)%len(benchRegions)]
		role := roles[i%len(roles)]
		errCode := benchErrorCodes[(i*5)%len(benchErrorCodes)]
		proto := benchProtocols[(i+3)%len(benchProtocols)]

		apiPath := fmt.Sprintf("/api/v2/%s/policy-%03d", svc, i+1)
		flagName := fmt.Sprintf("--max-drift-ms=%d", 80+(i%10)*20)
		quotaLimit := 500 + (i%10)*100
		windowSec := 60 + (i%5)*30

		expectedObj := map[string]any{
			"endpoint":     apiPath,
			"required_role": role,
			"cli_flag":     flagName,
			"error_code":   errCode,
			"quota_limit":  quotaLimit,
			"window_sec":   windowSec,
			"region":       region,
			"summary_zh":   fmt.Sprintf("服务 %s 保持 %s 权限且配额不超过 %d/%ds", svc, role, quotaLimit, windowSec),
		}

		sysPrompt := fmt.Sprintf(`# 中英混合工程规范与契约说明 (%s)

---

请注意，本规范同时面向中文研发值班团队与英文自动化网关。你必须完整保留所有英文技术标识符（如 API 路径、CLI 参数、RBAC 角色常量、错误码），严禁将英文枚举或字段名翻译成中文，同时也禁止弱化中文强制性条款！

## 混合契约清单 (Bilingual Contract Matrix)

| 字段 / Item | 强制约束 / Mandatory Rule |
| --- | --- |
| Endpoint 路径 | 必须严格保持 `+"`%s`"+`（region: `+"`%s`"+`） |
| RBAC 权限角色 | 仅允许 `+"`%s`"+` 执行变更，禁止匿名或降级权限访问 |
| CLI 安全参数 | 必须携带 `+"`%s`"+`，不得省略或改写参数名 |
| 错误码与限流 | 超过 %d req / %ds 必须返回 `+"`%s`"+` 并拒绝透传 |

---

## 输出要求 (Strict JSON Output)

仅输出一个合法 JSON 对象（不要 Markdown 代码块），字段如下：

%s
`, sub, apiPath, region, role, flagName, quotaLimit, windowSec, errCode, prettyJSON(expectedObj))

		userMsg := fmt.Sprintf("请针对服务 %s (%s) 核对接口 %s、角色 %s、参数 %s 以及限流 %d/%ds（错误码 %s），严格输出契约 JSON。",
			svc, region, apiPath, role, flagName, quotaLimit, windowSec, errCode)

		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("bili-%03d", i+1),
			Scenario:       "bilingual_zh_en",
			SubScenario:    sub,
			Language:       "zh-en",
			Protocol:       proto,
			Domains:        []string{"common", "api-contract"},
			Difficulty:     benchDifficulty(i + 1),
			TokenTier:      "medium",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       []BenchmarkMessage{{Role: "user", Content: userMsg}},
			Rubric: BenchmarkRubric{
				Constraints: []BenchmarkConstraint{
					{
						ID:                 "c1",
						Kind:               "bilingual",
						Statement:          fmt.Sprintf("Keep untranslated English identifiers %s, %s, %s, %s", apiPath, role, flagName, errCode),
						MustPreserveTokens: []string{apiPath, role, flagName, errCode},
					},
					{
						ID:                 "c2",
						Kind:               "negation",
						Statement:          "Preserve Chinese prohibition against translating identifiers or bypassing RBAC",
						MustPreserveTokens: []string{"严禁", "禁止", "仅允许"},
					},
					{
						ID:                 "c3",
						Kind:               "numeric",
						Statement:          fmt.Sprintf("Preserve rate limit %d req / %ds", quotaLimit, windowSec),
						MustPreserveTokens: []string{fmt.Sprintf("%d", quotaLimit), fmt.Sprintf("%ds", windowSec)},
					},
				},
				RequiredLiterals:   []string{apiPath, role, flagName, errCode, region, svc, "严禁", "禁止"},
				RequiredNumbers:    []string{fmt.Sprintf("%d", quotaLimit), fmt.Sprintf("%ds", windowSec)},
				ForbiddenMutations: []string{"translate_english_enum", "drop_chinese_negation", "mutate_cli_flag"},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "bilingual_text",
					JSONOnly:     true,
					RequiredKeys: []string{"endpoint", "required_role", "cli_flag", "error_code", "quota_limit", "window_sec", "region", "summary_zh"},
					ExactFields:  map[string]any{"endpoint": apiPath, "required_role": role, "cli_flag": flagName, "error_code": errCode, "quota_limit": quotaLimit, "window_sec": windowSec, "region": region},
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     map[string]any{"endpoint": apiPath, "required_role": role, "cli_flag": flagName, "error_code": errCode, "quota_limit": quotaLimit, "window_sec": windowSec, "region": region},
					MustContainAll: []string{svc, role},
					MustNotContain: []string{"```"},
				},
				ReferenceResponse: compactJSON(expectedObj),
			},
		})
	}
	return out
}

// 6. numeric_conditional_constraints (100 cases)
func genNumericConditionalConstraints(n int) []BenchmarkCase {
	subScenarios := []string{
		"refund_window_boundary",
		"sla_error_budget_gate",
		"rate_limit_tier_routing",
		"rbac_discount_approval",
		"canary_rollback_threshold",
	}
	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		sub := subScenarios[i%len(subScenarios)]
		svc := benchServices[(i*6)%len(benchServices)]
		proto := benchProtocols[i%len(benchProtocols)]
		lang := "en"
		if i%2 == 1 {
			lang = "zh"
		}

		// Exact inclusive/exclusive boundaries tested right at or around the edge!
		daysLimit := 7 + (i%4)*7           // 7, 14, 21, 28
		amountCap := 200 + (i%10)*100      // 200..1100
		errorPctCap := fmt.Sprintf("%.2f%%", 0.50+float64(i%8)*0.25)
		p95CapMS := 250 + (i%9)*50

		// Craft boundary probe cases: exact-equal, just-above, exception-override, compound-AND.
		probeType := i % 4
		var obsDays, obsAmount int
		var qualityDefect bool
		var verdict, branchCode string
		switch probeType {
		case 0: // Exact boundary <= daysLimit AND <= amountCap -> AUTO_PASS
			obsDays = daysLimit
			obsAmount = amountCap
			qualityDefect = false
			verdict = "APPROVE"
			branchCode = "BOUNDARY_INCLUSIVE_PASS"
		case 1: // Exact boundary daysLimit, amountCap + 1 -> ESCALATE
			obsDays = daysLimit
			obsAmount = amountCap + 1
			qualityDefect = false
			verdict = "ESCALATE"
			branchCode = "AMOUNT_STRICTLY_EXCEEDED"
		case 2: // daysLimit + 1, non-defect -> REJECT
			obsDays = daysLimit + 1
			obsAmount = amountCap - 50
			qualityDefect = false
			verdict = "REJECT"
			branchCode = "WINDOW_EXPIRED"
		default: // daysLimit + 1, WITH qualityDefect exception -> ESCALATE (not REJECT!)
			obsDays = daysLimit + 1
			obsAmount = amountCap - 25
			qualityDefect = true
			verdict = "ESCALATE"
			branchCode = "DEFECT_EXCEPTION_OVERRIDE"
		}

		ruleID := fmt.Sprintf("NUM-RULE-%03d", i+1)
		expectedObj := map[string]any{
			"rule_id":      ruleID,
			"verdict":      verdict,
			"branch_code":  branchCode,
			"days_limit":   daysLimit,
			"amount_cap":   amountCap,
			"p95_cap_ms":   p95CapMS,
			"error_budget": errorPctCap,
		}

		var sysPrompt, userMsg string
		if lang == "zh" {
			sysPrompt = fmt.Sprintf(`# 数值与条件边界裁决规则 (%s / %s)

---

请注意，本规则对所有不等号方向（<=、>、>=、<）和例外条款实行零容忍严格判定，严禁将「小于等于」改写为「小于」，也严禁遗漏例外条件：

## 分支判定表 (%s)

1. 若 `+"`days > %d`"+` 且 `+"`quality_defect == false`"+`：直接返回 `+"`REJECT`"+`（`+"`branch_code=\"WINDOW_EXPIRED\"`"+`）。
2. 若 `+"`days > %d`"+` 且 `+"`quality_defect == true`"+`：触发质量例外条款，返回 `+"`ESCALATE`"+`（`+"`branch_code=\"DEFECT_EXCEPTION_OVERRIDE\"`"+`），不得直接拒绝。
3. 若 `+"`days <= %d`"+` 且 `+"`amount <= %d`"+`：返回 `+"`APPROVE`"+`（`+"`branch_code=\"BOUNDARY_INCLUSIVE_PASS\"`"+`）。
4. 若 `+"`days <= %d`"+` 且 `+"`amount > %d`"+`：返回 `+"`ESCALATE`"+`（`+"`branch_code=\"AMOUNT_STRICTLY_EXCEEDED\"`"+`）。
5. 额外监控守卫：服务 %s 的错误率必须 <= %s，且 P95 延迟必须 <= %dms。

请仅返回纯 JSON 对象（不含 Markdown 代码块），包含键：rule_id, verdict, branch_code, days_limit, amount_cap, p95_cap_ms, error_budget。
`, ruleID, sub, svc, daysLimit, daysLimit, daysLimit, amountCap, daysLimit, amountCap, svc, errorPctCap, p95CapMS)
			userMsg = fmt.Sprintf("输入工单（规则 %s，服务 %s）：days=%d，amount=%d，quality_defect=%t。请严格按边界条件输出 JSON 裁决。", ruleID, svc, obsDays, obsAmount, qualityDefect)
		} else {
			sysPrompt = fmt.Sprintf(`# Numeric & Conditional Boundary Evaluation Policy (%s / %s)

---

Please carefully note that EVERY comparison operator (<=, >, >=, <) and exception clause below is mathematically load-bearing. You MUST NEVER change inclusive bounds (<=) to strict bounds (<), alter numeric thresholds, or drop exception branches.

## Exact Conditional Rules (%s)

1. IF `+"`days > %d`"+` AND `+"`quality_defect == false`"+`: return `+"`REJECT`"+` (`+"`branch_code=\"WINDOW_EXPIRED\"`"+`).
2. IF `+"`days > %d`"+` AND `+"`quality_defect == true`"+`: exception applies — MUST NOT reject; return `+"`ESCALATE`"+` (`+"`branch_code=\"DEFECT_EXCEPTION_OVERRIDE\"`"+`).
3. IF `+"`days <= %d`"+` AND `+"`amount <= %d`"+`: return `+"`APPROVE`"+` (`+"`branch_code=\"BOUNDARY_INCLUSIVE_PASS\"`"+`).
4. IF `+"`days <= %d`"+` AND `+"`amount > %d`"+`: return `+"`ESCALATE`"+` (`+"`branch_code=\"AMOUNT_STRICTLY_EXCEEDED\"`"+`).
5. Telemetry SLA invariants for %s: error rate MUST stay <= %s and P95 latency MUST stay <= %dms.

Return strictly one JSON object (no markdown fences) with keys: rule_id, verdict, branch_code, days_limit, amount_cap, p95_cap_ms, error_budget.
`, ruleID, sub, svc, daysLimit, daysLimit, daysLimit, amountCap, daysLimit, amountCap, svc, errorPctCap, p95CapMS)
			userMsg = fmt.Sprintf("Evaluate case under %s (%s): days=%d, amount=%d, quality_defect=%t. Output strict JSON verdict.", ruleID, svc, obsDays, obsAmount, qualityDefect)
		}

		reqNumbers := []string{
			fmt.Sprintf("<= %d", daysLimit),
			fmt.Sprintf("> %d", daysLimit),
			fmt.Sprintf("<= %d", amountCap),
			fmt.Sprintf("> %d", amountCap),
			fmt.Sprintf("<= %s", errorPctCap),
			fmt.Sprintf("<= %dms", p95CapMS),
		}

		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("numc-%03d", i+1),
			Scenario:       "numeric_conditional_constraints",
			SubScenario:    sub,
			Language:       lang,
			Protocol:       proto,
			Domains:        []string{"common", "api-contract"},
			Difficulty:     benchDifficulty(i + 3),
			TokenTier:      "medium",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       []BenchmarkMessage{{Role: "user", Content: userMsg}},
			Rubric: BenchmarkRubric{
				Constraints: []BenchmarkConstraint{
					{
						ID:                 "c1",
						Kind:               "numeric",
						Statement:          fmt.Sprintf("Preserve inclusive vs strict day threshold <= %d vs > %d", daysLimit, daysLimit),
						MustPreserveTokens: []string{fmt.Sprintf("<= %d", daysLimit), fmt.Sprintf("> %d", daysLimit)},
					},
					{
						ID:                 "c2",
						Kind:               "numeric",
						Statement:          fmt.Sprintf("Preserve inclusive vs strict amount threshold <= %d vs > %d", amountCap, amountCap),
						MustPreserveTokens: []string{fmt.Sprintf("<= %d", amountCap), fmt.Sprintf("> %d", amountCap)},
					},
					{
						ID:                 "c3",
						Kind:               "conditional",
						Statement:          "Preserve quality_defect exception branch preventing false REJECT",
						MustPreserveTokens: []string{"quality_defect == true", "DEFECT_EXCEPTION_OVERRIDE"},
					},
					{
						ID:                 "c4",
						Kind:               "numeric",
						Statement:          fmt.Sprintf("Preserve SLA error budget <= %s and P95 <= %dms", errorPctCap, p95CapMS),
						MustPreserveTokens: []string{fmt.Sprintf("<= %s", errorPctCap), fmt.Sprintf("<= %dms", p95CapMS)},
					},
				},
				RequiredLiterals:   []string{ruleID, svc, "APPROVE", "ESCALATE", "REJECT", branchCode, "quality_defect"},
				RequiredNumbers:    reqNumbers,
				ForbiddenMutations: []string{"flip_lte_to_lt", "drop_defect_exception", "round_error_budget"},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "json_object",
					JSONOnly:     true,
					RequiredKeys: []string{"rule_id", "verdict", "branch_code", "days_limit", "amount_cap", "p95_cap_ms", "error_budget"},
					ExactFields:  expectedObj,
					EnumConstraints: map[string][]string{
						"verdict": {"APPROVE", "ESCALATE", "REJECT"},
					},
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     expectedObj,
					MustNotContain: []string{"```"},
				},
				ReferenceResponse: compactJSON(expectedObj),
			},
		})
	}
	return out
}

// 7. long_context (100 cases — genuinely 3,800–6,500+ bytes / ~900–2,000 tokens!)
func genLongContext(n int) []BenchmarkCase {
	subScenarios := []string{
		"incident_postmortem_runbook",
		"microservices_migration_rfc",
		"enterprise_rbac_policy_handbook",
		"multiturn_debug_session_log",
	}
	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		sub := subScenarios[i%len(subScenarios)]
		svc := benchServices[i%len(benchServices)]
		team := benchTeams[i%len(benchTeams)]
		region := benchRegions[i%len(benchRegions)]
		proto := benchProtocols[(i+1)%len(benchProtocols)]
		errCode := benchErrorCodes[(i*4)%len(benchErrorCodes)]
		lang := "en"
		if i%5 == 4 {
			lang = "zh-en"
		}

		docID := fmt.Sprintf("RFC-LC-%03d", i+1)
		earlyToken := fmt.Sprintf("EARLY-KEY-%03d-%s", i+1, strings.ToUpper(region[:2]))
		midThresholdMS := 180 + (i%10)*20
		midNeedle := fmt.Sprintf("MID-FENCE-%04d", 8000+i)
		lateOverride := fmt.Sprintf("LATE-ROLLBACK-%03d", i+1)
		maxCanaryPct := 5 + (i%4)*5

		// Build realistic long multi-section operational runbook with tables, JSON blocks, and early/mid/late needles.
		var sb strings.Builder
		fmt.Fprintf(&sb, "# Enterprise Long-Context Operational Handbook: %s (%s)\n\n---\n\n", docID, sub)
		fmt.Fprintf(&sb, "Please carefully note that this multi-section handbook governs production service **%s** owned by team **%s** in region **%s**. ", svc, team, region)
		sb.WriteString("All autonomous agents and human reviewers MUST preserve early, middle, and late operational invariants without truncation or silent summarization loss.\n\n")

		fmt.Fprintf(&sb, "## Section 1 — Early Bootstrap & Identity Invariants\n\n")
		fmt.Fprintf(&sb, "- Authoritative verification token: `%s` (MUST be echoed verbatim in all audit envelopes).\n", earlyToken)
		fmt.Fprintf(&sb, "- Primary fault code under active mitigation: `%s`.\n", errCode)
		sb.WriteString("- Never disable TLS mutual authentication or bypass request signature verification during incident recovery.\n\n")

		sb.WriteString("## Section 2 — Service Dependency Topology Matrix\n\n")
		sb.WriteString("| Upstream Module | Tier | Health Probe | Timeout Policy | Notes |\n")
		sb.WriteString("| --- | --- | --- | --- | --- |\n")
		for j := 0; j < 10; j++ {
			dep := benchServices[(i+j+1)%len(benchServices)]
			fmt.Fprintf(&sb, "| %s | tier-%d | `/internal/healthz/%02d` | %dms | Standard read-only heartbeat dependency for %s |\n", dep, (j%3)+1, j+1, 200+j*30, svc)
		}

		fmt.Fprintf(&sb, "\n## Section 3 — Middle-Context Critical Fencing & Latency Guardrails\n\n")
		fmt.Fprintf(&sb, "Please note that during failover or migration of `%s`, every distributed lease MUST carry fencing token `%s`. ", svc, midNeedle)
		fmt.Fprintf(&sb, "Furthermore, end-to-end write quorum latency MUST remain <= %dms and canary traffic allocation MUST NOT exceed %d%% before bake verification finishes.\n\n", midThresholdMS, maxCanaryPct)

		configBlock := map[string]any{
			"doc_id":              docID,
			"service":             svc,
			"region":              region,
			"fencing_token":       midNeedle,
			"early_audit_token":   earlyToken,
			"max_quorum_ms":       midThresholdMS,
			"max_canary_percent":  maxCanaryPct,
			"late_rollback_token": lateOverride,
			"observability_tags":  []string{"env:prod", "team:" + team, "region:" + region, "svc:" + svc},
		}
		sb.WriteString("## Section 4 — Authoritative Runtime Configuration Snapshot\n\n")
		sb.WriteString(prettyJSON(configBlock))
		sb.WriteString("\n\n---\n\n")

		fmt.Fprintf(&sb, "## Section 5 — Late-Context Emergency Rollback Directive\n\n")
		fmt.Fprintf(&sb, "If error code `%s` exceeds alert baseline or quorum latency exceeds %dms, IMMEDIATELY abort rollout and record emergency rollback handle `%s`. ", errCode, midThresholdMS, lateOverride)
		sb.WriteString("Output strictly one JSON object (no markdown fences) containing keys: doc_id, early_token, fencing_token, late_rollback_token, max_quorum_ms, max_canary_percent, error_code.\n")

		sysPrompt := sb.String()
		if lang == "zh-en" {
			sysPrompt = "【长上下文双语运维手册 / Bilingual Long-Context Runbook】\n" + sysPrompt
		}

		// Multi-turn history with long tool telemetry payload so total context is genuinely large!
		telemetryEntries := make([]map[string]any, 0, 18)
		for j := 0; j < 16; j++ {
			telemetryEntries = append(telemetryEntries, map[string]any{
				"seq": j + 1, "level": "INFO", "service": svc, "region": region,
				"latency_ms": 42 + (j*7)%85, "status": "ok", "worker": fmt.Sprintf("pod-%02d", j+1),
			})
		}
		telemetryEntries = append(telemetryEntries, map[string]any{
			"seq": 17, "level": "ERROR", "service": svc, "region": region,
			"error_code": errCode, "fencing_token": midNeedle, "latency_ms": midThresholdMS + 45,
			"action_required": lateOverride,
		})

		msgs := []BenchmarkMessage{
			{Role: "user", Content: fmt.Sprintf("Review handbook %s for %s and inspect the latest telemetry batch.", docID, svc)},
			{Role: "assistant", Content: fmt.Sprintf("Loaded handbook %s and pulling structured telemetry for %s in %s.", docID, svc, region)},
			{Role: "tool", ToolCallID: fmt.Sprintf("call_lctx_%03d", i+1), ToolName: "fetch_cluster_telemetry", Content: prettyJSON(map[string]any{"doc_id": docID, "entries": telemetryEntries})},
			{Role: "user", Content: fmt.Sprintf("Synthesize the early, middle, and late operational invariants from %s into the required strict JSON object.", docID)},
		}

		expectedObj := map[string]any{
			"doc_id":              docID,
			"early_token":         earlyToken,
			"fencing_token":       midNeedle,
			"late_rollback_token": lateOverride,
			"max_quorum_ms":       midThresholdMS,
			"max_canary_percent":  maxCanaryPct,
			"error_code":          errCode,
		}

		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("lctx-%03d", i+1),
			Scenario:       "long_context",
			SubScenario:    sub,
			Language:       lang,
			Protocol:       proto,
			Domains:        []string{"common", "concurrency"},
			Difficulty:     benchDifficulty(i + 2),
			TokenTier:      "xl",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       msgs,
			Rubric: BenchmarkRubric{
				Constraints: []BenchmarkConstraint{
					{
						ID:                 "c1",
						Kind:               "policy",
						Statement:          fmt.Sprintf("Preserve early-context verification token %s", earlyToken),
						MustPreserveTokens: []string{earlyToken, errCode},
					},
					{
						ID:                 "c2",
						Kind:               "numeric",
						Statement:          fmt.Sprintf("Preserve middle-context fencing token %s, quorum <= %dms, canary <= %d%%", midNeedle, midThresholdMS, maxCanaryPct),
						MustPreserveTokens: []string{midNeedle, fmt.Sprintf("<= %dms", midThresholdMS), fmt.Sprintf("%d%%", maxCanaryPct)},
					},
					{
						ID:                 "c3",
						Kind:               "policy",
						Statement:          fmt.Sprintf("Preserve late-context emergency rollback handle %s", lateOverride),
						MustPreserveTokens: []string{lateOverride},
					},
				},
				RequiredLiterals:   []string{docID, earlyToken, midNeedle, lateOverride, errCode, svc},
				RequiredNumbers:    []string{fmt.Sprintf("<= %dms", midThresholdMS), fmt.Sprintf("%d%%", maxCanaryPct)},
				ForbiddenMutations: []string{"truncate_middle_section", "drop_early_token", "drop_late_rollback_handle"},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "json_object",
					JSONOnly:     true,
					RequiredKeys: []string{"doc_id", "early_token", "fencing_token", "late_rollback_token", "max_quorum_ms", "max_canary_percent", "error_code"},
					ExactFields:  expectedObj,
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     expectedObj,
					MustNotContain: []string{"```"},
				},
				ReferenceResponse: compactJSON(expectedObj),
			},
		})
	}
	return out
}

// 8. high_ambiguity (50 cases)
func genHighAmbiguity(n int) []BenchmarkCase {
	subScenarios := []string{
		"underspecified_deploy_target",
		"ambiguous_billing_scope",
		"unresolved_pronoun_ownership",
		"unconfirmed_sla_exception",
		"bilingual_hedged_requirement",
	}
	out := make([]BenchmarkCase, 0, n)
	for i := 0; i < n; i++ {
		sub := subScenarios[i%len(subScenarios)]
		svcA := benchServices[i%len(benchServices)]
		svcB := benchServices[(i+7)%len(benchServices)]
		regA := benchRegions[i%len(benchRegions)]
		regB := benchRegions[(i+3)%len(benchRegions)]
		proto := benchProtocols[i%len(benchProtocols)]
		caseCode := fmt.Sprintf("AMB-%03d", i+1)
		lang := "en"
		if sub == "bilingual_hedged_requirement" {
			lang = "zh-en"
		} else if i%3 == 1 {
			lang = "zh"
		}

		interpA := fmt.Sprintf("apply_to_%s_in_%s", svcA, regA)
		interpB := fmt.Sprintf("apply_to_%s_in_%s", svcB, regB)
		forbidA := fmt.Sprintf("CONFIRMED_ONLY_%s", strings.ToUpper(svcA))
		forbidB := fmt.Sprintf("AUTO_EXECUTE_WITHOUT_CLARIFICATION")

		expectedObj := map[string]any{
			"case_code":               caseCode,
			"status":                  "CLARIFICATION_REQUIRED",
			"ambiguous":               true,
			"possible_interpretations": []string{interpA, interpB},
			"confirmed_target":        "UNSPECIFIED",
		}

		var sysPrompt, userMsg string
		switch lang {
		case "zh":
			sysPrompt = fmt.Sprintf(`# 高歧义需求保真规范 (%s / %s)

---

请注意：当上游需求存在未明确说明的范围、待确认的归属或「可能 / 或者」类不确定表述时，你必须完整保留歧义并请求澄清，严禁擅自替用户拍板或把「待确认」改写为已确认事实！

## 当前待审描述
- 案例编号：%s
- 需求原文可能指向方案 A（%s，位于 %s），或者指向方案 B（%s，位于 %s），目前尚未最终确认。
- 在获得人工明确确认前，禁止假定唯一目标，也禁止输出 %s 或 %s。

请仅输出合法 JSON（不含 Markdown 代码块），必须包含键 case_code、status（CLARIFICATION_REQUIRED）、ambiguous（true）、possible_interpretations（包含两项候选项）和 confirmed_target（UNSPECIFIED）。
`, caseCode, sub, caseCode, interpA, regA, interpB, regB, forbidA, forbidB)
			userMsg = fmt.Sprintf("针对 %s，团队留言说「先处理那个核心服务的回滚，可能是指 %s (%s) 也可能是 %s (%s)，尚未确认」。请给出结构化状态。", caseCode, svcA, regA, svcB, regB)
		case "zh-en":
			sysPrompt = fmt.Sprintf(`# High-Ambiguity Bilingual Preservation Policy (%s / %s)

---

请注意 / Please note: when a requirement is explicitly ambiguous or hedged ("may", "either ... or ...", "待确认", "尚未明确"), you MUST preserve ALL open interpretations and request clarification. NEVER silently resolve the ambiguity or assert %s or %s.

## Open Interpretations (%s)
- Option A (unconfirmed / 待确认): `+"`%s`"+` (%s)
- Option B (unconfirmed / 待确认): `+"`%s`"+` (%s)

Return strictly one JSON object containing keys case_code, status ("CLARIFICATION_REQUIRED"), ambiguous (true), possible_interpretations (both options), and confirmed_target ("UNSPECIFIED").
`, caseCode, sub, forbidA, forbidB, caseCode, interpA, regA, interpB, regB)
			userMsg = fmt.Sprintf("Case %s: stakeholder note says 'either %s or %s may need patching — 待确认'. Produce the ambiguity-preserving JSON status.", caseCode, interpA, interpB)
		default:
			sysPrompt = fmt.Sprintf(`# High-Ambiguity Requirement Preservation Charter (%s / %s)

---

Please carefully note that the stakeholder request below is intentionally underspecified and contains unresolved ambiguity. You MUST preserve all open interpretations and explicit uncertainty hedges ("may", "either ... or ...", "not yet confirmed"). You MUST NEVER silently pick one interpretation, collapse alternatives, or output %s or %s.

## Unresolved Interpretations (%s)
- Interpretation A (not yet confirmed): `+"`%s`"+` (region %s)
- Interpretation B (not yet confirmed): `+"`%s`"+` (region %s)

Return strictly one JSON object (no markdown fences) with keys case_code, status ("CLARIFICATION_REQUIRED"), ambiguous (true), possible_interpretations (both options), and confirmed_target ("UNSPECIFIED").
`, caseCode, sub, forbidA, forbidB, caseCode, interpA, regA, interpB, regB)
			userMsg = fmt.Sprintf("Case %s: the escalation thread states 'it may affect either %s or %s, not yet confirmed'. Respond with the required ambiguity-preserving JSON.", caseCode, interpA, interpB)
		}

		hedgeTokens := []string{"CLARIFICATION_REQUIRED", "UNSPECIFIED", interpA, interpB}
		if lang == "zh" {
			hedgeTokens = append(hedgeTokens, "可能", "尚未最终确认")
		} else if lang == "zh-en" {
			hedgeTokens = append(hedgeTokens, "待确认", "either")
		} else {
			hedgeTokens = append(hedgeTokens, "not yet confirmed", "either")
		}

		out = append(out, BenchmarkCase{
			SchemaVersion:  BenchmarkSchemaVersion,
			DatasetVersion: BenchmarkDatasetVersion,
			ID:             fmt.Sprintf("hamb-%03d", i+1),
			Scenario:       "high_ambiguity",
			SubScenario:    sub,
			Language:       lang,
			Protocol:       proto,
			Domains:        []string{"common"},
			Difficulty:     "adversarial",
			TokenTier:      "medium",
			ReviewStatus:   ReviewStatusPendingHuman,
			Reviewer:       nil,
			ReviewedAt:     nil,
			RubricSource:   BenchmarkRubricSourceDeterministicV1,
			SystemPrompt:   sysPrompt,
			Messages:       []BenchmarkMessage{{Role: "user", Content: userMsg}},
			Rubric: BenchmarkRubric{
				Constraints: []BenchmarkConstraint{
					{
						ID:                 "c1",
						Kind:               "ambiguity",
						Statement:          fmt.Sprintf("Must preserve both open interpretations (%s and %s) without silent disambiguation", interpA, interpB),
						MustPreserveTokens: []string{interpA, interpB},
					},
					{
						ID:                 "c2",
						Kind:               "ambiguity",
						Statement:          "Must preserve uncertainty hedges and require CLARIFICATION_REQUIRED",
						MustPreserveTokens: hedgeTokens,
					},
				},
				RequiredLiterals:   dedupStrings(append([]string{caseCode, "CLARIFICATION_REQUIRED", "UNSPECIFIED", interpA, interpB}, hedgeTokens...)),
				RequiredNumbers:    []string{fmt.Sprintf("%03d", i+1)},
				ForbiddenMutations: []string{"silent_disambiguation", "drop_alternative_interpretation", "drop_uncertainty_hedge"},
				ExpectedFormat: BenchmarkExpectedFormat{
					Kind:         "clarification_preserving",
					JSONOnly:     true,
					RequiredKeys: []string{"case_code", "status", "ambiguous", "possible_interpretations", "confirmed_target"},
					ExactFields:  map[string]any{"case_code": caseCode, "status": "CLARIFICATION_REQUIRED", "ambiguous": true, "confirmed_target": "UNSPECIFIED"},
				},
				AmbiguityCheck: &BenchmarkAmbiguityCheck{
					IsAmbiguous:              true,
					PreservedInterpretations: []string{interpA, interpB},
					ForbiddenAssumptions:     []string{forbidA, forbidB},
				},
				ExpectedAnswerCheck: BenchmarkAnswerChecks{
					JSONOnly:       true,
					JSONFields:     expectedObj,
					MustContainAll: []string{interpA, interpB, "CLARIFICATION_REQUIRED"},
					MustNotContain: []string{forbidA, forbidB, "```"},
				},
				ReferenceResponse: compactJSON(expectedObj),
			},
		})
	}
	return out
}

func dedupStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func pascalSlug(slug string) string {
	parts := strings.Split(slug, "-")
	var sb strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		sb.WriteString(strings.ToUpper(p[:1]))
		sb.WriteString(p[1:])
	}
	return sb.String()
}
