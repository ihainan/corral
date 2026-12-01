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

export function restorePlainHintHost(hostId: number, store: StorageLike = browserStorage): number[] {
  if (!Number.isInteger(hostId) || hostId <= 0) return readDismissedPlainHosts(store)
  memoryDismissedHosts.delete(hostId)
  const cur = readDismissedPlainHosts(store)
  const next = cur.filter((id) => id !== hostId)
  try {
    store.set(PLAIN_HINT_STORAGE_KEY, JSON.stringify(next))
  } catch {
    /* ignore */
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

export type ExperienceLevel = 'full' | 'standard' | 'basic' | ''
export type InstallHintsMode = 'ask' | 'never'
export type CapState = 'installed' | 'missing' | 'unknown'

export const HERDR_INSTALL_CMD = 'curl -fsSL https://herdr.dev/install.sh | sh'

export function tmuxInstallCommand(os?: string): string {
  if (os && /darwin|mac/i.test(os)) return 'brew install tmux'
  return 'sudo apt install tmux'
}

export interface HostTierInput {
  auth?: 'password' | 'key' | 'ask'
  credential_unreadable?: boolean
  capabilities?: { tmux?: string; herdr?: string } | null
  corrald_running?: boolean
  experience_level?: ExperienceLevel
}

// Compute the highest experience tier a host can reach. Mirrors Go's
// HostExperienceLevel (internal/web/host_caps.go) so server and client agree.
export function hostExperienceLevel(h: HostTierInput | null | undefined): ExperienceLevel {
  if (!h) return ''
  if (h.auth === 'ask' || h.credential_unreadable) return 'basic'
  const caps = h.capabilities
  if (!caps) return h.experience_level ?? ''
  if (caps.herdr === 'installed' && h.corrald_running) return 'full'
  if (caps.herdr === 'installed' || caps.tmux === 'installed') return 'standard'
  if (caps.tmux === 'missing' && caps.herdr === 'missing') return 'basic'
  return ''
}

// Compute the active experience tier of an opened terminal session from how
// it was actually opened plus the host's credential and helper daemon state.
export function sessionExperienceLevel(opts: {
  persistence?: 'none' | 'tmux' | 'herdr'
  auth?: 'password' | 'key' | 'ask'
  credential_unreadable?: boolean
  corrald_running?: boolean
}): ExperienceLevel {
  if (opts.auth === 'ask' || opts.credential_unreadable || !opts.persistence || opts.persistence === 'none') {
    return 'basic'
  }
  if (opts.persistence === 'herdr' && opts.corrald_running) return 'full'
  if (opts.persistence === 'tmux' || opts.persistence === 'herdr') return 'standard'
  return 'basic'
}

// Badge text key for Hosts list, OpenPicker, and Terminal tabs:
// full / unknown -> null (not shown), standard -> 'tmux', basic -> '基础' / 'Basic'.
export function tierBadgeKey(level: ExperienceLevel): 'access.badge.standard' | 'access.badge.basic' | null {
  if (level === 'standard') return 'access.badge.standard'
  if (level === 'basic') return 'access.badge.basic'
  return null
}

export type TierMissingAction = 'edit_auth' | 'reenter_cred' | 'install_herdr' | 'install_mux' | 'enable_corrald'

export type TierMissingDescKey =
  | 'access.missing.unreadableCred'
  | 'access.missing.askAuth'
  | 'access.missing.noMux'
  | 'access.missing.plainSession'
  | 'access.missing.noHerdr'
  | 'access.missing.noCorrald'

export interface TierMissingItem {
  id: string
  descKey: TierMissingDescKey
  action: TierMissingAction
}

// Single source of truth for what is missing compared to the next tier up,
// shared across Hosts list, OpenPicker, and Terminal plain-shell hints.
export function tierMissingItems(ctx: {
  level: ExperienceLevel
  auth?: 'password' | 'key' | 'ask'
  credential_unreadable?: boolean
  tmux?: string
  herdr?: string
  corrald_running?: boolean
  isPlainSession?: boolean
}): TierMissingItem[] {
  if (ctx.level === 'full' || ctx.level === '') return []
  const items: TierMissingItem[] = []
  if (ctx.credential_unreadable) {
    items.push({ id: 'unreadable', descKey: 'access.missing.unreadableCred', action: 'reenter_cred' })
  } else if (ctx.auth === 'ask') {
    items.push({ id: 'ask', descKey: 'access.missing.askAuth', action: 'edit_auth' })
  }
  if (ctx.level === 'basic') {
    if (ctx.isPlainSession && (ctx.tmux === 'installed' || ctx.herdr === 'installed')) {
      items.push({ id: 'plain_session', descKey: 'access.missing.plainSession', action: 'install_mux' })
    } else if (ctx.tmux !== 'installed' && ctx.herdr !== 'installed') {
      items.push({ id: 'no_mux', descKey: 'access.missing.noMux', action: 'install_mux' })
    }
  }
  if (ctx.level === 'standard') {
    if (ctx.herdr !== 'installed') {
      items.push({ id: 'no_herdr', descKey: 'access.missing.noHerdr', action: 'install_herdr' })
    }
    if (!ctx.corrald_running) {
      items.push({ id: 'no_corrald', descKey: 'access.missing.noCorrald', action: 'enable_corrald' })
    }
  }
  return items
}

export function shouldShowInstallSuggestions(
  opts: { hostId: number; globalMode?: InstallHintsMode; hostMuted?: boolean },
  store: StorageLike = browserStorage,
): boolean {
  if (opts.globalMode === 'never') return false
  if (opts.hostMuted) return false
  if (!Number.isInteger(opts.hostId) || opts.hostId <= 0) return false
  return !isPlainHintDismissed(opts.hostId, store)
}

export function shouldShowPlainHint(
  info: PlainHintSession | null | undefined,
  opts: { watch?: boolean; ended?: boolean; globalMode?: InstallHintsMode; hostMuted?: boolean } = {},
  store: StorageLike = browserStorage,
): boolean {
  if (!info || opts.watch || opts.ended) return false
  if (info.persistence !== 'none' || !info.no_mux) return false
  return shouldShowInstallSuggestions(
    { hostId: info.host_id, globalMode: opts.globalMode, hostMuted: opts.hostMuted },
    store,
  )
}

export function shouldShowPickerHerdrHint(
  opts: {
    tmux?: boolean
    herdr?: boolean
    unknown?: boolean
    hostId: number
    globalMode?: InstallHintsMode
    hostMuted?: boolean
  },
  store: StorageLike = browserStorage,
): boolean {
  if (!opts.tmux || opts.herdr || opts.unknown) return false
  return shouldShowInstallSuggestions(
    { hostId: opts.hostId, globalMode: opts.globalMode, hostMuted: opts.hostMuted },
    store,
  )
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
