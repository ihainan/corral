**English** | [简体中文](zh-CN/api.md)

# Script API (`/api/v1`) and `corralctl`

Corral provides a personal access token (PAT) API under `/api/v1` and a standalone CLI client (`corralctl`) so scripts and CI jobs can inspect your own hosts, sessions, and agent conversations and send messages to running agents.

## Authentication

1. Sign in to Corral in a browser and open **Settings → Account & Security → Access tokens**.
2. Create a token by choosing a name, a scope (`read` or `write`), and an expiration (`30`, `90`, `365` days, or never).
3. Copy the plaintext token immediately (`crl_...`). Corral stores only its SHA-256 hash and never displays the plaintext again.
4. Send the token in the `Authorization` header on every `/api/v1` request:

```http
Authorization: Bearer crl_<random>
```

### Security boundaries

- `/api/v1` endpoints accept **only** `Authorization: Bearer crl_...` and reject browser session cookies (`401`). Because no cookies are used, `/api/v1` requests do not require a same-origin `Origin` header.
- Legacy `/api/*` and `/api/admin/*` endpoints **reject** Bearer tokens (`401`). A personal access token can never access administration, passwords, two-step authentication, SSH credentials, or token management itself.
- Every `/api/v1` endpoint is strictly scoped to the token owner's own resources; requesting another user's session returns `404`.
- Account setup gates apply to tokens just as they do to browser sessions: accounts that must change their password (`password_change_required`) or must enroll in two-step sign-in (`mfa_required`) receive `403` both when calling `/api/v1` and when creating new tokens (`POST /api/me/tokens`).
- Up to **20** active tokens are allowed per user.
- Tokens immediately stop working (`401`) if revoked, expired, the owning user is disabled or deleted, or an administrator disables **Allow personal access tokens** in **Settings → System Settings** (disabling the global switch blocks all Bearer requests immediately without deleting records and also blocks creating new tokens with `403 tokens_disabled`).
- Disabling an account permanently revokes all of that user's personal access tokens (in the same transaction that clears browser sessions); re-enabling the account does not restore old tokens, and the user must create new ones.
- Changing your own password or having an administrator reset your password revokes all of your existing personal access tokens.
- Every `/api/v1` call — including valid-token denials (`403`, `404`, and `429` throttled to at most once per minute per token) and `401` rejections for stored expired or revoked tokens (throttled to at most once per minute per token, with `reason` set to `token_expired` or `token_revoked`) — is recorded in the audit log with `auth: "token"`, `token_id`, and `token_name` (never the plaintext token or unvalidated pane strings). Unrecognized tokens (`401`) are not written to the audit database and instead emit an IP-throttled warning log without token contents. `last_used_at` updates are throttled to at most once per minute per token.
- `/api/v1` request bodies are capped at **1 MiB**; `pane` identifiers must match the session's `herdr` or `tmux` pane format (at most 64 characters), and `send` text follows the web composer's **100 KiB** limit (the 1 MiB body limit accommodates JSON escaping overhead).

### Known limitations

- **`corralctl read` prints conversation content verbatim**: `corralctl` redacts tokens from help and error output on `stderr`, but `read` (both text and `--json` modes) prints conversation content verbatim to `stdout`; if the conversation itself contains a token, it will be shown.
- **Token mistakenly placed in `pane`**: `pane` is checked against the `herdr`/`tmux` pane format (at most 64 characters) before auditing, but because `herdr` pane identifiers allow alphanumeric and underscore characters within 64 characters, accidentally passing a token in `pane` can match the format and enter the audit log.
- **Per-shard tracking capacity (625 entries per shard)**: the in-memory rate-limit and `last_used_at` tables hold up to 10,000 entries across 16 shards (625 per shard). When a shard is full with 625 active tokens in the same minute (which requires roughly ten thousand simultaneously active tokens), newly seen tokens landing in that shard receive `429` until idle entries expire.
- **In-flight `send` during revocation or global disable**: revoking a token or disabling personal access tokens globally takes effect immediately for all new requests, but a `POST /api/v1/sessions/{id}/send` request that has already passed authentication and begun executing its remote SSH send sequence is not canceled mid-flight and may still complete.

## Scopes

| Scope | Allowed endpoints |
|---|---|
| `read` | `GET /api/v1/me`, `GET /api/v1/hosts`, `GET /api/v1/sessions`, `GET /api/v1/sessions/{id}/conversation` |
| `write` | Everything in `read`, plus `POST /api/v1/sessions/{id}/send` |

Calling a `write` endpoint with a `read` token returns HTTP `403` with error code `insufficient_scope`.

## Rate limiting

Each personal access token has an independent sliding-window rate limit of **120 requests per minute**. Exceeding the limit returns HTTP `429` with a `Retry-After` response header (seconds) and error code `rate_limited`.

## Endpoints

All responses are JSON (`Content-Type: application/json; charset=utf-8`).

### `GET /api/v1/me`

Scope: `read`

Returns the token owner's profile and metadata for the current token.

Response (`200 OK`):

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

Scope: `read`

Returns the token owner's saved SSH hosts.

Response (`200 OK`):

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

Scope: `read`

Returns the token owner's open sessions, including each pane's detected coding agent kind and live status (`working`, `blocked`, `idle`, `done`, `exited`, etc.).

Response (`200 OK`):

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

### `GET /api/v1/sessions/{id}/conversation?pane=<pane>`

Scope: `read`

Reads the structured conversation entries for the specified session and pane using the same log reader as the web conversation view, returning sanitized public entries without internal synchronization fields.

- `pane`: optional for `tmux` (defaults to the active pane); pass the `pane_id` from `GET /api/v1/sessions` for `herdr` or explicit `tmux` panes.

Response (`200 OK`):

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
        { "kind": "text", "text": "Run the unit tests and summarize failures." }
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
        { "kind": "text", "text": "All unit tests passed." }
      ]
    }
  ]
}
```

### `POST /api/v1/sessions/{id}/send`

Scope: `write`

Sends a message to the coding agent running in the given pane, reusing all validations and safety checks of the web conversation composer.

To avoid sending a message to the wrong agent or conversation if the pane changed between inspection and delivery, scripts should first read `GET /api/v1/sessions/{id}/conversation?pane=<pane>` and pass the returned opaque `target` string (or `conversation` ID) in the `send` body. If the pane's running agent process or conversation no longer matches, Corral refuses the send and returns HTTP `409` with error code `agent_changed`.

Request body:

```json
{
  "pane": "w1:p1",
  "text": "Please add a regression test for rate limiting.",
  "target": "t1_x9K2mP7qR4sT8vW1yZ3aB5cD6eF7gH8iJ9kL0mN1oP2"
}
```

- `pane` (required): valid `herdr` or `tmux` pane identifier (max 64 chars).
- `text` (required): non-empty UTF-8 message, max 100 KiB.
- `target` (optional, recommended): opaque target token returned by `GET /api/v1/sessions/{id}/conversation`.
- `conversation` (optional): expected agent conversation ID returned by `GET /api/v1/sessions/{id}/conversation`.

Response (`200 OK`):

```json
{
  "ok": true
}
```

## Error format and codes

Errors follow Corral's standard JSON error envelope:

```json
{
  "error": "insufficient_scope",
  "message": "this token does not have write scope"
}
```

| HTTP status | Error code | Meaning |
|---|---|---|
| `400` | `bad_request` | Malformed JSON body, unknown field, or invalid pane identifier |
| `400` | `text_invalid` | Message text is empty or contains disallowed characters |
| `400` | `text_too_long` | Message exceeds the composer length limit |
| `401` | `unauthorized` | Missing/invalid Bearer token, expired or revoked token, disabled/deleted user, or cookie-only request |
| `401` | `token_disabled` | Administrator has disabled personal access tokens globally |
| `403` | `insufficient_scope` | Token lacks `write` scope for a write endpoint |
| `403` | `password_change_required` | Account must change its initial/temporary password before using tokens |
| `403` | `mfa_required` | Administrator requires two-step sign-in (`require_totp`) and the account has not enabled it yet |
| `403` | `pane_not_in_session` | Requested `tmux` pane does not belong to this session |
| `404` | `not_found` | Session does not exist or belongs to another user |
| `409` | `agent_changed` | Agent process or conversation in the pane changed since `target` / `conversation` was read |
| `409` | `check_failed` | Could not verify the agent in the pane after brief retries, so nothing was sent |
| `409` | `unsupported` / `no_agent` / `agent_busy` / `waiting` | Session is not `herdr`/`tmux`, no active agent is in the pane, or the agent cannot accept a message right now |
| `413` | `too_large` | Request body exceeds the 1 MiB `/api/v1` limit |
| `429` | `rate_limited` | Token exceeded 120 requests/minute (see `Retry-After` header) |
| `502` | `host_error` | Remote host did not respond over SSH |

## `corralctl` CLI

`corralctl` is a zero-dependency Go binary built alongside `corral` (and included in release archives).

### Configuration and login

```sh
# Authenticate and save credentials to ~/.config/corral/cli.json (mode 0600)
corralctl login --url https://ssh.example.com --token crl_...

# Or supply credentials via environment variables
export CORRAL_URL=https://ssh.example.com
export CORRAL_TOKEN=crl_...
corralctl login
```

Global flags: `--json` (raw JSON output), `--url`, `--token`, `--config <path>`, `--insecure-http` (allow plaintext `http://` to non-loopback hosts). Precedence: CLI flags > `CORRAL_URL` / `CORRAL_TOKEN` > `~/.config/corral/cli.json`.

#### CLI transport and credential safeguards

- **Token bound to saved URL**: a token stored in `cli.json` is bound to its normalized saved server URL (`scheme + host + port + path`, with trailing `/` stripped). If you override `--url` or `CORRAL_URL` to a different server or path without also providing `--token` or `CORRAL_TOKEN`, `corralctl` exits with an error and sends no request.
- **HTTPS required for remote servers**: `corralctl` rejects `http://` URLs unless the host is loopback (`localhost`, `127.0.0.1`, or `::1`) or `--insecure-http` is explicitly passed.
- **No redirects followed**: `corralctl` never follows HTTP `3xx` redirects; if a server redirects to a different address, `corralctl` stops and reports that the target address changed so your token is never forwarded elsewhere.
- **Safe config file handling**: `cli.json` is written atomically via a random-named `0600` temporary file (in a `0700` directory). If an existing config file has permissions wider than `0600`, `corralctl` refuses to use it and tells you to run `chmod 600 <path>`.
- **Token redaction**: tokens are never registered as CLI flag defaults and are redacted from help and error output.

### Commands

```sh
corralctl hosts
corralctl sessions
corralctl sessions --json
corralctl read <session-id> [--pane <pane-id>]
corralctl read <session-id> --pane <pane-id> --json
corralctl send <session-id> --pane <pane-id> "Run the test suite"
printf 'Check git status\n' | corralctl send <session-id> --pane <pane-id> -
corralctl wait <session-id> --pane <pane-id> [--timeout 30m] [--interval 2s]
```

Recommended safe read-then-send pattern for scripts (prevents sending to a replaced agent or switched conversation; explicitly passing an empty `--expect ""` exits with an error):

```sh
target=$(corralctl read <session-id> --pane <pane-id> --json | jq -r '.target // empty')
if [ -z "$target" ]; then
  echo "no active agent target in pane" >&2
  exit 1
fi
corralctl send <session-id> --pane <pane-id> --expect "$target" "Run the test suite"
```

### `wait` exit codes

`corralctl wait` polls `GET /api/v1/sessions` until the target pane's agent status is no longer `working`:

| Exit code | Meaning |
|---|---|
| `0` | Agent finished (`idle` or `done`) |
| `1` | Request, authentication, or usage error |
| `2` | Agent is `blocked` (waiting for user input or approval) |
| `3` | Agent `exited` / `ended`, or session/pane disappeared |
| `124` | Timed out before the agent stopped working |
