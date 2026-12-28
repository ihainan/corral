// Per-file "Viewed" review state for the Changes panel (Change 09).
// Pure zero-React module: computes deterministic file diff fingerprints,
// enforces the safety red line against marking truncated/omitted files as
// viewed, classifies unviewed / viewed / modified states, and persists
// scoped records under the user-isolated `corral.diffViewed.` prefix.
import { local, onClearUserStorage } from '../storage'

export const DIFF_VIEWED_PREFIX = 'corral.diffViewed.'
const DIFF_VIEWED_INDEX_KEY = `${DIFF_VIEWED_PREFIX}__index__`
export const DIFF_VIEWED_MAX_SCOPES = 32
export const DIFF_VIEWED_MAX_FILES_PER_SCOPE = 250

export interface DiffViewedHunkLike {
  old_start: number
  new_start: number
  lines: readonly string[]
}

export interface DiffViewedFileLike {
  path: string
  from?: string
  status: string
  add: number
  del: number
  binary?: boolean
  hunks?: readonly DiffViewedHunkLike[]
  cut?: boolean
  omitted?: boolean
}

export type DiffFileViewedState = 'unviewed' | 'viewed' | 'modified'

interface StoredScopeRecord {
  v: 1
  updatedAt: number
  files: Record<string, string>
}

export interface DiffViewedStorageLike {
  get(key: string): string | null
  set(key: string, value: string): void
  remove(key: string): void
  keys?(prefix: string): string[]
}

// Safety red line: files whose diff was truncated (`cut`) or left out (`omitted`)
// and have not yet been loaded in full via `alone` must NEVER be marked viewed,
// so the reviewer cannot accidentally skip unseen lines.
export function canMarkDiffFileViewed(file: Pick<DiffViewedFileLike, 'cut' | 'omitted'>): boolean {
  return !file.cut && !file.omitted
}

// Fast, deterministic 64-bit (2x 32-bit FNV-1a) content fingerprint over all
// semantically meaningful fields of a file diff.
export function computeDiffFileFingerprint(file: DiffViewedFileLike): string {
  let h1 = 0x811c9dc5
  let h2 = 0x9e3779b9
  const feed = (s: string) => {
    for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i)
      h1 ^= c
      h1 = Math.imul(h1, 0x01000193)
      h2 ^= c + (i & 0xff)
      h2 = Math.imul(h2, 0x85ebca6b)
    }
    h1 ^= 0x1f
    h1 = Math.imul(h1, 0x01000193)
    h2 ^= 0x1f
    h2 = Math.imul(h2, 0x85ebca6b)
  }

  feed(file.status || '')
  feed(file.from || '')
  feed(file.path || '')
  feed(String(file.add ?? 0))
  feed(String(file.del ?? 0))
  feed(file.binary ? '1' : '0')
  feed(file.cut ? 'cut' : '')
  feed(file.omitted ? 'omitted' : '')
  if (file.hunks?.length) {
    for (const h of file.hunks) {
      feed(`@${h.old_start},${h.new_start}`)
      for (const line of h.lines) {
        feed(line)
      }
    }
  }
  return (h1 >>> 0).toString(16).padStart(8, '0') + (h2 >>> 0).toString(16).padStart(8, '0')
}

export function classifyDiffFileViewedState(
  file: DiffViewedFileLike,
  savedFingerprint: string | undefined,
): DiffFileViewedState {
  if (!savedFingerprint) return 'unviewed'
  return savedFingerprint === computeDiffFileFingerprint(file) ? 'viewed' : 'modified'
}

export function diffViewedScopeKey(sid: string, pane: string, against: 'work' | 'base'): string {
  return `${DIFF_VIEWED_PREFIX}${sid}:${pane || ''}:${against}`
}

function parseScopeRecord(raw: string | null): StoredScopeRecord | null {
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw) as Partial<StoredScopeRecord>
    if (!parsed || typeof parsed !== 'object' || !parsed.files || typeof parsed.files !== 'object') {
      return null
    }
    const files: Record<string, string> = {}
    for (const [k, v] of Object.entries(parsed.files)) {
      if (typeof k === 'string' && typeof v === 'string' && v) {
        files[k] = v
      }
    }
    return {
      v: 1,
      updatedAt: typeof parsed.updatedAt === 'number' && Number.isFinite(parsed.updatedAt) ? parsed.updatedAt : 0,
      files,
    }
  } catch {
    return null
  }
}

function parseScopeIndex(raw: string | null): Record<string, number> {
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>
    if (!parsed || typeof parsed !== 'object') return {}
    const out: Record<string, number> = {}
    for (const [k, v] of Object.entries(parsed)) {
      if (k !== DIFF_VIEWED_INDEX_KEY && k.startsWith(DIFF_VIEWED_PREFIX) && typeof v === 'number' && Number.isFinite(v)) {
        out[k] = v
      }
    }
    return out
  } catch {
    return {}
  }
}

function capFiles(files: Record<string, string>, maxFiles: number): Record<string, string> {
  const entries = Object.entries(files)
  if (entries.length <= maxFiles) return files
  // Keep the most recently added entries (Object insertion order preserves newest last).
  const kept = entries.slice(entries.length - maxFiles)
  const out: Record<string, string> = {}
  for (const [k, v] of kept) out[k] = v
  return out
}

export function createDiffViewedStore(
  storage: DiffViewedStorageLike,
  opts?: { maxScopes?: number; maxFilesPerScope?: number; now?: () => number },
) {
  const maxScopes = Math.max(1, opts?.maxScopes ?? DIFF_VIEWED_MAX_SCOPES)
  const maxFilesPerScope = Math.max(1, opts?.maxFilesPerScope ?? DIFF_VIEWED_MAX_FILES_PER_SCOPE)
  const now = opts?.now ?? (() => Date.now())

  const readRecord = (scopeKey: string): StoredScopeRecord =>
    parseScopeRecord(storage.get(scopeKey)) ?? { v: 1, updatedAt: 0, files: {} }

  const updateIndexAndEvict = (keepKey: string, updatedAt: number | null) => {
    const idx = parseScopeIndex(storage.get(DIFF_VIEWED_INDEX_KEY))
    if (updatedAt === null) {
      delete idx[keepKey]
    } else {
      idx[keepKey] = updatedAt
    }
    if (storage.keys) {
      for (const k of storage.keys(DIFF_VIEWED_PREFIX)) {
        if (k === DIFF_VIEWED_INDEX_KEY || k in idx) continue
        const rec = parseScopeRecord(storage.get(k))
        idx[k] = rec?.updatedAt ?? 0
      }
    }
    const entries = Object.entries(idx)
    if (entries.length > maxScopes) {
      entries.sort((a, b) => {
        if (a[0] === keepKey) return 1
        if (b[0] === keepKey) return -1
        return a[1] - b[1]
      })
      const excess = entries.length - maxScopes
      for (let i = 0; i < excess; i++) {
        const victim = entries[i][0]
        if (victim === keepKey) continue
        delete idx[victim]
        storage.remove(victim)
      }
    }
    if (Object.keys(idx).length === 0) {
      storage.remove(DIFF_VIEWED_INDEX_KEY)
    } else {
      storage.set(DIFF_VIEWED_INDEX_KEY, JSON.stringify(idx))
    }
  }

  const persist = (scopeKey: string, files: Record<string, string>) => {
    const keys = Object.keys(files)
    if (keys.length === 0) {
      storage.remove(scopeKey)
      updateIndexAndEvict(scopeKey, null)
      return {}
    }
    const capped = capFiles(files, maxFilesPerScope)
    const ts = now()
    const rec: StoredScopeRecord = { v: 1, updatedAt: ts, files: capped }
    storage.set(scopeKey, JSON.stringify(rec))
    updateIndexAndEvict(scopeKey, ts)
    return { ...capped }
  }

  return {
    load(scopeKey: string): Record<string, string> {
      return { ...readRecord(scopeKey).files }
    },
    markViewed(scopeKey: string, file: DiffViewedFileLike): Record<string, string> {
      const current = { ...readRecord(scopeKey).files }
      if (!canMarkDiffFileViewed(file)) return current
      // Re-insert so the latest marked file stays at the tail for LRU capping.
      delete current[file.path]
      current[file.path] = computeDiffFileFingerprint(file)
      return persist(scopeKey, current)
    },
    unmarkViewed(scopeKey: string, path: string): Record<string, string> {
      const current = { ...readRecord(scopeKey).files }
      if (!(path in current)) return current
      delete current[path]
      return persist(scopeKey, current)
    },
    pruneScope(scopeKey: string, existingPaths: ReadonlySet<string>): Record<string, string> {
      const current = readRecord(scopeKey).files
      let changed = false
      const next: Record<string, string> = {}
      for (const [p, fp] of Object.entries(current)) {
        if (existingPaths.has(p)) {
          next[p] = fp
        } else {
          changed = true
        }
      }
      if (!changed) return { ...current }
      return persist(scopeKey, next)
    },
    clearMemory() {
      // Stateless reads directly from user-scoped storage; nothing to retain across users.
    },
  }
}

export const diffViewedStore = createDiffViewedStore(local)
onClearUserStorage(() => diffViewedStore.clearMemory())
