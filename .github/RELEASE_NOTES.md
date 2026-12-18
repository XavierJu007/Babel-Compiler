## v2.4.0 — 全栈性能跃升、编译器/安全/跨平台加固与轻量 Web 控制台 / Full-Stack Performance Leap, Compiler/Security/Cross-Platform Hardening & Lean Web Console

### 更新亮点 / Highlights

- **全栈核心运行时与算法性能跃升 / Core Runtime & Algorithmic Performance (`babel-go`, `internal/*`)**:
  - 经两轮实测 `pprof` 驱动深度优化：120 KB 病态围栏扫描提速 `2,707×`（`1,875ms → 0.69ms`），数值守卫提速 `174×–204×`，100k 历史查询提速 `50.3×`，360 行代码工具蒸馏提速 `17.0×`（`-59%` 内存分配），5k 审计日志大小写折叠 SIMD 搜索提速 `8.5×`，100 轮 Agent 长对话提速 `4.42×`（`-84.7%` 内存），80 个 MCP 工具 warm 快路径提速 `2.95×`（`-94.1%` 内存），环形缓冲区账本持久化降低 `-97.1%` 内存分配，2 MB 透传减少 `-97.2%` 堆分配，2 MB SWAR JSON 修补提速 `2.13×`（`2.4 GB/s`），以及 CLI 懒加载启动（热启动中位数 `-29%`）。
- **代理策略、编译器、代码块去重与多模态精准性 / Proxy, Compiler, Coding-Agent Dedup & Multimodal Accuracy (`babel-go`, `internal/compression`, `internal/protocol`, `internal/verification`)**:
  - 统一运行时预设单一真源，彻底修复 `--preset local_only` 误调编译器 LLM 问题；`code_block_dedup` 覆盖 `Read`/`codegraph_explore`/围栏代码块，使编程代理场景压缩率跃升 14×。
  - 新增按目标隔离的熔断器与自动修复负缓存记忆化，防止重复修复请求；流式编译增加 SSE 错误帧与断流保护以防截断污染磁盘缓存；分块器避开 YAML frontmatter 与多行原始 JSON；支持故障转移计费优先级修正与校验请求头透传；修正 Anthropic `document`、OpenAI Responses 截图与 Gemini `promptFeedback`/snake_case 用量多模态记账；新增 23 个原生 Go Fuzz 目标（累计 `2,055` 万+ 次执行，0 崩溃）。
- **安全、持久化与生命周期加固 / Security, Persistence & Lifecycle Hardening (`babel-go`, `internal/telemetry`)**:
  - `babel daemon` 通过 HMAC `/healthz` 与进程可执行文件校验防止回收 PID 误杀；全链路脱敏覆盖 Inspector/历史记录/前端导出；状态锁防御 symlink，原子写补齐 `fsync`；SSRF 拦截扩展至 IPv6 NAT64（`64:ff9b::/96` / `64:ff9b:1::/48`）、6to4 与 IPv4-translated 元数据地址；`.tar.gz` 升级包增加解压上限与条目防炸弹；SemVer 2.0.0 比较器满足严格全序；修复 `/api/test/proxy` 断流 `http.ErrAbortHandler` 恢复、`openBrowser` 僵尸子进程回收与 `MemoryLedgerStore.Load` 负值/预分配边界。
- **跨平台 CLI、MCP、Docker 与一键安装器打磨 / Cross-Platform CLI, MCP, Docker & Installers (`babel-go`, `Dockerfile`, `docker-compose.yml`, `.dockerignore`, `install.sh`, `install.ps1`, `cmd/babel-release`)**:
  - 修复 Claude/Gemini 双文件接入部分失败原子回滚、Windows UTF-8 BOM 兼容 TOML/JSON/JSONC/dotenv、`/dev/null` TTY 误判、损坏配置文件在 `doctor`/`config`/`status` 中的错误显式上报、Windows 服务 `Register-ScheduledTask` 脚本引号与 MCP JSON-RPC 2.0 标准错误码（`-32700`/`-32600`）。
  - 修复 `docker-compose.yml` 空 `environment:` 解析失败与 `Dockerfile` v2.3+ 全子命令分发/无代理健康检查/内嵌 `VERSION`，完善 `.dockerignore` 与 `START_HERE.txt`；修正 `install.sh` 的 POSIX `dash` 信号捕获/引用/相对软链影子误报与 `install.ps1` 盘符根路径/`REG_EXPAND_SZ` 保留。
- **轻量级内嵌 Web 控制台与无障碍精修 / Lean Embedded Web Console & Accessibility (`web`, `babel-go/ui/dist`)**:
  - 移除仅用于 2px 标签下划线的 `125 KB` `motion` 急切分包（首屏 JS gzip `-25.6%`），消除 `DraftsContext` 的 10 Hz 全局重渲染风暴；修复 `dark` 主题 WCAG AA 与 1.4.11 图标对比度（`--accent-fg` `7.19:1`）、`HALF-OPEN`/失败编译/零流量/混合计量的诚实展示、`HistoryPage` 快速切换中止竞态与 WebGL 探测释放，补全 ARIA 语义并确保 6 页 × 3 主题 × 4 视口零 `<12px` 字号及零控制台报错。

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
| **macOS Apple Silicon (桌面安装)** | `babel_v2.4.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v2.4.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v2.4.0_macos_arm64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v2.4.0_macos_amd64.tar.gz` | 终端运行 `./babel init` / `./babel serve`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v2.4.0_windows_amd64.zip` / `babel_v2.4.0_windows_arm64.zip` | 解压后运行 `babel.exe init` / `babel.exe serve` 或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v2.4.0_linux_amd64.tar.gz` / `babel_v2.4.0_linux_arm64.tar.gz` | 解压后终端运行 `./babel serve`（无桌面可用 `./babel serve --lan`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。
