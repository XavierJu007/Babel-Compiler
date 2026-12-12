package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

type realToolDef struct {
	Name        string
	Description string
	Parameters  map[string]any
}

type realToolTurn struct {
	ID       string
	ToolName string
	Category string
	Args     map[string]any
	Output   string
}

type realWorkloadReport struct {
	Protocol           string
	DistillMode        string
	CompressToolDescs  bool
	RawBytesBefore     int
	RawBytesAfter      int
	SystemOrigTok      int
	SystemCompTok      int
	ToolsOrigTok       int
	ToolsCompTok       int
	HistoryOrigTok     int
	HistoryCompTok     int
	PayloadOrigTok     int
	PayloadCompTok     int
	ReportedOrigTok    int
	ReportedCompTok    int
	ToolCompactedCount int
	ToolDistilledCount int
	PerTurnOrigTok     []int
	PerTurnCompTok     []int
	PerTurnDistilled   []bool
}

func buildRealCodingAgentSystemPrompt() string {
	// Realistic ~15KB coding-agent system prompt combining XML wrapper sections,
	// ATX headings, boilerplate prose, markdown tables, inline JSON examples,
	// fenced JSON/Go/TS/bash code blocks, decorative rules, and trailing whitespace.
	sections := []string{
		`<instructions>

# Autonomous Coding Agent System Manual   ###

Please note that you are an autonomous software engineering agent operating inside a local repository workspace.   
It is important to note that you must always inspect real source files before proposing or applying edits, and you must never fabricate symbol names, file paths, or test results.   

----------------------------------------

## 1. Core Engineering Discipline ##

Please be aware that every change must be grounded in direct tool observations in order to prevent speculative regressions.   
- Always read the target file prior to calling ` + "`edit_file`" + ` or ` + "`write_file`" + `.   
- Keep in mind that when a build or test fails, you should trace the root cause across the full call chain instead of masking symptoms.   
- Kindly note that at this point in time, all public API contracts and existing comments unrelated to the task must remain intact.   
- With respect to error handling, never introduce broad try/catch blocks or silent fallbacks that swallow real failures.   

## 2. Tool Selection & Usage Policy ##

| Task Type          | Preferred Tool          | Fallback Tool         | Verification Gate                  |
| ------------------ | ----------------------- | --------------------- | ---------------------------------- |
| Symbol lookup      | ` + "`grep_search`" + `     | ` + "`glob_files`" + `  | Confirm exact file and line range  |
| File inspection    | ` + "`read_file`" + `       | ` + "`list_dir`" + `    | Read enclosing function body       |
| Targeted edit      | ` + "`edit_file`" + `       | ` + "`multi_edit`" + `  | Re-read modified hunk + run tests  |
| Build and test     | ` + "`run_tests`" + `       | ` + "`run_command`" + ` | Report exact pass/fail counts      |
| Git inspection     | ` + "`git_diff`" + `        | ` + "`git_status`" + `  | Verify zero unintended changes     |

Please note that you should batch independent read-only tool calls in parallel in order to minimize round-trip latency.   
In the event that a tool returns truncated output, re-issue the read with explicit ` + "`offset`" + ` and ` + "`limit`" + ` parameters rather than guessing omitted lines.   

Tool call payload format example: {"tool": "read_file", "arguments": { "path": "babel-go/proxy.go", "offset": 400, "limit": 120, "encoding": "utf-8" }}

Tool result envelope example: {"ok": true, "truncated": false, "metrics": { "lines_read": 120, "elapsed_ms": 4, "cache_hit": true }, "warnings": []}

</instructions>

<rules>

## 3. Code Editing & Diff Hygiene ##

It should be noted that minimal, surgical edits are strongly preferred over sweeping refactors.   
1.    Check all direct callers and interface implementations prior to changing any shared signature.
2.    Ensure TypeScript strict mode (` + "`strictNullChecks`" + `, ` + "`noImplicitAny`" + `) and Go ` + "`go vet ./...`" + ` both pass cleanly.
3.    Do not duplicate logic across handlers; extract a small, well-named helper when two branches share structure.
4.    Preserve deterministic behavior, UTF-8 validity, and cancellation propagation (` + "`ctx.Err()`" + `) on every I/O boundary.

Example edit payload in Go/TypeScript workflows:

` + "```json\n" + `{
  "tool": "multi_edit",
  "path": "src/auth/middleware.ts",
  "edits": [
    {
      "old_string": "if (!token) {\n  return res.status(401).json({ error: \"unauthorized\" });\n}",
      "new_string": "if (!token || token.trim() === \"\") {\n  return res.status(401).json({ error: \"missing_bearer_token\", code: 401 });\n}"
    },
    {
      "old_string": "export function parseUserClaims(raw: string): Claims | null {",
      "new_string": "export function parseUserClaims(raw: string): Claims | undefined {"
    }
  ]
}
` + "```\n" + `

## 4. Language-Specific Verification Standards ##

### Go Services ###

Please be advised that before concluding any Go task, you must run both ` + "`go vet ./...`" + ` and ` + "`go test -race`" + ` on affected packages.   
When inspecting concurrent HTTP handlers or cache implementations, verify lock ordering and ensure background goroutines are bounded and drained cleanly in tests.   

` + "```go\n" + `func verifyHandlerContract(ctx context.Context, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ctx.Err() != nil {
			http.Error(w, "request canceled", http.StatusRequestTimeout)
			return
		}
		next.ServeHTTP(w, r)
	})
}
` + "```\n" + `

### TypeScript & Frontend Modules ###

With respect to TypeScript packages, always inspect ` + "`tsconfig.json`" + ` compiler options (` + "`strict`" + `, ` + "`moduleResolution`" + `, ` + "`target`" + `) prior to modifying exported types.   
Due to the fact that runtime JSON payloads may omit optional fields, validate external responses at the API boundary using explicit type guards instead of unsafe ` + "`as`" + ` casts.   

` + "```ts\n" + `export interface AuthSession {
  readonly subject: string;
  readonly expiresAtMs: number;
  readonly scopes: readonly string[];
}

export function isExpiredSession(session: AuthSession, nowMs: number): boolean {
  return !Number.isFinite(session.expiresAtMs) || session.expiresAtMs <= nowMs;
}
` + "```\n" + `

## 5. Diagnostics, Logs & Shell Command Discipline ##

As a reminder, never invoke interactive pagers, editors, or unbounded log tailing commands inside ` + "`run_command`" + `.   
Always pass non-interactive flags (` + "`--no-pager`" + `, ` + "`-count=1`" + `, ` + "`--ci`" + `) for the purpose of keeping command execution deterministic and fast.   

` + "```bash\n" + `git --no-pager diff --stat HEAD
go test -v -race -count=1 ./internal/auth/...
npx tsc --noEmit --pretty false
` + "```\n" + `

========================================

## 6. Security, Credentials & Secret Redaction ##

It is important to note that you must never read, print, echo, or commit API keys, bearer tokens, private keys, or credential files (such as ` + "`.env`" + `, ` + "`~/.babel_config.json`" + `, or ` + "`credentials.json`" + `).   
- In order to avoid accidental exposure in logs or diffs, redact any secret-like query parameter (` + "`key=`" + `, ` + "`token=`" + `, ` + "`sig=`" + `) before surfacing URLs.   
- Prior to executing any shell command that downloads artifacts or inspects environment variables, confirm it does not print ` + "`env`" + ` or secret tokens to stdout.   
- Never bypass authentication checks, SSRF protections, or sandbox boundaries during testing or reproduction.   

Inline redaction policy config: {"redact_headers": ["Authorization", "x-api-key", "x-goog-api-key"], "redact_query_params": ["key", "token", "access_token", "sig"], "preserve_host": true, "max_snippet_bytes": 4096}

## 7. Multi-Turn Context & Sub-Agent Delegation ##

Please note that when a repository spans multiple subsystems, you should keep working notes concise and avoid repeating full file contents in your prose responses.   
- Reference exact file paths and line numbers (for example ` + "`babel-go/proxy.go:412-450`" + `) rather than pasting long blocks unchanged.   
- In the event that a test suite is flaky, reproduce the exact failure with ` + "`-count=5`" + ` and ` + "`-race`" + ` before attributing it to timing or environment state.   
- Kindly note that if an earlier tool result has already established a file signature or diagnostic output, you do not need to re-read the entire file unless edits occurred subsequent to that read.   

## 8. Structured Final Reporting Checklist ##

| Verification Item     | Required Evidence                         | Must Not Claim Without Running |
| --------------------- | ----------------------------------------- | ------------------------------ |
| Build status          | Exact compiler command & exit code 0      | Yes                            |
| Unit & race tests     | Exact ` + "`go test`" + ` / ` + "`vitest`" + ` counts | Yes                            |
| Modified files        | Verified via ` + "`git status`" + ` & ` + "`git diff`" + ` | Yes                            |
| Performance metrics   | Measured ` + "`ns/op`" + `, ` + "`B/op`" + ` output | Yes                            |
| Security boundaries   | Explicit negative test cases              | Yes                            |

Please note that you must never claim a test passed unless you executed it after your final edit and observed zero failures.   
It should be noted that if a task cannot be completed due to missing credentials, blocked network access, or conflicting requirements, you should report the exact blocker clearly and stop.   

## 9. Prompt & Schema Maintenance Guidelines ##

Keep in mind that tool schemas and system instructions are repeated across every turn of an agent session; concise wording directly reduces latency and context pressure.   
In order to keep serialized payloads clean, avoid emitting redundant whitespace, trailing punctuation noise, or duplicate examples across turns.   

` + "```json\n" + `{
  "report_schema": {
    "status": "completed",
    "checks": [
      {
        "command": "go test -race ./...",
        "passed": true,
        "duration_ms": 1840
      },
      {
        "command": "npx tsc --noEmit",
        "passed": true,
        "duration_ms": 620
      }
    ],
    "changed_files": [
      "babel-go/proxy.go",
      "src/auth/middleware.ts"
    ]
  }
}
` + "```\n" + `

## 10. Workspace Hygiene & Git Commit Practices ##

Please be aware that you must keep the working tree strictly scoped to the assigned files for the current task.   
- Do not modify unrelated documentation, lockfiles, or shared test harnesses unless explicitly required.   
- Prior to committing, inspect ` + "`git diff --cached`" + ` to confirm there are no debug print statements, temporary scripts, or leftover scratch artifacts.   
- With respect to commit messages, summarize what changed and why in a concise imperative subject line followed by concrete verification evidence.   

## 11. Error Recovery & Retry Budgets ##

Due to the fact that transient upstream errors (429, 502, 503, 504) may occur during network calls, treat retries as bounded operations with explicit backoff.   
1.    Never retry non-idempotent mutations automatically without checking whether the prior request succeeded.
2.    Preserve HTTP status codes and structured error bodies so callers can distinguish client validation errors (400/401) from transient upstream failures.
3.    When encountering a large JSONL/NDJSON diagnostic log, filter on severity markers (` + "`ERROR`" + `, ` + "`FATAL`" + `, ` + "`PANIC`" + `, ` + "`FAIL`" + `) and timestamps before drawing conclusions.

## 12. Performance & Memory Budgeting ##

It is important to note that hot-path request processing in proxies and parsers must remain linear in input size and avoid quadratic regex backtracking or unnecessary heap allocations.   
- Prefer single-pass byte scanning and bounded lookahead slices over repeated global regular expression passes.   
- When caching parsed or compiled results, enforce strict capacity limits and TTL expiration so memory growth remains bounded over long-running sessions.   
- At this point in time, all streaming parsers must handle arbitrary chunk boundaries and multi-byte UTF-8 sequences without splitting runes or panicking on malformed frames.   

## 13. Deterministic Output Contract ##

Please note that your final response must state only verified file paths, symbol names, observed command outputs, and exact measured numbers.   
Inline response contract: {"require_verified_paths": true, "require_observed_counts": true, "allow_speculation": false, "max_summary_bullets": 8}

</rules>`,
	}
	base := strings.Join(sections, "\n\n\n")
	// Pad cleanly to ~15KB if needed with realistic appendix rules.
	appendix := `

## 14. Additional Repository Conventions ##

Please note that all helper functions introduced for request parsing, schema compaction, or diagnostics must remain deterministic across repeated invocations on identical inputs.   
It should be noted that when inspecting multi-file diffs, verify both the ` + "`+`" + ` additions and the surrounding context lines in order to ensure invariants hold across call sites.   
With respect to JSON Schema definitions, ensure ` + "`required`" + ` fields match runtime validation and default values are documented accurately.   

` + "```json\n" + `{
  "workspace_policy": {
    "max_file_bytes": 1048576,
    "allow_binary_edits": false,
    "require_utf8": true,
    "ignored_dirs": [
      ".git",
      "node_modules",
      "dist",
      "build",
      ".next"
    ]
  }
}
` + "```\n" + `

Please be aware that every diagnostic summary should include exact line numbers, error codes, and affected module names so reviewers can verify the fix without re-running discovery from scratch.   

## 15. Concurrency, Caching & Streaming Boundary Guidelines ##

It is important to note that shared in-memory caches and streaming parsers require explicit bounds and lock-free or sharded synchronization in order to avoid contention under concurrent load.   
- Never hold a global mutex across blocking network I/O, subprocess execution, or slow disk flushes.   
- Always guard ring buffers, SSE chunk scanners, and bounded queues against partial UTF-8 runes and oversized single-line frames.   
- Keep in mind that when a cache key incorporates normalization parameters (such as token encoding or compression mode), every distinct mode must produce an isolated key.   

| Component             | Concurrency Mechanism      | Capacity / Bound Limit             |
| --------------------- | -------------------------- | ---------------------------------- |
| Token counter cache   | 64-shard RWMutex + Clock   | 4096 entries across 64 shards      |
| Validation cache      | Sharded LRU with TTL       | 4096 entries, 10m default TTL      |
| Warmup worker pool    | Bounded queue + semaphore  | 256 queued items, AIMD concurrency |
| SSE usage sampler     | Incremental line buffer    | Bounded line cap per stream        |

## 16. Protocol-Specific Payload Handling ##

Please note that coding-agent traffic arrives in four wire formats: OpenAI Chat Completions, OpenAI Responses, Anthropic Messages, and Google Gemini GenerateContent.   
- With respect to Anthropic Messages and OpenAI ` + "`prompt_cache_key`" + ` sessions, never mutate cache-protected prefixes or ` + "`cache_control`" + ` breakpoints.   
- In order to preserve tool-call batching invariants, keep parallel ` + "`tool_result`" + ` / ` + "`function_call_output`" + ` / ` + "`functionResponse`" + ` items grouped as a single logical turn.   

Inline protocol capability matrix: {"openai_chat": {"tool_role": "tool", "schema_key": "function.parameters"}, "openai_responses": {"tool_role": "function_call_output", "schema_key": "parameters"}, "anthropic": {"tool_role": "tool_result", "schema_key": "input_schema"}, "gemini": {"tool_role": "functionResponse", "schema_key": "parametersJsonSchema"}}

## 17. Final Pre-Commit Checklist ##

As a reminder, prior to posting a completion summary or creating a commit, verify every item below:   
1.    Re-run the exact targeted unit tests and race detector (` + "`go test -race`" + `) after your final edit.
2.    Confirm ` + "`git diff --stat`" + ` touches only authorized files in your strict ownership slice.
3.    Verify all reported token counts, percentages, and benchmark timings match the actual post-edit command output verbatim.
`
	out := base + appendix
	return out
}

func makeProp(typ, desc string, extra map[string]any) map[string]any {
	m := map[string]any{
		"type":        typ,
		"description": desc,
		"title":       "",
		"deprecated":  false,
		"readOnly":    false,
		"writeOnly":   false,
		"nullable":    false,
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func makeObjSchema(props map[string]any, req []any) map[string]any {
	return map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"description":          "",
		"title":                "",
		"examples":             []any{},
		"$defs":                map[string]any{},
		"$comment":             "",
		"deprecated":           false,
		"additionalProperties": false,
		"properties":           props,
		"required":             req,
	}
}

func buildRealCodingAgentToolDefinitions() []realToolDef {
	return []realToolDef{
		{
			Name:        "read_file",
			Description: "Please note that this tool reads the UTF-8 text contents of a local file inside the active repository workspace.   It is important to note that you should always read the relevant source file before attempting any edit, using offset and limit for large files.",
			Parameters: makeObjSchema(map[string]any{
				"path":     makeProp("string", "Please note that this must be an absolute or workspace-relative path to the target file to read.", nil),
				"offset":   makeProp("integer", "Optional 1-based starting line number.   Defaults to 1 when omitted.", map[string]any{"default": 1, "minimum": 1}),
				"limit":    makeProp("integer", "Optional maximum number of lines to return from the file.   Defaults to 400 lines.", map[string]any{"default": 400, "minimum": 1, "maximum": 2000}),
				"encoding": makeProp("string", "Text encoding name used to decode file bytes.", map[string]any{"default": "utf-8", "enum": []any{"utf-8", "latin1"}}),
			}, []any{"path"}),
		},
		{
			Name:        "write_file",
			Description: "Please be advised that this tool creates a new file or overwrites an existing file with exact UTF-8 content.   Use edit_file instead for small surgical modifications to existing source files.",
			Parameters: makeObjSchema(map[string]any{
				"path":        makeProp("string", "Target file path to create or overwrite inside the workspace.", nil),
				"content":     makeProp("string", "Complete UTF-8 file contents to write cleanly to disk.", nil),
				"create_dirs": makeProp("boolean", "Whether missing parent directories should be created automatically.", map[string]any{"default": true}),
				"overwrite":   makeProp("boolean", "Whether an existing file may be replaced in full.", map[string]any{"default": false}),
			}, []any{"path", "content"}),
		},
		{
			Name:        "edit_file",
			Description: "It is important to note that this tool performs an exact string replacement inside an existing file.   The old_string must match the existing file contents including exact indentation and line endings.",
			Parameters: makeObjSchema(map[string]any{
				"path":        makeProp("string", "Path to the existing file that will be modified in place.", nil),
				"old_string":  makeProp("string", "Exact existing text block to locate and replace inside the target file.", nil),
				"new_string":  makeProp("string", "Replacement text block that will substitute for old_string.", nil),
				"replace_all": makeProp("boolean", "When true, replaces every occurrence rather than requiring uniqueness.", map[string]any{"default": false}),
			}, []any{"path", "old_string", "new_string"}),
		},
		{
			Name:        "multi_edit",
			Description: "Please note that this tool applies multiple sequential exact replacements to a single file atomically in order to avoid repeated round trips.",
			Parameters: makeObjSchema(map[string]any{
				"path": makeProp("string", "Target file path for atomic multi-hunk replacement.", nil),
				"edits": map[string]any{
					"type":        "array",
					"description": "Ordered list of search-and-replace edits applied sequentially.",
					"uniqueItems": false,
					"minItems":    1,
					"items": makeObjSchema(map[string]any{
						"old_string": makeProp("string", "Exact substring to match before applying the edit.", nil),
						"new_string": makeProp("string", "Replacement string for the matched substring.", nil),
					}, []any{"old_string", "new_string"}),
				},
				"dry_run": makeProp("boolean", "When true, validates all edits match without writing changes to disk.", map[string]any{"default": false}),
			}, []any{"path", "edits"}),
		},
		{
			Name:        "delete_file",
			Description: "Kindly note that this tool deletes an obsolete file from the workspace when it is no longer needed by the codebase.",
			Parameters: makeObjSchema(map[string]any{
				"path":   makeProp("string", "Workspace file path to remove permanently.", nil),
				"reason": makeProp("string", "Short justification explaining why the file is being deleted.", nil),
			}, []any{"path"}),
		},
		{
			Name:        "list_dir",
			Description: "Please note that this tool lists files and subdirectories under a directory path with sizes, permissions, and timestamps.   Prefer targeted paths over scanning the entire filesystem.",
			Parameters: makeObjSchema(map[string]any{
				"path":           makeProp("string", "Directory path to inspect.   Defaults to the workspace root.", map[string]any{"default": "."}),
				"depth":          makeProp("integer", "Maximum recursion depth for directory tree traversal.", map[string]any{"default": 2, "minimum": 1, "maximum": 6}),
				"include_hidden": makeProp("boolean", "Include dotfiles and hidden directories when listing entries.", map[string]any{"default": false}),
				"ignore_globs": map[string]any{
					"type":        "array",
					"description": "Glob patterns to exclude from directory listing output.",
					"uniqueItems": false,
					"items":       makeProp("string", "Single glob pattern such as node_modules or dist.", nil),
					"default":     []any{"node_modules", ".git"},
				},
			}, []any{}),
		},
		{
			Name:        "glob_files",
			Description: "Find repository files matching a glob pattern sorted by modification time in order to quickly locate relevant modules.",
			Parameters: makeObjSchema(map[string]any{
				"pattern":     makeProp("string", "Glob pattern such as **/*.go or src/**/*.ts.", nil),
				"root":        makeProp("string", "Root directory to search from.", map[string]any{"default": "."}),
				"max_results": makeProp("integer", "Maximum number of matching file paths to return.", map[string]any{"default": 200, "minimum": 1}),
			}, []any{"pattern"}),
		},
		{
			Name:        "grep_search",
			Description: "Please note that this tool searches file contents using ripgrep-compatible regular expressions in order to locate symbol definitions, callers, and error strings.",
			Parameters: makeObjSchema(map[string]any{
				"pattern":          makeProp("string", "Regular expression or literal pattern to search across repository files.", nil),
				"path":             makeProp("string", "Optional file or directory path to restrict the search scope.", map[string]any{"default": "."}),
				"include":          makeProp("string", "Optional file glob filter such as *.go or *.ts.", nil),
				"case_insensitive": makeProp("boolean", "Perform case-insensitive pattern matching.", map[string]any{"default": false}),
				"context_lines":    makeProp("integer", "Number of leading and trailing context lines per match.", map[string]any{"default": 2, "minimum": 0, "maximum": 10}),
				"max_matches":      makeProp("integer", "Maximum total matches returned across all searched files.", map[string]any{"default": 100}),
			}, []any{"pattern"}),
		},
		{
			Name:        "run_command",
			Description: "Please be aware that this tool executes a non-interactive shell command inside the workspace with a strict timeout.   Always pass --no-pager or CI flags in order to prevent interactive hangs.",
			Parameters: makeObjSchema(map[string]any{
				"command":    makeProp("string", "Exact shell command string to execute in zsh/bash.", nil),
				"cwd":        makeProp("string", "Optional working directory override for this command invocation.", nil),
				"timeout_ms": makeProp("integer", "Execution timeout in milliseconds before the process is terminated.", map[string]any{"default": 30000, "minimum": 500, "maximum": 300000}),
				"env": map[string]any{
					"type":                 "object",
					"description":          "Optional extra environment variables injected into the child process.",
					"additionalProperties": makeProp("string", "Environment variable string value.", nil),
				},
				"background": makeProp("boolean", "Run the command asynchronously and return a task handle immediately.", map[string]any{"default": false}),
			}, []any{"command"}),
		},
		{
			Name:        "check_command_status",
			Description: "Inspect the current status and recent stdout/stderr tail of a previously started background command task.",
			Parameters: makeObjSchema(map[string]any{
				"task_id":    makeProp("string", "Opaque task identifier returned by run_command when background=true.", nil),
				"tail_lines": makeProp("integer", "Number of trailing log lines to include in the status response.", map[string]any{"default": 80, "minimum": 1, "maximum": 500}),
			}, []any{"task_id"}),
		},
		{
			Name:        "git_status",
			Description: "Show staged, unstaged, and untracked files in the active git working tree prior to committing or creating patches.",
			Parameters: makeObjSchema(map[string]any{
				"repo_path":         makeProp("string", "Path to the git repository root.", map[string]any{"default": "."}),
				"include_untracked": makeProp("boolean", "Whether untracked files should be listed in the status output.", map[string]any{"default": true}),
			}, []any{}),
		},
		{
			Name:        "git_diff",
			Description: "Please note that this tool generates a unified git diff for staged or unstaged modifications in the repository.",
			Parameters: makeObjSchema(map[string]any{
				"repo_path":     makeProp("string", "Path to the git repository root.", map[string]any{"default": "."}),
				"staged":        makeProp("boolean", "When true, shows staged index changes instead of working tree changes.", map[string]any{"default": false}),
				"context_lines": makeProp("integer", "Number of unchanged context lines around each diff hunk.", map[string]any{"default": 3, "minimum": 0, "maximum": 20}),
				"paths": map[string]any{
					"type":        "array",
					"description": "Optional list of file paths to restrict the generated diff.",
					"uniqueItems": false,
					"items":       makeProp("string", "Relative file path inside the git repository.", nil),
				},
			}, []any{}),
		},
		{
			Name:        "git_log",
			Description: "Inspect recent git commit history with commit hashes, authors, dates, and subject lines.",
			Parameters: makeObjSchema(map[string]any{
				"repo_path": makeProp("string", "Path to the git repository root.", map[string]any{"default": "."}),
				"max_count": makeProp("integer", "Maximum number of recent commits to return.", map[string]any{"default": 15, "minimum": 1, "maximum": 100}),
				"author":    makeProp("string", "Optional author name or email filter.", nil),
				"since":     makeProp("string", "Optional ISO-8601 date or relative duration such as 7.days.", nil),
				"path":      makeProp("string", "Optional file path to filter commits touching that path.", nil),
			}, []any{}),
		},
		{
			Name:        "git_commit",
			Description: "It is important to note that you must only commit verified, tested changes scoped strictly to your assigned files.",
			Parameters: makeObjSchema(map[string]any{
				"repo_path": makeProp("string", "Path to the git repository root.", map[string]any{"default": "."}),
				"message":   makeProp("string", "Imperative commit message describing the verified change.", nil),
				"amend":     makeProp("boolean", "Amend the previous commit instead of creating a new commit.", map[string]any{"default": false}),
				"files": map[string]any{
					"type":        "array",
					"description": "Explicit list of modified files to stage and commit.",
					"uniqueItems": false,
					"items":       makeProp("string", "Workspace-relative file path to stage.", nil),
				},
			}, []any{"message", "files"}),
		},
		{
			Name:        "run_tests",
			Description: "Please note that this tool runs the language-appropriate test runner with structured failure summaries and optional race detection.",
			Parameters: makeObjSchema(map[string]any{
				"package":    makeProp("string", "Target package or directory selector such as ./babel-go or src/auth.", map[string]any{"default": "./..."}),
				"test_regex": makeProp("string", "Optional test name filter regex passed to -run or -t.", nil),
				"race":       makeProp("boolean", "Enable Go race detector (-race) during test execution.", map[string]any{"default": false}),
				"count":      makeProp("integer", "Repeat count (-count) to bypass test caching or detect flakes.", map[string]any{"default": 1, "minimum": 1}),
				"verbose":    makeProp("boolean", "Stream full verbose test output lines.", map[string]any{"default": true}),
			}, []any{}),
		},
		{
			Name:        "lsp_diagnostics",
			Description: "Retrieve compiler and language server diagnostics (errors, warnings, hints) for one or more workspace files.",
			Parameters: makeObjSchema(map[string]any{
				"file_path": makeProp("string", "File path to query diagnostics for.", nil),
				"severity_filter": map[string]any{
					"type":        "string",
					"description": "Minimum diagnostic severity to include.",
					"enum":        []any{"error", "warning", "info", "hint"},
					"default":     "warning",
				},
			}, []any{"file_path"}),
		},
		{
			Name:        "lsp_definition",
			Description: "Jump to the exact definition location of a symbol referenced at a 1-based line and column offset.",
			Parameters: makeObjSchema(map[string]any{
				"file_path": makeProp("string", "Source file containing the symbol reference.", nil),
				"line":      makeProp("integer", "1-based line number of the symbol.", map[string]any{"minimum": 1}),
				"column":    makeProp("integer", "1-based UTF-8 column offset of the symbol.", map[string]any{"minimum": 1}),
			}, []any{"file_path", "line", "column"}),
		},
		{
			Name:        "lsp_references",
			Description: "Find all workspace references to the symbol at the specified file, line, and column.",
			Parameters: makeObjSchema(map[string]any{
				"file_path":           makeProp("string", "Source file containing the symbol.", nil),
				"line":                makeProp("integer", "1-based line number.", map[string]any{"minimum": 1}),
				"column":              makeProp("integer", "1-based column offset.", map[string]any{"minimum": 1}),
				"include_declaration": makeProp("boolean", "Whether to include the symbol declaration itself in results.", map[string]any{"default": true}),
			}, []any{"file_path", "line", "column"}),
		},
		{
			Name:        "query_logs",
			Description: "Query structured NDJSON/JSONL runtime logs with level, service, and time-window filters in order to diagnose production failures.",
			Parameters: makeObjSchema(map[string]any{
				"service": makeProp("string", "Service or component name to filter log lines.", nil),
				"level": map[string]any{
					"description": "Filter logs by severity or structured level selector.",
					"anyOf": []any{
						map[string]any{"type": "string", "enum": []any{"debug", "info", "warn", "error", "fatal"}},
						map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					},
				},
				"limit": makeProp("integer", "Maximum number of log records returned.", map[string]any{"default": 50, "minimum": 1, "maximum": 500}),
			}, []any{"service"}),
		},
		{
			Name:        "ask_user",
			Description: "Ask the user a structured multiple-choice clarification question when requirements are genuinely ambiguous.",
			Parameters: makeObjSchema(map[string]any{
				"questions": map[string]any{
					"type":        "array",
					"description": "One or more clarification questions presented to the user.",
					"uniqueItems": false,
					"items": makeObjSchema(map[string]any{
						"question":     makeProp("string", "Clear question text without numbering.", nil),
						"multi_select": makeProp("boolean", "Allow selecting multiple options.", map[string]any{"default": false}),
						"options": map[string]any{
							"type":        "array",
							"description": "Available answer choices.",
							"items":       makeProp("string", "Concise option label.", nil),
						},
					}, []any{"question", "options"}),
				},
			}, []any{"questions"}),
		},
	}
}

func buildRealCodingAgentToolHistory() []realToolTurn {
	// 1) ls -la wide aligned columns + directory tree
	var lsTree strings.Builder
	lsTree.WriteString("$ ls -la babel-go/ && tree -L 2 src/\n")
	lsTree.WriteString("total 4824\n")
	lsTree.WriteString("drwxr-xr-x  14 dev  staff      448 Dec 11 10:15 .\n")
	lsTree.WriteString("drwxr-xr-x  23 dev  staff      736 Dec 11 10:15 ..\n")
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&lsTree, "-rw-r--r--   1 dev  staff    %5d Dec 11 10:%02d module_%02d_handler.go\n", 4200+i*317, i%60, i)
	}
	lsTree.WriteString("\nsrc/\n├── auth\n│   ├── middleware.ts\n│   ├── session_store.ts\n│   └── token_verifier.ts\n")
	lsTree.WriteString("├── proxy\n│   ├── router.ts\n│   ├── sse_parser.ts\n│   └── metrics_collector.ts\n")
	lsTree.WriteString("└── tests\n    ├── auth_middleware.test.ts\n    └── sse_parser.test.ts\n")
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&lsTree, "-rw-r--r--   1 dev  staff    %5d Dec 11 10:18 fixture_snapshot_%02d.json\n", 1800+i*120, i)
	}

	// 2) Large numbered Go source file (auth/middleware.go, ~160 lines, >5KB)
	var goSrc strings.Builder
	goSrc.WriteString("1: package auth\n")
	goSrc.WriteString("2: \n")
	goSrc.WriteString("3: import (\n")
	goSrc.WriteString("4: \t\"context\"\n")
	goSrc.WriteString("5: \t\"crypto/subtle\"\n")
	goSrc.WriteString("6: \t\"errors\"\n")
	goSrc.WriteString("7: \t\"fmt\"\n")
	goSrc.WriteString("8: \t\"net/http\"\n")
	goSrc.WriteString("9: \t\"strings\"\n")
	goSrc.WriteString("10: \t\"time\"\n")
	goSrc.WriteString("11: )\n")
	goSrc.WriteString("12: \n")
	goSrc.WriteString("13: var ErrInvalidToken = errors.New(\"invalid bearer token\")\n")
	goSrc.WriteString("14: \n")
	goSrc.WriteString("15: type SessionClaims struct {\n")
	goSrc.WriteString("16: \tSubject   string\n")
	goSrc.WriteString("17: \tExpiresAt time.Time\n")
	goSrc.WriteString("18: \tScopes    []string\n")
	goSrc.WriteString("19: }\n")
	lineNo := 20
	for fn := 0; fn < 8; fn++ {
		fmt.Fprintf(&goSrc, "%d: func validateSessionRule%d(ctx context.Context, hdr string, secret []byte, now time.Time) (*SessionClaims, error) {\n", lineNo, fn)
		lineNo++
		for body := 0; body < 15; body++ {
			fmt.Fprintf(&goSrc, "%d: \tif len(hdr) == %d && subtle.ConstantTimeCompare([]byte(hdr), secret) == 1 && !now.IsZero() {\n", lineNo, body+10)
			lineNo++
			fmt.Fprintf(&goSrc, "%d: \t\treturn &SessionClaims{Subject: fmt.Sprintf(\"user-%d-%d\", len(hdr), %d), ExpiresAt: now.Add(time.Hour)}, nil\n", lineNo, fn, body, body)
			lineNo++
			fmt.Fprintf(&goSrc, "%d: \t}\n", lineNo)
			lineNo++
		}
		fmt.Fprintf(&goSrc, "%d: \treturn nil, ErrInvalidToken\n", lineNo)
		lineNo++
		fmt.Fprintf(&goSrc, "%d: }\n", lineNo)
		lineNo++
	}

	// 3) ANSI-colored Go test output with decorative banners & repeated failures
	var ansiGoTest strings.Builder
	ansiGoTest.WriteString("========================================================================\n")
	ansiGoTest.WriteString("\x1b[36mRunning Go test suite: ./auth/...\x1b[0m\n")
	ansiGoTest.WriteString("========================================================================\n")
	for i := 0; i < 36; i++ {
		fmt.Fprintf(&ansiGoTest, "\x1b[32m=== RUN   TestMiddlewareCase_%02d\x1b[0m\n", i)
		fmt.Fprintf(&ansiGoTest, "\x1b[32m--- PASS: TestMiddlewareCase_%02d (0.01s)\x1b[0m\n", i)
	}
	for i := 0; i < 8; i++ {
		ansiGoTest.WriteString("[WARN] auth_cache: stale signing key cache fallback triggered for kid=k1\n")
	}
	ansiGoTest.WriteString("\x1b[31m=== RUN   TestMiddlewareRejectsBlankBearerToken\x1b[0m\n")
	ansiGoTest.WriteString("    middleware_test.go:118: expected HTTP 401 for whitespace bearer token, got 200\n")
	ansiGoTest.WriteString("\x1b[31m--- FAIL: TestMiddlewareRejectsBlankBearerToken (0.02s)\x1b[0m\n")
	ansiGoTest.WriteString("\x1b[31mFAIL\tgithub.com/acme/svc/auth\t0.342s\x1b[0m\n")
	ansiGoTest.WriteString("------------------------------------------------------------------------\n")

	// 4) Go build errors + runtime panic stack trace
	var goBuildStack strings.Builder
	goBuildStack.WriteString("# github.com/acme/svc/proxy\n")
	for i := 0; i < 34; i++ {
		fmt.Fprintf(&goBuildStack, "proxy/router.go:%d:18: cannot use claims (variable of type *auth.SessionClaims) as auth.SessionClaims value in struct literal\n", 40+i*3)
	}
	goBuildStack.WriteString("\npanic: runtime error: invalid memory address or nil pointer dereference\n")
	goBuildStack.WriteString("[signal SIGSEGV: segmentation violation code=0x2 addr=0x0 pc=0x104a8c920]\n\n")
	goBuildStack.WriteString("goroutine 42 [running]:\n")
	for f := 0; f < 32; f++ {
		fmt.Fprintf(&goBuildStack, "github.com/acme/svc/proxy.(*Router).HandleRequest%d(0x140001a2000, {0x10512a100, 0x140002b4000}, 0x140003c6000)\n", f)
		fmt.Fprintf(&goBuildStack, "\t/workspace/proxy/router.go:%d +0x1a4\n", 110+f*7)
	}
	goBuildStack.WriteString("exit status 2\n")

	// 5) TypeScript tsc --noEmit build errors + stack trace
	var tsBuild strings.Builder
	tsBuild.WriteString("$ npx tsc --noEmit --pretty false\n")
	for i := 0; i < 36; i++ {
		fmt.Fprintf(&tsBuild, "src/auth/middleware.ts(%d,12): error TS2345: Argument of type 'Claims | undefined' is not assignable to parameter of type 'Claims'.\n", 28+i*5)
		fmt.Fprintf(&tsBuild, "  Type 'undefined' is not assignable to type 'Claims'.\n")
	}
	tsBuild.WriteString("src/proxy/sse_parser.ts(104,7): error TS2322: Type 'string | null' is not assignable to type 'string'.\n")
	tsBuild.WriteString("\nTypeError: Cannot read properties of undefined (reading 'subject')\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&tsBuild, "    at verifyAuthHeader (/workspace/src/auth/middleware.ts:%d:21)\n", 44+i*3)
	}
	tsBuild.WriteString("Found 37 errors in 2 files.\n")

	// 6) NDJSON / JSONL structured runtime logs (90 lines)
	var ndjsonLogs strings.Builder
	for i := 0; i < 90; i++ {
		lvl := "info"
		msg := "upstream proxy request completed"
		status := 200
		if i == 29 || i == 67 {
			lvl = "error"
			msg = "token validation rejected blank bearer header"
			status = 401
		}
		fmt.Fprintf(&ndjsonLogs, `{"ts":"2026-12-11T10:21:%02d.412Z","level":%q,"service":"auth-proxy","trace_id":"tr-9f8a%04d","method":"POST","path":"/v1/chat/completions","status":%d,"latency_ms":%d,"msg":%q}`+"\n",
			i%60, lvl, i, status, 12+(i%19), msg)
	}

	// 7) Unified git diff (multi-file .go + .ts)
	var gitDiff1 strings.Builder
	gitDiff1.WriteString("diff --git a/auth/middleware.go b/auth/middleware.go\n")
	gitDiff1.WriteString("index 8a31f21..c94e01b 100644\n")
	gitDiff1.WriteString("--- a/auth/middleware.go\n")
	gitDiff1.WriteString("+++ b/auth/middleware.go\n")
	for h := 0; h < 14; h++ {
		fmt.Fprintf(&gitDiff1, "@@ -%d,9 +%d,11 @@ func validateSessionRule%d(ctx context.Context, hdr string) (*SessionClaims, error) {\n", 25+h*25, 25+h*25, h)
		gitDiff1.WriteString(" \ttrimmed := strings.TrimSpace(hdr)\n")
		gitDiff1.WriteString("-\tif hdr == \"\" {\n")
		gitDiff1.WriteString("+\tif trimmed == \"\" {\n")
		gitDiff1.WriteString("+\t\tmetrics.RejectedBlankAuthTotal.Add(1)\n")
		gitDiff1.WriteString(" \t\treturn nil, ErrInvalidToken\n")
		gitDiff1.WriteString(" \t}\n")
		gitDiff1.WriteString(" \t// Ensure expired tokens never fall back to cached session claims.\n")
	}
	gitDiff1.WriteString("diff --git a/src/auth/middleware.ts b/src/auth/middleware.ts\n")
	gitDiff1.WriteString("index 41c90a1..71d22ef 100644\n")
	gitDiff1.WriteString("--- a/src/auth/middleware.ts\n")
	gitDiff1.WriteString("+++ b/src/auth/middleware.ts\n")
	for h := 0; h < 10; h++ {
		fmt.Fprintf(&gitDiff1, "@@ -%d,7 +%d,8 @@ export function parseHeaderToken%d(raw: string): string | null {\n", 18+h*20, 18+h*20, h)
		gitDiff1.WriteString("-  if (!raw) return null;\n")
		gitDiff1.WriteString("+  const trimmed = raw.trim();\n")
		gitDiff1.WriteString("+  if (trimmed.length === 0) return null;\n")
		gitDiff1.WriteString("   return trimmed;\n")
	}

	// 8) Large pretty-printed JSON payload (diagnostic manifest / lockfile slice)
	var jsonItems []any
	for i := 0; i < 36; i++ {
		jsonItems = append(jsonItems, map[string]any{
			"id":          fmt.Sprintf("pkg-check-%02d", i),
			"module":      fmt.Sprintf("@acme/module-%02d", i),
			"status":      "verified",
			"duration_ms": 14 + i,
			"description": strings.Repeat("deterministic verification trace payload segment ", 4),
		})
	}
	rawJSONPretty, _ := json.MarshalIndent(map[string]any{
		"workspace": "babel-compiler",
		"revision":  "fda193c",
		"checks":    jsonItems,
	}, "", "  ")

	// 9) Repeated tool call #1 (exact repeat of Turn 2 Go source read)
	repeatedGoSrc := goSrc.String()

	// 10) ANSI-colored TypeScript vitest output + CR progress frames + decorative bars
	var vitestOut strings.Builder
	vitestOut.WriteString("────────────────────────────────────────────────────────────────────────\n")
	vitestOut.WriteString("\x1b[35m VITEST v2.1.4 \x1b[0m running 68 tests across 4 files\n")
	for p := 1; p <= 24; p++ {
		fmt.Fprintf(&vitestOut, "[%d/68] Running auth_middleware.test.ts...\r", p)
	}
	vitestOut.WriteString("\x1b[32m ✓ \x1b[0msrc/auth/auth_middleware.test.ts (42 tests) 142ms\n")
	for i := 0; i < 42; i++ {
		fmt.Fprintf(&vitestOut, "   \x1b[32m✓\x1b[0m validates claim boundary case #%02d with strict expiry check (%dms)\n", i, 3+i)
	}
	vitestOut.WriteString("\x1b[32m ✓ \x1b[0msrc/tests/sse_parser.test.ts (26 tests) 88ms\n")
	vitestOut.WriteString("────────────────────────────────────────────────────────────────────────\n")
	vitestOut.WriteString(" Test Files  2 passed (2)\n")
	vitestOut.WriteString("      Tests  68 passed (68)\n")
	vitestOut.WriteString("   Duration  312ms\n")

	// 11) NDJSON/JSONL error logs + consecutive repeated RETRY lines
	var retryNDJSON strings.Builder
	for i := 0; i < 20; i++ {
		retryNDJSON.WriteString("[RETRY] upstream connection reset by peer while flushing SSE frame; backing off 250ms\n")
	}
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&retryNDJSON, `{"ts":"2026-12-11T10:24:%02dZ","level":"warn","component":"sse_sampler","chunk_bytes":%d,"utf8_boundary_ok":true,"note":"buffered partial data line across chunk split"}`+"\n", i%60, 256+i*16)
	}

	// 12) Second unified git diff after final fix
	var gitDiff2 strings.Builder
	gitDiff2.WriteString("diff --git a/proxy/router.go b/proxy/router.go\n")
	gitDiff2.WriteString("index 12ab40f..98de112 100644\n")
	gitDiff2.WriteString("--- a/proxy/router.go\n")
	gitDiff2.WriteString("+++ b/proxy/router.go\n")
	for h := 0; h < 14; h++ {
		fmt.Fprintf(&gitDiff2, "@@ -%d,8 +%d,10 @@ func (r *Router) HandleRoute%d(ctx context.Context, req *Request) error {\n", 40+h*22, 40+h*22, h)
		gitDiff2.WriteString(" \tclaims, err := r.auth.Verify(ctx, req.Header.Get(\"Authorization\"))\n")
		gitDiff2.WriteString("-\treturn r.dispatch(ctx, *claims)\n")
		gitDiff2.WriteString("+\tif err != nil || claims == nil {\n")
		gitDiff2.WriteString("+\t\treturn ErrUnauthorized\n")
		gitDiff2.WriteString("+\t}\n")
		gitDiff2.WriteString("+\treturn r.dispatch(ctx, claims)\n")
	}

	// 13) Post-edit ls -la wide-aligned directory output
	var postLS strings.Builder
	postLS.WriteString("$ ls -la dist/ babel-go/\n")
	postLS.WriteString("total 3120\n")
	for i := 0; i < 34; i++ {
		fmt.Fprintf(&postLS, "-rw-r--r--   1 dev  staff   %6d Dec 11 10:27 build_artifact_%02d.js.map\n", 12000+i*512, i)
	}

	// 14) Repeated tool call #2 (updated ANSI Go test run)
	var goTestPass strings.Builder
	goTestPass.WriteString("========================================================================\n")
	goTestPass.WriteString("\x1b[36mRe-running Go test suite: ./auth/... ./proxy/...\x1b[0m\n")
	goTestPass.WriteString("========================================================================\n")
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&goTestPass, "\x1b[32m=== RUN   TestMiddlewareCase_%02d\x1b[0m\n", i)
		fmt.Fprintf(&goTestPass, "\x1b[32m--- PASS: TestMiddlewareCase_%02d (0.01s)\x1b[0m\n", i)
	}
	goTestPass.WriteString("\x1b[32mPASS\nok  \tgithub.com/acme/svc/auth\t0.289s\x1b[0m\n")
	goTestPass.WriteString("\x1b[32mok  \tgithub.com/acme/svc/proxy\t0.415s\x1b[0m\n")
	goTestPass.WriteString("------------------------------------------------------------------------\n")

	// 15) Most recent turn (keep_recent=2 protected — MUST remain 100% verbatim!)
	recentOut := "\x1b[32mPASS\x1b[0m all 42 TypeScript tests and 24 Go race tests passed in 0.71s.\n" +
		"{\n  \"go_vet\": \"ok\",\n  \"tsc\": \"ok\",\n  \"race_tests\": \"24/24 passed\"\n}"

	return []realToolTurn{
		{ID: "call_01", ToolName: "list_dir", Category: "ls_tree", Args: map[string]any{"path": ".", "depth": 2}, Output: lsTree.String()},
		{ID: "call_02", ToolName: "read_file", Category: "go_source", Args: map[string]any{"path": "auth/middleware.go", "offset": 1, "limit": 200}, Output: goSrc.String()},
		{ID: "call_03", ToolName: "run_tests", Category: "ansi_go_test", Args: map[string]any{"package": "./auth/...", "verbose": true}, Output: ansiGoTest.String()},
		{ID: "call_04", ToolName: "run_command", Category: "go_build_stack", Args: map[string]any{"command": "go build ./... && go test ./proxy/..."}, Output: goBuildStack.String()},
		{ID: "call_05", ToolName: "run_command", Category: "ts_build_stack", Args: map[string]any{"command": "npx tsc --noEmit --pretty false"}, Output: tsBuild.String()},
		{ID: "call_06", ToolName: "query_logs", Category: "ndjson_logs", Args: map[string]any{"service": "auth-proxy", "limit": 45}, Output: ndjsonLogs.String()},
		{ID: "call_07", ToolName: "git_diff", Category: "git_diff_1", Args: map[string]any{"paths": []any{"auth/middleware.go", "src/auth/middleware.ts"}}, Output: gitDiff1.String()},
		{ID: "call_08", ToolName: "read_file", Category: "json_manifest", Args: map[string]any{"path": "diagnostics/manifest.json"}, Output: string(rawJSONPretty)},
		{ID: "call_09", ToolName: "read_file", Category: "repeat_go_source", Args: map[string]any{"path": "auth/middleware.go", "offset": 1, "limit": 200}, Output: repeatedGoSrc},
		{ID: "call_10", ToolName: "run_tests", Category: "ansi_ts_cr", Args: map[string]any{"package": "src/", "verbose": true}, Output: vitestOut.String()},
		{ID: "call_11", ToolName: "query_logs", Category: "ndjson_retry", Args: map[string]any{"service": "sse_sampler", "level": "warn"}, Output: retryNDJSON.String()},
		{ID: "call_12", ToolName: "git_diff", Category: "git_diff_2", Args: map[string]any{"paths": []any{"proxy/router.go"}}, Output: gitDiff2.String()},
		{ID: "call_13", ToolName: "list_dir", Category: "ls_wide_cols", Args: map[string]any{"path": "dist/"}, Output: postLS.String()},
		{ID: "call_14", ToolName: "run_tests", Category: "repeat_go_test", Args: map[string]any{"package": "./auth/... ./proxy/...", "race": true}, Output: goTestPass.String()},
		{ID: "call_15", ToolName: "run_tests", Category: "recent_protected", Args: map[string]any{"package": "./...", "race": true}, Output: recentOut},
	}
}

func cloneMapAny(src map[string]any) map[string]any {
	return cloneProxyJSONValue(src).(map[string]any)
}

func encodeRealWorkloadTools(protocol string, defs []realToolDef) []any {
	if protocol == "gemini" {
		decls := make([]any, 0, len(defs))
		for i, d := range defs {
			schemaKey := "parametersJsonSchema"
			if i%4 == 3 {
				// Realistic mix of Gemini parametersJsonSchema and parameters.
				schemaKey = "parameters"
			}
			decls = append(decls, map[string]any{
				"name":        d.Name,
				"description": d.Description,
				schemaKey:     cloneMapAny(d.Parameters),
			})
		}
		return []any{map[string]any{"functionDeclarations": decls}}
	}
	tools := make([]any, 0, len(defs))
	for _, d := range defs {
		switch protocol {
		case "openai_chat":
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        d.Name,
					"description": d.Description,
					"parameters":  cloneMapAny(d.Parameters),
				},
			})
		case "openai_responses":
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        d.Name,
				"description": d.Description,
				"parameters":  cloneMapAny(d.Parameters),
			})
		case "anthropic":
			tools = append(tools, map[string]any{
				"name":         d.Name,
				"description":  d.Description,
				"input_schema": cloneMapAny(d.Parameters),
			})
		}
	}
	return tools
}

func buildRealWorkloadPayloadBytes(protocol, sysPrompt string, defs []realToolDef, history []realToolTurn) ([]byte, error) {
	tools := encodeRealWorkloadTools(protocol, defs)
	userTask := "Please note that you need to diagnose and fix the blank bearer token auth regression, resolve the TypeScript strict null errors in middleware, and verify both Go and TypeScript test suites pass cleanly."

	var payload map[string]any
	switch protocol {
	case "openai_chat":
		msgs := make([]any, 0, 2+len(history)*2)
		msgs = append(msgs,
			map[string]any{"role": "system", "content": sysPrompt},
			map[string]any{"role": "user", "content": userTask},
		)
		for _, h := range history {
			argsJSON, _ := json.Marshal(h.Args)
			msgs = append(msgs,
				map[string]any{
					"role": "assistant",
					"tool_calls": []any{
						map[string]any{
							"id":   h.ID,
							"type": "function",
							"function": map[string]any{
								"name":      h.ToolName,
								"arguments": string(argsJSON),
							},
						},
					},
				},
				map[string]any{
					"role":         "tool",
					"tool_call_id": h.ID,
					"content":      h.Output,
				},
			)
		}
		payload = map[string]any{
			"model":    "gpt-4o",
			"tools":    tools,
			"messages": msgs,
		}
	case "openai_responses":
		input := make([]any, 0, 1+len(history)*2)
		input = append(input, map[string]any{
			"type":    "message",
			"role":    "user",
			"content": userTask,
		})
		for _, h := range history {
			argsJSON, _ := json.Marshal(h.Args)
			input = append(input,
				map[string]any{
					"type":      "function_call",
					"call_id":   h.ID,
					"name":      h.ToolName,
					"arguments": string(argsJSON),
				},
				map[string]any{
					"type":    "function_call_output",
					"call_id": h.ID,
					"output":  h.Output,
				},
			)
		}
		payload = map[string]any{
			"model":        "gpt-5",
			"instructions": sysPrompt,
			"tools":        tools,
			"input":        input,
		}
	case "anthropic":
		msgs := make([]any, 0, 1+len(history)*2)
		msgs = append(msgs, map[string]any{"role": "user", "content": userTask})
		for _, h := range history {
			msgs = append(msgs,
				map[string]any{
					"role": "assistant",
					"content": []any{
						map[string]any{
							"type":  "tool_use",
							"id":    h.ID,
							"name":  h.ToolName,
							"input": cloneMapAny(h.Args),
						},
					},
				},
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{
							"type":        "tool_result",
							"tool_use_id": h.ID,
							"content":     h.Output,
						},
					},
				},
			)
		}
		payload = map[string]any{
			"model":      "claude-sonnet-4",
			"max_tokens": 4096,
			"system":     sysPrompt,
			"tools":      tools,
			"messages":   msgs,
		}
	case "gemini":
		contents := make([]any, 0, 1+len(history)*2)
		contents = append(contents, map[string]any{
			"role":  "user",
			"parts": []any{map[string]any{"text": userTask}},
		})
		for _, h := range history {
			contents = append(contents,
				map[string]any{
					"role": "model",
					"parts": []any{
						map[string]any{
							"functionCall": map[string]any{
								"name": h.ToolName,
								"args": cloneMapAny(h.Args),
							},
						},
					},
				},
				map[string]any{
					"role": "user",
					"parts": []any{
						map[string]any{
							"functionResponse": map[string]any{
								"name":     h.ToolName,
								"response": map[string]any{"output": h.Output},
							},
						},
					},
				},
			)
		}
		payload = map[string]any{
			"systemInstruction": map[string]any{
				"parts": []any{map[string]any{"text": sysPrompt}},
			},
			"tools":    tools,
			"contents": contents,
		}
	default:
		return nil, fmt.Errorf("unknown protocol %q", protocol)
	}
	return json.Marshal(payload)
}

func adapterForWorkloadProtocol(protocol string) (proxyProtocolAdapter, error) {
	switch protocol {
	case "openai_chat":
		return openAIProxyAdapter, nil
	case "openai_responses":
		return openAIResponsesProxyAdapter, nil
	case "anthropic":
		return anthropicProxyAdapter, nil
	case "gemini":
		return geminiProxyAdapter, nil
	default:
		return proxyProtocolAdapter{}, fmt.Errorf("unknown protocol %q", protocol)
	}
}

func extractWorkloadComponents(protocol string, payload map[string]any) (sysText string, toolsAny any, toolOutputs []string) {
	toolsAny = payload["tools"]
	switch protocol {
	case "openai_chat":
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				m, _ := raw.(map[string]any)
				switch m["role"] {
				case "system":
					sysText, _ = m["content"].(string)
				case "tool":
					out, _ := m["content"].(string)
					toolOutputs = append(toolOutputs, out)
				}
			}
		}
	case "openai_responses":
		sysText, _ = payload["instructions"].(string)
		if input, ok := payload["input"].([]any); ok {
			for _, raw := range input {
				m, _ := raw.(map[string]any)
				if m["type"] == "function_call_output" {
					out, _ := m["output"].(string)
					toolOutputs = append(toolOutputs, out)
				}
			}
		}
	case "anthropic":
		sysText, _ = payload["system"].(string)
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				m, _ := raw.(map[string]any)
				if parts, ok := m["content"].([]any); ok {
					for _, p := range parts {
						if pm, ok := p.(map[string]any); ok && pm["type"] == "tool_result" {
							out, _ := pm["content"].(string)
							toolOutputs = append(toolOutputs, out)
						}
					}
				}
			}
		}
	case "gemini":
		if sysObj, ok := payload["systemInstruction"].(map[string]any); ok {
			if parts, ok := sysObj["parts"].([]any); ok && len(parts) > 0 {
				if pm, ok := parts[0].(map[string]any); ok {
					sysText, _ = pm["text"].(string)
				}
			}
		}
		if contents, ok := payload["contents"].([]any); ok {
			for _, raw := range contents {
				m, _ := raw.(map[string]any)
				if parts, ok := m["parts"].([]any); ok {
					for _, p := range parts {
						if pm, ok := p.(map[string]any); ok {
							if fr, ok := pm["functionResponse"].(map[string]any); ok {
								if resp, ok := fr["response"].(map[string]any); ok {
									out, _ := resp["output"].(string)
									toolOutputs = append(toolOutputs, out)
								}
							}
						}
					}
				}
			}
		}
	}
	return sysText, toolsAny, toolOutputs
}

func runRealWorkloadDeterministic(protocol, distillMode string, compressToolDescs bool, encoding string, rawBefore []byte) (map[string]any, realWorkloadReport, error) {
	adapter, err := adapterForWorkloadProtocol(protocol)
	if err != nil {
		return nil, realWorkloadReport{}, err
	}
	payload, err := decodeProxyPayload(rawBefore)
	if err != nil {
		return nil, realWorkloadReport{}, err
	}

	sysBefore, toolsBefore, outsBefore := extractWorkloadComponents(protocol, payload)
	toolsBeforeRaw, _ := json.Marshal(toolsBefore)

	profile := Profile{Name: "real-workload", Model: "gpt-4o-mini", TokenEncoding: encoding}
	dialect := getDialect(defaultDialectName)
	cfg := Config{ActiveProfile: "real-workload", Profiles: map[string]Profile{"real-workload": profile}}

	var (
		blocks  []proxyTextBlock
		estOrig int
		estComp int
		logIDs  []string
	)
	adapter.collectBlocks(payload, proxyCollectOptions{
		ctx:                      context.Background(),
		skipCacheControl:         true,
		compressDeveloper:        false,
		compressToolResults:      true,
		compressToolDescriptions: compressToolDescs,
		toolResultDistill:        distillMode,
		toolResultKeepRecent:     2,
		toolResultKeepRecentSet:  true,
		tokenEncoding:            encoding,
	}, &blocks, &estOrig, &estComp)

	handledToolDescs := compressToolDescs && hasCollectedToolDescriptionBlocks(blocks)
	_, _, _, toolCompacted, toolDistilled := compileProxyBlocksWithPolicy(
		context.Background(), adapter.protocol, blocks, profile, dialect, nil, &cfg, &logIDs, &estOrig, &estComp, false, false, nil,
	)
	_, _, _, _, _ = compactUnprotectedToolSchemasDetailsWithOptions(
		adapter.protocol, payload, true, compressToolDescs && !handledToolDescs, encoding, false,
	)

	rawAfter, err := marshalProxyValue(payload)
	if err != nil {
		return nil, realWorkloadReport{}, err
	}

	sysAfter, toolsAfter, outsAfter := extractWorkloadComponents(protocol, payload)
	toolsAfterRaw, _ := json.Marshal(toolsAfter)

	rep := realWorkloadReport{
		Protocol:           protocol,
		DistillMode:        distillMode,
		CompressToolDescs:  compressToolDescs,
		RawBytesBefore:     len(rawBefore),
		RawBytesAfter:      len(rawAfter),
		SystemOrigTok:      countProxyTokens(sysBefore, encoding),
		SystemCompTok:      countProxyTokens(sysAfter, encoding),
		ToolsOrigTok:       countProxyTokens(string(toolsBeforeRaw), encoding),
		ToolsCompTok:       countProxyTokens(string(toolsAfterRaw), encoding),
		PayloadOrigTok:     countProxyTokens(string(rawBefore), encoding),
		PayloadCompTok:     countProxyTokens(string(rawAfter), encoding),
		ReportedOrigTok:    estOrig,
		ReportedCompTok:    estComp,
		ToolCompactedCount: toolCompacted,
		ToolDistilledCount: toolDistilled,
		PerTurnOrigTok:     make([]int, len(outsBefore)),
		PerTurnCompTok:     make([]int, len(outsAfter)),
		PerTurnDistilled:   make([]bool, len(outsAfter)),
	}
	for i := range outsBefore {
		oTok := countProxyTokens(outsBefore[i], encoding)
		cTok := countProxyTokens(outsAfter[i], encoding)
		rep.PerTurnOrigTok[i] = oTok
		rep.PerTurnCompTok[i] = cTok
		rep.HistoryOrigTok += oTok
		rep.HistoryCompTok += cTok
		rep.PerTurnDistilled[i] = strings.Contains(outsAfter[i], "[Babel 历史工具输出蒸馏：") ||
			strings.Contains(outsAfter[i], "_babel_omitted_items") ||
			strings.Contains(outsAfter[i], "_babel_omitted_keys") ||
			strings.Contains(outsAfter[i], "[Babel 已折叠中间")
	}
	return payload, rep, nil
}

func configureDeterministicLocalFastPolicy(t testing.TB, distillMode string, compressToolDescs bool) {
	t.Helper()
	proxyPolicyMu.Lock()
	oldDryRun := proxyDryRun
	oldValTTL := proxyValidationCacheTTL
	oldNegTTL := proxyNegativeCacheTTL
	oldWarmup := proxyAsyncWarmup
	oldSkipCache := proxySkipCacheControl
	oldCompressTools := proxyCompressToolResults
	oldCompressToolDescs := proxyCompressToolDescriptions
	oldDistill := proxyToolResultDistill
	oldMinRunes := proxyMinRunes
	oldSkipNonProse := proxySkipNonProse
	oldLocalFast := proxyLocalFastPath
	oldKeepRecent := proxyToolResultKeepRecent

	proxyDryRun = false
	proxyValidationCacheTTL = 0
	proxyNegativeCacheTTL = 0
	proxyAsyncWarmup = false
	proxySkipCacheControl = true
	proxyCompressToolResults = true
	proxyCompressToolDescriptions = compressToolDescs
	proxyToolResultDistill = distillMode
	proxyMinRunes = 150
	proxySkipNonProse = true
	proxyLocalFastPath = true
	proxyToolResultKeepRecent = 2
	proxyPolicyMu.Unlock()

	oldBreaker := compilerCB
	oldFallbackBreaker := fallbackCompilerCB
	compilerCB = newCircuitBreaker(1, time.Hour)
	compilerCB.RecordFailure()
	fallbackCompilerCB = newCircuitBreaker(1, time.Hour)
	fallbackCompilerCB.RecordFailure()

	t.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyDryRun = oldDryRun
		proxyValidationCacheTTL = oldValTTL
		proxyNegativeCacheTTL = oldNegTTL
		proxyAsyncWarmup = oldWarmup
		proxySkipCacheControl = oldSkipCache
		proxyCompressToolResults = oldCompressTools
		proxyCompressToolDescriptions = oldCompressToolDescs
		proxyToolResultDistill = oldDistill
		proxyMinRunes = oldMinRunes
		proxySkipNonProse = oldSkipNonProse
		proxyLocalFastPath = oldLocalFast
		proxyToolResultKeepRecent = oldKeepRecent
		proxyPolicyMu.Unlock()
		compilerCB = oldBreaker
		fallbackCompilerCB = oldFallbackBreaker
		resetToolResultMemoCache()
	})
}

func pctSaved(orig, comp int) float64 {
	if orig <= 0 {
		return 0
	}
	return float64(orig-comp) * 100.0 / float64(orig)
}

func TestProxyRealWorkloadSavings(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	sysPrompt := buildRealCodingAgentSystemPrompt()
	if len(sysPrompt) < 14000 || len(sysPrompt) > 18000 {
		t.Fatalf("expected ~15KB system prompt (14KB-18KB), got %d bytes", len(sysPrompt))
	}
	tools := buildRealCodingAgentToolDefinitions()
	if len(tools) != 20 {
		t.Fatalf("expected 20 tools, got %d", len(tools))
	}
	history := buildRealCodingAgentToolHistory()
	if len(history) != 15 {
		t.Fatalf("expected 15 tool_result turns, got %d", len(history))
	}

	const encoding = "o200k_base"
	protocols := []string{"openai_chat", "openai_responses", "anthropic", "gemini"}
	distillModes := []string{"off", "epoch", "aggressive"}

	t.Logf("=== Realistic Coding-Agent Workload Fixtures (encoding=%s) ===", encoding)
	t.Logf("System prompt: %d bytes (%d tokens), Tools: %d defs, Tool history: %d turns",
		len(sysPrompt), countProxyTokens(sysPrompt, encoding), len(tools), len(history))

	for _, proto := range protocols {
		rawBefore, err := buildRealWorkloadPayloadBytes(proto, sysPrompt, tools, history)
		if err != nil {
			t.Fatalf("build payload %s: %v", proto, err)
		}

		var prevHistorySaved int
		for _, mode := range distillModes {
			resetToolResultMemoCache()
			configureDeterministicLocalFastPolicy(t, mode, false)

			payloadAfter, rep, err := runRealWorkloadDeterministic(proto, mode, false, encoding, rawBefore)
			if err != nil {
				t.Fatalf("run %s/%s: %v", proto, mode, err)
			}

			_, _, outsAfter := extractWorkloadComponents(proto, payloadAfter)
			if len(outsAfter) != 15 {
				t.Fatalf("%s/%s: expected 15 tool outputs, got %d", proto, mode, len(outsAfter))
			}
			// Turn 15 (most recent turn, keep_recent=2) must stay 100% verbatim.
			if outsAfter[14] != history[14].Output {
				t.Fatalf("%s/%s: recent turn 15 was mutated", proto, mode)
			}

			// Verify epoch boundary semantics (14 eligible historical batches -> 12 distilled in epoch, 14 in aggressive, 0 in off).
			distilledFlags := 0
			for i := 0; i < 14; i++ {
				if rep.PerTurnDistilled[i] {
					distilledFlags++
				}
			}
			switch mode {
			case "off":
				if distilledFlags != 0 {
					t.Fatalf("%s/off: expected 0 distilled turns, got %d", proto, distilledFlags)
				}
			case "epoch":
				// Turn 12 & 13 (indices 12,13) are outside completed 4-batch epochs (14/4*4 = 12).
				if rep.PerTurnDistilled[12] || rep.PerTurnDistilled[13] {
					t.Fatalf("%s/epoch: turns 13-14 outside 4-batch epoch boundary must not distill", proto)
				}
				if distilledFlags < 8 {
					t.Fatalf("%s/epoch: expected >=8 distilled historical turns in first 3 epochs, got %d", proto, distilledFlags)
				}
			case "aggressive":
				if distilledFlags < 10 {
					t.Fatalf("%s/aggressive: expected >=10 distilled historical turns, got %d", proto, distilledFlags)
				}
			}

			// CI regression floors for deterministic <1ms compression.
			sysPct := pctSaved(rep.SystemOrigTok, rep.SystemCompTok)
			toolsPct := pctSaved(rep.ToolsOrigTok, rep.ToolsCompTok)
			histPct := pctSaved(rep.HistoryOrigTok, rep.HistoryCompTok)
			totalPct := pctSaved(rep.PayloadOrigTok, rep.PayloadCompTok)

			if sysPct < 4.0 {
				t.Fatalf("%s/%s: system prompt savings regressed: %.2f%% (%d -> %d)", proto, mode, sysPct, rep.SystemOrigTok, rep.SystemCompTok)
			}
			if toolsPct < 10.0 {
				t.Fatalf("%s/%s: tool schema savings regressed: %.2f%% (%d -> %d)", proto, mode, toolsPct, rep.ToolsOrigTok, rep.ToolsCompTok)
			}
			if mode == "off" && histPct < 5.0 {
				t.Fatalf("%s/off: lossless tool_result savings regressed: %.2f%% (%d -> %d)", proto, histPct, rep.HistoryOrigTok, rep.HistoryCompTok)
			}
			if mode == "epoch" && histPct < 35.0 {
				t.Fatalf("%s/epoch: distilled tool_result savings regressed: %.2f%% (%d -> %d)", proto, histPct, rep.HistoryOrigTok, rep.HistoryCompTok)
			}
			if mode == "aggressive" && histPct < 45.0 {
				t.Fatalf("%s/aggressive: distilled tool_result savings regressed: %.2f%% (%d -> %d)", proto, histPct, rep.HistoryOrigTok, rep.HistoryCompTok)
			}

			histSaved := rep.HistoryOrigTok - rep.HistoryCompTok
			if histSaved < prevHistorySaved {
				t.Fatalf("%s/%s: expected monotonic history savings >= %d, got %d", proto, mode, prevHistorySaved, histSaved)
			}
			prevHistorySaved = histSaved

			t.Logf("[%s | distill=%-10s] payload %d->%d tok (-%.2f%%) | bytes %d->%d | sys %d->%d (-%.2f%%) | tools %d->%d (-%.2f%%) | history %d->%d (-%.2f%%) | compacted=%d distilled=%d",
				proto, mode,
				rep.PayloadOrigTok, rep.PayloadCompTok, totalPct,
				rep.RawBytesBefore, rep.RawBytesAfter,
				rep.SystemOrigTok, rep.SystemCompTok, sysPct,
				rep.ToolsOrigTok, rep.ToolsCompTok, toolsPct,
				rep.HistoryOrigTok, rep.HistoryCompTok, histPct,
				rep.ToolCompactedCount, rep.ToolDistilledCount,
			)

			// Print per-turn breakdown on openai_chat to expose concrete Wave 9 optimization gaps.
			if proto == "openai_chat" {
				for i, h := range history {
					tSaved := pctSaved(rep.PerTurnOrigTok[i], rep.PerTurnCompTok[i])
					t.Logf("    turn %02d (%-16s): %4d -> %4d tok (-%5.2f%%) distilled=%v",
						i+1, h.Category, rep.PerTurnOrigTok[i], rep.PerTurnCompTok[i], tSaved, rep.PerTurnDistilled[i])
				}
			}
		}

		// Also measure compressToolDescriptions=true impact on epoch mode.
		resetToolResultMemoCache()
		configureDeterministicLocalFastPolicy(t, "epoch", true)
		_, repDescOn, err := runRealWorkloadDeterministic(proto, "epoch", true, encoding, rawBefore)
		if err != nil {
			t.Fatalf("run %s/epoch/descOn: %v", proto, err)
		}
		if repDescOn.ToolsCompTok >= repDescOn.ToolsOrigTok {
			t.Fatalf("%s/epoch/descOn: expected tool description compaction savings", proto)
		}
		t.Logf("[%s | distill=epoch+desc] payload %d->%d tok (-%.2f%%) | tools %d->%d (-%.2f%%)",
			proto,
			repDescOn.PayloadOrigTok, repDescOn.PayloadCompTok, pctSaved(repDescOn.PayloadOrigTok, repDescOn.PayloadCompTok),
			repDescOn.ToolsOrigTok, repDescOn.ToolsCompTok, pctSaved(repDescOn.ToolsOrigTok, repDescOn.ToolsCompTok),
		)
	}
}

func BenchmarkProxyRealWorkload(b *testing.B) {
	oldHome := b.TempDir()
	b.Setenv("HOME", oldHome)
	b.Setenv("USERPROFILE", oldHome)
	oldAsync := logRedactAsync.Swap(false)
	b.Cleanup(func() {
		logRedactAsync.Store(oldAsync)
		resetToolResultMemoCache()
	})

	sysPrompt := buildRealCodingAgentSystemPrompt()
	tools := buildRealCodingAgentToolDefinitions()
	history := buildRealCodingAgentToolHistory()

	profile := Profile{Name: "bench-real", Model: "gpt-4o-mini", TokenEncoding: "o200k_base"}
	dialect := getDialect(defaultDialectName)
	cfg := Config{ActiveProfile: "bench-real", Profiles: map[string]Profile{"bench-real": profile}}

	protocols := []string{"openai_chat", "openai_responses", "anthropic", "gemini"}
	distillModes := []string{"off", "epoch", "aggressive"}

	for _, proto := range protocols {
		rawBefore, err := buildRealWorkloadPayloadBytes(proto, sysPrompt, tools, history)
		if err != nil {
			b.Fatalf("build payload %s: %v", proto, err)
		}
		adapter, err := adapterForWorkloadProtocol(proto)
		if err != nil {
			b.Fatalf("adapter %s: %v", proto, err)
		}

		for _, mode := range distillModes {
			b.Run(proto+"/distill_"+mode, func(b *testing.B) {
				resetToolResultMemoCache()
				configureDeterministicLocalFastPolicy(b, mode, false)

				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					payload, decErr := decodeProxyPayload(rawBefore)
					if decErr != nil {
						b.Fatal(decErr)
					}
					var blocks []proxyTextBlock
					var estOrig, estComp int
					var logIDs []string
					adapter.collectBlocks(payload, proxyCollectOptions{
						ctx:                      context.Background(),
						skipCacheControl:         true,
						compressToolResults:      true,
						compressToolDescriptions: false,
						toolResultDistill:        mode,
						toolResultKeepRecent:     2,
						toolResultKeepRecentSet:  true,
						tokenEncoding:            profile.TokenEncoding,
					}, &blocks, &estOrig, &estComp)
					_, _, _, _, _ = compileProxyBlocksWithPolicy(
						context.Background(), adapter.protocol, blocks, profile, dialect, nil, &cfg, &logIDs, &estOrig, &estComp, false, false, nil,
					)
					_, _, _, _, _ = compactUnprotectedToolSchemasDetailsWithOptions(
						adapter.protocol, payload, true, false, profile.TokenEncoding, false,
					)
				}
			})
		}
	}

	b.Run("cold_system_prompt_15kb", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _, _, _ = localCompressDeterministic(sysPrompt, "o200k_base", nil)
		}
	})

	b.Run("cold_distill_15turn_history_epoch", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for j := 0; j < 12; j++ {
				_, _, _, _ = distillToolResultDeterministic(history[j].Output, "o200k_base", "epoch")
			}
		}
	})
}
