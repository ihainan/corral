import { useEffect, useState } from 'react'
import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'
import type { ExitedAgentItem } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController } from '../loadRetry'
import { getPrefs, usePrefs } from '../prefs'
import type { HostAgentsDeltaMsg } from './observerDeltaLogic'
import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'
import {
  AGENTS_COVER_GAIN_THROTTLE_MS,
  agentsNextPollDelay,
  beginSessionsRead,
  createAgentsHintCoalescer,
  createSessionsFreshness,
  failSessionsRead,
  isSessionsListCurrent,
  markSessionsDirty,
  needsSessionsCatchUp,
  succeedSessionsRead,
} from './pushEventsLogic'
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
let bgAckVer = 0
let bgAckCacheKey = ''
let bgAckCacheRaw: string | null = null
let bgAckCacheParsed: Record<string, number> = {}
function readBgAckRaw(key: string): string | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage.getItem(key) : null
  } catch {
    return null
  }
}
function bgAcks(): Record<string, number> {
  const key = scopedUserKey(BG_ACK)
  const raw = readBgAckRaw(key)
  if (key === bgAckCacheKey && raw === bgAckCacheRaw) return bgAckCacheParsed
  bgAckCacheKey = key
  bgAckCacheRaw = raw
  try {
    const v = JSON.parse(raw ?? '{}')
    bgAckCacheParsed = v && typeof v === 'object' ? v : {}
  } catch {
    bgAckCacheParsed = {}
  }
  return bgAckCacheParsed
}
export function ackBg(key: string, since: number) {
  try {
    const all = { ...bgAcks() }
    if (all[key] === since) return
    all[key] = since
    const keys = Object.keys(all)
    for (const k of keys.slice(0, Math.max(0, keys.length - 100))) delete all[k]
    const storageKey = scopedUserKey(BG_ACK)
    const raw = JSON.stringify(all)
    localStorage.setItem(storageKey, raw)
    bgAckCacheKey = storageKey
    bgAckCacheRaw = raw
    bgAckCacheParsed = all
    bgAckVer++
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
// --enable-auto-mode", "aswap run ...", "codex resume <uuid>" — or bare brand /
// greeting strings like "✳ Claude Code", "Antigravity CLI", "OC | Greeting".)
const LAUNCH =
  /^(?:(?:claude|codex|opencode|gemini|agy|antigravity|devin|pi)(?:\s+(?:resume|continue|run|-\S+)(?:\s+\S+)*)?|aswap\s+run(?:\s+\S+)*)$/i
const BARE_BRAND_TITLE = new Set([
  'claude',
  'claude code',
  'antigravity',
  'antigravity cli',
  'agy',
  'codex',
  'openai codex',
  'opencode',
  'oc',
  'devin',
  'pi',
  'greeting',
  'new chat',
  'untitled',
  '新对话',
])
const BRAND_TITLE_PREFIXES: readonly RegExp[] = [
  /^antigravity(?:\s+cli)?\s*[·|]\s*/i,
  /^(?:opencode|oc)\s*[·|]\s*/i,
  /^claude\s+code\s*[·|]\s*/i,
  /^codex\s*[·|]\s*/i,
]
function cleanAgentPaneTitle(raw: string): string {
  let t = paneTitle(raw)
  if (!t || LAUNCH.test(t)) return ''
  for (const rx of BRAND_TITLE_PREFIXES) {
    if (rx.test(t)) {
      t = t.replace(rx, '').trim()
      break
    }
  }
  if (!t || LAUNCH.test(t) || BARE_BRAND_TITLE.has(t.toLowerCase())) return ''
  return t
}
export const paneName = (a: HerdrAgent, hostShort?: string) => {
  if (a.thread_title) {
    const tt = cleanAgentPaneTitle(a.thread_title)
    if (tt) return tt
  }
  // (Devin titles its pane "devin: <its session's title>", the folder's name till it has one.)
  let t = a.bare_title ? '' : paneTitle(a.title)
  if (isDefaultShellTitle(t, hostShort)) return ''
  if (isDevin(a.agent)) {
    t = t.replace(/^devin:\s*/i, '')
    if (t === a.cwd.split('/').filter(Boolean).pop()) t = ''
  }
  return cleanAgentPaneTitle(t)
}

function isMuxSummary(m: SessionInfo['meta']): m is HerdrSummary | TmuxSummary {
  return !!m && (m.t === 'herdr' || m.t === 'tmux')
}

interface ListAgentsCacheEntry {
  standaloneExited: readonly ExitedAgentItem[]
  bgAckVer: number
  bgAckKey: string
  bgAckRaw: string | null
  hasStaleCandidate: boolean
  validFrom: number
  validUntil: number
  result: { rows: AgentRow[]; others: SessionInfo[] }
  byKey: Map<string, AgentRow>
}
let listAgentsCache = new WeakMap<SessionInfo[], ListAgentsCacheEntry>()
let herdrGenObserveVer = 0
interface HerdrSnapshotCache {
  list: SessionInfo[]
  exited: readonly ExitedAgentItem[]
  viewSeq: number
  genVer: number
  sessionsById: Map<string, SessionInfo>
  byKey: Map<string, AgentRow>
  snapshots: Map<string, { gen: number; paneTitle: string } | undefined>
}
let herdrSnapshotCache: HerdrSnapshotCache | null = null

function listAgentsCached(
  sessions: SessionInfo[],
  now: number,
  standaloneExited: readonly ExitedAgentItem[],
): ListAgentsCacheEntry {
  const cached = listAgentsCache.get(sessions)
  if (
    cached &&
    cached.standaloneExited === standaloneExited &&
    now >= cached.validFrom &&
    now <= cached.validUntil
  ) {
    if (!cached.hasStaleCandidate) return cached
    const curAckKey = scopedUserKey(BG_ACK)
    if (
      cached.bgAckVer === bgAckVer &&
      cached.bgAckKey === curAckKey &&
      cached.bgAckRaw === readBgAckRaw(curAckKey)
    ) {
      return cached
    }
  }
  const byKey = new Map<string, AgentRow>()
  const seenInstances = new Set<string>()
  const others: SessionInfo[] = []
  let validFrom = -Infinity
  let validUntil = Infinity
  let hasStaleCandidate = false
  const putRow = (s: SessionInfo, a: HerdrAgent, wsMeta: { ws: string; wsId: string; wsNum?: number; wsAutoRename?: boolean }, m: HerdrSummary | TmuxSummary, hostReconnecting: boolean) => {
    const baseKey = agentKey(s, a.pane_id)
    const known = (STATUS_ORDER as string[]).includes(a.status) ? (a.status as AgentStatus) : 'unknown'
    // R3-8: Exited rows ALWAYS use an instance-qualified `exited-row|...` key
    // (never the bare pane key), so selecting a sole exited row in a pane is never
    // overwritten if a new live agent later starts in the same pane.
    let key = baseKey
    if (a.exited) {
      key = `exited-row|${baseKey}|${a.instance_id || a.since || byKey.size}`
    }
    const had = byKey.get(key)
    if (had) {
      if (a.exited && (!had.a.exited || (a.instance_id && had.a.instance_id !== a.instance_id))) {
        key = `exited-row|${baseKey}|${a.instance_id || a.since || byKey.size}`
      } else if (!((had.lost || had.reconnecting) && !m.lost && !hostReconnecting)) {
        return
      }
    }
    if (a.instance_id) seenInstances.add(`${s.host_id}|${a.instance_id}`)
    if (hostReconnecting) {
      byKey.set(key, { key, s, a, ...wsMeta, status: 'unknown', reconnecting: true, last: known === 'unknown' ? undefined : known })
    } else if (m.lost) {
      byKey.set(key, { key, s, a, ...wsMeta, status: 'unknown', lost: true, lostAt: m.lost_at, last: known === 'unknown' ? undefined : known })
    } else {
      if ((known === 'done' || known === 'idle') && a.bg === 'running' && a.bg_since) {
        const threshold = a.bg_since + BG_STALE
        if (now > threshold) {
          hasStaleCandidate = true
          if (threshold + 1 > validFrom) validFrom = threshold + 1
        } else {
          if (threshold < validUntil) validUntil = threshold
        }
      }
      byKey.set(key, { key, s, a, ...wsMeta, ...withBg(key, a, known, now) })
    }
  }
  for (const s of sessions) {
    const m = s.meta
    const hasSummary =
      (s.persistence === 'herdr' && m?.t === 'herdr') ||
      (s.persistence === 'tmux' && m?.t === 'tmux') ||
      (s.persistence === 'acp' && m?.t === 'herdr')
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
      ...(item.alert_tag ? { alert_tag: item.alert_tag } : {}),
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
  const bgAckKey = hasStaleCandidate ? scopedUserKey(BG_ACK) : ''
  const entry: ListAgentsCacheEntry = {
    standaloneExited,
    bgAckVer,
    bgAckKey,
    bgAckRaw: hasStaleCandidate ? readBgAckRaw(bgAckKey) : null,
    hasStaleCandidate,
    validFrom,
    validUntil,
    result: { rows, others },
    byKey,
  }
  listAgentsCache.set(sessions, entry)
  return entry
}

export function listAgents(
  sessions: SessionInfo[],
  now = Date.now(),
  standaloneExited: readonly ExitedAgentItem[] = lastStandaloneExited,
): { rows: AgentRow[]; others: SessionInfo[] } {
  return listAgentsCached(sessions, now, standaloneExited).result
}

// The running sessions, polled while on (one request at a time; every
// HIDDEN_EVERY while the page is behind another). null until the first answer.
export const HIDDEN_EVERY = 30000

// The page's title says where the user currently is and how many agents wait
// for an answer (n), so a browser tab or standalone PWA window always reflects
// both location and attention state.
// The app icon (where installed and allowed) says it too. null: no longer
// known here (the page left): the title plain, the icon as it was (alerts
// keep it, see sw.js).
const MAX_PAGE_LOCATION_TITLE_LEN = 60
let lastWaitingCount: number | null = null
let directLocationTitle: string | null = null
let activeRouteScope: string | null = null
let routeFallbackTitle: string | null = null
const scopedLocationTitles = new Map<string, string>()

function normalizeTitlePart(title: string | null | undefined): string | null {
  if (!title) return null
  const clean = title.replace(/\s+/g, ' ').trim()
  return clean || null
}

export function formatWindowTitle(waitingCount: number | null, locationTitle: string | null): string {
  const clean = normalizeTitlePart(locationTitle)
  const clipped =
    clean && clean.length > MAX_PAGE_LOCATION_TITLE_LEN
      ? clean.slice(0, MAX_PAGE_LOCATION_TITLE_LEN - 1).trimEnd() + '…'
      : clean
  const base = clipped && clipped !== 'Corral' ? `${clipped} — Corral` : 'Corral'
  return waitingCount ? `(${waitingCount}) ${base}` : base
}

function effectiveLocationTitle(): string | null {
  if (directLocationTitle !== null) return directLocationTitle
  if (activeRouteScope && scopedLocationTitles.has(activeRouteScope)) {
    return scopedLocationTitles.get(activeRouteScope) ?? routeFallbackTitle
  }
  return routeFallbackTitle
}

function syncDocumentTitle() {
  if (typeof document === 'undefined') return
  document.title = formatWindowTitle(lastWaitingCount, effectiveLocationTitle())
}

export function setPageLocationTitle(title: string | null) {
  const next = normalizeTitlePart(title)
  directLocationTitle = next
  if (next === null) {
    activeRouteScope = null
    routeFallbackTitle = null
    scopedLocationTitles.clear()
  }
  syncDocumentTitle()
}

export function setRouteLocationTitle(scope: string | null, fallbackTitle: string | null) {
  directLocationTitle = null
  activeRouteScope = scope
  routeFallbackTitle = normalizeTitlePart(fallbackTitle)
  syncDocumentTitle()
}

export function setScopedLocationTitle(scope: string, title: string | null) {
  const next = normalizeTitlePart(title)
  if (next === null) scopedLocationTitles.delete(scope)
  else scopedLocationTitles.set(scope, next)
  if (directLocationTitle === null && activeRouteScope === scope) {
    syncDocumentTitle()
  }
}

export function waitingTitle(n: number | null, list?: SessionInfo[] | null) {
  lastWaitingCount = n && n > 0 ? n : null
  syncDocumentTitle()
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
let exitedAgentsSettled = false
let exitedAsking = false
let exitedAgain = false
let exitedCtl: AbortController | null = null
let exitedReqSeq = 0
let exitedBackoffUntil = 0
const EXITED_BACKOFF_MS = 30_000

function abortExitedAgents() {
  exitedReqSeq++
  exitedAsking = false
  exitedAgain = false
  exitedBackoffUntil = 0
  exitedAgentsSettled = false
  if (exitedCtl) {
    const c = exitedCtl
    exitedCtl = null
    c.abort()
  }
}

let pollerRestartQueued = false
onAuthChange(() => {
  abortExitedAgents()
  if (sharedPoller) {
    const p = sharedPoller
    sharedPoller = null
    p.dispose()
  }
  if (pollSubscribers.size > 0 && !pollerRestartQueued) {
    pollerRestartQueued = true
    queueMicrotask(() => {
      pollerRestartQueued = false
      if (!sharedPoller && pollSubscribers.size > 0) {
        sharedPoller = startSharedSessionsPoller()
      }
    })
  }
})

export function setExitedAgentsEnabled(enabled: boolean) {
  const prev = exitedAgentsEnabledFlag
  exitedAgentsEnabledFlag = enabled
  if (!enabled) {
    const wasUnsettled = !exitedAgentsSettled
    exitedAgentsSettled = true
    if (lastStandaloneExited.length > 0 || wasUnsettled) {
      lastStandaloneExited = []
      if (lastList) {
        const prevAt = listReadAt.get(lastList) ?? 0
        lastList = [...lastList]
        markRead(lastList, prevAt)
      }
      told()
    }
  } else if (enabled && !prev) {
    exitedAgentsSettled = false
    if (lastList !== null) {
      refreshExitedAgents()
    }
  }
  sharedPoller?.recomputeSchedule(false)
}

export function isExitedAgentsEnabled(): boolean {
  return exitedAgentsEnabledFlag
}

export function isExitedAgentsSettled(): boolean {
  return !exitedAgentsEnabledFlag || exitedAgentsSettled
}

export function isExitedAgentsLoading(): boolean {
  return exitedAgentsEnabledFlag && (!exitedAgentsSettled || exitedAsking)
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
  sharedPoller?.recomputeSchedule(false)
}

// Fetch standalone exited agents independently from /api/sessions so a slow or
// failing /api/exited-agents call never blocks the live sessions poll, and skip
// it completely when CORRAL_EXITED_AGENTS is disabled.
export function refreshExitedAgents(): void {
  if (!exitedAgentsEnabledFlag) return
  if (Date.now() < exitedBackoffUntil) return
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
      exitedBackoffUntil = 0
      if (ex.enabled === false) {
        setExitedAgentsEnabled(false)
        return
      }
      const wasSettled = exitedAgentsSettled
      exitedAgentsSettled = true
      if (!exitedAgain) exitedAsking = false
      if (Array.isArray(ex.agents)) {
        noteExitedAgents(ex.agents, true)
      } else if (!wasSettled || !exitedAgain) {
        if (lastList) {
          const prevAt = listReadAt.get(lastList) ?? 0
          lastList = [...lastList]
          markRead(lastList, prevAt)
        }
        told()
      }
    })
    .catch(() => {
      if (seq !== exitedReqSeq || gen !== authGen() || ctl.signal.aborted) return
      exitedBackoffUntil = Date.now() + EXITED_BACKOFF_MS
      exitedAgain = false
      exitedAsking = false
      if (!exitedAgentsSettled) {
        exitedAgentsSettled = true
      }
      if (lastList) {
        const prevAt = listReadAt.get(lastList) ?? 0
        lastList = [...lastList]
        markRead(lastList, prevAt)
      }
      told()
    })
    .finally(() => {
      if (exitedCtl === ctl) exitedCtl = null
      if (seq !== exitedReqSeq) return
      exitedAsking = false
      if (exitedAgain && exitedAgentsEnabledFlag && gen === authGen() && Date.now() >= exitedBackoffUntil) {
        exitedAgain = false
        refreshExitedAgents()
      } else {
        exitedAgain = false
      }
    })
}

let visibleHostIds: number[] | null = null
let cachedHosts: { gen: number; list: Host[] } | null = null
const visibleHostListeners = new Set<() => void>()
export function noteVisibleHosts(ids: number[]) {
  const clean = [...new Set(ids.filter((id) => Number.isFinite(id) && id > 0))].sort((a, b) => a - b)
  if (visibleHostIds && visibleHostIds.length === clean.length && visibleHostIds.every((v, i) => v === clean[i])) return
  visibleHostIds = clean
  visibleHostListeners.forEach((f) => f())
}
export function noteCachedHosts(list: Host[]) {
  cachedHosts = { gen: authGen(), list }
}
export function readCachedHosts(): Host[] {
  return cachedHosts && cachedHosts.gen === authGen() ? cachedHosts.list : []
}

// (Another account signed in, or none: nothing of the one before stays.)
export function forgetSessions() {
  abortExitedAgents()
  expects = []
  clearExpectTimer()
  rawList = null
  serverRawList = null
  lastList = null
  lastAppliedReqId = 0
  listUpdateSeq = 0
  listViewSeq = 0
  lastListError = null
  lastListMeta = null
  pushEndedAtReq.clear()
  explicitlyClosedIds.clear()
  lastStandaloneExited = []
  visibleHostIds = null
  cachedHosts = null
  herdrGens.clear()
  herdrGenObserveVer++
  listAgentsCache = new WeakMap()
  herdrSnapshotCache = null
  bgAckVer++
  bgAckCacheKey = ''
  bgAckCacheRaw = null
  bgAckCacheParsed = {}
  listFailed = false
  persistedTitlesCache = null
  persistedTitlesCacheKey = ''
  discoveredShellCountsByHost.clear()
  shellCountListeners.forEach((f) => f())
  told()
  visibleHostListeners.forEach((f) => f())
}

// Whoever reads the session list says so here (the agents page's poll, the
// hosts page's), and whoever shows what it says (the navigation's count)
// learns of it: one list, not a poll of its own beside each. failed: the
// last read did not come back (what is known is no longer current).
let listFailed = false
let lastListError: unknown = null
let sessionsReqSeq = 0
let lastAppliedReqId = 0
let listUpdateSeq = 0
let listViewSeq = 0
let serverRawList: SessionInfo[] | null = null
const MAX_PUSH_ENDED = 256
const pushEndedAtReq = new Map<string, number>()
const explicitlyClosedIds = new Set<string>()
function trimBounded(col: Map<string, number> | Set<string>) {
  if (col.size <= MAX_PUSH_ENDED) return
  const oldest = col.keys().next().value
  if (oldest !== undefined) col.delete(oldest)
}
export function beginSessionsFetch(): number {
  return ++sessionsReqSeq
}
export function currentSessionsReqSeq(): number {
  return sessionsReqSeq
}
export const isExplicitlyClosedSession = (id: string): boolean => explicitlyClosedIds.has(id)
interface SessionsListMeta {
  reqId: number
  fetchedAt: number
  readAtGw: number
  instance: string | null
  signedIn: number
  seq: number
}
let lastListMeta: SessionsListMeta | null = null
const listeners = new Set<() => void>()
const told = () => listeners.forEach((f) => f())
const isActiveSession = (st: SessionInfo['state']): boolean => st === 'running' || st === 'reconnecting'

export function sessionsUpdateSeq(): number {
  return listUpdateSeq
}

export function latestSessions(): SessionInfo[] | null {
  return rawList ? [...rawList] : null
}

export interface SessionsResponseMeta {
  reqId: number
  fetchedAt: number
  instance: string | null
  signedIn?: number
}

export interface SessionsFeedSnapshot {
  raw: SessionInfo[] | null
  serverRaw: SessionInfo[] | null
  sessions: SessionInfo[] | null
  failed: boolean
  error: unknown
  reqId: number
  fetchedAt: number
  readAtGw: number
  instance: string | null
  signedIn: number
  seq: number
  rawSeq: number
}

function currentFeedSnapshot(): SessionsFeedSnapshot {
  return {
    raw: rawList ? [...rawList] : null,
    serverRaw: serverRawList ? [...serverRawList] : null,
    sessions: lastList,
    failed: listFailed,
    error: lastListError,
    reqId: lastListMeta?.reqId ?? 0,
    fetchedAt: lastListMeta?.fetchedAt ?? 0,
    readAtGw: lastListMeta?.readAtGw ?? 0,
    instance: lastListMeta?.instance ?? null,
    signedIn: lastListMeta?.signedIn ?? authGen(),
    seq: lastListMeta?.seq ?? 0,
    rawSeq: listViewSeq,
  }
}

export function noteSessions(all: SessionInfo[], at: number, meta: SessionsResponseMeta): boolean
export function noteSessions(all: null, at?: number, reqSeq?: number, meta?: { error?: unknown }): boolean
export function noteSessions(
  all: SessionInfo[] | null,
  at = 0,
  reqSeqOrMeta?: number | SessionsResponseMeta,
  errorMeta?: { error?: unknown },
): boolean {
  if (all === null) {
    const reqSeq = typeof reqSeqOrMeta === 'number' ? reqSeqOrMeta : undefined
    if (reqSeq !== undefined && listUpdateSeq !== reqSeq) return false
    listFailed = true
    if (errorMeta && 'error' in errorMeta) lastListError = errorMeta.error
    told()
    return true
  }
  const meta = typeof reqSeqOrMeta === 'object' && reqSeqOrMeta !== null ? reqSeqOrMeta : undefined
  const reqId = typeof meta?.reqId === 'number' ? meta.reqId : beginSessionsFetch()
  if (reqId < lastAppliedReqId) return false
  const fetchedAt = typeof meta?.fetchedAt === 'number' && meta.fetchedAt > 0 ? meta.fetchedAt : Date.now()
  const inst = meta?.instance || null
  const signedIn = meta?.signedIn ?? authGen()
  lastAppliedReqId = reqId
  listUpdateSeq++
  listViewSeq++
  const active = all.filter((x) => isActiveSession(x.state) && (pushEndedAtReq.get(x.id) ?? -1) < reqId)
  serverRawList = active
  rawList = active
  lastList = withExpected(rawList)
  observeHerdrGenerations(lastList)
  markRead(lastList, at)
  listFailed = false
  lastListError = null
  lastListMeta = {
    reqId,
    fetchedAt,
    readAtGw: at,
    instance: inst,
    signedIn,
    seq: listUpdateSeq,
  }
  told()
  return true
}

// Applies a real-time session_state push event from /api/events/ws to the cached
// session list so AgentsChat, ConversationView, TerminalTabs, and navigation
// badges reflect host reconnect progress, recovery, and cross-device open/close
// immediately.
export function applySessionStatePush(msg: {
  session: string
  host: number
  state: SessionInfo['state']
  attempt?: number
  next_retry_at?: number
  reason?: string
  reason_code?: string
}) {
  // host === 0 identifies a shared-session hint for a read-only watcher (not an
  // owned session returned by GET /api/sessions).
  if (msg.host === 0) return
  if (msg.state === 'running') {
    pushEndedAtReq.delete(msg.session)
    explicitlyClosedIds.delete(msg.session)
  } else if (msg.state !== 'reconnecting') {
    pushEndedAtReq.delete(msg.session)
    pushEndedAtReq.set(msg.session, sessionsReqSeq)
    trimBounded(pushEndedAtReq)
    if (msg.state === 'closed' && msg.reason_code !== 'server_shutdown' && msg.reason !== 'server shutting down') {
      explicitlyClosedIds.delete(msg.session)
      explicitlyClosedIds.add(msg.session)
      trimBounded(explicitlyClosedIds)
    }
  }
  const idx = rawList ? rawList.findIndex((x) => x.id === msg.session) : -1
  if (!rawList || idx < 0) {
    readSessionsFromPush()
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
  } else if (msg.state === 'running') {
    const next: SessionInfo = {
      ...cur,
      state: 'running',
      reconnect_attempt: undefined,
      next_retry_at: undefined,
      reason: undefined,
      reason_code: undefined,
    }
    rawList = rawList.map((x, i) => (i === idx ? next : x))
  } else {
    rawList = rawList.filter((x) => x.id !== msg.session)
  }
  lastList = withExpected(rawList)
  listViewSeq++
  told()
  readSessionsFromPush()
}

const discoveredShellCountsByHost = new Map<number, number>()
const shellCountListeners = new Set<() => void>()

export function getTotalDiscoveredShellCount(): number {
  let n = 0
  for (const v of discoveredShellCountsByHost.values()) n += v
  return n
}

export function useDiscoveredShellCount(): number {
  const [n, setN] = useState(getTotalDiscoveredShellCount)
  useEffect(() => {
    const on = () => setN(getTotalDiscoveredShellCount())
    shellCountListeners.add(on)
    on()
    return () => void shellCountListeners.delete(on)
  }, [])
  return n
}

function isObsSession(s: SessionInfo): boolean {
  return s.observed === true || s.id.startsWith('obs_')
}

function obsCoveredByReal(obs: SessionInfo, real: SessionInfo): boolean {
  if (obs.host_id !== real.host_id || obs.persistence !== real.persistence) return false
  if (obs.persistence === 'tmux') {
    const obsSid = obs.tmux_session_id || obs.identity_tuple?.session_id || (obs.meta?.t === 'tmux' ? obs.meta.session_id : '')
    const realSid = real.tmux_session_id || (real.meta?.t === 'tmux' ? real.meta.session_id : '')
    const obsSock = obs.identity_tuple?.socket_path || obs.tmux_socket || ''
    const realSock = (real.meta?.t === 'tmux' ? real.meta.socket_path : '') || real.tmux_socket || ''
    if (obsSid && realSid) {
      if (obsSid !== realSid) return false
      if (obsSock && realSock && obsSock !== realSock) return false
      return true
    }
    return !!obs.mux_session && obs.mux_session === real.mux_session && obsSock === realSock
  }
  if (obs.persistence === 'herdr') {
    const a = (obs.mux_session ?? '').trim() || 'default'
    const b = (real.mux_session ?? '').trim() || 'default'
    return a === b
  }
  return false
}

// Applies an incremental HostObserver `host_agents_delta` frame directly to
// the in-memory session cache without triggering a GET /api/sessions refetch storm.
export function applyHostAgentsDeltaPush(msg: {
  t: 'host_agents_delta'
  host: number
  upserts?: unknown[]
  removed?: string[]
  shell_count?: number
}) {
  if (typeof msg.shell_count === 'number' && Number.isFinite(msg.shell_count)) {
    const prev = discoveredShellCountsByHost.get(msg.host) ?? 0
    if (prev !== msg.shell_count) {
      if (msg.shell_count > 0) discoveredShellCountsByHost.set(msg.host, msg.shell_count)
      else discoveredShellCountsByHost.delete(msg.host)
      shellCountListeners.forEach((fn) => fn())
    }
  }
  const delta: HostAgentsDeltaMsg = {
    t: 'host_agents_delta',
    host: msg.host,
    upserts: Array.isArray(msg.upserts) ? (msg.upserts as SessionInfo[]) : [],
    removed: Array.isArray(msg.removed) ? msg.removed : [],
    shell_count: msg.shell_count,
  }
  const removed = new Set(delta.removed ?? [])
  const next: SessionInfo[] = []
  const byId = new Map<string, number>()
  for (const s of rawList ?? []) {
    if (removed.has(s.id) && isObsSession(s)) continue
    byId.set(s.id, next.length)
    next.push(s)
  }
  for (const u of delta.upserts ?? []) {
    if (!u || typeof u.id !== 'string' || !u.id) continue
    const idx = byId.get(u.id)
    if (idx !== undefined) next[idx] = u
    else {
      byId.set(u.id, next.length)
      next.push(u)
    }
  }
  const reals = next.filter((s) => !isObsSession(s))
  const patched = reals.length === 0 ? next : next.filter((s) => !isObsSession(s) || !reals.some((r) => obsCoveredByReal(s, r)))
  serverRawList = patched
  rawList = patched
  lastList = withExpected(rawList)
  observeHerdrGenerations(lastList)
  listViewSeq++
  listFailed = false
  lastListError = null
  told()
}

// A change asked for here and answered, shown at once — not when the next
// read of the list, seconds later, says it (11-14: a name given, the list
// and the title said the old one for three seconds). Laid over each list
// read until one says it of itself (seen), or for a while at most; the list
// is read again at once.
type Expect = { id: string; apply: (s: SessionInfo) => SessionInfo; seen: (s: SessionInfo) => boolean; until: number }
let expects: Expect[] = []
let expectTimer: ReturnType<typeof setTimeout> | undefined
let rawList: SessionInfo[] | null = null
const EXPECT_MS = 15000
function clearExpectTimer() {
  if (expectTimer !== undefined) {
    clearTimeout(expectTimer)
    expectTimer = undefined
  }
}
function syncExpectTimer() {
  clearExpectTimer()
  if (!expects.length) return
  let earliest = expects[0].until
  for (let i = 1; i < expects.length; i++) if (expects[i].until < earliest) earliest = expects[i].until
  expectTimer = setTimeout(() => {
    expectTimer = undefined
    if (rawList) {
      lastList = withExpected(rawList)
      observeHerdrGenerations(lastList)
      markRead(lastList, listReadAt.get(rawList) ?? 0)
      told()
    } else {
      const now = Date.now()
      expects = expects.filter((x) => x.until > now)
      syncExpectTimer()
    }
  }, Math.max(0, earliest - Date.now()))
}
function withExpected(list: SessionInfo[]): SessionInfo[] {
  const now = Date.now()
  expects = expects.filter((x) => {
    const s = list.find((y) => y.id === x.id)
    return x.until > now && !!s && !x.seen(s)
  })
  syncExpectTimer()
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
  } else {
    syncExpectTimer()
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

const PERSIST_FALLBACK_RE = /^.+ · (?:Claude Code|Codex|OpenCode|Antigravity|Devin|pi)$/
const PERSIST_SLASH_OR_OPT_RE = /^(?:\/[a-z0-9:_-]+(?:\s+\S{0,32})?|[A-F]|\d{1,2}|(?:选|选择|方案|option|choice)\s*[A-F0-9]+)$/i
const PERSIST_TERSE_EXACT = new Set([
  'yes', 'yeah', 'yep', 'no', 'ok', 'okay', 'sure', 'fine', 'lgtm', 'ship it', 'do it',
  'go ahead', 'proceed', 'continue', 'keep going', 'resume', 'commit', 'push',
  'commit + push', 'commit and push', 'deploy', 'deploy to prod', 'deploy to production',
  'delete', 'cancel', 'stop', 'retry',
  '好', '好的', '行', '可以', '嗯', '收到', '明白', '同意', '确认',
  '做', '做吧', '全部做', '全部做吧', '都做', '都做吧', '修改', '修改吧', '改吧',
  '继续', '继续吧', '继续你的工作', '提交', '提交吧', '推送', '部署', '部署吧',
  '部署到生产环境', '删除', '删除吧', '汇报进度', '汇报一下当前的进度',
  '好的，你来整理和设计方案', '可以，做吧', '你被 kill 了', '你被kill了',
])

function isPersistableAgentTitle(raw: string): boolean {
  const t = cleanAgentPaneTitle(raw)
  if (!t) return false
  if (PERSIST_FALLBACK_RE.test(t)) return false
  if (PERSIST_SLASH_OR_OPT_RE.test(t)) return false
  const stripped = t.replace(/[.!?,;~…？！。，；、]+$/g, '').trim()
  if (!stripped) return false
  if (PERSIST_TERSE_EXACT.has(stripped.toLowerCase()) || PERSIST_TERSE_EXACT.has(stripped.replace(/\s+/g, ''))) {
    return false
  }
  return true
}

export function persistAgentTitle(sessionId: string | undefined, title: string | undefined): void {
  const sid = (sessionId ?? '').trim()
  const raw = (title ?? '').trim()
  if (!sid || !raw || sid === '00000000-0000-0000-0000-000000000000') return
  if (!isPersistableAgentTitle(raw)) return
  const t = cleanAgentPaneTitle(raw)
  if (!t) return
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
  const v = loadPersistedTitles().get(sid)
  return v && isPersistableAgentTitle(v) ? cleanAgentPaneTitle(v) : undefined
}

// Whether a herdr subagent shares the same workspace as its parent pane, so
// tabs, palette, status bar, and alerts avoid echoing the parent workspace name.
export function hasSameWsParent(r: AgentRow, rows: readonly AgentRow[]): boolean {
  if (r.lost || !r.a.parent_pane || !r.wsId) return false
  const parentKey = agentKey(r.s, r.a.parent_pane)
  const parent = rows.find((x) => x.key === parentKey)
  return !!parent && parent.wsId === r.wsId
}

// Single shared agent naming function used across sidebar, tabs, status bar
// popup, command palette, peer senders, and in-page alerts so the same agent
// never appears under different names in different places.
export function unifiedAgentTitle(
  r: AgentRow,
  opts?: { cachedTitle?: string; sameWsParent?: boolean },
): string {
  const hostShort = r.s.meta?.t === 'tmux' ? r.s.meta.host_short : undefined
  const threadNamed =
    (isCodex(r.a.agent) || isAgy(r.a.agent)) && r.a.thread_title ? cleanAgentPaneTitle(r.a.thread_title) : ''
  const cachedNamed = opts?.cachedTitle ? cleanAgentPaneTitle(opts.cachedTitle) : ''
  const readNamed = titleRead(r) ? cleanAgentPaneTitle(titleRead(r)!) : ''
  const named =
    threadNamed ||
    cachedNamed ||
    readNamed ||
    paneName(r.a, hostShort) ||
    readPersistedAgentTitle(r.a.session) ||
    ''
  if (r.s.persistence === 'tmux') {
    return tmuxRowTitle({
      sessionTitle: named,
      windowName: r.ws,
      autoRename: r.wsAutoRename,
      currentCmd: r.a.current_cmd,
      cwd: r.a.cwd,
      agent: r.a.agent,
    })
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
export const rowTitle = (r: AgentRow, opts?: { sameWsParent?: boolean }) => unifiedAgentTitle(r, opts)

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
      if (hitInst) return rowTitle(hitInst, { sameWsParent: hasSameWsParent(hitInst, rows) })
    }
    const entries = rows.map((r) => ({ key: r.key, s: r.s, pane: r.a.pane_id, row: r }))
    const stable = parseStableSessionIdentity(u.searchParams)
    const hit = resolveAgentDeepLink(
      entries,
      lastList,
      { s: sid, pane, ...(inst ? { inst } : {}), ...(stable ? { stable } : {}) },
      { exitedAgentsOn: exitedAgentsEnabledFlag || rows.some((r) => !!r.a.exited) },
    )
    return hit ? rowTitle(hit.row, { sameWsParent: hasSameWsParent(hit.row, rows) }) : undefined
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
  if (s.ephemeral || s.host_id <= 0) return null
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
// every visible host is covered by corrald push).
const VISIBLE_EVERY = 15000
const sessionHostIds = (list: SessionInfo[] | null): number[] => {
  if (!list || !list.length) return []
  const ids = new Set<number>()
  for (const s of list) if (s.host_id > 0) ids.add(s.host_id)
  return [...ids]
}
const exitedHostIds = (): number[] => {
  if (!exitedAgentsEnabledFlag || !lastStandaloneExited.length) return []
  const ids = new Set<number>()
  for (const ex of lastStandaloneExited) if (ex.host_id > 0) ids.add(ex.host_id)
  return [...ids]
}

// Single shared /api/sessions poller shared by TerminalTabs, useRunningSessions
// (AgentsChat & Command Palette), and useWaitingCount. Every mounted consumer
// registers its desired fast-poll interval; one timer runs at the minimum
// interval (slowing to 60s when every visible host is covered by push, or 10s
// when every active-session/exited-agent host is covered while an idle host is
// uncovered, or HIDDEN_EVERY while the tab is hidden), and unmounting any one
// consumer leaves the remaining consumers polling uninterrupted.
interface SharedSessionsPoller {
  recomputeSchedule: (triggerIfEmpty?: boolean) => void
  dispose: () => void
}
const pollSubscribers = new Map<symbol, number>()
let sharedPoller: SharedSessionsPoller | null = null

function activeMinEvery(): number {
  let min = VISIBLE_EVERY
  let first = true
  for (const ms of pollSubscribers.values()) {
    if (first || ms < min) {
      min = ms
      first = false
    }
  }
  return min
}

function startSharedSessionsPoller(): SharedSessionsPoller {
  let stopped = false
  let timer: ReturnType<typeof setTimeout> | undefined
  let scheduledMs: number | null = null
  let coverGainTimer: ReturnType<typeof setTimeout> | undefined
  let lastCoverGainFlushAt = -Infinity
  const watchSrc = Symbol('shared-sessions')
  let unwatch = () => {}
  let freshness = createSessionsFreshness()
  let prevConnected = isPushConnected()
  const prevHostCovered = new Map<number, boolean>()

  const requiredCoverHosts = (): number[] => {
    const ids = new Set<number>(sessionHostIds(lastList))
    for (const id of exitedHostIds()) ids.add(id)
    return [...ids]
  }
  const snapshotHostCover = () => {
    for (const id of visibleHostIds ?? []) prevHostCovered.set(id, isPushHostCovered(id))
    for (const id of requiredCoverHosts()) prevHostCovered.set(id, isPushHostCovered(id))
  }
  const syncWatch = () => {
    const ids = new Set<number>(visibleHostIds ?? [])
    for (const id of requiredCoverHosts()) ids.add(id)
    unwatch = watchPushHosts(watchSrc, [...ids])
  }
  const nextDelay = () =>
    agentsNextPollDelay({
      defaultEvery: activeMinEvery(),
      hidden: document.hidden,
      connected: isPushConnected(),
      sessionsLoaded: lastList !== null,
      visibleHostsLoaded: visibleHostIds !== null,
      visibleHosts: visibleHostIds ?? [],
      sessionHosts: sessionHostIds(lastList),
      exitedHosts: exitedHostIds(),
      isHostCovered: isPushHostCovered,
      current: isSessionsListCurrent(freshness),
    })
  const clearPoll = () => {
    clearTimeout(timer)
    timer = undefined
    scheduledMs = null
  }
  const clearCoverGainTimer = () => {
    if (coverGainTimer !== undefined) {
      clearTimeout(coverGainTimer)
      coverGainTimer = undefined
    }
  }
  const schedule = (ms: number) => {
    if (stopped || sessionsCtl.isFatalStopped()) return
    clearPoll()
    scheduledMs = ms
    timer = setTimeout(() => {
      timer = undefined
      scheduledMs = null
      sessionsCtl.trigger({ source: 'poll' })
      if (!stopped && !sessionsCtl.isFatalStopped() && !sessionsCtl.isInFlight() && !sessionsCtl.isAutoRetrying() && timer === undefined) {
        schedule(Math.max(1000, sessionsCtl.nextPollDelay(nextDelay())))
      }
    }, ms)
  }

  let fetchedAt = 0
  let readAtGw = 0
  let respInst: string | null = null
  let reqAuthGen = 0
  let reqId = 0
  let reqSeq = 0
  let reqStartSeq = 0
  let inFlightStartSeq = 0
  let applyingOwn = false

  const sessionsCtl = createLoadRetryController<SessionInfo[]>({
    load: (signal) => {
      const began = beginSessionsRead(freshness)
      freshness = began.state
      reqStartSeq = began.startSeq
      inFlightStartSeq = began.startSeq
      reqId = beginSessionsFetch()
      fetchedAt = Date.now()
      readAtGw = 0
      respInst = null
      reqAuthGen = authGen()
      reqSeq = sessionsUpdateSeq()
      refreshExitedAgents()
      return api<SessionInfo[]>('GET', '/api/sessions', undefined, {
        timeoutMs: 15000,
        signal,
        noEarlyRetry: true,
        onResponse: (r) => {
          readAtGw = readAt(r)
          respInst = r.headers.get('X-Corral-Instance')
        },
      })
    },
    hasData: () => lastList !== null,
    isHidden: () => document.hidden,
    selfRetry: false,
    getAuthGen: authGen,
    onStart: clearPoll,
    onSettled: () => {
      inFlightStartSeq = 0
    },
    onSuccess: (l) => {
      if (stopped) return
      if (!Array.isArray(l)) throw new Error('invalid sessions payload')
      applyingOwn = true
      let accepted = false
      try {
        accepted = noteSessions(l, readAtGw, { reqId, fetchedAt, instance: respInst, signedIn: reqAuthGen })
      } finally {
        applyingOwn = false
      }
      if (accepted) {
        freshness = succeedSessionsRead(freshness, reqStartSeq)
      }
      syncWatch()
      snapshotHostCover()
      if (needsSessionsCatchUp(freshness) && !document.hidden && !sessionsCtl.isFatalStopped() && coverGainTimer === undefined) {
        coalescer.trigger()
      }
      if (!timer) schedule(sessionsCtl.nextPollDelay(nextDelay()))
    },
    onError: ({ error }) => {
      if (stopped) return
      freshness = failSessionsRead(freshness)
      applyingOwn = true
      try {
        noteSessions(null, 0, reqSeq, { error })
      } finally {
        applyingOwn = false
      }
      if (lastList !== null && !sessionsCtl.isFatalStopped()) {
        schedule(sessionsCtl.nextPollDelay(nextDelay()))
      }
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
      noteCachedHosts(hs)
      noteVisibleHosts(hs.map((h) => h.id))
    },
    onError: () => {},
  })

  const unbindSessions = bindLoadRetryBrowserEvents(sessionsCtl, onAuthChange)
  const unbindHosts = bindLoadRetryBrowserEvents(initialHostsCtl, onAuthChange)

  const refreshVisibleHosts = () => {
    const gen = authGen()
    api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, noEarlyRetry: true })
      .then((hs) => {
        if (stopped || gen !== authGen() || !Array.isArray(hs)) return
        noteCachedHosts(hs)
        noteVisibleHosts(hs.map((h) => h.id))
      })
      .catch(() => {})
  }

  const rescheduleIfChanged = () => {
    if (stopped || sessionsCtl.isFatalStopped() || sessionsCtl.isInFlight() || timer === undefined) return
    const want = sessionsCtl.nextPollDelay(nextDelay())
    if (scheduledMs !== null && want !== scheduledMs) schedule(want)
  }

  const coalescer = createAgentsHintCoalescer({
    isHidden: () => document.hidden,
    onFlush: () => {
      if (stopped || document.hidden || sessionsCtl.isFatalStopped()) return
      if (!needsSessionsCatchUp(freshness) || inFlightStartSeq > freshness.dirtySeq) return
      sessionsCtl.trigger({ source: 'push', queueIfInFlight: true })
    },
  })

  const scheduleCoverGainCatchUp = () => {
    if (stopped || document.hidden || sessionsCtl.isFatalStopped()) return
    const now = Date.now()
    const elapsed = now - lastCoverGainFlushAt
    if (elapsed >= AGENTS_COVER_GAIN_THROTTLE_MS) {
      clearCoverGainTimer()
      lastCoverGainFlushAt = now
      coalescer.trigger()
      return
    }
    if (coverGainTimer === undefined) {
      coverGainTimer = setTimeout(() => {
        coverGainTimer = undefined
        if (stopped || document.hidden || sessionsCtl.isFatalStopped()) return
        lastCoverGainFlushAt = Date.now()
        if (needsSessionsCatchUp(freshness)) coalescer.trigger()
      }, AGENTS_COVER_GAIN_THROTTLE_MS - elapsed)
    }
  }

  const onPushTrigger = () => {
    if (stopped || sessionsCtl.isFatalStopped()) return
    freshness = markSessionsDirty(freshness)
    rescheduleIfChanged()
    coalescer.trigger()
  }

  const onVisibleHosts = () => {
    if (stopped) return
    for (const id of visibleHostIds ?? []) {
      if (!prevHostCovered.has(id)) prevHostCovered.set(id, isPushHostCovered(id))
    }
    syncWatch()
    rescheduleIfChanged()
  }

  const onHostsOrState = () => {
    const nowConnected = isPushConnected()
    const connectedJustNow = !prevConnected && nowConnected
    prevConnected = nowConnected

    const needHosts = requiredCoverHosts()
    let hostGainedCover = false
    for (const id of needHosts) {
      const cov = isPushHostCovered(id)
      if (cov && prevHostCovered.get(id) !== true) hostGainedCover = true
      prevHostCovered.set(id, cov)
    }
    for (const id of visibleHostIds ?? []) {
      const cov = isPushHostCovered(id)
      if (sessionsCtl.isInFlight() && cov && prevHostCovered.get(id) !== true) {
        hostGainedCover = true
      }
      prevHostCovered.set(id, cov)
    }

    syncWatch()
    if (connectedJustNow) {
      freshness = markSessionsDirty(freshness)
      if (!stopped && !sessionsCtl.isFatalStopped() && !document.hidden) {
        clearPoll()
        sessionsCtl.trigger({ source: 'resume', queueIfInFlight: true })
        return
      }
    } else if (hostGainedCover) {
      freshness = markSessionsDirty(freshness)
      rescheduleIfChanged()
      scheduleCoverGainCatchUp()
      return
    }
    rescheduleIfChanged()
  }

  const onExternalSessions = () => {
    if (stopped || applyingOwn || lastList === null) return
    // Only settle an automatic initial retry: never abort a manual/in-flight request.
    if (sessionsCtl.isAutoRetrying()) sessionsCtl.markLoaded()
    syncWatch()
    snapshotHostCover()
    if (!timer && !sessionsCtl.isInFlight() && !sessionsCtl.isFatalStopped()) {
      schedule(sessionsCtl.nextPollDelay(nextDelay()))
    } else {
      rescheduleIfChanged()
    }
  }

  const onVisibility = () => {
    if (stopped) return
    if (document.hidden) {
      rescheduleIfChanged()
      return
    }
    if (visibleHostIds !== null) refreshVisibleHosts()
    freshness = markSessionsDirty(freshness)
    if (lastList !== null && !sessionsCtl.isFatalStopped()) {
      sessionsCtl.trigger({ source: 'resume', queueIfInFlight: true })
    }
  }

  const onOnline = () => {
    if (stopped || document.hidden) return
    if (visibleHostIds !== null) refreshVisibleHosts()
    freshness = markSessionsDirty(freshness)
    if (lastList !== null && !sessionsCtl.isFatalStopped()) {
      sessionsCtl.trigger({ source: 'resume', queueIfInFlight: true })
    }
  }

  const now = () => {
    if (stopped) return
    clearPoll()
    if (lastList === null) {
      sessionsCtl.retryNow()
      return
    }
    sessionsCtl.trigger({ force: true, queueIfInFlight: true })
  }

  const offAgents = onPushAgents(onPushTrigger)
  const offState = onPushStateChange(onHostsOrState)
  pushRead.add(onPushTrigger)
  listeners.add(onExternalSessions)
  visibleHostListeners.add(onVisibleHosts)
  readNow.add(now)
  document.addEventListener('visibilitychange', onVisibility)
  if (typeof window !== 'undefined') window.addEventListener('online', onOnline)

  syncWatch()
  snapshotHostCover()
  if (visibleHostIds === null) initialHostsCtl.trigger()
  else refreshVisibleHosts()
  sessionsCtl.trigger()

  return {
    recomputeSchedule(triggerIfEmpty = false) {
      if (stopped) return
      syncWatch()
      if (triggerIfEmpty && lastList === null && !sessionsCtl.isInFlight() && !sessionsCtl.isFatalStopped() && !sessionsCtl.isAutoRetrying()) {
        sessionsCtl.trigger()
        return
      }
      rescheduleIfChanged()
    },
    dispose() {
      stopped = true
      clearPoll()
      clearCoverGainTimer()
      coalescer.cancel()
      unbindSessions()
      unbindHosts()
      offAgents()
      offState()
      pushRead.delete(onPushTrigger)
      listeners.delete(onExternalSessions)
      visibleHostListeners.delete(onVisibleHosts)
      unwatch()
      readNow.delete(now)
      document.removeEventListener('visibilitychange', onVisibility)
      if (typeof window !== 'undefined') window.removeEventListener('online', onOnline)
    },
  }
}

function subscribeSharedSessionsPoll(every: number): () => void {
  const id = Symbol('sessions-poll-sub')
  pollSubscribers.set(id, every)
  if (!sharedPoller) {
    sharedPoller = startSharedSessionsPoller()
  } else {
    sharedPoller.recomputeSchedule(true)
  }
  return () => {
    pollSubscribers.delete(id)
    if (pollSubscribers.size === 0 && sharedPoller) {
      const p = sharedPoller
      sharedPoller = null
      p.dispose()
    } else if (sharedPoller) {
      sharedPoller.recomputeSchedule(false)
    }
  }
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
    const f = () =>
      setV((cur) => {
        const next = read()
        return cur.n === next.n && cur.working === next.working && cur.stale === next.stale ? cur : next
      })
    listeners.add(f)
    f()
    return () => void listeners.delete(f)
  }, [notifySubagents])
  useEffect(() => {
    if (!poll) return
    return subscribeSharedSessionsPoll(VISIBLE_EVERY)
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
  herdrGenObserveVer++
}

// Snapshot of the current monotonic herdr summary generation & normalized pane
// title for a (sessionId, pane) pair from the latest received session list.
// Cached per (lastList, lastStandaloneExited, listViewSeq, herdrGenObserveVer)
// so frequent before/after poll reads are O(1) without rebuilding listAgents().
export function currentHerdrSnapshot(sessionId: string, pane: string | undefined): { gen: number; paneTitle: string } | undefined {
  if (!pane || !lastList) return undefined
  let cache = herdrSnapshotCache
  if (
    !cache ||
    cache.list !== lastList ||
    cache.exited !== lastStandaloneExited ||
    cache.viewSeq !== listViewSeq ||
    cache.genVer !== herdrGenObserveVer
  ) {
    const sessionsById = new Map<string, SessionInfo>()
    for (const s of lastList) sessionsById.set(s.id, s)
    const { byKey } = listAgentsCached(lastList, Date.now(), lastStandaloneExited)
    cache = {
      list: lastList,
      exited: lastStandaloneExited,
      viewSeq: listViewSeq,
      genVer: herdrGenObserveVer,
      sessionsById,
      byKey,
      snapshots: new Map(),
    }
    herdrSnapshotCache = cache
  }
  const cacheKey = `${sessionId}\0${pane}`
  if (cache.snapshots.has(cacheKey)) return cache.snapshots.get(cacheKey)
  const s = cache.sessionsById.get(sessionId)
  if (!s || (s.persistence !== 'herdr' && s.persistence !== 'tmux' && s.persistence !== 'acp')) {
    cache.snapshots.set(cacheKey, undefined)
    return undefined
  }
  const hit = cache.byKey.get(agentKey(s, pane))
  const snap = hit ? { gen: herdrRowGen(hit), paneTitle: stablePaneTitle(hit.a) } : undefined
  cache.snapshots.set(cacheKey, snap)
  return snap
}

export function useSessionsFeed(on: boolean, every = 5000): SessionsFeedSnapshot {
  const [snap, setSnap] = useState<SessionsFeedSnapshot>(() => currentFeedSnapshot())
  useEffect(() => {
    const sync = () => setSnap(currentFeedSnapshot())
    listeners.add(sync)
    sync()
    return () => void listeners.delete(sync)
  }, [])
  useEffect(() => {
    if (!on) return
    return subscribeSharedSessionsPoll(every)
  }, [on, every])
  return snap
}

export function useRunningSessions(on: boolean, every = 3000): { sessions: SessionInfo[] | null; failed: boolean } {
  const [sessions, setSessions] = useState<SessionInfo[] | null>(() => lastList)
  const [failed, setFailed] = useState(() => listFailed)
  // (A change laid over the list here, or read by another: shown as it is.)
  useEffect(() => {
    const f = () => {
      setSessions(lastList ? [...lastList] : lastList)
      setFailed(listFailed)
    }
    listeners.add(f)
    f()
    return () => void listeners.delete(f)
  }, [])
  useEffect(() => {
    if (!on) return
    return subscribeSharedSessionsPoll(every)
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
