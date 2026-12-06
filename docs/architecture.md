**English** | [简体中文](zh-CN/architecture.md)

# Architecture

This document describes Corral's runtime components, data flows, trust boundaries, and repository structure for operators and contributors.

## Components

Corral runs as a single Go server binary (`corral`) with the web application embedded. An optional per-host helper binary (`corrald`) can be installed on Linux target hosts under the user's own account.

```mermaid
flowchart LR
    Browser["Browser / PWA<br/>(React + xterm.js)"]
    Proxy["HTTPS Reverse Proxy<br/>(TLS + WebSocket)"]

    subgraph Gateway["Corral Gateway (Go binary)"]
        Web["HTTP / WebSocket API<br/>(internal/web + embedded UI)"]
        Auth["Auth & OIDC<br/>(internal/auth)"]
        Terms["Session Manager<br/>(internal/term + internal/record)"]
        SSH["SSH & SFTP Layer<br/>(internal/sshx + internal/netguard)"]
        Convo["Agent Discovery & Parsers<br/>(internal/convo + internal/herdr)"]
        Notify["Web Push & Webhooks<br/>(internal/notify)"]
        Aux["Aux LLM & Speech<br/>(internal/speech + aux_llm)"]
        Store["SQLite WAL + Vault<br/>(internal/store + internal/vault)"]
    end

    subgraph Host["Target Host (SSH)"]
        SSHD["OpenSSH sshd"]
        Mux["herdr / tmux / Login Shell"]
        Agents["Coding Agents + Logs<br/>(/proc, JSONL, SQLite)"]
        Corrald["Optional corrald<br/>(Unix socket)"]
        CodeSrv["Optional code-server"]
    end

    External["External Services<br/>(Push Relays, Webhooks, OIDC,<br/>Aux LLM, Speech API)"]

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
    SSH <-->|"SSH (PTY, exec, SFTP,<br/>direct-tcpip, streamlocal)"| SSHD
    SSHD <--> Mux
    Mux <--> Agents
    SSHD <-->|"direct-streamlocal"| Corrald
    Corrald --> Agents
    SSHD <-->|"direct-tcpip"| CodeSrv
    Notify --> External
    Auth --> External
    Aux --> External
```

- **Go Gateway (`cmd/corral`, `internal/web`)**: Single-binary HTTP/WebSocket server serving the embedded web UI and JSON/WebSocket APIs. Handles authentication, same-origin enforcement, rate limiting, audit logging, live terminal multiplexing, agent workbench APIs, file transfers, HTTP port forwarding, and administration.
- **Embedded Web Frontend (`web/`)**: React 19 + TypeScript single-page application bundled with Vite and embedded into the Go binary via `go:embed` (`web/embed.go`). Uses `@xterm/xterm` (with WebGL, fit, unicode11, and web-links addons) for terminal rendering, plus a service worker (`web/public/sw.js`) for PWA installability and Web Push handling.
- **SSH and Network Guard Layer (`internal/sshx`, `internal/netguard`, `internal/sftplite`)**: Opens outbound SSH connections using `golang.org/x/crypto/ssh` with single-hop jump host support, strict host key pinning (TOFU with explicit rotation confirmation), DNS-once IP validation against `CORRAL_ALLOWED_NETWORKS` / `CORRAL_DENIED_NETWORKS`, and a per-connection `"session"` channel quota (`CORRAL_SSH_MAX_SESSIONS`, default `9`) to stay below OpenSSH's `MaxSessions` limit.
- **Terminal Sessions and Multiplexers (`internal/term`, `internal/herdr`, `internal/record`)**: Holds persistent SSH PTY sessions on the gateway so browser disconnects do not kill sessions. Maintains a 2 MiB output ring buffer per session and terminal mode replay state (`internal/term/modes.go`) so reconnecting browsers catch up accurately. Integrates with `tmux` (default socket via `tmux -u`) and `herdr` (via `herdr`'s Unix socket forwarded over OpenSSH `direct-streamlocal@openssh.com`). Optionally records session output to gzip-compressed asciicast v2 files (`internal/record`).
- **Agent Discovery and Conversation Parsing (`internal/convo`, `internal/web/conversation.go`, `internal/web/convo_*.go`)**: Locates coding agent processes on Linux hosts through `/proc` and pane metadata, reads their native session logs (JSONL files over SFTP/exec for Claude Code, Codex, Antigravity, and Pi; read-only `python3` + `sqlite3` queries for OpenCode, Devin, and metadata lookups), and normalizes turns, tool calls, diffs, permission cards, subagent trees, and background tasks into a unified conversation model.
- **Optional Host Helper Daemon (`cmd/corrald`, `internal/corrald/`)**: User-consented, unprivileged Go daemon installed under `~/.local/lib/corral/` on Linux hosts. Listens exclusively on a user-owned Unix domain socket (`~/.local/state/corral/corrald/<machine-id>/corrald.sock`) forwarded over the existing SSH connection. Serves typed operations (process/agent discovery, log tailing, `herdr` event streaming, pane screen reads, and gated input sending) without running arbitrary shell commands, reducing SSH session channel usage and delivering immediate status updates. Exits automatically after 10 minutes with no connected gateway.
- **Notifications and Webhooks (`internal/notify`, `internal/web/notify*.go`)**: Server-side detection of agent waiting, error, completion, and terminal bell/OSC events. Delivers RFC 8291 encrypted Web Push messages (via VAPID keys stored in SQLite) to registered browser endpoints and optional HTTP webhooks permitted by `CORRAL_WEBHOOK_PREFIXES`.
- **Persistence and Secret Vault (`internal/store`, `internal/vault`)**: Pure-Go SQLite (`modernc.org/sqlite`) database in WAL mode (`CORRAL_DATA_DIR/corral.db`) with embedded forward-only SQL migrations (`internal/store/migrations/`). Sensitive rows (SSH credentials, TOTP secrets, user/org auxiliary LLM and speech API keys) are envelope-encrypted by `internal/vault` with per-secret AES-256-GCM data keys wrapped by `CORRAL_MASTER_KEY`.
- **Auxiliary Services (`internal/speech`, `internal/web/aux_llm.go`, `internal/codeserver`)**: Optional server-side speech-to-text proxying (`CORRAL_SPEECH_*`), organization/user auxiliary LLM requests for thinking-block translation/summarization (`CORRAL_AUX_LLM_*`), and on-demand `code-server` installation and reverse proxying over SSH port forwarding (`CORRAL_FORWARD_DOMAIN`).

## Data Flow

### Browser ↔ Gateway

- **REST API (`/api/*`)**: Authenticated via `HttpOnly`, `SameSite=Lax` session cookies (`__Host-` prefixed over HTTPS). State-changing requests and WebSocket upgrades enforce `Origin` checks against `CORRAL_PUBLIC_URL` and `CORRAL_EXTRA_URLS`. Responses on signed-in and admin-only routes include the `X-Corral-Version` header so open tabs (including `/agents`) detect gateway upgrades without waiting for a tab visibility change or terminal WebSocket reconnect; the resulting reload notice stays visible until reloaded or closed.
- **Terminal WebSockets (`/api/sessions/{id}/ws` and pane WebSockets)**: Stream raw PTY output chunks with monotonic byte offsets (enabling lossless replay from the 2 MiB ring buffer on reconnect), keyboard input, terminal resize events, and sideband `herdr` metadata.
- **Live Events WebSocket (`/api/events/ws`)**: Pushes real-time session and agent status updates to the workbench UI.
- **Forwarded Subdomains (`<port>-<id>.<domain>`, `code-<id>.<domain>`)**: Authenticated per request against the signed-in Corral user and proxied to the target host over SSH `direct-tcpip` channels.

### Gateway ↔ Target Host

- **Single SSH transport per terminal session**: The gateway dials the target host (directly or through a single-hop jump host) after validating every resolved IP via `internal/netguard`.
- **Multiplexed SSH channels**:
  - **PTY `"session"` channel**: Interactive shell, `tmux -u attach-session`/`new-session`, or `herdr` attach.
  - **Short-lived `"session"` exec / SFTP channels**: Host capability probes, session listing, file browser operations, git/process inspection, and fallback agent log reads (throttled by `CORRAL_SSH_MAX_SESSIONS`).
  - **Unix socket forwarding (`direct-streamlocal@openssh.com`)**: Connects to `herdr`'s control socket and, when enabled, `corrald`'s Unix socket. Does not consume OpenSSH `MaxSessions` slots.
  - **TCP port forwarding (`direct-tcpip`)**: Forwards HTTP traffic to host-local services and `code-server`.

## Trust Boundaries

Corral operates as a **self-hosted privileged SSH gateway**, not an end-to-end encrypted relay:

- The gateway holds `CORRAL_MASTER_KEY` in memory to decrypt saved SSH credentials when opening host connections, and it processes plaintext terminal streams, agent logs, uploaded files, and optional session recordings.
- Each Corral user's hosts, credentials, and agent conversations are isolated in the database by `owner_id` (enforced in `internal/store` queries).
- Target hosts are reached strictly as the SSH account configured by the user; `corrald` runs unprivileged under that same Linux account and enforces a signed/hashed capability manifest.

For the complete threat model, encryption details, network egress controls, `corrald` guarantees, and known limitations, see [Security](security.md).

## Codebase Guide

| Path | Responsibility |
|---|---|
| `cmd/corral/` | Gateway CLI entrypoint (`serve`, `genkey`, `rekey`, `version`), startup lifecycle, graceful shutdown, and server lock (`corral.lock`). |
| `cmd/corrald/` | Host helper daemon binary entrypoint (`corrald`). |
| `internal/config/` | Environment variable loading, validation, defaults, and `EnvSet` tracking for Admin UI locking. |
| `internal/store/` | SQLite WAL persistence layer, owner-scoped queries, `rekey.go` secret enumeration, and forward-only SQL migrations (`migrations/`). |
| `internal/vault/` | AES-256-GCM envelope encryption, `key_id` derivation, multi-key decryption, and re-wrapping for master key rotation. |
| `internal/auth/` | Argon2id password hashing, login session lifecycle, TOTP/recovery codes, and OIDC Relying Party (`oidc.go`). |
| `internal/netguard/` | DNS-once IP resolution and CIDR allow/deny enforcement (including embedded IPv4-in-IPv6 checks and always-denied metadata ranges). |
| `internal/sshx/` | SSH dialing, host key verification, single-hop jump hosts, command execution, and per-client session channel quota (`session_quota.go`). |
| `internal/sftplite/` | Lightweight SFTP client used for file browsing, uploads, and remote log reads. |
| `internal/term/` | Live terminal session manager, 2 MiB output ring buffer, viewer/watcher fan-out, terminal mode tracking (`modes.go`), and `tmux`/`herdr` launch commands. |
| `internal/herdr/` | `herdr` session discovery, Unix socket client (`wire/`), status watcher (`watch.go`), and bundled one-click installer (`installer.go`, `dist.go`). |
| `internal/convo/` | Conversation log parsers for Claude Code (`claude.go`), Codex (`codex.go`), OpenCode (`opencode.go`), Antigravity (`agy.go`), Devin (`devin.go`), and Pi (`pi.go`), plus subagent tree and menu/card parsing. |
| `internal/corrald/` | Host helper daemon implementation (`daemon/`), host-side agent/pane RPC service (`agent/`), gateway-side lifecycle & client manager (`gw/`), and framed wire protocol & capability manifest (`proto/`). |
| `internal/notify/` | Web Push (VAPID + RFC 8291) and webhook dispatcher with per-user rate limiting, collapsing, and summary alerts. |
| `internal/record/` | Non-blocking gzip-compressed asciicast v2 session recorder and reader. |
| `internal/speech/` | Server-side speech-to-text adapters (`openaicompat` and `chataudio`), WAV validation, provider presets, and text normalization. |
| `internal/codeserver/` | On-demand `code-server` and Chinese language pack installation with SHA-256 verification. |
| `internal/askhook/` | Optional Claude Code question hook installer for `~/.claude/settings.json`. |
| `internal/web/` | HTTP/WebSocket handlers, route access control (`server.go`), Admin System Settings (`system_settings.go`), host/session/agent/file/forward/recording APIs, and `corrald` integration. |
| `web/` | Embedded React + TypeScript frontend (`src/pages/`, `src/components/`, `src/terminal/`, `src/speech/`, `public/sw.js`). |
| `deploy/` | Reverse proxy configuration examples (`nginx.conf.example`). |
| `test/` | Local test SSH server (`test/sshd/`) and end-to-end test fixtures. |
| `scripts/` | Build and verification helpers (`fetch-herdr.sh`, third-party notice generation, Codex checks). |
