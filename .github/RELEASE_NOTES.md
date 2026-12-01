## v1.3.2 — 多轮深度审计修复、缓存前缀保真与流式热路径优化 / Deep Audit Hardening, Cache Prefix Fidelity & Streaming Hot-Path Optimizations

### 更新亮点 / Highlights

- **安全边界与凭据零泄露加固 / Security Boundaries & Zero Credential Leak**:
  - **请求级 `env:` 与工作区凭据隔离 / Request-Level `env:` & Workspace Secret Isolation**: HTTP 请求级覆盖（`/api/compile`、`/api/compile/stream`、`/api/validate`、`/api/config/test`）禁止传入 `env:VAR` 引用；工作区自动发现的 `./babel.config.json` 默认禁用 `env:` 密钥解析（需显式开启 `BABEL_ALLOW_WORKSPACE_ENV_REFS=true`）；前端 `localStorage` 不再持久化服务地址。
  - **URL 与错误信息全面脱敏 / Comprehensive URL & Error Sanitization**: [babel-go/credential_boundary.go](babel-go/credential_boundary.go)、[babel-go/compiler.go](babel-go/compiler.go)、[babel-go/compile_stream.go](babel-go/compile_stream.go)、[babel-go/config.go](babel-go/config.go) 与 [babel-go/server.go](babel-go/server.go) 统一拦截 userinfo 与凭据查询参数，畸形/不可解析 URL 返回固定占位符 `"[invalid-url]"`，同时保留 UI 正常保存时的原始凭据与非敏感路由参数（如 `api-version`）。
  - **出站安全、实例证明与边界防护 / Outbound Security, Instance Proof & I/O Bounds**: [babel-go/outbound_http.go](babel-go/outbound_http.go) 拦截 IPv6 `%zone` 与 IPv4-mapped metadata IP，直连 `DialContext` 先解析验证再拨号；[babel-go/cli_wrap.go](babel-go/cli_wrap.go) 引入 HMAC 实例挑战证明并固定锚定至 `~/.babel_runtime/`（含非 symlink、属主与权限核验）；代理剥离 `Cookie`/`Set-Cookie`/`Access-Control-*`/上游伪造 `X-Babel-*` 头；`-glob`、`cli_service`、MCP、CSV 导出（含全角公式中和）均补齐安全边界。
- **北极星目标对齐（零语义丢失、缓存前缀零破坏、真实计量）/ North Star Alignment**:
  - **本地无损压缩保真 / Local Lossless Fidelity**: [babel-go/local_compress.go](babel-go/local_compress.go) 不再默认剥离 HTML 注释并修复表格前多行注释被吞的 P0 问题；统一保护 CommonMark 4 空格/Tab 缩进代码块（含 ATX 标题、`* * *` 分隔线后及纯 JSON / 嵌入 JSON 路径）；保留表格硬换行；重复日志折叠强制要求显式诊断级别标签（不误折裸时间戳 CSV）。
  - **跨协议 Prompt-Cache 前缀保护 / Cross-Protocol Prompt-Cache Prefix Protection**: 覆盖 Anthropic 顶层自动缓存 `cache_control`、消息级 `cache_control` 配合数组 `content` / `output[]` 子块、OpenAI Chat / Responses 消息或 `input` 断点触发前置 `instructions` 与 `tools`（含 schema 裁剪）保护，以及按逻辑轮次保护最近工具结果批次。
  - **真实 ROI、结构合同与离线评测可信度 / Honest ROI, Structure Contract & Eval Integrity**: [babel-go/proxy.go](babel-go/proxy.go) 与 [babel-go/proxy_tools.go](babel-go/proxy_tools.go) 修复纯 schema 裁剪 `orig == saved`（100% 节省假象）；仅在上游返回非重定向 `2xx` 后入账采用节省，预算超时/取消/上游失败统一经有界 FIFO `pendingLogOutcomes` 回写终态；流式/非流式并行分块合并后统一校验全文结构合同；[internal/evalrun/parity.go](internal/evalrun/parity.go)、[internal/evalrun/report.go](internal/evalrun/report.go) 与 [internal/evalrun/proxy_replay.go](internal/evalrun/proxy_replay.go) 对齐配对 Token 口径、缺双侧证据记录降级 `unknown`、拒绝 `200 {}`、采用未舍入 `*_exact` USD 判定回本点，并在外部上游无法观测转发字节时诚实输出 `null`。
- **核心热路径与流式性能优化 / Core Hot-Path & Streaming Performance**:
  - **确定性守卫全面线性化 / Linear-Time Deterministic Guards**: [babel-go/guards_modal.go](babel-go/guards_modal.go)、[babel-go/guards_numeric.go](babel-go/guards_numeric.go) 与 [babel-go/guards_literal.go](babel-go/guards_literal.go) 通过 `256` 字节有界窗口、双指针与哈希索引消除密集文本下的 `O(n²)` 退化。
  - **流式零逐块分配与写期限均摊 / Zero-Per-Read Idle Timer & Amortized Write Deadlines**: [babel-go/outbound_http.go](babel-go/outbound_http.go) 将 `idleTimeoutBody` 重构为每条响应单复用定时器 + 原子活跃时间戳；[babel-go/proxy_http.go](babel-go/proxy_http.go) 新增 `proxyDeadlineWriter` 按 `timeout/4` 均摊刷新下游写期限并处理 `FlushError`；环境代理模式保持零 DNS 阻塞以保障长连接与企业代理可用性。
  - **消除重复刷盘、重复掩码与队列无界 / Cache Flush, Mask Reuse & Queue Budgets**: 消除热双命中每 500ms 磁盘写放大；异步日志与影子预热队列增加 `16 MiB` 在途字节预算；[babel-go/local_compress.go](babel-go/local_compress.go) 复用/懒构建保护掩码并跳过无 `\r` 重复扫描。

---

### 回归验证 / Regression Verification

- **静态检查与单元测试**：
  - `go vet ./...`（Windows）与 `GOOS=linux GOARCH=amd64 go vet ./...`（Linux 交叉校验）全仓通过（0 警告）。
  - `go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过，包含 [babel-go/audit_remediation_test.go](babel-go/audit_remediation_test.go) 覆盖 Round-1 ~ Round-5 及热路径优化的全部回归测试。
  - `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **83 / 83 PASS**。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.3.2_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.3.2_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.3.2_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.3.2_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.3.2_windows_amd64.zip` / `babel_v1.3.2_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.3.2_linux_amd64.tar.gz` / `babel_v1.3.2_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
