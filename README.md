<p align="center">
  <img src="web/public/icons/icon.svg" width="88" height="88" alt="Corral logo: a terminal prompt on a blue square">
</p>

<h1 align="center">Corral</h1>

<div align="center">

**English** | [简体中文](README.zh-CN.md)

</div>

<p align="center">
  <a href="https://github.com/ihainan/corral/actions/workflows/ci.yml"><img src="https://github.com/ihainan/corral/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/ihainan/corral/releases"><img src="https://img.shields.io/github/v/release/ihainan/corral?sort=semver" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/ihainan/corral" alt="License"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/ihainan/corral" alt="Go version"></a>
  <a href="https://github.com/ihainan/corral/pkgs/container/corral"><img src="https://img.shields.io/badge/ghcr.io-ihainan%2Fcorral-blue?logo=docker" alt="Container image"></a>
</p>

<p align="center">
  A self-hosted SSH gateway and coding-agent workbench for running Claude Code, Codex, OpenCode, Antigravity CLI, Devin CLI, and Pi (read-only) on your own servers — monitor, reply to, and continue sessions from desktop, tablet, or phone browsers.
</p>

<p align="center">
  <a href="#overview">Overview</a> ·
  <a href="#getting-started">Getting Started</a> ·
  <a href="#configuration">Configuration</a> ·
  <a href="#documentation">Documentation</a> ·
  <a href="#security">Security</a>
</p>

<p align="center">
  <img src="docs/screenshots/agents-desktop.png" width="860" alt="Corral Agents page on desktop in light mode: agents grouped by waiting, working and other, with two helper agents nested under the lead agent; the lead agent's conversation open, showing collapsed tool calls, a changed-file summary, a running background command, the task list and the composer">
</p>

## Overview

Corral holds persistent SSH connections on a gateway you control and serves both an agent workbench and a full terminal to the browser. Close a laptop, lock a phone, or switch devices: sessions remain running on your hosts and pick up where you left off.

### Agent Workbench

- **Live agent list and tree (`herdr` and `tmux`)** — Collects running agents across all panes of open `herdr` and `tmux` sessions on Linux hosts (supporting Claude Code, Codex, OpenCode, Antigravity CLI, Devin CLI, and read-only Pi) with waiting-first grouping, pinning, filtering, parent–child subagent nesting (`herdr`), and background command tracking. For `tmux`, only sessions currently open in Corral are scanned, and open sessions with no detected agents appear under **Others**; see [Host Requirements and Capabilities](docs/hosts.md).
- **Structured conversations** — Reads each agent's native session log over SSH (or via the optional `corrald` host helper) and renders turns with formatted answers, collapsed tool calls, per-turn file-change summaries and inline diffs, turn navigation, in-thread search, and Markdown export. Supports multiple agent tabs and side-by-side or top–bottom split views.
- **Direct interaction without stealing terminal focus** — Send prompts, broadcast one message to multiple selected agents (disabling offline, read-only, waiting, or input-hidden targets with explicit reasons and showing per-agent sent/queued/rejected results), queue messages ("Interrupt and send"), stop a running turn, or answer permission and question cards directly to a `herdr` or `tmux` pane without changing what another terminal tab displays. For Claude Code started from Corral on a host with an up-to-date `corrald`, both main-agent and subagent questions and approvals arrive as structured data and the answer goes back the same way, with no screen reading or keystrokes; main-agent terminal dialogs stay open (first answer wins), and subagent requests wait on the web for a configurable hold before moving to the terminal (see [Operations](docs/operations.md)).
- **Composer, voice input, and agent actions** — Complete `@` files, `/` commands, and `$` skills; attach images, PDFs, or text files; dictate with configurable server-side speech-to-text (`CORRAL_SPEECH_*` or user settings); switch models, reasoning effort, and permission modes; ask side questions (`/btw` on Claude Code); fork or rewind conversations; and launch or resume agents (including git worktrees) from the browser.
- **Session dock and workbench tools** — Inspect git branch, working-tree and base-branch diffs with line-level review comments (persisted per session, pane, and comparison scope, flagging changed lines on refresh, and sent back through an editable preview on the composer's send path), pull request status, pane processes, environment variables, task lists, context usage, cost, files, and a live pane terminal alongside the conversation. Includes icon-rail navigation, a command palette (`⌘K` / `Ctrl+K`), global waiting/working status bar, optional AI translation or summarization of thinking blocks (`CORRAL_AUX_LLM_*`), and Web Push or webhook alerts with quick-reply actions.
- **Script API and `corralctl` CLI** — Issue scoped personal access tokens (`read` or `write`, SHA-256 hashed, per-token 120 req/min rate limit, administrator kill-switch) to inspect your own hosts, sessions, and agent conversations or send messages over `/api/v1` and the standalone `corralctl` CLI (`login`, `hosts`, `sessions`, `read`, `send`, `wait`); see [Script API](docs/api.md).

### Terminal and Hosts

<p align="center">
  <img src="docs/screenshots/terminal-desktop.png" width="860" alt="Corral terminal on desktop in dark mode: a herdr session with the lead agent and its two helpers side by side, the herdr workspace and agent list on the left, and session tabs with waiting and working counts and the recording indicator along the top">
</p>

<p align="center">
  <img src="docs/screenshots/hosts-desktop.png" width="860" alt="Corral Hosts page on desktop: running sessions across the top, one with an agent waiting for approval, above a searchable table of saved SSH hosts with their status">
</p>

- **Persistent sessions** — Lists existing `herdr` and `tmux` sessions when opening a host (restarting stopped `herdr` sessions on open), starts new sessions, or falls back to a plain shell. `herdr` and `tmux` sessions survive disconnects and gateway restarts and reattach automatically with saved credentials.
- **Multi-tab terminal** — Keeps up to 8 sessions connected at once with drag-to-reorder tabs, per-device tab positions, light/dark themes with mode 2031 sync, copy mode, OSC 52 host clipboard, and PWA keyboard shortcuts.
- **Files, port forwarding, and VS Code** — Built-in SFTP file browser with text/HTML/SVG previews and path insertion, drag-and-drop or pasted file uploads, private or shared HTTP port forwarding (`CORRAL_FORWARD_DOMAIN`), and on-demand VS Code in the browser (`code-server`).
- **Jump hosts, one-click `herdr`, and optional `corrald`** — Single-hop jump hosts with pinned host keys, one-click SHA-256-verified `herdr` installation without root or host internet access, and an optional user-consented Linux host helper daemon (`corrald`) over SSH-forwarded Unix sockets for immediate agent updates and lower SSH session channel usage.

### Phone and Tablet

<p align="center">
  <img src="docs/screenshots/phone-hosts.png" width="260" alt="Corral Hosts view on a phone: running session cards with agent status above the saved hosts list, and the bottom navigation bar">
  <img src="docs/screenshots/phone-agents.png" width="260" alt="Corral Agents list on a phone: the agent waiting for approval at the top, then working and idle agents">
  <img src="docs/screenshots/phone-chat.png" width="260" alt="An agent conversation on a phone: a banner pointing to another agent that is waiting, the conversation with a running background command, the task list and the composer">
</p>

<p align="center">
  <img src="docs/screenshots/phone-terminal.png" width="260" alt="Corral terminal on a phone: a directory tree and the touch key bar with Esc, Tab, Ctrl, Alt and arrow keys">
  <img src="docs/screenshots/phone-reply.png" width="260" alt="Answering a permission prompt on a phone: the command to approve, the agent's choices as buttons, and a box for writing a different answer">
</p>

- **Mobile-first workbench** — Bottom navigation for Hosts, Agents, Keys, and Settings, full conversation reading, file-change lists, reply sheets, server-side voice dictation in the composer, and notification deep-links directly to waiting agents (install via Add to Home Screen on iOS/iPadOS for Web Push).
- **Touch terminal and gestures** — Soft keyboard with IME support, customizable touch key bar (Esc, Ctrl, Alt, Tab, arrows, F1–F12, custom macro sequences, long-press actions, and a Ctrl shortcut panel), two-finger swipe to switch sessions or `herdr` workspaces, pinch-to-resize font, and account-synced preferences.

### Team and Administration

<p align="center">
  <img src="docs/screenshots/recordings.png" width="860" alt="Corral Recordings page: sessions being recorded now and earlier recordings grouped by day, with host, user, start time, length and size, and host, user and time filters">
</p>

<p align="center">
  <img src="docs/screenshots/audit-log.png" width="860" alt="Corral Audit log page: timestamped entries for two users, including sign-ins, new hosts, opened sessions, account creation and agent screen reads, with user, kind and time filters">
</p>

- **Accounts, SSO, and policies** — Invitation links (with revocation) or direct account creation, per-user isolated hosts and SSH keys, two-step sign-in (TOTP with recovery codes), OpenID Connect SSO with group-based access and admin roles, administrator security policies (require TOTP, forbid saved SSH passwords), and live session management.
- **System settings, recordings, and audit log** — Runtime **Admin → System Settings** (overridable and lockable via environment variables), optional asciicast v2 session recording with in-browser playback and retention/size caps, read-only live session watching, and filterable/exportable audit logs.
- **Subscription quota overview and bilingual UI** — Tracks subscription usage across hosts (Claude Code local cache with on-demand CLI refresh capped at once per 15 minutes; Antigravity on-demand `agy -p /usage` and `/credits` capped at once per 15 minutes per host; OpenCode on-demand refresh on page open when stale over 15 minutes or on manual click, capped at once per 5 minutes per host; Devin read-only local cache re-reads capped at once per 5 minutes per host; Codex passive log reads) and ships in English and Chinese.

## Getting Started

Corral runs as a single container (`ghcr.io/ihainan/corral`, `linux/amd64` and `linux/arm64`) or standalone Linux binary from [GitHub Releases](https://github.com/ihainan/corral/releases), with the web UI embedded and state stored in SQLite.

```sh
(umask 077; docker run --rm ghcr.io/ihainan/corral genkey > corral.key)   # keep separate from DB backups
docker run -d --name corral --stop-timeout 30 \
  -p 127.0.0.1:8080:8080 -v corral-data:/data \
  -e CORRAL_PUBLIC_URL=https://ssh.example.com \
  -e CORRAL_MASTER_KEY="$(cat corral.key)" \
  ghcr.io/ihainan/corral
docker logs corral   # prints the one-time setup link for the first administrator
```

`CORRAL_PUBLIC_URL` must be the exact address you open in the browser (scheme, host and port). To try Corral on the same machine first, use `http://127.0.0.1:8080`.

With Docker Compose (generate `.env` once with `(umask 077; echo "CORRAL_MASTER_KEY=$(docker run --rm ghcr.io/ihainan/corral genkey)" > .env)`):

```yaml
services:
  corral:
    image: ghcr.io/ihainan/corral:latest  # pin a specific version tag in production
    restart: unless-stopped
    stop_grace_period: 30s
    ports: ["127.0.0.1:8080:8080"]
    environment:
      CORRAL_PUBLIC_URL: https://ssh.example.com
      CORRAL_MASTER_KEY: ${CORRAL_MASTER_KEY:?}
      # Trust only the reverse proxy's exact IP (e.g. 127.0.0.1/32 for a host proxy)
      # or a small dedicated proxy subnet shared only with the reverse proxy container.
      # Never trust broad ranges like 172.16.0.0/12, which let clients in that range spoof X-Forwarded-For.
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

Serve Corral behind an HTTPS reverse proxy (or `tailscale serve`) that forwards WebSocket upgrades and disables response buffering (see [`deploy/nginx.conf.example`](deploy/nginx.conf.example)). For reverse proxy configuration, forwarded ports, VS Code, and standalone `systemd` deployments, see [Deployment](docs/deployment.md) and [Operations](docs/operations.md).

## Configuration

Only `CORRAL_PUBLIC_URL` and `CORRAL_MASTER_KEY` (or `CORRAL_MASTER_KEY_FILE`) are required. Additional deployment options—including network allow/deny lists (`CORRAL_ALLOWED_NETWORKS`), OIDC SSO (`CORRAL_OIDC_*`), forwarded ports (`CORRAL_FORWARD_DOMAIN`), auxiliary LLM (`CORRAL_AUX_LLM_*`), and server-side speech recognition (`CORRAL_SPEECH_*`)—are configured through environment variables or **Admin → System Settings** (environment variables take precedence and lock the matching UI controls).

See [Configuration](docs/configuration.md) for the complete reference.

## Documentation

- [Deployment](docs/deployment.md) — Docker, Docker Compose, reverse proxy, multiple domains, forwarded ports, VS Code, and session restoration.
- [Configuration](docs/configuration.md) — Complete reference of all `CORRAL_*` environment variables, defaults, validation rules, and Admin System Settings precedence.
- [Operations](docs/operations.md) — Backup and restore (SQLite WAL + master key), upgrades and one-way migrations, troubleshooting, and running without Docker (`systemd`).
- [Host Requirements and Capabilities](docs/hosts.md) — Target host prerequisites (`/proc`, `herdr`, `tmux`, `python3`/`sqlite3`), `herdr` vs `tmux` vs plain shell capability matrix, and unsupported scenarios.
- [Architecture](docs/architecture.md) — System components, Browser ↔ Gateway ↔ Host data flow, Mermaid diagram, and codebase guide for contributors.
- [Security](docs/security.md) — Trust model, credential encryption, network exposure (including Tailscale), `corrald` guarantees, FAQ, and known limitations.
- [Single Sign-On](docs/single-sign-on.md) — OpenID Connect setup, account linking, group mapping, back-channel logout, and a Keycloak example.
- [One-Click `herdr` Installation](docs/herdr-install.md) — Bundled `herdr` versions, SHA-256 verification, install paths, and uninstallation.
- [Script API and `corralctl`](docs/api.md) — Personal access tokens, `/api/v1` endpoints, scopes, rate limits, error codes, and `corralctl` CLI usage.
- [Development](docs/development.md) — Local test environment, build targets, and verification suites.
- [Changelog](CHANGELOG.md) — Release notes and version history.

## Security

Corral is a self-hosted SSH gateway that envelope-encrypts stored credentials with `CORRAL_MASTER_KEY` (keep the key separate from database backups). Expose the gateway behind a private network or Tailscale/WireGuard whenever possible, restrict reachable SSH targets with `CORRAL_ALLOWED_NETWORKS` on shared deployments, and review the full threat model and FAQ in [docs/security.md](docs/security.md). Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)
