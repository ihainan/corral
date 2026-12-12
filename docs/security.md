**English** | [简体中文](zh-CN/security.md)

# Security

This document describes Corral's security model, operational boundaries, host helper daemon guarantees, and known limitations.

Report security vulnerabilities privately rather than opening a public issue: see [SECURITY.md](../SECURITY.md).

## Core precautions

- **Keep the master key and the database apart.** Stored SSH credentials, two-step authenticator secrets, Web Push VAPID private keys and per-device subscription keys (`p256dh`/`auth`), per-user auxiliary model, speech, and notification webhook secrets, and organization-level system secrets are envelope-encrypted (a random AES-256-GCM data key per secret, wrapped by `CORRAL_MASTER_KEY` with row-bound associated data); decrypting any of them requires both `CORRAL_MASTER_KEY` and the SQLite database. Non-secret operational data in `corral.db` (such as Argon2id password hashes, host addresses and usernames, session names, audit logs, and cached thought translations) is not vault-encrypted, so Corral enforces `0700` on `CORRAL_DATA_DIR` and `0600` on database and backup files. Back up `CORRAL_DATA_DIR` separately from the master key (keep the key in a secret store, systemd-creds, Docker secret, or a file excluded from database backups).
- **Master key rotation.** To replace `CORRAL_MASTER_KEY` without losing stored credentials, set `CORRAL_MASTER_KEY_PREVIOUS` (or `CORRAL_MASTER_KEY_PREVIOUS_FILE`) to the old key (must differ from the new key), switch `CORRAL_MASTER_KEY` to the new key, restart the gateway, run `corral rekey` until it reports `failed=0 remaining=0`, and then remove the previous key. Decryption selects the matching configured key by each secret's stored `key_id`. See [Configuration](configuration.md#rotating-the-master-key). Secrets that neither key can decrypt do not prevent startup: each is logged once without plaintext, and affected hosts prompt the user to re-enter credentials.
- **The gateway acts with its users' SSH credentials.** Run Corral on a machine you trust as much as the hosts behind it.
- **Restrict SSH destinations on shared gateways.** By default, users may connect anywhere except loopback (`127.0.0.0/8`, `::1/128`) and always-denied ranges, including the public internet and the gateway machine's non-loopback addresses. On a multi-user gateway, set `CORRAL_ALLOWED_NETWORKS` to the networks containing your hosts (for example `10.0.0.0/8,100.64.0.0/10` for a LAN and Tailscale) so signed-in users cannot use the gateway's network position to probe other addresses or ports.
- **Inform users before enabling session recording.** Session recording is disabled by default (`CORRAL_RECORDING=off`). When enabled, recordings capture terminal screen output and are written **unencrypted** as gzip-compressed asciicast v2 files (`<session-id>.cast.gz`, mode `0600`) under `CORRAL_DATA_DIR/recordings/` (mode `0700`), retained for `CORRAL_RECORDING_DAYS` (default `30` days) and capped at `CORRAL_RECORDING_MAX_MB` (default `200` MiB) per recording.

## Network Exposure

Corral is a privileged SSH gateway and should not be exposed directly to the public internet unless required. Prefer placing it on a private corporate network or behind a private mesh/VPN such as **Tailscale** or **WireGuard**.

### Tailscale Exposure Example

Run Corral bound only to loopback (`CORRAL_LISTEN=127.0.0.1:8080`) and expose it exclusively to your tailnet over HTTPS with `tailscale serve`:

```sh
tailscale serve --bg 8080
```

Configure Corral with your Tailscale HTTPS hostname and restrict SSH destinations to your tailnet and private LAN ranges:

```sh
CORRAL_PUBLIC_URL=https://corral.tailnet-name.ts.net
CORRAL_LISTEN=127.0.0.1:8080
CORRAL_TRUSTED_PROXIES=127.0.0.1/32
CORRAL_ALLOWED_NETWORKS=100.64.0.0/10,10.0.0.0/8
```

- Setting `CORRAL_ALLOWED_NETWORKS` ensures signed-in users can only connect to hosts in the specified networks (always-denied ranges such as Alibaba Cloud metadata `100.100.100.200/32` remain blocked even when `100.64.0.0/10` is allowed).
- Use `CORRAL_DENIED_NETWORKS` to carve out sensitive internal subnets (for example management interfaces or database VLANs) from a broader allowed range.
- When exposing Corral over HTTPS through any reverse proxy or `tailscale serve`, set `CORRAL_TRUSTED_PROXIES` to the proxy's address or CIDR so sign-in throttling and the audit log record real client IP addresses.

### Push Notifications and Lock Screens

Web Push notifications and webhook alerts include the agent status, host or task label, and a short excerpt (up to 100 characters) of what the agent is asking—such as a shell command awaiting approval or a question prompt. Mobile and desktop operating systems may display notification titles and bodies on the lock screen by default. If your prompts or hostnames contain sensitive information, configure your device's OS notification settings to hide previews while locked.

## Authentication and sessions

- Passwords are hashed with Argon2id. Failed sign-in attempts are rate-limited per client IP (`30` attempts per `5` minutes; configure `CORRAL_TRUSTED_PROXIES` to the proxy's exact IP or a small dedicated proxy subnet so real client addresses are seen) and throttled per `(username, source IP)`. All lockout counters and global failure windows are held strictly in memory and reset when the gateway restarts:
  - Per-`(username, source IP)` keys keep the full IPv4 address (IPv4-mapped IPv6 addresses are unmapped to IPv4) and group IPv6 clients by their `/64` prefix so rotating interface IDs within a `/64` cannot bypass the attempt limit.
  - After `5` failed attempts from the same IP (or IPv6 `/64`) for the same username (`FreeAttempts = 5`), that source is exponentially backed off for that username (`1m`, `2m`, `4m`, `8m`, capped at `MaxLockout = 15m`), while other sources can still sign in with the correct password. Lockout checks and attempt slots are reserved atomically before password verification so concurrent sign-ins from the same source cannot exceed `FreeAttempts` in-flight or completed checks before lockout takes effect (excess concurrent requests receive `LockedError` immediately without running password verification; once a lockout window expires before decay, at most one check may run at a time).
  - All in-memory rate-limit and lockout tables have strict hard entry caps (`50,000` per-IP entries, `50,000` `(username, source IP)` entries, `20,000` per-username global histories) with amortized time-ordered expiration cleanup so locks are never held for full-table scans. When a table is at capacity with no expired entries to reclaim, active or locked entries are never evicted early; new sources or usernames are routed by source/username hash into `64` fixed overflow shards that separate overload throttling (`429 rate_limited`) from per-account failure lockout (`429 locked`). Once an overflow shard enters an active rate-limit or throttle window, untracked traffic hashing to that shard stays bound to it until the window expires—freeing a slot in the primary table never unlocks or resets the shard early, and a successful sign-in in an overflow shard does not clear shared shard state.
  - A successful sign-in resets the failure counter for that source, and any idle `(username, source IP)` failure counter resets automatically `15` minutes after its last failure (`FailureDecayWindow = 15m`).
  - For distributed attempts targeting one username across multiple sources, reaching `10` total failures within a `15`-minute sliding window (`GlobalDelayThreshold = 10`, `GlobalFailureWindow = 15m`) both adds progressive delay (`500ms` per failure above threshold, capped at `3s`, `GlobalDelayStep` / `GlobalDelayMax`) and serializes password verification for that username (at most one check in flight at a time, capping throughput to one attempt per Argon2id check plus the global delay). Concurrent requests for the same username wait in line (subject to request context cancellation) for up to `10s` (`GlobalSerializeWait`), after which they receive the same locked response and `retry_after` without running password verification. A valid password from a non-locked source is never rejected outright by global failures and succeeds once its turn arrives.
  - Nonexistent usernames follow the same per-`(username, source IP)` lockout rules, `/64` bucketing, global serialization, and Argon2id dummy-hash timing path so locked responses cannot be used to enumerate valid usernames.
- Sessions record how they were established (`password` or `oidc`). Tightening `CORRAL_LOCAL_LOGIN` (`admins` or `off`) or demoting an administrator invalidates previously issued password-created sessions on validation while keeping SSO-created sessions intact.
- Two-step sign-in (TOTP with recovery codes) can be enabled per user, and administrators can reset it if a device is lost. MFA challenge attempt counters are incremented only once TOTP verification actually starts, so pre-check lockout or in-flight-slot rejections cannot exhaust a challenge.
- Passwords set by an administrator (when creating an account directly or resetting a password) must be changed at the user's next sign-in before accessing the application, unless the administrator unticks that option.
- Disabling an account or resetting its password as an administrator immediately terminates all of its browser logins, permanently revokes its personal access tokens, closes open terminals, port forwards, and VS Code instances, revokes its push subscriptions, and cleans up its `corrald` host helper state. Creating a personal access token verifies inside the same SQLite transaction that the account is enabled and the initiating login session is still valid, preventing any concurrent disable-vs-issuance race.
- Changing your own password signs out your other browsers. Signing out ends only the current browser's login.
- SSH host keys are verified against the host's pinned record during the handshake before credentials are sent, and newly seen (or user-confirmed rotated) host keys are persisted only after SSH authentication succeeds—failed logins never pin a key or affect shared-account detection.
- Terminals otherwise keep running until closed or detached longer than `CORRAL_DETACH_TIMEOUT` (default `24h`).

## Browser-side protections

- **Remote clipboard (OSC 52).** Host programs writing to the browser clipboard via OSC 52 are governed by a three-tier preference under **Settings → Terminal → Advanced** (`Off`, `Ask each time`, `Allow`), defaulting to **Ask each time**. In **Ask each time** mode, a non-blocking banner above the terminal previews the incoming text, displays line counts and an explicit execution warning whenever the text contains line breaks (`\r` or `\n`), and writes nothing unless you click **Allow** or **Allow for this session**. OSC 52 clipboard read queries (`?`) are unconditionally rejected, and embedded preview terminals drop all OSC 52 sequences.
- **Terminal composer multiline confirmation.** When sending or inserting multiline text from the terminal composer, Corral asks for explicit confirmation whenever embedded line breaks may be submitted line by line instead of handled as a bracketed paste. Plain (non-persistent) sessions check the terminal's live `bracketedPasteMode` state directly. Because `tmux` and `herdr` keep bracketed paste enabled on the outer terminal regardless of what the focused pane runs, persistent `tmux` and `herdr` sessions instead rely on fresh gateway foreground metadata (`pane_current_command` and detected agent kind for `tmux`, or `herdr` foreground agent metadata): multiline sends skip confirmation only when the foreground program is a known interactive shell (`bash`, `zsh`, `fish`; `bash` is treated as enabled when its version is unavailable, while known versions below 5.1 still prompt) or a recognized agent CLI (`Claude Code`, `Codex`, `OpenCode`, `Antigravity/agy`, `Devin`, `pi`), and prompt for any other program or whenever metadata is missing, stale, or lost.
- **Reconnect input-queue pane binding.** Offline input queued while the browser WebSocket reconnects is bound to the active foreground pane (`herdr` session and pane or `tmux` server, socket, session, and pane), output offset, and SSH connection generation. Before emitting `live`, the gateway flushes pending output and pane metadata and advertises the current `pane_target`; queued input is sent via pane-bound frames and rejected (`pane_changed`) with an explicit unsent-input notice on both client and server if the active pane changed or became unknown.
- **Agent approval and push quick-reply verification.** Claude Code screen fallback approvals independently resolve the pending `tool_use` call from the session JSONL log, restore only terminal soft-wrapped lines and Claude Code's own wrapping inside its prompt box (the expected value is redrawn with Claude Code's wrapping rules, chosen by the Claude Code version that drew the prompt, at the measured box width and must match the screen row by row as a whole block; a file prompt is bound to the path in its box, never to the file name in its question; a question is redrawn at the screen's width and each choice's label and description must be its own rows; a value whose characters render at terminal-dependent widths is accepted only on one row. Not distinguishable from the screen, and so not checked: a tab versus the spaces it is drawn as, trailing spaces, a row that exactly fills the box versus a real line break at that point, the rows of a value scrolled above the pane (only their count is checked against "↑ N more lines"), what an "…" cut hides of a long path, where a choice's label ends and its description begins when the same words can be split either way, a URL whose row breaks right before text starting `prompt:`, and which tab of a multi-question page is active, since the highlight is not in the screen text) while preserving internal whitespace and real newlines byte-for-byte, and verify both tool type and input (refusing with `409 prompt_content_mismatch` on mismatch or `409 cannot_verify` when unverifiable, including on non-`corrald` fallback paths); free-text replies carrying `instance_id` also pass through semantic instance verification before pasting and submitting. Oversized Codex file-change approvals (`diff_omitted: true`) hide positive web approval actions (`allow` / `allow_session`) and reject them on the decision API. Push notifications for file-modifying tools never attach quick-approve buttons unless a dedicated unclipped, unmasked content/diff field matches verbatim, and `herdr` push reply tokens verify live snapshot `Agents` bindings (`terminal_id` / `state_change_seq`) alongside instance IDs or a wait-only round counter while expiring button tokens without dropping replacement records for long waits.
- **Per-user browser storage and sign-out cleanup.** Browser storage entries that hold user-specific state (cached agent conversation titles, custom key macros and pinned agents, recent directories, open tab records, session choices, drafts, and push alert caches) are isolated per user ID and cleared on explicit sign-out, passive session expiry, or account disablement/revocation. Pure device-level UI preferences (theme, language, screen reader mode, and panel sizes) remain across sign-outs. The service worker never caches `/api/` responses and clears cached push alerts (`corral-alerts`) on sign-out.

## Network controls and jump hosts

- Hostnames are resolved once, every returned IP address is checked against `CORRAL_ALLOWED_NETWORKS` and `CORRAL_DENIED_NETWORKS`, and Corral dials the verified IP directly so DNS rebinding cannot swap the target. If a name resolves to any forbidden address, the entire lookup is rejected.
- Always-denied ranges include unspecified addresses (`0.0.0.0/8`, `::/128`), link-local ranges (`169.254.0.0/16`, `fe80::/10`, blocking most cloud metadata endpoints), Alibaba Cloud metadata (`100.100.100.200/32`), Azure WireServer (`168.63.129.16/32`), AWS IPv6 metadata (`fd00:ec2::254/128`), multicast, reserved, and documentation ranges. IPv6 addresses embedding an IPv4 address via NAT64, SIIT, 6to4, Teredo, or IPv4-compatible encodings are held to the rules for the embedded IPv4 address too.
- **Jump hosts.** `CORRAL_ALLOWED_NETWORKS` applies to every connection the gateway opens itself, including the jump host. The hop from a jump host to the target behind it originates on the jump host, where the user can already log in; only addresses that are never valid hosts (link-local, multicast, unspecified) are refused there, and only when written as literal IP addresses (hostnames are resolved by the jump host).
- **Forwarded ports and VS Code.** Served on sibling subdomains of `CORRAL_FORWARD_DOMAIN`. Over HTTPS, the main site sets a `__Host-` session cookie, preventing forwarded applications from reading or overwriting the gateway login. Every request to a forwarded subdomain is authorized against the signed-in user.

## Gateway restarts

Terminals end when the gateway stops, while `tmux` and `herdr` sessions keep running on their hosts. On restart (unless `CORRAL_RESTORE_SESSIONS=off`), the gateway reattaches sessions that were open within the last hour for users still signed in somewhere, using only the host's saved credential and pinned host key (never a prompted password), and only if the session still exists on the host—it never creates new sessions. Each outcome is logged in the audit log as `session.restore`.

## Recordings and session watching

- **Recordings** capture whatever the terminal screen displayed: echoed input appears, while passwords typed at prompts that disable echo do not. Owners can view their own recordings; administrators can view everyone's and delete recordings. Watching a recording is recorded in the audit log, and terminals display an indicator while recording is active.
- **Read-only watching** shares a live terminal screen (including recent scrollback) with users added by the session owner. Watchers cannot type, resize, browse files, or view the session owner's agent conversation logs.

## Shared system accounts

Corral isolates hosts, saved credentials, browser sessions, recordings, port forwards, and audit entries per Corral user at the gateway layer. However, if multiple Corral users register the **same system account** (the same OS user) on the same host, they share the same operating-system identity on that host and are **not isolated from each other** there:

- Each user can see, attach to, interact with, and end the other's `tmux` and `herdr` sessions running under that account.
- Each user can read and interact with the other's agent conversations and files in that account's home directory and workspaces.
- Each user receives waiting and approval alerts for agents running under that shared account (and can answer prompts from them), and host-side configuration changes such as installing `corrald` or the Claude Code question hook affect the shared home directory.

Whenever isolation between Corral users is needed, give each person their own dedicated system account on the host.

## Agent subscriptions and shared hosts

- Personal AI subscriptions (such as Claude Pro/Max, ChatGPT/Codex, or Google AI) are licensed for individual use only.
- On multi-user deployments, each person should use their own Linux host account or their own CLI login. Teams sharing hosts should use team or enterprise plans, or API keys, rather than sharing a personal subscription login.
- Corral does not read, extract, or forward provider login tokens or OAuth credentials.
- Subscription quota checks never run background polling loops when nobody is viewing:
  - **Antigravity**: Runs the unmodified official CLI (`agy -p /usage` and `/credits`) on demand when someone opens the conversation quota popover or the Subscriptions page (when an online host's cache is missing or older than 15 minutes) or clicks Refresh, capped at once every 15 minutes per account on each host. On-host quota refresh and marker cleanup scripts verify `~/.cache`, `~/.cache/corral`, and throttle marker files are non-symlinks owned by the current user and create temporary output files with `mktemp` (`umask 077`).
  - **OpenCode**: Runs `opencode api experimental.usage.limits` against an already-running local OpenCode service (never `--standalone`) when someone opens the Subscriptions page (if an online host's cache is missing or older than 15 minutes) or clicks Refresh, sharing the same 5-minute per-account and per-host SQLite cooldowns, workspace verification, and singleflight deduplication.
  - **Devin**: Passively re-reads Devin CLI's own local cache file (`~/.cache/devin/cli/user_status.*.bin`) in read-only isolated mode (`python3 -I` from `/` with `O_NOFOLLOW`) when viewing a Devin conversation, on `herdr` scans, on Subscriptions page open (when the host has an active session), or on manual Refresh, capped at once every 5 minutes per host. Corral never calls Devin servers, reads Devin credentials, or executes the `devin` CLI for quota checks. When starting a new Devin session with an initial prompt from the UI, Corral starts `devin` without placing the prompt on the command line and delivers the prompt after startup through gated bracketed pane paste over stdin so it never appears in remote process listings.
  - **Codex**: Collected strictly passively from session logs; manual refresh is not supported.

## Host helper daemon (`corrald`)

The optional `corrald` helper daemon reduces SSH session channel pressure and delivers immediate agent status updates:

- Installed only after explicit per-host user consent against a verified capability manifest hash.
- Runs strictly under the user's own system account with no root privileges, no listening network ports, and no outbound internet access; communicates only over a local Unix domain socket forwarded through the existing SSH connection.
- Reuses a shared gateway-to-`corrald` connection across host records only when the SSH host key fingerprint, username, and a fresh per-startup runtime instance token match: on every startup `corrald` generates a random 256-bit token, atomically writes it with `0600` permissions to `~/.local/state/corral/corrald/<machine-id>/instance-token`, and reports it in `daemon.hello`; before reusing a shared connection, the gateway reads that file over the connecting user's own SSH connection (SFTP) and compares it in constant time with the daemon's reported token. Cloned VMs or containers (even with identical SSH host keys and `/etc/machine-id`), hosts where the token file cannot be read, and older `corrald` builds that do not report `instance_token` each get an isolated per-host connection. A host record never adopts another user's `corrald` row or reports `running` status until its own SSH connection has verified the remote host and attached to a live (shared or dedicated) connection.
- Accepts only predefined user-initiated operations (reading process/agent status, conversation logs, and pane screens; sending text/keys and answering prompt cards); never executes arbitrary shell commands.
- Does not modify agent configuration files, shell rc files, `PATH`, `crontab`, systemd units, or `~/.ssh/`.
- Logs operations and errors only (`corrald.log`, capped at 5 MB with one backup), never conversations or screen contents.
- Exits automatically after 10 minutes without a connected gateway. Releases that add only low-risk read items (`agent-logs:<agent>`, `pane-screen:<kind>`, or non-secret `env:<NAME>` not containing `TOKEN`, `KEY`, `SECRET`, `PASSWORD`, `PASSWD`, `AUTH`, `CREDENTIAL`, `COOKIE`, or `SESSION_ID`) update automatically, record a system `corrald.scope_auto_extended` audit entry, list the additions with dates in host settings, and notify affected users via a dismissible app-wide banner and one Web Push/webhook notification. All other scope expansions (schema bumps, actions, writes, egress, budget increases, optional capabilities, other read categories, and secret-looking environment variables) wait for explicit user consent surfaced in an app-wide banner and one Web Push/webhook notification per host and target version.
- Administrators can disable `corrald` globally with `CORRAL_CORRALD_DISABLED=on`.

## Known limitations

- Two devices typing into the same terminal session at the same time interleave input, as with any shared terminal.
- In a plain shell, composer `@` completion reads from the home directory (in `tmux` and `herdr`, it reads from the terminal's current working directory).
- In a directory where other users may rename entries (world-writable without the sticky bit), an upload's staging directory can be swapped by another user between steps; such a directory already permits tampering with anything placed in it.
- The file browser lists the first 5,000 entries returned by the host in a directory (folders first, sorted by name) and indicates when more exist.
- Answering a waiting agent checks the pane's screen right before typing, but `herdr` cannot check and type atomically: an answer entered directly on the host in that same moment is not detected.
- After a gateway restart, open `tmux` and `herdr` tabs reopen automatically in their previous positions; hosts configured to ask for a password each time are not restored (the UI indicates this), and plain shells end with the gateway. Each browser window tracks its own open-tab record, so a tab closed in one window while another was hidden or on another page may reopen in the other window after a restart.
- The Agents workbench reads conversations for Claude Code, Codex, OpenCode, Antigravity CLI, Devin CLI, and Pi running in `tmux` or `herdr` on Linux hosts (process discovery relies on `/proc`). Only the session owner can read agent conversations; read-only watchers see only the terminal screen because conversation logs hold full history beyond what is on screen.
- Installing the optional Claude Code question hook from the UI reads and writes `~/.claude/settings.json` only (custom `CLAUDE_CONFIG_DIR` paths are supported for reading conversations, not for the hook installer).
- In both `herdr` panes and open `tmux` session panes on Linux hosts, permission prompts and questions are rendered and answered directly inside the conversation view or reply dialog, and the Agents list shows live per-pane statuses (only `tmux` sessions currently open in Corral are scanned; open `tmux` sessions with no detected agents appear under **Others**). Web Push quick-reply action buttons and direct single-pane WebSocket PTY streaming (`/api/sessions/{id}/pane-ws`) are available for `herdr` panes only; `tmux` panes use polled screen snapshots and discrete key presses in inline and dock terminal views.
- Sending a message from the conversation view verifies right before typing that the expected agent process is still in the foreground of that pane, but check-and-type is not atomic on the host: if the process exits in those few milliseconds, the input lands in the shell. Stop and "send now" press their keys after the gateway's check, so a process exiting or a pane changing hands in between still receives the keystroke. In `tmux`, verifying the pane belongs to the session and sending keys are two separate `tmux` commands, so a window moved to another session in between still receives the keys. Keys from the touch key bar go directly to the terminal rather than through prompt cards.
- Permission cards display the prompt as the agent draws it on the screen; when the layout cannot be parsed reliably, the card falls back to showing the raw screen excerpt. The permission mode reflects the latest log entry (a change made since appears with the next message).
- Queued messages shown above the composer reflect what the log recorded for the current process since it started; a process of the same session restarted within one second of the previous one cannot be distinguished (host boot time has one-second resolution).
- Multiple tabs viewing the same `tmux` or `herdr` session are ordered by when they were opened; closing one can shift the positions of the other tabs for that session.
- Claude Code's suggested next prompt is read from greyed placeholder text in its terminal input box; another program rendering a matching input box could also be offered in the composer, though it is only inserted as a draft and never sent automatically.
- For `corrald` shared-daemon updates, a gateway only checks the hosts attached to it; when several gateways share one host, a host attached to another gateway is not part of the check.
- A `corrald` scope-update notice can be lost if the gateway stops between committing the consent change and writing or sending the notice.
- A new `corrald` release that keeps the same version string and capability manifest is not announced again.
- First-use host key verification in host testing and key installation takes two requests against the per-user connection-check rate limit (one to fetch the fingerprint before sending credentials, and a second to authenticate after confirmation).
- If a target SSH server accepts the `none` authentication method, a host connection test configured with a password or private key can succeed via `none` without proving that the entered credential itself is valid.
- Version checks for one-click `herdr` installation (`expected_version`) are not strictly serialized with concurrent host edits: a narrow race window remains if two browser tabs edit the host and start installation at almost the exact same moment.
- Login-shell `PATH` resolution runs the remote account's login shell initialization scripts (the same initialization path executed when starting a terminal session), so any side effects in those profile scripts run during host capability checks and session discovery.
- When `CORRAL_LOCAL_LOGIN=off`, accounts that already have a password can still change their password and confirm two-step sign-in (TOTP) changes with their password after signing in, and administrators can still reset another account's password. Password sign-in itself remains blocked; restricting these post-login password endpoints is tracked separately.

## Frequently Asked Questions

### SSH Private Key Storage and Encryption

Saved SSH private keys (along with optional passphrases and saved SSH passwords) are stored in the `credentials` table of the gateway's SQLite database (`CORRAL_DATA_DIR/corral.db`). Every secret is envelope-encrypted by `internal/vault`: Corral generates a fresh random 32-byte AES-256-GCM data encryption key (DEK) for each row, encrypts the secret with row-bound associated data (preventing an encrypted blob from being transplanted to another row or user), and wraps the DEK with the 32-byte `CORRAL_MASTER_KEY`. Plaintext credentials are decrypted in memory only when opening an SSH connection and are never written to disk outside the encrypted database.

### Impact of a Compromised Gateway

If an attacker gains code execution or service-user/root access on the machine running Corral, they can read both `CORRAL_MASTER_KEY` and `corral.db`, decrypt every stored SSH credential, and authenticate to every saved target host across all users. An attacker controlling the live gateway process can also inspect active terminal streams, agent conversations, and any one-time passwords entered during the compromise. Run Corral on a host hardened to the same trust level as the servers it connects to.

### End-to-End Encryption

Corral is **not** end-to-end encrypted between the browser and target hosts. Traffic is encrypted in transit between the browser and the reverse proxy/gateway (HTTPS and WSS) and between the gateway and target hosts (SSH), and stored credentials are encrypted at rest with `CORRAL_MASTER_KEY`. However, the gateway itself terminates both connections and sees plaintext terminal output and agent logs in memory. This is an intentional trade-off of a self-hosted gateway: it allows sessions to survive phone sleep and disconnects, buffers recent output for seamless reattachment, parses agent conversation logs, delivers server-side push alerts, proxies forwarded ports, and optionally records sessions.

### Telemetry and Outbound Requests

Corral sends **no** telemetry, analytics, usage metrics, crash reports, or automatic version checks. The gateway makes outbound network connections only to user- or administrator-configured destinations:

- Target SSH hosts (and configured single-hop jump hosts)
- Browser Web Push services (`.push.apple.com`, `fcm.googleapis.com`, `.push.services.mozilla.com`, `.notify.windows.com`, plus any hosts added via `CORRAL_PUSH_HOSTS`)
- Administrator-permitted alert webhooks (`CORRAL_WEBHOOK_PREFIXES`)
- Configured OpenID Connect identity providers (`CORRAL_OIDC_ISSUER`)
- Configured auxiliary LLM (`CORRAL_AUX_LLM_*` or user settings) and speech-to-text (`CORRAL_SPEECH_*` or user settings) endpoints:
  - When thinking translation or summarization is enabled (whether manually or via `CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED`), agent thinking blocks are sent to the active auxiliary LLM endpoint; Settings displays the destination hostname. When enabled only by administrator default (`default_enabled: true`) for a user who has never saved personal preferences, the UI prompts the user with the active model/host before sending any thinking text (with **Start translating**, **No thanks**, and **Don't ask again**), and `POST /api/translate/thoughts` requires an explicit `confirm_default: true` flag until the user saves a personal preference (otherwise returning HTTP `409 translate_consent_required`). Notice dismissal state is isolated per user in browser storage and cleared on sign-out or account switch.
  - Organization auxiliary LLM calls enforce per-user per-minute request limits (`CORRAL_AUX_LLM_RATE_LIMIT_RPM`), per-user daily character limits (`CORRAL_AUX_LLM_DAILY_CHARS`), and strict per-item and per-batch size limits.
  - Personal auxiliary LLM and speech connection tests return only classified error categories (DNS lookup failure, connection refused, timeout, TLS error, policy-blocked address, or upstream HTTP status) without echoing raw network errors or upstream bodies; redacted diagnostics are written to server logs.

On target hosts, opening VS Code downloads `code-server` from `CORRAL_CODE_SERVER_URL` (and the Chinese language pack from Open VSX when using the Chinese UI) unless offline archives are supplied through `CORRAL_CODE_SERVER_DIR`.

### Version Pinning

Pin a specific version tag in your container configuration rather than `:latest` (`ghcr.io/ihainan/corral:<version>`, using the tag from [GitHub Releases](https://github.com/ihainan/corral/releases) without the leading `v`), or pin an immutable OCI digest (`ghcr.io/ihainan/corral@sha256:<digest>`). For standalone deployments, download a specific versioned binary from [GitHub Releases](https://github.com/ihainan/corral/releases), verify its SHA-256 checksum against `SHA256SUMS`, and optionally verify its build provenance attestation with `gh attestation verify corral-<version>-linux-<arch>.tar.gz --repo ihainan/corral`. Because SQLite schema migrations are one-way, always back up `corral.db` before moving to a newer release (see [Operations](operations.md#upgrading)).
