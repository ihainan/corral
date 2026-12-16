<!-- i18n-source: docs/api.md sha256:672f68428d8e -->
[English](../api.md) | **简体中文**

# 脚本接口（`/api/v1`）与 `corralctl`

Corral 在 `/api/v1` 下提供基于个人访问令牌（PAT）的 HTTP 接口，并配套独立命令行工具 `corralctl`，方便脚本与 CI 读取自己的主机、会话与智能体对话，并向运行中的智能体发送消息。

## 认证方式

1. 在浏览器中登录 Corral，打开**设置 → 账户与安全 → 访问令牌**。
2. 新建令牌：填写名称、选择权限档位（`read` 只读或 `write` 读写）与有效期（30 天、90 天、365 天或永不过期）。
3. 立即复制明文令牌（`crl_...`）。Corral 仅保存其 SHA-256 哈希值，关闭弹窗后无法再次查看。
4. 在每次 `/api/v1` 请求中通过 `Authorization` 请求头携带令牌：

```http
Authorization: Bearer crl_<随机数>
```

### 安全边界

- `/api/v1` 接口**仅接受** `Authorization: Bearer crl_...`，拒绝仅凭浏览器登录 Cookie 访问（返回 `401`）。由于不使用 Cookie，`/api/v1` 不做同源 `Origin` 校验。
- 既有的 `/api/*` 与 `/api/admin/*` 接口**不接受** Bearer 令牌（返回 `401`）。个人访问令牌永远无法访问管理后台、密码修改、两步验证、SSH 凭据或令牌管理本身。
- 所有 `/api/v1` 接口均严格限定为令牌所属用户自己的数据；尝试访问他人会话会返回 `404`。
- 账户门禁对个人访问令牌同样生效：处于待改初始密码（`password_change_required`）或未按组织策略开启两步验证（`mfa_required`）状态的用户，调用 `/api/v1` 或新建令牌（`POST /api/me/tokens`）都会返回 `403`。
- 每位用户最多可同时持有 **20** 个有效令牌。
- 令牌被吊销、已过期、所属用户被停用或删除，或管理员在**设置 → 系统设置**中关闭**允许个人访问令牌**后，令牌均立即失效（返回 `401`；关闭全局开关不会删除已有令牌记录，同时也会禁止新建令牌并返回 `403 tokens_disabled`）。
- 停用账户会永久吊销该用户的全部个人访问令牌（与清除浏览器登录会话在同一事务中完成）；重新启用账户后旧令牌不会恢复可用，需重新创建。
- 用户自行修改密码或管理员为其重置密码时，该用户的全部个人访问令牌会自动吊销。
- 每次 `/api/v1` 调用——包括有效令牌触发的拒绝访问（`403`、`404`，以及按每令牌每分钟最多记录 1 条节流的 `429`），以及能查到记录但已过期或已吊销的令牌触发的 `401`（按每令牌每分钟最多记录 1 条节流，原因记为 `token_expired` 或 `token_revoked`）——均会写入审计日志，注明 `auth: "token"`、`token_id` 与 `token_name`（绝不记录明文令牌或未通过校验的原始 `pane` 字符串）。无法识别的令牌（`401`）不写入审计数据库，仅按来源 IP 每分钟最多记录一条告警日志且不含令牌内容。`last_used_at` 写库按单个令牌每分钟最多更新一次进行节流。
- `/api/v1` 请求体大小上限为 **1 MiB**；`pane` 必须符合会话对应的 `herdr` 或 `tmux` 窗格格式（长度不超过 64 字符），`send` 消息正文沿用网页输入框 **100 KiB** 上限（1 MiB 请求体上限用于容纳 JSON 转义膨胀）。

### 已知限制

- **`corralctl read` 原样输出对话内容**：`corralctl` 会对 `stderr` 的帮助与错误输出脱敏，但 `read`（纯文本与 `--json` 模式）会向 `stdout` 原样打印对话内容；若对话本身包含令牌，将直接显示。
- **将令牌误填进 `pane` 字段**：写审计前会按 `herdr`/`tmux` 窗格格式（最长 64 字符）校验 `pane`，但 `herdr` 窗格格式允许 64 字符内的字母、数字与下划线，因此把令牌误填进 `pane` 时仍可能通过格式校验并进入审计日志。
- **单分片跟踪容量上限（每分片 625 条）**：内存中的限流表与 `last_used_at` 节流表均设 10,000 条硬上限并分为 16 个分片（每分片 625 条）。同一分钟内若某分片已占满 625 个活跃令牌（通常需要整个实例上万个令牌同时活跃才会触发），落入该分片的新出现令牌会收到 `429`，直至空闲记录过期清理。
- **吊销或全局关闭时正在进行中的 `send`**：吊销令牌或全局关闭个人访问令牌开关后，所有新的 `/api/v1` 请求会立即被拒绝；但若某次 `POST /api/v1/sessions/{id}/send` 请求已通过鉴权并进入远程 SSH 发送流程，进行中的该次发送不会被中途取消，仍可能落地完成。

## 权限档位

| 权限档位 | 允许调用的接口 |
|---|---|
| `read` | `GET /api/v1/me`、`GET /api/v1/hosts`、`GET /api/v1/sessions`、`GET /api/v1/sessions/{id}/conversation` |
| `write` | 包含 `read` 全部权限，另加 `POST /api/v1/sessions/{id}/send` |

使用 `read` 令牌调用写接口会返回 HTTP `403` 与错误码 `insufficient_scope`。

## 限流

每个个人访问令牌享有独立的滑动窗口限流：**每分钟最多 120 次请求**。超出上限时返回 HTTP `429`、错误码 `rate_limited` 以及 `Retry-After` 响应头（秒）。

## 接口说明

所有接口均返回 JSON（`Content-Type: application/json; charset=utf-8`）。

### `GET /api/v1/me`

权限：`read`

返回令牌所属用户的基本信息及当前令牌元数据。

响应示例（`200 OK`）：

```json
{
  "id": 2,
  "username": "alice",
  "display_name": "Alice",
  "role": "member",
  "token": {
    "id": 14,
    "name": "ci-runner",
    "prefix": "crl_aB3x",
    "scope": "write",
    "expires_at": 1775001600
  }
}
```

### `GET /api/v1/hosts`

权限：`read`

返回令牌所属用户保存的 SSH 主机列表。

响应示例（`200 OK`）：

```json
[
  {
    "id": 1,
    "name": "devbox",
    "address": "10.0.0.5",
    "port": 22,
    "username": "ubuntu",
    "persistence": "herdr",
    "created_at": 1764547200
  }
]
```

### `GET /api/v1/sessions`

权限：`read`

返回令牌所属用户当前打开的会话列表，包含每个窗格上检测到的智能体种类与实时状态（`working`、`blocked`、`idle`、`done`、`exited` 等）。

响应示例（`200 OK`）：

```json
[
  {
    "id": "s_9f8e7d6c",
    "host_id": 1,
    "host_name": "devbox",
    "state": "running",
    "persistence": "herdr",
    "mux_session": "main",
    "display_name": "",
    "title": "devbox",
    "created_at": 1765000000,
    "panes": [
      {
        "pane_id": "w1:p1",
        "agent": "claude",
        "status": "working",
        "title": "Refactor API",
        "cwd": "/home/ubuntu/repo",
        "workspace": "main",
        "since": 1765000123000
      },
      {
        "pane_id": "w1:p2",
        "agent": "codex",
        "status": "blocked",
        "title": "Run tests",
        "workspace": "main",
        "wait_kind": "approve"
      }
    ]
  }
]
```

### `GET /api/v1/sessions/{id}/conversation?pane=<窗格>`

权限：`read`

复用网页对话视图的读取逻辑，返回指定会话与窗格中整理后的公开对话条目，不暴露前端内部同步字段。

- `pane`：对 `tmux` 可选（省略时读取活动窗格）；对 `herdr` 或指定的 `tmux` 窗格，请传入 `GET /api/v1/sessions` 返回的 `pane_id`。

响应示例（`200 OK`）：

```json
{
  "session_id": "s_9f8e7d6c",
  "pane": "w1:p1",
  "available": true,
  "agent": "claude",
  "conversation": "11111111-1111-1111-1111-111111111111",
  "target": "t1_x9K2mP7qR4sT8vW1yZ3aB5cD6eF7gH8iJ9kL0mN1oP2",
  "agent_status": "idle",
  "title": "Refactor API",
  "entries": [
    {
      "seq": 1,
      "role": "user",
      "ts": "2026-12-07T06:00:00Z",
      "parts": [
        { "kind": "text", "text": "运行单元测试并总结失败项。" }
      ]
    },
    {
      "seq": 2,
      "role": "assistant",
      "ts": "2026-12-07T06:00:12Z",
      "parts": [
        {
          "kind": "tool",
          "tool": {
            "name": "Bash",
            "title": "Run unit tests",
            "detail": "go test ./...",
            "done": true,
            "result": "ok  github.com/example/app"
          }
        },
        { "kind": "text", "text": "全部单元测试已通过。" }
      ]
    }
  ]
}
```

### `POST /api/v1/sessions/{id}/send`

权限：`write`

向指定窗格中运行的智能体发送一条消息，完整复用网页对话视图的发送逻辑与全部安全校验。

为防止读取对话之后、发送消息之前窗格里更换了智能体或切换了对话导致发错目标，建议脚本先调用 `GET /api/v1/sessions/{id}/conversation?pane=<窗格>` 读取当前对话，并在 `send` 请求体中带上返回的不透明 `target` 字符串（或 `conversation` ID）。若窗格内运行的智能体进程或对话已变化，Corral 会拒绝发送并返回 HTTP `409` 与错误码 `agent_changed`。

请求体：

```json
{
  "pane": "w1:p1",
  "text": "请为限流逻辑补充一个回归测试。",
  "target": "t1_x9K2mP7qR4sT8vW1yZ3aB5cD6eF7gH8iJ9kL0mN1oP2"
}
```

- `pane`（必填）：合法的 `herdr` 或 `tmux` 窗格标识（最长 64 字符）。
- `text`（必填）：非空 UTF-8 消息正文，最长 100 KiB。
- `target`（可选，推荐）：`GET /api/v1/sessions/{id}/conversation` 返回的不透明目标校验串。
- `conversation`（可选）：`GET /api/v1/sessions/{id}/conversation` 返回的预期对话 ID。

响应示例（`200 OK`）：

```json
{
  "ok": true
}
```

## 错误格式与错误码

错误响应沿用 Corral 标准 JSON 格式：

```json
{
  "error": "insufficient_scope",
  "message": "this token does not have write scope"
}
```

| HTTP 状态码 | 错误码 | 说明 |
|---|---|---|
| `400` | `bad_request` | JSON 格式错误、包含未知字段或窗格标识无效 |
| `400` | `text_invalid` | 消息内容为空或包含不允许的字符 |
| `400` | `text_too_long` | 消息超出输入框长度限制 |
| `401` | `unauthorized` | 缺少或无效的 Bearer 令牌、令牌已过期/已吊销、用户已停用/已删除，或仅携带 Cookie |
| `401` | `token_disabled` | 管理员已全局关闭个人访问令牌 |
| `403` | `insufficient_scope` | 当前令牌缺少 `write` 权限 |
| `403` | `password_change_required` | 账户尚未修改初始/临时密码，需先完成改密 |
| `403` | `mfa_required` | 管理员启用了强制两步验证（`require_totp`），账户尚未开启两步验证 |
| `403` | `pane_not_in_session` | 请求的 `tmux` 窗格不属于该会话 |
| `404` | `not_found` | 会话不存在或属于其他用户 |
| `409` | `agent_changed` | 窗格中的智能体进程或对话相对读取 `target` / `conversation` 时已发生变化 |
| `409` | `check_failed` | 短暂重试后仍无法确认窗格中的智能体状态，因此未发送 |
| `409` | `unsupported` / `no_agent` / `agent_busy` / `waiting` | 会话非 `herdr`/`tmux`、窗格内无运行中的智能体，或智能体当前无法接收消息 |
| `413` | `too_large` | 请求体超过 `/api/v1` 的 1 MiB 上限 |
| `429` | `rate_limited` | 令牌触发每分钟 120 次限流（详见 `Retry-After` 响应头） |
| `502` | `host_error` | 目标主机未通过 SSH 响应 |

## `corralctl` 命令行

`corralctl` 为纯 Go 标准库编写的独立二进制文件，随 `corral` 一并构建并包含在发布归档中。

### 登录与配置

```sh
# 验证令牌并将配置写入 ~/.config/corral/cli.json（权限 0600）
corralctl login --url https://ssh.example.com --token crl_...

# 也可通过环境变量提供
export CORRAL_URL=https://ssh.example.com
export CORRAL_TOKEN=crl_...
corralctl login
```

全局参数：`--json`（原样输出 JSON）、`--url`、`--token`、`--config <路径>`、`--insecure-http`（显式允许对非本机地址使用明文 `http://`）。优先级：命令行参数 > `CORRAL_URL` / `CORRAL_TOKEN` > `~/.config/corral/cli.json`。

#### CLI 传输与凭据保护

- **令牌与保存地址绑定**：`cli.json` 中的令牌与规范化后的保存地址（`scheme + host + port + 路径`，去掉末尾 `/`）绑定。若通过 `--url` 或 `CORRAL_URL` 切换到不同主机或路径而未同时显式传入 `--token` / `CORRAL_TOKEN`，`corralctl` 会直接报错退出，不发送请求。
- **远程地址默认拒绝明文 `http://`**：仅允许 `localhost`、`127.0.0.1`、`::1` 使用明文 `http://`；其他主机必须使用 `https://`，或显式传入 `--insecure-http`。
- **不跟随 HTTP 重定向**：`corralctl` 不会跟随任何 `3xx` 重定向；遇到重定向时会立即中止并提示目标地址已变化，避免令牌被转发到其他主机。
- **配置文件安全读写**：写入配置时在同目录使用 `0600` 权限随机名临时文件刷盘后原子替换（新建配置目录为 `0700`）。读取已有配置时若权限宽于 `0600`，`corralctl` 会拒绝使用并提示执行 `chmod 600 <路径>`。
- **输出自动脱敏**：令牌不会注册为任何参数默认值，且帮助与错误输出中的令牌明文与 `crl_...` 会自动脱敏。

### 子命令

```sh
corralctl hosts
corralctl sessions
corralctl sessions --json
corralctl read <会话ID> [--pane <窗格ID>]
corralctl read <会话ID> --pane <窗格ID> --json
corralctl send <会话ID> --pane <窗格ID> "请运行测试套件"
printf '检查 git 状态\n' | corralctl send <会话ID> --pane <窗格ID> -
corralctl wait <会话ID> --pane <窗格ID> [--timeout 30m] [--interval 2s]
```

推荐脚本采用「先 `read` 再带 `--expect` 发送」的方式，避免发给已更换的智能体或新对话（显式传入空 `--expect ""` 会直接报错退出）：

```sh
target=$(corralctl read <会话ID> --pane <窗格ID> --json | jq -r '.target // empty')
if [ -z "$target" ]; then
  echo "窗格中无可用智能体目标" >&2
  exit 1
fi
corralctl send <会话ID> --pane <窗格ID> --expect "$target" "请运行测试套件"
```

### `wait` 退出码

`corralctl wait` 会持续轮询 `GET /api/v1/sessions`，直到目标窗格上的智能体状态不再是 `working`：

| 退出码 | 含义 |
|---|---|
| `0` | 智能体已结束工作（`idle` 或 `done`） |
| `1` | 请求、鉴权或参数错误 |
| `2` | 智能体处于 `blocked` 状态（等待用户输入或审批） |
| `3` | 智能体已退出（`exited` / `ended`），或会话/窗格已消失 |
| `124` | 等待超时，智能体仍处于 `working` |
