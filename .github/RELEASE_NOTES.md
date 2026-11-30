## v1.2.0 — 零 LLM 潜力预检、历史工具输出瘦身、MCP Server、USD ROI 闭环与英文深度压缩 / Zero-LLM Analyzer, Tool-Result Compaction, MCP Server, USD ROI & English Compression

### 更新亮点 / Highlights

- **Tier-0.5 确定性本地无损压缩与字面量预检短路 / Tier-0.5 Deterministic Lossless Compaction & Literal-Heavy Short-Circuit**:
  - [babel-go/local_compress.go](babel-go/local_compress.go) 新增 `<1ms` 零 LLM 无损压缩链：清理终端 ANSI CSI/OSC 转义码、折叠 `\r` 进度刷新帧、代码块外多行及内嵌 JSON 无损紧凑化（`compactInlineJSONSpans`）、XML 标签紧凑化、Markdown 列表缩进与表格对齐压缩，以及未受上游缓存锁定的工具 Schema 样板元数据剪枝（`$schema`、`$comment`、空 `required: []`、`deprecated: false`、空 `examples`/描述及与属性键同名的冗余 `title`）。
  - [babel-go/analyze.go](babel-go/analyze.go) 扫描 fenced code block 与 YAML frontmatter 之外的有效内嵌 JSON 及技术/数字字面量占比（`measureLiteralComposition`、`isLiteralDominatedForAuto`），使高字面量紧凑载荷在 `strategy=auto` 与透明代理（`SkipNonProse`）下直接走 `<5ms` 无损快路径或零消耗直通。
- **历史 `tool_result` 瘦身与 Anthropic 跨段前缀保护 / Historical `tool_result` Compaction & Cross-Section Cache Protection**:
  - 支持对历史轮次（保留最近 2 条）`tool`（OpenAI Chat）、`function_call_output`（OpenAI Responses）、`tool_result`（Anthropic）与 `functionResponse`（Gemini）执行 `<1ms` 本地确定性瘦身（`-compress-tool-results` / Web 策略勾选，受不变式守卫校验）。
  - 严格对齐 Anthropic `tools -> system -> messages` 跨段 Prompt Cache 断点顺序，避免修改断点前内容破坏 KV 前缀缓存。
- **全端零 LLM 前瞻诊断 `babel analyze` & `coding-agent` 自动领域路由 / Zero-LLM Pre-Flight Analyzer & Auto Domain Routing**:
  - 新增 `babel analyze [-f|-glob|-json]`、MCP 工具 `babel_analyze`、HTTP `POST /api/analyze` 与 Web UI「诊断潜力」摘要条（无需 API Key，展示受保护字面量/内嵌 JSON 占比、本地可省空间、推荐策略、估算回本轮次与推荐领域并支持一键启用）。
  - 新增内置 `coding-agent` 领域词典，并支持 `-domains auto` 与请求头 `X-Babel-Domains: auto` 自动匹配高相关专业领域。
- **原生 MCP Server、运维诊断、后台服务与代理归因 / Native MCP Server, Diagnostics, Service Unit & Role/Protocol ROI**:
  - 新增 `babel mcp`（stdio JSON-RPC 2.0，暴露 `babel_compile`、`babel_analyze`、`babel_validate`、`babel_proxy_status`）、`babel doctor [-probe] [-json]` 只读体检、`babel service print|install|uninstall`（macOS launchd / Linux systemd `--user` / Windows 计划任务）以及 `babel wrap` 子进程退出会话 ROI 汇总。
  - 透明代理与 Web 控制台新增 USD 单价估算 ROI（`net_saved_usd`、`roi_multiple`、一键定价预设）、分角色（`system`/`tools`/`tool_result`/`user`）与分协议（`openai`/`anthropic`/`gemini`）节省归因、安全逐行 Diff 对照视图、脱敏 JSON/CSV 会话账单导出及运行时缓存清空。
- **英文高密度压缩锐化与下游 Parity v2 / Sharper English Compilation & Parity v2**:
  - 优化英文系统编译提示词（`composedEnglishCompilerPrompt`）消除单段技术规范膨胀，实现实测英文案例 8/8 全部稳定压缩与编译 SLA 显著改善；`babel-eval parity` 扩充至 14 例并支持 `babel-eval report` 生成独立单文件 HTML 评测报告；同步完善 GitHub CI 与 `babel-release -sync-manifests-from` 自动包清单校验。

---

### 脱敏实机评测摘要 / Sanitized Reference Benchmarks

基于 `auto-deepseek-v4-1-flash`（无思考模式，`reasoning_tokens == 0`，精确计数 `tiktoken-go/tokenizer v0.3.0`，`o200k_base`）：

- **长流程 SOP 严格门禁（`docs/examples/refund-sop.source.txt`，`-strategy auto -gate -no-cache`）**：
  - 严格门禁 **`[PASS]`**：`1329 → 980 tok`（`o200k_base` 精确净省 **-26.3%**）。
- **下游消费任务等价性基准（14 例 `babel-eval parity --live`，`--strategy auto --token-encoding o200k_base`）**：
  - Wave 5 实测：`evaluated_pairs = 14/14`，`compile_errors = 0`，`consumer_errors = 0`；**等价保持率 `parity_preserved_rate = 100%`（`13/13` 保持、`regressed = 0`、`both_failed = 1`）**；精确文本 Token 合计 **`1587 → 1253`（净省 `334 tok`，`-21.05%`）**，英文 8 例 8/8 全部成功压缩（总省 `15.1%`），`compile_latency` `P50 = 1583.9ms`（`<=2000ms` 达标率 `13/14 = 92.9%`）。
  - Wave 5b 预检短路验证：`deploy-canary-gate` 高字面量/内嵌 JSON 载荷由 `1238ms`（`llm_compile`）短路为 **`2.1ms`（`passthrough`，`preserved_pass`）**，其余 13 例均保持 `llm_compile`、`parity_preserved_rate = 100%`（`regressed = 0`），合计 `1587 → 1309`（净省 `278 tok`，`-17.52%`）。
- **全量离线回归套件**：`go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）、`babel-eval`（30 例 + 60 定向反例）、`babel-eval parity`（14 例）全部通过；前端 `ui.test.cjs` + `ui-theme.test.cjs` **80 / 80 PASS**（`0` 象形 Emoji）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.2.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.2.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.2.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.2.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.2.0_windows_amd64.zip` / `babel_v1.2.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.2.0_linux_amd64.tar.gz` / `babel_v1.2.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
