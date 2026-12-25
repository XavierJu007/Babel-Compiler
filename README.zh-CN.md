# Babel-Compiler

[English](README.md) | [简体中文](README.zh-CN.md)

![Babel 二次元少女主题海报](babel-go/assets/babel-poster.png)

**本地运行的提示词编译器与透明代理：在你的 AI 客户端和模型服务商之间压缩冗余提示词，校验不通过就保留原文。**

- **更紧凑**：固定使用混合语言浅树，以公开术语、缩写和符号表达主体、条件与依赖（英文为主的提示词即使夹杂少量引用中文也会保持英文压缩，不误切中文模式）。
- **自解释**：不使用私有码本，输出无需额外图例；专业领域词典由你自己编写。
- **可校验**：提供 Token 计数与等义审计；代理只采用审计通过且更短的候选。

```text
∀支付回调
├flow: 验签→检查{order_id, amount}⊆签名覆盖字段
├仅当两项通过∧状态=pending: 允许pending→paid
└else: 禁止修改订单
```

示意非实测输出，压缩幅度取决于输入、模型和编码。[查看完整售后 SOP 示例](docs/examples/README.md)。

## 让 AI 帮你配置（推荐）

把下面这段话发给你的 AI 助手（Claude Code、Codex、ChatGPT 等），它会按 **[AGENTS.md](AGENTS.md)** 完成下载、配置、接入和验证：

```text
请阅读 https://github.com/XavierJu007/Babel-Compiler/blob/main/AGENTS.md ，严格按其中步骤在我这台电脑上安装并配置 Babel 透明代理，把我的 Claude Code 接入它（请把 Claude Code 换成你实际用的客户端）。不要从源码编译，需要我提供信息时先问我，不要打印我的 API Key，完成后告诉我改了哪些文件以及如何撤销。
```

已经打开 Babel 控制台时，也可在 **「透明代理 → 60秒接入指南 → 发给 AI 帮我配」** 一键复制带实时端口与上游状态的提示词。

## 快速开始

### 一行命令安装（推荐）

**macOS / Linux：**

```bash
curl -fsSL https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.sh | sh
```

**Windows (PowerShell 5.1+ / 7+)：**

```powershell
irm https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.ps1 | iex
```

随后三条命令完成初始化、启动与编码代理一键接入：

```bash
babel init       # 交互式初始化（上游路由、可选编译模型、策略预设）
babel serve      # 启动本地透明代理与 Web 控制台（127.0.0.1:8080）
babel install    # 可逆接入 Claude Code / Codex / Gemini / OpenCode（支持 claude-desktop --mcp 与 --target shell 覆盖 zsh/bash/fish/pwsh）
babel upgrade    # 一键自更新到最新版（或 babel --update）
```

### 手动下载安装包

也可到 **[Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest)** 下载对应程序包（别选 GitHub 自动生成的 Source code）。React 19 控制台已内嵌，无需 Go 或 Node。

| 系统 | 程序包 |
| --- | --- |
| Windows | `windows_amd64.zip` · `windows_arm64.zip` |
| macOS | 桌面版：`macos_arm64.dmg`（Apple Silicon）· `macos_amd64.dmg`（Intel）；命令行：`macos_*.tar.gz`；自签名 `6wyndoIin` |
| Linux | `linux_amd64.tar.gz` · `linux_arm64.tar.gz` |

1. **Windows：**运行 `babel.exe serve --open`（或 `babel.exe -app` 启动并自动打开控制台；直接运行 `babel.exe serve` 仅打印地址而不自动拉起浏览器）。**macOS：**把 `Babel.app` 拖入「应用程序」，被拦截时执行 `xattr -cr /Applications/Babel.app`（命令行版：`xattr -cr ./babel`，随后运行 `./babel serve --open`）。**Linux：**运行 `./babel serve --open`（无桌面终端直接运行 `./babel serve`）。
2. 打开 Linear 风格控制台（`Babel.app` 或 `--open` 会自动打开，否则访问终端打印的 `http://127.0.0.1:8080`；可折叠 `[` 左侧导航栏、`Night`/`Dark`/`Light` 三套主题、`⌘K` 命令面板与 `?` 快捷键弹窗）。
3. 在「设置」（或 `babel init`）明确区分 **Role 1（协议上游路由）** 与 **Role 2（编译/校验模型）**：保存一个便宜的 OpenAI 兼容模型（或本地 Ollama）专门负责压缩与等义校验。

<details>
<summary>从源码构建（需要 Go 1.22+）</summary>

```bash
git clone https://github.com/XavierJu007/Babel-Compiler.git
cd Babel-Compiler
go build -o bin/babel ./babel-go
./bin/babel serve --open
```

</details>

## 透明代理

```text
你的客户端 → Babel（127.0.0.1:8080，压缩提示词）→ 你原来的服务商（「上游」）
```

客户端保留自己的 API Key 或登录方式，Babel 在 Anthropic（`/v1/messages`）、OpenAI（`/v1/chat/completions`、`/v1/responses`）和 Gemini（`/v1beta/`）之间原样转发，绝不借用编译模型的 Key。

1. **固定端口启动**：`./babel -serve 127.0.0.1:8080`（`babel wrap` 与 `babel doctor` 默认用 8080，读取 `BABEL_SERVE_ADDR`，自定义端口请显式传 `-serve <host:port>`）。如需**局域网或无桌面 Linux 访问**，运行 `./babel -lan` 或 `./babel -serve 0.0.0.0:18080`——启动后打印 `http://<LAN-IP>:<端口>`，保留 DNS Rebinding/CSRF（`BABEL_ALLOWED_HOSTS`、`X-Forwarded-Proto: https`）与 `X-Upstream-BaseURL` 拦截，并可用 `BABEL_AUTH_TOKEN` 保护 `/api/*`（401 时内联解锁条仅将 `X-Babel-Auth-Token` 存于 `sessionStorage`）。
2. **填写上游**：在「设置」（Role 1）填官方或中转站地址，保存即生效。所有协议（含 OpenAI）均须显式配置上游，缺失时直接返回 HTTP 400，绝不回退到编译模型地址。
3. **让客户端指向 Babel**（完整步骤见 **[AGENTS.md](AGENTS.md)**）：

| 客户端 | 接入方式 |
| --- | --- |
| Claude Code | `babel wrap -- claude`，或 `ANTHROPIC_BASE_URL=http://127.0.0.1:8080` |
| Codex CLI / OpenAI SDK | `babel wrap -- codex`，或 `OPENAI_BASE_URL=http://127.0.0.1:8080/v1` |
| Gemini CLI | `babel wrap -- gemini`，或 `GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8080` |
| Cline / Cherry Studio | Base URL 填 `http://127.0.0.1:8080/v1`（Anthropic 协议填 `http://127.0.0.1:8080`） |

- `babel wrap` 会自动复用健康运行的 `127.0.0.1:8080`（自定义端口加 `-serve <host:port>`；传 `--preset <local_only|instant|balanced>` 或 `--tool-result-distill <off|epoch|aggressive>` 时自动拉起隔离临时代理执行会话级覆盖）、为环回注入 `NO_PROXY` 并正确转发非 TTY `SIGINT`。Cursor 的自定义 Base URL 经由云端发起，无法直连 `127.0.0.1`。
- 零成本编译模型：本地 Ollama（`http://127.0.0.1:11434/v1/chat/completions`，Key `ollama`，模型 `qwen2.5:7b`），或按需选择策略预设（`local_only` / `instant` / `balanced` / `custom`）——`local_only` 严格无损零 LLM 压缩，`instant` 以 `250ms` 预算走缓存/本地快路径并后台异步预热。可在「透明代理」使用 **Dry-Run 实验**（`-dry-run` 或 `POST /api/dry-run/lab`）只测算不改写——`stop` 结束实验并进入 `passthrough` 纯透传，`enable_compression` 才切换为 `active` 实时压缩。
- 用 `babel doctor -json`（自定义端口加 `-serve <host:port>`）一键体检（先校验本机 HMAC 实例证明再探测 `/api/*` 鉴权），或使用控制台 3 步引导验证条（Guided Verification Stepper）与 3 项解耦测试（`/api/test/upstream`、`/api/test/compiler`、`/api/test/proxy`）。控制台「透明代理」与「历史记录」（`GET/DELETE /api/history`，跨重启持久化 30 天脱敏审计）均默认采用**按请求聚合**视图（支持 `按请求聚合` | `按块展开` 切换、内联可展开同请求子块行、`↑`/`↓`/`←`/`→`/`Enter` 键盘导航与零重复计数的三层请求级汇总），点击即打开带**抽屉内同请求块切换器**（按需懒加载块详情并仅在原文对比区展示骨架屏）、瀑布时间线（Waterfall Timeline）、角色 Token 缩减分布条（Token-Role Delta Bar）与「在编译台模拟策略」的 Request Inspector；「透明代理」同时提供实时遥测响应式 3D 晶格、Dry-Run 实验与独立的 Session/Ledger 统计口径；「提示词编译台」支持双策略并行对比（Policy Compare）；「节省看板」与成本账本（`GET /api/ledger`，命令行 `babel ledger` / `babel stats`）分别呈现实际代理节省、编译台文本缩减、Dry-Run 潜在节省与净美元 ROI，并支持账本 CSV/JSON 导出、分项下钻至历史记录与鉴权隔离弱 ETag `304` 轮询。

首次请求常原文透传并在后台编译，重复出现后开始压缩。即使不配编译模型，`<1ms` 确定性本地压实、跨轮代码块与 `<system-reminder>`/`<environment_context>` XML 标签去重、`$defs`/`definitions` Schema 垃圾回收、FastMCP/Pydantic 冗余 `"title"` 与 OpenAPI 噪声剪枝（内置 OpenAI `"strict": true` `"required": []` 安全守卫），以及 2025–2026 现代编码代理协议支持——OpenAI Responses（`local_shell_call*`、`shell_call*`、`custom_tool_call*`、`apply_patch_call*`、`mcp_call`、`mcp_list_tools`）、Anthropic 自动缓存与全块记账（`tool_result`、`server_tool_use`、`web_search_tool_result`、`mcp_tool_*`、`document`、`search_result`）及 Gemini `thoughtSignature`/snake_case 保护与 `functionResponse.parts`/嵌套 MCP 压实——都会自动瘦身工具定义与历史工具输出（`local_only` / `tool_result_distill=off` 严格保持无损）；若启用确定性结构化蒸馏（`epoch` / `aggressive`），还会对 JSON 包装的 MCP/Shell 工具输出执行保结构蒸馏（绝不截断破坏 JSON），优先保留首尾与异常诊断并折叠重复或冗长片段（grep/rg、`ruff`/`biome`/`golangci-lint`、Rust/Clippy/ESLint/`tsc`、BuildKit `RUN`、`uv`/Yarn Berry/`bun`/Gradle/Maven、pytest/go/cargo/jest/vitest、`git diff`/`status`/`log`、Terraform `plan` `(known after apply)`、`kubectl`/K8s YAML、`gh`/`curl`、Vite/Next/Rollup、栈帧、JSON/NDJSON 与 Markdown/列对齐表格）。

## 常用命令

```bash
babel init                              # 交互式初始化（上游路由、编译模型、策略预设）
babel serve 127.0.0.1:8080              # 固定端口启动控制台与代理（默认仅本机）
babel serve --lan                       # 局域网 / 无桌面 Linux 服务器监听（自动打印局域网 URL）
babel install                           # 可逆接入编码代理（含 claude-desktop --mcp 与 --target shell 支持 zsh/bash/fish/pwsh）
babel status                            # 查看本地守护进程状态、预设与更新提示
babel ledger --range 24h                # 查看节省 Token 与净美元 ROI（别名 babel stats；支持 --json/--csv、HMAC 探测与离线账本回退）
babel upgrade                           # 一键自更新到最新版（等价于 babel --update）
babel wrap -- claude                    # 让命令行客户端单次经由 Babel 运行（支持 --preset 与 --tool-result-distill）
babel doctor -json                      # 只读体检（HMAC 实例证明 + BABEL_AUTH_TOKEN 探测）
babel daemon list                       # 查看或停止运行中的本地 Babel 守护进程
babel -f prompt.md -gate -o out.txt     # 严格校验编译文件
babel analyze -f prompt.md              # 零 LLM 估算可省空间
babel mcp -profile deepseek             # stdio MCP 服务（babel://domains、babel://config/summary；内置 babel_doctor、babel_proxy_ledger、多模态/多轮 babel_preview_compaction 等工具）
babel completion fish                   # 输出命令补全：bash | zsh | fish | powershell
```

全部参数、HTTP API、各协议代理行为、成本回本账、Docker 部署与 `babel-eval` 基准评测（含 [eval/proxy_sessions.jsonl](eval/proxy_sessions.jsonl) 12 会话 / 64 轮真二进制编码代理回放套件，覆盖 OpenAI Responses 2025–2026 工具、Claude Code XML 去重 + FastMCP + 自动缓存及 Gemini 2.5 签名块 / `functionResponse.parts`）见 **[参考手册](docs/usage/reference.zh-CN.md)**。

## 文档

[参考手册](docs/usage/reference.zh-CN.md) · [透明代理接入](docs/usage/proxy-quickstart.md) · [AGENTS.md（AI 接入手册）](AGENTS.md) · [发布与升级说明草稿](docs/RELEASE_NOTES.md) · [地址与校验](docs/usage/validation.md) · [领域表达库](docs/usage/domain-library.md) · [Token 计数](docs/usage/token-counting.md) · [设计说明](docs/design/semantic-compression.md) · [传输安全](docs/security/transparent-proxy-review.md) · [路线图](docs/plans/ROADMAP.md) · [MIT License](LICENSE)
