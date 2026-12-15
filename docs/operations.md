**English** | [简体中文](zh-CN/operations.md)

# Operations

This document covers backing up and restoring a Corral deployment, upgrading safely, troubleshooting common failures, and running Corral outside Docker with `systemd`.

## Backup and Restore

### Data Directory Layout

Corral stores all persistent state under `CORRAL_DATA_DIR` (default `./data`, `/data` in the container image, created with mode `0700`):

- `corral.db`, `corral.db-wal`, `corral.db-shm` — SQLite database opened in WAL mode (`journal_mode=WAL`, `foreign_keys=1`, `busy_timeout=5000`, `synchronous=NORMAL`).
- `corral.lock` — exclusive `flock` lock file preventing two gateway processes from opening the same data directory simultaneously.
- `recordings/` — gzip-compressed asciicast v2 session recordings (`<session-id>.cast.gz`) when session recording is enabled.

### Master Key Preservation

Corral envelope-encrypts all stored secrets in SQLite:

- SSH private keys, passphrases, and passwords (`credentials`)
- Two-step authenticator secrets (`totp`)
- Per-user auxiliary model API keys (`translate`) and speech recognition API keys (`speech`)
- Organization-level auxiliary model and speech recognition API keys saved via **Settings → System Settings** (`system_secrets`)

Each secret is encrypted with a random 32-byte AES-256-GCM data encryption key (DEK), and the DEK is wrapped with `CORRAL_MASTER_KEY` (32 bytes, base64-encoded) along with row-bound associated data and a `key_id` (`SHA-256("corral-master-key-id:" || key)[:6]`).

**Back up `CORRAL_MASTER_KEY` (or the file referenced by `CORRAL_MASTER_KEY_FILE`) as well, and store it separately from database backups.**

- If someone obtains both `corral.db` and `CORRAL_MASTER_KEY`, they can decrypt every stored credential.
- If `CORRAL_MASTER_KEY` is lost or changed without rotation, **every encrypted secret in the database becomes unreadable** (`vault: cannot decrypt secret`):
  - **Ordinary stored secrets** (host SSH credentials, TOTP secrets, per-user and organization API keys, webhook credentials): the gateway still starts and logs one warning per unreadable row; users must re-enter affected host credentials and API keys, and administrators must reset two-step sign-in for affected accounts.
  - **System Web Push VAPID private key (`system_secrets.vapid_private`)**: the gateway still starts, but logs an error and disables Web Push without overwriting the stored key (in case the wrong `CORRAL_MASTER_KEY` was supplied by mistake). Restore the original `CORRAL_MASTER_KEY` (or set `CORRAL_MASTER_KEY_PREVIOUS` and run `corral rekey`), or—if the original key is permanently lost—run `corral reset-vapid` while the gateway is stopped, or restart Corral immediately afterward (otherwise a running gateway may still accept new subscriptions with the old in-memory public key):
    ```sh
    # Docker (or: docker compose exec corral corral reset-vapid)
    docker exec corral corral reset-vapid
    docker restart corral
    ```
    After regenerating the VAPID keypair, users will need to re-enable browser push notifications on their devices.
- If a key rotation is in progress, back up both `CORRAL_MASTER_KEY` and `CORRAL_MASTER_KEY_PREVIOUS` until `corral rekey` finishes with `failed=0 remaining=0`.

### Online Backup (SQLite WAL Mode)

Do **not** copy `corral.db` with `cp` or `tar` while Corral is running: in WAL mode, uncommitted or uncheckpointed pages live in `corral.db-wal`, and copying the files without coordination can produce a corrupt snapshot.

Use `corral backup` (built into the container image and standalone binary; runs SQLite's online `VACUUM INTO` and refuses to overwrite an existing file) while the gateway stays online. **Remember: `corral backup` does not include `CORRAL_MASTER_KEY`—back up your master key (`corral.key` / `.env` / `/etc/corral/master.key`) separately and store it apart from database backups.**

With Docker (`docker run`):

```sh
TS="$(date -u +%Y%m%dT%H%M%SZ)"
docker exec corral corral backup "/tmp/corral-${TS}.db"
docker cp "corral:/tmp/corral-${TS}.db" "/backups/corral-${TS}.db"
docker exec corral rm -f "/tmp/corral-${TS}.db"
```

With Docker Compose:

```sh
TS="$(date -u +%Y%m%dT%H%M%SZ)"
docker compose exec corral corral backup "/tmp/corral-${TS}.db"
docker compose cp "corral:/tmp/corral-${TS}.db" "/backups/corral-${TS}.db"
docker compose exec corral rm -f "/tmp/corral-${TS}.db"
```

With a standalone binary (`systemd`):

```sh
sudo -u corral CORRAL_DATA_DIR=/var/lib/corral /usr/local/bin/corral backup "/backups/corral-$(date -u +%Y%m%dT%H%M%SZ).db"
```

Alternatively, `sqlite3 /var/lib/corral/corral.db ".backup '/backups/corral-$(date -u +%Y%m%dT%H%M%SZ).db'"` also creates a consistent online snapshot.

If session recording is enabled and you want to preserve recordings, copy `CORRAL_DATA_DIR/recordings/` separately (active recordings flush every 2 seconds).

### Cold Backup (Stopped Gateway)

Alternatively, stop Corral gracefully so SQLite checkpoints cleanly, then archive the data directory:

```sh
docker stop --time 30 corral
tar -czf /backups/corral-data-$(date -u +%Y%m%dT%H%M%SZ).tar.gz -C /path/to/corral-data corral.db recordings
docker start corral
```

If `corral.db-wal` or `corral.db-shm` remain present after stopping (for example after an unclean shutdown), include all three files (`corral.db`, `corral.db-wal`, `corral.db-shm`) together in the archive.

### Restore Procedure

1. Stop the running Corral instance (`docker stop --time 30 corral` or `systemctl stop corral`).
2. Back up or move aside the existing `CORRAL_DATA_DIR/corral.db*` files.
3. Place the restored `corral.db` into `CORRAL_DATA_DIR`. If restoring from a `sqlite3 .backup` snapshot, remove any stale `corral.db-wal` and `corral.db-shm` files so SQLite does not replay old WAL frames onto the restored database.
4. Restore `recordings/` into `CORRAL_DATA_DIR/recordings/` if needed.
5. Verify ownership and permissions: `CORRAL_DATA_DIR` must be readable and writable by the Corral user (uid `10001` in the container image, or the `corral` system user) with mode `0700`.
6. Ensure `CORRAL_MASTER_KEY` (or `CORRAL_MASTER_KEY_FILE`) matches the key used when the backup was created.
7. Start Corral and inspect startup logs to confirm no `"stored secret cannot be decrypted"` warnings appear.

## Upgrading

### One-Way Database Migrations

On startup, Corral automatically runs any pending SQL migrations embedded in the binary (`internal/store/migrations/*.sql`) inside per-file transactions and records applied filenames in `schema_migrations`.

**Migrations are strictly forward-only.** Downgrading to an older Corral binary or container image against a database migrated by a newer release is not supported. Always create a verified backup of `corral.db` before upgrading.

### Container Upgrade Steps

Pin a specific release tag (`ghcr.io/ihainan/corral:<version>`, where release `vX.Y.Z` on [GitHub Releases](https://github.com/ihainan/corral/releases) corresponds to tag `X.Y.Z` without the leading `v`) rather than `:latest` so upgrades are deliberate and reproducible.

1. Back up `corral.db` (see [Backup and Restore](#backup-and-restore)).
2. Pull the target image:
   ```sh
   docker pull ghcr.io/ihainan/corral:<version>
   ```
3. Update the image tag (`IMAGE_TAG` in `.env`, `compose.yaml`, or your `docker run` command). Ensure `stop_grace_period: 30s` (or `--stop-timeout 30`) is configured so Corral has time within its 20-second shutdown budget to drain requests, close connections, and persist open `tmux`/`herdr` tabs for automatic restoration.
4. Recreate the container:
   - **Docker Compose**:
     ```sh
     docker compose up -d
     ```
   - **Docker (`docker run`)** — stop and remove the old container, then start the new image with the **same data volume** (`corral-data:/data`) and the **same master key** (`corral.key`):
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
5. Check startup logs (`docker compose logs -f corral` or `docker logs -f corral`) and confirm the `"corral listening"` line shows the expected version and no migration or vault errors were logged.

### Standalone Binary Upgrade Steps

1. Back up `corral.db`.
2. Download the new release archive and verify its SHA-256 checksum against the release checksums file.
3. Stop the service:
   ```sh
   sudo systemctl stop corral
   ```
4. Replace `/usr/local/bin/corral` and, if used, the bundled `corrald/` and `herdr/` directories (see `CORRAL_CORRALD_DIR` and `CORRAL_HERDR_DIR`).
5. Start the service and check logs:
   ```sh
   sudo systemctl start corral
   sudo journalctl -u corral -n 100 --no-pager
   ```

## Troubleshooting

### Account Recovery (Resetting a Forgotten Password)

If an administrator (including the sole administrator on a personal deployment) forgets their password, reset it directly on the server with `corral reset-password <username>`. The command generates a random one-time password, revokes all active browser sessions and personal access tokens for that account, and requires choosing a new password on the next sign-in:

- **Docker (`docker run`)**:
  ```sh
  docker exec corral corral reset-password <username>
  ```
- **Docker Compose**:
  ```sh
  docker compose exec corral corral reset-password <username>
  ```
- **Standalone binary (`systemd`)**:
  ```sh
  sudo -u corral CORRAL_DATA_DIR=/var/lib/corral /usr/local/bin/corral reset-password <username>
  ```

Optional flags: pass `--password-stdin` to supply your own password on standard input (so it never appears in shell arguments), or `--no-must-change` to skip the forced password change on next sign-in. Already-open terminal connections stay active until the next periodic login recheck (up to roughly one minute) unless you restart Corral. If the running gateway currently holds an in-memory login lockout for the account after repeated failed attempts, wait for the lockout window to expire or restart Corral.

### Host Connection Failures

| Error / Code | Cause | Resolution |
|---|---|---|
| `target_forbidden`: `this address is not allowed (CORRAL_ALLOWED_NETWORKS, CORRAL_DENIED_NETWORKS)` | The target hostname resolved to an IP address blocked by `CORRAL_ALLOWED_NETWORKS`, `CORRAL_DENIED_NETWORKS`, default loopback blocking, or the always-denied ranges (link-local, cloud metadata, multicast, reserved). If a hostname resolves to multiple IPs and any one is forbidden, the entire connection is refused. | Verify DNS resolution from the gateway host. **Inside Docker, `127.0.0.1` points to the container itself, not the host machine**—use the host's LAN or Tailscale IP (or start the container with `--add-host=host.docker.internal:host-gateway` and connect to `host.docker.internal`). For native non-Docker deployments that intentionally connect to localhost, set `CORRAL_ALLOWED_NETWORKS` explicitly to cover your host subnets and include `127.0.0.1/32` or `::1/128`. Always-denied ranges cannot be overridden. |
| `auth_failed`: `the host rejected the user name or credential` | Username, password, or SSH private key was rejected by the remote `sshd`, or the server does not offer the authentication method tried (`the host does not offer this way of signing in`). | Confirm the username and credential, check `/var/log/auth.log` or `journalctl -u sshd` on the target host, and verify `PubkeyAuthentication` / `PasswordAuthentication` in `sshd_config`. |
| `connect_failed` (`reason: bad_key`) | The stored private key could not be parsed or its passphrase did not decrypt it (`cannot use private key`). | Re-upload the PEM/OpenSSH private key and verify its passphrase. |
| `connect_failed` (`reason: timeout`, `refused`, `dns`, `unreachable`, `handshake`) | TCP dial timed out (15-second dial timeout), port was closed, DNS lookup failed, route was unreachable, or SSH handshake failed. | Test reachability from the gateway container/host (`nc -vz <host> <port>`), check firewalls and security groups, and confirm `sshd` is listening on the configured port. |
| `jump host: it could not connect to the host` / `jump host: its address is not allowed` / `jump host: it rejected the user name or credential` | Connection failed at the jump host or while opening the `direct-tcpip` channel through it. | Verify the jump host itself connects directly, check `CORRAL_ALLOWED_NETWORKS` for the jump host address, and ensure `AllowTcpForwarding yes` is enabled in the jump host's `sshd_config`. |
| `another corral server is already running for data directory` | Another process holds the exclusive `flock` on `CORRAL_DATA_DIR/corral.lock`. | Stop the existing Corral process before starting a new one. Do not run multiple Corral instances against the same `CORRAL_DATA_DIR`. |

### Host Key Changes

When a target host (or jump host) presents a different SSH host key than the pinned key recorded on first connection, Corral refuses the connection before sending any credentials and returns HTTP `409 Conflict` (`host_key_changed`: `the host key has changed`, or `jump host: its host key changed`), logging `hostkey.mismatch` in the audit log with both `expected` and `got` SHA-256 fingerprints.

1. Verify the change out of band on the target host (for example after an OS reinstall or key rotation):
   ```sh
   ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
   ```
2. Compare the printed `SHA256:...` fingerprint against the `got` fingerprint shown in Corral.
3. If it matches, accept the new fingerprint in the Corral connection dialog. Accepting a rotated key invalidates prior connections, closes existing port forwards and VS Code instances for that host, and detaches `corrald` (optionally preserving `corrald` authorization for the new fingerprint unless unchecked).
4. If the fingerprint does **not** match, do not accept it; investigate possible IP reuse or a man-in-the-middle condition.

### `herdr` or `tmux` Not Recognized

- **Non-interactive `PATH`**: During session listing, Corral searches `$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH` (and `$HOME/.cargo/bin` for `herdr`). If `tmux` or `herdr` is installed in another directory, symlink it into `~/.local/bin` or `/usr/local/bin`.
- **`herdr` minimum version**: Corral requires `herdr >= 0.9.5` and expects `herdr session list --json` to output valid JSON. Verify on the target host with `herdr --version` and `herdr session list --json`.
- **`tmux` naming and socket behavior**: By default Corral runs `tmux -u list-sessions` against the default `tmux` server socket, or against the custom `-L <name>` / `-S <path>` socket configured in the host's settings (`tmux_socket`). Existing sessions with valid UTF-8 names up to 256 bytes and without control characters (spaces, `.`, `:`, and non-ASCII characters are allowed) are listed in full (creating or renaming a session from Corral also disallows `#` and a trailing `;`). If your sessions live on a custom `tmux` socket, configure that socket in the host's advanced settings.
- **OpenSSH `MaxSessions` exhaustion**: By default Corral caps concurrent SSH `"session"` channels at `CORRAL_SSH_MAX_SESSIONS=9` (leaving 1 slot below OpenSSH's default `MaxSessions 10`). If the target host lowers `MaxSessions` in `sshd_config`, probes or exec commands may fail; lower `CORRAL_SSH_MAX_SESSIONS` (minimum `4`) or raise `MaxSessions` on the host.

### Coding Agents Not Detected or Conversations Unreadable

- **Non-Linux host or restricted `/proc` (`noproc`)**: Agent discovery reads `/proc/<pid>/stat`, `/proc/<pid>/cmdline`, `/proc/<pid>/environ`, `/proc/<pid>/cwd`, and `/proc/<pid>/fd`. On macOS, BSD, or Linux systems mounted with restrictive `hidepid` rules that block reading the user's own `/proc` entries, Corral receives `noproc` and provides terminal access only.
- **Missing `python3` or `sqlite3` (`no_reader`)**: Reading OpenCode and Devin conversations (as well as Antigravity and Codex SQLite metadata/session lists) invokes `python3 -I` with Python's standard-library `sqlite3` module on the target host. Install `python3` (and `python3-sqlite3` if packaged separately) on the host.
- **Session type and nesting limits**: Both `herdr` and open `tmux` sessions populate per-pane entries in the live Agents list on Linux hosts (only `tmux` sessions currently open in Corral are scanned; open `tmux` sessions with no detected agents appear under **Others**). Agents started inside a second-hop SSH session, inside a `docker exec` container, or inside nested `tmux` sessions cannot be correlated via the host's `/proc` tree. See [Host Requirements and Capabilities](hosts.md).
- **Host helper daemon (`corrald`)**: If `corrald` is enabled on the host and status updates stall, inspect `~/.local/state/corral/corrald/<machine-id>/corrald.log` on the target host, or check whether `CORRAL_CORRALD_DISABLED=on` is set on the gateway. Using **Use gateway version** (`POST /api/hosts/{id}/corrald/update` with `replace: true`) installs the gateway's bundled `corrald` with `corrald install --replace`, switching `~/.local/lib/corral/corrald` (along with `install.json` and `README.txt`) to that version even when its release number is lower than the previously installed build so host restarts keep the gateway's version; the bundled `corrald` binary in `CORRAL_CORRALD_DIR` must support `--replace` or the replacement fails explicitly (`unsupported_replace`).

### Answer Card Refusals and Diagnostics

- **Structured approval hook (`permission_hook` / `permission_hook_subagent`)**: When Corral starts a Claude Code session on a host whose `corrald` advertises `permission_hook`, Corral passes a `PermissionRequest` approval hook inline via `--settings` at launch so main-agent questions (`AskUserQuestion`), plan confirmations (`ExitPlanMode`), and ordinary tool approvals can be answered directly through structured JSON rather than terminal keystrokes. For `ExitPlanMode` (main agent only), Corral renders the Markdown plan in a collapsible card and maps approval choices to `allow` with `updatedInput` and session-scoped `setMode` (`acceptEdits`, `default`, `auto`, or `bypassPermissions` matching the session's available modes) and **Keep planning** to `deny` with optional feedback; plans larger than the 256 KiB hook limit display the beginning of the plan with a notice that the rest is in the terminal (and restore the full unmodified plan input if approved). When `corrald` also advertises `permission_hook_subagent`, Corral passes `--subagent-hold <seconds>` (configured per user under **Settings → Chat & Agents → Wait for subagent approvals on web**, default `30` seconds, `0` disables holding, max `600` seconds; applies to agents started after changing the setting) so subagent approvals and questions also appear as attributed cards in the parent conversation (and in the subagent's thread when open) with a countdown and a **Move to terminal** button, and trigger waiting notifications while held. No settings or config files (such as `~/.claude/settings.json`) are written on the host; `corrald` writes its own log (`corrald.log`) as usual, and Claude Code sessions you start yourself are not touched. Subagent `ExitPlanMode`, `EnterPlanMode`, sessions started outside Corral, hosts without `corrald` (or subagent prompts on older `corrald` builds without `permission_hook_subagent`, or with the subagent wait set to `0`), continue using the terminal screen path unchanged (and if the hook times out, is moved to the terminal, or disconnects, the card falls back to the screen path). A held subagent request moved to the terminal (via **Move to terminal** or timeout) can still be answered from its attributed screen card within 15 minutes (one answer per release, matched strictly by tool, identifying input, and agent type; if two released requests match the same prompt, answer in the terminal).

  Known limitations:
  - Processes running under the same account on the host can read and answer pending requests over the local `corrald` socket.
  - While a subagent request waits on the web, the terminal shows no prompt for it until the wait ends or **Move to terminal** is pressed.
  - When the terminal and a web card answer at the same instant, Claude Code decides which answer takes effect.
  - If an agent's window is moved to another `tmux` session, its cards stay with the original `tmux` session.
  - Questions with identical text share one answer because Claude Code keys answers by question text.
  - Two identical commands issued in parallel by the same turn may have their cards swapped.
  - For `ExitPlanMode`, terminal-only actions such as editing the plan file with `Ctrl+G` or approving with context clearing (`showClearContextOnPlanAccept`) are not available through the hook; use **Move to terminal** when you need them. Plans exceeding 256 KiB show only the beginning in the card (and plans above 2 MiB fall back directly to the terminal path).
  - After a master-key rotation completes and the previous key is removed, agents started before the rotation keep working, but their questions show the screen-based cards until those agents are restarted.
- **Structured Codex app-server approvals and questions (`codex_app_server`)**: On hosts whose `corrald` advertises `codex_app_server` and where the user has consented to the `reads:codex-app-server` and `egress:codex-app-server` manifest items on the host page, `corrald` connects over WebSocket to the per-user Codex app-server daemon control socket (`~/.codex/app-server-control/app-server-control.sock`, or under `$CODEX_HOME`) **only while a Corral-known Codex conversation is open**. The connection goes only to that local unix socket: `corrald` still opens no network ports and makes no network connections other than to the gateway. No user config files (such as `~/.codex/config.toml`) are modified, and Corral's Codex launches preserve daemon mode (passing only `--model`, `--worktree`, `resume`, or `fork`). Pending requests are replayed on `thread/resume` and rendered as structured cards for command execution (showing cwd, command, and reason), file changes (showing affected files and diffs), 1–3 user questions (`requestUserInput`), runtime permissions, and simple MCP elicitation forms, with **Allow / Allow for session / Decline / Cancel turn** (**允许 / 本会话都允许 / 拒绝 / 取消本轮**) actions. First responder wins: answering in the terminal broadcasts `serverRequest/resolved` to dismiss the web card, and answering on the web dismisses the TUI dialog; decisions are audited as `session.permission_answer` (`agent: "codex"`) without recording command or answer contents. When a conversation closes or disconnects, `corrald` calls `thread/unsubscribe` and closes the socket once no Codex panes remain.

  Known limitations:
  - Codex sessions started in embedded mode (`--no-daemon`, `--profile`, `--strict-config`, `--dangerously-bypass-hook-trust`, or non-`features.*` `-c` overrides) do not expose the daemon control socket and fall back to the terminal screen path.
  - Codex's `"Implement this plan?"` confirmation is TUI-local and continues using the terminal screen path.
  - Human-only `HumanCommand` approvals are never requested or held by `corrald` and must be answered in the terminal.
  - Complex MCP elicitation requests (such as URL/OAuth mode or nested/unsupported schemas) cannot be submitted inline and offer **Handle in terminal** (releasing the structured card) alongside Decline/Cancel.
  - Codex versions older than `0.164`, an unavailable control socket, or any protocol error fall back automatically to the screen path without blocking terminal answers.
  - Processes running under the same account on the host can access both the Codex control socket and the local `corrald` socket.
  - When the terminal and a web card answer at the same instant, the Codex app-server daemon decides which answer takes effect.
- **OpenCode 2.x structured permissions and forms (`permission_opencode`)**: On hosts whose `corrald` advertises `permission_opencode` and where the user has consented to the `reads:opencode-service`, `reads:env:XDG_STATE_HOME`, and `egress:opencode-local` manifest items on the host page, `corrald` reads `~/.local/state/opencode/service.json` (or under `$XDG_STATE_HOME`, verified to stay inside the OpenCode state directory after resolving symlinks), verifies via `/proc` that the loopback port listener belongs to the registered OpenCode process under the same UID before sending any Basic auth request, and connects over plain loopback-only HTTP (`127.0.0.1` / `::1` / `localhost`, without following redirects) to the user's local shared OpenCode 2.x HTTP service **only while at least one service-backed OpenCode agent known to Corral is running on the host**. It maintains one `/api/event` stream per user service, re-lists pending items via `/api/session/{sid}/permission` and `/api/session/{sid}/form` on (re)connect, binds every pending request to the active connection generation, verifies the pane's live OpenCode session before displaying or acting on a card, routes structured permission cards (**Allow once** / **Always allow** when `save` patterns are provided / **Reject** with optional note -> `once` / `always` / `reject`) and question form cards (`string`, `number`, `integer`, `boolean`, `multiselect` with options/custom) strictly to the matching OpenCode conversation pane, suppresses screen cards while a structured request is pending, removes the card automatically when answered elsewhere, and audits decisions as `session.permission_answer` (`agent: "opencode"`) without content. No OpenCode config files are written.

  Known limitations:
  - OpenCode sessions started with `--standalone`, OpenCode 1.x, or hosts where the shared service is disabled or incompatible use the existing screen-based card path.
  - Form fields of type `external` (such as browser sign-in steps) cannot be completed from the web card; Corral offers **Handle in terminal** (releasing the structured card) alongside Cancel and removes the card once completed in the terminal.
  - Form fields of type `integer` are restricted to the JavaScript safe integer range (`-(2^53 - 1)` to `2^53 - 1`) to match OpenCode's JSON parsing and prevent silent rounding.
  - Two OpenCode 2.x panes sharing the same working directory without a unique pane title or `herdr` session ID cannot be disambiguated for conversation reading, so their structured cards fall back to the screen path until disambiguated.
  - If the OpenCode service disconnects or `corrald` drops, pending cards are marked disconnected and switch back to the screen path until reconnected and re-listed.
  - Processes running under the same account on the host can access both the OpenCode state directory (`service.json`) and the local `corrald` socket; `service.json` resolution relies on the state directory remaining private to the user.
- **Semantic and instance verification (`reply_semantic_gate` / `reply_semantic_gate_clipped`)**: When `corrald` advertises `reply_semantic_gate`, Claude Code question and permission answer cards use the `sem:` gate to match both the pending `tool_use` instance ID in the session JSONL log and the parsed prompt semantics (ignoring status bars, timers, background tasks, and other footer lines). Top-clipped permission prompts (such as short-pane countdown dialogs) use `sem:` only when `corrald` also advertises `reply_semantic_gate_clipped`; otherwise, the gateway falls back to the instance-checked SSH path. Hosts without `corrald` or with older `corrald` builds continue using the legacy `reply:` / `replycd:` gate.
- **Unverifiable prompts (`cannot_verify`)**: If the session log is unreadable, no matching pending `tool_use` is present, or multiple pending calls of the same tool type exist at once, the card remains visible for context but submission refuses safely and offers an **Answer in terminal** action.
- **Inspecting refusals**: Administrators can inspect recent answer-card refusals under **Audit log → Answer card refusals** (`/admin/audit?tab=refusals`, backed by `GET /api/admin/reply-refusals`), filter by reason, host, or agent, view any dropped-queue count at the top of the list, download any record as a redacted replayable JSON test fixture (`GET /api/admin/reply-refusals/{id}/export`, aligned with `internal/convo/testdata/prompt-wrap` and including an `expect` field such as `mismatch` or `unreadable`, with per-record salted `[REDACTED:<hex>]` placeholders so distinct redacted values stay distinct on replay), clear all records (`DELETE /api/admin/reply-refusals`), and view per-reason `reply.refused` counters in `GET /api/admin/perf`. Each refusal captures the initiating user ID, agent type and version, terminal dimensions (columns and rows), the screen text or prompt region observed during verification (redacted in the background worker before capping at 64 KiB, and explicitly marked when only a gateway-cached screen was available), the parsed prompt structure and prompt region, any log-side pending tool call or Codex approval expectation, and the returned error code and message. Records are copied into a bounded queue (capacity 64) on the request path and redacted, truncated, and persisted solely to `corral.db` by a single background worker (overflow records are dropped and counted, write failures are logged without screen content rather than stored in memory, and queued records not yet written at shutdown are lost); retention (14 days, max 1,000 records) is enforced on startup and hourly. When capture is enabled and enqueued, the user's card notice states that diagnostics from this refusal will be recorded for administrators (omitted if the queue is full or the gateway is shutting down). Notification cooldowns and cumulative counts are evaluated directly against the database: when a retained record has no other refusal for the same host and reason in the past hour, active administrators receive a notification (configurable under **Settings → System Settings → Features & defaults → Notify administrators on terminal fallbacks or answer refusals**).
- **Known limitations**: When using the screen-based path for an unheld subagent request (hosts without `permission_hook_subagent`, sessions started outside Corral, or with the subagent wait set to `0`), the prompt has no main-session log entry and must be answered in the terminal; a held subagent request moved to the terminal (via **Move to terminal** or timeout) can still be answered from its attributed screen card. Two consecutive prompts that read exactly the same (for example the same command asked twice) can only be told apart by their log entries, so a choice made on the first may apply to the second when the first is answered in the terminal at the same moment. Hosts whose `corrald` predates `reply_semantic_gate` keep the earlier screen comparison until it is updated. In the live terminal panel countdown cache (`lookcd`), two panes displaying byte-for-byte identical countdown screens share the first-seen timestamp for that screen digest; if the second pane appears several seconds later, submitting `Enter` on it may be conservatively refused with `screen_changed` (it only refuses and asks you to re-read, and never sends a key to the wrong screen). A top-clipped permission prompt in a herdr pane whose session log is not bound (the standalone reply dialog on the Terminal page, or a chat card before the conversation is linked) cannot confirm which command it approves, so its answer is refused with an **Answer in terminal** action; answer it in the terminal, or enlarge the pane so the whole prompt is visible. For Codex screen-based approval and question cards: when the rollout log is absent or unreadable (or for non-tool prompts without a `call_id`), Corral falls back strictly to exact screen-digest verification without resize tolerance; if two calls run the identical command in different working directories while the rollout log and terminal screen are momentarily out of step, they cannot be told apart from the screen because the card and terminal show the same text; a short window remains between the final log check and the remote keypress; inside a command body, a space-only line versus an empty line and a hard newline versus a soft wrap at the same position are indistinguishable in screen text (binding to the rollout-log `call_id` is the protection); literal consecutive spaces that fall exactly at a wrap point inside a persistent-allow backtick prefix are shown as a single space; on a scrolled menu with `↓`, an ordinary option whose wrapped continuation remains off screen even after cursor movement is not detected as truncated (theoretical); rare Unicode characters where Go's and TypeScript's width tables differ (such as `U+A960`) can yield slightly different reconstructed backtick prefixes between browser and gateway; and a CJK option label whose real ASCII space lands on the exact forced-wrap column (where the next wide character no longer fits) is joined without that space (theoretical). Approval push notifications intentionally omit quick-approve buttons because commands are truncated in OS notification banners; tap the notification to inspect the full command in the approval card before approving. For answer-card refusal diagnostics: URL query parameters whose parameter names are percent-encoded may not be recognized by redaction; if more than 1,000 refusal records are generated within one hour, retention pruning can end the per-host/per-reason notification cooldown early; and queued records that have not finished persisting during gateway shutdown are lost.

### Push Notifications or Webhooks Not Received

- **HTTPS and PWA requirement**: Web Push requires `CORRAL_PUBLIC_URL` to use `https://`. On iOS and iPadOS, browsers only expose Web Push after adding Corral to the Home Screen and opening the installed PWA.
- **Push endpoint rejected (`push endpoint is not a known push service`)**: Corral allows browser push endpoints on `.push.apple.com`, `fcm.googleapis.com`, `.push.services.mozilla.com`, and `.notify.windows.com` by default. If your browser uses a different push relay (for example a UnifiedPush endpoint), add its hostname or `.domain` suffix to `CORRAL_PUSH_HOSTS`.
- **Gateway outbound access**: The gateway must be able to reach the browser's push service over HTTPS (15-second timeout). Check firewall egress rules and gateway logs for push delivery errors.
- **Suppression, quiet settle, and retraction**: Alerts are limited to 10 per minute per user (overflowing waiting/failed alerts are rolled into an end-of-window summary), and notifications for a conversation currently focused in an active browser tab may be suppressed in favor of in-page alerts. Approval and question alerts push immediately with titles of the form `Task: Request to run <cmd>` (using log-side command text only when it matches the live screen, falling back to a no-command title on mismatch, and still stripped under title-only privacy mode); consecutive approval requests for the same individual agent (each subagent counted independently, excluding questions and plan confirmations, incremented only when delivered) append `(#N)` starting at the 2nd request and reset once the agent settles into `done`, `idle`, `gone`, enters `working` from non-blocked, or receives new user input. Turn-done completion alerts—including `blocked → done` replacements—wait 5 seconds of quiet before pushing (cancelling if a new turn starts during the window or if the user logs out of their last active login). Handling a waiting prompt from any path—card button, structured permission hook, `corrald` disconnect, direct terminal keypress, or the agent resuming/exiting—replaces and retracts the matching waiting notification across all devices.
- **Webhook rejected (`webhook URL is not allowed by the administrator`)**: Users can only configure webhook URLs matching prefixes listed in `CORRAL_WEBHOOK_PREFIXES`. Leaving `CORRAL_WEBHOOK_PREFIXES` unset disables webhooks completely.

### Reverse Proxy and WebSocket Issues

- **HTTP `403` `bad_origin` (`request did not come from this site`)**: Every state-changing API request and WebSocket upgrade verifies the browser's `Origin` header against `CORRAL_PUBLIC_URL` and `CORRAL_EXTRA_URLS`. Confirm the proxy forwards the exact external `Host` header and that `CORRAL_PUBLIC_URL` matches the scheme, hostname, and non-default port users open in the browser.
- **Terminal fails to connect or drops after ~60 seconds**: The reverse proxy must use HTTP/1.1 (`proxy_http_version 1.1`), forward `Upgrade` and `Connection: upgrade`, disable response buffering (`proxy_buffering off`), and raise read/send timeouts (for example `86400s`). See [`deploy/nginx.conf.example`](../deploy/nginx.conf.example).
- **Voice dictation fails or buffers audio on disk**: Add a dedicated `/api/speech/` location with `proxy_request_buffering off` and `proxy_buffering off`, as shown in [`deploy/nginx.conf.example`](../deploy/nginx.conf.example).
- **Large file uploads return HTTP `413`**: Raise the proxy's request body limit (for example `client_max_body_size 100m` in Nginx) to match or exceed `CORRAL_UPLOAD_MAX_MB`.
- **Audit logs and login throttling show `127.0.0.1` or the proxy's IP (or all users hit login rate limits together)**: Configure `CORRAL_TRUSTED_PROXIES` with the exact source IP Corral receives from your reverse proxy (`127.0.0.1/32` for a native/host-networked local proxy, the Docker bridge gateway IP such as `172.17.0.1/32` for a host proxy forwarding into a bridge-networked container, or a small dedicated proxy subnet such as `/29` shared only with the proxy container), and ensure the proxy sets `X-Forwarded-For`. Leaving `CORRAL_TRUSTED_PROXIES` unset behind a reverse proxy makes every user share the proxy's IP for per-IP login rate limiting (a single client can exhaust the rate limit site-wide); Corral logs a startup warning whenever `CORRAL_PUBLIC_URL` uses `https://` without `CORRAL_TRUSTED_PROXIES`. Conversely, never trust a broad range such as `172.16.0.0/12`, because any client inside a trusted proxy range can forge `X-Forwarded-For` to bypass IP rate limiting and spoof audit log addresses. Corral logs a warning at startup if any trusted proxy CIDR is broader than `/24` (IPv4) or `/64` (IPv6).

## Running Without Docker

Corral is distributed as a static Linux binary (`amd64` and `arm64`) with the web interface embedded.

### Directory Setup

1. Create a dedicated system user and directories:
   ```sh
   sudo useradd --system --home-dir /var/lib/corral --shell /usr/sbin/nologin corral
   sudo install -d -o corral -g corral -m 0700 /var/lib/corral
   sudo install -d -o root -g corral -m 0750 /etc/corral
   ```
2. Install the `corral` binary to `/usr/local/bin/corral` (`chmod 0755`). If you want optional `corrald` host helpers or one-click `herdr` installation, place their directories alongside the binary or under `/usr/local/share/corral/corrald` and `/usr/local/share/corral/herdr` and set `CORRAL_CORRALD_DIR` / `CORRAL_HERDR_DIR`.
3. Generate the master key **once only** into a root/corral-readable file outside `/var/lib/corral` (refusing to overwrite an existing file):
   ```sh
   sudo /usr/local/bin/corral genkey -o /etc/corral/master.key
   sudo chown root:corral /etc/corral/master.key
   sudo chmod 0640 /etc/corral/master.key
   ```
4. Create `/etc/corral/corral.env` (`chmod 0640`, `chown root:corral`):
   ```ini
   CORRAL_PUBLIC_URL=https://ssh.example.com
   CORRAL_LISTEN=127.0.0.1:8080
   CORRAL_DATA_DIR=/var/lib/corral
   CORRAL_MASTER_KEY_FILE=/etc/corral/master.key
   CORRAL_TRUSTED_PROXIES=127.0.0.1/32
   # Optional: restrict reachable SSH networks on a shared gateway
   # CORRAL_ALLOWED_NETWORKS=10.0.0.0/8,100.64.0.0/10
   ```

### Systemd Unit Example

Save the following unit file as `/etc/systemd/system/corral.service`:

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

Enable and start the service, then read the one-time setup link from the journal:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now corral
sudo journalctl -u corral -n 50 --no-pager
```

## Host Disconnects and Automatic Reconnection

When a target host loses network connectivity or goes to sleep, the gateway detects the dead SSH transport via `keepalive@openssh.com` probes (sent every 15 seconds with a 10-second reply timeout; 3 consecutive misses close the transport, detecting a silent drop in at most 55 seconds).

### Recoverable Sessions (`tmux` and `herdr`)

If a `tmux` or `herdr` session drops due to a transport failure (not a normal remote exit and not user-initiated closure) and meets the same prerequisites as gateway restart restoration—signed-in active user, saved host credential, pinned host key (including any jump host), and `CORRAL_RECONNECT_WINDOW` greater than `0`—the gateway transitions the session into the `reconnecting` state instead of marking it `lost`:

- **One loop per `(user, host)`**: All dropped recoverable sessions belonging to the same user on the same host share a single reconnect loop so a sleeping host is never hammered by per-session dials.
- **Backoff with jitter**: Retries back off through `2s`, `5s`, `10s`, `30s`, and then every `60s` with ±20% random jitter. Users can trigger an immediate attempt from the terminal or conversation banner (**Retry now**, `POST /api/sessions/{id}/reconnect`) or stop retrying (**End session**, `DELETE /api/sessions/{id}`).
- **Input while reconnecting**: Each WebSocket input message is pinned to a single SSH connection generation; terminal input typed while the host is reconnecting, belonging to a previous generation, or dropped when the old transport closes or fails to write is rejected and never replayed onto the next connection. A standalone dismissible notice (visible on desktop and mobile even after the reconnect banner disappears) tells the user which input was not sent.
- **In-place reattachment with identity verification**: `tmux` sessions that never completed identity binding do not auto-reconnect and transition directly to `lost` (`identity_unbound`). Once the host responds, the gateway verifies each remote session still matches its pre-disconnect identity (`tmux` immutable `#{session_id}` and bound server PID/socket; `herdr` bound socket path and session directory, treating missing fields in the new probe as a mismatch), attaches using the verified identity (without starting a new `herdr` session if the original instance exited between probe and attach), re-applies any terminal size confirmed during reconnection, and verifies the remote attach process stays running before publishing `running`. Both terminal and conversation views keep the same session ID, terminal WebSocket, and Agents list entries (shown as **Reconnecting** while disconnected).
- **Administrator visibility**: Sessions in `reconnecting` continue to count toward per-user session quotas, appear in the administrator online sessions list and user detail views with a **Reconnecting** status, and can be closed by an administrator (`POST /api/admin/sessions/{id}/end`). Because the host is unreachable while `reconnecting`, ending a `reconnecting` `tmux` or `herdr` session only closes the Corral session and stops reconnection (`status: local_closed`, `remote_stopped: false`); the remote `tmux`/`herdr` session and its programs continue running on the host, and the UI and `session.admin_end` audit entry state this explicitly.
- **Gateway restart handoff**: Open-tab heartbeats continue for `reconnecting` sessions; if the gateway restarts while a host is still offline, startup restoration (`CORRAL_RESTORE_SESSIONS`) takes over once the gateway comes back.

### Stop Conditions and Audit Trail

Reconnection stops immediately with an explicit reason when any of the following occurs:

- SSH authentication fails (`auth_failed`)
- The target (or jump) host key no longer matches the pinned key (`host_key_mismatch`)
- The target (or jump) host configuration—address, port, username, credentials, or jump host—was modified after disconnect (`host_changed`, re-checked via `ConnVersion` after dialing and before attaching)
- The remote `tmux` or `herdr` session no longer exists on the host or was replaced by a different session of the same name (`session_not_found`)
- A `tmux` session never bound its immutable remote `#{session_id}` before disconnect (`identity_unbound`, goes directly to `lost` without entering `reconnecting`)
- The user closes/ends the session, deletes the host, or signs out of their last active device (including administrator sign-out-all, `no_login`, re-checked atomically against login revocation before installing the new connection)
- The session exceeds `CORRAL_RECONNECT_WINDOW` (default `12h`; set to `0` to disable automatic host reconnection; enforced by the reconnect loop, pre-install check on in-flight attempts, and a session-reaper safety net as `window_exceeded`)

Plain shell sessions and hosts without saved credentials (`ask` auth) or pinned host keys are not auto-reconnected and keep their immediate `lost` behavior. Successful reattachments are audited as `session.reconnect` (recording attempt count and disconnect duration) only after the attached process runs stably (2 seconds without exiting); if the attached process exits shortly after reattach, it is audited as `session.reconnect_failed` instead. Abandoned loops are audited as `session.reconnect_failed` (recording the stop reason) only when the session was not already closed by the user or an administrator.

### Known Limitations

- If the remote `tmux` server restarts between the identity-check command and the attach-by-ID command and assigns the exact same `$N` session ID on the same socket, Corral may attach to the newly created session.

## Screen Fallback Diagnostics (`screen_fallback`)

When a conversation view encounters a waiting agent screen that none of its structured card parsers recognize and falls back to the inline live terminal (`panel.waiting`), the browser sends a lightweight structural report to `POST /api/telemetry/screen-fallback` (requires a signed-in user, rate-limited to 30 requests per user per minute, 8 KiB maximum request body). Each browser tab deduplicates matching coarse structural signatures in memory for 10 minutes (up to 64 cached entries) before sending, using the exact same coarse signature rules as the gateway.

The gateway records a structured log line with message `screen_fallback` (at `INFO` level) — deduplicating identical coarse `shape_hash` log lines within 10 minutes (`suppressed` reports duplicates suppressed in the preceding window) — **and** coalesces every accepted report (including reports whose log line was deduplicated) through a hard-capped asynchronous background worker (capacity 1,024 pending shapes; overflow evicts the lowest-count, oldest-seen entry, increments a dropped counter, and emits a `screen_fallback_queue_evicted` log without raw text) into SQLite (`0057_screen_fallbacks.sql`: `screen_fallbacks`, `screen_fallback_daily`, `screen_fallback_users`) so hit counts reflect all accepted reports, latest-sample fields (`last_user_id`, `last_host_id`, `last_host_name`, `agent_version`, `fail_line`, `fail_index`, `fail_shape`, `shapes_json`, `lines`) stay atomically consistent (missing fields overwrite to empty), and pending writes flush within the 3-second shutdown budget (reserving up to 500 ms for cancellation and exit cleanup so a `WARN` with remaining shapes and hits is guaranteed before `shutdown()` returns if any data remains unflushed) without falsely advancing notification milestones.

- **Retention**: Up to **90 days** and at most **1,000 distinct shapes** (evicting least-recently-seen shapes first; `screen_fallback_users` rows are also pruned by their own 90-day `last_seen_at`, and deleting a user deletes their associations, clears `last_user_id`/`last_host_id`/`last_host_name` on `screen_fallbacks`, and causes delayed batches to skip deleted users while retaining anonymous hit counts), pruned on startup and hourly.
- **Administrator alerts**: When a never-before-seen shape is persisted — or when an existing shape crosses a cumulative hit milestone (10, 100, 1,000, …) — active administrators receive a `diagnostic` notification (shown as **Diagnostic** / **诊断提醒** rather than an agent error-stop across in-page alerts, delivery logs, and title-only mode) over the shared diagnostic alert channel (governed by **Settings → System Settings → Features & defaults → Notify administrators on terminal fallbacks or answer refusals**, `reply_refusal_notify`) naming the agent, human-readable rule description, and latest cumulative hit count from SQLite. Alerts coalesce over an initial 5-second burst window and enforce a **30-minute global minimum interval** between sends (accumulating new shapes and escalations into a single merged summary when the cooldown expires). Reading live counts, fetching recipient admins, and advancing milestones run serialized against clear (`writeMu`), re-checking shutdown after the admin query before updating milestones, skipping any rows whose milestone update affected zero rows (consuming no cooldown if all are zero), and requeueing on transient admin-lookup or DB errors; when the toggle is off, milestones still advance without sending. On shutdown, only counts are flushed; on startup, retained rows whose `hit_count` crossed a higher milestone are recovered into a single merged alert (retrying on hourly prune if startup loading fails transiently).
- **Admin console & API**: Administrators inspect shapes under **Audit log → Terminal fallbacks** (`/admin/audit?tab=fallbacks`, syncing URL on manual tab switch via `replaceState` and syncing active tabs on both in-app navigation and Web Push `open` messages), filter by agent or human-readable reason (keeping filter controls and chips mounted during reloads so keyboard focus is preserved, invalidating cached details whenever `last_seen_at` or `hit_count` changes), inspect rule code, keyboard-scrollable failing line shape and horizontally scrollable monospace full-screen shape (labeled as the latest sample, highlighting strictly by `fail_index` and omitting the badge when `-1`), and last-14-day daily counts (`GET /api/admin/screen-fallbacks` and `GET /api/admin/screen-fallbacks/{hash}`), export a privacy-safe JSON test fixture (`GET /api/admin/screen-fallbacks/{hash}/export`), or clear all records (`DELETE /api/admin/screen-fallbacks`, audited as `admin.screen_fallbacks_clear`).

**No screen content is transmitted, logged, or stored.** Before leaving the browser—and again on the server as defense in depth—every line is reduced to a structural shape signature:

- Every Unicode letter and CJK ideograph is folded to `A`.
- Every digit is folded to `9`.
- Any contiguous run of block elements (`U+2580`–`U+259F`, including spaces between them) collapses into a single `#`, and any graphic-matrix line (symbol-only with ≥ 6 whitespace-separated segments) or contiguous run of ≥ 5 symbol-only graphic lines (excluding standard box-drawing rules/borders) collapses into a single `#` line without preserving width, segment count, or row count so Unicode-block (`█▀▄`), ASCII (`##`/`**`), and dot (`●●`) QR codes and bar charts are never stored.
- Only box-drawing characters (`U+2500`–`U+257F`) and a fixed UI-symbol whitelist (`❯`, `→`, `←`, `↑`, `↓`, `·`, `•`, `●`, `☐`, `✔`, etc.) are kept; all other punctuation (including ASCII punctuation such as `./_` or `!@#$%^&*`) folds to `#`, and control characters are stripped.
- Each line shape is truncated to at most 80 characters.
- Server-side `agent` and `rule` metadata are restricted to fixed known whitelists; any unrecognized value is coerced to `other` before hashing or logging.

Logged fields:

| Field | Meaning |
| --- | --- |
| `agent` | Whitelisted agent type (`claude`, `codex`, `opencode`, `gemini`, `agy`, `antigravity`, `devin`, `pi`, `unknown`, or `other`). |
| `lines` | Total non-trailing-blank line count of the captured screen. |
| `rule` | Whitelisted parser rule where recognition stopped (for example `review_bad_tail`, `review_rule_before_menu`, `ask_bad_tail`, `ask_multiple_menus`, `no_matching_dialog`, or `other`). |
| `fail_line` | 0-based index of the offending line in the scanned viewport (`-1` when not tied to a single line). |
| `fail_index` | 0-based index of the offending line inside `shapes` (`-1` when clipped out of the kept tail or not tied to a single line). |
| `fail_shape` | Structural `A`/`9`/`#`/UI-glyph shape of the offending line (≤ 80 characters, no screen text). |
| `shape_hash` | 16-hex-character SHA-256 prefix over the coarse structural signature (`agent` + `rule` + coarsened `fail_shape` + first-appearance-deduplicated coarsened last 12 non-blank lines), used for both SQLite grouping and 10-minute log deduplication (capped at 1,024 entries). |
| `shapes` | Tail line shapes (up to 30 lines, each ≤ 80 characters, no screen text). |
| `user_id` | Numeric Corral user ID that reported the fallback. |
| `count` | Total accepted fallback reports since gateway start. |
| `suppressed` | Number of duplicate reports for `shape_hash` suppressed during the preceding 10-minute window. |
