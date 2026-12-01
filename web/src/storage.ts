// Browser storage that never throws: private modes and blocked site data make
// localStorage accessors fail, and the app must keep working without them.

export const local = {
  get(key: string): string | null {
    try {
      return window.localStorage.getItem(key)
    } catch {
      return null
    }
  },
  set(key: string, value: string) {
    try {
      window.localStorage.setItem(key, value)
    } catch {
      /* unavailable or full */
    }
  },
  remove(key: string) {
    try {
      window.localStorage.removeItem(key)
    } catch {
      /* unavailable */
    }
  },
}

// This tab's own storage: kept across a reload, gone when the tab is closed.
export const session = {
  get(key: string): string | null {
    try {
      return window.sessionStorage.getItem(key)
    } catch {
      return null
    }
  },
  set(key: string, value: string) {
    try {
      window.sessionStorage.setItem(key, value)
    } catch {
      /* unavailable or full */
    }
  },
  remove(key: string) {
    try {
      window.sessionStorage.removeItem(key)
    } catch {
      /* unavailable */
    }
  },
}

// A list of names kept on this device (as JSON): none when unset, unreadable,
// or not a list of strings.
export function keptNames(key: string): string[] {
  try {
    const v: unknown = JSON.parse(local.get(key) ?? '[]')
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}
export const keepNames = (key: string, names: string[]) => local.set(key, JSON.stringify(names))

const KEPT_NAMES_EVENT = 'corral:kept-names'

// Toggles `name` inside the persisted string list at `key` by always reading
// the latest value from storage first (merging instead of overwriting with
// stale in-memory React state from another mounted tab) and notifying listeners.
export function toggleKeptName(key: string, name: string): string[] {
  const cur = keptNames(key)
  const next = cur.includes(name) ? cur.filter((x) => x !== name) : [...cur, name]
  keepNames(key, next)
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof CustomEvent === 'function') {
    window.dispatchEvent(new CustomEvent(KEPT_NAMES_EVENT, { detail: { key, names: next } }))
  }
  return next
}

// Subscribes to updates of `keptNames(key)` from both other mounted lists in
// the same window (e.g. kept agent tabs) and other browser tabs (`storage`).
export function subscribeKeptNames(key: string, onChange: (names: string[]) => void): () => void {
  if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') return () => {}
  const onLocal = (e: Event) => {
    const detail = (e as CustomEvent<{ key?: string; names?: string[] }>).detail
    if (detail?.key === key) onChange(detail.names ?? keptNames(key))
  }
  const onStorage = (e: StorageEvent) => {
    if (e.key === null || e.key === key) onChange(keptNames(key))
  }
  window.addEventListener(KEPT_NAMES_EVENT, onLocal)
  window.addEventListener('storage', onStorage)
  return () => {
    window.removeEventListener(KEPT_NAMES_EVENT, onLocal)
    window.removeEventListener('storage', onStorage)
  }
}
