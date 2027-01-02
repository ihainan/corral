// Shared in-memory cache for read-only git worktree lookups and SessionCard
// git info results. Prevents redundant host calls between the worktree picker,
// the "This folder only" history filter, and the agent list second line.
// Never initiates background polling on its own.

import { ApiError, api } from '../api'
import {
  normalizeDirPath,
  type AgentWorktreeLike,
  type CachedWorktreeState,
  type GitWorktreesResponse,
} from './worktreeLogic'

const LIST_TTL_MS = 8_000
const LIST_MAX = 64
const AGENT_STATE_MAX = 256

interface ListCacheEntry {
  at: number
  data: GitWorktreesResponse
}

const listCache = new Map<string, ListCacheEntry>()
const listInFlight = new Map<string, Promise<GitWorktreesResponse>>()
// Target-namespaced ("host:<id>" vs "sess:<id>") known linked-worktree metadata
// harvested from SessionCard (`GET .../git`) and WorktreePicker (`GET .../git/worktrees`).
const agentStateCache = new Map<string, CachedWorktreeState>()
// Secondary host-scoped mirror of session-harvested worktree metadata so peer
// sessions on the same hostId can share known worktree hints (e.g. NewAgentDialog
// opened on sess-a2 typing a folder belonging to sess-a1) without ever leaking
// into host:<id> targets (sessionId === undefined).
const peerHostStateCache = new Map<string, CachedWorktreeState>()
const listeners = new Set<() => void>()
let stateVersion = 0

function targetScope(sessionId: string | undefined, hostId: number): string {
  return sessionId ? `sess:${sessionId}` : `host:${hostId}`
}

// Namespace list/inflight/metadata worktree cache entries by actual transport target
// ("host:<id>" vs "sess:<id>") so an edited host's old session and new host
// config never pollute each other's cached worktrees (P1-1).
function listCacheKey(sessionId: string | undefined, hostId: number, dir: string): string {
  return `${targetScope(sessionId, hostId)}\x00${normalizeDirPath(dir)}`
}

function notifyStateChange() {
  stateVersion++
  for (const fn of listeners) fn()
}

export function subscribeWorktreeCache(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

export function getWorktreeCacheVersion(): number {
  return stateVersion
}

function putScopedState(
  cache: Map<string, CachedWorktreeState>,
  scope: string,
  dir: string,
  state: CachedWorktreeState,
): boolean {
  const norm = normalizeDirPath(dir)
  if (!norm) return false
  const k = `${scope}\x00${norm}`
  const prev = cache.get(k)
  if (
    prev &&
    prev.worktree === state.worktree &&
    prev.path === state.path &&
    prev.mainPath === state.mainPath &&
    prev.branch === state.branch
  ) {
    return false
  }
  if (cache.size >= AGENT_STATE_MAX && !cache.has(k)) {
    const oldest = cache.keys().next().value
    if (oldest !== undefined) cache.delete(oldest)
  }
  cache.set(k, state)
  return true
}

function putAgentState(
  hostId: number,
  dir: string,
  state: CachedWorktreeState,
  sessionId?: string,
): boolean {
  if ((!sessionId && !hostId) || !dir) return false
  let changed = putScopedState(agentStateCache, targetScope(sessionId, hostId), dir, state)
  if (sessionId && hostId > 0) {
    changed = putScopedState(peerHostStateCache, String(hostId), dir, state) || changed
  }
  return changed
}

function deleteScopedStateForDir(
  cache: Map<string, CachedWorktreeState>,
  scope: string,
  norm: string,
): boolean {
  const prefix = `${scope}\x00`
  let changed = false
  for (const k of [...cache.keys()]) {
    if (!k.startsWith(prefix)) continue
    const root = k.slice(prefix.length)
    if (root === norm || (root && root !== '/' && norm.startsWith(root + '/'))) {
      cache.delete(k)
      changed = true
    }
  }
  return changed
}

function deleteAgentStateForDir(hostId: number, dir: string, sessionId?: string): boolean {
  if ((!sessionId && !hostId) || !dir) return false
  const norm = normalizeDirPath(dir)
  if (!norm) return false
  let changed = deleteScopedStateForDir(agentStateCache, targetScope(sessionId, hostId), norm)
  if (sessionId && hostId > 0) {
    changed = deleteScopedStateForDir(peerHostStateCache, String(hostId), norm) || changed
  }
  return changed
}

function lookupScopedState(
  cache: Map<string, CachedWorktreeState>,
  scope: string,
  norm: string,
): CachedWorktreeState | null {
  const prefix = `${scope}\x00`
  const exact = cache.get(`${prefix}${norm}`)
  if (exact) return exact
  // Check if cwd is a subdirectory of a known worktree root for this scope
  // using longest-prefix match so a linked worktree nested under the main repo
  // does not inherit the main repo's non-worktree entry.
  let bestLen = -1
  let best: CachedWorktreeState | null = null
  for (const [k, v] of cache) {
    if (!k.startsWith(prefix)) continue
    const root = k.slice(prefix.length)
    if (!root || root === '/') continue
    if (norm.startsWith(root + '/') && root.length > bestLen) {
      bestLen = root.length
      best = v
    }
  }
  return best
}

export function getCachedWorktreeForDir(
  hostId: number,
  cwd: string | undefined,
  sessionId?: string,
): CachedWorktreeState | null {
  if ((!sessionId && !hostId) || !cwd) return null
  const norm = normalizeDirPath(cwd)
  if (!norm) return null
  const own = lookupScopedState(agentStateCache, targetScope(sessionId, hostId), norm)
  if (own) return own
  // Never leak session-harvested worktree metadata into host:<id> lookups
  // (sessionId === undefined), so an edited host's old session cannot pollute
  // a newly opened dialog targeting the updated host config.
  if (!sessionId || !(hostId > 0)) return null
  // Never let a peer session override this session's own fresh authoritative
  // non-repo response for this directory.
  const ownList = peekCachedWorktrees(hostId, norm, sessionId)
  if (ownList && !ownList.repo && ownList.reason !== 'timeout') return null
  return lookupScopedState(peerHostStateCache, String(hostId), norm)
}

// recordGitInfoWorktree harvests linked-worktree metadata already returned by
// GET /api/sessions/{id}/git so the agent list can display it with zero extra
// host calls.
export function recordGitInfoWorktree(
  hostId: number | undefined,
  git: { repo?: boolean; dir?: string; root?: string; branch?: string; worktree?: boolean; worktree_main?: string },
  sessionId?: string,
) {
  if ((!sessionId && !hostId) || !git.repo) return
  const root = git.root || git.dir || ''
  if (!root) return
  const state: CachedWorktreeState = git.worktree
    ? { worktree: true, path: root, mainPath: git.worktree_main || undefined, branch: git.branch || undefined }
    : { worktree: false, path: root }
  let changed = putAgentState(hostId ?? 0, root, state, sessionId)
  if (git.dir && normalizeDirPath(git.dir) !== normalizeDirPath(root)) {
    changed = putAgentState(hostId ?? 0, git.dir, state, sessionId) || changed
  }
  if (changed) notifyStateChange()
}

// recordAgentWorktree writes gateway-resolved linked-worktree metadata from a
// herdr/tmux agent summary into the shared in-memory cache (same shape as
// recordGitInfoWorktree) so the session card and worktree picker can reuse it.
export function recordAgentWorktree(
  hostId: number | undefined,
  cwd: string | undefined,
  worktree: AgentWorktreeLike | null | undefined,
  sessionId?: string,
): boolean {
  if ((!sessionId && !hostId) || !worktree?.path) return false
  const root = worktree.path.trim()
  if (!root) return false
  const state: CachedWorktreeState = {
    worktree: true,
    path: root,
    mainPath: worktree.main?.trim() || undefined,
    branch: worktree.branch?.trim() || undefined,
  }
  let changed = putAgentState(hostId ?? 0, root, state, sessionId)
  if (cwd && normalizeDirPath(cwd) !== normalizeDirPath(root)) {
    changed = putAgentState(hostId ?? 0, cwd, state, sessionId) || changed
  }
  if (changed) notifyStateChange()
  return changed
}

// recordAgentWorktreesFromSessions harvests gateway-reported agent worktrees
// across active herdr/tmux sessions into the shared cache, notifying
// subscribers at most once per batch. When session id is present, writes into
// sess:<id> so an old session on an edited host can never re-pollute host:<id>.
export function recordAgentWorktreesFromSessions(
  sessions:
    | readonly {
        id?: string
        host_id?: number
        meta?: {
          t?: string
          workspaces?: readonly {
            agents?: readonly { cwd?: string; worktree?: AgentWorktreeLike }[]
          }[]
        }
      }[]
    | null
    | undefined,
): boolean {
  if (!sessions || sessions.length === 0) return false
  let changed = false
  for (const s of sessions) {
    const hostId = s.host_id
    if (!hostId && !s.id) continue
    const meta = s.meta
    if (!meta || (meta.t !== 'herdr' && meta.t !== 'tmux') || !Array.isArray(meta.workspaces)) continue
    for (const w of meta.workspaces) {
      if (!Array.isArray(w.agents)) continue
      for (const a of w.agents) {
        const wt = a.worktree
        if (!wt?.path) continue
        const root = wt.path.trim()
        if (!root) continue
        const state: CachedWorktreeState = {
          worktree: true,
          path: root,
          mainPath: wt.main?.trim() || undefined,
          branch: wt.branch?.trim() || undefined,
        }
        if (putAgentState(hostId ?? 0, root, state, s.id)) changed = true
        if (a.cwd && normalizeDirPath(a.cwd) !== normalizeDirPath(root)) {
          if (putAgentState(hostId ?? 0, a.cwd, state, s.id)) changed = true
        }
      }
    }
  }
  if (changed) notifyStateChange()
  return changed
}

// recordCreatedWorktree records a herdr-created worktree returned directly by
// POST /api/sessions/{id}/agents so the agent list recognizes it immediately.
export function recordCreatedWorktree(
  hostId: number | undefined,
  wtPath: string | undefined,
  mainPath: string | undefined,
  branch?: string,
  sessionId?: string,
) {
  if ((!sessionId && !hostId) || !wtPath) return
  const changed = putAgentState(
    hostId ?? 0,
    wtPath,
    {
      worktree: true,
      path: wtPath,
      mainPath: mainPath || undefined,
      branch: branch || undefined,
    },
    sessionId,
  )
  if (changed) notifyStateChange()
}

function storeWorktreeList(
  hostId: number,
  requestedDir: string,
  data: GitWorktreesResponse,
  sessionId?: string,
) {
  if (data.reason === 'timeout') return
  const now = Date.now()
  const prevReq = listCache.get(listCacheKey(sessionId, hostId, requestedDir))
  const putList = (d: string) => {
    const k = listCacheKey(sessionId, hostId, d)
    if (listCache.size >= LIST_MAX && !listCache.has(k)) {
      const oldest = listCache.keys().next().value
      if (oldest !== undefined) listCache.delete(oldest)
    }
    listCache.set(k, { at: now, data })
  }
  putList(requestedDir)
  if (data.repo && Array.isArray(data.worktrees)) {
    let changed = false
    for (const wt of data.worktrees) {
      if (!wt.path) continue
      if (!wt.bare && !wt.prunable) {
        putList(wt.path)
      }
      if (!wt.bare) {
        const isLinked = !wt.main
        changed =
          putAgentState(
            hostId,
            wt.path,
            isLinked
              ? { worktree: true, path: wt.path, mainPath: data.main_path || undefined, branch: wt.branch || undefined }
              : { worktree: false, path: wt.path },
            sessionId,
          ) || changed
      }
    }
    if (changed) notifyStateChange()
  } else if (!data.repo) {
    const stateCleared = deleteAgentStateForDir(hostId, requestedDir, sessionId)
    const listChanged = !prevReq || prevReq.data.repo !== false || prevReq.data.reason !== data.reason
    if (stateCleared || listChanged) {
      notifyStateChange()
    }
  }
}

function waitWithSignal<T>(p: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return p
  if (signal.aborted) return Promise.reject(new ApiError(0, 'aborted', 'aborted'))
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(new ApiError(0, 'aborted', 'aborted'))
    signal.addEventListener('abort', onAbort, { once: true })
    p.then(
      (val) => {
        signal.removeEventListener('abort', onAbort)
        resolve(val)
      },
      (err) => {
        signal.removeEventListener('abort', onAbort)
        reject(err)
      },
    )
  })
}

export function peekCachedWorktrees(hostId: number, dir: string, sessionId?: string): GitWorktreesResponse | null {
  if (!dir || (!sessionId && !hostId)) return null
  const k = listCacheKey(sessionId, hostId, dir)
  const hit = listCache.get(k)
  if (!hit) return null
  if (Date.now() - hit.at >= LIST_TTL_MS) {
    listCache.delete(k)
    return null
  }
  return hit.data
}

// fetchHostWorktrees returns a fresh cached worktree list for (target, dir) if
// available, coalesces concurrent callers, and queries GET
// /api/sessions/{id}/git/worktrees?dir=... (or /api/hosts/{hostId}/git/worktrees?dir=...
// when no active session target is selected) only on cache miss (or force refresh).
export async function fetchHostWorktrees(
  sessionId: string | undefined,
  hostId: number,
  dir: string,
  opts?: { force?: boolean; signal?: AbortSignal },
): Promise<GitWorktreesResponse> {
  if (opts?.signal?.aborted) {
    throw new ApiError(0, 'aborted', 'aborted')
  }
  const norm = normalizeDirPath(dir) || '~'
  const k = listCacheKey(sessionId, hostId, norm)
  if (!opts?.force) {
    const cached = peekCachedWorktrees(hostId, norm, sessionId)
    if (cached) return cached
    const inflight = listInFlight.get(k)
    if (inflight) return waitWithSignal(inflight, opts?.signal)
  }
  const url = sessionId
    ? `/api/sessions/${sessionId}/git/worktrees?dir=${encodeURIComponent(norm)}`
    : `/api/hosts/${hostId}/git/worktrees?dir=${encodeURIComponent(norm)}`
  const shared = api<GitWorktreesResponse>(
    'GET',
    url,
    undefined,
    { timeoutMs: 20_000 },
  ).then((res) => {
    storeWorktreeList(hostId, norm, res, sessionId)
    return res
  })
  listInFlight.set(k, shared)
  void shared.then(
    () => {
      if (listInFlight.get(k) === shared) listInFlight.delete(k)
    },
    () => {
      if (listInFlight.get(k) === shared) listInFlight.delete(k)
    },
  )
  return waitWithSignal(shared, opts?.signal)
}
