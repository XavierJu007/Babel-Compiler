## v1.6.0 — 支持 `0.0.0.0` 局域网访问、无桌面 Linux 终端体验优化与 Docker 端口映射增强 / `0.0.0.0` LAN Access, Headless Linux UX & Docker Port Mapping

### 更新亮点 / Highlights

- **可选局域网监听与自定义端口 / Opt-In `0.0.0.0` LAN Listening & Custom Ports**:
  - **默认仍保持本机安全环回，按需一键放开局域网 / Safe Loopback by Default, Opt-In LAN Access**: 不带参数或普通启动仍默认绑定 `127.0.0.1:8080–8099`；显式传入 `-serve 0.0.0.0:18080`、`-serve :18080`、`-serve <本机/私有LAN IP>:<端口>`、`-lan` 快捷开关或环境变量 `BABEL_SERVE_ADDR` 时，支持在可信局域网内开放控制台与透明代理（仍禁止直接绑定公网 IP 或任意域名）。
  - **严格保留安全边界 / Security Boundaries Intact**: 在 `0.0.0.0` / LAN 模式下依然严格校验 `Host`（仅放行字面量 IP、`localhost`、本机 Hostname/`.local` 及显式配置的 `BABEL_ALLOWED_HOSTS`，拦截 `rebind.attacker.example` 等 DNS Rebinding 域名并拒绝 `*` 通配）、同源 `Origin` / `Sec-Fetch-Site` 跨站 CSRF 拦截，以及针对 `0.0.0.0` 与本机局域网网卡 IP 的代理自环拦截；IPv4 通配绑定显式使用 `tcp4` 避免端口占用静默降级。
  - **全工具链无缝适配 / Full CLI & Service Parity**: `babel doctor`、`babel -proxy-status`、`babel wrap`、`babel service print/install` 及 `/healthz`（新增 `listen.addr` / `listen.mode` / `listen.lan_urls`）均完整支持通配 `0.0.0.0` 与私有局域网地址探测与凭据签名校验。
- **无桌面 Linux 终端友好引导 / Headless Linux Terminal Experience**:
  - **自动识别无桌面 Linux 并输出即用局域网 URL / Auto-Detect Headless Linux & Ready-to-Open URLs**: 检测到无桌面环境（无 `DISPLAY` / `WAYLAND_DISPLAY`）时自动跳过桌面浏览器拉起，在启动横幅自动发现并打印可直接用其他设备打开的 `http://<局域网IP>:<端口>`、配套客户端环境变量示例、可信内网安全提示以及 SSH 端口转发备选命令。
- **Docker 与 Compose 跨平台开箱即用 / Cross-Platform Docker & Compose Defaults**:
  - [Dockerfile](Dockerfile) 改为 `ENTRYPOINT ["/usr/local/bin/babel"]` + `CMD ["-serve", "0.0.0.0:8080"]`，[docker-compose.yml](docker-compose.yml) 默认采用 `127.0.0.1:8080:8080` 宿主机环回端口映射（在 Linux / macOS / Windows 上开箱即用），并提供一行切换 `0.0.0.0:18080:8080` 与 `BABEL_ALLOWED_HOSTS` 的局域网示例。

---

### 回归验证 / Regression Verification

- `go vet ./...` 与 `go test ./... -count=1`（`babel-go`、`cmd/babel-release`、`internal/evalrun`）全量通过，新增 `0.0.0.0` / LAN 监听守卫、DNS Rebinding / CSRF 拦截、自环防护、`doctor` / `-proxy-status` / `service` 单元测试。
- `node --test babel-go/ui.test.cjs babel-go/ui-theme.test.cjs` **88 / 88 PASS**。
- 实机 `0.0.0.0` 局域网冒烟验证通过（IPv4 端口冲突快速失败、LAN IP 同源访问 200、跨站 CSRF 403、DNS Rebinding 403、`doctor` 与 `-proxy-status` 全通过）。

---

## 下载 / Download

Windows、macOS 和 Linux 均提供 `amd64` / `arm64` 独立便携安装包。前端页面、应用图标、海报与精确 Token 计数器均已内嵌，无需安装 Go 或 Node；编译/校验模型 API 与上游服务需自行配置。

| 系统 / System | 安装包 / Package | 说明 / Notes |
| :--- | :--- | :--- |
| **macOS Apple Silicon (桌面安装)** | `babel_v1.6.0_macos_arm64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (桌面安装)** | `babel_v1.6.0_macos_amd64.dmg` | 拖入 Applications 双击打开（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Apple Silicon (CLI)** | `babel_v1.6.0_macos_arm64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **macOS Intel (CLI)** | `babel_v1.6.0_macos_amd64.tar.gz` | 终端运行 `./babel`（ad-hoc 自签名 `6wyndoIin`） |
| **Windows x64 / ARM64** | `babel_v1.6.0_windows_amd64.zip` / `babel_v1.6.0_windows_arm64.zip` | 解压后双击带图标的 `babel.exe` 运行或命令行调用 |
| **Linux x86-64 / ARM64** | `babel_v1.6.0_linux_amd64.tar.gz` / `babel_v1.6.0_linux_arm64.tar.gz` | 解压后在终端运行 `./babel`（无桌面可用 `./babel -lan` 或 `./babel -serve 0.0.0.0:18080`） |

### macOS 自签名与首次启动说明 / macOS Self-Signing (`6wyndoIin`)

macOS 的桌面应用 `Babel.app`（`.dmg` 内置）及 ARM64 / Intel CLI 二进制文件已在 macOS 构建环境中完成 ad-hoc 自签名（签名方式：`codesign --force [--deep] --sign - --identifier 6wyndoIin`），并通过 `--verify --deep --strict` 与标识符校验。

因本开源发布未经 Apple Developer ID 公证（Notarization），通过浏览器下载首次打开若被 macOS Gatekeeper 拦截「无法验证开发者 / 未打开」，请按安装形态执行对应一次性命令移除下载隔离属性（quarantine）：

- **桌面 `.app` 安装（DMG 拖入 Applications 后）**：
  ```bash
  xattr -cr /Applications/Babel.app
  ```
- **独立 CLI 工具（解压 `.tar.gz` 后在当前目录执行）**：
  ```bash
  xattr -cr ./babel
  ```

或者在触发拦截后前往 **「系统设置 → 隐私与安全性 → 仍要打开」**（*System Settings → Privacy & Security → Open Anyway*）放行。

校验下载完整性请对照 `SHA256SUMS`（`sha256sum -c SHA256SUMS` 或 macOS `shasum -a 256 -c SHA256SUMS`）。GitHub 自动生成的 **Source code** 仅包含精简构建源码（已剔除文档）。
