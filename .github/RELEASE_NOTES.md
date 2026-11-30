## v1.3.1 — 安全边界加固与核心热路径性能优化 / Security Hardening & Hot-Path Performance Optimizations

### 更新亮点 / Highlights

- **安全边界与资源上限加固 / Security Boundaries & Resource Limits (SEC-1 ~ SEC-6)**:
  - **出站 SSRF 与代理自环防护 / Outbound SSRF & Self-Loop Protection**:
    - `validateOutboundDestination`（[babel-go/outbound_http.go](babel-go/outbound_http.go)）即使在使用 `https://` 时也会拒绝链路本地单播（`169.254.0.0/16`、`fe80::/10`）、链路本地组播及未指定地址（`0.0.0.0`、`::`）字面量 IP。
    - `isProxySelfTarget`（[babel-go/proxy_http.go](babel-go/proxy_http.go)、[babel-go/proxy.go](babel-go/proxy.go)、[babel-go/proxy_gemini.go](babel-go/proxy_gemini.go)）在不额外添加上游请求头的前提下，对指向自身的转发请求在拨号前返回 HTTP `508`（`Loop Detected`）。
  - **MCP 与代理日志有界保护 / Bounded MCP Input & Proxy Logs**:
    - `readBoundedMCPLine`（[babel-go/cli_mcp.go](babel-go/cli_mcp.go)）将 MCP stdio 单行读取上限设为 `8 MiB`，丢弃超长行保持流同步并返回 JSON-RPC `-32600` 错误。
    - `redactProxyLog` 与 `insertProxyLog`（[babel-go/proxy_logs.go](babel-go/proxy_logs.go)）在完成敏感凭据脱敏后，按 UTF-8 字符边界将日志载荷截断至 `64 KiB`（`maxProxyLogTextBytes`）。
  - **权限、路径穿越、透传上限与递归保护 / Permissions, Traversal, Passthrough Cap & Recursion Depth**:
    - `writeConfigFile`（[babel-go/config.go](babel-go/config.go)）与 `saveDiskCache`（[babel-go/cache.go](babel-go/cache.go)）显式执行 `0600` 文件权限，[babel-go/cli_service.go](babel-go/cli_service.go) 收紧至 `0700` / `0600`。
    - `runCLIGlobBatch`（[babel-go/cli_tools.go](babel-go/cli_tools.go)）增加 `resolveContainedOutputPath` 防止 `-glob` 输出路径穿越；`localHTTPGuard`（[babel-go/local_http_guard.go](babel-go/local_http_guard.go)）为非 JSON 的 `/v1/*` 与 `/v1beta/*` 透传路由增加 `>= 64 MiB` 请求体上限；`compactJSONSchemaNode`（[babel-go/local_compress.go](babel-go/local_compress.go)）限制 Schema 递归深度为 `maxSchemaTraversalDepth`（`16`）。
- **核心热路径性能优化 / Hot-Path Performance Optimizations (PERF-1 ~ PERF-5)**:
  - **Tool Schema 免序列化快跳 / Zero-Marshal Schema Fast Skip**: `hasPrunableToolsListSchemas`（[babel-go/proxy_tools.go](babel-go/proxy_tools.go)）与 `hasPrunableJSONSchema`（[babel-go/local_compress.go](babel-go/local_compress.go)）在 `json.Marshal` / 深拷贝前快速检测并返回无须瘦身的 Schema。
  - **线性时间 JSON 扫描与零分配预检 / Linear JSON Scanning & Zero-Alloc Pre-Checks**: `scanBalancedJSONEndBudget`（[babel-go/local_compress.go](babel-go/local_compress.go)、[babel-go/analyze.go](babel-go/analyze.go)）通过 `64 KiB` 跨度、`64` 层嵌套与 `max(256 KiB, 2*len)` 每文档扫描预算防止恶意或畸形大括号触发 O(N^2) 退化；`hasCandidateBannerLine` 与 `hasConsecutiveRepeatedLines` 为常规输出绕过代码掩码与行切分堆分配。
  - **缓存哈希与 `/healthz` 去重 / Validation Hash Caching & `/healthz` Dedup**: `expectedPromptHashForMode` 与 `makeValidationCacheKey`（[babel-go/validation_cache.go](babel-go/validation_cache.go)）使用 `sync.Once` 缓存提示词摘要并在同凭据时复用哈希；`/healthz`（[babel-go/server.go](babel-go/server.go)）复用 `effProfile` 调用 `proxyROISummaryForProfile` 消除重复 `loadConfig()`。
- **静态检查修复 / CI Static Check Fix**: 修复 [internal/evalrun/proxy_replay_test.go](internal/evalrun/proxy_replay_test.go) 中 `faultyProxy` 回调内 HTTP 响应错误检查顺序，消除全仓 `go vet ./...` 告警。

---

### 回归验证 / Regression Verification

- **静态检查与单元测试**：
  - `go vet ./...` 全仓通过（0 警告）。
  - `go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过，覆盖 `SEC-1..6` 与 `PERF-1..3` 新增单测。
  - `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **81 / 81 PASS**。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.3.1_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.3.1_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.3.1_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.3.1_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.3.1_windows_amd64.zip` / `babel_v1.3.1_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.3.1_linux_amd64.tar.gz` / `babel_v1.3.1_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
