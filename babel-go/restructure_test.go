package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const outlineSource = "你是值班助理，负责执行发布。\n一、备份要求\n先备份配置，备份成功后才可部署。\n二、发布要求\n发布前须经负责人批准；发布失败须回滚。\n三、记录要求\n每步记录结果，记录保留180天。"
const outlineDraft = "一、备份要求\n备份成功后才可部署。\n二、发布要求\n负责人批准后发布；失败须回滚。\n三、记录要求\n每步留痕，保留180天。"
const outlineGraph = "role:值班助理→执行发布\n├部署仅当备份配置已成功∧负责人已批准\n│ └发布失败→须回滚\n└∀步记录结果,保留180天"

func TestOutlineRewriteCachesOnlyFinalCandidateAndRevalidates(t *testing.T) {
	isolateDomainIntegration(t)
	var generations, rewrites, audits atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
			t.Error("invalid compiler request")
			http.Error(w, "invalid request", 400)
			return
		}
		system, input := body.Messages[0].Content, body.Messages[1].Content
		switch {
		case system == verifyGatePrompt:
			audits.Add(1)
			var payload map[string]string
			if json.Unmarshal([]byte(input), &payload) != nil || !reflect.DeepEqual(payload, map[string]string{"original": outlineSource, "candidate": outlineGraph}) {
				t.Error("audit saw a draft instead of the final relation candidate")
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
		case strings.HasSuffix(system, outlineRewriteInstruction):
			rewrites.Add(1)
			payload := decodeCompilerInput(t, input)
			if payload.Original != outlineSource || payload.Candidate != outlineDraft {
				t.Error("rewrite lost original or changed its untrusted draft")
			}
			writeModelContent(w, outlineGraph)
		default:
			generations.Add(1)
			if payload := decodeCompilerInput(t, input); payload.Original != outlineSource || payload.Candidate != "" {
				t.Error("initial compilation lost original")
			}
			writeModelContent(w, outlineDraft)
		}
	}))
	defer provider.Close()
	request := CompileReq{Text: outlineSource, APIKey: "fixture", BaseURL: provider.URL, StrictGate: true}
	profile, err := resolveCompileProfile(loadConfig(), request)
	if err != nil {
		t.Fatal(err)
	}
	dialect, err := composeDialect(request.Mode, request.Domains, request.Text)
	if err != nil {
		t.Fatal(err)
	}
	// Even a restored draft under the current identity must not bypass shape
	// checks or be mistaken for the result of the new compilation.
	cacheMutex.Lock()
	diskCache[makeCacheKey(dialect, profile, request.Text)] = CacheEntry{Compiled: outlineDraft}
	cacheMutex.Unlock()
	for i := 0; i < 2; i++ {
		result, err := doCompile(request)
		if err != nil || result.Compiled != outlineGraph || result.Validation.Status != "passed" || result.CacheHit != (i > 0) {
			t.Fatalf("compile %d: %+v error=%v", i, result, err)
		}
	}
	if generations.Load() != 1 || rewrites.Load() != 1 || audits.Load() != 2 {
		t.Fatalf("unexpected calls: generate=%d rewrite=%d audit=%d", generations.Load(), rewrites.Load(), audits.Load())
	}
	cacheMutex.RLock()
	defer cacheMutex.RUnlock()
	if len(diskCache) != 1 {
		t.Fatalf("expected only the final candidate in cache, got %d", len(diskCache))
	}
	for _, entry := range diskCache {
		if entry.Compiled != outlineGraph {
			t.Fatal("numbered draft was cached")
		}
	}
}

func TestRepeatedOutlineFailsWithoutAuditOrCache(t *testing.T) {
	for _, strict := range []bool{false, true} {
		t.Run(map[bool]string{false: "without semantic audit", true: "strict"}[strict], func(t *testing.T) {
			isolateDomainIntegration(t)
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body compilerRequestBody
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
					t.Error("invalid model request")
					http.Error(w, "invalid request", http.StatusBadRequest)
					return
				}
				if body.Messages[0].Content == verifyGatePrompt {
					t.Error("failed outline reached semantic audit")
				}
				writeModelContent(w, outlineDraft)
			}))
			defer provider.Close()
			payload, _ := json.Marshal(CompileReq{Text: outlineSource, APIKey: "fixture", BaseURL: provider.URL, StrictGate: strict})
			response := httptest.NewRecorder()
			newServerMux().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/compile", bytes.NewReader(payload)))
			var result struct {
				Validation ValidationResult `json:"validation"`
			}
			if json.Unmarshal(response.Body.Bytes(), &result) != nil || response.Code != http.StatusUnprocessableEntity || result.Validation.Status != "failed" || !strings.Contains(strings.Join(result.Validation.Issues, " "), "表达结构未达标") {
				t.Fatalf("outline was not reported as an expression failure: %d %s", response.Code, response.Body.String())
			}
			cacheMutex.RLock()
			entries := len(diskCache)
			cacheMutex.RUnlock()
			if calls.Load() != 2 || entries != 0 {
				t.Fatalf("rewrite was unbounded or draft cached: calls=%d cache=%d", calls.Load(), entries)
			}
		})
	}
}

func TestOutlineRewriteDoesNotBypassSemanticRejection(t *testing.T) {
	isolateDomainIntegration(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		switch call {
		case 1:
			writeModelContent(w, outlineDraft)
		case 2:
			writeModelContent(w, strings.Replace(outlineGraph, "∧", "∨", 1))
		default:
			writeModelContent(w, `{"pass":false,"missing":["把前置条件合取改成析取"]}`)
		}
	}))
	defer provider.Close()
	result, err := doCompile(CompileReq{Text: outlineSource, APIKey: "fixture", BaseURL: provider.URL, StrictGate: true})
	var rejected *ValidationError
	if !errors.As(err, &rejected) || result.Validation.Status != "failed" || result.Validation.Method != "llm_compare" || calls.Load() != 3 {
		t.Fatalf("restructuring implied semantic success: result=%+v err=%v calls=%d", result, err, calls.Load())
	}
}

func TestOutlineRewriteStopsOnUpstreamErrorOrCancellation(t *testing.T) {
	for _, failure := range []string{"generation", "rewrite", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := calls.Add(1)
				if failure == "cancel" {
					cancel()
					return
				}
				if failure == "generation" || failure == "rewrite" && call == 2 {
					http.Error(w, "fixture failure", http.StatusBadGateway)
					return
				}
				writeModelContent(w, outlineDraft)
			}))
			defer provider.Close()
			_, err := generateBabelCandidate(ctx, Profile{APIKey: "fixture", BaseURL: provider.URL}, Dialect{Prompt: commonCompilerRules}, outlineSource)
			wantCalls := int32(1)
			if failure == "rewrite" {
				wantCalls = 2
			}
			if err == nil || calls.Load() != wantCalls || failure == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("failure caused extra requests or disappeared: calls=%d err=%v", calls.Load(), err)
			}
		})
	}
}

func TestOutlineFailureKeepsProxyOriginalWithoutOpeningCircuit(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeModelContent(w, outlineDraft)
	}))
	defer provider.Close()
	profile := Profile{APIKey: "fixture", BaseURL: provider.URL, Model: "fixture"}
	text, logID, before, after := translateMessageBlockContext(context.Background(), "openai", "user", outlineSource, profile, getDialect(defaultDialectName), nil, nil)
	if text != outlineSource || logID == "" || before != after || calls.Load() != 2 {
		t.Fatalf("outline failure changed proxy input: text=%q calls=%d", text, calls.Load())
	}
	if status := compilerCB.Status(); status["state"] != "CLOSED" || status["failures"] != 0 {
		t.Fatalf("expression failure counted as an unavailable model: %+v", status)
	}
}

func TestEnglishOutlineRewriteUsesEnglishInstructionWithoutHan(t *testing.T) {
	isolateDomainIntegration(t)
	const enSource = "1. Eligibility\nAllow cancel only if order state is pending.\n2. Approval Chain\nRequire manager approval if amount >= 500 USD."
	const enFlatDraft = "Eligibility: state=pending allows cancel.\nApproval Chain: amount>=500 USD requires manager approval."
	const enBulletReorg = "Order cancel policy:\n- only if state=pending.\n- amount>=500 USD -> require manager approval."

	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		if call == 1 {
			if sys != composedEnglishCompilerPrompt {
				t.Errorf("expected composedEnglishCompilerPrompt on call 1")
			}
			writeModelContent(w, enFlatDraft)
			return
		}
		if !strings.HasSuffix(sys, outlineRewriteInstructionEN) {
			t.Errorf("expected English rewrite instruction on call 2, got %q", sys)
		}
		for _, r := range sys {
			if r >= 0x4e00 && r <= 0x9fff {
				t.Errorf("English rewrite prompt contained Han character %q", r)
				break
			}
		}
		writeModelContent(w, enBulletReorg)
	}))
	defer provider.Close()

	dialect, err := composeDialect("", nil, enSource)
	if err != nil {
		t.Fatal(err)
	}
	got, err := generateBabelCandidate(context.Background(), Profile{APIKey: "k", BaseURL: provider.URL, Model: "m"}, dialect, enSource)
	if err != nil || got != enBulletReorg || calls.Load() != 2 {
		t.Fatalf("English rewrite failed: got=%q calls=%d err=%v", got, calls.Load(), err)
	}
}

func TestRestructureNormalizesTopLevelBulletsWithoutExtraLLMCall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		candidate string
		want      string
	}{
		{
			name: "dash bullets",
			candidate: "role:值班助理→执行发布\n" +
				"- 部署仅当备份配置已成功∧负责人已批准\n" +
				"- 发布失败→须回滚\n" +
				"- ∀步记录结果,保留180天",
			want: "role:值班助理→执行发布\n" +
				"├部署仅当备份配置已成功∧负责人已批准\n" +
				"├发布失败→须回滚\n" +
				"└∀步记录结果,保留180天",
		},
		{
			name: "asterisk bullets with nested sub-bullets",
			candidate: "role:值班助理→执行发布\n" +
				"* 部署条件:\n" +
				"  - 备份配置已成功\n" +
				"  - 负责人已批准\n" +
				"* 发布失败→须回滚；∀步记录结果,保留180天",
			want: "role:值班助理→执行发布\n" +
				"├部署条件:\n" +
				"  - 备份配置已成功\n" +
				"  - 负责人已批准\n" +
				"└发布失败→须回滚；∀步记录结果,保留180天",
		},
		{
			name: "unicode dot bullets",
			candidate: "role:值班助理→执行发布\n" +
				"• 部署仅当备份配置已成功∧负责人已批准\n" +
				"• 发布失败→须回滚；∀步记录结果,保留180天",
			want: "role:值班助理→执行发布\n" +
				"├部署仅当备份配置已成功∧负责人已批准\n" +
				"└发布失败→须回滚；∀步记录结果,保留180天",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateDomainIntegration(t)
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				writeModelContent(w, tc.candidate)
			}))
			defer provider.Close()

			dialect, err := composeDialect("", nil, outlineSource)
			if err != nil {
				t.Fatal(err)
			}
			got, err := generateBabelCandidate(context.Background(), Profile{APIKey: "k", BaseURL: provider.URL, Model: "m"}, dialect, outlineSource)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("expected 1 LLM call (no rewrite round-trip), got %d", calls.Load())
			}
			if got != tc.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, tc.want)
			}
			if issues := babelStructureIssues(outlineSource, got); len(issues) != 0 {
				t.Fatalf("normalized tree failed structure check: %v", issues)
			}
			if issues := checkDeterministicInvariants(outlineSource, got, nil); len(issues) != 0 {
				t.Fatalf("normalized tree failed deterministic invariants: %v", issues)
			}
		})
	}
}

func TestRestructureSkipsBulletNormalizationWhenTitlesInheritedOrMaskedOrInvalid(t *testing.T) {
	for _, tc := range []struct {
		name  string
		draft string
	}{
		{
			name: "inherited outline titles still rewrite",
			draft: "备份要求:\n" +
				"- 备份成功后才可部署。\n" +
				"发布要求:\n" +
				"- 负责人批准后发布；失败须回滚；每步留痕保留180天。",
		},
		{
			name: "masked bullets inside code block do not count",
			draft: "role:值班助理→执行发布\n" +
				"- 部署仅当备份配置已成功∧负责人已批准\n" +
				"```\n- 发布失败→须回滚\n- ∀步记录结果,保留180天\n```",
		},
		{
			name: "missing numeric invariant forces LLM rewrite",
			draft: "role:值班助理→执行发布\n" +
				"- 部署仅当备份配置已成功∧负责人已批准\n" +
				"- 发布失败→须回滚；∀步记录结果",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateDomainIntegration(t)
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					writeModelContent(w, tc.draft)
					return
				}
				writeModelContent(w, outlineGraph)
			}))
			defer provider.Close()

			dialect, err := composeDialect("", nil, outlineSource)
			if err != nil {
				t.Fatal(err)
			}
			got, err := generateBabelCandidate(context.Background(), Profile{APIKey: "k", BaseURL: provider.URL, Model: "m"}, dialect, outlineSource)
			if err != nil || got != outlineGraph || calls.Load() != 2 {
				t.Fatalf("expected rewrite fallback (calls=2, got=outlineGraph), got calls=%d err=%v text=%q", calls.Load(), err, got)
			}
		})
	}
}

func TestRestructurePreCompactsOriginalAndPostCompactsCandidate(t *testing.T) {
	t.Run("pre-compacts original JSON and whitespace while keeping fences intact", func(t *testing.T) {
		isolateDomainIntegration(t)
		source := "角色: 值班助理   \n\n\n" +
			"配置示例:\n{\n  \"timeout\": 30,\n  \"retries\": 3\n}\n\n" +
			"```go\nfunc ok() {\n\n\n}\n```"
		var seenOriginal string
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenOriginal = decodeCompilerInput(t, body.Messages[1].Content).Original
			// Candidate intentionally wrapped in a bare fence while original has ```go fence:
			// bare fence must NOT be unwrapped because original already contains ```.
			writeModelContent(w, "```\nrole:值班助理; timeout:30; retries:3\n```")
		}))
		defer provider.Close()

		got, err := generateBabelCandidate(context.Background(), Profile{APIKey: "k", BaseURL: provider.URL, Model: "m"}, Dialect{Prompt: commonCompilerRules}, source)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(seenOriginal, `{"timeout":30,"retries":3}`) {
			t.Fatalf("expected embedded JSON pre-compaction in compiler input, got %q", seenOriginal)
		}
		if strings.Contains(seenOriginal, "\n\n\n") || strings.Contains(seenOriginal, "   \n") {
			// Verify only unmasked blank runs/trailing spaces collapsed while fence blank lines stayed intact.
			if !strings.Contains(seenOriginal, "func ok() {\n\n\n}") {
				t.Fatalf("pre-compaction altered blank lines inside fenced code block: %q", seenOriginal)
			}
			if strings.HasPrefix(seenOriginal, "角色: 值班助理   \n") {
				t.Fatalf("pre-compaction failed to trim unmasked trailing line spaces: %q", seenOriginal)
			}
		}
		if !strings.HasPrefix(got, "```") {
			t.Fatalf("post-compaction unwrapped bare fence even though original contained code fences: %q", got)
		}
	})

	t.Run("post-compacts bare fence, trailing spaces, blank runs, and embedded JSON", func(t *testing.T) {
		isolateDomainIntegration(t)
		var calls atomic.Int32
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			writeModelContent(w, "```\nrole:值班助理→执行发布   \n\n\n- 部署仅当备份配置已成功∧负责人已批准  \n- 发布失败→须回滚；∀步记录结果,保留180天\n\n```")
		}))
		defer provider.Close()

		got, err := generateBabelCandidate(context.Background(), Profile{APIKey: "k", BaseURL: provider.URL, Model: "m"}, Dialect{Prompt: commonCompilerRules}, outlineSource)
		if err != nil {
			t.Fatal(err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected single LLM call after bare-fence unwrap + bullet normalization, got %d", calls.Load())
		}
		want := "role:值班助理→执行发布\n\n├部署仅当备份配置已成功∧负责人已批准\n└发布失败→须回滚；∀步记录结果,保留180天"
		if got != want {
			t.Fatalf("post-compaction mismatch:\ngot:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("post-compacts embedded JSON and repair path preserves invariants", func(t *testing.T) {
		isolateDomainIntegration(t)
		source := "请校验规则：\n{\n  \"max_retries\": 3,\n  \"strict\": true\n}\n超时 30 秒。"
		var repairInput babelCompilerInput
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			repairInput = decodeCompilerInput(t, body.Messages[1].Content)
			writeModelContent(w, "```\n规则: {\"max_retries\": 3, \"strict\": true}  \n\n\n超时 30s\n```")
		}))
		defer provider.Close()

		got, err := repairLiteralInvariants(context.Background(), Profile{APIKey: "k", BaseURL: provider.URL, Model: "m"}, Dialect{Prompt: commonCompilerRules}, source, "超时 30s", []string{"max_retries"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(repairInput.Original, `{"max_retries":3,"strict":true}`) {
			t.Fatalf("repair input original was not pre-compacted: %q", repairInput.Original)
		}
		want := "规则: {\"max_retries\":3,\"strict\":true}\n\n超时 30s"
		if got != want {
			t.Fatalf("repaired post-compaction mismatch:\ngot:\n%q\nwant:\n%q", got, want)
		}
		if issues := checkDeterministicInvariants(source, got, nil); len(issues) != 0 {
			t.Fatalf("post-compacted output failed invariants against exact original: %v", issues)
		}
	})

	t.Run("postCompactBabelCandidate preserves single trailing newline when present", func(t *testing.T) {
		orig := "When the certificate expires, the service becomes unavailable. Restart only after replacing the certificate."
		cand := "certificate expired → service unavailable.\nRestart only after certificate replacement.\n"
		if got := postCompactBabelCandidate(orig, cand); got != cand {
			t.Fatalf("expected exact trailing newline candidate preserved:\ngot:  %q\nwant: %q", got, cand)
		}
		candWithSpaces := "certificate expired → service unavailable. \nRestart only after certificate replacement.   \n"
		if got := postCompactBabelCandidate(orig, candWithSpaces); got != cand {
			t.Fatalf("expected trailing spaces compacted while preserving trailing newline:\ngot:  %q\nwant: %q", got, cand)
		}
	})
}
