// Pure logic for access-mode hints and empty states (access1):
// - Plain-terminal top banner visibility and per-host dismissal memory
// - Agents page empty-state classification and new-agent eligibility (tmux + herdr)
// - Missing feature keys for ask-password authentication mode
// Kept free of React and DOM imports so Node unit tests can import it directly.

export interface StorageLike {
  get(key: string): string | null
  set(key: string, value: string): void
}

export const PLAIN_HINT_STORAGE_KEY = 'corral.plainHintDismissed'
export const PLAIN_HINT_EVENT = 'corral:plain-hint-change'

const MAX_DISMISSED_HOSTS = 200

const browserStorage: StorageLike = {
  get(key: string): string | null {
    try {
      return typeof window !== 'undefined' ? window.localStorage.getItem(key) : null
    } catch {
      return null
    }
  },
  set(key: string, value: string) {
    try {
      if (typeof window !== 'undefined') window.localStorage.setItem(key, value)
    } catch {
      /* unavailable or full */
    }
  },
}

export function readDismissedPlainHosts(store: StorageLike = browserStorage): number[] {
  try {
    const raw = store.get(PLAIN_HINT_STORAGE_KEY)
    if (!raw) return []
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const seen = new Set<number>()
    const out: number[] = []
    for (const v of parsed) {
      if (typeof v === 'number' && Number.isInteger(v) && v > 0 && !seen.has(v)) {
        seen.add(v)
        out.push(v)
      }
    }
    return out
  } catch {
    return []
  }
}

export function isPlainHintDismissed(hostId: number, store: StorageLike = browserStorage): boolean {
  if (!Number.isInteger(hostId) || hostId <= 0) return false
  return readDismissedPlainHosts(store).includes(hostId)
}

export function dismissPlainHintHost(hostId: number, store: StorageLike = browserStorage): number[] {
  if (!Number.isInteger(hostId) || hostId <= 0) return readDismissedPlainHosts(store)
  const cur = readDismissedPlainHosts(store)
  const next = [...cur.filter((id) => id !== hostId), hostId].slice(-MAX_DISMISSED_HOSTS)
  store.set(PLAIN_HINT_STORAGE_KEY, JSON.stringify(next))
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof Event === 'function') {
    window.dispatchEvent(new Event(PLAIN_HINT_EVENT))
  }
  return next
}

export interface PlainHintSession {
  host_id: number
  persistence?: 'none' | 'tmux' | 'herdr'
  no_mux?: boolean
}

export function shouldShowPlainHint(
  info: PlainHintSession | null | undefined,
  opts: { watch?: boolean; ended?: boolean } = {},
  store: StorageLike = browserStorage,
): boolean {
  if (!info || opts.watch || opts.ended) return false
  if (info.persistence !== 'none' || !info.no_mux) return false
  if (!Number.isInteger(info.host_id) || info.host_id <= 0) return false
  return !isPlainHintDismissed(info.host_id, store)
}

export type AgentsEmptyKind = 'none' | 'plain_only' | 'mux_empty'

export function classifyAgentsEmptyState(sessions: { persistence?: string }[]): AgentsEmptyKind {
  if (sessions.length === 0) return 'none'
  if (sessions.some((s) => s.persistence === 'herdr' || s.persistence === 'tmux')) return 'mux_empty'
  return 'plain_only'
}

export function canCreateAgentInSessions(sessions: { persistence?: string }[]): boolean {
  return sessions.some((s) => s.persistence === 'herdr' || s.persistence === 'tmux')
}

export function agentsEmptyMessageKey(kind: AgentsEmptyKind): 'agents.chatNone' | 'agents.plainOnly' | 'agents.noneInMux' {
  switch (kind) {
    case 'plain_only':
      return 'agents.plainOnly'
    case 'mux_empty':
      return 'agents.noneInMux'
    default:
      return 'agents.chatNone'
  }
}

export const ASK_AUTH_MISSING_KEYS = [
  'host.askMissing.restore',
  'host.askMissing.background',
  'host.askMissing.services',
] as const
