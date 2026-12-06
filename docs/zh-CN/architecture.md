<!-- i18n-source: docs/architecture.md sha256:e238081f6b49 -->
[English](../architecture.md) | **简体中文**

# 架构说明

本文档面向运维人员与贡献者，介绍 Corral 的运行时组件、数据流、信任边界与代码仓库结构。

## 系统组件

Corral 以单个内置 Web 应用的 Go 服务端二进制（`corral`）运行。另提供可选的按主机部署的辅助进程二进制（`corrald`），可安装于 Linux 目标主机的用户自有账户下。

```mermaid
flowchart LR
    Browser["浏览器 / PWA<br/>(React + xterm.js)"]
    Proxy["HTTPS 反向代理<br/>(TLS + WebSocket)"]

    subgraph Gateway["Corral 网关（Go 二进制）"]
        Web["HTTP / WebSocket API<br/>(internal/web + 内嵌前端)"]
        Auth["认证与 OIDC<br/>(internal/auth)"]
        Terms["会话管理<br/>(internal/term + internal/record)"]
        SSH["SSH 与 SFTP 层<br/>(internal/sshx + internal/netguard)"]
        Convo["智能体发现与解析<br/>(internal/convo + internal/herdr)"]
        Notify["Web Push 与 Webhook<br/>(internal/notify)"]
        Aux["辅助模型与语音识别<br/>(internal/speech + aux_llm)"]
        Store["SQLite WAL 与密钥库<br/>(internal/store + internal/vault)"]
    end

    subgraph Host["目标主机（SSH）"]
        SSHD["OpenSSH sshd"]
        Mux["herdr / tmux / 登录 shell"]
        Agents["编程智能体与日志<br/>(/proc、JSONL、SQLite)"]
        Corrald["可选 corrald<br/>(Unix 套接字)"]
        CodeSrv["可选 code-server"]
    end

    External["外部服务<br/>(推送中继、Webhook、OIDC、<br/>辅助模型、语音识别 API)"]

    Browser <-->|"HTTPS + WSS"| Proxy
    Proxy <-->|"HTTP/1.1 + WS"| Web
    Web --> Auth
    Web --> Terms
    Web --> Convo
    Web --> Aux
    Web --> Store
    Terms --> SSH
    Convo --> SSH
    Terms --> Notify
    Convo --> Notify
    SSH <-->|"SSH（PTY、exec、SFTP、<br/>direct-tcpip、streamlocal）"| SSHD
    SSHD <--> Mux
    Mux <--> Agents
    SSHD <-->|"direct-streamlocal"| Corrald
    Corrald --> Agents
    SSHD <-->|"direct-tcpip"| CodeSrv
    Notify --> External
    Auth --> External
    Aux --> External
```

- **Go 网关（`cmd/corral`、`internal/web`）**：单二进制 HTTP/WebSocket 服务端，托管内嵌 Web 界面及 JSON/WebSocket API，负责身份认证、同源校验、速率限制、审计日志、实时终端复用、智能体工作台 API、文件传输、HTTP 端口转发与系统管理。
- **内嵌 Web 前端（`web/`）**：基于 React 19 与 TypeScript 的单页应用，经 Vite 打包并通过 `go:embed`（`web/embed.go`）嵌入 Go 二进制。终端渲染使用 `@xterm/xterm`（含 WebGL、fit、unicode11 与 web-links 插件），并借助 Service Worker（`web/public/sw.js`）实现 PWA 安装与 Web Push 推送处理。
- **SSH 与网络防护层（`internal/sshx`、`internal/netguard`、`internal/sftplite`）**：基于 `golang.org/x/crypto/ssh` 发起出站 SSH 连接，支持单跳跳板机、严格主机密钥固定（首次信任 TOFU 加显式轮换确认）、单次 DNS 解析后依据 `CORRAL_ALLOWED_NETWORKS` / `CORRAL_DENIED_NETWORKS` 校验 IP，以及单连接 `"session"` 通道配额控制（`CORRAL_SSH_MAX_SESSIONS`，默认 `9`），防止触及 OpenSSH `MaxSessions` 上限。
- **终端会话与复用器（`internal/term`、`internal/herdr`、`internal/record`）**：在网关侧保持持久化 SSH PTY 会话，避免浏览器断连导致会话中断；为每个会话维护 2 MiB 输出环形缓冲区与终端模式回放状态（`internal/term/modes.go`），确保浏览器重连后画面准确衔接。集成 `tmux`（通过 `tmux -u` 访问默认套接字）与 `herdr`（通过 OpenSSH `direct-streamlocal@openssh.com` 转发 `herdr` 的 Unix 控制套接字），并可选将终端输出录制为 gzip 压缩的 asciicast v2 文件（`internal/record`）。
- **智能体发现与对话解析（`internal/convo`、`internal/web/conversation.go`、`internal/web/convo_*.go`）**：在 Linux 主机上结合 `/proc` 与窗格元数据定位编程智能体进程，读取其原生会话日志（Claude Code、Codex、Antigravity 与 Pi 通过 SFTP/exec 读取 JSONL 文件；OpenCode、Devin 及元数据查询采用只读 `python3` + `sqlite3`），并将轮次、工具调用、差异、权限卡片、子智能体树与后台任务统一归一化为标准对话模型。
- **可选主机辅助进程（`cmd/corrald`、`internal/corrald/`）**：经用户授权、以非特权方式安装于 Linux 主机 `~/.local/lib/corral/` 下的 Go 守护进程。仅监听归属该用户的 Unix 域套接字（`~/.local/state/corral/corrald/<machine-id>/corrald.sock`），并通过现有 SSH 连接转发。提供结构化的强类型操作（进程/智能体发现、日志增量读取、`herdr` 事件流、窗格截屏与受控输入发送），不执行任意 shell 命令，从而降低 SSH 会话通道占用并实现状态实时更新；无网关连接满 10 分钟后自动退出。
- **通知与 Webhook（`internal/notify`、`internal/web/notify*.go`）**：在服务端检测智能体等你处理、出错停下、已完成以及终端响铃/OSC 事件，向已注册浏览器端点投递 RFC 8291 加密的 Web Push 消息（VAPID 密钥存储于 SQLite），并向符合 `CORRAL_WEBHOOK_PREFIXES` 规则的端点发送可选 HTTP Webhook。
- **持久化与密钥库（`internal/store`、`internal/vault`）**：基于纯 Go SQLite（`modernc.org/sqlite`）的 WAL 模式数据库（`CORRAL_DATA_DIR/corral.db`），内置只进不退的 SQL 迁移脚本（`internal/store/migrations/`）。敏感记录（SSH 凭据、TOTP 密钥、用户/组织辅助模型与语音识别 API 密钥）由 `internal/vault` 使用独立 AES-256-GCM 数据密钥进行信封加密，再由 `CORRAL_MASTER_KEY` 封装保护。
- **辅助服务（`internal/speech`、`internal/web/aux_llm.go`、`internal/codeserver`）**：支持可选的服务端语音识别代理（`CORRAL_SPEECH_*`）、面向思考过程翻译与摘要的组织/个人辅助模型调用（`CORRAL_AUX_LLM_*`），以及基于 SSH 端口转发的按需 `code-server` 安装与反向代理（`CORRAL_FORWARD_DOMAIN`）。

## 数据流

### 浏览器 ↔ 网关

- **REST API（`/api/*`）**：通过 `HttpOnly`、`SameSite=Lax` 会话 Cookie 鉴权（HTTPS 下使用 `__Host-` 前缀）。所有修改状态的请求与 WebSocket 升级均对照 `CORRAL_PUBLIC_URL` 与 `CORRAL_EXTRA_URLS` 执行 `Origin` 校验。已登录用户与仅管理员可访问的接口在响应中携带 `X-Corral-Version` 头，已打开的页面（包括 `/agents`）据此发现网关已升级，无需等待页面切回前台或终端 WebSocket 重连；随后出现的刷新提示会一直显示，直到用户刷新或关闭。
- **终端 WebSocket（`/api/sessions/{id}/ws` 与窗格 WebSocket）**：以单调递增的字节偏移量传输原始 PTY 输出块（重连时可从 2 MiB 环形缓冲区无损续传），并承载键盘输入、终端窗口尺寸变更以及带外 `herdr` 元数据。
- **实时事件 WebSocket（`/api/events/ws`）**：向工作台界面实时推送会话与智能体状态变更。
- **转发子域名（`<port>-<id>.<domain>`、`code-<id>.<domain>`）**：每次请求均校验当前登录的 Corral 用户，并通过 SSH `direct-tcpip` 通道代理至目标主机。

### 网关 ↔ 目标主机

- **每个终端会话对应一条 SSH 传输连接**：网关先经由 `internal/netguard` 校验所有解析出的 IP 地址，随后直接连接或经单跳跳板机连接目标主机。
- **复用的 SSH 通道**：
  - **PTY `"session"` 通道**：用于交互式 shell、`tmux -u attach-session`/`new-session` 或 `herdr` 接入。
  - **短生命周期 `"session"` exec / SFTP 通道**：用于主机能力探测、会话列表查询、文件浏览器操作、git/进程检查以及回退模式下的智能体日志读取（受 `CORRAL_SSH_MAX_SESSIONS` 限流）。
  - **Unix 套接字转发（`direct-streamlocal@openssh.com`）**：连接 `herdr` 控制套接字及已启用时的 `corrald` Unix 套接字，不消耗 OpenSSH `MaxSessions` 名额。
  - **TCP 端口转发（`direct-tcpip`）**：将 HTTP 流量转发至目标主机本地服务与 `code-server`。

## 信任边界

Corral 定位为**自托管特权 SSH 网关**，而非端到端加密中继：

- 网关在内存中持有 `CORRAL_MASTER_KEY`，用于在建立主机连接时解密已保存的 SSH 凭据，并处理明文终端数据流、智能体日志、上传文件及可选会话录像。
- 各 Corral 用户的主机、凭据与智能体对话在数据库中按 `owner_id` 严格隔离（由 `internal/store` 查询强制约束）。
- 网关严格以用户配置的 SSH 账户身份访问目标主机；`corrald` 在同一 Linux 账户下非特权运行，并受签名/哈希校验的能力清单约束。

完整威胁模型、加密细节、网络出站控制、`corrald` 安全保障与已知限制见[安全说明](security.md)。

## 代码仓库导航

| 路径 | 职责 |
|---|---|
| `cmd/corral/` | 网关 CLI 入口（`serve`、`genkey`、`rekey`、`version`）、启动生命周期、优雅退出与服务锁（`corral.lock`）。 |
| `cmd/corrald/` | 主机辅助进程二进制入口（`corrald`）。 |
| `internal/config/` | 环境变量加载、校验、默认值及用于锁定管理界面的 `EnvSet` 跟踪。 |
| `internal/store/` | SQLite WAL 持久化层、按所有者隔离的查询、`rekey.go` 密文枚举以及单向 SQL 迁移（`migrations/`）。 |
| `internal/vault/` | AES-256-GCM 信封加密、`key_id` 派生、多密钥解密以及主密钥轮换重封装。 |
| `internal/auth/` | Argon2id 密码哈希、登录会话生命周期、TOTP/恢复码以及 OIDC 依赖方实现（`oidc.go`）。 |
| `internal/netguard/` | 单次 DNS 解析与 CIDR 允许/拒绝策略校验（含 IPv4-in-IPv6 嵌入地址检查与始终拒绝的元数据网段）。 |
| `internal/sshx/` | SSH 拨号、主机密钥校验、单跳跳板机、命令执行以及每连接会话通道配额管理（`session_quota.go`）。 |
| `internal/sftplite/` | 用于文件浏览、上传与远端日志读取的轻量 SFTP 客户端。 |
| `internal/term/` | 活跃终端会话管理、2 MiB 输出环形缓冲、查看者/旁观者扇出、终端模式跟踪（`modes.go`）及 `tmux`/`herdr` 启动命令。 |
| `internal/herdr/` | `herdr` 会话发现、Unix 套接字客户端（`wire/`）、状态监听器（`watch.go`）及内置一键安装器（`installer.go`、`dist.go`）。 |
| `internal/convo/` | Claude Code（`claude.go`）、Codex（`codex.go`）、OpenCode（`opencode.go`）、Antigravity（`agy.go`）、Devin（`devin.go`）与 Pi（`pi.go`）对话日志解析器，以及子智能体树与菜单/卡片解析。 |
| `internal/corrald/` | 主机辅助进程守护实现（`daemon/`）、主机侧智能体/窗格 RPC 服务（`agent/`）、网关侧生命周期与客户端管理（`gw/`），以及分帧线协议与能力清单（`proto/`）。 |
| `internal/notify/` | Web Push（VAPID + RFC 8291）与 Webhook 分发器，含按用户限流、合并与汇总提醒。 |
| `internal/record/` | 非阻塞 gzip 压缩 asciicast v2 会话录制与读取器。 |
| `internal/speech/` | 服务端语音识别适配器（`openaicompat` 与 `chataudio`）、WAV 校验、厂商预设与文本规范化。 |
| `internal/codeserver/` | 带 SHA-256 校验的按需 `code-server` 及中文语言包安装器。 |
| `internal/askhook/` | 可选的 Claude Code 提问 Hook 安装器（用于 `~/.claude/settings.json`）。 |
| `internal/web/` | HTTP/WebSocket 处理器、路由权限控制（`server.go`）、管理员系统设置（`system_settings.go`）、主机/会话/智能体/文件/转发/录像 API 以及 `corrald` 集成。 |
| `web/` | 内嵌 React + TypeScript 前端（`src/pages/`、`src/components/`、`src/terminal/`、`src/speech/`、`public/sw.js`）。 |
| `deploy/` | 反向代理配置示例（`nginx.conf.example`）。 |
| `test/` | 本地测试 SSH 服务器（`test/sshd/`）与端到端测试夹具。 |
| `scripts/` | 构建与验证辅助脚本（`fetch-herdr.sh`、第三方声明生成、Codex 检查）。 |
