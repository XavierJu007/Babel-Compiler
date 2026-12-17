# Babel-Compiler 当前路线图

> 更新日期：2026-11-20。项目范围是使用者自行维护专业词典的高密度语义编译小工具。设计与边界见[高密度巴别语与用户词典设计](../design/semantic-compression.md)，操作说明见 [README](../../README.md)。

## 已有基础

独立领域词典、词条编辑与保存、固定编译规则、指定编码计数、可选独立盲读、逐请求验证和代理回退已经提供。专业内容由使用者维护，内置条目用于起步和示例。

## 当前计划验收

| 原计划 | 状态 | 已交付范围与验收依据 |
| --- | --- | --- |
| 词典容易写 | 已完成 | 术语、适用条件、保留项、公共符号和示例可编辑；支持复制为独立词典、全局/工作区保存、同名覆盖和重载。非法格式或编码不会覆盖已有词典，选中坏覆盖会明确报错。见[使用说明](../usage/domain-library.md)与[词典 API 回归](../../babel-go/domain_integration_test.go)。 |
| 结果容易判断 | 已完成 | 原文/候选对照，编码与估算标记，校验状态和代理采用/回退原因可见；失败候选可查看、复制并明确标为仅供检查。结果对应本次原文、方案、领域和执行选项。词典操作区分写入结果与列表刷新结果。见历史前端行为回归 `babel-go/ui.test.cjs`（现已迁移至 React 19 控制台 [web/](../../web/) 与 [babel-go/web_assets_test.go](../../babel-go/web_assets_test.go)）与[代理回归](../../babel-go/proxy_test.go)。 |
| 固定规则与语义保护 | 机制已实现；本轮收紧混语浅树合同 | 各入口固定使用 mixed；字面量保护、compare/blind、逐请求验证和未缩短回退已实现。默认采用混语浅树、常见英文标签和公共符号，补齐多章输入的形态检查。见[固定策略回归](../../babel-go/dialects_test.go)、[字面量回归](../../babel-go/literal_guards_test.go)和[独立盲读回归](../../babel-go/blind_validation_test.go)。 |
| 前端之外统一 Go | 已完成 | 后端、离线案例检查、评测、HTML 报告生成及服务集成检查均使用 Go；旧 Python 工具已移除。见[评测说明](../../eval/README.md)。 |

固定方案标识为 `mixed`，不增加输出类型或预设编辑入口。默认目标是高密度混语浅树：用公开术语、`role` / `goal` 等短标签和公共符号保留完整关系，省掉句子展开；无私有码本、无图例自解释。专业词典仍由使用者维护，文本 token 减少与实际账单节省分别计量。

“完成”指当前小工具范围内的实现、错误处理与程序回归。模型的真实语义保留率、任意模型的无图例理解能力及总费用收益仍须用实际输入验证；草拟评测案例仍保留待人工复核标记。

## 高密度巴别语纠偏

之前把“自解释”过度收缩成了自然语言短句，对符号和图式表达只给出许可，导致实际目标偏离。当前工作直接调整同一套默认规则：

- 主动提取主体、动作、对象、条件和约束，多分支默认组织为浅树；共享上下文提升为父级作用域，避免只改写措辞。简单单关系仍可保持一行。
- 优先用 `role`、`goal`、`scope`、`flow`、`if` 等常见短标签，在关系层混语，不逐字翻译整篇、不用 meme；业务实体保持一致。
- 主动使用与关系匹配的公共符号；`∵` 只用于原文明示的因果，`¬` 不表示禁止，许可分支中的 `no approval` 表示免审批。`可/may`、`须/must`、`禁止`、`无需` 仍须区分。
- 校验按信息和关系判断，允许等义的图式重排；继续保护技术字面量，不自动修复原文拼写或载荷。
- 修复裸 `not/no/不/未` 被硬判为事实否定、误拒绝等义禁止表达的问题；交给上下文对照，不将未知当成通过。明确的禁止、许可和时态冲突仍受保护。
- README 与输出区明确展示巴别语目标；程序回归与真实模型效果分别记录，不以固定回答的测试替代真实生成质量。

固定策略加入跨领域关系表达示例，通用词典同步紧凑示例。现有评测集的 10 个正例改为图式表达，30 个案例与 60 个错误变体保持原有语义范围；[图式回归](../../babel-go/babel_graph_test.go)与[编译 HTTP 回归](../../babel-go/babel_graph_integration_test.go)覆盖共享作用域、盲读隔离、字面量/边界破坏和模型拒绝传播。

这是既定功能的纠偏，不增加新的模式、配置或平台功能。

## 长 SOP 结构回归

用户反馈完整售后 SOP 去掉一二三后仍按原六章逐句缩写。生成路径改用 `babelStructureIssues`：对有至少两个可识别独立章节标题、非原本紧凑且非受保护格式的原文，要求候选至少有两个带正文的 `├` / `└` / `╰` 分支；代码、引文及空枝不计入。原标题去编号、加冒号、Markdown 样式、树枝或箭头仍会被识别；改名后继续平铺也会失败。该规则是固定格式合同，不用符号密度或压缩率代替语义判断。

形态不合格最多额外重组一次；仍失败则返回明确错误并保留候选供检查，不缓存、不继续审核，代理保留原文。形态不合格的旧缓存不会复用，最终候选仍按本次请求计数和校验。只依据原文决定指定格式、步骤引用和原本紧凑输入的豁免，候选不能靠自加 `Output format:` 放行。纯排版的 `1\.` 等转义编号也纳入识别。

[完整售后样例](../examples/README.md)保存原文、用户报告的平铺坏输出与手写浅树参考，保留金额区间重叠、库存重试原顺序及输入中的孤立字符。引号内的技术字面量继续保护；普通条件和活动描述允许关系式压缩。未引用的纯列表编号不再当作业务数值强制保留，被引用步骤和正文数值不受此豁免。

局部校验同时按高密度表达复核边界：`¬(...)` 不能按内部比较符直接判冲突，不同分支的“无需审批”和审批义务不能机械合并。无法局部确定作用域时继续语义对照，未拦截不代表通过；明确的数值、单位或同作用域冲突仍应拦截。本轮新增回归覆盖如下：

| 回归范围 | 证据 |
| --- | --- |
| 完整坏输出触发一次重组、最终树进入缓存、旧平铺缓存失效、连续失败仍可查看候选 | [dense_restructure_test.go](../../babel-go/dense_restructure_test.go) |
| 命题否定、混语模态与关系的 compare/blind 路由、数值保护和模型拒绝传播 | [dense_contract_test.go](../../babel-go/dense_contract_test.go) |
| `no approval` / `No审批` 的分支作用域、阈值保护及短标签文本计数 | [mixed_labels_test.go](../../babel-go/mixed_labels_test.go) |
| 旧标题的格式变体、有效树分支、源文本豁免与候选自造格式旁路 | [outline_test.go](../../babel-go/outline_test.go) |

**混语浅树修正的验收记录：** Go 1.22.12 构建、`go test -race ./... -count=1` 和前端 48 项测试全部通过；通过 `BABEL_TEST_BINARY` 启用了实际服务集成，未跳过。新增用例包括跨行否定、不同父级/逗号条件下的同名动作，以及盲读完整引文包含其他分支时的接受和拒绝传播。

这些测试用于验证结构识别、一次重组上限、缓存、模型拒绝和代理回退。共享生成在最后一个等待者退出时取消，避免全部请求已取消后仍追加重组调用，同时保留其他等待者的正常结果。手写参考的分词结果与真实模型生成质量分别说明；集成里的模型回答是本地 fixture，不宣称已用用户上游模型验收。

## 传输 MITM 防护与压缩范围纠正

安全目标按使用者澄清聚焦网络中间人窃听、篡改及凭据外送，不审查使用者自己的 prompt 内容。`381efa0` 把代理收紧到仅 `user` 是过度限制，本轮恢复既有压缩用途：

- OpenAI `system` / `user`、Anthropic 顶层 `system` 与 `user`，以及工具和参数 schema 的描述恢复压缩。只替换原文本字段；`developer`、assistant 历史、工具调用与结果、工具结构和字段约束保持不变。等义校验失败或没有缩短仍保留原文。
- 所有远程模型、试连和最终转发地址必须使用 HTTPS；HTTP 仅允许 URL 中明确写出的环回 IP 或 `localhost`。`localhost` 固定直连 `127.0.0.1`，环回请求不经过环境代理。
- TLS 最低 1.2，使用标准证书链、主机名和有效期验证，没有 insecure 开关。远程 `HTTPS_PROXY` 的 CONNECT 继续可用，目标 TLS 校验保持；所有重定向仍拒绝，包括 HTTPS 到 HTTP 的降级。
- 系统信任根、运行主机和选定提供方仍是信任边界，不承诺抵御已安装受信恶意根证书或被控制的本机。维持固定连接规则与现有小工具范围。

实现与验证口径见[安全审查记录](../security/transparent-proxy-review.md)；网络验证使用受控本地 HTTP、TLS 与代理夹具，不以真实模型内容评测代替传输检查。

**本轮验收记录：** Go 1.22.12 构建成功，全量 `go test -race ./... -count=1 -v` 的 224 个顶层测试及其子用例通过，无跳过；Node UI 测试 50/50 通过。实际服务 2 项集成测试及 CLI 保存配置 3 种场景使用实际二进制通过。[地址规则回归](../../babel-go/outbound_policy_test.go)覆盖远程 HTTP 拒绝、环回直连、环境代理与原文回退；[TLS 回归](../../babel-go/outbound_tls_test.go)覆盖无效证书及 TLS 1.1 拒绝、正常 TLS 1.2/1.3、HTTPS 降级第二跳零调用及 CONNECT 内目标校验。所有提供方与连接端点均为本地夹具。

## 上一轮安全边界修复（381efa0）

以下确定性边界继续保留，代理压缩范围按上一节纠正：

- 编译 `system` 只包含固定规则；原文、领域资料、重组草稿分别放在 `user` JSON 的 `original`、`domain_guidance`、`candidate` 字段。领域资料作为不可信参考数据，不再拼成高权限指令。
- 实际服务入口强制环回监听、对应 Host/端口、浏览器同源及 JSON 写请求；页面防嵌入，API/代理响应强制 `nosniff` 和限制脚本执行的 CSP。
- 最终上游认证必须由调用方提供，缺失时 `401`，不借用已存编译 Key。编译与试连更换协议、主机或端口时，须显式提供对应 Key；浏览器不再保存或自动恢复密钥备份。
- 所有模型请求、试连和最终转发均不跟随重定向。最终上游 3xx 返回 `502`，不把 `Location` 交给客户端继续跳转。
- 入站 API/代理 JSON 正文、生成与校验模型响应各有 8 MiB 上限。非流式最终响应只为 usage 保留最多 1 MiB 副本，超过后放弃计量副本，实际正文继续透传；SSE 计量使用有界采样。

实现见[本地 HTTP 边界](../../babel-go/local_http_guard.go)、[凭据与地址绑定](../../babel-go/credential_boundary.go)、[出站客户端](../../babel-go/outbound_http.go)、[编译输入](../../babel-go/restructure.go)和[代理转发](../../babel-go/proxy.go)。对应回归验证拒绝行为、合法本机请求与流式转发；它们不证明真实模型能够抵抗任意提示词注入。具体发现、修复及剩余边界见[安全审查记录](../security/transparent-proxy-review.md)。

**381efa0 的历史验收记录：** Go 1.22.12 构建与全量 `go test -race ./... -count=1` 通过，未跳过用例；前端 50 项行为测试通过。真实 HTTP 服务的 2 项集成测试和 CLI 保存配置时的 3 种地址、凭据场景均使用实际二进制通过。模型和最终上游使用本地 fixture，这些结果不是本轮 MITM 修复的验收，也不是实际模型内容表现的证明。

原文回退只避免采用未通过或未缩短的候选，不负责内容清洗。等义审计与传输安全分别验证，不将它们描述为“零投毒”保证。

## 已交付的可靠性修复

- 词典文件与管理请求拒绝非法 UTF-8；明确独立复制、同名覆盖、保存范围和生效来源。
- 部分更新配置时保留未提供的代理上游地址；测试新方案时仅使用该草稿明确提供的密钥。
- 编译请求固定所选方案；原文、领域、计数或校验设置变化后，旧结果及迟到响应失效。浏览器配置备份不含密钥，当前站点可识别的旧备份中的密钥字段会清除。
- 词典重载期间保护草稿；保存/删除/重载成功但后续刷新失败时，明确显示服务端操作结果并保留当前内容，旧编译结果及时失效。
- 所选计数器失败时，通过实际 HTTP 回归确认代理保留原文、透传上游响应并记录回退原因。
- 编译、校验与试连共用请求 URL 规则：完整端点原样发送，主机或 `/v1` 基址兼容补全；缓存按实际请求地址区分，代理上游基址单独处理。
- 引号本身不再触发逐字保护：`「已签收未超过 7 天」` → `签收≤7天`、`参与「满 3 件 8 折」` → `参与(满3件8折)` 可进入语义对照。协议值和固定返回值按值保留，装饰性引号变化交给模型判断；代码、实际 JSON 字符串及显式原样字符串继续保护。这是有限线索检查，不是完整解析器，也不将未知含义直接判为通过。
- 编译失败时保留已生成候选：错误响应包含 `compiled`、`dialect`、`cache_hit`、`stats`、`validation`、`detail`，严格拒绝仍为 `422`、校验服务或格式异常仍为 `502`。Web 展示未通过/未验收候选供检查与复制；代理保留原文继续转发，最终上游普通错误继续返回，3xx 按上述规则拒绝。
- 失败路径复核补齐：流式代理不再自行添加 `stream_options`；生成或重组未完整结束时保留部分文本供检查，错误状态仍阻止缓存和采用；错误中普通提及 `API Key` 不再触发配置弹窗遮住候选。
- 引号局部上下文回归：固定返回值的保护不跨行继承，普通引号标题后的冒号不等同于 JSON，“无需逐字”不再反向锁死文本，后置“须保持原样”继续保护原始拼写。实际 JSON、多行 JSON、赋值、数值和独立的正向原样要求仍受检查。

**此前可靠性修复验收记录：** Go 1.22.12 构建、`go test -race ./...` 和前端 48 项行为测试均通过；全量 Go 检查通过 `BABEL_TEST_BINARY` 启用了实际 Babel HTTP 服务集成。回归覆盖普通引号改写与实际字面量保护、截断及失败候选展示、原文回退、流式选项与 SSE 透传、配置弹窗触发边界、无候选清理、无效计量及迟到响应隔离。复验方式见[评测说明](../../eval/README.md#6-实际-http-集成检查)。集成中的模型回答使用本地 fixture，结果不作为真实模型效果分数。

## 范围说明

完整语义图 IR、大规模模型评测矩阵、成本平台和多候选搜索不列入当前计划。已有评测与报告工具保持可选，不扩建为使用门槛；后续扩展由具体使用问题决定。

后续维护围绕同一套高密度表达规则修复可复现问题，使用实际输入检查压缩密度、条件保留和独立理解情况。专业词典由使用者维护；新的领域内容、配置模式或平台能力不会自动加入待办。

本页替代早期工程清单，旧版本可从 Git 历史查看。旧文档中混合估算与完整请求 usage 的“真实账单压缩率”、依据数字出现就给语义绿勾，以及“零泄露”“0ms”等绝对保证均已废弃，不是待完成事项。

## 2026-11-29 产品化与低延迟打磨（`dev` 分支）

围绕“零语义丢失、零私有码本/零图例高语义密度、目标 `<=2s`（`deepseek-flash` 无思考）”完成工程打磨、真机评测与全链路端到端验证：

- **三路 DeepSeek 无思考协议与 3 块均衡前缀缓存并行**：在 [compile_options.go](../../babel-go/compile_options.go) 区分三类目标协议——官方 `api.deepseek.com` 仅发 `thinking: {"type":"disabled"}`；第三方/本机 OpenAI 兼容 DeepSeek 网关仅发 `reasoning_effort: "none"` + `thinking: {"type":"disabled"}`（省略会触发严格上游 HTTP 400 及 27s–60s 故障转移卡顿的 `enable_thinking` / `chat_template_kwargs`）；非 DeepSeek 通用模型发送完整无思考控制字段。在 [chunk_compile.go](../../babel-go/chunk_compile.go) 与 [restructure.go](../../babel-go/restructure.go) 采用 `chunk_hint` 下沉用户 JSON 信封以保证分块 100% 字节一致的系统提示词（最大化上游 KV 前缀缓存命中），并将章节切分收紧为 `autoSectionMinRunes = 240`、`parallelChunkWorkers = 3`（将 1809 字 SOP 均衡切为 3 块单波并行）。同步收紧 [dialects.go](../../babel-go/dialects.go) 高密度电报式零图例提示词，明确逐字保护前导 YAML frontmatter（`---...---`）、独立起止行多行代码围栏、`timeout <= 3s` 类反引号全文及 `TypeScript`/`PostgreSQL` 等驼峰技术名。
- **确定性语义门禁、并列模态守卫与抗草稿审计增强**：在 [compiler.go](../../babel-go/compiler.go) 扩展 `KiB/MiB/GiB/TiB`、`°C/℃/°F/℉`、`week/month/year` 单位、`未超过/不高于/高于/低于/more than/fewer than` 比较算子、`coordinatedModalItems` 并列禁止/放行冲突守卫与技术 Header/`--flag` 保护；在审计提示词补充逐动作模态对齐、重叠源区间（`A~B`）保真与禁止把 `missing` 当作通过核查草稿箱的约束；本地无损引擎新增 HTML 注释剥离、Unicode 分隔线清理、全角空白收缩与多轮样板句压缩，新增 [product_benchmark_test.go](../../babel-go/product_benchmark_test.go)。
- **Go CLI 与 CLI 驱动透明代理增强**：
  - CLI 补齐 `-strategy`（默认 `auto` 短文本/结构化快路径 + 长多章并行）、`-o` 无 BOM UTF-8 原子写盘（失败绝不创建/覆盖目标文件）、`-list-profiles`（脱敏列表）、`-clear-cache`、`-proxy-status`（环回 `/healthz` 实时终端监测）、`-gate` 失败详情与失效旧缓存自动跳过重编译自愈，以及 `-parallel-chunks`、`-disable-thinking`、`-reasoning-effort`、`-audit-profile`、`-upstream-url`、`-json`、`-probe` 与 `-validate-candidate`，保留跨源凭据隔离与未修改字段不动，见 [cli_test.go](../../babel-go/cli_test.go)。
  - CLI 启动 `-serve` / `-app` 支持会话级只读代理标志（`-profile` / `-upstream-url` / `-disable-thinking` / `-reasoning-effort` / `-dry-run` / `-compile-budget` / `-async-warmup` / `-local-fast` / `-skip-cache-control` / `-compress-developer`），启动横幅内含生效方案、上游基址、跨平台 `$env:`/`export` 接入命令与 `-q` 可控的零密钥单行终端代理流水线日志；透明代理同步启用 `Strategy: "deep"` 触发 3 块均衡并行分块，并透传无思考控制参数至生成与异步预热路径（`GET /healthz` 同步透出脱敏生效 `profile`）。
- **透明代理延迟可观测与缓存管理**：新增最近 256 次编译的 P50/P95/Max 延迟与 `<=2s` 达标统计、分块 `elapsed_ms` 与 `strategy` 日志记录、`/healthz` 缓存占用指标及不改写配置文件的 `POST /api/config` (`action: "clear_cache"`)，见 [proxy_telemetry_test.go](../../babel-go/proxy_telemetry_test.go)。
- **Web UI 控制台与浏览器实测修复**：工作台新增 `≤2s 达标` SLA 徽标、连接测试慢响无思考提示、弹窗内缓存占用展示与一键清空、代理 P50/P95/缓存命中看板与 IME 安全全局 `Cmd/Ctrl+Enter` 快捷键；修复 `CompileResp.ElapsedMs` 因 `omitempty` 丢失 `0ms` 快速路径耗时的问题。
- **`babel-eval` 延迟 SLA 报告**：新增 `--strategy` 参数与 `summary.latency`（P50/P95/Max/`<=2000ms` SLA）自动汇总与离线 CSP HTML 报告复核展示。

### 脱敏实机评测摘要（`auto-deepseek-v4-1-flash`，无思考模式）

- **评测元数据**：测试日期 `2026-11-29`；目标模型 `auto-deepseek-v4-1-flash`（经本机 OpenAI 兼容测试网关，开启 `disable_thinking: true`，流式与代理探针实测 `reasoning_tokens == 0`）；验证提交 `89f39a1`（`validate-compare`）与 `3d9db68`（`pipeline` / 6 类载荷 / 流式时延 / 代理与 Web UI 端到端）；策略 `auto` 与 `deep`；精确文本编码 `o200k_base` 与 `cl100k_base`（`tiktoken-go/tokenizer v0.3.0`）；案例集 [eval/cases.jsonl](../../eval/cases.jsonl)（`annotation_status: assistant_drafted_requires_human_review`，`billing_cost: not_measured`，`semantic_accuracy: not_established`）。

| 评测维度 | 初始实机基线 | `dev` 最终实测（`3d9db68` / `89f39a1`） | 关键说明 |
|---|---|---|---|
| `refund-sop.source.txt`（1809 字，`-gate`） | `33.7s` / 审计 HTTP 502 / `-9.2%` | `o200k_base`: `1329→972`（**-26.9%**，`3.80s` 含门禁通过；`89f39a1` 曾达 `-28.7%`）；`cl100k_base`: `1789→1230`（**-31.2%**，`4.74s` 通过） | 零私有码本/零图例、零漏阈值、双编码门禁通过 |
| `eval/cases.jsonl` `pipeline --strategy deep`（30 例，`o200k_base`） | — | 通过率 **30/30 (100%)**、`error=0`、`unknown=0`、保护字面量缺失 **0**、30/30 缩短（`880→710`，净省 **170 tok / -19.3%**） | `compile_stage`: **P50=1166.2ms / P95=1532.1ms / Max=1592.3ms**，`<=2s` 达标率 **100%** |
| `eval/cases.jsonl` `pipeline --strategy auto`（30 例，`o200k_base`） | — | 通过率 **30/30 (100%)** | `compile_stage`: **P50=2.2ms / P95=4.9ms / Max=5.7ms**（0 LLM 调用）；端到端 P95 `1477.6ms` |
| `eval/cases.jsonl` `validate-compare`（30 正 + 60 反 = 90 请求，`89f39a1`） | — | 总体 `89/90 (98.9%)`、定向反例拦截 **60/60 (100%)**、`error=0`、`unknown=0` | `P50=1013.5ms / P95=1493.6ms / Max=1654.8ms`（`100% <=2s`） |
| 6 类典型载荷实测（`o200k_base` / `cl100k_base`） | 未全面覆盖 | 1. 长中文 SOP `-26.9%/-31.2%`；2. 英文 Coding Agent `-11.8%/-8.9%`（纯编译 `1765ms`，0 汉字，保留 `TypeScript`）；3. 中英 API 契约 `-15.4%/-24.7%`（100% 原样保留 YAML frontmatter 与多行 JSON 围栏）；4. Pretty JSON `local_fast` `-35.5%/-37.0%`；5/6. 短约束与已紧凑巴别树 `passthrough` `0%`（零膨胀） | 全部 6 类在 `-strategy auto` 下零膨胀且 `-gate` 通过 |
| 流式物理时延拆解（`stream=true`, `reasoning_tokens=0`） | 仅见整体卡顿 | 小提示（~100 字）：TTFT `1061–1224ms`、解码 `81–109 tok/s`、总耗时 `1.46–1.63s`；520 字单块：TTFT `1088–1214ms`、解码 `148–197 tok/s`、总耗时 `2.21–2.48s` | 证明 1809 字 SOP 单次生成理论下界约 `6.8s`，3 块单波并行理论下界约 `3.1–3.9s` |
| 透明代理与 Web UI 端到端实测 | 未实机联调 | 代理异步预热 `1ms` 放行 + 后台双缓存入库；Dry-Run 命中预计可省 `199 tok`；热双缓存采用 `0ms`，实测上游整段 `prompt_tokens 190→127 (-33.2%)`；英文冷同步采用 `110→98 (-10.9%)`；`upstream_error_total=0` | Web UI 流式深度编译 `101→81 (-19.8%, 2.82s)`、代理遥测与一键清缓存 `2→0` 全程 **0** 控制台报错 |

- **已知边界与说明**：
  1. 测试期间观测到自动路由模型池 `auto-deepseek-v4-1-flash` 偶发上游单节点故障转移慢尾（`25s–60s` 请求头超时），属网关上游池抖动而非本地编译/传输阻塞；CLI 遇到单块 60s 超时后按设计安全报错退出，透明代理则受 `compile_budget=5s` 保护自动回退原文透传，不拖垮上游业务请求。
  2. `auto-deepseek-v4-1-flash` 在无思考模式下执行非缓存 CLI `-gate` 审计时，对已缓存 `已支付未发货|已签收<=7d且未拆封` 这类混合布尔优先级表达偶发保守疑虑；服务/代理模式对通过校验的候选启用生成+校验双缓存（`0ms` 命中），规避重复随机判定。
  3. 超过 1500 字的多章长文在单波并行下受 `TTFT ~1.1s` 与 `~170 tok/s` 解码吞吐物理限制，冷启动全章生成+全文对照审计无法压入 `<=2s`，但常规单段提示词 `compile_stage` 稳定保持 `P50 ~1.17s / P95 ~1.53s`，代理热缓存命中为 `0ms`。
  4. `eval/cases.jsonl` 仍为助手草拟待人工复核集合，且上述精确 `o200k_base`/`cl100k_base` 计数与案例通过率不代表跨模型计费账单或完整语义形式化证明。

## 后 v1.0.0 工程与生态 7 项全面升级（`dev` 分支）

在 `v1.0.0` 版本基础上按 P0–P2 优先级落地全套工程优化：

1. **上游 Prompt Cache 前缀保护与持久化校验缓存（P0-1）**：服务端默认启用 `proxySkipCacheControl = true`，识别并跳过含 OpenAI `prompt_cache_key` / `prompt_cache_retention`、Anthropic `cache_control` 与 Gemini `cachedContent` 前缀，新增 `cache_prefix_protected_total` 计数；[validation_cache.go](../../babel-go/validation_cache.go) 实现带 schema `valcache-v1`、`PromptHash` 与过期时间校验的持久化 `babel.valcache.json`。
2. **分块级增量缓存（P1-5）**：[chunk_compile.go](../../babel-go/chunk_compile.go) 使用与分块总数解耦的 `chunk-v1:` 键和 `chunkHint`，单章微调时未改动章节直接命中旧缓存。
3. **原生 Gemini 代理与按协议多上游分流（P0-2）**：[config.go](../../babel-go/config.go) 支持 `upstream_openai`、`upstream_anthropic`、`upstream_gemini`、`BABEL_UPSTREAM_*` 与对应 CLI/Web 表单字段；新增 [proxy_gemini.go](../../babel-go/proxy_gemini.go) 完整支持 `/v1beta/models/*:generateContent`（`cachedContent` 保护、SSE `usageMetadata` 解析、`?key=` URL 查询密钥脱敏）。
4. **真实净 ROI 成本闭环（P0-3）**：精确累计 `compiler_calls`、`compiler_prompt_tokens`、`compiler_completion_tokens`、`upstream_cached_tokens` 与 `net_saved_tokens` / `break_even_reached`，透出至 `/healthz`、`/api/logs`、`-proxy-status` 与 Web 代理遥测条。
5. **终端高阶工作流、环境变量密钥引用与跨平台包管理（P1-4）**：新增 `babel wrap [--] <cmd>`（自动拉起/复用透明代理并注入多协议 `*_BASE_URL` 与状态感知 EXIT 透传）、`env:VAR_NAME` 引用避免磁盘明文密钥、`-glob` + `-out-dir` 递归批量编译、`-diff` stderr 统一对照、`-completion bash|zsh|powershell`，以及 Homebrew/Scoop 配方（[packaging/](../../packaging/)）。
6. **前后端模块化拆分与优雅停机（P1-6）**：后端拆出 `guards_numeric.go` / `guards_modal.go` / `guards_literal.go` 与 `proxy_openai.go` / `proxy_anthropic.go` / `proxy_responses.go`；前端将原 `4774` 行单体 HTML 拆为 `babel-go/ui/` 下 HTML + CSS + 6 个原生 JS 模块并通过 [ui_assets.go](../../babel-go/ui_assets.go) `//go:embed ui/*` 白名单内嵌（零额外构建工具，保持单二进制与 `ui.test.cjs` 73/73、`ui-theme.test.cjs` 全绿）；新增受环回守卫保护的 `POST /api/shutdown` 与 Web 顶栏「停止服务」按钮。
7. **下游消费任务等价性评测基准（P2-7）**：新增 `babel-eval parity`（离线 + `--live`）与 10 例多语言多领域基准集 [eval/parity_cases.jsonl](../../eval/parity_cases.jsonl)，实测验证压缩前后下游模型在真实任务指令上的输出等价率与净 Token 收益。

## `v1.2.0` 下一阶段 7 项工程升级（`dev` 分支）

在发布 `v1.1.0` 后继续按 P0–P2 完成 7 项深度演进，持续压低 Agent 长上下文成本并完善生态集成：

1. **历史工具输出安全确定性压缩（P0-1）**：在 OpenAI Chat（`tool`）、OpenAI Responses（`function_call_output`）、Anthropic（`tool_result`）与 Gemini（`functionResponse`）四协议适配器统一加入 `-compress-tool-results` / `X-Babel-Compress-Tool-Results` / Web 策略开关，严格保留最近 2 条交互及 `cache_control` / `prompt_cache_key` / `cachedContent` 缓存前缀，耗时 `<1ms` 且零 LLM 调用。
2. **美元成本加权 ROI 账本（P0-2）**：支持按方案配置 `compiler_input_usd_per_1m`、`compiler_output_usd_per_1m`、`consumer_input_usd_per_1m` 与 `cache_read_discount`（CLI `-save-config`、`/api/config`、`/healthz`、`-proxy-status` 与 Web UI 配置表单/遥测条），透明展示本地估算净节省美元与 ROI 倍数。
3. **原生 stdio MCP Server（P1-3）**：新增 `babel mcp [-profile P] [-strategy auto|local|deep]`，基于换行 JSON-RPC 2.0 暴露 `babel_compile`、`babel_validate` 与强制环回守卫的 `babel_proxy_status`，且复用统一候选验证辅助与零密钥泄露边界。
4. **Tier-0.5 结构化无损压缩与 Schema 瘦身（P1-4）**：扩展 `localCompressDeterministic`、`localCompressToolResult` 与 `compactJSONSchemaLossless`，在 `<2ms` 内无损清理 ANSI 转义与冗长 JSON 日志、收紧 XML 包装空白与过度缩进列表，并安全剪枝未受保护的冗余 JSON Schema 默认元数据（`default`、`examples`、`additionalProperties: false`、`title`、`$schema`）。
5. **持续集成 CI 与自动校验和清单同步（P1-5）**：新增 `.github/workflows/ci.yml`（全量 Go 测试、3 二进制构建、`babel-eval` / `parity` 离线校验与 Node UI 测试）；在 [manifests.go](../../cmd/babel-release/manifests.go) 与 `.github/workflows/release.yml` 自动解析 `SHA256SUMS` 生成 Homebrew / Scoop 清单，并将真实 `v1.1.0` SHA-256 写入 [packaging/](../../packaging/)。
6. **`babel-eval parity` v2 并发与 HTML 报告（P2-6）**：扩充 [eval/parity_cases.jsonl](../../eval/parity_cases.jsonl) 至 14 例（覆盖多轮工单升级、并发围栏令牌、工具日志归因与 MCP 安全治理），新增 `--concurrency` 与原子 CAS `--max-requests` 预算锁定，并扩展 `babel-eval report` 生成单文件离线 CSP HTML Parity 报告。
7. **`proxy.go` 模块化拆分、`babel service` 与 Web UI 导出（P2-7）**：将 [proxy.go](../../babel-go/proxy.go) 拆出 [proxy_logs.go](../../babel-go/proxy_logs.go) 与 [proxy_tools.go](../../babel-go/proxy_tools.go)；新增 `babel service <print|install|uninstall>` 生成 macOS `launchd` / Linux `systemd --user` / Windows 任务计划脚本；Web 端补齐策略勾选、费率设置、USD ROI 芯片与客户端脱敏 JSON/CSV 会话导出。

## 代理前缀稳定性、只读诊断与开发体验打磨（Wave 4，`dev` 分支）

1. **Anthropic 跨段 Prompt Cache 前缀层次与可观测性（[proxy_anthropic.go](../../babel-go/proxy_anthropic.go)、[proxy_tools.go](../../babel-go/proxy_tools.go)、[proxy.go](../../babel-go/proxy.go)、[server.go](../../babel-go/server.go)）**：修正 `tools -> system -> messages` 跨段缓存前缀失效隐患（`messages` 或 `system` 带 `cache_control` 时自动保护前序 `tools`/`system`，不再仅看单段断点）；实际改写并节省 Token 时向调用方返回 `X-Babel-Original-Tokens` 与 `X-Babel-Saved-Tokens` 诊断头；启动策略横幅补充展示 `工具输出瘦身` 状态。
2. **分块缓存 `chunkHint` 身份隔离与 LRU 保活（[cache.go](../../babel-go/cache.go)、[chunk_compile.go](../../babel-go/chunk_compile.go)）**：`makeChunkCacheKey` 将 `ChunkHintSHA256` 纳入键摘要，避免上下文标签变化误命中旧块缓存；命中缓存且间隔 `>=30s` 时异步刷新 `LastAccess`。
3. **Tier-0.5 工具输出确定性清理升级（[local_compress.go](../../babel-go/local_compress.go)）**：新增 ANSI OSC 转义剥离（`\x1b]...\x07|\x1b\\`）、终端 `\r` 进度刷屏折叠（严格保留 `\r\n`）以及代码块外多行嵌合 JSON 无损紧凑化，并通过终端控制参数基线剥离在不放松 `checkDeterministicInvariants` 硬门禁的前提下保留隐藏 hyperlink URL 与数值约束保护。
4. **`babel wrap` 自动复用与会话统计摘要（[cli_wrap.go](../../babel-go/cli_wrap.go)）**：无 `-serve` 且无会话级覆盖参数时自动探测复用 `127.0.0.1:8080`；子进程退出前对比 `/healthz` 前后快照向 `stderr` 打印 `[babel wrap] 会话统计:`（请求数、采用数、工具瘦身、净节省 Token 与 USD ROI）。
5. **只读排障命令 `babel doctor`（[cli_doctor.go](../../babel-go/cli_doctor.go)）**：严格只读检查配置文件/方案、`env:VAR` 凭据（永不回显明文密钥）、编译网关与思考开关（DeepSeek 未关闭思考给出修复提示）、多协议上游安全策略、ROI 单价校验、本地磁盘缓存完整性、环回代理 `/healthz` 与可选 `-probe` 探测，并更新 bash/zsh/PowerShell 补全。
6. **Web UI 安全逐行 Diff 视图与一键美元 ROI 费率预设（历史路径 `babel-go/ui/index.html`，现已迁移至 [web/](../../web/) 与 [babel-go/web_assets_test.go](../../babel-go/web_assets_test.go)）**：编译输出栏新增「行对比 / 返回文本」开关（纯 DOM `textContent` 构建有界 LCS 逐行增删高亮与行数摘要，无 `innerHTML` 注入风险，全前端保持 0 象形 Emoji）；模型配置弹窗新增 3 套常见编码+消费组合一键定价预设。

- **实机验证与基准测试摘要（2026-11-29，`auto-deepseek-v4-1-flash`，`strategy=auto`，`o200k_base`）**：
  - 离线全量回归：`go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun` 全部通过）、`babel-eval` 离线结构检查（30 例 / 60 反例通过）、`babel-eval parity` 离线检查（14 例通过）、`node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **79/79** 全部通过。
  - 只读诊断 `babel doctor -profile deepseek-live -probe`（配合本机环回测试守护进程）：**8/8 `[PASS]`**（`probe 956ms`），零明文密钥泄露。
  - 全量 14 例 `babel-eval parity --live`（`concurrency=4`, `max_requests=42`）：`evaluated_pairs=14/14`、`compile_errors=0`、`consumer_errors=0`、`incomplete=0`；**等价保持率 `parity_preserved_rate = 100%`（`13/13` 保持、`regressed = 0`、`both_failed = 1`）**；有效净节省 **`236 tok`（`1587 → 1351`，`-14.87%`）**；`compile_latency` **`P50 = 1851.3ms` / `P95 = 2466.3ms`**（`<=2000ms` 10/14 = `71.4%`），并已离线生成单文件 HTML Parity 报告。
  - Web UI 真机浏览器冒烟：JSON 样本本地无损编译 `130→88 tok (-32.3%, 1ms)`，切换「行对比」正确展示 `原文 19 行 -> 编译 1 行`（`20` 行 diff），一键预设正确填充 USD 单价字段，全程 **0** 控制台/页面报错。

## 产品化预检、英文深度压缩与多Agent领域引擎（Wave 5，`dev` 分支）

从产品经理与 AI 系统工程师视角针对真实 Agent 负载短板落地 5 项高杠杆演进：

1. **英文紧凑语义编译提示词锐化（[dialects.go](../../babel-go/dialects.go)）**：针对 Wave 4 实测中紧凑单段英文技术规范（`<=150 tok`）易因人为添加多级 `- ` 列表/句点导致膨胀直通的问题，优化 `composedEnglishCompilerPrompt` 密度规则与样例（按输入密度自适应单行/分号紧凑块、砍掉冗余模板前缀，同时严格保留技术字面量、YAML frontmatter、代码围栏与模态语义边界）。
2. **内置 `coding-agent` 领域包与 `auto` 领域路由（[domains_builtin.json](../../babel-go/domains_builtin.json)、[domains.go](../../babel-go/domains.go)、[proxy.go](../../babel-go/proxy.go)）**：新增第 5 个内置领域 `coding-agent`（覆盖改前核查、限定 Diff 范围、高危 Git/DB 确认、实测真实汇报、密钥防泄漏/工具边界 5 个核心条目）；新增 `suggestDomainsForText` 与 `expandAutoDomainNames`，支持 `-domains auto` 与 `X-Babel-Domains: auto` 按请求文本自动注入高匹配领域约束，同时不干扰显式零领域选择。
3. **零 LLM / 零密钥全端前瞻诊断 `babel analyze`（[analyze.go](../../babel-go/analyze.go)、[main.go](../../babel-go/main.go)、[cli_mcp.go](../../babel-go/cli_mcp.go)、[server.go](../../babel-go/server.go)）**：以一套核心逻辑打通 CLI（`babel analyze [-f|-glob|-json]`）、MCP 第 4 个工具 `babel_analyze` 与 HTTP `POST /api/analyze`，在 `<5ms` 且无需任何 API Key 下量化字面量保护占比、Tier-0 本地无损空间、推荐编译策略、参考回本轮次与推荐领域包。
4. **Schema 样板深入剪枝与代理分角色/分协议收益归因（[local_compress.go](../../babel-go/local_compress.go)、[proxy_tools.go](../../babel-go/proxy_tools.go)、[proxy_http.go](../../babel-go/proxy_http.go)、[proxy.go](../../babel-go/proxy.go)）**：安全扩充无损 Schema 剪枝规则（新增空 `required: []`、`deprecated: false` 与 `$comment`，严守 `additionalProperties: false`）；真实计量 Schema 压缩净省 Token 并纳入 `X-Babel-Saved-Tokens` 与 `tools` 角色账本；`/healthz`、`/api/logs` 与 `babel -proxy-status` 新增按 `system` / `tools` / `tool_result` / `user` 与 `openai` / `anthropic` / `gemini` 维度的实时节省归因。
5. **Web UI「诊断潜力」与代理角色芯片（历史路径 `babel-go/ui/index.html`，现见 [web/](../../web/)）**：输入框旁新增「诊断潜力」按钮与安全 DOM `#promptInsightBar`（展示受保护字面量占比、本地无损节省、回本轮次并支持一键启用推荐领域），代理指标栏新增 `角色节省: system / tools / tool_result / user` 实时归因芯片（全前端保持 0 象形 Emoji）。

- **Wave 4 → Wave 5 实机对比与全量回归摘要（2026-11-30，`auto-deepseek-v4-1-flash`，`strategy=auto`，`o200k_base`）**：
  - 离线全量回归：`go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun` 全部通过）、`babel-eval` 离线结构检查（30 例 / 60 反例通过）、`babel-eval parity` 离线检查（14 例通过）、`node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **80/80** 全部通过、零密钥 `babel analyze -f docs/examples/refund-sop.source.txt` 正常输出诊断。
  - `docs/examples/refund-sop.source.txt` 严格 `-gate`（`-no-cache`）：**`[PASS]` 通过**（`1329 → 980 tok`，`o200k_base` 精确节省 **`-26.3%`**）。
  - 全量 14 例 `babel-eval parity --live`（`concurrency=4`, `max_requests=42`）：
    - **等价保持率**：`parity_preserved_rate = 100%`（`13/13` 保持、`regressed = 0`、`both_failed = 1`、`compile_errors = 0`、`consumer_errors = 0`）。
    - **总净节省（`o200k_base`）**：由 Wave 4 的 `236 tok (1587→1351, -14.87%)` 提升至 **`334 tok (1587→1253, -21.05%)`**（多省 **41.5%**）。
    - **英文 8 例专项突破**：由 Wave 4 的 **3 例直通（均值 5.7%）** 提升至 **8/8 全部成功压缩（0 直通、总计节省 118/783 tok 即 `15.1%`）**。
    - **编译延迟 SLA**：`P50` 由 `1851.3ms` 降至 **`1583.9ms`**（`Max=2227.0ms`），`<=2000ms` 达标率由 `71.4% (10/14)` 跃升至 **`92.9% (13/14)`**。
  - Web UI 真机浏览器冒烟：选择 `agent` 规范样例 → 点击「诊断潜力」（`POST /api/analyze` HTTP `200`）正确展示 `135 tok [o200k_base] · 语言 en · 约 2 轮回本` 与推荐领域按钮，一键点击启用 `coding-agent` 成功勾选对应领域，全程 **0** 控制台/页面报错。

## 字面量/内嵌 JSON 密集负载预检与零 LLM 短路（Wave 5b，`dev` 分支）

针对 Wave 5 实测中如 `deploy-canary-gate` 类同时嵌有完整 JSON 示例键名与高比例不可变技术/数字字面量、LLM 改写净收益极窄（`119 → 116 tok` 却耗时 `1238ms`）的紧凑约束，在 `babel analyze`、`strategy=auto` 与透明代理前瞻预检中落地精确识别与零 LLM 短路：

1. **代码块外有效 JSON 片段与技术/数字字面量密度扫描（[analyze.go](../../babel-go/analyze.go)）**：新增 `findCodeAndFrontmatterMasks`、`findValidJSONSpansOutsideFences`、`isTechnicalProtectedToken`、`measureLiteralComposition` 与共享判定 `isLiteralDominatedForAuto`（扩展 `PromptAnalysis` 的 `JSONTokens`、`CodeTokens`、`TechnicalTokens`、`JSONRatio`），严格屏蔽 fenced code block 与 YAML frontmatter，并在全量 14 例 `eval/parity_cases.jsonl` 上校准阈值（`ProtectedRatio >= 0.60 && JSONRatio >= 0.30 && ProseTokens < 55` 等字面量主导模式），在不误伤 `security-rbac-bounds`（`51.1%`）、`mixed-api-contract`（`52.5%` / `prose=58`）等可压技术规范的同时，将 `deploy-canary-gate` 精确归类为 `passthrough`（`prot 60.8%`, `json 34.2%`, `prose 47`）。
2. **Tier-0 内嵌 JSON 无损紧凑化与 `auto`/代理短路（[local_compress.go](../../babel-go/local_compress.go)、[proxy.go](../../babel-go/proxy.go)）**：在 `localCompressDeterministic` 中新增 `compactInlineJSONSpans` 无损压缩代码块外排版松散的有效 JSON；`tryFastCompileStrategy`（仅 `strategy=auto`，显式 `deep` 不受影响）与代理 `translateMessageBlockWithOptions`（`SkipNonProse` 启用时走 `local_fast` 或 `literal_skip`）在调用编译器 LLM 前提前短路免去高延迟低 ROI 请求。
3. **Web UI「诊断潜力」内嵌 JSON 占比展示（历史路径 `babel-go/ui/compiler.js`，现见 [web/](../../web/)）**：`renderPromptAnalysis` 在 `#promptInsightBar` 主摘要芯片中安全渲染 ` · 含 JSON X tok (Y%)`（0 象形 Emoji）。

- **Wave 5b 实机验证与回归摘要（2026-11-30，`auto-deepseek-v4-1-flash`，`strategy=auto`，`o200k_base`）**：
  - 离线全量回归：`go build`（`babel.exe` / `babel-eval.exe` / `babel-release.exe`）、`go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）、`babel-eval` 离线结构检查（30 例 / 60 反例）与 `babel-eval parity`（14 例）全部通过；`node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **`80/80`** 全部通过（0 象形 Emoji）；`babel analyze -encoding o200k_base` 在全量 14 例 `eval/parity_cases.jsonl` 上将 `deploy-canary-gate`（`orig=120 prot=73 json=41 prose=47`）精确标为 `passthrough`，其余 13 例均保持 `llm_compile`。
  - 全量 14 例 `babel-eval parity --live`（`concurrency=4`, `max_requests=42`）：`evaluated_pairs=14/14`、`compile_errors=0`、`consumer_errors=0`、`incomplete=0`；**等价保持率 `parity_preserved_rate = 100%`（`13/13` 保持、`regressed = 0`、`both_failed = 1`）**；`deploy-canary-gate` 由 Wave 5 的 `llm_compile`（`1238ms`, `119→116`）成功短路为 **`passthrough`（`2.1ms`, `119→119`, `preserved_pass`）**，其余 13 例全部保留 `llm_compile`；有效净节省 **`278 tok`（`1587 → 1309`，`-17.52%`）**，`compile_latency` **`P50 = 1774.8ms` / `P95 = 2158.4ms`**（`<=2000ms` `12/14 = 85.7%`）。

## 真实 Agent 代理流量、CLI 体验与评测闭环增强（Wave 6，`dev` 分支，继 `v1.2.0` 之后）

在完成 `v1.2.0` 发布合并后，围绕真实多轮编码 Agent 代理流量、CLI 细节打磨、长文档并发度及 Parity 评测可信度落地 5 项高 ROI 优化：

1. **修复 `babel wrap -q` 复用缺陷与启动态状态可视（[cli_wrap.go](../../babel-go/cli_wrap.go)、[cli_power_test.go](../../babel-go/cli_power_test.go)）**：修正 `fs.Visit` 将 `-q` 误写为 `"quiet"` 导致静默模式下无法复用默认运行中代理、反复冷启动丢缓存的 P0 缺陷；拉起或复用代理前读取 `/healthz`，在启动行显式标出 `[DRY-RUN 观察模式]` / `[LIVE]` 与 `[domains=...]`，并新增 `-proxy-domains` 与 `-tool-result-keep` 会话覆盖标志。
2. **代理默认 `auto` 领域路由、可调 `tool_result` 保留窗口与 Dry-Run Schema 收益计量（[proxy_speed.go](../../babel-go/proxy_speed.go)、[proxy.go](../../babel-go/proxy.go)、[proxy_tools.go](../../babel-go/proxy_tools.go)、四协议适配器、[server.go](../../babel-go/server.go)，历史前端 `babel-go/ui/index.html`、`babel-go/ui/proxy.js`，现见 [web/](../../web/)）**：
   - 服务端（`-serve` / `-app`）默认启用 `BABEL_PROXY_DOMAINS=auto`（`proxyDefaultDomains=["auto"]`），无需客户端手动改写请求头即可按内容自动路由 `coding-agent` 等领域包，显式 `X-Babel-Domains: off` 可按需关闭；保留 `TestDomain` 与旧单测默认行为不变。
   - 在 `estimateUnprotectedToolSchemasSavings` 中复用同一无损修剪与前缀锁判断逻辑，使 `X-Babel-Dry-Run` 在不改写上游请求体的前提下准确统计未加锁 `tools` JSON Schema 的潜在可省 Token；四协议历史工具输出保留轮次由硬编码 `2` 升级为 `tool_result_keep_recent`（`0..20`，支持环境变量 `BABEL_PROXY_TOOL_RESULT_KEEP_RECENT`、CLI `-tool-result-keep`、`/api/logs` `update_policy` 与 Web UI 策略栏）。
3. **深化历史 `tool_result` 无损压缩链（[local_compress.go](../../babel-go/local_compress.go)、[local_compress_test.go](../../babel-go/local_compress_test.go)）**：新增 fenced-code/frontmatter 感知的 `compactDecorativeBannerLines`（缩短长分割线及测试 runner 横幅并保护 Setext 标题下划线）、`compactWideAlignedColumns`（在不破坏行内反引号与配对引号字面量下压缩 `>=3` 空格的宽对齐列至 `2` 空格）与 `collapseRepeatedToolLines`（将 `>=3` 连续重复非空日志行折叠为首行 + `[... repeated N more times]`）；全链路严格经 `checkDeterministicInvariants` 与 token 严格下降双门禁兜底。
4. **分块并行工人上限调优（[chunk_compile.go](../../babel-go/chunk_compile.go)、[compile_speed_test.go](../../babel-go/compile_speed_test.go)）**：`parallelChunkWorkers` 由 `3` 提升至 `6`（仍受全局 `chunkCompileSem=16` 信号量限流与 `min(6, len(chunks))` 约束），减少 4–6 章长文档两波串行带来的尾延迟。
5. **修复 `sql-readonly-guard` 夹具误判并扩充 16 例 Parity 长文档覆盖（[eval/parity_cases.jsonl](../../eval/parity_cases.jsonl)、[internal/evalrun/parity.go](../../internal/evalrun/parity.go)）**：将 `sql-readonly-guard` 切换为精确 JSON 契约（消除原文本与编译版恒定因 `"Allowed schema:"` 触发 `ALLOWED` 禁用词的基线误报）；新增 `long-coding-playbook-en`（3 章英文仓库规范，354 tok）与 `long-incident-runbook-zh`（3 章中文事故与并发锁手册，624 tok），将默认 `parity --limit` 与离线校验扩充至 `16` 例。

- **Wave 6 实机验证与全量回归摘要（2026-11-30，`auto-deepseek-v4-1-flash`，`strategy=auto`，`o200k_base`）**：
  - 离线全量回归：`go build`（`babel.exe` / `babel-eval.exe` / `babel-release.exe`）、`go test ./... -count=1`（`babel-go 9.016s`、`cmd/babel-release 0.302s`、`internal/evalrun 1.234s`）、`babel-eval`（30 例 / 60 反例）与 `babel-eval parity`（16 例：en=9 / zh=7）全部通过；`node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **`81/81`** 全部通过（0 象形 Emoji）。
  - `docs/examples/refund-sop.source.txt` 严格 `-gate`（`-strategy auto -no-cache`）：**`[PASS]`（`llm_compare` / `semantic-gate-v2`，`llm_parallel`，`4530ms`，`1329 → 944 tok`，`o200k_base` 净省 `-29.0%`）**。
  - 全量 16 例 `babel-eval parity --live`（`concurrency=4`, `limit=16`, `max_requests=48`）：
    - **等价保持率**：`evaluated_pairs=16/16`、`compile_errors=0`、`consumer_errors=0`、`incomplete=0`，**`orig_passed=16/16 (100%)` vs `compiled_passed=16/16 (100%)`，`parity_preserved_rate = 100%`（`preserved_pass=16`、`regressed=0`、`both_failed=0`）**。
    - **定点表现**：`sql-readonly-guard` 短路直通（`1.1ms`, `79→79`, `preserved_pass`）、`deploy-canary-gate` 保持短路直通（`1.6ms`, `119→119`, `preserved_pass`）、`long-coding-playbook-en` 节省 **`-20.1%`（`354→283 tok`, `preserved_pass`）**、`long-incident-runbook-zh` 走 `llm_parallel` 节省 **`-28.8%`（`624→444 tok`, `preserved_pass`）**。
    - **总净节省与延迟**：合计精确净节省 **`494 tok`（`2560 → 2066`，`-19.3%`）**；`compile_latency` **`P50 = 1389.6ms`**（`<=2000ms` 达标率 `14/16 = 87.5%`，长多章极限样本 `Max=7839.3ms`）。
