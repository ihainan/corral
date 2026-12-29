import type { GitLandedInfo } from '../api'
import { isFallbackDirAgentTitle, isTerseFollowUpText, sanitizeDisplaySnippet } from './displaySanitizer'
import type { MuxKind } from './sessionName'
import type { TitleSource } from './tmuxRow'

// Pure standalone Host -> Directory -> Session project tree policy module
// (zero runtime imports; `import type` only).
// Guarantees deterministic status-invariant ordering, child-Worker nesting
// with folded-parent approval badges, default collapse of long-idle/exited
// groups, and >100-row virtualized viewport windowing.

export const VIRTUAL_TREE_THRESHOLD = 100
export const LONG_IDLE_AGE_MS = 30 * 60 * 1000 // 30m

export type HostTreeFilter = 'all' | 'needs' | 'outcomes'

export interface HostTreeWorktreeInfo {
  isLinked: boolean
  branch?: string
  mainDir?: string
  label?: string
}

export interface TreeBgIndicator {
  kind: 'running' | 'stale'
  count: number
  note: string
}

export interface HostTreeAgentInput {
  key: string
  hostId: number
  hostName: string
  cwd?: string
  title: string
  titleSource?: TitleSource
  where?: string
  program?: string
  mux?: MuxKind
  sourceLabel?: string
  status: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  liveStatus?: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  lost?: boolean
  reconnecting?: boolean
  exited?: boolean
  exitAbnormal?: boolean
  failed?: string
  interrupted?: boolean
  parentKey?: string
  createdAt?: number
  since?: number
  current?: boolean
  inSplit?: boolean
  pinned?: number
  snoozedUntil?: number
  gitLanded?: GitLandedInfo
  isOutcomeUnread?: boolean
  bg?: 'running' | 'stale'
  cmdsCount?: number
  bgCmdCount?: number
  bgNote?: string
  worktreeInfo?: HostTreeWorktreeInfo
  now?: string
  waitKind?: string
}

export type HostTreeFlatNode =
  | {
      kind: 'host'
      id: string
      hostId: number
      hostName: string
      depth: 0
      collapsed: boolean
      needsCount: number
      outcomeCount: number
      runningCount: number
      totalCount: number
    }
  | {
      kind: 'dir'
      id: string
      hostId: number
      hostName: string
      dirPath: string
      dirLabel: string
      isLinkedWorktree: boolean
      worktreeBranch?: string
      worktreeMainDir?: string
      depth: 1
      collapsed: boolean
      needsCount: number
      outcomeCount: number
      runningCount: number
      totalCount: number
    }
  | {
      kind: 'session'
      id: string
      key: string
      hostId: number
      dirPath: string
      depth: 2 | 3
      isChild: boolean
      isLastChild: boolean
      parentKey?: string
      hasChildren: boolean
      childrenCollapsed: boolean
      foldedChildAskCount: number
      foldedChildRunningCount: number
      isHardAsk: boolean
      isOutcome: boolean
      isRunning: boolean
      bgIndicator: TreeBgIndicator | null
      isSnoozed: boolean
      canSnooze: boolean
      displayTitle: string
      inlineDetail: string
      tooltipText: string
      item: HostTreeAgentInput
    }
  | {
      kind: 'idle_group'
      id: string
      hostId: number
      dirPath: string
      depth: 2
      collapsed: boolean
      count: number
    }
  | {
      kind: 'child_idle_group'
      id: string
      parentKey: string
      hostId: number
      dirPath: string
      depth: 3
      collapsed: boolean
      count: number
      isLastChild: boolean
    }

export interface BuildHostTreeOptions {
  filter: HostTreeFilter
  query?: string
  nowMs: number
  totalHosts?: number
  collapsedHosts?: ReadonlySet<string>
  collapsedDirs?: ReadonlySet<string>
  collapsedParents?: ReadonlySet<string>
  expandedIdleGroups?: ReadonlySet<string>
  expandedChildIdleGroups?: ReadonlySet<string>
  longIdleAgeMs?: number
}

export interface HostTreeResult {
  nodes: HostTreeFlatNode[]
  singleHostMode: boolean
  counts: {
    all: number
    needs: number
    outcomes: number
  }
}

export interface VirtualTreeWindowInput {
  totalRows: number
  scrollTop: number
  viewportHeight: number
  rowHeight: number
  rowHeights?: readonly number[]
  overscan?: number
  threshold?: number
}

export interface VirtualTreeWindow {
  virtualized: boolean
  startIndex: number
  endIndex: number
  topSpacerPx: number
  bottomSpacerPx: number
  totalHeightPx: number
}

export function normalizeTreeDirPath(cwd?: string): string {
  const raw = (cwd ?? '').trim()
  if (!raw) return '~'
  const stripped = raw.replace(/\/+$/, '')
  return stripped || '/'
}

export function shortTreeDirLabel(dirPath: string): string {
  if (!dirPath || dirPath === '~' || dirPath === '/') return dirPath || '~'
  const parts = dirPath.split('/').filter(Boolean)
  if (parts.length <= 2) return dirPath
  return `${parts[parts.length - 2]}/${parts[parts.length - 1]}`
}

export function treeDirBaseName(dirPath: string): string {
  const norm = normalizeTreeDirPath(dirPath)
  if (!norm || norm === '~' || norm === '/') return norm || '~'
  const parts = norm.split('/').filter(Boolean)
  return parts[parts.length - 1] || norm
}

const TREE_SUB_BRAND_NOISE = new Set([
  'claude',
  'claude code',
  'antigravity',
  'antigravity cli',
  'agy',
  'codex',
  'openai codex',
  'opencode',
  'oc',
  'devin',
  'pi',
  'greeting',
])

const TREE_SUB_SHELL_NOISE = new Set([
  'bash',
  'zsh',
  'sh',
  'fish',
  'tmux',
  'herdr',
  'main',
  'default',
  'term',
  'terminal',
])

function conciseAgentKindName(program?: string): string {
  const s = (program ?? '').trim().toLowerCase()
  if (!s) return ''
  if (/^claude(?:[-_]|$)/.test(s)) return 'Claude Code'
  if (/^codex(?:[-_]|$)/.test(s)) return 'Codex'
  if (/^opencode(?:[-_]|$)/.test(s)) return 'OpenCode'
  if (/^(?:agy|antigravity)(?:[-_]|$)/.test(s)) return 'Antigravity'
  if (/^devin(?:[-_]|$)/.test(s)) return 'Devin'
  if (/^pi(?:[-_]|$)/.test(s)) return 'pi'
  return ''
}

export function extractCleanTaskFromWhere(
  where: string | undefined,
  dirPath: string,
  title: string,
  program?: string,
  hostName?: string,
): string {
  const raw = (where ?? '').trim()
  if (!raw) return ''
  const titleNorm = title.trim().toLowerCase()
  const progNorm = (program ?? '').trim().toLowerCase()
  const hostNorm = (hostName ?? '').trim().toLowerCase()
  const dirNorm = normalizeTreeDirPath(dirPath).toLowerCase()
  const dirBase = treeDirBaseName(dirPath).toLowerCase()
  const dirShort = shortTreeDirLabel(dirPath).trim().toLowerCase()

  const cleanSeg = (seg: string): string => {
    const trimmed = seg.trim()
    if (!trimmed) return ''
    if (/^(?:请先读取|先读取|请读取|读取|please\s+read|read)\s+(?:~\/|\/|\.\.?\/)/i.test(trimmed)) {
      return ''
    }
    const sanitized = sanitizeDisplaySnippet(trimmed)
    if (!sanitized) return ''
    if (/^(?:~\/|\/[\w.-]+\/)/.test(sanitized)) {
      return ''
    }
    const s = sanitized.replace(/\/+$/, '').toLowerCase()
    if (!s) return ''
    if (s === titleNorm) return ''
    if (progNorm && s === progNorm) return ''
    if (hostNorm && s === hostNorm) return ''
    if (TREE_SUB_BRAND_NOISE.has(s) || TREE_SUB_SHELL_NOISE.has(s)) return ''
    if (/^\d+$/.test(s)) return ''
    if (/^(?:term|pane|tab|ws|w|p)\d+$/i.test(s)) return ''
    if (dirNorm && dirNorm !== '~' && dirNorm !== '/' && (s === dirNorm || s === dirShort || (dirBase && s === dirBase))) {
      return ''
    }
    if (isTerseFollowUpText(sanitized)) return ''
    return sanitized
  }

  const parts = raw.includes(' · ') ? raw.split(' · ') : [raw]
  const kept: string[] = []
  for (const part of parts) {
    const cleaned = cleanSeg(part)
    if (cleaned && !kept.includes(cleaned)) kept.push(cleaned)
  }
  return kept.join(' · ')
}

export function formatTreeShortAgo(ts: number | undefined, nowMs: number): string {
  if (!ts || ts <= 0 || !Number.isFinite(ts)) return ''
  const ms = ts < 1e11 ? ts * 1000 : ts
  const diff = Math.max(0, nowMs - ms)
  if (diff < 60_000) return '1m'
  if (diff < 3_600_000) return `${Math.floor(diff / 60_000)}m`
  if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)}h`
  if (diff < 30 * 86_400_000) return `${Math.floor(diff / 86_400_000)}d`
  return `${Math.floor(diff / (30 * 86_400_000))}mo`
}

const GENERIC_PANE_TITLE_RX = /^(?:term|pane|tab|ws|w|p)\d+$/i

function resolveSessionDisplayTitle(
  item: HostTreeAgentInput,
  dirPath: string,
): { displayTitle: string; inlineDetail: string; tooltipText: string } {
  const rawTitle = item.title.trim()
  const titleNorm = rawTitle.toLowerCase()
  const dirNorm = normalizeTreeDirPath(dirPath).toLowerCase()
  const dirBase = treeDirBaseName(dirPath).toLowerCase()
  const dirShort = shortTreeDirLabel(dirPath).trim().toLowerCase()
  const cleanedWhere = extractCleanTaskFromWhere(item.where, dirPath, rawTitle, item.program, item.hostName)

  const isFallback = item.titleSource === 'fallback' || isFallbackDirAgentTitle(rawTitle)
  const isDirEchoOrGeneric =
    isFallback ||
    titleNorm === dirBase ||
    titleNorm === dirShort ||
    titleNorm === dirNorm ||
    TREE_SUB_BRAND_NOISE.has(titleNorm) ||
    TREE_SUB_SHELL_NOISE.has(titleNorm) ||
    GENERIC_PANE_TITLE_RX.test(titleNorm)

  // Explicit user/workspace/session/tmux_window titles NEVER get overwritten by
  // `where` just because multiple rows share a workspace name; duplicate
  // workspace names keep their displayTitle and disambiguate via inlineDetail.
  const shouldPromote = cleanedWhere.length > 0 && isDirEchoOrGeneric

  let displayTitle: string
  if (shouldPromote) {
    displayTitle = cleanedWhere
  } else if (isFallback && dirBase && dirBase !== '~' && dirBase !== '/') {
    const conciseKind = conciseAgentKindName(item.program)
    if (conciseKind) {
      displayTitle = conciseKind
    } else if (titleNorm.startsWith(`${dirBase} · `)) {
      displayTitle = rawTitle.slice(dirBase.length + 3).trim() || item.title
    } else {
      displayTitle = item.title
    }
  } else {
    displayTitle = item.title
  }

  let inlineDetail = ''
  if (!shouldPromote && cleanedWhere.length > 0) {
    const dtTrim = displayTitle.trim()
    let candidate = cleanedWhere
    if (dtTrim && candidate.toLowerCase().startsWith(dtTrim.toLowerCase())) {
      const rest = candidate.slice(dtTrim.length)
      const midAsciiWord = /[A-Za-z0-9]$/.test(dtTrim) && /^[A-Za-z0-9]/.test(rest)
      if (!midAsciiWord) {
        candidate = rest.replace(/^[\s·\-:：—–]+/, '').trim()
      }
    }
    if (candidate && candidate.toLowerCase() !== dtTrim.toLowerCase()) {
      inlineDetail = candidate
    }
  }

  const tipParts: string[] = []
  const addTip = (v: string) => {
    const s = v.trim()
    if (s && !tipParts.includes(s)) tipParts.push(s)
  }
  addTip(displayTitle)
  if (rawTitle && rawTitle !== displayTitle) addTip(rawTitle)
  if (cleanedWhere && cleanedWhere !== displayTitle) addTip(cleanedWhere)
  const bgInd = resolveTreeBgIndicator(item)
  if (bgInd?.note) addTip(bgInd.note)
  addTip(dirPath)
  return { displayTitle, inlineDetail, tooltipText: tipParts.join(' — ') }
}

function effectiveStatus(item: HostTreeAgentInput): HostTreeAgentInput['status'] {
  return item.liveStatus ?? item.status
}

function isTreeHardAsk(item: HostTreeAgentInput): boolean {
  if (item.lost) return false
  const st = effectiveStatus(item)
  return st === 'blocked' || !!item.exitAbnormal || !!(item.failed && item.failed.trim())
}

export function isTreeRunning(item: HostTreeAgentInput): boolean {
  if (item.lost || item.exited) return false
  return effectiveStatus(item) === 'working'
}

export function resolveTreeBgIndicator(item: HostTreeAgentInput): TreeBgIndicator | null {
  if (item.lost || item.exited || isTreeRunning(item)) return null
  const totalCount = Math.max(item.bgCmdCount ?? 0, item.cmdsCount ?? 0)
  if (item.bg === 'running' || (item.cmdsCount ?? 0) > 0 || (item.bg !== 'stale' && (item.bgCmdCount ?? 0) > 0)) {
    return {
      kind: 'running',
      count: Math.max(1, totalCount),
      note: (item.bgNote ?? '').trim(),
    }
  }
  if (item.bg === 'stale') {
    return {
      kind: 'stale',
      count: Math.max(1, totalCount),
      note: (item.bgNote ?? '').trim(),
    }
  }
  return null
}

function isTreeOutcome(item: HostTreeAgentInput): boolean {
  if (item.lost || item.exited || item.interrupted) return false
  if (isTreeHardAsk(item)) return false
  if (item.isOutcomeUnread !== undefined) return item.isOutcomeUnread
  return effectiveStatus(item) === 'done'
}

function isLongIdleOrExited(item: HostTreeAgentInput, nowMs: number, longIdleAgeMs: number): boolean {
  if (item.current || item.inSplit || item.pinned !== undefined) return false
  if (isTreeHardAsk(item) || isTreeOutcome(item) || isTreeRunning(item)) return false
  if (resolveTreeBgIndicator(item)?.kind === 'running') return false
  if (item.exited) return true
  const st = effectiveStatus(item)
  if (st === 'idle' && item.since && item.since > 0) {
    const sinceMs = item.since < 1e11 ? item.since * 1000 : item.since
    if (nowMs - sinceMs >= longIdleAgeMs) return true
  }
  return false
}

// Deterministic status-invariant comparator: NEVER sorts by `status` or `since`
// so `working <-> waiting <-> done` transitions never cause rows to jump!
function compareStableSessions(a: HostTreeAgentInput, b: HostTreeAgentInput): number {
  const ca = a.createdAt ?? 0
  const cb = b.createdAt ?? 0
  if (ca > 0 && cb > 0 && ca !== cb) return ca - cb
  const ta = a.title.toLowerCase()
  const tb = b.title.toLowerCase()
  if (ta !== tb) return ta.localeCompare(tb)
  return a.key.localeCompare(b.key)
}

function matchesSearchQuery(item: HostTreeAgentInput, q: string): boolean {
  if (!q) return true
  const hay = `${item.title} ${item.hostName} ${item.cwd ?? ''} ${item.where ?? ''} ${item.now ?? ''} ${item.mux ?? ''} ${item.sourceLabel ?? ''} ${item.program ?? ''}`.toLowerCase()
  return hay.includes(q)
}

export function buildHostProjectTree(
  items: readonly HostTreeAgentInput[],
  opts: BuildHostTreeOptions,
): HostTreeResult {
  const q = (opts.query ?? '').trim().toLowerCase()
  const searching = q.length > 0
  const longIdleAgeMs = opts.longIdleAgeMs ?? LONG_IDLE_AGE_MS
  const collapsedHosts = opts.collapsedHosts ?? new Set<string>()
  const collapsedDirs = opts.collapsedDirs ?? new Set<string>()
  const collapsedParents = opts.collapsedParents ?? new Set<string>()
  const expandedIdleGroups = opts.expandedIdleGroups ?? new Set<string>()
  const expandedChildIdleGroups = opts.expandedChildIdleGroups ?? new Set<string>()

  const byKey = new Map<string, HostTreeAgentInput>()
  for (const it of items) byKey.set(it.key, it)

  // Separate root parents from child Workers (nesting children under their
  // root parent so subagents always stay visually attached to their owner).
  const parents: HostTreeAgentInput[] = []
  const childrenByParent = new Map<string, HostTreeAgentInput[]>()

  for (const it of items) {
    if (it.parentKey && byKey.has(it.parentKey)) {
      let root = it.parentKey
      for (let depth = 0; depth < 8; depth++) {
        const p = byKey.get(root)
        if (!p || !p.parentKey || !byKey.has(p.parentKey) || p.parentKey === p.key) break
        root = p.parentKey
      }
      let list = childrenByParent.get(root)
      if (!list) {
        list = []
        childrenByParent.set(root, list)
      }
      list.push(it)
    } else {
      parents.push(it)
    }
  }

  for (const list of childrenByParent.values()) {
    list.sort(compareStableSessions)
  }

  // Filter counts computed over top-level parent rows (matching Focus Inbox semantics).
  let totalParents = 0
  let needsParents = 0
  let outcomeParents = 0

  interface ParentMeta {
    item: HostTreeAgentInput
    children: HostTreeAgentInput[]
    selfAsk: boolean
    childAskCount: number
    childRunningCount: number
    effectiveNeeds: boolean
    effectiveOutcome: boolean
    effectiveRunning: boolean
  }

  const eligibleParents: ParentMeta[] = []
  for (const p of parents) {
    const kids = childrenByParent.get(p.key) ?? []
    const selfAsk = isTreeHardAsk(p)
    let childAskCount = 0
    let childRunningCount = 0
    for (const k of kids) {
      if (isTreeHardAsk(k)) childAskCount++
      else if (isTreeRunning(k)) childRunningCount++
    }
    const effectiveNeeds = selfAsk || childAskCount > 0
    const effectiveOutcome = !effectiveNeeds && isTreeOutcome(p)
    const effectiveRunning = !effectiveNeeds && (isTreeRunning(p) || childRunningCount > 0)

    totalParents++
    if (effectiveNeeds) needsParents++
    if (effectiveOutcome) outcomeParents++

    if (opts.filter === 'needs' && !effectiveNeeds) continue
    if (opts.filter === 'outcomes' && !effectiveOutcome) continue

    if (searching) {
      const parentHit = matchesSearchQuery(p, q)
      const matchingKids = kids.filter((k) => matchesSearchQuery(k, q))
      if (!parentHit && matchingKids.length === 0) continue
      eligibleParents.push({
        item: p,
        children: parentHit ? kids : matchingKids,
        selfAsk,
        childAskCount,
        childRunningCount,
        effectiveNeeds,
        effectiveOutcome,
        effectiveRunning,
      })
      continue
    }

    eligibleParents.push({
      item: p,
      children: kids,
      selfAsk,
      childAskCount,
      childRunningCount,
      effectiveNeeds,
      effectiveOutcome,
      effectiveRunning,
    })
  }

  // Group into Host -> Directory -> Sessions (stable deterministic order).
  interface DirBucket {
    dirPath: string
    dirLabel: string
    isLinkedWorktree: boolean
    worktreeBranch?: string
    worktreeMainDir?: string
    active: ParentMeta[]
    idle: ParentMeta[]
    needsCount: number
    outcomeCount: number
    runningCount: number
    totalCount: number
  }
  interface HostBucket {
    hostId: number
    hostName: string
    dirs: Map<string, DirBucket>
    needsCount: number
    outcomeCount: number
    runningCount: number
    totalCount: number
  }

  const hostMap = new Map<string, HostBucket>()
  for (const pm of eligibleParents) {
    const hKey = `${pm.item.hostId}`
    let hb = hostMap.get(hKey)
    if (!hb) {
      hb = {
        hostId: pm.item.hostId,
        hostName: pm.item.hostName || `Host #${pm.item.hostId}`,
        dirs: new Map(),
        needsCount: 0,
        outcomeCount: 0,
        runningCount: 0,
        totalCount: 0,
      }
      hostMap.set(hKey, hb)
    }
    const dirPath = normalizeTreeDirPath(pm.item.cwd)
    let db = hb.dirs.get(dirPath)
    if (!db) {
      db = {
        dirPath,
        dirLabel: treeDirBaseName(dirPath),
        isLinkedWorktree: false,
        active: [],
        idle: [],
        needsCount: 0,
        outcomeCount: 0,
        runningCount: 0,
        totalCount: 0,
      }
      hb.dirs.set(dirPath, db)
    }

    const noteWorktree = (wt?: HostTreeWorktreeInfo) => {
      if (!wt?.isLinked) return
      db.isLinkedWorktree = true
      const br = wt.branch?.trim()
      if (br && !db.worktreeBranch) db.worktreeBranch = br
      const md = wt.mainDir?.trim()
      if (md && !db.worktreeMainDir) db.worktreeMainDir = normalizeTreeDirPath(md)
    }
    noteWorktree(pm.item.worktreeInfo)
    for (const c of pm.children) noteWorktree(c.worktreeInfo)

    const rowTotal = 1 + pm.children.length
    hb.totalCount += rowTotal
    db.totalCount += rowTotal
    if (pm.effectiveNeeds) {
      hb.needsCount++
      db.needsCount++
    }
    if (pm.effectiveOutcome) {
      hb.outcomeCount++
      db.outcomeCount++
    }
    if (pm.effectiveRunning) {
      hb.runningCount++
      db.runningCount++
    }

    const foldToIdle =
      opts.filter === 'all' &&
      !searching &&
      pm.children.every((c) => isLongIdleOrExited(c, opts.nowMs, longIdleAgeMs)) &&
      isLongIdleOrExited(pm.item, opts.nowMs, longIdleAgeMs)
    if (foldToIdle) {
      db.idle.push(pm)
    } else {
      db.active.push(pm)
    }
  }

  // Stable host ordering: hostName asc, tie-break hostId asc.
  const sortedHosts = [...hostMap.values()].sort((a, b) => {
    const na = a.hostName.toLowerCase()
    const nb = b.hostName.toLowerCase()
    if (na !== nb) return na.localeCompare(nb)
    return a.hostId - b.hostId
  })

  // Basename-first directory labels within each host, falling back to
  // parent/base only when >= 2 directories on the same host collide.
  for (const hb of sortedHosts) {
    const baseCounts = new Map<string, number>()
    for (const db of hb.dirs.values()) {
      const b = treeDirBaseName(db.dirPath).toLowerCase()
      baseCounts.set(b, (baseCounts.get(b) ?? 0) + 1)
    }
    for (const db of hb.dirs.values()) {
      const base = treeDirBaseName(db.dirPath)
      db.dirLabel = (baseCounts.get(base.toLowerCase()) ?? 0) > 1 ? shortTreeDirLabel(db.dirPath) : base
    }
  }

  const effectiveHostCount = Math.max(sortedHosts.length, opts.totalHosts ?? 0)
  const singleHostMode = effectiveHostCount <= 1

  const nodes: HostTreeFlatNode[] = []
  const pushParent = (
    pm: ParentMeta,
    dirPath: string,
  ) => {
    const hasChildren = pm.children.length > 0
    const childrenCollapsed = hasChildren && !searching && collapsedParents.has(pm.item.key)
    const isSnoozed = !pm.effectiveNeeds && (pm.item.snoozedUntil ?? 0) > opts.nowMs
    const canSnooze = !pm.effectiveNeeds && isTreeRunning(pm.item)
    const { displayTitle, inlineDetail, tooltipText } = resolveSessionDisplayTitle(pm.item, dirPath)
    const parentBgIndicator = pm.effectiveRunning ? null : resolveTreeBgIndicator(pm.item)
    nodes.push({
      kind: 'session',
      id: `sess:${pm.item.key}`,
      key: pm.item.key,
      hostId: pm.item.hostId,
      dirPath,
      depth: 2,
      isChild: false,
      isLastChild: false,
      hasChildren,
      childrenCollapsed,
      foldedChildAskCount: childrenCollapsed ? pm.childAskCount : 0,
      foldedChildRunningCount: childrenCollapsed ? pm.childRunningCount : 0,
      isHardAsk: pm.effectiveNeeds,
      isOutcome: pm.effectiveOutcome,
      isRunning: pm.effectiveRunning,
      bgIndicator: parentBgIndicator,
      isSnoozed,
      canSnooze,
      displayTitle,
      inlineDetail,
      tooltipText,
      item: pm.item,
    })
    if (hasChildren && !childrenCollapsed) {
      const pushChildNode = (child: HostTreeAgentInput, isLastChild: boolean) => {
        const cAsk = isTreeHardAsk(child)
        const cRun = !cAsk && isTreeRunning(child)
        const cOut = !cAsk && isTreeOutcome(child)
        const cBg = !cAsk && !cRun ? resolveTreeBgIndicator(child) : null
        const childResolved = resolveSessionDisplayTitle(child, dirPath)
        nodes.push({
          kind: 'session',
          id: `sess:${child.key}`,
          key: child.key,
          hostId: child.hostId,
          dirPath,
          depth: 3,
          isChild: true,
          isLastChild,
          parentKey: pm.item.key,
          hasChildren: false,
          childrenCollapsed: false,
          foldedChildAskCount: 0,
          foldedChildRunningCount: 0,
          isHardAsk: cAsk,
          isOutcome: cOut,
          isRunning: cRun,
          bgIndicator: cBg,
          isSnoozed: false,
          canSnooze: false,
          displayTitle: childResolved.displayTitle,
          inlineDetail: childResolved.inlineDetail,
          tooltipText: childResolved.tooltipText,
          item: child,
        })
      }

      const activeChildren: HostTreeAgentInput[] = []
      const idleChildren: HostTreeAgentInput[] = []
      if (!searching) {
        for (const child of pm.children) {
          const cAsk = isTreeHardAsk(child)
          const cRun = isTreeRunning(child)
          const cOut = isTreeOutcome(child)
          const cBg = resolveTreeBgIndicator(child)
          if (cAsk || cRun || cOut || cBg?.kind === 'running' || child.current || child.inSplit) {
            activeChildren.push(child)
          } else {
            idleChildren.push(child)
          }
        }
      }

      if (!searching && idleChildren.length >= 2) {
        const childIdleGroupId = `child-idle:${pm.item.key}`
        const childIdleCollapsed = !expandedChildIdleGroups.has(childIdleGroupId)
        for (const child of activeChildren) {
          pushChildNode(child, false)
        }
        nodes.push({
          kind: 'child_idle_group',
          id: childIdleGroupId,
          parentKey: pm.item.key,
          hostId: pm.item.hostId,
          dirPath,
          depth: 3,
          collapsed: childIdleCollapsed,
          count: idleChildren.length,
          isLastChild: childIdleCollapsed,
        })
        if (!childIdleCollapsed) {
          idleChildren.forEach((child, idx) => {
            pushChildNode(child, idx === idleChildren.length - 1)
          })
        }
      } else {
        pm.children.forEach((child, idx) => {
          pushChildNode(child, idx === pm.children.length - 1)
        })
      }
    }
  }

  for (const hb of sortedHosts) {
    if (!singleHostMode) {
      const hostNodeId = `host:${hb.hostId}`
      const hostCollapsed = !searching && collapsedHosts.has(hostNodeId)
      nodes.push({
        kind: 'host',
        id: hostNodeId,
        hostId: hb.hostId,
        hostName: hb.hostName,
        depth: 0,
        collapsed: hostCollapsed,
        needsCount: hb.needsCount,
        outcomeCount: hb.outcomeCount,
        runningCount: hb.runningCount,
        totalCount: hb.totalCount,
      })
      if (hostCollapsed) continue
    }

    const dirSortKey = (db: DirBucket): { anchor: string; rank: number } => {
      if (db.isLinkedWorktree && db.worktreeMainDir && db.worktreeMainDir !== db.dirPath && hb.dirs.has(db.worktreeMainDir)) {
        return { anchor: db.worktreeMainDir, rank: 1 }
      }
      return { anchor: db.dirPath, rank: 0 }
    }

    const sortedDirs = [...hb.dirs.values()].sort((a, b) => {
      const ka = dirSortKey(a)
      const kb = dirSortKey(b)
      const aa = ka.anchor.toLowerCase()
      const ab = kb.anchor.toLowerCase()
      if (aa !== ab) return aa.localeCompare(ab)
      if (ka.anchor !== kb.anchor) return ka.anchor.localeCompare(kb.anchor)
      if (ka.rank !== kb.rank) return ka.rank - kb.rank
      const da = a.dirPath.toLowerCase()
      const db = b.dirPath.toLowerCase()
      if (da !== db) return da.localeCompare(db)
      return a.dirPath.localeCompare(b.dirPath)
    })

    for (const db of sortedDirs) {
      const dirNodeId = `dir:${hb.hostId}:${db.dirPath}`
      const dirCollapsed = !searching && collapsedDirs.has(dirNodeId)
      nodes.push({
        kind: 'dir',
        id: dirNodeId,
        hostId: hb.hostId,
        hostName: hb.hostName,
        dirPath: db.dirPath,
        dirLabel: db.dirLabel,
        isLinkedWorktree: db.isLinkedWorktree,
        worktreeBranch: db.worktreeBranch,
        worktreeMainDir: db.worktreeMainDir,
        depth: 1,
        collapsed: dirCollapsed,
        needsCount: db.needsCount,
        outcomeCount: db.outcomeCount,
        runningCount: db.runningCount,
        totalCount: db.totalCount,
      })
      if (dirCollapsed) continue

      db.active.sort((a, b) => compareStableSessions(a.item, b.item))
      for (const pm of db.active) {
        pushParent(pm, db.dirPath)
      }

      if (db.idle.length > 0) {
        db.idle.sort((a, b) => compareStableSessions(a.item, b.item))
        const idleGroupId = `idle:${hb.hostId}:${db.dirPath}`
        const idleCollapsed = !expandedIdleGroups.has(idleGroupId)
        nodes.push({
          kind: 'idle_group',
          id: idleGroupId,
          hostId: hb.hostId,
          dirPath: db.dirPath,
          depth: 2,
          collapsed: idleCollapsed,
          count: db.idle.length,
        })
        if (!idleCollapsed) {
          for (const pm of db.idle) {
            pushParent(pm, db.dirPath)
          }
        }
      }
    }
  }

  return {
    nodes,
    singleHostMode,
    counts: {
      all: totalParents,
      needs: needsParents,
      outcomes: outcomeParents,
    },
  }
}

export function computeVirtualTreeWindow(input: VirtualTreeWindowInput): VirtualTreeWindow {
  const totalRows = Math.max(0, Math.floor(input.totalRows))
  const rowHeight = Math.max(1, input.rowHeight)
  const threshold = input.threshold ?? VIRTUAL_TREE_THRESHOLD
  const heights = input.rowHeights && input.rowHeights.length === totalRows ? input.rowHeights : null

  if (!heights) {
    const totalHeightPx = totalRows * rowHeight
    if (totalRows <= threshold) {
      return {
        virtualized: false,
        startIndex: 0,
        endIndex: totalRows,
        topSpacerPx: 0,
        bottomSpacerPx: 0,
        totalHeightPx,
      }
    }

    const overscan = Math.max(0, input.overscan ?? 8)
    const scrollTop = Math.max(0, input.scrollTop)
    const viewportHeight = Math.max(rowHeight, input.viewportHeight)
    const firstVisible = Math.floor(scrollTop / rowHeight)
    const visibleCount = Math.ceil(viewportHeight / rowHeight)
    const startIndex = Math.max(0, Math.min(totalRows, firstVisible - overscan))
    const endIndex = Math.max(startIndex, Math.min(totalRows, firstVisible + visibleCount + overscan))

    return {
      virtualized: true,
      startIndex,
      endIndex,
      topSpacerPx: startIndex * rowHeight,
      bottomSpacerPx: Math.max(0, (totalRows - endIndex) * rowHeight),
      totalHeightPx,
    }
  }

  const offsets = new Array<number>(totalRows + 1)
  offsets[0] = 0
  for (let i = 0; i < totalRows; i++) {
    offsets[i + 1] = offsets[i] + Math.max(1, heights[i])
  }
  const totalHeightPx = offsets[totalRows]
  if (totalRows <= threshold) {
    return {
      virtualized: false,
      startIndex: 0,
      endIndex: totalRows,
      topSpacerPx: 0,
      bottomSpacerPx: 0,
      totalHeightPx,
    }
  }

  const overscan = Math.max(0, input.overscan ?? 8)
  const scrollTop = Math.max(0, input.scrollTop)
  const viewportHeight = Math.max(rowHeight, input.viewportHeight)
  const viewBottom = scrollTop + viewportHeight

  let lo = 0
  let hi = totalRows
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (offsets[mid + 1] <= scrollTop) lo = mid + 1
    else hi = mid
  }
  const firstVisible = lo

  lo = firstVisible
  hi = totalRows
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (offsets[mid] < viewBottom) lo = mid + 1
    else hi = mid
  }
  const lastVisibleExclusive = lo

  const startIndex = Math.max(0, firstVisible - overscan)
  const endIndex = Math.min(totalRows, lastVisibleExclusive + overscan)

  return {
    virtualized: true,
    startIndex,
    endIndex,
    topSpacerPx: offsets[startIndex],
    bottomSpacerPx: Math.max(0, totalHeightPx - offsets[endIndex]),
    totalHeightPx,
  }
}
