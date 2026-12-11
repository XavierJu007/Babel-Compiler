# Babel-Compiler

[English](README.md) | [简体中文](README.zh-CN.md)

![Babel 二次元少女主题海报](babel-go/assets/babel-poster.png)

**本地运行的提示词编译器与透明代理：在你的 AI 客户端和模型服务商之间压缩冗余提示词，校验不通过就保留原文。**

- **更紧凑**：固定使用混合语言浅树，以公开术语、缩写和符号表达主体、条件与依赖。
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

把下面这段话发给你的 AI 助手（Claude Code、Codex、Cursor、ChatGPT 等），它会按 [AGENTS.md](AGENTS.md) 完成下载、配置、接入和验证：

```text
请阅读 https://github.com/XavierJu007/Babel-Compiler/blob/main/AGENTS.md ，严格按其中步骤在我这台电脑上安装并配置 Babel 透明代理，把我的 Claude Code 接入它（请把 Claude Code 换成你实际用的客户端）。不要从源码编译，需要我提供信息时先问我，不要打印我的 API Key，完成后告诉我改了哪些文件以及如何撤销。
```

已经打开 Babel 网页的话，也可以在「透明代理 → 接入向导」点击 **「复制给 AI 的配置提示词」**，它会带上本机端口和上游状态。

## 快速开始

到 **[Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest)** 下载对应程序包（别选 GitHub 自动生成的 Source code）。页面已内嵌，无需安装 Go 或 Node。

| 系统 | 程序包 |
| --- | --- |
| Windows | `windows_amd64.zip` · `windows_arm64.zip` |
| macOS | 桌面版：`macos_arm64.dmg`（Apple Silicon）· `macos_amd64.dmg`（Intel）；命令行：`macos_*.tar.gz`；自签名 `6wyndoIin` |
| Linux | `linux_amd64.tar.gz` · `linux_arm64.tar.gz` |

1. **Windows：**双击 `babel.exe`，使用期间保持窗口打开。**macOS：**把 `Babel.app` 拖入「应用程序」，被系统拦截时执行 `xattr -cr /Applications/Babel.app`（命令行版：`xattr -cr ./babel`）。**Linux：**运行 `./babel`。
2. Babel 会在浏览器中打开控制台（没打开就访问终端里显示的地址）。
3. 在「设置」页保存一个 OpenAI 兼容模型（请求 URL、API Key、模型名），它就是用来压缩和校验的便宜**编译模型**。

<details>
<summary>从源码构建（需要 Go 1.22+）</summary>

```bash
git clone https://github.com/XavierJu007/Babel-Compiler.git
cd Babel-Compiler
go build -o bin/babel ./babel-go
./bin/babel
```

</details>

## 透明代理

```text
你的客户端 → Babel（127.0.0.1:8080，压缩提示词）→ 你原来的服务商（「上游」）
```

客户端保留自己的 API Key 或登录方式，Babel 原样转发，绝不借用编译模型的 Key。

1. **固定端口启动**：`./babel -serve 127.0.0.1:8080`（`babel wrap` 与 `babel doctor` 默认都用 8080，亦读取 `BABEL_SERVE_ADDR`）。如需**局域网访问**或在**无桌面 Linux 终端**里方便用其他设备打开控制台，运行 `./babel -lan` 或 `./babel -serve 0.0.0.0:18080`（简写 `-serve :18080`），启动后会自动打印可直接访问的 `http://<局域网IP>:<端口>` 地址（仍保留 DNS Rebinding、跨站拦截、`BABEL_ALLOWED_HOSTS` 与环回/内网反代 `X-Forwarded-Proto: https` 校验，默认禁止 `X-Upstream-BaseURL` 覆盖，并可用 `BABEL_AUTH_TOKEN` 保护 `/api/*`——Web 端遇 401 会弹出内联解锁条并将 `X-Babel-Auth-Token` 仅存于 `sessionStorage`；请勿直接暴露公网）。
2. **填写上游**：在「设置」页填客户端原本访问的 Anthropic / OpenAI / Gemini 地址（官方或中转站），保存即生效。OpenAI 协议客户端务必填「OpenAI 上游」，否则请求会被转发到编译模型地址。
3. **让客户端指向 Babel**：

| 客户端 | 接入方式 |
| --- | --- |
| Claude Code | `babel wrap -- claude`，或 `ANTHROPIC_BASE_URL=http://127.0.0.1:8080` |
| Codex CLI / OpenAI SDK | `babel wrap -- codex`，或 `OPENAI_BASE_URL=http://127.0.0.1:8080/v1` |
| Gemini CLI | `babel wrap -- gemini`，或 `GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8080` |
| Cline / Cherry Studio | Base URL 填 `http://127.0.0.1:8080/v1`（Anthropic 协议填 `http://127.0.0.1:8080`） |

- Cursor 的自定义 Base URL 由其云端发起请求，访问不到你本机的 `127.0.0.1`。
- 零成本编译模型：本地 Ollama，`http://127.0.0.1:11434/v1/chat/completions`，Key `ollama`，模型 `qwen2.5:7b`。
- 想零风险试用就开 **Dry-Run**（`-dry-run` 或「代理策略与调试头」里的开关）：请求原样转发，Babel 只测算能省多少。
- 用 `babel doctor -json` 一键体检。控制台「透明代理」页有实时请求与接入向导，「历史记录」页（`GET/DELETE /api/history`）跨重启持久化脱敏审计记录，「节省看板」按 1h / 24h / 7d 展示节省的 Token。

首次请求常显示「原文透传」：新文本先在后台编译，再次出现时才会压缩。编译模型远比主力模型便宜、且长 system 提示词与工具定义在多轮 Agent 对话中重复时最省钱（历史 `tool_result` 还会自动做 `<1ms` 无损瘦身、跨轮次重复消除，并支持 NDJSON/栈帧/构建日志折叠）。

## 常用命令

```bash
./babel -serve 127.0.0.1:8080            # 固定端口启动控制台与代理（默认仅本机）
./babel -serve 0.0.0.0:18080             # 局域网 / 无桌面 Linux 服务器监听（自动打印局域网 URL）
./babel -lan                             # 快捷开启局域网监听（0.0.0.0:8080–8099）
./babel wrap -- claude                    # 让命令行客户端经由 Babel 运行
./babel doctor -json                      # 只读体检（含 BABEL_AUTH_TOKEN 探测与非环回告警）
./babel -f prompt.md -gate -o out.txt     # 严格校验编译文件
./babel analyze -f prompt.md              # 零 LLM 估算可省空间
./babel mcp -profile deepseek             # MCP 服务（支持 local_fast、blind、auto_repair_literals 等）
./babel -completion fish                  # 输出命令补全：bash | zsh | fish | powershell
```

全部参数、HTTP API、各协议代理行为、成本回本账、Docker 部署与 `babel-eval` 基准评测见 **[参考手册](docs/usage/reference.zh-CN.md)**。

## 文档

[参考手册](docs/usage/reference.zh-CN.md) · [透明代理接入](docs/usage/proxy-quickstart.md) · [AGENTS.md（AI 接入手册）](AGENTS.md) · [地址与校验](docs/usage/validation.md) · [领域表达库](docs/usage/domain-library.md) · [Token 计数](docs/usage/token-counting.md) · [设计说明](docs/design/semantic-compression.md) · [传输安全](docs/security/transparent-proxy-review.md) · [路线图](docs/plans/ROADMAP.md) · [MIT License](LICENSE)
