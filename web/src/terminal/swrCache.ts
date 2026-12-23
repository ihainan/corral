import { onAuthChange } from '../api'
import type { ClaudeCard } from './cardState'

// Account / binding / generation-isolated bounded in-memory SWR cache for
// `/git` status facts and `useClaudeCard` notices.
//
// Safety redlines:
// 1. Key includes (accountGen, sessionId, pane, pid, start, agentSession, gen),
//    and all entries are synchronously cleared on auth changes and
//    forgetConversations(), guaranteeing zero cross-account or cross-process leak.
// 2. Write-token invalidation epoch (`globalGen`, `keyGen`) AND per-key monotonic
//    request ordering (`reqSeq`) prevent both pre-invalidation and concurrent
//    out-of-order responses from overwriting newer or cleared entries.
// 3. Approval / question / card press interactions never rely on cached values
//    and immediately invalidate the corresponding cache entry synchronously.
// 4. Server unread clearing (`doneHere` / `/seen`) is completely independent of
//    this cache and strictly requires a live conversation read after `shownAt`.

export const GIT_SWR_FRESH_MS = 4_000
export const CARD_SWR_FRESH_MS = 4_000
export const SWR_CACHE_MAX_ENTRIES = 32

export interface SwrScopeKey {
  accountGen: number
  sessionId: string
  pane?: string
  pid?: number
  start?: number
  agentSession?: string
  gen?: number
}

export function formatSwrKey(scope: SwrScopeKey): string {
  return [
    scope.accountGen,
    scope.sessionId,
    scope.pane ?? '',
    scope.pid ?? 0,
    scope.start ?? 0,
    scope.agentSession ?? '',
    scope.gen ?? 0,
  ].join('\0')
}

export interface SwrEntry<T> {
  value: T
  fetchedAt: number
  revSig?: string
}

export interface SwrReadResult<T> {
  hit: boolean
  value: T | undefined
  fresh: boolean
  fetchedAt: number
}

export interface SwrWriteToken {
  key: string
  globalGen: number
  keyGen: number
  reqSeq: number
}

export interface BoundedSwrCache<T> {
  read: (key: string, now: number, opts?: { freshMs?: number; revSig?: string }) => SwrReadResult<T>
  beginRequest: (key: string) => SwrWriteToken
  isTokenValid: (token: SwrWriteToken) => boolean
  commit: (token: SwrWriteToken, value: T, now: number, revSig?: string) => boolean
  write: (key: string, value: T, now: number, revSig?: string) => void
  invalidate: (key: string) => boolean
  invalidatePrefix: (prefix: string) => number
  clear: () => void
  size: () => number
}

export function createBoundedSwrCache<T>(maxEntries = SWR_CACHE_MAX_ENTRIES): BoundedSwrCache<T> {
  const cap = Math.max(1, maxEntries)
  const store = new Map<string, SwrEntry<T>>()
  let globalGen = 0
  let nextReqSeq = 0
  const keyGens = new Map<string, number>()
  const lastCommittedSeq = new Map<string, number>()

  const currentKeyGen = (key: string): number => keyGens.get(key) ?? 0
  const bumpKeyGen = (key: string) => {
    if (!key) return
    const next = currentKeyGen(key) + 1
    keyGens.delete(key)
    keyGens.set(key, next)
    const seq = ++nextReqSeq
    lastCommittedSeq.delete(key)
    lastCommittedSeq.set(key, seq)
    // Keep epoch maps bounded; if trimmed, bump globalGen so no dropped key epoch can be reused.
    if (keyGens.size > cap * 4 || lastCommittedSeq.size > cap * 4) {
      keyGens.clear()
      lastCommittedSeq.clear()
      globalGen++
    }
  }

  const recordCommittedSeq = (key: string, seq: number) => {
    lastCommittedSeq.delete(key)
    lastCommittedSeq.set(key, seq)
    // Keep auxiliary epoch/seq maps bounded; if trimmed, bump globalGen so no
    // older in-flight token can regain write eligibility after its seq record is dropped.
    if (keyGens.size > cap * 4 || lastCommittedSeq.size > cap * 4) {
      keyGens.clear()
      lastCommittedSeq.clear()
      globalGen++
    }
  }

  const writeInternal = (key: string, value: T, now: number, revSig?: string) => {
    if (!key) return
    store.delete(key)
    store.set(key, { value, fetchedAt: now, revSig })
    while (store.size > cap) {
      const oldest = store.keys().next().value
      if (oldest === undefined) break
      store.delete(oldest)
    }
  }

  const tokenValid = (token: SwrWriteToken): boolean => {
    if (!token.key) return false
    if (token.globalGen !== globalGen) return false
    if (token.keyGen !== currentKeyGen(token.key)) return false
    if (token.reqSeq <= (lastCommittedSeq.get(token.key) ?? 0)) return false
    return true
  }

  return {
    read(key, now, opts) {
      if (!key) return { hit: false, value: undefined, fresh: false, fetchedAt: 0 }
      const entry = store.get(key)
      if (!entry) return { hit: false, value: undefined, fresh: false, fetchedAt: 0 }
      // Refresh LRU recency.
      store.delete(key)
      store.set(key, entry)
      const freshMs = opts?.freshMs ?? GIT_SWR_FRESH_MS
      const revMatches = opts?.revSig === undefined || entry.revSig === opts.revSig
      const fresh = revMatches && now >= entry.fetchedAt && now - entry.fetchedAt < freshMs
      return { hit: true, value: entry.value, fresh, fetchedAt: entry.fetchedAt }
    },
    beginRequest(key) {
      return {
        key,
        globalGen,
        keyGen: currentKeyGen(key),
        reqSeq: ++nextReqSeq,
      }
    },
    isTokenValid(token) {
      return tokenValid(token)
    },
    commit(token, value, now, revSig) {
      if (!tokenValid(token)) return false
      recordCommittedSeq(token.key, token.reqSeq)
      writeInternal(token.key, value, now, revSig)
      return true
    },
    write(key, value, now, revSig) {
      if (!key) return
      const seq = ++nextReqSeq
      recordCommittedSeq(key, seq)
      writeInternal(key, value, now, revSig)
    },
    invalidate(key) {
      bumpKeyGen(key)
      return store.delete(key)
    },
    invalidatePrefix(prefix) {
      if (!prefix) return 0
      globalGen++
      keyGens.clear()
      lastCommittedSeq.clear()
      let removed = 0
      for (const k of [...store.keys()]) {
        if (k.startsWith(prefix)) {
          store.delete(k)
          removed++
        }
      }
      return removed
    },
    clear() {
      globalGen++
      keyGens.clear()
      lastCommittedSeq.clear()
      store.clear()
    },
    size() {
      return store.size
    },
  }
}

export interface GitSwrSnapshot {
  repo: boolean
  root?: string
  branch?: string
  head?: string
  detached?: boolean
  base?: string
  upstream?: string
  ahead?: number
  behind?: number
  dirty?: number
  untracked?: number
  worktree?: boolean
  main_root?: string
  main_branch?: string
  worktree_count?: number
  last?: { hash?: string; time?: number; subject: string; age?: string }
  error?: string
}

export const gitSwrCache = createBoundedSwrCache<GitSwrSnapshot>(SWR_CACHE_MAX_ENTRIES)
export const claudeCardSwrCache = createBoundedSwrCache<ClaudeCard | null>(SWR_CACHE_MAX_ENTRIES)

export function clearAllSwrCaches(): void {
  gitSwrCache.clear()
  claudeCardSwrCache.clear()
}

onAuthChange(() => {
  clearAllSwrCaches()
})
