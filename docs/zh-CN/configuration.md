<!-- i18n-source: docs/configuration.md sha256:589c4039918f -->
[English](../configuration.md) | **简体中文**

# 配置参考

本文档列出 Corral 在运行时读取的全部环境变量，包含默认值、校验规则，以及设置该变量后是否会锁定**设置 → 系统设置**中的对应配置项。

启动网关仅必需 `CORRAL_PUBLIC_URL` 与 `CORRAL_MASTER_KEY`（或 `CORRAL_MASTER_KEY_FILE`）。

## 优先级与系统设置

Corral 按严格优先级解析可配置的运行时选项：

1. **环境变量**（`env`）——最高优先级。
2. **数据库覆盖值**（`db`）——由管理员在**设置 → 系统设置**中保存（常规配置存于 `system_settings` 表，API 密钥经密钥库加密存于 `system_secrets` 表）。
3. **内置默认值**（`default`）——既无环境变量也无数据库覆盖值时的回退值。

当映射到系统设置项的环境变量在启动时被设为非空值时，Corral 会将该项标记为已锁定（`env_override`）：

- 管理界面会显示来自环境变量的生效值，并禁止编辑或重置；尝试通过 API 修改或重置已锁定设置项会返回 HTTP `409 Conflict`（`env_override`）。
- 环境变量存在期间，此前保存在数据库中的覆盖值会被忽略；移除该环境变量并重启网关后，将恢复使用数据库值（若未保存则恢复内置默认值）。
- **反向布尔映射（`CORRAL_CORRALD_DISABLED`）**：将 `CORRAL_CORRALD_DISABLED` 设为 `on`/`true`/`1` 会将 `corrald_enabled` 锁定为 `false`；显式设为 `off`/`false`/`0` 则将其锁定为 `true`。留空该变量以允许管理员在界面中切换 `corrald` 开关。
- **API 密钥与基础地址绑定**：通过环境变量设置了 `CORRAL_AUX_LLM_API_KEY` 时，Corral 会在界面中一并锁定 `aux_llm_base_url`（`key_env_override`），禁止在界面中修改或重置（防止将环境变量提供的密钥导向其他端点），此时应一并在环境变量中设置 `CORRAL_AUX_LLM_BASE_URL`。`CORRAL_SPEECH_API_KEY` 与 `speech_base_url` 遵循相同规则。当数据库中已保存 API 密钥且在界面修改基础地址时，必须同时提供新的 API 密钥（或清除）；清空基础地址会原子性地一并清除配对的数据库 API 密钥。
- **对现有会话的即时生效**：在**设置 → 系统设置**保存修改后会立即生效；缩短登录超时（`login_idle_timeout`、`login_max_age`）或无人查看会话保留时长（`detach_timeout`）会同时作用于现有登录与无人查看的终端会话。
- **需重启解锁（`code_server`）**：即使未设置 `CORRAL_CODE_SERVER`，只要 `CORRAL_FORWARD_DOMAIN` 为空或当前 `CORRAL_CODE_SERVER_VERSION` 缺少可信 SHA-256 摘要，`code_server` 在界面中仍处于锁定状态（`restart_required`）。
- **界面取值范围限制**：部分整数与时长配置在管理界面编辑时采用比环境变量更严格的上下界（详见下表说明）。

## 核心配置

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_PUBLIC_URL` | （必填） | 访问 Corral 使用的绝对 `http://` 或 `https://` 来源 URL（例如 `https://ssh.example.com`）。禁止包含路径、查询参数、片段或内嵌凭据——请使用独立子域名根路径而非子路径部署。主机名与 `CORRAL_EXTRA_URLS` 采用同一套规范化规则：转为小写 ASCII（非 ASCII 须写 `xn--`）、规范化 IPv6 字面量并去除默认端口（`https` 的 `:443`、`http` 的 `:80`）。用于同源校验、会话 Cookie、初始化链接、OIDC 回调及端口转发鉴权。必须与浏览器里打开的地址完全一致（协议、主机名和端口）；想先在本机试用，可以设为 `http://127.0.0.1:8080`。 | 否 |
| `CORRAL_EXTRA_URLS` | — | 以逗号分隔的同站点附加绝对 URL（例如在外网域名之外同时配置内网主机名）。必须与 `CORRAL_PUBLIC_URL` 使用相同协议，不得包含路径、查询参数、片段或凭据，须使用 ASCII（`xn--`）主机名（禁止 IPv4-in-IPv6 字面量与 IPv6 区域 ID），且不得位于 `CORRAL_FORWARD_DOMAIN` 之下；明文 HTTP 下不能与 `CORRAL_FORWARD_DOMAIN` 同时使用。可通过同源校验；各来源各自持有登录 Cookie，而端口转发与 VS Code 仍归属于 `CORRAL_PUBLIC_URL`。 | 否 |
| `CORRAL_MASTER_KEY` | （必填，除非设置了 `CORRAL_MASTER_KEY_FILE`） | 32 字节随机密钥的标准 Base64 编码（使用 `corral genkey` 生成）。用于信封加密存储的 SSH 凭据、TOTP 密钥、Web Push VAPID 私钥及订阅密钥（`p256dh`/`auth`）、个人辅助模型/语音识别/通知 Webhook 凭据以及组织级系统密文。缺失或解码后非 32 字节时网关拒绝启动。 | 否 |
| `CORRAL_MASTER_KEY_FILE` | — | 包含 Base64 编码 32 字节主密钥的文件路径（自动去除首尾空白）。与 `CORRAL_MASTER_KEY` 同时设置时优先使用此文件。 | 否 |
| `CORRAL_MASTER_KEY_PREVIOUS` | — | 密钥轮换期间可选填写的旧 32 字节 Base64 编码主密钥，必须与 `CORRAL_MASTER_KEY` 不同。解密时按每条密文记录的 `key_id` 选择对应密钥（必要时回退尝试其余已配置密钥）；新写入始终使用 `CORRAL_MASTER_KEY`。 | 否 |
| `CORRAL_MASTER_KEY_PREVIOUS_FILE` | — | 包含旧 32 字节 Base64 编码主密钥的文件路径。与 `CORRAL_MASTER_KEY_PREVIOUS` 同时设置时优先使用此文件；空文件会被拒绝。 | 否 |
| `CORRAL_LISTEN` | `127.0.0.1:8080`（容器镜像中为 `0.0.0.0:8080`） | HTTP 服务绑定的 TCP 监听地址。 | 否 |
| `CORRAL_DATA_DIR` | `./data`（容器镜像中为 `/data`） | 存放 SQLite 数据库（`corral.db`）、服务锁文件（`corral.lock`）与会话录像（`recordings/`）的目录。创建权限为 `0700`；启动时若目录或数据库/WAL/SHM/备份文件权限过宽，Corral 会输出警告并自动收紧至 `0700` 与 `0600`。 | 否 |
| `CORRAL_DEFAULT_LANGUAGE` | 浏览器语言（Webhook 默认 `en`） | 默认界面语言（`zh-CN` 或 `en`；留空则跟随浏览器语言）及 Webhook 提醒使用的语言。 | 是（`default_language`） |

### 轮换主密钥

所有已保存的 SSH 凭据、两步验证器（TOTP）密钥、Web Push VAPID 私钥与订阅密钥（`p256dh`/`auth`）、个人辅助模型/语音识别/通知 Webhook 凭据以及组织级辅助模型与语音识别 API 密钥均由 `CORRAL_MASTER_KEY` 信封加密。在不使已有密文失效的前提下轮换主密钥的步骤如下：

1. 使用 `corral genkey` 生成新密钥。
2. 将 `CORRAL_MASTER_KEY_PREVIOUS`（或 `CORRAL_MASTER_KEY_PREVIOUS_FILE`）设为**当前**主密钥。
3. 将 `CORRAL_MASTER_KEY`（或 `CORRAL_MASTER_KEY_FILE`）设为**新**主密钥。
4. 重启网关以同时加载新旧密钥。此后新写入均使用新密钥，已有密文通过旧密钥继续可读。
5. 使用相同的 `CORRAL_DATA_DIR`、`CORRAL_MASTER_KEY`（或 `_FILE`）与 `CORRAL_MASTER_KEY_PREVIOUS`（或 `_FILE`）执行 `corral rekey`。该命令会在各自独立事务中用新密钥重加密每条密文，随后执行校验扫描，输出 `processed`、`rekeyed`、`skipped`、`failed` 与 `remaining` 计数（绝不打印明文或密钥材料）；若 `failed > 0` 或 `remaining > 0` 则返回非零退出码；中途中断后可安全重跑。
6. 确认 `corral rekey` 输出 `failed=0 remaining=0` 后，移除 `CORRAL_MASTER_KEY_PREVIOUS` / `CORRAL_MASTER_KEY_PREVIOUS_FILE` 并重启网关。

若存在新旧密钥均无法解密的历史密文，网关仍会正常启动，针对每条不可读记录输出一次警告（包含表名、行 ID、所有者 ID、类别与 `key_id`，不含明文），并在界面中标记受影响主机以提示用户重新录入凭据。若系统级 Web Push VAPID 私钥无法解密，网关会输出错误日志并暂时禁用 Web Push，直至找回原主密钥或执行 `corral reset-vapid`。

## 网络访问与代理

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_ALLOWED_NETWORKS` | 除回环与始终拒绝网段外的全部地址（`0.0.0.0/0,::/0` 排除 `127.0.0.0/8,::1/128`） | 逗号分隔的允许 SSH 目标解析到的 IP 地址或 CIDR 列表。未设置或留空时，允许除回环地址及始终拒绝列表外的任意地址（包含网关机自身的非回环地址）。配置后仅允许列表中的地址/CIDR；仅在直接运行于宿主机的非 Docker 部署确需连接本机时显式加入 `127.0.0.1/32` 或 `::1/128`（在 Docker 容器里 `127.0.0.1` 指向容器本身，应改填宿主机的局域网/Tailscale IP 或 `host.docker.internal`）。 | 否 |
| `CORRAL_DENIED_NETWORKS` | 内置始终拒绝网段 | 额外拒绝的逗号分隔 IP 地址或 CIDR。无论 `CORRAL_ALLOWED_NETWORKS` 如何配置，以下网段始终拒绝：`0.0.0.0/8`、`::/128`、链路本地（`169.254.0.0/16`、`fe80::/10`）、阿里云元数据（`100.100.100.200/32`）、Azure WireServer（`168.63.129.16/32`）、AWS IPv6 元数据（`fd00:ec2::254/128`）、组播（`224.0.0.0/4`、`ff00::/8`）、保留地址（`240.0.0.0/4`）与文档保留段（`192.0.2.0/24`、`198.51.100.0/24`、`203.0.113.0/24`、`2001:db8::/32`、`3fff::/20`）。嵌入 IPv4 地址的 IPv6 地址（NAT64 `64:ff9b::/96` 与 `64:ff9b:1::/48`、SIIT `::ffff:0:0:0/96`、6to4 `2002::/16`、Teredo `2001::/32`、IPv4 兼容 `::/96`）同样会对其嵌入的 IPv4 地址应用规则检查。 | 否 |
| `CORRAL_TRUSTED_PROXIES` | —（不信任任何代理） | 逗号分隔的反向代理 IP 地址或 CIDR 列表；仅采信来自这些代理的 `X-Forwarded-For` 头以识别真实客户端 IP（用于登录限流与审计日志）。应限定为反向代理精确来源 IP（原生/host 网络模式本地代理为 `127.0.0.1/32`，宿主机代理经桥接转发到容器时为 Docker 网桥网关 IP 如 `172.17.0.1/32`，或小型专用代理子网如 `/29`）；若 `CORRAL_PUBLIC_URL` 使用 `https://` 而此项未配置，或包含宽于 `/24`（IPv4）或 `/64`（IPv6）的网段，Corral 会在启动时记录警告。 | 否 |

## 会话、认证与上传

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_DETACH_TIMEOUT` | `24h` | 无浏览器连接时终端会话在网关侧保持存活的正数 Go 时长。管理界面范围：`1m`–`720h`（`30d`）。 | 是（`detach_timeout`） |
| `CORRAL_MAX_SESSIONS_PER_USER` | `20` | 单用户最大并发活跃终端会话数（环境变量最小值 `1`；管理界面范围 `1`–`1000`）。 | 是（`max_sessions_per_user`） |
| `CORRAL_SSH_MAX_SESSIONS` | `9` | 每条 SSH 连接的最大并发 `"session"` 通道数（含 PTY、exec、SFTP、单窗格直连；有效范围 `4`–`1000`）。默认为 `9`，比 OpenSSH 默认的 `MaxSessions`（`10`）预留 1 个余量。转发通道（`direct-tcpip`、`direct-streamlocal@openssh.com`）不计入此上限。 | 是（`ssh_max_sessions`） |
| `CORRAL_UPLOAD_MAX_MB` | `100` | 单文件上传大小上限，单位 MiB（环境变量最小值 `1`；管理界面范围 `1`–`10240`）。 | 是（`upload_max_mb`） |
| `CORRAL_LOGIN_IDLE_TIMEOUT` | `168h`（7 天） | 浏览器空闲登录态失效前的正数 Go 时长。管理界面范围：`5m`–`8760h`（`365d`）。 | 是（`login_idle_timeout`） |
| `CORRAL_LOGIN_MAX_AGE` | `720h`（30 天） | 无论是否活跃，浏览器登录态的最长有效期（正数 Go 时长）。管理界面范围：`5m`–`8760h`（`365d`）。 | 是（`login_max_age`） |
| `CORRAL_RESTORE_SESSIONS` | `on` | 设为 `off` 可禁用网关启动时自动重连已打开的 `tmux` 与 `herdr` 会话（并在启动时清空先前记录的已打开标签）。除 `off` 外的任何值均保持启用。详见[部署指南](deployment.md#重启与会话恢复)。 | 否 |
| `CORRAL_RECONNECT_WINDOW` | `12h` | 主机休眠、断网或 SSH 保活超时后，网关持续尝试重连已断开的 `tmux` 与 `herdr` 会话的时长（Go 时长格式）。设为 `0` 关闭自动重连，断开的会话立即进入 `lost` 状态。详见[运维](operations.md#主机断线与自动重连)。 | 否 |

## 辅助模型

组织级辅助模型配置为服务端辅助能力提供支持，例如翻译或总结智能体的思考过程。对应接口须提供 OpenAI 兼容的 Chat Completions API。

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_AUX_LLM_BASE_URL` | —（禁用） | 组织辅助模型 API 基础 URL（`http://` 或 `https://`，最长 512 字符，禁止查询参数、片段、内嵌凭据与 IPv6 区域标识）。基础 URL 与模型同时配置后组织服务才会生效。 | 是（`aux_llm_base_url`） |
| `CORRAL_AUX_LLM_MODEL` | —（禁用） | 发送给组织辅助模型端点的模型标识（最长 128 字符）。 | 是（`aux_llm_model`） |
| `CORRAL_AUX_LLM_API_KEY` | — | 组织辅助模型端点的可选 API 密钥（最长 4096 字符）。通过环境变量设置时，若未同时设置 `CORRAL_AUX_LLM_BASE_URL`，也会禁止在管理界面修改或重置 `aux_llm_base_url`。 | 是（`aux_llm_api_key`；同时保护 `aux_llm_base_url`） |
| `CORRAL_AUX_LLM_ALLOW_USER` | `true` | `on`/`true`/`1`/`yes` 或 `off`/`false`/`0`/`no`。控制普通用户是否可配置个人连接（自有辅助模型端点与 API 密钥）。 | 是（`aux_llm_allow_user`） |
| `CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED` | `false` | `on`/`true`/`1`/`yes` 或 `off`/`false`/`0`/`no`。未显式调整开关的用户默认是否开启思考过程翻译/总结；在按默认策略实际发送任何思考原文之前，界面会先提示用户确认或关闭。 | 是（`aux_llm_thought_default_enabled`） |
| `CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE` | `translate` | 思考过程默认处理模式：`translate` 或 `summarize`。 | 是（`aux_llm_thought_default_mode`） |
| `CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG` | `zh-CN` | 思考过程翻译/总结的默认目标语言。支持的值：`zh-CN`、`zh-TW`、`en`、`ja`、`ko`、`fr`、`de`、`es`。 | 是（`aux_llm_thought_default_lang`） |
| `CORRAL_AUX_LLM_RATE_LIMIT_RPM` | `30` | 单用户每分钟调用组织辅助模型的最大请求次数（`0`–`600`；`0` 表示不限制）。仅适用于组织提供的连接。 | 是（`aux_llm_rate_limit_rpm`） |
| `CORRAL_AUX_LLM_DAILY_CHARS` | `500000` | 单用户每日调用组织辅助模型的最大输入字符数（`0`–`50000000`；`0` 表示不限制）。仅适用于组织提供的连接。 | 是（`aux_llm_daily_chars`） |

## 服务端语音识别

组织级语音转文字配置为浏览器端语音输入提供支持。浏览器录制 16 kHz 单声道 PCM16 WAV 音频（单次最长 120 秒 / 4 MiB）并提交至网关（`/api/speech/transcribe`），网关再转发至 OpenAI 兼容的音频转写接口（`/audio/transcriptions`）或对话音频接口（`/chat/completions`，当端点为阿里云百炼 DashScope 或 URL 以 `/chat/completions` 结尾时自动选用）。

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_SPEECH_BASE_URL` | —（禁用） | 组织语音识别 API 基础 URL（`http://` 或 `https://`，最长 512 字符，禁止查询参数、片段、内嵌凭据与 IPv6 区域标识）。基础 URL 与模型同时配置后组织服务才会生效。 | 是（`speech_base_url`） |
| `CORRAL_SPEECH_MODEL` | —（禁用） | 语音识别模型标识（最长 128 字符，例如 `qwen3-asr-flash`、`gpt-transcribe` 或 `whisper-large-v3-turbo`）。 | 是（`speech_model`） |
| `CORRAL_SPEECH_API_KEY` | — | 组织语音识别端点的可选 API 密钥（最长 4096 字符）。通过环境变量设置时，若未同时设置 `CORRAL_SPEECH_BASE_URL`，也会禁止在管理界面修改或重置 `speech_base_url`。 | 是（`speech_api_key`；同时保护 `speech_base_url`） |
| `CORRAL_SPEECH_ALLOW_USER` | `true` | `on`/`true`/`1`/`yes` 或 `off`/`false`/`0`/`no`。控制普通用户是否可配置个人连接（自有语音识别服务与 API 密钥）。 | 是（`speech_allow_user`） |
| `CORRAL_SPEECH_DAILY_MINUTES` | `60` | 单用户每日使用组织语音服务的音频配额（单位分钟，整数 `0`–`1440`；`0` 表示不限制）。配额在调用上游前扣减，且仅作用于组织服务，不限制个人连接。 | 是（`speech_daily_minutes`） |

## 端口转发与 VS Code

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_FORWARD_DOMAIN` | —（禁用） | 端口转发（`<port>-<id>.<domain>`）与 VS Code（`code-<id>.<domain>`）的父 DNS 域名，例如 `ports.example.com`。必须为不带通配符（`*`）、协议、端口、路径与 IP 地址的纯 ASCII（`xn--`）域名（会自动去除可选前导点）。要求 `CORRAL_PUBLIC_URL` 为 `https://`（本地开发时 `CORRAL_PUBLIC_URL` 与 `CORRAL_LISTEN` 均为回环 IP 除外）。 | 否（未设置时会以 `restart_required` 锁定 `code_server`） |
| `CORRAL_CODE_SERVER` | 设置 `CORRAL_FORWARD_DOMAIN` 时为 `on`，否则为 `off` | `on` 或 `off`。启用浏览器端 VS Code（`code-server`）。设为 `on` 时必须同时设置 `CORRAL_FORWARD_DOMAIN`。 | 是（`code_server`） |
| `CORRAL_CODE_SERVER_VERSION` | `4.138.0` | 安装到目标主机的语义化 `code-server` 版本号（`major.minor.patch`，每段 1–4 位数字）。 | 否 |
| `CORRAL_CODE_SERVER_URL` | `https://github.com/coder/code-server/releases/download/v{version}/code-server-{version}-linux-{arch}.tar.gz` | HTTPS 下载地址模板，须包含 `{version}` 并可选包含 `{arch}`（`amd64` 或 `arm64`）。禁止包含内嵌凭据、引号、反斜杠、`$`、反引号或空白字符。 | 否 |
| `CORRAL_CODE_SERVER_SHA256` | `4.138.0` 内置摘要 | 可信归档的 SHA-256 摘要，格式为 `amd64=<64位十六进制>,arm64=<64位十六进制>`。修改 `CORRAL_CODE_SERVER_VERSION` 为非 `4.138.0` 版本时必填；没有经校验摘要的归档绝不会被安装。 | 否（自定义版本下留空时会以 `restart_required` 锁定 `code_server`） |
| `CORRAL_CODE_SERVER_DIR` | —（目标主机直接下载） | 网关上的已有目录，存放 `code-server-{version}-linux-{arch}.tar.gz`（以及可选的中文语言包 `MS-CEINTL.vscode-language-pack-zh-hans-1.131.0.vsix`），通过 SSH 上传给无外网访问的目标主机。 | 否 |

## 会话录像

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_RECORDING` | `off` | `on` 或 `off`。设为 `on` 时，将每个会话的终端输出录制为 gzip 压缩的 asciicast v2 文件（`<session-id>.cast.gz`），存放于 `CORRAL_DATA_DIR/recordings`。 | 是（`recording`） |
| `CORRAL_RECORDING_DAYS` | `30` | 历史录像自动清理前的保留天数（有效范围 `1`–`3650`）。 | 是（`recording_days`） |
| `CORRAL_RECORDING_MAX_MB` | `200` | 单个录像文件的体积上限，单位 MiB；达到上限后停止写入并写入 `truncated` 标记（有效范围 `1`–`100000`）。 | 是（`recording_max_mb`） |

## 通知与 Webhook

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_PUSH_HOSTS` | — | 逗号分隔的额外允许 Web Push 服务主机名，作为内置推送服务（`.push.apple.com`、`fcm.googleapis.com`、`.push.services.mozilla.com`、`.notify.windows.com`）的补充。支持精确主机名或匹配子域名的 `.example.com` 格式。 | 否 |
| `CORRAL_WEBHOOK_PREFIXES` | —（禁用 Webhook） | 逗号分隔的 `http://` 或 `https://` URL 前缀列表，限定用户可配置的通知 Webhook 目标。留空则禁用全部 Webhook 渠道。**任何官方服务商域名均不会自动豁免**——管理员必须显式放行希望允许的每个渠道前缀。 | 否 |

### 支持的通知渠道

用户可在**设置 → 通知与声音 → 通知渠道（Webhook）**中配置个人通知渠道。所有渠道凭据（含访问令牌或密钥的 Webhook URL、HMAC 签名密钥、Telegram Bot Token 与 ntfy 访问令牌）均由 `CORRAL_MASTER_KEY` 在落盘时信封加密，且绝不以明文回显。每个最终请求 URL 在保存时与投递前都会对照 `CORRAL_WEBHOOK_PREFIXES` 进行校验。

| 渠道 | 格式与特性 | `CORRAL_WEBHOOK_PREFIXES` 示例条目 |
|---|---|---|
| 通用 JSON（`generic`） | `POST` JSON `{"title", "body", "url"}`（默认格式；历史保存的 Webhook URL 沿用此格式） | `https://hooks.example.com/team/` |
| Bark（`bark`） | `POST` JSON `{"title", "body", "url", "group"}`，附带直达智能体的链接 | `https://api.day.app/`（或自建 `https://bark.example.com/`） |
| 钉钉群机器人（`dingtalk`） | `POST` Markdown 载荷，支持可选的 HMAC-SHA256 `timestamp` + `sign` 查询参数加签 | `https://oapi.dingtalk.com/robot/send` |
| 企业微信群机器人（`wecom`） | `POST` Markdown 载荷（最长 4096 UTF-8 字节） | `https://qyapi.weixin.qq.com/cgi-bin/webhook/send` |
| 飞书群机器人（`feishu`） | `POST` 富文本（`post`）载荷，支持可选的 HMAC-SHA256 `timestamp` + `sign` 请求体校验 | `https://open.feishu.cn/open-apis/bot/v2/hook/` |
| Telegram 机器人（`telegram`） | `POST` `sendMessage`，含 `chat_id` 与 HTML 文本，关闭链接预览 | `https://api.telegram.org/` |
| ntfy（`ntfy`） | `POST` 纯文本请求体，附 `Title`（非 ASCII 自动 RFC 2047 编码）、`Click` 及可选 `Authorization: Bearer` 头 | `https://ntfy.sh/`（或自建 `https://ntfy.example.com/`） |
| Slack（`slack`） | `POST` Incoming Webhook JSON `{"text"}`，使用 Slack `mrkdwn` 语法 | `https://hooks.slack.com/services/` |
| Discord（`discord`） | `POST` Execute Webhook JSON `{"content"}`，使用 Markdown 语法 | `https://discord.com/api/webhooks/` |

同时启用 Bark、钉钉、企业微信、飞书与 Telegram 的示例：

```bash
CORRAL_WEBHOOK_PREFIXES="https://api.day.app/,https://oapi.dingtalk.com/robot/send,https://qyapi.weixin.qq.com/cgi-bin/webhook/send,https://open.feishu.cn/open-apis/bot/v2/hook/,https://api.telegram.org/"
```

用户还可在**设置 → 通知与声音**中开启**推送里隐藏具体内容**，将 Web Push 与 Webhook 提醒改写为固定状态文案与识别到的智能体类型（或 `Corral`），省略窗格名称、会话标题、工作区名称、命令、代码片段、原始提示词与文件路径。用户可在**设置 → 通知与声音 → 投递记录**中查看最近 50 次投递结果（已发送、已抑制或失败）。

### Webhook 允许列表的作用范围与限制

`CORRAL_WEBHOOK_PREFIXES` 按协议、主机（含显式端口）与完整路径段前缀匹配每次 Webhook 请求 URL（且禁用 HTTP 重定向）；完整前缀列表仅在**设置 → 系统设置**中对管理员可见（普通用户仅能看到 `scheme://host[:port]` 级别的来源范围）。请注意以下限制：

- **不做 DNS / 解析 IP 校验**：允许列表仅检查 URL 的主机名与路径前缀，不校验 DNS 解析结果或解析后的 IP 地址（例如回环地址、内网地址、链路本地地址或 DNS 重绑定目标）。
- **路径归一化假设**：路径前缀匹配拒绝 `.` / `..` 路径段，并按完整路径段比对转义后的路径，前提是反向代理与上游接收方对路径执行一致的归一化处理。

**建议**：仅在 `CORRAL_WEBHOOK_PREFIXES` 中放行可信域名；若需要更严格的出站隔离，应在出站 HTTP 代理（`HTTP_PROXY` / `HTTPS_PROXY`）或宿主机防火墙上施加网络策略（例如拦截内网与回环网段）；自建 Webhook 接收端应部署在独立来源上，避免与敏感内部接口共用同一来源。

## 主机辅助进程（`corrald`）

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_CORRALD_DIR` | `corral` 可执行文件同级 `corrald/` 目录（容器镜像中为 `/usr/local/share/corral/corrald`） | 存放 `linux-amd64/corrald` 与 `linux-arm64/corrald`（及可选 `manifest.json`）的目录。若缺失或不可读，则无法安装 `corrald`，Corral 直接使用 SSH exec 与 SFTP。 | 否 |
| `CORRAL_GATEWAY_ID` | `CORRAL_PUBLIC_URL` 的主机名 | 写入各主机 `corrald` 授权绑定的稳定网关标识。若网关公网主机名日后可能变更且希望保留现有主机授权，建议显式设置此项。 | 否 |
| `CORRAL_CORRALD_DISABLED` | `off` | `on`/`true`/`1` 或 `off`/`false`/`0`。管理员全局总开关，控制是否允许在所有主机上安装或使用 `corrald`。设置任何非空值都会锁定**设置 → 系统设置**中的**辅助进程总开关**。 | 是（`corrald_enabled`，反向） |

## 内置 `herdr` 安装器

内置版本、SHA-256 校验、安装路径与卸载方法详见[一键安装 `herdr`](herdr-install.md)。

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_HERDR_DIR` | `corral` 可执行文件同级 `herdr/` 目录（容器镜像中为 `/usr/local/share/corral/herdr`） | 存放 `<os>-<arch>/herdr` 二进制（`linux-amd64`、`linux-arm64`、`darwin-amd64`、`darwin-arm64`）与 `version.json` 的目录。缺失或为空时，一键安装会回退为手动安装指引。 | 否 |

## 单点登录

配置流程、账户关联、用户组映射与身份提供商示例详见[单点登录](single-sign-on.md)。

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_LOCAL_LOGIN` | `all` | 控制允许使用本地密码登录的用户范围：`all`（所有人）、`admins`（仅管理员，其余用户须使用单点登录）或 `off`（所有人禁用，须同时配置 `CORRAL_OIDC_ISSUER`）。每次请求校验既有密码会话时同样执行该策略（收紧策略或取消管理员身份会立即使既有密码会话失效，同时保留单点登录会话）。 | 否 |
| `CORRAL_OIDC_ISSUER` | —（禁用单点登录） | OpenID Connect 身份提供商签发方 URL。必须使用 `https://`（仅在本地开发针对 `localhost`、`127.0.0.1` 或 `::1` 时允许 `http://`），且不得包含查询参数、片段、空白或内嵌凭据。端点与 JWKS 公钥均由此自动发现。 | 否 |
| `CORRAL_OIDC_CLIENT_ID` | （配置 `CORRAL_OIDC_ISSUER` 时必填） | 在身份提供商处注册的 OIDC 客户端 ID。未设置 `CORRAL_OIDC_ISSUER` 时单独设置此项会导致启动报错。 | 否 |
| `CORRAL_OIDC_CLIENT_SECRET` | （配置 `CORRAL_OIDC_ISSUER` 时必填，除非设置了 `_FILE`） | OIDC 客户端密钥（Corral 作为机密客户端运行）。与 `CORRAL_OIDC_CLIENT_SECRET_FILE` 二选一，不得同时设置。 | 否 |
| `CORRAL_OIDC_CLIENT_SECRET_FILE` | — | 包含 OIDC 客户端密钥的文件路径（自动去除首尾空白）。与 `CORRAL_OIDC_CLIENT_SECRET` 互斥。 | 否 |
| `CORRAL_OIDC_SCOPES` | `openid profile email` | 登录时请求的 scope 列表，支持空格或逗号分隔；始终自动包含 `openid`。 | 否 |
| `CORRAL_OIDC_GROUPS_CLAIM` | `groups` | 承载用户所属组的声明名称：可为顶层字段名或点分路径（例如 `realm_access.roles`）。 | 否 |
| `CORRAL_OIDC_ALLOWED_GROUPS` | — | 逗号分隔的允许登录用户组列表。若此项与 `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` 均未设置，新单点登录账户将默认需要管理员启用（除非设置 `CORRAL_OIDC_OPEN_SIGNUP=true`）。 | 否 |
| `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` | — | 逗号分隔的允许登录或建号的已验证邮箱域名列表（要求 ID Token 含 `email_verified: true`，不区分大小写）。`example.com` 仅匹配精确域名；`.example.com` 同时匹配 `example.com` 及其全部子域名。限制 Google 等公共身份提供商时必须配置。 | 否 |
| `CORRAL_OIDC_OPEN_SIGNUP` | `false` | `true`/`1`/`yes` 或 `false`/`0`/`no`。设为 `true` 时，即便未配置 `CORRAL_OIDC_ALLOWED_GROUPS` 与 `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS`，首次单点登录也会直接创建已启用账户。默认为 `false`，无允许列表时新账户创建后处于停用状态等待管理员启用，并在启动时输出警告。 | 否 |
| `CORRAL_OIDC_ADMIN_GROUPS` | —（角色在 Corral 内管理） | 逗号分隔的用户组列表，成员在每次单点登录时自动获得管理员权限；不在这些组内的用户则为普通成员（绝不会降级最后一位管理员）。 | 否 |
| `CORRAL_OIDC_BUTTON` | 本地化的「使用单点登录」 | 单点登录按钮上显示的自定义文案。 | 否 |
| `CORRAL_OIDC_END_SESSION` | `false` | `true`/`1`/`yes` 或 `false`/`0`/`no`。启用后，从单点登录会话退出登录时若身份提供商声明了 `end_session_endpoint`，还会跳转至该端点完成登出。 | 否 |

## 开发选项

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_STATIC_DIR` | —（内嵌 Web 界面） | 从磁盘上的指定目录而非内置构建产物提供 Web 界面，用于前端开发调试。 | 否 |

## Devin 结构化审批

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_DEVIN_APPROVAL_OPEN` | `on` | `on`/`true`/`1` 或 `off`/`false`/`0`。控制精确白名单中的 Devin CLI 版本（`3000.17.20`）是否允许在用户已明确开启「由 Corral 处理 Devin 命令审批」并安装钩子的主机上开放结构化审批。设为 `0`/`false`/`off` 可在验收或巡检期间保持关闭；无论此开关为何值，未在白名单中的版本均不会自动开放。 | 否 |
| `CORRAL_SCREEN_MATCH_V2` | `on` | `on`/`true`/`yes`/`1` 或 `off`/`false`/`no`/`0`（**默认开启**）。控制 Claude Code、Codex 以及 OpenCode 2.5+/1.x 独立模式审批/提问卡片的逐字 `call_id` / `tool_use_id` 绑定与 `CheckDialogReady` 屏幕就绪校验，按键发送走主机侧 `call:` 门禁（发键前在窗格锁下快照 `logCursor` 用于日志终态回执核对，并支持经过校验的 SSH/herdr 回退路径及 OpenCode 只读 SQLite 校验），缺失或存在歧义调用编号的弹窗默认降级为终端只读提示（`409 approval_terminal_only` / 仅限终端处理）。设为 `CORRAL_SCREEN_MATCH_V2=off` 作为紧急只读熔断开关：所有基于屏幕解析的终端按键审批均强制降级为仅限终端处理模式（不显示可点击网页按键按钮，提交接口返回 `409 approval_terminal_only` 且发送 `0` 个按键），结构化 RPC 钩子与桥接通道仍正常工作。 | 否 |
| `CORRAL_APPROVAL_RECEIPTS` | `on` | `on`/`true`/`yes`/`1` 或 `off`/`false`/`no`/`0`（**默认开启**）。控制服务端已核验审批回执的持久化、WebSocket 广播与查询列表（`/api/sessions/{id}/approval-receipts`），涵盖结构化 RPC 审批（Claude Code、Codex、OpenCode Bridge）以及发键后的日志/SQLite 终态核对（Claude Code、Codex、OpenCode 2.5+/1.x 独立模式）。设为 `CORRAL_APPROVAL_RECEIPTS=off` 时关闭回执落库、WebSocket 广播、列表查询（返回 `{"receipts":[]}`）与发键后终态轮询，不产生额外远端读取，同时保留正常审批发键能力。 | 否 |

## 已退出的智能体

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_EXITED_AGENTS` | `on` | `on`/`true`/`yes`/`1` 或 `off`/`false`/`no`/`0`（**默认开启**）。在 `herdr` 与 `tmux` 后端下按服务端 HMAC 派生的不透明实例 ID（结合用户、主机、后端、服务实例、稳定窗格 ID 与进程/会话标识）追踪已退出的智能体（Claude Code、Codex、Devin、OpenCode、Antigravity），并在 SQLite（`0054_exited_agents.sql`、`0058_exited_agents_v2.sql`）中持久化。正常退出（退出码 `0`）与退出码未知的退出离开「等你处理」并在普通列表显示**已退出**；异常退出（经核验的非零退出码，带 `128+N` 信号提示；明确信号/崩溃；或外壳预检报出的**启动失败**）留在「等你处理」并带**出错**标签直至查看，查看后仍在普通列表标为**已退出**并显示原因；两者均支持按实例**标为未读**。每用户每主机最多保留 **50** 条（已读/正常 24 小时过期，未读异常 7 天过期）。在 `tmux` 下，Corral 通过一层普通 POSIX `sh` 启动外壳将状态文件原子写入 `~/.cache/corral/exits/`，**不再**设置 `remain-on-exit`，**不再**挂载 `pane-died` 钩子或 `@corral_*` 窗格选项，也**绝不**主动关闭用户窗格。仅在路径 R（网关某轮扫描观测到存活子进程、核对 `/proc/<pid>/exe` 与 `cmdline` 命中带版本范围的「本体」白名单、且前台进程组存活子进程数为 `0`）下才采信退出码；**启动失败**只来自外壳预检（找不到命令或文件不可执行），不再从 `126`/`127` 退出码推断。**以下情况一律记为「已退出（退出码未知）」且不提醒**：首轮扫描前即结束的极快退出（路径 Q）、经 npm 转发启动器运行的 Codex（`node .../@openai/codex/bin/codex.js`）、未登记版本或自定义包装脚本、退出时仍有同前台组存活子进程、外壳先于智能体结束、主机重启，以及 `herdr` 未上报退出码的退出（`herdr` 保持原生 `herdr agent start`，不包外壳）。设为 `CORRAL_EXITED_AGENTS=off` 时关闭已退出智能体追踪（不包启动外壳、不请求 `/api/exited-agents`、不显示新界面、不启动后台清理、不写 `exited_agents`/`exited_pending_launches` 表）。注意：即使 `CORRAL_EXITED_AGENTS=off`，启动时仍会自动执行 SQLite 迁移 `0054_exited_agents.sql` 与 `0058_exited_agents_v2.sql`；升级到本版本后，如需回滚到更早版本，必须先恢复升级前的数据库备份。 | 否 |

## `corralctl` 命令行

用法示例与退出码详见[脚本接口与 `corralctl`](api.md)。

| 变量 | 默认值 | 说明 | 锁定管理界面 |
|---|---|---|---|
| `CORRAL_URL` | `~/.config/corral/cli.json` 中的配置 | `corralctl` 连接的 Corral 服务地址（会被 `--url` 覆盖）。 | 否 |
| `CORRAL_TOKEN` | `~/.config/corral/cli.json` 中的配置 | `corralctl` 使用的个人访问令牌（`crl_...`，会被 `--token` 覆盖）。 | 否 |
