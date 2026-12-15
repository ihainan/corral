**English** | [简体中文](zh-CN/hosts.md)

# Host Requirements and Capabilities

This document specifies what target hosts need for each Corral feature, compares capabilities across `herdr`, `tmux`, and plain shells, and details current `tmux` and environment limitations.

## Host Requirements

Corral does not require software to be pre-installed on target hosts for basic SSH terminal access. Additional features depend on the following host components:

### SSH and SFTP

- **OpenSSH (`sshd`)**: Standard SSH server reachable from the gateway (directly or via a single-hop jump host).
- **SFTP subsystem**: Required for the file browser, drag-and-drop and pasted file uploads, reading agent JSONL logs when `corrald` is not active, one-click `herdr` installation, and `corrald` installation. Enabled by default in standard OpenSSH installations; host diagnostics check SFTP availability directly and report `sftp_unavailable` across affected features when disabled.
- **Forwarding (`AllowTcpForwarding` and `AllowStreamLocalForwarding`)**: Port forwarding requires `AllowTcpForwarding`, while `herdr`, `corrald`, and VS Code Unix sockets require `AllowStreamLocalForwarding` (`direct-streamlocal@openssh.com`, enabled by default in OpenSSH). Host diagnostics probe Unix socket forwarding directly, and port-forwarding errors detect `administratively prohibited` responses to point to the corresponding `sshd_config` option.
- **Channel limits (`MaxSessions`)**: Corral caps concurrent SSH `"session"` channels per connection at `CORRAL_SSH_MAX_SESSIONS` (default `9`, leaving 1 slot below OpenSSH's default `MaxSessions 10`). Forwarded channels (`direct-tcpip` and `direct-streamlocal@openssh.com`) do not count against this limit.
- **Jump hosts**: A host used as a jump host must have a saved credential (not *ask each time*), a verified (pinned) host key fingerprint, cannot itself use a jump host, and must allow TCP forwarding (`AllowTcpForwarding yes` in `sshd_config`). You can verify and pin a host's fingerprint directly when testing/saving the host or from the jump host selector.
- **Host key verification**: Before sending credentials to an untrusted host for the first time (during host connection test/save, session open, key installation, or one-click `herdr` installation), Corral pauses the SSH handshake and asks you to verify the host key fingerprint. A verified fingerprint from a passing connection test is pinned immediately when the host is saved.
- **Interactive SSH authentication (MFA / OTP / forced password change)**: Corral supports public-key authentication, saved or prompted passwords, and standard single-prompt `keyboard-interactive` password authentication. Multi-factor SSH prompts (such as verification codes, OTP/TOTP, Duo challenges) and forced password changes during SSH login are not supported; use SSH key authentication or complete forced password changes in a standard SSH client first.

### Operating System and `/proc`

- **Linux with readable `/proc`**: Agent discovery, foreground process verification, working directory detection, background command/subagent tracking, and conversation log correlation read `/proc/<pid>/stat`, `/proc/<pid>/cmdline`, `/proc/<pid>/environ`, `/proc/<pid>/cwd`, `/proc/<pid>/fd`, and `/proc/stat`.
- **Non-Linux hosts (macOS, BSD)**: Supported for SSH terminals, `tmux` and `herdr` session attach, SFTP file browsing, and port forwarding. Because `/proc/self/stat` is absent (`noproc`), agent discovery and structured conversations are unavailable.

### Terminal Multiplexers

- **`herdr` (recommended for the Agents workbench)**: Requires **`herdr >= 0.9.5`**. Corral connects to `herdr`'s Unix control socket over SSH `direct-streamlocal@openssh.com` (requires `AllowStreamLocalForwarding`, enabled by default in OpenSSH). Corral bundles verified `herdr 0.9.5` binaries for `linux-amd64`, `linux-arm64`, `darwin-amd64`, and `darwin-arm64` for one-click installation without root or host internet access; see [One-Click `herdr` Installation](herdr-install.md). If `herdr` is found in `PATH` but cannot run or report a valid version, Corral marks it as broken and offers reinstallation.
- **`tmux`**: Any modern `tmux` binary in `PATH` (`tmux -u` is used; `tmux >= 3.0` is recommended for full agent detection). Corral resolves the same login-shell `PATH` plus common user bin directories (`$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin`) consistently across capability probing, session discovery, and `tmux`/`herdr` launch.

### Remote `python3` and `sqlite3`

Corral uses `python3 -I` (isolated mode) with Python's standard-library `sqlite3` module in read-only mode (`?mode=ro`) on Linux target hosts for several agent workbench features:

- **OpenCode and Devin CLI conversations**: Required to query their SQLite session databases. If `python3` is missing on the host, Corral reports `no_reader` and cannot render OpenCode or Devin conversations. If `python3` is installed without the standard-library `sqlite3` module, Corral reports `no_sqlite3` immediately (without retrying) and explains how to install the module.
- **Session lists, metadata, and search**: Used to list and search past sessions across Codex, Antigravity CLI, OpenCode, and Devin; read Antigravity pane titles and database errors; read Devin model and quota caches; read OpenCode default model configuration; and inspect Codex pane metadata. If `python3` is missing on the host, history search returns `no_python3` with install guidance instead of an empty list, and SQLite or `sqlite3`-module errors are surfaced as per-agent warnings.
- **Claude Code, Codex, Antigravity CLI, and Pi logs**: Primary conversation logs are JSONL files read over SFTP/exec (or via `corrald`). Installing `python3` (and `python3-sqlite3` on distributions that package it separately) is recommended on all Linux hosts running coding agents.

### Optional Host Helper Daemon (`corrald`)

- **Platforms**: Linux `amd64` and `arm64` only.
- **Requirements**: Saved host credential, explicit per-host user consent, and OpenSSH Unix socket forwarding (`direct-streamlocal@openssh.com`). Enabling `corrald` verifies SSH preconditions up front: on newly saved hosts without a pinned host key or ask-each-time hosts without an active session, Corral asks you to open a terminal session first instead of recording a background disconnect.
- **Behavior**: Runs unprivileged under the user's own account (`~/.local/lib/corral/`, socket under `~/.local/state/corral/corrald/<machine-id>/corrald.sock`), provides immediate `herdr` and agent updates, and reduces SSH `"session"` channel pressure. Exits automatically after 10 minutes without a connected gateway.
- **Updates & scope changes**: `corrald` hot-updates automatically when a newer gateway release stays within consented scope or adds only **low-risk read items** — session logs for another coding agent (`reads:agent-logs:<agent>`), another pane screen reader (`reads:pane-screen:<kind>`), or non-secret environment variables (`reads:env:<NAME>` whose name does not contain `TOKEN`, `KEY`, `SECRET`, `PASS`, `PRIVATE`, `CERT`, `AUTH`, `CREDENTIAL`, `COOKIE`, or `SESSION_ID`, case-insensitive). When low-risk items are auto-added, Corral updates the host's stored manifest, records a `corrald.scope_auto_extended` audit entry (actor `system`), shows a dismissible app-wide notice (plus one Web Push/webhook notification if enabled), and lists the auto-added items with dates under **Auto-added read scope** in host settings. Any **high-risk addition** — manifest schema bumps, new actions, writes, egress destinations, resource budget increases, optional capabilities, other read categories (such as `proc`), or secret-looking environment variable names — waits for explicit user confirmation, surfaced in an app-wide top banner and via one Web Push/webhook notification per host and target version.
- **Known limitations**:
  - A gateway only checks the hosts attached to it; when several gateways share one host, a host attached to another gateway is not part of the check.
  - A scope-update notice can be lost if the gateway stops between committing the consent change and writing or sending the notice.
  - A new release that keeps the same version string and capability manifest is not announced again.

### Host Experience Tiers

Corral summarizes each host's capabilities into three experience tiers:

| Tier | Criteria |
|---|---|
| **Full** | Linux host with readable `/proc` + saved credential + runnable `herdr` + `corrald` running |
| **Standard** | Linux host with readable `/proc` + saved credential + runnable `herdr` or `tmux >= 3.0` (without `corrald`) |
| **Basic** | Non-Linux hosts (macOS / BSD — terminal and files only), unreadable `/proc`, plain shell only, `tmux < 3.0` without runnable `herdr`, broken `herdr` without usable `tmux`, *ask each time* password authentication, or unreadable saved credential |

## Session Capability Comparison

Supported coding agents on Linux hosts: **Claude Code** (`claude`), **Codex** (`codex`), **OpenCode** (`opencode`), **Antigravity CLI** (`agy`), **Devin CLI** (`devin`), and **Pi** (`pi`; the conversation view is read-only, so replies are typed in the terminal).

See [Agent Versions](#agent-versions) for which versions are tested and what happens with a newer one.

| Capability | `herdr` Session | `tmux` Session | Plain Shell |
|---|---|---|---|
| Survives browser disconnect (up to `CORRAL_DETACH_TIMEOUT`) | Yes | Yes | Yes |
| Survives gateway restart with auto-reattach (saved credential) | Yes (restarts stopped sessions on open) | Yes | No (ends when gateway stops) |
| Survives host sleep or network drop with gateway auto-reconnect (saved credential, pinned host key, `CORRAL_RECONNECT_WINDOW`) | Yes (reattaches in place; Agents list shows **Reconnecting**) | Yes (reattaches in place) | No (ends immediately as disconnected) |
| Appears in Agents list with live per-pane status (`Waiting`, `Working`, `Idle`, `Done`) | Yes (all agent panes across workspaces and tabs) | Yes (all agent panes across windows and panes of open `tmux` sessions on Linux; sessions with no detected agents appear under **Others**) | No |
| Parent–child subagent nesting and background task counts | Yes | Background tasks while open in conversation view (no cross-pane subagent tree) | No |
| Structured conversation view (turns, tool calls, diffs, search, export) | Yes (any agent pane on Linux) | Yes (any agent pane in open `tmux` sessions on Linux) | No |
| Direct composer send without stealing terminal focus | Yes (verified foreground process in target pane) | Yes (any pane in open `tmux` sessions; verified foreground process in target pane) | No |
| Permission and question approval cards in conversation view | Yes (rendered and answered directly from the card; key-sending controls disable while a request is in flight and multi-select ticks reflect the live terminal screen) | Yes (rendered and answered directly from the card for any pane in an open `tmux` session, with server/session/pane identity verification before sending keys) | No |
| Background Web Push and webhook alerts for waiting/failed agents | Yes (tapping opens the approval card) | Yes (for open `tmux` sessions on Linux; tapping opens the approval card) | No (only terminal bell / OSC alerts) |
| Multi-pane / workspace / tab operations (focus, zoom, rename pane, close pane, launch new agent in pane) | Yes | Limited (session rename/kill; launching a new agent from an existing session creates a separate `tmux` session, while creating a new `tmux` session from **New agent** starts inside that session) | No |
| Live pane terminal in session dock | Yes (direct WebSocket PTY via `/api/sessions/{id}/pane-ws`, falling back to polled snapshots if unavailable) | Polled screen snapshots with discrete key presses (`tmux capture-pane` / `tmux send-keys`, plus a button to open the full terminal; `/api/sessions/{id}/pane-ws` is `herdr`-only) | No |
| `@` file completion base directory | Pane's current working directory | Pane's current working directory | User's home directory (`$HOME`) |
| Full terminal, SFTP file browser, drag/paste uploads, port forwarding, VS Code, recording, live watching | Yes | Yes | Yes |

### Agent Versions

Corral reads each agent's conversation log and, for its dialogs (permission prompts, questions, menus), the agent's screen. Both change between agent releases, so support is stated per version range:

| Agent | Versions covered by tests | Notes |
|---|---|---|
| Claude Code | 2.1.330 and later | The question dialog (`AskUserQuestion`) changed layout in 2.1.340; both layouts are covered by recorded screens in `testdata/screens/` and by an end-to-end run against the real CLI. Uses structured `permission_hook` cards via `corrald` when active; on screen-based fallback cards and `herdr` reply dialogs, binds the pending `tool_use` (or released subagent) instance ID when reading the screen, verifies the instance and command/question content against the session JSONL log (including atomically on the host during SSH fallback), checks screen digest or semantic prompt state (including scrolled viewports), and verifies the target option before Enter or single-digit (`1`–`9`) replies. When unsent draft text has already been typed into the "Type something" row in the terminal, Corral keeps showing the question card with the draft pre-filled (rejoining wrapped lines) and notes that it was typed in the terminal; choosing another option moves the cursor off the draft row via arrow keys before confirming (never sending a bare digit key into the draft), and submitting custom text clears the existing draft with `Ctrl+U` first. Without a session log on 2.1.340+ layouts, a single-select draft whose cursor has already moved back onto another choice cannot be distinguished from a normal option from the screen alone and falls back to the terminal. |
| OpenCode | 1.x, 2.2.6, and 2.5.1 | 2.x moved conversations to a new session database, and 2.5 records a tool call as soon as it starts; both formats are covered by tests and by end-to-end runs against the real CLI on `tmux` and `herdr` hosts. With `herdr`, OpenCode 2.5 and later need `herdr` 0.9.5 or later: OpenCode 2.5 refuses the plugin shipped with older `herdr` releases, so the pane's status is not reported (host diagnostics show `herdr_too_old`). Uses structured permission/form cards via `corrald` on 2.x when active; otherwise falls back to the terminal screen path, verifying horizontal permission bars (`Allow once` / `Always allow` / `Reject`) by highlighted option before Enter. |
| Codex, Antigravity CLI, Devin CLI, Pi | The release current at the time of the Corral release | Covered by recorded screens and logs; older releases are not tested separately. On screen-based cards: **Codex** (when not using the `corrald` app-server channel) and **Antigravity CLI** verify the screen digest, prompt subject (including Codex's proposed plan body above `Implement this plan?`), and on-screen menu option—re-checking the highlighted row before Enter and confirming the printed option number and clicked choice name before sending a single-digit key (`1`–`9`), without cross-checking the prompt's command text against a separate log; **Devin CLI** checks the screen digest, matches the exact key sequence against the parsed on-screen options, and re-verifies the highlighted option and scope before Enter; **Pi** is read-only in the conversation view. |

Using a newer release than the ones tested:

- **Dialogs Corral cannot read clearly are not answered by guesswork.** When a screen-based card cannot parse the menu or match the clicked option on the live screen, it refuses and asks you to answer in the terminal; selection replies (Enter and single-digit `1`–`9`) are only sent after verifying the on-screen option, while non-selection keys such as `Esc` still require an unchanged screen digest.
- **The conversation view keeps working** as long as the log format is unchanged, which is the usual case.
- **Report a dialog that falls back to the terminal** with the agent's version (`claude --version`); support for a changed layout is added with a recorded screen of it, so the layout stays covered.

## `tmux` Limitations

`tmux` sessions are first-class for persistent terminal access, but they have specific limitations in the Agents workbench compared with `herdr`:

- **Open sessions only**: Per-pane agent discovery and background status polling run only for `tmux` sessions that are currently open in Corral (on Linux hosts with readable `/proc`). Unopened `tmux` sessions on the host are not scanned in the background; open `tmux` sessions with no detected agents appear under **Others**.
- **No direct single-pane WebSocket PTY**: In the conversation sidebar/dock and inline terminal panels, `tmux` panes use polled ANSI screen snapshots (`tmux capture-pane`) and discrete key presses (`tmux send-keys`) rather than a live streaming PTY (`/api/sessions/{id}/pane-ws` returns HTTP `409` for non-`herdr` sessions). Use **Open full terminal** for full interactive terminal access.
- **No cross-pane subagent tree**: Parent–child subagent nesting across panes requires `herdr`; `tmux` sessions still support per-pane status, structured conversations, approval cards, and Web Push/webhook alerts.
- **Custom server sockets**: Each host can optionally configure a custom `tmux` socket in **Edit host → Advanced → tmux socket**—either a socket name (passed as `-L <name>`, matching `[A-Za-z0-9_.-]{1,64}` without a leading `-`) or an absolute socket path (passed as `-S <path>`, starting with `/`, up to 100 bytes to stay within the `sockaddr_un.sun_path` limit of 108 bytes on Linux and 104 bytes on macOS including NUL, with no control characters, `\`, or `,`). Leaving it empty uses the user's default `tmux` server socket. Each open `tmux` terminal records the socket it was opened on (including the default socket), so changing a host's `tmux` socket only affects newly opened sessions while existing terminals, their watchers, conversation reads/sends, restoration, **Open another tab**, and new agents launched from them keep using their recorded socket; `herdr` sessions and aliases are unaffected by `tmux` socket changes.
- **Arbitrary session names**: Existing `tmux` sessions on the host with any UTF-8 name up to 256 bytes without control characters (including spaces, `$`, `%`, `#`, trailing `;`, `-`-prefixed names, and non-ASCII characters) can be listed, attached, and restored. Internally, Corral targets sessions by their immutable `#{session_id}` (`$N`) rather than constructing name-based targets. When creating or renaming a session from Corral, names containing `#` (which `tmux` expands as format strings) or ending with `;` (stripped by `tmux`'s command parser) are rejected, and `.` and `:` are replaced with `_` before sending to `tmux` (consistent with `tmux 3.1+` and compatible with `tmux 3.0a`).
- **Session list pagination**: The host open picker does not truncate `tmux` sessions at 100. When more than 10 unopened `tmux` sessions exist, the picker shows a search filter and loads additional results in pages of **100** via **Show more** (`herdr` sessions remain capped at 100).
- **Known `tmux` socket and version limitations**:
  - **Symlink socket retargeting**: If a `-S` socket path is a symbolic link and is repointed to a different `tmux` server after a terminal is opened, ending or renaming that session may act on the new target server.
  - **Newlines in session names on `tmux <= 3.0`**: On `tmux` 3.0 and earlier, session names containing literal newline characters are truncated when displayed.
  - **Shared socket access**: Reachability of an absolute `-S` socket path is governed by Unix file permissions and `tmux`'s `server-access` controls; when pointing to a shared `tmux` server, Corral operates on it under the connected SSH user's identity.
  - **Different lock names for `-L` name vs `-S` path**: Referencing the same `tmux` server once by its `-L` socket name and once by its expanded `-S` absolute path produces different per-pane send lock names.

## Unsupported Scenarios

- **Coding agents inside a second-hop SSH session**: If you run `ssh other-host` inside a `herdr` or `tmux` pane and launch a coding agent on `other-host`, the agent process and its session logs live on `other-host`, not in the connected host's `/proc`. Corral cannot discover the agent or read its conversation. To use the Agents workbench on `other-host`, add `other-host` in Corral using Corral's single-hop jump host setting instead.
- **Coding agents inside `docker exec` or containers**: Agents launched inside containers via `docker exec`, `podman exec`, or `kubectl exec` run in isolated PID and filesystem namespaces whose `/proc` entries, pane TTYs, and log paths cannot be correlated with the host's multiplexer panes.
- **SSH multi-factor / interactive verification prompts**: Hosts requiring an SSH `keyboard-interactive` verification code (OTP/2FA/Duo) or a forced password change during login are not supported and will fail with an explicit message rather than retrying the password. Use SSH key authentication or finish the password change over a standard SSH client first.
- **Agent workbench on non-Linux hosts**: macOS and BSD hosts lack Linux `/proc` (`/proc/self/stat`) and are limited to terminal, multiplexer attach, SFTP file browser, and port forwarding features.

## Host diagnostics

Corral runs a single read-only SSH capability probe (when testing a host connection, clicking **Check again** on `/hosts/<id>/diagnostics`, or automatically upon opening `/hosts/<id>/diagnostics` when a host has never been probed or only has a legacy capability cache) and evaluates each feature on the gateway. Capabilities verified during **Test connection** on a new host are retained when the host is saved. Connection tests report SSH login success separately from environment probe completion (`probe_status`: `ok`, `partial`, or `failed`), so a probe timeout or shell error is never hidden behind a successful SSH login. If an automatic probe cannot run (for example, the host is unreachable or uses ask-each-time authentication without an open session), Corral preserves previously cached fields (OS, architecture, `tmux`, `herdr`, agent CLIs, and check time) and displays the failure reason (with an option to open a terminal session first on ask-each-time hosts). Diagnostics also return a 6-item `readiness` summary (`terminal`, `files`, `persistence`, `agent_detect`, `convo_read`, `live_updates`) recording status, reason, and next action for each layer. When no agents are detected in the Agents workbench—or when a session's conversation view reports unsupported—Corral links directly to that host's diagnostics page with the most relevant cause.

### Feature dependencies and common fixes

| Feature | Requirements | Common issues and fixes |
|---|---|---|
| **Agent list & conversation view** | Linux host, readable `/proc/self/stat`, readable `/proc/<pid>/environ` for sibling processes of the SSH account, plus a `herdr` or `tmux` session | - **Non-Linux host (macOS / BSD)**: Agent discovery and structured conversations require Linux `/proc`; terminal, SFTP, and port forwarding remain available.<br>- **`/proc/self/stat` unreadable**: Verify procfs is mounted at `/proc` and container/sandbox policies allow reading `/proc/self/stat`.<br>- **`/proc/<pid>/environ` unreadable (`hidepid` / LSM)**: Check `/proc` mount options (`hidepid`) or Yama/LSM policies so the SSH account can read `/proc/<pid>/environ` of its own processes.<br>- **Plain shell only**: Install `herdr` (one-click from host settings when the gateway bundles a binary for the host platform) or `tmux` and reopen the host in a multiplexer session. |
| **Installed agent CLIs** | At least one supported coding agent CLI (`claude`, `codex`, `opencode`, `agy`, `devin`, or `pi`) reachable in the login shell `PATH` | - **No coding agents installed**: Install an agent CLI on the target host and click **Re-check**.<br>- **Pi only**: Pi conversations are read-only in Corral and must be launched from a terminal session rather than the **New agent** dialog. |
| **`tmux` per-pane detection** | Linux host with readable `/proc/self/stat` and `/proc/<pid>/environ`, `tmux` in `PATH` (recommended **`tmux >= 3.0`**) | - **`tmux` missing**: Install via your package manager (`sudo apt install tmux`, `sudo dnf install tmux`, `apk add tmux`, `sudo pacman -S tmux`, `sudo zypper install tmux`, or `brew install tmux`). If installed in a custom path, symlink it into `~/.local/bin` or `/usr/local/bin`.<br>- **`tmux` older than 3.0**: Upgrade `tmux` to `3.0` or newer so format variables (`#{session_id}`, `#{pid}`, `#{socket_path}`, option conditionals) and pane capture behave consistently.<br>- **No running sessions / custom sockets / nesting**: Start `tmux` under the same SSH account (if using a non-default socket, configure **Edit host → Advanced → tmux socket** to match your `-L` name or `-S` path) and avoid nesting `tmux` inside `tmux`. |
| **`herdr` workbench** | Runnable `herdr >= 0.9.5` in `PATH` (Linux required for in-pane agent detection) | - **`herdr` missing, older than `0.9.5`, or cannot run**: Use **Install herdr** / **Upgrade herdr** / **Reinstall herdr** in host settings to deploy `~/.local/bin/herdr` without root or host internet access. |
| **OpenCode / Devin conversations** | Linux host with readable `/proc`, `python3` in `PATH`, and Python's standard-library `sqlite3` module (`python3 -I -c "import sqlite3"`) | - **`python3` missing**: Install `python3` (`sudo apt install python3` on Debian/Ubuntu, `apk add python3 py3-sqlite3` on Alpine, `sudo dnf install python3` on RHEL/Fedora, `sudo pacman -S python` on Arch).<br>- **Missing `sqlite3` module**: On Debian/Ubuntu installing `python3` includes `sqlite3`; on Alpine run `apk add py3-sqlite3`; for a source-built Python, install `libsqlite3-dev` / `sqlite-devel` and rebuild. |
| **SFTP subsystem** | OpenSSH `sftp` subsystem enabled in `sshd_config` | - **SFTP disabled**: File browsing/uploads, SFTP-backed log reads, one-click `herdr` installation, and `corrald` installation all fail with `sftp_unavailable`. Enable `Subsystem sftp internal-sftp` in `sshd_config` and reload `sshd`. |
| **Unix socket forwarding** | OpenSSH `AllowStreamLocalForwarding` enabled in `sshd_config` | - **Unix socket forwarding prohibited**: `herdr` sessions, `corrald`, and VS Code remote sockets cannot connect over `direct-streamlocal@openssh.com`. Set `AllowStreamLocalForwarding yes` in `sshd_config` and reload `sshd`. |
| **Push updates & lower SSH channel usage (`corrald`)** *(optional)* | Linux `amd64` or `arm64`, saved readable credential, `corrald` enabled on the gateway, and `corrald` installed and running | - **Not enabled / not installed**: Optional enhancement—standard SSH polling works normally without `corrald` (slightly slower updates, all core features work). Authorize and install `corrald` from the **Helper daemon** section of host settings (no root required).<br>- **Paused / stopped / error**: Resume, reconnect, or retry in host settings; Corral automatically falls back to standard SSH polling when `corrald` is inactive.<br>- **Ask-each-time password**: Switch to key authentication (or saved password) to enable `corrald`. |
| **One-click `herdr` installation** *(optional)* | Gateway configured with `CORRAL_HERDR_DIR` and host platform in `linux-amd64`, `linux-arm64`, `darwin-amd64`, or `darwin-arm64` | - **Already installed**: Shows **Not needed** when a runnable, supported `herdr` version is already installed on the host; when `herdr` is found but fails to run, offers **Reinstall**.<br>- **Unsupported platform/architecture**: Install `herdr` manually on the host or use `tmux`.<br>- **Gateway missing packages**: Configure `CORRAL_HERDR_DIR` on the gateway; see [One-Click `herdr` Installation](herdr-install.md). |

### Environment notes

- **Container (`/.dockerenv`, `/run/.containerenv`, cgroup) and WSL (`/proc/version`)**: Reported as informational hints. Corral can only see agents started by the connected SSH account inside that container or WSL distribution—not processes on the host OS, Windows side, or sibling containers.
- **Process boundary limits**: Agents running behind a second-hop `ssh` command, inside `docker exec` / `podman exec` / `kubectl exec`, or inside nested `tmux` sessions cannot be correlated with the connected host's `/proc` tree.

