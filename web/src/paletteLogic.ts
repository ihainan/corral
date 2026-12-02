// Pure logic helpers for the command palette (palette.tsx).
// Kept free of React/DOM imports so Node test scripts can verify prefix
// parsing, match highlighting, agent ordering, selection/navigation, group
// capping, status mapping, and recency tracking directly.

import type { AgentStatus } from './terminal/agents'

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

export const PALETTE_CAPS = {
  all: { agents: 6, hosts: 4, commands: 6 },
  single: { agents: 20, hosts: 20, commands: 20 },
} as const

export function capGroupItems<T>(items: readonly T[], cap: number, expanded: boolean): { shown: T[]; more: number } {
  if (expanded || items.length <= cap) return { shown: [...items], more: 0 }
  return { shown: items.slice(0, cap), more: items.length - cap }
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

export type PaletteStatusTone = 'blocked' | 'working' | 'bg' | 'stale' | 'done' | 'idle' | ''

export function agentPaletteStatus(r: {
  status: AgentStatus
  lost?: boolean
  bg?: 'running' | 'stale'
}): { tone: PaletteStatusTone; labelKey: string } {
  if (r.lost) return { tone: '', labelKey: '' }
  if (r.status === 'blocked') return { tone: 'blocked', labelKey: 'convo.status.blocked' }
  if (r.bg === 'running') return { tone: 'bg', labelKey: 'convo.status.bg' }
  if (r.bg === 'stale') return { tone: 'stale', labelKey: 'convo.status.bgStale' }
  if (r.status === 'working') return { tone: 'working', labelKey: 'convo.status.working' }
  if (r.status === 'done') return { tone: 'done', labelKey: 'convo.status.done' }
  if (r.status === 'idle') return { tone: 'idle', labelKey: 'convo.status.idle' }
  return { tone: '', labelKey: '' }
}

const RECENT_KEY = 'corral.recentAgents'
const RECENT_MAX = 80

export function readRecentAgents(storage?: Pick<Storage, 'getItem'>): Record<string, number> {
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    const parsed = JSON.parse(st?.getItem(RECENT_KEY) ?? '{}')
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
    const entries = Object.entries(map).sort((a, b) => b[1] - a[1]).slice(0, RECENT_MAX)
    st.setItem(RECENT_KEY, JSON.stringify(Object.fromEntries(entries)))
  } catch {
    /* ignore storage quota / private mode */
  }
}

export type PaletteAction =
  | { type: 'close-tab' }
  | { type: 'pin-tab' }
  | { type: 'unpin-tab' }
  | { type: 'open-dock'; tab: 'files' | 'changes' }

export const PALETTE_ACTION_EVENT = 'corral:palette-action'

export function dispatchPaletteAction(action: PaletteAction): void {
  if (typeof window === 'undefined') return
  window.dispatchEvent(new CustomEvent<PaletteAction>(PALETTE_ACTION_EVENT, { detail: action }))
}
