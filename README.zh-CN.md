<!-- i18n-source: README.md sha256:c3516f33e87c -->
<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/corral-lockup-dark.svg">
    <img src="docs/brand/corral-lockup.svg" height="80" alt="Corral">
  </picture>
</p>

<p align="center"><b>编程智能体跑在你自己的服务器上，在任何浏览器里查看并回复它们。</b></p>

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
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/hero-dark.png">
    <img src="docs/screenshots/hero-light.png" width="900" alt="Corral 在三种设备上：桌面浏览器中，智能体列表、主智能体的对话与侧栏里未提交的代码改动；iPad 上，完整终端中一个 herdr 会话分成三个智能体窗格；iPhone 上，一个智能体请求批准执行命令，选项以按钮列出">
  </picture>
</p>

Corral 是自托管的 Web 网关，面向你通过 SSH 运行的编程智能体：Claude Code、Codex、OpenCode、Antigravity CLI 与 Devin CLI，Pi 为只读。它在你掌控的服务器上保持 SSH 连接，找出终端会话里运行的智能体，并把每个智能体自己的会话日志呈现为可阅读、可回复的对话。合上笔记本，在手机上接着看同一个会话：智能体继续在主机上工作，需要你处理时 Corral 会提醒你。

目标主机只需开放 SSH。智能体工作台适用于 Linux 主机，智能体需运行在 [herdr](https://herdr.dev)（专为编程智能体设计的终端复用器，Corral 可一键安装，无需 root）或 `tmux` 中；其他主机与普通 shell 可使用终端和文件浏览。详见[主机要求与能力](docs/zh-CN/hosts.md)。

<p align="center">
  <a href="#概述">概述</a> ·
  <a href="#界面截图">界面截图</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#配置">配置</a> ·
  <a href="#文档">文档</a> ·
  <a href="#安全">安全</a>
</p>

## 概述

- **默认以智能体工作台为首页**——打开 `/` 直接进入智能体工作台（可在设置中切换回**主机**页），提供**聚焦收件箱**（按多父任务聚合待处理项并支持稍后提醒与唤醒同步）与**主机项目树**双视图，后台轻量自动发现主机上多实例 `herdr` 与 `tmux` 中的智能体（纯命令行 shell 自动分流至**终端**页），并提供标签内新建对话流程（`Alt+N` / `⌥N`，独立安装 PWA 下额外支持 `Ctrl+N` / `⌘N`），实时展示各 CLI 实际会用的模型、启动前预检与跨主机**历史对话**。
- **可读的对话**——按轮次呈现每个智能体的日志：格式化的回答、回合结束分类工具摘要、可折叠的单轮文件改动行内差异与用时分隔线、输入框上方的实时运行中状态条、底部精简剩余额度浮层、会话内搜索及 Markdown 导出。
- **无需进入终端即可回复**——发送提示词、批准命令、回答提问、排队或群发消息、停止当前轮次，以及切换模型与权限模式。
- **在对话旁审查改动**——默认收起、按需展开的右侧辅助面板，集成**改动**（本轮改动、工作区、对比基准分支三视图及行级评审意见）、**文件**（支持固定当前目录）与并排**终端**（单主控租约保护），并配有 git worktree 徽章、紧凑端口预览芯片、任务清单、上下文与费用。
- **完整的终端**——以标签页保持 `herdr` 与 `tmux` 持久会话，支持不保存主机记录的独立临时 SSH 终端（`/t`），并提供 SFTP 文件浏览、端口转发、浏览器内 VS Code 与跳板机。
- **手机与平板**——面向单手操作的审批流与原地**对话 | 终端**即时切换、独立手机端**终端**导航页、触控按键栏与手势、语音输入，以及可安装为应用并直达等待中智能体的 Web Push 提醒。
- **团队使用**——支持 OpenID Connect 单点登录与 TOTP 的账户、按用户隔离的主机与密钥、管理员策略、会话录像与审计日志。
- **脚本接入**——限定权限的个人访问令牌、`/api/v1` REST 接口与 `corralctl` 命令行。

全部功能的详细说明与截图见[功能详解](docs/zh-CN/features.md)。

## 界面截图

智能体工作台：全部智能体集中在一个列表，旁边是所选智能体的对话。

<p align="center">
  <img src="docs/screenshots/agents-desktop.png" width="900" alt="桌面端浅色模式的智能体页：左侧按需要你、运行中、空闲分组列出 11 个 Claude Code 与 Codex 智能体，主智能体下嵌套子智能体；右侧打开主智能体的对话，含折叠的工具调用、改动文件摘要、后台命令、任务清单与输入框">
</p>

终端：智能体所在的 herdr 会话，每台主机一个标签页。

<p align="center">
  <img src="docs/screenshots/terminal-desktop.png" width="900" alt="Corral 桌面端浅色模式终端页面：一个 herdr 会话中主智能体与两个子智能体并排显示，左侧为 herdr 工作区与智能体列表，顶部为四台主机的会话标签，带等你处理与工作中计数">
</p>

手机端：智能体列表、等待答复的审批请求与命令行。

<p align="center">
  <img src="docs/screenshots/phone-agents.png" width="260" alt="手机端 Corral 智能体列表：等你批准的智能体置顶显示，其后为工作中与空闲的智能体">
  <img src="docs/screenshots/phone-reply.png" width="260" alt="手机端审批弹窗：展示待批准的命令、智能体选项按钮以及自定义回复输入框">
  <img src="docs/screenshots/phone-terminal.png" width="260" alt="手机端 Corral 终端界面：服务器上的命令行显示某分支的 git 提交记录、状态与改动文件，下方为包含 Esc、Tab、Ctrl、Alt 及方向键的触控键栏">
</p>

## 快速开始

Corral 以单个容器镜像（`ghcr.io/ihainan/corral`，支持 `linux/amd64` 与 `linux/arm64`）或 [GitHub Releases](https://github.com/ihainan/corral/releases) 提供的独立 Linux 二进制文件运行，内置 Web 界面并使用 SQLite 持久化状态。

### 本机试用

主密钥**只生成一次**（与数据库备份分开保管，切勿覆盖已有密钥文件）：

```sh
[ -e corral.key ] && echo "corral.key already exists; reusing it" || (umask 077; docker run --rm ghcr.io/ihainan/corral genkey > corral.key)
docker run -d --name corral --stop-timeout 30 \
  -p 127.0.0.1:8080:8080 -v corral-data:/data \
  -e CORRAL_PUBLIC_URL=http://127.0.0.1:8080 \
  -e CORRAL_MASTER_KEY="$(cat corral.key)" \
  ghcr.io/ihainan/corral
docker logs corral   # 输出首个管理员账户的一次性初始化链接（服务重启前有效）
```

打开初始化链接并创建管理员账户（如果完成前重启了 Corral，旧链接会失效，请从最新一次 `docker logs corral` 中复制新链接）。随后可直接从工作台冷启动卡片使用 SSH 密钥登录（或输入一次密码自动安装 Corral 公钥并切换为密钥登录，亦可在策略允许时使用已保存密码；若仅需临时连接且不入库，可在 `/t` 打开独立临时 SSH 终端）。Corral 会自动发现主机上运行中的 `herdr` 与 `tmux` 智能体会话，或提示一键安装 `herdr`。

> **连接运行 Corral 的这台机器：** 回环地址（`127.0.0.1`、`localhost`）默认被拦截，而且在 Docker 容器里 `127.0.0.1` 指向容器本身而非宿主机。请填写宿主机的局域网或 Tailscale IP，或在启动容器时加上 `--add-host=host.docker.internal:host-gateway`，再将主机地址填为 `host.docker.internal`。

### 把本机试用转为正式部署

Docker Compose 会给命名卷自动加上项目名前缀（`<项目名>_corral-data`），直接切换到下方的 Compose 文件会变成一个全新的空实例。如需保留试用期间的数据和账户：

1. 停止并移除试用容器（`corral-data` 数据卷会保留）：`docker stop --time 30 corral && docker rm corral`。
2. 直接沿用已有的 `corral.key` 写入 `.env`，不要重新生成密钥：
   ```sh
   [ -e .env ] && echo ".env already exists; keep your existing CORRAL_MASTER_KEY" || (umask 077; echo "CORRAL_MASTER_KEY=$(cat corral.key)" > .env)
   ```
3. 在 `compose.yaml` 的 `volumes:` 下给 `corral-data:` 加上 `external: true`，让 Compose 复用原有的 `corral-data` 卷。
4. 将 `CORRAL_PUBLIC_URL` 改为你的 HTTPS 地址，再执行 `docker compose up -d`。

### 服务器部署

`CORRAL_PUBLIC_URL` 必须与用户在浏览器里打开的地址完全一致（协议、主机名和非默认端口，不能带路径）。在 `compose.yaml` 同级目录**只生成一次** `.env`（生产环境可在 `.env` 中设置 `IMAGE_TAG`，取值为 [GitHub Releases](https://github.com/ihainan/corral/releases) 对应版本去掉前缀 `v` 后的标签，如 `X.Y.Z`）：

```sh
if [ -e .env ]; then echo ".env already exists; keep your existing CORRAL_MASTER_KEY" >&2; else (umask 077; echo "CORRAL_MASTER_KEY=$(docker run --rm ghcr.io/ihainan/corral genkey)" > .env); fi
```

```yaml
services:
  corral:
    image: ghcr.io/ihainan/corral:${IMAGE_TAG:-latest}  # 生产环境建议在 .env 中固定 IMAGE_TAG
    restart: unless-stopped
    stop_grace_period: 30s
    ports: ["127.0.0.1:8080:8080"]
    environment:
      CORRAL_PUBLIC_URL: https://ssh.example.com
      CORRAL_MASTER_KEY: ${CORRAL_MASTER_KEY:?}
      # 仅信任反向代理的精确 IP（宿主机代理经由 -p 127.0.0.1:8080:8080 转发到桥接容器时，
      # 应填写 Docker 网桥网关 IP 如 172.17.0.1/32；仅宿主机原生运行或 host 网络模式才用 127.0.0.1/32）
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

启动服务并从日志中获取一次性初始化链接：

```sh
docker compose up -d
docker compose logs corral   # 确认出现 "corral listening" 并复制一次性初始化链接
```

请将 Corral 部署在支持 WebSocket 升级且关闭响应缓冲的 HTTPS 反向代理（或 `tailscale serve`）之后（示例见 [`deploy/nginx.conf.example`](deploy/nginx.conf.example)）。在浏览器打开日志里的初始化链接创建首个管理员账户（若完成前重启了服务，请复制最新一次启动日志里的链接），随后登录并确认能正常进入**主机**页面。关于反向代理配置、端口转发、VS Code 以及独立 `systemd` 部署，详见[部署指南](docs/zh-CN/deployment.md)与[运维指南](docs/zh-CN/operations.md)。

## 配置

启动网关仅必需 `CORRAL_PUBLIC_URL` 与 `CORRAL_MASTER_KEY`（或 `CORRAL_MASTER_KEY_FILE`）。其余配置分为「仅部署时通过环境变量配置（需重启生效）」和「可在**设置 → 系统设置**中在线调整（若同时设置了对应环境变量，则以环境变量为准并锁定界面控件）」两类：

| 类别 | 包含项示例 | 配置入口 | 是否会被环境变量锁定 |
|---|---|---|---|
| 仅部署时配置（需重启） | `CORRAL_PUBLIC_URL`、`CORRAL_EXTRA_URLS`、`CORRAL_MASTER_KEY`、`CORRAL_TRUSTED_PROXIES`、网络允许/拒绝列表（`CORRAL_ALLOWED_NETWORKS`、`CORRAL_DENIED_NETWORKS`）、OIDC 单点登录（`CORRAL_OIDC_*`）、`CORRAL_LOCAL_LOGIN`、端口转发域名（`CORRAL_FORWARD_DOMAIN`）、已退出智能体跟踪开关（`CORRAL_EXITED_AGENTS`，实验功能，默认关闭，可设为 `on` 开启） | 仅环境变量 | 始终由部署环境变量控制 |
| 运行时设置（保存即生效） | 辅助模型（`CORRAL_AUX_LLM_*`）、语音识别（`CORRAL_SPEECH_*`）、会话录像（`CORRAL_RECORDING*`）、上传与会话限制（`CORRAL_UPLOAD_MAX_MB`、`CORRAL_MAX_SESSIONS_PER_USER`、`CORRAL_SSH_MAX_SESSIONS`、`CORRAL_DETACH_TIMEOUT`）、登录超时（`CORRAL_LOGIN_IDLE_TIMEOUT`、`CORRAL_LOGIN_MAX_AGE`）、默认语言（`CORRAL_DEFAULT_LANGUAGE`）、`corrald` 开关（`CORRAL_CORRALD_DISABLED`）、Webhook 前缀（`CORRAL_WEBHOOK_PREFIXES`）、VS Code 开关（`CORRAL_CODE_SERVER`） | 环境变量或**设置 → 系统设置** | 是（设置对应环境变量会锁定界面；环境变量提供密钥时也会一并锁定对应基础地址） |
| 仅后台界面管理（存于数据库） | 个人访问令牌总开关、安全策略（强制两步验证、禁止保存主机密码） | **设置 → 系统设置** | 否 |

完整说明见[配置参考](docs/zh-CN/configuration.md)。

## 文档

- [功能详解](docs/zh-CN/features.md)——全部功能的详细说明与截图。
- [部署指南](docs/zh-CN/deployment.md)——Docker、Docker Compose、反向代理、多域名、端口转发、VS Code 与会话恢复。
- [配置参考](docs/zh-CN/configuration.md)——全部 `CORRAL_*` 环境变量、默认值、校验规则与系统设置优先级。
- [运维指南](docs/zh-CN/operations.md)——备份与恢复（SQLite WAL 与主密钥）、升级与单向迁移、故障排查及非 Docker 部署（`systemd`）。
- [主机要求与能力](docs/zh-CN/hosts.md)——目标主机前提条件（`/proc`、`herdr`、`tmux`、`python3`/`sqlite3`）、`herdr` / `tmux` / 普通 shell 能力对比、经过测试的智能体版本及不支持的场景。
- [架构说明](docs/zh-CN/architecture.md)——系统组件、浏览器 ↔ 网关 ↔ 主机数据流、Mermaid 架构图及贡献者代码导航。
- [安全说明](docs/zh-CN/security.md)——信任模型、凭据加密、网络暴露（含 Tailscale）、`corrald` 安全保障、常见问题与已知限制。
- [单点登录](docs/zh-CN/single-sign-on.md)——OpenID Connect 配置、账户关联、用户组映射、后端通道登出与 Keycloak / Google Workspace 示例。
- [一键安装 `herdr`](docs/zh-CN/herdr-install.md)——内置 `herdr` 版本、SHA-256 校验、安装路径与卸载方法。
- [脚本接口与 `corralctl`](docs/zh-CN/api.md)——个人访问令牌、`/api/v1` 接口示例、权限档位、限流、错误码与 `corralctl` 命令行用法。
- [开发指南](docs/zh-CN/development.md)——本地测试环境、构建目标与验证套件。
- [更新日志](CHANGELOG.zh-CN.md)——版本发布说明与变更历史。

## 安全

Corral 是自托管 SSH 网关，使用 `CORRAL_MASTER_KEY` 对存储的凭据进行信封加密（请将主密钥与数据库备份分开保存）。请尽量将网关置于私有网络或 Tailscale/WireGuard 之后，在多用户部署中通过 `CORRAL_ALLOWED_NETWORKS` 限制可访问的 SSH 目标，并在部署前审阅 [安全说明](docs/zh-CN/security.md) 中的完整威胁模型与常见问题。安全漏洞请按照 [SECURITY.md](SECURITY.md) 的说明私下报告。

## 许可证

[Apache-2.0](LICENSE)
