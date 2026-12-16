# 发布版本

普通用户从 [Releases](https://github.com/XavierJu007/Babel-Compiler/releases/latest) 下载；本页只给维护者使用。

## 自动发布

1. 完成要发布的代码，更新 `VERSION`（例如 `v0.1.1`）。如需修改通用下载说明，编辑 `.github/RELEASE_NOTES.md`。
2. 将这些改动一起提交到 `main`。包含 `VERSION` 变更的提交会自动触发 Release workflow；也可在 Actions → Release → Run workflow 手动重试。
3. workflow 使用当前稳定版 Go，先执行统一 `ci.yml` 门禁，再交叉构建六个平台包及 macOS 自签名 DMG，随包校验并暂存一键安装脚本 `install.sh` / `install.ps1`，生成并核对 `SHA256SUMS`，自动同步 Homebrew 配方与 Scoop 清单，并用解包后的程序运行真实进程集成测试。这些测试使用本机模拟模型，不需要 API Key。
4. 全部通过后，创建指向该提交的版本标签和 Release（含 `install.sh` / `install.ps1`、`SHA256SUMS`、`babel-compiler.rb`、`babel-compiler.json`）。所有附件上传完成后才公开；若仓库配置了 `vars.HOMEBREW_TAP_REPO`+`secrets.HOMEBREW_TAP_TOKEN` 或 `vars.SCOOP_BUCKET_REPO`+`secrets.SCOOP_BUCKET_TOKEN`，正式版会自动同步对应 Tap/Bucket（未配置或预发布版优雅跳过）。已有标签不会被覆盖；正式版标记为 Latest，带 `-suffix` 的版本标记为 prerelease。

首次启用需要仓库允许 GitHub Actions 运行，发布 job 的 `GITHUB_TOKEN` 需要 `contents: write`。无需添加个人 Token 或模型 API 密钥。

## 本地打包

在干净的、与指定提交一致的源码目录运行：

```bash
go run ./cmd/babel-release -commit "$(git rev-parse HEAD)"
```

需要 Go 1.22+；实际发布建议使用受支持的 Go 版本。输出到新建或空的 `dist/`，也可用 `-out` 指定空目录。工具拒绝覆盖已有输出。每个 ZIP / tar.gz 只包含程序、`LICENSE`、`THIRD_PARTY_NOTICES.md`、双语 `START_HERE.txt`；不包含配置、缓存或私有词典。

程序通过 `babel version`（兼容 `-version` / `--version`）显示版本、源码提交、平台和 Go 版本，并支持通过 `babel upgrade`（或 `babel --update`）进行基于 `SHA256SUMS` 校验的原地自更新；默认用户目录中的配置会保留。

## 验证范围

Linux amd64 与 macOS arm64/amd64 包在 CI 中实际启动并校验签名与版本；Windows 包交叉编译并在单测中覆盖事务替换与安装脚本契约。macOS 产物含 ad-hoc 自签名（`6wyndoIin`），不含 Apple 公证。

`SHA256SUMS` 用于核对文件内容，不是发布者身份签名。打包工具固定归档时间戳、移除本机路径；只有同一 Go 工具链、源码和构建环境下才可比较可重复构建结果。
