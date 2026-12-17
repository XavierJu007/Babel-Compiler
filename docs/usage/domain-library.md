# 领域表达库使用指南

领域表达库提供公开术语、符号及使用边界。专业词典由使用者编写和维护，内置专业条目作为编辑示例。Babel 固定编译为高密度巴别语，用公开表达直接保留关系、条件和约束；所有入口一致，无需选择或编辑输出预设。

本页描述当前接口和配置方式。词条示例是表达参考，尚不代表真实 tokenizer 节省或跨模型语义验证结果。

## 1. 通用规则、内置示例与默认选择

| 名称 | 词条数 | 内容 |
| --- | --- | --- |
| `common` | 4 | 条件与逻辑关系、事实否定与规范模态、集合成员与空集合、带类型关系与比较 |
| `application-security` | 3 | 安全词典示例：授权、证据状态、操作范围与副作用 |
| `api-contract` | 3 | API 词典示例：接口契约字面量、幂等与重试、字段存在性与空值 |
| `concurrency` | 2 | 并发词典示例：原子条件更新、操作顺序与终止 |
| `coding-agent` | 5 | 编程 Agent 与工具治理示例：修改前先读调用方与测试、改动严格限定范围且保留既有注释、高危命令与不可逆操作需明确确认、改后实测并仅报告可观测结果、密钥防泄漏与工具调用契约约束 |

共五个领域、17 个词条，内置内容见 [domains_builtin.json](../../babel-go/domains_builtin.json)。

- `common` 自动加入，不需要手动填写；直接 CLI / `/api/compile` 未选择领域时只使用 `common`（也可显式传 `-domains auto` 按触发词启发式自动匹配）。
- 多个领域可同时选择，工具会额外加入 `common`。透明代理服务默认开启 `BABEL_PROXY_DOMAINS=auto`（按文本触发词自动匹配领域，传 `X-Babel-Domains: off` 或 `-proxy-domains off` 可关闭自动匹配、仅保留 `common`）。

公共语义规则始终参与编译，包括不新造私有码本、保留条件与模态、保护技术字面量。编辑领域不会移除这层规则。旧接口的特殊兼容行为见第 7 节。

## 2. CLI

以下示例假设已构建 `./bin/babel` 并配置编译模型。查看领域列表不调用模型。

```bash
# 查看领域及当前来源
./bin/babel -list-domains

# 同时使用应用安全与 API 契约；所有选项放在输入参数之前
./bin/babel -domains application-security,api-contract -gate -f spec.md

# 使用并发领域
./bin/babel -domains concurrency -f concurrency.md

# 按文本触发词启发式自动匹配领域（包含 coding-agent 等）
./bin/babel -domains auto -f agent.md
```

`-gate` 要求本次检查通过，否则返回错误；它不表示已经完成独立盲读或跨模型验收。
领域可以逗号分隔，名称区分大小写，使用表中的小写名称；空项目（例如末尾多写一个逗号）会报错。

## 3. HTTP 编译与透明代理

直接编译使用 `POST /api/compile`，通过 `domains` 数组选择领域：

```bash
curl http://127.0.0.1:8080/api/compile \
  -H 'Content-Type: application/json' \
  --data '{"text":"登录成功后仍须校验用户对订单的删除权限。","domains":["application-security","api-contract"],"strict_gate":true}'
```

透明代理可通过一个请求头选择领域，请求体仍使用对应上游协议的格式：

```text
X-Babel-Domains: application-security,api-contract
```

名称以逗号分隔，适用于 OpenAI、Anthropic 与 Gemini 代理入口，支持特殊值 `auto`（按词条触发词启发式自动匹配领域）与 `off`（仅使用 `common`）。未知领域返回明确错误；透明代理服务默认按 `BABEL_PROXY_DOMAINS=auto`（或 `-proxy-domains auto`）运行，省略该请求头时会按服务端默认配置自动匹配，传 `X-Babel-Domains: off` 可显式关闭额外领域。

所有入口使用固定的 `mixed` 表达规则，优先把句子展开压成紧凑关系行。原文语言、英语、缩写和公共符号可以混用，不需要给消费模型附加词典。透明代理压缩 OpenAI 的 `system` / `user`、Anthropic 顶层 `system` 与 `user`、Gemini 的 `systemInstruction` 与 `contents` 文本，以及工具和参数 schema 的描述；候选只替换对应文本字段，不改变角色或工具结构。具体范围见[代理使用](validation.md#4-代理使用)，选择领域不会扩大范围。自解释不要求完整自然语言句子；原任务的回答语言和格式要求仍须保留，代理直接透传模型响应，不额外回译。

## 4. 创建或编辑领域

Web 界面中的“领域表达库”可以管理词条、符号、适用条件、不可混淆项和输入/输出示例，选择全局或当前工作区后保存。
在编译区域选择需要使用的领域；保存领域不会自动改变每一次请求的选择。

从零开始可点“新建领域”；想参考已有内容，先选中示例或自己的词典，再点“复制为新词典”。复制会保留当前编辑内容，创建新标识、版本为 1 的未保存草稿，不改动原词典；修改名称、词条和保存位置后保存，再在编译区域选择它。复制稿不能使用已有词典的标识覆盖原内容；需要编辑原词典时直接选中原项。

想在原有领域上修改，则直接选中该领域编辑，保留标识并保存。编辑内置领域时，保存会在所选范围创建同名覆盖，程序内置定义仍保留；删除覆盖可恢复下一层定义。“复制为新词典”用于创建独立名称，不用于制作同名覆盖。

也可以直接编辑 JSON 文件。下面是一份完整可用的领域定义示例：

```json
{
  "schema_version": 1,
  "name": "sop-approval",
  "label": "审批规范",
  "version": 1,
  "entries": [
    {
      "id": "amount-threshold",
      "canonical": "金额审批条件",
      "aliases": ["审批阈值"],
      "triggers": ["报销", "审批"],
      "use_when": ["原文明确规定金额与审批要求时"],
      "preserve": ["金额", "币种", "比较边界", "审批人", "要求强度"],
      "do_not_merge_with": ["至少与超过", "必须与建议"],
      "symbols": [
        {"symbol": ">=", "meaning": "大于或等于，包含边界"}
      ],
      "examples": [
        {
          "input": "报销金额大于或等于5000元时，必须由主管批准",
          "output": "报销金额>=5000元: 须主管批准"
        }
      ]
    }
  ]
}
```

| 字段 | 用法 |
| --- | --- |
| `schema_version` | 当前必须为 `1` |
| `name` / `label` / `version` | 领域标识、显示名称、正整数版本 |
| `entries` | 1–128 个词条 |
| `id` | 领域内唯一的内部标识，不进入最终输出 |
| `canonical` | 公开术语或关系名称，必填 |
| `aliases` / `triggers` | 用于匹配当前文本；不是无条件字符串替换表 |
| `use_when` | 至少一条适用条件 |
| `preserve` | 原文已有时必须保留的信息，不用于补充新要求 |
| `do_not_merge_with` | 容易混淆、不可合并的概念或关系 |
| `symbols` | 引用受支持的公共 `symbol` 与固定 `meaning`；业务适用范围写在 `use_when` |
| `examples` | `input` 与 `output`；须保留相同条件、范围和义务强度 |

`aliases`、`triggers`、`preserve`、`do_not_merge_with`、`symbols`、`examples` 都可省略。
`source` 与 `file_path` 是列表返回的来源元数据，无需自行填写。文件不支持未知字段。

API、UI、btw 等公开缩写可写在术语、别名或示例中，并说明适用语境；它们不需要作为新的运算符加入 `symbols`。缩写是否等义、能否脱离词典理解，以及是否减少 token，仍需看实际文本。

### 公共符号的边界

界面从公共符号目录选择符号并填写其固定含义。保存和加载时，后端拒绝未知符号、私有段落代号以及对公共符号的改义；例如不能定义 `A17 = 第三段第二句`，也不能把 `∧` 改成“删除订单”。当前支持的目录由 `GET /api/domains` 的 `public_symbols` 返回，源码位于 [public_symbols.json](../../babel-go/public_symbols.json)。

同一个符号可以用于多个领域，但公共含义保持一致，具体对象和使用条件写在词条中。项目开发时可扩充公共符号目录；新术语、业务范围和示例仍通过领域词条编辑。这些格式检查不能证明任意术语或模型输出都自解释，因此语义审计仍需检查输出是否依赖私有码本。

### 保存位置与覆盖顺序

将上述内容保存为 `sop-approval.json`，文件名必须与 `name` 一致：

| 保存范围 | 位置 | 作用 |
| --- | --- | --- |
| 全局 | `~/.babel_domains/sop-approval.json` | 同一用户下的各工作区可用 |
| 工作区 | `./domains/sop-approval.json` | 仅当前进程的工作目录生效 |

工作区是启动 Babel 时的当前目录，不是可执行文件所在目录。
同名领域按 **内置 → 全局 → 工作区** 覆盖，覆盖的是整份领域定义，不是按词条追加。
界面编辑内置领域时会带上整份定义；直接编辑 JSON 时，也应保留所需的全部词条后按同名保存。新建独立领域则使用新名称。

如果同名工作区覆盖仍存在，修改全局版本并重载后，当前工作区仍使用工作区版本；删除工作区覆盖后才会显示全局版本。界面中的“当前来源”以及 API 返回的 `source`、`file_path` 表示当前生效版本，可用来确认保存后的结果。

领域名称须以小写字母开头，仅含小写字母、数字、`-`、`_`，最长 64 字节。
文件须为普通 UTF-8 JSON 文件，最大 256 KiB；每个词条最多 16 个符号、4 个示例。
API 保存采用临时文件后替换。直接编辑文件时，保存后需重载；再次启动 CLI 也会重新加载。
文件和 API 请求里的非法 UTF-8 字节会直接报错，不会自动变成替换字符后保存。API 格式校验失败时，已有词典文件和已加载内容保持不变。

## 5. 管理 API 与重载

服务默认仅监听本机环回地址（`127.0.0.1` / `[::1]` / `localhost`）；如需局域网访问，可通过 `-lan` 或 `-serve 0.0.0.0:<端口>` 开启，并可通过 `BABEL_ALLOWED_HOSTS` 放行自定义内网主机名。若服务端设置了 `BABEL_AUTH_TOKEN`，调用 `/api/domains` 等 `/api/*` 管理接口时须在 `Authorization: Bearer <token>` 或 `X-Babel-Auth-Token: <token>` 中携带匹配凭据（未设置时保持本地/可信局域网免密访问）。浏览器访问须来自控制台同源，不能从其他网站或 `Origin: null` 修改领域；原生本机客户端可按下列方式调用。写请求须带 `Content-Type: application/json`。统一入口的 8 MiB 请求上限不会放宽领域文件自身的 256 KiB 限制。

| 请求 | 请求体 | 用途 |
| --- | --- | --- |
| `GET /api/domains` | 无 | 从磁盘重载并返回当前领域列表 |
| `POST /api/domains` | `{"action":"reload"}` | 重载 |
| `POST /api/domains` | `{"action":"save","scope":"workspace","domain":{...}}` | `domain` 放完整领域对象；保存并重载 |
| `POST /api/domains` | `{"action":"delete","scope":"workspace","name":"sop-approval"}` | 删除指定范围的覆盖文件并重载 |

表中 `{...}` 是完整领域对象的占位说明，不能原样发送。保存到全局时将 `scope` 改为 `global`。

```bash
curl http://127.0.0.1:8080/api/domains

curl http://127.0.0.1:8080/api/domains \
  -H 'Content-Type: application/json' \
  --data '{"action":"reload"}'
```

删除只处理指定范围。删除工作区覆盖后，可能重新显示全局版本；删除全局覆盖后，可能恢复内置版本。
内置领域不会从程序中删除；没有可删除覆盖文件时，删除不会移除内置定义。

## 6. 哪些词条会进入编译请求

选择领域后，编译器按词条的术语、别名、触发词及已有符号与当前文本的匹配情况挑选资料。
没有匹配的词条不注入；英文单词匹配考虑边界，例如 `or` 不会命中 `order`。`-domains auto` / `X-Babel-Domains: auto`（透明代理默认 `BABEL_PROXY_DOMAINS=auto`）基于词条术语、别名和触发词执行确定性启发式匹配（`suggestDomainsForText`），不包含向量嵌入或语义检索。

每次最多选取 **8 个词条、6000 字符的领域资料**，这是资料预算，不是目标模型 token 预算。
词条过长或达到预算时会跳过，公共语义规则仍保留。需要稳定应用的要求应直接写在原文中，不应只放在可能未匹配的词条里。

选中资料作为内部编译请求 `user` JSON 的 `domain_guidance` 字段，与 `original` 分开传递；不会被拼接为编译器的 `system` 指令，校验器和独立阅读器也不会收到它来帮助解码。这与被代理请求原本的角色无关：压缩后的 system 文本仍写回原 system 字段。词典只是表达参考，不能覆盖原文、追加事实或要求跳过等义校验；使用者自行维护示例和业务含义，工具不审查原始 prompt 内容。资料与原文一起发送给所选编译服务，遵守[远程 HTTPS 与本机环回传输规则](../security/transparent-proxy-review.md)。

符号须保持公共含义。例如 `∈` 表示集合成员，`∅` 仅表示空集合；禁止把 `∅` 同时定义为 null、字段缺失和未知。
“未执行”与“禁止执行”、“必要条件”与“充分条件”、“原因”与“顺序”必须区分。词典不能用 `A17` 代表另一段文字，也不能要求消费模型查图例。

## 7. 错误与旧接口兼容

坏 JSON、字段无效、名称不匹配或超出限制会显示错误或加载警告。
如果某个选中领域存在坏覆盖文件，编译会拒绝使用它，不静默回到内置定义；未选择的坏领域不会阻止其他合法领域编译。
管理 API 的 `warning` 可能与合法领域列表同时返回，请据警告修复文件，再重载。无效操作和不支持的请求方法也返回明确错误。
若直接编辑的文件出现坏 JSON 或非法 UTF-8，修复原文件并重新加载即可；不要把列表中暂时可见的下层同名定义误认为坏覆盖已被忽略。

当前只维护固定的 `mixed` 表达规则。以下行为仅用于兼容旧调用，正常使用无需填写表达模式：

- 旧 CLI `-m`、API `mode` 和 `X-Babel-Dialect` 的空值、`mixed` 以及五个旧内置名（`extreme`、`token`、`standard`、`code-audit`、`en-terse`）统一使用 `mixed`。
- 代理也兼容旧头 `X-Babel-Mode`，仅在 `X-Babel-Dialect` 未设置或为空时使用，名称处理规则相同。
- 旧请求使用 `code-audit` 且未指定领域时，保留自动加入 `application-security` 的兼容行为；新调用应直接指定需要的领域。
- 未知名称和旧自定义预设名返回明确错误，不加载自定义提示词。
- `./dialects/*.md` 与 `~/.babel_dialects/*.md` 停止读取，包括与内置名称相同的覆盖文件；程序不修改或删除这些旧文件。
- `GET /api/dialects` 只返回固定方案；所有非 GET 请求返回 HTTP 405。CLI `-m`、`-list-dialects` 已弃用，仅保留兼容入口。

领域 JSON 继续按本页的保存与覆盖规则生效。修改领域内容会改变组合编译身份，避免继续使用旧组合的候选缓存。

实现位置：[领域结构、校验与选择](../../babel-go/domains.go)、[固定规则与领域组合](../../babel-go/dialects.go)、[领域管理 API](../../babel-go/domain_api.go)。设计边界见[高密度巴别语与用户词典设计](../design/semantic-compression.md)。
