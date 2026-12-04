package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func setupProxyCacheTTLs(t *testing.T) {
	t.Helper()
	oldValTTL := proxyValidationCacheTTL
	oldNegTTL := proxyNegativeCacheTTL
	proxyValidationCacheTTL = 10 * time.Minute
	proxyNegativeCacheTTL = 10 * time.Minute
	validationCache.Reset()
	negativeCache.Reset()
	t.Cleanup(func() {
		proxyValidationCacheTTL = oldValTTL
		proxyNegativeCacheTTL = oldNegTTL
		validationCache.Reset()
		negativeCache.Reset()
	})
}

func TestProxySingleShotValidationRejectMemoSkipsRepeatAudit(t *testing.T) {
	isolateProxyState(t)
	setupProxyCacheTTLs(t)

	var genCalls, auditCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			auditCalls.Add(1)
			writeModelContent(w, `{"pass":false,"missing":["丢失审批约束"]}`)
			return
		}
		genCalls.Add(1)
		writeModelContent(w, "订单>=500元时流转")
	}))
	defer srv.Close()

	p := Profile{
		Name:          "proxy-prof",
		APIKey:        "gen-key",
		BaseURL:       srv.URL,
		Model:         "gen",
		TokenEncoding: "o200k_base",
	}
	if err := writeConfigFile(Config{ActiveProfile: p.Name, Profiles: map[string]Profile{p.Name: p}}); err != nil {
		t.Fatal(err)
	}

	shortText := "当订单金额大于等于 500 元时，必须经过主管审批后才能继续执行退款流程。"
	req := CompileReq{
		Profile:               p.Name,
		Text:                  shortText,
		Strategy:              "deep",
		StrictGate:            true,
		SkipAuditIfNotShorter: true,
		proxyPath:             true,
	}

	_, err1 := doCompileContext(context.Background(), req)
	var vErr1 *ValidationError
	if !errors.As(err1, &vErr1) || vErr1.Validation.Status != "failed" {
		t.Fatalf("expected first call ValidationError(failed), got %v", err1)
	}

	_, err2 := doCompileContext(context.Background(), req)
	var vErr2 *ValidationError
	if !errors.As(err2, &vErr2) || vErr2.Validation.Status != "failed" {
		t.Fatalf("expected second call ValidationError(failed), got %v", err2)
	}
	if len(vErr2.Validation.Issues) == 0 || !strings.Contains(vErr2.Validation.Issues[0], "已跳过重复校验") {
		t.Fatalf("expected reject memo issue, got %+v", vErr2.Validation.Issues)
	}
	if genCalls.Load() != 1 || auditCalls.Load() != 1 {
		t.Fatalf("expected 1 gen call and 1 audit call (reject memo skipped 2nd audit), got gen=%d audit=%d",
			genCalls.Load(), auditCalls.Load())
	}
}

func TestProxyChunkedValidationPartialFallbackAndMemoReuse(t *testing.T) {
	isolateProxyState(t)
	setupProxyCacheTTLs(t)

	var genCalls, auditCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			auditCalls.Add(1)
			if strings.Contains(body.Messages[1].Content, "SECTION_TWO_MARKER") {
				writeModelContent(w, `{"pass":false,"missing":["第二块缺少退避策略"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			writeModelContent(w, "├块一:SECTION_ONE_MARKER 验签名与时间戳")
			return
		}
		writeModelContent(w, "└块二候选:SECTION_TWO_MARKER REJECTED_TWO")
	}))
	defer srv.Close()

	p := Profile{
		Name:          "proxy-prof",
		APIKey:        "gen-key",
		BaseURL:       srv.URL,
		Model:         "gen",
		TokenEncoding: "o200k_base",
	}
	if err := writeConfigFile(Config{ActiveProfile: p.Name, Profiles: map[string]Profile{p.Name: p}}); err != nil {
		t.Fatal(err)
	}

	doc, _, sec2 := twoSectionChunkedDoc()
	req := CompileReq{
		Profile:               p.Name,
		Text:                  doc,
		Strategy:              "deep",
		ParallelChunks:        true,
		StrictGate:            true,
		SkipAuditIfNotShorter: true,
		proxyPath:             true,
	}

	out1, err1 := doCompileContext(context.Background(), req)
	if err1 != nil {
		t.Fatalf("first proxy chunked compile failed: %v", err1)
	}
	if out1.Validation.Status != "passed" || !strings.Contains(out1.Reason, "保留原文") {
		t.Fatalf("expected passed with partial fallback reason, got val=%+v reason=%q", out1.Validation, out1.Reason)
	}
	if !strings.Contains(out1.Compiled, "├块一:SECTION_ONE_MARKER 验签名与时间戳") ||
		!strings.Contains(out1.Compiled, strings.TrimRight(sec2, "\r\n")) ||
		strings.Contains(out1.Compiled, "REJECTED_TWO") {
		t.Fatalf("unexpected compiled output: %q", out1.Compiled)
	}
	genAfter1, auditAfter1 := genCalls.Load(), auditCalls.Load()
	if genAfter1 != 2 || auditAfter1 != 2 {
		t.Fatalf("expected 2 gen + 2 audit on cold run, got gen=%d audit=%d", genAfter1, auditAfter1)
	}

	out2, err2 := doCompileContext(context.Background(), req)
	if err2 != nil {
		t.Fatalf("second proxy chunked compile failed: %v", err2)
	}
	if out2.Compiled != out1.Compiled || !strings.Contains(out2.Reason, "近期同一候选已被同一校验配置拒绝") {
		t.Fatalf("second run mismatch: got compiled=%q reason=%q; want compiled=%q and reject-memo reason",
			out2.Compiled, out2.Reason, out1.Compiled)
	}
	if genCalls.Load() != genAfter1 || auditCalls.Load() != auditAfter1 {
		t.Fatalf("expected zero extra gen/audit calls on second run, got gen=%d->%d audit=%d->%d",
			genAfter1, genCalls.Load(), auditAfter1, auditCalls.Load())
	}
}

func TestProxyChunkedAllPassedPopulatesFullValidationCache(t *testing.T) {
	isolateProxyState(t)
	setupProxyCacheTTLs(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "SECTION_ONE_MARKER") {
			writeModelContent(w, "├块一:SECTION_ONE_MARKER 验签名与时间戳")
			return
		}
		writeModelContent(w, "└块二:SECTION_TWO_MARKER 限流退避重试")
	}))
	defer srv.Close()

	p := Profile{
		Name:          "proxy-prof",
		APIKey:        "gen-key",
		BaseURL:       srv.URL,
		Model:         "gen",
		TokenEncoding: "o200k_base",
	}
	if err := writeConfigFile(Config{ActiveProfile: p.Name, Profiles: map[string]Profile{p.Name: p}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := twoSectionChunkedDoc()
	req := CompileReq{
		Profile:               p.Name,
		Text:                  doc,
		Strategy:              "deep",
		ParallelChunks:        true,
		StrictGate:            true,
		SkipAuditIfNotShorter: true,
		proxyPath:             true,
	}

	out, err := doCompileContext(context.Background(), req)
	if err != nil {
		t.Fatalf("expected all-passed proxy chunked compile, got err: %v", err)
	}
	if out.Validation.Status != "passed" || out.Reason != "" {
		t.Fatalf("unexpected validation/reason: val=%+v reason=%q", out.Validation, out.Reason)
	}

	vkey := makeValidationCacheKey(req, p.ValidationMode, p, p, out.Compiled)
	if cached, ok := validationCache.Get(vkey); !ok || cached.Status != "passed" {
		t.Fatalf("expected full validationCache entry to be populated, ok=%v cached=%+v", ok, cached)
	}
}
