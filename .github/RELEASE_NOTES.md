## v1.0.0 — 低延迟高密度语义编译引擎、CLI 优先透明代理与全链路可观测大版本 / Low-Latency Semantic Compiler, CLI-First Proxy & Full Observability

### 更新亮点 / Highlights

- **三路 DeepSeek 无思考协议与低延迟编译引擎 / 3-Way No-Thinking Protocol & Low-Latency Engine**:
  - 区分官方 `api.deepseek.com`（仅发送 `thinking: {"type":"disabled"}`）、第三方/兼容 OpenAI 网关（发送 `reasoning_effort: "none"` + `thinking: {"type":"disabled"}`，规避严格上游 HTTP 400 与故障转移慢尾）及通用模型；实测编审阶段 `reasoning_tokens == 0`，消除推理耗尽导致的空响应 502。
  - **前缀缓存友好的 3 块均衡并行编译**：将 `chunk_hint` 下沉至 user JSON 信封，确保各并行块系统提示词 100% 字节一致以最大化上游 KV Prefix Cache 命中；同步提供渐进式 SSE 分块流式输出与英文原生高密度浅树编译。
  - **零私有码本高密度浅树压缩**：升级混语浅树电报式提示词，明确保护前导 YAML frontmatter（`---...---`）、独立起止行多行代码围栏、`timeout <= 3s` 类反引号内联式及驼峰技术标识（如 `TypeScript`、`PostgreSQL`）。
  - **Tier-0 本地无损压缩升级（`< 1ms`、零 LLM 调用）**：新增 HTML 注释剥离、Unicode 分隔线清理、全角空白收缩与高频样板短语压缩，短约束、已紧凑巴别树与 Pretty JSON 在 `auto` 策略下自动走本地极速通道或零膨胀直通。
- **零语义丢失确定性门禁与抗草稿审计 / Hardened Deterministic Guards & Anti-Scratchpad Audit**:
  - 确定性局部守卫扩展 `KiB/MiB/GiB/TiB`、`°C/℃/°F/℉`、`week/month/year` 单位、`未超过/不高于/高于/低于/more than/fewer than` 比较算子、HTTP Header/`--flag` 字面量保护，以及 `coordinatedModalItems` 并列禁止/放行冲突校验。
  - 加强 `compare` 与 `blind` 审计提示词：严格校验逐动作模态对齐与重叠源区间（`A~B`）保真，禁止把非缺陷说明当草稿写入 `missing[]`。
- **CLI 优先工作流与透明代理控制面 / CLI-First Workflow & Transparent Proxy**:
  - CLI `-strategy` 默认切为 `auto`（短文本/结构化载荷本地极速通道，长多章文本自动并行深度编译），配合 `-o <path>` 原子写盘（无 BOM UTF-8；`-gate` 校验失败绝不创建或覆盖目标文件）。
  - 新增运维与自动化参数：`-list-profiles`（密钥脱敏）、`-clear-cache`、`-proxy-status`（环回 `/healthz` 实时状态查看）、`-probe`、`-validate-candidate`、`-json`、`-parallel-chunks`、`-disable-thinking`、`-reasoning-effort`、`-audit-profile`、`-upstream-url`，并在 CLI `-gate` 遇到失效旧缓存时自动跳过重编译自愈。
  - `-serve` / `-app` 支持会话级只读代理参数（`-profile`、`-upstream-url`、`-disable-thinking`、`-reasoning-effort`、`-dry-run`、`-compile-budget`、`-async-warmup`、`-local-fast`、`-skip-cache-control`、`-compress-developer`），启动横幅内含跨平台接入命令与零密钥单行实时终端流水线 HUD（`-q` 可静默）。
  - 透明代理启用 3 块均衡并行切分并将无思考控制透传至生成与 `async_warmup`；`GET /healthz` 暴露最近 256 次编译滚动 P50/P95/Max 延迟、`<= 2s` SLA 达标统计、缓存占用及脱敏当前激活方案。
- **Web UI 控制台与 `babel-eval` SLA 评测 / Web UI & Evaluation**:
  - 工作台新增 `≤2s 达标` SLA 徽标、慢试连无思考提示、配置弹窗内缓存占用展示与一键清空（`POST /api/config` 支持 `action: "clear_cache"` 不改写配置文件）、透明代理 P50/P95 与缓存命中看板、IME 安全全局 `Cmd/Ctrl+Enter` 快捷键，并修复 `elapsed_ms` 因 `omitempty` 丢失 `0ms` 快速路径耗时的问题。
  - `babel-eval` 新增 `--strategy` 与 `summary.latency`（P50/P95/Max/`<=2000ms` SLA）自动汇总与离线 HTML 报告展示。

---

### 脱敏实机评测摘要 / Sanitized Reference Benchmarks

以下为 `2026-11-29` 基于 `auto-deepseek-v4-1-flash`（开启无思考控制、实测 `reasoning_tokens == 0`、`o200k_base` / `cl100k_base` 精确分词）的脱敏实测参考，详情见 [docs/plans/ROADMAP.md](docs/plans/ROADMAP.md)：

- **完整售后 SOP（`docs/examples/refund-sop.source.txt`，1809 字，`-gate` 严格门禁）**：`o200k_base` `1329 → 972`（**-26.9%**，`3.80s` 含门禁通过）；`cl100k_base` `1789 → 1230`（**-31.2%**，`4.74s` 通过），零私有码本/零图例、零漏阈值。
- **`eval/cases.jsonl` `pipeline --strategy deep`（30 例，`o200k_base`）**：通过率 **30/30 (100%)**（`error=0`、`unknown=0`、保护字面量缺失 `0`、净省 **-19.3%**），`compile_stage` **P50 = 1166.2ms / P95 = 1532.1ms**（`<= 2s` 达标率 **100%**）。
- **`eval/cases.jsonl` `validate-compare`（30 正 + 60 反）**：总一致率 `89/90 (98.9%)`，定向反例拦截 **60/60 (100%)**，`P50 = 1013.5ms / P95 = 1493.6ms`。
- **透明代理热缓存端到端实测**：异步预热后热双缓存采用耗时 `0ms`，实测上游整段 `prompt_tokens` `190 → 127`（**-33.2%**），`upstream_error_total = 0`。

> 说明：`eval/cases.jsonl` 仍为助手草拟待人工复核集合，实际节流收益取决于具体输入文本、目标模型与 Token 编码；校验通过代表当前审计与确定性检查放行，不替代人工对高风险生产规则的最终复核。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.0.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.0.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.0.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.0.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.0.0_windows_amd64.zip` / `babel_v1.0.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.0.0_linux_amd64.tar.gz` / `babel_v1.0.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel` |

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
