<!-- i18n-source: docs/hosts.md sha256:a77524d41297 -->
[English](../hosts.md) | **简体中文**

# 主机要求与能力

本文档说明各项 Corral 功能对目标主机的依赖要求，对比 `herdr`、`tmux` 与普通 shell 之间的能力差异，并列出当前 `tmux` 及运行环境的限制。

## 主机要求

使用基础 SSH 终端访问时，目标主机无需预先安装任何软件。其他功能依赖以下主机组件：

### SSH 与 SFTP

- **OpenSSH（`sshd`）**：网关可直接访问（或经由单跳跳板机访问）的标准 SSH 服务。
- **SFTP 子系统**：用于文件浏览器、拖拽与粘贴上传文件、未启用 `corrald` 时读取智能体 JSONL 日志、一键安装 `herdr` 以及安装 `corrald`。标准 OpenSSH 安装默认启用该子系统；主机能力诊断会直接探测 SFTP 可用性，被禁用时在各受影响功能中统一报告 `sftp_unavailable`。
- **转发权限（`AllowTcpForwarding` 与 `AllowStreamLocalForwarding`）**：端口转发依赖 `AllowTcpForwarding`，而 `herdr`、`corrald` 与 VS Code Unix 套接字依赖 `AllowStreamLocalForwarding`（`direct-streamlocal@openssh.com`，OpenSSH 默认启用）。主机诊断会直接探测 Unix 套接字转发；端口转发遇到 `administratively prohibited` 时会直接提示检查对应的 `sshd_config` 配置项。
- **通道上限（`MaxSessions`）**：Corral 将每条 SSH 连接的并发 `"session"` 通道数限制为 `CORRAL_SSH_MAX_SESSIONS`（默认 `9`，比 OpenSSH 默认的 `MaxSessions 10` 预留 1 个余量）。转发通道（`direct-tcpip` 与 `direct-streamlocal@openssh.com`）不计入此上限。
- **跳板机**：用作跳板机的主机必须使用已保存的凭据（不能设为*每次输入密码*）、具有已验证并记录的主机密钥指纹、自身不能再配置跳板机，且其 `sshd_config` 必须允许 TCP 转发（`AllowTcpForwarding yes`）。在测试/保存主机或选择跳板机时可直接完成指纹验证与记录。
- **主机密钥指纹核对**：首次向尚未信任的主机发送凭据前（包括主机测试与保存、打开终端会话、安装公钥以及一键安装 `herdr`），Corral 会在 SSH 握手阶段暂停并展示主机密钥指纹供核对；测试通过时核对过的指纹会在保存主机时立即记录。
- **工作台正式主机采用可持续 SSH 凭据**：新添加的正式工作台主机须使用可持续的已保存凭据——**SSH 密钥**（支持输入一次密码自动将 Corral 公钥安装至 `~/.ssh/authorized_keys` 而不保存密码）或在安全策略允许时使用**已保存密码**。历史遗留的「每次输入密码」主机仍可手动打开并在界面提示一键切换为密钥认证；若仅需临时连接一台主机且不保存记录与凭据，可直接使用 `/t` 独立临时 SSH 终端。
- **SSH 交互式认证（多因素验证码 / 强制修改密码）**：Corral 支持公钥认证、已保存密码、一次性密码自动安装公钥以及标准的单次 `keyboard-interactive` 密码提示。不支持 SSH 登录过程中的验证码（OTP/2FA/Duo 等）或强制修改密码交互；请改用 SSH 密钥登录，或先使用常规 SSH 客户端完成密码修改。

### 操作系统与 `/proc`

- **带可读 `/proc` 的 Linux**：智能体发现、前台进程校验、工作目录识别、后台命令/子智能体追踪以及对话日志关联需要读取 `/proc/<pid>/stat`、`/proc/<pid>/cmdline`、`/proc/<pid>/environ`、`/proc/<pid>/cwd`、`/proc/<pid>/fd` 与 `/proc/stat`。
- **非 Linux 主机（macOS、BSD）**：支持 SSH 终端、`tmux` 与 `herdr` 会话接入、SFTP 文件浏览与端口转发。由于不存在 `/proc/self/stat`（`noproc`），不支持智能体发现与结构化对话。

### 终端复用器

- **`herdr`（智能体工作台推荐）**：要求 **`herdr >= 0.9.5`**。Corral 通过 SSH `direct-streamlocal@openssh.com` 连接 `herdr` 的 Unix 控制套接字（需要 `AllowStreamLocalForwarding`，OpenSSH 默认启用）。Corral 内置经校验的 `linux-amd64`、`linux-arm64`、`darwin-amd64` 与 `darwin-arm64` 平台 `herdr 0.9.5` 二进制，无需 root 权限或主机联网即可一键安装；详见[一键安装 `herdr`](herdr-install.md)。若在 `PATH` 中找到了 `herdr` 但无法正常运行或读取有效版本号，Corral 会将其判定为无法运行并提供重新安装。
- **`tmux`**：`PATH` 中任意现代版本 `tmux` 二进制（调用时使用 `tmux -u`；完整智能体检测建议 `tmux >= 3.0`）。Corral 在能力探测、会话发现以及 `tmux`/`herdr` 启动时统一使用登录 shell 的 `PATH` 加常见用户 bin 目录（`$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin`）。

### 远端 `python3` 与 `sqlite3`

Corral 在 Linux 目标主机上以隔离模式（`python3 -I`）调用 Python 标准库 `sqlite3` 模块的只读模式（`?mode=ro`），支撑多项智能体工作台能力：

- **OpenCode 与 Devin CLI 对话**：用于查询其 SQLite 会话数据库。若主机缺少 `python3`，Corral 会报告 `no_reader`，无法渲染 OpenCode 或 Devin 对话；若已安装 `python3` 但缺少标准库 `sqlite3` 模块，Corral 会立即报告 `no_sqlite3`（不再持续重试）并说明安装方法。
- **会话列表、元数据与搜索**：用于列出和搜索 Codex、Antigravity CLI、OpenCode 与 Devin 的历史对话；读取 Antigravity 窗格标题与数据库报错；读取 Devin 模型与额度缓存；读取 OpenCode 默认模型配置；以及检查 Codex 窗格元数据。若主机缺少 `python3`，历史搜索会返回 `no_python3` 并展示安装命令而非显示空列表；SQLite 读库失败或缺少 `sqlite3` 模块时也会按智能体给出明确警告。
- **Claude Code、Codex、Antigravity CLI 与 Pi 日志**：主对话日志为 JSONL 文件，通过 SFTP/exec（或 `corrald`）读取。建议在所有运行编程智能体的 Linux 主机上安装 `python3`（在单独拆包的发行版上还需安装 `python3-sqlite3`）。

### 可选主机辅助进程（`corrald`）

- **支持平台**：仅限 Linux `amd64` 与 `arm64`。
- **前提条件**：已保存主机凭据、按主机明确获得用户授权，以及 OpenSSH Unix 套接字转发（`direct-streamlocal@openssh.com`）。启用 `corrald` 时会先同步校验 SSH 连接前提：对于尚未固定主机密钥的新建主机，或没有活动会话的「每次输入密码」主机，会直接提示先打开一个终端会话，而不再在后台记为连接中断。
- **运行行为**：以用户自身账户非特权运行（安装于 `~/.local/lib/corral/`，套接字位于 `~/.local/state/corral/corrald/<machine-id>/corrald.sock`），提供即时的 `herdr` 与智能体状态更新，并降低 SSH `"session"` 通道压力。在无网关连接满 10 分钟后自动退出。
- **自动更新与权限范围变化**：当网关携带的新版 `corrald` 未超出已授权范围，或仅新增**低风险读取项**——新的编程智能体会话日志（`reads:agent-logs:<agent>`）、新的窗格屏幕读取（`reads:pane-screen:<kind>`），或不似密钥的环境变量（`reads:env:<NAME>`，变量名不区分大小写不包含 `TOKEN`、`KEY`、`SECRET`、`PASS`、`PRIVATE`、`CERT`、`AUTH`、`CREDENTIAL`、`COOKIE`、`SESSION_ID`）时，会自动完成热更新；更新完成后会自动更新主机已保存的权限清单、写入 `corrald.scope_auto_extended` 系统审计日志（操作者为 `system`）、在全应用顶部提示条中展示可关闭的通知（开启推送/Webhook 时额外发送一次通知），并在主机设置页面的**自动新增的读取范围**中附日期列出。凡涉及**高风险新增项**——清单 schema 升级、新增操作（actions）、写入（writes）、出站目标（egress）、资源预算上调、可选能力（optional）、其他读取类别（如 `proc`）或疑似包含密钥的环境变量名——仍会暂停更新并等待用户确认，同时通过全应用顶部横幅以及按主机和目标版本去重的 Web Push/Webhook 通知提醒。
- **已知限制**：
  - 网关只检查附着在自身上的主机；多个网关共享同一台主机时，附着在其他网关上的主机不在检查范围内。
  - 若网关在提交授权范围变更与写入或发送通知之间停止，该次通知可能会丢失。
  - 沿用相同版本号字符串与能力清单的新发布不会再次通知。

### 主机可用功能级别

Corral 将每台主机的能力汇总为三个可用功能级别：

| 可用功能 | 判定条件 |
|---|---|
| **完整** | 带可读 `/proc` 的 Linux 主机 + 已保存凭据 + 可正常运行的 `herdr` + `corrald` 运行中 |
| **标准** | 带可读 `/proc` 的 Linux 主机 + 已保存凭据 + 可正常运行的 `herdr` 或 `tmux >= 3.0`（未运行 `corrald`） |
| **基础** | 非 Linux 主机（macOS / BSD，仅支持终端与文件）、`/proc` 不可读、仅普通 shell、无可用 `herdr` 且 `tmux < 3.0`、无可用 `tmux` 且 `herdr` 无法运行、*每次输入密码*认证，或已保存的凭据无法解密 |

## 会话能力对比

Linux 主机上支持的编程智能体包括：**Claude Code**（`claude`）、**Codex**（`codex`）、**OpenCode**（`opencode`）、**Antigravity CLI**（`agy`）、**Devin CLI**（`devin`）与 **Pi**（`pi`；对话视图为只读，回复需在终端中输入）。

各智能体经过测试的版本，以及使用更新版本时的行为，见[智能体版本](#智能体版本)。

| 能力 | `herdr` 会话 | `tmux` 会话 | 普通 shell |
|---|---|---|---|
| 浏览器断开后继续存活（最长 `CORRAL_DETACH_TIMEOUT`） | 支持 | 支持 | 支持 |
| 网关重启后存活并自动重连（需已保存凭据） | 支持（打开已停止会话时自动重启） | 支持 | 不支持（网关停止即结束） |
| 主机休眠或断网后由网关自动重连（需已保存凭据、已固定主机密钥，且 `CORRAL_RECONNECT_WINDOW` 大于 0） | 支持（原地重新接入；智能体列表显示**重连中**） | 支持（原地重新接入） | 不支持（立即以已断开结束） |
| 显示在智能体列表中并具备逐窗格实时状态（**等你处理**、**工作中**、**空闲**、**已完成**） | 支持（后台轻量自动发现主机上的多个 `herdr` 实例而无需为每台主机常驻 PTY，并覆盖已打开会话） | 支持（Linux 上后台轻量自动发现默认套接字、主机自定义套接字及运行着编程智能体的 `tmux` 套接字；纯 shell 会话分流至 `/t` 终端页） | 不支持（归入 `/t` 终端页） |
| 父子子智能体嵌套与后台任务计数 | 支持 | 在对话视图打开期间显示后台任务（无跨窗格子智能体树） | 不支持 |
| 结构化对话视图（轮次、工具调用、差异、搜索、导出） | 支持（Linux 上任意智能体窗格） | 支持（Linux 上已打开 `tmux` 会话中的任意智能体窗格） | 不支持 |
| 不抢占终端焦点的输入框直接发送 | 支持（校验目标窗格前台进程） | 支持（已打开 `tmux` 会话中的任意窗格；校验目标窗格前台进程） | 不支持 |
| 对话视图中的权限审批与提问卡片 | 支持（在卡片内直接渲染并作答；请求在途时禁用按键控件，多选勾选状态与实时终端画面保持同步） | 支持（已打开 `tmux` 会话任意窗格均可在卡片内直接渲染并作答，按键发送前校验服务器/会话/窗格身份） | 不支持 |
| 后台 Web Push 与 Webhook 提醒（等你处理/出错停下） | 支持（点开通知进入审批卡片） | 支持（Linux 上已打开的 `tmux` 会话；点开通知进入审批卡片） | 不支持（仅终端响铃 / OSC 提醒） |
| 多窗格 / 工作区 / 标签页操作（聚焦、放大、重命名窗格、关闭窗格、在窗格内新建智能体） | 支持 | 有限支持（会话重命名/结束；从已有会话新建智能体会创建独立的 `tmux` 会话，而在「新智能体」中直接新建 `tmux` 会话时会在该新建会话内启动） | 不支持 |
| 会话侧栏中的实时窗格终端 | 支持（通过 `/api/sessions/{id}/pane-ws` 共享多端 WebSocket PTY，具备单主控租约与只读端自动应答隔离，不可用时自动回退为轮询快照） | 轮询屏幕快照加逐键发送（通过 `tmux capture-pane` / `tmux send-keys`，并提供**打开完整终端**按钮；`/api/sessions/{id}/pane-ws` 仅限 `herdr`） | 不支持 |
| `@` 文件补全基准目录 | 窗格当前工作目录 | 窗格当前工作目录 | 用户主目录（`$HOME`） |
| 完整终端、SFTP 文件浏览器、拖拽/粘贴上传、端口转发、VS Code、录像、实时旁观 | 支持 | 支持 | 支持 |

### 智能体版本

Corral 读取各智能体的会话日志；对于对话框（权限请求、提问、菜单），还会读取智能体的屏幕。这两者都可能随智能体版本变化，因此按版本范围说明支持情况：

| 智能体 | 测试覆盖的版本 | 说明 |
|---|---|---|
| Claude Code | 2.1.330 及以后 | 提问对话框（`AskUserQuestion`）在 2.1.340 改版；新旧两种布局（含窄至 36 列、底部提示折成多行或省略 `↑/↓ to navigate` 的窗格、题头滚出可视区的多选菜单，以及旧布局光标停在 `Chat about this` 的画面）均有 `testdata/screens/` 与 `internal/convo/testdata/ask-draft-narrow/` 中的录制屏幕测试，并有针对真实命令行的端到端测试。启用 `corrald` 的 `permission_hook` 时走结构化卡片；退回读屏卡片与 `herdr` 回复对话框时，会在读取屏幕时绑定待审批 `tool_use`（或释放的子智能体）实例编号，对照会话 JSONL 日志核对实例与命令/提问正文（SSH 回退路径及携带 `instance_id` 的自定义文本 `fill` 请求也会在主机侧原子核对），核对屏幕摘要或语义状态（含滚动视口与 36–100 列下草稿折行等价比对），并在发送回车或单数字键（`1`–`9`）前校验屏幕上的目标选项。若终端里的「Type something」行已输入尚未提交的草稿，Corral 仍会照常展示提问卡片、按终端宽度拼回折行后的草稿并提示其已在终端里输入——在 2.1.340 及以上的新版单选布局中，卡片还会额外提醒「选择其他选项时，终端里的这段原文会作为备注一起发送」（这是 Claude Code 原生行为；2.1.33x 旧布局不会附带，多选则会正常勾选提交）；多步作答（含单选点选其他普通选项与多选勾选/提交）全程固定点击那一刻的快照（`instance_id`、按折行等价比对的草稿原文——仅多选题剥离复选框前缀——以及可见选项勾选状态），一旦终端发生意外变化便立即停下且不再发送后续按键（刷新卡片同时保留用户在卡片中改写的文字，并按缓存内容与终端草稿的差异同步多选「选好了」与「用这个答案」的编辑状态）。选择其他选项时会先用方向键移出草稿行或 `Chat about this` 再确认（绝不向草稿里直接发单数字键）；未修改预填草稿时直接提交而不再清空重填；改写草稿时在 `corrald`、`tmux`、`herdr` 与 SSH 通道均会先核对光标位于自定义行且实例一致，再按「每次请求最多一个 `Ctrl+U`」（首轮 `Ctrl+E` + `Ctrl+U`，后续每轮仅一个 `Ctrl+U`，上限 40 轮）逐次清空折行草稿（每步重读并核对草稿严格变短为上一轮前缀，中途用户在终端打字即立即停发，且拒绝单独的 `Ctrl+E` 或多个 `Ctrl+U` 的批发送）并重新输入。若远端主机运行的旧版 `corrald` 未声明 `reply_own_draft` 能力，网关不会发送 `Ctrl+E`/`Ctrl+U`：当该旧版 `corrald` 支持语义校验（`reply_semantic_gate`）时，已有草稿的卡片会禁用全部选项与提交按钮并提示更新辅助进程或到终端里回答（保留「终端」链接并在网关侧拒绝该草稿卡片回复）；更早的非语义校验版本仍展示只读草稿并提示更新组件或在终端修改（新版单选布局同样附带备注说明；无草稿时的全部行为与旧版保持一致）。在无会话日志的 2.1.340 及以上布局中，单选草稿若光标已移回其他选项，或无法从屏幕上区分最后一项是真实选项还是草稿时，会安全退回终端显示。 |
| OpenCode | 1.x、2.2.6、2.5.1 | 2.x 把会话移到了新的会话数据库，2.5 起工具调用一开始就会写入记录；两种格式都有测试覆盖，并在 `tmux` 和 `herdr` 主机上针对真实命令行做过端到端测试。使用 `herdr` 时，OpenCode 2.5 及以后需要 `herdr` 0.9.5 或更高版本：OpenCode 2.5 会拒绝加载旧版 `herdr` 自带的插件，窗格状态因此无法上报（主机诊断会提示 `herdr_too_old`）。2.x 启用 `corrald` 时走结构化权限/表单卡片，否则退回终端屏幕路径，按高亮项核对横排权限菜单（`Allow once` / `Always allow` / `Reject`）后再发送回车。 |
| Codex、Antigravity CLI、Devin CLI、Pi | Corral 发布时的当前版本 | 有录制的屏幕与日志测试；更早的版本不单独测试。走读屏卡片时：**Codex**（未走 `corrald` app-server 通道时）与 **Antigravity CLI** 会核对屏幕摘要、提示正文（包括 Codex `Implement this plan?` 上方的计划正文）及屏幕菜单选项——按回车前复核高亮项，发送单数字键（`1`–`9`）前从屏幕文字核对印出的选项编号及所点选项名称，不另行对照独立日志核对命令正文；**Devin CLI** 会核对屏幕摘要、将按键序列与解析出的屏幕选项精确匹配，并在按回车前复核高亮选项与作用域；**Pi** 在对话视图中为只读。 |

使用比上述更新的版本时：

- **无法清晰识别的对话框不会被猜测作答。** 读屏卡片无法解析菜单或无法在实时屏幕上核对所点选项时，会拒绝发送并提示在终端里操作；选择类按键（回车与单数字键 `1`–`9`）仅在核对屏幕选项一致后才发送，`Esc` 等非选择按键仍要求屏幕摘要未变化。
- **对话视图照常可用**，只要日志格式没有变化（通常如此）。
- **遇到退回终端的对话框，请连同智能体版本（`claude --version`）一起反馈。** 新布局的支持会附带它的录制屏幕一起加入，此后一直有测试覆盖。

## `tmux` 限制

`tmux` 会话是持久化终端访问的一等公民，但在智能体工作台中相比 `herdr` 存在以下限制：

- **轻量多套接字自动发现与纯 shell 分流**：在带可读 `/proc` 且已配置可持续凭据的 Linux 主机上，Corral 通过轻量主机观测机制（零常驻 PTY）自动发现运行中的多实例 `herdr` 与 `tmux` 会话（含默认套接字、主机自定义套接字及检测到编程智能体的套接字）。运行编程智能体的窗格会自动呈现在智能体工作台并支持按需接入，纯命令行 shell 则整齐归入**终端**（`/t`）页而不干扰智能体列表。
- **无单窗格直连 WebSocket PTY**：在对话侧栏与内嵌终端面板中，`tmux` 窗格使用轮询 ANSI 屏幕快照（`tmux capture-pane`）与逐键发送（`tmux send-keys`），而非实时流式 PTY（`/api/sessions/{id}/pane-ws` 对非 `herdr` 会话返回 HTTP `409`）。需要完整交互式终端时请点击**打开完整终端**。
- **无跨窗格子智能体树**：跨窗格父子子智能体嵌套仅支持 `herdr`；`tmux` 会话仍支持逐窗格状态、结构化对话、审批卡片与 Web Push/Webhook 提醒。
- **自定义服务器套接字**：每台主机可在**编辑主机 → 高级 → tmux 套接字**中配置自定义 `tmux` 套接字：可以填套接字名称（以 `-L <name>` 传入，须匹配 `[A-Za-z0-9_.-]{1,64}` 且不以 `-` 开头），也可以填绝对路径（以 `-S <path>` 传入，以 `/` 开头，最长 100 字节，不得包含控制字符、`\` 或 `,`；上限来自 `sockaddr_un.sun_path`，Linux 为 108 字节、macOS 为 104 字节，均含结尾的 NUL）。留空则使用当前用户的默认 `tmux` 服务器。每个已打开的 `tmux` 终端都会记录其打开时实际使用的套接字（包括默认套接字），此后修改主机的 `tmux` 套接字只影响新打开的会话，已打开终端及其监视器、对话读取与发送、重启恢复、**再开一个标签**以及从该终端新建的智能体仍沿用各自记录的套接字；`herdr` 会话及其别名不受 `tmux` 套接字变化影响。
- **任意会话名称**：主机上已有的 `tmux` 会话，只要名称是不含控制字符、不超过 256 字节的 UTF-8 文本（包括空格、`$`、`%`、`#`、结尾的 `;`、以 `-` 开头的名称和非 ASCII 字符），都可以列出、接入和恢复。Corral 内部用不可变的 `#{session_id}`（`$N`）定位会话，不拼接基于名称的目标。在 Corral 中新建或重命名会话时，含 `#` 的名称（`tmux` 会把它当作格式串展开）和以 `;` 结尾的名称（`tmux` 命令解析会丢掉它）会被拒绝；`.` 和 `:` 会先替换为 `_` 再交给 `tmux`（与 `tmux 3.1+` 的行为一致，并兼容 `tmux 3.0a`）。
- **会话列表分页**：主机打开选择器不再只显示前 100 个 `tmux` 会话。未打开的 `tmux` 会话超过 10 个时，选择器显示搜索框，并可通过**显示更多**每次再加载 **100** 个（`herdr` 会话仍以 100 个为上限）。
- **已知的 `tmux` 套接字与版本限制**：
  - **符号链接套接字被改指向**：如果 `-S` 套接字路径是符号链接，并且在终端打开后被改为指向另一个 `tmux` 服务器，结束或重命名该会话时可能作用于新的服务器。
  - **`tmux <= 3.0` 中名称含换行**：在 `tmux` 3.0 及更早版本中，名称包含换行符的会话显示时会被截断。
  - **共享套接字的访问**：绝对路径 `-S` 套接字能否连接，取决于 Unix 文件权限和 `tmux` 的 `server-access` 控制；指向共享的 `tmux` 服务器时，Corral 以所连接的 SSH 用户身份操作它。
  - **`-L` 名称与 `-S` 路径锁名不同**：同一个 `tmux` 服务器若分别以 `-L` 套接字名称和其展开后的 `-S` 绝对路径表示，生成的窗格发送锁名称不同。

## 不支持的场景

- **二跳 SSH 会话中的编程智能体**：若你在 `herdr` 或 `tmux` 窗格内手动执行 `ssh other-host` 并在 `other-host` 上启动编程智能体，该智能体进程与会话日志位于 `other-host`，而非已连接主机的 `/proc` 中，Corral 无法发现该智能体或读取其对话。如需在 `other-host` 上使用智能体工作台，请在 Corral 中添加 `other-host` 并使用单跳跳板机设置。
- **`docker exec` 或容器内的编程智能体**：通过 `docker exec`、`podman exec` 或 `kubectl exec` 在容器内启动的智能体运行在隔离的 PID 与文件系统命名空间中，其 `/proc` 条目、窗格 TTY 与日志路径无法与宿主机的复用器窗格关联。
- **SSH 多因素验证码或强制改密交互**：要求在 SSH 登录时输入验证码（OTP/2FA/Duo 等）或强制修改密码的主机目前不受支持，连接时会明确提示原因而不会反复要求重输密码。请改用 SSH 密钥认证，或先用常规 SSH 客户端完成密码修改。
- **非 Linux 主机上的智能体工作台**：macOS 与 BSD 主机缺少 Linux `/proc`（`/proc/self/stat`），仅支持终端、复用器接入、SFTP 文件浏览器与端口转发功能。

## 主机能力诊断

Corral 会执行一次只读 SSH 能力探测（在测试主机连接、点击 `/hosts/<id>/diagnostics` 页面上的**重新检查**，或打开尚未探测过/仅含旧版缓存的主机诊断页时自动触发），并在网关侧评估每项功能。新建主机在**测试连接**时通过服务端验证的能力会在保存主机后自动保留。连接测试将 SSH 登录结果与环境探测完成状态（`probe_status`：`ok`、`partial` 或 `failed`）分层展示，探测超时或执行失败不会被登录成功掩盖。若自动探测无法执行（例如主机不可达，或采用每次输入密码认证且当前无已打开会话），Corral 会保留此前缓存的字段（操作系统、架构、`tmux`、`herdr`、智能体命令行工具与检查时间）并显示失败原因（对每次输入密码的主机同时提供先打开终端会话的入口）。诊断接口还会返回 6 项结构化 `readiness` 就绪摘要（`terminal`、`files`、`persistence`、`agent_detect`、`convo_read`、`live_updates`），逐项标明状态、原因与下一步操作。当智能体工作台未检测到任何智能体，或对话视图提示不支持时，Corral 会直接提供指向该主机能力诊断页的链接并标明最可能的原因。

### 功能依赖与常见修复方法

| 功能 | 依赖要求 | 常见问题与修复方法 |
|---|---|---|
| **智能体列表与对话视图** | Linux 主机、可读 `/proc/self/stat`、SSH 账户可读取同账户进程的 `/proc/<pid>/environ`，以及 `herdr` 或 `tmux` 会话 | - **非 Linux 主机（macOS / BSD）**：智能体发现与结构化对话依赖 Linux `/proc`；终端、SFTP 与端口转发仍可正常使用。<br>- **`/proc/self/stat` 不可读**：检查 procfs 是否挂载于 `/proc`，以及容器/沙箱策略是否允许读取 `/proc/self/stat`。<br>- **`/proc/<pid>/environ` 不可读（`hidepid` / LSM）**：检查 `/proc` 挂载选项（`hidepid`）或 Yama/LSM 策略，确保 SSH 账户能读取自身进程的 `/proc/<pid>/environ`。<br>- **仅普通 shell**：安装 `herdr`（网关内置对应平台安装包时可在主机设置中一键安装）或 `tmux`，并使用复用器会话重新打开主机。 |
| **已安装的智能体命令** | 登录 shell 的 `PATH` 中至少能找到一个受支持的编程智能体（`claude`、`codex`、`opencode`、`agy`、`devin` 或 `pi`） | - **未安装任何智能体**：在目标服务器上安装智能体 CLI 后点击**重新检测**。<br>- **仅安装了 Pi**：Pi 对话在 Corral 中为只读，需要在终端会话中启动，无法通过**新建智能体**弹窗启动。 |
| **`tmux` 逐窗格检测** | Linux 主机（可读 `/proc/self/stat` 与 `/proc/<pid>/environ`），`PATH` 中包含 `tmux`（推荐 **`tmux >= 3.0`**） | - **缺少 `tmux`**：通过包管理器安装（`sudo apt install tmux`、`sudo dnf install tmux`、`apk add tmux`、`sudo pacman -S tmux`、`sudo zypper install tmux` 或 `brew install tmux`）。如安装在自定义路径，请软链接至 `~/.local/bin` 或 `/usr/local/bin`。<br>- **`tmux` 低于 3.0**：将 `tmux` 升级至 `3.0` 及以上，以确保格式变量（`#{session_id}`、`#{pid}`、`#{socket_path}`、选项条件表达式）与窗格抓屏行为一致。<br>- **无运行中会话 / 自定义套接字 / 嵌套**：请用同一个 SSH 账户启动 `tmux`（使用非默认套接字时，在**编辑主机 → 高级 → tmux 套接字**中填写与之相同的 `-L` 名称或 `-S` 路径），并避免在 `tmux` 内嵌套 `tmux`。 |
| **`herdr` 工作台** | `PATH` 中包含可正常运行的 `herdr >= 0.9.5`（窗格内智能体检测需 Linux 主机） | - **缺少 `herdr`、版本低于 `0.9.5` 或无法运行**：在主机设置中使用**安装 herdr** / **升级 herdr** / **重新安装 herdr** 将其部署至 `~/.local/bin/herdr`，无需 root 权限或主机联网。 |
| **OpenCode / Devin 对话** | Linux 主机（可读 `/proc`）、`PATH` 中包含 `python3` 及 Python 标准库 `sqlite3` 模块（`python3 -I -c "import sqlite3"`） | - **缺少 `python3`**：安装 `python3`（Debian/Ubuntu 执行 `sudo apt install python3`，Alpine 执行 `apk add python3 py3-sqlite3`，RHEL/Fedora 执行 `sudo dnf install python3`，Arch 执行 `sudo pacman -S python`）。<br>- **缺少 `sqlite3` 模块**：Debian/Ubuntu 安装 `python3` 时默认包含 `sqlite3`；Alpine 执行 `apk add py3-sqlite3`；源码编译的 Python 需安装 `libsqlite3-dev` / `sqlite-devel` 后重新编译。 |
| **SFTP 子系统** | `sshd_config` 已启用 OpenSSH `sftp` 子系统 | - **SFTP 被禁用**：文件浏览与上传、基于 SFTP 的日志读取、一键安装 `herdr` 以及安装 `corrald` 均会报 `sftp_unavailable`。请在 `sshd_config` 中启用 `Subsystem sftp internal-sftp` 并重载 `sshd`。 |
| **Unix 套接字转发** | `sshd_config` 已允许 `AllowStreamLocalForwarding` | - **Unix 套接字转发被禁止**：`herdr` 会话、`corrald` 与 VS Code 远端套接字均无法通过 `direct-streamlocal@openssh.com` 连接。请在 `sshd_config` 中设置 `AllowStreamLocalForwarding yes` 并重载 `sshd`。 |
| **实时推送与降低 SSH 通道占用（`corrald`）** *（可选）* | Linux `amd64` 或 `arm64`、已保存且可读的凭据、网关已启用 `corrald`，且 `corrald` 已安装并运行 | - **未启用 / 未安装**：该组件为可选增强项，未启用时改由标准 SSH 轮询获取数据，功能照常但更新稍慢。可在主机设置的**辅助进程**区块授权并安装 `corrald`（无需 root 权限）。<br>- **已暂停 / 已停止 / 出错**：在主机设置中恢复、重连或重试；`corrald` 未激活时 Corral 会自动回退为标准 SSH 轮询。<br>- **每次输入密码**：改用密钥认证（或已保存密码）即可启用 `corrald`。 |
| **一键安装 `herdr`** *（可选）* | 网关已配置 `CORRAL_HERDR_DIR`，且目标主机平台为 `linux-amd64`、`linux-arm64`、`darwin-amd64` 或 `darwin-arm64` | - **已安装**：主机已安装可正常运行的受支持 `herdr` 版本时显示**无需安装**；若存在 `herdr` 文件但无法运行，则提供**重新安装**。<br>- **不支持的平台/架构**：请在主机上手动安装 `herdr` 或改用 `tmux`。<br>- **网关缺少安装包**：请在网关配置 `CORRAL_HERDR_DIR`；详见[一键安装 `herdr`](herdr-install.md)。 |

### 运行环境说明

- **容器（`/.dockerenv`、`/run/.containerenv`、cgroup）与 WSL（`/proc/version`）**：作为信息提示展示。Corral 只能看到已连接 SSH 账户在该容器或 WSL 发行版内部启动的智能体，无法看到宿主机系统、Windows 侧或其他同级容器中的进程。
- **进程边界限制**：运行在二跳 `ssh` 命令之后、`docker exec` / `podman exec` / `kubectl exec` 容器内部或嵌套 `tmux` 会话中的智能体，均无法与已连接主机的 `/proc` 进程树建立关联。
