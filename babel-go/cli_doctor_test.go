package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCLIDoctorReadOnlyCredentialBoundariesWarningsAndProbe(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// 1. Read-only check on unconfigured temp workspace must create ZERO files and exit non-zero for missing key.
	_ = os.Remove(configPath())
	cfgPath := configPath()
	compileCache := cacheFilePath()
	valCache := validationCacheFilePath()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor"}, strings.NewReader(""), false, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected exit 1 when API key is missing, got 0 stdout=%s", stdout.String())
	}
	for _, p := range []string{cfgPath, compileCache, valCache} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("doctor must be strictly read-only, unexpected file created: %s", p)
		}
	}

	// 2. Corrupt cache file produces warn while still respecting read-only guarantee.
	if err := os.WriteFile(compileCache, []byte("{corrupt-json"), 0600); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}

	// 3. Invalid outbound URL & non-local public proxy address fail cleanly.
	cfgBad := Config{
		ActiveProfile: "badprof",
		Profiles: map[string]Profile{
			"badprof": {
				Name:    "badprof",
				BaseURL: "http://169.254.169.254/v1",
				Model:   "deepseek-chat",
				APIKey:  "env:MISSING_DOCTOR_VAR",
			},
		},
	}
	if err := writeConfigFile(cfgBad); err != nil {
		t.Fatalf("writeConfigFile bad: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-serve", "192.0.2.1:8080", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 for missing env var + SSRF URL + non-local public serve, got %d", code)
	}
	var badRep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &badRep); err != nil {
		t.Fatalf("decode doctor json: %v\nraw=%s", err, stdout.String())
	}
	if badRep.OK {
		t.Fatalf("expected bad report ok=false")
	}
	checkStatus := map[string]string{}
	for _, c := range badRep.Checks {
		checkStatus[c.Name] = c.Status
	}
	for _, failName := range []string{"credential", "compiler_url", "proxy"} {
		if checkStatus[failName] != "fail" {
			t.Fatalf("expected %s=fail, got %q (all=%+v)", failName, checkStatus[failName], checkStatus)
		}
	}
	if checkStatus["caches"] != "warn" {
		t.Fatalf("expected corrupt cache warning, got %q", checkStatus["caches"])
	}

	// 4. DeepSeek without disable_thinking yields warn with exit 0 when credential & URL are valid.
	secretToken := "sk-doctor-secret-should-never-appear-999"
	t.Setenv("BABEL_DOCTOR_TEST_KEY", secretToken)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"probe-1","model":"mock-deepseek","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	cfgWarn := Config{
		ActiveProfile: "ds-warn",
		Profiles: map[string]Profile{
			"ds-warn": {
				Name:            "ds-warn",
				BaseURL:         upstream.URL + "/v1",
				Model:           "deepseek-chat",
				APIKey:          "env:BABEL_DOCTOR_TEST_KEY",
				DisableThinking: false,
			},
			"ds-ok": {
				Name:            "ds-ok",
				BaseURL:         upstream.URL + "/v1",
				Model:           "deepseek-chat",
				APIKey:          "env:BABEL_DOCTOR_TEST_KEY",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfgWarn); err != nil {
		t.Fatalf("writeConfigFile valid: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn-only doctor run to exit 0, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), secretToken) || strings.Contains(stderr.String(), secretToken) {
		t.Fatalf("doctor leaked resolved API secret!")
	}
	if !strings.Contains(stdout.String(), "未关闭思考模式") {
		t.Fatalf("expected DeepSeek thinking warning, got:\n%s", stdout.String())
	}

	// 5. Running proxy + -probe with explicit valid profile yields exit 0 and passes probe + proxy.
	proxyAddr, shutdownProxy, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "ds-ok",
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdownProxy()

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-profile", "ds-ok", "-serve", proxyAddr, "-probe", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected live probe + proxy doctor to exit 0, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), secretToken) {
		t.Fatalf("doctor -json leaked resolved API secret!")
	}
	var okRep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &okRep); err != nil {
		t.Fatalf("decode ok report: %v\nraw=%s", err, stdout.String())
	}
	if !okRep.OK {
		t.Fatalf("expected ok=true, got %+v", okRep)
	}
	okMap := map[string]string{}
	for _, c := range okRep.Checks {
		okMap[c.Name] = c.Status
	}
	if okMap["proxy"] != "pass" || okMap["probe"] != "pass" || okMap["credential"] != "pass" {
		t.Fatalf("expected proxy/probe/credential pass, got %+v", okMap)
	}
}

func TestCLIDoctorLinkedProfilesDryRunBreakerAndCacheThreshold(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer upstream.Close()

	// 1. Missing audit_profile & unresolved reader_profile env:VAR fail cleanly in linked_profiles without leaking secrets.
	mainSecret := "sk-doctor-main-secret-should-hide"
	t.Setenv("BABEL_DOCTOR_MAIN_KEY", mainSecret)
	cfgBrokenLink := Config{
		ActiveProfile: "mainp",
		Profiles: map[string]Profile{
			"mainp": {
				Name:          "mainp",
				BaseURL:       upstream.URL + "/v1",
				Model:         "gpt-4o-mini",
				APIKey:        "env:BABEL_DOCTOR_MAIN_KEY",
				AuditProfile:  "missing-auditor",
				ReaderProfile: "readerp",
			},
			"readerp": {
				Name:    "readerp",
				BaseURL: upstream.URL + "/v1",
				Model:   "gpt-4o-mini",
				APIKey:  "env:MISSING_READER_VAR_XYZ",
			},
		},
	}
	if err := writeConfigFile(cfgBrokenLink); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit when linked_profiles fail, got 0")
	}
	var brokenRep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &brokenRep); err != nil {
		t.Fatalf("decode broken report: %v\n%s", err, stdout.String())
	}
	brokenMap := map[string]doctorCheck{}
	for _, c := range brokenRep.Checks {
		brokenMap[c.Name] = c
	}
	lp := brokenMap["linked_profiles"]
	if lp.Status != "fail" || !strings.Contains(lp.Detail, "audit_profile=missing-auditor") || !strings.Contains(lp.Detail, "MISSING_READER_VAR_XYZ") {
		t.Fatalf("unexpected linked_profiles check: %+v", lp)
	}
	if strings.Contains(stdout.String(), mainSecret) || strings.Contains(stderr.String(), mainSecret) {
		t.Fatalf("doctor leaked main secret")
	}

	// 2. Valid linked_profiles pass without leaking secondary secrets; oversized cache reports skip notice.
	secSecret := "sk-doctor-linked-secret-888"
	t.Setenv("BABEL_DOCTOR_LINKED_KEY", secSecret)
	cfgValid := Config{
		ActiveProfile: "mainp",
		Profiles: map[string]Profile{
			"mainp": {
				Name:          "mainp",
				BaseURL:       upstream.URL + "/v1",
				Model:         "gpt-4o-mini",
				APIKey:        "env:BABEL_DOCTOR_MAIN_KEY",
				AuditProfile:  "auditorp",
				ReaderProfile: "readerp",
			},
			"auditorp": {
				Name:    "auditorp",
				BaseURL: upstream.URL + "/v1",
				Model:   "gpt-4o-mini",
				APIKey:  "env:BABEL_DOCTOR_LINKED_KEY",
			},
			"readerp": {
				Name:    "readerp",
				BaseURL: upstream.URL + "/v1",
				Model:   "gpt-4o-mini",
				APIKey:  "env:BABEL_DOCTOR_LINKED_KEY",
			},
		},
	}
	if err := writeConfigFile(cfgValid); err != nil {
		t.Fatal(err)
	}

	t.Setenv("BABEL_CACHE_MAX_BYTES", "16")
	if err := os.WriteFile(cacheFilePath(), []byte(strings.Repeat("x", 64)), 0600); err != nil {
		t.Fatal(err)
	}

	// 3. Running proxy in Dry-Run with default_domains=["auto"] and OPEN breaker reports mode, domains, and warn status.
	dryRunTrue := true
	autoDomains := "auto"
	proxyAddr, shutdownProxy, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "mainp",
		DryRun:         &dryRunTrue,
		DefaultDomains: &autoDomains,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdownProxy()

	compilerCB = newCircuitBreaker(1, 60*time.Second)
	compilerCB.RecordFailure()

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-serve", proxyAddr, "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn-only report to exit 0, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), mainSecret) || strings.Contains(stdout.String(), secSecret) {
		t.Fatalf("doctor leaked resolved API secret")
	}
	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, stdout.String())
	}
	checkMap := map[string]doctorCheck{}
	for _, c := range rep.Checks {
		checkMap[c.Name] = c
	}
	if checkMap["linked_profiles"].Status != "pass" {
		t.Fatalf("expected linked_profiles pass, got %+v", checkMap["linked_profiles"])
	}
	if !strings.Contains(checkMap["caches"].Detail, "已跳过完整性校验") {
		t.Fatalf("expected cache threshold skip notice, got %+v", checkMap["caches"])
	}
	proxyCheck := checkMap["proxy"]
	if proxyCheck.Status != "warn" || !strings.Contains(proxyCheck.Summary, "[DRY-RUN]") ||
		!strings.Contains(proxyCheck.Detail, "domains=auto") || !strings.Contains(proxyCheck.Detail, "circuit=OPEN") {
		t.Fatalf("unexpected proxy check for dry-run + open breaker: %+v", proxyCheck)
	}
}

func TestCLIDoctorAndProxyStatusSupportWildcardLANListener(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	t.Setenv("BABEL_LAN_TEST_KEY", "sk-lan-doctor-test")
	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_LAN_TEST_KEY",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	proxyAddr, shutdownProxy, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "0.0.0.0:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "main",
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(0.0.0.0:0): %v", err)
	}
	defer shutdownProxy()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-serve", proxyAddr, "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("doctor -serve %s failed code=%d out=%s err=%s", proxyAddr, code, stdout.String(), stderr.String())
	}
	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode doctor report: %v\n%s", err, stdout.String())
	}
	var proxyStatus string
	for _, c := range rep.Checks {
		if c.Name == "proxy" {
			proxyStatus = c.Status
		}
	}
	if proxyStatus != "pass" {
		t.Fatalf("expected proxy=pass for wildcard LAN listener %s, got %q (checks=%+v)", proxyAddr, proxyStatus, rep.Checks)
	}

	if !strings.HasPrefix(proxyAddr, "0.0.0.0:") {
		t.Fatalf("expected 0.0.0.0:<port> actual addr, got %q", proxyAddr)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-proxy-status", "-serve", proxyAddr}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("-proxy-status -serve %s failed code=%d out=%s err=%s", proxyAddr, code, stdout.String(), stderr.String())
	}
	statusOut := stdout.String()
	if !strings.Contains(statusOut, "[OK] Babel 代理运行中: http://127.0.0.1:") ||
		(!strings.Contains(statusOut, "局域网地址:") && !strings.Contains(statusOut, "监听模式: lan")) {
		t.Fatalf("unexpected -proxy-status output:\n%s", statusOut)
	}
}

func TestCLIDoctorUsesEnvServeAddrWhenFlagOmitted(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	t.Setenv("BABEL_ENV_SERVE_DOCTOR_KEY", "sk-env-serve-doctor-test")
	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_ENV_SERVE_DOCTOR_KEY",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	proxyAddr, shutdownProxy, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "0.0.0.0:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "main",
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdownProxy()

	t.Setenv("BABEL_SERVE_ADDR", proxyAddr)

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("doctor using BABEL_SERVE_ADDR=%s failed code=%d out=%s err=%s", proxyAddr, code, stdout.String(), stderr.String())
	}
	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode doctor report: %v\n%s", err, stdout.String())
	}
	var proxyCheck doctorCheck
	for _, c := range rep.Checks {
		if c.Name == "proxy" {
			proxyCheck = c
			break
		}
	}
	if proxyCheck.Status != "pass" {
		t.Fatalf("expected proxy=pass via BABEL_SERVE_ADDR=%s, got %+v", proxyAddr, proxyCheck)
	}

	// Explicit -serve still overrides BABEL_SERVE_ADDR.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-serve", "127.0.0.1:1", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected explicit offline -serve to override BABEL_SERVE_ADDR and fail")
	}
}
