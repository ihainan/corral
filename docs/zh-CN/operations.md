<!-- i18n-source: docs/operations.md sha256:fd677d4f4de7 -->
[English](../operations.md) | **简体中文**

# 运维指南

本文档介绍 Corral 部署的备份与恢复、安全升级、常见故障排查，以及不使用 Docker 时通过 `systemd` 运行的方法。

## 备份与恢复

### 数据目录结构

Corral 将全部持久化状态保存在 `CORRAL_DATA_DIR` 下（默认 `./data`，容器镜像内为 `/data`，创建权限 `0700`）：

- `corral.db`、`corral.db-wal`、`corral.db-shm`——以 WAL 模式打开的 SQLite 数据库（`journal_mode=WAL`、`foreign_keys=1`、`busy_timeout=5000`、`synchronous=NORMAL`）。
- `corral.lock`——独占 `flock` 锁文件，防止两个网关进程同时打开同一个数据目录。
- `recordings/`——开启会话录像时存放 gzip 压缩的 asciicast v2 录像文件（`<session-id>.cast.gz`）。

### 主密钥保管

Corral 在 SQLite 中对所有敏感数据实施信封加密：

- SSH 私钥、私钥口令与密码（`credentials`）
- 两步验证器密钥（`totp`）
- 个人辅助模型 API 密钥（`translate`）与语音识别 API 密钥（`speech`）
- 通过**设置 → 系统设置**保存的组织级辅助模型与语音识别 API 密钥（`system_secrets`）

每条密文均使用随机生成的 32 字节 AES-256-GCM 数据加密密钥（DEK）加密，而 DEK 则由 `CORRAL_MASTER_KEY`（32 字节，Base64 编码）连同行级关联数据及 `key_id`（`SHA-256("corral-master-key-id:" || key)[:6]`）共同封装。

**请务必同时备份 `CORRAL_MASTER_KEY`（或 `CORRAL_MASTER_KEY_FILE` 所指向的文件），并与数据库备份分开存放。**

- 若攻击者同时获取 `corral.db` 与 `CORRAL_MASTER_KEY`，即可解密全部已保存的凭据。
- 若丢失或未轮换就更换了 `CORRAL_MASTER_KEY`，**数据库中的每一条加密密文都将无法解密**（`vault: cannot decrypt secret`）：
  - **普通已存凭据**（主机 SSH 凭据、TOTP 密钥、个人及组织级 API 密钥、Webhook 凭据）：网关仍会启动，并对每条不可读记录输出一次警告；用户需重新录入受影响的主机凭据与 API 密钥，管理员也需为受影响账户重置两步验证。
  - **系统级 Web Push VAPID 私钥（`system_secrets.vapid_private`）**：网关同样会启动，但会输出错误日志并禁用 Web Push，且不会自动覆盖原密钥（以防只是误填了错误的 `CORRAL_MASTER_KEY`）。请找回原来的 `CORRAL_MASTER_KEY`（或设置 `CORRAL_MASTER_KEY_PREVIOUS` 后执行 `corral rekey`）；若原主密钥确已永久丢失，请在网关停止时运行 `corral reset-vapid` 在当前主密钥下重新生成 VAPID 密钥对，或在运行后立即重启网关（否则运行中的网关仍可能使用旧公钥接受新订阅）：
    ```sh
    # Docker（Compose 环境执行：docker compose exec corral corral reset-vapid）
    docker exec corral corral reset-vapid
    docker restart corral
    ```
    重新生成 VAPID 密钥对后，用户需要在各设备上重新开启浏览器推送通知。
- 若正处于密钥轮换过程中，请在 `corral rekey` 输出 `failed=0 remaining=0` 前同时备份 `CORRAL_MASTER_KEY` 与 `CORRAL_MASTER_KEY_PREVIOUS`。

### 在线备份（SQLite WAL 模式）

**切勿**在 Corral 运行期间直接用 `cp` 或 `tar` 复制 `corral.db`：在 WAL 模式下，尚未检查点刷盘的页面位于 `corral.db-wal`，未经协调的文件拷贝可能产出损坏的快照。

在网关保持在线的同时，推荐使用内置的 `corral backup` 命令创建一致的单文件备份（容器镜像与独立二进制均已内置，底层执行 SQLite 在线 `VACUUM INTO` 且拒绝覆盖已有文件）。**请注意：`corral backup` 不包含 `CORRAL_MASTER_KEY`，请务必将主密钥（`corral.key` / `.env` / `/etc/corral/master.key`）单独备份并与数据库备份分开保存。**

Docker 环境（`docker run`）：

```sh
TS="$(date -u +%Y%m%dT%H%M%SZ)"
docker exec corral corral backup "/tmp/corral-${TS}.db"
docker cp "corral:/tmp/corral-${TS}.db" "/backups/corral-${TS}.db"
docker exec corral rm -f "/tmp/corral-${TS}.db"
```

Docker Compose 环境：

```sh
TS="$(date -u +%Y%m%dT%H%M%SZ)"
docker compose exec corral corral backup "/tmp/corral-${TS}.db"
docker compose cp "corral:/tmp/corral-${TS}.db" "/backups/corral-${TS}.db"
docker compose exec corral rm -f "/tmp/corral-${TS}.db"
```

独立二进制环境（`systemd`）：

```sh
sudo -u corral CORRAL_DATA_DIR=/var/lib/corral /usr/local/bin/corral backup "/backups/corral-$(date -u +%Y%m%dT%H%M%SZ).db"
```

也可直接用 `sqlite3 /var/lib/corral/corral.db ".backup '/backups/corral-$(date -u +%Y%m%dT%H%M%SZ).db'"` 创建一致的在线快照。

若启用了会话录像并需要保留录像文件，请另行拷贝 `CORRAL_DATA_DIR/recordings/`（进行中的录像每 2 秒刷盘一次）。

### 冷备份（停机状态）

也可以优雅停止 Corral 使 SQLite 完成检查点刷盘，再归档数据目录：

```sh
docker stop --time 30 corral
tar -czf /backups/corral-data-$(date -u +%Y%m%dT%H%M%SZ).tar.gz -C /path/to/corral-data corral.db recordings
docker start corral
```

若停机后仍存在 `corral.db-wal` 或 `corral.db-shm`（例如非正常关机后），请务必将三个文件（`corral.db`、`corral.db-wal`、`corral.db-shm`）一并归档。

### 恢复步骤

1. 停止运行中的 Corral 实例（`docker stop --time 30 corral` 或 `systemctl stop corral`）。
2. 备份或移走现有的 `CORRAL_DATA_DIR/corral.db*` 文件。
3. 将待恢复的 `corral.db` 放入 `CORRAL_DATA_DIR`。若是从 `sqlite3 .backup` 快照恢复，请删除残留的 `corral.db-wal` 与 `corral.db-shm` 文件，避免 SQLite 将旧 WAL 帧重放到恢复后的数据库上。
4. 如有需要，将 `recordings/` 恢复至 `CORRAL_DATA_DIR/recordings/`。
5. 核对属主与权限：`CORRAL_DATA_DIR` 必须对 Corral 运行用户（容器镜像中为 uid `10001`，或系统用户 `corral`）可读可写，权限为 `0700`。
6. 确认 `CORRAL_MASTER_KEY`（或 `CORRAL_MASTER_KEY_FILE`）与创建备份时使用的主密钥一致。
7. 启动 Corral 并检查启动日志，确认未出现 `"stored secret cannot be decrypted"` 警告。

## 升级

### 单向数据库迁移

启动时，Corral 会自动在逐文件事务中执行内置的待应用 SQL 迁移脚本（`internal/store/migrations/*.sql`），并将已执行文件名记入 `schema_migrations`。

**迁移严格单向向前。** 不支持将已被新版本迁移过的数据库回退到旧版本二进制或容器镜像运行。每次升级前请务必先创建并核验 `corral.db` 备份。

### 容器升级步骤

建议固定具体版本标签（`ghcr.io/ihainan/corral:<version>`，其中 [GitHub Releases](https://github.com/ihainan/corral/releases) 发布的 `vX.Y.Z` 对应不带前缀 `v` 的镜像标签 `X.Y.Z`）而非使用 `:latest`，以确保升级过程可控、可复现。

1. 备份 `corral.db`（详见[备份与恢复](#备份与恢复)）。
2. 拉取目标镜像：
   ```sh
   docker pull ghcr.io/ihainan/corral:<version>
   ```
3. 更新 `.env` 中的 `IMAGE_TAG`、`compose.yaml` 或 `docker run` 命令中的镜像标签。确保已配置 `stop_grace_period: 30s`（或 `--stop-timeout 30`），让 Corral 能在其 20 秒退出预算内排空请求、关闭连接并保存已打开的 `tmux`/`herdr` 标签以供重启后自动恢复。
4. 重建容器：
   - **Docker Compose**：
     ```sh
     docker compose up -d
     ```
   - **Docker（`docker run`）**——停止并移除旧容器，再用**同一个数据卷**（`corral-data:/data`）与**同一把主密钥**（`corral.key`）启动新版本：
     ```sh
     docker stop --time 30 corral && docker rm corral
     docker run -d --name corral --stop-timeout 30 \
       -p 127.0.0.1:8080:8080 \
       -v corral-data:/data \
       -e CORRAL_PUBLIC_URL=https://ssh.example.com \
       -e CORRAL_MASTER_KEY="$(cat corral.key)" \
       -e CORRAL_TRUSTED_PROXIES=172.17.0.1/32 \
       ghcr.io/ihainan/corral:<version>
     ```
5. 查看启动日志（`docker compose logs -f corral` 或 `docker logs -f corral`），确认 `"corral listening"` 日志行显示目标版本号，且无迁移或密钥库报错。

### 独立二进制升级步骤

1. 备份 `corral.db`。
2. 下载新版发布归档并对照发布校验和文件验证其 SHA-256。
3. 停止服务：
   ```sh
   sudo systemctl stop corral
   ```
4. 替换 `/usr/local/bin/corral`；如使用内置组件，同时替换 `corrald/` 与 `herdr/` 目录（参见 `CORRAL_CORRALD_DIR` 与 `CORRAL_HERDR_DIR`）。
5. 启动服务并查看日志：
   ```sh
   sudo systemctl start corral
   sudo journalctl -u corral -n 100 --no-pager
   ```

## 故障排查

### 账户恢复（重置忘记的密码）

如果管理员（包括个人部署中唯一的管理员）忘记了密码，可在服务器上直接运行 `corral reset-password <用户名>` 重置。该命令会生成一次性随机密码、撤销该账户的所有浏览器登录态与个人访问令牌，并要求在下次登录时设置新密码：

- **Docker（`docker run`）**：
  ```sh
  docker exec corral corral reset-password <用户名>
  ```
- **Docker Compose**：
  ```sh
  docker compose exec corral corral reset-password <用户名>
  ```
- **独立二进制（`systemd`）**：
  ```sh
  sudo -u corral CORRAL_DATA_DIR=/var/lib/corral /usr/local/bin/corral reset-password <用户名>
  ```

可选参数：传入 `--password-stdin` 从标准输入读取自定义密码（避免密码出现在命令行参数中）；传入 `--no-must-change` 可跳过下次登录强制改密。执行 `corral reset-password` 之后，该账户已经打开的终端连接最长约一分钟后才会在下次登录复查时断开（如需立即断开请重启 Corral）。如果运行中的网关因此前连续输错密码而在内存中锁定了该账户，请等待锁定过期或重启 Corral。

### 主机连接失败

| 错误 / 错误码 | 原因 | 处理方法 |
|---|---|---|
| `target_forbidden`: `this address is not allowed (CORRAL_ALLOWED_NETWORKS, CORRAL_DENIED_NETWORKS)` | 目标主机名解析出的 IP 地址被 `CORRAL_ALLOWED_NETWORKS`、`CORRAL_DENIED_NETWORKS`、默认回环拦截或始终拒绝网段（链路本地、云元数据、组播、保留地址）拦截。若一个主机名解析出多个 IP 且任一 IP 被禁，整个连接均会被拒绝。 | 在网关主机上检查 DNS 解析结果。**在 Docker 容器里，`127.0.0.1` 指向容器本身而非宿主机**——请改填宿主机的局域网或 Tailscale IP（或在启动容器时加上 `--add-host=host.docker.internal:host-gateway` 后连接 `host.docker.internal`）。若为直接跑在宿主机的非 Docker 部署且确需连接本机，请显式设置 `CORRAL_ALLOWED_NETWORKS` 覆盖目标主机子网并加入 `127.0.0.1/32` 或 `::1/128`。始终拒绝网段不可覆盖。 |
| `auth_failed`: `the host rejected the user name or credential` | 用户名、密码或 SSH 私钥被远端 `sshd` 拒绝，或服务器未开放所尝试的认证方式（`the host does not offer this way of signing in`）。 | 核对用户名与密码或密钥，检查目标主机的 `/var/log/auth.log` 或 `journalctl -u sshd`，确认 `sshd_config` 中的 `PubkeyAuthentication` / `PasswordAuthentication` 配置。 |
| `connect_failed`（`reason: bad_key`） | 已保存的私钥无法解析，或私钥口令无法解密该私钥（`cannot use private key`）。 | 重新上传 PEM/OpenSSH 格式私钥并核对口令。 |
| `connect_failed`（`reason: timeout`、`refused`、`dns`、`unreachable`、`handshake`） | TCP 拨号超时（15 秒拨号超时）、端口未开放、DNS 解析失败、路由不可达或 SSH 握手失败。 | 从网关容器/宿主机测试连通性（`nc -vz <host> <port>`），检查防火墙与安全组，确认 `sshd` 监听在配置端口。 |
| `jump host: it could not connect to the host` / `jump host: its address is not allowed` / `jump host: it rejected the user name or credential` | 连接在跳板机阶段失败，或经跳板机建立 `direct-tcpip` 通道时失败。 | 确认跳板机自身可直接连通，检查跳板机地址是否在 `CORRAL_ALLOWED_NETWORKS` 允许范围内，并确认跳板机 `sshd_config` 已启用 `AllowTcpForwarding yes`。 |
| `another corral server is already running for data directory` | 另有进程持有 `CORRAL_DATA_DIR/corral.lock` 独占 `flock` 锁。 | 先停止已有的 Corral 进程再启动新实例。切勿让多个 Corral 实例共用同一个 `CORRAL_DATA_DIR`。 |

### 主机密钥变更

当目标主机（或跳板机）出示的 SSH 主机密钥与首次连接时固定的记录不一致时，Corral 会在发送任何凭据前中止连接并返回 HTTP `409 Conflict`（`host_key_changed`：`the host key has changed` 或 `jump host: its host key changed`），同时在审计日志中记录 `hostkey.mismatch` 及 `expected`、`got` 两个 SHA-256 指纹。

1. 通过带外方式在目标主机上核实变更原因（例如重装系统或轮换主机密钥）：
   ```sh
   ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
   ```
2. 将输出的 `SHA256:...` 指纹与 Corral 显示的 `got` 指纹逐字比对。
3. 若一致，在 Corral 连接弹窗中确认接受新指纹。接受轮换后的密钥会断开原有连接、关闭该主机现有的端口转发与 VS Code 实例，并断开 `corrald`（除非取消勾选，否则可将 `corrald` 授权延续至新指纹）。
4. 若指纹**不一致**，切勿接受，请立即排查是否存在 IP 复用或中间人攻击。

### 未识别到 `herdr` 或 `tmux`

- **非交互式 `PATH`**：列出宿主机复用器会话时，Corral 会搜索 `$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH`（查找 `herdr` 时还会检查 `$HOME/.cargo/bin`）。若 `tmux` 或 `herdr` 安装在其他路径，请软链接至 `~/.local/bin` 或 `/usr/local/bin`。
- **`herdr` 最低版本**：Corral 要求 `herdr >= 0.9.5`，且 `herdr session list --json` 须输出合法 JSON。可在目标主机执行 `herdr --version` 与 `herdr session list --json` 验证。
- **`tmux` 命名与套接字说明**：Corral 默认对默认 `tmux` 服务器套接字执行 `tmux -u list-sessions`；若在主机的高级设置中配置了自定义 `tmux` 套接字（`-L <名称>` 或 `-S <路径>`），则改查该自定义套接字。现有会话名称只要是合法 UTF-8、长度不超过 256 字节且不含控制字符（允许空格、`.`、`:` 与非 ASCII 字符）都会完整列出（通过 Corral 新建或重命名会话时额外禁止 `#` 与末尾 `;`）。若会话运行在自定义 `tmux` 套接字上，请在主机高级设置中填写对应套接字。
- **OpenSSH `MaxSessions` 耗尽**：Corral 默认将每条 SSH 连接的并发 `"session"` 通道上限设为 `CORRAL_SSH_MAX_SESSIONS=9`（比 OpenSSH 默认 `MaxSessions 10` 留 1 个余量）。若目标主机在 `sshd_config` 中调低了 `MaxSessions`，探测或命令执行可能失败；请调低 `CORRAL_SSH_MAX_SESSIONS`（最小值 `4`）或调高目标主机的 `MaxSessions`。

### 未检测到编程智能体或无法读取对话

- **非 Linux 主机或 `/proc` 受限（`noproc`）**：智能体发现需要读取 `/proc/<pid>/stat`、`/proc/<pid>/cmdline`、`/proc/<pid>/environ`、`/proc/<pid>/cwd` 与 `/proc/<pid>/fd`。在 macOS、BSD 或挂载了严格 `hidepid` 规则而阻止读取自身 `/proc` 条目的 Linux 主机上，Corral 会收到 `noproc` 并仅提供终端访问。
- **缺少 `python3` 或 `sqlite3`（`no_reader`）**：读取 OpenCode 与 Devin 对话（以及 Antigravity 与 Codex 的 SQLite 元数据/历史会话列表）会在目标主机上调用 `python3 -I` 及其标准库 `sqlite3` 模块。请在目标主机安装 `python3`（若发行版单独拆包，还需安装 `python3-sqlite3`）。
- **会话类型与嵌套限制**：在 Linux 主机上，`herdr` 与已打开的 `tmux` 会话都会在智能体列表中生成逐窗格条目（对于 `tmux`，仅扫描当前已在 Corral 中打开的会话；未检测到智能体的已打开 `tmux` 会话显示在**其他**分组下）。在二跳 SSH 会话、`docker exec` 容器内部或嵌套 `tmux` 会话中启动的智能体无法通过宿主机的 `/proc` 进程树建立关联。详见[主机要求与能力](hosts.md)。
- **主机辅助进程（`corrald`）**：若目标主机已启用 `corrald` 但状态更新停滞，可查看目标主机上的 `~/.local/state/corral/corrald/<machine-id>/corrald.log`，或检查网关是否设置了 `CORRAL_CORRALD_DISABLED=on`。在主机页使用**换成网关自带的版本**（`POST /api/hosts/{id}/corrald/update`，`replace: true`）会通过 `corrald install --replace` 安装本网关自带的 `corrald`，即使其 release 号低于主机上原有版本也会切换 `~/.local/lib/corral/corrald` 入口符号链接（并同步更新 `install.json` 与 `README.txt`），主机重启后仍会保持该版本；网关侧 `CORRAL_CORRALD_DIR` 中的 `corrald` 二进制需支持 `--replace`，否则会明确报错（`unsupported_replace`）。

### 回答卡片被拒与排查

- **结构化审批钩子（`permission_hook` / `permission_hook_subagent`）**：当主机上的 `corrald` 声明支持 `permission_hook` 能力时，由 Corral 启动的 Claude Code 会话会在启动命令中通过 `--settings` 内联传入一个 `PermissionRequest` 审批钩子，以便通过结构化 JSON 直接回答主智能体的提问（`AskUserQuestion`）、计划确认（`ExitPlanMode`）和常规工具审批，不再依赖终端按键。对于主智能体的 `ExitPlanMode`，Corral 会在可折叠的 Markdown 卡片中渲染计划正文，将批准选项映射为带 `updatedInput` 和会话级 `setMode`（按会话可用模式提供 `acceptEdits`、`default`、`auto` 或 `bypassPermissions`）的 `allow`，将**继续规划**映射为带可选修改意见的 `deny`；计划超过 256 KiB 钩子上限时仅展示开头并提示其余部分在终端查看（批准时仍回传完整未截断的原始计划输入）。当 `corrald` 同时声明 `permission_hook_subagent` 时，Corral 会传入 `--subagent-hold <秒>`（可在**设置 → 对话与智能体 → 子智能体审批在网页等待**中按用户配置，默认 `30` 秒，`0` 为不等待、上限 `600` 秒，修改后对之后启动的智能体生效），让子智能体的审批与提问也以带来源标识的卡片形式出现在父对话（及已打开的子智能体线程）中，附带倒计时与**转到终端处理**按钮，并在等待期间发送提醒通知。不会在主机上写入任何设置或配置文件（如 `~/.claude/settings.json`），`corrald` 仅照常写入自身日志（`corrald.log`），你自行启动的 Claude Code 会话不受影响。子智能体的 `ExitPlanMode`、`EnterPlanMode`、在 Corral 之外启动的会话以及未启用 `corrald` 的主机（以及未声明 `permission_hook_subagent` 的旧版 `corrald` 或将子智能体等待设为 `0` 时的子智能体提示）保持终端屏幕路径不变（当钩子超时、点击转到终端处理或断开时，卡片也会自动切回屏幕路径）。已由钩子拦截并在超时或点击**转到终端处理**后移交终端的子智能体请求，在 15 分钟内仍可通过带来源标识的屏幕卡片作答（每次释放限作答一次，按工具、关键输入与子智能体类型精确匹配；若有两条已释放请求同时匹配同一提示，则在终端中作答）。

  已知限制：
  - 主机上同一账号下的进程可以通过本地 `corrald` 套接字读取并作答待处理请求。
  - 子智能体请求在网页等待期间，终端里不会出现该请求的提示，直到等待结束或按下**转到终端处理**。
  - 当终端与网页卡片在同一瞬间作答时，最终以哪一方为准由 Claude Code 决定。
  - 如果智能体所在窗口被移到另一个 `tmux` 会话，它的卡片仍留在原 `tmux` 会话中。
  - 题干完全相同的多个问题会共用同一个答案，因为 Claude Code 以题干文本作为答案的键。
  - 同一轮次中并行发起的两条完全相同的命令，它们的卡片可能会互相错位。
  - `ExitPlanMode` 的终端专属操作（例如按 `Ctrl+G` 用编辑器修改计划文件，或开启 `showClearContextOnPlanAccept` 时的清空上下文并批准）无法通过钩子触发；需要时可点击**转到终端处理**。超过 256 KiB 的计划在卡片中只显示开头，超过 2 MiB 的计划直接回退到终端屏幕路径。
  - 主密钥轮换完成并移除旧密钥后，轮换前启动的智能体会继续正常运行，但它们的提问会改为显示基于终端屏幕的卡片，直到重启这些智能体为止。
- **Codex app-server 结构化审批与提问（`codex_app_server`）**：当主机上的 `corrald` 声明支持 `codex_app_server` 能力，且用户已在主机页面同意清单中的 `reads:codex-app-server` 与 `egress:codex-app-server` 权限项时，`corrald` **仅在 Corral 已知的 Codex 对话运行期间**通过 WebSocket 连接当前用户的 Codex app-server 守护进程控制套接字（`~/.codex/app-server-control/app-server-control.sock`，或 `$CODEX_HOME` 下的对应路径）。这个连接只指向本机的这个 unix 套接字，`corrald` 依然不监听网络端口，除网关外也不发起任何网络连接。不会修改任何用户配置文件（如 `~/.codex/config.toml`），Corral 启动 Codex 时仅传入 `--model`、`--worktree`、`resume` 或 `fork` 以保持守护进程模式开启。连接后会对已识别的线程执行 `thread/resume` 回放待处理请求，并以结构化卡片呈现命令审批（展示目录、命令与原因）、文件修改审批（展示文件列表与差异）、1–3 题提问（`requestUserInput`）、运行时权限申请以及简单表单型 MCP 补充信息请求，提供**允许 / 本会话都允许 / 拒绝 / 取消本轮**选项。采用先答先生效：在终端作答后会通过 `serverRequest/resolved` 广播关闭网页卡片，在网页作答后 TUI 弹窗也会随之关闭；审批决定记入 `session.permission_answer` 审计日志（`agent: "codex"`），不记录命令或回答正文。对话结束或断开时，`corrald` 会调用 `thread/unsubscribe`，在无活跃 Codex 窗格时关闭控制套接字连接。

  已知限制：
  - 以内嵌模式启动的 Codex 会话（使用 `--no-daemon`、`--profile`、`--strict-config`、`--dangerously-bypass-hook-trust` 或非 `features.*` 的 `-c` 覆盖参数）不经过守护进程控制套接字，将自动回退到终端屏幕路径。
  - Codex 的「Implement this plan?」计划确认属于 TUI 本地交互，继续使用终端屏幕路径。
  - 仅限人工确认的 `HumanCommand` 审批不会被 `corrald` 订阅或拦截，需直接在终端处理。
  - 复杂的 MCP 补充信息请求（如 URL/OAuth 模式、嵌套结构或不受支持的字段类型）不支持在卡片内提交，卡片提供**在终端处理**（释放结构化卡片）以及拒绝/取消选项。
  - 低于 `0.164` 版本的 Codex、控制套接字不可用或出现任何协议错误时，都会自动回退到屏幕路径，不会阻塞在终端作答。
  - 主机上同一账号下的其他进程同样可以访问 Codex 控制套接字和本地 `corrald` 套接字。
  - 当终端与网页卡片在同一瞬间作答时，最终以哪一方为准由 Codex app-server 守护进程决定。
- **OpenCode 2.x 结构化权限与提问表单（`permission_opencode`）**：当主机上的 `corrald` 声明支持 `permission_opencode` 能力，且用户已在主机页面同意清单中的 `reads:opencode-service`、`reads:env:XDG_STATE_HOME` 与 `egress:opencode-local` 权限项时，**仅在主机上有至少一个 Corral 已知的共享服务模式 OpenCode 智能体运行期间**，`corrald` 会读取 `~/.local/state/opencode/service.json`（或 `$XDG_STATE_HOME` 下的对应路径，解析符号链接后确认仍位于 OpenCode 状态目录内），在发送任何带 Basic 认证的请求前先通过 `/proc` 核对回环端口监听者属于同一 UID 下登记的 OpenCode 进程，再以仅限本机回环的明文 HTTP（`127.0.0.1` / `::1` / `localhost`，不跟随重定向）连接本机 OpenCode 2.x 共享服务（校验 2.x 版本及 2.x 接口可用）。每用户共享服务仅保持一条 `/api/event` 事件流，在连接或重连后通过 `/api/session/{sid}/permission` 与 `/api/session/{sid}/form` 重新拉取待处理列表，并将每条待处理请求绑定到当前连接世代；网关在展示、提交和转终端前都会实时核对窗格当前的 OpenCode 会话归属，展示权限审批卡（**允许一次** / 仅在请求带有 `save` 规则时提供**总是允许** / **拒绝**，可选拒绝说明，对应 `once` / `always` / `reject`）与提问表单卡（支持 `string`、`number`、`integer`、`boolean`、`multiselect` 选项与自定义输入），在结构化请求待答期间抑制屏幕卡片，在终端或其他客户端作答后自动撤下卡片，并以 `session.permission_answer`（`agent: "opencode"`）记录审计日志（不含具体内容）。不写入任何 OpenCode 配置文件。

  已知限制：
  - 使用 `--standalone` 启动的 OpenCode 会话、OpenCode 1.x，或共享服务未启用/版本不兼容的主机，继续走现有的终端屏幕卡片路径。
  - `external` 类型的表单字段（例如需在外部打开的登录/授权步骤）不在网页端提交，卡片提供**在终端处理**（释放结构化卡片）以及取消选项，并在终端完成后自动消失。
  - `integer` 类型的表单字段限制在 JavaScript 安全整数范围（`-(2^53 - 1)` 至 `2^53 - 1`）内，以与 OpenCode 的 JSON 解析保持一致并避免静默舍入。
  - 当两个 OpenCode 2.x 窗格位于同一工作目录且缺乏唯一窗格标题或 `herdr` 会话 ID 时，对话无法消歧映射，期间保持屏幕路径直至消歧。
  - 若 OpenCode 共享服务或 `corrald` 连接断开，待处理卡片会标记为连接已断开并立即回退到屏幕路径，待重连并重新拉取后恢复。
  - 主机上同一账号下的其他进程同样可以访问 OpenCode 状态目录（`service.json`）和本地 `corrald` 套接字；`service.json` 的路径校验依赖默认状态目录仅对当前用户可写。
- **语义与实例核对（`reply_semantic_gate` / `reply_semantic_gate_clipped`）**：当主机上的 `corrald` 声明支持 `reply_semantic_gate` 能力时，Claude Code 问题卡与工具权限卡使用 `sem:` 门控，同时核对会话 JSONL 日志中待答的 `tool_use` 实例 ID 与解析出的提示语义，不再因状态栏、计时器、后台任务行或页脚变化而误拒。顶部被截断的审批画面（例如较矮窗格中的倒计时确认框）仅在 `corrald` 同时声明 `reply_semantic_gate_clipped` 时走 `sem:` 门控，否则回退到带实例核对的 SSH 路径。未启用 `corrald` 或运行旧版 `corrald` 的主机保持原有 `reply:` / `replycd:` 路径不变。
- **无法确认提示（`cannot_verify`）**：当会话日志不可读、找不到对应待答 `tool_use` 或存在多个同类型待答候选时，卡片仍可展示，但提交会被安全拒绝，并给出**在终端作答**入口。
- **查看拒绝记录**：管理员可在**审计日志 → 回答卡片拒绝记录**（`/admin/audit?tab=refusals`，对应 `GET /api/admin/reply-refusals`）中按原因、主机、智能体筛选并查看近期拒绝现场与队列满时的已丢弃计数，点击每条记录的**下载为测试样例**导出带期望结果（如 `expect: "mismatch"`）的脱敏回放 JSON（`GET /api/admin/reply-refusals/{id}/export`，格式对齐 `internal/convo/testdata/prompt-wrap`，使用按记录随机加盐的 `[REDACTED:<hex>]` 占位符以在回放时保留不同原值的差异），或一键清空全部记录（`DELETE /api/admin/reply-refusals`），并在 `GET /api/admin/perf` 中查看按原因细分的 `reply.refused` 统计。拒绝现场统一记录发起用户 ID、智能体类型与版本、终端列宽与行高、核对时获取的终端画面或提示区域（由后台工作协程先脱敏再截断至 64 KiB；若仅拿到网关缓存画面会明确标注“画面来自网关缓存，可能早于拒绝时刻”）、解析出的卡片结构与提示区域、日志侧待执行工具调用或 Codex 审批期望，以及返回给用户的错误码和文案。请求路径仅将原始字段拷贝进容量为 64 的队列，由单个后台工作协程异步完成脱敏、截断与写入 `corral.db`（队列满时丢弃新记录并在列表顶部显示已丢弃计数，写库失败仅记服务端日志且不保留内存副本，关停时队列里没写完的记录会丢失），并在启动时和每小时定时按 14 天与 1000 条上限清理。仅当采集开启且入队成功时，用户侧卡片提示语末尾会说明“这次的现场会记录下来，供管理员排查。”（队列满或正在关停时不显示）；管理员通知冷却与累计次数直接由数据库判断，插入成功且仍在保留范围内的记录在过去 1 小时内没有同主机同原因的其它记录时才推送（可在**设置 → 系统设置 → 功能与默认项 → 对话视图无法识别或回答被拒时通知管理员**中关闭）。
- **已知限制**：在走屏幕路径处理未被钩子拦截的子智能体请求时（未启用 `permission_hook_subagent` 的主机、在 Corral 之外启动的会话，或将子智能体等待设为 `0`），该请求不在主会话日志中，需在终端中作答；已由钩子拦截并转到终端处理（或超时释放）的子智能体请求，仍可通过带来源标识的屏幕卡片作答。内容完全相同的两个连续提示（例如同一条命令连续申请两次批准）只能靠日志区分；如果第一个恰好同时在终端里被答掉，卡片上的选择可能落到第二个上。`corrald` 早于 `reply_semantic_gate` 的主机，在升级前仍沿用原来的屏幕比对。终端面板的倒计时缓存（`lookcd`）按画面摘要记录首次读取时间：如果两个窗格先后相隔数秒显示字节级完全相同的倒计时画面，第二个窗格会沿用第一个窗格的缓存时间，提交 `Enter` 时可能被保守拒为 `screen_changed`（只会误拒并提示重读，不会把按键误发到错误画面）。herdr 窗格中顶部被截断的审批画面，在未绑定会话日志的入口上（终端页的独立回答弹窗，或对话尚未关联时的对话卡片）无法确认要批准的是哪条命令，因此提交会被拒绝并给出**在终端作答**入口；请在终端中作答，或把窗格调高到能看全整个审批框。对于 Codex 屏幕审批与提问卡片：当会话日志缺失或不可读（或无 `call_id` 的非工具提示）时，严格回退到整屏精确摘要核对且不做跨列宽容错；当两次调用在不同工作目录下运行完全相同的命令且日志与终端画面短暂不同步时，由于卡片和终端展示的文本一致，无法仅从画面区分二者；最后一次日志核对与远端发送按键之间仍存在极短时间窗口；命令正文内仅含空格的行与空行、以及同一位置上的硬换行与软折行在屏幕文本中无法区分（由会话日志 `call_id` 绑定提供保护）；永久允许选项的反引号前缀中，恰好落在折行处的连续字面空格会显示为单个空格；在带 `↓` 的滚动菜单中，若普通选项的折行续行在光标移到该项后仍留在屏幕外，无法识别为被截断（理论情形）；少数在 Go 与 TypeScript 显示宽度表中宽度不一致的生僻 Unicode 字符（例如 `U+A960`）可能导致浏览器与网关重拼反引号命令前缀时略有差异；若 CJK 选项标签的真实 ASCII 空格恰好落在行末强制折行位置（剩余宽度放不下下一个宽字符），两端会按强制折行无空格拼接（理论情形）。审批类推送通知不再附带快捷批准按钮（系统通知横幅会截断命令，看不全就批准存在风险）；请点开通知在审批卡片中查看完整命令后再作答。回答卡片拒绝现场采集的已知限制：URL 查询参数名被百分号编码时可能漏遮；一小时内产生超过 1000 条被拒记录时，清理会让通知冷却提前结束；关停时队列里没写完的记录会丢失。

### 未收到推送通知或 Webhook

- **HTTPS 与 PWA 要求**：Web Push 要求 `CORRAL_PUBLIC_URL` 使用 `https://`。在 iOS 与 iPadOS 上，必须先将 Corral 添加到主屏幕并从已安装的 PWA 打开，浏览器才会开放 Web Push 接口。
- **推送端点被拒绝（`push endpoint is not a known push service`）**：Corral 默认允许 `.push.apple.com`、`fcm.googleapis.com`、`.push.services.mozilla.com` 与 `.notify.windows.com` 的浏览器推送端点。若浏览器使用其他推送中继（如 UnifiedPush），请将其主机名或 `.domain` 后缀加入 `CORRAL_PUSH_HOSTS`。
- **网关出站连通性**：网关必须能通过 HTTPS 访问浏览器的推送服务（15 秒超时）。请检查防火墙出站规则与网关日志中的推送投递报错。
- **抑制、静默等待与跨设备撤回**：提醒按用户限制为每分钟 10 条（超出的等你处理/出错停下提醒会合并为窗口结束汇总提醒）；当某个对话正在活跃浏览器标签页中查看时，系统推送会被抑制以优先展示页内提示。审批与提问提醒立即推送，标题采用「任务名：请求运行 <命令>」格式（仅在会话日志命令与实时屏幕一致时带命令，不一致时退回无命令标题；开启「只显示标题」隐私模式时仍不泄露任务名与命令）；同一智能体（各子智能体独立计数，仅计审批类，提问与计划确认不计入，且仅在实际送达时递增）连续第 N 次（N ≥ 2）请求审批时标题附带「（第 N 次）」避免被系统折叠，并在智能体回到完成、空闲、退出、从非阻塞进入工作或收到新的用户输入时归零。回合结束（完成）类提醒（包括等待转完成替换）均先静默等待 5 秒，确认期间未开启新一轮且账户仍有有效登录后再推送（5 秒内开始新一轮或退出最后一个登录即取消）。无论通过卡片按钮、结构化权限钩子、`corrald` 断线、终端里直接按键，还是智能体自行继续或退出，其他设备上对应的待处理通知都会被替换撤回。
- **Webhook 被拒绝（`webhook URL is not allowed by the administrator`）**：用户仅可配置匹配 `CORRAL_WEBHOOK_PREFIXES` 中所列前缀的 Webhook URL。留空 `CORRAL_WEBHOOK_PREFIXES` 会彻底禁用 Webhook。

### 反向代理与 WebSocket 问题

- **HTTP `403` `bad_origin`（`request did not come from this site`）**：所有修改状态的 API 请求与 WebSocket 升级都会对照 `CORRAL_PUBLIC_URL` 与 `CORRAL_EXTRA_URLS` 校验浏览器的 `Origin` 头。请确认代理转发了准确的外部 `Host` 头，且 `CORRAL_PUBLIC_URL` 与浏览器访问的协议、主机名及非默认端口完全一致。
- **终端无法连接或在约 60 秒后断开**：反向代理必须使用 HTTP/1.1（`proxy_http_version 1.1`）、透传 `Upgrade` 与 `Connection: upgrade`、关闭响应缓冲（`proxy_buffering off`），并调大读写超时（例如 `86400s`）。示例见 [`deploy/nginx.conf.example`](../../deploy/nginx.conf.example)。
- **语音输入失败或在磁盘缓冲音频**：请参照 [`deploy/nginx.conf.example`](../../deploy/nginx.conf.example) 为 `/api/speech/` 单独配置 `proxy_request_buffering off` 与 `proxy_buffering off`。
- **大文件上传返回 HTTP `413`**：请调高代理的请求体上限（例如 Nginx 中的 `client_max_body_size 100m`），使其不小于 `CORRAL_UPLOAD_MAX_MB`。
- **审计日志与登录限流均显示 `127.0.0.1` 或代理 IP（或所有用户共同触发登录限流）**：请将 `CORRAL_TRUSTED_PROXIES` 设为 Corral 实际看到的反向代理精确来源 IP（宿主机原生运行或 host 网络模式的本地代理为 `127.0.0.1/32`，宿主机代理经桥接转发到容器时为 Docker 网桥网关 IP 如 `172.17.0.1/32`，或仅与代理容器共用的小型专用子网如 `/29`），并确保代理设置 `X-Forwarded-For`。在反向代理后留空 `CORRAL_TRUSTED_PROXIES` 会使所有用户共用代理 IP 的登录限流额度（单个客户端即可耗尽全站额度）；当 `CORRAL_PUBLIC_URL` 使用 `https://` 而 `CORRAL_TRUSTED_PROXIES` 为空时，Corral 会在启动时记录警告。反之切勿信任 `172.16.0.0/12` 等宽网段，否则该范围内任意客户端均可伪造 `X-Forwarded-For` 绕过限流并伪造审计日志地址。若任一受信任代理 CIDR 宽于 `/24`（IPv4）或 `/64`（IPv6），Corral 会在启动时记录警告。

## 非 Docker 运行

Corral 以内置 Web 界面的静态 Linux 二进制（`amd64` 与 `arm64`）形式分发。

### 目录准备

1. 创建专用系统用户与目录：
   ```sh
   sudo useradd --system --home-dir /var/lib/corral --shell /usr/sbin/nologin corral
   sudo install -d -o corral -g corral -m 0700 /var/lib/corral
   sudo install -d -o root -g corral -m 0750 /etc/corral
   ```
2. 将 `corral` 二进制安装至 `/usr/local/bin/corral`（`chmod 0755`）。如需可选的 `corrald` 辅助进程或一键安装 `herdr`，请将对应目录置于二进制同级目录或 `/usr/local/share/corral/corrald` 与 `/usr/local/share/corral/herdr`，并设置 `CORRAL_CORRALD_DIR` / `CORRAL_HERDR_DIR`。
3. **只生成一次**主密钥至 `/var/lib/corral` 之外、仅 root 与 corral 可读的文件（文件已存在时拒绝覆盖）：
   ```sh
   sudo /usr/local/bin/corral genkey -o /etc/corral/master.key
   sudo chown root:corral /etc/corral/master.key
   sudo chmod 0640 /etc/corral/master.key
   ```
4. 创建 `/etc/corral/corral.env`（`chmod 0640`、`chown root:corral`）：
   ```ini
   CORRAL_PUBLIC_URL=https://ssh.example.com
   CORRAL_LISTEN=127.0.0.1:8080
   CORRAL_DATA_DIR=/var/lib/corral
   CORRAL_MASTER_KEY_FILE=/etc/corral/master.key
   CORRAL_TRUSTED_PROXIES=127.0.0.1/32
   # 可选：在共享网关上限制可访问的 SSH 目标网段
   # CORRAL_ALLOWED_NETWORKS=10.0.0.0/8,100.64.0.0/10
   ```

### Systemd 单元示例

将以下单元文件保存为 `/etc/systemd/system/corral.service`：

```ini
[Unit]
Description=Corral Web SSH Gateway and Agent Workbench
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=corral
Group=corral
EnvironmentFile=/etc/corral/corral.env
ExecStart=/usr/local/bin/corral serve
Restart=on-failure
RestartSec=5s
TimeoutStopSec=30s

# Filesystem and privilege hardening
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/corral
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true

[Install]
WantedBy=multi-user.target
```

启用并启动服务，随后从日志中获取一次性初始化链接：

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now corral
sudo journalctl -u corral -n 50 --no-pager
```

## 主机断线与自动重连

目标主机断网或休眠时，网关通过 `keepalive@openssh.com` 探测发现 SSH 连接已失效：每 15 秒发送一次，等待回复 10 秒，连续 3 次未回复即关闭连接，因此静默断线最多 55 秒内会被发现。

### 可恢复的会话（`tmux` 与 `herdr`）

`tmux` 或 `herdr` 会话因连接故障断开（不是远端正常退出，也不是用户主动关闭），并且满足与网关重启恢复相同的前提条件（用户处于登录状态、已保存主机凭据、已固定主机密钥（含跳板机）、`CORRAL_RECONNECT_WINDOW` 大于 `0`）时，网关把会话转入 `reconnecting`（重连中）状态，而不是标记为 `lost`：

- **每个（用户，主机）只有一个重连循环**：同一用户在同一主机上所有断开的可恢复会话共用一个重连循环，不会因为逐个会话拨号而反复冲击正在休眠的主机。
- **退避与随机抖动**：重试间隔依次为 `2s`、`5s`、`10s`、`30s`，之后每 `60s` 一次，并带 ±20% 的随机抖动。用户可在终端或对话视图的提示条上点击**立即重试**（`POST /api/sessions/{id}/reconnect`）立即尝试，或点击**结束会话**（`DELETE /api/sessions/{id}`）停止重试。
- **重连期间的输入**：每条 WebSocket 输入消息整体归属单个 SSH 连接代次；主机重连期间输入的、属于上一代次的，以及旧连接断开或写入失败时未能发出的输入都会被拒绝，不会在新连接上重放。页面会显示独立于重连提示条的「输入未发送」提示（桌面与手机端均可见，重连提示条消失后仍保留，直到用户关闭），并告知未发送的内容。
- **原地重新接入并核对身份**：从未完成身份绑定的 `tmux` 会话不会进入自动重连，直接转为 `lost`（`identity_unbound`，界面提示无法确认远端会话身份）。主机恢复响应后，网关逐个核对远端会话是否仍是断开前的同一个（`tmux` 核对不可变的 `#{session_id}` 与已绑定的 server PID/套接字；`herdr` 核对已绑定的套接字路径与会话目录，新探测结果缺失已绑定字段时视为不一致），并使用核对后的身份原地重新接入（原 `herdr` 实例在探测与接入之间退出时不会新建会话），补发重连期间确认过的终端尺寸，确认远端接入进程在运行后才发布 `running` 状态。终端视图与对话视图保留同一个会话 ID、同一个终端 WebSocket 和同一条智能体列表记录（断开期间显示为**重连中**）。
- **管理员可见**：`reconnecting` 状态的会话继续计入每个用户的会话配额，在管理员的在线会话列表和用户详情中显示为**重连中**，管理员可以关闭它（`POST /api/admin/sessions/{id}/end`）。由于 `reconnecting` 期间无法连接远端主机，管理员结束重连中的 `tmux` 或 `herdr` 会话时只关闭 Corral 会话并停止重连（返回 `status: local_closed`、`remote_stopped: false`），远端 `tmux`/`herdr` 会话与其中程序仍在运行；管理界面与 `session.admin_end` 审计记录会如实说明。
- **与网关重启恢复衔接**：`reconnecting` 会话的已打开标签页心跳会继续；如果主机仍离线时网关重启，网关恢复后由启动恢复（`CORRAL_RESTORE_SESSIONS`）接手。

### 停止条件与审计记录

出现以下任一情况时，重连立即停止并记录明确原因：

- SSH 认证失败（`auth_failed`）
- 目标主机（或跳板机）的主机密钥与已固定的密钥不一致（`host_key_mismatch`）
- 断开后目标主机（或跳板机）的配置被修改，包括地址、端口、用户名、凭据或跳板机（`host_changed`，拨号后与接入前都会复核目标主机的 `ConnVersion`）
- 远端 `tmux` 或 `herdr` 会话已不存在，或已被同名的另一个会话取代（`session_not_found`）
- `tmux` 会话断开前从未完成不可变 `#{session_id}` 绑定（`identity_unbound`，直接进入 `lost` 而不进入 `reconnecting`）
- 用户关闭或结束会话、删除主机，或在最后一台在线设备上退出登录（包括管理员让所有设备退出登录，`no_login`，安装新连接前会在同一把锁下复核登录状态）
- 会话超出 `CORRAL_RECONNECT_WINDOW`（默认 `12h`；设为 `0` 关闭自动重连；重连循环、在途重连安装前检查与会话清理兜底机制都会执行，原因为 `window_exceeded`）

普通 shell 会话，以及没有保存凭据（`ask` 认证方式）或没有固定主机密钥的主机，不会自动重连，仍然立即进入 `lost` 状态。只有当重新接入的进程稳定运行（2 秒内未退出）后，才记为审计事件 `session.reconnect`（记录尝试次数与断开时长）；若接入后很快退出，改记为 `session.reconnect_failed`。放弃重连时，只有在会话尚未被用户或管理员关闭的情况下才记为 `session.reconnect_failed`（记录停止原因）。

### 已知限制

- 如果远端 `tmux` 服务恰好在「核对 ID」与「按 ID 接入」两条命令之间重启，并在同一套接字上重新分配到相同的 `$N`，Corral 可能接入到新建的会话。

## 退回终端诊断与汇总（`screen_fallback`）

当对话视图遇到无法被结构化卡片识别的等待画面并退回内嵌实时终端（`panel.waiting`）时，前端会向 `POST /api/telemetry/screen-fallback` 上报一条结构化形状记录（需要登录、按用户限速每分钟 30 次、请求体上限 8 KiB）。浏览器端会在每个标签页内存中按与网关完全一致的粗粒度结构签名做 10 分钟去重（最多缓存 64 条）后再发送。

网关以 `INFO` 级别写入消息为 `screen_fallback` 的结构化日志（同一粗粒度 `shape_hash` 在 10 分钟内合并日志，窗口结束后通过 `suppressed` 汇报被抑制的重复条数），同时通过有硬上限的异步后台工作协程（待写队列上限 1,024 种形状；满队列时淘汰次数最少且最久未出现的条目，累计丢弃计数并写入不含原文的 `screen_fallback_queue_evicted` 日志）将**每一次已接收上报**（含 10 分钟日志去重窗口内的重复上报）按 `shape_hash` 批量合并写入 SQLite（`0057_screen_fallbacks.sql`：`screen_fallbacks`、`screen_fallback_daily`、`screen_fallback_users`），保证累计次数如实计数、最近样本快照字段（`last_user_id`、`last_host_id`、`last_host_name`、`agent_version`、`fail_line`、`fail_index`、`fail_shape`、`shapes_json`、`lines`）作为整体原子更新（缺失字段覆盖为空），并在 3 秒关停总预算内落盘（预留至多 500 ms 用于取消与收尾，保证 `shutdown()` 返回前若仍有未落盘数据必已写入 `WARN` 写明形状数与累计次数）而不提前改写已提醒里程碑。

- **保留策略**：保留最近 **90 天**、最多 **1,000 种形状**（超出时优先清理最久未再出现的形状；`screen_fallback_users` 同步按自身 90 天 `last_seen_at` 清理，删除用户时一并删除其关联并置空 `screen_fallbacks` 主表对应的最近用户与主机字段，延迟写库批次也会跳过已删除用户的关联与身份字段而保留匿名累计次数），在启动时与每小时定时清理。
- **管理员提醒**：首次出现的新形状入库，或已有形状累计次数达到升级阈值（10、100、1,000…）时，复用现有管理员诊断通知通道（受**设置 → 系统设置 → 功能与默认项 → 对话页无法识别或回答被拒时通知管理员** / `reply_refusal_notify` 控制）向活跃管理员发送 `diagnostic` 类型通知（站内提醒、投递记录与「只显示标题」模式均展示为**诊断提醒** / **Diagnostic**，而非智能体「出错停止」），正文写明智能体、人话规则说明与发送时刻数据库中的最新累计次数；新形状先经 5 秒合并窗口再发送，两次通知间实施 **30 分钟全局最短间隔**（冷却期间新触发的形状与升级阈值会继续累积并在到点时合并为一条汇总通知）。读取最新次数、查询收件管理员与推进里程碑持 `writeMu` 与清空操作互斥（发送通知时不持锁），管理员查询完成后更新里程碑前会再次检查关停状态，先查管理员失败则放回队列重试、更新影响零行的记录不发通知且全为零时不占冷却时间；开关关闭时照旧推进里程碑但不发送。关停时仅落盘次数而不改写 `notified_milestone`；启动时自动将尚未通知的高里程碑记录载入队列并合并发送（若启动加载失败则由每小时清理顺带重试直至成功一次）。
- **管理后台与接口**：管理员可在**审计日志 → 退回终端记录**（`/admin/audit?tab=fallbacks`，手动切换标签时以 `replaceState` 同步地址，同时响应站内导航与 Web Push `open` 消息切换标签）中按智能体与人话原因筛选（加载期间保持筛选控件与原因标签挂载不丢键盘焦点；列表替换时凡 `last_seen_at` 或 `hit_count` 变化的记录自动作废详情缓存并重拉当前可见详情），查看规则代码、支持键盘聚焦滚动的失败行形状与标明为最近一次样本且严格按 `fail_index` 高亮失败行（为 `-1` 时不显示失败行标签）的等宽整屏形状，以及最近 14 天按天次数（`GET /api/admin/screen-fallbacks`、`GET /api/admin/screen-fallbacks/{hash}`），导出不含用户/主机信息的 JSON 测试样例（`GET /api/admin/screen-fallbacks/{hash}/export`），或确认后一键清空全部记录（`DELETE /api/admin/screen-fallbacks`，记入 `admin.screen_fallbacks_clear` 审计日志）。

**本接口、日志与数据库绝不包含任何画面文字内容。** 浏览器端发送前——以及服务端入日志与入库前作为纵深防御——都会将每一行折叠为纯结构形状签名：

- 所有汉字与字母折叠为 `A`；
- 所有数字折叠为 `9`；
- 任意一段连续的方块字符（`U+2580`–`U+259F`，中间可夹空格）折叠为单个 `#`，且去掉空白后只由图形或标点符号组成（不含字母、数字、汉字及其占位符，排除常规画框线分隔线/边框）的单行 6 段及以上或连续 5 行及以上图形区域整体折叠为单行 `#`（不保留行宽、段数与行数），避免 Unicode 方块（`█▀▄`）、ASCII（`##`/`**`）与圆点（`●●`）二维码或条形图留存；
- 仅保留画框线（`U+2500`–`U+257F`）与固定的界面符号白名单（`❯`、`→`、`←`、`↑`、`↓`、`·`、`•`、`●`、`☐`、`✔` 等）；其余所有标点（包括 `./_`、`!@#$%^&*` 等 ASCII 标点）一律折叠为 `#`，并剔除控制字符；
- 每行形状截断至最多 80 个字符；
- 服务端的 `agent` 与 `rule` 字段仅接受已知取值白名单，任何未知值在计算去重键与写日志前都会统一归并为 `other`。

日志字段说明：

| 字段 | 含义 |
| --- | --- |
| `agent` | 白名单化后的智能体类型（`claude`、`codex`、`opencode`、`gemini`、`agy`、`antigravity`、`devin`、`pi`、`unknown` 或 `other`）。 |
| `lines` | 画面去除末尾空行后的总行数。 |
| `rule` | 白名单化后的识别拒绝规则名（例如 `review_bad_tail`、`review_rule_before_menu`、`ask_bad_tail`、`ask_multiple_menus`、`no_matching_dialog` 或 `other`）。 |
| `fail_line` | 导致拒绝的对应行在扫描窗口中的 0 起始行号（不对应单行时为 `-1`）。 |
| `fail_index` | 失败行在 `shapes` 数组中的 0 起始下标（被裁掉或不对应单行时为 `-1`）。 |
| `fail_shape` | 该失败行的结构形状签名（仅含 `A`/`9`/`#`/白名单界面符号，≤ 80 字符，不含原文）。 |
| `shape_hash` | 基于粗粒度结构签名（白名单 `agent` + `rule` + 粗化 `fail_shape` + 按首次出现顺序去重后的末尾 12 个非空粗化行）计算的 16 位十六进制 SHA-256 前缀，同时用于 SQLite 归并和 10 分钟日志去重（去重表上限 1,024 项）。 |
| `shapes` | 画面尾部各行的形状签名数组（最多 30 行、每行 ≤ 80 字符，不含原文）。 |
| `user_id` | 上报该兜底事件的数字用户 ID。 |
| `count` | 网关启动以来累计接收的兜底上报总数。 |
| `suppressed` | 上一个 10 分钟去重窗口内同一 `shape_hash` 被抑制的重复次数。 |
