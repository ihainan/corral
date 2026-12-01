// Pure logic for access-mode hints and empty states (access1):
// - Plain-terminal top banner visibility and per-host dismissal memory
//   (backed by browser storage with an in-memory fallback when storage fails)
// - Agents page empty-state classification and new-agent eligibility (tmux + herdr)
// - Missing feature keys for ask-password authentication mode
// - Safe generated credential name truncation (respecting 64-character limit)
// Kept free of React and DOM imports so Node unit tests can import it directly.

export interface StorageLike {
  get(key: string): string | null
  set(key: string, value: string): void
}

export const PLAIN_HINT_STORAGE_KEY = 'corral.plainHintDismissed'
export const PLAIN_HINT_EVENT = 'corral:plain-hint-change'
export const CREDENTIAL_NAME_MAX = 64

const MAX_DISMISSED_HOSTS = 200

// In-memory mirror so dismissing the banner keeps working within the current
// page session even when localStorage is blocked or throws QuotaExceededError.
const memoryDismissedHosts = new Set<number>()

export function clearPlainHintMemory() {
  memoryDismissedHosts.clear()
}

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

function rememberInMemory(hostId: number) {
  memoryDismissedHosts.delete(hostId)
  memoryDismissedHosts.add(hostId)
  while (memoryDismissedHosts.size > MAX_DISMISSED_HOSTS) {
    const oldest = memoryDismissedHosts.values().next().value
    if (oldest === undefined) break
    memoryDismissedHosts.delete(oldest)
  }
}

export function readDismissedPlainHosts(store: StorageLike = browserStorage): number[] {
  const seen = new Set<number>()
  const out: number[] = []
  try {
    const raw = store.get(PLAIN_HINT_STORAGE_KEY)
    if (raw) {
      const parsed: unknown = JSON.parse(raw)
      if (Array.isArray(parsed)) {
        for (const v of parsed) {
          if (typeof v === 'number' && Number.isInteger(v) && v > 0 && !seen.has(v)) {
            seen.add(v)
            out.push(v)
          }
        }
      }
    }
  } catch {
    /* storage unavailable or corrupted; fall back to in-memory set */
  }
  for (const id of memoryDismissedHosts) {
    if (!seen.has(id)) {
      seen.add(id)
      out.push(id)
    }
  }
  return out
}

export function isPlainHintDismissed(hostId: number, store: StorageLike = browserStorage): boolean {
  if (!Number.isInteger(hostId) || hostId <= 0) return false
  if (memoryDismissedHosts.has(hostId)) return true
  return readDismissedPlainHosts(store).includes(hostId)
}

export function dismissPlainHintHost(hostId: number, store: StorageLike = browserStorage): number[] {
  if (!Number.isInteger(hostId) || hostId <= 0) return readDismissedPlainHosts(store)
  rememberInMemory(hostId)
  const cur = readDismissedPlainHosts(store)
  const next = [...cur.filter((id) => id !== hostId), hostId].slice(-MAX_DISMISSED_HOSTS)
  try {
    store.set(PLAIN_HINT_STORAGE_KEY, JSON.stringify(next))
  } catch {
    /* unavailable or full; kept in memoryDismissedHosts for this page session */
  }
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

// Build a generated SSH key name that always fits within the server's
// 64-character credential name limit by truncating the host name prefix
// by Unicode code points while preserving the " key" suffix.
export function generatedKeyName(hostName: string, maxChars = CREDENTIAL_NAME_MAX): string {
  const suffix = ' key'
  const trimmed = hostName.trim()
  if (!trimmed) return 'corral key'
  const limit = Math.max(0, maxChars - [...suffix].length)
  const base = [...trimmed].slice(0, limit).join('').trimEnd()
  return base ? base + suffix : 'corral key'
}

export interface SessionFallbackMeta {
  t: 'meta'
  persistence?: 'none' | 'tmux' | 'herdr'
  mux_session?: string
  no_mux?: boolean
}

export function isSessionFallbackMeta(m: unknown): m is SessionFallbackMeta {
  if (!m || typeof m !== 'object') return false
  const rec = m as Record<string, unknown>
  return rec.t === 'meta' && (rec.persistence === 'none' || rec.no_mux === true)
}

export function applySessionFallbackMeta<T extends PlainHintSession & { mux_session?: string }>(
  cur: T | null,
  m: unknown,
): T | null {
  if (!cur || !isSessionFallbackMeta(m)) return cur
  return {
    ...cur,
    persistence: m.persistence ?? 'none',
    mux_session: m.mux_session ?? '',
    no_mux: m.no_mux ?? true,
  }
}

export interface SessionInfoGuard {
  beginFetch(): number
  acceptFetch(seq: number): boolean
  applyFallback(): number
  invalidate(): void
}

// Sequence guard for session metadata queries. A response is accepted when
// it was sent after the last plain-shell fallback notice (or unmount) and is
// newer than the last response applied. A newer request still in flight does
// not discard it: when every query takes longer than the poll interval, each
// response arrives after the next request has started, and dropping those
// would leave the page never updating. acceptFetch records the accepted
// response, so call it once per response.
export function createSessionInfoGuard(): SessionInfoGuard {
  let latest = 0 // last sequence handed out
  let cut = 0 // responses at or below this were sent before a fallback
  let applied = 0 // last sequence whose response was applied
  return {
    beginFetch() {
      latest += 1
      return latest
    },
    acceptFetch(seq: number) {
      if (seq <= cut || seq <= applied) return false
      applied = seq
      return true
    },
    applyFallback() {
      cut = latest
      return cut
    },
    invalidate() {
      cut = latest
    },
  }
}
