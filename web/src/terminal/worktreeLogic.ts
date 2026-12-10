// Pure helpers for git worktree recognition, picker row classification,
// running-agent path matching, and "current folder only" scope expansion.
// Kept free of React/DOM imports so standalone Node tests can import directly.

export interface GitWorktreeEntry {
  path: string
  head?: string
  branch?: string
  detached?: boolean
  bare?: boolean
  locked?: boolean
  lock_reason?: string
  prunable?: boolean
  prunable_reason?: string
  main?: boolean
}

export interface GitWorktreesResponse {
  repo: boolean
  reason?: string
  dir?: string
  main_path?: string
  current_path?: string
  worktrees?: GitWorktreeEntry[]
  skipped?: number
}

export interface WorktreePathMatch {
  name: string
  repoName: string
  mainPath?: string
  source: 'claude_path' | 'cache'
}

export interface CachedWorktreeState {
  worktree: boolean
  path?: string
  mainPath?: string
  branch?: string
}

export interface AgentWorktreeLike {
  path: string
  main?: string
  branch?: string
}

export interface AgentWorktreeBadge {
  label: string
  title: string
}

export interface RunningAgentRef {
  cwd: string
  name: string
}

export type WorktreeBadgeKind = 'prunable' | 'bare' | 'locked_orphan' | 'locked' | 'main' | 'worktree'

export interface WorktreeRowView {
  path: string
  displayPath: string
  titleKind: 'bare' | 'branch' | 'detached' | 'fallback'
  branch?: string
  head?: string
  fallbackName?: string
  badgeKind: WorktreeBadgeKind
  lockReason?: string
  prunableReason?: string
  runningAgents: string[]
  selectable: boolean
}

export function normalizeDirPath(p: string): string {
  const trimmed = p.trim()
  if (!trimmed) return ''
  const collapsed = trimmed.replace(/\/+/g, '/')
  if (collapsed === '/') return '/'
  if (collapsed === '~/') return '~'
  return collapsed.replace(/\/+$/, '')
}

export function shortHomePath(p: string): string {
  const norm = normalizeDirPath(p)
  if (!norm) return ''
  return norm.replace(/^\/(?:home|Users)\/[^/]+(?=\/|$)/, '~')
}

export function pathBaseName(p: string): string {
  const norm = normalizeDirPath(p)
  if (!norm || norm === '/' || norm === '~') return norm
  const idx = norm.lastIndexOf('/')
  return idx >= 0 ? norm.slice(idx + 1) : norm
}

export function middleEllipsisPath(p: string, maxLen = 48): string {
  const s = shortHomePath(p)
  if (s.length <= maxLen || maxLen < 8) return s
  const parts = s.split('/')
  if (parts.length >= 4) {
    // Keep leading root+first dir and trailing two segments when they fit.
    const head = parts[0] === '' ? '/' + parts[1] : parts[0] + '/' + parts[1]
    const tail = parts.slice(-2).join('/')
    const combined = `${head}/…/${tail}`
    if (combined.length <= maxLen) return combined
    const tailOne = parts[parts.length - 1]
    const shorter = `${head}/…/${tailOne}`
    if (shorter.length <= maxLen) return shorter
  }
  const keepStart = Math.max(4, Math.floor((maxLen - 1) * 0.42))
  const keepEnd = Math.max(4, maxLen - 1 - keepStart)
  return s.slice(0, keepStart) + '…' + s.slice(s.length - keepEnd)
}

// detectWorktreeFromPath recognizes confirmed worktree path conventions from a
// directory path alone (zero host calls).
//
// Confirmed conventions:
// - Claude Code: <repo>/.claude/worktrees/<name> (including subdirectories inside it)
//
// Unconfirmed conventions (e.g. herdr, Codex) are intentionally not guessed
// here; those are recognized from cached git / worktree queries instead.
export function detectWorktreeFromPath(cwd: string): WorktreePathMatch | null {
  const norm = normalizeDirPath(cwd)
  if (!norm) return null
  const segs = norm.split('/')
  for (let i = 1; i + 2 < segs.length; i++) {
    if (segs[i] !== '.claude' || segs[i + 1] !== 'worktrees') continue
    const repoName = segs[i - 1]
    const wtName = segs[i + 2]
    if (!repoName || repoName === '~' || repoName === '.' || repoName === '..' || repoName === '.claude') {
      continue
    }
    if (!wtName || wtName === '.' || wtName === '..') {
      continue
    }
    const mainPath = segs.slice(0, i).join('/') || '/'
    return {
      name: wtName,
      repoName,
      mainPath,
      source: 'claude_path',
    }
  }
  return null
}

// resolveAgentWorktreeBadge returns the second-line badge for an agent in the
// agent list. Priority: gateway-resolved serverWorktree > in-page cached lookup
// > known path convention (.claude/worktrees).
export function resolveAgentWorktreeBadge(
  cwd: string | undefined,
  cached?: CachedWorktreeState | null,
  serverWorktree?: AgentWorktreeLike | null,
): AgentWorktreeBadge | null {
  const srvPath = serverWorktree?.path?.trim() || ''
  if (srvPath) {
    const name = pathBaseName(srvPath) || serverWorktree?.branch?.trim() || ''
    if (name) {
      const mainPath = serverWorktree?.main?.trim() || ''
      const repoName = mainPath ? pathBaseName(mainPath) : ''
      const label = repoName ? `${name} · ${repoName}` : name
      const title = mainPath ? `${shortHomePath(srvPath)} · ${shortHomePath(mainPath)}` : shortHomePath(srvPath)
      return { label, title }
    }
  }
  if (cached) {
    if (!cached.worktree) return null
    const wtPath = cached.path || cwd || ''
    const name = pathBaseName(wtPath) || cached.branch || ''
    if (!name) return null
    const repoName = cached.mainPath ? pathBaseName(cached.mainPath) : ''
    const label = repoName ? `${name} · ${repoName}` : name
    const title = cached.mainPath ? `${shortHomePath(wtPath)} · ${shortHomePath(cached.mainPath)}` : shortHomePath(wtPath)
    return { label, title }
  }
  if (!cwd) return null
  const detected = detectWorktreeFromPath(cwd)
  if (!detected) return null
  return {
    label: `${detected.name} · ${detected.repoName}`,
    title: shortHomePath(cwd),
  }
}

// matchRunningAgentsToWorktrees maps each worktree path to the names of live
// agents currently running inside it, using longest-prefix matching so an agent
// running in <repo>/.claude/worktrees/<name> matches only the linked worktree
// and not the enclosing main repository.
export function matchRunningAgentsToWorktrees(
  worktrees: readonly GitWorktreeEntry[],
  agents: readonly RunningAgentRef[],
): Map<string, string[]> {
  const result = new Map<string, string[]>()
  // Keep prunable/bare entries in the longest-prefix index so an agent whose
  // cwd was inside a nested prunable worktree does not falsely match the
  // enclosing main checkout.
  const candidates = worktrees
    .filter((w) => !!w.path)
    .map((w) => ({ raw: w.path, norm: normalizeDirPath(w.path), skip: !!(w.prunable || w.bare) }))
    .filter((c) => !!c.norm)
    .sort((a, b) => b.norm.length - a.norm.length)

  if (candidates.length === 0 || agents.length === 0) return result

  for (const agent of agents) {
    const acwd = normalizeDirPath(agent.cwd)
    if (!acwd) continue
    const hit = candidates.find((c) => acwd === c.norm || (c.norm !== '/' && acwd.startsWith(c.norm + '/')))
    if (!hit || hit.skip) continue
    const name = agent.name.trim()
    if (!name) continue
    const list = result.get(hit.raw) ?? []
    if (!list.includes(name)) {
      list.push(name)
      result.set(hit.raw, list)
    }
  }
  return result
}

export function classifyWorktreeRow(
  entry: GitWorktreeEntry,
  runningAgents: readonly string[],
  maxPathLen = 48,
): WorktreeRowView {
  let titleKind: WorktreeRowView['titleKind']
  let fallbackName: string | undefined
  if (entry.bare) {
    titleKind = 'bare'
  } else if (entry.branch) {
    titleKind = 'branch'
  } else if (entry.detached) {
    titleKind = 'detached'
  } else {
    titleKind = 'fallback'
    fallbackName = entry.head || pathBaseName(entry.path) || entry.path
  }

  let badgeKind: WorktreeBadgeKind
  let selectable: boolean
  if (entry.prunable) {
    badgeKind = 'prunable'
    selectable = false
  } else if (entry.bare) {
    badgeKind = 'bare'
    selectable = false
  } else if (entry.locked) {
    badgeKind = runningAgents.length === 0 ? 'locked_orphan' : 'locked'
    selectable = true
  } else if (entry.main) {
    badgeKind = 'main'
    selectable = true
  } else {
    badgeKind = 'worktree'
    selectable = true
  }

  return {
    path: entry.path,
    displayPath: middleEllipsisPath(entry.path, maxPathLen),
    titleKind,
    branch: entry.branch || undefined,
    head: entry.head || undefined,
    fallbackName,
    badgeKind,
    lockReason: entry.lock_reason?.trim() || undefined,
    prunableReason: entry.prunable_reason?.trim() || undefined,
    runningAgents: [...runningAgents],
    selectable,
  }
}

// computeScopeDirs computes the set of directories to match for Resume tab's
// "This folder only" filter. When the folder belongs to a git repo with
// worktrees, all non-bare checkouts (main + linked worktrees) are included.
// When not a repo or when the lookup failed, falls back to the exact folder.
export function computeScopeDirs(dir: string, wtResult: GitWorktreesResponse | null | undefined): string[] {
  const trimmed = dir.trim()
  if (!trimmed) return []
  if (!wtResult || !wtResult.repo || !Array.isArray(wtResult.worktrees) || wtResult.worktrees.length === 0) {
    return [trimmed]
  }
  const seen = new Set<string>()
  const out: string[] = []
  const add = (p: string) => {
    const clean = p.trim()
    if (!clean || /[\x00-\x1f\x7f]/.test(clean)) return
    const norm = normalizeDirPath(clean)
    if (!norm || seen.has(norm)) return
    seen.add(norm)
    out.push(norm)
  }
  for (const wt of wtResult.worktrees) {
    if (wt.bare || !wt.path) continue
    add(wt.path)
    if (out.length >= 64) break
  }
  if (out.length === 0) return [trimmed]
  if (!wtResult.current_path) {
    add(trimmed)
  }
  return out
}

export type WorktreeErrorKind = 'nodir' | 'nogit' | 'oldgit' | 'norepo' | 'timeout' | 'bad_folder' | 'busy' | 'failed'

export function classifyWorktreeFailure(reason?: string, apiCode?: string): WorktreeErrorKind {
  if (reason === 'nodir' || reason === 'nogit' || reason === 'oldgit' || reason === 'norepo' || reason === 'timeout') {
    return reason
  }
  if (apiCode === 'bad_folder') return 'bad_folder'
  if (apiCode === 'ssh_channels_busy' || apiCode === 'busy') return 'busy'
  if (apiCode === 'aborted') return 'timeout'
  return 'failed'
}

export function formatInspectWorktreeTag(wt: {
  linked: boolean
  repo_name?: string
  branch?: string
  total?: number
}): { kind: 'named'; repo: string; branch: string } | { kind: 'fallback'; total: number } | null {
  if (!wt.linked) return null
  const repo = (wt.repo_name ?? '').trim()
  const branch = (wt.branch ?? '').trim()
  if (repo && branch) {
    return { kind: 'named', repo, branch }
  }
  return { kind: 'fallback', total: wt.total ?? 1 }
}

export function formatCardWorktreeMeta(git: {
  repo?: boolean
  worktree?: boolean
  worktree_main?: string
  worktree_count?: number
} | null | undefined): { show: true; mainPath: string; count: number } | { show: false } {
  if (!git?.repo || !git.worktree) return { show: false }
  return {
    show: true,
    mainPath: git.worktree_main ? shortHomePath(git.worktree_main) : '',
    count: git.worktree_count && git.worktree_count > 0 ? git.worktree_count : 0,
  }
}
