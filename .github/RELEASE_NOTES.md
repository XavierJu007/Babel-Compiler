## v2.6.0 — 按请求聚合可观测视图、抽屉内同请求块切换、第四轮引擎性能优化与 12 会话真实回放评测 / Request-Grouped Observability UI, Engine Perf Round 4 & 12-Session Replay Eval

### 更新亮点 / Highlights

- **按请求聚合可观测视图与同请求块切换检查器 / Request-Grouped Observability UI & Sibling-Block Inspector (`web`, `babel-go/ui/dist`)**:
  - **按请求聚合与平铺切换**: 「透明代理」实时请求流（`LiveRequestList`）与「历史记录」（`HistoryPage`）均默认启用 `按请求聚合` 视图并提供 `按块展开` 切换，支持内联展开同请求子块行与完整键盘导航（`↑`/`↓`/`←`/`→`/`Enter`）。
  - **三层零重复计数请求汇总**: 聚合行采用严格三层优先级（请求级 `metering` → `max(est_orig_tokens/real_prompt_tokens)` / 单次 `block_reasons` → 分块兜底；延迟取同请求 `max(elapsed_ms)`），彻底消除多块请求 Token 与耗时重复计数。
  - **抽屉内同请求块切换器（In-Drawer Sibling-Block Switcher）**: `RequestInspectorDrawer` 内置同请求块切换条，切换子块时按需懒加载详情并仅在原文对比区显示局部骨架屏，保持请求级瀑布时间线与计量详情稳定不闪烁。
- **第四轮核心引擎性能优化 / Engine Performance Round 4 (`v2.5.0` → `v2.6.0`, `babel-go`, `internal/compression`, `internal/verification`)**:
  - **代理 Schema 剪枝与 JSON 解析热路径**: 单遍扫描 `pruneJSONSchemaInPlaceWithReach` + 池化撤销切片（`schemaUndoPool`）+ 容器容量提示 `parseObjectWithHint` + 扩展常见 JSON Schema/协议字符串驻留，在 OpenAI Chat / Responses / Anthropic / Gemini 真实负载上再削减约 **~45 KB/op（-11% 至 -12%）** 与 **~445 allocs/op（-20% 至 -23%）**。
  - **本地压缩与蒸馏热路径**: `ScanTextFeatures` 提速 **5×**；线性 ANSI 剥离扫描器提速 **5.6×**（**-74% B/op**、**-93% allocs**）；非反射 `parseSingleJSONDocument` 提速 **7×**（**-71% allocs**）；`cold_system_prompt_15kb` 内存下降 **-45% B/op**；`cold_distill_15turn_history_epoch` 降低 **-28% B/op / -34% allocs**。
- **2025–2026 现代编码代理端到端回放评测 / End-to-End 2025–2026 Coding-Agent Replay Eval (`eval/proxy_sessions.jsonl`, `internal/evalrun`)**:
  - 将 `eval/proxy_sessions.jsonl` 扩充至 **12 会话 / 64 轮**，新增 Codex Responses 现代工具会话、Claude Code XML 去重 + FastMCP + 自动缓存会话，以及 Gemini 2.5 签名块 / `functionResponse.parts` 蒸馏会话。
  - 真二进制端到端线协议不变量校验全绿：**`11/11 TestReal*`** 通过、整体 Token 节省 **`61.9%`**、**`0`** 次缓存前缀破坏。

---

### 实测性能提升 / Verified Performance Highlights (`v2.5.0` → `v2.6.0`)

| 优化项 / Benchmark Area | `v2.5.0` → `v2.6.0` 实测收益 / Measured Delta |
| :--- | :--- |
| **4 协议代理热路径** (`OpenAI / Responses / Anthropic / Gemini`) | **~-45 KB/op (-11% to -12%)** · **~-445 allocs/op (-20% to -23%)** (`pruneJSONSchemaInPlaceWithReach` + `schemaUndoPool` + `parseObjectWithHint` + JSON interning) |
| **`parseSingleJSONDocument` (non-reflection JSON parser)** | **7× faster** · **-71% allocs** |
| **Linear ANSI stripper** | **5.6× faster** · **-74% B/op** · **-93% allocs** |
| **`ScanTextFeatures` (ASCII table scan)** | **5× faster** |
| **`cold_system_prompt_15kb`** | **-45% B/op** |
| **`cold_distill_15turn_history_epoch`** | **-28% B/op** · **-34% allocs** |

---

### 发布验证门禁 / Verification Highlights

- **Web 前端单测**: `30/30` Vitest 测试文件、`190/190` 测试用例全绿。
- **实时浏览器视觉与无障碍验收**: `36/36` Playwright Chromium `--cdp` 实机 Impeccable 巡检零报错、全主题/全视口通过。
- **端到端真二进制回放与线协议门禁**: `11/11` `TestReal*` 端到端套件全绿（`12` 会话 / `64` 轮，`61.9%` 综合 Token 节省，`0` 次缓存前缀破坏）。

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
| **macOS Apple Silicon (桌面安装)** | `babel_v2.6.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v2.6.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v2.6.0_macos_arm64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v2.6.0_macos_amd64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v2.6.0_windows_amd64.zip` / `babel_v2.6.0_windows_arm64.zip` | 解压后运行 `babel.exe init` / `babel.exe serve` 或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v2.6.0_linux_amd64.tar.gz` / `babel_v2.6.0_linux_arm64.tar.gz` | 解压后终端运行 `./babel serve`（无桌面可用 `./babel serve --lan`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。
