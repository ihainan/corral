<!-- i18n-source: docs/development.md sha256:2c91795d83a6 -->
[English](../development.md) | **简体中文**

# 开发指南

本文档介绍本地开发环境搭建、二进制文件与容器镜像构建，以及 Corral 测试与验证套件的运行方法。

提交 Pull Request 前请先阅读 [CONTRIBUTING.md](../../CONTRIBUTING.md)，版本历史请参阅 [CHANGELOG.zh-CN.md](../../CHANGELOG.zh-CN.md)。

## 前置条件

- Go（版本见 [`go.mod`](../../go.mod)）
- Node.js 24 并启用 `corepack`（`pnpm` 版本固定在 [`web/package.json`](../../web/package.json) 中）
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

品牌矢量源文件位于 `docs/brand/`，应用与 PWA 图标位于 `web/public/icons/`。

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

## 智能体画面识别规则与共享样例集

Corral 在多个模块中解析 Claude Code、Codex、Antigravity CLI 与 Devin 的终端画面：前端（`web/src/terminal/askScreen.ts`、`menu.ts`、`noticeDialog.ts`）、Go 解析器（`internal/convo/prompt_semantic.go`、`menu_enter.go`、`ask_bounds.go`）、网关稳态摘要的 Go 与 POSIX `awk` 两条路径（`internal/web/convo_panel.go`）、`corrald`（`internal/corrald/agent/screen_helpers.go`）以及等待通知解析（`internal/web/notify_text.go`）。

### 识别原则：装饰从宽、内容从严

前后端共用同一套装饰行判定——前端位于 [`web/src/terminal/screenDecor.ts`](../../web/src/terminal/screenDecor.ts)，Go 位于 [`internal/convo/screen_decor.go`](../../internal/convo/screen_decor.go)（`steadyAwk` 通过共享样例集保持一致）：

- **装饰行**（出现在标题之前或菜单之后不再导致整页拒绝）：空行；纯横线（`─━╌┄┈▔` 等，≥ 8 个字符）；两端是横线、中间嵌任意文字（如会话名或标题）的边框（排除含 `❯` 或 `✂` 的行）；盒线（`│╭╮╰╯┌┐└┘├┤` 与带角落的标题边框）；滚动提示（`↑ N more line(s)` / `↓ N more line(s)`，前端、Go 与 POSIX `awk` 统一将不换行空格 `U+00A0` 视作空白）；已知按键提示行（三套实现统一支持最多折成 3 行的按键提示拼接）；以及已知的 Claude Code 底部状态栏/模式栏（如 `⏵⏵ auto mode on · …` 与 `│ Ctx …`）。
- **审批标题边界仅认未缩进纯实线**：工具权限提示的标题边界扫描（`web/src/terminal/menu.ts` 的 `promptBlock` 与 `internal/convo/prompt_semantic.go` 的 `findPromptHeaderStart`）仅以未缩进的纯实线（`─━▔`，排除虚线 `╌┄┈`、带标题横线与缩进行）作为边界，以免命令/diff 分隔虚线或 heredoc 正文里包含横线与 `Bash command` 字样时截断展示或核对的完整命令。
- **内容判定不放松**：问题行、确认页问答对、选项编号与文字必须完整解析；选项编号必须连续且有且仅有一个光标；画面中出现两组带光标的编号选项（例如提问正文引用了旧菜单）时，所有解析实现统一拒绝并转回实时终端；`Review your answers` 与菜单之间出现横线仍判定为旧确认页残留并拒绝；发送按键前核对选项文字的保护保持不变；既不是装饰行也不能解析为有效内容的行仍判定为认不出，绝不静默忽略未知行。

### 共享样例集与变体生成器

共享样例集位于仓库根目录 [`testdata/screens/`](../../testdata/screens/)：

- 手工样例存放在 `testdata/screens/<名字>.txt`（终端文本）与 `testdata/screens/<名字>.json`（预期结论：`kind`、`answers`、`question`、`prompt_head`、`prompt_body`、`tabs`、`options`、`cursor`、`notice`、`notify_kind`，以及可选的显式 `skip` 与 `skip_reasons`——每个跳过的实现都必须写明原因，测试禁止静默跳过）。
- 自动生成的变体存放在 `testdata/screens/generated/`，由 [`internal/testutil/screen_gen.go`](../../internal/testutil/screen_gen.go) 确定性派生，覆盖 40 / 60 / 80 / 120 列折行（中文按 2 列宽计算）、5 种底部边框（无、纯横线、粗线 `━`、嵌中文会话名、嵌英文会话名）、短答案与跨两行答案（续行无 `→`）、有无 `│` 左侧竖线、有无 `↑ 1 more line` 以及窄屏 3 行折断按键提示变体。

添加新样例的步骤：

1. 将纯文本画面保存为 `testdata/screens/<名字>.txt`，预期结论保存为 `testdata/screens/<名字>.json`。
2. 若某个实现按设计不负责该类画面，在 `"skip"` 中显式声明并在 `"skip_reasons"` 中写明原因。
3. 若修改了 `internal/testutil/screen_gen.go` 中的生成器，请重新生成并校验同步：
   ```sh
   go test ./internal/testutil -run TestGeneratedScreenFixturesSync -update-screen-fixtures
   go test ./internal/testutil -run TestGeneratedScreenFixturesSync
   ```
4. 运行前端与后端的共享样例及跨实现一致性测试：
   ```sh
   node web/scripts/test-screen-fixtures.mjs
   go test ./internal/convo ./internal/web ./internal/corrald/agent -run TestScreenFixtures
   ```

## 文档与翻译

面向用户的文档以英文为源文件（`README.md`、`CHANGELOG.md` 与 `docs/*.md`，不含 `docs/internal/`），并同步维护对应的简体中文版本（`README.zh-CN.md`、`CHANGELOG.zh-CN.md` 与 `docs/zh-CN/<同名>.md`）。每个中文文档的首行均以 `i18n-source` 注释记录对应英文源文件内容的 SHA-256 摘要前 12 位十六进制字符。

每次面向用户的改动都必须同时将更新日志条目写入 `CHANGELOG.md` 与 `CHANGELOG.zh-CN.md`（并更新 `CHANGELOG.zh-CN.md` 头部指纹）。

每次修改英文文档（含 `CHANGELOG.md`）时，请按以下步骤同步：

1. 同步更新对应的简体中文文档，确保中英文内容一致。
2. 刷新中文文档头部的源文件指纹：
   ```sh
   python3 scripts/check-docs-i18n.py --update-hash <中文文件路径>
   ```
3. 运行 `python3 scripts/check-docs-i18n.py`（CI 与 `make precheck` 中同样执行），检查双语文件成对完整性、指纹一致性、语言切换行、相对链接有效性以及 `docs/configuration.md` 对代码中全部 `CORRAL_*` 环境变量的覆盖情况。

## 第三方开源声明

第三方许可证汇总于 [`web/public/THIRD-PARTY-NOTICES.txt`](../../web/public/THIRD-PARTY-NOTICES.txt)，同时通过 Web 界面对外提供。每次变更 Go 或 npm 依赖后请运行 `make notices` 并提交更新后的文件。

## 发布与 CI Go 工具链

`go.mod` 指定了最低 Go 版本（`1.26.0`），而 CI 与发布工作流（`.github/workflows/ci.yml` 与 `.github/workflows/release.yml`）通过 `actions/setup-go`（`go-version: '1.27.x'`、`check-latest: true`）安装该次版本线的最新补丁版，而非锁定在 `go.mod` 的精确补丁号。发布构建在编译发布产物前会先运行 `govulncheck ./...`，检测到任何可达漏洞即失败；同时生成 `SHA256SUMS` 并通过 `actions/attest-build-provenance` 发布 SLSA 构建来源证明。

在 `.github/workflows/ci.yml` 中，`internal/web` 包的常规 Go 测试与 `-race` 竞态测试各拆分为 4 个并行分片作业（`test-web-0` 至 `test-web-3` 以及 `race-web-0` 至 `race-web-3`，由 `scripts/ci-web-shard.sh` 驱动），其余 Go 包及非 `internal/web` 检查由 `test-rest`（`make check-rest`）和 `race-rest`（`scripts/ci-go-rest.sh`）执行，与 `lint`、`vulncheck` 并行运行。汇总作业保持必需状态检查名称（`test`、`race`、`vulncheck`）不变，任一依赖作业未成功即失败，并核对每组 4 个分片枚举出的测试清单 SHA-256 摘要一致。本地开发仍按原有方式使用 `make check`、`make test` 与 `make race`。
