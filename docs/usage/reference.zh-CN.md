# Babel 参考手册

[English](reference.md) | [简体中文](reference.zh-CN.md)

返回 [README](../../README.zh-CN.md)。给 AI 助手的接入手册：[AGENTS.md](../../AGENTS.md)。

**编译模型地址**：完整端点原样发送 POST；只填主机或以 `/v1` 结尾的基址时兼容补全 `/chat/completions`。远程服务必须使用 HTTPS，HTTP 仅限本机环回。[地址与校验说明](validation.md)。

## 命令行与 API

### 子命令优先 CLI（`v2.3.0`）与全局参数

直接运行 `babel`（解压目录用 `./babel`，Windows 用 `.\babel.exe`）会打印分组帮助并退出 `0`。全局参数可放在任意子命令之前：`--config <路径>`（`BABEL_CONFIG`）、`--lang <zh|en>`（`BABEL_LANG`）、`--color` / `--no-color`（`NO_COLOR` / `FORCE_COLOR`）、`--update`、`--version`（`-V`）与 `--help`（`-h`）。

```bash
# 首次初始化、启动本地透明代理与可逆接入编程 Agent
babel init [--yes] [--preset local_only|instant|balanced|custom] [--profile main]
babel serve [127.0.0.1:8080] [--open] [--lan] [--dry-run] [--passthrough] [--preset balanced]
babel install [--target auto|all|claude,codex,gemini,opencode,shell,cursor] [--mcp] [--print-config claude]
babel uninstall [--target all] [--keep-cli]

# 状态查看、守护进程管理、配置/缓存操作、自更新与帮助
babel status [-serve 127.0.0.1:8080] [--json]
babel daemon [list | stop <pid|addr|all>] [--json]
babel config <show|path|set|profiles|domains> [flags]
babel cache <stats|clear> [--json]
babel upgrade [--check] [--force] [--no-refresh]      # 别名：babel update、babel --update
babel version [--json]
babel help [command]                                  # 如 babel help serve、babel help compile
babel completion <bash|zsh|fish|powershell>
```

### 兼容旧版单横杠参数与专项子命令

全部旧版单横杠参数（`-serve`、`-lan`、`-app`、`-list-profiles`、`-clear-cache`、`-proxy-status`、`-completion`、`-version` 及直接编译参数）均继续完整兼容：

```bash
# 本地无损极速压缩（<1ms，零 LLM 调用）+ JSON 输出
./babel -strategy local -json -f payload.json

# 查看已保存方案（密钥脱敏）或清空运行期缓存（新版等价命令：babel config profiles、babel cache clear）
./babel -list-profiles
./babel -clear-cache

# 配置 DeepSeek Flash 无思考方案（可选 -fallback-profile 指定高并发溢出/429/熔断备用方案）并探测首响延迟
./babel -profile deepseek -base-url https://api.deepseek.com/chat/completions -api-key <KEY> -model deepseek-flash -disable-thinking -fallback-profile backup -save-config -probe

# 严格门禁编译（CLI 默认 strategy=auto；-o 原子写入无 BOM UTF-8 且失败绝不写盘）
./babel -f prompt.md -gate -o prompt.babel.txt
./babel -gate -strategy deep "你的提示词"

# 独立验证已有候选文件（执行本地字面/数值检查与模型对照）
./babel -validate-candidate compiled.txt -json -f prompt.md

# 一键代理启动 CLI 工具（无会话覆盖时自动复用 127.0.0.1:8080 或 -serve <host:port> 指定端口，或临时拉起；注入 *_BASE_URL；
# 若设置了 HTTP(S)_PROXY 自动为 NO_PROXY/no_proxy 补全 127.0.0.1,localhost，转发 SIGTERM 且不重复投递 SIGINT，退出前打印会话统计与 ROI）
./babel wrap -- claude
./babel wrap -serve 127.0.0.1:8081 -- claude
./babel wrap -profile deepseek -upstream-gemini https://generativelanguage.googleapis.com -- gemini

# 只读体检：检查配置文件、env:VAR 凭据（不泄密）、关联方案 linked_profiles、思考开关、出站边界、缓存健康、运行中代理（自定义端口加 -serve）、BABEL_AUTH_TOKEN 探测与非环回安全告警，以及可选 1-token 上游探测
./babel doctor -probe -json
./babel doctor -serve 127.0.0.1:8081 -json

# 零 LLM / 零密钥压缩潜力诊断（字面量/内嵌 JSON 占比、本地可省空间、推荐策略、预估回本轮次与领域自动推荐）
./babel analyze -f prompt.md -encoding o200k_base
./babel analyze -glob 'prompts/**/*.md' -json
./babel -f agent.md -domains auto -gate

# 原生 stdio JSON-RPC 2.0 MCP Server（-strategy auto|local|local_fast|deep，-timeout 默认 60s，上限 10m；
# babel_compile / babel_validate 完整支持 local_fast、blind、reader_profile、audit_profile、
# auto_repair_literals、required_keywords、parallel_chunks、no_cache、disable_thinking、reasoning_effort、timeout_sec）
./babel mcp -profile deepseek -strategy auto -timeout 60s

# 生成/安装本机环回或局域网用户级后台代理服务（macOS launchd / Linux systemd --user / Windows 任务计划；
# 针对 env:VAR 与 BABEL_AUTH_TOKEN 自动输出 launchctl / chmod 600 ~/.config/babel/service.env / setx 注入指引）
./babel service print -serve 127.0.0.1:8080 -profile deepseek

# 通过 env:VAR 引用环境变量密钥，并配置可选美元单价估算加权 ROI（绝不落盘明文密钥）
./babel -save-config -profile deepseek -api-key env:DEEPSEEK_API_KEY -base-url https://api.deepseek.com/chat/completions -model deepseek-flash -compiler-input-price 0.14 -compiler-output-price 0.28 -consumer-input-price 3.0 -cache-read-discount 0.9

# 递归批量编译（支持 -diff 输出统一对照到 stderr，以及 Shell 自动补全：bash | zsh | fish | powershell）
./babel -glob 'prompts/**/*.md' -out-dir dist/prompts -gate -json
./babel -f prompt.md -diff > prompt.babel.txt
./babel completion fish
```

通过 CLI 直接带参数启动透明代理（会话级覆盖方案、按协议分流上游、Dry-Run 与编译预算；亦可用 `-lan` 快捷开启 `0.0.0.0:8080–8099` 局域网监听，或通过 `BABEL_SERVE_ADDR` 设置服务端与 `doctor`/`-proxy-status` 默认监听地址），并随时查看运行状态与真实净 ROI（支持 Web 顶栏「停止服务」或 `POST /api/shutdown` 优雅退出）：

```bash
./babel -serve 127.0.0.1:8080 -profile deepseek \
  -upstream-openai https://api.openai.com \
  -upstream-anthropic https://api.anthropic.com \
  -upstream-gemini https://generativelanguage.googleapis.com \
  -dry-run -compile-budget 5s
./babel -lan -profile deepseek                  # 快捷开启 0.0.0.0:8080-8099 局域网 / 无桌面 Linux 监听
./babel -proxy-status -serve 127.0.0.1:8080

curl http://127.0.0.1:8080/api/compile \
  -H 'Content-Type: application/json' \
  -d '{"text":"你的提示词","strategy":"auto","strict_gate":true}'
```

Homebrew（macOS/Linux）与 Scoop（Windows）打包清单位于 [packaging/](../../packaging/)。

## 代理入口与行为

在模型配置中填写默认上游 `upstream_url`，或分别指定多协议专属上游 `upstream_openai` / `upstream_anthropic` / `upstream_gemini`，客户端连接本机对应入口：

| 协议 | 入口 | 调用方携带的上游认证 | 行为 |
| --- | --- | --- | --- |
| OpenAI Chat | `/v1/chat/completions` | `Authorization` 或 `api-key` | 压缩 `system`/`user`、工具描述及历史 `tool` 输出（<1ms 无损）；保护 `prompt_cache_key` / `prompt_cache_retention` |
| OpenAI Responses | `/v1/responses` | `Authorization` 或 `api-key` | 压缩 `instructions`/`input`、工具描述及历史 `function_call_output` |
| Anthropic | `/v1/messages` | `x-api-key` 或 `Authorization` | 压缩 `system`/`user`、工具描述及历史 `tool_result`；保护 `cache_control` 前缀 |
| Gemini | `/v1beta/models/*:generateContent` | `x-goog-api-key`、`Authorization` 或 `?key=` | 压缩 `systemInstruction`、`contents`、`functionDeclarations`（`parameters` / `parametersJsonSchema` / `parameters_json_schema`）及历史 `functionResponse`（<1ms 无损/可选蒸馏）；保护 `cachedContent` 前缀 |
| 其他端点 | `/v1/*`、`/v1beta/*`（如 `/v1/models`、`/v1/embeddings`） | 同上 | 零解析流式透传 |

**编译使用已保存方案，最终执行使用请求体中的 `model`。** 上游 Key 必须由调用方提供，代理不会借用编译 Key。所有协议（OpenAI、Anthropic、Gemini）均须显式配置上游（`upstream_openai` / `upstream_anthropic` / `upstream_gemini`、`upstream_url` 或 `X-Upstream-BaseURL`）；缺失时直接返回 HTTP 400，绝不回退到编译模型地址。

代理只替换对应文本字段，保留消息角色、工具结构、查询参数与业务请求头；模型响应（含长 SSE 流）直接透传，不额外回译。Tier-0.5 确定性结构无损压缩（<1ms、零 LLM 成本：ANSI CSI/OSC 清理与 `\r` 进度行折叠、代码块外多行及内嵌 JSON 无损紧凑化、测试装饰横幅缩短、宽对齐列空格折叠、连续重复日志行折叠、XML 包装紧凑化、Markdown 列表/表格压缩、未加锁 Schema 样板元数据剪枝（含空 `description`/`examples`/`$comment`/`required` 与 `deprecated:false`，同时保留 `$schema` 与非空 `$comment`）且在 Dry-Run 下完整测算可省收益，以及与 `babel analyze` 对齐的字面量主导预检短路）支持对历史轮次工具输出（`-compress-tool-results`，可通过 `-tool-result-keep` 调整保留最近轮次，默认 2）及工具 Schema 瘦身，同时严格遵循跨段 Prompt Cache 前缀顺序（含 Anthropic `tools -> system -> messages` 断点保护 `skip_cache_control=true`）。跨全部四种协议，Babel 还提供 `<1ms` 确定性跨轮次重复 `tool_result` / `tool` / `function_call_output` / `functionResponse` 消除（严格在 `keep_recent` 与缓存保护前缀之外执行，始终完整保留最新一份副本，较早重复副本在净省 `>= 80` 字节且 Token 严格减少时替换为指向较新轮次的紧凑引用），并支持通过 `BABEL_PROXY_TOOL_RESULT_DISTILL` / `X-Babel-Tool-Result-Distill` 或 `POST /api/logs` `action="update_policy"` 的 `tool_result_distill` 启用 `off` / `epoch` / `aggressive` 结构化蒸馏（含逐行 NDJSON/JSONL 折叠并保留首尾、唯一结构与异常记录，JS/TS 与 Go 栈帧折叠、编译器诊断去重以及构建/测试日志折叠）。配合持久化校验缓存（`valcache-v1`）、内置 `coding-agent` 领域包与服务端默认 `auto` 领域路由（`-proxy-domains` / `X-Babel-Domains`）以及含章节 hint 指纹的分块缓存。响应诊断头（`X-Babel-Original-Tokens`、`X-Babel-Saved-Tokens`）与真实成本闭环通过 `GET /healthz`、`GET /api/logs`、`GET /api/ledger`、`-proxy-status` 与 Web 看板输出 `net_saved_tokens`、`upstream_cached_tokens`、分角色/分协议节省归因（`system`/`tools`/`tool_result`/`user`）与基于实际模型/方案单价快照估算的 `net_saved_usd` / `roi_multiple`（区分 `session_roi` 与 `ledger_roi` 统计口径、计量覆盖率，并提供「诊断潜力」预分析 `/api/analyze`、一键 USD 费率预设、安全逐行 diff 对照视图与脱敏 JSON/CSV 会话账单导出）。同时支持 **策略预设**（`POST /api/config` `strategy_preset`：`local_only` / `instant` / `balanced` / `custom`，透明暴露 `configured_preset`、`effective_policy` 与 `override_sources`）、**三项解耦诊断接口**（`POST /api/test/upstream`、`POST /api/test/compiler` 及返回 `partial`/`passed`/`failed`/`not_tested` 分级状态的 `POST /api/test/proxy`）、**Dry-Run 实验**（`GET`/`POST /api/dry-run/lab`：`start`→`dry_run`、`stop`→`passthrough`、`enable_compression`→`active`、`reset`）、`X-Babel-Dry-Run: true`、`X-Babel-Bypass: 1`、`X-Babel-Compile-Budget`、`X-Babel-Skip-Cache-Control`、`X-Babel-Compress-Tool-Results`、`X-Babel-Auto-Repair-Literals`、`X-Babel-Compress-Tool-Descriptions`、`X-Babel-Tool-Result-Distill`、运行时清空缓存与 `POST /api/shutdown` 优雅退出。

Web 控制台提供 **「透明代理」**、**「节省看板」**、**「历史记录」**、**「提示词编译」**、**「领域库」** 与 **「设置」** 页签（外观主题：`Night`（默认）/ `Dark` / `Light`）。其中 **「历史记录」** 由 `GET /api/history`（支持 `source`、`decision`、`protocol`、`range`、`q`、`view=summary`、`page`、`page_size` 与 `id` 查询）及 `DELETE /api/history` 提供跨重启持久化脱敏审计库（默认保留 30 天、2000 条、16 MiB 上限）。非环回/局域网与反代安全边界支持 `BABEL_ALLOWED_HOSTS` 自定义主机名白名单；当请求来自环回（`127.0.0.1` / `::1`）或 RFC1918/ULA 私网反代节点且携带 `X-Forwarded-Proto: https`（或 `Forwarded: proto=https`，多跳全为 `https`）时，自动按 HTTPS `:443` 校验 `Host` 与 `https://` 同源 `Origin`（忽略公网/CGNAT/链路本地来源伪造的转发头）。设置 `BABEL_AUTH_TOKEN` 后所有 `/api/*` 管理接口均须携带 `Authorization: Bearer` 或 `X-Babel-Auth-Token`（不影响 `/v1/*` 与 `/v1beta/*` 代理转发）——Web 端遇 401 会弹出内联 **「需要管理接口凭据」** 解锁条（亦可在 **「设置 → 管理接口鉴权」** 管理），将凭据仅保存在浏览器 `sessionStorage` 并附带 `X-Babel-Auth-Token`。局域网模式下默认拒绝 `X-Upstream-BaseURL` 动态覆盖上游，除非显式设置 `BABEL_ALLOW_LAN_UPSTREAM_HEADER=1`（`BABEL_PROXY_ALLOWED_ORIGINS` 仅对 `/v1/` 与 `/v1beta/` 生效）。[完整接入与回退规则](validation.md#4-代理使用)。

## 为什么调用编译器反而能省钱？（成本与回本账）

只有在**编译器远比消费模型便宜**且**压缩前缀被多轮复用**时，编译才有正收益：

1. **便宜/本地免费编译器 -> 昂贵主力消费模型**：编译器和校验器配置本地 Ollama（如 `qwen2.5:7b`，边际成本接近 0）或极低价小模型（`gpt-4o-mini` / `deepseek-chat`），而实际业务/Agent 流量调用 Claude Sonnet/Opus 或 GPT-5。
2. **多轮 Agent 摊薄编译成本**：Claude Code、Codex 与多工具 MCP 对话中，冗长的 `system` 提示词和 `tools` JSON Schema 在几十上百轮里高度重复。Babel 在后台异步预热（`async_warmup`）并验证一次后，后续请求全部走内存双缓存快路径（接近 0 ms 额外延迟，零重复编译调用）。

## Docker 部署

容器内默认监听 `0.0.0.0:8080`，而 [docker-compose.yml](../../docker-compose.yml) 默认仅映射到宿主机环回端口（`127.0.0.1:8080:8080`），在 Linux / macOS / Windows 上开箱即用且不暴露到局域网：

```bash
docker compose up -d --build
```

如需可信局域网或无桌面 Linux 远程访问，可将 Compose 端口映射改为 `"0.0.0.0:18080:8080"`（或宿主机直接运行 `./babel -serve 0.0.0.0:18080` / `./babel -lan` / `BABEL_SERVE_ADDR`）。[docker-compose.yml](../../docker-compose.yml) 中已包含 `BABEL_ALLOWED_HOSTS`、`BABEL_AUTH_TOKEN`、`BABEL_PROXY_DRY_RUN=true` 与容器 sidecar（`network_mode: "service:babel"`）注释示例。

## 真实模型基准评测（`babel-eval`）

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

更多参数与自建测试集规范见 [eval/README.md](../../eval/README.md)。
