# Babel-Compiler

[English](README.md) | [简体中文](README.zh-CN.md)

![Babel anime girl poster](babel-go/assets/babel-poster.png)

**A local prompt compiler and transparent LLM proxy. It compresses redundant prompt text between your AI client and your model provider, and keeps the original whenever a check fails.**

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
babel install    # reversibly wire Claude Code / Codex / Gemini / OpenCode (+ claude-desktop --mcp, --target shell for zsh/bash/fish/pwsh)
babel upgrade    # self-update to the latest release (or: babel --update)
```

### Manual download

Or download a portable package from **[Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest)** (not GitHub's "Source code"). The React 19 web console is built in; no Go or Node needed.

| System | Package |
| --- | --- |
| Windows | `windows_amd64.zip` · `windows_arm64.zip` |
| macOS | Desktop: `macos_arm64.dmg` (Apple Silicon) · `macos_amd64.dmg` (Intel). CLI: `macos_*.tar.gz`. Self-signed `6wyndoIin` |
| Linux | `linux_amd64.tar.gz` · `linux_arm64.tar.gz` |

1. **Windows:** run `babel.exe serve --open` (or `babel.exe -app` to auto-open the web console; plain `babel.exe serve` prints the URL without auto-opening a browser). **macOS:** drag `Babel.app` to Applications; if Gatekeeper blocks it, run `xattr -cr /Applications/Babel.app` (CLI: `xattr -cr ./babel`, then run `./babel serve --open`). **Linux:** run `./babel serve --open` (or `./babel serve` on headless terminals).
2. Open the Linear-style web console (auto-opened by `Babel.app` or `--open`, or visit the printed `http://127.0.0.1:8080` URL; collapsible `[` left rail, `Night`/`Dark`/`Light` themes, `⌘K` command palette, `?` shortcuts modal).
3. In 「设置」 (or `babel init`), configure **Role 1 (Upstream Provider Endpoints)** and **Role 2 (Compiler / Audit Model)**—an OpenAI-compatible model (or local Ollama) used only for compression and verification.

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
2. **Set the upstream** in 「设置」(Role 1): official or relay URLs take effect immediately. All protocols (including OpenAI) require an explicit upstream—missing upstreams return HTTP 400 and never fall back to the compiler model's address.
3. **Point your client at Babel** (see **[AGENTS.md](AGENTS.md)** for full walkthrough):

| Client | How |
| --- | --- |
| Claude Code | `babel wrap -- claude`, or `ANTHROPIC_BASE_URL=http://127.0.0.1:8080` |
| Codex CLI / OpenAI SDK | `babel wrap -- codex`, or `OPENAI_BASE_URL=http://127.0.0.1:8080/v1` |
| Gemini CLI | `babel wrap -- gemini`, or `GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8080` |
| Cline / Cherry Studio | Base URL `http://127.0.0.1:8080/v1` (Anthropic: `http://127.0.0.1:8080`) |

- `babel wrap` auto-reuses a healthy `127.0.0.1:8080` proxy (pass `-serve <host:port>` for custom ports, or `--preset <local_only|instant|balanced>` and `--tool-result-distill <off|epoch|aggressive>` for per-session overrides on an isolated ephemeral proxy), injects loopback `NO_PROXY`, and forwards `SIGINT` cleanly. Cursor routes custom base URLs through its cloud and cannot reach `127.0.0.1`.
- Free compiler model: local Ollama (`http://127.0.0.1:11434/v1/chat/completions`, key `ollama`, model `qwen2.5:7b`), or choose a strategy preset (`local_only` / `instant` / `balanced` / `custom`)—use `local_only` for strictly lossless zero-LLM deterministic compaction, or `instant` for a non-blocking `250ms` cache/local fast path with async warmup. Use **Dry-Run Lab** (`-dry-run` or `POST /api/dry-run/lab`) to measure potential savings safely—`stop` ends the experiment into `passthrough` mode, while `enable_compression` switches to `active` live compression.
- Verify with `babel doctor -json` (or `babel doctor -serve <host:port> -json`, checking local HMAC instance proof before probing `/api/*` auth), the console's 3-step Guided Verification Onboarding Stepper, and its 3 decoupled test actions (`/api/test/upstream`, `/api/test/compiler`, `/api/test/proxy`). In the console: 「透明代理」 and 「历史记录」 (`GET/DELETE /api/history`, 30-day redacted persistence) both default to **Request-Grouped** view (`按请求聚合` | `按块展开` toggle, inline expandable child block sub-rows with `↑`/`↓`/`←`/`→`/`Enter` keyboard nav, and zero-double-counting 3-tier request summaries), opening a unified Request Inspector with **In-Drawer Sibling-Block Switcher** (lazy detail fetch with diff-only skeleton), Waterfall Timeline, Token-Role Delta Bar, and "Simulate Policy in Compiler"; 「透明代理」 also pairs a telemetry-reactive 3D Lattice, Dry-Run Lab, and separate Session vs Ledger scope; 「提示词编译台」 adds side-by-side Policy Compare mode; and 「节省看板」 + Cost Ledger (`GET /api/ledger`, CLI `babel ledger` / `babel stats`) separate actual proxy savings, compiler reduction, Dry-Run potential, and net USD ROI—with CSV/JSON export, Breakdown → History drill-down, and auth-safe weak ETag `304` polling.

The first request often passes through unchanged while compiling in the background; savings accrue once prompts repeat. Even without a compiler model, `<1ms` deterministic local compaction, cross-turn code-block & `<system-reminder>`/`<environment_context>` XML tag dedup, `$defs`/`definitions` schema GC, FastMCP/Pydantic redundant `"title"` & OpenAPI noise pruning (with OpenAI `"strict": true` `"required": []` safety), and full 2025–2026 coding-agent protocol handling—OpenAI Responses (`local_shell_call*`, `shell_call*`, `custom_tool_call*`, `apply_patch_call*`, `mcp_call`, `mcp_list_tools`), Anthropic auto-cache & full block accounting (`tool_result`, `server_tool_use`, `web_search_tool_result`, `mcp_tool_*`, `document`, `search_result`), and Gemini `thoughtSignature`/snake_case protection + `functionResponse.parts`/nested MCP compaction—shrink repeated prompts and historical tool outputs outside `keep_recent`/cache prefixes (strictly lossless under `local_only` / `tool_result_distill=off`). Enabling deterministic structural distillation (`epoch` / `aggressive`) further summarizes older tool outputs—including structure-preserving JSON-wrapped MCP/shell wrappers (never mid-sliced)—preserving head/tail context and diagnostics across grep/rg, `ruff`/`biome`/`golangci-lint`, Rust/Clippy/ESLint/`tsc`, BuildKit `RUN`, `uv`/Yarn Berry/`bun`/Gradle/Maven, pytest/go/cargo/jest/vitest, `git diff`/`status`/`log`, Terraform `plan` `(known after apply)`, `kubectl`/K8s YAML, `gh`/`curl`, Vite/Next/Rollup, tracebacks, JSON/NDJSON, and Markdown/columnar tables.

## Common commands

```bash
babel init                              # interactive setup (upstreams, compiler model, preset)
babel serve 127.0.0.1:8080              # web console + proxy on loopback (default)
babel serve --lan                       # trusted LAN / headless Linux server (prints LAN URLs)
babel install                           # reversibly wire agents (+ claude-desktop --mcp, --target shell for zsh/bash/fish/pwsh)
babel status                            # live local daemon status, preset & update check
babel ledger --range 24h                # token savings & net USD ROI (alias: babel stats; --json | --csv; HMAC probe + offline fallback)
babel upgrade                           # self-update to the latest release (alias: babel --update)
babel wrap -- claude                    # run a CLI client through Babel (supports --preset & --tool-result-distill)
babel doctor -json                      # read-only check (HMAC instance proof + auth probe)
babel daemon list                       # inspect or stop active local Babel daemons
babel -f prompt.md -gate -o out.txt     # compile a file with strict checking
babel analyze -f prompt.md              # zero-LLM savings estimate
babel mcp -profile deepseek             # stdio MCP server (babel://domains, babel://config/summary; babel_doctor, babel_proxy_ledger, multimodal/multi-turn babel_preview_compaction, …)
babel completion fish                   # shell completions: bash | zsh | fish | powershell
```

Full flags, HTTP API, cost math, Docker, and `babel-eval` benchmarks (including the 12-session / 64-turn real-binary coding-agent replay suite in [eval/proxy_sessions.jsonl](eval/proxy_sessions.jsonl) covering OpenAI Responses 2025–2026 tools, Claude Code XML dedup + FastMCP + auto-cache, and Gemini 2.5 signed parts / `functionResponse.parts`): **[Reference](docs/usage/reference.md)**.

## Documentation

[Reference](docs/usage/reference.md) · [AGENTS.md (AI setup)](AGENTS.md) · [Release Notes & Upgrade Draft](docs/RELEASE_NOTES.md) · Chinese guides: [Proxy quickstart](docs/usage/proxy-quickstart.md) · [Validation](docs/usage/validation.md) · [Domain library](docs/usage/domain-library.md) · [Token counting](docs/usage/token-counting.md) · [Design](docs/design/semantic-compression.md) · [Transport security](docs/security/transparent-proxy-review.md) · [Roadmap](docs/plans/ROADMAP.md) · License: [MIT](LICENSE)
