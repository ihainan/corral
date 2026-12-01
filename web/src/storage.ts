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
  const raw = local.get(key)
  const mem = keptMem.get(key)
  if (mem && mem.raw === raw) return [...mem.names]
  const parsed = parseKeptRaw(raw)
  keptMem.set(key, { names: parsed, raw })
  return [...parsed]
}

export function keepNames(key: string, names: string[]): void {
  syncKeptMemHost()
  const copy = [...names]
  local.set(key, JSON.stringify(copy))
  keptMem.set(key, { names: copy, raw: local.get(key) })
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
    if (detail?.key === key) onChange(detail.names ? [...detail.names] : keptNames(key))
  }
  const onStorage = (e: StorageEvent) => {
    if (e.key === null || e.key === key) {
      syncKeptMemHost()
      const raw = local.get(key)
      const fresh = parseKeptRaw(raw)
      keptMem.set(key, { names: fresh, raw })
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
