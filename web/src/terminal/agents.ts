import { useEffect, useState } from 'react'
import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'
import type { ExitedAgentItem } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, isRetryableBootError } from '../loadRetry'
import { getPrefs, usePrefs } from '../prefs'
import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'
import { agentsNextPollDelay, allVisibleHostsCovered, createAgentsHintCoalescer } from './pushEventsLogic'
import { agentKey, parseStableSessionIdentity, resolveAgentDeepLink } from './sessionName'
import { createHerdrGenTracker, herdrSummaryFingerprint, resolveAgentDisplayStatus, resolveHerdrKeptOverlay, type KeptConvoOverlayLike } from './sideState'
import { fallbackAgentTitle, herdrRowTitle, isDefaultShellTitle, tmuxRowTitle } from './tmuxRow'

// The agents of the sessions the gateway has open, as the Agents page and
// the conversation view's list show them: what herdr reports for each herdr
// session (each agent once, however many tabs show its session), the
// tmux sessions apart (herdr's state is all there is to go by).

export type AgentStatus = 'blocked' | 'working' | 'done' | 'idle' | 'unknown'
export const STATUS_ORDER: AgentStatus[] = ['blocked', 'working', 'done', 'idle', 'unknown']

export interface AgentRow {
  key: string // agentKey: the agent, whichever tab shows its session
  s: SessionInfo
  a: HerdrAgent
  ws: string
  wsId: string // (its workspace's id: what renaming it names)
  wsNum?: number // (its workspace/window number)
  wsAutoRename?: boolean // (tmux #{automatic-rename}: true=on, false=off)
  status: AgentStatus
  last?: AgentStatus // (herdr lost or host reconnecting: what it said last)
  lost?: boolean // (the gateway lost herdr after this summary)
  lostAt?: number // (unix ms) when the gateway first lost herdr
  reconnecting?: boolean // (the gateway lost SSH to this host and is reconnecting)
  // Its turn over, subagents it sent off still out: it works on in the
  // background ("running"), or has for so long that it is to be looked at
  // ("stale"; see BG_STALE).
  bg?: 'running' | 'stale'
}

// How long subagents may be out before it is told as to be looked at
// (one stuck, or never back): an hour.
export const BG_STALE = 60 * 60 * 1000

// Scopes a per-user storage key using the active signed-in user ID (set by
// storage.ts) without adding a runtime module import so standalone Node tests
// that transpile agents.ts directly continue to work unchanged.
function scopedUserKey(base: string): string {
  const uid = (globalThis as { __corralStorageUid?: number | null }).__corralStorageUid
  if (typeof uid !== 'number' || !Number.isFinite(uid)) return base
  const suffix = base.startsWith('corral.') ? base.slice('corral.'.length) : base
  return `corral.u.${uid}.${suffix}`
}

// Looked at, on this device, while to be looked at so (by its agent, the
// time its subagents went out): no longer among those to look at.
const BG_ACK = 'corral.bgAck'
function bgAcks(): Record<string, number> {
  try {
    const v = JSON.parse(localStorage.getItem(scopedUserKey(BG_ACK)) ?? '{}')
    return v && typeof v === 'object' ? v : {}
  } catch {
    return {}
  }
}
export function ackBg(key: string, since: number) {
  try {
    const all = bgAcks()
    if (all[key] === since) return
    all[key] = since
    const keys = Object.keys(all)
    for (const k of keys.slice(0, Math.max(0, keys.length - 100))) delete all[k]
    localStorage.setItem(scopedUserKey(BG_ACK), JSON.stringify(all))
  } catch {
    // (not kept: it is to be looked at again on this device)
  }
}

// What a herdr agent's status is told as, with what it left running:
// - Unseen 'done' stays 'done' with bg: 'running' so finished results are never
//   hidden behind background work until the user views them (-> 'idle').
// - Seen 'idle' stays 'idle' with bg: 'running' so consumers surface it as
//   background running.
// - Out for over BG_STALE: 'done' + 'stale' until acknowledged on this device,
//   then 'idle' + 'stale'.
export function withBg(key: string, a: HerdrAgent, known: AgentStatus, now: number): { status: AgentStatus; bg?: AgentRow['bg'] } {
  if (known !== 'done' && known !== 'idle') return { status: known }
  if (a.bg !== 'running') return { status: known }
  if (a.bg_since && now - a.bg_since > BG_STALE) return bgAcks()[key] === a.bg_since ? { status: 'idle', bg: 'stale' } : { status: 'done', bg: 'stale' }
  return { status: known, bg: 'running' }
}

export const isClaude = (name?: string) => !!name && /claude/i.test(name)
export const isCodex = (name?: string) => !!name && /codex/i.test(name)
export const isOpenCode = (name?: string) => !!name && /opencode/i.test(name)
export const isAgy = (name?: string) => !!name && /^(?:agy|antigravity)/i.test(name)
export const isDevin = (name?: string) => !!name && /^devin/i.test(name)
export const isPi = (name?: string) => !!name && /^pi(?:[-_]|$)/i.test(name.trim())
// (Whose conversation is read: Claude Code's, Codex's, Antigravity's, and pi's logs, OpenCode's and Devin's databases.)
export const readsLog = (name?: string) => isClaude(name) || isCodex(name) || isOpenCode(name) || isAgy(name) || isDevin(name) || isPi(name)

// A pane's title without the mark Claude Code puts before it (its spinner's
// frames, ◐ and the like while it works, ✳ when idle).
export const paneTitle = (s: string) => s.replace(/^[\s·✢✳✶✻✽*⠀-⣿◐◑◒◓○●◌]+/u, '').trim()

// What a herdr agent is about, as its pane names it: a Codex's thread's
// name where the gateway has one (Codex titles its pane "<thread> |
// <folder>", or the folder alone); none where the title names only the
// folder (a row says that already, or need not); else the pane's title.
// (Nor where it is only the command the agent was started by — "claude
// --enable-auto-mode" — as its pane shows it till the agent names it: 11-15.)
const LAUNCH = /^(?:claude|codex|opencode|gemini|agy|devin|pi)(?:\s+-\S+(?:\s+[^-\s]\S*)?)*$/
export const paneName = (a: HerdrAgent, hostShort?: string) => {
  if (a.thread_title) return a.thread_title
  // (Devin titles its pane "devin: <its session's title>", the folder's name till it has one.)
  let t = a.bare_title ? '' : paneTitle(a.title)
  if (isDefaultShellTitle(t, hostShort)) return ''
  if (isDevin(a.agent)) {
    t = t.replace(/^devin:\s*/i, '')
    if (t === a.cwd.split('/').filter(Boolean).pop()) t = ''
  }
  return LAUNCH.test(t) ? '' : t
}

function isMuxSummary(m: SessionInfo['meta']): m is HerdrSummary | TmuxSummary {
  return !!m && (m.t === 'herdr' || m.t === 'tmux')
}

export function listAgents(
  sessions: SessionInfo[],
  now = Date.now(),
  standaloneExited: readonly ExitedAgentItem[] = lastStandaloneExited,
): { rows: AgentRow[]; others: SessionInfo[] } {
  const byKey = new Map<string, AgentRow>()
  const seenInstances = new Set<string>()
  const others: SessionInfo[] = []
  const putRow = (s: SessionInfo, a: HerdrAgent, wsMeta: { ws: string; wsId: string; wsNum?: number; wsAutoRename?: boolean }, m: HerdrSummary | TmuxSummary, hostReconnecting: boolean) => {
    const baseKey = agentKey(s, a.pane_id)
    const known = (STATUS_ORDER as string[]).includes(a.status) ? (a.status as AgentStatus) : 'unknown'
    let key = baseKey
    const had = byKey.get(baseKey)
    if (had) {
      if (a.exited && (!had.a.exited || (a.instance_id && had.a.instance_id !== a.instance_id))) {
        key = `exited-row|${baseKey}|${a.instance_id || a.since || byKey.size}`
      } else if (!a.exited && had.a.exited) {
        // Live row takes the canonical pane key; shift older exited row to its instance key.
        const movedKey = `exited-row|${baseKey}|${had.a.instance_id || had.a.since || byKey.size}`
        byKey.set(movedKey, { ...had, key: movedKey })
        byKey.delete(baseKey)
      } else if (!((had.lost || had.reconnecting) && !m.lost && !hostReconnecting)) {
        return
      }
    }
    if (a.instance_id) seenInstances.add(`${s.host_id}|${a.instance_id}`)
    if (hostReconnecting) {
      byKey.set(key, { key, s, a, ...wsMeta, status: 'unknown', reconnecting: true, last: known === 'unknown' ? undefined : known })
    } else {
      byKey.set(key, m.lost ? { key, s, a, ...wsMeta, status: 'unknown', lost: true, lostAt: m.lost_at, last: known === 'unknown' ? undefined : known } : { key, s, a, ...wsMeta, ...withBg(key, a, known, now) })
    }
  }
  for (const s of sessions) {
    const m = s.meta
    const hasSummary = (s.persistence === 'herdr' && m?.t === 'herdr') || (s.persistence === 'tmux' && m?.t === 'tmux')
    if (!hasSummary || !isMuxSummary(m)) {
      if (s.persistence === 'tmux' || s.persistence === 'herdr') others.push(s)
      continue
    }
    let added = 0
    const hostReconnecting = s.state === 'reconnecting'
    // Process live agents before exited agents so live agents always own the canonical pane key.
    const liveItems: { w: (typeof m.workspaces)[number]; a: HerdrAgent }[] = []
    const exitedItems: { w: (typeof m.workspaces)[number]; a: HerdrAgent }[] = []
    for (const w of m.workspaces) {
      for (const a of w.agents) {
        added++
        if (a.exited) exitedItems.push({ w, a })
        else liveItems.push({ w, a })
      }
    }
    for (const { w, a } of liveItems) {
      putRow(s, a, { ws: w.label, wsId: w.id, wsNum: w.number, wsAutoRename: w.auto_rename }, m, hostReconnecting)
    }
    for (const { w, a } of exitedItems) {
      putRow(s, a, { ws: w.label, wsId: w.id, wsNum: w.number, wsAutoRename: w.auto_rename }, m, hostReconnecting)
    }
    // A tmux session with no agent panes stays in "others" so users can still open it.
    if (s.persistence === 'tmux' && added === 0) {
      others.push(s)
    }
  }
  // Merge standalone exited agents (e.g. single-pane tmux sessions that exited or
  // records recovered after gateway restart whose session is not currently open).
  for (const item of standaloneExited) {
    const a = item.agent
    if (!a || !a.exited) continue
    const instId = a.instance_id || `${item.backend}:${item.host_id}:${a.pane_id}:${a.since ?? 0}`
    const dedupKey = `${item.host_id}|${instId}`
    if (seenInstances.has(dedupKey)) continue
    seenInstances.add(dedupKey)
    const key = `exited-inst|${item.host_id}|${instId}`
    const known = (STATUS_ORDER as string[]).includes(a.status) ? (a.status as AgentStatus) : 'idle'
    const syntheticSession: SessionInfo = {
      id: `exited:${item.host_id}:${instId}`,
      host_id: item.host_id,
      host_name: item.host_name,
      state: 'running',
      created_at: a.since ?? 0,
      viewers: 0,
      cols: 80,
      rows: 24,
      title: a.title || item.mux_session || a.agent,
      persistence: item.backend,
      mux_session: item.mux_session || '',
      watching: 0,
      standalone_exited: true,
    }
    byKey.set(key, {
      key,
      s: syntheticSession,
      a,
      ws: item.workspace_label || item.mux_session || '',
      wsId: item.workspace_id || `@exited-${a.pane_id || instId}`,
      wsNum: item.workspace_num,
      status: known,
    })
  }
  const rows = [...byKey.values()]
  // (Of one status, the latest to change first.)
  rows.sort((x, y) => STATUS_ORDER.indexOf(x.status) - STATUS_ORDER.indexOf(y.status) || (y.a.since ?? 0) - (x.a.since ?? 0) || x.s.host_name.localeCompare(y.s.host_name) || x.ws.localeCompare(y.ws) || x.key.localeCompare(y.key))
  return { rows, others }
}

// The running sessions, polled while on (one request at a time; every
// HIDDEN_EVERY while the page is behind another). null until the first answer.
export const HIDDEN_EVERY = 30000

// The page's title says how many agents wait for an answer (n), so a tab
// behind others tells it.
// The app icon (where installed and allowed) says it too. null: no longer
// known here (the page left): the title plain, the icon as it was (alerts
// keep it, see sw.js).
export function waitingTitle(n: number | null, list?: SessionInfo[] | null) {
  document.title = n ? `(${n}) Corral` : 'Corral'
  if (n !== null) appBadge(n, (list && listReadAt.get(list)) || 0)
}

// The app icon's number (0: none), set by the page only. Not everywhere: an
// app not installed, or without leave to alert, has none; the browser
// refuses quietly. (Not by the service worker: there Chromium's badge
// calls, in its message events at least, crash the page, 11-02. Alerts say
// the gateway's count, Note.Badge, for when it can again.) seq: unused till
// then (see readAt).
export function appBadge(n: number, _seq = 0) {
  const nav = navigator as Navigator & { setAppBadge?: (n: number) => Promise<void>; clearAppBadge?: () => Promise<void> }
  try {
    void (n > 0 ? nav.setAppBadge?.(n) : nav.clearAppBadge?.())?.catch(() => {})
  } catch {
    // (none)
  }
}

// When a session list was read, by the gateway's clock alerts are numbered
// by (its X-Corral-Now, microseconds): each list its own.
const listReadAt = new WeakMap<SessionInfo[], number>()
export function readAt(res: Response): number {
  const t = Number(res.headers.get('X-Corral-Now'))
  return Number.isFinite(t) && t > 0 ? t : 0
}
export function markRead(list: SessionInfo[], at: number) {
  if (at) listReadAt.set(list, at)
}
// (The last list read, for this page's life: a tab opened later starts from
// it rather than from nothing, so its list does not appear a moment later.)
let lastList: SessionInfo[] | null = null
let lastStandaloneExited: ExitedAgentItem[] = []
let exitedAgentsEnabledFlag = false
let exitedAsking = false
let exitedAgain = false
let exitedCtl: AbortController | null = null
let exitedReqSeq = 0

function abortExitedAgents() {
  exitedReqSeq++
  exitedAsking = false
  exitedAgain = false
  if (exitedCtl) {
    const c = exitedCtl
    exitedCtl = null
    c.abort()
  }
}

onAuthChange(() => {
  abortExitedAgents()
})

export function setExitedAgentsEnabled(enabled: boolean) {
  const prev = exitedAgentsEnabledFlag
  exitedAgentsEnabledFlag = enabled
  if (!enabled && lastStandaloneExited.length > 0) {
    lastStandaloneExited = []
    if (lastList) {
      const prevAt = listReadAt.get(lastList) ?? 0
      lastList = [...lastList]
      markRead(lastList, prevAt)
    }
    told()
  } else if (enabled && !prev && lastList !== null) {
    refreshExitedAgents()
  }
}

export function isExitedAgentsEnabled(): boolean {
  return exitedAgentsEnabledFlag
}

export function noteExitedAgents(items: ExitedAgentItem[], notify = false) {
  lastStandaloneExited = Array.isArray(items) ? items : []
  if (notify) {
    if (lastList) {
      const prevAt = listReadAt.get(lastList) ?? 0
      lastList = [...lastList]
      markRead(lastList, prevAt)
    }
    told()
  }
}

// Fetch standalone exited agents independently from /api/sessions so a slow or
// failing /api/exited-agents call never blocks the live sessions poll, and skip
// it completely when CORRAL_EXITED_AGENTS is disabled.
export function refreshExitedAgents(): void {
  if (!exitedAgentsEnabledFlag) return
  if (exitedAsking) {
    exitedAgain = true
    return
  }
  const gen = authGen()
  const seq = ++exitedReqSeq
  const ctl = new AbortController()
  exitedCtl = ctl
  exitedAsking = true
  void api<{ enabled?: boolean; agents?: ExitedAgentItem[] }>('GET', '/api/exited-agents', undefined, {
    timeoutMs: 15000,
    signal: ctl.signal,
    noEarlyRetry: true,
  })
    .then((ex) => {
      if (seq !== exitedReqSeq || gen !== authGen() || ctl.signal.aborted || !ex) return
      if (ex.enabled === false) {
        setExitedAgentsEnabled(false)
        return
      }
      if (Array.isArray(ex.agents)) {
        noteExitedAgents(ex.agents, true)
      }
    })
    .catch(() => {})
    .finally(() => {
      if (exitedCtl === ctl) exitedCtl = null
      if (seq !== exitedReqSeq) return
      exitedAsking = false
      if (exitedAgain && exitedAgentsEnabledFlag && gen === authGen()) {
        exitedAgain = false
        refreshExitedAgents()
      } else {
        exitedAgain = false
      }
    })
}

let visibleHostIds: number[] | null = null
const visibleHostListeners = new Set<() => void>()
export function noteVisibleHosts(ids: number[]) {
  const clean = [...new Set(ids.filter((id) => Number.isFinite(id) && id > 0))].sort((a, b) => a - b)
  if (visibleHostIds && visibleHostIds.length === clean.length && visibleHostIds.every((v, i) => v === clean[i])) return
  visibleHostIds = clean
  visibleHostListeners.forEach((f) => f())
}

// (Another account signed in, or none: nothing of the one before stays.)
export function forgetSessions() {
  abortExitedAgents()
  rawList = null
  lastList = null
  lastStandaloneExited = []
  visibleHostIds = null
  herdrGens.clear()
  listFailed = false
  persistedTitlesCache = null
  persistedTitlesCacheKey = ''
  told()
  visibleHostListeners.forEach((f) => f())
}

// Whoever reads the session list says so here (the agents page's poll, the
// hosts page's), and whoever shows what it says (the navigation's count)
// learns of it: one list, not a poll of its own beside each. failed: the
// last read did not come back (what is known is no longer current).
let listFailed = false
const listeners = new Set<() => void>()
const told = () => listeners.forEach((f) => f())
const isActiveSession = (st: SessionInfo['state']): boolean => st === 'running' || st === 'reconnecting'

export function noteSessions(all: SessionInfo[] | null, at = 0) {
  if (all === null) listFailed = true
  else {
    rawList = all.filter((x) => isActiveSession(x.state))
    lastList = withExpected(rawList)
    observeHerdrGenerations(lastList)
    markRead(lastList, at)
    listFailed = false
  }
  told()
}

// Applies a real-time session_state push event from /api/events/ws to the cached
// session list so AgentsChat, ConversationView, and navigation badges reflect
// host reconnect progress and recovery immediately.
export function applySessionStatePush(msg: {
  session: string
  host: number
  state: SessionInfo['state']
  attempt?: number
  next_retry_at?: number
  reason?: string
  reason_code?: string
}) {
  if (!rawList) {
    readSessionsFromPush()
    return
  }
  const idx = rawList.findIndex((x) => x.id === msg.session)
  if (idx < 0) {
    if (isActiveSession(msg.state)) readSessionsFromPush()
    return
  }
  const cur = rawList[idx]
  if (msg.state === 'reconnecting') {
    const next: SessionInfo = {
      ...cur,
      state: 'reconnecting',
      reconnect_attempt: msg.attempt ?? cur.reconnect_attempt ?? 1,
      next_retry_at: msg.next_retry_at ?? 0,
      reason: msg.reason ?? cur.reason,
      reason_code: undefined,
    }
    rawList = rawList.map((x, i) => (i === idx ? next : x))
    lastList = withExpected(rawList)
    told()
    return
  }
  if (msg.state === 'running') {
    const next: SessionInfo = {
      ...cur,
      state: 'running',
      reconnect_attempt: undefined,
      next_retry_at: undefined,
      reason: undefined,
      reason_code: undefined,
    }
    rawList = rawList.map((x, i) => (i === idx ? next : x))
    lastList = withExpected(rawList)
    told()
    readSessionsFromPush()
    return
  }
  // Session reached a final state (lost / exited / closed).
  rawList = rawList.filter((x) => x.id !== msg.session)
  lastList = withExpected(rawList)
  told()
  readSessionsFromPush()
}

// A change asked for here and answered, shown at once — not when the next
// read of the list, seconds later, says it (11-14: a name given, the list
// and the title said the old one for three seconds). Laid over each list
// read until one says it of itself (seen), or for a while at most; the list
// is read again at once.
type Expect = { id: string; apply: (s: SessionInfo) => SessionInfo; seen: (s: SessionInfo) => boolean; until: number }
let expects: Expect[] = []
let rawList: SessionInfo[] | null = null
const EXPECT_MS = 15000
function withExpected(list: SessionInfo[]): SessionInfo[] {
  const now = Date.now()
  expects = expects.filter((x) => {
    const s = list.find((y) => y.id === x.id)
    return x.until > now && !!s && !x.seen(s)
  })
  if (!expects.length) return list
  return list.map((s) => expects.reduce((acc, x) => (x.id === s.id ? x.apply(acc) : acc), s))
}
const readNow = new Set<() => void>()
const pushRead = new Set<() => void>()
// The list read again now, wherever it is read (a new agent started: in it sooner than the next read).
export function readSessionsNow() {
  readNow.forEach((f) => f())
}
// Coalesced push-driven refresh that respects active backoff, Retry-After, and hidden tabs.
function readSessionsFromPush() {
  pushRead.forEach((f) => f())
}
// (ms: how long at most — short where what follows may undo it of itself: an
// agent answered may ask again a second later, and that must show.)
export function expectSession(id: string, apply: (s: SessionInfo) => SessionInfo, seen: (s: SessionInfo) => boolean, ms = EXPECT_MS) {
  expects.push({ id, apply, seen, until: Date.now() + ms })
  if (rawList) {
    lastList = withExpected(rawList)
    observeHerdrGenerations(lastList)
    markRead(lastList, listReadAt.get(rawList) ?? 0)
  }
  told()
  readNow.forEach((f) => f())
}

// A pane's agent at work again, as an answer to it puts it (not waiting for the person).
export function answeredHerdr(s: SessionInfo, pane: string): SessionInfo {
  if (!isMuxSummary(s.meta)) return s
  return { ...s, meta: { ...s.meta, workspaces: s.meta.workspaces.map((w) => ({ ...w, agents: w.agents.map((a) => (a.pane_id === pane && a.status === 'blocked' ? { ...a, status: 'working' } : a)) })) } }
}
export const paneWaits = (s: SessionInfo, pane: string) => isMuxSummary(s.meta) && s.meta.workspaces.some((w) => w.agents.some((a) => a.pane_id === pane && a.status === 'blocked'))

// herdr's names, as a rename gives them: a workspace's, a tab's, a pane's.
export function renamedHerdr(s: SessionInfo, ws?: { id: string; label: string }, tab?: { id: string; label: string }, pane?: { id: string; label: string }): SessionInfo {
  if (s.meta?.t !== 'herdr') return s
  return {
    ...s,
    meta: {
      ...s.meta,
      workspaces: s.meta.workspaces.map((w) => ({
        ...w,
        label: ws && w.id === ws.id ? ws.label : w.label,
        agents: w.agents.map((a) => ({ ...a, tab_label: tab && a.tab === tab.id ? tab.label : a.tab_label, label: pane && a.pane_id === pane.id ? pane.label : a.label })),
      })),
    },
  }
}

export type SubagentNotifyMode = 'needs' | 'all' | 'off'

export interface CountAgentsOpts {
  notifySubagents?: SubagentNotifyMode
  now?: number
}

// Single classification rule for whether an agent counts as waiting (needs user),
// working (actively running, or seen/idle with background subagents/commands), or
// finished-unseen ("done", including done turns with background work still running),
// respecting notifySubagents across all badges, status bars, tabs, and host summaries.
export function classifyAgentState(
  a: HerdrAgent,
  opts: { key: string; lost?: boolean; notifySubagents: SubagentNotifyMode; now: number },
): { waiting: boolean; working: boolean; done: boolean } {
  if (opts.lost) return { waiting: false, working: false, done: false }
  const known = (STATUS_ORDER as string[]).includes(a.status) ? (a.status as AgentStatus) : 'unknown'
  const eff = withBg(opts.key, a, known, opts.now)
  const display = resolveAgentDisplayStatus({
    status: eff.status,
    bg: eff.bg,
    cmds: (known === 'done' || known === 'idle') && (a.bg_cmds ?? 0) > 0,
    tasks: a.bg_agent_list?.map((x) => ({ kind: 'agent', agent: x.agent, live: true })),
    failed: eff.bg !== 'stale' && eff.status === 'done' ? a.failed : undefined,
  })
  const isSub = !!a.parent_pane && a.parent_pane !== a.pane_id
  if (display.primary === 'blocked') {
    return { waiting: !(opts.notifySubagents === 'off' && isSub), working: false, done: false }
  }
  if (display.primary === 'failed' || display.primary === 'done' || (display.primary === 'stale' && eff.status === 'done')) {
    return { waiting: false, working: false, done: !isSub || opts.notifySubagents === 'all' }
  }
  if (display.primary === 'working' || display.primary === 'bg') {
    return { waiting: false, working: true, done: false }
  }
  return { waiting: false, working: false, done: false }
}

// Single source of truth for global waiting / working agent rows and counts:
// deduplicates across tabs via listAgents, ignores lost summaries, obeys
// notifySubagents, and counts unseen done + background work as done (not
// working), matching agentOrder.ts.
export function selectCountedAgents(
  list: SessionInfo[],
  opts?: CountAgentsOpts,
): { waiting: AgentRow[]; working: AgentRow[] } {
  const subMode = opts?.notifySubagents ?? getPrefs().notifySubagents
  const now = opts?.now ?? Date.now()
  const rows = listAgents(list, now).rows
  const waiting: AgentRow[] = []
  const working: AgentRow[] = []
  for (const r of rows) {
    if (r.lost || r.reconnecting) continue
    const c = classifyAgentState(r.a, { key: r.key, lost: r.lost, notifySubagents: subMode, now })
    if (c.waiting) waiting.push(r)
    else if (c.working) working.push(r)
  }
  return { waiting, working }
}

// The agents waiting for an answer in these sessions, each counted once
// (several tabs may show one herdr session), as herdr's summaries say; a
// summary herdr lost since counts for nothing (it was so then, not now).
export function waitingAgents(list: SessionInfo[], opts?: CountAgentsOpts): number {
  return selectCountedAgents(list, opts).waiting.length
}

// Those the status bar counts, as rows, for its list: waiting on the person
// first, then at work — derived from the exact same selectCountedAgents helper
// as the status bar numbers and navigation badges.
export function countedAgents(opts?: CountAgentsOpts): { waiting: AgentRow[]; working: AgentRow[] } {
  return lastList ? selectCountedAgents(lastList, opts) : { waiting: [], working: [] }
}

// Persisted read conversation titles keyed by conversation session ID so once
// an agent's real title is read, sidebar / tabs / status bar / alerts keep it
// across reloads without jumping back to a fallback name. Isolated per user ID
// via scopedUserKey and cleared on sign-out.
const PERSISTED_TITLES_KEY = 'corral.agentReadTitles.v1'
const PERSISTED_TITLES_MAX = 200
let persistedTitlesCache: Map<string, string> | null = null
let persistedTitlesCacheKey = ''

export function resetPersistedAgentTitles(): void {
  persistedTitlesCache = null
  persistedTitlesCacheKey = ''
}

function loadPersistedTitles(): Map<string, string> {
  const storageKey = scopedUserKey(PERSISTED_TITLES_KEY)
  if (persistedTitlesCache && persistedTitlesCacheKey === storageKey) return persistedTitlesCache
  const map = new Map<string, string>()
  try {
    const raw = typeof localStorage !== 'undefined' ? localStorage.getItem(storageKey) : null
    if (raw) {
      const parsed = JSON.parse(raw)
      if (Array.isArray(parsed)) {
        for (const pair of parsed) {
          if (Array.isArray(pair) && typeof pair[0] === 'string' && typeof pair[1] === 'string' && pair[0] && pair[1]) {
            map.set(pair[0], pair[1])
          }
        }
      }
    }
  } catch {
    /* storage unavailable */
  }
  persistedTitlesCache = map
  persistedTitlesCacheKey = storageKey
  return map
}

export function persistAgentTitle(sessionId: string | undefined, title: string | undefined): void {
  const sid = (sessionId ?? '').trim()
  const t = (title ?? '').trim()
  if (!sid || !t || sid === '00000000-0000-0000-0000-000000000000') return
  const storageKey = scopedUserKey(PERSISTED_TITLES_KEY)
  const map = loadPersistedTitles()
  if (map.get(sid) === t) return
  map.delete(sid)
  map.set(sid, t)
  while (map.size > PERSISTED_TITLES_MAX) {
    const first = map.keys().next().value
    if (first === undefined) break
    map.delete(first)
  }
  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(storageKey, JSON.stringify([...map.entries()]))
    }
  } catch {
    /* quota exceeded or private mode */
  }
}

export function readPersistedAgentTitle(sessionId: string | undefined): string | undefined {
  const sid = (sessionId ?? '').trim()
  if (!sid || sid === '00000000-0000-0000-0000-000000000000') return undefined
  return loadPersistedTitles().get(sid)
}

// Single shared agent naming function used across sidebar, tabs, status bar
// popup, command palette, peer senders, and in-page alerts so the same agent
// never appears under different names in different places.
export function unifiedAgentTitle(
  r: AgentRow,
  opts?: { cachedTitle?: string; sameWsParent?: boolean },
): string {
  const hostShort = r.s.meta?.t === 'tmux' ? r.s.meta.host_short : undefined
  const named =
    ((isCodex(r.a.agent) || isAgy(r.a.agent)) && r.a.thread_title) ||
    opts?.cachedTitle ||
    titleRead(r) ||
    paneName(r.a, hostShort) ||
    readPersistedAgentTitle(r.a.session) ||
    ''
  if (r.s.persistence === 'tmux') {
    return tmuxRowTitle({ sessionTitle: named, cwd: r.a.cwd, agent: r.a.agent })
  }
  const said = named || fallbackAgentTitle(r.a.cwd, r.a.agent) || r.a.agent
  return herdrRowTitle({
    ws: r.ws,
    label: r.a.label,
    agentName: r.a.name,
    agent: r.a.agent,
    said,
    named: !!named,
    sameWsParent: opts?.sameWsParent,
  })
}

// What an agent is called where it is listed alone (the palette, the status
// bar's list, in-page alerts): delegates to unifiedAgentTitle so it matches
// the sidebar and tabs.
export const rowTitle = (r: AgentRow) => unifiedAgentTitle(r)

// Resolve the unified display title for an /agents?s=...&pane=... alert URL
// using the exact same resolveAgentDeepLink rules as clicking the alert (so
// live agents and live moved tmux panes take priority over historical exited
// rows, and unverified tmux server PIDs / ambiguous targets fail closed).
export function resolveAlertAgentTitle(url?: string): string | undefined {
  if (!url || !lastList) return undefined
  try {
    const u = new URL(url, 'https://corral.local')
    if (u.pathname !== '/agents') return undefined
    const sid = u.searchParams.get('s')
    const pane = u.searchParams.get('pane') || undefined
    const inst = u.searchParams.get('inst') || undefined
    if (!sid) return undefined
    const { rows } = listAgents(lastList)
    if (exitedAgentsEnabledFlag && inst) {
      const hitInst =
        rows.find((r) => r.a.instance_id === inst && (r.s.id === sid || r.s.standalone_exited)) ??
        rows.find((r) => r.a.instance_id === inst)
      if (hitInst) return rowTitle(hitInst)
    }
    const entries = rows.map((r) => ({ key: r.key, s: r.s, pane: r.a.pane_id, row: r }))
    const stable = parseStableSessionIdentity(u.searchParams)
    const hit = resolveAgentDeepLink(
      entries,
      lastList,
      { s: sid, pane, ...(inst ? { inst } : {}), ...(stable ? { stable } : {}) },
      { exitedAgentsOn: exitedAgentsEnabledFlag || rows.some((r) => !!r.a.exited) },
    )
    return hit ? rowTitle(hit.row) : undefined
  } catch {
    return undefined
  }
}

// Agents at work across the sessions, each once (the status bar's count).
export function workingAgents(list: SessionInfo[], opts?: CountAgentsOpts): number {
  return selectCountedAgents(list, opts).working.length
}

// Counts waiting / working / done agents inside a single herdr or tmux summary
// using the exact same classifyAgentState rules as global badges and status bar.
export function countSummaryAgents(
  meta: HerdrSummary | TmuxSummary,
  opts?: CountAgentsOpts & { session?: SessionInfo },
): { waiting: number; working: number; done: number; lost: boolean } {
  if (meta.lost) return { waiting: 0, working: 0, done: 0, lost: true }
  const subMode = opts?.notifySubagents ?? getPrefs().notifySubagents
  const now = opts?.now ?? Date.now()
  let waiting = 0
  let working = 0
  let done = 0
  for (const w of meta.workspaces) {
    for (const a of w.agents) {
      const key = opts?.session ? agentKey(opts.session, a.pane_id) : a.pane_id
      const c = classifyAgentState(a, { key, lost: false, notifySubagents: subMode, now })
      if (c.waiting) waiting++
      else if (c.working) working++
      else if (c.done) done++
    }
  }
  return { waiting, working, done, lost: false }
}

// One session's agents, as its summary says: how many wait, work, are done
// and not looked at. lost: the summary is old (herdr lost since), or there is
// none yet — none of it is to be told as now. null: no agents' summary (a plain shell, tmux).
export function sessionAgents(
  s: SessionInfo,
  opts?: CountAgentsOpts,
): { waiting: number; working: number; done: number; lost: boolean } | null {
  // (A herdr session herdr has said nothing of yet, as it starts: not known —
  // told so, not as all well — review b006ffd.)
  if (!isMuxSummary(s.meta)) return s.persistence === 'herdr' ? { waiting: 0, working: 0, done: 0, lost: true } : null
  return countSummaryAgents(s.meta, { ...opts, session: s })
}

// Keeps document.title ("(N) Corral") and the app icon badge synchronized with
// the global navigation waiting count across every signed-in page.
export function useWaitingTitle() {
  const { notifySubagents } = usePrefs()
  useEffect(() => {
    const sync = () => {
      const n = lastList ? waitingAgents(lastList, { notifySubagents }) : null
      waitingTitle(n, lastList)
    }
    listeners.add(sync)
    sync()
    return () => {
      listeners.delete(sync)
    }
  }, [notifySubagents])
  useEffect(() => () => waitingTitle(null), [])
}

// How many agents wait for the user, for the navigation: null until known;
// stale when the last read failed (the number shown is what was so then).
// poll: read the list here too (pages where nothing else does) — every
// VISIBLE_EVERY while in sight, HIDDEN_EVERY behind another tab (or 60s when
// all visible session hosts are covered by corrald push).
const VISIBLE_EVERY = 15000
const sessionHostIds = (list: SessionInfo[] | null): number[] => {
  if (!list || !list.length) return []
  const ids = new Set<number>()
  for (const s of list) if (s.host_id > 0) ids.add(s.host_id)
  return [...ids]
}

export function useWaitingCount(poll: boolean): { n: number | null; working: number | null; stale: boolean } {
  const { notifySubagents } = usePrefs()
  const read = () => {
    if (!lastList) return { n: null, working: null, stale: listFailed }
    const { waiting, working } = selectCountedAgents(lastList, { notifySubagents })
    return { n: waiting.length, working: working.length, stale: listFailed }
  }
  const [v, setV] = useState(read)
  useEffect(() => {
    const f = () => setV((cur) => {
      const next = read()
      return cur.n === next.n && cur.working === next.working && cur.stale === next.stale ? cur : next
    })
    listeners.add(f)
    f()
    return () => void listeners.delete(f)
  }, [notifySubagents])
  useEffect(() => {
    if (!poll) return
    let stopped = false
    let asking = false
    let again = false
    let fatalPoll = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let scheduledMs: number | null = null
    let reqCtl: AbortController | null = null
    const abortReq = () => {
      if (reqCtl) {
        const c = reqCtl
        reqCtl = null
        c.abort()
      }
    }
    const watchSrc = Symbol('waiting-count')
    let unwatch = () => {}
    const syncWatch = () => {
      const ids = new Set<number>(visibleHostIds ?? [])
      for (const id of sessionHostIds(lastList)) ids.add(id)
      unwatch = watchPushHosts(watchSrc, [...ids])
    }
    const nextDelay = () =>
      agentsNextPollDelay({
        defaultEvery: VISIBLE_EVERY,
        hidden: document.hidden,
        allCovered: allVisibleHostsCovered({
          connected: isPushConnected(),
          visibleHostsLoaded: visibleHostIds !== null,
          visibleHosts: visibleHostIds ?? [],
          sessionHosts: sessionHostIds(lastList),
          isHostCovered: isPushHostCovered,
        }),
      })
    const schedule = (ms: number) => {
      if (stopped || fatalPoll) return
      clearTimeout(timer)
      scheduledMs = ms
      timer = setTimeout(() => {
        timer = undefined
        scheduledMs = null
        load()
      }, ms)
    }
    const refreshVisibleHosts = () => {
      const gen = authGen()
      api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, noEarlyRetry: true })
        .then((hs) => {
          if (stopped || gen !== authGen() || !Array.isArray(hs)) return
          noteVisibleHosts(hs.map((h) => h.id))
        })
        .catch(() => {})
    }
    const onHostsOrState = () => {
      syncWatch()
      if (stopped || fatalPoll || document.hidden || asking || timer === undefined) return
      const want = nextDelay()
      if (scheduledMs !== null && want !== scheduledMs) schedule(want)
    }
    const load = () => {
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      if (asking || stopped || fatalPoll) return
      asking = true
      const gen = authGen()
      abortReq()
      const ctl = new AbortController()
      reqCtl = ctl
      let at = 0
      refreshExitedAgents()
      api<SessionInfo[]>('GET', '/api/sessions', undefined, {
        timeoutMs: 15000,
        signal: ctl.signal,
        noEarlyRetry: true,
        onResponse: (r) => (at = readAt(r)),
      })
        .then((l) => {
          if (stopped || gen !== authGen() || ctl.signal.aborted) return
          if (!Array.isArray(l)) throw new Error('invalid sessions payload')
          noteSessions(l, at)
          syncWatch()
        })
        .catch((err) => {
          if (stopped || gen !== authGen() || ctl.signal.aborted) return
          if (!isRetryableBootError(err)) fatalPoll = true
          noteSessions(null)
        })
        .finally(() => {
          if (reqCtl === ctl) reqCtl = null
          asking = false
          if (stopped || gen !== authGen()) return
          if (fatalPoll) {
            again = false
            return
          }
          if (again) {
            again = false
            load()
            return
          }
          if (!timer) schedule(nextDelay())
        })
    }
    const onVisible = () => {
      if (!document.hidden && !asking && !fatalPoll) {
        clearTimeout(timer)
        timer = undefined
        scheduledMs = null
        refreshVisibleHosts()
        load()
      }
    }
    const coalescer = createAgentsHintCoalescer({
      isHidden: () => document.hidden,
      onFlush: () => {
        if (stopped || fatalPoll || document.hidden) return
        if (asking) {
          again = true
          return
        }
        clearTimeout(timer)
        timer = undefined
        scheduledMs = null
        load()
      },
    })
    const onPushTrigger = () => coalescer.trigger()
    const offAuth = onAuthChange(() => {
      stopped = true
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      coalescer.cancel()
      abortReq()
    })
    const offAgents = onPushAgents(onPushTrigger)
    const offState = onPushStateChange(onHostsOrState)
    pushRead.add(onPushTrigger)
    visibleHostListeners.add(onHostsOrState)
    document.addEventListener('visibilitychange', onVisible)
    syncWatch()
    refreshVisibleHosts()
    load()
    return () => {
      stopped = true
      clearTimeout(timer)
      coalescer.cancel()
      abortReq()
      offAuth()
      offAgents()
      offState()
      pushRead.delete(onPushTrigger)
      visibleHostListeners.delete(onHostsOrState)
      unwatch()
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [poll])
  return v
}

const herdrGens = createHerdrGenTracker()

type KeptStateReader = (sessionId: string, pane: string | undefined) => KeptConvoOverlayLike | undefined
let readKeptState: KeptStateReader | null = null
export function registerKeptConvoReader(fn: KeptStateReader) {
  readKeptState = fn
}

// A row's title as its log was read, validated through the exact same
// monotonic herdr generation check as the sidebar (single source of truth for
// command palette, status bar list, sidebar, and tabs).
export function titleRead(r: AgentRow): string | undefined {
  const kept = readKeptState?.(r.s.id, r.a.pane_id)
  if (!kept) return undefined
  return resolveHerdrKeptOverlay({
    herdr: {
      paneId: r.a.pane_id,
      session: r.a.session,
      lost: r.lost,
      gen: herdrRowGen(r),
    },
    kept,
  }).cachedTitle
}

// A session as the last list read has it (null when it has none).
export const knownSession = (id: string): SessionInfo | null => lastList?.find((x) => x.id === id) ?? null

const CODEX_SPINNER_ONLY = /^[\s·✢✳✶✻✽*⠀-⣿◐◑◒◓○●◌]+$/u

function isCodexStatusSegment(seg: string): boolean {
  const s = seg.trim()
  if (!s) return false
  if (seg === '[ ! ] Action Required' || seg === '[ . ] Action Required') return true
  return CODEX_SPINNER_ONLY.test(s)
}

// Drops at most one leading Codex 0.177 blinking status/spinner segment while
// keeping the rest (thread name AND project) so "[ ! ]" <-> "[ . ]" blink does
// not churn herdrRowGen while switching "Review | proj-a" -> "Review | proj-b"
// still advances it.
function stablePaneTitle(a: HerdrAgent): string {
  if (!isCodex(a.agent)) return paneTitle(a.title)
  const sep = a.title.indexOf(' | ')
  if (sep >= 0) {
    if (isCodexStatusSegment(a.title.slice(0, sep))) return a.title.slice(sep + 3).trim()
  } else if (isCodexStatusSegment(a.title)) {
    return ''
  }
  return paneTitle(a.title)
}

export function herdrRowFingerprint(r: Pick<AgentRow, 'a' | 'lost'>): string {
  return herdrSummaryFingerprint({
    paneId: r.a.pane_id,
    session: r.a.session,
    rawStatus: r.a.status,
    lost: r.lost,
    since: r.a.since,
    round: r.a.round,
    rawBg: r.a.bg,
    bgN: r.a.bg_n,
    bgSince: r.a.bg_since,
    failed: r.a.failed,
    interrupted: r.a.interrupted,
    waitKind: r.a.wait_kind,
    paneTitle: stablePaneTitle(r.a),
    label: r.a.label,
    threadTitle: r.a.thread_title,
    bgCmds: r.a.bg_cmds,
    bgCmdTasks: r.a.bg_cmd_tasks,
    bgCmdList: r.a.bg_cmd_list,
    bgAgentList: r.a.bg_agent_list,
  })
}

// Pure read-only lookup of a row's current summary generation. Generations
// ONLY advance in observeHerdrGenerations() when a new session list arrives
// (noteSessions / expectSession) — never during render or snapshot reads.
export function herdrRowGen(r: Pick<AgentRow, 'key'>): number {
  return herdrGens.current(r.key)
}

function observeHerdrGenerations(list: SessionInfo[]) {
  for (const r of listAgents(list).rows) {
    herdrGens.observe(r.key, herdrRowFingerprint(r))
  }
}

// Snapshot of the current monotonic herdr summary generation & normalized pane
// title for a (sessionId, pane) pair from the latest received session list.
export function currentHerdrSnapshot(sessionId: string, pane: string | undefined): { gen: number; paneTitle: string } | undefined {
  if (!pane || !lastList) return undefined
  const s = lastList.find((x) => x.id === sessionId)
  if (!s || (s.persistence !== 'herdr' && s.persistence !== 'tmux')) return undefined
  const key = agentKey(s, pane)
  const { rows } = listAgents(lastList)
  const hit = rows.find((r) => r.key === key)
  if (!hit) return undefined
  return { gen: herdrRowGen(hit), paneTitle: stablePaneTitle(hit.a) }
}

export function useRunningSessions(on: boolean, every = 3000): { sessions: SessionInfo[] | null; failed: boolean } {
  const [sessions, setSessions] = useState<SessionInfo[] | null>(() => lastList)
  const [failed, setFailed] = useState(false)
  // (A change laid over the list here, or read by another: shown as it is.)
  useEffect(() => {
    const f = () => setSessions(lastList)
    listeners.add(f)
    return () => void listeners.delete(f)
  }, [])
  useEffect(() => {
    if (!on) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let scheduledMs: number | null = null
    let asking = false
    let again = false
    let fatalPoll = false
    let pollCtl: AbortController | null = null
    const abortPoll = () => {
      if (pollCtl) {
        const c = pollCtl
        pollCtl = null
        c.abort()
      }
    }
    const watchSrc = Symbol('running-sessions')
    let unwatch = () => {}
    const syncWatch = () => {
      const ids = new Set<number>(visibleHostIds ?? [])
      for (const id of sessionHostIds(lastList)) ids.add(id)
      unwatch = watchPushHosts(watchSrc, [...ids])
    }
    const nextDelay = () =>
      agentsNextPollDelay({
        defaultEvery: every,
        hidden: document.hidden,
        allCovered: allVisibleHostsCovered({
          connected: isPushConnected(),
          visibleHostsLoaded: visibleHostIds !== null,
          visibleHosts: visibleHostIds ?? [],
          sessionHosts: sessionHostIds(lastList),
          isHostCovered: isPushHostCovered,
        }),
      })
    const schedule = (ms: number) => {
      if (stopped || fatalPoll) return
      clearTimeout(timer)
      scheduledMs = ms
      timer = setTimeout(() => {
        timer = undefined
        scheduledMs = null
        load()
      }, ms)
    }
    const refreshVisibleHosts = () => {
      // Load visible hosts so the push channel watches all visible hosts while
      // the agents view is open, and polling only slows to 60s when every
      // visible host is covered.
      const gen = authGen()
      api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, noEarlyRetry: true })
        .then((hs) => {
          if (stopped || gen !== authGen() || !Array.isArray(hs)) return
          noteVisibleHosts(hs.map((h) => h.id))
        })
        .catch(() => {})
    }
    const onHostsOrState = () => {
      syncWatch()
      if (stopped || fatalPoll || document.hidden || asking || timer === undefined) return
      const want = nextDelay()
      if (scheduledMs !== null && want !== scheduledMs) schedule(want)
    }
    // (Behind another tab, now and then still: what waits is told in the title.)
    const load = () => {
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      if (asking || stopped || fatalPoll) return
      asking = true
      const gen = authGen()
      abortPoll()
      const ctl = new AbortController()
      pollCtl = ctl
      // (One that never comes back, as after a network change, is given up: the next goes.)
      let at = 0
      refreshExitedAgents()
      api<SessionInfo[]>('GET', '/api/sessions', undefined, {
        timeoutMs: 15000,
        signal: ctl.signal,
        noEarlyRetry: true,
        onResponse: (r) => (at = readAt(r)),
      })
        .then((l) => {
          if (stopped || gen !== authGen() || ctl.signal.aborted) return
          if (!Array.isArray(l)) throw new Error('invalid sessions payload')
          noteSessions(l, at)
          setSessions(lastList ? [...lastList] : lastList)
          setFailed(false)
          syncWatch()
        })
        .catch((err) => {
          if (stopped || gen !== authGen() || ctl.signal.aborted) return
          if (!isRetryableBootError(err)) fatalPoll = true
          setFailed(true)
          noteSessions(null)
        })
        .finally(() => {
          if (pollCtl === ctl) pollCtl = null
          asking = false
          if (stopped || gen !== authGen()) return
          if (fatalPoll) {
            again = false
            return
          }
          if (again) {
            again = false
            load()
            return
          }
          if (!timer) schedule(nextDelay())
        })
    }
    let initialAt = 0
    const initialCtl = createLoadRetryController<SessionInfo[]>({
      load: (signal) => {
        initialAt = 0
        refreshExitedAgents()
        return api<SessionInfo[]>('GET', '/api/sessions', undefined, {
          timeoutMs: 15000,
          signal,
          noEarlyRetry: true,
          onResponse: (r) => (initialAt = readAt(r)),
        })
      },
      hasData: () => lastList !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (l) => {
        if (stopped) return
        if (!Array.isArray(l)) throw new Error('invalid sessions payload')
        noteSessions(l, initialAt)
        setSessions(lastList ? [...lastList] : lastList)
        setFailed(false)
        syncWatch()
        if (!timer) schedule(nextDelay())
      },
      onError: () => {
        if (stopped) return
        setFailed(true)
        noteSessions(null)
      },
    })
    const initialHostsCtl = createLoadRetryController<Host[]>({
      load: (signal) => api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => visibleHostIds !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (hs) => {
        if (stopped) return
        if (!Array.isArray(hs)) throw new Error('invalid hosts payload')
        noteVisibleHosts(hs.map((h) => h.id))
      },
      onError: () => {},
    })
    const unbindInitial = bindLoadRetryBrowserEvents(initialCtl, onAuthChange)
    const unbindInitialHosts = bindLoadRetryBrowserEvents(initialHostsCtl, onAuthChange)
    // When another component (e.g. TerminalTabs / Hosts) populates lastList while
    // we were still retrying the initial load, settle initialCtl cleanly, clear
    // the error banner, and transition into normal polling.
    const onExternalSessions = () => {
      if (stopped || lastList === null) return
      if (initialCtl.isAutoRetrying() || initialCtl.isInFlight() || initialCtl.isFatalStopped()) {
        initialCtl.markLoaded()
      }
      if (!listFailed) setFailed(false)
      syncWatch()
      if (!asking && !timer && !fatalPoll) schedule(nextDelay())
    }
    const offAuth = onAuthChange(() => {
      stopped = true
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      coalescer.cancel()
      abortPoll()
    })
    const onVisible = () => {
      if (stopped || document.hidden) return
      if (visibleHostIds !== null) refreshVisibleHosts()
      if (lastList !== null && !asking && !fatalPoll) {
        clearTimeout(timer)
        timer = undefined
        scheduledMs = null
        load()
      }
    }
    // (A change just asked for or user clicked Retry: read again at once.)
    const now = () => {
      if (stopped) return
      fatalPoll = false
      if (lastList === null) {
        initialCtl.retryNow()
        return
      }
      if (asking) {
        again = true
        return
      }
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      load()
    }
    const coalescer = createAgentsHintCoalescer({
      isHidden: () => document.hidden,
      onFlush: () => {
        if (stopped || document.hidden) return
        if (lastList === null) {
          if (!initialCtl.isAutoRetrying() && !initialCtl.isFatalStopped()) initialCtl.trigger()
          return
        }
        if (fatalPoll) return
        if (asking) {
          again = true
          return
        }
        clearTimeout(timer)
        timer = undefined
        scheduledMs = null
        load()
      },
    })
    const onPushTrigger = () => coalescer.trigger()
    const offAgents = onPushAgents(onPushTrigger)
    const offState = onPushStateChange(onHostsOrState)
    pushRead.add(onPushTrigger)
    listeners.add(onExternalSessions)
    visibleHostListeners.add(onHostsOrState)
    readNow.add(now)
    document.addEventListener('visibilitychange', onVisible)
    syncWatch()
    if (visibleHostIds === null) initialHostsCtl.trigger()
    else refreshVisibleHosts()
    if (lastList === null) initialCtl.trigger()
    else load()
    return () => {
      stopped = true
      clearTimeout(timer)
      coalescer.cancel()
      abortPoll()
      offAuth()
      unbindInitial()
      unbindInitialHosts()
      offAgents()
      offState()
      pushRead.delete(onPushTrigger)
      listeners.delete(onExternalSessions)
      visibleHostListeners.delete(onHostsOrState)
      unwatch()
      readNow.delete(now)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [on, every])
  return { sessions, failed }
}

// matchQuery: every word of what was typed is in one of the fields (case
// aside), as the agents' lists are searched.
export function matchQuery(q: string, ...fields: (string | undefined)[]): boolean {
  const words = q.toLowerCase().split(/\s+/).filter(Boolean)
  if (!words.length) return true
  const hay = fields.filter(Boolean).join('\n').toLowerCase()
  return words.every((w) => hay.includes(w))
}
