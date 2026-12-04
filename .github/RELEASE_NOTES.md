## v1.4.0 — 压缩效果与速度升级、透明代理交互式接入向导与「节省看板」可视化 / Compression & Speed Upgrades, Interactive Proxy Guide & Savings Insights

### 更新亮点 / Highlights

- **压缩效果与流式速度升级 / Compression Quality & Streaming Speed**:
  - **长文档分块校验与流水线并发 / Parallel Chunk Compilation & Streaming Validation**: [babel-go/chunk_compile.go](babel-go/chunk_compile.go)、[babel-go/chunk_validate.go](babel-go/chunk_validate.go) 与 [babel-go/compile_stream.go](babel-go/compile_stream.go) 支持长提示词分块并行编译与逐块等义校验，仅回退未通过校验的局部块，同时提供大纲摘要压缩（[babel-go/outline.go](babel-go/outline.go)）与 `local_fast` 本地 `<1ms` 快路径。
  - **高密度方言与缓存加速 / High-Density Dialects & Cache Acceleration**: 优化 [babel-go/dialects.go](babel-go/dialects.go)、[babel-go/validation_cache.go](babel-go/validation_cache.go) 与 [babel-go/negative_cache.go](babel-go/negative_cache.go)，减少重复调用与冷启动等待。
- **透明代理优化与内置交互式「接入向导」 / Transparent Proxy & In-App Interactive Connection Guide**:
  - **`babel wrap` 自动继承上游与复用实例 / Upstream Auto-Inheritance & Instance Reuse**: [babel-go/cli_wrap.go](babel-go/cli_wrap.go) 自动沿用原上游环境变量或官方默认地址，并与 `babel wrap -serve <host:port> -- <cli>` 协同复用运行中代理。
  - **零翻文档的 3 步交互式向导 / Zero-Doc 3-Step Interactive Guide**: [babel-go/ui/proxy.js](babel-go/ui/proxy.js) 与 [babel-go/server.go](babel-go/server.go)（`/api/logs` 新增 `setup` 实时状态）提供按客户端（Claude Code / Codex CLI / Gemini CLI / Cursor·Cline·Cherry Studio / Python·Node SDK / curl）和操作系统（macOS·Linux / Windows PowerShell）分步引导、上游空值一键预填（保存即生效）、首请求确认与内置 FAQ；完整文字手册见 [docs/usage/proxy-quickstart.md](docs/usage/proxy-quickstart.md)。
- **「Babel Night」视觉重构与「节省看板」可视化 / Babel Night UI Redesign & Savings Insights**:
  - **暗夜星穹主题 / Babel Night Theme**: [babel-go/ui/index.html](babel-go/ui/index.html) 与 [babel-go/ui/styles.css](babel-go/ui/styles.css) 对齐 [babel-poster.png](babel-go/assets/babel-poster.png) 深靛蓝星空与薰衣草/冰蓝光效，收敛导航栏与折叠低频策略面板。
  - **「节省看板」（`1h` / `24h` / `7d`）/ Savings Insights Dashboard**: [babel-go/savings_history.go](babel-go/savings_history.go) 与 [babel-go/ui/insights.js](babel-go/ui/insights.js) 按编译台、透明代理实省（仅上游 2xx 采用）与 Dry-Run 潜在可省分账统计并持久化至 `~/.babel_savings.json`，提供 Token 流向比例条、「累计节省 / 每段明细」双模式图表与悬停详情提示卡。

---

### 回归验证 / Regression Verification

- `go vet ./...` 与 `go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过。
- `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **86 / 86 PASS**。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.4.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.4.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.4.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.4.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.4.0_windows_amd64.zip` / `babel_v1.4.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.4.0_linux_amd64.tar.gz` / `babel_v1.4.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
