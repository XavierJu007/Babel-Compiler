# 透明代理接入指南（60 秒上手）

Babel 透明代理像一个本地中间人：你的客户端（Claude Code、Codex CLI、Gemini CLI、Cline / Cherry Studio、Python/Node SDK 等）把请求发给本机 Babel，Babel 压缩掉可压缩的冗余自然语言后，原样用**你客户端自己的 API Key** 转发给**真实上游服务**，并把上游响应直接流式返回给你。

```mermaid
flowchart LR
    C["你的客户端<br/>(自带上游 API Key)"] -->|"OPENAI_BASE_URL / ANTHROPIC_BASE_URL / GOOGLE_GEMINI_BASE_URL"| B["Babel 本机代理<br/>127.0.0.1:8080 (或自定义端口)"]
    B -->|"编译模型 ≠ 上游<br/>调用便宜模型压缩与校验"| M["编译/校验模型<br/>(设置页里的请求 URL)"]
    B -->|"仅替换通过校验且更短的文本<br/>原样透传你的 Key 与 model"| U["你的真实上游<br/>(OpenAI / Anthropic / Gemini / 中转站)"]
```

---

## 先搞懂两个角色（最重要）

很多第一次接入会卡住，是因为把**编译模型**和**上游**混在了一起。两者可以完全不同，而且通常应该不同：

| 角色 | 在哪里配置 | 它的作用 | 常见填写示例 |
| --- | --- | --- | --- |
| **编译模型** | Web「设置 → 模型配置」的「请求 URL / API Key / 模型名称」，或 CLI `-base-url / -api-key / -model` | 只用来把长提示词压缩成巴别语并做语义校验；选便宜快速的模型（或本地 Ollama）即可 | `https://api.deepseek.com/chat/completions`、`http://127.0.0.1:11434/v1/chat/completions` |
| **上游（Upstream）** | Web「设置 → 透明代理上游」的 OpenAI / Anthropic / Gemini 上游或「上游服务基址（`upstream_url`）」，或 CLI `-upstream-openai / -upstream-anthropic / -upstream-gemini / -upstream-url` | **你的客户端原本要访问的服务**。Babel 压缩完后把最终请求转发到这里，执行使用请求体里的 `model` | OpenAI：`https://api.openai.com/v1`<br/>Anthropic：`https://api.anthropic.com`<br/>Gemini：`https://generativelanguage.googleapis.com` |

> **认证边界**：客户端携带的 Key（`Authorization` / `api-key` / `x-api-key` / `x-goog-api-key` / `?key=`）只用于转发给上游；Babel 绝不会用「编译模型」的 Key 替你访问上游。

---

## 第 1 步：启动 Babel 服务

下载对应系统的 Release 程序包（或从源码 `go build -o bin/babel ./babel-go`）后运行：

```bash
# 默认在 127.0.0.1:8080 启动本地透明代理并打印 Web 控制台地址（加 --open 自动打开浏览器）
babel serve
babel serve --open

# 手动指定本机端口（例如 15678）
babel serve 127.0.0.1:15678
# 等价旧参数：./babel -serve 127.0.0.1:15678

# 局域网访问 / 无桌面 Linux 终端（自动列出可直接打开的局域网 IP 地址）
babel serve 0.0.0.0:18080
# 或简写端口 / 快捷开关：
babel serve :18080
babel serve --lan
```

打开终端输出里的 Web 控制台地址（下文均以 `<babel>` 代指 `http://127.0.0.1:8080`、`http://127.0.0.1:15678` 或局域网地址 `http://<局域网IP>:18080`）。

> **无桌面 Linux / 局域网提示**：
> - 在没有图形界面的 Linux 终端下启动时，Babel 会自动跳过桌面浏览器拉起，并在终端直接给出可访问地址与操作指引；加上 `-lan` 或 `-serve 0.0.0.0:18080` 后，直接用同局域网电脑/手机浏览器打开终端打印的 `http://<局域网IP>:<端口>` 即可。
> - 也支持环境变量 `BABEL_SERVE_ADDR=0.0.0.0:18080` 持久化默认监听地址；若通过内网自定义域名或反向代理访问，可配置 `BABEL_ALLOWED_HOSTS=babel.lan,myserver.local`（当请求来自环回或 RFC1918/ULA 私网反向代理且带有 `X-Forwarded-Proto: https` 或 `Forwarded: proto=https` 时，自动按 HTTPS `:443` 校验 `Host` 与 `https://` 同源 `Origin`）。
> - 若主机仅允许本机环回监听，也可在本机执行 SSH 端口转发 `ssh -N -L 8080:127.0.0.1:8080 <user>@<host>` 后打开 `http://127.0.0.1:8080`。
> - **安全提示**：默认 `/api/*` 管理接口不设登录鉴权；在局域网模式下建议设置 `BABEL_AUTH_TOKEN`（要求管理请求通过 `Authorization: Bearer <token>` 或 `X-Babel-Auth-Token: <token>` 鉴权，不影响客户端代理请求；Web 端遇 401 会弹出顶部 **「需要管理接口凭据」** 解锁条，也可在 **「设置 → 管理接口鉴权」** 管理，凭据仅保存在当前浏览器 `sessionStorage`），且服务端默认拒绝 `X-Upstream-BaseURL` 动态覆盖上游（除非显式设置 `BABEL_ALLOW_LAN_UPSTREAM_HEADER=1`）。请仅在可信局域网内启用 `0.0.0.0` / `-lan`，切勿直接暴露到公网。

---

## 第 2 步：配置编译模型

### 方式 A：Web 控制台
打开侧栏「设置」，在「模型配置」中新建或修改方案：
- **请求 URL**：编译/校验模型的 Chat Completions 地址（例如 `https://api.deepseek.com/chat/completions` 或本地 Ollama `http://127.0.0.1:11434/v1/chat/completions`）
- **API Key**：编译模型密钥（支持 `env:DEEPSEEK_API_KEY` 环境变量引用，不落盘明文）
- **模型名称**：例如 `deepseek-flash` / `gpt-4o-mini` / `qwen2.5:7b`
- 推荐勾选**关闭思考模式**（低延迟）、目标 Token 编码选 `o200k_base` 或 `cl100k_base`

### 方式 B：命令行保存方案

```bash
./babel -profile deepseek \
  -base-url https://api.deepseek.com/chat/completions \
  -api-key env:DEEPSEEK_API_KEY \
  -model deepseek-flash \
  -disable-thinking \
  -token-encoding o200k_base \
  -save-config
```

---

## 第 3 步：配置上游（你的客户端原本发往哪里）

### 方式 A：Web 控制台
在同一页的「透明代理上游」中，按你要代理的客户端协议填写对应字段：
- **OpenAI 上游 (`/v1/*`)**：如 `https://api.openai.com/v1`（**不可留空**，留空会返回 400，绝不回退到编译模型地址）
- **Anthropic 上游 (`/v1/messages`)**：如 `https://api.anthropic.com`（**不可留空**，留空会返回 400）
- **Gemini 上游 (`/v1beta/*`)**：如 `https://generativelanguage.googleapis.com`（**不可留空**，留空会返回 400）
- 或者填写通用的 **上游服务基址（透明代理转发）**（`upstream_url`）作为默认上游；如果你使用第三方中转站，直接填中转站基址即可。

点击保存后**立即生效，无需重启** Babel（代理每次请求都会重新读取配置；用 `-serve` 带 `-upstream-*` 启动时，这些会话参数优先于已保存配置）。

### 方式 B：命令行保存或会话覆盖

```bash
# 持久化保存到方案
./babel -profile deepseek \
  -upstream-openai https://api.openai.com/v1 \
  -upstream-anthropic https://api.anthropic.com \
  -upstream-gemini https://generativelanguage.googleapis.com \
  -save-config

# 或启动服务时通过会话参数覆盖（免改配置文件）
./babel -serve 127.0.0.1:15678 -profile deepseek \
  -upstream-anthropic https://api.anthropic.com
```

---

## 第 4 步：让客户端指向 Babel

### 推荐方式：`babel wrap` 一键启动（免手动配环境变量与默认上游）

```bash
./babel wrap -- claude
./babel wrap -- codex
./babel wrap -- gemini
```

`babel wrap` 会自动注入 `OPENAI_BASE_URL`、`ANTHROPIC_BASE_URL`、`GOOGLE_GEMINI_BASE_URL`；如果你的方案没有显式配置上游，启动临时代理时会自动沿用当前终端里原本的中转地址环境变量，否则默认采用官方 Anthropic / Gemini 地址（OpenAI 若方案与终端 `OPENAI_BASE_URL` 均未配置，则会保持未配置并在请求时返回 HTTP 400，绝不回退到编译模型地址）。若当前终端设置了 `HTTP_PROXY` / `HTTPS_PROXY`，`babel wrap` 会自动向子进程 `NO_PROXY`（非 Windows 同时设置 `no_proxy`）补全 `127.0.0.1,localhost`（保留已有 `*`），确保环回代理流量不误走外层代理；收到 `SIGTERM` 时会转发给子进程以便干净退出，终端 Ctrl+C 的 `SIGINT` 则由前台进程组直接投递而不重复转发。如需复用特定端口，可运行 `./babel wrap -serve 127.0.0.1:15678 -- claude`（复用已有服务时请确保该服务已配置好对应上游）。

### 手动方式：各客户端配置示例

- **Claude Code（Anthropic `/v1/messages`）**
  ```bash
  export ANTHROPIC_BASE_URL="http://127.0.0.1:15678"
  claude
  ```
- **Codex CLI / OpenAI 兼容 CLI（`/v1/chat/completions` 或 `/v1/responses`）**
  ```bash
  export OPENAI_BASE_URL="http://127.0.0.1:15678/v1"
  codex
  ```
- **Gemini CLI（`/v1beta/models/*`）**
  ```bash
  export GOOGLE_GEMINI_BASE_URL="http://127.0.0.1:15678"
  gemini
  ```
- **Python / Node OpenAI SDK**
  ```python
  from openai import OpenAI
  client = OpenAI(base_url="http://127.0.0.1:15678/v1", api_key="你的真实OpenAI_Key")
  ```
  ```js
  import OpenAI from "openai";
  const client = new OpenAI({ baseURL: "http://127.0.0.1:15678/v1", apiKey: "你的真实OpenAI_Key" });
  ```
- **Cline / Cherry Studio**
  - 在客户端设置的 Base URL / API Host 中填入 `http://127.0.0.1:15678/v1`（Anthropic 协议填 `http://127.0.0.1:15678`）。Cursor 的自定义 Base URL 由其云端发起请求，访问不到本机 `127.0.0.1`。
  - 如果客户端从带浏览器 `Origin` 的 WebView 发起请求并遇到跨源拒绝，启动 Babel 时加环境变量白名单（同时作用于 `/v1/*` 与 `/v1beta/*`）：
    ```bash
    BABEL_PROXY_ALLOWED_ORIGINS="http://localhost:3000" ./bin/babel -serve 127.0.0.1:15678
    ```
- **最小 `curl` 验证示例**
  ```bash
  curl http://127.0.0.1:15678/v1/chat/completions \
    -H "Content-Type: application/json" \
    -H "Authorization: Bearer 你的真实上游Key" \
    -H "X-Babel-Dry-Run: true" \
    -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"请逐条检查..."}]}'
  ```

---

## 第 5 步：验证是否接通

1. **Web 控制台三项解耦探测**：在「透明代理」或「设置」页分别执行 **测试上游（`POST /api/test/upstream`）**、**测试编译器（`POST /api/test/compiler`）** 与 **测试代理链路（`POST /api/test/proxy`）**——未填写上游 Key 时代理链路返回分级状态 `partial`（本地策略检查通过，上游实发标记为 `not_tested`），仅在提供临时内存上游 Key 且完成端到端实发通过时才返回 `passed`。也可在 **Dry-Run 实验**（`POST /api/dry-run/lab`）中零风险试跑：`stop` 结束实验并进入 `passthrough` 纯透传，`enable_compression` 才切换为 `active` 实时压缩。如需跨重启追溯所有脱敏审计记录，可切到侧栏 **「历史记录」** 页（`GET`/`DELETE /api/history`，独立于成本账本 `GET /api/ledger`）。
2. **检查 `curl` 响应头**：发送带 `X-Babel-Dry-Run: true` 的请求，观察返回头：
   - `X-Babel-Status`：`adopted`（正式采用压缩）、`dry-run-hit`（Dry-Run 测算命中）或 `passthrough`（透传原文）
   - `X-Babel-Compile-Ms`：编译/校验耗时（缓存双命中时接近 0 ms）
   - `X-Babel-Original-Tokens` / `X-Babel-Saved-Tokens` / `X-Babel-Dry-Run-Saved-Tokens`：原文与节省 token 数
3. **查看服务健康与实时指标**：
   ```bash
   curl -s http://127.0.0.1:15678/healthz
   ./bin/babel -proxy-status -serve 127.0.0.1:15678
   ```
4. **只读体检与最小上游探测（自定义端口请传 `-serve`）**：
   ```bash
   ./bin/babel doctor -serve 127.0.0.1:15678 -json
   ./bin/babel doctor -serve 127.0.0.1:15678 -probe
   ```
   若服务端启用了 `BABEL_AUTH_TOKEN`，先在当前终端 `export BABEL_AUTH_TOKEN=<口令>` 再运行 `babel doctor` 即可通过 `proxy_auth` 探测；非环回监听未启用该令牌时，`doctor` 也会发出安全告警。

---

## 为什么第一次请求可能显示「未压缩 / 原文透传」？

透明代理默认把**零误改和低延迟**放在首位，以下设计都会让某次请求保持原文：

1. **后台异步预热（`async_warmup=true`）**：首次见到一段新的 `system` 或工具定义文本时，当前请求直接原样转发（不让用户干等），同时在后台完成编译与校验；**从第 2 次请求起**命中内存缓存直接采用。
2. **`user` 文本频次门槛（默认 ≥ 2 次）**：一次性的短提问只预热 `system` / 工具定义；同样的 `user` 长文本出现至少 2 次才会触发后台预热。
3. **最小长度门槛（默认 150 字符）**：短于 150 字符的文本块跳过编译，直接保留原文。
4. **缓存前缀保护（`skip_cache_control=true`）**：默认保护 Anthropic `cache_control` 断点前缀（含嵌套在 `tool_result.content[]` 中的标记）、OpenAI `prompt_cache_key` 前缀和 Gemini `cachedContent` 前缀，避免破坏上游 Prompt Caching 折扣。因此像 Claude Code 这样带缓存断点的客户端，命中省钱主要来自**历史 `tool` / `tool_result` / `function_call_output` / `functionResponse` `<1ms` 无损瘦身与跨轮次重复消除**（严格在 `keep_recent` 与缓存前缀之外保留最新副本、把较早重复副本折叠为紧凑引用；另可按需在「代理策略与调试头」开启「历史工具结果蒸馏」`epoch`/`aggressive`，支持逐行 NDJSON、JS/TS 与 Go 栈帧及编译器/构建日志折叠）和长 `user` 消息；Gemini 也支持 `functionDeclarations` 下 `parametersJsonSchema` / `parameters_json_schema` 的描述与样板剪枝。
5. **未缩短或校验未通过的块保留原文**：如果候选没有比原文更短，或等义校验未通过，Babel 会安全回退保留原文；长文本按块流水校验，仅回退未通过的块，通过的块照常采用。

---

## 常见报错排查

| 现象 / 状态码 | 原因 | 修复方式 |
| --- | --- | --- |
| `400` 提示「未配置 Anthropic / Gemini / OpenAI 上游」 | 方案里没有填写对应协议的上游地址 | 按第 3 步填好 `upstream_anthropic` / `upstream_gemini` / `upstream_openai` 或 `upstream_url`（保存即生效），或用 `babel wrap -- claude` |
| `401` 提示「代理请求必须携带最终服务的 Authorization / x-api-key…」 | 客户端请求没带上游 API Key | 检查客户端是否填入了真实的上游 API Key（Babel 不会借用编译模型的 Key） |
| 跨源请求被拒 | 浏览器或带 `Origin` 头的桌面端被同源策略拦截 | 启动 Babel 时通过 `BABEL_PROXY_ALLOWED_ORIGINS` 显式放行来源 |
| `502` 提示重定向被拒绝 | 配置的上游或编译 URL 触发了 3xx 跳转 | 按终端提示把 URL 改成最终直接接收 `POST` 的地址 |
| 看板显示「熔断器 OPEN」 | 编译模型连续失败达到阈值（默认 3 次） | 检查编译方案地址与 Key 是否可用，在「透明代理」页点击「立即恢复编译」 |
| 连接被拒绝 (`connection refused`) | Babel 服务未启动或端口填错 | 确认 `./bin/babel -serve 127.0.0.1:15678` 正在运行且客户端端口号一致 |

---

## 安全回退与调试开关

- **单次请求跳过压缩**：在请求头加上 `X-Babel-Bypass: 1`，Babel 零解析流式直通。
- **Dry-Run 观察模式**：在 Web「透明代理 → 代理策略与调试头」勾选 **Dry-Run 观察模式**，或加请求头 `X-Babel-Dry-Run: true`——100% 原样转发上游，仅在后台测算可省 token。
- **随时恢复直连**：在终端执行 `unset ANTHROPIC_BASE_URL OPENAI_BASE_URL GOOGLE_GEMINI_BASE_URL`，即可立刻退回直连原始服务。
