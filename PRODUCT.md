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

- **Transparent multi-protocol proxy + verifiable safety gate**: Unlike lossy prompt trimmers or hosted cloud wrappers, Babel forwards the client's own API key/login unchanged across Anthropic (`/v1/messages`), OpenAI Chat (`/v1/chat/completions`), OpenAI Responses (`/v1/responses`), and Gemini (`/v1beta/`), applies `<1ms` lossless deterministic compaction (Tier-0/0.5, tool-result distillation, duplicate elision), and validates LLM-compiled candidates via local structural guards plus `compare` or isolated `blind` reader-comparator verification before adoption.
- **Explicit separation of Upstream vs. Compiler Model**: Clients pay and authenticate against their chosen upstream provider or relay; a separate low-cost OpenAI-compatible compiler model (or local Ollama) handles background compilation and semantic auditing, with automatic `fallback_profile` failover and circuit breaking.

## Operating Context

- **Embedded Web Console (`babel-go/ui`)**: Served locally by the Go binary under strict CSP (`script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'`), supporting optional `BABEL_AUTH_TOKEN` session unlock (`X-Babel-Auth-Token` in `sessionStorage`) and zero external network/CDN dependencies.
- **CLI & Agent Ecosystem**: Paired with `babel wrap -- <client>`, `babel doctor -json`, `babel analyze`, `babel mcp`, `babel service install`, and `AGENTS.md` AI-assisted setup prompts.
- **Six operational surfaces**:
  1. **Transparent Proxy (`ProxyView`)**: Live paginated request inspection, Dry-Run & policy controls, circuit breaker status, ROI summary, and onboarding recipes.
  2. **Savings Insights (`InsightsView`)**: 1h / 24h / 7d token savings time-series telemetry across proxy, compiler IDE, and Dry-Run potential savings.
  3. **Audit History (`HistoryView`)**: 30-day persistent redacted audit logs (`/api/history`) with protocol/source/decision/range filters and side-by-side diffs.
  4. **IDE Compiler (`CompilerView`)**: Standalone prompt compiler workbench with zero-LLM pre-flight analysis (`/api/analyze`), SSE streaming compilation (`/api/compile/stream`), domain packs, and structural/semantic validation inspection.
  5. **Domain Library (`DomainsView`)**: Built-in, global (`~/.babel_domains`), and workspace (`domains/`) domain pack CRUD and hot-reload (`/api/domains`).
  6. **Settings (`SettingsView`)**: Profile management (`/api/config`, `/api/config/test`), compiler/reader/audit/fallback profile routing, pricing ROI rates, upstream URLs, cache clearing, and session auth token controls.

## Capabilities and Constraints

- **Protocols**: Anthropic Messages, OpenAI Chat Completions, OpenAI Responses, and Google Gemini `generateContent` / `streamGenerateContent`.
- **Verification modes**: `compare` (direct原文对照) and `blind` (isolated reader reconstruction + comparator) with strict `semantic-gate-v2` / `semantic-blind-v1` validation contracts.
- **Strict CSP & Offline Reliability**: Zero external font/script/style CDN requests; all UI assets, styles, and scripts must bundle locally into `babel-go/ui/dist`.
- **Redaction & Security**: Never expose plaintext API keys in API responses or diagnostic exports; enforce client-side `redactDiagnosticText` on diagnostic snippets and suppress noisy console errors on expected `401` auth challenges.
- **UI Architecture Constraint (autonomous `/swarm` directive)**: Sharp architectural geometry (`4px`/`6px` corners, 1px hairlines, square indicator dots, underline tab rails, tabular numerals); zero rounded pill/capsule clutter. Three themes: `night` (default cosmic obsidian-indigo harmonized with `babel-poster.png`), `dark` (monochrome obsidian), and `light` (warm alabaster paper).

## Brand Commitments

- **Assets**: `babel-go/assets/babel-poster.png` (and `4x1`/`6x1` variants), `babel-logo-dark.png`, `babel-logo-light.png` served at `/assets/*`.
- **Tone**: Technical, concise, deterministic, and trustworthy; Chinese primary UI copy with accurate protocol/CLI terminology.

## Evidence on Hand

- Go backend & HTTP server: `babel-go/server.go`, `domain_api.go`, `validation_api.go`, `compile_stream.go`, `audit_history.go`, `proxy_logs.go`, `savings_history.go`, `local_http_guard.go`, `analyze.go`, `proxy_http.go`, `proxy_speed.go`.
- Existing vanilla UI baseline: `babel-go/ui/*` and `babel-go/ui.test.cjs`.
- Brand visual assets: `babel-go/assets/babel-poster.png`, `babel-logo-dark.png`, `babel-logo-light.png`.

## Product Principles

1. **Original-or-better invariant**: Never silently degrade prompt meaning; adopt a compiled candidate only when structural/semantic validation passes and token count strictly shrinks.
2. **Immediate operational clarity**: Operators can distinguish Adopted, Local Fast, Dry-Run, Passthrough, and Error/Circuit-Open states at a glance without hunting through modals.
3. **Zero-trust local boundary**: Keep API keys out of browser storage/exports, respect strict CSP with zero external requests, and handle `BABEL_AUTH_TOKEN` 401 gating gracefully.
4. **Speed & Keyboard Flow**: Support `⌘K` command palette, `⌘↵` compile execution, keyboard-accessible tablists, and non-blocking paginated log/history inspection.
