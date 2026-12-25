package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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
	t.Setenv("BABEL_LANG", "zh")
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
	t.Setenv("BABEL_LANG", "zh")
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
	t.Setenv("BABEL_LANG", "zh")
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

func TestCLIDoctorAuthTokenProbing401AndNonLoopbackAdvisory(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	t.Setenv("BABEL_DOCTOR_AUTH_TEST_KEY", "sk-doctor-auth-test-key")
	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_AUTH_TEST_KEY",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	// 1. Running proxy with BABEL_AUTH_TOKEN set: doctor passes X-Babel-Auth-Token and succeeds seamlessly.
	const adminToken = "babel-admin-doctor-secret-42"
	t.Setenv("BABEL_AUTH_TOKEN", adminToken)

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

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-serve", proxyAddr, "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("doctor with BABEL_AUTH_TOKEN failed code=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), adminToken) || strings.Contains(stderr.String(), adminToken) {
		t.Fatalf("doctor leaked BABEL_AUTH_TOKEN secret!")
	}
	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, stdout.String())
	}
	checks := map[string]doctorCheck{}
	for _, c := range rep.Checks {
		checks[c.Name] = c
	}
	if checks["proxy"].Status != "pass" || checks["proxy_auth"].Status != "pass" {
		t.Fatalf("expected proxy and proxy_auth pass, got proxy=%+v proxy_auth=%+v", checks["proxy"], checks["proxy_auth"])
	}

	// 2. When /api/* returns 401 (token missing or mismatched in doctor's shell), emit actionable BABEL_AUTH_TOKEN check.
	t.Setenv("BABEL_AUTH_TOKEN", "")
	authGateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Babel-Service", "babel-compiler")
			_, _ = w.Write([]byte(`{"status":"ok","version":"test","profile":{"name":"main"},"circuit":{"state":"CLOSED"},"proxy_speed":{},"metrics":{},"roi":{}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"unauthorized"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer authGateSrv.Close()
	gateAddr := strings.TrimPrefix(authGateSrv.URL, "http://")

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-serve", gateAddr, "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 on 401 /api/* probe, got %d out=%s", code, stdout.String())
	}
	var rep401 doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep401); err != nil {
		t.Fatalf("decode 401 report: %v", err)
	}
	checks401 := map[string]doctorCheck{}
	for _, c := range rep401.Checks {
		checks401[c.Name] = c
	}
	pa401 := checks401["proxy_auth"]
	if pa401.Status != "warn" || !strings.Contains(pa401.Summary, "BABEL_AUTH_TOKEN") || !strings.Contains(pa401.Hint, "BABEL_AUTH_TOKEN") {
		t.Fatalf("expected actionable BABEL_AUTH_TOKEN warning on 401, got %+v", pa401)
	}

	// 3. Non-loopback BABEL_SERVE_ADDR / -serve with empty BABEL_AUTH_TOKEN emits advisory warning while keeping ok=true.
	t.Setenv("BABEL_SERVE_ADDR", "0.0.0.0:18080")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected non-loopback offline advisory to keep exit 0, got %d out=%s", code, stdout.String())
	}
	var repLAN doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repLAN); err != nil {
		t.Fatalf("decode LAN report: %v", err)
	}
	if !repLAN.OK {
		t.Fatalf("expected ok=true for non-loopback advisory, got %+v", repLAN)
	}
	var lanAuth doctorCheck
	for _, c := range repLAN.Checks {
		if c.Name == "proxy_auth" {
			lanAuth = c
		}
	}
	if lanAuth.Status != "warn" || !strings.Contains(lanAuth.Summary, "BABEL_AUTH_TOKEN") {
		t.Fatalf("expected non-loopback BABEL_AUTH_TOKEN advisory warn, got %+v", lanAuth)
	}
}

func TestCLIDoctorFallbackProfileValidationAndStateFiles(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer upstream.Close()

	t.Setenv("BABEL_DOCTOR_FB_MAIN_KEY", "sk-doctor-fb-main-key")

	// 1. Non-existent FallbackProfile warns in linked_profiles while active profile checks still pass.
	cfgMissingFB := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         upstream.URL + "/v1",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_FB_MAIN_KEY",
				FallbackProfile: "nonexistent-fb",
			},
		},
	}
	if err := writeConfigFile(cfgMissingFB); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 for missing fallback_profile, got %d out=%s", code, stdout.String())
	}
	var rep1 doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep1); err != nil {
		t.Fatal(err)
	}
	m1 := map[string]doctorCheck{}
	for _, c := range rep1.Checks {
		m1[c.Name] = c
	}
	if m1["config"].Status != "pass" || m1["credential"].Status != "pass" || m1["compiler_url"].Status != "pass" {
		t.Fatalf("expected active profile checks to pass despite broken fallback_profile, got %+v", m1)
	}
	if m1["linked_profiles"].Status != "warn" || !strings.Contains(m1["linked_profiles"].Detail, "fallback_profile=nonexistent-fb") {
		t.Fatalf("expected linked_profiles warn for missing fallback_profile, got %+v", m1["linked_profiles"])
	}
	if m1["state_files"].Status != "pass" {
		t.Fatalf("expected clean state_files pass, got %+v", m1["state_files"])
	}
	// Verify state_files check created zero files.
	for _, p := range []string{auditHistoryFilePath(), savingsFilePath()} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("doctor created unexpected state file: %s", p)
		}
	}

	// 2. FallbackProfile pointing to existing profile lacking credentials warns cleanly.
	cfgEmptyCredFB := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         upstream.URL + "/v1",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_FB_MAIN_KEY",
				FallbackProfile: "backup-nokey",
			},
			"backup-nokey": {
				Name:    "backup-nokey",
				BaseURL: upstream.URL + "/v1",
				Model:   "gpt-4o-mini",
				APIKey:  "",
			},
		},
	}
	if err := writeConfigFile(cfgEmptyCredFB); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 for fallback_profile lacking key, got %d out=%s", code, stdout.String())
	}
	var rep2 doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep2); err != nil {
		t.Fatal(err)
	}
	m2 := map[string]doctorCheck{}
	for _, c := range rep2.Checks {
		m2[c.Name] = c
	}
	if m2["linked_profiles"].Status != "warn" || !strings.Contains(m2["linked_profiles"].Detail, "fallback_profile=backup-nokey") {
		t.Fatalf("expected linked_profiles warn for backup-nokey, got %+v", m2["linked_profiles"])
	}

	// 3. Corrupt state file triggers state_files warning.
	if err := os.WriteFile(savingsFilePath(), []byte("{corrupt-savings"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 on corrupt savings state file, got %d", code)
	}
	var rep3 doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep3); err != nil {
		t.Fatal(err)
	}
	for _, c := range rep3.Checks {
		if c.Name == "state_files" {
			if c.Status != "warn" {
				t.Fatalf("expected state_files=warn on corrupt savings json, got %+v", c)
			}
		}
	}
	_ = os.Remove(savingsFilePath())

	// 4. Unwritable home directory triggers state_files warning on POSIX non-root.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		stateDir := filepath.Dir(auditHistoryFilePath())
		if err := os.Chmod(stateDir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(stateDir, 0700) })

		stdout.Reset()
		code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected warn exit 0 on unwritable state dir, got %d", code)
		}
		var rep4 doctorReport
		if err := json.Unmarshal(stdout.Bytes(), &rep4); err != nil {
			t.Fatal(err)
		}
		for _, c := range rep4.Checks {
			if c.Name == "state_files" && c.Status != "warn" {
				t.Fatalf("expected state_files=warn on unwritable dir, got %+v", c)
			}
		}
	}
}

func TestCLIDoctorExplicitLANIPProbeAndRemoteLANAuthProtection(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	t.Setenv("BABEL_DOCTOR_LAN_PROBE_KEY", "sk-doctor-lan-probe-key")
	const adminToken = "babel-admin-lan-secret-token-never-remote"
	t.Setenv("BABEL_AUTH_TOKEN", adminToken)

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_LAN_PROBE_KEY",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	var trapHits atomic.Int32
	var seenAuthToken atomic.Bool
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapHits.Add(1)
		if r.Header.Get("X-Babel-Auth-Token") != "" {
			seenAuthToken.Store(true)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trapProxy.Close()
	t.Setenv("HTTP_PROXY", trapProxy.URL)
	t.Setenv("http_proxy", trapProxy.URL)

	var remoteLAN string
	for _, candidate := range []string{"10.254.254.254", "172.31.254.254", "192.168.254.254", "100.127.254.254"} {
		if ip := net.ParseIP(candidate); ip != nil && !isLocalInterfaceNetIP(ip) {
			remoteLAN = candidate
			break
		}
	}
	if remoteLAN == "" {
		t.Fatal("could not find unused private IP")
	}

	if _, err := probeDoctorProxyAPIAuth(remoteLAN + ":18080"); err == nil {
		t.Fatalf("expected probeDoctorProxyAPIAuth(%s:18080) to reject non-local host", remoteLAN)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-serve", remoteLAN + ":18080", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected doctor -serve %s:18080 to fail with exit 1, got %d out=%s", remoteLAN, code, stdout.String())
	}
	var remoteRep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &remoteRep); err != nil {
		t.Fatalf("decode remote doctor report: %v\n%s", err, stdout.String())
	}
	remoteChecks := map[string]doctorCheck{}
	for _, c := range remoteRep.Checks {
		remoteChecks[c.Name] = c
	}
	if remoteChecks["proxy"].Status != "fail" {
		t.Fatalf("expected proxy=fail for remote non-local LAN IP, got %+v", remoteChecks["proxy"])
	}
	if trapHits.Load() != 0 || seenAuthToken.Load() {
		t.Fatalf("remote LAN probe contacted HTTP_PROXY or leaked auth token (hits=%d, token=%v)", trapHits.Load(), seenAuthToken.Load())
	}

	lanIPs := discoverLANIPv4s()
	if len(lanIPs) == 0 {
		t.Skip("no non-loopback local LAN interface IP available in this environment")
	}
	proxyAddr, shutdownProxy, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  net.JoinHostPort(lanIPs[0], "0"),
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "main",
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(%s:0): %v", lanIPs[0], err)
	}
	defer shutdownProxy()

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-serve", proxyAddr, "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("doctor -serve %s failed code=%d out=%s err=%s", proxyAddr, code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), adminToken) || strings.Contains(stderr.String(), adminToken) {
		t.Fatal("doctor leaked BABEL_AUTH_TOKEN")
	}
	var lanRep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &lanRep); err != nil {
		t.Fatalf("decode lan doctor report: %v\n%s", err, stdout.String())
	}
	lanChecks := map[string]doctorCheck{}
	for _, c := range lanRep.Checks {
		lanChecks[c.Name] = c
	}
	if lanChecks["proxy"].Status != "pass" || lanChecks["proxy_auth"].Status != "pass" {
		t.Fatalf("expected proxy and proxy_auth pass for explicit local LAN IP %s, got proxy=%+v proxy_auth=%+v",
			proxyAddr, lanChecks["proxy"], lanChecks["proxy_auth"])
	}
	if trapHits.Load() != 0 {
		t.Fatalf("local LAN doctor probe unexpectedly used HTTP_PROXY (%d hits)", trapHits.Load())
	}
}

func TestCLIDoctorSpoofedHealthzRefusesAuthTokenExfiltration(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	t.Setenv("BABEL_DOCTOR_SPOOF_KEY", "sk-doctor-spoof-test-key")
	const adminToken = "babel-admin-secret-must-not-exfiltrate"
	t.Setenv("BABEL_AUTH_TOKEN", adminToken)

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_SPOOF_KEY",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	var apiHits atomic.Int32
	var leakedAuth atomic.Bool
	spoofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Babel-Service", "babel-compiler")
			w.Header().Set("X-Babel-Instance-Proof", "deadbeef")
			_, _ = w.Write([]byte(`{"status":"ok","version":"test","profile":{"name":"main"},"circuit":{"state":"CLOSED"},"proxy_speed":{},"metrics":{},"roi":{}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			apiHits.Add(1)
			if r.Header.Get("X-Babel-Auth-Token") != "" || r.Header.Get("Authorization") != "" {
				leakedAuth.Store(true)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer spoofSrv.Close()
	spoofAddr := strings.TrimPrefix(spoofSrv.URL, "http://")

	if _, err := probeDoctorProxyAPIAuth(spoofAddr); err == nil {
		t.Fatalf("expected probeDoctorProxyAPIAuth(%s) to reject spoofed listener without instance proof", spoofAddr)
	}
	if apiHits.Load() != 0 || leakedAuth.Load() {
		t.Fatalf("probeDoctorProxyAPIAuth contacted /api/* or leaked auth token to spoofed listener (hits=%d, leaked=%v)", apiHits.Load(), leakedAuth.Load())
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-serve", spoofAddr, "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 on spoofed /healthz doctor check, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if apiHits.Load() != 0 || leakedAuth.Load() {
		t.Fatalf("doctor contacted /api/* or leaked BABEL_AUTH_TOKEN to spoofed listener (hits=%d, leaked=%v)", apiHits.Load(), leakedAuth.Load())
	}
	if strings.Contains(stdout.String(), adminToken) || strings.Contains(stderr.String(), adminToken) {
		t.Fatalf("doctor output leaked BABEL_AUTH_TOKEN")
	}

	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, stdout.String())
	}
	checks := map[string]doctorCheck{}
	for _, c := range rep.Checks {
		checks[c.Name] = c
	}
	if checks["proxy"].Status != "warn" {
		t.Fatalf("expected proxy=warn for unverified /healthz listener, got %+v", checks["proxy"])
	}
	if checks["proxy_auth"].Status != "warn" || !strings.Contains(checks["proxy_auth"].Summary, "BABEL_AUTH_TOKEN") {
		t.Fatalf("expected proxy_auth=warn refusing BABEL_AUTH_TOKEN, got %+v", checks["proxy_auth"])
	}
}

func TestCLIDoctorFileWritabilityAndOwnershipCheck(t *testing.T) {
	if isOwnedByCurrentUser(nil) {
		t.Fatalf("expected isOwnedByCurrentUser(nil) to be false")
	}
	tmpDir := t.TempDir()
	fPath := filepath.Join(tmpDir, "state.json")
	if err := os.WriteFile(fPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(fPath)
	if err != nil {
		t.Fatal(err)
	}
	if !isOwnedByCurrentUser(info) {
		t.Fatalf("expected temp file to be owned by current user")
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(fPath, 0400); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(fPath, 0600) })
		t.Setenv("BABEL_LANG", "zh")
		_, warn := inspectBoundedJSONFileReadOnly("测试状态", fPath, 1024, true)
		if !strings.Contains(warn, "缺少写权限") {
			t.Fatalf("expected read-only file warning, got %q", warn)
		}
	}
}

func TestCLIDoctorVersionUpdateAndDaemonDriftChecks(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	prevVer := version
	t.Cleanup(func() { version = prevVer })

	t.Setenv("BABEL_DOCTOR_UPD_KEY", "sk-doctor-update-test-key")
	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_UPD_KEY",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/v9.9.9", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer relSrv.Close()
	t.Setenv("BABEL_RELEASE_BASE", relSrv.URL)
	t.Setenv("BABEL_NO_UPDATE_CHECK", "")
	t.Setenv("DO_NOT_TRACK", "")

	// 1. Outdated version produces non-blocking version_update warning with fix_cmd="babel upgrade".
	version = "v2.0.0"
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn-only exit 0 for update available, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode doctor report: %v\n%s", err, stdout.String())
	}
	if !rep.OK {
		t.Fatalf("expected doctor OK=true on update warning")
	}
	checks := map[string]doctorCheck{}
	for _, c := range rep.Checks {
		checks[c.Name] = c
	}
	vu := checks["version_update"]
	if vu.Status != "warn" || vu.FixCmd != "babel upgrade" || !strings.Contains(vu.Summary, "v9.9.9") {
		t.Fatalf("unexpected version_update check: %+v", vu)
	}
	if checks["daemon_drift"].Status != "pass" {
		t.Fatalf("expected daemon_drift=pass when no drifted daemon running, got %+v", checks["daemon_drift"])
	}

	// 2. Live daemon with older version triggers daemon_drift warning with exact fix_cmd.
	version = "v9.9.9"
	rtDir, err := babelRuntimeDir()
	if err != nil {
		t.Fatalf("babelRuntimeDir: %v", err)
	}
	if err := os.MkdirAll(rtDir, 0700); err != nil {
		t.Fatal(err)
	}
	driftRecord := instanceProofRecord{
		Addr:      "127.0.0.1:18999",
		Token:     "tok-drift-check",
		PID:       os.Getpid(),
		Version:   "v1.5.0",
		Commit:    "abc123",
		Mode:      "active",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	rawRec, err := json.Marshal(driftRecord)
	if err != nil {
		t.Fatal(err)
	}
	recPath := filepath.Join(rtDir, "instance-drift-test.json")
	if err := os.WriteFile(recPath, rawRec, 0600); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn-only exit 0 for daemon drift, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	var repDrift doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repDrift); err != nil {
		t.Fatal(err)
	}
	if !repDrift.OK {
		t.Fatalf("expected doctor OK=true on daemon drift warning")
	}
	checksDrift := map[string]doctorCheck{}
	for _, c := range repDrift.Checks {
		checksDrift[c.Name] = c
	}
	if checksDrift["version_update"].Status != "pass" {
		t.Fatalf("expected version_update=pass when current == latest (v9.9.9), got %+v", checksDrift["version_update"])
	}
	dd := checksDrift["daemon_drift"]
	if dd.Status != "warn" || dd.FixCmd != "babel daemon stop && babel serve" ||
		!strings.Contains(dd.Detail, "127.0.0.1:18999") || !strings.Contains(dd.Detail, "v1.5.0") {
		t.Fatalf("unexpected daemon_drift check: %+v", dd)
	}

	// 3. Network offline never fails doctor OK.
	_ = os.Remove(filepath.Join(rtDir, "update-check.json"))
	t.Setenv("BABEL_RELEASE_BASE", "http://127.0.0.1:1")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline update check must not fail doctor, got exit %d out=%s", code, stdout.String())
	}
	var repOffline doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repOffline); err != nil {
		t.Fatal(err)
	}
	if !repOffline.OK {
		t.Fatalf("expected doctor OK=true when update server is offline")
	}
	for _, c := range repOffline.Checks {
		if c.Name == "version_update" && c.Status == "fail" {
			t.Fatalf("version_update must never be fail when offline: %+v", c)
		}
	}
}

func TestCLIDoctorLocalOnlyZeroKeyPassesWithoutProbeAndFailsWithProbe(t *testing.T) {
	_, cfgPath := isolateInitTestEnv(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Setenv("DO_NOT_TRACK", "1")
	t.Setenv("BABEL_LANG", "en")

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--config", cfgPath, "init", "--yes", "--preset", "local_only"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel init --yes --preset local_only failed: code=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}

	// 1. Without -probe, local_only with empty compiler API key must pass doctor (ok: true, exit 0).
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--config", cfgPath, "doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected doctor exit 0 for zero-key local_only, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode doctor json: %v\n%s", err, stdout.String())
	}
	if !rep.OK {
		t.Fatalf("expected doctor ok=true for zero-key local_only, got %+v", rep)
	}
	checks := map[string]doctorCheck{}
	for _, c := range rep.Checks {
		checks[c.Name] = c
	}
	if checks["credential"].Status != "pass" || !strings.Contains(checks["credential"].Summary, "local_only") {
		t.Fatalf("expected credential=pass mentioning local_only, got %+v", checks["credential"])
	}

	// 2. With explicit -probe, missing API key must still fail credential & probe.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--config", cfgPath, "doctor", "-probe", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected doctor -probe exit 1 on zero-key local_only, got %d out=%s", code, stdout.String())
	}
	var probeRep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &probeRep); err != nil {
		t.Fatalf("decode probe doctor json: %v", err)
	}
	probeChecks := map[string]doctorCheck{}
	for _, c := range probeRep.Checks {
		probeChecks[c.Name] = c
	}
	if probeRep.OK || probeChecks["credential"].Status != "fail" || probeChecks["probe"].Status != "fail" {
		t.Fatalf("expected credential=fail and probe=fail when -probe requested without key: %+v", probeRep)
	}

	// 3. Non-local_only preset (balanced) with empty API key must still fail credential.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--config", cfgPath, "init", "--yes", "--preset", "balanced"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("init balanced failed: %d", code)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--config", cfgPath, "doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected doctor exit 1 for balanced without compiler key, got %d out=%s", code, stdout.String())
	}
}

func TestCLIDoctorDaemonDriftSuggestsStopAllWhenMultipleDaemons(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Setenv("DO_NOT_TRACK", "1")

	prevVer := version
	version = "v2.3.1"
	t.Cleanup(func() { version = prevVer })

	origAlive := daemonProcessAliveFunc
	daemonProcessAliveFunc = func(pid int) bool { return pid == 81001 || pid == 81002 }
	t.Cleanup(func() { daemonProcessAliveFunc = origAlive })

	homeDir := os.Getenv("HOME")
	rtDir := filepath.Join(homeDir, ".babel_runtime")
	if err := os.MkdirAll(rtDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []instanceProofRecord{
		{Addr: "127.0.0.1:18991", PID: 81001, Token: strings.Repeat("1", 64), Version: "v2.3.0", Mode: "active", StartedAt: time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)},
		{Addr: "127.0.0.1:18992", PID: 81002, Token: strings.Repeat("2", 64), Version: "v2.3.0", Mode: "active", StartedAt: time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)},
	} {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rtDir, fmt.Sprintf("instance-multi-%d.json", rec.PID)), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}

	chk := checkDoctorDaemonDrift("v2.3.1")
	if chk.Status != "warn" || chk.FixCmd != "babel daemon stop all && babel serve" {
		t.Fatalf("expected FixCmd='babel daemon stop all && babel serve' for >1 daemons, got %+v", chk)
	}
}

func TestCLIDoctorRedactsInvalidProxyProbeAddressSecrets(t *testing.T) {
	t.Setenv("BABEL_LANG", "en")
	const (
		secretSK   = "sk-ant-api03-doctorsecret1234567890"
		secretPass = "plainDoctorPass88"
		secretQKey = "AIzaSyDoctorQuerySecret99999"
	)

	badAddrs := []string{
		"http://user:" + secretSK,
		"http://user:" + secretSK + "@127.0.0.1:8080",
		"http://user:" + secretPass + "@127.0.0.1:8080?key=" + secretQKey,
		"user:" + secretPass + "@127.0.0.1:8080",
		"127.0.0.1:" + secretSK,
		"https://" + secretSK + ".example.com:8080/v1",
		"https://127.0.0.1:8080/" + secretSK + "/healthz",
		"http://192.0.2.10:8080/token/" + secretQKey,
	}

	for _, raw := range badAddrs {
		checks := checkDoctorProxyWithAuth(raw, true)
		if len(checks) != 1 || checks[0].Name != "proxy" || checks[0].Status != "fail" {
			t.Fatalf("expected proxy fail check for %q, got %+v", raw, checks)
		}
		combined := checks[0].Summary + "\n" + checks[0].Detail
		for _, secret := range []string{secretSK, secretPass, secretQKey} {
			if strings.Contains(combined, secret) {
				t.Fatalf("P1-5 regression: checkDoctorProxyWithAuth(%q) leaked secret %q in Summary/Detail:\n%s", raw, secret, combined)
			}
		}
	}

	// Direct sanitizeDoctorProbeAddr coverage for literal API keys embedded in URL host/path.
	const secretGHP = "ghp_1234567890abcdefghij1234567890"
	urlSecretCases := []struct {
		raw    string
		secret string
	}{
		{"https://" + secretSK + ".relay.example:8443/v1", secretSK},
		{"http://127.0.0.1:8080/v1/" + secretSK, secretSK},
		{"https://relay.example.com/" + secretGHP + "/chat", secretGHP},
		{"https://relay.example.com/v1/" + secretQKey, secretQKey},
	}
	for _, tc := range urlSecretCases {
		got := sanitizeDoctorProbeAddr(tc.raw)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("sanitizeDoctorProbeAddr(%q) leaked literal secret %q: %q", tc.raw, tc.secret, got)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("sanitizeDoctorProbeAddr(%q) expected [REDACTED] marker, got %q", tc.raw, got)
		}
	}
}

func TestCLIDoctorCrossProtocolRoutesDiagnosticsAndSecretRedaction(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("DO_NOT_TRACK", "1")

	const (
		mainSecret        = "sk-doctor-cross-main-secret-111"
		crossEnvSecret    = "sk-doctor-cross-env-secret-222222"
		crossInlineSecret = "sk-doctor-cross-inline-secret-333333"
		urlPassSecret     = "topSecretCrossPass444"
		urlQuerySecret    = "AIzaSyCrossQuerySecret555555555"
	)
	t.Setenv("BABEL_DOCTOR_CROSS_MAIN", mainSecret)
	t.Setenv("BABEL_DOCTOR_CROSS_OPENAI", crossEnvSecret)

	// 1. No cross-protocol routes configured (same-protocol route only) -> pass with "未配置跨协议路由".
	cfgNoCross := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_CROSS_MAIN",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "same-proto",
						Name:         "Same Proto OpenAI",
						Protocol:     "openai",
						ModelPattern: "gpt-*",
						Enabled:      true,
						Primary:      UpstreamRouteTarget{URL: "https://api.openai.com/v1"},
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfgNoCross); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BABEL_LANG", "zh")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0 without cross-protocol routes, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	var rep0 doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep0); err != nil {
		t.Fatalf("decode report: %v\n%s", err, stdout.String())
	}
	checks0 := map[string]doctorCheck{}
	for _, c := range rep0.Checks {
		checks0[c.Name] = c
	}
	if checks0["cross_protocol_routes"].Status != "pass" || !strings.Contains(checks0["cross_protocol_routes"].Summary, "未配置跨协议路由") {
		t.Fatalf("expected cross_protocol_routes pass with 未配置跨协议路由, got %+v", checks0["cross_protocol_routes"])
	}

	// 2. Healthy cross-protocol primary + fallback routes pass in both JSON and text output with ZERO secret leakage.
	cfgHealthy := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				BaseURL:           "https://api.openai.com/v1/chat/completions",
				Model:             "gpt-4o-mini",
				APIKey:            "env:BABEL_DOCTOR_CROSS_MAIN",
				UpstreamAnthropic: "https://api.anthropic.com",
				DisableThinking:   true,
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "anth-to-multi",
						Name:         "ClaudeToOpenAI",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Enabled:      true,
						Primary: UpstreamRouteTarget{
							URL:            "https://api.openai.com/v1",
							APIKey:         "env:BABEL_DOCTOR_CROSS_OPENAI",
							ModelRewrite:   "gpt-4o",
							TargetProtocol: "openai",
						},
						Fallbacks: []UpstreamRouteTarget{
							{
								URL:            "https://generativelanguage.googleapis.com",
								APIKey:         crossInlineSecret,
								ModelRewrite:   "gemini-2.5-flash",
								TargetProtocol: "gemini",
							},
						},
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfgHealthy); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"doctor", "-json"}, {"doctor"}} {
		stdout.Reset()
		stderr.Reset()
		code = runCLI(args, strings.NewReader(""), false, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("doctor %v failed: code=%d out=%s err=%s", args, code, stdout.String(), stderr.String())
		}
		combined := stdout.String() + "\n" + stderr.String()
		for _, sec := range []string{mainSecret, crossEnvSecret, crossInlineSecret} {
			if strings.Contains(combined, sec) {
				t.Fatalf("doctor %v leaked secret %q in output:\n%s", args, sec, combined)
			}
		}
		if len(args) == 2 {
			var repOK doctorReport
			if err := json.Unmarshal(stdout.Bytes(), &repOK); err != nil {
				t.Fatal(err)
			}
			m := map[string]doctorCheck{}
			for _, c := range repOK.Checks {
				m[c.Name] = c
			}
			cr := m["cross_protocol_routes"]
			if cr.Status != "pass" || !strings.Contains(cr.Summary, "2") || !strings.Contains(cr.Detail, "anthropic->openai") || !strings.Contains(cr.Detail, "anthropic->gemini") {
				t.Fatalf("unexpected healthy cross_protocol_routes check: %+v", cr)
			}
		} else {
			if !strings.Contains(stdout.String(), "cross_protocol_routes") {
				t.Fatalf("human doctor output missing cross_protocol_routes:\n%s", stdout.String())
			}
		}
	}

	// 3. Active cross-protocol route with ONLY missing env:VAR fails with export VAR= fix_cmd.
	cfgMissingEnvOnly := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_CROSS_MAIN",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "missing-env-only",
						Name:         "MissingEnvCross",
						Protocol:     "anthropic",
						ModelPattern: "*",
						Enabled:      true,
						Primary: UpstreamRouteTarget{
							URL:            "https://api.openai.com/v1",
							APIKey:         "env:MISSING_CROSS_ONLY_KEY",
							TargetProtocol: "openai",
						},
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfgMissingEnvOnly); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 on missing cross-protocol env var, got %d out=%s", code, stdout.String())
	}
	var repEnv doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repEnv); err != nil {
		t.Fatal(err)
	}
	mEnv := map[string]doctorCheck{}
	for _, c := range repEnv.Checks {
		mEnv[c.Name] = c
	}
	crEnv := mEnv["cross_protocol_routes"]
	if crEnv.Status != "fail" || !strings.Contains(crEnv.Detail, "MISSING_CROSS_ONLY_KEY") || !strings.HasPrefix(crEnv.FixCmd, "export MISSING_CROSS_ONLY_KEY=") {
		t.Fatalf("unexpected missing-env cross_protocol_routes check: %+v", crEnv)
	}

	// 4. Active cross-protocol routes with SSRF URL (carrying credentials), Gemini path-traversal model_rewrite,
	// invalid target_protocol, and missing env var all fail with zero secret leakage.
	cfgBroken := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_CROSS_MAIN",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "broken-cross",
						Name:         "BrokenCross",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Enabled:      true,
						Primary: UpstreamRouteTarget{
							URL:            "http://alice:" + urlPassSecret + "@169.254.169.254/v1?key=" + urlQuerySecret,
							APIKey:         "env:MISSING_CROSS_PROTO_KEY",
							ModelRewrite:   "../evil:generateContent",
							TargetProtocol: "gemini",
						},
						Fallbacks: []UpstreamRouteTarget{
							{
								URL:            "https://api.openai.com/v1",
								TargetProtocol: "invalid_proto",
							},
						},
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfgBroken); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 on broken active cross-protocol route, got %d out=%s", code, stdout.String())
	}
	for _, sec := range []string{mainSecret, urlPassSecret, urlQuerySecret} {
		if strings.Contains(stdout.String(), sec) || strings.Contains(stderr.String(), sec) {
			t.Fatalf("broken cross_protocol_routes leaked secret %q:\n%s", sec, stdout.String())
		}
	}
	var repBroken doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repBroken); err != nil {
		t.Fatal(err)
	}
	mBroken := map[string]doctorCheck{}
	for _, c := range repBroken.Checks {
		mBroken[c.Name] = c
	}
	crBroken := mBroken["cross_protocol_routes"]
	if crBroken.Status != "fail" ||
		!strings.Contains(crBroken.Detail, "MISSING_CROSS_PROTO_KEY") ||
		!strings.Contains(crBroken.Detail, "model_rewrite") ||
		!strings.Contains(crBroken.Detail, "invalid_proto") ||
		!strings.Contains(crBroken.FixCmd, "babel route list") {
		t.Fatalf("unexpected broken cross_protocol_routes check: %+v", crBroken)
	}

	// 5. Broken disabled cross-protocol route yields warn (non-blocking exit 0).
	cfgDisabledBroken := cfgBroken
	pCopy := cfgDisabledBroken.Profiles["main"]
	pCopy.UpstreamRoutes = []UpstreamRoute{
		{
			ID:           "disabled-broken",
			Name:         "DisabledCross",
			Protocol:     "anthropic",
			ModelPattern: "*",
			Enabled:      false,
			Primary: UpstreamRouteTarget{
				URL:            "https://generativelanguage.googleapis.com",
				ModelRewrite:   "models/../../bad",
				TargetProtocol: "gemini",
			},
		},
	}
	cfgDisabledBroken.Profiles = map[string]Profile{"main": pCopy}
	if err := writeConfigFile(cfgDisabledBroken); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 for disabled broken cross-protocol route, got %d out=%s", code, stdout.String())
	}
	var repDis doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repDis); err != nil {
		t.Fatal(err)
	}
	mDis := map[string]doctorCheck{}
	for _, c := range repDis.Checks {
		mDis[c.Name] = c
	}
	if mDis["cross_protocol_routes"].Status != "warn" || mDis["cross_protocol_routes"].FixCmd != "babel route list" {
		t.Fatalf("expected disabled broken cross-protocol route warn + babel route list, got %+v", mDis["cross_protocol_routes"])
	}
}

func TestCLIDoctorGuardrailsAndTierRoutingDiagnostics(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("DO_NOT_TRACK", "1")
	t.Setenv("BABEL_LANG", "en")

	const mainSecret = "sk-doctor-guard-main-secret-111"
	t.Setenv("BABEL_DOCTOR_GUARD_KEY", mainSecret)

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_GUARD_KEY",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	runDoctorJSON := func(extraArgs ...string) (int, doctorReport, map[string]doctorCheck, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		args := append([]string{"doctor", "-json"}, extraArgs...)
		code := runCLI(args, strings.NewReader(""), false, &stdout, &stderr)
		var rep doctorReport
		if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
			t.Fatalf("decode doctor json: %v\nraw=%s\nerr=%s", err, stdout.String(), stderr.String())
		}
		m := make(map[string]doctorCheck, len(rep.Checks))
		for _, c := range rep.Checks {
			m[c.Name] = c
		}
		return code, rep, m, stdout.String() + "\n" + stderr.String()
	}

	// 1. Clean defaults with missing guardrails.json -> pass and strictly read-only (does NOT create guardrails.json).
	gPath := guardrailsConfigFilePath()
	_ = os.Remove(gPath)
	code, rep, checks, _ := runDoctorJSON()
	if code != 0 || !rep.OK {
		t.Fatalf("expected clean defaults exit 0 / ok=true, got code=%d rep=%+v", code, rep)
	}
	if checks["guardrails"].Status != "pass" || !strings.Contains(checks["guardrails"].Detail, "loop=on") || !strings.Contains(checks["guardrails"].Detail, "config=defaults") {
		t.Fatalf("unexpected clean guardrails check: %+v", checks["guardrails"])
	}
	if _, err := os.Stat(gPath); !os.IsNotExist(err) {
		t.Fatalf("doctor must be strictly read-only, unexpected guardrails file created: %s", gPath)
	}

	// 2. Live running proxy with guardrail_alerts_total > 0 -> warn with exact fix_cmd="babel guard status".
	proxyAddr, shutdownProxy, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "main",
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdownProxy()

	// Record a real loop alert in proxyGuardrails so live /healthz exposes guardrail_alerts_total=1.
	if _, _, err := updateGuardrailAndTierConfig(&guardrailConfigPatch{
		LoopDetectionEnabled: boolPtr(true),
		LoopThreshold:        intPtr(2),
		LoopHardStop:         boolPtr(false),
	}, nil); err != nil {
		t.Fatal(err)
	}
	errPayload := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{"role": "user", "content": "fix build"},
			map[string]any{"role": "tool", "name": "bash", "content": "panic: nil pointer\nexit status 1"},
		},
	}
	_ = evaluateLoopGuard("openai", "gpt-4o", errPayload)
	_ = evaluateLoopGuard("openai", "gpt-4o", errPayload)

	code, _, liveChecks, _ := runDoctorJSON("-serve", proxyAddr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 on live guardrail alert, got %d", code)
	}
	gcLive := liveChecks["guardrails"]
	if gcLive.Status != "warn" || gcLive.FixCmd != "babel guard status" || !strings.Contains(gcLive.Detail, "live(alerts=1") {
		t.Fatalf("expected guardrails warn with fix_cmd='babel guard status' and live alerts=1, got %+v", gcLive)
	}
	resetGuardrailAlerts()

	// 3. tier_routing enabled with empty fast_model -> warn with actionable fix_cmd.
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		Enabled:   boolPtr(true),
		FastModel: stringPtr(""),
	}); err != nil {
		t.Fatal(err)
	}
	code, _, emptyModelChecks, _ := runDoctorJSON("-serve", proxyAddr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 for empty fast_model, got %d", code)
	}
	gcEmpty := emptyModelChecks["guardrails"]
	if gcEmpty.Status != "warn" || !strings.Contains(gcEmpty.Summary, "fast_model") || !strings.Contains(gcEmpty.FixCmd, "babel guard set") {
		t.Fatalf("expected guardrails warn for enabled tier_routing with empty fast_model, got %+v", gcEmpty)
	}

	// 4. tier_routing fast_upstream_url cross-origin with all configured upstreams -> warn mentioning same-origin isolation.
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		Enabled:         boolPtr(true),
		FastModel:       stringPtr("gpt-4o-mini"),
		FastUpstreamURL: stringPtr("https://other-relay.example.com/v1"),
	}); err != nil {
		t.Fatal(err)
	}
	code, _, crossOriginChecks, _ := runDoctorJSON("-serve", proxyAddr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 for cross-origin fast_upstream_url, got %d", code)
	}
	gcCross := crossOriginChecks["guardrails"]
	if gcCross.Status != "warn" ||
		!strings.Contains(gcCross.Summary, "cross-origin") ||
		!strings.Contains(gcCross.Hint, "same-origin") ||
		!strings.Contains(gcCross.FixCmd, "babel guard set") {
		t.Fatalf("expected cross-origin credential isolation warning, got %+v", gcCross)
	}

	// 5. tier_routing same-origin fast_upstream_url + valid fast_model + 0 alerts -> pass!
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		Enabled:         boolPtr(true),
		FastModel:       stringPtr("gpt-4o-mini"),
		FastUpstreamURL: stringPtr("https://api.openai.com/v1/chat/completions"),
	}); err != nil {
		t.Fatal(err)
	}
	code, _, sameOriginChecks, _ := runDoctorJSON("-serve", proxyAddr)
	if code != 0 {
		t.Fatalf("expected pass exit 0 for same-origin fast_upstream_url, got %d", code)
	}
	if sameOriginChecks["guardrails"].Status != "pass" || !strings.Contains(sameOriginChecks["guardrails"].Detail, "tier_routing=on(fast_model=gpt-4o-mini") {
		t.Fatalf("expected guardrails pass for valid same-origin tier_routing, got %+v", sameOriginChecks["guardrails"])
	}

	// 6. On-disk invalid/SSRF fast_upstream_url (with embedded secret!) must STILL be caught and redacted.
	const ssrfQuerySecret = "AIzaSyGuardrailSSRFSecret88888"
	if err := os.MkdirAll(filepath.Dir(gPath), 0700); err != nil {
		t.Fatal(err)
	}
	ssrfJSON := fmt.Sprintf(`{"schema_version":"guardrails-v1","guardrails":{"loop_detection_enabled":true,"loop_threshold":4,"loop_window_seconds":300},"tier_routing":{"enabled":true,"fast_model":"gpt-4o-mini","fast_upstream_url":"http://169.254.169.254/v1?key=%s"}}`, ssrfQuerySecret)
	if err := os.WriteFile(gPath, []byte(ssrfJSON), 0600); err != nil {
		t.Fatal(err)
	}
	code, _, ssrfChecks, rawOut := runDoctorJSON()
	if code != 0 {
		t.Fatalf("expected warn exit 0 for invalid fast_upstream_url, got %d", code)
	}
	if strings.Contains(rawOut, ssrfQuerySecret) || strings.Contains(rawOut, mainSecret) {
		t.Fatalf("doctor guardrails check leaked secret in output:\n%s", rawOut)
	}
	if ssrfChecks["guardrails"].Status != "warn" || !strings.Contains(ssrfChecks["guardrails"].Summary, "fast_upstream_url") {
		t.Fatalf("expected guardrails warn for SSRF fast_upstream_url, got %+v", ssrfChecks["guardrails"])
	}

	// 7. Corrupted guardrails.json triggers warn cleanly and surfaces in human CLI output too.
	if err := os.WriteFile(gPath, []byte(`{corrupt-guardrails`), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code = runCLI([]string{"doctor"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0 for corrupt guardrails.json, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "guardrails") {
		t.Fatalf("human doctor output missing guardrails check:\n%s", stdout.String())
	}
}

func TestCLIDoctorMalformedEnvSecretRefNeverLeaksRawSecrets(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("DO_NOT_TRACK", "1")

	const (
		leakedSKSecret  = "sk-ant-real-secret-999"
		leakedRawSecret = "my_raw_secret_xyz"
		leakedMainKey   = "sk-ant-main-malformed-777"
		leakedLinkKey   = "linked_raw_secret_888"
	)

	// 1. Cross-protocol route primary & fallback with malformed env: refs containing raw secrets.
	cfgCross := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:BABEL_DOCTOR_MALFORMED_MAIN",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "malformed-env-cross",
						Name:         "MalformedEnvCross",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Enabled:      true,
						Primary: UpstreamRouteTarget{
							URL:            "https://api.openai.com/v1",
							APIKey:         "env:" + leakedSKSecret,
							TargetProtocol: "openai",
						},
						Fallbacks: []UpstreamRouteTarget{
							{
								URL:            "https://generativelanguage.googleapis.com",
								APIKey:         "env:TOKEN=" + leakedRawSecret,
								ModelRewrite:   "gemini-2.5-flash",
								TargetProtocol: "gemini",
							},
						},
					},
				},
			},
		},
	}
	t.Setenv("BABEL_DOCTOR_MALFORMED_MAIN", "sk-valid-main-key-never-echo")
	if err := writeConfigFile(cfgCross); err != nil {
		t.Fatal(err)
	}

	for _, lang := range []string{"zh", "en"} {
		t.Setenv("BABEL_LANG", lang)
		for _, args := range [][]string{{"doctor"}, {"doctor", "-json"}} {
			var stdout, stderr bytes.Buffer
			code := runCLI(args, strings.NewReader(""), false, &stdout, &stderr)
			if code != 1 {
				t.Fatalf("lang=%s args=%v expected exit 1 for malformed env ref, got %d out=%s err=%s", lang, args, code, stdout.String(), stderr.String())
			}
			combined := stdout.String() + "\n" + stderr.String()
			for _, forbidden := range []string{
				leakedSKSecret,
				"real-secret-999",
				leakedRawSecret,
				"TOKEN=",
				"sk-valid-main-key-never-echo",
			} {
				if strings.Contains(combined, forbidden) {
					t.Fatalf("P0-2 regression (lang=%s args=%v): doctor leaked %q in output:\n%s", lang, args, forbidden, combined)
				}
			}
			if len(args) == 2 {
				var rep doctorReport
				if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
					t.Fatalf("decode doctor json: %v\nraw=%s", err, stdout.String())
				}
				checks := make(map[string]doctorCheck, len(rep.Checks))
				for _, c := range rep.Checks {
					checks[c.Name] = c
				}
				cr := checks["cross_protocol_routes"]
				if cr.Status != "fail" || !strings.Contains(cr.Detail, "env:<invalid>") || cr.FixCmd != "babel route list" {
					t.Fatalf("unexpected cross_protocol_routes check for malformed env ref: %+v", cr)
				}
			} else if !strings.Contains(combined, "env:<invalid>") {
				t.Fatalf("lang=%s args=%v expected env:<invalid> placeholder in output:\n%s", lang, args, combined)
			}
		}
	}

	// 2. Same protection for primary profile credential and linked_profiles.
	cfgCreds := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				BaseURL:         "https://api.openai.com/v1/chat/completions",
				Model:           "gpt-4o-mini",
				APIKey:          "env:" + leakedMainKey,
				AuditProfile:    "auditor",
				UpstreamOpenAI:  "https://api.openai.com",
				DisableThinking: true,
			},
			"auditor": {
				Name:    "auditor",
				BaseURL: "https://api.openai.com/v1/chat/completions",
				Model:   "gpt-4o-mini",
				APIKey:  "env:SECRET=" + leakedLinkKey,
			},
		},
	}
	if err := writeConfigFile(cfgCreds); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"doctor"}, {"doctor", "-json"}} {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, strings.NewReader(""), false, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("args=%v expected exit 1 for malformed profile/linked env ref, got %d out=%s", args, code, stdout.String())
		}
		combined := stdout.String() + "\n" + stderr.String()
		for _, forbidden := range []string{leakedMainKey, "main-malformed-777", leakedLinkKey, "SECRET="} {
			if strings.Contains(combined, forbidden) {
				t.Fatalf("args=%v leaked %q in credential/linked_profiles output:\n%s", args, forbidden, combined)
			}
		}
		if len(args) == 2 {
			var rep doctorReport
			if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
				t.Fatalf("decode doctor json: %v\nraw=%s", err, stdout.String())
			}
			checks := make(map[string]doctorCheck, len(rep.Checks))
			for _, c := range rep.Checks {
				checks[c.Name] = c
			}
			if checks["credential"].Status != "fail" || !strings.Contains(checks["credential"].Summary, "env:<invalid>") {
				t.Fatalf("unexpected credential check for malformed env ref: %+v", checks["credential"])
			}
			if checks["linked_profiles"].Status != "fail" || !strings.Contains(checks["linked_profiles"].Detail, "env:<invalid>") {
				t.Fatalf("unexpected linked_profiles check for malformed env ref: %+v", checks["linked_profiles"])
			}
		} else if !strings.Contains(combined, "env:<invalid>") {
			t.Fatalf("args=%v expected env:<invalid> placeholder in output:\n%s", args, combined)
		}
	}
}

func TestCLIDoctorGuardrailsExcludesCrossProtocolPrimaryFromSameOrigin(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("DO_NOT_TRACK", "1")
	t.Setenv("BABEL_LANG", "en")
	t.Setenv("BABEL_DOCTOR_P22_KEY", "sk-doctor-p22-key")

	// 1. fast_upstream_url ONLY matches an enabled cross-protocol route primary (anthropic -> openai).
	// Runtime evaluateFastTierRouting skips cross-protocol primaries, so doctor MUST warn cross-origin.
	cfgCrossOnly := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				BaseURL:           "https://api.openai.com/v1/chat/completions",
				Model:             "gpt-4o-mini",
				APIKey:            "env:BABEL_DOCTOR_P22_KEY",
				UpstreamAnthropic: "https://api.anthropic.com",
				DisableThinking:   true,
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "anth-to-cross-relay",
						Name:         "AnthToCrossRelay",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Enabled:      true,
						Primary: UpstreamRouteTarget{
							URL:            "https://cross-only-relay.example.com/v1",
							TargetProtocol: "openai",
						},
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfgCrossOnly); err != nil {
		t.Fatal(err)
	}
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		Enabled:         boolPtr(true),
		FastModel:       stringPtr("claude-haiku-4-5"),
		FastUpstreamURL: stringPtr("https://cross-only-relay.example.com/v1/messages"),
	}); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected warn exit 0, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	var repCross doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repCross); err != nil {
		t.Fatalf("decode doctor json: %v\n%s", err, stdout.String())
	}
	checksCross := make(map[string]doctorCheck, len(repCross.Checks))
	for _, c := range repCross.Checks {
		checksCross[c.Name] = c
	}
	gc := checksCross["guardrails"]
	if gc.Status != "warn" || !strings.Contains(gc.Summary, "cross-origin") {
		t.Fatalf("P2-2 regression: expected guardrails cross-origin warn when fast_upstream_url only matches a cross-protocol primary, got %+v", gc)
	}

	// 2. Same-protocol route primary (explicit target_protocol == protocol or empty) MUST still count as same-origin.
	cfgSameProto := cfgCrossOnly
	pCopy := cfgSameProto.Profiles["main"]
	pCopy.UpstreamRoutes = []UpstreamRoute{
		{
			ID:           "anth-same-relay",
			Name:         "AnthSameRelay",
			Protocol:     "anthropic",
			ModelPattern: "claude-*",
			Enabled:      true,
			Primary: UpstreamRouteTarget{
				URL:            "https://cross-only-relay.example.com/v1",
				TargetProtocol: "anthropic",
			},
		},
	}
	cfgSameProto.Profiles = map[string]Profile{"main": pCopy}
	if err := writeConfigFile(cfgSameProto); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"doctor", "-json"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected pass exit 0 for same-protocol route primary, got %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	var repSame doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &repSame); err != nil {
		t.Fatalf("decode doctor json: %v\n%s", err, stdout.String())
	}
	checksSame := make(map[string]doctorCheck, len(repSame.Checks))
	for _, c := range repSame.Checks {
		checksSame[c.Name] = c
	}
	if checksSame["guardrails"].Status != "pass" {
		t.Fatalf("expected guardrails pass when fast_upstream_url matches same-protocol route primary, got %+v", checksSame["guardrails"])
	}
}
