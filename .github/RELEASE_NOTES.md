## v1.3.0 — 多轮透明代理回放基准与完整缓存前缀验证 / Multi-Turn Proxy Replay Benchmark & Cache-Prefix Verification

### 更新亮点 / Highlights

- **全新 `babel-eval proxy-replay` 多轮代理回放基准 / New Multi-Turn Transparent Proxy Replay Benchmark**:
  - [eval/proxy_sessions.jsonl](eval/proxy_sessions.jsonl) 新增并内嵌 3 组真实感多轮 Agent 累计会话（共 **26 轮**）：
    1. `coding-agent-openai-10t`（OpenAI 10 轮）：3 章节英文 Coding Agent 系统规范 + 含样板元数据的多工具 Schema + 含 ANSI/进度刷新帧/装饰横幅/宽对齐列/重复日志的历史 `tool` 输出；
    2. `claude-agent-anthropic-10t`（Anthropic 10 轮）：`tools` + `system[0]` Ephemeral Cache 断点（T1–T5）及在 T6 向前递增扩展至 `messages[2]` 的跨段断点前缀保护与断点后历史 `tool_result` 瘦身；
    3. `incident-ops-openai-6t`（OpenAI 6 轮）：中文核心支付 P0/P1 值班手册系统提示词与多轮网关指标/日志瘦身。
  - [internal/evalrun/proxy_replay.go](internal/evalrun/proxy_replay.go) 支持离线结构校验（`go run ./cmd/babel-eval proxy-replay`，0 网络请求）与带 `--mock-upstream` 的端到端在线回放，逐轮校验受 `cache_control` 保护的字节级前缀 SHA-256 稳定性，采集字节级压缩比、`X-Babel-*` 节省量、`/healthz` 服务遥测增量及累计 USD 回本拐点（`break_even_turn`）。
- **真实二进制多轮代理集成门禁 / Real-Binary Proxy Replay Integration Gate**:
  - [internal/evalrun/service_integration_test.go](internal/evalrun/service_integration_test.go) 新增 `TestRealProxyReplayAgainstBabelBinary`，直接在 CI 中面向实际构建的 `babel` 二进制跑通 26 轮 OpenAI/Anthropic 会话回放并强断言零错、零缓存前缀篡改与历史 `tool_result` 瘦身生效（继承 `v1.2.1` 全部英文标题并发分块、`babel service` / `doctor` / `mcp` 加固及精确代理计量能力）。

---

### 真实构建二进制回放与回归验证 / Real-Binary Replay & Regression Summary

- **真实 `babel.exe` 本地 Fixture 回放实测（`TestRealProxyReplayAgainstBabelBinary`，上游编译器与消费上游均使用本地确定性 mock fixture，`o200k_base`，`consumer=$3.0/1M`）**：
  - `sessions = 3` · `total_turns = 26` · `error_turns = 0`（`adopted_turns = 24`，`passthrough_turns = 2`）
  - **缓存前缀完整性**：`cache_prefix_checks = 10` · **`cache_prefix_violations = 0`** · `cache_prefix_protected_total = 10`
  - **代理节省与回本**：线上传输字节 `145,160 → 128,937 B`（净缩减 **`11.18%`**），累计节省 **`3,453 tok`**，`tool_result_compacted_total = 45`，`cache_hit_total = 23`，vs 本地 mock 编译器开销净节省 **`+813 tok`**（`$+0.018352` USD，`break_even_turn = 1`），`compile_latency_ms` `p50 = 8ms` / `p95 = 13ms`
- **全量测试套件**：`go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过；`node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **81 / 81 PASS**。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.3.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.3.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.3.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.3.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.3.0_windows_amd64.zip` / `babel_v1.3.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.3.0_linux_amd64.tar.gz` / `babel_v1.3.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
