## v2.5.0 — 现代编码代理协议升级、保结构工具蒸馏、可观测 Web 控制台与 CLI/MCP 体验跃升 / Modern Coding-Agent Protocols, Structure-Preserving Distillation, Observable Web Console & CLI/MCP Ergonomics

### 更新亮点 / Highlights

- **现代 2025–2026 编码代理协议与 Strict-Mode 安全护栏 / Modern 2025–2026 Coding-Agent Protocols & Strict-Mode Safety (`babel-go`)**:
  - **OpenAI Strict Mode & Responses 2025–2026**: 新增 `"strict": true` 工具 Schema `"required": []` 安全守卫与完整 OpenAI Responses 工具条目支持（`local_shell_call*`、`shell_call*`、`custom_tool_call*`、`apply_patch_call*`、`mcp_call`、`mcp_list_tools`）。
  - **Anthropic & Gemini 全协议覆盖**: 支持 Anthropic 自动缓存与全块记账（`tool_result`、`server_tool_use`、`web_search_tool_result`、`mcp_tool_*`、`document`、`search_result`），以及 Gemini `thoughtSignature`/snake_case 保护、`functionResponse.parts` 与嵌套 MCP 压实。
  - **Schema 零损瘦身**: 新增 FastMCP/Pydantic 冗余 `"title"` 无损剪枝、`$defs`/`definitions` 垃圾回收与 OpenAPI 噪声剪枝，并保护嵌套 `cache_control` 前缀零破坏。
- **保结构 JSON 与现代工具蒸馏包 + XML 上下文去重 / Structure-Preserving JSON & Tool Distiller Pack + XML Context Dedup (`internal/compression`)**:
  - **保结构 JSON 包装蒸馏**: MCP/Shell JSON 包装的工具输出按内部载荷字段蒸馏并回写合法 JSON（绝不中途截断破坏结构）。
  - **现代编码代理蒸馏器扩展**: 新增 Docker BuildKit `RUN` 步骤折叠、`ruff`、`biome`、`golangci-lint`、`uv`/`yarn` Berry/`bun`、`git status`/`git log`、Terraform `plan` `(known after apply)`，并强化 Rust/Clippy/Cargo doctest、ESLint/`tsc`、Gradle/Maven、`kubectl`/K8s YAML、`gh`/`curl`、Vite/Next/Rollup 与栈帧蒸馏。
  - **跨轮上下文标签去重**: 新增跨轮 `<system-reminder>` 与 `<environment_context>` XML 标签去重（与代码块去重协同并避让重叠区）。
- **新一代可观测 Web 控制台 / Observable & Interactive Web Console (`web`, `babel-go/ui/dist`)**:
  - **透明代理与诊断升级**: 3 步引导验证条（Guided Verification Onboarding Stepper）、实时遥测响应式 3D 语义晶格（Reactive 3D Lattice）、带瀑布时间线（Waterfall Timeline）与角色 Token 缩减分布条（Token-Role Delta Bar）的 Request Inspector，以及一键「在编译台模拟策略」直达双策略并行对比（Side-by-Side Policy Compare）。
  - **成本账本导出与钻取**: 支持脱敏且防公式注入的 Cost Ledger CSV/JSON 导出、分项下钻至历史记录（Breakdown → History Drill-Down）、鉴权隔离弱 ETag `304` 轮询（`Vary: Authorization`）以及扁平化无嵌套卡片精修。
- **CLI 与 MCP 工程体验 / CLI & MCP Ergonomics (`babel-go`)**:
  - 新增 `babel ledger`（别名 `babel stats`）终端账本命令，支持 `--range 1h|24h|7d`、`--json`、`--csv`、本机 HMAC 环回探活与离线持久化账本自动回退。
  - `babel wrap` 新增会话级 `--preset <local_only|instant|balanced>` 与 `--tool-result-distill <off|epoch|aggressive>` 隔离临时代理覆盖；`babel install` 覆盖 `claude-desktop --mcp` 与 opt-in `--target shell`（`zsh`/`bash`/`fish`/`pwsh`）。
  - `babel mcp` 开放 MCP Resources（`babel://domains`、`babel://config/summary`）、`babel_doctor`、`babel_proxy_ledger` 以及支持单文本、多模态 `content[]` 与多轮 `messages[]` 的 `babel_preview_compaction`。

---

### 实测性能提升 / Verified Performance Highlights (`v2.4.0` → `v2.5.0`)

*(Apple M6, `go test -benchmem -count=3`, standalone median of 3 runs)*

| 基准项 / Benchmark | `v2.4.0` | `v2.5.0` | 提速 / Speedup | 内存与分配 / Mem & Allocs |
| :--- | ---: | ---: | ---: | ---: |
| `BenchmarkAuditHistoryQuery_10k` | `451.8 µs` | **`20.8 µs`** | **21.7×** | `15.8 KB` / `-3.3%` allocs |
| `BenchmarkRepeatedMCPTools_80` | `1.03 ms` / `104 KB` | **`166.6 µs`** / `54.8 KB` | **6.18×** | **-47.3% mem** |
| `BenchmarkProxyPassthrough_100KB` | `1.28 ms` / `362 KB` | **`450.2 µs`** / `235.8 KB` | **2.84×** | **-34.9% mem** |
| `ProxyRealWorkload` (`openai_chat` / `gemini` / `anthropic`, `distill_epoch`) | `1.46–1.61 ms` | **`653–813 µs`** | **1.98×–2.24×** | **-29.1% to -32.2% allocs** (up to **-25.2% mem**) |
| `BenchmarkAuditHistoryPersistAndLoad_10k` | `73.0 ms` / `27.9 MB` | **`48.2 ms`** / `16.3 MB` | **1.52×** | **-41.7% mem** |

---

### 发布验证门禁 / Verification Highlights

- **Go Fuzzing**: 累计 `1,000 万+`（`10M+`）次原生 Fuzz 执行，**0 崩溃**。
- **Go `-race` & 真二进制端到端**: `9/9` Go `-race` 测试包全绿 + `10/10` 真实二进制 `TestReal*` 端到端用例全绿（含 9 会话 52 轮代理回放与 1,000 样本 ABCD 基准门禁）。
- **Web 前端单测**: `29/29` Vitest 测试套件、`175/175` 测试用例全绿。
- **实时浏览器视觉与无障碍验收**: `36/36` Playwright Chromium `--cdp` 实机 Impeccable 巡检零报错、全主题/全视口通过。

---

### 一行命令快速安装 / Quick One-Line Install

- **macOS / Linux**:
  ```bash
  curl -fsSL https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.sh | sh
  ```
- **Windows (PowerShell 5.1+ / 7+)**:
  ```powershell
  irm https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.ps1 | iex
  ```
- 安装完成后推荐按顺序运行：`babel init` → `babel serve` → `babel install`（随时运行 `babel ledger` 查看节省账本，`babel upgrade` 自更新）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包、一键安装脚本与 `SHA256SUMS` 校验清单。前端控制台、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **一键安装脚本 (macOS / Linux)** | `install.sh` | POSIX `sh`，含 `SHA256SUMS` 校验、原子替换与 `PATH` 影子检测 |
| **一键安装脚本 (Windows)** | `install.ps1` | PowerShell 5.1+/7+，含 `SHA256SUMS` 校验、事务锁文件替换与 `PATH` 检测 |
| **完整性校验清单 / Checksums** | `SHA256SUMS` | 全部安装包与安装脚本的 SHA-256 校验值 |
| **macOS Apple Silicon (桌面安装)** | `babel_v2.5.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v2.5.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v2.5.0_macos_arm64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v2.5.0_macos_amd64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v2.5.0_windows_amd64.zip` / `babel_v2.5.0_windows_arm64.zip` | 解压后运行 `babel.exe init` / `babel.exe serve` 或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v2.5.0_linux_amd64.tar.gz` / `babel_v2.5.0_linux_arm64.tar.gz` | 解压后终端运行 `./babel serve`（无桌面可用 `./babel serve --lan`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。
