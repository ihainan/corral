<!-- i18n-source: README.md sha256:84a704dc4e26 -->
<p align="center">
  <img src="web/public/icons/icon.svg" width="88" height="88" alt="Corral 徽标：蓝色方块上的终端提示符">
</p>

<h1 align="center">Corral</h1>

<div align="center">

[English](README.md) | **简体中文**

</div>

<p align="center">
  <a href="https://github.com/ihainan/corral/actions/workflows/ci.yml"><img src="https://github.com/ihainan/corral/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/ihainan/corral/releases"><img src="https://img.shields.io/github/v/release/ihainan/corral?sort=semver" alt="最新版本"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/ihainan/corral" alt="许可证"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/ihainan/corral" alt="Go 版本"></a>
  <a href="https://github.com/ihainan/corral/pkgs/container/corral"><img src="https://img.shields.io/badge/ghcr.io-ihainan%2Fcorral-blue?logo=docker" alt="容器镜像"></a>
</p>

<p align="center">
  自托管 SSH 网关与编程智能体工作台，用于在自有服务器上运行 Claude Code、Codex、OpenCode、Antigravity CLI、Devin CLI 与 Pi（只读）——支持通过桌面端、平板或手机浏览器监控、回复并继续会话。
</p>

<p align="center">
  <a href="#概述">概述</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#配置">配置</a> ·
  <a href="#文档">文档</a> ·
  <a href="#安全">安全</a>
</p>

<p align="center">
  <img src="docs/screenshots/agents-desktop.png" width="860" alt="Corral 桌面端浅色模式智能体页面：智能体按等你处理、工作中与其他分组，主智能体下方嵌套两个子智能体；主智能体对话已打开，显示折叠的工具调用、变更文件摘要、运行中的后台命令、任务列表与输入框">
</p>

## 概述

Corral 在你控制的网关上保持持久化 SSH 连接，同时向浏览器提供智能体工作台与完整终端。合上笔记本电脑、锁屏手机或切换设备后，会话仍会在目标主机上继续运行，再次打开即可无缝衔接。

### 智能体工作台

- **实时智能体列表与树状视图（`herdr` 与 `tmux`）**——汇总 Linux 主机上已打开的 `herdr` 与 `tmux` 会话各窗格中运行的智能体（支持 Claude Code、Codex、OpenCode、Antigravity CLI、Devin CLI 与只读 Pi），支持「等你处理」优先分组、置顶、筛选、父子子智能体嵌套（`herdr`）以及后台命令追踪。对于 `tmux`，仅扫描当前已在 Corral 中打开的会话，未检测到智能体的已打开会话显示在**其他**分组下；详见[主机要求与能力](docs/zh-CN/hosts.md)。
- **结构化对话**——通过 SSH（或可选的 `corrald` 辅助进程）读取各智能体的原生会话日志，按轮次渲染格式化回复、折叠工具调用、单轮文件变更摘要与内联差异、轮次导航、对话内搜索以及 Markdown 导出；支持多智能体标签页及左右/上下分屏视图。
- **不抢占终端焦点的直接交互**——直接向目标 `herdr` 或 `tmux` 窗格发送提示词、向勾选的多个智能体群发同一条消息（勾选时标明离线、只读、等待回答或看不到输入框等不可接收原因并禁止勾选，发送后逐项展示已发送/已排队/被拒绝及原因）、排队发送消息（「打断并发送」）、中断正在运行的轮次，或在对话中直接回答权限审批与提问卡片，不影响其他终端标签页当前显示的内容。由 Corral 启动、且主机上的 `corrald` 已更新的 Claude Code，其主智能体与子智能体的提问和审批均以结构化数据送达、原路返回，不依赖读取屏幕或模拟按键；主智能体的终端对话框照常可用（以先作答一方为准），子智能体请求则会在网页等待可配置的时长后转到终端处理（详见[运维](docs/zh-CN/operations.md)）。
- **输入框、语音输入与智能体操作**——支持 `@` 文件补全、`/` 命令补全与 `$` 技能补全；支持附加图片、PDF 或文本文件；支持可配置的服务端语音识别听写（`CORRAL_SPEECH_*` 或个人设置）；支持切换模型、推理强度与权限模式；支持追问旁白问题（Claude Code 的 `/btw`）；支持从浏览器分叉或回溯对话，以及新建或恢复智能体（含 git worktree）。
- **会话侧栏与工作台工具**——在对话旁查看 git 分支、工作区及基准分支差异并添加逐行审阅评论（按会话、窗格与对比基准本地暂存，刷新后对应行变化时保留原代码并标记「这一行已变」，确认编辑预览后经由与输入框相同的发送路径一次回传）、Pull Request 状态、窗格进程、环境变量、任务列表、上下文用量、费用、文件与窗格终端；内置图标导航栏、命令面板（`⌘K` / `Ctrl+K`）、全局等你处理/工作中状态栏、可选的思考过程翻译或摘要（`CORRAL_AUX_LLM_*`）以及支持快捷回复的 Web Push 或 Webhook 提醒。
- **脚本接口与 `corralctl` 命令行**——签发分级个人访问令牌（`read` 只读或 `write` 读写，仅存 SHA-256 哈希，每令牌每分钟 120 次限流，支持管理员全局开关），通过 `/api/v1` 与独立命令行工具 `corralctl`（`login`、`hosts`、`sessions`、`read`、`send`、`wait`）读取自己的主机、会话与对话并向智能体发送消息；详见[脚本接口](docs/zh-CN/api.md)。

### 终端与主机

<p align="center">
  <img src="docs/screenshots/terminal-desktop.png" width="860" alt="Corral 桌面端暗色模式终端页面：一个 herdr 会话中主智能体与两个子智能体并排显示，左侧为 herdr 工作区与智能体列表，顶部为带等你处理与工作中计数的会话标签栏与录像指示器">
</p>

<p align="center">
  <img src="docs/screenshots/hosts-desktop.png" width="860" alt="Corral 桌面端主机页面：顶部为运行中的会话（其中一个包含等待审批的智能体），下方为可搜索的已保存 SSH 主机列表及其状态">
</p>

- **持久化会话**——打开主机时列出已有的 `herdr` 与 `tmux` 会话（打开已停止的 `herdr` 会话时会自动重启）、创建新会话，或回退为普通 shell。`herdr` 与 `tmux` 会话在网络断开与网关重启后仍会保留，使用已保存的凭据即可自动重连。
- **多标签终端**——支持同时保持最多 8 个连接会话，具备标签页拖拽排序、按设备独立记录标签位置、浅色/暗色主题（含 mode 2031 同步）、复制模式、OSC 52 远端剪贴板以及 PWA 快捷键。
- **文件、端口转发与 VS Code**——内置 SFTP 文件浏览器（支持文本、HTML、SVG 预览及路径插入）、拖拽或粘贴文件上传、私有或共享 HTTP 端口转发（`CORRAL_FORWARD_DOMAIN`）以及浏览器内按需运行的 VS Code（`code-server`）。
- **跳板机、一键安装 `herdr` 与可选 `corrald`**——支持带主机密钥固定的单跳跳板机、无需 root 权限与主机联网的 SHA-256 校验一键安装 `herdr`，以及经用户授权、通过 SSH 转发 Unix 套接字运行的 Linux 辅助进程（`corrald`），用于实时推送智能体状态更新并降低 SSH 会话通道占用。

### 手机与平板

<p align="center">
  <img src="docs/screenshots/phone-hosts.png" width="260" alt="手机端 Corral 主机视图：上方为带智能体状态的运行中会话卡片，下方为已保存主机列表与底部导航栏">
  <img src="docs/screenshots/phone-agents.png" width="260" alt="手机端 Corral 智能体列表：等你批准的智能体置顶显示，其后为工作中与空闲的智能体">
  <img src="docs/screenshots/phone-chat.png" width="260" alt="手机端智能体对话界面：顶部提示另有智能体等你处理，正文展示运行中的后台命令、任务列表与输入框">
</p>

<p align="center">
  <img src="docs/screenshots/phone-terminal.png" width="260" alt="手机端 Corral 终端界面：显示目录树与包含 Esc、Tab、Ctrl、Alt 及方向键的触控键栏">
  <img src="docs/screenshots/phone-reply.png" width="260" alt="手机端审批弹窗：展示待批准的命令、智能体选项按钮以及自定义回复输入框">
</p>

- **移动端优先工作台**——底部导航涵盖主机、智能体、密钥与设置，支持完整对话阅读、文件变更列表、回复面板、输入框服务端语音听写以及通知直达等你处理的智能体（在 iOS/iPadOS 上通过「添加到主屏幕」安装为 PWA 即可使用 Web Push）。
- **触控终端与手势**——支持带输入法兼容的软键盘、可自定义触控键栏（Esc、Ctrl、Alt、Tab、方向键、F1–F12、自定义宏序列、长按动作及 Ctrl 快捷面板）、双指滑动切换会话或 `herdr` 工作区、双指缩放字号以及账户同步偏好设置。

### 团队与管理

<p align="center">
  <img src="docs/screenshots/recordings.png" width="860" alt="Corral 录像页面：上方为正在录制的会话，下方按日期分组展示历史录像，列出主机、用户、开始时间、时长与大小，支持按主机、用户与时间筛选">
</p>

<p align="center">
  <img src="docs/screenshots/audit-log.png" width="860" alt="Corral 审计日志页面：展示两位用户的带时间戳记录，包含登录、新增主机、打开会话、创建账户与智能体屏幕读取等事件，支持按用户、类型与时间筛选">
</p>

- **账户、单点登录与策略**——支持邀请链接（可撤销）或直接创建账户、按用户隔离主机与 SSH 密钥、两步验证（TOTP 与恢复码）、支持基于用户组授权与管理员角色映射的 OpenID Connect 单点登录、管理员安全策略（要求开启 TOTP、禁止保存 SSH 密码）以及在线会话管理。
- **系统设置、录像与审计日志**——提供运行时**管理 → 系统设置**（可通过环境变量覆盖并锁定）、可选的 asciicast v2 会话录像（支持浏览器回放及保留天数/单文件体积上限）、只读实时旁观会话以及可筛选、可导出的审计日志。
- **订阅用量概览与中英双语界面**——跨主机追踪订阅用量（Claude Code 读取本地缓存并支持按需命令行刷新，每 15 分钟最多一次；Antigravity 按需执行 `agy -p /usage` 与 `/credits`，每台主机每 15 分钟最多一次；OpenCode 在页面打开且缓存超过 15 分钟或手动点击时按需刷新，每台主机每 5 分钟最多一次；Devin 只读重读本地缓存，每台主机每 5 分钟最多一次；Codex 被动读取日志），内置简体中文与英文界面。

## 快速开始

Corral 以单个容器镜像（`ghcr.io/ihainan/corral`，支持 `linux/amd64` 与 `linux/arm64`）或 [GitHub Releases](https://github.com/ihainan/corral/releases) 提供的独立 Linux 二进制文件运行，内置 Web 界面并使用 SQLite 持久化状态。

```sh
(umask 077; docker run --rm ghcr.io/ihainan/corral genkey > corral.key)   # 与数据库备份分开保管
docker run -d --name corral --stop-timeout 30 \
  -p 127.0.0.1:8080:8080 -v corral-data:/data \
  -e CORRAL_PUBLIC_URL=https://ssh.example.com \
  -e CORRAL_MASTER_KEY="$(cat corral.key)" \
  ghcr.io/ihainan/corral
docker logs corral   # 输出首个管理员账户的一次性初始化链接
```

`CORRAL_PUBLIC_URL` 必须与浏览器里打开的地址完全一致（协议、主机名和端口）。想先在本机试用，可以设为 `http://127.0.0.1:8080`。

使用 Docker Compose（先执行 `(umask 077; echo "CORRAL_MASTER_KEY=$(docker run --rm ghcr.io/ihainan/corral genkey)" > .env)` 生成 `.env`）：

```yaml
services:
  corral:
    image: ghcr.io/ihainan/corral:latest  # 生产环境建议固定具体版本标签
    restart: unless-stopped
    stop_grace_period: 30s
    ports: ["127.0.0.1:8080:8080"]
    environment:
      CORRAL_PUBLIC_URL: https://ssh.example.com
      CORRAL_MASTER_KEY: ${CORRAL_MASTER_KEY:?}
      # 仅信任反向代理的精确 IP（如宿主机代理使用 127.0.0.1/32）
      # 或仅由 Corral 与反向代理容器共用的小型专用子网。
      # 切勿信任 172.16.0.0/12 等宽网段，否则该网段内的客户端可伪造 X-Forwarded-For。
      CORRAL_TRUSTED_PROXIES: 172.30.0.0/29
    networks: [proxy]
    volumes:
      - corral-data:/data
networks:
  proxy:
    ipam:
      config:
        - subnet: 172.30.0.0/29
volumes:
  corral-data:
```

请将 Corral 部署在支持 WebSocket 升级且关闭响应缓冲的 HTTPS 反向代理（或 `tailscale serve`）之后（示例见 [`deploy/nginx.conf.example`](deploy/nginx.conf.example)）。关于反向代理配置、端口转发、VS Code 以及独立 `systemd` 部署，详见[部署指南](docs/zh-CN/deployment.md)与[运维指南](docs/zh-CN/operations.md)。

## 配置

启动网关仅必需 `CORRAL_PUBLIC_URL` 与 `CORRAL_MASTER_KEY`（或 `CORRAL_MASTER_KEY_FILE`）。其余部署选项——包括网络允许/拒绝列表（`CORRAL_ALLOWED_NETWORKS`）、OIDC 单点登录（`CORRAL_OIDC_*`）、端口转发域名（`CORRAL_FORWARD_DOMAIN`）、辅助模型（`CORRAL_AUX_LLM_*`）与服务端语音识别（`CORRAL_SPEECH_*`）——均可通过环境变量或**管理 → 系统设置**配置（环境变量优先级更高，并会锁定界面中的对应设置项）。

完整说明见[配置参考](docs/zh-CN/configuration.md)。

## 文档

- [部署指南](docs/zh-CN/deployment.md)——Docker、Docker Compose、反向代理、多域名、端口转发、VS Code 与会话恢复。
- [配置参考](docs/zh-CN/configuration.md)——全部 `CORRAL_*` 环境变量、默认值、校验规则与系统设置优先级。
- [运维指南](docs/zh-CN/operations.md)——备份与恢复（SQLite WAL 与主密钥）、升级与单向迁移、故障排查及非 Docker 部署（`systemd`）。
- [主机要求与能力](docs/zh-CN/hosts.md)——目标主机前提条件（`/proc`、`herdr`、`tmux`、`python3`/`sqlite3`）、`herdr` / `tmux` / 普通 shell 能力对比及不支持的场景。
- [架构说明](docs/zh-CN/architecture.md)——系统组件、浏览器 ↔ 网关 ↔ 主机数据流、Mermaid 架构图及贡献者代码导航。
- [安全说明](docs/zh-CN/security.md)——信任模型、凭据加密、网络暴露（含 Tailscale）、`corrald` 安全保障、常见问题与已知限制。
- [单点登录](docs/zh-CN/single-sign-on.md)——OpenID Connect 配置、账户关联、用户组映射、后端通道登出与 Keycloak / Google Workspace 示例。
- [一键安装 `herdr`](docs/zh-CN/herdr-install.md)——内置 `herdr` 版本、SHA-256 校验、安装路径与卸载方法。
- [脚本接口与 `corralctl`](docs/zh-CN/api.md)——个人访问令牌、`/api/v1` 接口示例、权限档位、限流、错误码与 `corralctl` 命令行用法。
- [开发指南](docs/zh-CN/development.md)——本地测试环境、构建目标与验证套件。
- [更新日志](CHANGELOG.md)（英文）——版本发布说明与变更历史。

## 安全

Corral 是自托管 SSH 网关，使用 `CORRAL_MASTER_KEY` 对存储的凭据进行信封加密（请将主密钥与数据库备份分开保存）。请尽量将网关置于私有网络或 Tailscale/WireGuard 之后，在多用户部署中通过 `CORRAL_ALLOWED_NETWORKS` 限制可访问的 SSH 目标，并在部署前审阅 [安全说明](docs/zh-CN/security.md) 中的完整威胁模型与常见问题。安全漏洞请按照 [SECURITY.md](SECURITY.md) 的说明私下报告。

## 许可证

[Apache-2.0](LICENSE)
