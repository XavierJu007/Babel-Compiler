package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestProxyXRayStructuralScanAllFourProtocols(t *testing.T) {
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)

	longFileBody := strings.Repeat("func handleRequest() error { return nil }\n", 60)
	longShellOut := strings.Repeat("PASS ok github.com/XavierJu007/Babel-Compiler/babel-go 0.123s\n", 45)
	longDesc := strings.Repeat("Detailed tool schema description for testing bloat accounting. ", 15)

	// 1. Anthropic payload: zombie mcp__playwright, active mcp__github, file read + bash shell output.
	anthPayload := map[string]any{
		"model":  "claude-sonnet-4-5",
		"system": []any{map[string]any{"type": "text", "text": strings.Repeat("You are an expert software engineer. ", 25)}},
		"tools": []any{
			map[string]any{"name": "mcp__playwright__navigate", "description": longDesc, "input_schema": map[string]any{"type": "object"}},
			map[string]any{"name": "mcp__playwright__click", "description": longDesc, "input_schema": map[string]any{"type": "object"}},
			map[string]any{"name": "mcp__github__list_issues", "description": "List issues", "input_schema": map[string]any{"type": "object"}},
			map[string]any{"name": "Read", "description": "Read file", "input_schema": map[string]any{"type": "object"}},
			map[string]any{"name": "Bash", "description": "Run shell command", "input_schema": map[string]any{"type": "object"}},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "Inspect proxy.go and run tests."},
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "tool_use", "id": "tu_1", "name": "Read", "input": map[string]any{"file_path": "/Users/secretuser/work/Babel-Compiler/babel-go/proxy.go"}},
					map[string]any{"type": "tool_use", "id": "tu_2", "name": "Bash", "input": map[string]any{"command": "go test ./..."}},
					map[string]any{"type": "tool_use", "id": "tu_3", "name": "mcp__github__list_issues", "input": map[string]any{"repo": "babel"}},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": longFileBody},
					map[string]any{"type": "tool_result", "tool_use_id": "tu_2", "content": longShellOut},
					map[string]any{"type": "tool_result", "tool_use_id": "tu_3", "content": `[{"id":1,"title":"bug"}]`},
				},
			},
		},
	}
	recordProxyXRaySnapshot("anthropic", "claude-sonnet-4-5", anthPayload, 4000, 1200, true, map[string]int64{
		"/Users/secretuser/work/Babel-Compiler/babel-go/proxy.go": 300,
	})

	// 2. OpenAI Chat payload with dotted namespace (`linear.create_issue`), tool_calls, and tool result.
	oaiPayload := map[string]any{
		"model": "gpt-5",
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "linear.create_issue", "description": longDesc}},
			map[string]any{"type": "function", "function": map[string]any{"name": "read_file", "description": "Read a file"}},
		},
		"messages": []any{
			map[string]any{"role": "system", "content": "Be concise."},
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{
						"id":       "call_1",
						"type":     "function",
						"function": map[string]any{"name": "read_file", "arguments": `{"path":"/home/alice/repo/babel-go/proxy.go"}`},
					},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": longFileBody},
		},
	}
	recordProxyXRaySnapshot("openai", "gpt-5", oaiPayload, 2000, 500, false, nil)

	// 3. OpenAI Responses payload with hosted MCP tool + mcp_call + local_shell_call_output.
	respPayload := map[string]any{
		"model":        "gpt-5-codex",
		"instructions": "You are Codex.",
		"tools": []any{
			map[string]any{"type": "mcp", "server_label": "sentry", "allowed_tools": []any{"list_events", "get_issue"}},
			map[string]any{"type": "local_shell"},
		},
		"input": []any{
			map[string]any{"type": "mcp_call", "id": "mc_1", "server_label": "sentry", "name": "list_events", "arguments": `{"project":"api"}`, "output": "ok"},
			map[string]any{"type": "local_shell_call", "call_id": "sh_1", "action": map[string]any{"command": []any{"go", "test"}}},
			map[string]any{"type": "local_shell_call_output", "call_id": "sh_1", "output": longShellOut},
		},
	}
	recordProxyXRaySnapshot("responses", "gpt-5-codex", respPayload, 1800, 400, false, nil)

	// 4. Gemini payload with functionDeclarations + ID-less functionCall/functionResponse FIFO.
	gemPayload := map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "Gemini system guidance."}}},
		"tools": []any{
			map[string]any{
				"functionDeclarations": []any{
					map[string]any{"name": "mcp__notion__search", "description": longDesc},
					map[string]any{"name": "view_file", "description": "View file"},
				},
			},
		},
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{"name": "view_file", "args": map[string]any{"AbsolutePath": `C:\Users\bob\src\babel-go\proxy.go`}}},
			}},
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"functionResponse": map[string]any{"name": "view_file", "response": map[string]any{"content": longFileBody}}},
			}},
		},
	}
	recordProxyXRaySnapshot("gemini", "gemini-2.5-pro", gemPayload, 1500, 300, false, nil)

	rep := proxyXRayTracker.Snapshot("24h", time.Now())
	if rep.RequestsAnalyzed != 4 {
		t.Fatalf("requests_analyzed = %d, want 4", rep.RequestsAnalyzed)
	}
	if rep.TotalTokens != 9300 || rep.SavedTokens != 2400 {
		t.Fatalf("totals = (%d, %d), want (9300, 2400)", rep.TotalTokens, rep.SavedTokens)
	}
	if rep.Composition.Total() != rep.TotalTokens {
		t.Fatalf("composition total %d != total_tokens %d (%+v)", rep.Composition.Total(), rep.TotalTokens, rep.Composition)
	}
	if rep.Composition.SystemPrompt <= 0 || rep.Composition.ToolSchemas <= 0 || rep.Composition.FileReads <= 0 || rep.Composition.ShellLogs <= 0 {
		t.Fatalf("expected all major composition buckets > 0, got %+v", rep.Composition)
	}

	// Verify privacy: NO usernames ("secretuser", "alice", "bob") anywhere in JSON output!
	rawJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	jsonStr := string(rawJSON)
	for _, secret := range []string{"secretuser", "alice", "bob", "handleRequest", "PASS ok"} {
		if strings.Contains(jsonStr, secret) {
			t.Fatalf("privacy violation: X-Ray report leaked %q in %s", secret, jsonStr)
		}
	}

	// Verify server classification across all 4 protocols.
	srvMap := make(map[string]telemetry.XRayMCPServer)
	for _, s := range rep.MCPServers {
		srvMap[s.Server] = s
	}
	if pw, ok := srvMap["mcp__playwright"]; !ok || !pw.IsZombie || pw.DefinedTools != 2 || pw.CallCount != 0 {
		t.Fatalf("expected zombie mcp__playwright (2 tools, 0 calls), got %+v (ok=%v)", pw, ok)
	}
	if gh, ok := srvMap["mcp__github"]; !ok || gh.IsZombie || gh.CalledTools != 1 || gh.CallCount != 1 {
		t.Fatalf("expected active mcp__github (1 call), got %+v (ok=%v)", gh, ok)
	}
	if lin, ok := srvMap["linear"]; !ok || !lin.IsZombie || lin.DefinedTools != 1 {
		t.Fatalf("expected zombie dotted server 'linear', got %+v (ok=%v)", lin, ok)
	}
	if sen, ok := srvMap["mcp__sentry"]; !ok || sen.IsZombie || sen.DefinedTools != 2 || sen.CalledTools != 1 || sen.CallCount != 1 {
		t.Fatalf("expected active Responses mcp__sentry (1/2 called), got %+v (ok=%v)", sen, ok)
	}
	if notn, ok := srvMap["mcp__notion"]; !ok || !notn.IsZombie {
		t.Fatalf("expected zombie Gemini mcp__notion, got %+v (ok=%v)", notn, ok)
	}

	// Verify sanitized file hotspots were extracted and saved tokens reconciled.
	if len(rep.FileHotspots) == 0 {
		t.Fatalf("expected file hotspots to be populated")
	}
	foundProxyGo := false
	for _, h := range rep.FileHotspots {
		if strings.HasSuffix(h.Path, "babel-go/proxy.go") {
			foundProxyGo = true
			if h.SavedTokens > h.TotalTokens || h.RemainingTokens != h.TotalTokens-h.SavedTokens {
				t.Fatalf("invalid file hotspot math: %+v", h)
			}
		}
	}
	if !foundProxyGo {
		t.Fatalf("expected sanitized babel-go/proxy.go hotspot, got %+v", rep.FileHotspots)
	}
}

func TestSanitizeXRayFilePathPrivacy(t *testing.T) {
	cases := []struct {
		raw     string
		homeDir string
		want    string
		forbid  string
	}{
		{"/Users/jdoe/project/babel-go/proxy.go", "/Users/jdoe", "~/project/babel-go/proxy.go", "jdoe"},
		{"/Users/jdoe/a/b/c/babel-go/proxy.go", "/Users/jdoe", "~/.../babel-go/proxy.go", "jdoe"},
		{"/home/secretdev/repo/main.go", "/tmp/other", "~/repo/main.go", "secretdev"},
		{`C:\Users\WinAdmin\work\app\index.ts`, "", "~/work/app/index.ts", "WinAdmin"},
		{"/opt/internal/corp/svc/server.go", "", "corp/svc/server.go", "internal"},
		{"babel-go/proxy.go", "", "babel-go/proxy.go", ""},
	}
	for _, tc := range cases {
		got := sanitizeXRayFilePath(tc.raw, tc.homeDir)
		if got != tc.want {
			t.Errorf("sanitizeXRayFilePath(%q, %q) = %q, want %q", tc.raw, tc.homeDir, got, tc.want)
		}
		if tc.forbid != "" && strings.Contains(got, tc.forbid) {
			t.Errorf("sanitizeXRayFilePath(%q) leaked %q in %q", tc.raw, tc.forbid, got)
		}
	}
}

func TestSanitizeXRayPathAndEventCredentialRedaction(t *testing.T) {
	const (
		ghSecret  = "ghp_1234567890abcdef1234567890abcdef1234"
		antSecret = "sk-ant-api03-1234567890abcdef1234567890"
	)

	pathCases := []struct {
		name   string
		raw    string
		want   string
		forbid []string
	}{
		{
			name:   "macos_apfs_data_volume",
			raw:    "/System/Volumes/Data/Users/alice/notes.md",
			want:   "~/notes.md",
			forbid: []string{"alice", "System", "Volumes"},
		},
		{
			name:   "macos_private_prefix",
			raw:    "/private/Users/alice/notes.md",
			want:   "~/notes.md",
			forbid: []string{"alice", "private"},
		},
		{
			name:   "macos_apfs_and_private_case_insensitive",
			raw:    "/system/volumes/data/PRIVATE/users/alice/work/notes.md",
			want:   "~/work/notes.md",
			forbid: []string{"alice", "private", "volumes"},
		},
		{
			name:   "repeated_leading_slashes",
			raw:    "//Users/alice/notes.md",
			want:   "~/notes.md",
			forbid: []string{"alice"},
		},
		{
			name:   "file_url_localhost",
			raw:    "file://localhost/Users/alice/notes.md",
			want:   "~/notes.md",
			forbid: []string{"alice", "localhost", "file:"},
		},
		{
			name:   "https_url_with_userinfo_ghp_token",
			raw:    "https://alice:" + ghSecret + "@github.com/file.go",
			want:   "file.go",
			forbid: []string{"alice", ghSecret, "ghp_", "github.com", "https:"},
		},
		{
			name:   "path_with_embedded_sk_ant_secret",
			raw:    "/Users/alice/" + antSecret + "/notes.md",
			want:   "~/sk-***[REDACTED]/notes.md",
			forbid: []string{"alice", antSecret},
		},
		{
			name:   "path_with_embedded_ghp_secret",
			raw:    "/tmp/" + ghSecret + "/repo.go",
			want:   "tmp/gh*_***[REDACTED]/repo.go",
			forbid: []string{ghSecret},
		},
		{
			name:   "wsl_mnt_drive_users",
			raw:    "/mnt/c/Users/alice/notes.md",
			want:   "~/notes.md",
			forbid: []string{"alice"},
		},
	}
	for _, tc := range pathCases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeXRayFilePath(tc.raw, "/Users/other")
			if got != tc.want {
				t.Fatalf("sanitizeXRayFilePath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			for _, f := range tc.forbid {
				if strings.Contains(got, f) {
					t.Fatalf("sanitizeXRayFilePath(%q) leaked %q in %q", tc.raw, f, got)
				}
			}
		})
	}

	// UTF-8 rune-safe truncation when sanitized path exceeds 160 bytes with multi-byte runes.
	longUTF8 := "目录/" + strings.Repeat("中文", 60) + "/文档.md"
	trunc := sanitizeXRayFilePath(longUTF8, "")
	if !utf8.ValidString(trunc) {
		t.Fatalf("sanitizeXRayFilePath produced invalid UTF-8 after truncation: %q", trunc)
	}
	if len(trunc) > 160 {
		t.Fatalf("expected truncated path <= 160 bytes, got %d", len(trunc))
	}
	if !strings.HasSuffix(trunc, "/文档.md") {
		t.Fatalf("expected truncated path to preserve filename suffix, got %q", trunc)
	}

	// Verify ZERO secrets/usernames reach GET /api/xray or persisted xray_snapshot.json.
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)

	payload := map[string]any{
		"system": "System instructions.",
		"tools": []any{
			map[string]any{
				"name":        "mcp__" + antSecret + "__list_items",
				"description": "List items",
			},
			map[string]any{
				"name":        "Read",
				"description": "Read file",
			},
		},
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "tool_use", "id": "tu_1", "name": "Read", "input": map[string]any{"file_path": "/System/Volumes/Data/Users/alice/notes.md"}},
					map[string]any{"type": "tool_use", "id": "tu_2", "name": "Read", "input": map[string]any{"file_path": "https://alice:" + ghSecret + "@github.com/file.go"}},
					map[string]any{"type": "tool_use", "id": "tu_3", "name": "Read", "input": map[string]any{"file_path": "/private/Users/alice/" + antSecret + "/secret.txt"}},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": strings.Repeat("line\n", 40)},
					map[string]any{"type": "tool_result", "tool_use_id": "tu_2", "content": strings.Repeat("code\n", 40)},
					map[string]any{"type": "tool_result", "tool_use_id": "tu_3", "content": strings.Repeat("data\n", 40)},
				},
			},
		},
	}
	recordProxyXRaySnapshot("anthropic", "claude-model-"+antSecret, payload, 2000, 100, false, nil)
	if err := flushProxyXRaySnapshot(); err != nil {
		t.Fatalf("flushProxyXRaySnapshot: %v", err)
	}

	rec := httptest.NewRecorder()
	handleAPIXRay(rec, httptest.NewRequest(http.MethodGet, "/api/xray?range=24h", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/xray failed: %d %s", rec.Code, rec.Body.String())
	}
	apiBody := rec.Body.String()
	snapBytes, err := os.ReadFile(xraySnapshotFilePath())
	if err != nil {
		t.Fatalf("read xray_snapshot.json: %v", err)
	}
	snapBody := string(snapBytes)

	for _, forbidden := range []string{"alice", ghSecret, antSecret, "sk-ant-api03"} {
		if strings.Contains(apiBody, forbidden) {
			t.Fatalf("GET /api/xray leaked %q in %s", forbidden, apiBody)
		}
		if strings.Contains(snapBody, forbidden) {
			t.Fatalf("xray_snapshot.json leaked %q in %s", forbidden, snapBody)
		}
	}
}

func TestProxyXRayResponsesHandleStructuredProxyE2E(t *testing.T) {
	// 1. Unit check normalizeXRayProtocol fallback for "openai" payloads with "input" and no "messages".
	if got := normalizeXRayProtocol("openai", map[string]any{"input": []any{}}); got != "responses" {
		t.Fatalf("normalizeXRayProtocol(openai, {input}) = %q, want responses", got)
	}
	if got := normalizeXRayProtocol("openai", map[string]any{"input": []any{}, "messages": []any{}}); got != "openai" {
		t.Fatalf("normalizeXRayProtocol(openai, {input, messages}) = %q, want openai", got)
	}

	// 2. Full E2E POST /v1/responses through handleStructuredProxy.
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_e2e_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":1800,"output_tokens":20}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				UpstreamOpenAI: upstream.URL + "/v1",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	longShellOut := strings.Repeat("PASS ok github.com/XavierJu007/Babel-Compiler/babel-go 0.250s\n", 30)
	longFileOut := strings.Repeat("package main\nfunc main() {}\n", 40)
	reqPayload := map[string]any{
		"model":        "gpt-5-codex",
		"instructions": strings.Repeat("You are Codex, an expert software engineering agent. ", 10),
		"tools": []any{
			map[string]any{"type": "mcp", "server_label": "sentry", "allowed_tools": []any{"list_events", "get_issue"}},
			map[string]any{"type": "local_shell"},
			map[string]any{"type": "function", "name": "read_file", "description": "Read a file from disk"},
		},
		"input": []any{
			map[string]any{"type": "mcp_call", "id": "mc_1", "server_label": "sentry", "name": "list_events", "arguments": `{"project":"api"}`, "output": `[{"id":"ev1"}]`},
			map[string]any{"type": "local_shell_call", "call_id": "sh_1", "action": map[string]any{"command": []any{"go", "test"}}},
			map[string]any{"type": "local_shell_call_output", "call_id": "sh_1", "output": longShellOut},
			map[string]any{"type": "function_call", "call_id": "fc_1", "name": "read_file", "arguments": `{"path":"/System/Volumes/Data/Users/alice/repo/main.go"}`},
			map[string]any{"type": "function_call_output", "call_id": "fc_1", "output": longFileOut},
		},
	}
	rawReq, err := json.Marshal(reqPayload)
	if err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(rawReq)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-codex-client")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/responses failed: %d body=%s", rec.Code, rec.Body.String())
	}

	xrayRec := httptest.NewRecorder()
	mux.ServeHTTP(xrayRec, httptest.NewRequest(http.MethodGet, "/api/xray?range=24h", nil))
	if xrayRec.Code != http.StatusOK {
		t.Fatalf("GET /api/xray failed: %d %s", xrayRec.Code, xrayRec.Body.String())
	}
	if strings.Contains(xrayRec.Body.String(), "alice") {
		t.Fatalf("GET /api/xray leaked username 'alice': %s", xrayRec.Body.String())
	}
	var rep telemetry.XRayReport
	if err := json.Unmarshal(xrayRec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode /api/xray: %v", err)
	}
	if rep.RequestsAnalyzed != 1 {
		t.Fatalf("requests_analyzed = %d, want 1", rep.RequestsAnalyzed)
	}
	if rep.Composition.SystemPrompt <= 0 {
		t.Fatalf("expected system_prompt > 0 for /v1/responses instructions, got %+v", rep.Composition)
	}
	if rep.Composition.ShellLogs <= 0 {
		t.Fatalf("expected shell_logs > 0 for /v1/responses local_shell_call_output, got %+v", rep.Composition)
	}
	if rep.Composition.FileReads <= 0 {
		t.Fatalf("expected file_reads > 0 for /v1/responses read_file output, got %+v", rep.Composition)
	}

	var foundSentry bool
	for _, s := range rep.MCPServers {
		if s.Server == "mcp__sentry" {
			foundSentry = true
			if s.IsZombie || s.CallCount < 1 {
				t.Fatalf("mcp__sentry falsely marked zombie or uncalled: %+v", s)
			}
		}
	}
	if !foundSentry {
		t.Fatalf("expected mcp__sentry in X-Ray MCPServers, got %+v", rep.MCPServers)
	}

	var foundFile bool
	for _, h := range rep.FileHotspots {
		if h.Path == "~/repo/main.go" {
			foundFile = true
		}
	}
	if !foundFile {
		t.Fatalf("expected sanitized ~/repo/main.go in FileHotspots, got %+v", rep.FileHotspots)
	}
}

func TestHandleAPIXRayAuthETagAndValidation(t *testing.T) {
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)

	const authToken = "xray-api-secret-token"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)

	recordProxyXRaySnapshot("anthropic", "claude-sonnet-4-5", map[string]any{
		"system": "System instructions",
		"tools": []any{
			map[string]any{"name": "mcp__playwright__click", "description": strings.Repeat("click element ", 100)},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "Hello"},
		},
	}, 2500, 600, false, nil)

	// 1. Missing auth token -> 401.
	unauthRec := httptest.NewRecorder()
	handleAPIXRay(unauthRec, httptest.NewRequest(http.MethodGet, "/api/xray?range=24h", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth token, got %d", unauthRec.Code)
	}

	// 2. Non-GET method -> 405 with Allow: GET.
	postReq := httptest.NewRequest(http.MethodPost, "/api/xray", nil)
	postReq.Header.Set("X-Babel-Auth-Token", authToken)
	postRec := httptest.NewRecorder()
	handleAPIXRay(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("expected 405 Allow: GET, got %d Allow=%q", postRec.Code, postRec.Header().Get("Allow"))
	}

	// 3. Invalid range -> 400.
	badReq := httptest.NewRequest(http.MethodGet, "/api/xray?range=90d", nil)
	badReq.Header.Set("X-Babel-Auth-Token", authToken)
	badRec := httptest.NewRecorder()
	handleAPIXRay(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid range, got %d", badRec.Code)
	}

	// 4. Valid GET -> 200 with weak ETag and Vary: Authorization, X-Babel-Auth-Token.
	okReq := httptest.NewRequest(http.MethodGet, "/api/xray?range=24h", nil)
	okReq.Header.Set("X-Babel-Auth-Token", authToken)
	okRec := httptest.NewRecorder()
	handleAPIXRay(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", okRec.Code, okRec.Body.String())
	}
	etag := okRec.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("expected weak ETag, got %q", etag)
	}
	vary := strings.Join(okRec.Header().Values("Vary"), ", ")
	if !strings.Contains(vary, "X-Babel-Auth-Token") || !strings.Contains(vary, "Authorization") {
		t.Fatalf("expected Vary to include Authorization & X-Babel-Auth-Token, got %q", vary)
	}
	var rep telemetry.XRayReport
	if err := json.Unmarshal(okRec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode /api/xray response: %v", err)
	}
	if rep.RequestsAnalyzed != 1 || rep.TotalTokens != 2500 || rep.SavedTokens != 600 {
		t.Fatalf("unexpected /api/xray payload: %+v", rep)
	}

	// 5. Repeat with If-None-Match -> 304 Not Modified with empty body.
	condReq := httptest.NewRequest(http.MethodGet, "/api/xray?range=24h", nil)
	condReq.Header.Set("X-Babel-Auth-Token", authToken)
	condReq.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	handleAPIXRay(condRec, condReq)
	if condRec.Code != http.StatusNotModified || condRec.Body.Len() != 0 {
		t.Fatalf("expected 304 empty body on matching ETag, got %d len=%d", condRec.Code, condRec.Body.Len())
	}
}

func BenchmarkProxyXRayStructuralScan(b *testing.B) {
	tools := make([]any, 0, 30)
	for i := 0; i < 30; i++ {
		tools = append(tools, map[string]any{
			"name":        "mcp__playwright__tool_" + string(rune('a'+(i%26))),
			"description": strings.Repeat("Browser automation action description. ", 8),
			"input_schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"selector": map[string]any{"type": "string"},
					"timeout":  map[string]any{"type": "integer"},
				},
			},
		})
	}
	payload := map[string]any{
		"system": strings.Repeat("System prompt context. ", 80),
		"tools":  tools,
		"messages": []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "t1", "name": "Read", "input": map[string]any{"file_path": "/Users/dev/repo/babel-go/proxy.go"}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": strings.Repeat("line of source code\n", 200)},
			}},
		},
	}
	now := time.Now().UTC()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = buildProxyXRayEvent("anthropic", "claude-sonnet-4-5", payload, 12000, 3500, false, nil, now)
	}
}
