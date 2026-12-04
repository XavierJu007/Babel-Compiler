# Babel-Compiler

[English](README.md) | [简体中文](README.zh-CN.md)

![Babel anime girl poster](babel-go/assets/babel-poster.png)

**A small tool that compiles natural-language prompts into compact Babel notation.**

- **Compact**: One fixed mixed-language shallow-tree format uses public terminology, abbreviations and symbols to express actors, conditions and dependencies.
- **Self-explanatory**: No private codebook or extra legend; write your own domain dictionaries.
- **Verifiable**: Text token counts and semantic equivalence checks; the proxy adopts a candidate only if the current check passes and its token count is lower, otherwise it keeps the original.

## Example

> For each payment callback, verify the signature, then check that it covers order_id and amount. Allow the order to change from pending to paid only when both checks pass and its current state is pending; otherwise, do not modify the order.

```text
∀payment callback
├flow: verify signature→check{order_id, amount}⊆signed fields
├only if both checks pass∧order.state=pending: may pending→paid
└else: do not modify order
```

Illustrative, not a measured model output. Savings depend on the input, model and encoding; passing a check does not guarantee lossless compression. [Full refund SOP example (Chinese)](docs/examples/README.md).

## Quick start

Download the package for your system from **[Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest)**. Choose an asset with the suffix below, rather than GitHub's **Source code** downloads. The program includes the UI and artwork; no Go installation or extra files from this repository are needed.

| System | Package suffix |
| --- | --- |
| Windows | Intel/AMD: `windows_amd64.zip` · ARM: `windows_arm64.zip` |
| macOS | Desktop (self-signed `6wyndoIin`): `macos_arm64.dmg` (Apple Silicon) · `macos_amd64.dmg` (Intel)<br>CLI (self-signed `6wyndoIin`): `macos_arm64.tar.gz` · `macos_amd64.tar.gz` |
| Linux | x86-64: `linux_amd64.tar.gz` · ARM64: `linux_arm64.tar.gz` |

1. Extract or install the package. **Windows:** double-click `babel.exe` and keep its console window open. **macOS Desktop:** open `.dmg`, drag `Babel.app` into `Applications`, and on first launch if Gatekeeper blocks an unnotarized ad-hoc app run `xattr -cr /Applications/Babel.app` (or `./babel` for CLI after `xattr -cr ./babel`). **Linux:** open a terminal in the extracted folder and run `./babel`.
2. Babel selects an available port in `127.0.0.1:8080–8099` and tries to open your browser. If it does not, open the URL printed in the terminal.
3. Supply your own OpenAI Chat Completions-compatible model service: save its request URL, API key and model name in the model settings, then paste a prompt to compile. Create your own dictionaries in the domain library.

**Complete endpoints receive POST requests unchanged.** Host-only URLs and base URLs ending in `/v1` get `/chat/completions` appended for compatibility. Remote services require HTTPS; HTTP is allowed only on loopback. [Endpoint and validation guide (Chinese)](docs/usage/validation.md).

<details>
<summary>Build from source (developers, Go 1.22+)</summary>

```bash
git clone https://github.com/XavierJu007/Babel-Compiler.git
cd Babel-Compiler
go build -o bin/babel ./babel-go
./bin/babel
```

</details>

## CLI and API

Run these commands in the extracted folder; on Windows, use `.\babel.exe` in place of `./babel`. Check your version with `./babel -version`.

```bash
# Deterministic local lossless compression (<1ms, zero LLM calls) + JSON output
./babel -strategy local -json -f payload.json

# Inspect saved profiles (keys masked) or clear runtime cache from CLI
./babel -list-profiles
./babel -clear-cache

# Configure DeepSeek Flash no-thinking profile and probe latency
./babel -profile deepseek -base-url https://api.deepseek.com/chat/completions -api-key <KEY> -model deepseek-flash -disable-thinking -save-config -probe

# Strict-gate compile (default strategy=auto; atomic UTF-8 output via -o; fails never overwrite -o)
./babel -f prompt.md -gate -o prompt.babel.txt
./babel -gate -strategy deep "Your prompt"

# Validate an existing candidate file without re-generating
./babel -validate-candidate compiled.txt -json -f prompt.md

# One-command agent proxy wrapper (auto-reuses running :8080 or starts temporary proxy, exports *_BASE_URL, prints session ROI stats)
./babel wrap -- claude
./babel wrap -profile deepseek -upstream-gemini https://generativelanguage.googleapis.com -- gemini

# Read-only diagnostics across config, env:VAR secrets, thinking controls, caches, running proxy & optional 1-token probe
./babel doctor -probe -json

# Zero-LLM, zero-API-key pre-flight prompt analyzer (protected literal / inline JSON ratio, lossless savings, strategy, break-even turns & suggested domains)
./babel analyze -f prompt.md -encoding o200k_base
./babel analyze -glob 'prompts/**/*.md' -json
./babel -f agent.md -domains auto -gate

# Native stdio JSON-RPC 2.0 MCP Server (exposes babel_compile, babel_analyze, babel_validate, babel_proxy_status)
./babel mcp -profile deepseek -strategy auto

# Generate or install a loopback user-level background proxy unit (launchd / systemd --user / Windows Task)
./babel service print -serve 127.0.0.1:8080 -profile deepseek

# Store keys by environment variable name and optional USD/1M token pricing for ROI estimation
./babel -save-config -profile deepseek -api-key env:DEEPSEEK_API_KEY -base-url https://api.deepseek.com/chat/completions -model deepseek-flash -compiler-input-price 0.14 -compiler-output-price 0.28 -consumer-input-price 3.0 -cache-read-discount 0.9

# Batch directory compilation (atomic write on pass, -diff on stderr, shell completions)
./babel -glob 'prompts/**/*.md' -out-dir dist/prompts -gate -json
./babel -f prompt.md -diff > prompt.babel.txt
./babel -completion zsh
```

Start a fixed port with session-level CLI proxy options (profile, per-protocol upstream URLs, Dry-Run, compile budget) and inspect live proxy status / ROI ledger (stop cleanly via `POST /api/shutdown` or the Web UI button):

```bash
./babel -serve 127.0.0.1:8080 -profile deepseek \
  -upstream-openai https://api.openai.com \
  -upstream-anthropic https://api.anthropic.com \
  -upstream-gemini https://generativelanguage.googleapis.com \
  -dry-run -compile-budget 5s
./babel -proxy-status -serve 127.0.0.1:8080

curl http://127.0.0.1:8080/api/compile \
  -H 'Content-Type: application/json' \
  -d '{"text":"Your prompt","strategy":"auto","strict_gate":true}'
```

Homebrew and Scoop package manifests are also provided in [packaging/](packaging/).

## Transparent proxy

### 3-Step Setup (Start Here)

1. **Start Babel**: run `./babel` (binds `127.0.0.1:8080–8099`, or `./babel -serve 127.0.0.1:15678`).
2. **Configure two roles**: in Web "Model Settings", set your **compiler model** (cheap/fast model for compression & validation) and **upstream** (`upstream_openai` / `upstream_anthropic` / `upstream_gemini` or `upstream_url`, where your client actually sends requests; restart after saving).
3. **Point your client at Babel**: run `babel wrap -- claude` (auto-derives upstreams), or set `ANTHROPIC_BASE_URL="http://127.0.0.1:15678"` / `OPENAI_BASE_URL="http://127.0.0.1:15678/v1"`.

Full walkthrough & troubleshooting (Chinese): [Proxy Quickstart Guide](docs/usage/proxy-quickstart.md).

Set a default `upstream_url` or dedicated per-protocol upstreams (`upstream_openai`, `upstream_anthropic`, `upstream_gemini` or CLI/env overrides) in Model Settings, then point your client at the corresponding local endpoint:

| Protocol | Endpoint | Upstream authentication supplied by the caller | Behavior |
| --- | --- | --- | --- |
| OpenAI Chat | `/v1/chat/completions` | `Authorization` or `api-key` | Compresses `system`, `user`, tool descriptions, and historical `tool` outputs (`<1ms` lossless); protects `prompt_cache_key` / `prompt_cache_retention` |
| OpenAI Responses | `/v1/responses` | `Authorization` or `api-key` | Compresses `instructions`, `input`, tool descriptions, and historical `function_call_output` items |
| Anthropic | `/v1/messages` | `x-api-key` or `Authorization` | Compresses `system`, `user`, tool descriptions, and historical `tool_result` blocks; protects `cache_control` prefixes |
| Gemini | `/v1beta/models/*:generateContent` | `x-goog-api-key`, `Authorization`, or `?key=` | Compresses `systemInstruction`, `contents`, and historical `functionResponse` parts; protects `cachedContent` prefixes |
| Other endpoints | `/v1/*`, `/v1beta/*` (e.g. `/v1/models`, `/v1/embeddings`) | Same as above | Zero-parse streaming passthrough |

**Compilation uses the saved profile; final execution uses `model` from the request body.** The caller must provide the upstream key; the proxy never borrows the compiler key.

The proxy replaces only eligible text fields while preserving roles, tool schemas, query strings and client headers; model responses (including long SSE streams) pass through directly without re-translation. Tier-0.5 deterministic structural lossless compression (`<1ms`, 0 LLM cost: ANSI CSI/OSC & `\r` progress collapse, multi-line and inline JSON minification outside code fences, decorative test-banner & repeated-line folding, wide-column table compaction, XML wrapper tightening, Markdown list/table compaction, unprotected schema boilerplate pruning including empty `description`/`examples`/`$comment`/`required` and `deprecated:false` while preserving `$schema` and non-empty `$comment` with Dry-Run potential accounting, and `babel analyze`-aligned literal-heavy pre-flight short-circuit) compacts historical tool outputs (`-compress-tool-results`, configurable keep window via `-tool-result-keep` defaulting to 2 turns) and tool schemas while strictly respecting cross-section prompt cache prefix order (including Anthropic `tools -> system -> messages` breakpoints under `skip_cache_control=true`), persistent validation cache (`valcache-v1`), built-in `coding-agent` domain & server-default `auto` domain routing (`-proxy-domains` / `X-Babel-Domains`), and hint-aware chunk caching. Diagnostic headers (`X-Babel-Original-Tokens`, `X-Babel-Saved-Tokens`) and real ROI accounting track both tokens (`net_saved_tokens`, `upstream_cached_tokens`, `break_even_reached`), per-role / per-protocol bloat breakdown (`system`, `tools`, `tool_result`, `user`), and optional USD cost-weighted estimates (`net_saved_usd`, `roi_multiple`, with 1-click pricing presets, zero-LLM prompt insight bar `/api/analyze`, and toggleable line-diff preview in Web UI) on `GET /healthz`, `GET /api/logs`, `-proxy-status`, and the Web UI telemetry bar (with client-side redacted JSON/CSV session export). Supports `X-Babel-Dry-Run: true`, `X-Babel-Bypass: 1`, `X-Babel-Compile-Budget`, `X-Babel-Skip-Cache-Control`, `X-Babel-Compress-Tool-Results`, runtime cache clearing, and graceful shutdown (`POST /api/shutdown`). [Full setup and fallback rules (Chinese)](docs/usage/validation.md#4-代理使用).

### Why It Saves Money (Break-Even Economics)

Calling an LLM to compile prompts only pays off when the **compiler is far cheaper than the consumer** and **compressed prefixes are reused**:

1. **Cheap or free compiler -> Frontier consumer**: Point Babel's compiler/auditor profile at a local Ollama model (e.g. `qwen2.5:7b` at \$0 marginal cost) or a low-cost model (`gpt-4o-mini` / `deepseek-chat`), while your downstream client calls Claude Sonnet/Opus or GPT-5.
2. **Amortized over repeated agent turns**: In multi-turn coding agents and MCP workflows, long `system` prompts and `tools` schema descriptions stay identical across 10–100+ turns. Babel compiles once in the background (`async_warmup`), then hits its dual LRU generation + validation cache with ~0 ms proxy overhead on every subsequent turn.

### Try Safely with Dry-Run Mode

Not ready to rewrite live production prompts? Enable **Dry-Run 观察模式** in the Web UI proxy policy bar (or start with `BABEL_PROXY_DRY_RUN=true` / send `X-Babel-Dry-Run: true`):

- Every request forwards **100% untouched** to upstream (zero semantic risk, zero rewrite dependency).
- Babel measures in the background how many tokens and what percentage would be saved across your real workflow and surfaces a live session ROI summary in the Web UI.

### 60-Second Client Setup Recipes

1. **Claude Code (Anthropic)**: Configure `upstream_url` (e.g. `https://api.anthropic.com`) in Model Settings, then run:
   ```bash
   export ANTHROPIC_BASE_URL="http://127.0.0.1:8080"
   claude
   ```
2. **Codex CLI / OpenAI SDK**:
   ```bash
   export OPENAI_BASE_URL="http://127.0.0.1:8080/v1"
   codex
   ```
3. **Zero-Cost Local Compiler (Ollama)**: In Model Settings set BaseURL `http://127.0.0.1:11434/v1/chat/completions`, API Key `ollama`, Model `qwen2.5:7b` (and keep `upstream_url` pointed at your cloud provider).
4. **Cursor / Cline / Cherry Studio**: Set your OpenAI/Anthropic base URL to `http://127.0.0.1:8080/v1` (or `http://127.0.0.1:8080`); if a desktop/web client sends a browser `Origin` header, start Babel with `BABEL_PROXY_ALLOWED_ORIGINS="http://localhost:3000"`.
5. **One-Command Wrapper / Gemini CLI**: Run `babel wrap -- claude` / `babel wrap -- codex` / `babel wrap -- gemini` (or manually set `export GOOGLE_GEMINI_BASE_URL="http://127.0.0.1:8080"`).

### Docker Sidecar

Babel intentionally binds strictly to loopback (`127.0.0.1:8080`) so credentials and prompt traffic stay local:

```bash
docker compose up -d --build
```

See [docker-compose.yml](docker-compose.yml) for `BABEL_PROXY_DRY_RUN=true` and container sidecar (`network_mode: "service:babel"`) examples.

### Real-Model Evaluation (`babel-eval`)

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

See [eval/README.md](eval/README.md) for all flags and reporting options.

## Documentation

Guides in Chinese: [Proxy Quickstart](docs/usage/proxy-quickstart.md) · [Domain library](docs/usage/domain-library.md) · [Token counting](docs/usage/token-counting.md) · [Design](docs/design/semantic-compression.md) · [Transport security](docs/security/transparent-proxy-review.md) · [Roadmap](docs/plans/ROADMAP.md). License: [MIT](LICENSE).
