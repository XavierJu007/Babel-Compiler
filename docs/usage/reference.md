# Babel reference

[English](reference.md) | [简体中文](reference.zh-CN.md)

Back to the [README](../../README.md). Setup for AI assistants: [AGENTS.md](../../AGENTS.md).

**Compiler model URLs:** complete endpoints receive POST requests unchanged. Host-only URLs and base URLs ending in `/v1` get `/chat/completions` appended for compatibility. Remote services require HTTPS; HTTP is allowed only on loopback. [Endpoint and validation guide (Chinese)](validation.md).

## CLI and API

### Subcommand-first CLI (`v2.3.0`) & global flags

Run `babel` (or `./babel` / `.\babel.exe` from an extracted folder) with no arguments to print grouped help (exit `0`). Global flags can be placed before any subcommand: `--config <path>` (`BABEL_CONFIG`), `--lang <zh|en>` (`BABEL_LANG`), `--color` / `--no-color` (`NO_COLOR` / `FORCE_COLOR`), `--update`, `--version` (`-V`), and `--help` (`-h`).

```bash
# First-time setup, local proxy server, and reversible coding-agent wiring
babel init [--yes] [--preset local_only|instant|balanced|custom] [--profile main]
babel serve [127.0.0.1:8080] [--open] [--lan] [--dry-run] [--passthrough] [--preset balanced]
babel install [--target auto|all|claude,codex,gemini,opencode,shell,cursor] [--mcp] [--print-config claude]
babel uninstall [--target all] [--keep-cli]

# Runtime inspection, daemon management, config/cache CRUD, self-update & help
babel status [-serve 127.0.0.1:8080] [--json]
babel daemon [list | stop <pid|addr|all>] [--json]
babel config <show|path|set|profiles|domains> [flags]
babel cache <stats|clear> [--json]
babel upgrade [--check] [--force] [--no-refresh]      # aliases: babel update, babel --update
babel version [--json]
babel help [command]                                  # e.g. babel help serve, babel help compile
babel completion <bash|zsh|fish|powershell>
```

### Legacy-compatible single-dash flags & specialized subcommands

All legacy single-dash flags (`-serve`, `-lan`, `-app`, `-list-profiles`, `-clear-cache`, `-proxy-status`, `-completion`, `-version`, and direct compile flags) remain fully supported for backward compatibility:

```bash
# Deterministic local lossless compression (<1ms, zero LLM calls) + JSON output
./babel -strategy local -json -f payload.json

# Inspect saved profiles (keys masked) or clear runtime cache (modern equivalents: babel config profiles, babel cache clear)
./babel -list-profiles
./babel -clear-cache

# Configure DeepSeek Flash no-thinking profile (with optional -fallback-profile for overflow/429/circuit failover) and probe latency
./babel -profile deepseek -base-url https://api.deepseek.com/chat/completions -api-key <KEY> -model deepseek-flash -disable-thinking -fallback-profile backup -save-config -probe

# Strict-gate compile (default strategy=auto; atomic UTF-8 output via -o; fails never overwrite -o)
./babel -f prompt.md -gate -o prompt.babel.txt
./babel -gate -strategy deep "Your prompt"

# Validate an existing candidate file without re-generating
./babel -validate-candidate compiled.txt -json -f prompt.md

# One-command agent proxy wrapper (auto-reuses running :8080 or explicit -serve <host:port>, or starts a temporary proxy;
# exports *_BASE_URL, appends 127.0.0.1,localhost to NO_PROXY/no_proxy when HTTP(S)_PROXY is set, forwards SIGTERM without
# double-sending SIGINT, and prints session ROI stats)
./babel wrap -- claude
./babel wrap -serve 127.0.0.1:8081 -- claude
./babel wrap -profile deepseek -upstream-gemini https://generativelanguage.googleapis.com -- gemini

# Read-only diagnostics across config, env:VAR secrets, linked_profiles, thinking controls, caches, running proxy (-serve for custom ports), BABEL_AUTH_TOKEN probing/non-loopback advisory & optional 1-token probe
./babel doctor -probe -json
./babel doctor -serve 127.0.0.1:8081 -json

# Zero-LLM, zero-API-key pre-flight prompt analyzer (protected literal / inline JSON ratio, lossless savings, strategy, break-even turns & suggested domains)
./babel analyze -f prompt.md -encoding o200k_base
./babel analyze -glob 'prompts/**/*.md' -json
./babel -f agent.md -domains auto -gate

# Native stdio JSON-RPC 2.0 MCP Server (-strategy auto|local|local_fast|deep, -timeout default 60s, max 10m;
# babel_compile / babel_validate support local_fast, blind, reader_profile, audit_profile,
# auto_repair_literals, required_keywords, parallel_chunks, no_cache, disable_thinking, reasoning_effort, timeout_sec)
./babel mcp -profile deepseek -strategy auto -timeout 60s

# Generate or install a loopback or LAN user-level background proxy unit (launchd / systemd --user / Windows Task;
# prints launchctl / chmod 600 ~/.config/babel/service.env / setx guidance for env:VAR & BABEL_AUTH_TOKEN)
./babel service print -serve 127.0.0.1:8080 -profile deepseek

# Store keys by environment variable name and optional USD/1M token pricing for ROI estimation
./babel -save-config -profile deepseek -api-key env:DEEPSEEK_API_KEY -base-url https://api.deepseek.com/chat/completions -model deepseek-flash -compiler-input-price 0.14 -compiler-output-price 0.28 -consumer-input-price 3.0 -cache-read-discount 0.9

# Batch directory compilation (atomic write on pass, -diff on stderr, shell completions: bash | zsh | fish | powershell)
./babel -glob 'prompts/**/*.md' -out-dir dist/prompts -gate -json
./babel -f prompt.md -diff > prompt.babel.txt
./babel completion fish
```

Start a fixed port (or `-lan` for `0.0.0.0:8080–8099`, or `BABEL_SERVE_ADDR` for the default listen address used by the server, `doctor`, and `-proxy-status`) with session-level CLI proxy options (profile, per-protocol upstream URLs, Dry-Run, compile budget) and inspect live proxy status / ROI ledger (stop cleanly via `POST /api/shutdown` or the Web UI button):

```bash
./babel -serve 127.0.0.1:8080 -profile deepseek \
  -upstream-openai https://api.openai.com \
  -upstream-anthropic https://api.anthropic.com \
  -upstream-gemini https://generativelanguage.googleapis.com \
  -dry-run -compile-budget 5s
./babel -lan -profile deepseek                  # shortcut for 0.0.0.0:8080-8099 LAN / headless Linux access
./babel -proxy-status -serve 127.0.0.1:8080

curl http://127.0.0.1:8080/api/compile \
  -H 'Content-Type: application/json' \
  -d '{"text":"Your prompt","strategy":"auto","strict_gate":true}'
```

Homebrew and Scoop package manifests are also provided in [packaging/](../../packaging/).

## Proxy endpoints and behavior

Set a default `upstream_url` or dedicated per-protocol upstreams (`upstream_openai`, `upstream_anthropic`, `upstream_gemini` or CLI/env overrides) in Model Settings, then point your client at the corresponding local endpoint:

| Protocol | Endpoint | Upstream authentication supplied by the caller | Behavior |
| --- | --- | --- | --- |
| OpenAI Chat | `/v1/chat/completions` | `Authorization` or `api-key` | Compresses `system`, `user`, tool descriptions, and historical `tool` outputs (`<1ms` lossless); protects `prompt_cache_key` / `prompt_cache_retention` |
| OpenAI Responses | `/v1/responses` | `Authorization` or `api-key` | Compresses `instructions`, `input`, tool descriptions, and historical `function_call_output` items |
| Anthropic | `/v1/messages` | `x-api-key` or `Authorization` | Compresses `system`, `user`, tool descriptions, and historical `tool_result` blocks; protects `cache_control` prefixes |
| Gemini | `/v1beta/models/*:generateContent` | `x-goog-api-key`, `Authorization`, or `?key=` | Compresses `systemInstruction`, `contents`, `functionDeclarations` (`parameters` / `parametersJsonSchema` / `parameters_json_schema`), and historical `functionResponse` parts (`<1ms` lossless / optional distillation); protects `cachedContent` prefixes |
| Other endpoints | `/v1/*`, `/v1beta/*` (e.g. `/v1/models`, `/v1/embeddings`) | Same as above | Zero-parse streaming passthrough |

**Compilation uses the saved profile; final execution uses `model` from the request body.** The caller must provide the upstream key; the proxy never borrows the compiler key. All protocols (OpenAI, Anthropic, and Gemini) require an explicit upstream (`upstream_openai` / `upstream_anthropic` / `upstream_gemini`, `upstream_url`, or `X-Upstream-BaseURL`); missing upstreams return HTTP 400 and never fall back to the compiler model's address.

The proxy replaces only eligible text fields while preserving roles, tool schemas, query strings and client headers; model responses (including long SSE streams) pass through directly without re-translation. Tier-0.5 deterministic structural lossless compression (`<1ms`, 0 LLM cost: ANSI CSI/OSC & `\r` progress collapse, multi-line and inline JSON minification outside code fences, decorative test-banner & repeated-line folding, wide-column table compaction, XML wrapper tightening, Markdown list/table compaction, unprotected schema boilerplate pruning including empty `description`/`examples`/`$comment`/`required` and `deprecated:false` while preserving `$schema` and non-empty `$comment` with Dry-Run potential accounting, and `babel analyze`-aligned literal-heavy pre-flight short-circuit) compacts historical tool outputs (`-compress-tool-results`, configurable keep window via `-tool-result-keep` defaulting to 2 turns) and tool schemas while strictly respecting cross-section prompt cache prefix order (including Anthropic `tools -> system -> messages` breakpoints under `skip_cache_control=true`). Across all four protocols, Babel also performs deterministic `<1ms` cross-turn duplicate `tool_result` / `tool` / `function_call_output` / `functionResponse` elision strictly outside `keep_recent` and cache-protected prefixes (keeping the newest copy intact and replacing older identical copies with a compact back-reference when net savings are `>= 80` bytes and strictly fewer tokens), plus optional structural distillation (`BABEL_PROXY_TOOL_RESULT_DISTILL` / `X-Babel-Tool-Result-Distill` = `off` | `epoch` | `aggressive` or `POST /api/logs` `action="update_policy"` `tool_result_distill`) featuring line-wise NDJSON/JSONL folding (pure & embedded runs, keeping first/last, unique shapes, and errors), JS/TS & Go stack-trace folding, compiler diagnostic deduplication, and build/test log compaction. It uses persistent validation cache (`valcache-v1`), built-in `coding-agent` domain & server-default `auto` domain routing (`-proxy-domains` / `X-Babel-Domains`), and hint-aware chunk caching. Diagnostic headers (`X-Babel-Original-Tokens`, `X-Babel-Saved-Tokens`) and real ROI accounting track both tokens (`net_saved_tokens`, `upstream_cached_tokens`, `break_even_reached`), per-role / per-protocol bloat breakdown (`system`, `tools`, `tool_result`, `user`), and optional USD cost-weighted estimates (`net_saved_usd`, `roi_multiple`, with 1-click pricing presets, zero-LLM prompt insight bar `/api/analyze`, and toggleable line-diff preview in Web UI) on `GET /healthz`, `GET /api/logs`, `GET /api/ledger`, `-proxy-status`, and the Web UI telemetry bar (with explicit `session_roi` vs `ledger_roi` scopes, metering coverage, and client-side redacted JSON/CSV session export). Supports **Strategy Presets** (`local_only` / `instant` / `balanced` / `custom` via `POST /api/config` `strategy_preset`, exposing `configured_preset`, `effective_policy`, and `override_sources`), **three decoupled diagnostic test endpoints** (`POST /api/test/upstream`, `POST /api/test/compiler`, and graded `POST /api/test/proxy` returning `partial` / `passed` / `failed` / `not_tested`), **Dry-Run Lab** (`GET`/`POST /api/dry-run/lab`: `start`→`dry_run`, `stop`→`passthrough`, `enable_compression`→`active`, `reset`), `X-Babel-Dry-Run: true`, `X-Babel-Bypass: 1`, `X-Babel-Compile-Budget`, `X-Babel-Skip-Cache-Control`, `X-Babel-Compress-Tool-Results`, `X-Babel-Auto-Repair-Literals`, `X-Babel-Compress-Tool-Descriptions`, `X-Babel-Tool-Result-Distill`, runtime cache clearing, and graceful shutdown (`POST /api/shutdown`).

The Web UI provides tabs **「透明代理」**, **「节省看板」**, **「历史记录」**, **「提示词编译」**, **「领域库」**, and **「设置」** (with appearance themes `Night` (default) / `Dark` / `Light`). In **「历史记录」**, `GET /api/history` (supporting `source`, `decision`, `protocol`, `range`, `q`, `view=summary`, `page`, `page_size`, and `id`) and `DELETE /api/history` persist redacted audit records across restarts (default 30-day retention, 2000 entries, 16 MiB cap). For non-loopback/LAN and reverse-proxy security boundaries, `BABEL_ALLOWED_HOSTS` whitelists custom hostnames; when placed behind a loopback (`127.0.0.1` / `::1`) or RFC1918/ULA private reverse proxy sending `X-Forwarded-Proto: https` (or `Forwarded: proto=https`, with all hops agreeing on `https`), Babel honors HTTPS `:443` default port and `https://` same-origin `Origin` checks (spoofed headers from public, CGNAT, or link-local peers are ignored). `BABEL_AUTH_TOKEN` (when set) requires `Authorization: Bearer` or `X-Babel-Auth-Token` on all `/api/*` management endpoints without affecting `/v1/*` or `/v1beta/*` proxy traffic — the Web UI surfaces an inline **「需要管理接口凭据」** unlock banner on HTTP 401 (and **「设置 → 管理接口鉴权」**), storing the token only in browser `sessionStorage` and sending `X-Babel-Auth-Token`. LAN mode rejects `X-Upstream-BaseURL` overrides unless `BABEL_ALLOW_LAN_UPSTREAM_HEADER=1` (`BABEL_PROXY_ALLOWED_ORIGINS` applies to `/v1/` and `/v1beta/` only). [Full setup and fallback rules (Chinese)](validation.md#4-代理使用).

## Why It Saves Money (Break-Even Economics)

Calling an LLM to compile prompts only pays off when the **compiler is far cheaper than the consumer** and **compressed prefixes are reused**:

1. **Cheap or free compiler -> Frontier consumer**: Point Babel's compiler/auditor profile at a local Ollama model (e.g. `qwen2.5:7b` at \$0 marginal cost) or a low-cost model (`gpt-4o-mini` / `deepseek-chat`), while your downstream client calls Claude Sonnet/Opus or GPT-5.
2. **Amortized over repeated agent turns**: In multi-turn coding agents and MCP workflows, long `system` prompts and `tools` schema descriptions stay identical across 10–100+ turns. Babel compiles once in the background (`async_warmup`), then hits its dual LRU generation + validation cache with ~0 ms proxy overhead on every subsequent turn.

## Docker Deployment

The container listens on `0.0.0.0:8080` internally, while [docker-compose.yml](../../docker-compose.yml) binds the host port to loopback (`127.0.0.1:8080:8080`) by default so credentials and prompt traffic stay local across Linux, macOS, and Windows:

```bash
docker compose up -d --build
```

For trusted LAN or headless Linux access, switch the Compose port mapping to `"0.0.0.0:18080:8080"` (or run natively with `./babel -serve 0.0.0.0:18080`, `./babel -lan`, or `BABEL_SERVE_ADDR`). See [docker-compose.yml](../../docker-compose.yml) for `BABEL_ALLOWED_HOSTS`, `BABEL_AUTH_TOKEN`, `BABEL_PROXY_DRY_RUN=true`, and container sidecar (`network_mode: "service:babel"`) examples.

## Real-Model Evaluation (`babel-eval`)

Once your Babel server is running with a saved profile, measure real compression, validation pass rates, and P50/P95/`<= 2000ms` latency SLA metrics on the bundled cases or your own JSONL cases:

```bash
go run ./cmd/babel-eval --live pipeline \
  --endpoint http://127.0.0.1:8080 \
  --profile default \
  --strategy auto \
  --limit 10 --max-requests 20 \
  --output eval/results/live.jsonl
go run ./cmd/babel-eval report eval/results/live.jsonl -output eval/results/live.html

# Measure downstream answer parity (baseline vs. compiled system prompt) offline or live (16 cases, concurrent):
go run ./cmd/babel-eval parity
go run ./cmd/babel-eval parity --live \
  --endpoint http://127.0.0.1:8080 --profile default \
  --consumer-endpoint https://api.openai.com --consumer-model gpt-4o-mini \
  --consumer-key-env OPENAI_API_KEY --concurrency 4 --limit 16 --max-requests 48 \
  --output eval/results/parity.jsonl
go run ./cmd/babel-eval report eval/results/parity.jsonl -output eval/results/parity.html

# Replay multi-turn OpenAI & Anthropic agent sessions (26 turns) through the proxy with cache-prefix checks:
go run ./cmd/babel-eval proxy-replay
go run ./cmd/babel-eval proxy-replay --live --mock-upstream \
  --endpoint http://127.0.0.1:8080 --max-requests 30 --consumer-input-price 3.0 \
  --output eval/results/proxy-replay.jsonl
```

See [eval/README.md](../../eval/README.md) for all flags and reporting options.
