# Babel-Compiler

[English](README.md) | [简体中文](README.zh-CN.md)

![Babel anime girl poster](babel-go/assets/babel-poster.png)

**A local prompt compiler and transparent LLM proxy. It compresses redundant prompt text between your AI client and your model provider, and keeps the original whenever a check fails.**

- **Compact**: one fixed mixed-language shallow-tree format that uses public terms, abbreviations and symbols for actors, conditions and dependencies.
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

Send this to your AI assistant (Claude Code, Codex, Cursor, ChatGPT, …). It follows [AGENTS.md](AGENTS.md) to install, configure, connect and verify Babel:

```text
Read https://github.com/XavierJu007/Babel-Compiler/blob/main/AGENTS.md and follow its steps exactly to install and configure the Babel transparent proxy on this computer, then connect my Claude Code to it (replace Claude Code with the client you actually use). Do not build from source, ask me before you need information, never print my API keys, and tell me which files you changed and how to undo it.
```

With the web console already open, you can instead click **「复制给 AI 的配置提示词」** in 「透明代理 → 接入向导」; that prompt includes your live port and upstream status.

## Quick start

Download your package from **[Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest)** (not GitHub's "Source code"). The UI is built in; no Go or Node needed.

| System | Package |
| --- | --- |
| Windows | `windows_amd64.zip` · `windows_arm64.zip` |
| macOS | Desktop: `macos_arm64.dmg` (Apple Silicon) · `macos_amd64.dmg` (Intel). CLI: `macos_*.tar.gz`. Self-signed `6wyndoIin` |
| Linux | `linux_amd64.tar.gz` · `linux_arm64.tar.gz` |

1. **Windows:** double-click `babel.exe` and keep the window open. **macOS:** drag `Babel.app` to Applications; if Gatekeeper blocks it, run `xattr -cr /Applications/Babel.app` (CLI: `xattr -cr ./babel`). **Linux:** run `./babel`.
2. Babel opens the web console in your browser (or open the URL printed in the terminal).
3. In 「设置」, save an OpenAI-compatible model (request URL, API key, model name). This is the cheap **compiler model** used for compression and checks.

<details>
<summary>Build from source (Go 1.22+)</summary>

```bash
git clone https://github.com/XavierJu007/Babel-Compiler.git
cd Babel-Compiler
go build -o bin/babel ./babel-go
./bin/babel
```

</details>

## Transparent proxy

```text
your client → Babel (127.0.0.1:8080, compresses prompts) → your provider ("upstream")
```

Your client keeps its own API key or login; Babel forwards it unchanged and never uses the compiler model's key.

1. **Start on a fixed port:** `./babel -serve 127.0.0.1:8080` (`babel wrap` and `babel doctor` default to 8080, or read `BABEL_SERVE_ADDR`). For trusted LAN access or a headless Linux server without a desktop, run `./babel -lan` (or `./babel -serve 0.0.0.0:18080` / `./babel -serve :18080`) — Babel prints ready-to-open `http://<LAN-IP>:<port>` URLs, keeps DNS-rebinding/CSRF guards (`BABEL_ALLOWED_HOSTS`, plus `X-Forwarded-Proto: https` from a loopback/private reverse proxy) and `X-Upstream-BaseURL` blocking active, and optionally guards `/api/*` with `BABEL_AUTH_TOKEN` (the Web UI prompts inline on 401 and stores `X-Babel-Auth-Token` in `sessionStorage`).
2. **Set the upstream** in 「设置」: the Anthropic / OpenAI / Gemini address your client normally uses (official or relay). Saving takes effect immediately. OpenAI-protocol clients must set the OpenAI upstream, otherwise requests go to the compiler model's address.
3. **Point your client at Babel:**

| Client | How |
| --- | --- |
| Claude Code | `babel wrap -- claude`, or `ANTHROPIC_BASE_URL=http://127.0.0.1:8080` |
| Codex CLI / OpenAI SDK | `babel wrap -- codex`, or `OPENAI_BASE_URL=http://127.0.0.1:8080/v1` |
| Gemini CLI | `babel wrap -- gemini`, or `GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8080` |
| Cline / Cherry Studio | Base URL `http://127.0.0.1:8080/v1` (Anthropic: `http://127.0.0.1:8080`) |

- Cursor sends custom-base-URL requests from its cloud, so it cannot reach your local `127.0.0.1`.
- Free compiler model: local Ollama, `http://127.0.0.1:11434/v1/chat/completions`, key `ollama`, model `qwen2.5:7b`.
- Try it risk-free with **Dry-Run** (`-dry-run` or the toggle in 「代理策略与调试头」): requests are forwarded untouched while Babel measures what it would save.
- Check everything with `babel doctor -json`. In the web console, 「透明代理」 has the live request log and setup guide, 「历史记录」 (`GET/DELETE /api/history`) persists redacted audit history across restarts, and 「节省看板」 charts token savings over 1h / 24h / 7d.

The first request is often passed through unchanged: new text is compiled in the background and compression applies once it repeats. Saving pays off when the compiler is much cheaper than your main model and long system prompts / tool schemas repeat across agent turns (historical `tool_result` outputs also get `<1ms` lossless compaction, cross-turn duplicate elision outside `keep_recent`/cache prefixes, and optional NDJSON/stack-trace/log folding).

## Common commands

```bash
./babel -serve 127.0.0.1:8080            # web console + proxy on loopback (default)
./babel -serve 0.0.0.0:18080             # trusted LAN / headless Linux server (prints LAN URLs)
./babel -lan                             # shortcut for LAN listening on 0.0.0.0:8080–8099
./babel wrap -- claude                    # run a CLI client through Babel
./babel doctor -json                      # read-only health check (incl. BABEL_AUTH_TOKEN probe)
./babel -f prompt.md -gate -o out.txt     # compile a file with strict checking
./babel analyze -f prompt.md              # zero-LLM savings estimate
./babel mcp -profile deepseek             # MCP server (local_fast, blind, auto_repair_literals, …)
./babel -completion fish                  # shell completions: bash | zsh | fish | powershell
```

All flags, the HTTP API, per-protocol proxy behavior, cost economics, Docker and the `babel-eval` benchmarks: **[Reference](docs/usage/reference.md)**.

## Documentation

[Reference](docs/usage/reference.md) · [AGENTS.md (AI setup)](AGENTS.md) · Chinese guides: [Proxy quickstart](docs/usage/proxy-quickstart.md) · [Validation](docs/usage/validation.md) · [Domain library](docs/usage/domain-library.md) · [Token counting](docs/usage/token-counting.md) · [Design](docs/design/semantic-compression.md) · [Transport security](docs/security/transparent-proxy-review.md) · [Roadmap](docs/plans/ROADMAP.md) · License: [MIT](LICENSE)
