## v1.1.0 — 原生 Gemini 代理、Prompt Cache 保护、CLI `babel wrap` 与真实净 ROI 闭环 / Native Gemini Proxy, Prompt Cache Protection, CLI `babel wrap` & Real ROI Loop

### 更新亮点 / Highlights

- **上游 Prompt Cache 前缀保护与持久化校验缓存 / Upstream Prompt Cache Protection & Persistent ValCache (P0-1)**:
  - 服务端（`-serve` / `-app`）默认开启 `proxySkipCacheControl = true`，自动识别并跳过含 OpenAI `prompt_cache_key` / `prompt_cache_retention`、Anthropic `cache_control` 与 Gemini `cachedContent` 的前缀区间，防止改写破坏上游 KV 前缀缓存命中，并新增 `cache_prefix_protected_total` 指标计数。
  - [babel-go/validation_cache.go](babel-go/validation_cache.go) 新增 `valcache-v1` 持久化校验缓存（`babel.valcache.json` / `~/.babel_valcache.json`），按 `PromptHash` 与有效期自动失效，重启代理免重复审计。
- **分块级增量缓存 / Chunk-Level Incremental Cache (P1-5)**:
  - 长文档分块采用与总块数解耦的 `chunk-v1:` 键和 `chunkHint`，局部微调某章节时未改动章节直接命中旧缓存。
- **原生 Gemini 代理与按协议多上游分流 / Native Gemini Proxy & Per-Protocol Multi-Upstream Routing (P0-2)**:
  - 新增原生 Gemini `/v1beta/models/*:generateContent` 与 `:streamGenerateContent` 透明代理（支持 `systemInstruction`/`contents` 压缩、`cachedContent` 前缀保护、SSE `usageMetadata` 解析及 URL 查询密钥 `?key=` 日志脱敏）。
  - 支持 `upstream_openai`、`upstream_anthropic`、`upstream_gemini` 配置字段、`BABEL_UPSTREAM_*` 环境变量及 CLI / Web 表单分协议路由，单个代理进程即可同时承接 Claude Code、Codex 与 Gemini CLI。
- **真实净 ROI 成本闭环 / Real Net ROI Accounting Loop (P0-3)**:
  - 精确统计编译侧消耗 `compiler_calls` / `compiler_prompt_tokens` / `compiler_completion_tokens`、消费端实省 `adopted_saved_tokens`、上游缓存命中 `upstream_cached_tokens` 以及 `net_saved_tokens` / `break_even_reached`，透出至 `GET /healthz`、`GET /api/logs`、`-proxy-status` 与 Web 代理遥测条。
- **终端高阶工作流与跨平台包管理 / CLI Power-User Suite & Packaging (P1-4)**:
  - **`babel wrap [--] <cmd>`**：一条命令自动复用运行中代理或拉起临时内置代理，注入 `OPENAI_BASE_URL` / `ANTHROPIC_BASE_URL` / `GOOGLE_GEMINI_BASE_URL` / `BABEL_PROXY_URL` 并原样透传子进程退出码。
  - **`env:VAR_NAME` 环境变量密钥引用**：`-save-config` 与 Web UI 支持保存环境引用名而非明文密钥。
  - **批量与管道增强**：新增 `-glob` + `-out-dir` 递归批量编译（`-gate` 校验失败不写盘）、`-diff`（向 `stderr` 输出统一对照 diff，保持 `stdout` 纯净）、`-completion bash|zsh|powershell` 自动补全脚本，以及 [packaging/](packaging/) Homebrew 与 Scoop 安装清单。
- **前后端模块化拆分与优雅停机 / Modular Architecture & Graceful Shutdown (P1-6)**:
  - 后端拆出 `guards_numeric.go` / `guards_modal.go` / `guards_literal.go` 与 `proxy_openai.go` / `proxy_anthropic.go` / `proxy_responses.go` / `proxy_gemini.go`。
  - 前端将单体 `index.html` 拆分为 `babel-go/ui/` 模块并通过 `//go:embed ui/*` 白名单内嵌（零外部构建依赖、保持单二进制与 `0` 图像类 Emoji）；新增受环回守卫保护的 `POST /api/shutdown` 与 Web 顶栏「停止服务」按钮。
- **下游消费任务等价性评测基准 / Downstream Task Parity Benchmark (`babel-eval parity`, P2-7)**:
  - 新增 `babel-eval parity`（离线结构验证 + `--live` 消费端基线对照）与 10 例覆盖中英 SOP、Coding Agent、MCP 工具路由、API 契约、RBAC、SQL 守卫、PII 脱敏、灰度发布与风险分类的测试集 [eval/parity_cases.jsonl](eval/parity_cases.jsonl)。

---

### 脱敏实机评测摘要 / Sanitized Reference Benchmarks

基于 `auto-deepseek-v4-1-flash`（无思考模式，`reasoning_tokens == 0`，精确计数 `tiktoken-go/tokenizer v0.3.0`）：

- **下游任务等价性实测（`babel-eval parity --live`，`--strategy deep --token-encoding o200k_base`）**：
  - 抽取 `refund-sop-zh`、`coding-agent-rules-en`、`mixed-api-contract`（`requests = 9`，`compile_errors = 0`，`consumer_errors = 0`）：
  - 下游任务通过率：**原始 `3/3 (100%)` vs 编译后 `3/3 (100%)`**，`parity_preserved_rate = 100%`（`regressed = 0`）。
  - 精确文本 Token 合计（`o200k_base`）：`409 → 342`（净省 **-16.38%**），且 3 个用例下游端到端耗时均缩短（`1.68s→1.37s`、`1.09s→0.91s`、`1.76s→1.59s`）。
- **基准与回归套件**：`eval/cases.jsonl`（30 例 + 60 定向反例）与 `eval/parity_cases.jsonl`（10 例）全部离线门禁通过；前端 `ui.test.cjs` + `ui-theme.test.cjs` **73 / 73 PASS**。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.1.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.1.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.1.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.1.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.1.0_windows_amd64.zip` / `babel_v1.1.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.1.0_linux_amd64.tar.gz` / `babel_v1.1.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。

因本开源发布未经 Apple Developer ID 公证（Notarization），通过浏览器下载首次打开若被 macOS Gatekeeper 拦截「无法验证开发者 / 未打开」，请按安装形态执行对应一次性命令移除下载隔离属性（quarantine）：

- **桌面 `.app` 安装（DMG 拖入 Applications 后）**：
  ```bash
  xattr -cr /Applications/Babel.app
  ```
- **独立 CLI 工具（解压 `.tar.gz` 后在当前目录执行）**：
  ```bash
  xattr -cr ./babel
  ```

或者在触发拦截后前往 **「系统设置 → 隐私与安全性 → 仍要打开」**（*System Settings → Privacy & Security → Open Anyway*）放行。

校验下载完整性请对照 `SHA256SUMS`（`sha256sum -c SHA256SUMS` 或 macOS `shasum -a 256 -c SHA256SUMS`）。GitHub 自动生成的 **Source code** 仅包含精简构建源码（已剔除文档）。
