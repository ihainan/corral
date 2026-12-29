// Browser storage that never throws: private modes and blocked site data make
// localStorage accessors fail, and the app must keep working without them.
//
// Keys containing user data (agent titles, custom macros, session/host/directory
// history, open tabs, etc.) are automatically isolated per signed-in user ID
// under `corral.u.<uid>.*` and purged on sign-out, session expiry, or account
// switch. Device-level UI preferences (theme, language, layout sizes, etc.) stay
// unscoped and persist across sign-outs.

export const USER_STORAGE_PREFIX = 'corral.u.'
export const ALERTS_CACHE_NAME = 'corral-alerts'
export const AUTH_EVENT = 'corral.authEvent'
const PREFS_LAST_KEY = 'corral.prefs.last'
const PREFS_USER_PREFIX = 'corral.prefs.'
const SPEECH_NOTICE_PREFIX = 'corral.speech.orgNotice.'

export const USER_DATA_LOCAL_KEYS: readonly string[] = [
  'corral.agentReadTitles.v1',
  'corral.bgAck',
  'corral.recentAgents',
  'corral.agentTabs',
  'corral.agentWindows',
  'corral.agentsPick',
  'corral.tabsKept2',
  'corral.tabOrder2',
  'corral.newAgentDirs',
  'corral.newAgentDirsByHost',
  'corral.quickNewTargets.v1',
  'corral.newAgentLastSession',
  'corral.newAgentKindByHost',
  'corral.composerDrafts',
  'corral.composerOpen',
  'corral.termViews',
  'corral.convo.sideOpen',
  'corral.convo.sideFold',
  'corral.convo.parentFold',
  'corral.convo.tasksOpen',
  'corral.convo.idleOpen',
  'corral.plainHintDismissed',
  'corral.admin.dismissCorraldNotice',
  'corral.admin.dismissSecurityNotice',
  'corral.corraldScopeDismissed',
  'corral.thought_translate_default_notice_dismissed',
]

export const USER_DATA_LOCAL_PREFIXES: readonly string[] = [
  'corral.sessOpen.',
  'corral.sessHost.',
  'corral.lastOpen.',
  'corral.chime.',
  'corral.reviewComments.',
  'corral.diffViewed.',
  'corral.agentWindow.',
  'corral.winXferAck.',
]

export const USER_DATA_SESSION_SCOPED_KEYS: readonly string[] = [
  'corral.agentFront',
  'corral.agentViewState',
  'corral.agentWinId',
  'corral.agentWindow',
]

export const USER_DATA_SESSION_CLEAR_KEYS: readonly string[] = [
  'corral.drafts',
  'corral.agentFront',
  'corral.agentViewState',
  'corral.agentWinId',
  'corral.agentWindow',
]

export const USER_DATA_SESSION_PREFIXES: readonly string[] = [
  'corral.draft.',
]

const userLocalKeySet = new Set<string>(USER_DATA_LOCAL_KEYS)
const userSessionScopedKeySet = new Set<string>(USER_DATA_SESSION_SCOPED_KEYS)

interface GlobalStorageScope {
  __corralStorageUid?: number | null
}

export function storageUser(): number | null {
  const uid = (globalThis as GlobalStorageScope).__corralStorageUid
  return typeof uid === 'number' && Number.isFinite(uid) ? uid : null
}

export function setStorageUser(uid: number | null): void {
  const normalized = typeof uid === 'number' && Number.isFinite(uid) ? uid : null
  const prev = storageUser()
  ;(globalThis as GlobalStorageScope).__corralStorageUid = normalized
  if (prev !== normalized) keptMem.clear()
}

export function isUserDataLocalKey(key: string): boolean {
  if (userLocalKeySet.has(key)) return true
  for (const prefix of USER_DATA_LOCAL_PREFIXES) {
    if (key.startsWith(prefix)) return true
  }
  return false
}

export function isUserDataSessionKey(key: string): boolean {
  return userSessionScopedKeySet.has(key)
}

export function userStoragePrefix(uid: number): string {
  return `${USER_STORAGE_PREFIX}${uid}.`
}

// Builds a per-user storage key when a user is signed in:
//   userStorageKey('corral.agentReadTitles.v1', 42) -> 'corral.u.42.agentReadTitles.v1'
// When no user is active (e.g. standalone unit tests without login), returns
// the base key unchanged.
export function userStorageKey(base: string, uid: number | null = storageUser()): string {
  if (uid === null) return base
  const suffix = base.startsWith('corral.') ? base.slice('corral.'.length) : base
  return `${USER_STORAGE_PREFIX}${uid}.${suffix}`
}

function resolveLocalKey(key: string): string {
  return isUserDataLocalKey(key) ? userStorageKey(key) : key
}

function resolveSessionKey(key: string): string {
  return isUserDataSessionKey(key) ? userStorageKey(key) : key
}

export const local = {
  get(key: string): string | null {
    try {
      const ls = safeLocalStorage()
      return ls ? ls.getItem(resolveLocalKey(key)) : null
    } catch {
      return null
    }
  },
  set(key: string, value: string) {
    try {
      safeLocalStorage()?.setItem(resolveLocalKey(key), value)
    } catch {
      /* unavailable or full */
    }
  },
  remove(key: string) {
    try {
      safeLocalStorage()?.removeItem(resolveLocalKey(key))
    } catch {
      /* unavailable */
    }
  },
}

// This tab's own storage: kept across a reload, gone when the tab is closed.
export const session = {
  get(key: string): string | null {
    try {
      return window.sessionStorage.getItem(resolveSessionKey(key))
    } catch {
      return null
    }
  },
  set(key: string, value: string) {
    try {
      window.sessionStorage.setItem(resolveSessionKey(key), value)
    } catch {
      /* unavailable or full */
    }
  },
  remove(key: string) {
    try {
      window.sessionStorage.removeItem(resolveSessionKey(key))
    } catch {
      /* unavailable */
    }
  },
}

const clearListeners = new Set<() => void>()

export function onClearUserStorage(fn: () => void): () => void {
  clearListeners.add(fn)
  return () => {
    clearListeners.delete(fn)
  }
}

export function readLastStoredUserId(st?: Pick<Storage, 'getItem'> | null): number | null {
  try {
    const target = st === undefined ? (typeof window !== 'undefined' ? window.localStorage : null) : st
    const raw = target?.getItem(PREFS_LAST_KEY)
    if (!raw) return null
    const n = Number(raw)
    return Number.isInteger(n) && n > 0 ? n : null
  } catch {
    return null
  }
}

function collectStorageKeys(st: Pick<Storage, 'length' | 'key'>): string[] {
  const keys: string[] = []
  try {
    for (let i = 0; i < st.length; i++) {
      const k = st.key(i)
      if (typeof k === 'string') keys.push(k)
    }
  } catch {
    /* ignore */
  }
  return keys
}

export interface ClearUserStorageOptions {
  localStorage?: Pick<Storage, 'getItem' | 'removeItem' | 'length' | 'key'> | null
  sessionStorage?: Pick<Storage, 'removeItem' | 'length' | 'key'> | null
  caches?: Pick<CacheStorage, 'delete'> | null
}

// Synchronously purges tab-local user data from sessionStorage ONLY, never
// touching shared localStorage (used by sibling windows receiving AUTH_EVENT
// so a tab on /login never wipes a newly signed-in user's shared localStorage).
export function clearTabUserSessionStorage(
  uid?: number | null,
  st?: Pick<Storage, 'removeItem' | 'length' | 'key'> | null,
): void {
  const ss = st !== undefined ? st : (typeof window !== 'undefined' ? safeSessionStorage() : null)
  if (!ss) return
  const prefix = typeof uid === 'number' && Number.isFinite(uid) ? userStoragePrefix(uid) : USER_STORAGE_PREFIX
  try {
    for (const k of USER_DATA_SESSION_CLEAR_KEYS) ss.removeItem(k)
    for (const k of collectStorageKeys(ss)) {
      if (k.startsWith(prefix) || USER_DATA_SESSION_PREFIXES.some((p) => k.startsWith(p))) {
        ss.removeItem(k)
      }
    }
  } catch {
    /* ignore unavailable storage */
  }
}

// Removes all browser-stored user data for the given (or active/last) account,
// plus any legacy unscoped user-data keys, while preserving device-level UI
// preferences (theme, language, layout sizes, screen reader, etc.).
export async function clearUserStorage(
  uid?: number | null,
  opts?: ClearUserStorageOptions,
): Promise<void> {
  const ls = opts && 'localStorage' in opts ? opts.localStorage : (typeof window !== 'undefined' ? safeLocalStorage() : null)
  const ss = opts && 'sessionStorage' in opts ? opts.sessionStorage : (typeof window !== 'undefined' ? safeSessionStorage() : null)
  const cacheApi = opts && 'caches' in opts ? opts.caches : (typeof caches !== 'undefined' ? caches : null)

  const uids = new Set<number>()
  if (typeof uid === 'number' && Number.isFinite(uid)) uids.add(uid)
  const cur = storageUser()
  if (cur !== null && (uid === undefined || uid === null || uid === cur)) uids.add(cur)
  const last = ls ? readLastStoredUserId(ls) : null
  if (last !== null && (uid === undefined || uid === null || uid === last)) uids.add(last)

  if (ls) {
    try {
      for (const id of uids) {
        ls.removeItem(PREFS_USER_PREFIX + id)
        ls.removeItem(SPEECH_NOTICE_PREFIX + id)
      }
      if (uid === undefined || uid === null || last === null || uids.has(last)) {
        ls.removeItem(PREFS_LAST_KEY)
      }
      for (const k of USER_DATA_LOCAL_KEYS) {
        ls.removeItem(k)
      }
      const allLocalKeys = collectStorageKeys(ls)
      for (const k of allLocalKeys) {
        let remove = false
        for (const id of uids) {
          if (k.startsWith(userStoragePrefix(id))) {
            remove = true
            break
          }
        }
        if (!remove) {
          for (const prefix of USER_DATA_LOCAL_PREFIXES) {
            if (k.startsWith(prefix)) {
              remove = true
              break
            }
          }
        }
        if (remove) ls.removeItem(k)
      }
    } catch {
      /* ignore unavailable storage */
    }
  }

  if (ss) {
    try {
      for (const k of USER_DATA_SESSION_CLEAR_KEYS) {
        ss.removeItem(k)
      }
      const allSessionKeys = collectStorageKeys(ss)
      for (const k of allSessionKeys) {
        let remove = (uid === undefined || uid === null) && k.startsWith(USER_STORAGE_PREFIX)
        if (!remove) {
          for (const id of uids) {
            if (k.startsWith(userStoragePrefix(id))) {
              remove = true
              break
            }
          }
        }
        if (!remove) {
          for (const prefix of USER_DATA_SESSION_PREFIXES) {
            if (k.startsWith(prefix)) {
              remove = true
              break
            }
          }
        }
        if (remove) ss.removeItem(k)
      }
    } catch {
      /* ignore unavailable storage */
    }
  }

  keptMem.clear()
  for (const fn of clearListeners) {
    try {
      fn()
    } catch {
      /* ignore */
    }
  }

  if (cacheApi && typeof cacheApi.delete === 'function') {
    try {
      await cacheApi.delete(ALERTS_CACHE_NAME)
    } catch {
      /* ignore unavailable CacheStorage */
    }
  }
}

function safeLocalStorage(): Storage | null {
  try {
    if (typeof window !== 'undefined' && window.localStorage) return window.localStorage
    if (typeof localStorage !== 'undefined') return localStorage
    return null
  } catch {
    return null
  }
}

function safeSessionStorage(): Storage | null {
  try {
    return window.sessionStorage
  } catch {
    return null
  }
}

// A list of names kept on this device (as JSON): none when unset, unreadable,
// or not a list of strings. In-memory state is authoritative within a window
// so localStorage write failures (e.g. QuotaExceededError) never stall toggling;
// localStorage is written best-effort and external changes (e.g. another browser
// tab) are detected via the last observed raw storage snapshot.
interface KeptMemEntry {
  names: string[]
  raw: string | null
}

let keptMemStorage: unknown = null
const keptMem = new Map<string, KeptMemEntry>()

function currentLocalStorage(): unknown {
  try {
    return typeof window !== 'undefined' ? window.localStorage : null
  } catch {
    return null
  }
}

function syncKeptMemHost(): void {
  const host = currentLocalStorage()
  if (host !== keptMemStorage) {
    keptMem.clear()
    keptMemStorage = host
  }
}

function parseKeptRaw(raw: string | null): string[] {
  try {
    const v: unknown = JSON.parse(raw ?? '[]')
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

export function keptNames(key: string): string[] {
  syncKeptMemHost()
  const resolved = resolveLocalKey(key)
  const raw = local.get(key)
  const mem = keptMem.get(resolved)
  if (mem && mem.raw === raw) return [...mem.names]
  const parsed = parseKeptRaw(raw)
  keptMem.set(resolved, { names: parsed, raw })
  return [...parsed]
}

export function keepNames(key: string, names: string[]): void {
  syncKeptMemHost()
  const resolved = resolveLocalKey(key)
  const copy = [...names]
  local.set(key, JSON.stringify(copy))
  keptMem.set(resolved, { names: copy, raw: local.get(key) })
}

const KEPT_NAMES_EVENT = 'corral:kept-names'

// Toggles `name` inside the list at `key` using the authoritative in-memory
// state (synced with any external storage changes), best-effort persists to
// localStorage, and notifies other mounted lists in the same window.
export function toggleKeptName(key: string, name: string): string[] {
  const cur = keptNames(key)
  const next = cur.includes(name) ? cur.filter((x) => x !== name) : [...cur, name]
  keepNames(key, next)
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof CustomEvent === 'function') {
    window.dispatchEvent(new CustomEvent(KEPT_NAMES_EVENT, { detail: { key: resolveLocalKey(key), names: next } }))
  }
  return next
}

// Subscribes to updates of `keptNames(key)` from both other mounted lists in
// the same window (e.g. kept agent tabs) and other browser tabs (`storage`).
export function subscribeKeptNames(key: string, onChange: (names: string[]) => void): () => void {
  if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') return () => {}
  const onLocal = (e: Event) => {
    const resolved = resolveLocalKey(key)
    const detail = (e as CustomEvent<{ key?: string; names?: string[] }>).detail
    if (detail?.key === resolved || detail?.key === key) onChange(detail.names ? [...detail.names] : keptNames(key))
  }
  const onStorage = (e: StorageEvent) => {
    const resolved = resolveLocalKey(key)
    if (e.key === null || e.key === resolved) {
      syncKeptMemHost()
      const raw = local.get(key)
      const fresh = parseKeptRaw(raw)
      keptMem.set(resolved, { names: fresh, raw })
      onChange([...fresh])
    }
  }
  window.addEventListener(KEPT_NAMES_EVENT, onLocal)
  window.addEventListener('storage', onStorage)
  return () => {
    window.removeEventListener(KEPT_NAMES_EVENT, onLocal)
    window.removeEventListener('storage', onStorage)
  }
}
