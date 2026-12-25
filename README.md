# Babel-Compiler

[English](README.md) | [简体中文](README.zh-CN.md)

![Babel anime girl poster](babel-go/assets/babel-poster.png)

**A local prompt compiler, transparent LLM proxy, and universal cross-protocol streaming gateway. It compresses redundant prompt text between your AI client and model providers, guards against runaway loops and USD budget overruns, and keeps the original whenever a check fails.**

- **Compact**: one fixed mixed-language shallow-tree format that uses public terms, abbreviations and symbols for actors, conditions and dependencies (English-dominant prompts stay in English even with incidental CJK literals).
- **Self-explanatory**: no private codebook or legend; write your own domain dictionaries.
- **Verifiable**: token counts and semantic equivalence checks. The proxy adopts a candidate only if the check passes and it is shorter.

```text
∀payment callback
├flow: verify signature→check{order_id, amount}⊆signed fields
├only if both checks pass∧order.state=pending: may pending→paid
└else: do not modify order
```

Illustrative, not a measured output; savings depend on input, model and encoding. [Full example (Chinese)](docs/examples/README.md).

## Let an AI set it up (recommended)

Send this to your AI assistant (Claude Code, Codex, ChatGPT, …). It follows **[AGENTS.md](AGENTS.md)** to install, configure, connect, and verify Babel:

```text
Read https://github.com/XavierJu007/Babel-Compiler/blob/main/AGENTS.md and follow its steps exactly to install and configure the Babel transparent proxy on this computer, then connect my Claude Code to it (replace Claude Code with the client you actually use). Do not build from source, ask me before you need information, never print my API keys, and tell me which files you changed and how to undo it.
```

With the web console open, open **「透明代理 → 60秒接入指南 → 发给 AI 帮我配」** to copy a prefilled prompt with your live port and upstream status.

## Quick start

### One-line install (recommended)

**macOS / Linux:**

```bash
curl -fsSL https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.sh | sh
```

**Windows (PowerShell 5.1+ / 7+):**

```powershell
irm https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.ps1 | iex
```

Then configure, start, and wire your coding agents in three commands:

```bash
babel init       # interactive setup (upstreams, optional compiler model, preset)
babel serve      # start the local transparent proxy + web console (127.0.0.1:8080)
babel install    # reversibly wire Claude Code (+ --statusline) / Codex / Gemini / OpenCode (+ --mcp, --target shell)
babel upgrade    # self-update to the latest release (or: babel --update)
```

### Manual download

Or download a portable package from **[Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest)** (not GitHub's "Source code"). The React 19 web console is built in; no Go or Node needed.

| System | Package |
| --- | --- |
| Windows | `windows_amd64.zip` · `windows_arm64.zip` |
| macOS | Desktop: `macos_arm64.dmg` (Apple Silicon) · `macos_amd64.dmg` (Intel, macOS 13+ native menu-bar `Babel.app` tray). CLI: `macos_*.tar.gz`. Self-signed `6wyndoIin` |
| Linux | `linux_amd64.tar.gz` · `linux_arm64.tar.gz` |

1. **Windows:** run `babel.exe serve --open` (or `babel.exe -app` to auto-open the web console; plain `babel.exe serve` prints the URL without auto-opening a browser). **macOS:** drag `Babel.app` to Applications to run the native Swift/AppKit menu-bar tray (live token savings, proxy mode & strategy preset switching, guardrail alerts `⚠ 护栏` with local acknowledgment, one-click client env copy, and managed proxy lifecycle; if Gatekeeper blocks it, run `xattr -cr /Applications/Babel.app`; CLI: `xattr -cr ./babel`, then `./babel serve --open`). **Linux:** run `./babel serve --open` (or `./babel serve` on headless terminals).
2. Open the Linear-style web console (from the `Babel.app` tray, `--open`, or the printed `http://127.0.0.1:8080` URL; collapsible `[` left rail, `Night`/`Dark`/`Light` themes, `⌘K` command palette, `?` shortcuts modal).
3. In 「设置」 (or `babel init`), configure **Role 1 (Upstream Provider Endpoints & Multi-Upstream Routes)** and **Role 2 (Compiler / Audit Model)**—an OpenAI-compatible model (or local Ollama) used only for compression and verification.

<details>
<summary>Build from source (Go 1.22+)</summary>

```bash
git clone https://github.com/XavierJu007/Babel-Compiler.git
cd Babel-Compiler
go build -o bin/babel ./babel-go
./bin/babel serve --open
```

</details>

## Transparent proxy

```text
your client → Babel (127.0.0.1:8080, compresses prompts) → your provider ("upstream")
```

Your client keeps its own API key or login; Babel forwards it unchanged across Anthropic (`/v1/messages`), OpenAI (`/v1/chat/completions`, `/v1/responses`), and Gemini (`/v1beta/`) and never borrows the compiler key.

1. **Start on a fixed port:** `./babel -serve 127.0.0.1:8080` (`babel wrap` and `babel doctor` default to 8080, read `BABEL_SERVE_ADDR`, or accept `-serve <host:port>` for custom ports). For trusted LAN or headless Linux access, run `./babel -lan` or `./babel -serve 0.0.0.0:18080` — Babel prints `http://<LAN-IP>:<port>` URLs, keeps DNS-rebinding/CSRF guards (`BABEL_ALLOWED_HOSTS`, `X-Forwarded-Proto: https`) and `X-Upstream-BaseURL` blocking active, and optionally guards `/api/*` with `BABEL_AUTH_TOKEN` (inline unlock banner stores `X-Babel-Auth-Token` in `sessionStorage` only).
2. **Set the upstream** in 「设置」(Role 1): official or relay URLs take effect immediately. All protocols (including OpenAI) require an explicit upstream—missing upstreams return HTTP 400 and never fall back to the compiler model's address. Need multiple providers or cross-protocol routing? Configure **Multi-Upstream Smart Routing, Cross-Protocol Streaming Translation & Pre-First-Byte Failover** (`babel route` or 「设置 → 多上游智能路由与故障切换」) with wildcard model rules, optional model rewrite / per-route `env:` keys, pre-first-byte failover on network errors or HTTP 429/502/503/529, and optional `target_protocol` (`""` = zero-overhead same-protocol passthrough; `openai` | `anthropic` | `gemini` via `babel route add --target-protocol ...`). Full-mesh request, non-streaming, and real-time SSE translation spans Anthropic, OpenAI Chat, Gemini, and OpenAI Responses (outbound), including heterogeneous failover, emits `X-Babel-Translated-Protocol`, and never borrows the Role-2 compiler key; provider-exclusive features (`document`/PDF, `thoughtSignature`, `computer_use`, `reasoning.encrypted_content`, etc.) fail fast with strict `*UnsupportedFeatureError` HTTP 400 instead of silently dropping data.
3. **Point your client at Babel** (see **[AGENTS.md](AGENTS.md)** for full walkthrough):

| Client | How |
| --- | --- |
| Claude Code | `babel wrap -- claude`, or `ANTHROPIC_BASE_URL=http://127.0.0.1:8080` |
| Codex CLI / OpenAI SDK | `babel wrap -- codex`, or `OPENAI_BASE_URL=http://127.0.0.1:8080/v1` |
| Gemini CLI | `babel wrap -- gemini`, or `GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8080` |
| Cline / Cherry Studio | Base URL `http://127.0.0.1:8080/v1` (Anthropic: `http://127.0.0.1:8080`) |

- **`babel wrap` & strategy presets**: `babel wrap` auto-reuses a healthy `127.0.0.1:8080` proxy (pass `-serve <host:port>`, or `--preset <local_only|instant|balanced>` / `--tool-result-distill <off|epoch|aggressive>` for isolated per-session overrides), injects loopback `NO_PROXY`, and forwards `SIGINT`. Cursor routes custom base URLs through its cloud and cannot reach `127.0.0.1`. Use local Ollama (`http://127.0.0.1:11434/v1/chat/completions`, key `ollama`, model `qwen2.5:7b`) for a free compiler model, or pick `local_only` (strictly lossless zero-LLM), `instant` (`250ms` budget), `balanced` (default), or **Dry-Run Lab** (`-dry-run` / `POST /api/dry-run/lab`, where `stop` switches to `passthrough` and `enable_compression` turns on live compression).
- **Compression engine (v2.7–v4.1)**: even without a compiler model, `<1ms` deterministic compaction runs cross-turn **file-read delta** & superseded-read collapse, **AST/structural code-skeleton distillation** (Go, TS/JS, Python, Rust, Java, C/C++, C#, SQL DDL + bulk INSERT folding, YAML, and JSON Schema/OpenAPI; preserving signatures, comments/TODOs & exact line ranges), **smart long build/test/CI log folding** (preserving head, tail, and every error/`FAIL`/stack-frame anchor ±2 lines while collapsing repetitive passing lines), **cross-turn read-only command/test/git/grep supersession** (including overlapping `git diff` hunks and repeated `tree`/`find`/`ls -R`/`rg --files`/`fd` directory listings without touching mutating commands or prompt-cache prefixes), **1-click Zombie MCP active blocking & cache-safe `monotonic` JIT MCP tool injection** (`babel mcp-filter` / `POST /api/xray/mcp-policy`, pinning `builtin` & already-called tools; strictly off in `local_only`/`passthrough`), **MCP/tool description slimming** & FastMCP/Pydantic schema pruning (OpenAI `"strict": true` safe), **`>48k` adaptive context budget** (`X-Babel-Adaptive-Budget: active`, tightening `keep_recent` & escalating distillation while honoring prompt-cache prefixes), `<system-reminder>`/`<environment_context>` XML & code-block dedup, full 2025–2026 coding-agent protocol guards (OpenAI Responses, Anthropic auto-cache, Gemini `thoughtSignature` / `functionResponse.parts`), and `epoch`/`aggressive` structural tool-output distillation across linters, tests, `git`, K8s/Terraform, JSON/NDJSON & tables. With a compiler model, **partial chunk adoption** keeps passing chunks instead of all-or-nothing rollback, **`babel prewarm`** and opt-in **`babel serve --watch-prewarm`** (`BABEL_WATCH_PREWARM=1`, off by default) eliminate Turn-1 cold passthrough, and **`babel eval --live`** runs 2-arm Original vs Compiled A/B fidelity & net USD checks.
- **100k–200k large-context hot path (v4.1)**: 5-tier body buffer pooling up to 2MB, single-pass RFC-8259 validating passthrough scanner (`~0.5ms`–`0.8ms` / `1.05 GB/s` on 100k–200k passthrough, `~1.5ms` on 100k `local_only`), and direct-stream SWAR JSON span patching.
- **Guardrails & opt-in fast-tier routing (v4.0)**: default-on warn-only **runaway-loop detection** (privacy-safe SHA-256 normalized tool-failure fingerprinting, threshold 4 in 300s) and **hourly/daily actual USD spend guardrails** (default `0`/unlimited) emit `X-Babel-Guard-Alert`, persist to `~/.babel_runtime/guardrails.json`, and support opt-in HTTP 429 hard-stop (`loop_hard_stop` / `budget_hard_stop`). Strictly default-off (`enabled: false`) **complexity-aware fast-tier model routing** uses a deterministic `<0.2ms` classifier to route short, non-tool, non-diff, non-deep-reasoning turns to a configured `fast_model` (and optional `fast_upstream_url`), emitting `X-Babel-Tier-Routed`. Manage via `babel guard <status|set|reset>`, `GET/POST /api/guardrails`, or 「设置 → 防失控护栏与复杂度自动降级」.
- **Observability, `babel top` cockpit & X-Ray**: monitor live in the zero-dependency pure-Go terminal cockpit **`babel top`** (`CGO_ENABLED=0`, loopback HMAC-verified, active sessions strip, interactive `[1/2/3]` range / `[m]` mode / `[r]` refresh / `[q]` quit), macOS `Babel.app` tray (`⚠ 护栏`), or sub-15ms **`babel statusline`** (`babel install --target claude --statusline`). Verify with `babel doctor -json` (local HMAC instance proof, auth probe, read-only `cross_protocol_routes` URL/`model_rewrite`/`env:VAR` health without printing secrets, and `guardrails` readiness + same-origin `fast_upstream_url` check), the 3-step onboarding stepper, and decoupled tests (`/api/test/upstream|compiler|proxy`). Inspect bloat via **Context Bloat X-Ray** (「节省看板 → 上下文 X-Ray 透视」 / `GET /api/xray` / `babel xray` — token composition, zombie MCP servers with 1-click blocking via `POST /api/xray/mcp-policy`, file-read hotspots & Settings 「MCP 工具过滤与按需动态注入」). 「透明代理」 and 「历史记录」 (`GET/DELETE /api/history`, 30-day redacted persistence) default to Request-Grouped view (`按请求聚合` | `按块展开`) with a unified Request Inspector (Sibling-Block Switcher, route/failover + `X-Babel-Translated-Protocol` / `X-Babel-Guard-Alert` / `X-Babel-Tier-Routed` tags, Waterfall Timeline, Token-Role Delta Bar, Policy Simulator), alongside Cost Ledger (`GET /api/ledger`, `babel ledger` / `babel stats` with CSV/JSON export & net USD ROI).
- **Session watermarks, workspace rules & redacted reports (v4.2)**:
  - **Agent Session Timeline & Context Watermark**: privacy-safe SHA-256 session aggregation tracking turn-by-turn context growth, model context-window utilization %, estimated turns remaining (`ok` / `warn` ≥70% / `critical` ≥85%), cache hit rate, and fast-tier share via `babel sessions [--range] [--json]`, `GET /api/sessions?range=1h|24h|7d`, `babel top` active sessions strip, and 「节省看板 → 会话时间线与上下文水位」.
  - **Workspace Project Compression Rules (`.babelrules.json` & `.babelignore`)**: declarative, symlink-rejected, hot-reloaded glob rules by file path, tool name, or role (`preserve` / `skip_distill` / `skeleton` / `aggressive`); manage with `babel rules <show|init|test>`, preview read-only at `GET /api/rules` and 「设置 → 项目级压缩规则」.
  - **One-Click Redacted Weekly Savings Report**: 100% secret-, username-, and raw-prompt-redacted Markdown/JSON report combining ledger ROI, top clients/models/protocols, top zombie MCPs, session watermarks, and guardrail protection via `babel report [--range 7d|24h|1h] [--format md|json] [-o file]`, `GET /api/report?range=...&format=md|json`, or 「节省看板 → 导出脱敏周报 MD」.

## Common commands

```bash
babel init                                   # interactive setup (upstreams, compiler model, preset)
babel serve 127.0.0.1:8080                   # web console + proxy on loopback (default)
babel serve --watch-prewarm                  # opt-in workspace prompt watcher (auto-refreshes compile cache; off by default)
babel serve --lan                            # trusted LAN / headless Linux server (prints LAN URLs)
babel install --target claude --statusline   # reversibly wire agents (+ Claude Code live statusLine, --mcp, --target shell)
babel top --range 24h                        # pure-Go live terminal cockpit (KPIs, sessions strip, [1/2/3]/[m]/[r]/[q]; --once)
babel sessions --range 24h                   # agent session timeline, context watermark (ok/warn/critical) & turns left (--json)
babel rules show                             # workspace .babelrules.json & .babelignore rules (show|init|test)
babel report --range 7d -o weekly.md         # 1-click redacted weekly savings report in Markdown or JSON (--format md|json)
babel guard status                           # inspect/configure runaway-loop & USD budget guardrails + opt-in fast-tier routing (set|reset)
babel route list                             # multi-upstream routing, --target-protocol streaming translation & failover (add|remove|test)
babel prewarm                                # precompile workspace prompts into persistent cache (eliminates Turn-1 cold miss)
babel eval --live -f CLAUDE.md -q '...'      # 2-arm Original vs Compiled A/B fidelity & net USD eval (Role-1 upstream key)
babel xray --range 24h                       # context token composition, zombie MCP servers & file-read hotspots (--json)
babel mcp-filter list                        # active zombie MCP blocking & cache-safe monotonic JIT injection (block|unblock|mode)
babel statusline --format claude             # sub-15ms live savings status bar for Claude Code / shell prompts (--format shell|json)
babel ledger --range 24h                     # token savings & net USD ROI (alias: babel stats; --json | --csv; offline fallback)
babel status                                 # live local daemon status, preset & update check
babel wrap -- claude                         # run a CLI client through Babel (supports --preset & --tool-result-distill)
babel doctor -json                           # read-only check (HMAC proof, auth, cross_protocol_routes & guardrails)
babel upgrade                                # self-update to the latest release (alias: babel --update)
babel daemon list                            # inspect or stop active local Babel daemons
babel -f prompt.md -gate -o out.txt          # compile a file with strict checking
babel analyze -f prompt.md                   # zero-LLM savings estimate
babel mcp -profile deepseek                  # stdio MCP server (babel://domains, babel://config/summary; babel_doctor, babel_proxy_ledger, …)
babel completion fish                        # shell completions: bash | zsh | fish | powershell
```

Full flags, HTTP API, cost math, Docker, and `babel-eval` benchmarks (including the 18-session / 116-turn real-binary coding-agent replay suite in [eval/proxy_sessions.jsonl](eval/proxy_sessions.jsonl) covering OpenAI Responses 2025–2026 tools, Claude Code XML dedup + file-read delta + FastMCP + auto-cache, AST/structural code-skeleton distillation, cross-turn read-only command/diff/dir supersession, and Gemini 2.5 signed parts / `functionResponse.parts`, plus the automated real-binary multi-turn cross-protocol SSE replay suite for `Claude Code -> OpenAI + 503 failover`, `Codex Responses -> Anthropic & Gemini`, `Gemini CLI -> OpenAI`, and HTTP 400 strict-fidelity negative controls): **[Reference](docs/usage/reference.md)**.

## Documentation

[Reference](docs/usage/reference.md) · [AGENTS.md (AI setup)](AGENTS.md) · [Release Notes & Upgrade Draft](docs/RELEASE_NOTES.md) · Chinese guides: [Proxy quickstart](docs/usage/proxy-quickstart.md) · [Validation](docs/usage/validation.md) · [Domain library](docs/usage/domain-library.md) · [Token counting](docs/usage/token-counting.md) · [Design](docs/design/semantic-compression.md) · [Transport security](docs/security/transparent-proxy-review.md) · [Roadmap](docs/plans/ROADMAP.md) · License: [MIT](LICENSE)
