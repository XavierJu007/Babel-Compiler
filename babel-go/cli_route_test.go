package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestCLIRouteAddListTestRemoveLifecycle(t *testing.T) {
	isolateProxyState(t)

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				UpstreamOpenAI: "https://api.openai.com/v1",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// 1. Empty list returns non-null [] in JSON.
	code, out, errOut := run("route", "list", "--json")
	if code != 0 {
		t.Fatalf("route list failed: code=%d stderr=%s", code, errOut)
	}
	var listResp struct {
		Profile string              `json:"profile"`
		Routes  []SafeUpstreamRoute `json:"routes"`
	}
	if err := json.Unmarshal([]byte(out), &listResp); err != nil {
		t.Fatalf("decode empty route list: %v out=%s", err, out)
	}
	if listResp.Routes == nil || len(listResp.Routes) != 0 {
		t.Fatalf("expected non-nil empty routes array, got %#v", listResp.Routes)
	}

	// 2. Add route with env:VAR key, model-rewrite, and 2 fallbacks.
	code, out, errOut = run(
		"route", "add",
		"--name", "Claude HA",
		"--protocol", "anthropic",
		"--model", "claude-*",
		"--url", "https://api.anthropic.com",
		"--fallback", "https://backup1.example.com",
		"--fallback", "https://backup2.example.com",
		"--api-key", "env:ANTHROPIC_ROUTE_KEY",
		"--model-rewrite", "claude-sonnet-4-20250514",
		"--json",
	)
	if code != 0 {
		t.Fatalf("route add failed: code=%d out=%s err=%s", code, out, errOut)
	}
	var addResp struct {
		Status string            `json:"status"`
		Route  SafeUpstreamRoute `json:"route"`
	}
	if err := json.Unmarshal([]byte(out), &addResp); err != nil {
		t.Fatalf("decode route add: %v out=%s", err, out)
	}
	if addResp.Status != "ok" || addResp.Route.ID != "claude-ha" || len(addResp.Route.Fallbacks) != 2 || addResp.Route.Primary.APIKeySource != "env" {
		t.Fatalf("unexpected add response: %+v", addResp)
	}

	// 3. Add route with inline key -> plaintext MUST NEVER appear in stdout/stderr!
	const inlineSecret = "sk-cli-inline-secret-do-not-print"
	code, out, errOut = run(
		"route", "add",
		"--name", "OpenAI Backup",
		"--protocol", "openai",
		"--model", "gpt-5*",
		"--url", "https://relay.example.com/v1",
		"--api-key", inlineSecret,
		"--json",
	)
	if code != 0 {
		t.Fatalf("route add inline failed: code=%d err=%s", code, errOut)
	}
	if strings.Contains(out, inlineSecret) || strings.Contains(errOut, inlineSecret) {
		t.Fatalf("CLI leaked plaintext inline API key: stdout=%s stderr=%s", out, errOut)
	}

	// 4. Human-readable list shows both routes and masks inline secret.
	code, out, errOut = run("route", "list")
	if code != 0 {
		t.Fatalf("route list text failed: code=%d err=%s", code, errOut)
	}
	if !strings.Contains(out, "Claude HA") || !strings.Contains(out, "OpenAI Backup") || strings.Contains(out, inlineSecret) {
		t.Fatalf("unexpected text list output: %s", out)
	}

	// 5. Dry-run test matching route (--json).
	code, out, errOut = run("route", "test", "--protocol", "anthropic", "--model", "claude-sonnet-4", "--json")
	if code != 0 {
		t.Fatalf("route test failed: code=%d err=%s", code, errOut)
	}
	var testResp RouteTestResponse
	if err := json.Unmarshal([]byte(out), &testResp); err != nil {
		t.Fatalf("decode route test: %v out=%s", err, out)
	}
	if !testResp.Matched || testResp.RouteName != "Claude HA" || len(testResp.Candidates) != 3 ||
		testResp.Candidates[0].AuthMode != "route_env" || testResp.Candidates[0].ModelRewrite != "claude-sonnet-4-20250514" {
		t.Fatalf("unexpected route test JSON: %+v", testResp)
	}

	// 6. Dry-run test unmatched model falls back to default upstream.
	code, out, errOut = run("route", "test", "--protocol", "openai", "--model", "o3-mini", "--json")
	if code != 0 {
		t.Fatalf("route test default failed: code=%d err=%s", code, errOut)
	}
	var defResp RouteTestResponse
	if err := json.Unmarshal([]byte(out), &defResp); err != nil {
		t.Fatalf("decode default route test: %v", err)
	}
	if defResp.Matched || defResp.RouteName != "default" || len(defResp.Candidates) != 1 || defResp.Candidates[0].URL != "https://api.openai.com/v1" {
		t.Fatalf("unexpected default test JSON: %+v", defResp)
	}

	// 7. Remove by ID and by Name.
	code, out, errOut = run("route", "remove", "claude-ha", "--json")
	if code != 0 {
		t.Fatalf("route remove by ID failed: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = run("route", "remove", "OpenAI Backup")
	if code != 0 {
		t.Fatalf("route remove by name failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if len(loadConfig().Profiles["default"].UpstreamRoutes) != 0 {
		t.Fatalf("expected 0 routes remaining, got %d", len(loadConfig().Profiles["default"].UpstreamRoutes))
	}

	// 8. Removing missing route exits non-zero.
	code, _, _ = run("route", "remove", "does-not-exist")
	if code == 0 {
		t.Fatal("expected non-zero exit removing unknown route")
	}
}

func TestCLIRouteValidationAndHelp(t *testing.T) {
	isolateProxyState(t)

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// Help outputs cleanly.
	if code, out, _ := run("route", "--help"); code != 0 || !strings.Contains(out, "babel route") {
		t.Fatalf("route --help failed: code=%d out=%s", code, out)
	}
	if code, out, _ := run("help", "route"); code != 0 || !strings.Contains(out, "babel route") {
		t.Fatalf("help route failed: code=%d out=%s", code, out)
	}

	// Reject SSRF primary URL.
	if code, _, _ := run("route", "add", "--name", "Bad", "--protocol", "openai", "--model", "*", "--url", "http://169.254.169.254/v1"); code != 2 {
		t.Fatalf("expected exit 2 for SSRF primary URL, got %d", code)
	}

	// Reject SSRF fallback URL.
	if code, _, _ := run("route", "add", "--name", "BadFB", "--protocol", "openai", "--model", "*", "--url", "https://api.openai.com/v1", "--fallback", "http://169.254.169.254/v1"); code != 2 {
		t.Fatalf("expected exit 2 for SSRF fallback URL, got %d", code)
	}

	// Reject invalid protocol.
	if code, _, _ := run("route", "add", "--name", "BadProto", "--protocol", "grpc", "--model", "*", "--url", "https://api.openai.com/v1"); code != 2 {
		t.Fatalf("expected exit 2 for invalid protocol, got %d", code)
	}

	// Reject invalid env: ref syntax.
	if code, _, _ := run("route", "add", "--name", "BadEnv", "--protocol", "openai", "--model", "*", "--url", "https://api.openai.com/v1", "--api-key", "env:123BAD"); code != 2 {
		t.Fatalf("expected exit 2 for invalid env ref, got %d", code)
	}
}
