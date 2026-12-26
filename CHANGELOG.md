**English** | [简体中文](CHANGELOG.zh-CN.md)

# Changelog

Notable changes to Corral. Versions follow [Semantic Versioning](https://semver.org); before 1.0, a minor version may change configuration or behaviour (noted here when it does). Earlier releases (`0.1.0`–`0.3.0`) are in the [Changelog Archive](docs/changelog-archive.md).

## [Unreleased]

### 2026-12-26

- **Agent-centric workbench as default home with cold-start onboarding**: Signing in now lands directly on the Agents workbench (configurable back to **Hosts** under Settings), featuring an inline first-server connection card with one-time password SSH key installation, a standalone temporary SSH terminal for one-off access without saving hosts, and blank **New conversation** draft tabs.
- **Multi-parent Focus Inbox and Host Project Tree**: Switch the sidebar between **Focus Inbox** (aggregating pending approvals, questions, and outcomes across parent conversations with cross-device snooze and wake synchronization) and a virtualized **Host Project Tree**, backed by lightweight zero-PTY discovery of running `herdr` and `tmux` sessions that keeps plain shells neatly on **Terminals**.
- **Single-controller lease for multi-device embedded terminals**: Multiple devices can now open the same embedded `herdr` pane simultaneously without conflict—one device holds active control while others watch read-only with all input, resize, and terminal auto-reply traffic blocked, plus one-click **Take control** and **Release control** actions.
- **Mobile single-hand round-trip and dedicated Terminals tab**: Narrow phone screens now include a 4-tab bottom bar (**Agents**, **Terminals**, **Hosts**, **Settings**), a thumb-zone **+** button on the Agents list, a dedicated mobile **Terminals** list for active and discovered shells, and instant in-place **Chat | Terminal** switching that preserves unsent drafts and scroll position.
- **Collapsible right context panel, compact port preview chips, and quiet quota popover**: The right auxiliary panel now opens on demand with three-scope **Changes** (**This turn**, **Working tree**, and base-branch diffs), **Files** with folder pinning, and a side-by-side **Terminal**; active port forwards appear as compact `:port` preview chips in the conversation header; the bottom status bar condenses quota into a quiet remaining-percentage chip with a detail and refresh popover; and the command palette adds quick workbench view, draft-tab, context-panel, and temporary-terminal commands.

### 2026-12-23

- **New border collie brand identity and optical-size app icons**: Replaced the product mark, favicon, PWA icons, and alert icons with the pure-white border collie icon featuring a brand-blue herding bandana and two optical-size paths for crisp 16–32 px favicons and large displays, plus frameless light and dark horizontal lockups in `docs/brand/` and the README.
- **Dedicated collapsible Exited group in the Agents sidebar**: In the default status grouping, normal exits and viewed error exits now collect in a standalone **Exited** section that starts collapsed by default, while unviewed error exits stay in **Needs you** until inspected.
- **Accurate pending-message attribution, zero-turn auto-retry, and safe draft pull-back**: Pending prompts stay accurately attributed to their target pane; during a new session's initial zero-turn setup, an eligible single pending prompt automatically retries once after identity checks pass; and an eligible single unsent draft (Claude Code, Codex, Antigravity CLI) can be safely pulled back into the composer without losing edits.
- **Faster tab switching and initial load**: Added a React `<Activity>` warm pool for preview tabs, stale-while-revalidate caches for session data, and on-demand bundle splitting for heavy views to speed up first paint and tab switching.

### 2026-12-22

- **Antigravity CLI chat compatibility and narrow-screen support**: All 10 tool approval types (including URL access, MCP tool calls, and remote debugging), question cards without trailing question marks, permission mode switching, queued messages, and non-tool dialogs now work directly in Chat Mode down to 36–48 column phone viewports.
- **Faster typing, scrolling, and long-session streaming**: Isolated composer typing state, windowed long conversation threads, unified session metadata polling, throttled background database checks, and GPU-composited status animations eliminate typing lag and periodic frame drops across multi-tab workspaces.
- **In-app What's New dialog and dated changelog**: Clicking **Changelog** in the update toast or **Settings → About** now opens an in-app summary of the latest update first, and `CHANGELOG.md` groups recent updates by date with older releases moved to the [Changelog Archive](docs/changelog-archive.md).

### 2026-12-19 – 2026-12-21

- **Richer Antigravity CLI conversations**: Task steps, generated artifacts, media carousels, and swarm status cards render directly in the conversation view, with subagent drawer navigation matching Claude Code.
- **Stricter approval verification for Claude Code and Codex**: Structured and screen-based approval cards cross-check the pending call ID and live terminal prompt before sending any key, refusing to act if the prompt has changed or wrapped unexpectedly.
- **Single primary composer action button**: The composer now uses one clear Send, Queue, Steer, or Stop button while keeping secondary actions such as immediate send or interruption available via long press or right click.
- **Deduplicated background-work indicators**: Background task status appears once cleanly between the conversation header and composer instead of repeating the same running step and stop control in multiple bars.
- **Unified session names and mux badges**: Running sessions across the Hosts list, Agents sidebar, and tab bar now show consistent session names with a single trailing `herdr` or `tmux` badge.
- **Button-aligned desktop popovers and menus**: Dropdown menus, composer selectors, and status popovers align flush with their trigger buttons on desktop viewports without drifting or clipping.

### 2026-12-15 – 2026-12-18

- **Opt-in Devin command approval cards**: Host Settings adds an opt-in **Handle Devin command approvals in Corral** toggle with a clear consent prompt, bringing structured command approval cards and execution outcomes directly into Chat Mode.
- **Redesigned New Agent dialog**: A single keyboard-first **New Agent** dialog provides side-by-side **Model** and **Thinking level** pickers, resolves the host's actual default model when left blank, runs pre-launch readiness checks, and lets you create a new `herdr` or `tmux` session inline.
- **Full conversation history search and preview**: The **History** tab lists past conversations across all five agents grouped by day with filtering, full-text search, conversation previews, and one-click resuming or forking.
- **Sanitised inline HTML in Markdown previews**: README and Markdown file previews safely render centered headers, badge rows, theme-aware images, and collapsible details blocks while stripping scripts and unsafe links.
- **Opt-in exited-agent tracking**: Setting `CORRAL_EXITED_AGENTS` keeps recently exited agents visible in the sidebar so you can inspect their final output or restart them without hunting through terminal history.
- **Read-only fallback cards for unverifiable approvals**: When an agent's pending approval cannot be matched safely by call ID, Corral displays a read-only summary card with an **Open terminal** button instead of guessing keystrokes.
- **Removed quick-approve buttons from OS push banners**: Approval push notifications now open the conversation card for review instead of offering one-tap **Allow** buttons directly inside system banners.

### 2026-12-10 – 2026-12-14

- **Turn-end summaries and live running status bar**: Completed turns show concise tool and file-diff summaries, and a single status bar above the composer displays the agent's current action while it is working.
- **Needs you reason tags and Mark as unread**: Waiting agents display why they need attention (such as approval, question, or finished), and each user can mark any conversation as unread to come back to it later.
- **Diagnostic admin alerts and Audit log tabs**: Administrators receive grouped diagnostic alerts for repeated terminal fallbacks or answer-card refusals, with dedicated **Audit log** tabs to inspect patterns and export test fixtures.
- **First-run onboarding and host readiness checks**: The Hosts page adds a **Get started** checklist and a prominent **+ New session** button, while Host Diagnostics adds a one-click **Readiness check** covering SSH, multiplexers, and agent CLIs.
- **Automatic startup retry on brief disconnects**: Opening Corral during a gateway restart or transient network blip now retries startup automatically instead of stranding the page on an error screen.
- **Git worktree badges and Claude Code message names**: Agents running inside linked git worktrees automatically show a worktree badge, and Claude Code session details display a copyable **Message name** alongside the session ID.
- **Local CLI recovery commands**: Added `corral reset-password`, `corral reset-vapid`, and `corral genkey` for local account recovery, Web Push key rotation, and master-key generation.
- **First-time SSO administrator setup and in-app docs**: Deployments with local login disabled can complete initial administrator setup via SSO, and **Settings → About** links directly to Getting Started, Host Requirements, FAQ, and Changelog.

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

- **Database migrations are one-way.** This release advances the SQLite schema for `corrald` scope history and personal access tokens; downgrading to a previous gateway binary after upgrading fails with `database too new`. Rolling back requires restoring the pre-upgrade database backup (see [Operations](docs/operations.md)).

### Added

- **Line-level review comments in Changes**: Click a line number on desktop (or tap a diff line then **Comment** on phone/tablet) to annotate added, deleted, or context lines and send all review notes together in one editable message.
- **Multi-agent broadcast**: Select multiple eligible agents from the Agents list toolbar and send one message across all of them with per-target sent, queued, or skipped results.
- **Structured OpenCode 2.x approval and question cards**: Hosts with updated `corrald` surface OpenCode permission prompts and question forms as structured cards, falling back to screen cards for standalone or older servers (see [Operations](docs/operations.md)).
- **Structured Codex approval and question cards**: Hosts with updated `corrald` connect to Codex's local app-server daemon to show structured command approvals, file diffs, and questions, falling back to the terminal when daemon mode is disabled.
- **Personal access tokens and `corralctl` CLI**: Users can manage scoped, expiring Bearer tokens under **Settings → Account & Security → Access tokens** for the `/api/v1` API and the standalone `corralctl` CLI (see [API reference](docs/api.md)).
- **Claude Code plan confirmation cards**: Main-agent `ExitPlanMode` requests render the Markdown plan with mode-aware approval options, **Keep planning** feedback, and **Move to terminal**.
- **Claude Code subagent approval cards**: Pending subagent approval and question requests appear with subagent attribution, a configurable web hold timer, and a **Move to terminal** button.
- **Structured Claude Code main-agent hook channel**: Corral launches Claude Code with an inline permission hook on updated hosts so questions and tool approvals arrive as structured cards without modifying user config files.
- **Answer-card refusal audit tab**: Administrators can inspect recent answer-card refusals under **Audit log → Answer card refusals** to diagnose prompt-matching failures.
- **Automatic gateway session reconnection**: Dropped `tmux` and `herdr` sessions automatically reconnect with backoff up to `CORRAL_RECONNECT_WINDOW`, keeping agents visible as **Reconnecting** and isolating unsent input across disconnects.
- **Custom `tmux` sockets per host**: Configure a `-L` socket name or `-S` socket path under **Edit host → Advanced → tmux socket** for all `tmux` operations on that host.
- **Arbitrary `tmux` session names**: List, open, rename, and restore `tmux` sessions with spaces, symbols, or non-ASCII names up to 256 UTF-8 bytes, addressed safely by session ID.
- **Searchable full `tmux` session picker**: The host open picker now lists every `tmux` session with search and **Show more** pagination instead of capping at the first 100.
- **Static analysis CI gate**: Added `make lint` (`staticcheck`) to local checks and CI.

### Changed

- **Clearer origin-mismatch errors**: Same-origin failures (`403 bad_origin`) now explain how to align the browser URL with `CORRAL_PUBLIC_URL` in both the UI and server logs.
- **Unified terminal screen parsing**: Aligned decorative-line recognition, heredoc command preservation, and wrapped key-hint parsing across the web app, gateway, and `corrald`.
- **Dependency and security updates**: Updated Go, SQLite, `go-jose`, Vite, `highlight.js`, Alpine base image, and GitHub Actions dependencies to patched releases.
- **Plain-language helper daemon update prompts**: `corrald` update confirmations name the host and explain new permissions in plain words, with dated release notes for every build.
- **Consistent desktop button sizing**: Host capability, diagnostics, and subagent wait controls now match Settings page button sizing with a mouse while keeping 44 px touch targets on touch screens.
- **Distinct Claude Code `!` shell cards**: Interactive `!` shell commands render in a right-aligned terminal card pairing the command with stdout, stderr, and collapsible long output.
- **Risk-tiered `corrald` auto-updates**: Low-risk read-only manifest additions update automatically with a notice banner, while wider permissions continue to require explicit user confirmation.
- **Semantic prompt verification for Claude Code**: Screen-based answer cards combine the pending tool call ID with a semantic prompt fingerprint so live timers and status bars no longer trigger false refusals.
- **Step-by-step key verification and clearer refusal messages**: Closed-loop key checking verifies each menu transition before pressing Enter and reports specific reasons when a card cannot be answered.
- **Automatic `tmux` prefix key refresh**: The `tmux` shortcut panel refreshes the session's prefix key when opened or refocused so custom prefix changes take effect automatically.

### Fixed

- **Stable `herdr` pane changes**: Opening or closing `herdr` panes no longer briefly shows the session as disconnected while the watcher rebuilds its subscription.
- **Slow-body request protection**: Slow HTTP request bodies are now timed out and closed after 30 seconds while keeping WebSockets, authenticated uploads, speech transcription, and port-forwarding streams unaffected.
- **Safer multiline terminal paste**: The terminal composer now asks for confirmation before inserting multiline text whenever the active program might execute lines immediately.
- **Hidden Devin initial prompts**: Starting Devin with an initial prompt delivers it over stdin after startup instead of exposing it on the remote process command line.
- **Pane-bound reconnect input queue**: Queued terminal input during reconnects is verified against the active foreground pane and discarded with a notice if the pane changed.
- **Hardened host quota scripts and `corrald` installs**: Verified symlink ownership on quota scripts, re-verified staged `corrald` checksums, isolated cloned hosts sharing NFS home directories, and bounded gateway approval queues.
- **Immediate token revocation and bounded login throttling**: Disabling a user immediately revokes all personal access tokens, and login rate-limit tables enforce memory bounds without allowing username enumeration or bypasses.
- **Safer screen fallback and Codex diff approvals**: Tightened wrapped-line verification on Claude Code fallbacks, failed closed when semantic verification is unavailable, and blocked web approval on truncated oversized Codex diffs.
- **Informed consent for organization-default thought translation**: Users who have not set personal preferences now see a clear opt-in prompt before thinking text is sent to an organization default auxiliary model, with per-user dismissal state.
- **Pinned multi-agent broadcast targets**: Broadcasts verify each target agent's identity before sending so a replaced agent is safely skipped instead of receiving another agent's message.
- **Safer session picker and link rendering**: Stale picker lists prompt for confirmation instead of auto-opening a plain shell, policy-rejected links render as plain text, and malformed terminal WebSocket frames are ignored safely.
- **Full-screen agent input and `corrald` replacement**: Messages to full-screen agents in `herdr` now inspect the live screen when scrollback is empty, and replacing `corrald` with an older gateway version persists across restarts.
- **Released subagent screen cards**: Claude Code subagent requests moved to the terminal can still be answered from an attributed screen card with tool and agent-type verification.
- **Per-session `tmux` socket isolation**: Editing a host's `tmux` socket only affects newly opened sessions, preserving full untruncated session names and preventing stale picker mismatches.

[Unreleased]: https://github.com/ihainan/corral/compare/v0.4.1...HEAD
[0.4.1]: https://github.com/ihainan/corral/releases/tag/v0.4.1
[0.4.0]: https://github.com/ihainan/corral/releases/tag/v0.4.0
