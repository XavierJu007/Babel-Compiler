## v4.2.0 — 会话时间线与上下文水位监控、项目级压缩规则、一键脱敏周报 / Agent Session Timeline & Watermarks, Workspace Project Rules & Redacted Weekly Savings Report

### 更新亮点 / Highlights

- **Agent 会话级时间线与爆窗预警 / Agent Session Timeline & Context Window Watermark (`internal/telemetry`, `babel-go`, `web`)**:
  - **隐私安全的跨轮会话追踪**: 按 `(protocol, model, session_prefix_hash)` 自动追踪多轮会话（仅保留 12 位 SHA-256 指纹、LRU 上限 128 会话 × 64 轮、零原文留存），计算实时上下文窗口占用率（`window_utilization_pct`）、水位分级（`ok` / `warn >=75%` / `critical >=85%`）、预计剩余轮次（`estimated_turns_remaining`）、缓存命中率、快速档分流率与护栏拦截次数。
  - **全端接入**: 新增 `GET /api/sessions?range=1h|24h|7d`、`/healthz` 水位计数、`babel sessions [--range 1h|24h|7d] [--json]` CLI、`babel top` 终端实时会话条，以及 Web 控制台「数据洞察」页 `SessionTimelinePanel`（双线 SVG Sparkline + 水位告警条）。
- **工作区项目级压缩规则 / Workspace Project Compression Rules (`.babelrules.json` + `.babelignore`)**:
  - **细粒度受控压缩策略**: 支持按文件路径 glob、工具名与角色声明 `preserve` / `skip_distill` / `skeleton` / `aggressive` 动作；严格拒绝符号链接（含祖先目录校验）、限制文件与规则上限、采用线性时间非回溯 glob 匹配，并严守 `cache_control` / `keep_recent` / `local_only` / `passthrough` 安全边界。
  - **CLI 与只读可视化**: 新增 `babel rules <show|init|test>`、`GET /api/rules` 与 Web 控制台「设置」页 `ProjectRulesSection` 只读规则预览面板。
- **一键导出脱敏节省周报 / One-Click Privacy-Redacted Weekly Savings Report (`GET /api/report`, `babel report`, `web`)**:
  - **安全可分享**: 支持 Markdown 与 JSON 导出（`GET /api/report?range=1h|24h|7d|30d&format=md|json`、`babel report [--range ...] [--format md|json] [-o file]` 与「数据洞察」页「导出脱敏周报 MD」按钮），自动脱敏 API 密钥、URL 凭证、PEM 私钥正文、主机用户名/家目录路径与 GFM 裸链接，原子写入 `0600` 权限且拒绝符号链接。
- **承接 v4.0.0 & v4.1.0 核心里程碑 / Built on v4.0.0 & v4.1.0 Foundations**:
  - **全网状跨协议流式网关 & 故障切换**: Anthropic / OpenAI Chat / OpenAI Responses / Gemini 双向流式实时转译与首字节前异构故障切换（含严格不支持特性 HTTP 400 快速失败）。
  - **防失控护栏与复杂度自动降级**: 循环告警/限流、小时与日 USD 预算护栏、默认关闭的可选 `<0.2ms` 快速档模型分流，以及纯 Go 零依赖 `babel top` 与 macOS `Babel.app` 菜单栏护栏提醒。
  - **扩展 `<1ms` 确定性压缩与 100k–200k 大上下文加速**: 覆盖 Go/TS/JS/Python/Rust/Java/C/C++/C#/SQL DDL+批量 INSERT/YAML/JSON Schema & OpenAPI 结构骨架、长 CI 日志锚点折叠与跨轮 `git diff`/目录去重；单遍 RFC-8259 校验直通扫描器在 100k–200k Token 上下文实测 **`~0.49ms`–`0.84ms`**（`1.05 GB/s`）。

---

### 发布验证门禁 / Verification Highlights

- **Go 全量竞态测试**: `go vet ./...` 与 `BABEL_TEST_BINARY=... go test -race ./... -count=1` 全部 9 个包零失败、零竞态通过（含真二进制多轮跨协议回放与 18 会话端到端回放）。
- **压缩评测与回归门禁**: `babel-eval` 全量离线结构校验、18 用例 Parity、18 会话/116 轮 Proxy Replay、1,000 用例及 Golden-200 回归门禁全绿（Arm B `29.64%` / `0.45ms` 均值、Arm D `29.93%` / `0.82ms` 均值，`100%` 字面量与数字保真）。
- **Web 控制台与实机 QA**: `tsc --noEmit`、`37/37` Vitest 文件 / `231/231` 用例全绿、`babel-go/ui/dist` 一致性零差异、`impeccable detect --json == []`、Playwright 实机全主题 (`night`/`dark`/`light`) 与桌面/移动端 (`1440×900`/`390×844`) 零缺陷验收。
- **macOS 原生托盘**: `BabelTray` `arm64` + `x86_64` 双架构 `-O -warnings-as-errors` 编译与 `--smoke-check` 通过。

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
- 安装完成后推荐按顺序运行：`babel init` → `babel serve` → `babel install`（随时运行 `babel top`、`babel sessions`、`babel rules show`、`babel report` 与 `babel upgrade`）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包、一键安装脚本与 `SHA256SUMS` 校验清单。前端控制台、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **一键安装脚本 (macOS / Linux)** | `install.sh` | POSIX `sh`，含 `SHA256SUMS` 校验、原子替换与 `PATH` 影子检测 |
| **一键安装脚本 (Windows)** | `install.ps1` | PowerShell 5.1+/7+，含 `SHA256SUMS` 校验、事务锁文件替换与 `PATH` 检测 |
| **完整性校验清单 / Checksums** | `SHA256SUMS` | 全部安装包与安装脚本的 SHA-256 校验值 |
| **macOS Apple Silicon (桌面安装)** | `babel_v4.2.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v4.2.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v4.2.0_macos_arm64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v4.2.0_macos_amd64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v4.2.0_windows_amd64.zip` / `babel_v4.2.0_windows_arm64.zip` | 解压后运行 `babel.exe init` / `babel.exe serve` 或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v4.2.0_linux_amd64.tar.gz` / `babel_v4.2.0_linux_arm64.tar.gz` | 解压后终端运行 `./babel serve`（无桌面可用 `./babel serve --lan`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。
