# AGENTS.md — Set up the Babel transparent proxy for a user

You are an AI assistant (Claude Code, Codex, Cursor, ChatGPT, etc.). A user gave you this repository link and asked you to set up Babel on **their computer**. Follow this runbook top to bottom. Do **not** build from source, do **not** guess ports or flags, and talk to the user in **their language** (most users of this project speak Chinese).

> If you cannot run commands on the user's machine (e.g. a chat-only assistant), walk the user through the same steps one at a time and ask them to paste back each command's output.

---

## 0. What Babel is (explain this to the user in one sentence)

Babel is a local proxy that runs on the user's computer:

```text
client (Claude Code / Codex / Gemini CLI / Cline / SDK)
   → Babel on 127.0.0.1 (compresses redundant prompt text)
   → the user's original model provider, called the "upstream"
```

There are **two separate roles**. Never mix them up:

| Role | What it is | Who pays |
| --- | --- | --- |
| **Upstream** | The service the client *already* talks to (Anthropic, OpenAI, Gemini, or a relay/中转站). The client's own API key or login is forwarded to it unchanged. | Same as before |
| **Compiler model** | A cheap OpenAI-compatible Chat Completions model that Babel uses only to compress and validate text (e.g. DeepSeek, gpt-4o-mini, local Ollama). Needs its own key. | Small extra cost, or free with Ollama |

Without a compiler model Babel still works: it forwards everything and applies `<1ms` deterministic compaction (cross-turn file-read delta, AST/structural code-skeleton distillation for Go/TS/JS/Python/Rust/Java/C/C++/C#/SQL DDL + bulk INSERT folding/YAML/JSON Schema & OpenAPI, smart long build/test/CI log folding preserving head, tail, and every error/`FAIL`/stack-frame anchor ±2 lines while collapsing repetitive passing lines, cross-turn read-only command/test/git/grep supersession including overlapping `git diff` hunks and repeated `tree`/`find`/`ls -R`/`rg --files`/`fd` directory listings, old tool outputs, structure-preserving JSON-wrapped MCP/shell outputs, deterministic MCP/tool description slimming, FastMCP/Pydantic redundant `"title"` schemas, cross-turn code blocks & `<system-reminder>`/`<environment_context>` XML tags, with OpenAI `"strict": true` `"required": []`, OpenAI Responses 2025–2026 tool items, Anthropic auto-cache/full block accounting, and Gemini `thoughtSignature`/snake_case guards), without LLM rewriting. On 100k–200k token contexts, 5-tier body buffer pooling (up to 2MB), a single-pass RFC-8259 validating passthrough scanner (`~0.5ms`–`0.8ms` / `1.05 GB/s` on 100k–200k passthrough, `~1.5ms` on 100k `local_only`), and direct-stream SWAR JSON span patching keep proxy overhead low.

---

## 1. Ask the user exactly these questions (then stop asking)

1. **Which client?** Claude Code · Codex CLI · Gemini CLI · Cline / Cherry Studio / other desktop app · their own code using the OpenAI SDK.
2. **Upstream:** do they use the official service, or a relay (中转站)? If a relay, get its base URL.
   - Check first: if `ANTHROPIC_BASE_URL` / `OPENAI_BASE_URL` / `GOOGLE_GEMINI_BASE_URL` is already set in their shell, that value is probably their relay. Show it and confirm.
3. **Compiler model (optional but recommended):** request URL, model name, and API key of a cheap OpenAI-compatible model. Common choices:
   - DeepSeek: `https://api.deepseek.com/chat/completions`, model `deepseek-chat`
   - OpenAI: `https://api.openai.com/v1/chat/completions`, model `gpt-4o-mini`
   - Local Ollama (free): `http://127.0.0.1:11434/v1/chat/completions`, model `qwen2.5:7b`, key `ollama`

Official upstream base URLs:

| Protocol | Official upstream |
| --- | --- |
| Anthropic (Claude Code) | `https://api.anthropic.com` |
| OpenAI (Codex, SDKs, most desktop apps) | `https://api.openai.com/v1` |
| Gemini (Gemini CLI) | `https://generativelanguage.googleapis.com` |

---

## 2. Install the latest release (no Go / Node needed)

Do not download GitHub's "Source code" archive. Use the official one-line installer below — it resolves the latest release without hitting GitHub API rate limits, verifies `SHA256SUMS`, tests the staged binary before replacing any existing installation, and checks for `PATH` shadows.

### macOS / Linux

```bash
curl -fsSL https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.sh | sh
```

- Installs to `~/.local/bin/babel` (override with `--bin-dir <dir>` or `BABEL_BIN_DIR`; pin a release with `--version vX.Y.Z`; uninstall binary with `--uninstall`). macOS 13+ desktop users can alternatively install `Babel.app` from Releases (native Swift/AppKit menu-bar tray with live savings, mode/preset switching, guardrail alerts `⚠ 护栏` with local acknowledgment, and managed proxy lifecycle).
- If `~/.local/bin` is not on `PATH`, either use the full path `~/.local/bin/babel` in every later command, or ask the user before adding `export PATH="$HOME/.local/bin:$PATH"` to their `~/.zshrc` / `~/.bashrc`.
- To update later: run `babel upgrade` (or `babel --update`).

### Windows (PowerShell 5.1+ / 7+)

```powershell
irm https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.ps1 | iex
```

- Installs to `%LOCALAPPDATA%\Babel\babel.exe` with transactional locked-file swap, adds the directory to User `PATH`, and checks both session and persisted `Machine+User` `PATH` for shadows. Uninstall with `.\install.ps1 -Uninstall`.
- To update later: run `babel upgrade` (or `babel --update`).

---

## 3. Save the configuration (one command)

Run `babel init` (interactive wizard with automatic relay & Ollama detection) or save non-interactively from the user's **home directory**. Babel prefers a `babel.config.json` in the current folder if one exists; running from home (or passing `--config ~/.babel_config.json`) makes it use `~/.babel_config.json`, the same file the server reads.

Add only the upstream flag(s) for the user's client. Include the compiler flags if the user gave you a compiler model.

```bash
# Interactive wizard (auto-detects relays & local Ollama):
babel init

# Or non-interactive single command:
cd ~
babel -profile main \
  -base-url https://api.deepseek.com/chat/completions \
  -api-key env:DEEPSEEK_API_KEY \
  -model deepseek-chat -disable-thinking \
  -upstream-anthropic https://api.anthropic.com \
  -save-config
```

- Upstream flags: `-upstream-anthropic` (Claude Code), `-upstream-openai` (Codex / SDK / desktop apps), `-upstream-gemini` (Gemini CLI). Use the relay URL instead of the official one if the user has a relay.
- **Always set `-upstream-openai` for OpenAI-protocol clients** (or `-upstream-url` as a shared default). Babel **never** falls back to the compiler model's address; if no OpenAI upstream is configured (and no `X-Upstream-BaseURL` override is sent), OpenAI requests explicitly fail with HTTP 400.
- API key: `env:VAR_NAME` keeps the key out of the config file, but that variable must also be set wherever Babel runs. A plain key also works and is stored in `~/.babel_config.json`. Let the user choose. Never print or echo the key.
- `-save-config` only updates the flags you pass; other saved fields are kept. Saved changes apply to a running Babel immediately, no restart needed.
- Strategy presets (in 「设置」 or `POST /api/config` `strategy_preset`): `local_only` (`<1ms` strictly lossless deterministic local + tool-result compaction with `tool_result_distill=off`, `slim_tool_descriptions=false`, `adaptive_budget_tokens=0`, zero compiler LLM calls and bypasses LLM compile cache), `instant` (non-blocking `250ms` compile budget: cache/local fast path + async warmup + `auto_repair_literals` + `tool_result_distill=epoch` + MCP description slimming + `>48k` adaptive context budget), `balanced` (recommended default: local fast path + async warmup + cache reuse + prompt-cache prefix protection + partial chunk adoption + `auto_repair_literals` + `tool_result_distill=epoch` + MCP description slimming + `>48k` adaptive context budget), or `custom` (retains manual fine-grained policy). Explicit `BABEL_PROXY_*` env vars and CLI flags override saved presets; Settings displays `configured_preset`, `effective_policy`, and `override_sources`.
- Multi-upstream smart routing, cross-protocol streaming translation & pre-first-byte failover (optional): route model globs across primary + fallback relays/providers via 「设置 → 多上游智能路由与故障切换」 (with live 「模拟路由匹配」 via `POST /api/routes/test`) or `babel route <list|add|remove|test>` (supports repeatable `--fallback`, `--model-rewrite`, per-route `--api-key env:VAR`, and optional `--target-protocol openai|anthropic|gemini` with `""` = zero-overhead same-protocol passthrough). Full-mesh request, non-streaming, and real-time SSE translation covers Anthropic, OpenAI Chat, Gemini, and OpenAI Responses (outbound), including heterogeneous pre-first-byte failover on network errors or HTTP 429/502/503/529, emits `X-Babel-Translated-Protocol`, and never borrows the Role-2 compiler key; provider-exclusive features (`document`/PDF, `thoughtSignature`, `computer_use`, `reasoning.encrypted_content`, etc.) fail fast with strict `*UnsupportedFeatureError` HTTP 400 (never silently dropping data).
- Active MCP tool pruning & JIT injection (optional): block unused zombie MCP servers or enable cache-safe append-only per-session tool injection via `babel mcp-filter <list|block|unblock|mode>` (e.g. `babel mcp-filter block mcp__playwright`, `babel mcp-filter mode monotonic --max-tools 24` or `per_turn`/`off`), 「设置 → MCP 工具过滤与按需动态注入」, or 1-click block/restore in Context Bloat X-Ray (`POST /api/xray/mcp-policy`); strictly disabled in `local_only`/`passthrough`, always pins `builtin` & already-called tools, and reports `X-Babel-MCP-Filtered-Tools` / `X-Babel-MCP-Deferred-Servers`.
- Runaway-loop & USD budget guardrails + opt-in fast-tier routing (optional): default-on warn-only loop detection (privacy-safe SHA-256 normalized tool-failure fingerprinting, threshold 4 in 300s) and hourly/daily actual USD spend guardrails (default `0`/unlimited), both with opt-in HTTP 429 hard-stop (`loop_hard_stop` / `budget_hard_stop`), emit `X-Babel-Guard-Alert` and persist to `~/.babel_runtime/guardrails.json`. Complexity-aware fast-tier model routing is strictly default-off (`enabled: false`): a deterministic `<0.2ms` classifier routes short, non-tool, non-diff, non-deep-reasoning turns to a configured `fast_model` (and optional `fast_upstream_url`), emitting `X-Babel-Tier-Routed`. Manage via `babel guard <status|set|reset>` (e.g. `babel guard set --hourly-budget 5 --tier-routing on --fast-model gpt-4o-mini`), `GET/POST /api/guardrails`, or 「设置 → 防失控护栏与复杂度自动降级」.
- Workspace project compression rules (optional): add symlink-rejected, hot-reloaded `.babelrules.json` and `.babelignore` in a workspace to match file paths, tool names, or roles with actions `preserve` / `skip_distill` / `skeleton` / `aggressive`. Manage via `babel rules <show|init|test>` and preview read-only at `GET /api/rules` or 「设置 → 项目级压缩规则」.
- Optional failover for the **compiler** model: `-fallback-profile <name>` specifies a saved profile to use automatically when the primary compiler overflows, hits 429, or trips its circuit breaker.
- Optional connectivity test for the compiler model: `babel -profile main -probe`.

---

## 4. Start Babel on a fixed port

Use `127.0.0.1:8080`. `babel wrap` and `babel doctor` both default to it.

```bash
babel serve 127.0.0.1:8080
# Equivalent legacy flag: babel -serve 127.0.0.1:8080
```

Keep it running (a separate terminal window or a background process). The web console is then at `http://127.0.0.1:8080`.

- If port 8080 is taken by another program, start Babel on a custom port (e.g. `babel -serve 127.0.0.1:8081`) and pass the same `-serve 127.0.0.1:8081` to both `babel wrap -serve 127.0.0.1:8081 -- <client>` and `babel doctor -serve 127.0.0.1:8081 -json` (or export `BABEL_SERVE_ADDR=127.0.0.1:8081`).
- Opt-in workspace prompt watcher: pass `babel serve --watch-prewarm` (or `BABEL_WATCH_PREWARM=1`, strictly off by default) to watch standard workspace prompt files and refresh the persistent compile cache automatically (status exposed in `/healthz` `prewarm_watcher`).
- If the user wants **LAN access** (e.g. port `18080`) or is developing on a **headless Linux terminal** without a desktop browser, ask first and start with `babel -serve 0.0.0.0:18080` (or `babel -lan`). Babel will print ready-to-open `http://<LAN-IP>:<port>` URLs and skip launching a local desktop browser. (`BABEL_SERVE_ADDR` sets the default listen address, `BABEL_ALLOWED_HOSTS` allows custom LAN/reverse-proxy hostnames and honors `X-Forwarded-Proto: https` from loopback/private reverse proxies, `BABEL_AUTH_TOKEN` protects `/api/*` management endpoints with `Authorization: Bearer` or `X-Babel-Auth-Token` without affecting `/v1/*` or `/v1beta/*` proxy traffic — the Web UI shows an inline unlock banner on 401 and stores the token in browser `sessionStorage` only — and LAN mode blocks `X-Upstream-BaseURL` overrides unless `BABEL_ALLOW_LAN_UPSTREAM_HEADER=1`.)
- To run Babel in the background at login (ask the user first): `babel service install -serve 127.0.0.1:8080 -profile main` (or `-serve 0.0.0.0:18080` for trusted LAN; if `env:VAR` or `BABEL_AUTH_TOKEN` is used, follow the printed `launchctl setenv` / `~/.config/babel/service.env` / `setx` instructions), then run the enable command it prints. Remove later with `babel service uninstall`.

---

## 5. Point the client at Babel

The client keeps its own API key or login. Change **only** the base URL.

| Client | Babel address to use |
| --- | --- |
| Claude Code | `ANTHROPIC_BASE_URL=http://127.0.0.1:8080` |
| Codex CLI / OpenAI SDK / desktop apps (OpenAI protocol) | `OPENAI_BASE_URL=http://127.0.0.1:8080/v1` |
| Gemini CLI | `GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8080` |

### CLI clients (Claude Code, Codex, Gemini CLI)

- **Reversible auto-wiring (ask user first)**: `babel install` detects installed coding agents (`claude`, `codex`, `gemini`, `opencode`, plus `cursor --mcp` and `claude-desktop --mcp`; `shell` for `zsh`/`bash`/`fish`/`pwsh` is opt-in and requires `--target shell`), backs up any existing relay URL into `~/.babel_runtime/install-state.json` (and seeds Babel's upstream automatically), and can be reversed cleanly at any time with `babel uninstall`. Use `babel install --print-config <id>` to preview without modifying files. Add `--statusline` for Claude Code (`babel install --target claude --statusline`) to wire its live status bar to `babel statusline --format claude` (sub-15ms, always exits 0; shell prompts can use `babel statusline --format shell|json`).
- **Prewarm workspace prompts (optional)**: run `babel prewarm` (or `babel prewarm --dry-run --json` / `babel prewarm --domain code AGENTS.md CLAUDE.md`) to precompile workspace prompt files into the persistent compile cache and eliminate Turn-1 cold passthrough; for automatic refreshes on prompt edits, opt in with `babel serve --watch-prewarm` (`BABEL_WATCH_PREWARM=1`, off by default).
- **MCP server wiring (optional)**: add `--mcp` to `babel install` (e.g. `claude-desktop --mcp`, `cursor --mcp`) or launch `babel mcp -profile <name>` over stdio; exposes `resources/list` + `resources/read` (`babel://domains`, `babel://config/summary`) and tools including `babel_doctor`, `babel_proxy_ledger`, and multimodal/multi-turn `babel_preview_compaction` (`text`, `content[]`, `messages[]`).
- **Per-session wrapper (zero config edits)**: `babel wrap` sets the variables (`ANTHROPIC_BASE_URL`, `OPENAI_BASE_URL`, `GOOGLE_GEMINI_BASE_URL`, `BABEL_PROXY_URL`, plus loopback `NO_PROXY` when an outbound `HTTP_PROXY`/`HTTPS_PROXY` is present) and launches the client through the Babel instance on `127.0.0.1:8080` (automatically reusing a healthy running instance or starting an ephemeral `127.0.0.1:0` proxy, and forwarding `SIGINT` cleanly in non-TTY sessions). On custom ports, pass `-serve <host:port>` so `wrap` targets the right instance; pass `--preset <local_only|instant|balanced>` and/or `--tool-result-distill <off|epoch|aggressive>` (without `-serve`) to apply per-session policy overrides on an isolated ephemeral proxy.

```bash
babel wrap -- claude                                                  # default 127.0.0.1:8080 (or: codex / gemini)
babel wrap -serve 127.0.0.1:8081 -- claude                            # custom port
babel wrap --preset local_only --tool-result-distill epoch -- claude  # per-session policy override (isolated ephemeral proxy)
```

Permanent alternative (ask the user before writing any shell profile, and tell them which file you changed):

```bash
# macOS / Linux (zsh; use ~/.bashrc for bash)
echo 'export ANTHROPIC_BASE_URL="http://127.0.0.1:8080"' >> ~/.zshrc
```

```powershell
# Windows (new terminals pick it up)
setx ANTHROPIC_BASE_URL "http://127.0.0.1:8080"
```

### Desktop apps (Cline, Cherry Studio, …)

In the app's model / API provider settings, choose OpenAI-compatible (or Anthropic) and set the base URL to `http://127.0.0.1:8080/v1` (Anthropic: `http://127.0.0.1:8080`). Keep the API key and model name unchanged.

- **Cursor** sends custom-base-URL requests from Cursor's cloud, which cannot reach the user's `127.0.0.1`. Tell the user Cursor is not supported this way.
- If the app reports a CORS / Origin error, restart Babel with the app's origin allowed: `BABEL_PROXY_ALLOWED_ORIGINS="http://localhost:3000" babel -serve 127.0.0.1:8080`.

### Own code (OpenAI SDK)

```python
from openai import OpenAI
client = OpenAI(base_url="http://127.0.0.1:8080/v1", api_key="<the user's existing key>")
```

---

## 6. Verify

1. Run the read-only health check (pass `-serve <host:port>` if Babel runs on a custom port) and read every item, not just `ok`:

   ```bash
   babel doctor -json
   # Custom port: babel doctor -serve 127.0.0.1:8081 -json
   ```

   - `proxy` must be `pass` (Babel is running on the target port). `proxy_auth` first verifies the local HMAC instance proof (`X-Babel-Instance-Challenge` / `X-Babel-Instance-Proof` against `~/.babel_runtime/instance-*.json`) before probing `/api/config` with `BABEL_AUTH_TOKEN`, warning if `/healthz` fails instance proof, if `/api/*` returns 401, or if a non-loopback listener runs without `BABEL_AUTH_TOKEN`.
   - In `upstreams.detail`, the user's protocol must say `显式配置(<url>)` (explicitly configured). `需覆盖` means that protocol's upstream is missing—all protocols (OpenAI, Anthropic, and Gemini) require an explicit upstream and return HTTP 400 when missing (OpenAI never falls back to the compiler model's address). If it says `需覆盖`, go back to step 3. (The overall `ok` can still be `true` in this case, so always check `upstreams.detail`.)
   - `cross_protocol_routes` (read-only) checks configured route URLs, `model_rewrite`, and `env:VAR` availability without printing secrets; `guardrails` checks loop/budget/alerts/`tier_routing` readiness and verifies same-origin `fast_upstream_url`.
   - `credential` / `compiler_url` failures concern the compiler model only. Each failing item includes a `fix_cmd`.
2. Ask the user to send one normal message from the client, then run `curl -s http://127.0.0.1:8080/healthz` (replace port if customized). `metrics.requests_total` must have increased.
3. Optionally use the web console (`http://127.0.0.1:8080`; unlock with `BABEL_AUTH_TOKEN` if enabled) or MCP diagnostics to verify routing and accounting:
   - **3-step Guided Verification Onboarding Stepper & decoupled tests** (「透明代理」 / 「设置」): walks through **Step 1 Upstream check** (`POST /api/test/upstream`, verifies URL reachability and optional in-memory key without ever borrowing the compiler key) → **Step 2 Compiler probe** (`POST /api/test/compiler` / `babel -profile main -probe`, Role-2 compiler only; optional for `<1ms` local-only use) → **Step 3 Client setup & live traffic listener**, alongside **Test Proxy Chain (`POST /api/test/proxy`)** (`partial` when no upstream key is passed, `passed` only after a live upstream round-trip).
   - **「透明代理」 & Policy Simulator**: shows the live request list defaulting to **Request-Grouped** view (`按请求聚合` default + `按块展开` toggle, inline expandable child block sub-rows with `↑`/`↓`/`←`/`→`/`Enter` keyboard nav, and zero-double-counting 3-tier request summaries), telemetry-reactive 3D Lattice, Request Inspector with **In-Drawer Sibling-Block Switcher** (lazy detail fetch with diff-only skeleton), matched **upstream route, failover, protocol-translation, guardrail & tier-routing badges** (`X-Babel-Upstream-Route`, `X-Babel-Upstream-Failovers`, `X-Babel-Translated-Protocol`, `X-Babel-Guard-Alert`, `X-Babel-Tier-Routed`), **Waterfall Timeline** (`start_offset_ms`), **Token-Role Delta Bar** (`orig_tokens`/`saved_tokens`), and **"Simulate Policy in Compiler"** (`在编译台模拟策略`, opening side-by-side **Policy Compare** in 「提示词编译台」), Dry-Run Lab, and explicit **Session** (`session_roi`, exposing `received_requests` = `metrics.requests_total`, `completed_requests`, `successful_requests`, `metered_requests`, `adopted_requests`, `dry_run_requests`, and `failed_requests`) vs **Ledger** (`ledger_roi`) scope.
   - **Terminal cockpit (`babel top`), sessions, guardrails & macOS tray**: launch `babel top [--serve host:port] [--range 1h|24h|7d] [--interval 1s] [--once] [--no-color]` (zero-dependency pure-Go `CGO_ENABLED=0` cockpit, loopback HMAC-verified, interactive `[1/2/3]` range / `[m]` mode / `[r]` refresh / `[q]` quit) to monitor live KPIs, ROI, the active sessions strip, zombie MCPs, and guardrail alerts; inspect active session context growth directly with `babel sessions [--range 1h|24h|7d] [--json]`; inspect or reset guardrails with `babel guard status` / `babel guard reset --alerts-only` (`GET/POST /api/guardrails`); on macOS, `Babel.app` surfaces guardrail alerts (`⚠ 护栏`) in the menu bar with local acknowledgment.
   - **「历史记录」** (`GET /api/history`, cleared with `DELETE /api/history`): 30-day persistent redacted audit logs across restarts with the same `按请求聚合` (default) / `按块展开` toggle, inline expandable child block sub-rows (`↑`/`↓`/`←`/`→`/`Enter`), in-drawer Sibling-Block Switcher, and drill-down filters (clearing logs/history does not erase the cost ledger).
   - **「节省看板」, Session Timeline, Context Bloat X-Ray, Cost Ledger & Redacted Report**: **Session Timeline & Context Watermark** (「节省看板 → 会话时间线与上下文水位」, `GET /api/sessions?range=1h|24h|7d`, `babel sessions [--range] [--json]`, and `babel top` active sessions strip) performs privacy-safe SHA-256 session aggregation tracking turn-by-turn context growth, model context-window utilization %, estimated turns remaining (`ok` / `warn` ≥70% / `critical` ≥85%), cache hit rate, and fast-tier share; **Context Bloat X-Ray** (「节省看板 → 上下文 X-Ray 透视」, `GET /api/xray?range=1h|24h|7d`, or CLI `babel xray [--range 1h|24h|7d] [--serve host:port] [--json]` with offline snapshot fallback) breaks down context token composition, zombie MCP servers (with 1-click active block/restore via `POST /api/xray/mcp-policy` or `babel mcp-filter`), repeated file-read hotspots, and actionable reduction tips; **Cost Ledger** (`GET /api/ledger?range=1h|24h|7d`, or CLI `babel ledger` / `babel stats` with `--range 1h|24h|7d`, `--json`, `--csv`, HMAC loopback probe, and automatic offline ledger fallback) separates **actual proxy savings**, **compiler workbench text reduction**, **Dry-Run potential savings**, and **net USD ROI** (including compiler, validator, async warmup, and fallback spend, metering coverage, and legacy `savings-v1` notices), plus **CSV/JSON ledger export** and **Breakdown → History drill-down**; **One-Click Redacted Weekly Savings Report** (「节省看板 → 导出脱敏周报 MD」, `GET /api/report?range=7d|24h|1h&format=md|json`, or CLI `babel report [--range 7d|24h|1h] [--format md|json] [-o file]`) exports a 100% secret-, username-, and raw-prompt-redacted Markdown/JSON executive summary combining ledger ROI, top clients/models/protocols, top zombie MCPs, session watermarks, and guardrail protection.
   - **A/B Fidelity Eval, MCP diagnostics & replay suite** (optional): run `babel eval --file <prompt.md> [--json]` or `BABEL_EVAL_UPSTREAM_KEY=... babel eval --live --file <prompt.md> --question '...'` for 2-arm Original vs Compiled upstream fidelity & net USD comparisons (always uses a dedicated Role-1 upstream key, never borrows the compiler key); when connected via `babel mcp` / `--mcp`, call `babel_doctor`, `babel_proxy_ledger`, and multimodal/multi-turn `babel_preview_compaction` (`text`, `content[]`, `messages[]`), or read `babel://domains` and `babel://config/summary`; protocol wire-invariants are covered end-to-end by the 18-session / 116-turn real-binary coding-agent replay suite (`eval/proxy_sessions.jsonl`: OpenAI Responses 2025–2026 tools, Claude Code XML dedup + file-read delta + FastMCP + auto-cache, AST/structural code-skeleton distillation, cross-turn read-only command/diff/dir supersession, Gemini 2.5 signed parts / `functionResponse.parts`) plus the automated real-binary multi-turn cross-protocol SSE replay suite (`Claude Code -> OpenAI + 503 failover`, `Codex Responses -> Anthropic & Gemini`, `Gemini CLI -> OpenAI`, and HTTP 400 strict-fidelity negative controls).

The first request often shows 「原文透传」 (passed through unchanged). That is expected: new text is compiled in the background and compression applies once the same text repeats (system prompts and tool definitions from the 2nd request; user messages only after they recur). Text shorter than 150 characters is never compressed.

---

## 7. Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| HTTP 400 "未配置 … 上游" | Upstream for OpenAI / Anthropic / Gemini is empty (Babel never falls back to the compiler address) | Step 3 with `-upstream-openai` / `-upstream-anthropic` / `-upstream-gemini` (or `-upstream-url`) |
| HTTP 400 (`*UnsupportedFeatureError`) on translated route | Provider-exclusive feature (`document`/PDF, `thoughtSignature`, `computer_use`, `reasoning.encrypted_content`, etc.) cannot be losslessly translated across protocols | Route those requests with same-protocol passthrough (`target_protocol: ""`) or a matching upstream protocol |
| HTTP 429 (`X-Babel-Guard-Alert`) | Runaway-loop or hourly/daily USD budget hard-stop (`loop_hard_stop` / `budget_hard_stop`) triggered | Check `babel guard status` / `babel top` / `Babel.app` (`⚠ 护栏`), adjust limits with `babel guard set`, or clear with `babel guard reset --alerts-only` |
| HTTP 401 | The client sent no upstream key | Check the client's own login / key; Babel never uses the compiler key for upstream calls |
| `connection refused` | Babel not running, or wrong port | Step 4; make the port identical everywhere |
| `babel wrap` / `doctor` targets wrong port or spawns a duplicate proxy | Babel is running on a custom port (not `127.0.0.1:8080`) | Pass `-serve <host:port>` to both `babel wrap -serve <host:port> -- <client>` and `babel doctor -serve <host:port> -json` |
| CORS / Origin rejected | Desktop or web client sends an `Origin` header | `BABEL_PROXY_ALLOWED_ORIGINS="<origin>"` when starting Babel |
| Web console shows 「熔断直通 (OPEN)」 / 「熔断 OPEN」 | Compiler model keeps failing; Babel passes traffic through unchanged | Fix the compiler settings (`babel -profile main -probe`), then click 「立即恢复编译」 |
| Nothing is ever compressed | No working compiler model, `passthrough` / `dry_run` mode, or prompts are short / one-off | Check proxy mode (`active` vs `dry_run` vs `passthrough`); without a compiler model only `<1ms` local compaction runs, and LLM savings appear on repeated long prompts |

**Low-risk trial — Dry-Run Lab** (`babel -serve 127.0.0.1:8080 -dry-run`, 「透明代理 → Dry-Run 实验」, or `POST /api/dry-run/lab`):
- `start`: enters `dry_run` observation mode — requests are forwarded unchanged while Babel measures potential savings (`X-Babel-Status: dry-run-hit` / `X-Babel-Dry-Run-Saved-Tokens`).
- `stop` (结束实验 / 保持透传): ends the experiment and switches to `passthrough` mode (true transparent pass-through, zero prompt rewrites).
- `enable_compression` (启用实时压缩): ends the experiment and switches to `active` live compression mode.
- `reset`: clears experiment counters while preserving the current proxy mode.

---

## 8. Undo

- If you wired coding agents via `babel install`, run `babel uninstall` (or `babel uninstall --keep-cli` to keep the `babel` binary while restoring all backed-up relay/upstream configs and stripping Babel marker blocks).
- If you set environment variables manually, remove them: `unset ANTHROPIC_BASE_URL` (PowerShell: `Remove-Item Env:ANTHROPIC_BASE_URL` and `[Environment]::SetEnvironmentVariable("ANTHROPIC_BASE_URL", $null, "User")`), and delete any line you added to a shell profile.
- Stop Babel (`babel daemon stop all`, Ctrl+C, the power button in the web console, or `babel service uninstall`).
- The client then talks directly to its upstream again.

---

## Rules for you, the assistant

- Never read, print, log, or commit API keys. Never send them anywhere except as the user instructs.
- Ask before editing shell profiles, installing background services, or changing client settings. Report every file you changed.
- Babel defaults to loopback (`127.0.0.1`). Only enable `0.0.0.0` / `-lan` when the user asks for trusted LAN or headless-Linux remote access; never expose Babel directly to the public internet.
- Do not hand-edit `~/.babel_config.json`; use the `babel … -save-config` command.
- When done, tell the user: what you installed and where, which files you changed, how to verify (step 6), and how to undo (step 8).
