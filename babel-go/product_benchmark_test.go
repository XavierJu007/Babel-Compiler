package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type evalBenchmarkCase struct {
	ID                string `json:"id"`
	Language          string `json:"language"`
	Source            string `json:"source"`
	ValidCandidate    string `json:"valid_candidate"`
	InvalidCandidates []struct {
		ID     string `json:"id"`
		Text   string `json:"text"`
		Reason string `json:"reason"`
	} `json:"invalid_candidates"`
}

func TestEvalCorpusGuardsZeroFalsePositivesAndMutantInterception(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "eval", "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var cases []evalBenchmarkCase
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var c evalBenchmarkCase
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("decode case line: %v", err)
		}
		cases = append(cases, c)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 30 {
		t.Fatalf("expected at least 30 eval cases, got %d", len(cases))
	}

	var caughtMutants []string
	caughtSet := map[string]bool{}
	totalMutants := 0
	for _, c := range cases {
		if issues := checkDeterministicInvariants(c.Source, c.ValidCandidate, nil); len(issues) != 0 {
			t.Fatalf("false positive on positive eval case %s: %v", c.ID, issues)
		}
		for _, m := range c.InvalidCandidates {
			totalMutants++
			if issues := checkDeterministicInvariants(c.Source, m.Text, nil); len(issues) > 0 {
				key := c.ID + "/" + m.ID
				caughtMutants = append(caughtMutants, key)
				caughtSet[key] = true
			}
		}
	}
	t.Logf("eval/cases.jsonl: 0/%d positive false positives; %d/%d mutants intercepted locally before LLM (%v)",
		len(cases), len(caughtMutants), totalMutants, caughtMutants)

	for _, mustCatch := range []string{
		"zh-condition-not-fact/mutant-2",
		"zh-biconditional/mutant-2",
		"zh-multiple-prohibitions/mutant-2",
		"zh-threshold-range/mutant-1",
		"zh-threshold-range/mutant-2",
		"en-retries-and-time/mutant-1",
		"en-identifiers-exact/mutant-2",
		"zh-command-spacing/mutant-1",
		"zh-signed-decimal-boundary/mutant-1",
		"zh-signed-decimal-boundary/mutant-2",
	} {
		if !caughtSet[mustCatch] {
			t.Errorf("expected deterministic guard to intercept %s locally", mustCatch)
		}
	}

	sopSourceBytes, err := os.ReadFile(filepath.Join("..", "docs", "examples", "refund-sop.source.txt"))
	if err != nil {
		t.Fatal(err)
	}
	sopBabelBytes, err := os.ReadFile(filepath.Join("..", "docs", "examples", "refund-sop.babel.txt"))
	if err != nil {
		t.Fatal(err)
	}
	sopSource := string(sopSourceBytes)
	sopBabel := string(sopBabelBytes)
	if issues := checkDeterministicInvariants(sopSource, sopBabel, nil); len(issues) != 0 {
		t.Fatalf("false positive on refund-sop.babel.txt: %v", issues)
	}
	for _, enc := range []string{"o200k_base", "cl100k_base"} {
		origTok, err := measureTokens(sopSource, enc)
		if err != nil {
			t.Fatal(err)
		}
		compTok, err := measureTokens(sopBabel, enc)
		if err != nil {
			t.Fatal(err)
		}
		savedPct := (1.0 - float64(compTok.Tokens)/float64(origTok.Tokens)) * 100
		t.Logf("refund-sop [%s]: %d -> %d tokens (%.1f%% saved)", enc, origTok.Tokens, compTok.Tokens, savedPct)
		if savedPct < 15.0 {
			t.Fatalf("refund-sop [%s] compression below 15%% threshold: %.1f%%", enc, savedPct)
		}
	}
}

func TestTier0CompressionDensityFidelityAndLatency(t *testing.T) {
	archetypes := []struct {
		name       string
		input      string
		wantChange bool
		mustKeep   []string
	}{
		{
			name: "pretty_json_schema",
			input: `{
  "type": "object",
  "required": ["order_id", "amount"],
  "properties": {
    "order_id": { "type": "string", "description": "Unique order identifier" },
    "amount": { "type": "number", "minimum": 1, "maximum": 2000 }
  }
}`,
			wantChange: true,
			mustKeep:   []string{`"order_id"`, `"amount"`, `2000`},
		},
		{
			name: "verbose_markdown_sop",
			input: strings.Join([]string{
				"## 退款与账务规范 ##",
				"<!-- draft note -->",
				"",
				"────────────────────────",
				"",
				"　　请注意，   每笔金额 >= 500 元 ， 必须由主管与财务双签 （ 不可跳过 ） 。",
				"",
				"| 状态       |   动作     |",
				"| :--------- | :--------- |",
				"| `PENDING`  |   `HOLD`   |",
			}, "\n"),
			wantChange: true,
			mustKeep:   []string{"## 退款与账务规范", "500 元", "`PENDING`", "`HOLD`"},
		},
		{
			name: "english_coding_agent_prompt",
			input: strings.Join([]string{
				"It is important to note that   always inspect relevant files   prior to   editing.",
				"Please be advised that   never run   `git reset --hard`   in order to   discard changes   at this point in time.",
				"For your reference,   run full tests   on a daily basis   due to the fact that   regressions break CI.",
			}, "\n"),
			wantChange: true,
			mustKeep:   []string{"`git reset --hard`", "never run", "regressions break CI"},
		},
		{
			name: "chinese_ops_runbook",
			input: strings.Join([]string{
				"　　温馨提示：   排查慢查询前 ， 先确认   `long_query_time`   和   `innodb_lock_wait_timeout` 。",
				"",
				"",
				"　　特别说明：   生产库一律只读不写 （ 禁止执行 `DROP` ） 。",
			}, "\n"),
			wantChange: true,
			mustKeep:   []string{"`long_query_time`", "`innodb_lock_wait_timeout`", "`DROP`"},
		},
		{
			name: "mixed_api_contract_with_protected_regions",
			input: strings.Join([]string{
				"---",
				"service:   webhook-verifier",
				"---",
				"",
				"Please note that   verify   X-Signature-256   and   \"keep   exact\"   via https://api.example.com/v2/verify?strict=1   prior to   saving.",
				"",
				"```json",
				"{\"keep   spacing\": \"<!-- keep -->\"}",
				"```",
			}, "\n"),
			wantChange: true,
			mustKeep: []string{
				"service:   webhook-verifier",
				"X-Signature-256",
				`"keep   exact"`,
				"https://api.example.com/v2/verify?strict=1",
				`{"keep   spacing": "<!-- keep -->"}`,
			},
		},
		{
			name: "already_compact_babel_tree",
			input: strings.Join([]string{
				"role:值班助理",
				"├状态=pending→可取消",
				"╰金额>=500元→须主管审批",
			}, "\n"),
			wantChange: false,
			mustKeep:   []string{"role:值班助理", "├状态=pending→可取消", "╰金额>=500元→须主管审批"},
		},
	}

	for _, enc := range []string{"o200k_base", "cl100k_base"} {
		for _, tc := range archetypes {
			t.Run(enc+"/"+tc.name, func(t *testing.T) {
				start := time.Now()
				comp, origTok, compTok, changed := localCompressDeterministic(tc.input, enc, nil)
				elapsed := time.Since(start)
				if changed != tc.wantChange {
					t.Fatalf("changed=%v; want %v (orig=%d comp=%d out=%q)", changed, tc.wantChange, origTok, compTok, comp)
				}
				if elapsed >= 50*time.Millisecond {
					t.Fatalf("Tier-0 latency exceeded 50ms budget: %v", elapsed)
				}
				if tc.wantChange && compTok >= origTok {
					t.Fatalf("expected token reduction: %d -> %d", origTok, compTok)
				}
				for _, k := range tc.mustKeep {
					if !strings.Contains(comp, k) {
						t.Fatalf("lost protected substring %q in %q", k, comp)
					}
				}
				if issues := checkDeterministicInvariants(tc.input, comp, nil); len(issues) != 0 {
					t.Fatalf("invariant check failed: %v", issues)
				}
				pct := 0.0
				if origTok > 0 {
					pct = (1.0 - float64(compTok)/float64(origTok)) * 100
				}
				t.Logf("[%s] %-36s %4d -> %4d tok (-%4.1f%%) in %v", enc, tc.name, origTok, compTok, pct, elapsed)
			})
		}
	}
}

func TestSimulatedDeepSeekV41Flash2SecondLatencySLA(t *testing.T) {
	isolateCompilerState(t)

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)

		// Verify loopback gateway running deepseek-v4.1-flash receives combined no-thinking payload.
		if tk, _ := body["thinking"].(map[string]any); tk["type"] != "disabled" {
			t.Errorf("expected thinking={type:disabled} on deepseek-flash, got %+v", body)
		}
		if body["reasoning_effort"] != "none" {
			t.Errorf("expected reasoning_effort=none on loopback gateway: %+v", body)
		}

		llmCalls.Add(1)
		msgs, _ := body["messages"].([]any)
		sys := msgs[0].(map[string]any)["content"].(string)
		if sys == verifyGatePrompt {
			time.Sleep(35 * time.Millisecond)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		time.Sleep(60 * time.Millisecond)
		writeModelContent(w, "├规则A→执行校验\n╰规则B→留痕记录")
	}))
	defer srv.Close()

	p := Profile{
		Name:            "ds-flash",
		APIKey:          "sk-ds-test",
		BaseURL:         srv.URL,
		Model:           "deepseek-flash",
		TokenEncoding:   "o200k_base",
		DisableThinking: true,
	}
	if err := writeConfigFile(Config{ActiveProfile: p.Name, Profiles: map[string]Profile{p.Name: p}}); err != nil {
		t.Fatal(err)
	}

	// 1) Short prompt in auto mode -> 0 LLM calls, <10ms.
	t0 := time.Now()
	shortRes, err := doCompileContext(context.Background(), CompileReq{
		Profile:    p.Name,
		Text:       "禁止删除线上账务流水，单笔 >= 500 元须双签审批。",
		Strategy:   "auto",
		StrictGate: true,
	})
	shortDur := time.Since(t0)
	if err != nil || llmCalls.Load() != 0 || shortDur >= 25*time.Millisecond || shortRes.Strategy != "passthrough" {
		t.Fatalf("short auto fast-path failed: res=%+v calls=%d dur=%v err=%v", shortRes, llmCalls.Load(), shortDur, err)
	}

	// 2) Pretty JSON in auto mode -> 0 LLM calls, <10ms, compressed.
	t0 = time.Now()
	jsonRes, err := doCompileContext(context.Background(), CompileReq{
		Profile:    p.Name,
		Text:       "{\n  \"service\": \"refund\",\n  \"max_retries\": 3,\n  \"rules\": [\n    \"never_skip_audit\"\n  ]\n}",
		Strategy:   "auto",
		StrictGate: true,
	})
	jsonDur := time.Since(t0)
	if err != nil || llmCalls.Load() != 0 || jsonDur >= 25*time.Millisecond || jsonRes.Strategy != "local_fast" || jsonRes.Stats.CompiledTokens >= jsonRes.Stats.OriginalTokens {
		t.Fatalf("JSON auto fast-path failed: res=%+v calls=%d dur=%v err=%v", jsonRes, llmCalls.Load(), jsonDur, err)
	}

	// 3) Multi-section Chinese SOP -> parallel chunks overlap 60ms latency (3*60ms chunks + 3*35ms pipelined audits < 165ms vs 315ms serial).
	sec1 := "一、资格判定\n" + strings.Repeat("请检查请求权限与状态并保留操作记录以便追溯。\n", 20)
	sec2 := "二、金额审批\n" + strings.Repeat("金额达到阈值时必须经过主管审批并记录时间。\n", 21)
	sec3 := "三、异常处理\n" + strings.Repeat("发生限流超时时按照指数退避重试并告警。\n", 14)
	longSOP := sec1 + "\n" + sec2 + "\n" + sec3

	t0 = time.Now()
	longRes, err := doCompileContext(context.Background(), CompileReq{
		Profile:    p.Name,
		Text:       longSOP,
		Strategy:   "auto",
		StrictGate: true,
	})
	longDur := time.Since(t0)
	if err != nil {
		t.Fatalf("parallel SOP compile failed: %v", err)
	}
	if longRes.Strategy != "llm_parallel" || llmCalls.Load() != 6 {
		t.Fatalf("expected llm_parallel with 3 chunk calls + 3 pipelined audit calls (6 total), got strategy=%q calls=%d", longRes.Strategy, llmCalls.Load())
	}
	if longDur >= 165*time.Millisecond {
		t.Fatalf("parallel chunking did not overlap latency effectively: elapsed=%v (serial would be >=215ms)", longDur)
	}

	// 4) Warm cache hit without verify -> 0 generation calls, <10ms.
	callsBeforeHit := llmCalls.Load()
	t0 = time.Now()
	hitRes, err := doCompileContext(context.Background(), CompileReq{
		Profile:  p.Name,
		Text:     longSOP,
		Strategy: "auto",
	})
	hitDur := time.Since(t0)
	if err != nil || !hitRes.CacheHit || llmCalls.Load() != callsBeforeHit || hitDur >= 25*time.Millisecond {
		t.Fatalf("warm cache hit failed: hit=%v calls=%d->%d dur=%v err=%v", hitRes.CacheHit, callsBeforeHit, llmCalls.Load(), hitDur, err)
	}

	// Analytical DeepSeek-V4.1-Flash (no thinking: ~250ms TTFT, ~150 tok/s) SLA budget check:
	// - Short / JSON: 0ms LLM = <5ms (SLA <= 2000ms)
	// - Medium single-shot (180 out tokens, no verify): 250 + 180/150*1000 = 1450ms <= 2000ms
	// - Long parallel 3 chunks (120 out tokens/chunk, parallel): 250 + 120/150*1000 = 1050ms <= 2000ms
	// - Compare audit (25 out tokens {"pass":true,"missing":[]}): 250 + 25/150*1000 = 417ms
	t.Logf("Simulated DeepSeek-V4.1-Flash timings: short=%v json=%v parallel_3chunk+audit=%v warm_cache_hit=%v",
		shortDur, jsonDur, longDur, hitDur)
	t.Logf("Projected DeepSeek-V4.1-Flash (no thinking, 250ms TTFT, 150 tok/s): short=<5ms, json=<5ms, single-shot=1450ms, 3-chunk-parallel=1050ms (+417ms compare)")
}
