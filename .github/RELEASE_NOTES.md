## v2.1.0 — 架构模块化、可信成本账本、可解释请求检查器与 1,000-Case 四臂评测体系 / Modular Architecture, Reconciled Cost Ledger, Request Inspector & 1,000-Case 4-Arm Benchmark

### 更新亮点 / Highlights

- **可信成本账本与统一事件体系 / Reconciled Cost Ledger & Event Bus (`internal/telemetry`)**:
  - **四维指标严格分离 / Strict Metric Separation**: 彻底拆分「实际代理节省 (`proxy_actual`)」「编译台文本缩减 (`compiler_workbench`)」「Dry-Run 潜在节省 (`dry_run_potential`)」与「净成本节省 (`net_savings`)」，零节省原文透传请求计入全量流量分母，并区分全量节省率与命中后平均压缩率。
  - **独立 `ModelCallCompleted` 与请求时价格快照 / Independent Model-Call Cost Events & Pricing Snapshots**: 准确归集同步编译、后台异步预热、备用模型、Validator 与 Reader 的实际模型调用费用；支持按请求时价格快照与发送/原始/节省/定价维度追溯计量精度（`operating_cost_complete`、`unknown_operating_cost_calls`、`sent_provider_requests` / `sent_estimated_requests`）；上游失败或 SSE 无终止标记提前断流不再计入已实现节省。
  - **Session 与持久化账本作用域分离 / Session vs Persistent Ledger Scopes**: 明确区分当前进程 `session_roi`（O(1) 增量累加器 + 完整生命周期计数）与跨重启持久化 `ledger_roi`（含容量裁剪后的 Rollup 聚合与 `LedgerCoverage` 覆盖率披露），并提供 `persistence_health` 读写健康状态监控。
- **产品体验升级与运行时状态治理 / Product Experience Upgrade & Runtime Governance (`web/`)**:
  - **统一运行态与断连保护 / Unified RuntimeState & Offline Guard**: 单调 `snapshot_seq` + `instance_id` 权威排序与退役实例防回切，断连时立即移除旧活跃状态标签、显示最后同步时间并禁用在线操作。
  - **自适应首屏与 390px 窄屏优先布局 / Adaptive Proxy Home & Mobile Priority**: 首次无流量自动展示 3 步接入引导（动态适配自定义 `-serve <host:port>`），有流量后切换为首屏直达 KPI → 拓扑 → 实时请求的紧凑控制台；390px 窄屏零横向溢出。
  - **Request Inspector 与 Why Not Compressed**: 右侧检查抽屉展示「原文对比 / 处理过程 / 计量详情」、真实阶段耗时与校验尝试轨迹（`schema_structural_guards`、`adopted_after_repair`、`reused_validation`、`reused_rejection`、`duplicate_backref`）、结构化未采用原因与成本瀑布看板。
  - **Dry-Run 实验室、设置页 7 模块与按需 3D / 低功耗模式**: 严格区分 `stop`（保持透传 `passthrough`）与 `enable_compression`（启用实时压缩 `active`）；设置页渐进式拆分为 7 大模块与 3 套策略预设（`local_only` / `balanced` / `custom`）；路由级懒加载与按需 3D 晶格，彻底移除首屏 Three.js `modulepreload`，并支持工作区内存草稿保留与低功耗模式。
- **模块化单体与共享生产压缩内核 / Modular Monolith & Shared Production Kernel (`internal/`)**:
  - 拆出独立业务包 `internal/compression`、`internal/protocol`、`internal/verification`、`internal/pipeline`、`internal/telemetry`，生产代理与离线评测共同复用同一套确定性本地压缩与保护器内核。
  - 上游与编译模型彻底解耦（未配置 `-upstream-openai` 时显式返回 HTTP 400），提供三类独立诊断接口（`/api/test/upstream`、`/api/test/compiler`、`/api/test/proxy` 分级结果）与原子 `expected_instance_id` + `expected_policy_revision` 策略 CAS 保护。
- **Babel Benchmark v1（1,000 样本）与统一发布流水线 / 1,000-Case Benchmark & Unified Release CI**:
  - 在 `eval/` 与 `internal/evalrun/` 新增覆盖 8 大场景的 1,000 样本基准数据集、200 样本 Golden Set 索引与 A/B/C/D 四臂评测器（支持离线确定性 27 项门禁与实机 `proxy-e2e` 模式，诚实披露 `0/1000` 人工复核进度）。
  - `.github/workflows/release.yml` 统一单一 `build-web` 作业生成并校验 `WEB_UI_SHA256SUMS`，确保 Linux / Windows / macOS 构建完全同一份内嵌 UI 产物，并由 `.github/workflows/ci.yml` 作为前置 `verify` 门禁。

---

### 回归验证 / Regression Verification

- `go vet ./...` 与 `BABEL_TEST_BINARY="$PWD/bin/babel" go test -race ./... -count=1` 全部 9 个 Go 包（`babel-go`、`cmd/babel-eval`、`cmd/babel-release`、`internal/compression`、`internal/evalrun`、`internal/pipeline`、`internal/protocol`、`internal/telemetry`、`internal/verification`）全量通过。
- `./bin/babel-eval`（36 例）、`parity`（16 例）、`proxy-replay`（7 会话 / 45 轮）及 `benchmark --enforce-gates` / `--golden-only --enforce-gates`（27/27 离线确定性门禁）全部通过。
- `cd web && npm run typecheck && npm test && npm run build` 全部通过（**18 个 Vitest 测试文件 / 103 项测试 PASS**，`babel-go/ui/dist` 19 个文件 SHA256 精确一致，零 Three.js 首屏 `modulepreload`）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v2.1.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v2.1.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v2.1.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v2.1.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v2.1.0_windows_amd64.zip` / `babel_v2.1.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v2.1.0_linux_amd64.tar.gz` / `babel_v2.1.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel`（无桌面可用 `./babel -lan` 或 `./babel -serve 0.0.0.0:18080`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。
