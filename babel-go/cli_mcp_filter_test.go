package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCLIMCPFilterLifecycle(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				UpstreamOpenAI: "https://api.openai.com/v1",
			},
			"work": {
				Name:              "work",
				UpstreamAnthropic: "https://api.anthropic.com",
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

	// 1. Initial list returns dynamic_mode=off and empty blocked_servers.
	code, out, errOut := run("mcp-filter", "list", "--json")
	if code != 0 {
		t.Fatalf("mcp-filter list failed: code=%d stderr=%s", code, errOut)
	}
	var listResp struct {
		Profile       string        `json:"profile"`
		MCPToolPolicy MCPToolPolicy `json:"mcp_tool_policy"`
	}
	if err := json.Unmarshal([]byte(out), &listResp); err != nil {
		t.Fatalf("decode list JSON: %v out=%s", err, out)
	}
	if listResp.Profile != "default" || listResp.MCPToolPolicy.DynamicMode != "off" || len(listResp.MCPToolPolicy.BlockedServers) != 0 {
		t.Fatalf("unexpected initial list: %+v", listResp)
	}

	// 2. Block two servers (one with flags after positional, one with --json).
	code, out, errOut = run("mcp-filter", "block", "mcp__playwright", "--json")
	if code != 0 {
		t.Fatalf("block playwright failed: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = run("mcp-filter", "block", "mcp__linear")
	if code != 0 {
		t.Fatalf("block linear failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(out, "mcp__linear") {
		t.Fatalf("expected human output to mention mcp__linear, got %q", out)
	}

	// 3. Reject blocking "builtin" with exit 2.
	code, _, _ = run("mcp-filter", "block", "builtin")
	if code != 2 {
		t.Fatalf("expected exit 2 blocking builtin, got %d", code)
	}

	// 4. Set dynamic mode monotonic with --max-tools 16.
	code, out, errOut = run("mcp-filter", "mode", "monotonic", "--max-tools", "16", "--json")
	if code != 0 {
		t.Fatalf("mode monotonic failed: code=%d out=%s err=%s", code, out, errOut)
	}
	var modeResp struct {
		OK            bool          `json:"ok"`
		Profile       string        `json:"profile"`
		MCPToolPolicy MCPToolPolicy `json:"mcp_tool_policy"`
	}
	if err := json.Unmarshal([]byte(out), &modeResp); err != nil {
		t.Fatalf("decode mode JSON: %v out=%s", err, out)
	}
	if !modeResp.OK || modeResp.MCPToolPolicy.DynamicMode != "monotonic" || modeResp.MCPToolPolicy.MaxDynamicTools != 16 {
		t.Fatalf("unexpected mode resp: %+v", modeResp)
	}
	if !reflect.DeepEqual(modeResp.MCPToolPolicy.BlockedServers, []string{"mcp__playwright", "mcp__linear"}) {
		t.Fatalf("mode update should preserve blocked_servers, got %+v", modeResp.MCPToolPolicy.BlockedServers)
	}

	// 5. Unblock one server.
	code, out, errOut = run("mcp-filter", "unblock", "mcp__playwright", "--json")
	if code != 0 {
		t.Fatalf("unblock playwright failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &modeResp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(modeResp.MCPToolPolicy.BlockedServers, []string{"mcp__linear"}) {
		t.Fatalf("unexpected blocked_servers after unblock: %+v", modeResp.MCPToolPolicy.BlockedServers)
	}

	// 6. Profile targeting (--profile work) is isolated from default.
	code, out, errOut = run("mcp-filter", "mode", "per_turn", "--profile", "work", "--json")
	if code != 0 {
		t.Fatalf("work profile mode failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &modeResp); err != nil {
		t.Fatal(err)
	}
	if modeResp.Profile != "work" || modeResp.MCPToolPolicy.DynamicMode != "per_turn" || modeResp.MCPToolPolicy.MaxDynamicTools != 24 {
		t.Fatalf("unexpected work profile resp: %+v", modeResp)
	}
	if loadConfig().Profiles["default"].MCPToolPolicy.DynamicMode != "monotonic" {
		t.Fatal("updating work profile mutated default profile")
	}

	// 7. Human-readable list shows active mode & blocked servers.
	code, out, errOut = run("mcp-filter", "list")
	if code != 0 {
		t.Fatalf("text list failed: code=%d err=%s", code, errOut)
	}
	if !strings.Contains(out, "monotonic") || !strings.Contains(out, "mcp__linear") {
		t.Fatalf("unexpected text list output: %s", out)
	}

	// 8. Mode off succeeds.
	code, _, errOut = run("mcp-filter", "mode", "off")
	if code != 0 {
		t.Fatalf("mode off failed: code=%d err=%s", code, errOut)
	}
	if loadConfig().Profiles["default"].MCPToolPolicy.DynamicMode != "off" {
		t.Fatalf("expected dynamic_mode=off persisted")
	}
}

func TestCLIMCPFilterValidationAndHelp(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	if code, out, _ := run("mcp-filter", "--help"); code != 0 || !strings.Contains(out, "babel mcp-filter") {
		t.Fatalf("mcp-filter --help failed: code=%d out=%s", code, out)
	}
	if code, out, _ := run("help", "mcp-filter"); code != 0 || !strings.Contains(out, "babel mcp-filter") {
		t.Fatalf("help mcp-filter failed: code=%d out=%s", code, out)
	}
	if code, _, _ := run("mcp-filter", "mode", "invalid_mode"); code != 2 {
		t.Fatalf("expected exit 2 for invalid mode, got %d", code)
	}
	if code, _, _ := run("mcp-filter", "mode", "monotonic", "--max-tools", "2"); code != 2 {
		t.Fatalf("expected exit 2 for --max-tools 2, got %d", code)
	}
	if code, _, _ := run("mcp-filter", "mode", "monotonic", "--max-tools", "250"); code != 2 {
		t.Fatalf("expected exit 2 for --max-tools 250, got %d", code)
	}
	if code, _, _ := run("mcp-filter", "block"); code != 2 {
		t.Fatalf("expected exit 2 for missing block server arg, got %d", code)
	}
	if code, _, _ := run("mcp-filter", "list", "--profile", "nonexistent"); code == 0 {
		t.Fatal("expected non-zero exit for nonexistent profile")
	}
}
