## v1.8.0 — React 19 控制台全面重构、6x 编译引擎提速与全链路稳定性加固 / React 19 UI Overhaul, 6x Engine Speedup & Full-Stack Hardening

### 更新亮点 / Highlights

- **持久化历史审计面板 / Persistent History Audit Tab (`/api/history`)**:
  - **跨重启 30 天脱敏审计库 / Cross-Restart 30-Day Redacted Audit Store**: 新增 `~/.babel_audit_history.json`（工作区模式 `./babel.audit_history.json`），以 `0600` 原子写入保存透明代理与编译台记录；默认上限 2000 条 / 16 MiB、30 天过期自动清理，采用 SHA-256 内容寻址去重池与最旧超限正文可控回收，并在入库与加载前强制执行凭据脱敏（不受实时日志脱敏开关影响）。
  - **独立时间线与审计导出 / Dedicated Timeline, Filters & Safe Export**: 新增「历史记录」侧边栏视图，支持按时间范围（`1h`/`24h`/`7d`/`30d`）、来源（透明代理 / 编译台）、协议、决策状态与关键词检索分页浏览、按需加载原文/输出对照 Diff，以及带公式注入中和的 JSON / CSV 脱敏导出；清空实时「拦截记录」（`DELETE /api/logs`）不会误删持久化审计库。
- **React 19 模块化 Web 控制台重构 / Modular React 19 Web Console**:
  - **六大工作区 + 5 卡遥测条与 3 步实时管线 / Six Workspaces, 5-Card Telemetry & Live 3-Step Pipeline**: 基于 React 19 + TypeScript + Vite 构建并内嵌于 `babel-go/ui/dist`，提供可折叠侧边栏（`[` 切换、`⌘K` 命令面板、`?` 快捷键参考、`Night`/`Dark`/`Light` 三主题）与 6 个工作区（透明代理、节省看板、历史记录、提示词编译、领域库、设置）；「透明代理」集成 5 张核心遥测卡（累计请求、采纳率、已采用节省 Token、预估节流 / 编译延迟、熔断器状态）、3 步代理管线可视化、7 种客户端 60 秒接入引导、Three.js 语义晶格与分页按需详情 Diff 流。
- **高并发自适应调度与三层优先级队列 / Adaptive Concurrency, 3-Tier Warmup Queue & Failover**:
  - **AIMD 自适应并发 + 单飞合并 + 备用编译分流 / AIMD Pacing, Chunk Singleflight & Fallback Profile**: 引入基于信号量与延迟/429 背压信号的动态并发调窗、3 级优先级异步预热队列与可观测低优卸载（`queue_depth` / `shed_total`）、高优先分块并发去重（`singleflight`），以及编译服务熔断时的 `fallback_profile` 自动备用分流与可视化状态展示。
- **可选 Coding Agent 深度优化与代理可靠性增强 / Opt-In Coding Agent Optimizations & Reliability Fixes**:
  - **默认保守 + 策略开关 / Conservative Defaults + Policy Toggles**: 在代理配置（`proxy_speed`）、实时控制栏与 `X-Babel-*` 请求头中新增可选开关（`compress_developer`、`auto_repair_literals`、`compress_tool_descriptions`、`tool_result_distill` `off`/`epoch`/`aggressive`），默认全部保守关闭以保护 90%+ 上游 Prompt Cache 前缀命中，支持按需启用；同步完善 CORS 允许头、代理日志指标口径与 SSE/上游异常记录完整性。

---

### 回归验证 / Regression Verification

- `CGO_ENABLED=0 go vet ./...` 与 `CGO_ENABLED=0 BABEL_TEST_BINARY="$PWD/bin/babel" go test -race ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过，包含 `audit_history_test.go`、`proxy_coding_agent_opt_test.go`、`proxy_reliability_test.go` 与内嵌资源/CSP 校验 `web_assets_test.go`。
- `./bin/babel-eval`、`./bin/babel-eval parity` 与 `./bin/babel-eval proxy-replay` 离线结构与回放门禁通过。
- `cd web && npm run typecheck && npm test && npm run build` 全部通过（TypeScript 严格校验、**12 个 Vitest 测试文件 / 70 项测试 PASS**，以及 `babel-go/ui/dist` 零外链 CSP 产物构建；移除 `@react-three/drei` 依赖并实现条件 ETag `304` 缓存与无障碍焦点管理）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.8.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.8.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.8.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.8.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.8.0_windows_amd64.zip` / `babel_v1.8.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.8.0_linux_amd64.tar.gz` / `babel_v1.8.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel`（无桌面可用 `./babel -lan` 或 `./babel -serve 0.0.0.0:18080`） |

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
