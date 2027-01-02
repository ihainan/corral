import type { HerdrAgent, SessionInfo } from '../api'
import { readAskScreen } from './askScreen'
import { asksQuestion, choices, codexAsk, devinAsk, promptBlock, question } from './menu'

// Pure formatting helpers for tmux per-pane agent rows (sidebar, PhoneList,
// conversation header, tabs, command palette) — tested directly in
// web/scripts/test-tmux-agents.mjs without React or DOM dependencies.

const HOME_DIR_RE = /^(?:\/home\/[^/]+|\/Users\/[^/]+|\/root)$/
const CD_PREFIX_RE = /^cd\s+(?:"[^"]*"|'[^']*'|[^\s&;|]+)\s*&&\s*/
const GUTTER_RE = /^(\s*)│ ?/
const GENERIC_PROCEED_RE = /^(?:Do|Would) you (?:want|like) to proceed\?$/i
const USER_HOST_PATH_TITLE_RE = /^[a-zA-Z0-9._-]+@[a-zA-Z0-9._-]+:\s*(?:~(?:\/.*)?|\/(?!\/).*)$/
const HOST_PATH_TITLE_RE = /^([a-zA-Z0-9][a-zA-Z0-9._-]*):\s*(~(?:\/.*)?|\/(?!\/).*)$/
const COMMIT_PREFIX_RE = /^(?:feat|fix|docs|style|refactor|perf|test|build|ci|chore|revert|wip)$/i
const MAX_WAIT_DETAIL = 120

// Directory label for tmux row fallback: last path component, or "~" for a
// user's home directory (empty only when cwd is empty).
export function tmuxCwdName(cwd?: string): string {
  const raw = (cwd ?? '').trim()
  if (!raw) return ''
  if (raw === '~') return '~'
  const p = raw.replace(/\/+$/, '')
  if (!p) return '/'
  if (HOME_DIR_RE.test(p)) return '~'
  return p.slice(p.lastIndexOf('/') + 1)
}

// Whether a tmux pane title is just tmux's default short hostname (#{host_short}).
export function isTmuxHostTitle(title?: string, hostShort?: string): boolean {
  const t = (title ?? '').trim()
  const hs = (hostShort ?? '').trim()
  return !!t && !!hs && t.toLowerCase() === hs.toLowerCase()
}

// Whether a pane/session title is an uninformative shell default title such as
// tmux's #{host_short}, bare "~", "user@host: ~/dir", or "host: ~" / "host: /dir".
// Preserves URLs ("https://...") and conventional commit prefixes ("fix: /api/auth").
export function isDefaultShellTitle(title?: string, hostShort?: string): boolean {
  const t = (title ?? '').trim()
  if (!t) return false
  if (isTmuxHostTitle(t, hostShort)) return true
  if (t === '~') return true
  if (USER_HOST_PATH_TITLE_RE.test(t)) return true
  const m = HOST_PATH_TITLE_RE.exec(t)
  if (m) {
    const [, host, path] = m
    if (path.startsWith('~')) return true
    if (isTmuxHostTitle(host, hostShort)) return true
    if (!COMMIT_PREFIX_RE.test(host)) return true
  }
  return false
}

// Return a session title only when it adds real information beyond `which`,
// `hostName`, and default shell/tmux titles.
export function usefulSessionTitle(
  title: string | undefined,
  opts?: { which?: string; hostName?: string; hostShort?: string },
): string {
  const t = (title ?? '').trim()
  if (!t) return ''
  if (opts?.which && t === opts.which.trim()) return ''
  if (opts?.hostName && t === opts.hostName.trim()) return ''
  if (isDefaultShellTitle(t, opts?.hostShort)) return ''
  return t
}

// Join subtitle parts with " · ", omitting empty strings, internal duplicates,
// and any part already present as the row title or one of its " · "-separated segments.
export function dedupeRowSubtitle(title: string, parts: ReadonlyArray<string | undefined>): string {
  const seen = new Set<string>()
  const trimmedTitle = title.trim()
  if (trimmedTitle) {
    seen.add(trimmedTitle)
    for (const seg of trimmedTitle.split(' · ')) {
      const s = seg.trim()
      if (s) seen.add(s)
    }
  }
  const out: string[] = []
  for (const raw of parts) {
    const p = (raw ?? '').trim()
    if (!p || seen.has(p)) continue
    seen.add(p)
    out.push(p)
  }
  return out.join(' · ')
}

// Whether a tmux window was explicitly named by the user rather than
// auto-named by tmux's automatic-rename option.
export function isExplicitTmuxWindow(opts: {
  windowName?: string
  autoRename?: boolean
  currentCmd?: string
}): boolean {
  const name = (opts.windowName ?? '').trim()
  if (!name || name === '~') return false
  if (opts.autoRename === true) return false
  if (opts.autoRename === false) return true
  const cmd = (opts.currentCmd ?? '').trim()
  return !cmd || name !== cmd
}

// Canonical identity of the tmux session a row belongs to, used to scope
// duplicate-title disambiguation to rows within the same tmux session.
export function tmuxSessionGroupKey(
  s: Pick<SessionInfo, 'id' | 'host_id' | 'mux_session' | 'meta'>,
): string {
  const m = s.meta?.t === 'tmux' ? s.meta : undefined
  return `${s.host_id}|${m?.socket_path ?? ''}|${m?.server_pid ?? ''}|${m?.session_id || m?.session || s.mux_session || s.id}`
}

// Human-friendly display name for a known agent CLI program.
export function agentDisplayName(agent?: string): string {
  const s = (agent ?? '').trim()
  if (!s) return ''
  const low = s.toLowerCase()
  if (/^claude(?:[-_]|$)/.test(low)) return 'Claude Code'
  if (/^codex(?:[-_]|$)/.test(low)) return 'Codex'
  if (/^opencode(?:[-_]|$)/.test(low)) return 'OpenCode'
  if (/^(?:agy|antigravity)(?:[-_]|$)/.test(low)) return 'Antigravity'
  if (/^devin(?:[-_]|$)/.test(low)) return 'Devin'
  if (/^pi(?:[-_]|$)/.test(low)) return 'pi'
  return s
}

// Non-home directory basename: returns '' for empty, "~", or user home dirs
// ("/home/alice", "/Users/bob", "/root") so account names never masquerade as
// work titles.
export function nonHomeDirName(cwd?: string): string {
  const raw = (cwd ?? '').trim()
  if (!raw || raw === '~') return ''
  const p = raw.replace(/\/+$/, '')
  if (!p || HOME_DIR_RE.test(p)) return ''
  return p.slice(p.lastIndexOf('/') + 1)
}

// Unified fallback agent title before a conversation title is known:
// "<folder> · <Agent Type>" (e.g. "acme-api · Claude Code"), or "<Agent Type>"
// when running in the home directory (never bare "~", "alice", or raw "claude").
export function fallbackAgentTitle(cwd?: string, agent?: string): string {
  const dir = nonHomeDirName(cwd)
  const prog = agentDisplayName(agent)
  if (dir && prog) return `${dir} · ${prog}`
  return dir || prog
}

// Unified herdr agent title precedence (matching sidebarHerdrTitle in peerSender.ts):
// custom pane label -> same-workspace child's own title -> workspace name -> said fallback.
export function herdrRowTitle(p: {
  ws?: string
  label?: string
  agentName?: string
  agent?: string
  said: string
  named?: boolean
  sameWsParent?: boolean
}): string {
  const ws = p.ws && p.ws !== '~' ? p.ws : ''
  const own = p.label ?? ''
  const agentName = p.agentName ?? ''
  const named = p.named ?? true
  if (p.sameWsParent && !own) {
    return (named && p.said) || agentName || p.agent || p.said
  }
  if (!ws && !own) return p.said
  return own || ws
}

// Title provenance so HostProjectTree / Tabs / Conversation Header know
// whether a title came from an explicit user/workspace/session/window name or a
// synthesized fallback ("<dir> · <Agent>").
export type TitleSource = 'label' | 'workspace' | 'session' | 'tmux_window' | 'fallback'

const GENERIC_TMUX_WINDOW_NAMES = new Set([
  'bash',
  'zsh',
  'sh',
  'fish',
  'tmux',
  'herdr',
  'main',
  'default',
  'term',
  'terminal',
  'claude',
  'claude code',
  'codex',
  'opencode',
  'agy',
  'antigravity',
  'devin',
  'pi',
])

// Title priority for a tmux agent row:
//   1. Agent's own session title (thread_title / log title / non-default pane title)
//   2. Explicit non-generic user-named tmux window (e.g. "deploy-hotfix")
//   3. Fallback "<folder> · <Agent Type>" (or "<Agent Type>" for home directory)
export function tmuxRowTitleWithSource(input: {
  sessionTitle?: string
  windowName?: string
  autoRename?: boolean
  currentCmd?: string
  cwd?: string
  agent: string
}): { title: string; titleSource: TitleSource } {
  const st = (input.sessionTitle ?? '').trim()
  if (st) return { title: st, titleSource: 'session' }
  if (
    isExplicitTmuxWindow({
      windowName: input.windowName,
      autoRename: input.autoRename,
      currentCmd: input.currentCmd,
    })
  ) {
    const wn = (input.windowName ?? '').trim()
    if (wn && !GENERIC_TMUX_WINDOW_NAMES.has(wn.toLowerCase())) {
      return { title: wn, titleSource: 'tmux_window' }
    }
  }
  return {
    title: fallbackAgentTitle(input.cwd, input.agent) || tmuxCwdName(input.cwd) || input.agent,
    titleSource: 'fallback',
  }
}

export function tmuxRowTitle(input: {
  sessionTitle?: string
  windowName?: string
  autoRename?: boolean
  currentCmd?: string
  cwd?: string
  agent: string
}): string {
  return tmuxRowTitleWithSource(input).title
}

export interface TmuxLabelInput {
  key: string
  sessionKey: string
  hostName: string
  sessionName: string
  hostShort?: string
  windowName?: string
  windowIndex?: number
  autoRename?: boolean
  paneId: string
  paneIndex?: number
  currentCmd?: string
  agent: string
  cwd: string
  // Cleaned pane title (after stripping spinners, launch commands, bare_title,
  // and default host_short).
  paneTitle: string
  // Agent's own session title (thread_title / cached log title / paneTitle).
  sessionTitle: string
}

// Resolve { title, where } for all tmux AgentRow entries at once so duplicate
// titles within the same tmux session get distinguishing info placed FIRST in
// `where` (preventing narrow sidebars from truncating it away).
export function resolveTmuxRowLabels(
  items: ReadonlyArray<TmuxLabelInput>,
  opts: { hosts: number; hasAgentIcon?: (agent: string) => boolean },
): Map<string, { title: string; where: string }> {
  type Prepared = {
    item: TmuxLabelInput
    title: string
    explicitWin: string
    pTitle: string
    dupKey: string
  }

  const prepared: Prepared[] = []
  const groups = new Map<string, Prepared[]>()

  for (const item of items) {
    const title = tmuxRowTitle({
      sessionTitle: item.sessionTitle,
      windowName: item.windowName,
      autoRename: item.autoRename,
      currentCmd: item.currentCmd,
      cwd: item.cwd,
      agent: item.agent,
    })
    const explicitWin = isExplicitTmuxWindow({
      windowName: item.windowName,
      autoRename: item.autoRename,
      currentCmd: item.currentCmd,
    })
      ? (item.windowName ?? '').trim()
      : ''
    const rawPaneTitle = (item.paneTitle ?? '').trim()
    const pTitle =
      rawPaneTitle && rawPaneTitle !== title && !isDefaultShellTitle(rawPaneTitle, item.hostShort)
        ? rawPaneTitle
        : ''
    const dupKey = `${item.sessionKey}\x00${title}`
    const entry: Prepared = { item, title, explicitWin, pTitle, dupKey }
    prepared.push(entry)
    const list = groups.get(dupKey)
    if (list) list.push(entry)
    else groups.set(dupKey, [entry])
  }

  const out = new Map<string, { title: string; where: string }>()
  for (const entry of prepared) {
    const { item, title, explicitWin, pTitle, dupKey } = entry
    const host = opts.hosts > 1 ? item.hostName : ''
    const tmuxSess = item.sessionName && item.sessionName !== title ? item.sessionName : ''
    const winRef = explicitWin && explicitWin !== title && explicitWin !== tmuxSess ? explicitWin : ''
    const unknownAgent = opts.hasAgentIcon?.(item.agent) ? '' : item.agent
    const group = groups.get(dupKey)!

    if (group.length <= 1) {
      out.set(item.key, { title, where: dedupeRowSubtitle(title, [host, tmuxSess, winRef, pTitle, unknownAgent]) })
      continue
    }

    // Duplicate titles in the same tmux session: choose the most informative
    // unique distinguisher and place it FIRST so narrow lists never clip it.
    const pTitleCount = pTitle ? group.filter((g) => g.pTitle === pTitle).length : 0
    const winCount = explicitWin ? group.filter((g) => g.explicitWin === explicitWin).length : 0
    let distinguisher = ''
    let winIncluded = false
    let pTitleIncluded = false

    if (pTitle && pTitleCount === 1) {
      distinguisher = pTitle
      pTitleIncluded = true
    } else if (explicitWin && explicitWin !== title && winCount === 1) {
      distinguisher = explicitWin
      winIncluded = true
    } else {
      const winBase = explicitWin || (item.windowIndex !== undefined ? String(item.windowIndex) : '')
      if (winBase && item.paneIndex !== undefined) {
        distinguisher = `${winBase}.${item.paneIndex}`
        winIncluded = !!explicitWin
      } else if (explicitWin) {
        distinguisher = `${explicitWin} ${item.paneId}`
        winIncluded = true
      } else {
        distinguisher = item.paneId
      }
    }

    out.set(item.key, {
      title,
      where: dedupeRowSubtitle(title, [
        distinguisher,
        host,
        tmuxSess,
        winIncluded ? '' : winRef,
        pTitleIncluded ? '' : pTitle,
        unknownAgent,
      ]),
    })
  }

  return out
}

// Helper for palette / single-row contexts that only need one tmux row's subtitle.
export function tmuxSingleSubtitle(opts: {
  hostName?: string
  sessionName?: string
  windowName?: string
  autoRename?: boolean
  currentCmd?: string
  title?: string
}): string {
  const title = (opts.title ?? '').trim()
  const sess = (opts.sessionName ?? '').trim()
  const explicitWin = isExplicitTmuxWindow({
    windowName: opts.windowName,
    autoRename: opts.autoRename,
    currentCmd: opts.currentCmd,
  })
    ? (opts.windowName ?? '').trim()
    : ''
  return dedupeRowSubtitle(title, [
    opts.hostName ?? '',
    sess && sess !== title ? sess : '',
    explicitWin && explicitWin !== title && explicitWin !== sess ? explicitWin : '',
  ])
}

// Waiting-explanation line helpers -----------------------------------------

export interface TmuxWaitFormatter {
  waitApprove: (s: string) => string
  waitAnswer: (s: string) => string
  questionText: (q: string) => string
  waitKindLabel: (kind: string) => string
}

function clipDetail(s: string): string {
  const flat = s.replace(/\s+/g, ' ').trim()
  if (!flat) return ''
  return flat.length > MAX_WAIT_DETAIL ? flat.slice(0, MAX_WAIT_DETAIL - 1) + '…' : flat
}

function firstPromptLine(lines: string[], stripCd: boolean): string {
  for (const raw of lines) {
    let l = raw.replace(GUTTER_RE, '').trim()
    if (!l) continue
    if (stripCd) l = l.replace(CD_PREFIX_RE, '').trim()
    if (l) return l
  }
  return ''
}

// Extract a concise waiting explanation from a terminal screen snapshot that
// was already read (e.g. by InlineReply / ReplyDialog). Returns "" when no
// actionable approval/question prompt is recognized.
export function tmuxWaitTextFromScreen(
  text: string | undefined,
  agent: string | undefined,
  fmt: TmuxWaitFormatter,
): string {
  if (!text || !text.trim()) return ''

  const ask = readAskScreen(text)
  if (ask.kind === 'question' && ask.question) {
    return fmt.waitAnswer(clipDetail(ask.question))
  }
  if (ask.kind === 'plan') {
    return fmt.waitKindLabel('plan')
  }

  const cx = codexAsk(text)
  if (cx) {
    if (cx.kind === 'question' && cx.question) {
      return fmt.waitAnswer(clipDetail(cx.question))
    }
    if (cx.kind === 'run') {
      const dollarLine = cx.lines.find((l) => /^\s*\$\s+/.test(l))
      const rawCmd = dollarLine
        ? dollarLine.replace(/^\s*\$\s+/, '').replace(CD_PREFIX_RE, '').trim()
        : (cx.lines.find((l) => l.trim() && !/^(?:Environment|Reason|Permission rule):/i.test(l.trim())) ?? '').trim()
      if (rawCmd) return fmt.waitApprove(clipDetail(rawCmd))
    }
    if (cx.kind === 'edits') {
      const dest = cx.lines.find((l) => /^Destination:\s*/i.test(l.trim()))
      const desc = cx.lines.find((l) => /^Description:\s*/i.test(l.trim()))
      const raw = dest
        ? dest.trim().replace(/^Destination:\s*/i, '')
        : desc
          ? desc.trim().replace(/^Description:\s*/i, '')
          : (cx.lines.find((l) => l.trim()) ?? '')
      if (raw.trim()) return fmt.waitApprove(clipDetail(raw))
    }
    if (cx.kind === 'trust' || cx.kind === 'update' || cx.kind === 'migration' || cx.kind === 'relogin' || cx.kind === 'notice') {
      const q = clipDetail(fmt.questionText(cx.question))
      if (q) return q
    }
  }

  const dv = devinAsk(text)
  if (dv) {
    if (dv.kind === 'exec') {
      const dollarLine = dv.lines.find((l) => /^\s*\$\s+/.test(l))
      const cmd = dollarLine ? dollarLine.replace(/^\s*\$\s+/, '').replace(CD_PREFIX_RE, '').trim() : dv.title
      if (cmd) return fmt.waitApprove(clipDetail(cmd))
    } else if (dv.title) {
      return fmt.waitApprove(clipDetail(dv.title))
    }
  }

  const block = promptBlock(text)
  if (block) {
    if (block.nonToolKind && block.question) {
      const q = clipDetail(fmt.questionText(block.question))
      if (q) return q
    }
    const isBash = /^Bash command$/i.test(block.head)
    const line = firstPromptLine(block.lines, isBash)
    if (line) return fmt.waitApprove(clipDetail(line))
    if (block.clipped) return fmt.waitKindLabel('approve')
  }

  if (choices(text, agent).length > 0) {
    const q = question(text)
    if (q) {
      if (asksQuestion(text)) return fmt.waitAnswer(clipDetail(q))
      if (!GENERIC_PROCEED_RE.test(q.trim())) return clipDetail(fmt.questionText(q))
    }
  }

  return ''
}

// Fallback waiting explanation derived solely from conversation locate's
// `waitingFor` or the watcher's classified `wait_kind` (never returns generic
// "Waiting for you" so rows without specific wait metadata stay clean).
export function tmuxWaitTextFromKind(
  opts: { waitingFor?: string; waitKind?: string },
  fmt: TmuxWaitFormatter,
): string {
  const wf = (opts.waitingFor ?? '').trim().toLowerCase()
  let kind = ''
  if (wf === 'input needed') {
    kind = 'question'
  } else if (wf === 'permission prompt' || wf === 'sandbox request' || wf === 'worker request') {
    kind = 'approve'
  } else if (opts.waitKind && opts.waitKind !== 'waiting') {
    kind = opts.waitKind
  }
  if (kind === 'approve' || kind === 'question' || kind === 'plan' || kind === 'confirm' || kind === 'relogin') {
    return fmt.waitKindLabel(kind)
  }
  return ''
}

// Combined second-line waiting text for a blocked tmux row (after log-based
// glanceOf): prefers cached screen prompt detail, falls back to waitingFor /
// wait_kind classification, or "" when nothing concrete is known.
export function tmuxWaitingNow(
  opts: {
    screenText?: string
    agent?: string
    waitingFor?: string
    waitKind?: string
  },
  fmt: TmuxWaitFormatter,
): string {
  const fromScreen = tmuxWaitTextFromScreen(opts.screenText, opts.agent, fmt)
  if (fromScreen) return fromScreen
  return tmuxWaitTextFromKind({ waitingFor: opts.waitingFor, waitKind: opts.waitKind }, fmt)
}

export type TmuxAgentLike = Pick<HerdrAgent, 'agent' | 'title' | 'cwd' | 'thread_title' | 'bare_title'>
