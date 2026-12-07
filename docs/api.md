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
- Up to **20** active tokens are allowed per user.
- Tokens immediately stop working (`401`) if revoked, expired, the owning user is disabled or deleted, or an administrator disables **Allow personal access tokens** in **Admin → System Settings** (disabling the global switch blocks all tokens immediately without deleting them).
- Every `/api/v1` call is recorded in the audit log with `auth: "token"`, `token_id`, and `token_name` (never the plaintext token). `last_used_at` updates are throttled to at most once per minute per token.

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

Request body:

```json
{
  "pane": "w1:p1",
  "text": "Please add a regression test for rate limiting."
}
```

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
| `403` | `pane_not_in_session` | Requested `tmux` pane does not belong to this session |
| `404` | `not_found` | Session does not exist or belongs to another user |
| `409` | `unsupported` / `no_agent` / `agent_busy` / `waiting` | Session is not `herdr`/`tmux`, no active agent is in the pane, or the agent cannot accept a message right now |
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

Global flags: `--json` (raw JSON output), `--url`, `--token`, `--config <path>`. Precedence: CLI flags > `CORRAL_URL` / `CORRAL_TOKEN` > `~/.config/corral/cli.json`.

### Commands

```sh
corralctl hosts
corralctl sessions
corralctl sessions --json
corralctl read <session-id> [--pane <pane-id>]
corralctl send <session-id> --pane <pane-id> "Run the test suite"
printf 'Check git status\n' | corralctl send <session-id> --pane <pane-id> -
corralctl wait <session-id> --pane <pane-id> [--timeout 30m] [--interval 2s]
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
