# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Users

- **Confirmed primary users**: Engineers, AI coding agent users (Claude Code, Codex CLI, Gemini CLI, Cline, Cherry Studio), and SDK developers running local AI tooling or self-hosted gateways who want to reduce repeated prompt token consumption without changing client API keys or workflows.
- **Inferred UI audience & operating scene (autonomous `/swarm` inference)**: Technical operators working at desktop workstations (often dark-ambient or multi-monitor terminal/IDE setups, plus occasional daylight laptop checks or headless Linux LAN access) who inspect live proxy traffic, verify semantic compression safety, configure upstream/compiler profiles, and audit token ROI.

## Product Purpose

Babel Compiler is a local prompt compiler and transparent LLM proxy written in Go (`babel-go`). It sits at `127.0.0.1` (or an explicit trusted LAN bind) between AI clients and upstream model providers, compressing redundant prompt prose into a compact, self-explanatory, mixed-language shallow-tree DSL while strictly preserving code literals, JSON schemas, identifiers, and numeric constraints—and automatically falling back to the original prompt whenever verification fails or compressed output is not shorter.

## Positioning

- **Transparent multi-protocol proxy + verifiable safety gate**: Unlike lossy prompt trimmers or hosted cloud wrappers, Babel forwards the client's own API key/login unchanged across Anthropic (`/v1/messages`), OpenAI Chat (`/v1/chat/completions`), OpenAI Responses (`/v1/responses`), and Gemini (`/v1beta/`), applies `<1ms` strictly lossless deterministic compaction and cross-turn exact duplicate elision (`local_only` / `tool_result_distill=off`) with optional lossy structural distillation (`epoch` / `aggressive`) for older historical tool outputs, and validates LLM-compiled candidates via local structural guards plus `compare` or isolated `blind` reader-comparator verification before adoption.
- **Explicit separation of Upstream vs. Compiler Model**: Clients pay and authenticate against their chosen upstream provider or relay; all protocols (OpenAI, Anthropic, Gemini) require an explicit upstream endpoint (`upstream_openai` / `upstream_anthropic` / `upstream_gemini`, `upstream_url`, or `X-Upstream-BaseURL`) and return HTTP 400 when missing (OpenAI never falls back to the compiler model's address). A separate low-cost OpenAI-compatible compiler model (or local Ollama) handles background compilation and semantic auditing, with automatic `fallback_profile` failover and circuit breaking.

## Operating Context

- **Embedded Web Console (`babel-go/ui/dist`, built from `web/`)**: Served locally by the Go binary under strict CSP (`script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'`), supporting optional `BABEL_AUTH_TOKEN` session unlock (`X-Babel-Auth-Token` in `sessionStorage`), auth-safe weak ETag `304 Not Modified` polling cache (`apiClient` + Go `writeJSONWithWeakETag` with `Vary: Authorization`, cleared on auth token changes) for `/api/logs`, `/api/history`, `/api/savings`, and `/api/ledger`, and zero external network/CDN dependencies.
- **CLI & Agent Ecosystem**: Subcommand-first v2.3.0 CLI with global flags (`--config`, `--lang`, `--color`, `--no-color`) covering `babel init`, `babel serve`, `babel install` / `babel uninstall`, `babel status`, `babel upgrade` (`--update`), `babel daemon`, `babel config`, `babel cache`, `babel version`, `babel help`, `babel completion`, plus `babel wrap [-serve <host:port>] -- <client>` (auto-reuses healthy `127.0.0.1:8080` or explicit `-serve` target, injects loopback `NO_PROXY`, forwards non-TTY `SIGINT`), `babel doctor [-serve <host:port>] -json` (HMAC instance proof check before `/api/*` auth probe), `babel analyze`, `babel mcp`, `babel service install`, full legacy single-dash flag compatibility, and `AGENTS.md` AI-assisted setup prompts.
- **Six operational surfaces** (route-level `React.lazy`, navigated via collapsible `[` left rail: `透明代理`, `节省看板`, `历史记录`, `提示词编译`, `领域库`, `设置`; `Night`/`Dark`/`Light` themes + Low-Power Mode):
  1. **Transparent Proxy (`ProxyPage`)**: Adaptive onboarding vs compact live console, Live 3-Step Proxy Pipeline (`Client → Babel Proxy → Upstream`), on-demand 3D semantic lattice (defaults to static low-power SVG; Three.js lazy-loaded only on explicit opt-in with zero `modulepreload` in `index.html`), Dry-Run Lab (`POST /api/dry-run/lab`: `active` / `dry_run` / `passthrough` modes separating `stop`→passthrough from `enable_compression`→active), 3 decoupled diagnostic tests (`/api/test/upstream`, `/api/test/compiler`, `/api/test/proxy` with graded `partial` / `passed` / `failed` / `not_tested`), unified `RequestInspectorDrawer` with measured per-stage `StageObservation` traces, circuit breaker & `persistence_health` status, explicit **Session** (`session_roi`) vs **Ledger** (`ledger_roi`) ROI scope, and dynamic custom-port 60-second onboarding (`发给 AI 帮我配`).
  2. **Savings Insights (`InsightsPage`)**: Persistent Cost Ledger (`/api/ledger`, `/api/savings`) with `queryKey`-guarded `1h` / `24h` / `7d` switching, strictly separating **actual proxy savings**, **compiler workbench text reduction**, **Dry-Run potential savings**, and **net USD cost waterfall** (including sync compile, async warmup, fallback, validator, and reader spend priced from actual model/profile snapshots), plus metering coverage (`metering_coverage_pct`, unmetered bypass/oversize counts, `contains_legacy_v1_data` notices) and `MeteringQuality` attribution.
  3. **Audit History (`HistoryPage`)**: 30-day persistent redacted audit logs (`/api/history`) with independent server-side protocol/source/decision/range filters and side-by-side diffs (separate from the cost ledger).
  4. **IDE Compiler (`CompilerPage`, `<h1>` 「提示词编译台」)**: Standalone prompt compiler workbench with zero-LLM pre-flight analysis (`/api/analyze`), in-memory draft & SSE streaming preservation across tab switches (`/api/compile/stream`), domain packs, and structural/semantic validation inspection.
  5. **Domain Library (`DomainsPage`, `<h1>` 「领域词典库」)**: Built-in, global (`~/.babel_domains`), and workspace (`domains/`) domain pack CRUD and hot-reload (`/api/domains`).
  6. **Settings (`SettingsPage`, `<h1>` 「方案与上游设置」)**: Progressive-disclosure modular sections with explicit **Role 1 (Upstream Provider Endpoints)** vs **Role 2 (Compiler / Audit Model)** separation, 4 Strategy Presets (`local_only` / `instant` / `balanced` / `custom`) with effective policy transparency (`configured_preset`, `effective_policy`, `override_sources`), 3 decoupled test actions (`/api/test/upstream`, `/api/test/compiler`, `/api/test/proxy`), profile management (`/api/config`), linked `audit_profile`/`reader_profile`/`fallback_profile` routing, pricing ROI rates, cache clearing, and `BABEL_AUTH_TOKEN` session controls.

## Capabilities and Constraints

- **Protocols**: Anthropic Messages, OpenAI Chat Completions, OpenAI Responses, and Google Gemini `generateContent` / `streamGenerateContent`.
- **Verification, `<1ms` Lossless Compaction & Optional Structural Distillation**: `compare` and isolated `blind` verification (`semantic-gate-v2` / `semantic-blind-v1`), `<1ms` strictly lossless deterministic compaction and cross-turn exact duplicate elision (`local_only` / `tool_result_distill=off`), plus optional lossy `<1ms` structural `tool_result` distillation (`epoch` / `aggressive`, preserving head/tail context and diagnostics across grep/rg, Rust/Clippy, ESLint/tsc, pytest/go test/cargo test/jest/vitest, `git diff`, Python/JS/Go tracebacks, JSON arrays & NDJSON, Markdown & columnar tables).
- **Strict CSP & Bundle Efficiency**: Zero external font/script/style CDN requests; all UI assets bundle locally into `babel-go/ui/dist`, with route-level code splitting and on-demand Three.js loading stripped from `index.html` `modulepreload` (`web/vite.config.ts`).
- **Redaction & Security**: Never expose plaintext API keys in API responses or diagnostic exports; enforce client-side `redactDiagnosticText` on diagnostic snippets and suppress noisy console errors on expected `401` auth challenges.
- **UI Architecture Constraint (autonomous `/swarm` directive)**: Sharp architectural geometry (`4px`/`6px` corners, 1px hairlines, square indicator dots, underline tab rails, tabular numerals); zero rounded pill/capsule clutter. Three themes: `night` (default cosmic obsidian-indigo harmonized with `babel-poster.png`), `dark` (monochrome obsidian with `--status-info: #8c96ff` and WCAG AA status contrast), and `light` (warm alabaster paper).

## Brand Commitments

- **Assets**: `babel-go/assets/babel-poster.png` (and `4x1`/`6x1` variants), `babel-logo-dark.png`, `babel-logo-light.png` served at `/assets/*`.
- **Tone**: Technical, concise, deterministic, and trustworthy; Chinese primary UI copy with accurate protocol/CLI terminology.

## Evidence on Hand

- Go backend & HTTP server: `babel-go/server.go`, `test_endpoints.go`, `strategy_presets.go`, `domain_api.go`, `validation_api.go`, `compile_stream.go`, `audit_history.go`, `proxy_logs.go`, `savings_history.go`, `local_http_guard.go`, `analyze.go`, `proxy_http.go`, `proxy_speed.go`, plus `internal/telemetry/`, `internal/pipeline/`, `internal/protocol/`, and `internal/verification/`.
- Embedded React 19 Web Console & test suite: `web/src/{app,runtime,shared,features,api}/**`, `web/package.json` (`npm run typecheck && npm test && npm run build`, Vitest + Testing Library), and embedded build output `babel-go/ui/dist/**` (verified by `babel-go/web_assets_test.go`).
- Brand visual assets: `babel-go/assets/babel-poster.png`, `babel-logo-dark.png`, `babel-logo-light.png`.

## Product Principles

1. **Original-or-better invariant**: Never silently degrade prompt meaning; adopt a compiled candidate only when structural/semantic validation passes and token count strictly shrinks.
2. **Immediate operational clarity**: Operators can distinguish Adopted, Local Fast, Dry-Run, Passthrough, and Error/Circuit-Open states at a glance without hunting through modals.
3. **Zero-trust local boundary**: Keep API keys out of browser storage/exports, respect strict CSP with zero external requests, and handle `BABEL_AUTH_TOKEN` 401 gating gracefully.
4. **Speed & Keyboard Flow**: Support `⌘K` command palette, `⌘↵` compile execution, keyboard-accessible tablists, and non-blocking paginated log/history inspection.
