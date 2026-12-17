# 语义校验与独立盲读

Babel 提供两种校验方式。**默认方式是 `compare`；`blind` 需要显式选择。** 校验方式与是否开启校验是两个选项：CLI 和 `/api/compile` 默认只生成候选，Web 默认勾选「严格校验」，代理始终执行严格校验。

| 方式 | 模型看到什么 | 用途 |
| --- | --- | --- |
| `compare` | 一次对照请求同时看到原文、候选 | 检查候选是否保留原文的约束 |
| `blind` | 阅读器仅看到候选；另一次对照请求看到原文与阅读结果 | 检查候选能否被单独读出原有关系与约束 |

两种方式都会先做本地字面检查，包括明确的技术字面量、代码正文、URL/路径/标识符、数值、部分明确模态冲突和 `required_keywords`。本地检查没有发现冲突，只表示可以继续模型检查，不表示语义已经完整保留。

固定 `mixed` 默认生成混合语言浅树，使用 `role` / `goal` 等常见短标签，并主动将明确关系写为公共符号；简单单关系可以保持一行。校验按候选中的父节点、缩进和括号读取共享主体与条件，不要求逐句展开；盲读引文须覆盖所依赖的上层上下文。树的形态本身不证明其关系完整。

`∵` 只表达原文明示的因果，不能替代一般条件；`¬` 是否定命题，不是禁止动作。许可分支中的 `no approval` / `No审批` 表示免审批，不表示禁止审批。裸 `not/no/不/未`、前提标记“未经”及跨分支模态的作用域需要语境判断；局部无法确定时交给语义模型，不把本地未拦截当作通过。可明确确认的模态冲突、数值改变和字面量破坏仍会拦截。

编译路径使用 [`babelStructureIssues`](../../babel-go/outline.go) 检查固定形态合同。原文有至少两个可识别的独立章节标题、且并非原本紧凑或受保护格式时，候选须有至少两个带正文的 `├` / `└` / `╰` 树分支；代码、引文里的字符和空枝不计入。同时检查多个原标题是否被继续复用：删编号、加冒号、Markdown 标题、装饰树枝或内联箭头都不能代替重组，改名后仍平铺也不满足合同。

形态检查失败最多额外重组一次；仍失败则返回 `422` 与表达结构问题，保留候选供检查，但不缓存、不继续审核、不采用。只依据原文保留指定格式、必要步骤引用及原本紧凑输入的豁免；候选自行添加 `Output format:` 不能跳过检查。该合同在不开启语义校验时也执行，但不适用于独立校验已有候选的 `/api/validate`。未被引用的连续列表编号（包括 `1\.`）可移除，正文数值和实际先后关系不得丢失。

生成、对照、独立阅读和测试连接均按各自方案的请求 URL 发送 POST。当前兼容规则是：只填主机或以 `/v1` 结尾的基址时补全 `/chat/completions`；完整自定义端点原样使用，路径、末尾斜杠和查询参数保留。配置字段仍为 `base_url`。若更换已存密钥所对应地址的协议、主机或端口，必须显式提供目标服务的 Key；同源路径变化可沿用。所有这些请求均不跟随重定向，生成与校验模型响应最多 8 MiB，超限或 3xx 均不能成为校验通过。

远程地址必须使用 HTTPS，并以 TLS 1.2 以上及系统信任根校验证书链、目标主机名和有效期；没有跳过证书校验的选项。HTTP 仅允许地址中明确写出 `127.0.0.0/8`、`::1` 或 `localhost`，其中 `localhost` 固定直连 `127.0.0.1`，所有环回连接都绕过环境代理。远程 HTTPS 可通过 `HTTPS_PROXY` 的 CONNECT 隧道访问，仍验证目标 TLS；HTTPS 到 HTTP 的重定向同样拒绝。最终代理也遵守这套规则。

内部生成请求将 `original` 与不可信领域参考 `domain_guidance` 放在 `user` JSON 的独立字段中；重组时另加失败草稿 `candidate`。领域资料不会进入 `system` 指令，也不会提供给后续对照或盲读阶段。

**引号本身不构成逐字保护条件。** 普通自然语言条件和活动描述允许等义压缩，例如 `「已签收未超过 7 天」` → `签收≤7天`、`参与「满 3 件 8 折」` → `参与(满3件8折)`。开启校验时，这些改写仍须经过语义对照，条件、数值及其作用域不能丢失；不因本地未拦截就判为通过。

代码、协议值和固定返回值继续按原值保护，包括大小写、空字符串和代码缩进。引号用于标示固定返回值时，须保留值本身；装饰性引号可以变化，再由模型判断是否等义。明确要求逐字保留的字符串、实际 JSON 字符串及其转义仍受完整保护；保留代码正文时可以调整 Markdown 围栏。检查依据有限的字面及上下文线索，不是完整语言解析器，含义不明的内容和复杂关系仍交给模型判断。

数值检查支持 `5 <= count` 与 `count >= 5` 这类公共比较方向的重排。数字缺失、可明确识别的比较符或单位冲突仍会拒绝。对于 `¬(count < 5)` 等命题否定，不能只按内部 `<` 判断最终约束；否定范围、列标题中的单位和跨分支条件无法在局部确定时交给模型，不能因为相同数字仍在就认定等义。`cannot`、`may not` 等有能力或可能性含义的词，也不会被一律视为明确禁止。

## 1. blind 如何隔离阅读上下文

阅读器收到固定的中立提取要求，以及最终候选文本。**不提供原文、领域表达库、编译提示词、必留词提示或额外图例。** 它提取实体、主体与动作、对象、条件、范围、模态、否定、数值及其逐字引文，并列出无法确定的歧义。

随后，对照器收到原文和这份结构化阅读结果，包括阅读器提供的引文；不再额外提供候选全文。对照器需要检查遗漏、新增和冲突，不能根据原文替阅读器补齐缺失的理解。

默认阅读器与编译器、对照器使用同一模型方案，但阅读和对照分别发起全新请求，不共享前一步的消息历史。这里的「独立」指上下文隔离；同一模型的判断仍可能相关。也可以指定另一个已保存方案作为阅读器。对照器仍使用本次编译方案。

阅读器必须返回严格 JSON。无依据的引文、明确冲突、空关系集或未决歧义会导致 `failed`；服务异常、截断响应或不合要求的 JSON 会导致 `error`。这些状态都不会通过严格门禁。

## 2. CLI 与 Web

以下命令假定已经保存好 `compiler` 和 `reader` 两个模型方案。所有选项放在输入文本之前。

```bash
# 原文与候选对照；未通过或校验异常时退出，退出码为 1
./bin/babel -profile compiler -gate -validation-mode compare -f prompt.md

# 独立盲读，阅读器使用另一个已保存方案
./bin/babel -profile compiler -gate -validation-mode blind -reader-profile reader -f prompt.md

# 本次改回同一编译方案阅读，覆盖方案里保存的 reader_profile
./bin/babel -profile compiler -gate -validation-mode blind -reader-profile= -f prompt.md

# 保存默认校验方式与阅读器；后续 CLI 仍需 -v 或 -gate 才执行校验
./bin/babel -profile compiler -validation-mode blind -reader-profile reader -save-config

# 配置无思考低延迟参数、独立审计方案并探测连通性/首响耗时（-json 输出结构化结果）
./bin/babel -profile deepseek -base-url https://api.deepseek.com/chat/completions -api-key <KEY> -model deepseek-flash -disable-thinking -audit-profile comparator -save-config
./bin/babel -profile deepseek -probe -json

# 极速策略与独立候选验证
./bin/babel -strategy local -json -f payload.json
./bin/babel -profile deepseek -disable-thinking -strategy auto -parallel-chunks -gate -f prompt.md
./bin/babel -profile compiler -validate-candidate candidate.txt -json -f prompt.md
```

`-v` 执行校验并报告结果，但校验 `failed` 或 `error` 时仍可输出候选；需要阻止失败候选进入后续流程时使用 `-gate`。`-gate` 本身就会开启校验，无需再加 `-v`。`-q` 隐藏统计与审计说明，不改变门禁行为。`-strategy auto|local|local_fast|deep`（其中 `local_fast` 为 `local` 别名）控制本地无损快路径（`<1ms`，零 LLM）或模型深度编译；`-disable-thinking` 与 `-reasoning-effort none|minimal|low` 控制低思考耗时，其中官方 DeepSeek 端点关闭思考时仅注入 `thinking: {"type":"disabled"}`，官方 OpenAI 与 Gemini 兼容端点仅发送 `reasoning_effort`；`-json` 输出结构化 JSON 供脚本/CI 消费。

Web 中，在「本次校验方式」选择 `compare` 或 `blind`，保持「严格校验」勾选。选择 `blind` 后，可在「本次盲读阅读器方案」选择继承方案、与编译方案相同，或另一个已保存方案。失败或异常时，后端已生成的候选仍可查看和复制，但会标为「未通过候选」或「未验收候选」，仅供检查；具体问题及盲读阶段状态同时保留。复制不会改变校验结论，未生成候选时不会展示上一轮结果。

生成或重组因长度限制等原因未完整结束时，已返回的部分文本也会保留供检查，但仍报错，不缓存、不继续审核，也不交给代理采用。审核响应即使包含可解析的通过 JSON，只要结束状态异常仍判为 `error`。候选或审核问题中提及 `API Key` 不会弹出配置窗口遮挡结果；只有当前方案实际未设置密钥且没有候选时才自动引导配置。

在「设置 → 计数与校验」保存「严格校验方式」和「盲读阅读器」，可以设置该方案的默认值。选择方式本身不会替已关闭的校验开关重新开启校验。

## 3. HTTP 编译与已有候选校验

先启动服务：

```bash
./bin/babel -serve 127.0.0.1:8080
```

默认监听环回地址（`127.0.0.1`、`[::1]` 或 `localhost`，其中 `localhost` 固定绑定 `127.0.0.1`）；需要局域网访问或在无桌面 Linux 终端使用时，可通过 `-lan`（自动绑定 `0.0.0.0:8080–8099`）或 `-serve 0.0.0.0:<端口>` / `-serve :<端口>` / `-serve [::]:<端口>` / 本机或局域网私有 IP 开启（也可由 `BABEL_SERVE_ADDR` 设置默认监听地址，不支持域名绑定）。入口校验与监听地址对应的 `Host` 和端口：环回模式仅放行监听地址、`localhost` 与回环 IP；非环回模式允许 `localhost`、字面量 IP、本机主机名及通过 `BABEL_ALLOWED_HOSTS` 显式放行的自定义主机名（逗号分隔，忽略 `*`）。浏览器请求还须同源，拒绝 `Origin: null` 与跨站来源（`/v1/`、`/v1beta/` 代理路由在 `BABEL_PROXY_ALLOWED_ORIGINS` 显式放行时除外）；若 Babel 运行在环回（`127.0.0.1` / `::1`）或 RFC1918/ULA 私网反向代理之后，且转发请求携带 `X-Forwarded-Proto: https`（或 `Forwarded: proto=https`，多跳值须一致为 `https`），Babel 会按 HTTPS 默认端口 `:443` 校验 `Host` 并放行匹配的 `https://` 同源 `Origin`（非受信任公网、CGNAT 或链路本地节点发来的转发头会被忽略）。若配置了环境变量 `BABEL_AUTH_TOKEN`，所有 `/api/*` 管理接口均须在 `Authorization: Bearer <token>` 或 `X-Babel-Auth-Token: <token>` 中携带匹配凭据（恒定时间校验）；Web 端遇 `401` 时会自动弹出顶部 **「需要管理接口凭据」** 解锁条（也可在 **「设置 → 管理接口鉴权」** 输入），凭据仅保存在当前浏览器 `sessionStorage` 并以 `X-Babel-Auth-Token` 发送；未设置时保持本机/可信局域网免密访问，代理路径（`/v1/*`、`/v1beta/*`）仍使用调用方自身的上游认证而不要求 `BABEL_AUTH_TOKEN`。局域网监听模式下默认拒绝 `X-Upstream-BaseURL` 动态覆盖上游地址（返回 `400`），仅在服务端显式设置 `BABEL_ALLOW_LAN_UPSTREAM_HEADER=1` 时放行。API 和代理结构化 JSON 写请求只接受 `application/json`，管理 API 入站正文最多 8 MiB；领域文件另有更小限制。页面禁止嵌入，API/代理响应强制 `nosniff` 和限制脚本执行的 CSP。原生本机客户端无须增加浏览器来源头。

### 编译并严格校验

```bash
curl http://127.0.0.1:8080/api/compile \
  -H 'Content-Type: application/json' \
  --data '{
    "text":"请求成功后，系统必须保存审计记录；请求失败时，系统禁止修改记录。",
    "profile":"compiler",
    "validation_mode":"blind",
    "reader_profile":"reader",
    "strict_gate":true
  }'
```

请求省略 `validation_mode` 或传 `""` 时，继承所选方案；方案也未设置时使用 `compare`。显式传 `compare` 可覆盖方案保存的 `blind`。`reader_profile` 省略时继承方案，显式传 `""` 时使用本次编译方案。显式指定不存在的方案名称会报错，不会自动换用其他方案。

`strict_gate:true` 时，校验通过返回 HTTP 200 和候选；校验拒绝返回 HTTP 422，校验服务或响应格式异常返回 HTTP 502。错误响应保留 `detail` 和 `validation`；若已生成候选，还包含 `compiled`、`dialect`、`cache_hit` 和 `stats`，供检查文本、计量与失败原因。**错误响应包含候选不代表候选通过或已被采用。** 若仅设置 `verify:true`、不设置严格门禁，则接口仍可返回 HTTP 200 和候选，调用方必须检查 `validation.status`。

在Web、CLI、`/api/compile`、`/api/compile/stream` 与透明代理（含透明代理分块路径）启用分块编译并开启校验（`verify` 或 `strict_gate`）时，系统采取流水线按块校验与按块回退：每块生成完成后立即对照该块原文执行校验，未通过、异常或（`auto` 策略或跳过未缩短审计下）未缩短的块保留原文，其余通过的块采用压缩结果，整体返回 `passed` 并在 `reason` 中列出回退块原因；若所有块均未通过，则沿用既有严格门禁错误语义（如返回 422/`502`）；若全部生成候选但整篇结构检查未达标，则退回整篇重组与整篇校验。代理路径按块复用校验缓存；同一候选被拒绝后在负缓存 TTL（默认 10 分钟）内不重复校验，直接保留原文。

### 只校验已有候选

`POST /api/validate` 不生成或修改候选，适合检查手写压缩文本和运行评测。它始终执行所选校验，不需要 `verify` 或 `strict_gate`。

```bash
curl http://127.0.0.1:8080/api/validate \
  -H 'Content-Type: application/json' \
  --data '{
    "text":"请求成功后，系统必须保存审计记录；请求失败时，系统禁止修改记录。",
    "candidate":"请求成功后：系统须保存审计记录；请求失败：系统禁止修改记录。",
    "profile":"compiler",
    "validation_mode":"blind",
    "reader_profile":"reader",
    "required_keywords":["审计记录"]
  }'
```

响应主体为 `{"validation": {...}}`。此接口把「检查完成但未通过」视为正常评测结果：

| HTTP 状态 | `validation.status` | 含义 |
| --- | --- | --- |
| 200 | `passed` | 本次检查通过 |
| 200 | `failed` | 检测到缺失、冲突或歧义；候选未通过 |
| 502 | `error` | 阅读/对照服务异常，或模型响应未满足格式与完整性要求 |
| 400 | 无 `validation`，返回 `detail` | 参数错误，例如空文本、未知校验方式或不存在的方案 |

**HTTP 200 本身不是通过标志。** 应读取 `validation.status`，不要搜索响应文字里是否出现 `PASS`。对照模式的方法为 `llm_compare`；如果先被本地检查拦截，则为 `local_checks`。盲读模式的方法始终为 `blind_read`。

盲读结果还包含 `stages`：`local_checks`、`reader`、`comparator`。前两步正常完成时为 `completed`；只有对照通过才得到整体 `passed`。未执行的后续阶段为 `not_run`。阅读器阶段的 `reading` 可用于查看模型实际读出了什么；`model` 是配置中的模型名称。

## 4. 代理使用

第一次接入请先看 [透明代理接入指南](proxy-quickstart.md)。

OpenAI `/v1/chat/completions`、OpenAI `/v1/responses`、Anthropic `/v1/messages` 与 Gemini `/v1beta/models/*:generateContent` 代理均支持以下请求头（其余 `/v1/*`、`/v1beta/*` 路径如 `/v1/models`、`/v1/messages/count_tokens`、`/v1/embeddings` 自动零解析流式透传）：

```text
X-Babel-Profile: compiler
X-Babel-Validation-Mode: blind
X-Babel-Reader-Profile: reader
X-Babel-Dry-Run: true                     # 可选：观察模式，100% 原样转发上游并后台测算可省 Token
X-Babel-Bypass: 1                         # 可选：跳过压缩直接流式透传
X-Babel-Compile-Budget: 3s                # 可选：单次请求编译预算，超时立即回退原文
X-Babel-Skip-Cache-Control: true          # 可选：保护带 cache_control / cachedContent / prompt_cache_key 的前缀不被改动
X-Babel-Compress-Developer: true          # 可选：允许压缩 OpenAI developer 角色（默认关闭）
X-Babel-Auto-Repair-Literals: true        # 可选：字面量缺失拦截时自动定向修复 1 次并重跑校验
X-Babel-Compress-Tool-Descriptions: true  # 可选：降低工具描述压缩长度门槛并先行折叠空白（受缓存前缀保护）
X-Babel-Compress-Tool-Results: true       # 可选：开启历史工具输出 <1ms 无损瘦身与跨轮重复消除（默认开启）
X-Babel-Tool-Result-Distill: epoch        # 可选：历史工具输出结构化蒸馏模式（off / epoch / aggressive，默认 off）
```

省略请求头时继承所选方案与服务端默认配置；方案未设置校验方式时使用 `compare`。`X-Babel-Reader-Profile` 需要指向已保存方案；显式发送空值可以清除继承的阅读器，改用本次编译方案。代理会在响应头附加不覆写上游的 `X-Babel-Status`（采纳时 `adopted`、观察命中时 `dry-run-hit`）、`X-Babel-Dry-Run-Saved-Tokens` 与 `X-Babel-Compile-Ms` 便于排查，并提供 `GET /healthz` 返回运行状态与代理指标；Web 控制台「透明代理」页签中的「代理策略与调试头」栏也支持运行期免重启动态切换 Dry-Run 等策略（`POST /api/logs` `action="update_policy"`），「历史记录」页签及 `GET`/`DELETE /api/history` 则提供跨重启持久化脱敏审计记录（默认保留 30 天）。

常用服务端环境变量（均可通过环境变量覆写）：
- `BABEL_SERVE_ADDR`（默认 `127.0.0.1:8080`）：默认 Web/API/代理监听地址；未传 `-serve` / `-lan` 时生效（`babel doctor` 与 `-proxy-status` 亦默认读取该变量）。
- `BABEL_ALLOWED_HOSTS`（默认空）：非环回/局域网监听时额外允许的自定义 `Host` 主机名（逗号分隔，忽略 `*`）。
- `BABEL_AUTH_TOKEN`（默认空）：设置后，所有 `/api/*` 管理接口均须携带 `Authorization: Bearer <token>` 或 `X-Babel-Auth-Token: <token>`；代理路由（`/v1/*`、`/v1beta/*`）仍仅校验调用方上游密钥。
- `BABEL_ALLOW_LAN_UPSTREAM_HEADER`（默认 `false`）：局域网监听模式下是否允许通过 `X-Upstream-BaseURL` 动态覆盖上游地址（默认拒绝）。
- `BABEL_PROXY_DRY_RUN`（默认 `false`）：开启后进入 Dry-Run 观察模式，所有代理请求均 100% 原样转发上游；配合默认的异步预热策略时不阻塞首包，若关闭异步预热则在 `compile_budget` 内测算潜在节省 Token 并展示在 Web ROI 看板中。
- `BABEL_PROXY_COMPILE_BUDGET`（默认 `5s`，`0`/`off` 关闭）：单次请求的编译延迟预算，超时立刻 fail-open 转发原文。
- `BABEL_PROXY_SKIP_CACHE_CONTROL`（默认 `true`）：默认开启，按协议保护缓存前缀（Anthropic 含顶层自动 `cache_control` 与分块断点前缀、Gemini `cachedContent` 前缀、OpenAI 含 `prompt_cache_key` 时的 `system`/`developer`/`tools` 前缀），避免击穿上游 Prompt Caching。
- `BABEL_PROXY_WARMUP_USER_MIN_HITS`（默认 `2`，`0` 禁用 `user` 预热）：异步预热时 `system`/`tool:*` 首次即预热，`user` 需重复出现达到阈值才入队，避免一次性输入浪费编译配额。
- `BABEL_PROXY_COMPRESS_DEVELOPER`（默认 `false`）：是否允许压缩 OpenAI `developer` 消息。
- `BABEL_PROXY_COMPRESS_TOOL_RESULTS` / `BABEL_PROXY_TOOL_RESULT_KEEP_RECENT` / `BABEL_PROXY_TOOL_RESULT_DISTILL`（默认 `true` / `2` / `off`）：控制历史 `tool` / `tool_result` / `function_call_output` / `functionResponse` 的 `<1ms` 无损压缩、跨轮次重复消除（严格在 `keep_recent` 与含嵌套 `tool_result.content[]` `cache_control` / `prompt_cache_key` / `cachedContent` 的缓存保护前缀之外，始终保留最新副本，较早重复副本在净省 `>= 80` 字节且 Token 严格减少时折叠为指向较新轮次的紧凑引用）、保留最近未压缩轮次（`0..20`）以及结构化蒸馏模式（`off` / `epoch` / `aggressive`，其中长日志蒸馏支持逐行 NDJSON/JSONL 折叠、JS/TS 与 Go 栈帧折叠、编译器诊断去重及构建/测试日志折叠）。
- `BABEL_PROXY_MAX_BODY_BYTES` / `BABEL_PROXY_MAX_COMPILE_BYTES`（默认均为 8 MiB）：提高前者后，超出编译上限的大请求体（含 chunked）直接流式透传原文。
- `BABEL_PROXY_ALLOWED_ORIGINS`（默认空）：同时对 `/v1/` 与 `/v1beta/` 代理路由开放显式 CORS 来源白名单（逗号分隔，拒绝 `*` 与 `null`），管理接口 `/` 与 `/api/*` 仍严格同源。
- `BABEL_CACHE_MAX_BYTES`（默认 32 MiB）：磁盘候选缓存总字节上限。

代理按固定范围尝试压缩，并对每个实际编译的文本独立执行严格等义校验：

| 请求位置 | 可压缩文本 |
| --- | --- |
| OpenAI Chat (`messages`) | `system` 和 `user`（以及显式开启后的 `developer`）的字符串内容或显式 `text` 块，以及历史 `tool` 输出（`<1ms` 无损压缩/可选蒸馏） |
| OpenAI Responses | 顶层 `instructions`、`input` 字符串或 `system`/`user` 消息中的 `input_text`/`text` 块，以及历史 `function_call_output` |
| Anthropic (`messages`) | 顶层 `system` 的字符串或 `text` 块、`user` 的字符串或 `text` 块，以及历史 `tool_result` 块 |
| Gemini (`generateContent`) | `systemInstruction`、`contents` 中 `user`/无角色 `text` 块，以及历史 `functionResponse` 响应文本 |
| 各协议工具定义 | 工具 `description`，以及 `input_schema`、`parameters`、`parametersJsonSchema` / `parameters_json_schema` 根节点及递归遍历 `properties`、`items`、`prefixItems`、`additionalProperties`、`anyOf`/`oneOf`/`allOf`、`$defs`/`definitions` 得到的 `description` |

候选只写回原文本字段，不改变消息角色、块元数据或工具结构。`developer`（默认关闭）、assistant/model 历史、工具调用、工具名、参数名、类型、枚举和必填约束保留。`381efa0` 的仅 `user` 限制已纠正；上述校验用于保留原意，不承担原始 prompt 内容审查。

只有所选校验通过，且候选在所选计数方式下 token 更少，才采用候选（历史工具结果无损压缩与蒸馏走 `<1ms` 确定性路径）。Babel 的生成、校验或计数失败，或候选未变短时保留原文，继续向最终上游转发请求。最终上游的普通错误响应继续返回；3xx 重定向转为 HTTP 502，不透传 `Location`，避免客户端继续转发 prompt 和凭据。配置参数本身无效时返回 HTTP 400。

流式请求保留客户端提供的 `stream_options`，不为了统计而自动添加 `include_usage`；实际用量只在上游返回时记录。回退同样保留图像等非文本消息块、客户端协议选项及流式响应，不重发最终请求。非流式响应为 usage 统计最多保留 1 MiB 副本，超过后放弃统计，不截断实际转发的正文；SSE 使用有界的首部或尾部采样。生成与校验模型的 8 MiB 响应上限不套用到最终上游响应。

这些请求头不改变最终消费模型。方案中的请求 URL、API Key 和模型用于编译及对照，阅读器可另用自己的方案；请求体中的 `model` 和客户端认证信息属于最终上游。OpenAI 代理必须收到调用方的 `Authorization` 或 `api-key`；Anthropic 必须收到调用方的 `x-api-key` 或 `Authorization`；Gemini 必须收到调用方的 `x-goog-api-key`、`Authorization` 或 `?key=`。缺失时返回 HTTP 401，不借用编译密钥。代理的 `upstream_openai` / `upstream_anthropic` / `upstream_gemini`、`upstream_url` 或 `X-Upstream-BaseURL` 表示最终服务基址，按相应协议构造转发路径（局域网监听模式下 `X-Upstream-BaseURL` 需显式配置 `BABEL_ALLOW_LAN_UPSTREAM_HEADER=1` 才放行）。OpenAI、Anthropic 与 Gemini 代理均须显式指定最终上游基址；缺失时直接返回 HTTP 400，绝不回退到编译模型地址。所有最终转发也拒绝重定向。具体接入见 [README](../../README.md#transparent-proxy) 或 [简体中文 README](../../README.zh-CN.md#透明代理)。

## 5. 调用次数、缓存与成本

下表以一段文本、各阶段均正常执行完毕为前提，计数的是 Babel 发起的模型请求，不包括代理最终转发的上游请求：

| 操作 | 未命中生成缓存 | 命中生成缓存 |
| --- | --- | --- |
| 只编译，不开启校验 | 1 次生成 | 0 次 |
| 编译并 `compare` | 1 次生成 + 1 次对照，共 2 次 | 1 次对照 |
| 编译并 `blind` | 1 次生成 + 1 次阅读 + 1 次对照，共 3 次 | 1 次阅读 + 1 次对照，共 2 次 |
| `/api/validate`，`compare` | 1 次对照 | 不查询生成缓存，仍为 1 次 |
| `/api/validate`，`blind` | 1 次阅读 + 1 次对照，共 2 次 | 不查询生成缓存，仍为 2 次 |

生成候选违反形态合同时，表中的生成部分最多增加 1 次重组请求；仍失败就结束，不再进行阅读或对照。不合格的缓存候选不会复用，按未命中处理。网络异常和语义拒绝不触发这轮结构重写。

本地检查提前拒绝时不调用验证模型；盲读阶段失败时不再调用对照器。并发的相同生成请求可以共享一次生成；校验缓存范围区分入口：在直接 CLI、Web 编译台、`/api/compile`、`/api/validate` 与 `babel-eval` 路径中，**每个请求都独立执行自己的校验，验证结果不缓存**；在透明代理路径中，为降低多轮重复提示词延迟，通过的校验结果会按完整身份指纹（含原文、候选、模型配置与校验模式）写入持久化校验缓存 `babel.valcache.json`（`valcache-v1`，默认 TTL 10 分钟），被拒绝的候选会写入内存负缓存 `negativeCache`（默认 TTL 10 分钟，到期前不再重复校验并直接保留原文）。切换校验方式或配置会改变缓存身份，不会让旧审计结论成为本次通过依据。

生成缓存只保存正常完成生成且形态合格的候选，读取时仍检查形态。形态合格的候选之后被语义拒绝，也可能留在缓存中，但直接编译路径每次请求仍按本次设置重新计数和校验（代理路径遵循上述 `valcache-v1` / `negativeCache` TTL 隔离策略）。若要重新生成，用 CLI `-no-cache`、编译 API `no_cache:true` 或 Web 的强制重编译；它们跳过本次生成缓存读写和并发生成共享。

HTTP 请求取消或连接关闭时，本次阅读、对照和 `no_cache:true` 的生成请求会随之取消，不再发起后续验证。已开始的共享生成可能继续完成并写入候选缓存，以供仍在等待的请求使用；取消者会退出等待，也不会继续验证。发送取消不能保证供应商立即停止计算或撤销已经产生的费用。

代理的一次请求可能包含多个 system、user 文本块和工具描述，每个文本分别产生上述调用；`developer`（未显式开启 `-compress-developer` 时）、assistant 历史、工具调用以及历史工具结果（仅走 `<1ms` 确定性本地压实/可选蒸馏）不会产生编译模型调用。短文本块或熔断期间直接保留原文，跳过编译。已经发生的生成、阅读或对照费用，不会因为最终采用原文而消失。

`blind` 比 `compare` 多一次阅读请求，并让后续对照读取结构化抽取结果；延迟和费用会增加，具体取决于文本长度、阅读结果长度和各模型定价。是否划算应同时计算编译/验证开销与最终消费请求的节省，不能仅凭压缩比例判断。文本计数的范围见 [目标 tokenizer 计数](token-counting.md)。

## 6. 如何理解「通过」

`passed` 是所选模型、候选和本次校验策略下的检查结果，不是语义等价的形式证明。模型可能遗漏关系或共同误判；一次或几个模型通过，也不能据此承诺「任意强模型无需图例都能正确理解」。

原文回退仅表示本次未采用压缩结果，不是内容过滤。传输安全与语义判断分别处理：HTTPS 防止不受信任的网络中间人窃听或修改连接内容，等义校验检查模型是否保留原意。系统信任根、运行主机及所选提供方仍需可信；已经安装的受信恶意根证书或被控制的主机不在这套连接保护的范围内，TLS 也不能证明提供方的语义判断正确。本机原生进程与配置文件仍属于信任边界，这个本地工具没有不同本机用户之间的授权隔离。

盲读提供的是可检查的阅读证据。若要评估实际可靠性，应保存原文、候选、模型配置、策略版本、阅读结果和问题列表，并在代表性文本及真实下游任务上比较表现。已有离线回归测试验证请求隔离和失败处理，不等同于真实模型的语义准确率评测。
