package compression

import (
	"strings"
	"testing"
	"time"
)

func TestSlimToolDescriptionFastMCPArgsStrippedAndIdempotent(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner": map[string]any{
				"type":        "string",
				"description": "The repository owner or organization name.",
			},
			"repo": map[string]any{
				"type":        "string",
				"description": "The repository name.",
			},
			"state": map[string]any{
				"type":        "string",
				"enum":        []any{"open", "closed", "all"},
				"default":     "open",
				"description": "Filter issues by state (open, closed, all). Defaults to open.",
			},
			"per_page": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"maximum":     100,
				"description": "Number of items per page (1-100).",
			},
		},
		"required": []any{"owner", "repo"},
	}

	desc := `Use this tool when you want to list issues from a GitHub repository with optional filtering.

---

Args:
    owner (str, required): The repository owner or organization name.
    repo (str, required): The repository name.
    state (str, optional): Filter issues by state ("open", "closed", "all"). Defaults to "open".
    per_page (int, optional): Number of items per page (1-100).

**Returns:**
    dict: A JSON object containing the results.`

	slimmed, changed := SlimToolDescription(desc, schema)
	if !changed {
		t.Fatalf("expected FastMCP description to be slimmed, got unchanged:\n%s", slimmed)
	}
	if strings.Contains(slimmed, "Args:") || strings.Contains(slimmed, "Use this tool when you want to") {
		t.Fatalf("expected redundant Args section and filler opener stripped, got:\n%s", slimmed)
	}
	if strings.Contains(slimmed, "A JSON object containing the results") {
		t.Fatalf("expected generic Returns filler stripped, got:\n%s", slimmed)
	}
	if !strings.HasPrefix(slimmed, "List issues from a GitHub repository") {
		t.Fatalf("expected capitalized core sentence preserved, got:\n%s", slimmed)
	}
	if len(desc)-len(slimmed) < 200 {
		t.Fatalf("expected substantial byte reduction, orig=%d slimmed=%d", len(desc), len(slimmed))
	}

	// Strictly deterministic.
	again, changedAgain := SlimToolDescription(desc, schema)
	if !changedAgain || again != slimmed {
		t.Fatalf("expected deterministic output:\nfirst:  %q\nsecond: %q", slimmed, again)
	}
	// Strictly idempotent.
	idem, changedIdem := SlimToolDescription(slimmed, schema)
	if changedIdem || idem != slimmed {
		t.Fatalf("expected idempotent result on second pass, changed=%v\nfirst:  %q\nsecond: %q", changedIdem, slimmed, idem)
	}
}

func TestSlimToolDescriptionPreservesSectionWhenAnyParamMissingFromSchema(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner": map[string]any{"type": "string", "description": "Repository owner."},
		},
	}
	desc := `List issues from a repository.

Parameters:
- owner (string): Repository owner.
- undocumented_filter (string): Filter expression passed through to the search backend.`

	slimmed, changed := SlimToolDescription(desc, schema)
	if !strings.Contains(slimmed, "undocumented_filter") || !strings.Contains(slimmed, "Parameters:") {
		t.Fatalf("section mentioning param absent from schema['properties'] MUST NOT be stripped (changed=%v):\n%s", changed, slimmed)
	}
}

func TestSlimToolDescriptionPreservesUniqueConstraintsDefaultsAndExamples(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner": map[string]any{
				"type":        "string",
				"description": "The repository owner name.",
			},
			"repo": map[string]any{
				"type":        "string",
				"description": "The repository name.",
			},
			"query": map[string]any{
				"type":        "string",
				"description": "Search query string.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum rows to return.",
			},
		},
		"required": []any{"owner", "repo"},
	}

	desc := `This tool allows you to run a repository search across indexed pull requests.

## **Parameters**
- ` + "`owner`" + ` (string, required): The repository owner name.
- ` + "`repo`" + ` (string, required): The repository name.
- ` + "`query`" + ` (string): Search query string. Must match regex ^[a-z0-9:_-]+$, e.g. ` + "`is:open label:bug`" + `.
- ` + "`limit`" + ` (integer): Maximum rows to return. Defaults to 25 (range 1-200). MUST NOT exceed 200.

Note: Returns HTTP 429 on rate limit or ERR_TIMEOUT after 30s. Never pass raw credentials to /etc/secrets.json or https://internal.example.com/api.`

	slimmed, changed := SlimToolDescription(desc, schema)
	if !changed {
		t.Fatalf("expected partial slimming to drop redundant owner/repo and boilerplate, got unchanged:\n%s", slimmed)
	}
	// Redundant owner & repo should be dropped from the Parameters section.
	if strings.Contains(slimmed, "The repository owner name.") || strings.Contains(slimmed, "The repository name.") {
		t.Fatalf("expected redundant owner/repo lines dropped, got:\n%s", slimmed)
	}
	// Every unique constraint, default, regex, backticked example, safety rule, URL, path, HTTP/error code MUST survive.
	mustKeep := []string{
		"^[a-z0-9:_-]+$",
		"`is:open label:bug`",
		"Defaults to 25",
		"1-200",
		"MUST NOT exceed 200",
		"HTTP 429",
		"ERR_TIMEOUT",
		"30s",
		"Never pass raw credentials",
		"/etc/secrets.json",
		"https://internal.example.com/api",
	}
	for _, needle := range mustKeep {
		if !strings.Contains(slimmed, needle) {
			t.Fatalf("missing protected content %q in slimmed output:\n%s", needle, slimmed)
		}
	}

	// Idempotent!
	idem, changedIdem := SlimToolDescription(slimmed, schema)
	if changedIdem || idem != slimmed {
		t.Fatalf("expected idempotency on partial-stripped desc, changed=%v\n%s", changedIdem, idem)
	}
}

func TestSlimToolDescriptionPreservesUndocumentedSchemaPropAndSafetyZH(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"sql": map[string]any{
				"type": "string", // intentionally NO description in schema!
			},
			"database": map[string]any{
				"type":        "string",
				"description": "目标数据库名称。",
			},
		},
		"required": []any{"sql"},
	}

	desc := `此工具用于执行只读 SQL 查询并返回结果集，支持超时控制与行数限制。

参数：
- sql (string, required): 要执行的 SELECT 查询语句，禁止执行 DROP 或 DELETE，不得修改表结构。
- database (string): 目标数据库名称。

---
返回值：
返回 JSON 对象。`

	slimmed, changed := SlimToolDescription(desc, schema)
	if !changed {
		t.Fatalf("expected ZH description to slim redundant database param, HR, filler opener and generic returns, got:\n%s", slimmed)
	}
	for _, needle := range []string{"sql", "禁止执行 DROP 或 DELETE", "不得修改表结构"} {
		if !strings.Contains(slimmed, needle) {
			t.Fatalf("expected %q preserved, got:\n%s", needle, slimmed)
		}
	}
	if strings.Contains(slimmed, "目标数据库名称") {
		t.Fatalf("expected redundant database doc line dropped, got:\n%s", slimmed)
	}
	if _, second := SlimToolDescription(slimmed, schema); second {
		t.Fatalf("expected idempotent ZH slimming")
	}
}

func TestSlimToolDescriptionMarkdownTableNumPyAndSphinx(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Workspace relative file path.",
			},
			"encoding": map[string]any{
				"type":        "string",
				"description": "Character encoding for reading the file.",
			},
		},
		"required": []any{"path"},
	}

	cases := []struct {
		name string
		desc string
	}{
		{
			name: "markdown_table",
			desc: `Use this tool to read a file from the active workspace safely without mutating state.

### **Parameters**

| Parameter | Type | Required | Description |
| --- | --- | --- | --- |
| ` + "`path`" + ` | string | yes | Workspace relative file path. |
| ` + "`encoding`" + ` | string | no | Character encoding for reading the file. |

Returns a JSON object containing file content and sha256 checksum.`,
		},
		{
			name: "numpy_docstring",
			desc: `This tool allows you to read a file from the active workspace safely without mutating state.

Parameters
----------
path : str
    Workspace relative file path.
encoding : str, optional
    Character encoding for reading the file.

Returns a JSON object containing file content and sha256 checksum.`,
		},
		{
			name: "sphinx_docstring",
			desc: `Call this tool to read a file from the active workspace safely without mutating state.

:param path: Workspace relative file path.
:type path: str
:param encoding: Character encoding for reading the file.
:type encoding: str

Returns a JSON object containing file content and sha256 checksum.`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slimmed, changed := SlimToolDescription(tc.desc, schema)
			if !changed {
				t.Fatalf("expected %s to slim, got unchanged:\n%s", tc.name, slimmed)
			}
			if !strings.Contains(slimmed, "Read a file from the active workspace") {
				t.Fatalf("expected core sentence kept, got:\n%s", slimmed)
			}
			if !strings.Contains(slimmed, "Returns JSON: file content and sha256 checksum.") {
				t.Fatalf("expected specific Returns fields preserved with compact prefix, got:\n%s", slimmed)
			}
			if strings.Contains(slimmed, "Workspace relative file path.") {
				t.Fatalf("expected redundant param table/list stripped, got:\n%s", slimmed)
			}
			if idem, changed2 := SlimToolDescription(slimmed, schema); changed2 || idem != slimmed {
				t.Fatalf("not idempotent for %s: changed=%v", tc.name, changed2)
			}
		})
	}
}

func TestSlimToolDescriptionPreservesFencedCodeAndShortOrLowSavingsSkipped(t *testing.T) {
	// Short description (<140 chars) must always be skipped.
	shortDesc := "Use this tool to fetch user profile by id. Returns a JSON object containing the result."
	if out, changed := SlimToolDescription(shortDesc, nil); changed || out != shortDesc {
		t.Fatalf("short description (<140 chars) must be skipped, got changed=%v out=%q", changed, out)
	}

	// Description with fenced code block: code block must remain byte-for-byte intact.
	codeBlock := "```json\n{\n  \"mode\":   \"strict\",\n  \"retries\": 3\n}\n```"
	descWithCode := "Use this tool when you want to deploy a release configuration using the schema shown below.\n\n" +
		codeBlock + "\n\n---\n\n\n\nReturns a JSON object containing the result."
	slimmed, changed := SlimToolDescription(descWithCode, nil)
	if !changed {
		t.Fatalf("expected surrounding boilerplate to slim, got unchanged:\n%s", slimmed)
	}
	if !strings.Contains(slimmed, codeBlock) {
		t.Fatalf("fenced code block was altered!\nwant substring:\n%s\ngot:\n%s", codeBlock, slimmed)
	}
	if _, changed2 := SlimToolDescription(slimmed, nil); changed2 {
		t.Fatalf("expected idempotent result with fenced code")
	}

	// Conditional opener ("Use this tool when ...") MUST NOT be stripped because it carries a condition.
	condDesc := "Use this tool when the repository exceeds 500MB and standard git status times out after 10s. " +
		"It streams incremental index diffs directly from disk without buffering the full worktree."
	if out, changed := SlimToolDescription(condDesc, nil); changed || !strings.Contains(out, "Use this tool when the repository exceeds 500MB") {
		t.Fatalf("conditional opener must not be stripped: changed=%v out=%q", changed, out)
	}

	// Savings below 10% or <24 bytes must be skipped.
	tightDesc := "Execute deterministic static analysis across Go packages in the active module, reporting cyclomatic complexity, race conditions, and unreachable branches with exact file:line locations.   "
	if out, changed := SlimToolDescription(tightDesc, nil); changed || out != tightDesc {
		t.Fatalf("expected <24 byte / <10%% savings to be skipped, got changed=%v len=%d->%d", changed, len(tightDesc), len(out))
	}
}

func TestSlimToolDescriptionSubMillisecondLatency(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner":    map[string]any{"type": "string", "description": "Repository owner."},
			"repo":     map[string]any{"type": "string", "description": "Repository name."},
			"branch":   map[string]any{"type": "string", "description": "Target git branch name."},
			"per_page": map[string]any{"type": "integer", "description": "Page size between 1 and 100."},
		},
		"required": []any{"owner", "repo"},
	}
	desc := `Use this tool when you want to list recent workflow runs for a GitHub repository.

---

Args:
    owner (str, required): Repository owner.
    repo (str, required): Repository name.
    branch (str, optional): Target git branch name.
    per_page (int, optional): Page size between 1 and 100.

**Returns:**
    Returns a JSON object containing the results.`

	// Warm regexes/pools once, then measure 100 iterations.
	_, _ = SlimToolDescription(desc, schema)
	start := time.Now()
	for i := 0; i < 100; i++ {
		if _, ok := SlimToolDescription(desc, schema); !ok {
			t.Fatalf("expected slimming hit on iter %d", i)
		}
	}
	avg := time.Since(start) / 100
	if avg >= time.Millisecond {
		t.Fatalf("expected <1ms average latency per description, got %v", avg)
	}
}

func BenchmarkSlimToolDescription(b *testing.B) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner":    map[string]any{"type": "string", "description": "Repository owner."},
			"repo":     map[string]any{"type": "string", "description": "Repository name."},
			"branch":   map[string]any{"type": "string", "description": "Target git branch name."},
			"per_page": map[string]any{"type": "integer", "description": "Page size between 1 and 100."},
		},
		"required": []any{"owner", "repo"},
	}
	desc := `Use this tool when you want to list recent workflow runs for a GitHub repository.

---

Args:
    owner (str, required): Repository owner.
    repo (str, required): Repository name.
    branch (str, optional): Target git branch name.
    per_page (int, optional): Page size between 1 and 100.

**Returns:**
    Returns a JSON object containing the results.`
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = SlimToolDescription(desc, schema)
	}
}
