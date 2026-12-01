# Babel-Compiler `v1.3.1` 深度代码审计报告（`pi` + `gpt-6.2-sol`）

- **审计日期**：2026-12-01
- **审计基线**：`v1.3.1`（commit `7a7c39b`，`dev` 分支）
- **审计执行方式**：通过 `pi`（v1.2.0）并行调用 `magpie/auto/gpt-6.2-sol`（`--thinking high`、严格只读 `--exclude-tools edit,write`）分三路独立通读源码，分别覆盖 **安全性（Security）**、**性能（Performance）** 与 **北极星目标对齐（North Star Alignment）**，随后逐条对照源码与现有测试核实，并完成高优先级缺陷修复与全量回归验证。

---

## 一、总体结论

| 审计维度 | `gpt-6.2-sol` 发现数 | 最高严重度 | 本轮落地修复数 | 核心结论 |
| --- | :---: | :---: | :---: | --- |
| **安全性（Security）** | 15 项（5 P1 + 10 P2） | **P1** | 11 项已修复 + 1 项部分修复 | TLS/重定向/常规同源边界扎实；本轮已封堵请求级 `env:` 外发、出站 IPv6 zone/mapped IP 与直连 DNS 解析检验、`wrap` 代理身份校验、`-glob` 符号链接逃逸、自环零填充端口、URL/错误脱敏、Cookie/CORS/`X-Babel-*` 响应头隔离、Service 转义/原子安装、CSV 公式注入与 MCP 无限无换行丢弃上限。 |
| **性能（Performance）** | 22 项（12 P1 + 10 P2） | **P1** | 10 项已修复 + 1 项部分修复 | 本轮已彻底消除热双命中每 500ms 全库刷盘风暴、超时后继续扫块/Schema 瘦身、异步日志/预热无在途字节上限、分块超时未取消兄弟 worker、同步编译重复 `loadConfig()`、本地压缩重复计数、`fmt.Sprintf` 去重拷贝、SSE 首头等待首包与嵌入服务关闭双读 `errCh` 死锁。 |
| **北极星目标（North Star）** | 17 项（2 P0 + 11 P1 + 4 P2） | **P0** | 11 项已修复 + 3 项部分修复/澄清 | 已彻底修复全部 **2 项 P0**（`local_fast` 不再静默剥离含业务指令的 HTML 注释；Anthropic 顶层自动缓存 `cache_control` 纳入完整前缀保护），以及重复行缩进保真、`$schema` 保留与净省验证后提交、诚实 Babel 独立净 USD ROI 与 2xx 成功后入账、分块合并后全文结构合同、`wrap` 覆盖冲突拦截、`parity` 配对率防超 100%、词典禁纯符号命中、`analyze`/`doctor` 对齐与文档默认值纠偏。 |

---

## 二、安全性审计清单（SEC-01 ~ SEC-15）

| 编号 | 严重度 | 模块与位置 | 核心根因 | 处置结果 | 状态 |
| --- | :---: | --- | --- | --- | :---: |
| **SEC-01** | P1 | `babel-go/credential_boundary.go`、`compile_options.go`、`server.go`、`main.go` | 请求级 `api_key` 允许传入 `env:VAR` 并搭配临时 `base_url`，可借试连/编译接口将任意进程环境变量外发。 | 新增 `applyRequestCompilerCredentials` 禁止 HTTP 请求级覆盖使用 `env:`（`/api/compile`、`/api/compile/stream`、`/api/validate`、`/api/config/test`），仅保留持久化配置与本地 CLI (`allowEnvKeyOverride: true`) 支持。 | **已修复** |
| **SEC-02** | P1 | `babel-go/outbound_http.go` | 仅校验 `net.ParseIP` 识别的字面 IP，未覆盖 IPv6 `%zone` 与 IPv4-mapped IPv6（如 `::ffff:169.254.169.254`），直连 `DialContext` 未拦截 DNS 解析到链路本地/未指定网段。 | 新增 `parseOutboundIP` / `isBlockedOutboundAddr`（`netip.ParseAddr` + `WithZone("")` + `Unmap()`），并在直连 `DialContext` 先解析 DNS、拒绝受限网段后直接拨打已验证 IP。 | **已修复** |
| **SEC-03** | P1 | `babel-go/cli_wrap.go`、`server.go` | `checkRunningBabelProxy` 仅校验 `status=="ok"` 易被同端口其他服务误认；`fetchWrapProxyStats` 允许重定向且无解码字节上限。 | `/healthz` 返回 `X-Babel-Service: babel-compiler` 标识头，`checkRunningBabelProxy` 与 `fetchWrapProxyStats` 严格校验标识头、版本与结构；统计客户端改用禁重定向 `newOutboundHTTPClient` 并限制 `256 KiB` 读取。 | **已修复** |
| **SEC-04** | P1 | `babel-go/cli_tools.go` | `expandCLIGlob` 未过滤符号链接/非常规文件；`resolveContainedOutputPath` 未防父目录符号链接逃逸；无文件数/单文件字节上限。 | `expandCLIGlob` 与 `readBoundedRegularFile` 拒绝符号链接及非常规文件，增加 `maxCLIGlobFiles = 2000` 与 `maxCLIGlobFileBytes = 8 MiB`；`resolveContainedOutputPath` 沿目录树自顶向下以 `os.Lstat` + `filepath.EvalSymlinks` 校验父目录位于 `-out-dir` 内。 | **已修复** |
| **SEC-05** | P1 | `babel-go/local_http_guard.go`、`server.go` | 本地环回管理面未要求操作系统用户/会话 token 认证；获准代理 Origin 可在最终上游鉴权前触发编译配额。 | **架构边界登记**：文档明确声明面向可信单用户本机环境，环回非多用户进程认证；本地管理会话令牌规划至 `v1.4`。 | 架构演进 |
| **SEC-06** | P2 | `babel-go/proxy_http.go` | `isProxySelfTarget` 比较未规范化的端口字符串（如 `:08080`），且未对照实际监听 `http.LocalAddrContextKey`。 | 新增 `normalizePortNumber` / `normalizeLoopbackAuthority`（`strconv.Atoi` + `parseOutboundIP`），优先比对 `http.LocalAddrContextKey` 实际监听端点并回退 `r.Host`。 | **已修复** |
| **SEC-07** | P2 | `babel-go/credential_boundary.go`、`server.go`、`config.go`、`cli_doctor.go`、`validation_cache.go`、`compiler.go`、`compile_stream.go` | 展示/诊断 URL 与落盘校验缓存保留原始 query（可能含 `?key=`）；上游错误正文未做凭据脱敏。 | 新增 `sanitizeURLForDisplay` 与 `sanitizeEndpointForCacheKey`（将 query 摘要为 `qsha=...`），应用于 `/healthz`、启动横幅、`cli_doctor`、`babel.valcache.json`；`probeProfileContext` 与模型错误响应统一经过 `redactSecrets` / `redactURLQuerySecret`。 | **已修复** |
| **SEC-08** | P2 | `babel-go/proxy_http.go` | 请求头转发未剥离 `Cookie`；响应头未剥离上游 `Set-Cookie`、`Access-Control-*` 与伪造 `X-Babel-*`，`setDiagnosticHeader` 遇已有同名头不覆盖。 | `copyProxyRequestHeaders` 剥离 `Cookie`；`copyProxyResponseHeaders` 剥离 `Set-Cookie`、`Access-Control-*` 与 `X-Babel-*`；`setDiagnosticHeader` 改为无条件 `h.Set`。 | **已修复** |
| **SEC-09** | P2 | `babel-go/proxy.go`、`compiler.go`、`types.go` | 代理预计算的 `preparedCacheKey` 与 `doCompileContext` 重新 `loadConfig()` 解析出的 `p` 在热更新窗口可能不一致。 | 新增 `CompileReq.preparedConfig` / `preparedProfile` 成对透传；仅当携带 `preparedProfile` 时复用 `preparedCacheKey`，否则按当次解析的 `p` 重算。 | **已修复** |
| **SEC-10** | P2 | `babel-go/config.go`、`cache.go`、`domains.go`、`cli_doctor.go` | 配置文件与词典目录读入存在 `Stat`/`ReadFile` 时间窗。 | 规划至 `v1.4` 随文件句柄根隔离（`os.Root`）统一重构；现有单文件大小/UTF-8 校验与 `0600` 原子替换保持不变。 | 后续演进 |
| **SEC-11** | P2 | `babel-go/cli_service.go` | `quoteSystemdArg` 未转义 `%` 说明符；`quotePowerShellSingle` 遗漏 Unicode 弯单引号；`install` 使用 `os.WriteFile` 可能跟随符号链接。 | `quoteSystemdArg` 转义 `% -> %%`；`quotePowerShellSingle` 同步转义 `\u2018`/`\u2019`/`\u201a`/`\u201b`；新增 `writePrivateFileAtomic` 以 `0600` 临时文件原子替换并拒绝覆盖符号链接。 | **已修复** |
| **SEC-12** | P2 | `babel-go/server.go`、`proxy_logs.go` | 流式读取缺少空闲进展超时；异步日志队列仅按条数限流。 | 本轮已为异步日志与预热队列补齐 `16 MiB` 在途字节预算（见 PERF-08）；流式空闲进展读超时规划至 `v1.4`。 | 部分修复 |
| **SEC-13** | P2 | `babel-go/proxy_logs.go`、`babel-go/ui/compiler.js` | 日志正文与浏览器历史默认保留业务文本。 | **产品边界登记**：控制台对照与历史复查为核心功能，现有正则脱敏 + 64 KiB 截断 + 不存 API Key 边界保留；后续可增“仅元数据日志模式”。 | 后续演进 |
| **SEC-14** | P2 | `babel-go/ui/proxy.js` | CSV 导出未中和电子表格公式前缀（`=`, `+`, `-`, `@`）。 | 新增 `neutralizeCSVFormula`（保留纯数字字面量，对其余前导空白/控制符后以 `=+-@` 或 `\t\r` 开头的值前置 `'`），在 `escapeCSVCell` 中执行并补充 `ui.test.cjs` 单测。 | **已修复** |
| **SEC-15** | P2 | `babel-go/cli_mcp.go` | MCP 超长无换行帧虽不占内存，但会持续读取到 EOF 阻塞串行会话。 | 为 `readBoundedMCPLine` 增加 `maxMCPDiscardBytes = 32 MiB` 丢弃上限，超限返回错误立即终止异常会话。 | **已修复** |

---

## 三、性能审计清单（PERF-01 ~ PERF-22）

| 编号 | 严重度 | 模块与位置 | 核心瓶颈根因 | 处置结果 | 状态 |
| --- | :---: | --- | --- | --- | :---: |
| **PERF-01** | P1 | `babel-go/proxy.go` | 编译预算超时后 worker 仍领取剩余块，`localOnly` 块不检 `ctx`，超时后仍跑 Schema 瘦身。 | `runProxyBlockTranslations` 领取任务前、`translateToolResultBlock` / `translateMessageBlockWithOptions` 入口在计数前即检查 `ctx.Err()`；`budgetExceeded` 时跳过可选 Tool Schema 优化。 | **已修复** |
| **PERF-02** | P1 | `babel-go/restructure.go`、`compiler.go`、`proxy.go` | 冷编译多轮串行往返；异步预热不覆盖半热路径。 | 保留严格门禁语义不变；异步半热预热与编译 API 准入并入 `v1.4` 队列重构。 | 后续演进 |
| **PERF-03** | P1 | `babel-go/proxy.go`、`types.go`、`compiler.go` | 代理在加入单飞前占用全局编译槽。 | 规划至 `v1.4` 信号量下沉与全局编译准入治理。 | 后续演进 |
| **PERF-04** | P1 | `babel-go/guards_numeric.go`、`guards_modal.go` | 密集数值/模态文档前缀重复扫描与嵌套匹配。 | 规划至 `v1.4` 与 NS-09 确定性守卫索引化统一重构。 | 后续演进 |
| **PERF-05** | P1 | `babel-go/quoted_literals.go` | `jsonContainerSpans` 未复用 `v1.3.1` 预算扫描器，海量未闭合括号退化至 `O(N^2)`。 | 改用 `scanBalancedJSONEndBudget` + `jsonDocScanBudget`，预算耗尽时保守标记剩余尾部为受保护区间。 | **已修复** |
| **PERF-06** | P1 | `babel-go/proxy.go` | 双缓存热命中每次无条件调用 `scheduleDiskCacheSave()`，热流量下每 500ms 整库重写磁盘。 | 仅当 `diskCache` 的 `LastAccess` 达到 30s 刷新阈值并实际更新后才调用 `scheduleDiskCacheSave()`，消除纯热读磁盘写放大。 | **已修复** |
| **PERF-07** | P1 | `babel-go/proxy.go` | 8 MiB 内请求整包解码/重编码。 | 认证检查与超限流式透传前置保持不变；保留未改字段原始字节切片补丁规划至 `v1.4`。 | 后续演进 |
| **PERF-08** | P1 | `babel-go/proxy_logs.go`、`proxy_speed.go` | 异步日志队列（2048 条）与预热队列（256 条）无在途字节预算。 | 分别为两队列增加 `16 MiB` 原子在途字节预算（`logRedactQueueBytes` / `shadowWarmupQueueBytes`）：日志超预算保留元数据裁剪大正文，预热超预算直接返回 `warmupQueueFull`。 | **已修复** |
| **PERF-09** | P1 | `babel-go/outbound_http.go`、`server.go` | 代理转发无单上游并发额度与流式读空闲期限。 | 规划至 `v1.4` 传输韧性专项；本轮先修复服务关闭等待死锁（PERF-22）。 | 后续演进 |
| **PERF-10** | P1 | `babel-go/chunk_compile.go` | 分块取信号量超时未调用 `cancel()`，兄弟 worker 继续执行。 | `!acquired` 超时分支立即调用 `cancel()` 中止兄弟 worker。 | **已修复** |
| **PERF-11** | P1 | `babel-go/proxy.go`、`compiler.go` | `doCompileContext` 未复用代理已加载配置与 profile 快照。 | 通过 `CompileReq.preparedConfig` / `preparedProfile` 复用请求级快照，消除同步路径每块重复 `loadConfig()`。 | **已修复** |
| **PERF-12** | P1 | `babel-go/proxy.go`、`analyze.go`、`domains.go` | 热双命中仍做字面量分类与领域打分。 | 本轮已消除重复刷盘（PERF-06）与重复配置加载（PERF-11）；请求准备结果缓存规划至 `v1.4`。 | 后续演进 |
| **PERF-13** | P2 | `babel-go/proxy.go` | 本地压缩已返回前后计数，代理丢弃后通过 `buildLocalFastCompileResp` 重算。 | `tryProxyLocalFastCompress` 与 `translateToolResultBlock` 直接复用 `localCompress*` 返回的 `origTok`/`compTok` 并以 `formatLocalFastRatio` 构造日志。 | **已修复** |
| **PERF-14** | P2 | `babel-go/proxy.go`、`chunk_compile.go`、`proxy_speed.go` | `fmt.Sprintf` 拷贝全文做去重键；`no_cache` 仍算 chunk key；预热入队与执行重复哈希。 | 改用零拷贝结构体 `proxyBlockDedupKey`；`makeChunkCacheKey` 移入 `if !noCache`；`shadowWarmupJob` 携带预计算 `cacheKey`。 | **已修复** |
| **PERF-15 ~ PERF-21** | P2 | 多处热路径辅助结构 | 小锁快照复制、SSE 首头未立即 Flush、已知超限非流式响应分配 1 MiB 采样缓冲等。 | 本轮已落地 **PERF-17**（两条代理转发路径对 SSE 写头后立即 `Flush()`，对 `ContentLength > maxProxyUsageCaptureBytes` 跳过 1 MiB 采样复制）；其余细粒度分配优化归入 `v1.4`。 | 部分修复 |
| **PERF-22** | P2 | `babel-go/server.go` | `startEmbeddedProxyServer` 异常退出且外层已读 `errCh` 后，`defer shutdown()` 再次 `<-errCh` 将永久死锁。 | 新增 `serveDone := make(chan struct{})` 通道在 `srv.Serve` 返回后关闭，`shutdown()` 改为等待 `<-serveDone`。 | **已修复** |

---

## 四、北极星目标对齐审计清单（NS-01 ~ NS-17）

| 编号 | 严重度 | 对应目标 | 源码位置 | 核心偏离 | 处置结果 | 状态 |
| --- | :---: | :---: | --- | --- | --- | :---: |
| **NS-01** | **P0** | 目标 1（零语义丢失） | `babel-go/local_compress.go` | `localCompressDeterministic` 默认剥离所有非围栏 HTML 注释（可误删 `<!-- 禁止在日报中披露客户姓名。 -->`）并由 `local_fast` 直接判 `PASS`。 | 移除默认无条件 `stripUnmaskedHTMLComments`，确保 `local_fast` 不删除任何注释指令，并新增 `TestAuditNS01HTMLCommentDirectivesPreserved`。 | **已修复** |
| **NS-02** | **P0** | 目标 3（缓存前缀保护） | `babel-go/proxy_anthropic.go`、`proxy_tools.go` | Anthropic 顶层自动缓存 `cache_control: {"type":"ephemeral"}` 未进入前缀保护。 | 在 `anthropicProxyAdapter.collectBlocks` 与 `isToolSchemaCacheProtected` 统一检查顶层 `hasCacheControl(payload)`，全量保护 `tools`/`system`/`messages` 并计入 `cachePrefixProtectedTotal`。 | **已修复** |
| **NS-03** | P1 | 目标 3 | `babel-go/proxy_openai.go`、`proxy_responses.go` | OpenAI `prompt_cache_key` 当前按角色保护 `system`/`developer`/`tools`。 | **设计权衡登记**：已在 `docs/usage/validation.md` 明确区分“显式断点前缀保护（Anthropic/Gemini）”与“角色前缀保护（OpenAI）”。 | 文档已澄清 |
| **NS-04** | P1 | 目标 1/3 | `babel-go/local_compress.go`、`proxy_*.go` | 重复工具行折叠用 `TrimSpace` 抹平缩进差异；历史窗口按尾部消息条数切分。 | 已修复 `hasConsecutiveRepeatedLines` 与 `collapseRepeatedToolLines` 仅去行尾 `\r`、要求前导缩进严格一致；跨协议调用/结果分组窗口规划至 `v1.4`。 | 部分修复 |
| **NS-05** | P1 | 目标 1/3 | `babel-go/local_compress.go`、`proxy_tools.go` | 默认删 `$schema` 声明；实发路径先原地改写 map 再计量。 | 默认保留 `$schema` 方言声明；`measurePrunedToolsSavingsWithEncoding` 始终先在副本裁剪，确认 `savedTokens > 0` 后才 `copy` 回原切片。 | **已修复** |
| **NS-06** | P1 | 目标 3（真实净 ROI） | `babel-go/proxy_http.go`、`proxy.go` | 0 采纳时靠供应商缓存折扣显示已回本；上游失败/5xx 请求在转发前已虚记 `adopted` 节省。 | `net_saved_usd`/`roi_multiple`/`cost_break_even_reached` 严格归因于 Babel 自身采用节省（`adoptedSaved > 0`），`upstream_cache_saved_usd` 与 `combined_saved_usd` 独立展示；`adopted`/协议/角色节省延后至上游返回非重定向 `2xx` 后入账。 | **已修复** |
| **NS-07** | P1 | 目标 3 | `babel-go/proxy_http.go` | 切换方案或费率后历史累计会按当前单价重算。 | 规划至 `v1.4` 按编码/方案/单价快照分桶记账。 | 后续演进 |
| **NS-08** | P1 | 目标 2（混语浅树合同） | `babel-go/restructure.go`、`compiler.go` | 并行分块拼接后未执行全文 `babelStructureIssues`，可能导致冷热结构合同不一致。 | 抽取 `enforceBabelStructureContract`，在 `compiler.go` 分块并行生成合并后统一校验全文结构合同（至多重组 1 次，失败不写全文缓存）。 | **已修复** |
| **NS-09** | P1 | 目标 1 | `babel-go/guards_numeric.go`、`guards_modal.go` | 同值不同对象掩盖操作符冲突、缺部分短模态词。 | 规划至 `v1.4` 与 PERF-04 一并重构。 | 后续演进 |
| **NS-10** | P1 | 目标 1/2 | `babel-go/blind_validation.go` | `checkBlindReadingGrounding` 本地直接拒绝所有 `reading.Ambiguities`。 | **刻意设计边界**：与既有盲读 fail-closed 契约及测试一致，保持现状。 | 刻意边界 |
| **NS-11** | P1 | 目标 3 | `babel-go/proxy.go`、`docs/usage/validation.md` | 关闭异步预热时 Dry-Run 会在 `compile_budget` 内同步测算。 | 已在 `docs/usage/validation.md` 明确说明 Dry-Run 默认配合异步预热不阻塞首包、关闭预热时受 `compile_budget` 约束。 | 文档已澄清 |
| **NS-12** | P1 | 目标 3 | `babel-go/cli_wrap.go` | 显式 `-serve` 复用运行中代理时静默忽略 `-dry-run`/`-profile`/`-upstream-*` 覆盖参数。 | 命中运行中代理且存在覆盖参数时直接退出并给出明确错误；复用代理时统计尾注标明 `[共享代理期间增量]`。 | **已修复** |
| **NS-13** | P1 | 目标 3（评测可信度） | `internal/evalrun/parity.go` | 未配对单侧成功计入分子导致 `orig_pass_rate` 可超 100%，且节省统计包含不完整案例。 | 配对率与 `effective_savings_tokens` 严格按完整 `evaluated_pairs` 计算，单侧总通过另以 `orig_passed_all`/`compiled_passed_all` 透出，并新增 `TestParityPairedRatesNeverExceedOneHundredPercent`。 | **已修复** |
| **NS-14** | P2 | 目标 2 | `babel-go/outline.go`、`guards_literal.go` | 无编号二级 Markdown 标题不触发两章合同。 | 规划至 `v1.4` 标题与码本检测增强。 | 后续演进 |
| **NS-15** | P2 | 目标 2（词典相关性） | `babel-go/domains.go` | 词条可仅凭公共符号（`→`）命中并获非 `common` 加权。 | `domainEntryScore` 改为仅在至少命中一个 `Canonical`/`Aliases`/`Triggers`（`score > 0`）后才累加公共符号加分。 | **已修复** |
| **NS-16** | P2 | 目标 3 | `babel-go/analyze.go`、`cli_doctor.go` | `analyze` 把仅工具路径支持的 ANSI/CR 清理推荐为常规 `local_fast`；`doctor` 空上游提示笼统。 | `analyze.go` 仅按 `localCompressDeterministic` 决定 `local_fast` 推荐，ANSI/CR 工具路径单独列提示；`cli_doctor.go` 明确区分 OpenAI 默认回退与 Anthropic/Gemini 需显式配置。 | **已修复** |
| **NS-17** | P2 | 目标 3 | `docs/usage/validation.md` | `BABEL_PROXY_SKIP_CACHE_CONTROL` 文档仍写默认 `false`（实际默认 `true`）。 | 已将 `docs/usage/validation.md:155` 默认值修正为 `true` 并同步说明各协议保护范围。 | **已修复** |

---

## 五、本轮修复文件与回归验证记录

### 涉及改动文件
- **后端核心与代理**：`babel-go/credential_boundary.go`、`babel-go/outbound_http.go`、`babel-go/compile_options.go`、`babel-go/types.go`、`babel-go/config.go`、`babel-go/server.go`、`babel-go/compiler.go`、`babel-go/compile_stream.go`、`babel-go/restructure.go`、`babel-go/chunk_compile.go`、`babel-go/local_compress.go`、`babel-go/quoted_literals.go`、`babel-go/domains.go`、`babel-go/analyze.go`、`babel-go/validation_cache.go`、`babel-go/proxy.go`、`babel-go/proxy_http.go`、`babel-go/proxy_anthropic.go`、`babel-go/proxy_tools.go`、`babel-go/proxy_logs.go`、`babel-go/proxy_speed.go`、`babel-go/cli_wrap.go`、`babel-go/cli_tools.go`、`babel-go/cli_service.go`、`babel-go/cli_mcp.go`、`babel-go/cli_doctor.go`、`babel-go/main.go`
- **前端与评测**：`babel-go/ui/proxy.js`、`internal/evalrun/parity.go`
- **文档**：`docs/usage/validation.md`、`docs/plans/audit-gpt-6.2-sol-v1.3.1.md`
- **新增与更新测试**：`babel-go/audit_remediation_test.go`（新增 13 个覆盖 SEC/PERF/NS 的专项单测）、`babel-go/analyze_test.go`、`babel-go/local_compress_test.go`、`babel-go/proxy_tool_results_test.go`、`babel-go/roi_pricing_test.go`、`babel-go/ui.test.cjs`、`internal/evalrun/parity_test.go`

### 全量验证实测结果（Round-1 完成后）
1. `go vet ./...` → **PASS**（退出码 `0`，零警告）
2. `go test ./... -count=1` → **ALL PASS**（`babel-go` `9.691s`、`cmd/babel-release` `0.147s`、`internal/evalrun` `0.938s`）
3. `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` → **82 / 82 PASS**（`0 fail`，`176.0635ms`）

---

## 六、多轮复审与闭环记录（Round-2 ~ Round-5）

按照“修复后再审、只取真实可达的必要 P0/P1、过滤过度防御与非 P0/P1 项”的工程原则，通过 `pi` + `magpie/auto/gpt-6.2-sol` 完成了 4 轮增量复审与定向修复：

### Round-2（全量复核与深挖修复）
- **安全与性能（R2-SP-01 ~ 17）**：
  - 加固本地实例证明（HMAC 挑战-响应）、工作区 `babel.config.json` 禁用 `env:` 引用（需显式 `BABEL_ALLOW_WORKSPACE_ENV_REFS=true`）、`/api/config` 不再在前端 `localStorage` 持久化服务地址且支持脱敏展示 URL 回传时保留原始凭据。
  - 代理在 JSON 解码前先做鉴权校验、请求正文流式读取限制、响应流增加空闲进展读超时（`wrapIdleTimeoutBody`）、`mcp` 与 `cli_tools` 增加有界读取。
  - `ui/proxy.js` 补全 `upstream_error` 徽章、独立上游缓存节省芯片、严格零成本标记与全角 CSV 公式中和。
- **北极星目标（R2-NS-01 ~ 15）**：
  - 修复流式并行分块合同重组（`compile_stream.go`）、`proxy_tools.go` 按逻辑轮次保护最近工具结果批次、区分 `keepRecent == 1` 与 `>= 2`、`eval/parity_cases.jsonl` 增加严格 `json_only` / `exact_case` 检查、HTML 报告统一按配对分母复核、`proxy_replay.go` 规范化前缀哈希与 Dry-Run 无 `/healthz` 基线不虚报净 USD。

### Round-3（安全边界、本地压缩 P0 与热路径修复）
- **北极星 P0（已彻底关闭）**：`babel-go/local_compress.go` 中 `compactMarkdownTableLine` 要求行首/行尾均为未掩码 `|` 且首空单元未掩码，防止多行 HTML 注释（如 `<!--\n| never disclose records --> | field |`）被表格压缩误吞。
- **本地压缩与守卫**：CommonMark 4 空格/Tab 缩进代码块前置掩码保护、表格行末尾硬换行（双空格）保留、重复日志折叠正则强制显式诊断级别标签（不误折裸时间戳 CSV）、`guards_modal.go` 短模态改线性单趟扫描、`guards_literal.go` 补齐跨值主语互换检测与独立 `## Codebook` 标题检测（散文提及不豁免）、`compile_stream.go` 重写前先发 `reset: true`。
- **安全与代理**：`cli_wrap.go` 实例证明路径脱离 `configPath()` 固定锚定至 `~/.babel_runtime/`；`outbound_http.go` env-proxy 路径增加 metadata / 自环与默认 fail-closed DNS 校验；`credential_boundary.go` 畸形 query 失败关闭；`config.go` 指纹纳入 `BABEL_ALLOW_WORKSPACE_ENV_REFS` 且写盘前校验 `maxConfigFileBytes`；`proxy_http.go` 补齐下游 SSE 每块 `SetWriteDeadline` + `FlushError`；`proxy_logs.go` 引入有界 `pendingLogOutcomes` 消除异步脱敏乱序丢终态；`proxy_openai.go` / `proxy_responses.go` / `proxy_anthropic.go` 补齐消息级 `cache_control` 配合数组 `content` 与前置 `tools` 保护；`internal/evalrun/report.go` 与 `proxy_replay.go` 统一配对 Token 展示、拒绝 `200 {}`、引入未舍入 `*_exact` USD 判定回本点、外部上游无法观测字节时输出 `null`、Anthropic 顶层 `cache_control` 含 `ttl` 哈希。

### Round-4（剩余 P1 深度收口）
- **Prompt-Cache 前缀与 Schema 计量**：`proxy_tools.go` 中 `isToolSchemaCacheProtected` 覆盖 OpenAI Chat `messages` 与 Responses `input` 的 `cache_control`；`proxy_responses.go` 先扫 `input` 断点再决定是否收集 `instructions`；`compactUnprotectedToolSchemasWithTotals` 返回真实裁剪前 `origTokens` 与 `savedTokens`，彻底消除纯 Schema 裁剪的 `orig == saved`（100% 节省假象）。
- **本地代码保真**：`markIndentedCodeBlocks` 支持 ATX 标题与分隔线后的缩进代码块；纯 JSON 快路径与 `compactEmbeddedJSONBlocks` 统一避开 4 空格/Tab 缩进代码块。
- **安全、性能与可信评测**：`guards_modal.go` 普通模态全量设界且 `guards_literal.go` 改哈希索引 `O(M+N)`；`capToolLabel` / `appendToolLabelSegment` 裁剪并 `strings.Clone` 避免钉住大请求底层内存；`sanitizeURL*ForDisplay` 对不可解析 URL 返回固定占位符 `"[invalid-url]"`；`cli_wrap.go` + `cli_wrap_unix.go` / `cli_wrap_windows.go` 在 `Chmod` / 写入前先 `Lstat` 验证非 symlink 与属主并仅清理本次创建的证明；`proxy_logs.go` 改 FIFO 逐条淘汰；预算超时/取消时回写已产生块日志为 `budget_timeout` / `canceled`；`proxy_http.go` 非 SSE 下游响应同样施加逐块写期限，且超时环境变量拼错回退默认 `30s`；`report.go` 对缺失有效双侧执行证据的 Parity 记录降级为 `unknown` 排除配对统计；`proxy_replay.go` 支持 `prompt_cache_key` + 消息 `cache_control` 组合哈希，且 `*_exact` USD 缺失时不虚报回本。

### Round-5（最终复审独立甄别与最小化必要收口）
Round-5 两路复审均确认 **P0 = 0**；针对剩余反馈按“只取真实可达的必要 P1、拒绝过度防御与忽略非 P0/P1”做独立甄别：

- **采纳并落地的 5 项必要 P1 最小修复**：
  1. `babel-go/compiler.go`、`babel-go/compile_stream.go`：`http.NewRequestWithContext` 构造失败分支统一走 `sanitizeOutboundError(err)`，防止配置了畸形含凭据 URL 时经错误或 SSE 响应回显原始凭据。
  2. `babel-go/guards_numeric.go`：`numberOccurrences` 改双指针跳过结构标号，并对运算符/主语前向与后向窗口设 `256` 字节 UTF-8 安全上限，彻底消除数字密集文本下的 `O(n^2)` 退化（实测 4,000 个数字 ~68 KB 耗时 ~0.4s）。
  3. `babel-go/proxy_gemini.go`：受缓存保护的工具 schema 估算透传请求 `ctx`（`estimateSchemaDescriptionTokensWithContext`）。
  4. `babel-go/local_compress.go`：`* * *` 等带空格分隔线不再误触发 `prevWasList = true`，确保其后的 4 空格缩进代码块完整受保护。
  5. `babel-go/proxy_tools.go`：`messageHasCacheControl` 同步扫描 Responses `function_call_output.output[]` 子块中的 `cache_control`，防止漏保前置 `instructions` 与 `tools`。
- **经评估明确不改动的过度防御 / 非 P0/P1 项**：
  - Go `encoding/json` map 键规范化排序替换成全链路自定义保序 JSON AST 补丁器（架构改造成本过高，且回放已明确标注 `canonical_json_sha256` 对比口径）。
  - 内存内小切片（几十条消息）遍历逐次插入 `ctx.Err()` 检查。
  - 手工篡改离线 JSONL（如强行伪造 `http_status: 500` 同时 `passed: true` 且无 `error`）或同一运行中服务器中途降级自身 `/healthz` 字段等双故障构造场景。
  - 其余全部 P2 观察项（短模态 384 vs 256 合并上限、SOCKS5 默认端口、临时字符串拼接、`kept_original` 块日志归类、混合描述+Schema 保守分母、`u.Host` vs `u.Hostname()` 等）。

### 热路径回看与过度防御清理（Hot-Path De-bloating）
对 Round-1 ~ Round-5 全部 diff 做热路径性能复核，识别并消除了 4 处过度防御带来的真实运行时开销：
1. **[outbound_http.go] 移除 env-proxy 模式每次 `RoundTrip` 的同步本地 DNS 查询**：原 Round-3 在 `RoundTrip` 中对每个带 `HTTP_PROXY`/`HTTPS_PROXY` 的请求执行 `net.DefaultResolver.LookupIPAddr`，既破坏长连接复用延迟，又会在企业/代理网络本地 DNS 不可用时误伤正常用户。现改为仅保留零开销内存校验（metadata 主机名、受限字面 IP、回环自环），直连拨号仍保留 `DialContext` 解析校验。
2. **[outbound_http.go] `idleTimeoutBody` 改为单复用定时器 + 原子活跃时间戳**：原实现每次 `Read()` 都在堆上分配闭包、`atomic.Bool` 与 `time.AfterFunc` 并立即 `Stop()`（单次 2,000 chunk SSE 产生 2,000 次堆分配与 4,000 次定时器堆锁竞争）；重构后每次响应仅建 1 个定时器，正常流式读零堆分配、零锁竞争，卡死流仍精确按空闲超时中止。
3. **[proxy_http.go] / [proxy.go] `proxyDeadlineWriter` 均摊下游 `SetWriteDeadline`**：原实现每个 SSE/32 KiB 块都重建 `ResponseController` 并刷新一次 socket 写期限；现每次响应复用 1 个控制器并按 `timeout/4`（默认每 `7.5s`）均摊刷新，200+ 快速 chunk 仅触发 1 次 `SetWriteDeadline`，慢客户端超时与 `FlushError` 中止语义不变。
4. **[local_compress.go] 复用保护掩码、懒构建嵌入 JSON 掩码并跳过无 `\r` 重复扫描**：`compactInlineJSONSpansWithMask` 在未发生内联 JSON 改动时将已建 `mask` 直接复用给 `localCompressDeterministic`；`compactEmbeddedJSONBlocks` 仅在行首真实出现 `{`/`[` 时懒建 `mask`；`localCompressToolResult` 在 `resolveTerminalCRProgress` 无改动时跳过重复的 `compactEmbeddedJSONBlocks` 兜底扫描。

### 最终全量验证实测结果（全部最终修改后执行）
1. `go vet ./...`（Windows）→ **PASS**（退出码 `0`）
2. `GOOS=linux GOARCH=amd64 go vet ./...`（Linux 交叉校验 `cli_wrap_unix.go`）→ **PASS**（退出码 `0`）
3. `go test ./... -count=1` → **ALL PASS**：
   - `github.com/XavierJu007/Babel-Compiler/babel-go`：`ok`（`10.008s`，含 `TestAuditHotPathIdleTimeoutAndAmortizedWriteDeadline` 与 Round-1 ~ Round-5 全部回归单测）
   - `github.com/XavierJu007/Babel-Compiler/cmd/babel-release`：`ok`（`0.258s`）
   - `github.com/XavierJu007/Babel-Compiler/internal/evalrun`：`ok`（`1.004s`）
4. `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` → **83 / 83 PASS**（`0 fail`，`195.1575ms`）

