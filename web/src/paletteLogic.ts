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

export const PALETTE_CAPS = {
  all: { agents: 6, hosts: 4, commands: 6 },
  single: { agents: 20, hosts: 20, commands: 20 },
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
}

export interface PaletteRowRef {
  key: string
  s: { id: string }
  a: { pane_id: string }
}

// Resolve which agent conversation is currently focused, accounting for split
// tabs where `frontTab.focus === 'secondary'` focuses `frontTab.split` even
// though the browser URL stays on the primary pane.
export function resolveFocusedAgentKey(opts: {
  path: string
  search: string
  wide700: boolean
  frontTab: PaletteTabLike | null
  rows: readonly PaletteRowRef[]
}): string | null {
  if (opts.path !== '/agents') return null
  const params = new URLSearchParams(opts.search)
  const sParam = params.get('s')
  const paneParam = params.get('pane')
  const { frontTab, wide700, rows } = opts
  const urlMatchesFront =
    !sParam || (!!frontTab && sParam === frontTab.s && (!paneParam || paneParam === (frontTab.pane ?? '')))

  if (wide700 && frontTab && urlMatchesFront && frontTab.split && frontTab.focus === 'secondary') {
    if (!rows.length || rows.some((r) => r.key === frontTab.split)) {
      return frontTab.split
    }
  }
  if (sParam) {
    const hit = rows.find((r) => r.s.id === sParam && (!paneParam || r.a.pane_id === paneParam))
    if (hit) return hit.key
  }
  if (!wide700 && !sParam) return null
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

export type PaletteAction =
  | { type: 'close-tab'; tabId?: string; targetKey?: string }
  | { type: 'pin-tab'; tabId?: string; targetKey?: string }
  | { type: 'unpin-tab'; tabId?: string; targetKey?: string }
  | { type: 'open-dock'; tab: 'files' | 'changes'; targetKey?: string }

export const PALETTE_ACTION_EVENT = 'corral:palette-action'

export function dispatchPaletteAction(action: PaletteAction): void {
  if (typeof window === 'undefined') return
  window.dispatchEvent(new CustomEvent<PaletteAction>(PALETTE_ACTION_EVENT, { detail: action }))
}

export interface PaletteShortcutEventLike {
  key: string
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
  if (e.key.toLowerCase() !== 'k' || e.altKey) return false
  if (isMac) return e.metaKey && !e.ctrlKey && !e.shiftKey
  return e.ctrlKey && e.shiftKey && !e.metaKey
}

export function paletteShortcutLabel(isMac: boolean): string {
  return isMac ? '⌘K' : 'Ctrl+Shift+K'
}

export function paletteAriaKeyshortcuts(isMac: boolean): string {
  return isMac ? 'Meta+K' : 'Control+Shift+K'
}
