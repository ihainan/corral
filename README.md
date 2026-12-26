<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/corral-lockup-dark.svg">
    <img src="docs/brand/corral-lockup.svg" height="80" alt="Corral">
  </picture>
</p>

<p align="center"><b>Run coding agents on your own servers. Follow and answer them from any browser.</b></p>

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
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/hero-dark.png">
    <img src="docs/screenshots/hero-light.png" width="900" alt="Corral on three devices: in a desktop browser, the agent list beside a lead agent's conversation and the side panel with its uncommitted changes; on an iPad, the full terminal with a herdr session split between three agents; on an iPhone, an agent asking for approval to run a command, with its choices as buttons">
  </picture>
</p>

Corral is a self-hosted web gateway for the coding agents you run over SSH: Claude Code, Codex, OpenCode, Antigravity CLI and Devin CLI, with Pi read-only. It keeps the SSH connections open on a server you control, finds the agents running in your terminal sessions, and turns each agent's own session log into a conversation you can read and reply to. Close the laptop and pick the same session up on a phone: the agents keep working on your hosts, and Corral alerts you when one needs you.

Hosts need nothing but SSH. The agent workbench works on Linux hosts, with agents running inside [herdr](https://herdr.dev) (a terminal multiplexer built for coding agents, which Corral installs in one click without root) or `tmux`; other hosts and plain shells get the terminal and the file browser. See [Host Requirements and Capabilities](docs/hosts.md).

<p align="center">
  <a href="#overview">Overview</a> ·
  <a href="#screenshots">Screenshots</a> ·
  <a href="#getting-started">Getting Started</a> ·
  <a href="#configuration">Configuration</a> ·
  <a href="#documentation">Documentation</a> ·
  <a href="#security">Security</a>
</p>

## Overview

- **Agent-centric workbench by default** — Opens directly to the Agents workbench at `/` (configurable back to **Hosts** under Settings), with **Focus Inbox** (multi-parent actionable queue with snooze/wake sync) and **Host Project Tree** views, lightweight background auto-discovery across `herdr` and `tmux` instances on your hosts (keeping plain shells neatly on **Terminals**), plus a blank-tab **New conversation** flow (`Alt+N` / `⌥N`, and `Ctrl+N` / `⌘N` in standalone PWA) with inferred per-CLI models, pre-launch checks, and a cross-host **History** tab.
- **Readable conversations** — Each agent's log rendered as turns: formatted answers, categorized turn-end tool summaries with collapsible per-turn inline diffs and duration dividers, a live running status bar above the composer, quiet remaining-quota status popover, search, and Markdown export.
- **Answers without the terminal** — Send prompts, approve commands, answer questions, queue or broadcast messages, stop a turn, and switch models or permission modes.
- **Review beside the conversation** — Collapsible right context panel with **Changes** (this turn, working tree, and base-branch diffs with line comments sent back to the agent), **Files** (with directory pinning), and a side-by-side **Terminal** protected by a single-controller lease, plus git worktree badges, compact forwarded-port preview chips, tasks, context, and cost.
- **A full terminal as well** — Persistent `herdr` and `tmux` sessions in tabs, standalone temporary SSH terminals (`/t`) that save nothing to your host list, an SFTP file browser, port forwarding, VS Code in the browser, and jump hosts.
- **Phones and tablets** — Single-hand approval flow with in-place **Chat | Terminal** switching, a dedicated mobile **Terminals** tab, touch key bar and gestures, voice dictation, and an installable app whose Web Push alerts open the waiting agent.
- **Teams** — Accounts with OpenID Connect SSO and TOTP, per-user hosts and keys, administrator policies, session recording, and an audit log.
- **Scripts** — Scoped personal access tokens, the `/api/v1` REST API, and the `corralctl` CLI.

Every feature in detail, with screenshots: [Features](docs/features.md).

## Screenshots

The agent workbench: every agent in one list, beside the conversation of the one you picked.

<p align="center">
  <img src="docs/screenshots/agents-desktop.png" width="900" alt="Corral Agents page on desktop in light mode: eleven Claude Code and Codex agents grouped by needs you, working and idle, with helper agents nested under the lead agent; the lead agent's conversation open with collapsed tool calls, a changed-file summary, a running background command, the task list and the composer">
</p>

The terminal, with the agents' herdr session and a tab for each host.

<p align="center">
  <img src="docs/screenshots/terminal-desktop.png" width="900" alt="Corral terminal on desktop in light mode: a herdr session with the lead agent and its two helpers side by side, the herdr workspace and agent list on the left, and session tabs for four hosts with waiting and working counts along the top">
</p>

On a phone: the agent list, an approval waiting for an answer, and a shell.

<p align="center">
  <img src="docs/screenshots/phone-agents.png" width="260" alt="Corral Agents list on a phone: the agent waiting for approval at the top, then working and idle agents">
  <img src="docs/screenshots/phone-reply.png" width="260" alt="Answering a permission prompt on a phone: the command to approve, the agent's choices as buttons, and a box for writing a different answer">
  <img src="docs/screenshots/phone-terminal.png" width="260" alt="Corral terminal on a phone: a shell on a server showing a branch's git log, status and changed files, above the touch key bar with Esc, Tab, Ctrl, Alt and arrow keys">
</p>

## Getting Started

Corral runs as a single container (`ghcr.io/ihainan/corral`, `linux/amd64` and `linux/arm64`) or a standalone Linux binary from [GitHub Releases](https://github.com/ihainan/corral/releases), with the web UI embedded and state stored in SQLite.

### Try It Locally

Generate the master key **once only** (keep it separate from database backups and never overwrite an existing key file):

```sh
[ -e corral.key ] && echo "corral.key already exists; reusing it" || (umask 077; docker run --rm ghcr.io/ihainan/corral genkey > corral.key)
docker run -d --name corral --stop-timeout 30 \
  -p 127.0.0.1:8080:8080 -v corral-data:/data \
  -e CORRAL_PUBLIC_URL=http://127.0.0.1:8080 \
  -e CORRAL_MASTER_KEY="$(cat corral.key)" \
  ghcr.io/ihainan/corral
docker logs corral   # prints the one-time setup link for the first administrator (valid until restart)
```

Open the setup link and create the administrator account (if Corral restarts before setup finishes, copy the new link from the latest `docker logs corral` output). Then connect your first server directly from the workbench card using SSH key authentication (or a one-time password that installs a Corral SSH key automatically; policy-permitted saved passwords are also supported, and standalone temporary SSH terminals are available under `/t` without saving the host). Corral automatically discovers running `herdr` and `tmux` agent sessions on your hosts, or offers one-click `herdr` installation.

> **Connecting to the machine running Corral:** Loopback addresses (`127.0.0.1`, `localhost`) are blocked by default, and inside a Docker container `127.0.0.1` refers to the container itself rather than your host. Use your machine's LAN or Tailscale IP address, or start the container with `--add-host=host.docker.internal:host-gateway` and add `host.docker.internal` as the host address.

### Moving from a Local Trial to Production

Docker Compose prefixes volume names with the project directory (`<project>_corral-data`), so switching directly to the Compose file below would create a new empty volume. To keep your trial data and accounts:

1. Stop and remove the trial container (the `corral-data` volume stays intact): `docker stop --time 30 corral && docker rm corral`.
2. Reuse your existing `corral.key` in `.env` instead of generating a new key:
   ```sh
   [ -e .env ] && echo ".env already exists; keep your existing CORRAL_MASTER_KEY" || (umask 077; echo "CORRAL_MASTER_KEY=$(cat corral.key)" > .env)
   ```
3. Under `volumes:` in `compose.yaml`, mark `corral-data:` as `external: true` so Compose attaches to the existing `corral-data` volume.
4. Set `CORRAL_PUBLIC_URL` to your HTTPS address and start with `docker compose up -d`.

### Deploy on a Server

`CORRAL_PUBLIC_URL` must be the exact origin users open in the browser (scheme, host, and non-default port, with no path). Generate `.env` **once only** alongside `compose.yaml` (optionally set `IMAGE_TAG` in `.env` to a release tag from [GitHub Releases](https://github.com/ihainan/corral/releases), without the leading `v`, e.g. `X.Y.Z`):

```sh
if [ -e .env ]; then echo ".env already exists; keep your existing CORRAL_MASTER_KEY" >&2; else (umask 077; echo "CORRAL_MASTER_KEY=$(docker run --rm ghcr.io/ihainan/corral genkey)" > .env); fi
```

```yaml
services:
  corral:
    image: ghcr.io/ihainan/corral:${IMAGE_TAG:-latest}  # pin IMAGE_TAG in .env for production
    restart: unless-stopped
    stop_grace_period: 30s
    ports: ["127.0.0.1:8080:8080"]
    environment:
      CORRAL_PUBLIC_URL: https://ssh.example.com
      CORRAL_MASTER_KEY: ${CORRAL_MASTER_KEY:?}
      # Trust only the reverse proxy's exact IP (for a host proxy reaching a bridge-networked container,
      # use the Docker bridge gateway IP such as 172.17.0.1/32; use 127.0.0.1/32 only for native or host-networked runs)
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

Start Corral and read the one-time setup link from the startup log:

```sh
docker compose up -d
docker compose logs corral   # confirm "corral listening" and copy the one-time setup link
```

Serve Corral behind an HTTPS reverse proxy (or `tailscale serve`) that forwards WebSocket upgrades and disables response buffering (see [`deploy/nginx.conf.example`](deploy/nginx.conf.example)). Open the printed setup link in your browser to create the first administrator account (if Corral restarts before setup finishes, copy the new link from the latest logs), then sign in and confirm the **Hosts** page loads. For reverse proxy configuration, forwarded ports, VS Code, and standalone `systemd` deployments, see [Deployment](docs/deployment.md) and [Operations](docs/operations.md).

## Configuration

Only `CORRAL_PUBLIC_URL` and `CORRAL_MASTER_KEY` (or `CORRAL_MASTER_KEY_FILE`) are required. Other options are split between deployment-only environment variables (which require restarting the gateway) and runtime settings under **Settings → System Settings** (where setting the matching environment variable takes precedence and locks the UI control):

| Scope | Examples | Where to configure | Locked by env var |
|---|---|---|---|
| Deployment-only (restart required) | `CORRAL_PUBLIC_URL`, `CORRAL_EXTRA_URLS`, `CORRAL_MASTER_KEY`, `CORRAL_TRUSTED_PROXIES`, network allow/deny lists (`CORRAL_ALLOWED_NETWORKS`, `CORRAL_DENIED_NETWORKS`), OIDC SSO (`CORRAL_OIDC_*`), `CORRAL_LOCAL_LOGIN`, port forwarding domain (`CORRAL_FORWARD_DOMAIN`), exited-agent tracking switch (`CORRAL_EXITED_AGENTS`, experimental, disabled by default; set `on` to opt in) | Environment variables only | Always deployment-controlled |
| Runtime settings (hot-reloaded) | Auxiliary LLM (`CORRAL_AUX_LLM_*`), speech recognition (`CORRAL_SPEECH_*`), session recording (`CORRAL_RECORDING*`), upload/session limits (`CORRAL_UPLOAD_MAX_MB`, `CORRAL_MAX_SESSIONS_PER_USER`, `CORRAL_SSH_MAX_SESSIONS`, `CORRAL_DETACH_TIMEOUT`), login timeouts (`CORRAL_LOGIN_IDLE_TIMEOUT`, `CORRAL_LOGIN_MAX_AGE`), default language (`CORRAL_DEFAULT_LANGUAGE`), `corrald` switch (`CORRAL_CORRALD_DISABLED`), webhook prefixes (`CORRAL_WEBHOOK_PREFIXES`), VS Code toggle (`CORRAL_CODE_SERVER`) | Environment variables or **Settings → System Settings** | Yes (matching env var locks UI; env-supplied API key also locks its paired base URL) |
| Admin UI only (database-backed) | Personal access tokens switch, security policies (require two-step sign-in, forbid saved host passwords) | **Settings → System Settings** | No |

See [Configuration](docs/configuration.md) for the complete reference.

## Documentation

- [Features](docs/features.md) — Every feature in detail, with screenshots.
- [Deployment](docs/deployment.md) — Docker, Docker Compose, reverse proxy, multiple domains, forwarded ports, VS Code, and session restoration.
- [Configuration](docs/configuration.md) — Complete reference of all `CORRAL_*` environment variables, defaults, validation rules, and Admin System Settings precedence.
- [Operations](docs/operations.md) — Backup and restore (SQLite WAL + master key), upgrades and one-way migrations, troubleshooting, and running without Docker (`systemd`).
- [Host Requirements and Capabilities](docs/hosts.md) — Target host prerequisites (`/proc`, `herdr`, `tmux`, `python3`/`sqlite3`), `herdr` vs `tmux` vs plain shell capability matrix, tested agent versions, and unsupported scenarios.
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
