## v1.5.0 — UI 架构重构、零胶囊细线扁平布局与 AI 零门槛接入引导 / UI Architecture Overhaul, Zero-Capsule Hairline Layout & AI Setup Runbook

### 更新亮点 / Highlights

- **全新侧边栏外壳与零胶囊扁平视觉架构 / Sidebar Shell & Zero-Capsule Hairline UI**:
  - **独立页面架构与全新图标 / Sidebar Navigation & New Raster Logo**: [babel-go/ui/index.html](babel-go/ui/index.html)、[babel-go/ui/shell.js](babel-go/ui/shell.js) 与 [babel-go/web_assets.go](babel-go/web_assets.go) 将顶部导航重构为左侧栏（`编译` / `透明代理` / `节省看板` / `领域库` / `设置`）与底部实时服务状态栏；「设置」与「领域库」升级为独立页面，并更换全新深浅双色光栅 Logo（`babel-logo-dark.png` / `babel-logo-light.png`）。
  - **全站零胶囊、无悬浮卡片堆叠 / Zero-Capsule Hairline Layout Across All Pages**: [babel-go/ui/styles.css](babel-go/ui/styles.css) 清除全站 `999px` 胶囊元素与多余的悬浮圆角卡片，全 5 页统一采用 `1px` 细线分屏/分隔、下划线 Tab 与排版指标流。
  - **三套主题可选 + 默认「星夜」视觉 / Three Themes with Night Default**: 默认启用深蓝星夜（`night`）视觉风格（含海报氛围光层与紫青渐变主操作按钮），并保留曜黑纯黑（`dark`）、浅色（`light`）与跟随系统（`system`）在「设置 → 外观」中自由切换。
- **把项目链接发给 AI 即可自动配通透明代理 / AI-Assisted Zero-Friction Proxy Setup**:
  - **仓库级 AI 操作手册 [`AGENTS.md`](AGENTS.md)**: 把仓库链接直接交给 Claude Code / Codex / Cursor / ChatGPT 等 AI 助手时，AI 将按步骤询问客户端与上游、下载校验对应平台 Release、保存配置、启动代理、配置客户端并执行 `babel doctor` 自检。
  - **页内「复制给 AI 的配置提示词」 / In-App Copy Setup Prompt for AI**: [babel-go/ui/proxy.js](babel-go/ui/proxy.js) 在透明代理「接入向导」中提供一键复制按钮，自动填入本机实时端口、所选客户端/终端系统与上游状态（不含任何密钥）。
  - **精简版中英文 README / Slimmed READMEs**: [README.md](README.md) 与 [README.zh-CN.md](README.zh-CN.md) 聚焦核心定位、安装与透明代理接入，长篇设计说明归档至 `docs/reference/`。

---

### 回归验证 / Regression Verification

- `go vet ./...` 与 `go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过。
- `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **88 / 88 PASS**。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.5.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.5.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.5.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.5.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.5.0_windows_amd64.zip` / `babel_v1.5.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.5.0_linux_amd64.tar.gz` / `babel_v1.5.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
