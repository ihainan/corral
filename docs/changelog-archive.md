**English** | [简体中文](zh-CN/changelog-archive.md)

# Changelog Archive

Historical release notes for Corral `0.1.0` through `0.3.0`. For recent updates and releases from `0.4.0` onward, see [CHANGELOG.md](../CHANGELOG.md).

## [0.3.0] - 2026-12-06

### Upgrade notes

This release changes some defaults. Review these before upgrading a gateway that is already in use:

- **Database migrations are one-way.** The schema advances past earlier versions; an older binary refuses to start on an upgraded database. Back up `CORRAL_DATA_DIR` first (see [Operations](operations.md)).
- **Single sign-on without an allowlist no longer activates new users.** When neither `CORRAL_OIDC_ALLOWED_GROUPS` nor `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` is set, a first-time SSO sign-in creates an account that an administrator must enable. Set an allowlist, or `CORRAL_OIDC_OPEN_SIGNUP=true` to keep the old behaviour.
- **Remote clipboard writes (OSC 52) ask first.** The setting now has three choices and defaults to **Ask each time**; a previously enabled server-side setting maps to **Allow**.
- **Data directory permissions are enforced.** On start the gateway sets `CORRAL_DATA_DIR` to `0700` and the database and backup files to `0600`. Other local processes reading these files directly must run as the same user.
- **Organization auxiliary model usage is limited per user** (`CORRAL_AUX_LLM_RATE_LIMIT_RPM`, default `30` requests per minute; `CORRAL_AUX_LLM_DAILY_CHARS`, default `500000` input characters per day). Set either to `0` to remove the limit.
- **Web Push keys are encrypted at rest.** Existing VAPID keys and subscriptions are sealed with `CORRAL_MASTER_KEY` during migration while browsers keep their existing subscriptions.

### Added

#### Agent workbench

- Added the Agents workbench (`/agents`) with a unified agent list for `herdr` panes on Linux hosts (grouping waiting agents first, with pinning, search, status filtering, subagent nesting, and background command tracking) plus an **Others** section for open `tmux` sessions.
- Added support for six coding agents on Linux hosts: Claude Code, Codex, OpenCode, Antigravity CLI, Devin CLI, and Pi.
- Added multi-tab agent workspaces with preview tabs, drag-to-reorder tabs, and side-by-side or portrait split views.
- Added a desktop workbench shell with icon-rail navigation, a redesigned command palette (`⌘K` / `Ctrl+K`), and a global status bar displaying live waiting and working agent counts.
- Added a session dock alongside conversations showing git branch, status, diffs against `HEAD` or base branch, pull request status, pane processes, environment variables, task lists, context usage, cost, files, and a live pane terminal.
- Added browser-based agent launching and resuming with a remote folder picker, git worktree creation, provider icons, and persisted per-host model choices.
- Added the **Subscriptions** overview page tracking usage across Claude Code, Antigravity CLI, Codex, Devin CLI, and OpenCode.
- Added an optional Linux host helper daemon (`corrald`, `linux/amd64` and `linux/arm64`) installed per host with explicit user consent against a verified capability manifest, serving live `herdr`/agent updates and log reads over SSH-forwarded Unix sockets.
- Added per-pane agent discovery for `tmux` sessions so agents in every pane of an open `tmux` session appear in the Agents list with their own status, conversation, approval cards, and notifications.

#### Conversations

- Added structured conversation rendering from each agent's native logs with formatted Markdown answers, collapsed tool calls per turn, per-turn file-change summaries and inline diffs, turn navigation, in-thread search, image chip previews, and Markdown export.
- Added direct composer interaction without stealing terminal focus: prompt sending, queued message "send now", turn interruption, permission and question approval cards, model/thinking/permission-mode switching, conversation forking and rewinding, and Claude Code side questions (`/btw`).
- Added an optional Claude Code question hook installer (`~/.claude/settings.json`) to surface structured questions cleanly.
- Added optional auxiliary model support (`CORRAL_AUX_LLM_*` and per-user settings) for translating or summarizing agent thinking blocks.

#### Terminal and hosts

- Added automatic reattachment of open `tmux` and `herdr` sessions after gateway restarts (within one hour for signed-in users with saved credentials and pinned host keys; disable with `CORRAL_RESTORE_SESSIONS=off`).
- Added one-click, SHA-256-verified `herdr` installation onto Linux and macOS target hosts without root privileges or host internet access (`CORRAL_HERDR_DIR`).
- Added host capability probing (OS, architecture, `tmux`/`herdr` versions, installed agent CLIs) and host experience tiers (`Full`, `Standard`, `Basic`).
- Added new `herdr` session creation, stopped `herdr` session restart in the host open picker, and session renaming for `tmux`, `herdr`, and plain shells.
- Added sandboxed HTML and SVG file previews in the SFTP file browser.
- Added PWA keyboard shortcuts (`⌘T` / `Ctrl+Shift+T`, `⌘1`–`⌘9`, `⌘⇧[` / `⌘⇧]`), `Ctrl+Shift+C` copy on Linux/Windows, expanded Ctrl shortcut panel actions, and automatic `tmux` prefix-key detection.
- Added multi-domain support (`CORRAL_EXTRA_URLS`) for accessing the same gateway over additional origins.

#### Voice input

- Added server-side speech-to-text voice dictation in both the agent conversation and terminal composers, supporting 16 kHz mono WAV uploads up to 120 seconds / 4 MiB.
- Added organization-level speech configuration (`CORRAL_SPEECH_*` and **Admin → System Settings**), per-user daily quota enforcement (`CORRAL_SPEECH_DAILY_MINUTES`), and optional personal user providers (`CORRAL_SPEECH_ALLOW_USER`) with presets for Alibaba Bailian, OpenAI, OpenRouter, Groq, SiliconFlow, and custom OpenAI-compatible endpoints.

#### Notifications

- Added rich in-page alert cards for focused browsers alongside OS Web Push notifications and webhooks, with unified notification preferences and a Bark preset.
- Added per-user rate-limit end-of-window summary notifications for waiting and failed agents so overflowing alerts are summarized rather than lost.
- Added encrypted notification channel templates for DingTalk, WeCom, Feishu, Telegram, ntfy, Slack, Discord, and Bark alongside the generic JSON webhook, all checked against `CORRAL_WEBHOOK_PREFIXES`.
- Added a **Title only** privacy option replacing notification details with a fixed status line across browser push and every webhook channel.
- Added a delivery log under **Settings → Notifications** showing the last 50 push attempts per user and a **Send test notification** button.

#### Administration and authentication

- Added OpenID Connect (OIDC) single sign-on (`CORRAL_OIDC_*`, `CORRAL_LOCAL_LOGIN`) with PKCE, manual account linking, group-based access and administrator roles, back-channel logout, and optional provider end-session redirect.
- Added **Admin → System Settings** for editing runtime settings (recordings, uploads, session limits, timeouts, default language, `code-server`, `corrald`, auxiliary model, and speech recognition) with `env > db > default` precedence.
- Added administrator security policies (mandatory TOTP for password logins, forbidding saved host passwords), live online session inspection and termination, user detail pages, sign-out-all, invitation link revocation, and streamed audit log export.
- Added master key rotation via `CORRAL_MASTER_KEY_PREVIOUS` / `CORRAL_MASTER_KEY_PREVIOUS_FILE` and `corral rekey`, plus user account avatars, `corral backup <dest-file>`, and a Docker `HEALTHCHECK` on `CORRAL_LISTEN`.
- Release tarballs now bundle `corrald` (both architectures with its capability manifest) and verified `herdr` binaries so a standalone `corral` binary finds them next to itself.

### Changed

#### Security hardening (key storage, external requests, and deployment)

- Updated CI and release workflows to track the latest Go `1.26.x` patch release, enforce `govulncheck ./...`, pin third-party actions, and publish SLSA build provenance attestations.
- Tightened `Dockerfile` and startup permissions for `CORRAL_DATA_DIR` (`0700`) and SQLite database/backup files (`0600`), and staged `corral backup` inside a `0700` temporary directory.
- Envelope-encrypted Web Push VAPID private keys and per-device push subscription keys with `corral rekey` support and backward-compatible migration.
- Added per-user organization auxiliary model quotas (`CORRAL_AUX_LLM_RATE_LIMIT_RPM` and `CORRAL_AUX_LLM_DAILY_CHARS`), thought-translation size caps, external-model data disclosure, and sanitized connection-test error messages.

#### Terminal and hosts

- Named session tabs and mobile session rows after the host and multiplexer session, keeping tab positions stable across restarts and reconnects and raising tab width up to 320 px.
- Improved trackpad and touch scrolling inside mouse-tracking terminal applications (Claude Code fullscreen, `herdr`, `tmux`, `vim`) with per-line reporting and iOS-style momentum scrolling directed to the pane under the finger.
- Bound `tmux` session operations (rename, inspect, end) to the immutable `tmux` `#{session_id}` to prevent acting on a renamed or replaced session.
- Raised default SSH channel concurrency protection via configurable `CORRAL_SSH_MAX_SESSIONS` (default `9`) and added `corral.lock` exclusive file locking on `CORRAL_DATA_DIR`.
- Opening, reconnecting to, or refocusing a shared terminal no longer resizes it; typing or choosing **Use this device's size** takes size control, returning control immediately on disconnect.

#### Phone and tablet

- Reorganized personal **Settings** into grouped subpages with provider presets, 44 px touch targets, and improved narrow-viewport layouts across Hosts, Agents, Admin, and dialogs.
- Improved mobile composer behavior, Enter-key row sizing, and keyboard/sheet focus handling across iOS and Android browsers.
- Moved thinking-translation settings into a dedicated subpage under **Settings → Chat** showing current status on the entry row.
- Standardized server error messages to English with localized web UI text by error code, refused startup on newer database schemas, migrated legacy plaintext webhook URLs to encrypted storage, and used agent titles or project directories in `tmux` notifications.

#### Notifications

- Unified waiting, error, completion, and subagent alert wording across Web Push, webhooks, and in-page alert cards while keeping Web Push payloads within the 4,096-byte push service limit.
- Avoided duplicate replacement pushes for already-handled alerts and kept dropped completion pushes from consuming waiting/failed rate-limit budget.

### Fixed

#### Agent workbench and conversations

- Fixed approval cards silently dropping rapid clicks or showing stale multi-select checkmarks while a request is in flight, and surfaced specific refusal reasons instead of generic screen-change messages.
- Fixed Claude Code `AskUserQuestion` approval cards failing on truncated side-by-side option previews or unnumbered `Submit` rows, and improved screen-to-log matching across all five coding agents.
- Fixed subagent lineage attribution, ended-child folding, parent task badge counts, stale `herdr` status indicators on disconnect, conversation rewind boundary checks, and concurrent session read/rename races.
- Fixed Antigravity, Devin, and OpenCode host quota and session-list queries for missing `python3`, cache edge cases, and cooldown accounting.
- Fixed the "Corral updated, reload to use the new version" notice not appearing while staying on `/agents` after a gateway upgrade.
- Fixed the **Subscriptions** page silently ignoring clicks on other cards' **Refresh** buttons while one account is refreshing by disabling sibling buttons until the active refresh finishes.

#### Terminal and input

- Fixed iOS input methods auto-capitalizing subsequent characters, and fixed `Ctrl+Tab` and PWA tab shortcuts skipping multiple tabs on key repeat.
- Fixed the "drop to upload" overlay lingering after cancelling a file drag over the terminal, and improved Mac composer key hint labels (`Return` / `Shift+Return`).
- Fixed recording theme synchronization, modal scroll locking, and SFTP file-stat race conditions during uploads and previews.

#### Voice input and settings

- Fixed Alibaba Bailian `chataudio` speech adapter formatting of custom terms and handled keep-key validation cleanly when saving or resetting base URLs in Settings and Admin System Settings.

### Security

- Hardened OIDC single sign-on access control with `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS`, administrator approval by default when no allowlist is set (unless `CORRAL_OIDC_OPEN_SIGNUP=true`), and stricter issuer/token/account-linking validation.
- Changed login lockout from permanent per-account blocking to in-memory per-`(username, source IP)` exponential backoff with sliding-window global protection, applying identical lockout and dummy-hash timing to nonexistent usernames.
- Recorded session authentication method (`password` vs `oidc`) and enforced `CORRAL_LOCAL_LOGIN` on every session validation and admin demotion.
- Added a startup warning when `CORRAL_TRUSTED_PROXIES` includes overly broad subnets, and updated examples in [README.md](../README.md), [Deployment](deployment.md), and [Operations](operations.md) to use a dedicated `/29` proxy subnet.
- Bound organization and personal auxiliary LLM and speech API keys strictly to their configured base URLs, and hardened outbound HTTP clients against SSRF and redirect bypasses.
- Hardened `corrald` host installation and shared-connection verification using verified capability manifests, per-startup runtime instance tokens, symlink/path validation, per-pane locks, and automatic idle exit.
- Changed terminal remote clipboard (OSC 52) handling to default to **Ask each time** with a preview confirmation bar and unconditional rejection of OSC 52 clipboard read queries.
- Isolated user-specific browser storage keys per user ID and purged them along with cached Service Worker alerts on sign-out, session expiry, or account disablement.
- Hardened agent log readers with canonical SFTP symlink resolution and read-only SQLite queries, persisted SSH host keys only after successful authentication, clarified shared-system-account isolation in [Security](security.md), and fixed invalid UTF-8 slice panics in terminal screen parsers.

## [0.2.0] - 2026-10-21

Upgrading from 0.1.0 needs no configuration change; the database is updated when the new version starts.

### Added

- Session tabs on desktops and tablets: every running session is a tab in the top bar, kept connected (up to 8) so switching is instant; `+` opens another; `Ctrl+Tab` and `Ctrl+Shift+Tab` switch tabs in the installed app, and tapped notifications open in a tabbed window.
- Composer completion for `@` files, `/` commands (agent built-ins and host commands), and `$` Codex skills, plus sent-message history.
- Agent alerts showing what the agent asks, with quick-reply first/last buttons where supported and automatic replacement once handled (capped at 10 alerts per minute per user).
- Tapped agent alerts jump `herdr` directly to the agent's pane, workspace, and tab (including switching sessions on phones).
- Automatic light/dark scheme signalling (mode 2031) for terminal programs that follow terminal colours, such as Claude Code and `herdr`.
- Automatic prompt to enable device alerts after agents are detected in a terminal (offered at most three times, a week apart).
- File upload progress and cancellation in the terminal and composer, with a confirmation check when closing the file panel mid-upload.
- Terminal colour schemes that follow the app's light or dark appearance (**Match app**).
- Unread indicator on session tabs and cards for agents that finished while out of view (`herdr` "done" state).
- Two-finger touch swipe to switch sessions (horizontal) or `herdr` workspaces (vertical) while keeping pinch-to-zoom font sizing.
- Collapsible pasted-text chips in the composer (`[Pasted text #1, 120 lines]`) sent in full.
- Direct account creation by administrators (**Users → Create directly**) and optional forced password change on next sign-in for newly created or reset accounts.
- Claude Code next-prompt suggestion shown as the composer placeholder and accepted with `Tab` (or a touch button).
- Automatic reopening of `tmux` and `herdr` sessions interrupted by a gateway restart or lost host connection after the gateway responds again.

### Changed

- The composer remembers its open/closed state per session across reloads and preserves its draft across reloads of the same browser tab.
- On desktop, `Enter` in the composer sends and `Shift+Enter` starts a new line (configurable back to `Enter` for newline with `⌘`/`Ctrl+Enter` to send); phones and tablets keep `Enter` as newline. "Insert" was renamed to "Type in".
- IME composition text now renders underlined in the terminal's own colours instead of a black box.
- Removed the separate `herdr` workspace/agent panel in favour of `herdr`'s own sidebar, with a top-bar button for answering waiting agents.
- Session cards on the home page now scale the full terminal screen to fit instead of cropping to the bottom-left corner.
- Closing a session from its tab moves to the next tab instead of the host list, and displays recording, watcher, and slow-link indicators next to the tabs.
- Placed arrow keys before `Fn` in the default key bar layout, raised text/button contrast to 4.5:1, and enlarged touch targets in the composer and file panel.
- Clarified menu and form wording ("Browse files", "Port forwarding", "Password each time") and excluded unsent drafts from composer history.

### Fixed

- Fixed terminal sizing overshooting by one row and one to two columns so the bottom line is no longer partly hidden under the key bar or window edge.
- Fixed Chinese/Latin spacing input methods (WeType, Sogou on iOS/macOS) inserting an extra leading space after a newline.
- Fixed composer drafts being lost when leaving and returning to a terminal, and stopped iOS from auto-capitalising or auto-correcting commands.
- Fixed extra half-em trailing spacing after Chinese full-width punctuation on macOS Chrome with PingFang.
- Fixed an empty scrollbar strip on the right edge of touch-screen terminals.
- Fixed font size stepping in Settings, rejected port `0` instead of falling back to `22`, and offered retry when an invite link check fails.

## [0.1.0] - 2026-10-20

The first release.

### Terminal

- Sessions run on the gateway and survive the browser sleeping, losing signal, or switching devices; with `tmux` or `herdr` on the host they also survive gateway restarts. Opening a host offers its `tmux` and `herdr` sessions, a new `tmux` session, or a plain shell.
- Late-attaching or reconnecting windows recover terminal modes set at startup (mouse reporting, bracketed paste, alternate screen, cursor keys, cursor style, and key disambiguation).
- Multiple devices can open the same session concurrently, with the active device controlling terminal size.
- Copy mode, colour schemes, font sizes, a composer for longer input, CJK and other input methods, an installable PWA, and host clipboard writes (OSC 52).

### Phones and tablets

- Customisable key bar with pinned left keys, a scrollable row, built-in and custom sequences (`tmux` `send-keys` or Moshi format), per-key long-press sequences, a picker, and readable previews.
- Shortcut panel (long press on `Ctrl`) covering `Ctrl` combinations, `herdr` actions, `tmux` prefix keys, and Claude Code/Codex commands.
- Taps reach the terminal program without popping up the soft keyboard unless tapping the input area or keyboard button; hardware keyboards type immediately.
- Home page displays running sessions as live miniature screen cards.

### Coding agents

- Paste, drop, or pick an image to upload it and insert its path (`@path` for Gemini CLI), with `Shift+Enter` for newline and `Ctrl+Enter` passed through to supporting agents.
- With `herdr`: workspace and agent panel, waiting indicators, quick switching, pane zoom, and answering waiting agents from the panel or notifications.
- Push notifications and webhooks when an agent needs input or finishes, triggered by terminal bell or host desktop notifications.

### Around the terminal

- File panel for browsing, uploading, downloading, creating, renaming, deleting, and inserting file paths.
- Private or shared port forwarding for web servers on the host, plus on-demand browser VS Code (`code-server`).
- Single-hop SSH jump host support with host key verification.

### Accounts and security

- Separate user and administrator roles with encrypted SSH credentials (master key stored outside the database) and an audit log.
- Two-step sign-in (TOTP and recovery codes), sign-in throttling, and immediate session termination when an account is disabled.
- Optional 30-day session recording and owner-authorised read-only watching.
- English and Chinese interface.

[0.3.0]: https://github.com/ihainan/corral/releases/tag/v0.3.0
[0.2.0]: https://github.com/ihainan/corral/releases/tag/v0.2.0
[0.1.0]: https://github.com/ihainan/corral/releases/tag/v0.1.0
