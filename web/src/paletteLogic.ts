// Pure logic helpers for the command palette (palette.tsx).
// Kept free of React/DOM imports so Node test scripts can verify prefix
// parsing, match highlighting, agent ordering, selection/navigation, group
// capping, status mapping, and recency tracking directly.

import type { AgentStatus } from './terminal/agents'
import { resolveAgentDisplayStatus } from './terminal/sideState'

export type PaletteMode = 'all' | 'commands' | 'hosts' | 'agents'
export type PalettePrefix = '' | '>' | '@' | '#'

export interface ParsedPaletteQuery {
  mode: PaletteMode
  prefix: PalettePrefix
  query: string
}

const PREFIX_MAP: Record<string, { mode: Exclude<PaletteMode, 'all'>; prefix: Exclude<PalettePrefix, ''> }> = {
  '>': { mode: 'commands', prefix: '>' },
  '＞': { mode: 'commands', prefix: '>' },
  '@': { mode: 'hosts', prefix: '@' },
  '＠': { mode: 'hosts', prefix: '@' },
  '#': { mode: 'agents', prefix: '#' },
  '＃': { mode: 'agents', prefix: '#' },
}

export function parsePaletteQuery(raw: string): ParsedPaletteQuery {
  const trimmedStart = raw.trimStart()
  const first = trimmedStart[0]
  const hit = first ? PREFIX_MAP[first] : undefined
  if (hit) {
    return {
      mode: hit.mode,
      prefix: hit.prefix,
      query: trimmedStart.slice(1).trimStart(),
    }
  }
  return { mode: 'all', prefix: '', query: trimmedStart }
}

export function applyPalettePrefix(raw: string, target: Exclude<PalettePrefix, ''>): string {
  const parsed = parsePaletteQuery(raw)
  if (parsed.prefix === target) return parsed.query
  return parsed.query ? `${target} ${parsed.query}` : target
}

export interface HighlightSegment {
  text: string
  hit: boolean
}

export function highlightMatches(text: string, query: string): HighlightSegment[] {
  if (!text) return []
  const tokens = [...new Set(query.toLowerCase().split(/\s+/).filter(Boolean))]
  if (!tokens.length) return [{ text, hit: false }]
  const lower = text.toLowerCase()
  const spans: [number, number][] = []
  for (const tok of tokens) {
    let from = 0
    while (from < lower.length) {
      const idx = lower.indexOf(tok, from)
      if (idx < 0) break
      spans.push([idx, idx + tok.length])
      from = idx + tok.length
    }
  }
  if (!spans.length) return [{ text, hit: false }]
  spans.sort((a, b) => a[0] - b[0] || b[1] - a[1])
  const merged: [number, number][] = []
  for (const [start, end] of spans) {
    const prev = merged[merged.length - 1]
    if (prev && start <= prev[1]) {
      if (end > prev[1]) prev[1] = end
    } else {
      merged.push([start, end])
    }
  }
  const out: HighlightSegment[] = []
  let pos = 0
  for (const [start, end] of merged) {
    if (start > pos) out.push({ text: text.slice(pos, start), hit: false })
    out.push({ text: text.slice(start, end), hit: true })
    pos = end
  }
  if (pos < text.length) out.push({ text: text.slice(pos), hit: false })
  return out
}

export interface PaletteAgentSortable {
  key: string
  status: AgentStatus
  lost?: boolean
  since?: number
  recentAt?: number
  hostName: string
  ws: string
}

function agentSortBucket(r: Pick<PaletteAgentSortable, 'status' | 'lost'>): number {
  if (r.lost) return 2
  if (r.status === 'blocked') return 0
  if (r.status === 'working') return 1
  return 2
}

// Empty-query ordering: Waiting for you -> Working -> Most recently used.
export function sortPaletteAgents<T extends PaletteAgentSortable>(rows: readonly T[]): T[] {
  return [...rows].sort((a, b) => {
    const bucketDiff = agentSortBucket(a) - agentSortBucket(b)
    if (bucketDiff !== 0) return bucketDiff
    const aRecent = Math.max(a.recentAt ?? 0, a.since ?? 0)
    const bRecent = Math.max(b.recentAt ?? 0, b.since ?? 0)
    if (bRecent !== aRecent) return bRecent - aRecent
    return a.hostName.localeCompare(b.hostName) || a.ws.localeCompare(b.ws) || a.key.localeCompare(b.key)
  })
}

export type PaletteGroup = 'agents' | 'hosts' | 'commands'

export type PaletteContext =
  | 'agent-convo'
  | 'agents-list'
  | 'terminal'
  | 'hosts'
  | 'keys'
  | 'subscriptions'
  | 'settings'
  | 'admin'
  | 'other'

export function resolvePaletteContext(opts: { path: string; inAgentConvo: boolean }): PaletteContext {
  const { path, inAgentConvo } = opts
  if (path === '/agents') return inAgentConvo ? 'agent-convo' : 'agents-list'
  if (path === '/t' || path.startsWith('/t/')) return 'terminal'
  if (path === '/' || path === '/hosts' || path.startsWith('/hosts/')) return 'hosts'
  if (path === '/keys') return 'keys'
  if (path === '/subscriptions') return 'subscriptions'
  if (path === '/settings' || path.startsWith('/settings/')) return 'settings'
  if (path === '/admin' || path.startsWith('/admin/')) return 'admin'
  return 'other'
}

export function paletteGroupOrder(context: PaletteContext, hasQuery: boolean): readonly PaletteGroup[] {
  if (hasQuery) return ['agents', 'commands', 'hosts']
  switch (context) {
    case 'hosts':
      return ['hosts', 'commands', 'agents']
    case 'terminal':
    case 'keys':
    case 'subscriptions':
    case 'settings':
    case 'admin':
      return ['commands', 'agents', 'hosts']
    case 'agent-convo':
    case 'agents-list':
    default:
      return ['agents', 'commands', 'hosts']
  }
}

export const PALETTE_CAPS = {
  all: { agents: 6, hosts: 4, commands: 8 },
  single: { agents: 20, hosts: 20, commands: 30 },
} as const

export const moreItemKey = (group: PaletteGroup): string => `more:${group}`

export function capGroupItems<T>(items: readonly T[], cap: number, expanded: boolean): { shown: T[]; more: number; firstMore: T | null } {
  if (expanded || items.length <= cap) return { shown: [...items], more: 0, firstMore: null }
  return { shown: items.slice(0, cap), more: items.length - cap, firstMore: items[cap] ?? null }
}

export interface PaletteTabLike {
  id: string
  key: string
  s: string
  pane?: string
  split?: string
  focus?: 'primary' | 'secondary'
  preview?: boolean
  pinned?: boolean
}

export interface PaletteRowRef {
  key: string
  s: { id: string; standalone_exited?: unknown }
  a: { pane_id: string; instance_id?: string; exited?: boolean }
}

// Resolve which agent conversation is currently focused, accounting for split
// tabs where `frontTab.focus === 'secondary'` focuses `frontTab.split` even
// though the browser URL stays on the primary pane, and for historical exited
// agent instances addressed via `?inst=<instance_id>`.
export function resolveFocusedAgentKey(opts: {
  path: string
  search: string
  wide760?: boolean
  wide700?: boolean
  frontTab: PaletteTabLike | null
  rows: readonly PaletteRowRef[]
}): string | null {
  if (opts.path !== '/agents') return null
  const params = new URLSearchParams(opts.search)
  const sParam = params.get('s')
  const paneParam = params.get('pane')
  const instParam = params.get('inst')?.trim() || ''
  const { frontTab, rows } = opts
  const isWide = opts.wide760 ?? opts.wide700 ?? false

  const tabRow = frontTab ? rows.find((r) => r.key === frontTab.key) : undefined
  const frontKeyInst =
    frontTab && (frontTab.key.startsWith('exited-row|') || frontTab.key.startsWith('exited-inst|'))
      ? frontTab.key.slice(frontTab.key.lastIndexOf('|') + 1)
      : ''
  const frontInst = tabRow?.a.instance_id || frontKeyInst
  const frontIsExited = Boolean(tabRow?.a.exited || frontKeyInst)
  const hasLiveMatchForUrl =
    Boolean(sParam) &&
    !instParam &&
    rows.some((r) => !r.a.exited && r.s.id === sParam && (!paneParam || r.a.pane_id === paneParam))

  const urlMatchesFront = !sParam
    ? true
    : !frontTab
      ? false
      : instParam
        ? frontInst === instParam &&
          ((sParam === frontTab.s && (!paneParam || paneParam === (frontTab.pane ?? ''))) ||
            tabRow?.a.instance_id === instParam)
        : sParam === frontTab.s &&
          (!paneParam || paneParam === (frontTab.pane ?? '')) &&
          (!frontIsExited || !hasLiveMatchForUrl)

  if (isWide && frontTab && urlMatchesFront && frontTab.split && frontTab.focus === 'secondary') {
    if (!rows.length || rows.some((r) => r.key === frontTab.split)) {
      return frontTab.split
    }
  }
  if (sParam) {
    if (instParam) {
      const exact = rows.find(
        (r) => r.s.id === sParam && (!paneParam || r.a.pane_id === paneParam) && r.a.instance_id === instParam,
      )
      if (exact) return exact.key
      const byInst =
        rows.find((r) => r.a.instance_id === instParam && (r.s.id === sParam || Boolean(r.s.standalone_exited))) ??
        rows.find((r) => r.a.instance_id === instParam)
      if (byInst) return byInst.key
      if (!rows.length && frontTab && frontInst === instParam) return frontTab.key
      return urlMatchesFront ? (frontTab?.key ?? null) : null
    }
    const hit =
      rows.find((r) => !r.a.exited && r.s.id === sParam && (!paneParam || r.a.pane_id === paneParam)) ??
      rows.find((r) => r.s.id === sParam && (!paneParam || r.a.pane_id === paneParam))
    if (hit) return hit.key
  }
  if (!isWide && !sParam) return null
  return frontTab?.key ?? null
}

// Resolve the tab owning the focused conversation so tab commands (close,
// pin/unpin) always target the same session as copy-link and files/changes.
export function resolveActiveAgentTab<T extends PaletteTabLike>(
  tabs: readonly T[],
  frontTab: T | null,
  focusedKey: string | null,
): T | null {
  if (focusedKey) {
    if (frontTab && (frontTab.key === focusedKey || frontTab.split === focusedKey)) return frontTab
    const owner = tabs.find((x) => x.key === focusedKey || x.split === focusedKey)
    if (owner) return owner
  }
  return frontTab ?? null
}

// Resolve the initial session for NewAgentDialog. When opened for a specific
// host (e.g. "New agent on Host B"), never silently fall back to another host
// if Host B has no running mux session.
export function resolveInitialAgentSession(opts: {
  herdrs: readonly { id: string; host_id: number }[]
  parentSessionId?: string
  initialHostId?: number
  initialSessionId?: string
  currentSessionId?: string
  lastUsedSessionId?: string
}): { sid: string; hostMissing: boolean } {
  if (opts.parentSessionId) {
    return { sid: opts.parentSessionId, hostMissing: false }
  }
  if (opts.initialSessionId) {
    if (opts.initialSessionId.startsWith('__corral_discovered_shell__:')) {
      return { sid: opts.initialSessionId, hostMissing: false }
    }
    const exact = opts.herdrs.find(
      (s) => s.id === opts.initialSessionId && (!opts.initialHostId || s.host_id === opts.initialHostId),
    )
    if (exact) return { sid: exact.id, hostMissing: false }
  }
  if (opts.initialHostId) {
    if (opts.currentSessionId) {
      const curOnHost = opts.herdrs.find((s) => s.id === opts.currentSessionId && s.host_id === opts.initialHostId)
      if (curOnHost) return { sid: curOnHost.id, hostMissing: false }
    }
    const hit = opts.herdrs.find((s) => s.host_id === opts.initialHostId)
    if (hit) return { sid: hit.id, hostMissing: false }
    return { sid: '', hostMissing: true }
  }
  if (opts.currentSessionId) {
    const cur = opts.herdrs.find((s) => s.id === opts.currentSessionId)
    if (cur) return { sid: cur.id, hostMissing: false }
  }
  if (opts.lastUsedSessionId) {
    const last = opts.herdrs.find((s) => s.id === opts.lastUsedSessionId)
    if (last) return { sid: last.id, hostMissing: false }
  }
  return { sid: opts.herdrs[0]?.id ?? '', hostMissing: false }
}

// Initial selection index when the list or query changes:
// - With a non-empty search query: select the first match (0) so Enter activates it.
// - With an empty query and the current session present in the visible list:
//   leave nothing selected (-1) so the current session is not pre-selected, while
//   ArrowDown/ArrowUp start stepping from the current session's position.
// - Otherwise: select index 0 when items exist.
export function initialPaletteSelection(
  keys: readonly string[],
  currentItemKey: string | null,
  opts: { hasQuery: boolean; mode: PaletteMode },
): number {
  if (!keys.length) return -1
  if (opts.hasQuery) return 0
  if (currentItemKey && keys.includes(currentItemKey)) return -1
  return 0
}

// Move selection up (-1) or down (+1). When nothing is selected yet (-1) and
// the current session is present in the list, start moving from the current
// session's index so Down selects the next row after it and Up selects the row
// before it.
export function stepPaletteSelection(
  keys: readonly string[],
  sel: number,
  currentItemKey: string | null,
  dir: 1 | -1,
): number {
  if (!keys.length) return -1
  if (sel >= 0 && sel < keys.length) {
    return (sel + dir + keys.length) % keys.length
  }
  const curIdx = currentItemKey ? keys.indexOf(currentItemKey) : -1
  if (curIdx >= 0) {
    return (curIdx + dir + keys.length) % keys.length
  }
  return dir === 1 ? 0 : keys.length - 1
}

export type PaletteStatusTone = 'blocked' | 'failed' | 'working' | 'bg' | 'stale' | 'done' | 'idle' | ''

export function agentPaletteStatus(r: {
  status: AgentStatus
  lost?: boolean
  reconnecting?: boolean
  bg?: 'running' | 'stale'
  cmds?: boolean | { n?: number }
  tasks?: readonly { kind: string; agent?: string; live?: boolean }[]
  bgOverflow?: number
  failed?: string
}): { tone: PaletteStatusTone; labelKey: string; hasBg?: boolean } {
  const d = resolveAgentDisplayStatus(r)
  if (d.primary === 'blocked') return { tone: 'blocked', labelKey: 'convo.status.blocked' }
  if (d.primary === 'failed') return d.hasBg ? { tone: 'failed', labelKey: 'convo.status.failed', hasBg: true } : { tone: 'failed', labelKey: 'convo.status.failed' }
  if (d.primary === 'stale') return { tone: 'stale', labelKey: 'convo.status.bgStale' }
  if (d.primary === 'done') return d.hasBg ? { tone: 'done', labelKey: 'convo.status.done', hasBg: true } : { tone: 'done', labelKey: 'convo.status.done' }
  if (d.primary === 'working') return { tone: 'working', labelKey: 'convo.status.working' }
  if (d.primary === 'bg') return { tone: 'bg', labelKey: 'convo.status.bg' }
  if (d.primary === 'idle') return { tone: 'idle', labelKey: 'convo.status.idle' }
  return { tone: '', labelKey: '' }
}

const RECENT_KEY = 'corral.recentAgents'
const RECENT_MAX = 80

function recentAgentsStorageKey(): string {
  const uid = (globalThis as { __corralStorageUid?: number | null }).__corralStorageUid
  if (typeof uid !== 'number' || !Number.isFinite(uid)) return RECENT_KEY
  return `corral.u.${uid}.recentAgents`
}

export function readRecentAgents(storage?: Pick<Storage, 'getItem'>): Record<string, number> {
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    const parsed = JSON.parse(st?.getItem(recentAgentsStorageKey()) ?? '{}')
    if (!parsed || typeof parsed !== 'object') return {}
    const out: Record<string, number> = {}
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof v === 'number' && Number.isFinite(v) && v > 0) out[k] = v
    }
    return out
  } catch {
    return {}
  }
}

export function noteRecentAgent(
  key: string,
  at = Date.now(),
  storage?: Pick<Storage, 'getItem' | 'setItem'>,
): void {
  if (!key) return
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    if (!st) return
    const map = readRecentAgents(st)
    map[key] = at
    const entries = Object.entries(map).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).slice(0, RECENT_MAX)
    st.setItem(recentAgentsStorageKey(), JSON.stringify(Object.fromEntries(entries)))
  } catch {
    /* ignore storage quota / private mode */
  }
}

const RECENT_CMD_KEY = 'corral.recentPaletteCmds'
const RECENT_CMD_MAX = 40

function recentCommandsStorageKey(): string {
  const uid = (globalThis as { __corralStorageUid?: number | null }).__corralStorageUid
  if (typeof uid !== 'number' || !Number.isFinite(uid)) return RECENT_CMD_KEY
  return `corral.u.${uid}.recentPaletteCmds`
}

export function readRecentCommands(storage?: Pick<Storage, 'getItem'>): Record<string, number> {
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    const parsed = JSON.parse(st?.getItem(recentCommandsStorageKey()) ?? '{}')
    if (!parsed || typeof parsed !== 'object') return {}
    const out: Record<string, number> = {}
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof v === 'number' && Number.isFinite(v) && v > 0) out[k] = v
    }
    return out
  } catch {
    return {}
  }
}

export function noteRecentCommand(
  cmdKey: string,
  at = Date.now(),
  storage?: Pick<Storage, 'getItem' | 'setItem'>,
): void {
  if (!cmdKey) return
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    if (!st) return
    const map = readRecentCommands(st)
    map[cmdKey] = at
    const entries = Object.entries(map)
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .slice(0, RECENT_CMD_MAX)
    st.setItem(recentCommandsStorageKey(), JSON.stringify(Object.fromEntries(entries)))
  } catch {
    /* ignore storage quota / private mode */
  }
}

export function clearRecentCommands(storage?: Pick<Storage, 'removeItem'>): void {
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    st?.removeItem(recentCommandsStorageKey())
  } catch {
    /* ignore storage errors */
  }
}

export interface PaletteCommandSortable {
  key: string
  title: string
  sub?: string
  keywords?: string
  // Lower = higher relevance in the current location (0: current context primary,
  // 1: current context secondary, 2: global common, 3: secondary/per-host/settings subitems).
  contextBoost?: number
  // Commands like "Clear Recently Used Commands" that should not float into MRU.
  skipRecent?: boolean
}

function commandQueryScore(cmd: Pick<PaletteCommandSortable, 'title' | 'sub' | 'keywords'>, query: string): number {
  const q = query.trim().toLowerCase()
  if (!q) return 0
  const title = cmd.title.toLowerCase()
  if (title.startsWith(q)) return 0
  if (title.includes(q)) return 1
  const tokens = q.split(/\s+/).filter(Boolean)
  if (tokens.length > 1 && tokens.every((tok) => title.includes(tok))) return 1
  const sub = (cmd.sub ?? '').toLowerCase()
  if (sub && (sub.includes(q) || (tokens.length > 1 && tokens.every((tok) => title.includes(tok) || sub.includes(tok))))) {
    return 2
  }
  return 3
}

// VS Code-style command ordering:
// - Empty query: most recently used commands first (reverse chronological), then
//   commands ranked by current-location contextBoost, preserving definition order.
// - Non-empty query: title prefix match > title substring match > subtitle match >
//   keyword match; ties broken by recency (MRU), then contextBoost, then order.
export function sortPaletteCommands<T extends PaletteCommandSortable>(
  commands: readonly T[],
  opts: { recent: Record<string, number>; context: PaletteContext | string; hasQuery: boolean; query?: string },
): T[] {
  const { recent, hasQuery, query = '' } = opts
  const recentAt = (c: T) => (c.skipRecent ? 0 : (recent[c.key] ?? 0))
  const indexed = commands.map((cmd, idx) => ({
    cmd,
    idx,
    rec: recentAt(cmd),
    boost: cmd.contextBoost ?? 2,
    score: hasQuery ? commandQueryScore(cmd, query) : 0,
  }))
  indexed.sort((a, b) => {
    if (hasQuery) {
      if (a.score !== b.score) return a.score - b.score
      if (a.rec !== b.rec) return b.rec - a.rec
      if (a.boost !== b.boost) return a.boost - b.boost
      return a.idx - b.idx
    }
    const aHasRec = a.rec > 0 ? 0 : 1
    const bHasRec = b.rec > 0 ? 0 : 1
    if (aHasRec !== bHasRec) return aHasRec - bHasRec
    if (a.rec !== b.rec) return b.rec - a.rec
    if (a.boost !== b.boost) return a.boost - b.boost
    return a.idx - b.idx
  })
  return indexed.map((x) => x.cmd)
}

export type PaletteAction =
  | { type: 'close-tab'; tabId?: string; targetKey?: string }
  | { type: 'close-other-tabs'; tabId?: string; targetKey?: string }
  | { type: 'reopen-closed-tab' }
  | { type: 'recent-tabs' }
  | { type: 'keep-tab-open'; tabId?: string; targetKey?: string }
  | { type: 'pin-tab'; tabId?: string; targetKey?: string }
  | { type: 'unpin-tab'; tabId?: string; targetKey?: string }
  | { type: 'step-tab'; dir: -1 | 1 }
  | { type: 'toggle-split'; tabId?: string }
  | { type: 'focus-other-split' }
  | { type: 'move-tab-to-new-window'; tabId?: string; targetKey?: string }
  | { type: 'open-dock'; tab: 'files' | 'changes'; toggle?: boolean; targetKey?: string }
  | { type: 'toggle-dock'; targetKey?: string }
  | { type: 'open-draft-tab' }
  | { type: 'toggle-term-view'; targetKey?: string }
  | { type: 'find-in-convo'; targetKey?: string }
  | { type: 'open-model'; targetKey?: string }
  | { type: 'open-mode'; targetKey?: string }
  | { type: 'fold-all'; targetKey?: string }
  | { type: 'export-markdown'; targetKey?: string }
  | { type: 'interrupt-agent'; targetKey?: string }
  | { type: 'restart-agent'; targetKey?: string }
  | { type: 'open-keys-help'; targetKey?: string }
  | { type: 'term-files' }
  | { type: 'term-ports' }
  | { type: 'term-appearance' }
  | { type: 'term-new' }
  | { type: 'term-shortcuts' }
  | { type: 'keys-generate' }
  | { type: 'keys-import' }
  | { type: 'subs-refresh-all' }
  | { type: 'subs-toggle-hidden' }

export const PALETTE_ACTION_EVENT = 'corral:palette-action'
export const PENDING_PALETTE_ACTION_TTL_MS = 15_000

export interface PendingPaletteActionEntry<T extends PaletteAction = PaletteAction> {
  action: T
  uid: number | null
  queuedAt: number
  expiresAt: number
}

export function currentPaletteUid(): number | null {
  const uid = (globalThis as { __corralStorageUid?: number | null }).__corralStorageUid
  return typeof uid === 'number' && Number.isFinite(uid) ? uid : null
}

let pendingPaletteAction: { action: PaletteAction; uid: number | null; queuedAt: number } | null = null

export function dispatchPaletteAction(action: PaletteAction): void {
  if (typeof window === 'undefined' || typeof window.dispatchEvent !== 'function') return
  window.dispatchEvent(new CustomEvent<PaletteAction>(PALETTE_ACTION_EVENT, { detail: action }))
}

export function queuePendingPaletteAction(action: PaletteAction, now = Date.now()): void {
  pendingPaletteAction = { action, uid: currentPaletteUid(), queuedAt: now }
  dispatchPaletteAction(action)
}

export function consumePendingPaletteActionEntry<T extends PaletteAction>(
  match: (a: PaletteAction) => a is T,
  now = Date.now(),
): PendingPaletteActionEntry<T> | null {
  if (!pendingPaletteAction) return null
  if (
    pendingPaletteAction.uid !== currentPaletteUid() ||
    now - pendingPaletteAction.queuedAt > PENDING_PALETTE_ACTION_TTL_MS ||
    now < pendingPaletteAction.queuedAt
  ) {
    pendingPaletteAction = null
    return null
  }
  if (match(pendingPaletteAction.action)) {
    const { action, uid, queuedAt } = pendingPaletteAction
    pendingPaletteAction = null
    return { action, uid, queuedAt, expiresAt: queuedAt + PENDING_PALETTE_ACTION_TTL_MS }
  }
  return null
}

export function consumePendingPaletteAction<T extends PaletteAction>(
  match: (a: PaletteAction) => a is T,
  now = Date.now(),
): T | null {
  return consumePendingPaletteActionEntry(match, now)?.action ?? null
}

export function clearPendingPaletteAction(): void {
  pendingPaletteAction = null
}

export interface PaletteShortcutEventLike {
  key: string
  code?: string
  metaKey: boolean
  ctrlKey: boolean
  shiftKey: boolean
  altKey: boolean
  isComposing?: boolean
  keyCode?: number
}

// ⌘K on Mac; Ctrl+Shift+K on Windows/Linux (avoids browser Ctrl+K and terminal kill-to-end-of-line Ctrl+K).
export function isPaletteShortcut(e: PaletteShortcutEventLike, isMac: boolean): boolean {
  if (e.isComposing || e.keyCode === 229) return false
  if (e.altKey) return false
  const isK = e.code ? e.code === 'KeyK' : e.key.toLowerCase() === 'k'
  if (!isK) return false
  if (isMac) return e.metaKey && !e.ctrlKey && !e.shiftKey
  return e.ctrlKey && e.shiftKey && !e.metaKey
}

// ⌘⇧P on Mac; Ctrl+Shift+P on Windows/Linux (VS Code / Orca command mode).
export function isPaletteCommandShortcut(e: PaletteShortcutEventLike, isMac: boolean): boolean {
  if (e.isComposing || e.keyCode === 229) return false
  if (e.altKey || !e.shiftKey) return false
  const isP = e.code ? e.code === 'KeyP' : e.key.toLowerCase() === 'p'
  if (!isP) return false
  if (isMac) return e.metaKey && !e.ctrlKey
  return e.ctrlKey && !e.metaKey
}

export function paletteShortcutLabel(isMac: boolean): string {
  return isMac ? '⌘K' : 'Ctrl+Shift+K'
}

export function paletteAriaKeyshortcuts(isMac: boolean): string {
  return isMac ? 'Meta+K' : 'Control+Shift+K'
}

export function paletteCommandShortcutLabel(isMac: boolean): string {
  return isMac ? '⌘⇧P' : 'Ctrl+Shift+P'
}

export function paletteCommandAriaKeyshortcuts(isMac: boolean): string {
  return isMac ? 'Meta+Shift+P' : 'Control+Shift+P'
}

// Split a formatted shortcut label into individual keycap tokens for rendering:
// e.g. '⌘⇧P' -> ['⌘', '⇧', 'P'], 'Ctrl+Shift+P' -> ['Ctrl', 'Shift', 'P'],
// '⌥1–9' -> ['⌥', '1–9'], 'Ctrl+`' -> ['Ctrl', '`'].
export function splitShortcutCaps(label: string): string[] {
  if (!label) return []
  if (label.includes('+')) {
    return label.split('+').filter(Boolean)
  }
  const caps: string[] = []
  let rest = label
  while (rest.length > 0 && (rest[0] === '⌘' || rest[0] === '⇧' || rest[0] === '⌥' || rest[0] === '⌃')) {
    caps.push(rest[0])
    rest = rest.slice(1)
  }
  if (rest) caps.push(rest)
  return caps
}

// --- Change 09: Global palette multi-select local agent filter chips ---

export type PaletteAgentFilter = 'host' | 'project' | 'needs' | 'open'

export interface PaletteAgentFilterItem {
  key: string
  hostId: number
  cwd?: string
  worktreeMainDir?: string
  status?: string
  lost?: boolean
  exitAbnormal?: boolean
  failed?: boolean | string
  unreadDone?: boolean
  isCurrent?: boolean
  isOpen?: boolean
}

export interface PaletteAgentFilterContext {
  currentHostId?: number | null
  currentCwd?: string
  currentWorktreeMainDir?: string
  openTabKeys?: ReadonlySet<string>
}

export function normalizePaletteDir(dir?: string | null): string {
  const trimmed = (dir ?? '').trim()
  if (!trimmed) return ''
  if (trimmed === '/' || trimmed === '~' || trimmed === '~/') return trimmed === '~/' ? '~' : trimmed
  return trimmed.replace(/\/+$/, '')
}

function toFilterArray(
  filters: ReadonlySet<PaletteAgentFilter> | readonly PaletteAgentFilter[],
): readonly PaletteAgentFilter[] {
  return Array.isArray(filters) ? filters : [...filters]
}

export function matchesPaletteAgentFilters(
  item: PaletteAgentFilterItem,
  filters: ReadonlySet<PaletteAgentFilter> | readonly PaletteAgentFilter[],
  ctx: PaletteAgentFilterContext,
): boolean {
  const list = toFilterArray(filters)
  if (list.length === 0) return true

  for (const f of list) {
    if (f === 'host') {
      if (ctx.currentHostId == null || ctx.currentHostId <= 0) return false
      if (item.hostId !== ctx.currentHostId) return false
    } else if (f === 'project') {
      const curCwd = normalizePaletteDir(ctx.currentCwd)
      const curMain = normalizePaletteDir(ctx.currentWorktreeMainDir)
      const curCluster = curMain || curCwd
      if (!curCluster) return false
      const itemCwd = normalizePaletteDir(item.cwd)
      const itemMain = normalizePaletteDir(item.worktreeMainDir)
      const itemCluster = itemMain || itemCwd
      if (!itemCluster) return false
      if (itemCwd !== curCwd && itemCluster !== curCluster) return false
    } else if (f === 'needs') {
      const needsAttention =
        !item.lost &&
        (item.status === 'blocked' ||
          Boolean(item.exitAbnormal) ||
          Boolean(item.failed) ||
          Boolean(item.unreadDone))
      if (!needsAttention) return false
    } else if (f === 'open') {
      const opened = Boolean(item.isCurrent || item.isOpen || ctx.openTabKeys?.has(item.key))
      if (!opened) return false
    }
  }
  return true
}

export function filterPaletteAgents<T extends PaletteAgentFilterItem>(
  items: readonly T[],
  filters: ReadonlySet<PaletteAgentFilter> | readonly PaletteAgentFilter[],
  ctx: PaletteAgentFilterContext,
): T[] {
  const list = toFilterArray(filters)
  if (list.length === 0) return [...items]
  return items.filter((item) => matchesPaletteAgentFilters(item, list, ctx))
}

