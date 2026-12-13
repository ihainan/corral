<!-- i18n-source: docs/deployment.md sha256:0d316f96724a -->
[English](../deployment.md) | **简体中文**

# 部署指南

本文档介绍如何使用 Docker、Docker Compose 或独立二进制部署 Corral，如何配置反向代理、启用端口转发与 VS Code，以及如何准备目标主机。

## 分发方式

Corral 以单个静态二进制文件或容器镜像分发，内置 Web 界面，并将状态持久化在本地磁盘的 SQLite 数据库中。

- 容器镜像（`linux/amd64` 与 `linux/arm64`）：`ghcr.io/ihainan/corral`
- 独立 Linux 二进制文件（`amd64` 与 `arm64`，附校验和）：[GitHub Releases](https://github.com/ihainan/corral/releases)

容器镜像以用户 `corral`（uid `10001`）运行，默认设置 `CORRAL_LISTEN=0.0.0.0:8080`、`CORRAL_DATA_DIR=/data` 与 `CORRAL_CORRALD_DIR=/usr/local/share/corral/corrald`，并内置 `linux/amd64` 与 `linux/arm64` 平台的 `corrald` 主机辅助进程二进制。

## Docker

**只生成一次** 32 字节主密钥，并与数据库备份分开妥善保管（切勿覆盖已有密钥文件）：

```sh
[ -e corral.key ] && echo "corral.key already exists; reusing it" || (umask 077; docker run --rm ghcr.io/ihainan/corral genkey > corral.key)
docker run -d --name corral --stop-timeout 30 \
  -p 127.0.0.1:8080:8080 \
  -v corral-data:/data \
  -e CORRAL_PUBLIC_URL=https://ssh.example.com \
  -e CORRAL_MASTER_KEY="$(cat corral.key)" \
  -e CORRAL_TRUSTED_PROXIES=172.17.0.1/32 \
  ghcr.io/ihainan/corral
docker logs corral
```

请按实际部署方式将 `CORRAL_TRUSTED_PROXIES` 调整为 Corral 实际看到的反向代理来源 IP（详见下文[反向代理](#反向代理)）。首次启动时，Corral 会在日志中打印一次性初始化链接（`/setup#<token>`，重启前有效；若完成前重启了服务，请从最新日志复制新链接）。打开该链接创建首个管理员账户，之后可在**用户**页面通过邀请链接或直接创建账户的方式添加其他用户。

请传入 `--stop-timeout 30`，为容器在停止前预留排空请求并记录已打开会话的时间。

## Docker Compose

在 `compose.yaml` 同级目录**只生成一次**包含主密钥的 `.env` 文件（切勿覆盖已有 `.env`）：

```sh
if [ -e .env ]; then echo ".env already exists; keep your existing CORRAL_MASTER_KEY" >&2; else (umask 077; echo "CORRAL_MASTER_KEY=$(docker run --rm ghcr.io/ihainan/corral genkey)" > .env); fi
```

`compose.yaml` 示例：

```yaml
services:
  corral:
    image: ghcr.io/ihainan/corral:${IMAGE_TAG:-latest}
    restart: unless-stopped
    stop_grace_period: 30s  # 预留记录已打开会话的时间，以便重启后自动恢复
    ports: ["127.0.0.1:8080:8080"]
    environment:
      CORRAL_PUBLIC_URL: https://ssh.example.com
      CORRAL_MASTER_KEY: ${CORRAL_MASTER_KEY:?}
      # 仅信任反向代理的精确 IP（宿主机代理经由 -p 127.0.0.1:8080:8080 转发到桥接容器时，
      # 应填写 Docker 网桥网关 IP 如 172.17.0.1/32；仅宿主机原生运行或 host 网络模式才用 127.0.0.1/32）
      # 或仅由 Corral 与反向代理共用的小型专用子网。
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
docker compose logs corral
```

如需可控、可复现的升级，请在 `.env` 中固定 `IMAGE_TAG`（或直接把 `${IMAGE_TAG:-latest}` 替换为 `ghcr.io/ihainan/corral:<version>`，标签取自 [GitHub Releases](https://github.com/ihainan/corral/releases) 对应版本号并去掉前缀 `v`，例如发布 `vX.Y.Z` 对应镜像标签 `X.Y.Z`）。

若使用宿主机目录绑定挂载（`./data:/data`）替代命名卷，请以 `0700` 权限创建目录并授予 uid `10001` 写入权限：

```sh
mkdir -m 0700 data && sudo chown 10001 data
```

容器镜像默认以 `0700` 创建 `/data`，且 `corral serve` 在启动时若发现数据目录（`0700`）或 SQLite 数据库/备份文件（`0600`）权限过宽，会自动收紧权限并记录警告日志。

## 构建容器镜像

`Dockerfile` 在构建宿主机上直接交叉编译前端、`corral` 及两个架构的 `corrald`，无需模拟仿真。构建时须提供正整数 `RELEASE` 参数（通常为提交时间戳）：

```sh
docker build \
  --build-arg VERSION="$(git describe --tags --always --dirty)" \
  --build-arg RELEASE="$(git log -1 --format=%ct)" \
  --build-arg COMMIT="$(git rev-parse --short=12 HEAD)" \
  -t corral .
```

如需为其他架构构建：

```sh
docker buildx build --platform linux/arm64 \
  --build-arg VERSION="$(git describe --tags --always --dirty)" \
  --build-arg RELEASE="$(git log -1 --format=%ct)" \
  --build-arg COMMIT="$(git rev-parse --short=12 HEAD)" \
  -t corral .
```

## 反向代理

请通过 HTTPS 反向代理对外提供 Corral 服务。反向代理必须满足以下条件：

- 透传 WebSocket 升级头（`Upgrade` 与 `Connection`）。
- 关闭响应缓冲，确保终端输出实时流式送达。
- 允许长连接（例如将读写超时设为 `86400s`）。
- 允许请求体大小不小于 `CORRAL_UPLOAD_MAX_MB`（默认 `100`）。
- 转发 `Host`、`X-Forwarded-For` 与 `X-Forwarded-Proto`。

可用的 Nginx 配置示例见 [`deploy/nginx.conf.example`](../../deploy/nginx.conf.example)。

请将 `CORRAL_TRUSTED_PROXIES` 设为 Corral 实际看到的反向代理来源精确 IP，或仅由 Corral 与反向代理共用的小型专用子网（例如 `172.30.0.0/29`）：

- **宿主机原生二进制（`systemd`）或 `--network host` 搭配宿主机代理**：填 `127.0.0.1/32`（经 IPv6 代理时加上 `::1/128`）。
- **桥接网络容器（`-p 127.0.0.1:8080:8080`）搭配宿主机代理**：Docker 会把来源地址转换为网桥网关 IP（默认 `bridge` 网络通常为 `172.17.0.1/32`，自定义网络可通过 `docker network inspect <network>` 查看网关地址），**不是** `127.0.0.1/32`。
- **反向代理也在容器中运行**：把两个容器放进同一个小型专用 Docker 网络（如 `172.30.0.0/29`），信任该子网或反向代理容器的固定 IP。

- **切勿信任宽网段**（例如 `172.16.0.0/12` 或整个企业内网）：任何位于受信任代理网段内的客户端都可以伪造 `X-Forwarded-For` 请求头，从而绕过按 IP 统计的登录限流并在审计日志中伪造来源地址。若 `CORRAL_TRUSTED_PROXIES` 包含宽于 `/24`（IPv4）或 `/64`（IPv6）的前缀，Corral 会在启动时记录警告。
- **在反向代理后不要留空 `CORRAL_TRUSTED_PROXIES`**：未配置时 Corral 会忽略 `X-Forwarded-For`，将所有请求都记为代理 IP，导致审计日志仅显示代理地址且所有用户共用同一个按 IP 登录限流桶（单个客户端即可触发全站限流）。当 `CORRAL_PUBLIC_URL` 使用 `https://` 而 `CORRAL_TRUSTED_PROXIES` 为空时，Corral 也会在启动日志中输出警告。

## 多域名

如需同时通过多个域名访问同一个 Corral 实例（例如同时提供内网域名与外网域名），可将附加域名填入 `CORRAL_EXTRA_URLS`：

- 每个附加 URL 必须与 `CORRAL_PUBLIC_URL` 使用相同协议（`https://` 或 `http://`）。
- 非 ASCII 域名必须写作 Punycode（`xn--`）形式。
- 附加 URL 不得落在 `CORRAL_FORWARD_DOMAIN` 之下。
- 各域名拥有独立的登录 Cookie。邀请链接沿用创建时所在域名；端口转发与 VS Code 始终归属于 `CORRAL_PUBLIC_URL` 一侧。

## 端口转发与 VS Code

HTTP 端口转发与浏览器端 VS Code（`code-server`）通过 `CORRAL_FORWARD_DOMAIN` 的子域名提供服务：

- 端口转发：`<port>-<id>.<domain>`
- VS Code：`code-<id>.<domain>`

启用步骤：

1. 将泛域名 DNS 记录（`*.<domain>`）与泛域名 TLS 证书配置到反向代理。
2. 将该泛域名流量与主站一同路由至 Corral。
3. 设置 `CORRAL_FORWARD_DOMAIN`（除仅限回环地址的本地开发外，要求 `CORRAL_PUBLIC_URL` 为 `https://`）。

访问转发子域名的每次请求都会校验当前登录用户。由于主站在 HTTPS 下使用 `__Host-` Cookie，同级子域名上运行的被转发应用无法读取或篡改主站的登录会话 Cookie。

### 离线或内网隔离环境的 VS Code 安装

默认情况下，用户首次在目标主机上打开 VS Code 时，目标主机会从 GitHub Releases 下载 `code-server` 并在解压前校验其 SHA-256 摘要；界面为中文时还会从 [Open VSX](https://open-vsx.org) 下载中文语言包并校验其固定摘要。

对于无法访问互联网的目标主机，可将发布包预先放入网关上的指定目录并设置 `CORRAL_CODE_SERVER_DIR`：

- `code-server-<version>-linux-amd64.tar.gz` 与/或 `code-server-<version>-linux-arm64.tar.gz`（版本与 `CORRAL_CODE_SERVER_VERSION` 一致，默认 `4.138.0`）
- 可选：`MS-CEINTL.vscode-language-pack-zh-hans-1.131.0.vsix`（用于中文界面支持）

网关会先校验摘要，再通过 SSH 将文件上传到目标主机。

## 目标主机

基础使用场景下，目标主机无需预先安装任何软件：

- **终端复用器（`tmux` 或 `herdr`）**：当目标主机已安装 [tmux](https://github.com/tmux/tmux) 或 [herdr](https://herdr.dev) 时，打开主机会列出已有会话（包括已停止的 `herdr` 会话，打开时会自动重启）并提供新建入口。运行在 `tmux` 或 `herdr` 内的会话在网关重启后依然存活，也可在主机本地接入。两者均未安装时则打开普通登录 shell。用户还可从网关一键安装 `herdr`，无需 root 权限或主机联网；详见[一键安装 `herdr`](herdr-install.md)。
- **SFTP 子系统**：文件浏览器与图片/文件上传依赖 OpenSSH 的 SFTP 子系统（标准 OpenSSH 默认启用）。
- **智能体工作台**：读取编程智能体对话与进程元数据要求目标主机为带 `/proc` 的 Linux 系统。
- **可选主机辅助进程（`corrald`）**：用户可按主机自愿授权，在自己的系统账户下（`~/.local/lib/corral/`）安装 `corrald`。它通过现有 SSH 连接转发的本地 Unix 域套接字提供智能体状态推送与对话读取，降低 SSH 会话通道占用并实现状态实时更新。它不需要 root 权限、不监听网络端口、不发起出站连接，并在无网关连接满 10 分钟后自动退出。管理员可通过 `CORRAL_CORRALD_DISABLED=on` 全局禁用。

## 重启与会话恢复

网关停止时其持有的终端连接会断开，而目标主机上的 `tmux` 与 `herdr` 会话仍继续运行。除非设置了 `CORRAL_RESTORE_SESSIONS=off`，否则 Corral 启动时会自动重连满足以下全部条件的会话：

- 关闭前最近 1 小时内处于打开状态。
- 所属用户当前仍持有有效的浏览器登录状态。
- 使用已保存的凭据与已固定的主机密钥（每次输入密码的主机绝不会自动恢复）。
- 目标主机上仍存在该会话（恢复过程中绝不会新建复用器会话）。

每次恢复尝试都会以 `session.restore` 记录至审计日志。请为进程预留足够的停止宽限时间（`--stop-timeout 30` 或 `stop_grace_period: 30s`），确保退出前完整落盘活跃会话记录。

## 智能体订阅与共享主机

个人 AI 订阅（如 Claude Pro/Max、ChatGPT/Codex 或 Google AI）仅限个人使用。面向团队部署 Corral 时：

- 请为每位成员在目标主机上分配独立的 Linux 系统账户，或确保每位成员使用各自的 CLI 登录身份。
- 在共享主机或团队协作场景中，请使用团队/企业套餐或 API 密钥，切勿多人共用同一份个人订阅登录态。
- Corral 不会读取、提取或转发模型提供商的登录令牌或 OAuth 凭据。

## 独立发布压缩包

每个独立 Linux 发布包（`corral-<version>-linux-<arch>.tar.gz`）解压后包含单一目录，内含 `corral`、`corrald/`（`linux-amd64/corrald`、`linux-arm64/corrald`、`manifest.json`）、`herdr/`（`<os>-<arch>/herdr`、`version.json`）以及文档（`LICENSE`、`README.md`、`CHANGELOG.md`、`CHANGELOG.zh-CN.md`、`THIRD-PARTY-NOTICES.txt`）。当未设置 `CORRAL_CORRALD_DIR` 与 `CORRAL_HERDR_DIR` 时，`corral` 会先在可执行文件同级目录查找 `corrald/` 与 `herdr/`，找不到时再回退至 `/usr/local/share/corral/`。

## 备份与升级

在网关运行期间创建一致的 SQLite 在线备份：

```sh
CORRAL_DATA_DIR=/path/to/data corral backup /path/to/corral-backup.db
```

`corral backup` 底层调用 SQLite 的在线 `VACUUM INTO`，且拒绝覆盖已存在的目标文件。该备份**不包含**主密钥：请将 `CORRAL_MASTER_KEY`（或 `CORRAL_MASTER_KEY_FILE` 指向的文件，密钥轮换期间还包括 `CORRAL_MASTER_KEY_PREVIOUS` / `CORRAL_MASTER_KEY_PREVIOUS_FILE`）与数据库备份分开保存。

自 v0.3.0 起，Corral 在以写模式打开数据库前会检查 `schema_migrations`，若检测到数据库由更新版本的 Corral 创建或迁移则会拒绝启动（更早版本未执行此检查）。升级前务必先做好备份，以便需要回退时能够干净恢复。
