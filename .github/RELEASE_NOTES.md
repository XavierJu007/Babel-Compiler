## v2.2.0 — 运行时性能跃升、跨轮上下文产物复用与审计闭环 / Runtime Performance, Cross-Turn Artifact Reuse & Verification Hardening

### 更新亮点 / Highlights

- **O(1) 账本增量引擎与轻量索引 / O(1) Ledger Accumulator & Compact Reverse Index (`internal/telemetry`)**:
  - 新增 `totalsAccumulatorState` 增量累加器（含淘汰/裁剪/Reset/Load 与 Dry-Run Rollup 一致性校准），`TotalsStructSnapshot()` 在持续写入场景下保持 **114.5 ns/op（0 allocs/op）**。
  - 新增 `entryByReqID` / `callsByReqID` 整型下标逆向索引，20 万条模型调用下的 `QueryByRequestID` 降至 **558.6 ns/op**，并避免全量结构体复制带来的额外内存占用。
  - `SaveWithStatus` 跳过无过期记录时的裁剪切片分配。
- **跨轮上下文与工具 Schema 派生缓存 + 原始 JSON 区间拼接 / Cross-Turn Context & Tool Schema Artifact Caches + Raw-Span JSON Splice (`babel-go`)**:
  - 新增 `toolRawTokenCache` 与 `toolSchemaPruneCache`（含受 `cache_control` 保护隔离与 512KB 大对象准入上限），搭配 `locateTopLevelJSONFieldSpan` + `patchJSONRawBodyWithSpans`，在不动整包重序列化的前提下直接拼接压缩后 `tools` 切片，80 工具 MCP 负载稳定在 **1.22 ms/op**。
  - 新增栈缓冲零分配流式 `makeCacheKey` / `makeChunkCacheKey`（与 `encoding/json.Marshal` 逐字节对齐）、`contextArtifactCache`（64KB 文本上限防护）及 `verifiedAdoptionCache`（已验证热缓存命中端到端 **185.1 µs/op**）。
- **预热 USD 经济学闭环、Instant 后台补校验与动态预算保护 / Deferred Warmup ROI, Instant Revalidation & Dynamic Stage Budget**:
  - 预热收益 `RecordAdoptionWithRate` 延后至上游 HTTP 200 且流式无错完成后的 `finalizeTelemetry` 统一入账，杜绝 Dry-Run、HTTP 500、预算超时及 SSE 中断时的收益虚增。
  - 修复 `Instant` 极速模式在候选缓存存在但校验缓存过期后的卡死路径，自动触发后台异步补校验恢复采纳而不阻塞前景。
  - 接入 `estimateDynamicStageBudget` 动态阶段预算预检与 150ms 校验最低余量保护（命中预检时正确保留 `X-Babel-Status: budget_timeout`）。
  - 统一 `sseUsageSampler`、`firstChunkLatency` 与非注释内容 `ttftLatency` 观测口径，并实现 Gemini SSE 单次 JSON 解码。

---

### 回归验证 / Regression Verification

- `go vet ./...` 与 `BABEL_TEST_BINARY=/tmp/babel-v22-verify go test -race -count=1 ./...` 全部 9 个 Go 包全量通过。
- `go run ./cmd/babel-eval`（36 例）、`parity`（16 例）、`proxy-replay`（7 会话 / 45 轮）及 `benchmark --golden-only --enforce-gates`（`all_pass: true`）全部通过。
- `cd web && npm run typecheck && npm test`（**18 个 Vitest 测试文件 / 103 项测试 PASS**）与 `go test -race -count=1 ./babel-go -run '^TestUI'` 全部通过。
- 实测核心 Benchmark（Apple M6, `-benchtime=200ms`）：`BenchmarkProxyPassthrough_100KB` **451.4 µs/op（237.7 MB/s）**，`BenchmarkProxyPassthrough_2MB` **4.47 ms/op（492.1 MB/s）**，`BenchmarkProxyWarmCacheHit` **185.1 µs/op**，`BenchmarkRepeatedMCPTools_80` **1.22 ms/op**，`BenchmarkAgentConversation_100Turns` **170.8 ms / 100 轮**，`BenchmarkRuntime_SSE1000Deltas` **216.7 µs/op（5 allocs/op）**，`BenchmarkRuntime_DashboardPollWith304` **2.42 µs/op**。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v2.2.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v2.2.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v2.2.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v2.2.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v2.2.0_windows_amd64.zip` / `babel_v2.2.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v2.2.0_linux_amd64.tar.gz` / `babel_v2.2.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel`（无桌面可用 `./babel -lan` 或 `./babel -serve 0.0.0.0:18080`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。
