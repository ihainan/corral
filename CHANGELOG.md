# Changelog

Notable changes to Corral. Versions follow [Semantic Versioning](https://semver.org);
before 1.0, a minor version may change configuration or behaviour (said here when it does).

## [Unreleased]

### Added

- Added `corral reset-password [--password-stdin] [--no-must-change] <username>` for local account recovery when an administrator is locked out (generates a one-time temporary password by default, revokes existing sessions and personal access tokens, clears DB failure lockouts, and writes a `user.cli_password_reset` audit entry), and updated the sign-in help text and operations guide to point administrators to it.
- Added `corral reset-vapid` to regenerate the Web Push VAPID keypair under the current `CORRAL_MASTER_KEY` (clearing stale browser push subscriptions) and `corral genkey -o <file>` to create a master key file exclusively (`0600`) without overwriting an existing key.
- Agents running in linked git worktrees (including worktrees created by `herdr`, Codex, or manual `git worktree add`, as well as subdirectories inside them) are now recognized asynchronously in the background by the gateway across both `herdr` and `tmux` agent summaries, batched per host (up to 32 uncached directories per read-only SSH exec) with 30-minute per-(user, host, directory) LRU caching, 1-minute transient error backoff, and no periodic polling; the resolved `worktree` metadata is attached to each agent row, displayed on the sidebar's second line ahead of in-page cache and `.claude/worktrees` path heuristics, and synced into the browser's worktree cache for reuse by the session card and worktree picker.

### Changed

- Hardened deployment configuration validation and onboarding guidance: `CORRAL_PUBLIC_URL` now rejects sub-paths (with a hint to use a dedicated subdomain), queries, fragments, and credentials and applies the same lowercase/IPv6/default-port origin normalization as `CORRAL_EXTRA_URLS`; `CORRAL_FORWARD_DOMAIN` now validates that the value is a bare ASCII DNS domain without wildcards, schemes, ports, paths, or IP addresses; missing `CORRAL_MASTER_KEY` errors now check for an existing `corral.db` and warn operators to restore the original key instead of running `corral genkey`; startup logs now warn when `CORRAL_PUBLIC_URL` uses `https://` without `CORRAL_TRUSTED_PROXIES`; and the `README`, deployment, operations, and configuration guides now guard key generation against overwriting, add `--stop-timeout 30` to the local trial, cover trial-to-Compose migration, Docker `corral backup` / `docker run` upgrades, Docker bridge proxy IPs, container loopback targets, and consistent `<version>` tagging.
- First-admin setup, invite registration, and forced password-change forms now include show/hide toggles (and password confirmation plus upfront username rules on setup/invite forms); `bad_origin` errors now mention `CORRAL_EXTRA_URLS`, expired setup-link errors explain that restarts invalidate earlier links, and loopback `target_forbidden` errors explain Docker container `127.0.0.1` behavior.
- Multi-question structured prompt cards (Claude Code `AskUserQuestion` and Codex `requestUserInput`) now guide users through unanswered questions instead of disabling the primary button without explanation: while another question remains unanswered, the primary button reads **Next: \<header\>** (wrapping around from the last tab back to earlier unanswered tabs) and jumps there on click before turning into **Submit answers** once all questions are answered; a responsive progress status beside the buttons names remaining questions (or confirms when all are answered), single-question multi-select cards show a **Select at least one** hint while nothing is checked, question tabs visually and accessibly distinguish answered from unanswered tabs (including screen-based `AskPanel`), the custom-answer inline action on question cards is renamed to **Use this** to avoid confusion with **Submit answers**, Codex MCP elicitation forms name missing or invalid fields beside a disabled **Allow** button, and OpenCode forms summarize invalid fields beside **Submit answers**.
- Approval and question cards inside the scrollable conversation dock (`.convo-dock-ask`) now pin their bottom action row (primary/cancel buttons and progress status) to the visible bottom edge with an opaque card background and top divider/shadow instead of fading it out under the bottom scroll mask, keeping buttons and remaining-question hints visible while scrolling on short screens across light, dark, and forced-colors modes.
- The web build (Docker image, CI, and release workflow) and the documented development requirement move from Node.js 22 to Node.js 24, the current long-term-support line; Dependabot no longer proposes odd-numbered Node releases, which never get long-term support.
- Unseen finished nested subagents (`done`, including unseen failures) now stay unfolded outside the idle fold until viewed (returning to the fold once they become `idle`), and collapsing a parent row still keeps working, unseen finished, waiting, current, and split subagents visible while hiding seen idle subagents and background tasks; collapsed parent row counts, status dots, and toggle labels now reflect only the hidden children and background tasks.
- Unseen finished agent turns ("Done, not seen") are no longer masked as "Working in the background" while background subagents or commands are still running: across the sidebar (grouping, smart sort, counts, and hover cards), agent tabs, command palette, and conversation header bar, unseen results keep `done` (or `failed`) priority with running background tasks shown as secondary info and only downgrade to background-running once viewed; completion push alerts also fire on turn end with a bilingual note listing still-running background tasks (while still suppressing rounds superseded by `bgMoved`).
- GitHub CI now splits `internal/web` Go tests and `-race` tests into 4 parallel shard jobs (`scripts/ci-web-shard.sh`) with remaining packages in separate jobs (`scripts/ci-go-rest.sh` and `make check-rest`), aggregated so the required status check names (`test`, `race`, `vulncheck`) remain unchanged.
- Background task probing for `herdr` hosts now slows to 3 minutes when no one is actively viewing the host, catches up within 1 second when a viewer returns or switches to the host, and shares a single probe across multiple `herdr` sessions on the same host.
- Composer send buttons now show explicit **Queue** / **Steer** labels while an agent is working (including compact labels on mobile viewports), unifying Claude Code queue copy around "after this step" while keeping Antigravity/Codex turn-level wording distinct.
- Notification settings now split **This device** subscription controls from **All devices and webhooks** account-level toggles, explain that push alerts pause while the conversation is open and visible on any device, soften test-push feedback to "handed off to the push service", and offer push onboarding on the Agents page (including iOS Add-to-Home-Screen guidance and `tmux` sessions).
- Unsent composer drafts are now persisted per conversation in user-scoped `localStorage` so drafts survive closing tabs or opening new tabs from notifications (still purged on sign-out/account switch, while sensitive sent command history remains tab-only in `sessionStorage`).
- Reconnect banner's gateway-disconnect action is renamed from **End session** to **Disconnect** (matching `DELETE /api/sessions/{id}`, which leaves remote `tmux`/`herdr` sessions running), pending/queued local card dismissal is renamed to **Hide** with clear copy that remote queues are unaffected, and Claude question cards label deny as **Decline to answer**.
- Codex session-wide approval buttons (`Allow for session`) now require a second tap to confirm and explain that similar requests will not ask again during the session.
- Touch KeyBar keyboard toggle no longer sends `Enter` on long-press, preventing accidental command submission when holding the keyboard icon.
- Voice dictation no longer cancels transcription on clicking the busy spinner (requiring confirmation on the bar's Cancel button instead) and warns before overwriting an unhandled interrupted recording, pending transcript, or retryable error audio.

### Fixed

- Unreadable Web Push VAPID private keys after a master-key mismatch no longer prevent the gateway from starting: Corral now starts with Web Push disabled (preserving the stored key in case the wrong key was configured by mistake), logs an explicit recovery message pointing to key restoration or `corral reset-vapid`, and keeps webhooks and the rest of the gateway operational.
- Signing in with a password after being redirected from a forwarded-port link (`/fwd/{id}?return=...`) now performs a full-page navigation back to `/fwd/{id}` (including after password-change or two-step gates) instead of falling through the SPA router to the home page.
- Terminal sessions that fail repeated initial WebSocket handshakes while regular HTTP requests succeed now display an inline alert suggesting reverse-proxy WebSocket `Upgrade` / `Connection` configuration with a link to the deployment guide and a Retry action.
- Non-JSON HTTP `413` responses from a reverse proxy during file uploads or API calls are now reported as a reverse-proxy upload limit error (suggesting `client_max_body_size`) instead of a generic server error.
- Claude Code approvals answered from a card: a long command, file path, URL, search query, or question that Claude Code wraps inside its own prompt box is no longer refused as not matching what the agent asked (`409 prompt_content_mismatch`). The check now redraws the pending call's value with Claude Code's own wrapping rules and compares it with the box row by row, so every row must be exactly what Claude Code would draw: breaks at a space or inside a long word, Chinese text and emoji at their real widths, tabs drawn as spaces to the next multiple of 8 columns, runs of spaces split across two rows, blank lines inside a command, a long path cut to "…tail" on a short screen or on Claude Code before 2.1.340, and a file outside the working directory shown as `../…`. Every variant was captured from real Claude Code 2.1.334 to 2.1.345 screens at phone, tablet, and desktop widths and is kept as a regression test; a value that differs from the pending call by a single character is still refused. Limits: a path cut to "…tail" is checked on its visible tail only, and two spaces at a wrap point draw the same as one on Claude Code before 2.1.340; a prompt drawn some other way is refused and can still be answered in the terminal. The check runs in `corrald` too, so hosts need the updated `corrald`.
- Claude Code approvals answered from a card, checks tightened after review: a wrapped value must be the whole block it is drawn in (not the first rows of a longer path, or a URL in the prompt text below the `url:` field); the version of Claude Code that drew the prompt picks the wrapping rule; a value containing characters whose width differs between terminals (flags, emoji joined with zero-width joiners, skin tones, zero-width characters) is only accepted when it fits on one row; a prompt whose top scrolled off must agree with its "↑ N more lines" count; a path cut to "…tail" must fill its row; `Read(…)` is unwrapped only for Read, and a search query is compared space for space. A file prompt is bound to the path in its box: the file name in the question ("Do you want to create notes.md?") no longer stands in for it, one row of a wrapped path is not a path of its own, and a line of the file's contents shown below the path is not the path either (a Write or Edit prompt draws its path above the box, only Read draws it inside, and when a Write or Edit path has scrolled off only the box's contents are checked). For a question (AskUserQuestion), the question is redrawn at the screen's width and must match row by row ("Is it a part?" no longer matches "Is it apart?", a space dropped at a row break no longer matches either way, a question with a line break no longer matches one drawn on a single row, and a question cut with "…" must fill its row), each choice's label and description must be exactly its own rows, a choice of the agent's named like "Type something else" or "Chat about this" is kept, even as the last choice or with a description, and the Review page must list exactly the call's questions, in order (an answer that wraps onto a second row, even one starting with "- ", is not counted as another question). A URL must be the box's first field, and a row of it that starts with a word and a colon is more of the URL; for a command such a row is compared like any other. A command box whose visible top is a blank row is accepted again, with that blank row always compared as part of the command. The approval card's prompt box also recognizes key hints with multi-word keys (`Tab/Arrow keys to navigate`, `ctrl+x r to …`), no longer drops a command line that looks like Claude Code's input box, no longer takes a status line under a whole footer for a wrapped footer, and measures emoji sequences at two columns (a joiner followed by an accent joins nothing). Prompts drawn some other way are refused and can still be answered in the terminal; hosts need the updated `corrald`.
- Approval card: the screen box now shows only the prompt, whole, as the terminal draws it, without the chat history above it or Claude Code's input box and status bar below it, and without re-wrapping it to the card's width. The prompt ends at its key-hint line and starts at the rule drawn across the screen, so text inside a command or an option that looks like a hint, a rule, or a "❯" does not cut it short. The text shrinks to fit the widest line, down to 10px, and scrolls sideways beyond that.
- Agents page: the agent pane, a split pane, and the agent list no longer slide up under the tab bar and stay there (hiding, for example, the side panel's tabs and the Files panel's path and tools above the filter box). These boxes now clip their overflow instead of hiding it, so the browser can no longer scroll them when focus lands past their edge.
- OpenCode 2.5+ on plain `tmux` hosts: a command waiting for your approval now shows as "Waiting for approval" instead of "Running", a question it asks now appears in the thread with its options, and the live terminal opens in the card so you can answer there. A long-running command with OpenCode's input box still on screen keeps showing as running; OpenCode 1.x and 2.2.x behave as before.
- Plain `tmux` hosts, every agent: after you answer a question or approval, the sidebar and the composer leave "waiting for you" within about a second, instead of up to five seconds later; a message sent in that gap is no longer refused with "answer its question first". The same holds the other way, when an agent starts waiting.
- Scripts the gateway runs on hosts (reading a pane, sending input, suggestions, alerts, rewind, fork) now install their cleanup traps before creating temporary files, so a session that ends at that moment no longer leaves temporary files behind on the host.
- Claude Code context compaction on its own (idle auto-compaction or a manual `/compact`) no longer sends a completion alert or marks the agent "Done, not seen"; the agent stays idle. The check is fail-safe: a round is silenced only when every log row after the previous turn is a known compaction row, so any reply, image, queued message, or unrecognized row keeps the alert. One compaction never silences two rounds, auto-compaction inside a turn with a real reply still alerts once at turn end, and a failed compaction is reported as an error ("Stopped on an error: compacting the context failed"). This applies to both `herdr` and `tmux`, and to the sidebar state even when push alerts are turned off.
- Host helper (`corrald`) installs: starting an install just as a terminal connects to the same host no longer has the install marked failed as "disconnected" and the host turned off. The gateway took the new install, which it had started itself a moment earlier, for one left over from an earlier crash; it now leaves its own running installs alone, and a connection still being handled when the helper manager shuts down no longer changes anything.
- Jumping from a `tmux` agent to the terminal now passes `?pane=` and focuses the agent's window and pane via `POST /api/sessions/{id}/tmux/focus-pane`, and both `herdr` and `tmux` pane focus failures now show a toast instead of failing silently.
- Multi-question structured cards (Claude Code and Codex) now live-sync edits made to custom answers back into question drafts so tab switching or submitting never sends stale text.
- Broadcasting and sending diff review comments to a busy Codex agent now pass the queue flag (`queue: true`) so they queue after the current turn as reported instead of steering mid-turn; pressing Enter on multiple unqueued Codex messages now states how many messages will be sent together.
- Failed push-notification quick-approval actions (`POST /api/alerts/answer`) now pass the error reason (`?answer_err=...`, distinguishing `session_reconnecting` and `session_ended`) to the opened page and display it as a toast.
- Sending messages while a host session is reconnecting is now blocked in the composer with a reconnecting message and returns HTTP `409 session_reconnecting` from the backend instead of reporting "The session has ended"; Agents view also distinguishes reconnecting/restoring sessions from confirmed ended agents after 15 seconds, shows an ended notice with a Back-to-list button on mobile, shows "Failed to load agents" with a Retry button on initial load failure, and preserves cached timestamps on offline banners instead of rendering `—`.
- Approval cards are checked against prompt screens captured from Claude Code 2.1.346 as well (125 prompts across five window sizes, all matching).

## [0.4.1] - 2026-12-09

### Fixed

- Answers an agent gives after being woken up inside a finished turn (by a background task notification, a subagent or peer hand-back, or a monitor event) are no longer collapsed into the turn's step fold, where they looked as if earlier replies had disappeared. A finished turn now folds each stretch of work separately, and a fold that hides text says so (for example "1 command, 1 note").

### Documentation

- The README opens with a multi-device screenshot (desktop, iPad, phone) and adds a Screenshots section.

## [0.4.0] - 2026-12-09

### Highlights

- **Answer agents from structured cards.** Claude Code (including its subagents and plan confirmations), Codex and OpenCode approvals and questions arrive as cards with the agent's own choices, verified against the live prompt before any key is sent; anything that cannot be verified falls back to the terminal instead of guessing.
- **Sessions survive sleep and network drops.** The gateway reconnects dropped `tmux` and `herdr` sessions on its own after a laptop sleeps, the network blips or SSH keepalives time out.
- **Review and steer several agents at once.** Comment on individual lines in the Changes view and send one message to several selected agents from the Agents list.
- **Personal access tokens** for scripts and the CLI, with read/write scopes and expiry.
- **Fuller `tmux` support.** Custom sockets per host, nearly any session name, and a searchable picker that lists every session.
- **Safer host helper updates.** `corrald` applies low-risk updates automatically and asks before anything that widens what it can read or reach.
- **Security hardening** across request limits, login rate limiting, token revocation, approval bounds and on-host scripts. See Fixed below.

### Upgrade notes

- **Database migrations are one-way.** Migrations `0047` (`corrald` scope auto-extension history and notification deduplication) and `0048` (personal access tokens) advance the SQLite schema; downgrading to a previous gateway binary after upgrading fails with `database too new`. Rolling back requires restoring the pre-upgrade database backup (see [Operations](docs/operations.md)).

### Added
- Added line-level review comments in the Changes view (dialog and session dock): click a line number on desktop—or tap a diff line then tap **Comment** on phone and tablet—to add, edit, or delete comments on added, deleted (`path:line (removed line)` using old-file line numbers), and context lines; comments persist in browser storage scoped by session, pane, and comparison base (`work`/`base`) with an in-memory fallback when `localStorage` is unavailable, stay preserved and flagged as changed if a refreshed diff alters the line while quoting the original code, and send via an editable preview reusing the composer's shared `POST /api/sessions/{id}/conversation/send` path (with identical text expansion, 100 KiB limit, busy queueing, and failure put-back) before clearing on confirmed send.
- Added multi-agent broadcast from the Agents list toolbar (sidebar, switcher, and phone list): select multiple eligible agent conversations and send one message sequentially through the shared per-session `POST /api/sessions/{id}/conversation/send` path with no new backend endpoints; offline, reconnecting, read-only, waiting-for-answer, terminal-dialog, terminal-draft, or input-hidden agents are disabled with explicit reasons during selection, and delivery results report Sent, Queued, or Rejected (with refusal reason) for every target.
- Added `make lint` (`staticcheck` `v0.8.2`) to `Makefile`, `make check`, and a dedicated `lint` CI job, and resolved all existing `staticcheck` findings.
- Added structured permission and question form cards for OpenCode 2.x on hosts whose `corrald` advertises `permission_opencode` (with manifest items `reads:opencode-service`, `reads:env:XDG_STATE_HOME`, and `egress:opencode-local` requiring user consent): while a service-backed OpenCode agent known to Corral runs on the host, `corrald` reads `~/.local/state/opencode/service.json` (verified within the OpenCode state directory after symlink resolution and strictly loopback-only HTTP `2.x`), maintains one `/api/event` stream per user service, re-lists pending items on (re)connect via `/api/session/{sid}/permission` and `/api/session/{sid}/form`, and mirrors pending requests into the shared external permission registry bound to each connection generation. The gateway verifies pane and session ownership (including live `tmux` pane checks) across read, submit, and release paths, routes permission replies (`once` / `always` / `reject` with optional note) and validated form replies/cancellations (`string`, `number`, `integer`, `boolean`, `multiselect` with options/custom; `external` fields offer **Handle in terminal** / **在终端处理**) through `POST /api/sessions/{id}/conversation/permission` and `POST /api/sessions/{id}/conversation/permission/release`, suppresses screen cards while pending, dismisses cards when answered elsewhere, and audits decisions as `session.permission_answer` without content. `--standalone` sessions, 1.x servers, and disconnected bridges fall back to the screen-based card path; known limitations are listed in `docs/operations.md`.
- Added structured approval and question cards for Codex via its per-user app-server daemon on hosts whose `corrald` advertises `codex_app_server` (declaring `reads:codex-app-server` and `egress:codex-app-server` in the host manifest so consent is requested on update; no user config files are modified, and Corral's Codex launches keep daemon mode enabled). Only while a Corral-known Codex conversation runs, `corrald` connects over WebSocket to `~/.codex/app-server-control/app-server-control.sock` (or `$CODEX_HOME`), probes capabilities (`codex-cli >= 0.164`), resumes watched threads (`thread/resume`) to replay pending requests, routes command approvals (cwd, command, reason), file-change approvals (files and diffs), 1–3 user questions (`requestUserInput`), runtime permissions, and simple MCP elicitation forms (complex forms offer **Handle in terminal**) through the shared structured permission pipeline with signed launch tokens and `session.permission_answer` auditing (`agent: "codex"`), drops cards on `serverRequest/resolved`, and calls `thread/unsubscribe` when done. Embedded-mode launches (`--no-daemon`, `--profile`, `--strict-config`, non-`features.*` `-c` overrides), `"Implement this plan?"`, human-only `HumanCommand` approvals, older Codex versions, and protocol errors fall back automatically to the terminal screen path. Known limitations are listed in `docs/operations.md`.
- Added personal access tokens (`0048_personal_access_tokens.sql`, `crl_` + 32-byte random base62 stored as SHA-256 with 8-character display prefix, `read`/`write` scopes, 30/90/365-day or never expiration, up to 20 active tokens per user, 1-minute `last_used_at` write throttling), user management under **Settings → Account & Security → Access tokens** (`/api/me/tokens`), administrator global kill-switch (`personal_access_tokens` in **Admin → System Settings**) and token overview/revocation (`/api/admin/tokens`), Bearer-only `/api/v1` endpoints (`GET /api/v1/me`, `GET /api/v1/hosts`, `GET /api/v1/sessions`, `GET /api/v1/sessions/{id}/conversation`, `POST /api/v1/sessions/{id}/send`) with independent 120 req/min per-token rate limiting and token-tagged audit logs, and the zero-dependency `corralctl` CLI (`login`, `hosts`, `sessions`, `read`, `send`, `wait`) included in build and release targets (see [docs/api.md](docs/api.md)).
- Added structured plan confirmation (`ExitPlanMode`) cards for main-agent Claude Code sessions on hosts using the `permission_hook` pipeline: `corrald hook permission-request`, the permission registry, and the gateway now register main-agent `ExitPlanMode` requests with the Markdown plan (showing the head with a terminal notice when a plan exceeds the 256 KiB hook payload cap while restoring the full unmodified `updatedInput` on approval), render the plan with the conversation's collapsible Markdown renderer, offer mode-aware approval options matching Claude Code's terminal dialog (`acceptEdits`, `default`, `auto`, or `bypassPermissions` via session-scoped `setMode` `updatedPermissions` plus `updatedInput`) alongside **Keep planning** (`deny` with optional feedback message) and **Move to terminal**, and audit choices under `session.permission_answer` with `tool: "ExitPlanMode"` and `choice` without logging plan or feedback text. Known limitations are listed in docs/operations.md.
- Added structured approval and question cards for Claude Code subagents on hosts whose `corrald` advertises `permission_hook_subagent`: `corrald hook permission-request` accepts `--subagent-hold <seconds>` (configurable per user under **Settings → Chat & Agents → Wait for subagent approvals on web**, default `30` s, `0` disables holding, max `600` s; applies to agents started after the change), holds subagent requests (those with a non-empty `agent_id`, while `agent_type`-only main `--agent` runs remain main-agent requests) without polling sidechain transcripts, and shows one attributed card per pending subagent request (ordered by arrival) in the parent conversation and in the subagent's thread when open, with a countdown and a **Move to terminal** button (`POST /api/sessions/{id}/conversation/permission/release`, audited as `session.permission_to_terminal`; subagent answers include `subagent: true` and `agent_type` in `session.permission_answer`). Registering a subagent request also sends the usual waiting Web Push / webhook notification (with quick-reply Allow/Deny actions wired to structured decisions when details are shown verbatim) while held; on timeout or release, screen-card suppression ends and Claude Code's terminal dialog + screen card take over. Known limitation: while a subagent request waits on the web, the terminal shows no prompt for it until the wait ends or **Move to terminal** is pressed.
- Added a structured approval channel for Claude Code started from Corral on hosts whose `corrald` advertises `permission_hook`: a `PermissionRequest` hook (`corrald hook permission-request`) is passed inline in `--settings` at launch (no settings or config files are written), and the main agent's `AskUserQuestion` questions and tool approvals reach the conversation as structured cards that show every field being approved. Answers go back through the hook; the terminal dialog stays and the first answer wins, and an answer given in the terminal releases the hook. Each launch carries a signed token, so a request is shown only to its owner and answered only from a Corral session attached to the agent's own tmux session or herdr pane, including after a gateway restart. Decisions are audited as `session.permission_answer` without content. Subagent prompts, `ExitPlanMode`, sessions started outside Corral and hosts without the updated `corrald` keep the screen-based cards; update `corrald` from the host page to use it. Known limitations are listed in docs/operations.md.
- Added in-memory answer-card refusal evidence recording (up to 200 entries, 24-hour retention, storing only the prompt region and structured parse summary) exposed to administrators via `GET /api/admin/reply-refusals` and the **Audit log → Answer card refusals** tab, plus per-reason `reply.refused` counts in `GET /api/admin/perf`.
- Added continuous gateway-side per-host reconnection for dropped `tmux` and `herdr` sessions after host sleep, network outages, or SSH keepalive timeouts (`keepalive@openssh.com` tightened to 15s interval / 10s timeout / 3 misses so dead connections are detected within 55s). Sessions sharing a `(user, host)` reuse one backoff loop (`2s`, `5s`, `10s`, `30s`, then `60s` with jitter) up to `CORRAL_RECONNECT_WINDOW` (default `12h`, `0` disables), skip auto-reconnect when a `tmux` session never bound its remote identity (`identity_unbound`), stop immediately with an explicit reason on auth failure, host key mismatch, target or jump host configuration change (`host_changed`, re-checked via `ConnVersion`), missing/mismatched remote session identity (`tmux` `#{session_id}` / `herdr` socket and session dir, with identity-bound attach that never creates a replacement session), last-login sign-out (`no_login`, synchronized with connection installation), deadline expiry (`window_exceeded`, enforced before installing in-flight attempts), or user closure; isolate terminal input strictly per SSH connection generation (never replaying across reconnects and showing a standalone dismissible notice of unsent input on both desktop and mobile), push live `reconnecting` state to terminal, agent conversation, and administrator session views (where ending a `reconnecting` `tmux`/`herdr` session reports `local_closed` / `remote_stopped: false` because the remote session keeps running), keep affected agents visible in the Agents list as **Reconnecting**, and audit `session.reconnect` only after stable operation (recording `session.reconnect_failed` on delayed exits).
- Hosts can name a custom `tmux` socket (**Edit host → Advanced → tmux socket**): a socket name (`-L`) or an absolute path (`-S`, up to 100 bytes, no control characters, `\`, or `,`). Every `tmux` operation for that host uses it, including the open picker, per-pane watching, conversations, `corrald` and restart restoration.
- `tmux` sessions with any name up to 256 UTF-8 bytes without control characters (spaces, `$`, `%`, `-`-prefixed and non-ASCII names) can be listed, opened, renamed and restored. Corral addresses sessions by `#{session_id}`, rejects `#` and trailing `;` when creating or renaming sessions, and normalizes `.` and `:` to `_` before sending to `tmux` (with a live preview hint in the UI).
- The host open picker lists every `tmux` session instead of the first 100, with a search box and **Show more** (100 per page).

### Changed
- When a request fails the same-origin check (`403 bad_origin`), the web UI now explains that the current browser address does not match `CORRAL_PUBLIC_URL` and how to fix it, the gateway logs a rate-limited warning with the mismatched `origin` and configured `public_url`, and the README and configuration docs explain how to set `CORRAL_PUBLIC_URL` for local trials.
- Unified terminal screen decorative-line recognition across the web app (`web/src/terminal/screenDecor.ts`), Go parsers (`internal/convo/screen_decor.go`, `ask_bounds.go`, `prompt_semantic.go`, `menu_enter.go`, `internal/web/convo_panel.go`, `notify_text.go`, `internal/corrald/agent/screen_helpers.go`), and POSIX `steadyAwk` under a "lenient on decoration, strict on content" policy—including consistent rejection of screens containing duplicate cursor-marked numbered menus, full command preservation for Bash/tool approval heredocs containing horizontal rules or `"Bash command"` lines, Claude Code status/mode footer skipping, 3-line wrapped key-hint joining, and `U+00A0` non-breaking space handling in scroll hints—backed by a 155-case shared fixture suite (`testdata/screens/` + deterministic width/border/wrapping/gutter/scroll/3-line-hint variant generator in `testdata/screens/generated/`), cross-implementation consistency tests, and hardened `screen_fallback` diagnostic telemetry (`POST /api/telemetry/screen-fallback`, folding all letters/ideographs to `A`, digits to `9`, and non-UI punctuation to `#`, enforcing fixed server-side `agent`/`rule` whitelists coerced to `other` before 1,024-entry 10-minute deduplication, and per-user rate limiting).
- Dependencies: golang.org/x/crypto 0.59.0, modernc.org/sqlite 1.64.0; CI actions checkout 7, setup-go 7, setup-python 7, upload-artifact 7.
- Dependencies: go-jose 4.1.4 → 4.1.9 (fixes GHSA-r39w-98wm-9pp6, GHSA-27pc-rm86-68pq, GHSA-p9j4-2j95-j4rv, GHSA-v6h2-qj3f-2h6v, GHSA-c67m-wr4h-2ccg; used by SSO sign-in), golang.org/x/sys 0.50.0, pkg/sftp 1.13.13, Alpine 3.24 base image, vite 8.3.8, @vitejs/plugin-react 6.3.0, highlight.js 11.12.0, uqr 0.1.3, actions/setup-node 7.2.0.
- The helper daemon's update confirmation names the host and asks for its new permissions in plain words instead of leading with the version string; a read without a label of its own reads "Reads: …", never a raw id, and a test fails when a manifest item has no zh/en label. Alert buttons no longer break a label over two lines: two that do not fit side by side stack.
- The helper daemon's release notes are now kept per release date and list what changed since 11-28 (structured approvals, subagent approvals, automatic low-risk updates, answer-card checks, tmux sockets, Devin and Pi support, notifications without a browser); a build shows the newest notes dated on or before it. Previously every build showed the same first notes. A test now fails when helper daemon code changes without a newer entry.
- Buttons on the host page's **Capabilities & tools** tab, the host diagnostics page and the subagent wait bar now use the settings pages' size with a mouse (page button height, 13px text); the 44px touch target applies on touch screens only.
- Claude Code `!` shell commands (`<bash-input>`) now render as a distinct right-aligned terminal command card pairing the command (`$` prompt, copy command) and its output below a hairline divider (stdout, danger-tinted stderr with label, muted **No output** for empty output or `(Bash completed with no output)`, muted **Running…** while running or pending, copy output, and last-12-lines collapse/expand with preserved truncation notices); other agents are unchanged.
- `corrald` updates now classify manifest scope additions by risk: low-risk read additions (`agent-logs:<agent>`, `pane-screen:<kind>`, and non-secret `env:<NAME>` variables excluding names containing `TOKEN`, `KEY`, `SECRET`, `PASS`, `PRIVATE`, `CERT`, `AUTH`, `CREDENTIAL`, `COOKIE`, or `SESSION_ID`) update automatically, advance the host's stored `manifest_json`, record a system `corrald.scope_auto_extended` audit entry, list the auto-added read items with dates in the host page's helper section, and inform users via a dismissible app-wide banner and one Web Push/webhook notification per update. High-risk scope expansions continue to require explicit user confirmation, now surfaced in a responsive app-wide top banner across every page (with per-device/version dismissal and role-gated consent controls) and one Web Push/webhook notification per host and target version.
- Answer cards for Claude Code questions (single-question, multi-tab, multi-select, Review page) and tool permission prompts now verify prompt identity by combining the pending `tool_use` instance ID from the session JSONL log with a shared semantic prompt fingerprint (`sem:` gate negotiated via `corrald` capability `reply_semantic_gate`), so live status bars, timers, background tasks, tips, and unknown footer lines no longer trigger false `screen_changed` refusals. Hosts without `corrald` or running older `corrald` binaries keep the existing `reply:` / `replycd:` path unchanged.
- Step-by-step closed-loop verification on `sem:` key sequences confirms every arrow, tab, and checkbox transition against the live prompt state and pending `tool_use` instance before pressing Enter, allows at most one automatic retry only when zero keys were sent and both instance and semantics are unchanged, and halts with `partial_sent` without replaying if keys were already sent.
- Answer card refusals now show specific bilingual explanations (already answered or new prompt, pane busy, unverifiable/unreadable prompt with an **Answer in terminal** action, or partial keys sent with step details).
- The `tmux` shortcut panel re-reads the session's prefix key when it opens or the terminal regains focus (at most every 30 seconds) and keeps the last value if the read fails.

### Fixed
- Fixed `herdr` sessions briefly appearing disconnected when panes are opened or closed: when the watcher rebuilds its event subscription after a pane-set change, it now waits briefly (up to 2 seconds) for closing watch-channel slots to finish tearing down instead of immediately reporting a lost connection.
- Requests that send a request body too slowly are now cut off after 30 seconds and their connections closed so stalled clients cannot tie up gateway connections and handler goroutines across rate-limit windows: the read deadline is armed at the outermost `Server.Handler` layer for every request carrying a body (including `GET`/`HEAD` with a body, missing-`Origin` rejections, `404`/`405` responses, unauthenticated `/upload` and `/api/speech/transcribe` requests, and rejected forwarded-port subdomain requests) and cleared immediately once the body finishes reading (so long-running handlers are not cancelled); WebSocket upgrades remain exempt, while accepted file uploads (`/upload`), speech transcription (`/api/speech/transcribe`), and proxied forwarded-port requests explicitly take ownership of the connection deadline once their auth and validation checks pass.
- Terminal composer now asks for explicit confirmation before sending or inserting multiline text whenever embedded newlines may be submitted line by line: plain sessions check live `bracketedPasteMode`, while `tmux` and `herdr` persistent sessions ignore the multiplexer's outer `bracketedPasteMode` and rely on fresh gateway foreground metadata (`pane_current_command` / `focused_cmd` and `focused_agent`), skipping confirmation only for known interactive shells (`bash`, `zsh`, `fish`) and recognized agent CLIs (`Claude Code`, `Codex`, `OpenCode`, `Antigravity/agy`, `Devin`, `pi`) and prompting for any other program or missing/stale metadata.
- New Devin sessions created with an initial prompt no longer pass the prompt on the remote CLI command line (which exposed it in `/proc/<pid>/cmdline`); instead, the gateway starts `devin` without prompt arguments and delivers the initial prompt after startup via gated bracketed pane paste over stdin, falling back to the composer draft if delivery cannot be verified (`prompt_sent: false`).
- Browser reconnect input queuing now binds queued input to the active foreground pane (`herdr` session/pane or `tmux` server/socket/session/pane) in addition to output offset and SSH connection generation; the gateway drains pending output and pane metadata before sending `live`, advertises `pane_target` to owners (never watchers), and validates pane-bound `queued_input` frames server-side—discarding stale-pane input with an explicit `pane_changed` unsent-input notice instead of sending bytes into a different pane.
- On-host Claude and Antigravity quota scripts (`quotaRefreshCommand`, `agyQuotaCommand`, and `agyQuotaClearMarkerCommand`) now verify `$HOME`, `~/.cache`, `~/.cache/corral`, and throttle marker files are non-symlinks owned by the current user before touching or removing them, create Antigravity output files via `mktemp` under `umask 077` instead of PID-predictable names, and stay compatible with both `dash` and `busybox sh`.
- Hardened `corrald` installation, updates, host isolation, lock handling, OpenCode bridging, and gateway approval bounds: staged binaries now re-verify SHA-256 on the opened file descriptor before `selftest`/`install` execution and inside `corrald install --sha256` before atomic rename, cleaning up fresh-install `stage-<op>` directories safely via SFTP on checksum mismatch; distribution `manifest.json` binds per-architecture binary SHA-256 digests (`corrald manifest --bind-dir`) and blocks auto-update as high-risk when unbound or mismatched; cold-start scope verification always compares the candidate binary's manifest against each host's consented permission record rather than skipping by observed release; `corrald` writes a non-shared local runtime instance token and reports kernel `boot_id` and `hostname` in `daemon.hello` so cloned hosts sharing an NFS home directory stay isolated; shared-connection reconnects re-verify every attached host record over its own SSH connection and detach mismatches; first-time peer adoption requires a live verified instance match (never inheriting consent for a distinct or stopped host); lifecycle state updates (`failed_releases`, uninstall resets, crash windows) are scoped strictly to verified instance host IDs rather than `(fingerprint, username)`; pane send locks (`pane_lock.go` and `convoGated`) open non-blockingly without hanging on readerless FIFOs and `AcquireLock` verifies lock-file UID ownership; OpenCode bridge binds `service*.json` target PIDs to tracked `opencode` processes and probes `/api/info` without credentials before sending Basic Auth; gateway pending approvals enforce a `2 MiB` per-host payload byte cap (and strip raw payloads from overflow tracking); event-queue overflows coalesce overlapping `permission.list` syncs into at most one follow-up sync per connection; and `docs/hosts.md` / `docs/zh-CN/hosts.md` now list `PASS`, `PRIVATE`, and `CERT` alongside the other secret environment variable tokens.
- Disabling an account now permanently revokes all of that user's personal access tokens in the same transaction that clears browser sessions, so re-enabling the account never restores old tokens (`401`); personal access token creation also verifies inside the insert transaction that the account is enabled and the initiating login session is still valid, preventing concurrent disable-vs-issuance races.
- Login rate-limit and lockout tables now enforce hard memory caps (`50,000` per-IP, `50,000` per `(username, IP)`, `20,000` per-username global history) with amortized expiration cleanup and `64` fixed source/username-hashed overflow shards that separate overload throttling (`429 rate_limited`) from per-account failure lockout (`429 locked`) and keep shard assignment stable until the shard's window expires (freeing a primary table slot never unlocks an active overflow shard early); lockout checking and attempt reservation are now atomic before password verification, and MFA pre-check rejections no longer consume challenge attempts before code verification starts.
- Claude Code screen fallback approval replies now independently resolve pending `tool_use` calls in the session JSONL log, restore terminal soft-wrapped lines while preserving internal spaces (including inside quotes and multi-space filenames) and real newlines byte-for-byte, reassemble wrapped/truncated review questions, and verify both tool type and input on semantic and non-`corrald` fallback paths (`409 prompt_content_mismatch` on mismatch, `409 cannot_verify` when unverifiable); free-text replies carrying `instance_id` now also run through semantic instance verification before pasting and submitting.
- Screen fallback replies carrying `instance_id` now fail closed (`409 cannot_verify`) when semantic verification is unavailable (`corrald` disconnected or screen cache evicted) instead of falling back to digest-only verification; released subagent records are invalidated across both live events and `permission.list` reconnect sync (ordered by request timestamp), when bypassed by capacity/size limits, or when the pane leaves waiting; and `herdr` push quick-reply tokens verify live snapshot `Agents` bindings (`terminal_id` / `state_change_seq`, failing closed if bound fields are missing) and use Claude instance IDs or a wait-only round counter so late `AgentSession` metadata backfills no longer break valid push tokens with `410`.
- Oversized Codex file-change approvals whose diffs exceed the wire cap now set `diff_omitted` and `original_bytes`, display a prominent warning with a **View in terminal** button, filter out `allow` / `allow_session` buttons on the card, and reject positive decisions on the backend decision API; Codex file-change paths and move destinations are no longer trimmed and quote leading/trailing whitespace visibly.
- Push notifications for file-modifying tools (`Write`, `Edit`, `MultiEdit`, `NotebookEdit`, `codex.file_change`, etc.) now judge completeness strictly from dedicated unclipped, unmasked rendered content/diff fields (never substring matching against tool names or file paths) before attaching **Allow** quick-reply buttons; clarified `docs/hosts.md` to reflect that structured hook approvals support push quick-reply buttons in `tmux` as well as `herdr`.
- The gateway now enforces independent per-host and per-session pending approval caps with bounded per-request overflow-release state (deduplicating concurrent live/sync events and retrying transient `PermissionRelease` failures), expires and bounds `deletedHosts` tombstones (`1h` TTL, max `4,096`), invalidates expired `waitAlerts` button tokens without dropping `sent` replacement records or cancelling active waits (with a `4,096` fallback cap that evicts only ended-session entries), and cleans up session-less subagent alerts on host disconnect.
- Claude Code's **Review your answers** page fell back to the terminal view when the session name was shown in the input box's bottom border (a titled rule such as `──── my-session ─`). The screen parsers in the web app, the gateway and `corrald` now treat a titled rule with dashes on both ends as decoration, with tests for Chinese and English titles and thick borders. The inline fallback terminal no longer leaves a dark strip on the right (it reclaims the scrollbar gutter on every device; the main terminal keeps it with a mouse, where the scrollbar would cover the last column) or blank rows at the top.
- Organization-default thinking translation (`aux_llm_thought_default_enabled`) now requires informed user confirmation before forwarding any thinking text for users who have never saved personal preferences: the conversation UI shows the active auxiliary model/host with **Start translating**, **No thanks** (saved as personal opt-out), and **Don't ask again**, and `POST /api/translate/thoughts` rejects unconfirmed org-default requests with HTTP `409 translate_consent_required` unless `confirm_default: true` is sent.
- Scoped the thinking-translation default-notice dismissal key (`corral.thought_translate_default_notice_dismissed`) per signed-in user in browser storage, cleared it on sign-out, and reset its in-memory state on authentication changes.
- Multi-agent broadcast now pins each selected target's concrete agent identity (`pane`, `pid`, `start`, `session`, `agent`, `terminal_id`) at confirmation time and verifies and sends that pinned identity; targets whose agent changed before delivery are skipped without sending and reported as **Skipped: agent changed** (and excluded from **Retry rejected**).
- Receiving `409 session_list_changed` without a refreshed `choose` list no longer auto-retries `POST /api/sessions` with an empty selection (which could open an unconfirmed plain shell); it opens the session picker with stale entries cleared so the user confirms what to open next.
- `AppLink` and Markdown link rendering now render policy-rejected links (such as URLs containing control characters or unsafe schemes) as plain text without `<a href>`, and emit the canonical normalized href for accepted links.
- Terminal WebSocket message handling now ignores non-JSON frames, unknown message types, and unknown `state` values without throwing or ending the session, and displays a generic unsent-input notice for unknown `input_rejected` reasons without claiming a host disconnect or closing the session.
- Messages to Devin (and Antigravity, OpenCode) in herdr were refused as "its input is not seen": a full-screen program has no scrollback, and herdr answers a "recent" read of it with nothing. Corral now reads its screen when the tail comes back blank.
- Replacing a host's `corrald` with the gateway's version (`POST /api/hosts/{id}/corrald/update` with `replace: true`) now runs `corrald install --replace` so `~/.local/lib/corral/corrald`, `install.json`, and `README.txt` switch to the installed version even when its release number is lower than the previously installed build, preventing host restarts or cold starts from reverting to the replaced version (and failing explicitly with `unsupported_replace` if the gateway's bundled `corrald` binary predates `--replace`).
- Held Claude Code subagent permission requests moved to the terminal (via **Move to terminal** or hold timeout) can now be answered from their attributed screen card: the gateway and `corrald` remember up to 32 released subagent requests per agent for 15 minutes, verify screen replies only when tool, identifying input, and agent type (`· from the <type> agent`) match uniquely, consume each record once keys are sent, and display the same subagent attribution heading as the structured card.
- Stale session picker entries now carry the listed `tmux` socket and verify it against the host's current socket before reusing or attaching (and map PTY-stage session name mismatches to HTTP `409 session_list_changed` instead of `201`), refreshing the picker list on mismatch instead of opening the wrong session.
- Preserved full untruncated `tmux` session names (129+ characters) in watcher identity and `open_tabs` while truncating only for display; unified `tmux` session name rendering (including the mobile terminal switcher menu) under a shared `.mux-name` style to preserve consecutive spaces with ellipsis truncation.
- Recorded each `tmux` terminal's actual socket explicitly (including the default socket) across session info, watcher scanning, restart restoration, browser reconnect, rename sync, **Open another tab**, and new-agent launching so editing a host's `tmux` socket only affects newly opened sessions; allowed runtime `#{socket_path}` values longer than 100 bytes (for `-L` under long `TMUX_TMPDIR`); scoped gateway reply/send locks and `already_answered` state by socket tag; invalidated cached `tmux_sessions` capability state when a host's `tmux` socket changes; prevented `tmux` socket edits from invalidating `herdr` tabs; cleared inherited remote `TMUX`/`TMUX_PANE` in PTY attach/new commands; and resolved unbound session names by listing sessions during prefix refresh instead of mistaking names like `$0` for IDs.

## [0.3.0] - 2026-12-06

### Upgrade notes

This release changes some defaults. Review these before upgrading a gateway that is already in use:

- **Database migrations are one-way.** The schema moves to migration `0045`; an older binary refuses to start on an upgraded database. Back up `CORRAL_DATA_DIR` first (see [Operations](docs/operations.md)).
- **Single sign-on without an allowlist no longer activates new users.** When neither `CORRAL_OIDC_ALLOWED_GROUPS` nor `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` is set, a first-time SSO sign-in creates a user that an administrator must enable. Set an allowlist, or `CORRAL_OIDC_OPEN_SIGNUP=true` to keep the old behaviour.
- **Remote clipboard writes (OSC 52) ask first.** The setting now has three choices and defaults to **Ask each time**; a previously enabled server-side setting maps to **Allow**.
- **Data directory permissions are enforced.** On start the gateway sets `CORRAL_DATA_DIR` to `0700` and the database and backup files to `0600`. Other local processes that read these files directly need to run as the same user.
- **Organization auxiliary model usage is limited per user** (`CORRAL_AUX_LLM_RATE_LIMIT_RPM`, default `30` requests per minute; `CORRAL_AUX_LLM_DAILY_CHARS`, default `500000` input characters per day). Set either to `0` to remove the limit.
- **Web Push keys are encrypted at rest.** Existing VAPID keys and subscriptions are sealed with `CORRAL_MASTER_KEY` during the migration; browsers keep their subscriptions.

### Added
- Added personal access tokens (`0048_personal_access_tokens.sql`, `crl_` + 32-byte random base62 stored as SHA-256 with 8-character display prefix, `read`/`write` scopes, 30/90/365-day or never expiration, up to 20 active tokens per user, 1-minute `last_used_at` write throttling), user management under **Settings → Account & Security → Access tokens** (`/api/me/tokens`), administrator global kill-switch (`personal_access_tokens` in **Admin → System Settings**) and token overview/revocation (`/api/admin/tokens`), Bearer-only `/api/v1` endpoints (`GET /api/v1/me`, `GET /api/v1/hosts`, `GET /api/v1/sessions`, `GET /api/v1/sessions/{id}/conversation`, `POST /api/v1/sessions/{id}/send`) with independent 120 req/min per-token rate limiting and token-tagged audit logs, and the zero-dependency `corralctl` CLI (`login`, `hosts`, `sessions`, `read`, `send`, `wait`) included in build and release targets (see [docs/api.md](docs/api.md)).

#### Agent workbench
- Added the Agents workbench (`/agents`) with a unified agent list for `herdr` panes on Linux hosts (grouping waiting agents first, with pinning, search, status filtering, parent–child subagent nesting, and background command tracking) and an **Others** section for open `tmux` sessions.
- Added support for six coding agents on Linux hosts: Claude Code, Codex, OpenCode, Antigravity CLI, Devin CLI, and Pi.
- Added multi-tab agent workspaces with preview tabs, drag-to-reorder tabs, and side-by-side or portrait top–bottom split views.
- Added a desktop workbench shell with icon-rail navigation, a redesigned command palette (`⌘K` / `Ctrl+K`), and a global status bar displaying live waiting and working agent counts.
- Added a session dock alongside conversations showing git branch, status, diffs against `HEAD` or base branch, pull request status, pane processes, environment variables, task lists, context usage, cost, files, and a live pane terminal.
- Added browser-based agent launching and resuming with a remote folder picker, git worktree creation, provider icons, and persisted per-host model choices.
- Added the **Subscriptions** overview page tracking usage across Claude Code, Antigravity CLI (on-demand with a 15-minute per-host cooldown), Codex (passive rollout log reads), Devin CLI, and OpenCode.
- Added an optional Linux host helper daemon (`corrald`, `linux/amd64` and `linux/arm64`) installed per host with explicit user consent against a verified capability manifest, serving live `herdr`/agent updates and log reads over SSH-forwarded Unix sockets while reducing SSH session channel usage.
- Added per-pane agent discovery for `tmux` sessions: agents in every pane of an open `tmux` session, not only the active one, appear in the Agents list with their own status, conversation, approval cards, and notifications. Discovery uses read-only `tmux` queries and is bound to the `tmux` server and `#{session_id}`, so a restarted server or a reused session number is never mistaken for the original session.

#### Conversations
- Added structured conversation rendering from each agent's native logs (JSONL and read-only SQLite) with formatted Markdown answers, collapsed tool calls per turn, per-turn file-change summaries and inline diffs, turn navigation, in-thread search, image chip previews, and Markdown export.
- Added direct composer interaction without stealing terminal focus: prompt sending (verified against the foreground agent process), queued message "send now", turn interruption, permission and question approval cards, model/reasoning-effort/permission-mode switching, conversation forking and rewinding, and Claude Code side questions (`/btw`).
- Added an optional Claude Code question hook installer (`~/.claude/settings.json`) to surface structured questions cleanly.
- Added optional auxiliary model support (`CORRAL_AUX_LLM_*` and per-user settings) for translating or summarizing agent thinking blocks.

#### Terminal and hosts
- Added automatic reattachment of open `tmux` and `herdr` sessions after gateway restarts (within one hour, for signed-in users with saved credentials and pinned host keys, audited as `session.restore`; disable with `CORRAL_RESTORE_SESSIONS=off`).
- Added one-click, SHA-256-verified `herdr` installation (`0.9.5`) onto Linux and macOS target hosts without root privileges or host internet access (`CORRAL_HERDR_DIR`).
- Added host capability probing (OS, architecture, `tmux`/`herdr` versions, installed agent CLIs) and host experience tiers (`Full`, `Standard`, `Basic`).
- Added offering new `herdr` sessions and listing/restarting stopped `herdr` sessions in the host open picker, plus session renaming (`tmux` rename bound by immutable `#{session_id}` and display names for `herdr`/plain shells).
- Added sandboxed HTML and SVG file previews in the SFTP file browser.
- Added PWA keyboard shortcuts (`⌘T` / `Ctrl+Shift+T`, `⌘1`–`⌘9`, `⌘⇧[` / `⌘⇧]`) and expanded the Ctrl shortcut panel (`herdr` workspace/pane actions, `Ctrl+\`, Claude Code and Codex shortcuts).
- Added multi-domain support (`CORRAL_EXTRA_URLS`) for accessing the same gateway over additional origins.
- Added `Ctrl+Shift+C` to copy the terminal selection on Linux and Windows (`Ctrl+C` still sends an interrupt).
- The `tmux` shortcut panel now sends the session's actual prefix key (for example `C-a`), falling back to `C-b` when it cannot be read.

#### Voice input
- Added server-side speech-to-text voice dictation in both the agent conversation composer and terminal composer (`/api/speech/transcribe`), supporting 16 kHz mono PCM16 WAV uploads up to 120 seconds / 4 MiB.
- Added organization-level speech configuration (`CORRAL_SPEECH_*` and **Admin → System Settings**) with per-user daily quota enforcement (`CORRAL_SPEECH_DAILY_MINUTES`) and optional personal user providers (`CORRAL_SPEECH_ALLOW_USER`), with built-in presets for Alibaba Bailian, OpenAI, OpenRouter, Groq, SiliconFlow, and custom OpenAI-compatible endpoints.

#### Notifications
- Added rich in-page alert cards for focused browsers alongside OS Web Push notifications and webhooks, with unified notification preferences and a Bark webhook preset.
- Added per-user rate-limit end-of-window summary notifications for waiting and failed agents so overflowing alerts are summarized rather than lost.
- Added notification channel templates for DingTalk, WeCom, and Feishu group bots (with optional signing secrets), Telegram bots, ntfy, Slack, Discord, and Bark, alongside the generic JSON webhook. Channel URLs, tokens, ntfy topics, and signing secrets are stored encrypted with the master key and are never shown again after saving. Every request URL is still checked against `CORRAL_WEBHOOK_PREFIXES`; official provider hosts are not exempt.
- Added a **Title only** privacy option that replaces notification text with a fixed status line (no prompts, commands, questions, or paths) for browser push and every webhook channel.
- Added a delivery log under **Settings → Notifications** showing the last 50 push attempts per user (sent, suppressed with the reason, or failed with the HTTP status), plus a **Send test notification** button.

#### Administration and authentication
- Added OpenID Connect (OIDC) single sign-on (`CORRAL_OIDC_*`, `CORRAL_LOCAL_LOGIN`) with PKCE (`S256`), manual account linking, group-based access and administrator roles, back-channel logout, and optional provider end-session redirect.
- Added **Admin → System Settings** allowing administrators to edit runtime configuration (recordings, uploads, session limits, timeouts, default language, `code-server`, `corrald`, auxiliary model, and speech recognition) with strict `env > db > default` precedence and automatic locking when environment variables are set.
- Added administrator security policies (`require_totp` for password logins and `forbid_saved_password` for hosts), live online session inspection and termination, user detail pages, sign-out-all, invitation link revocation, and streamed audit log export.
- Added master key rotation via `CORRAL_MASTER_KEY_PREVIOUS` / `CORRAL_MASTER_KEY_PREVIOUS_FILE` and the `corral rekey` subcommand, plus non-blocking startup secret auditing.
- Added user account avatars displayed in the navigation rail and account menu.
- Added `corral backup <dest-file>`, which writes a consistent online SQLite backup with `0600` permissions and refuses to overwrite an existing file. The master key is not included and must be backed up separately.
- Added a Docker `HEALTHCHECK` that probes `/healthz` on the address in `CORRAL_LISTEN`.
- Release tarballs now include `corrald` (both architectures, with its capability manifest) and the verified `herdr` binaries; a standalone `corral` binary finds them next to itself, including when started through a symlink.

### Changed

#### Security hardening (key storage, external requests, and deployment)
- Updated CI and release workflows to install the latest Go `1.26.x` patch release (`check-latest: true`) rather than pinning to `go.mod`, and added a blocking `govulncheck ./...` gate before building release binaries.
- Hardened GitHub Actions workflows with top-level `permissions: contents: read`, `persist-credentials: false`, third-party actions pinned to commit SHAs (with Dependabot updates), and SLSA build provenance attestations (`actions/attest-build-provenance`) for release tarballs and `SHA256SUMS`.
- Tightened `Dockerfile` `/data` creation to mode `0700`, added process umask `0077` and startup permission tightening (with warning logs) for `CORRAL_DATA_DIR` (`0700`) and SQLite database, WAL/SHM sidecar, and backup files (`0600`), and staged `corral backup` inside a `0700` temporary directory so backup files are never exposed with wider permissions.
- Envelope-encrypted Web Push VAPID private keys (stored in `system_secrets`) and per-device push subscription keys (`p256dh`/`auth` in `push_subscriptions`) with `internal/vault` and `corral rekey` support, with backward-compatible startup migration and `VACUUM` cleanup of legacy plaintext rows.
- Added per-user organization auxiliary model quotas (`CORRAL_AUX_LLM_RATE_LIMIT_RPM` defaulting to `30` and `CORRAL_AUX_LLM_DAILY_CHARS` defaulting to `500000`, configurable in **Admin → System Settings**, `0` for unlimited), strict per-item and per-batch thought-translation size caps, and localized quota/rate-limit notices in the conversation UI.
- Sanitized personal auxiliary LLM and speech connection test/model-list error responses to return classified categories only (DNS lookup failure, connection refused, timeout, TLS error, policy-blocked address, or upstream HTTP status) without echoing raw transport errors or upstream response bodies; redacted details are logged server-side.
- Added external-model data disclosure next to thinking-translation settings (showing the destination hostname) and a dismissible one-time conversation notice when thinking translation is enabled by administrator default.

#### Terminal and hosts
- Named session tabs and mobile session rows after the host and multiplexer session (`tmux` session name, `herdr` session name, or plain shell), keeping tab positions stable across restarts and reconnects and raising tab width up to 320 px.
- Improved trackpad and touch scrolling inside mouse-tracking terminal applications (Claude Code fullscreen, `herdr`, `tmux`, `vim`) to report per line rather than throttled fractions, with iOS-style touch deceleration directed to the pane under the finger.
- Bound `tmux` session operations (rename, inspect, end) to the immutable `tmux` `#{session_id}` to prevent acting on a renamed or replaced session.
- Raised default SSH channel concurrency protection via configurable `CORRAL_SSH_MAX_SESSIONS` (default `9`) and added `corral.lock` exclusive file locking on `CORRAL_DATA_DIR`.
- A device that only opens, reconnects to, or refocuses a shared terminal no longer resizes it. Typing on a device, or choosing **Use this device's size**, makes it control the size; when the controlling device disconnects, the size returns to the most recent remaining viewer immediately.

#### Phone and tablet
- Reorganized personal **Settings** into grouped subpages with provider presets and mobile-first navigation, expanding touch targets to 44 px and improving narrow-viewport layouts across Hosts, Agents, Admin, and voice/notification dialogs.
- Improved mobile composer behavior, Enter-key row sizing, and keyboard/sheet focus handling across iOS and Android browsers.
- Moved thinking-translation settings into their own subpage under **Settings → Chat**, matching voice input; the entry row shows whether translation is off or which display mode is in use.
- Server error messages are now in English; the web interface shows localized text by error code.
- Corral refuses to start on a database whose schema is newer than the running version, instead of writing to it after a downgrade.
- Webhook URLs saved by earlier versions are migrated to encrypted storage on first start and removed from the plaintext settings record. Notifications for `tmux` panes now use the agent's own title or the pane's project directory instead of the window name.

#### Notifications
- Unified waiting, error, completion, and subagent alert wording and bilingual titles across Web Push, webhooks, and in-page alert cards, capping Web Push plaintext payloads at 3,000 bytes so encrypted payloads stay within the 4,096-byte push service limit.
- Avoided sending duplicate replacement pushes for already-handled alerts and kept dropped completion pushes from consuming rate-limit budget for waiting/failed alerts.

### Fixed

#### Agent workbench and conversations
- Fixed approval cards (`AskPanel`, `InlineReply`, and `ReplyDialog`) silently dropping rapid clicks or displaying unsent multi-select checkmarks while a key request is in flight: all key-sending controls now disable with busy styling until the request returns, multi-select checkmarks reflect the terminal screen directly without local drift, refusal errors display their specific message and immediately re-enable controls, and multi-select toggles/submissions are no longer dropped by post-submit cooldown.
- Fixed Claude Code `AskUserQuestion` approval cards failing with `409 menu_unreadable` when side-by-side option previews are truncated in short terminals (`├─── ✂ ─── N lines hidden ───┤`), when previews span only a subset of options, or when submitting multi-select questions via the unnumbered `Submit` row (with or without side-by-side previews); also fixed approval cards displaying the specific error message for `menu_unreadable` and other refusal codes instead of reporting a screen change.
- Fixed long questions scrolled inside narrow panes failing to match their conversation logs, and improved screen-to-log matching for permission and question cards across Claude Code, Codex, OpenCode, Antigravity, and Devin.
- Fixed subagent lineage attribution, ended-child folding, parent task badge counts, and stale `herdr` status indicators when a `herdr` connection is lost.
- Fixed conversation rewind boundary checks, composer message-length enforcement, and race conditions during concurrent session reads or renames.
- Fixed Antigravity, Devin, and OpenCode host quota and session-list queries for missing `python3`, cache path edge cases, and per-host cooldown accounting.
- Fixed the "Corral updated, reload to use the new version" notice not appearing while staying on the Agents conversation view (`/agents`) after a gateway upgrade: authenticated (`SignedIn` and `AdminOnly`) API responses now send an `X-Corral-Version` header, and the frontend API client dispatches the gateway version event whenever the reported version changes. The notice stays visible until you reload or close it.
- Fixed the **Subscriptions** page silently ignoring clicks on other cards' **Refresh** buttons while one account is refreshing: sibling cards now disable their Refresh buttons with a localized tooltip and screen-reader description until the active refresh completes or fails, without altering per-card cooldown or background-updating states.

#### Terminal and input
- Fixed iOS input methods (such as WeType) auto-capitalizing subsequent characters, and fixed `Ctrl+Tab` and PWA tab shortcuts skipping multiple tabs on key repeat.
- Fixed the "drop to upload" overlay lingering after cancelling a file drag over the terminal, and improved Mac composer key hint labels (`Return` / `Shift+Return`).
- Fixed recording theme synchronization, modal scroll locking, and SFTP file-stat race conditions during uploads and previews.

#### Voice input and settings
- Fixed Alibaba Bailian `chataudio` speech adapter formatting of custom terms and handled keep-key validation cleanly when saving or resetting base URLs in Settings and Admin System Settings.

### Security

- Hardened OIDC single sign-on access control: added `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` (requiring `email_verified: true` in the ID token; exact domain match or `.example.com` for domain plus subdomains), changed default behavior when neither `CORRAL_OIDC_ALLOWED_GROUPS` nor `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` is set to create first-time SSO accounts disabled (pending administrator approval, with one-click enable in **Users** and `auth.sso.pending` audit entries) unless `CORRAL_OIDC_OPEN_SIGNUP=true` is explicitly set, and added a startup warning when OIDC has no allowlist and open signup is off.
- Changed login lockout from permanent per-account blocking to in-memory per-`(username, source IP)` exponential backoff (`5` free attempts, up to `15m` lockout; IPv4 tracked by full address with IPv4-mapped IPv6 unmapped, IPv6 grouped by `/64` prefix) with `15`-minute idle failure decay, per-source reset on success, and sliding-window global protection (`10` failures across all sources in `15m` adds `500ms`–`3s` progressive delay and serializes password verification per username with a `10s` wait cap returning `429 locked` and `retry_after` without hashing, while still letting valid passwords from non-locked sources queue and sign in). Lockout state is in-memory only and resets on gateway restart.
- Applied the same per-`(username, source IP)` lockout counting, IPv6 `/64` bucketing, global per-username serialization, `429 locked` responses, and Argon2id dummy-hash timing to nonexistent usernames to prevent username enumeration.
- Recorded session authentication method (`password` vs `oidc`, with migration `0043_login_auth_method.sql` defaulting legacy sessions to `password` and backfilling `oidc_logins` rows to `oidc`) and enforced `CORRAL_LOCAL_LOGIN` against the account's current role on every session validation and admin demotion.
- Added a startup warning when `CORRAL_TRUSTED_PROXIES` includes subnets broader than `/24` (IPv4) or `/64` (IPv6), and updated deployment examples in `README.md`, `docs/deployment.md`, and `docs/operations.md` to use a dedicated `/29` proxy subnet instead of `172.16.0.0/12`.
- Enforced strict API-key / base-URL binding for organization and personal auxiliary LLM and speech settings so environment-locked or database-stored API keys cannot be redirected to a different endpoint without re-entering the key.
- Hardened auxiliary LLM and speech outbound HTTP clients against SSRF and redirect bypasses, blocking non-public/metadata IP ranges (including NAT64, SIIT, 6to4, Teredo, `0.0.0.0/8`, and cloud metadata endpoints) and disabling redirects.
- Hardened `corrald` host installation and RPC execution with verified capability manifest hashes, symlink/path validation, per-pane file locking, and automatic idle exit after 10 minutes.
- Changed terminal remote clipboard (OSC 52) handling to a three-tier setting (`Off`, `Ask each time`, `Allow`) defaulting to **Ask each time**, showing a non-blocking confirmation bar above the terminal with a text preview, line count, explicit warning when line breaks are present, and **Allow** / **Deny** / **Allow for this session** actions while migrating legacy server settings and unconditionally rejecting OSC 52 clipboard read queries.
- Isolated user-specific browser storage keys (including cached agent conversation titles, custom key macros, recent directories, open tabs, session history, and drafts) per user ID and purged them along with cached Service Worker push alerts on sign-out, passive session expiry, or account disablement while preserving device-level UI preferences (theme, language, layout).
- Hardened OIDC authentication flow validation (refusing whitespace/queries/fragments in issuer URLs, verifying `nbf`, enforcing login-bound account linking, and preventing unlinking SSO on passwordless accounts).
- Hardened Pi and agent log readers with canonical SFTP symlink resolution (`RealPath` + `Lstat`/`ReadLink` walk) and isolated `python3 -I` read-only SQLite queries (`?mode=ro`).
- Enforced server-side `corral.lock` exclusion and kept unreadable vault rows from leaking plaintext in startup logs or `corral rekey` output.
- Verified shared `corrald` gateway connections using a fresh per-startup 256-bit runtime instance token written atomically (`0600`) to `<stateDir>/instance-token` and reported in `HelloResult.instance_token`, read over each user's own SSH connection via SFTP and compared in constant time before reusing a connection; cloned hosts (even with identical SSH host keys and `/etc/machine-id`), hosts where the token file is unreadable, and legacy `corrald` daemons now use isolated per-host connections, and host records only adopt peer status or report `running` after attaching to a live verified connection (including across failed-then-successful logins and gateway restarts).
- Persisted SSH host keys only after SSH authentication succeeds so failed logins cannot pin a host key or probe other users' `shared_account` status.
- Clarified shared-system-account isolation boundaries in `docs/security.md` and the host settings UI notice.
- Fixed out-of-bounds slice panics in Antigravity, OpenCode, and Devin terminal screen parsers when encountering invalid or truncated UTF-8 byte sequences.

## [0.2.0] - 2026-10-21

Upgrading from 0.1.0 needs no configuration change; the database is updated
when the new version starts.

### Added
- Added personal access tokens (`0048_personal_access_tokens.sql`, `crl_` + 32-byte random base62 stored as SHA-256 with 8-character display prefix, `read`/`write` scopes, 30/90/365-day or never expiration, up to 20 active tokens per user, 1-minute `last_used_at` write throttling), user management under **Settings → Account & Security → Access tokens** (`/api/me/tokens`), administrator global kill-switch (`personal_access_tokens` in **Admin → System Settings**) and token overview/revocation (`/api/admin/tokens`), Bearer-only `/api/v1` endpoints (`GET /api/v1/me`, `GET /api/v1/hosts`, `GET /api/v1/sessions`, `GET /api/v1/sessions/{id}/conversation`, `POST /api/v1/sessions/{id}/send`) with independent 120 req/min per-token rate limiting and token-tagged audit logs, and the zero-dependency `corralctl` CLI (`login`, `hosts`, `sessions`, `read`, `send`, `wait`) included in build and release targets (see [docs/api.md](docs/api.md)).
- Session tabs on desktops and tablets: every running session is a tab in the top bar, kept
  connected (up to 8) so switching is instant; `+` opens another; Ctrl+Tab
  and Ctrl+Shift+Tab in the installed app. A tapped notification opens as a
  tab of a window that has them.
- The composer completes `@` files, `/` commands (the agents' own and those
  on the host) and `$` Codex skills, and keeps a history of what was sent.
- Agent alerts say what the agent asks, answer with its first or last choice
  from the alert where buttons are shown (once, while nothing changed), and
  are replaced once the agent no longer waits (also when its pane or session
  closes). At most 10 alerts a minute per user.
- A tapped agent alert brings herdr to that agent's pane (its workspace and
  tab too); on a phone it also leaves another session open in front for it.
- Programs that follow the terminal's colours (Claude Code's "Auto" theme,
  herdr for its panes) are told when the terminal scheme turns dark or light
  (mode 2031), so they switch with it.
- Once agents are seen in a terminal, alerts are offered for the device (a
  button that asks the browser), when it has not been asked yet; at most three
  times, a week apart.
- Uploads from the terminal or the composer show their progress and can be
  stopped; closing the file panel asks first while files are still going up.
- Terminal schemes can follow the app's appearance with a scheme of your
  choice for each (Match app: one for dark, one for light).
- Agents that finished and were not looked at since (herdr's "done") show on
  their session's tab and card.
- Two fingers moved together on a touch screen switch to the next or
  previous session (sideways) or herdr workspace (up and down); spread or
  pinched they still size the font.
- A long paste into the composer shows as a label ("[Pasted text #1, 120
  lines]") and is sent in full.
- Administrators can create an account directly (Users → Create directly):
  a user name and a first password to hand over. Such an account, and one
  whose password an administrator reset, must choose its own password at its
  next sign-in before anything else (an option of both).
- The composer offers Claude Code's suggested next prompt (the greyed text in
  its input box): as its placeholder, taken with Tab (a button on touch screens).
- A tmux or herdr session the gateway's restart (an update) or a lost host
  connection ended is opened again by itself, after a 3-second countdown in
  the tab in front (at once in the tabs behind it), once the gateway answers
  again. A session someone ended, or a plain shell, is not.

### Changed
- The composer stays open or closed per session across reloads (a new session
  follows the last choice), and its draft survives a reload of the same
  browser tab (kept in that tab only, gone when it is closed).
- On a computer, Enter in the composer sends and Shift+Enter starts a new
  line, as in the agents' own input boxes; a setting turns Enter back into a
  new line (⌘/Ctrl+Enter sends). On phones and tablets Enter stays a new line.
  The keys are shown by the send button.
  "Insert" is now "Type in".
- Text being composed by an input method is shown in the terminal's colours,
  underlined, instead of a black box.
- The herdr panel of workspaces and agents is gone: herdr's own sidebar
  lists them. A button in the top bar, shown while agents wait for you,
  answers one at once or picks among several.
- Session cards on the home page show the whole screen, scaled to fit, instead
  of its bottom left corner (a large herdr screen showed only part of its
  sidebar).
- Ending a session from its tab goes to the next tab, not the host list; with
  tabs, recording, watchers and a slow link show next to them.
- The key bar's default layout puts the arrows before Fn, so all four are in
  sight on a phone. Secondary text, placeholders and the dark theme's buttons
  meet a 4.5:1 contrast; touch targets in the composer and file panel are larger.
- Clearer wording in menus and forms ("Browse files", "Port forwarding",
  "Password each time"); the composer's history no longer lists unsent drafts.

### Fixed
- The terminal fitted one row and a column or two too many: its last row
  (Claude Code's bottom line) was partly hidden under the key bar or the
  window's edge.
- After a newline, input methods that space Chinese from Latin text
  (WeType, Sogou; on iOS and macOS) no longer put a space before what is
  typed next.
- The composer keeps its draft when you leave the terminal and come back,
  and no longer capitalises or "corrects" commands on iOS.
- Chinese full-width punctuation no longer gets half an em of extra space
  after it, which could push the end of a line under the next column (Chrome
  on macOS with PingFang trims such punctuation when it is measured).
- On touch screens the terminal no longer leaves an empty strip on the right
  (room kept for a scrollbar that only shows while scrolling).
- The settings page's font size steps one point at a time (it could jump the
  other way); a port of 0 is refused instead of becoming 22; an invite link
  that could not be checked offers to retry instead of saying it is invalid.

## [0.1.0] - 2026-10-20

The first release.

### Terminal
- Sessions run on the gateway and survive the browser sleeping, losing signal
  or switching devices; with tmux or herdr on the host they also survive
  gateway restarts. Opening a host offers its tmux and herdr sessions, a new
  tmux session or a plain shell.
- A window that attaches late (or reconnects after missing too much output)
  gets the terminal modes programs set once at their start: mouse reporting,
  bracketed paste, the alternate screen, cursor keys, the cursor's style, and
  requests to tell keys apart.
- Several devices can have one session open; the one you act on sets the size.
- Copy mode, colour schemes, font sizes, a composer for longer input, Chinese
  and other input methods, an installable app (PWA), clipboard writes from the
  host (OSC 52).

### Phones and tablets
- A key bar you arrange: keys pinned on the left and a scrolling row, built-in
  keys and keys of your own sending a sequence (tmux's `send-keys` way or
  Moshi's), a long press with its own sequence on most keys, a picker and a
  preview in words.
- A shortcut panel (long press on Ctrl): Ctrl combinations, herdr actions (tabs,
  splits, panes, zoom), tmux prefix keys, and Claude Code and Codex commands;
  it opens on the page of the agent in herdr's focused pane.
- Taps reach the program without bringing up the keyboard; tapping where you
  type (the cursor's line, Claude Code's input box) or the keyboard button
  does. Hardware keyboards type at once.
- The home page shows running sessions as cards with their screen in small.

### Coding agents
- Paste, drop or pick an image: it is uploaded and its path typed (`@path` for
  Gemini CLI). Shift+Enter is a newline; Ctrl+Enter reaches programs that tell
  it apart (Claude Code's "send now").
- With herdr: a panel of workspaces and agents, who is waiting, switching,
  one pane full size, answering a waiting agent from the panel or its
  notification.
- Push notifications and webhooks when an agent needs you or finishes, on the
  terminal bell or a desktop notification from the host.

### Around the terminal
- A file panel: browse, upload, download, create, rename, delete, insert a path.
- Port forwarding of web servers on the host, private or shared; VS Code in the
  browser (code-server, installed on the host on demand).
- Jump hosts (one hop, the jump host's key checked).

### Accounts and security
- Users and administrators, each with their own hosts and credentials; SSH
  passwords and keys are encrypted with a master key kept apart from the
  database; an audit log.
- Two-step sign-in (TOTP, recovery codes), sign-in throttling, sessions ended
  when an account is disabled.
- Session recording (optional, 30 days) and read-only watching by people the
  owner adds.
- English and Chinese interface.

[Unreleased]: https://github.com/ihainan/corral/compare/v0.4.1...HEAD
[0.4.1]: https://github.com/ihainan/corral/releases/tag/v0.4.1
[0.4.0]: https://github.com/ihainan/corral/releases/tag/v0.4.0
[0.3.0]: https://github.com/ihainan/corral/releases/tag/v0.3.0
[0.2.0]: https://github.com/ihainan/corral/releases/tag/v0.2.0
[0.1.0]: https://github.com/ihainan/corral/releases/tag/v0.1.0
