# Babel-Compiler Release Notes & Upgrade Guide (`v2.6.0`)

> **Release status**: `VERSION` is **`v2.6.0`**. See `.github/RELEASE_NOTES.md` for the published release summary and binary download table.

---

## What's New in `v2.6.0` / `v2.6.0` 核心更新

- **Request-Grouped Observability UI & Sibling-Block Inspector**: Both Live Request List (`LiveRequestList`) and Audit History (`HistoryPage`) now default to **Request-Grouped** view (`按请求聚合` | `按块展开` toggle) with inline expandable child block sub-rows (`↑`/`↓`/`←`/`→`/`Enter` keyboard nav) and strict 3-tier zero-double-counting request summaries (`metering` → `max(est_orig/real_prompt)`/`block_reasons` → per-block fallback; `max(elapsed_ms)` latency). `RequestInspectorDrawer` adds an **In-Drawer Sibling-Block Switcher** with lazy per-block detail fetch and diff-only skeleton loading (verified by `30/30` Vitest files / `190/190` tests and `36/36` live Playwright Chromium `--cdp` Impeccable checks).
- **Engine Performance Round 4 (`v2.5.0` → `v2.6.0`)**: Single-pass `pruneJSONSchemaInPlaceWithReach` + pooled undo slice (`schemaUndoPool`) + `parseObjectWithHint` + expanded JSON string interning cut another **~45 KB/op (-11% to -12%)** and **~445 allocs/op (-20% to -23%)** across OpenAI Chat, OpenAI Responses, Anthropic, and Gemini; `ScanTextFeatures` runs **5× faster**, linear ANSI scanner runs **5.6× faster** (`-74% B/op`, `-93% allocs`), non-reflection `parseSingleJSONDocument` runs **7× faster** (`-71% allocs`), `cold_system_prompt_15kb` cuts **-45% B/op**, and `cold_distill_15turn_history_epoch` cuts **-28% B/op / -34% allocs**.
- **End-to-End 2025–2026 Coding-Agent Replay Eval**: Expanded `eval/proxy_sessions.jsonl` to **12 sessions / 64 turns** (adding Codex Responses modern tools, Claude Code XML dedup + FastMCP + auto-cache, and Gemini 2.5 signed parts / `functionResponse.parts` distillers) with real-binary wire-invariant verification (`11/11 TestReal*`, `61.9%` overall token savings, `0` cache prefix violations).

---

## What's New in `v2.5.0` / `v2.5.0` 核心更新

- **Modern 2025–2026 Coding-Agent Protocols & Strict-Mode Safety**: Added OpenAI Strict Mode (`"strict": true`) `"required": []` guard, full 2025–2026 OpenAI Responses tool handling (`local_shell_call*`, `shell_call*`, `custom_tool_call*`, `apply_patch_call*`, `mcp_call`, `mcp_list_tools`), Anthropic auto-cache & full block accounting (`tool_result`, `server_tool_use`, `web_search_tool_result`, `mcp_tool_*`, `document`, `search_result`), Gemini `thoughtSignature`/snake_case protection + `functionResponse.parts`/nested MCP compaction, and FastMCP/Pydantic lossless redundant `"title"` pruning alongside `$defs`/`definitions` schema GC and OpenAPI noise pruning.
- **Structure-Preserving JSON & Tool Distiller Pack + XML Context Dedup**: Added structure-preserving distillation for JSON-wrapped MCP/Shell tool outputs (preserving valid JSON wrappers without mid-slicing), new coding-agent distillers (`BuildKit RUN` step folding, `ruff`, `biome`, `golangci-lint`, `uv`/`yarn` Berry/`bun`, `git status`/`git log`, Terraform `plan` `(known after apply)`), expanded Rust/Clippy/ESLint/`tsc`/Gradle/Maven/`kubectl`/`gh`/`curl`/Vite/Next/Rollup distillers, and cross-turn `<system-reminder>` / `<environment_context>` XML tag dedup.
- **Web Console Observability, Simulation & Onboarding**: Shipped the 3-step Guided Verification Onboarding Stepper, telemetry-reactive 3D Semantic Lattice, Request Inspector Waterfall Timeline & Token-Role Delta Bar with one-click "Simulate Policy in Compiler" into Side-by-Side Policy Compare (`PolicyComparePanel`), redacted & formula-safe Cost Ledger CSV/JSON export, Breakdown → History drill-down, auth-isolated weak ETag `304` polling (`Vary: Authorization`), and flattened Insights/Settings surfaces.
- **CLI & MCP Ergonomics**: Added `babel ledger` (alias `babel stats`, `--range 1h|24h|7d`, `--json`, `--csv`, HMAC loopback probe + offline ledger fallback), `babel wrap --preset <local_only|instant|balanced> --tool-result-distill <off|epoch|aggressive>` isolated per-session policy flags, `babel install` `claude-desktop --mcp` & opt-in `--target shell` (`zsh`/`bash`/`fish`/`pwsh`), and MCP Resources (`babel://domains`, `babel://config/summary`) + multimodal/multi-turn `babel_preview_compaction` (`text`, `content[]`, `messages[]`).
- **Verified Performance & Quality Gates (`v2.4.0` → `v2.5.0`, Apple M6 medians)**: `BenchmarkAuditHistoryQuery_10k` **21.7× faster** (`451.8µs → 20.8µs`), `BenchmarkRepeatedMCPTools_80` **6.18× faster / -47.3% mem** (`1.03ms / 104KB → 166.6µs / 54.8KB`), `BenchmarkProxyPassthrough_100KB` **2.84× faster / -34.9% mem**, `ProxyRealWorkload` **1.98×–2.24× faster / -29.1% to -32.2% allocs** (up to `-25.2%` mem), and `BenchmarkAuditHistoryPersistAndLoad_10k` **1.52× faster / -41.7% mem**; verified by 10M+ cumulative Go fuzz execs (0 crashes), 9/9 Go `-race` packages + 10/10 real-binary `TestReal*` suites, 29/29 Web Vitest suites (175/175 tests), and 36/36 live Playwright Chromium `--cdp` Impeccable checks.

---

## What's New in `v2.4.0` / `v2.4.0` 核心更新

- **Core Runtime & Algorithmic Performance**: Two-pass `pprof`-driven optimization across `babel-go` and `internal/*` — pathological 120 KB fence scanning `2,707×` faster (`1,875ms → 0.69ms`), numeric guard `174×–204×` faster, 100k history query `50.3×` faster, 360-line code tool distillation `17.0×` faster (`-59%` B/op), 5k audit log ASCII-fold SIMD search `8.5×` faster, 100-turn agent conversation `4.42×` faster (`-84.7%` B/op), 80-MCP-tool warm fast path `2.95×` faster (`-94.1%` B/op), ring-buffer ledger persistence `-97.1%` B/op, 2 MB passthrough `-97.2%` allocs, 2 MB SWAR JSON patch `2.13×` faster (`2.4 GB/s`), and lazy CLI startup (`-29%` warm median).
- **Proxy, Compiler, Coding-Agent Dedup & Multimodal Accuracy**: Unified runtime preset SSOT fixing `--preset local_only` compiler leakage, 14× coding-agent `code_block_dedup` jump across `Read`/`codegraph_explore`/fenced blocks, per-target circuit breaker isolation, auto-repair negative-cache memoization, streaming compile SSE error & premature-EOF cache protection, YAML frontmatter/multiline-JSON-safe chunking, failover pricing & validation header propagation, multimodal base64 token accounting guards, and 20.56M native Go fuzz executions across 34 targets (0 crashes).
- **Security, Persistence & Lifecycle Hardening**: Verified `babel daemon` PID ownership via HMAC `/healthz`/executable check, full-pipeline Inspector/history/export secret redaction, symlink-safe state locks & `fsync` atomic writes, SSRF IPv6 NAT64/6to4/IPv4-translated metadata blocks, `.tar.gz` gzip-bomb decompression & entry caps, SemVer 2.0.0 strict ordering, `/api/test/proxy` mid-stream `http.ErrAbortHandler` recovery, `openBrowser` child reaping, and ledger JSON load sanitization.
- **Cross-Platform CLI, MCP, Docker & Installers**: Claude/Gemini partial-install atomic rollback, Windows UTF-8 BOM handling across TOML/JSON/JSONC/dotenv, `/dev/null` TTY detection, corrupt-config error surfacing in `doctor`/`config`/`status`, Windows PowerShell `Register-ScheduledTask` service hint, strict MCP JSON-RPC 2.0 error codes (`-32700`/`-32600`), valid `docker-compose.yml` environment mapping, `Dockerfile` full v2.3+ subcommand dispatch + proxy-safe healthcheck + embedded `VERSION`, `.dockerignore` hygiene, `START_HERE.txt` v2.3+ CLI alignment, and `install.sh`/`install.ps1` edge portability fixes.
- **Lean Embedded Web Console & Accessibility**: Eliminated eager 125 KB `motion` chunk (`-25.6%` initial eager JS gzip), stopped 10 Hz root `DraftsContext` re-renders, fixed `dark`/`light`/`night` WCAG AA & 1.4.11 contrast (`--accent-fg` `7.19:1`), `HALF-OPEN`/failed-compile/zero-data/mixed-metering honesty, `HistoryPage` abort-on-switch & WebGL probe cleanup, ARIA combobox/table/roving-tabindex semantics, and zero `<12px`/console errors across 6 pages × 3 themes × 4 viewports.

---

## What's New in `v2.3.0` / `v2.3.0` 核心更新

- **Linux-Native Subcommand CLI & Bilingual TTY UX**: Subcommand-first dispatch (`babel init`, `serve`, `status`, `upgrade`/`update`/`--update`, `install`/`uninstall`, `daemon`, `config`, `cache`, `version`, `help`, `completion`), bilingual `zh`/`en` auto-locale (`--lang`, `BABEL_LANG`), `--color`/`--no-color`/`NO_COLOR`/`FORCE_COLOR`, `--config`/`BABEL_CONFIG` override, bare `babel` printing grouped help (exiting 0 without auto-launching a server/browser), malformed-config write guard (`loadConfigForWrite`), and full legacy single-dash `-flag` backward compatibility.
- **One-Line Installers, Self-Update & Tap/Bucket CI Sync**: Added POSIX `install.sh` (macOS/Linux) and PowerShell `install.ps1` (Windows 5.1+/7+) with rate-limit-proof `/releases/latest` redirect resolution, strict `SHA256SUMS` verification, pre-swap binary verification, atomic POSIX / Windows transactional `.staging-*`+`.old-*` swaps, PATH & shadow binary diagnostics, and safe `--uninstall`/`-Uninstall`. Added `babel upgrade` with Homebrew/Scoop/standalone/dev auto-detection, 24h passive update cache (`DO_NOT_TRACK=1` / `BABEL_NO_UPDATE_CHECK=1`), post-upgrade PATH check, conditional `install --refresh`, and daemon version-drift notices. Release workflow now ships `install.sh`/`install.ps1` in `SHA256SUMS` and supports optional Homebrew Tap / Scoop Bucket auto-sync.
- **Reversible Multi-Agent Wiring (`babel init` / `install` / `uninstall`)**: Interactive and `--yes` setup wizard (`babel init`) with relay preservation, loopback anti-self-loop guard, and 400ms local Ollama probe. Plugin-style `babel install` / `uninstall` targets for Claude Code, Codex CLI (comment-preserving TOML), Gemini CLI, OpenCode (comment-preserving JSONC), Shell profile, and Cursor (`--mcp` with explicit cloud-proxy note), backing up prior URLs/MCP entries in `~/.babel_runtime/install-state.json` and restoring cleanly on uninstall.
- **Cross-Turn Code-Block Fingerprinting Dedup & `babel mcp` Polish**: Block-level SHA-256 deduplication across fenced code, `codegraph_explore`, and `Read` numbered outputs (`≥8 lines` and `≥160 bytes`, explicit back-reference pointer, strict `cache_control` prefix & `keep_recent` preservation, enabled by default in `balanced`). `babel mcp` adds interactive TTY guard, concise `initialize` instructions, and non-`isError` recoverable guidance.
- **Runtime Reliability & Embedded UI Hardening**: Cross-platform multi-instance persistence file locks (`state_lock*.go`), honest distill disclosure & token denominator alignment, OpenAI Responses non-stream failure accounting, read-only Dry-Run GET semantics, and rebuilt embedded React 19 Web UI.

---

## 0. What's New in `v2.2.0` / `v2.2.0` 核心更新

- **O(1) Ledger Totals & Compact RequestID Index**: Added `totalsAccumulatorState` incremental counters (with consistent Live / Dry-Run rollup parity) and lightweight integer-slice `QueryByRequestID` lookup (`114.5 ns/op` totals, `558.6 ns/op` 200K RequestID lookup).
- **Cross-Turn Context & Tool Schema Artifact Caches + Raw-Span JSON Splice**: Added bounded `contextArtifactCache` (64KB cap), `toolRawTokenCache` / `toolSchemaPruneCache` (512KB cap, `cache_control` isolation), `verifiedAdoptionCache`, streaming zero-alloc `makeCacheKey`, and `patchJSONRawBodyWithSpans`.
- **Deferred Warmup ROI, Instant Revalidation & Dynamic Stage Budget**: Deferred warmup adoption USD attribution strictly to upstream 2xx completion (`finalizeTelemetry`), added background validation-only recovery for `Instant` preset when `validationCache` expires while a compiled candidate remains cached, and wired `estimateDynamicStageBudget` with 150ms validation floor (`X-Babel-Status: budget_timeout` preserved).
- **SSE & Proxy Observability Accuracy**: Separated raw `first_chunk_latency_ms` from non-comment content `ttft_latency_ms` and reduced Gemini SSE usage parsing to single JSON unmarshal per event.

---

## 1. Breaking & Notable Behavior Changes / 重大行为与兼容性变化

### 1.1 OpenAI Upstream No Longer Falls Back to Compiler Model URL
- **What changed**: OpenAI Chat (`/v1/chat/completions`) and OpenAI Responses (`/v1/responses`) now enforce the same explicit-upstream rule as Anthropic and Gemini. Babel **never** falls back to the Role-2 compiler model's address when `-upstream-openai` (or shared `upstream_url` / `X-Upstream-BaseURL`) is empty.
- **Runtime behavior**: Requests without a configured OpenAI upstream explicitly return **HTTP 400** (`未配置 OpenAI 上游`), and `babel doctor -json` reports `openai-chat=需覆盖(-upstream-openai 或 X-Upstream-BaseURL)` instead of the removed `可回退编译地址`.
- **Upgrade action**: If you previously left `upstream_openai` empty while using the same endpoint for both compilation and forwarding, explicitly save it before upgrading:
  ```bash
  cd ~
  babel -profile main -upstream-openai https://api.openai.com/v1 -save-config
  ```

### 1.2 Dry-Run Lab Explicit Mode Separation (`active` / `dry_run` / `passthrough`)
- **What changed**: `POST /api/dry-run/lab` (and `/api/dry-run/session`) now distinguishes ending an experiment from activating live compression:
  - `action: "start"` → `proxy_mode: "dry_run"`, `experiment_state: "running"` (forwards prompts unchanged while measuring potential savings).
  - `action: "stop"` → `proxy_mode: "passthrough"`, `experiment_state: "completed"` (true transparent pass-through, zero prompt rewrites).
  - `action: "enable_compression"` → `proxy_mode: "active"`, `experiment_state: "completed"` (activates live prompt compression).
  - `action: "reset"` → preserves `proxy_mode`, sets `experiment_state: "idle"`.

### 1.3 Graded Proxy Chain Diagnostics (`POST /api/test/proxy`)
- **What changed**: Diagnostic probes are decoupled into three explicit endpoints:
  - `POST /api/test/upstream` — verifies protocol upstream configuration & reachability (auth checked only when an in-memory upstream key is supplied; never borrows the compiler key).
  - `POST /api/test/compiler` — verifies Role-2 compiler/validator connectivity and credentials.
  - `POST /api/test/proxy` — returns a graded status (`passed` | `partial` | `failed` | `not_tested`) with per-stage `probe_stages`. When `upstream_api_key` is omitted, `live_upstream_request` is marked `not_tested` and the overall status is `partial` (`本地策略检查通过，尚未完成上游端到端验证`) rather than full pass.

### 1.4 Deterministic `local_only` Strategy Preset
- Selecting the `local_only` strategy preset disables async LLM warmup and bypasses LLM-generated compile cache entries so traffic strictly executes `<1ms` deterministic local compaction and historical tool-result compaction.

---

## 2. Configuration Compatibility & Policy Precedence / 配置兼容性说明

- Existing `~/.babel_config.json` (and workspace `./babel.config.json`) files remain compatible with no manual migration required. Profiles without a `strategy_preset` field resolve to `compat_default` (preserving legacy defaults: `tool_result_distill=off`, `auto_repair_literals=false`).
- Supported presets (`strategy_preset`):
  - `local_only` (仅本地压缩，严格无损): `<1ms` strictly lossless deterministic local + tool-result compaction (`tool_result_distill=off`), zero extra compiler LLM spend.
  - `instant` (极速模式): non-blocking foreground (`compile_budget=250ms`), cache/local fast path + async warmup + prompt-cache prefix protection (`skip_cache_control=true`) + `auto_repair_literals=true` + `tool_result_distill=epoch`.
  - `balanced` (平衡模式, recommended default): local fast path + async warmup + cache reuse + prompt-cache prefix protection (`skip_cache_control=true`) + `auto_repair_literals=true` + `tool_result_distill=epoch`.
  - `custom` (自定义模式): retains manual fine-grained policy overrides.
- Effective policy precedence: **CLI flags > `BABEL_PROXY_*` env vars > saved `strategy_preset` > defaults**. `/healthz`, `/api/logs`, and `/api/config` expose `configured_preset`, `effective_policy`, `override_sources`, and `policy_revision`.
- Custom-port CLI usage: pass `-serve <host:port>` consistently to `babel -serve`, `babel wrap -serve <host:port> -- <client>`, and `babel doctor -serve <host:port> -json` (or set `BABEL_SERVE_ADDR`).

---

## 3. Data Migration, Accounting & Retention Boundaries / 数据结构迁移与生命周期

### 3.1 Upgrading from `savings-v1`
- Historical `savings-v1` data is loaded compatibly on upgrade without failing startup or discarding prior records.
- **Important accounting disclosure**: Legacy `v1.8.0` `savings-v1` buckets did not record zero-saving passthrough request denominators, and those historical denominators cannot be reconstructed retroactively. Upgraded windows therefore set `coverage.contains_legacy_v1_data = true` and surface an explicit notice (`包含旧版统计数据，部分历史流量分母不可恢复`) so legacy windows are not misinterpreted as full-denominator post-upgrade metrics.

### 3.2 Reconciled Cost Ledger & Scope Separation
- **Session vs Ledger scope**: `/healthz` and `/api/logs` expose explicit `session_roi` (`scope: "session"`, current-process incremental accumulators with distinct lifecycle counts: `received_requests` matching `metrics.requests_total`, `completed_requests`, `successful_requests`, `metered_requests`, `adopted_requests`, `dry_run_requests`, and `failed_requests`) alongside `ledger_roi` (`scope: "ledger"`, persisted cross-restart history).
- **Complete operating spend**: Independent `ModelCallCompleted` events capture sync compile, async warmup, fallback compile, validator, and reader spend using actual per-model/profile pricing snapshots, separate from manual workbench and Dry-Run spend.
- **Coverage & persistence health**: `/api/savings` and `/api/ledger` report metering coverage (`total_proxy_requests`, `metered_requests`, `unmetered_requests` including bypass/oversize passthrough, `metering_coverage_pct`, `complete`, `dropped_entries`), and `/healthz` exposes `persistence_health` (`ok` | `degraded` | `error`).

### 3.3 Storage Retention & Deletion Semantics
| Store | Location / API | Retention / Cap | Deletion Semantics |
| --- | --- | --- | --- |
| Live proxy ring buffer | In-memory (`GET /api/logs`) | Current process only | `DELETE /api/logs` clears in-memory live feed only; does not delete audit history or cost ledger |
| Persistent audit history | `~/.babel_audit_history.json` (`GET /api/history`) | 30 days, 2,000 entries, 16 MiB, always redacted | `DELETE /api/history` clears redacted audit records only; does not erase cost ledger totals |
| Persistent cost ledger & savings | Local state files (`GET /api/ledger`, `GET /api/savings`) | Raw entries + persistent bucket rollups (`1h` / `24h` / `7d`) | Independent from live log / audit history clears |
| Disk compile & validation caches | Local cache files | Bounded by `BABEL_CACHE_MAX_BYTES` (default 32 MiB) | Cleared via `babel cache clear` (legacy: `babel -clear-cache`) or Settings cache clear |

---

## 4. Evaluation, CI & Release Governance / 评测与发布门禁说明

- **Unified Release Pre-Gate**: `.github/workflows/release.yml` now invokes `.github/workflows/ci.yml` (`verify` job) on the exact release commit SHA before `build-web`, `build-linux-windows`, `build-macos`, or `publish` can execute.
- **Honest Benchmark Human-Review Status**: CI enforces offline regression gates (`babel-eval`, `parity`, `proxy-replay`, `benchmark --enforce-gates`, `benchmark --golden-only --enforce-gates`) and reports `babel-eval benchmark review-status --min-golden-reviewed <N>` explicitly as **informational audit metadata** (`0` by default). Human semantic review sign-off is **not** claimed complete until reviewers complete Golden-200 sign-off and set `BABEL_MIN_GOLDEN_REVIEWED` / `BABEL_RELEASE_MIN_GOLDEN_REVIEWED`.

---

## 5. Release Cutover Checklist / 正式发布核对清单

When cutting the next official release from `main`, apply all steps together in one synchronized release commit:

1. Update `VERSION` from `v2.6.0` to the target semantic version (e.g. `v2.6.1` or `v2.7.0-rc.1`).
2. Update version fields and archive URLs in `packaging/homebrew/babel-compiler.rb` and `packaging/scoop/babel-compiler.json` (placeholder hashes are replaced automatically in release artifacts by `babel-release -sync-manifests-from`).
3. Finalize release notes into `.github/RELEASE_NOTES.md` (updating package table filenames to match `VERSION`).
4. Rebuild embedded UI (`cd web && npm run build`) and verify `go vet ./...`, `go test -race -count=1 ./...` (including `cmd/babel-release` version/manifest/docs alignment tests), and full `babel-eval` gates.
5. Push to `main` to trigger `.github/workflows/release.yml`, which runs the unified `verify` pre-gate before building, signing, generating `SHA256SUMS`, syncing manifests, and publishing the tag.
