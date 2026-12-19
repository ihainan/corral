**English** | [简体中文](zh-CN/configuration.md)

# Configuration

This document lists every runtime environment variable read by Corral, including default values, validation rules, and whether setting a variable locks the corresponding entry under **Settings → System Settings**.

Only `CORRAL_PUBLIC_URL` and `CORRAL_MASTER_KEY` (or `CORRAL_MASTER_KEY_FILE`) are required to start the gateway.

## Precedence and Admin System Settings

Corral resolves configurable runtime settings in strict precedence order:

1. **Environment variable** (`env`) — highest priority.
2. **Database override** (`db`) — saved by an administrator under **Settings → System Settings** (stored in the `system_settings` table, and in the vault-encrypted `system_secrets` table for API keys).
3. **Built-in default** (`default`) — fallback when neither an environment variable nor a database override is present.

When an environment variable mapped to a System Settings entry is set to a non-empty value at startup, Corral marks that setting as locked (`env_override`):

- The administrator interface displays the effective value from the environment and prevents editing or resetting it. API calls attempting to modify or reset a locked setting return HTTP `409 Conflict` (`env_override`).
- Any previously saved database override for that setting is ignored while the environment variable remains set; removing the environment variable and restarting the gateway restores the database value (or the built-in default if none was saved).
- **Inverted boolean mapping (`CORRAL_CORRALD_DISABLED`)**: Setting `CORRAL_CORRALD_DISABLED` to `on`/`true`/`1` locks `corrald_enabled` to `false`; setting it explicitly to `off`/`false`/`0` locks `corrald_enabled` to `true`. Leave it unset to allow administrators to toggle `corrald` from the UI.
- **API key and base URL binding**: When `CORRAL_AUX_LLM_API_KEY` is set by the environment, Corral locks `aux_llm_base_url` in the UI (`key_env_override`) so administrators cannot change or reset it (preventing an environment-supplied secret from being redirected to a different endpoint); set `CORRAL_AUX_LLM_BASE_URL` in the environment as well. The same rule applies to `CORRAL_SPEECH_API_KEY` and `speech_base_url`. When a base URL is changed in the UI while a database-stored API key exists, a new API key must be supplied (or cleared); clearing the base URL atomically clears the paired database API key.
- **Immediate effect on existing sessions**: Saving changes under **Settings → System Settings** takes effect immediately; shortening login timeouts (`login_idle_timeout`, `login_max_age`) or the unviewed-session timeout (`detach_timeout`) also applies to existing logins and unviewed terminal sessions.
- **Restart-required lock (`code_server`)**: Even when `CORRAL_CODE_SERVER` is unset, `code_server` is locked in the UI (`restart_required`) if `CORRAL_FORWARD_DOMAIN` is empty or no trusted `code-server` SHA-256 digests are configured for `CORRAL_CODE_SERVER_VERSION`.
- **UI range bounds**: Several integer and duration settings enforce tighter bounds when edited in the Admin UI than when passed via environment variables (noted in the tables below).

## Core

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_PUBLIC_URL` | (required) | Absolute `http://` or `https://` origin URL used to access Corral (for example `https://ssh.example.com`). Paths, query strings, fragments, and embedded credentials are rejected—serve Corral at the root of a dedicated subdomain rather than a sub-path. Hostnames are normalized to lowercase ASCII (`xn--` for non-ASCII), IPv6 literals are canonicalized, and default ports (`:443` for `https`, `:80` for `http`) are stripped using the same rules as `CORRAL_EXTRA_URLS`. Used for same-origin checks, session cookies, setup links, OIDC callbacks, and forwarded-port authentication. It must be the exact address you open in the browser (scheme, host and port); to try Corral on the same machine first, use `http://127.0.0.1:8080`. | No |
| `CORRAL_EXTRA_URLS` | — | Comma-separated additional absolute URLs for the same site (for example an internal hostname alongside an external domain). Must use the same scheme as `CORRAL_PUBLIC_URL`, have no path, query, fragment, or credentials, use ASCII (`xn--`) hostnames (no IPv4-in-IPv6 literals or IPv6 zone IDs), and not fall under `CORRAL_FORWARD_DOMAIN`. Cannot be used over plain HTTP together with `CORRAL_FORWARD_DOMAIN`. Passes origin checks; each origin holds its own sign-in cookie, while forwarded ports and VS Code remain on `CORRAL_PUBLIC_URL`. | No |
| `CORRAL_MASTER_KEY` | (required unless `CORRAL_MASTER_KEY_FILE` is set) | 32 random bytes, standard base64-encoded (generate with `corral genkey`). Envelope-encrypts stored SSH credentials, TOTP secrets, Web Push VAPID private key and subscription keys (`p256dh`/`auth`), per-user auxiliary LLM, speech, and notification webhook credentials, and organization-level system secrets. The gateway refuses to start if missing or not exactly 32 decoded bytes. | No |
| `CORRAL_MASTER_KEY_FILE` | — | Path to a file containing the base64-encoded 32-byte master key (whitespace is trimmed). Takes precedence over `CORRAL_MASTER_KEY` if both are set. | No |
| `CORRAL_MASTER_KEY_PREVIOUS` | — | Optional previous 32-byte base64-encoded master key used during rotation. Must differ from `CORRAL_MASTER_KEY`. Decryption selects the matching key by each secret's stored `key_id` (falling back to other configured keys if needed); new writes always use `CORRAL_MASTER_KEY`. | No |
| `CORRAL_MASTER_KEY_PREVIOUS_FILE` | — | Path to a file containing the previous 32-byte base64-encoded master key. Takes precedence over `CORRAL_MASTER_KEY_PREVIOUS` if both are set; an empty file is rejected. | No |
| `CORRAL_LISTEN` | `127.0.0.1:8080` (`0.0.0.0:8080` in container image) | TCP address the HTTP server binds to. | No |
| `CORRAL_DATA_DIR` | `./data` (`/data` in container image) | Directory storing the SQLite database (`corral.db`), server lock file (`corral.lock`), and session recordings (`recordings/`). Created with mode `0700`; on startup, Corral logs a warning and tightens the directory to `0700` and database/WAL/SHM/backup files to `0600` if their permissions are wider. | No |
| `CORRAL_DEFAULT_LANGUAGE` | browser language (`en` for webhooks) | Default UI language (`zh-CN` or `en`; empty falls back to the browser's language) and language used for webhook alerts. | Yes (`default_language`) |

### Rotating the Master Key

All stored SSH credentials, two-step authenticator (TOTP) secrets, Web Push VAPID private key and subscription keys (`p256dh`/`auth`), per-user auxiliary LLM, speech, and notification webhook credentials, and organization-level auxiliary LLM and speech API keys are envelope-encrypted with `CORRAL_MASTER_KEY`. To rotate to a new master key without invalidating stored secrets:

1. Generate a new key with `corral genkey`.
2. Set `CORRAL_MASTER_KEY_PREVIOUS` (or `CORRAL_MASTER_KEY_PREVIOUS_FILE`) to the **current** master key.
3. Set `CORRAL_MASTER_KEY` (or `CORRAL_MASTER_KEY_FILE`) to the **new** master key.
4. Restart the gateway so it loads both keys. New writes use the new key while existing rows remain readable through the previous key.
5. Run `corral rekey` with the same `CORRAL_DATA_DIR`, `CORRAL_MASTER_KEY` (or `_FILE`), and `CORRAL_MASTER_KEY_PREVIOUS` (or `_FILE`). The command re-encrypts every secret in its own transaction under the current key, performs a verification scan, prints `processed`, `rekeyed`, `skipped`, `failed`, and `remaining` counts (never plaintext or key material), exits non-zero if `failed > 0` or `remaining > 0`, and is safe to re-run if interrupted.
6. After `corral rekey` reports `failed=0 remaining=0`, unset `CORRAL_MASTER_KEY_PREVIOUS` / `CORRAL_MASTER_KEY_PREVIOUS_FILE` and restart the gateway.

If any stored secret cannot be decrypted by either key, the gateway still starts, logs one warning per unreadable row (table, row ID, owner ID, kind, and `key_id`, with no plaintext), and marks affected hosts in the UI so users can re-enter credentials. If the system Web Push VAPID private key cannot be decrypted, Web Push is disabled with an error log until the original master key is restored or `corral reset-vapid` is run.

## Network Access and Proxies

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_ALLOWED_NETWORKS` | All addresses except loopback and always-denied ranges (`0.0.0.0/0,::/0` minus `127.0.0.0/8,::1/128`) | Comma-separated IP addresses or CIDRs that SSH targets may resolve to. When unset or blank, any non-loopback address not in the always-denied list is permitted (including the gateway host's own non-loopback addresses). When set, only the listed addresses/CIDRs are allowed; include `127.0.0.1/32` or `::1/128` explicitly only for native non-Docker setups that intentionally connect to localhost (inside Docker, `127.0.0.1` refers to the container itself—use the host's LAN/Tailscale IP or `host.docker.internal`). | No |
| `CORRAL_DENIED_NETWORKS` | Built-in always-denied ranges | Additional comma-separated IP addresses or CIDRs to refuse. Always refused regardless of `CORRAL_ALLOWED_NETWORKS`: `0.0.0.0/8`, `::/128`, link-local (`169.254.0.0/16`, `fe80::/10`), Alibaba Cloud metadata (`100.100.100.200/32`), Azure WireServer (`168.63.129.16/32`), AWS IPv6 metadata (`fd00:ec2::254/128`), multicast (`224.0.0.0/4`, `ff00::/8`), reserved (`240.0.0.0/4`), and documentation ranges (`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `2001:db8::/32`, `3fff::/20`). IPv6 addresses embedding an IPv4 address (NAT64 `64:ff9b::/96` and `64:ff9b:1::/48`, SIIT `::ffff:0:0:0/96`, 6to4 `2002::/16`, Teredo `2001::/32`, IPv4-compatible `::/96`) are checked against the rules for the embedded IPv4 address as well. | No |
| `CORRAL_TRUSTED_PROXIES` | — (trust no proxy) | Comma-separated IP addresses or CIDRs of reverse proxies whose `X-Forwarded-For` header is trusted for client IP detection (sign-in rate limiting and audit log entries). Restrict to the exact reverse proxy source IP (`127.0.0.1/32` for native/host-networked proxies, the Docker bridge gateway IP such as `172.17.0.1/32` for a host proxy reaching a bridge-networked container, or a small dedicated proxy subnet such as `/29`). Corral logs a startup warning if `CORRAL_PUBLIC_URL` uses `https://` while this variable is unset, or if any subnet is broader than `/24` (IPv4) or `/64` (IPv6). | No |

## Sessions, Authentication, and Uploads

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_DETACH_TIMEOUT` | `24h` | Positive Go duration a terminal session stays alive on the gateway with no attached browser. Admin UI range: `1m`–`720h` (`30d`). | Yes (`detach_timeout`) |
| `CORRAL_MAX_SESSIONS_PER_USER` | `20` | Maximum concurrent open terminal sessions per user (env minimum `1`; Admin UI range `1`–`1000`). | Yes (`max_sessions_per_user`) |
| `CORRAL_SSH_MAX_SESSIONS` | `9` | Maximum concurrent SSH `"session"` channels (PTY, exec, SFTP, direct single-pane attach) per SSH connection (valid range `4`–`1000`). Defaults to `9`, leaving 1 slot below OpenSSH's default `MaxSessions` of `10`. Forwarded channels (`direct-tcpip`, `direct-streamlocal@openssh.com`) do not count toward this cap. | Yes (`ssh_max_sessions`) |
| `CORRAL_UPLOAD_MAX_MB` | `100` | Maximum file upload size in MiB (env minimum `1`; Admin UI range `1`–`10240`). | Yes (`upload_max_mb`) |
| `CORRAL_LOGIN_IDLE_TIMEOUT` | `168h` (7 days) | Positive Go duration before an idle browser sign-in expires. Admin UI range: `5m`–`8760h` (`365d`). | Yes (`login_idle_timeout`) |
| `CORRAL_LOGIN_MAX_AGE` | `720h` (30 days) | Positive Go duration for maximum browser sign-in lifetime regardless of activity. Admin UI range: `5m`–`8760h` (`365d`). | Yes (`login_max_age`) |
| `CORRAL_RESTORE_SESSIONS` | `on` | Set to `off` to disable automatically reattaching open `tmux` and `herdr` sessions when the gateway starts (and to clear previously recorded open tabs on startup). Any value other than `off` leaves restoration enabled. See [Deployment](deployment.md#restarts-and-session-restoration). | No |
| `CORRAL_RECONNECT_WINDOW` | `12h` | Go duration during which the gateway keeps retrying to reconnect dropped `tmux` and `herdr` sessions after a host sleep, network outage, or SSH keepalive timeout. Set to `0` to disable automatic host reconnection (dropped sessions immediately enter the `lost` state). See [Operations](operations.md#host-disconnects-and-automatic-reconnection). | No |

## Auxiliary Model

Organization-level auxiliary LLM settings power server-side helper features such as translating or summarizing agent thinking blocks. The endpoint must expose an OpenAI-compatible Chat Completions API.

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_AUX_LLM_BASE_URL` | — (disabled) | Organization auxiliary model API base URL (`http://` or `https://`, at most 512 characters, no query string, fragment, embedded credentials, or IPv6 zone identifier). Both base URL and model must be configured for the organization service to be active. | Yes (`aux_llm_base_url`) |
| `CORRAL_AUX_LLM_MODEL` | — (disabled) | Model identifier sent to the organization auxiliary LLM endpoint (at most 128 characters). | Yes (`aux_llm_model`) |
| `CORRAL_AUX_LLM_API_KEY` | — | Optional API key for the organization auxiliary LLM endpoint (at most 4096 characters). When set via environment, also prevents changing or resetting `aux_llm_base_url` in the Admin UI unless `CORRAL_AUX_LLM_BASE_URL` is set. | Yes (`aux_llm_api_key`; also guards `aux_llm_base_url`) |
| `CORRAL_AUX_LLM_ALLOW_USER` | `true` | `on`/`true`/`1`/`yes` or `off`/`false`/`0`/`no`. Controls whether individual users may configure their own personal auxiliary LLM endpoint and API key. | Yes (`aux_llm_allow_user`) |
| `CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED` | `false` | `on`/`true`/`1`/`yes` or `off`/`false`/`0`/`no`. Default state of thinking-block translation/summarization for users who have not explicitly toggled it; before any thinking text is sent under this default, the UI asks the user to confirm (or opt out). | Yes (`aux_llm_thought_default_enabled`) |
| `CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE` | `translate` | Default processing mode for thinking blocks: `translate` or `summarize`. | Yes (`aux_llm_thought_default_mode`) |
| `CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG` | `zh-CN` | Default target language for thinking-block translation/summarization. Supported values: `zh-CN`, `zh-TW`, `en`, `ja`, `ko`, `fr`, `de`, `es`. | Yes (`aux_llm_thought_default_lang`) |
| `CORRAL_AUX_LLM_RATE_LIMIT_RPM` | `30` | Maximum organization auxiliary model requests per user per minute (`0`–`600`; `0` disables the limit). Applies only to organization-provided connections. | Yes (`aux_llm_rate_limit_rpm`) |
| `CORRAL_AUX_LLM_DAILY_CHARS` | `500000` | Maximum organization auxiliary model input characters per user per day (`0`–`50000000`; `0` disables the limit). Applies only to organization-provided connections. | Yes (`aux_llm_daily_chars`) |

## Server-Side Speech Recognition

Organization-level speech-to-text settings power voice dictation in the browser. The browser records 16 kHz mono PCM16 WAV audio (up to 120 seconds / 4 MiB per request) and submits it to the gateway (`/api/speech/transcribe`), which forwards it to an OpenAI-compatible audio transcription endpoint (`/audio/transcriptions`) or chat-audio endpoint (`/chat/completions`, automatically selected for Alibaba Bailian DashScope endpoints or URLs ending in `/chat/completions`).

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_SPEECH_BASE_URL` | — (disabled) | Organization speech-to-text API base URL (`http://` or `https://`, at most 512 characters, no query string, fragment, embedded credentials, or IPv6 zone identifier). Both base URL and model must be configured for the organization service to be active. | Yes (`speech_base_url`) |
| `CORRAL_SPEECH_MODEL` | — (disabled) | Speech recognition model identifier (at most 128 characters, for example `qwen3-asr-flash`, `gpt-transcribe`, or `whisper-large-v3-turbo`). | Yes (`speech_model`) |
| `CORRAL_SPEECH_API_KEY` | — | Optional API key for the organization speech-to-text endpoint (at most 4096 characters). When set via environment, also prevents changing or resetting `speech_base_url` in the Admin UI unless `CORRAL_SPEECH_BASE_URL` is set. | Yes (`speech_api_key`; also guards `speech_base_url`) |
| `CORRAL_SPEECH_ALLOW_USER` | `true` | `on`/`true`/`1`/`yes` or `off`/`false`/`0`/`no`. Controls whether individual users may configure their own personal speech-to-text provider and API key. | Yes (`speech_allow_user`) |
| `CORRAL_SPEECH_DAILY_MINUTES` | `60` | Per-user daily audio quota in minutes when using the organization speech service (integer `0`–`1440`; `0` disables the daily limit). Quota is deducted before calling the upstream service and applies only to the organization service, not personal user endpoints. | Yes (`speech_daily_minutes`) |

## Forwarded Ports and VS Code

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_FORWARD_DOMAIN` | — (disabled) | Parent DNS domain for forwarded ports (`<port>-<id>.<domain>`) and VS Code (`code-<id>.<domain>`), for example `ports.example.com`. Must be a bare ASCII (`xn--`) DNS domain name without wildcard (`*`), scheme, port, path, or IP address (an optional leading dot is stripped). Requires an `https://` `CORRAL_PUBLIC_URL`, except during local development when both `CORRAL_PUBLIC_URL` and `CORRAL_LISTEN` use loopback IP addresses. | No (when unset, locks `code_server` with `restart_required`) |
| `CORRAL_CODE_SERVER` | `on` when `CORRAL_FORWARD_DOMAIN` is set, else `off` | `on` or `off`. Enables browser-based VS Code (`code-server`). Setting `on` requires `CORRAL_FORWARD_DOMAIN`. | Yes (`code_server`) |
| `CORRAL_CODE_SERVER_VERSION` | `4.138.0` | Semver `code-server` release installed on target hosts (`major.minor.patch`, 1–4 digits per component). | No |
| `CORRAL_CODE_SERVER_URL` | `https://github.com/coder/code-server/releases/download/v{version}/code-server-{version}-linux-{arch}.tar.gz` | HTTPS download URL template containing `{version}` and optionally `{arch}` (`amd64` or `arm64`). Cannot contain embedded credentials, quotes, backslashes, `$`, backticks, or whitespace. | No |
| `CORRAL_CODE_SERVER_SHA256` | Built-in digests for `4.138.0` | Trusted archive SHA-256 digests formatted as `amd64=<64-hex>,arm64=<64-hex>`. Required when `CORRAL_CODE_SERVER_VERSION` is changed from `4.138.0`; archives without a verified digest are never installed. | No (if empty for a custom version, locks `code_server` with `restart_required`) |
| `CORRAL_CODE_SERVER_DIR` | — (hosts download directly) | Existing directory on the gateway holding `code-server-{version}-linux-{arch}.tar.gz` (and optionally `MS-CEINTL.vscode-language-pack-zh-hans-1.131.0.vsix` for Chinese UI) to upload over SSH to hosts without internet access. | No |

## Session Recording

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_RECORDING` | `off` | `on` or `off`. When `on`, records terminal output of every session as gzip-compressed asciicast v2 files (`<session-id>.cast.gz`) under `CORRAL_DATA_DIR/recordings`. | Yes (`recording`) |
| `CORRAL_RECORDING_DAYS` | `30` | Retention period in days before old recordings are pruned (valid range `1`–`3650`). | Yes (`recording_days`) |
| `CORRAL_RECORDING_MAX_MB` | `200` | Maximum size in MiB of a single recording before writing stops and a `truncated` marker is written (valid range `1`–`100000`). | Yes (`recording_max_mb`) |

## Notifications and Webhooks

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_PUSH_HOSTS` | — | Comma-separated extra Web Push service hostnames permitted in addition to the built-in push services (`.push.apple.com`, `fcm.googleapis.com`, `.push.services.mozilla.com`, `.notify.windows.com`). Accepts an exact hostname or `.example.com` for subdomains. | No |
| `CORRAL_WEBHOOK_PREFIXES` | — (webhooks disabled) | Comma-separated `http://` or `https://` URL prefixes that users are permitted to configure for notification webhooks. Leaving this empty disables all webhook channels. **No official provider domain is auto-exempted**—administrators must explicitly allow each channel prefix they wish to permit. | No |

### Supported Notification Channels

Users can configure a personal notification channel under **Settings → Notifications & Sound → Notification channels (Webhook)**. All channel credentials (webhook URLs containing access tokens or keys, HMAC signing secrets, Telegram bot tokens, and ntfy access tokens) are envelope-encrypted at rest with `CORRAL_MASTER_KEY` and never echoed in plaintext. Every final request URL is validated against `CORRAL_WEBHOOK_PREFIXES` both when saved and before delivery.

| Channel | Format & Features | Example `CORRAL_WEBHOOK_PREFIXES` Entry |
|---|---|---|
| Generic JSON (`generic`) | `POST` JSON `{"title", "body", "url"}` (default; legacy saved webhook URLs use this format) | `https://hooks.example.com/team/` |
| Bark (`bark`) | `POST` JSON `{"title", "body", "url", "group"}` with direct agent link | `https://api.day.app/` (or self-hosted `https://bark.example.com/`) |
| DingTalk Bot (`dingtalk`) | `POST` Markdown payload with optional HMAC-SHA256 `timestamp` + `sign` query signing | `https://oapi.dingtalk.com/robot/send` |
| WeCom Bot (`wecom`) | `POST` Markdown payload (up to 4096 UTF-8 bytes) | `https://qyapi.weixin.qq.com/cgi-bin/webhook/send` |
| Feishu Bot (`feishu`) | `POST` rich-text (`post`) payload with optional HMAC-SHA256 `timestamp` + `sign` body verification | `https://open.feishu.cn/open-apis/bot/v2/hook/` |
| Telegram Bot (`telegram`) | `POST` `sendMessage` with `chat_id`, HTML text, link preview disabled | `https://api.telegram.org/` |
| ntfy (`ntfy`) | `POST` plain-text body with `Title` (RFC 2047 encoded for non-ASCII), `Click`, and optional `Authorization: Bearer` header | `https://ntfy.sh/` (or self-hosted `https://ntfy.example.com/`) |
| Slack (`slack`) | `POST` Incoming Webhook JSON `{"text"}` using Slack `mrkdwn` | `https://hooks.slack.com/services/` |
| Discord (`discord`) | `POST` Execute Webhook JSON `{"content"}` using Markdown | `https://discord.com/api/webhooks/` |

Example enabling Bark, DingTalk, WeCom, Feishu, and Telegram together:

```bash
CORRAL_WEBHOOK_PREFIXES="https://api.day.app/,https://oapi.dingtalk.com/robot/send,https://qyapi.weixin.qq.com/cgi-bin/webhook/send,https://open.feishu.cn/open-apis/bot/v2/hook/,https://api.telegram.org/"
```

Users can also enable **Hide details in notifications** under **Settings → Notifications & Sound** to rebuild alerts with fixed status copy and the recognized agent program type (or `Corral`), omitting pane labels, session titles, workspace names, commands, code snippets, raw prompts, and file paths across both Web Push and webhook channels. Users can inspect the last 50 delivery attempts (`sent`, `suppressed`, or `failed`) under **Settings → Notifications & Sound → Delivery log**.

### Webhook Allowlist Scope and Limitations

`CORRAL_WEBHOOK_PREFIXES` matches each webhook request URL by scheme, host (including explicit port), and whole-segment path prefix (with HTTP redirects disabled), and full prefixes are exposed only to administrators in **Settings → System Settings** (regular users see only origin-level `scheme://host[:port]` scope). Note the following limitations:

- **No DNS / resolved-IP validation**: Allowlist checks inspect the URL's hostname and path prefix only and do not validate DNS resolution results or resolved IP addresses (such as loopback, private, link-local, or DNS-rebinding targets).
- **Path-normalization assumptions**: Path-prefix matching rejects `.` / `..` segments and compares escaped paths on whole segments, assuming reverse proxies and upstream receivers normalize paths identically.

**Recommendations**: Only allowlist trusted domains in `CORRAL_WEBHOOK_PREFIXES`; when stricter egress isolation is required, enforce network policies (such as blocking private and loopback ranges) at an outbound HTTP proxy (`HTTP_PROXY` / `HTTPS_PROXY`) or host firewall; and host custom webhook receivers on a dedicated origin rather than sharing an origin with sensitive internal endpoints.

## Host Helper Daemon (`corrald`)

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_CORRALD_DIR` | `corrald/` beside the `corral` executable (`/usr/local/share/corral/corrald` in container image) | Directory containing `linux-amd64/corrald` and `linux-arm64/corrald` (and optionally `manifest.json`). If missing or unreadable, `corrald` installation is unavailable and Corral uses SSH exec and SFTP directly. | No |
| `CORRAL_GATEWAY_ID` | Hostname of `CORRAL_PUBLIC_URL` | Stable gateway identifier written into per-host `corrald` authorization bindings. Set explicitly if the gateway's public hostname may change while keeping existing host authorizations. | No |
| `CORRAL_CORRALD_DISABLED` | `off` | `on`/`true`/`1` or `off`/`false`/`0`. Administrator kill-switch controlling whether installing or using `corrald` is permitted across all hosts. Setting any non-empty value locks the **Host Helper (`corrald`)** toggle in **Settings → System Settings**. | Yes (`corrald_enabled`, inverted) |

## Bundled `herdr` Installer

See [One-Click `herdr` Installation](herdr-install.md) for bundled versions, SHA-256 verification, install paths, and uninstallation.

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_HERDR_DIR` | `herdr/` beside the `corral` executable (`/usr/local/share/corral/herdr` in container image) | Directory containing `<os>-<arch>/herdr` binaries (`linux-amd64`, `linux-arm64`, `darwin-amd64`, `darwin-arm64`) and `version.json`. If missing or empty, one-click installation falls back to manual install instructions. | No |

## Single Sign-On

See [Single Sign-On](single-sign-on.md) for setup instructions, account linking, group mapping, and provider examples.

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_LOCAL_LOGIN` | `all` | Controls who may sign in with a local password: `all`, `admins` (administrators only; all other users must use SSO), or `off` (disabled for everyone; requires `CORRAL_OIDC_ISSUER`). Also enforced on every request for existing password-created sessions (tightening the policy or demoting an administrator invalidates existing password sessions while leaving SSO sessions active). | No |
| `CORRAL_OIDC_ISSUER` | — (SSO disabled) | OpenID Connect provider issuer URL. Must be `https://` (`http://` is accepted only for `localhost`, `127.0.0.1`, or `::1` during development) with no query string, fragment, whitespace, or embedded credentials. Endpoints and JWKS keys are discovered from it. | No |
| `CORRAL_OIDC_CLIENT_ID` | (required with `CORRAL_OIDC_ISSUER`) | OIDC client ID registered with the identity provider. Setting it without `CORRAL_OIDC_ISSUER` is a startup error. | No |
| `CORRAL_OIDC_CLIENT_SECRET` | (required with `CORRAL_OIDC_ISSUER` unless `_FILE` is set) | OIDC client secret (Corral operates as a confidential client). Set either `CORRAL_OIDC_CLIENT_SECRET` or `CORRAL_OIDC_CLIENT_SECRET_FILE`, never both. | No |
| `CORRAL_OIDC_CLIENT_SECRET_FILE` | — | Path to a file containing the OIDC client secret (whitespace is trimmed). Mutually exclusive with `CORRAL_OIDC_CLIENT_SECRET`. | No |
| `CORRAL_OIDC_SCOPES` | `openid profile email` | Space- or comma-separated scopes requested during sign-in. `openid` is always included. | No |
| `CORRAL_OIDC_GROUPS_CLAIM` | `groups` | Claim holding the user's groups: a top-level claim name or a dotted path (for example `realm_access.roles`). | No |
| `CORRAL_OIDC_ALLOWED_GROUPS` | — | Comma-separated groups whose members are allowed to sign in. When neither this nor `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` is set, new SSO accounts require administrator approval unless `CORRAL_OIDC_OPEN_SIGNUP=true`. | No |
| `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` | — | Comma-separated verified email domains allowed to sign in or create an account (requires `email_verified: true` in the ID token; case-insensitive). `example.com` matches only that exact domain; `.example.com` matches `example.com` and any of its subdomains. Required when restricting public providers such as Google. | No |
| `CORRAL_OIDC_OPEN_SIGNUP` | `false` | `true`/`1`/`yes` or `false`/`0`/`no`. When `true`, allows first-time SSO sign-ins to create immediately active accounts even when neither `CORRAL_OIDC_ALLOWED_GROUPS` nor `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` is configured. When `false` (default) and no allowlist is set, new SSO accounts are created disabled until an administrator enables them, and a startup warning is logged. | No |
| `CORRAL_OIDC_ADMIN_GROUPS` | — (roles managed inside Corral) | Comma-separated groups whose members receive administrator privileges on every SSO sign-in. Users outside these groups become regular members (never demoting the last remaining administrator). | No |
| `CORRAL_OIDC_BUTTON` | Localized "Sign in with SSO" | Custom label displayed on the SSO sign-in button. | No |
| `CORRAL_OIDC_END_SESSION` | `false` | `true`/`1`/`yes` or `false`/`0`/`no`. When enabled, signing out of an SSO-created session also redirects to the provider's `end_session_endpoint` when advertised. | No |

## Development

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_STATIC_DIR` | — (embedded web UI) | Serve the web interface from this directory on disk instead of the embedded build. Intended for frontend development. | No |

## Devin Structured Approval

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_DEVIN_APPROVAL_OPEN` | `on` | `on`/`true`/`1` or `off`/`false`/`0`. Controls whether the exact-whitelisted Devin CLI version (`3000.17.20`) is open for opt-in structured approval on hosts that explicitly enable **Handle Devin command approvals in Corral** and install the hook. Set to `0`/`false`/`off` to hold admission closed while validating or auditing; unwhitelisted versions are never opened regardless of this flag. | No |
| `CORRAL_SCREEN_MATCH_V2` | `on` | `on`/`true`/`yes`/`1` or `off`/`false`/`no`/`0` (**enabled by default**). Controls v2 verbatim `call_id` / `tool_use_id` binding and `CheckDialogReady` screen readiness checks for Claude Code, Codex, and OpenCode 2.5+/1.x standalone approval/question cards, routing replies through the host `call:` send gate (snapshotting `logCursor` before keys are sent for post-cursor log receipt verification, with verified SSH/herdr fallback and read-only SQLite verification for OpenCode) and degrading dialogs with missing or ambiguous call IDs fail-closed to read-only terminal-only mode (`409 approval_terminal_only` / terminal-only). Setting `CORRAL_SCREEN_MATCH_V2=off` acts as an emergency fail-closed kill-switch: all screen-parsed terminal-key approvals enter terminal-only mode (no clickable web terminal-key approval buttons; reply endpoints refuse with `409 approval_terminal_only` and send `0` keys), while structured RPC hooks/bridges continue operating normally. | No |
| `CORRAL_APPROVAL_RECEIPTS` | `on` | `on`/`true`/`yes`/`1` or `off`/`false`/`no`/`0` (**enabled by default**). Controls server-verified approval receipt persistence, WebSocket broadcast, and listing (`/api/sessions/{id}/approval-receipts`) for structured RPC approvals (Claude Code, Codex, OpenCode Bridge) and post-submit log/SQLite outcome confirmations (Claude Code, Codex, OpenCode 2.5+/1.x standalone). Setting `CORRAL_APPROVAL_RECEIPTS=off` disables receipt DB persistence, WebSocket broadcast, listing (`{"receipts":[]}`), and post-submit outcome polling with zero extra remote reads while keeping approval key-sending active. | No |

## Exited Agents

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_EXITED_AGENTS` | `on` | `on`/`true`/`yes`/`1` or `off`/`false`/`no`/`0` (**enabled by default**). Tracks exited agents across `herdr` and `tmux` (Claude Code, Codex, Devin, OpenCode, and Antigravity) keyed by opaque server-generated instance IDs (HMAC-derived from user, host, backend, server identity, stable pane ID, and process/session identity) and persisted in SQLite (`0054_exited_agents.sql`, `0058_exited_agents_v2.sql`). Normal exits (exit code `0`) and unknown exits leave **Needs you** and appear in the regular list marked **Exited**; abnormal exits (verified non-zero exit code with `128+N` signal hints, explicit signal/crash, or explicit **Launch failed** from preflight) stay in **Needs you** with an **Error** tag until viewed, then remain in the regular list marked **Exited** with the failure reason; both support per-instance **Mark as unread**. Retention is capped at **50** records per user and host (24 h TTL for seen/normal exits, 7 days TTL for unseen abnormal or unread exits). Under `tmux`, Corral wraps newly launched agents in a plain POSIX `sh` launch wrapper that writes atomic state files under `~/.cache/corral/exits/`—it never sets `remain-on-exit`, never installs `pane-died` hooks or `@corral_*` options, and never kills user panes. Exit codes are adopted **only** on Path R (the gateway observed the live child process during a scan, matched `/proc/<pid>/exe` and `cmdline` against the versioned native-body whitelist, and saw zero surviving foreground-group processes). **Launch failed** comes exclusively from wrapper preflight checks (missing or non-executable binary) and is never inferred from exit codes `126`/`127`. **Cases recorded as "Exited (exit code unknown)" without alerting**: fast exits before the first live scan observes the child (Path Q), Codex launched via the npm forwarding launcher (`node .../@openai/codex/bin/codex.js`), unverified agent versions or custom wrapper scripts, surviving foreground-group children, wrapper termination while the agent keeps running, host reboots, and `herdr` exits lacking exit-code metadata (`herdr` uses native `herdr agent start` without shell wrapping). Setting `CORRAL_EXITED_AGENTS=off` disables exited-agent tracking (no wrapper shell, no `/api/exited-agents` polling or UI, no pruner goroutine, no writes to `exited_agents`/`exited_pending_launches`). Note that SQLite migrations `0054_exited_agents.sql` and `0058_exited_agents_v2.sql` run automatically on startup even when `CORRAL_EXITED_AGENTS=off`, so rolling back to an earlier Corral version after upgrading requires restoring your pre-upgrade database backup first. | No |

## `corralctl` CLI

See [Script API and `corralctl`](api.md) for usage examples and exit codes.

| Variable | Default | Description | Locks Admin UI |
|---|---|---|---|
| `CORRAL_URL` | Value in `~/.config/corral/cli.json` | Corral server base URL used by `corralctl` (overridden by `--url`). | No |
| `CORRAL_TOKEN` | Value in `~/.config/corral/cli.json` | Personal access token (`crl_...`) used by `corralctl` (overridden by `--token`). | No |
