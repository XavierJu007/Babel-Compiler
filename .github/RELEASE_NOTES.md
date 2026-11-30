## v1.2.1 — 透明代理增强、英文标题并发分块、运维体检与精确 Token 计量对齐 / Proxy Enhancements, EN Parallel Chunking, Diagnostics & Exact Proxy Accounting

### 更新亮点 / Highlights

- **英文多章节标题并发分块提速 / Heading-Aware English Parallel Chunking**:
  - [babel-go/chunk_compile.go](babel-go/chunk_compile.go) 针对包含 `>= 2` 个顶层标题的英文多章节 Prompt（`> 1500` runes）新增按代码块/引文外标题边界的安全分段（`autoHeadingSectionChunkThresholdEN=1500`、`target=500`、`minTail=280`），在不误拆平铺长文的同时让 1500–2800 字符英文 Agent 规范自然进入并行分块编译。
- **透明代理策略、无损瘦身与精确计量对齐 / Proxy Defaults, Deeper `tool_result` Compaction & Exact Token Accounting**:
  - [babel-go/proxy_speed.go](babel-go/proxy_speed.go) 与 [babel-go/server.go](babel-go/server.go) 为服务端默认启用 `proxy-domains=auto`，新增可配 `-tool-result-keep`（`0..20`）与 Web 控制台实时切换；`babel wrap` 修复 `-q` 静默复用并打印 `[DRY-RUN]` / `[LIVE]` 启动模式摘要。
  - [babel-go/local_compress.go](babel-go/local_compress.go) 与 [babel-go/proxy_tools.go](babel-go/proxy_tools.go) 深化历史 `tool_result` `<1ms` 无损瘦身（装饰分隔横幅、宽空格对齐列折叠、连续重复日志行折叠），Dry-Run 观察模式同步测算未受缓存锁定的工具 Schema 剪枝收益。
  - [babel-go/proxy.go](babel-go/proxy.go)、[babel-go/proxy_tools.go](babel-go/proxy_tools.go) 与各协议适配器统一按方案配置的 `TokenEncoding`（`o200k_base` / `cl100k_base` / `estimate`）计量 `X-Babel-Saved-Tokens`、Schema 剪枝节省及角色归因；`/healthz` `roi` 新增 `token_encoding` 与 `measurement_kind` 标注。
- **CLI、服务单元、体检与 MCP 加固 / CLI `service`, `doctor` & `mcp` Hardening**:
  - [babel-go/cli_service.go](babel-go/cli_service.go) 为 `babel service print|install` 补齐 `-proxy-domains`、`-tool-result-keep`、`-compile-budget` 与 `-upstream-url/-upstream-openai/-upstream-anthropic/-upstream-gemini` 参数及安全校验。
  - [babel-go/cli_doctor.go](babel-go/cli_doctor.go) 补全运行态代理 `[LIVE]`/`[DRY-RUN]`/`domains`/P95/熔断器状态检测、关联 `audit_profile`/`reader_profile` 凭据与出站检查，并与 `maxCacheBytesLimit()`（默认 32 MiB）对齐缓存完整性校验上限。
  - [babel-go/cli_mcp.go](babel-go/cli_mcp.go) 新增 `-timeout` 与单次调用 `timeout_sec`（默认 60s、上限 600s）防止上游卡顿阻塞 stdio 会话，并在 `babel_compile.domains` 描述中补充 `"auto"` 用法提示；并行分块工作协程上限提高至 `6`。
- **评测集扩展 / Expanded Parity Dataset**:
  - [eval/parity_cases.jsonl](eval/parity_cases.jsonl) 扩展至 16 例（含长英文 coding playbook 与长中文故障手册）。

---

### 验证状态 / Verification

- `go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过。
- `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` 前端 81/81 测试全部通过（0 象形 Emoji）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.2.1_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.2.1_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.2.1_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.2.1_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.2.1_windows_amd64.zip` / `babel_v1.2.1_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.2.1_linux_amd64.tar.gz` / `babel_v1.2.1_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
