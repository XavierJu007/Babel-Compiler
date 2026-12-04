# Babel-Compiler

[English](README.md) | [简体中文](README.zh-CN.md)

![Babel 二次元少女主题海报](babel-go/assets/babel-poster.png)

**把自然语言提示词编译成高密度巴别语的小工具。**

- **更紧凑**：固定使用混合语言浅树，以公开术语、缩写和符号表达主体、条件与依赖，减少句子展开。
- **自解释**：不使用私有码本，输出无需额外图例；专业领域词典由你自己编写。
- **可校验**：提供文本 Token 计数与等义审计；代理只采用本次审计通过且更短的候选，否则保留原文。

## 表达示意

> 每笔支付回调先验签，再检查签名覆盖 order_id 与 amount。仅当两项检查通过且订单状态为 pending 时，才可改为 paid；否则不得修改订单。

```text
∀支付回调
├flow: 验签→检查{order_id, amount}⊆签名覆盖字段
├仅当两项通过∧状态=pending: 允许pending→paid
└else: 禁止修改订单
```

示意非实测输出。压缩幅度取决于输入、模型和编码，审计通过也不等于无损保证。[查看完整售后 SOP 示例](docs/examples/README.md)。

## 快速开始

到 **[Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest)** 下载对应系统的程序包，按下表选择文件后缀，别选 GitHub 自动生成的 **Source code**。程序已内嵌页面和海报，无需安装 Go，也不用下载仓库里的其他文件。

| 系统 | 程序包后缀 |
| --- | --- |
| Windows | 普通 Intel/AMD 电脑：`windows_amd64.zip` · ARM 电脑：`windows_arm64.zip` |
| macOS | 桌面安装（自签名 `6wyndoIin`）：`macos_arm64.dmg` (Apple Silicon) · `macos_amd64.dmg` (Intel)<br>命令行 CLI（自签名 `6wyndoIin`）：`macos_arm64.tar.gz` · `macos_amd64.tar.gz` |
| Linux | x86-64：`linux_amd64.tar.gz` · ARM64：`linux_arm64.tar.gz` |

1. 安装或解压程序包。**Windows：**双击 `babel.exe`，使用期间保持控制台窗口打开。**macOS：**桌面版打开 `.dmg` 将 `Babel.app` 拖入「应用程序」，若浏览器下载后首次打开被系统拦截可执行一次 `xattr -cr /Applications/Babel.app`（命令行版执行 `xattr -cr ./babel` 后运行 `./babel`）。**Linux：**在解压目录打开终端，运行 `./babel`。
2. 程序自动选择 `127.0.0.1:8080–8099` 的可用端口并尝试打开浏览器；未自动打开时，访问终端显示的地址。
3. 自备一个 OpenAI Chat Completions 兼容的模型服务，在「模型配置中心」保存请求 URL、API Key、模型名，即可粘贴文本编译；专业词典在「领域表达库」自建。

**完整端点原样发送 POST**；只填主机或以 `/v1` 结尾的基址时兼容补全 `/chat/completions`。远程服务必须使用 HTTPS，HTTP 仅限本机环回。[地址与校验说明](docs/usage/validation.md)。

<details>
<summary>从源码构建（开发者，需要 Go 1.22+）</summary>

```bash
git clone https://github.com/XavierJu007/Babel-Compiler.git
cd Babel-Compiler
go build -o bin/babel ./babel-go
./bin/babel
```

</details>

## 命令行与 API

在解压目录运行以下命令；Windows 将 `./babel` 换成 `.\babel.exe`。用 `./babel -version` 查看版本。

```bash
# 本地无损极速压缩（<1ms，零 LLM 调用）+ JSON 输出
./babel -strategy local -json -f payload.json

# 查看已保存方案（密钥脱敏）或清空运行期缓存
./babel -list-profiles
./babel -clear-cache

# 配置 DeepSeek Flash 无思考方案并探测首响延迟
./babel -profile deepseek -base-url https://api.deepseek.com/chat/completions -api-key <KEY> -model deepseek-flash -disable-thinking -save-config -probe

# 严格门禁编译（CLI 默认 strategy=auto；-o 原子写入无 BOM UTF-8 且失败绝不写盘）
./babel -f prompt.md -gate -o prompt.babel.txt
./babel -gate -strategy deep "你的提示词"

# 独立验证已有候选文件（执行本地字面/数值检查与模型对照）
./babel -validate-candidate compiled.txt -json -f prompt.md

# 一键代理启动 CLI 工具（无会话覆盖时自动复用 127.0.0.1:8080 或临时拉起，注入 *_BASE_URL，退出前打印会话统计与 ROI）
./babel wrap -- claude
./babel wrap -profile deepseek -upstream-gemini https://generativelanguage.googleapis.com -- gemini

# 只读体检：检查配置文件、env:VAR 凭据（不泄密）、思考开关、出站边界、缓存健康、运行中代理与可选 1-token 上游探测
./babel doctor -probe -json

# 零 LLM / 零密钥压缩潜力诊断（字面量/内嵌 JSON 占比、本地可省空间、推荐策略、预估回本轮次与领域自动推荐）
./babel analyze -f prompt.md -encoding o200k_base
./babel analyze -glob 'prompts/**/*.md' -json
./babel -f agent.md -domains auto -gate

# 原生 stdio JSON-RPC 2.0 MCP Server（向 Claude Desktop/Cursor 等暴露 babel_compile / babel_analyze / babel_validate / babel_proxy_status）
./babel mcp -profile deepseek -strategy auto

# 生成/安装本机环回用户级后台代理服务（macOS launchd / Linux systemd --user / Windows 任务计划）
./babel service print -serve 127.0.0.1:8080 -profile deepseek

# 通过 env:VAR 引用环境变量密钥，并配置可选美元单价估算加权 ROI（绝不落盘明文密钥）
./babel -save-config -profile deepseek -api-key env:DEEPSEEK_API_KEY -base-url https://api.deepseek.com/chat/completions -model deepseek-flash -compiler-input-price 0.14 -compiler-output-price 0.28 -consumer-input-price 3.0 -cache-read-discount 0.9

# 递归批量编译（支持 -diff 输出统一对照到 stderr，以及 Shell 自动补全）
./babel -glob 'prompts/**/*.md' -out-dir dist/prompts -gate -json
./babel -f prompt.md -diff > prompt.babel.txt
./babel -completion zsh
```

通过 CLI 直接带参数启动透明代理（会话级覆盖方案、按协议分流上游、Dry-Run 与编译预算），并随时查看运行状态与真实净 ROI（支持 Web 顶栏「停止服务」或 `POST /api/shutdown` 优雅退出）：

```bash
./babel -serve 127.0.0.1:8080 -profile deepseek \
  -upstream-openai https://api.openai.com \
  -upstream-anthropic https://api.anthropic.com \
  -upstream-gemini https://generativelanguage.googleapis.com \
  -dry-run -compile-budget 5s
./babel -proxy-status -serve 127.0.0.1:8080

curl http://127.0.0.1:8080/api/compile \
  -H 'Content-Type: application/json' \
  -d '{"text":"你的提示词","strategy":"auto","strict_gate":true}'
```

Homebrew（macOS/Linux）与 Scoop（Windows）打包清单位于 [packaging/](packaging/)。

## 透明代理

### 三步接入（第一次用先看这里）

1. **启动服务**：运行 `./babel`（默认监听 `127.0.0.1:8080–8099`，或 `./babel -serve 127.0.0.1:15678`）。
2. **填两个地方**：在 Web 控制台「模型配置中心」填写**编译模型**（便宜快速的模型，用来压缩和校验）和**上游服务**（`OpenAI / Anthropic / Gemini 上游` 或 `upstream_url`，即你的客户端原本要访问的地址；保存后重启服务）。
3. **接入客户端**：运行一键托管 `./babel wrap -- claude`（自动沿用上游），或在客户端把 Base URL 指向本机代理（如 `export ANTHROPIC_BASE_URL="http://127.0.0.1:15678"` / `export OPENAI_BASE_URL="http://127.0.0.1:15678/v1"`）。

详细图文流程、多客户端示例与排查见 **[透明代理接入指南（60 秒上手）](docs/usage/proxy-quickstart.md)**。

在模型配置中填写默认上游 `upstream_url`，或分别指定多协议专属上游 `upstream_openai` / `upstream_anthropic` / `upstream_gemini`，客户端连接本机对应入口：

| 协议 | 入口 | 调用方携带的上游认证 | 行为 |
| --- | --- | --- | --- |
| OpenAI Chat | `/v1/chat/completions` | `Authorization` 或 `api-key` | 压缩 `system`/`user`、工具描述及历史 `tool` 输出（<1ms 无损）；保护 `prompt_cache_key` / `prompt_cache_retention` |
| OpenAI Responses | `/v1/responses` | `Authorization` 或 `api-key` | 压缩 `instructions`/`input`、工具描述及历史 `function_call_output` |
| Anthropic | `/v1/messages` | `x-api-key` 或 `Authorization` | 压缩 `system`/`user`、工具描述及历史 `tool_result`；保护 `cache_control` 前缀 |
| Gemini | `/v1beta/models/*:generateContent` | `x-goog-api-key`、`Authorization` 或 `?key=` | 压缩 `systemInstruction`、`contents` 及历史 `functionResponse`；保护 `cachedContent` 前缀 |
| 其他端点 | `/v1/*`、`/v1beta/*`（如 `/v1/models`、`/v1/embeddings`） | 同上 | 零解析流式透传 |

**编译使用已保存方案，最终执行使用请求体中的 `model`。** 上游 Key 必须由调用方提供，代理不会借用编译 Key。

代理只替换对应文本字段，保留消息角色、工具结构、查询参数与业务请求头；模型响应（含长 SSE 流）直接透传，不额外回译。Tier-0.5 确定性结构无损压缩（<1ms、零 LLM 成本：ANSI CSI/OSC 清理与 `\r` 进度行折叠、代码块外多行及内嵌 JSON 无损紧凑化、测试装饰横幅缩短、宽对齐列空格折叠、连续重复日志行折叠、XML 包装紧凑化、Markdown 列表/表格压缩、未加锁 Schema 样板元数据剪枝（含空 `description`/`examples`/`$comment`/`required` 与 `deprecated:false`，同时保留 `$schema` 与非空 `$comment`）且在 Dry-Run 下完整测算可省收益，以及与 `babel analyze` 对齐的字面量主导预检短路）支持对历史轮次工具输出（`-compress-tool-results`，可通过 `-tool-result-keep` 调整保留最近轮次，默认 2）及工具 Schema 瘦身，同时严格遵循跨段 Prompt Cache 前缀顺序（含 Anthropic `tools -> system -> messages` 断点保护 `skip_cache_control=true`）、持久化校验缓存（`valcache-v1`）、内置 `coding-agent` 领域包与服务端默认 `auto` 领域路由（`-proxy-domains` / `X-Babel-Domains`）以及含章节 hint 指纹的分块缓存。响应诊断头（`X-Babel-Original-Tokens`、`X-Babel-Saved-Tokens`）与真实成本闭环通过 `GET /healthz`、`GET /api/logs`、`-proxy-status` 与 Web 看板输出 `net_saved_tokens`、`upstream_cached_tokens`、分角色/分协议节省归因（`system`/`tools`/`tool_result`/`user`）与基于单价估算的 `net_saved_usd` / `roi_multiple`（Web 端支持「诊断潜力」预分析 `/api/analyze`、一键 USD 费率预设、安全逐行 diff 对照视图与脱敏 JSON/CSV 会话账单导出）。同时支持 `X-Babel-Dry-Run: true`、`X-Babel-Bypass: 1`、`X-Babel-Compile-Budget`、`X-Babel-Skip-Cache-Control`、`X-Babel-Compress-Tool-Results`、运行时清空缓存与 `POST /api/shutdown` 优雅退出。[完整接入与回退规则](docs/usage/validation.md#4-代理使用)。

### 为什么调用编译器反而能省钱？（成本与回本账）

只有在**编译器远比消费模型便宜**且**压缩前缀被多轮复用**时，编译才有正收益：

1. **便宜/本地免费编译器 -> 昂贵主力消费模型**：编译器和校验器配置本地 Ollama（如 `qwen2.5:7b`，边际成本接近 0）或极低价小模型（`gpt-4o-mini` / `deepseek-chat`），而实际业务/Agent 流量调用 Claude Sonnet/Opus 或 GPT-5。
2. **多轮 Agent 摊薄编译成本**：Claude Code、Codex 与多工具 MCP 对话中，冗长的 `system` 提示词和 `tools` JSON Schema 在几十上百轮里高度重复。Babel 在后台异步预热（`async_warmup`）并验证一次后，后续请求全部走内存双缓存快路径（接近 0 ms 额外延迟，零重复编译调用）。

### Dry-Run 观察模式：零风险先测自己工作流能省多少

首次接入不想立刻改动线上 Prompt？可在 Web「透明代理」顶部的策略栏勾选 **Dry-Run 观察模式**（或环境变量 `BABEL_PROXY_DRY_RUN=true` / 请求头 `X-Babel-Dry-Run: true`）：

- 所有请求 **100% 原样转发给上游**（零语义误改风险、不阻塞首包）；
- 后台照常完成异步压缩测算与等义校验，并在 Web 看板实时汇总：**「预计可省 Token 数、节省比例、命中次数/总次数」**，确认自己工作流有真实收益再一键切到正式压缩。

### 60 秒主流客户端接入配方

1. **Claude Code（Anthropic 协议）**：在模型配置里填好 `upstream_url`（如 `https://api.anthropic.com`），终端执行：
   ```bash
   export ANTHROPIC_BASE_URL="http://127.0.0.1:8080"
   claude
   ```
2. **Codex CLI / OpenAI SDK**：
   ```bash
   export OPENAI_BASE_URL="http://127.0.0.1:8080/v1"
   codex
   ```
3. **Ollama 本地零编译成本**：右上角「模型配置中心」填入 BaseURL `http://127.0.0.1:11434/v1/chat/completions`、API Key `ollama`、Model `qwen2.5:7b`（`upstream_url` 仍填你的云端主力模型服务）。
4. **Cursor / Cline / Cherry Studio**：将 Base URL 指向 `http://127.0.0.1:8080/v1`（或 `http://127.0.0.1:8080`）；若客户端附带浏览器 `Origin` 头，启动时加上 `BABEL_PROXY_ALLOWED_ORIGINS="http://localhost:3000"`。
5. **一键包装运行 / Gemini CLI**：终端运行 `babel wrap -- claude` / `babel wrap -- codex` / `babel wrap -- gemini`（或手动设置 `export GOOGLE_GEMINI_BASE_URL="http://127.0.0.1:8080"`）。

### Docker Sidecar 部署

出于安全边界设计，Babel 仅绑定环回地址（`127.0.0.1:8080`），避免本地凭据与 Prompt 暴露到局域网：

```bash
docker compose up -d --build
```

[docker-compose.yml](docker-compose.yml) 中已包含 `BABEL_PROXY_DRY_RUN=true` 与容器 sidecar（`network_mode: "service:babel"`）注释示例。

### 真实模型基准评测（`babel-eval`）

启动 Babel 并保存可用配置方案后，可直接用内置案例或自定义 JSONL 测试集跑真实模型的压缩率、验证通过率与 P50/P95/`<= 2000ms` 延迟 SLA 统计：

```bash
go run ./cmd/babel-eval --live pipeline \
  --endpoint http://127.0.0.1:8080 \
  --profile default \
  --strategy auto \
  --limit 10 --max-requests 20 \
  --output eval/results/live.jsonl
go run ./cmd/babel-eval report eval/results/live.jsonl -output eval/results/live.html

# 评测下游大模型消费任务等价性（16 例并发评测 + 一键生成 CSP HTML Parity 报告）：
go run ./cmd/babel-eval parity
go run ./cmd/babel-eval parity --live \
  --endpoint http://127.0.0.1:8080 --profile default \
  --consumer-endpoint https://api.openai.com --consumer-model gpt-4o-mini \
  --consumer-key-env OPENAI_API_KEY --concurrency 4 --limit 16 --max-requests 48 \
  --output eval/results/parity.jsonl
go run ./cmd/babel-eval report eval/results/parity.jsonl -output eval/results/parity.html

# 多轮透明代理回放基准（26 轮 OpenAI + Anthropic 会话、cache_control 前缀零篡改校验与回本曲线）：
go run ./cmd/babel-eval proxy-replay
go run ./cmd/babel-eval proxy-replay --live --mock-upstream \
  --endpoint http://127.0.0.1:8080 --max-requests 30 --consumer-input-price 3.0 \
  --output eval/results/proxy-replay.jsonl
```

更多参数与自建测试集规范见 [eval/README.md](eval/README.md)。

## 文档

[透明代理接入](docs/usage/proxy-quickstart.md) · [领域表达库](docs/usage/domain-library.md) · [Token 计数](docs/usage/token-counting.md) · [设计说明](docs/design/semantic-compression.md) · [传输安全](docs/security/transparent-proxy-review.md) · [路线图](docs/plans/ROADMAP.md) · [MIT License](LICENSE)
