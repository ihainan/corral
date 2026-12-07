<!-- i18n-source: docs/development.md sha256:d3ef68cc61e2 -->
[English](../development.md) | **简体中文**

# 开发指南

本文档介绍本地开发环境搭建、二进制文件与容器镜像构建，以及 Corral 测试与验证套件的运行方法。

提交 Pull Request 前请先阅读 [CONTRIBUTING.md](../../CONTRIBUTING.md)，版本历史请参阅 [CHANGELOG.md](../../CHANGELOG.md)（英文）。

## 前置条件

- Go（版本见 [`go.mod`](../../go.mod)）
- Node.js 22 并启用 `corepack`（`pnpm` 版本固定在 [`web/package.json`](../../web/package.json) 中）
- Python 3（用于第三方声明校验及 Codex 验证脚本）
- Docker（用于运行本地测试 SSH 服务器）

## 本地运行

启动测试 SSH 服务器、构建一次 Web 界面并运行网关：

```sh
docker build -t corral-test-sshd test/sshd && docker run -d -p 127.0.0.1:2222:22 corral-test-sshd
make web
export CORRAL_PUBLIC_URL=http://127.0.0.1:8080 \
  CORRAL_ALLOWED_NETWORKS=127.0.0.1/32 \
  CORRAL_MASTER_KEY="$(go run ./cmd/corral genkey)"
go run ./cmd/corral serve
```

启动日志会输出一次性初始化链接，用于创建首个管理员账户。添加测试 SSH 服务器时填写主机 `127.0.0.1`、端口 `2222`、用户名 `alice`、密码 `alice-pass`。

如需在不重新编译 Go 二进制的情况下迭代前端，可将 `CORRAL_STATIC_DIR` 指向已构建的 Web 产物目录（例如 `web/dist`）。

如需在本地测试可选的 `corrald` 辅助进程，可编译其 Linux 二进制并将 `CORRAL_CORRALD_DIR` 指向 `dist/corrald`：

```sh
make corrald
```

## 构建

构建独立 `corral` 二进制（会先构建并嵌入 Web 界面）：

```sh
make build
```

构建 `corrald` 辅助进程二进制（`dist/corrald/linux-amd64/corrald` 与 `dist/corrald/linux-arm64/corrald`）：

```sh
make corrald
```

构建容器镜像（`Dockerfile` 要求提供正整数 `RELEASE` 构建参数）：

```sh
docker build \
  --build-arg VERSION="$(git describe --tags --always --dirty)" \
  --build-arg RELEASE="$(git log -1 --format=%ct)" \
  --build-arg COMMIT="$(git rev-parse --short=12 HEAD)" \
  -t corral .
```

## 检查与测试

提交更改前请运行完整验证套件：

```sh
make check    # go vet、staticcheck、Go 测试（含安全套件）、前端类型检查、前端测试、第三方声明与样式检查
make test     # 仅运行 go vet 与 Go 测试
make lint     # 对全部 Go 包运行 staticcheck 静态检查
make notices  # 变更依赖后重新生成 web/public/THIRD-PARTY-NOTICES.txt
```

涉及 Codex 对话模式的改动还应运行 Codex 验证目标：

```sh
make codex-check  # Codex 自动化回归检查
make codex-bench  # 合成 Codex 日志解析基准测试
```

[Codex 对话验证方案](../internal/codex-chat-validation.md)说明了隔离的真实 CLI 契约测试（`make codex-contract`）、浏览器组件回归测试（`make codex-browser`）与性能度量，并将其与真机及真实模型供应商测试作了区分。

## 文档与翻译

面向用户的文档以英文为源文件（`README.md` 与 `docs/*.md`，不含 `docs/internal/`），并同步维护对应的简体中文版本（`README.zh-CN.md` 与 `docs/zh-CN/<同名>.md`）。每个中文文档的首行均以 `i18n-source` 注释记录对应英文源文件内容的 SHA-256 摘要前 12 位十六进制字符。

每次修改英文文档时，请按以下步骤同步：

1. 同步更新对应的简体中文文档，确保中英文内容一致。
2. 刷新中文文档头部的源文件指纹：
   ```sh
   python3 scripts/check-docs-i18n.py --update-hash <中文文件路径>
   ```
3. 运行 `python3 scripts/check-docs-i18n.py`（CI 中同样执行），检查双语文件成对完整性、指纹一致性、语言切换行、相对链接有效性以及 `docs/configuration.md` 对代码中全部 `CORRAL_*` 环境变量的覆盖情况。

## 第三方开源声明

第三方许可证汇总于 [`web/public/THIRD-PARTY-NOTICES.txt`](../../web/public/THIRD-PARTY-NOTICES.txt)，同时通过 Web 界面对外提供。每次变更 Go 或 npm 依赖后请运行 `make notices` 并提交更新后的文件。

## 发布与 CI Go 工具链

`go.mod` 指定了最低 Go 版本（`1.26.0`），而 CI 与发布工作流（`.github/workflows/ci.yml` 与 `.github/workflows/release.yml`）通过 `actions/setup-go`（`go-version: '1.27.x'`、`check-latest: true`）安装该次版本线的最新补丁版，而非锁定在 `go.mod` 的精确补丁号。发布构建在编译发布产物前会先运行 `govulncheck ./...`，检测到任何可达漏洞即失败；同时生成 `SHA256SUMS` 并通过 `actions/attest-build-provenance` 发布 SLSA 构建来源证明。
