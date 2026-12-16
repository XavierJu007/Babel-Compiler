## v2.3.0 — Linux 原生 CLI、一键安装/自更新、多编码代理接入与跨轮代码块去重 / Linux-Native CLI, One-Line Installers, Multi-Agent Wiring & Cross-Turn Code Dedup

### 更新亮点 / Highlights

- **Linux 原生子命令 CLI 与双语 TTY 体验 / Linux-Native Subcommand CLI & Bilingual TTY UX (`babel-go`)**:
  - 全面转向子命令优先分发：`babel init`、`babel serve`、`babel status`、`babel upgrade` / `update`（及 `--update`）、`babel install` / `uninstall`、`babel daemon`（`list` / `stop`）、`babel config`、`babel cache`、`babel version`、`babel help [cmd]`、`babel completion`，并保留全部历史单横线 `-flag`（`-serve`、`-lan`、`-app`、`-version`、`-save-config` 等）向后兼容。
  - 新增双语（`zh`/`en` 自动检测 + `--lang`/`BABEL_LANG`）TTY UI、垂直进度轨、`--color`/`--no-color`/`NO_COLOR`/`FORCE_COLOR` 与非 TTY ASCII 降级、全局 `--config`/`BABEL_CONFIG` 路径覆盖及 `babel doctor` 更新检查/守护进程版本漂移诊断。
  - 空参 `babel` 现在输出分组双语帮助并退出（不再意外自动拉起服务器与浏览器）；配置写入路径新增 `loadConfigForWrite()`，拒绝在配置文件损坏时用默认值覆盖。
- **一行命令安装、原子自更新与包管理发布流水线 / One-Line Installers, Self-Update & Tap/Bucket CI Sync (`install.sh`, `install.ps1`, `cmd/babel-release`, `.github/workflows/release.yml`)**:
  - 新增零依赖 POSIX `install.sh`（macOS / Linux）与 Windows PowerShell `install.ps1`（5.1+ / 7+）：免 API 限流的 `/releases/latest` 重定向解析、强制 `SHA256SUMS` 校验、先验证可执行性再原子替换（Windows 支持同卷 `.staging-*` + 占用文件重命名 `.old-*` 事务回滚）、单次遍历 `PATH` 缺失与前置影子二进制诊断、`--uninstall` / `-Uninstall` 安全卸载。
  - 新增 `babel upgrade` 原生自更新引擎：自动识别 Homebrew / Linuxbrew / Scoop / 独立安装 / 开发构建，含 24h 被动更新检查缓存（严格遵守 `DO_NOT_TRACK=1` 与 `BABEL_NO_UPDATE_CHECK=1`）、升级后 `PATH` 校验、受管编码代理配置自动 `--refresh` 与运行中守护进程版本漂移提示。
  - Release 流水线现自动校验并随包发布 `install.sh` / `install.ps1`（纳入 `SHA256SUMS`），Homebrew 配方测试 `babel version` 与 `babel --version`，并支持在配置 `HOMEBREW_TAP_*` / `SCOOP_BUCKET_*` 变量与密钥时自动同步 Tap 与 Bucket（未配置时优雅跳过）。
- **可逆多编码代理一键接入 / Reversible Multi-Agent Wiring (`babel init`, `babel install`, `babel uninstall`)**:
  - `babel init` 交互/零配置向导自动检测已有中转站 URL（带环回防自环保护）、本地 Ollama 与已安装编码代理，支持 `local_only` / `balanced` 预设原子落盘。
  - `babel install` / `uninstall` 内置插件化目标注册表，支持 **Claude Code**、**Codex CLI**（保注释 TOML 精准编辑）、**Gemini CLI**、**OpenCode**（保注释 JSONC 精准编辑）、**Shell** 与 **Cursor**（明示云端代理限制并支持 `--mcp`）；覆盖既有上游/中转 URL 前自动备份至 `~/.babel_runtime/install-state.json` 并回填到 Babel 上游配置，卸载时无损还原。
- **跨轮代码块指纹去重与 `babel mcp` 代理体验打磨 / Cross-Turn Code-Block Fingerprinting Dedup & `babel mcp` Polish (`internal/compression`, `babel-go`)**:
  - 新增跨轮块级 SHA-256 去重（覆盖 fenced code、`codegraph_explore` 与 `Read` 行号块）：严格遵循“显式回指而非静默删减、精确字节 SHA-256 匹配、≥8 行且 ≥160 字节最小块阈值”三条安全铁律，100% 保护 `cache_control` 缓存前缀与 `keep_recent` 活跃轮次，默认在 `balanced` 预设启用。
  - `babel mcp` 新增交互式 TTY 守卫（终端直启打印接入指引而不卡死在 stdin）、精简高信号 `initialize.instructions`，且所有可恢复状态均返回 `isError: false` 与可执行建议。
- **运行时持久化与 UI 健壮性加固 / Runtime Persistence & Embedded UI Hardening (`babel-go`, `internal/telemetry`, `internal/protocol`, `web`)**:
  - 新增跨平台文件锁（`state_lock*.go`）保护多实例并发持久化；修正有损蒸馏诚实说明、Token 分母口径、OpenAI Responses 非流式失败记账与 Dry-Run 只读 GET 语义；同步更新内嵌 React 19 Web 控制台。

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
- 安装完成后推荐按顺序运行：`babel init` → `babel serve` → `babel install`（后续随时执行 `babel upgrade` 自更新）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包与一键安装脚本。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **一键安装脚本 (macOS / Linux)** | `install.sh` | POSIX `sh`，含 `SHA256SUMS` 校验、原子替换与 `PATH` 影子检测 |
| **一键安装脚本 (Windows)** | `install.ps1` | PowerShell 5.1+/7+，含 `SHA256SUMS` 校验、事务锁文件替换与 `PATH` 检测 |
| **macOS Apple Silicon (桌面安装)** | `babel_v2.3.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v2.3.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v2.3.0_macos_arm64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v2.3.0_macos_amd64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v2.3.0_windows_amd64.zip` / `babel_v2.3.0_windows_arm64.zip` | 解压后运行 `babel.exe init` / `babel.exe serve` 或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v2.3.0_linux_amd64.tar.gz` / `babel_v2.3.0_linux_arm64.tar.gz` | 解压后终端运行 `./babel serve`（无桌面可用 `./babel serve --lan`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。
