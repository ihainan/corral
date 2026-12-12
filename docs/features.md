**English** | [简体中文](zh-CN/features.md)

# Features

Corral holds persistent SSH connections on a gateway you control and serves both an agent workbench and a full terminal to the browser. Close a laptop, lock a phone, or switch devices: sessions remain running on your hosts and pick up where you left off.

## Agent Workbench

<p align="center">
  <img src="screenshots/agents-desktop.png" width="900" alt="Corral Agents page on desktop in light mode: eleven Claude Code and Codex agents grouped by needs you, working and idle, with helper agents nested under the lead agent; the lead agent's conversation open with collapsed tool calls, a changed-file summary, a running background command, the task list and the composer">
</p>

<p align="center">
  <img src="screenshots/changes-desktop.png" width="900" alt="The session side panel open on Changes: the two uncommitted files of the working tree with added and removed lines, beside the same agent's conversation">
</p>

- **Live agent list and tree (`herdr` and `tmux`)** — Collects running agents across all panes of open `herdr` and `tmux` sessions on Linux hosts (supporting Claude Code, Codex, OpenCode, Antigravity CLI, Devin CLI, and read-only Pi) with waiting-first grouping, pinning, filtering, parent–child subagent nesting (`herdr`), and background command tracking; unseen finished turns stay surfaced as **Done** (with still-running background tasks shown as secondary info and noted in completion alerts) until viewed, downgrading to **Working in the background** only afterward. Nested subagents whose latest turn finished but has not been viewed (`done`, including unseen failures) stay unfolded outside the idle fold until viewed, and collapsing a parent still keeps working, waiting, current/split, and unseen finished subagents visible while hiding seen idle subagents and background tasks. Claude Code context compaction on its own (idle auto-compaction or a manual `/compact`) does not count as a finished turn: no alert is sent and the agent stays idle, while a compaction that fails is reported as an error. For `tmux`, only sessions currently open in Corral are scanned, and open sessions with no detected agents appear under **Others**; see [Host Requirements and Capabilities](hosts.md).
- **Structured conversations** — Reads each agent's native session log over SSH (or via the optional `corrald` host helper) and renders turns with formatted answers, collapsed tool calls, per-turn file-change summaries and inline diffs, turn navigation, in-thread search, and Markdown export. Supports multiple agent tabs and side-by-side or top–bottom split views.
- **Direct interaction without stealing terminal focus** — Send prompts (with explicit **Queue** / **Steer** labels on working agents across desktop and mobile, and queued delivery for busy Codex targets during broadcast and review-comment sends), broadcast one message to multiple selected agents (disabling offline, read-only, waiting, or input-hidden targets with explicit reasons and showing per-agent sent/queued/rejected results), queue messages ("Interrupt and send"), stop a running turn, jump from either `herdr` or `tmux` agents straight to that agent's terminal pane, or answer permission and question cards directly without changing what another terminal tab displays. For Claude Code started from Corral on a host with an up-to-date `corrald`, both main-agent and subagent questions and approvals arrive as structured data and the answer goes back the same way, with no screen reading or keystrokes—multi-question cards mark unanswered tabs, live-sync edited custom answers, show completion progress, advance through remaining questions before submitting, and keep their bottom action and progress bar pinned while scrolling inside the dock; session-wide Codex approvals require a second tap to confirm; main-agent terminal dialogs stay open (first answer wins), and subagent requests wait on the web for a configurable hold before moving to the terminal (see [Operations](operations.md)). OpenCode 2.5+ on plain `tmux` hosts (without `herdr`) gets the same: a command waiting for approval or a question it asks shows in the thread, and its live terminal opens in the card to answer.
- **Composer, voice input, and agent actions** — Complete `@` files, `/` commands, and `$` skills; attach images, PDFs, or text files; keep unsent composer drafts per conversation in user-scoped local storage across tab closes (purged on sign-out while sent command history remains tab-only); dictate with configurable server-side speech-to-text (`CORRAL_SPEECH_*` or user settings) with cancel confirmation during transcription and overwrite protection for unhandled recordings or transcripts; switch models, reasoning effort, and permission modes; ask side questions (`/btw` on Claude Code); fork or rewind conversations; and launch or resume agents (including git worktrees) from the browser.
- **Session dock and workbench tools** — Inspect git branch, working-tree and base-branch diffs with line-level review comments (persisted per session, pane, and comparison scope, flagging changed lines on refresh, and sent back through an editable preview on the composer's send path), pull request status, pane processes, environment variables, task lists, context usage, cost, files, and a live pane terminal alongside the conversation. Includes icon-rail navigation, a command palette (`⌘K` / `Ctrl+K`), global waiting/working status bar, optional AI translation or summarization of thinking blocks (`CORRAL_AUX_LLM_*`), and Web Push or webhook alerts with separate **This device** vs. **All devices and webhooks** settings (pausing push while a conversation is open and visible on any device) plus quick-reply actions that surface failure reasons when opened.
- **Script API and `corralctl` CLI** — Issue scoped personal access tokens (`read` or `write`, SHA-256 hashed, per-token 120 req/min rate limit, administrator kill-switch) to inspect your own hosts, sessions, and agent conversations or send messages over `/api/v1` and the standalone `corralctl` CLI (`login`, `hosts`, `sessions`, `read`, `send`, `wait`); see [Script API](api.md).

### Git Worktree Recognition

Corral recognizes existing git worktrees across both `herdr` and `tmux` sessions without adding background polling or managing worktree lifecycles on disk:

- **Pick an existing worktree when starting an agent** — In the **New Agent** dialog, click **Existing worktrees** beside **Browse** to read `git worktree list` on demand for the current folder. Each entry shows its branch (or short detached commit hash), path, type badge (**Main checkout**, **Worktree**, **Locked**, or **Directory missing**), and any live agent currently running in that directory. Locked worktrees left behind after an agent exits are flagged and remain selectable so you can resume work in them; missing (`prunable`) entries are disabled.
- **Session info and agent list visibility** — When a session runs inside a linked worktree, the session info card adds a **Linked worktree** row with the main repository path, total worktree count, and a **Copy path** button, while `herdr` diagnostics display the main repository name and branch. The gateway also resolves newly observed agent working directories (including subdirectories and worktrees created by `herdr`, Codex, or `git worktree add`) asynchronously in the background in read-only per-host batches with a 30-minute cache and no periodic polling, attaches linked-worktree metadata to `herdr` and `tmux` agent summaries, and surfaces `worktree · repo` on the agent list's second line (yielding to higher-priority approval or error text, falling back to in-page cache and `.claude/worktrees` path conventions) without changing grouping.
- **Cross-worktree history filtering** — In the **Resume** tab, switching from **All folders** scopes search to the current folder (**This folder only**) or automatically expands to all checkouts of the same repository (**Current repo**) when multiple worktrees are detected, falling back to exact-folder matching otherwise. History search also checks both `herdr` and `tmux` sessions currently open in Corral when identifying already-running conversations (known limitation: `tmux` agents started outside Corral that Corral has not yet attached to or scanned do not appear as running in the resume list).
- **Read-only by design (no deletion)** — Corral intentionally does not delete, prune, unlock, or auto-clean worktrees, and leaves worktree creation to the agent (`claude -w`, `codex --worktree`) or `herdr`. Removing worktrees automatically or from a remote web UI risks discarding uncommitted changes; when you want to clean up a finished worktree, let the agent handle it or run `git worktree remove` directly in the terminal.

## Terminal and Hosts

<p align="center">
  <img src="screenshots/terminal-desktop.png" width="900" alt="Corral terminal on desktop in light mode: a herdr session with the lead agent and its two helpers side by side, the herdr workspace and agent list on the left, and session tabs for four hosts with waiting and working counts along the top">
</p>

<p align="center">
  <img src="screenshots/hosts-desktop.png" width="900" alt="Corral Hosts page on desktop: running sessions across the top, one with an agent waiting for approval, above the saved SSH hosts with their addresses and open sessions">
</p>

- **First-run getting started checklist and host readiness** — When no hosts are configured (or until the first host, readiness check, persistent session, and coding agent are in place), the Hosts page shows a live 4-step **Get started** checklist (plus an optional push notification note at the bottom) computed from real hosts, readiness probes, sessions, agents, and push status; it can be permanently hidden (stored in user preferences) and reopened anytime from the Hosts **Help** menu or **Settings → About**. Each host's **Readiness check** summarizes **Agent readiness** and the 6 readiness dimensions with detailed checks collapsed by default, while the Agents and Terminals empty states guide zero-host users straight to **Add your first host** and align next steps with host readiness.
- **Persistent sessions** — Lists existing `herdr` and `tmux` sessions when opening a host (restarting stopped `herdr` sessions on open), starts new sessions with goal-based descriptions (marking the recommended option for coding agents and showing live `herdr` vs. `tmux` session-name rules), or falls back to a plain shell. `herdr` and `tmux` sessions survive disconnects and gateway restarts and reattach automatically with saved credentials.
- **Multi-tab terminal** — Keeps up to 8 sessions connected at once with drag-to-reorder tabs, per-device tab positions, light/dark themes with mode 2031 sync, copy mode, OSC 52 host clipboard, and PWA keyboard shortcuts.
- **Files, port forwarding, and VS Code** — Built-in SFTP file browser (reachable directly via **Browse files** in the host menu as well as from terminals and the agent dock) with text/HTML/SVG previews and path insertion, drag-and-drop or pasted file uploads, private or shared HTTP port forwarding (`CORRAL_FORWARD_DOMAIN`), and on-demand VS Code in the browser (`code-server`).
- **Jump hosts, one-click `herdr`, and optional `corrald`** — Single-hop jump hosts with pinned host keys, one-click SHA-256-verified `herdr` installation without root or host internet access, and an optional user-consented Linux host helper daemon (`corrald`) over SSH-forwarded Unix sockets for immediate agent updates and lower SSH session channel usage.

## Phone and Tablet

<p align="center">
  <img src="screenshots/phone-hosts.png" width="260" alt="Corral Hosts view on a phone: running session cards with agent status above the saved hosts list, and the bottom navigation bar">
  <img src="screenshots/phone-agents.png" width="260" alt="Corral Agents list on a phone: the agent waiting for approval at the top, then working and idle agents">
  <img src="screenshots/phone-chat.png" width="260" alt="An agent conversation on a phone: a banner pointing to another agent that is waiting, the conversation with a running background command, the task list and the composer">
</p>

<p align="center">
  <img src="screenshots/phone-terminal.png" width="260" alt="Corral terminal on a phone: a shell on a server showing a branch's git log, status and changed files, above the touch key bar with Esc, Tab, Ctrl, Alt and arrow keys">
  <img src="screenshots/phone-reply.png" width="260" alt="Answering a permission prompt on a phone: the command to approve, the agent's choices as buttons, and a box for writing a different answer">
</p>

- **Mobile-first workbench** — Bottom navigation for Hosts, Agents, Keys, and Settings, full conversation reading, file-change lists, reply sheets, server-side voice dictation in the composer, and notification deep-links directly to waiting agents (install via Add to Home Screen on iOS/iPadOS for Web Push).
- **Touch terminal and gestures** — Soft keyboard with IME support, customizable touch key bar (Esc, Ctrl, Alt, Tab, arrows, F1–F12, custom macro sequences, long-press actions, and a Ctrl shortcut panel), two-finger swipe to switch sessions or `herdr` workspaces, pinch-to-resize font, and account-synced preferences.

## Team and Administration

<p align="center">
  <img src="screenshots/recordings.png" width="900" alt="Corral Recordings page: sessions being recorded now and earlier recordings grouped by day, with host, user, start time, length and size, and host, user and time filters">
</p>

<p align="center">
  <img src="screenshots/audit-log.png" width="900" alt="Corral Audit log page: timestamped entries for two users: finishing setup, adding hosts, opening sessions, creating an account and signing in, with user, kind and date filters">
</p>

- **Accounts, SSO, and policies** — Invitation links (with revocation) or direct account creation, per-user isolated hosts and SSH keys, two-step sign-in (TOTP with recovery codes), OpenID Connect SSO with group-based access and admin roles, administrator security policies (require TOTP, forbid saved SSH passwords), and live session management.
- **System settings, recordings, and audit log** — Runtime **Settings → System Settings** (under Administration, overridable and lockable via environment variables), optional asciicast v2 session recording with in-browser playback and retention/size caps, read-only live session watching, and filterable/exportable audit logs.
- **Subscription quota overview and bilingual UI** — Tracks subscription usage across hosts in a fixed-order, compact two-column card grid (with per-agent update-mode labels, a Refresh all action, average-pace usage forecasts for approaching/exhausting windows, and clickable status-bar relay indicators that open Subscriptions with a relay note): Claude Code reads its local cache with on-demand manual refresh capped at once per 15 minutes; Antigravity runs on-demand `agy -p /usage` and `/credits` capped at once per 15 minutes per host; OpenCode refreshes on page open when stale over 15 minutes or on manual click, capped at once per 5 minutes per host; Devin re-reads its local cache read-only capped at once per 5 minutes per host; and Codex reads session logs passively. Ships in English and Chinese.
