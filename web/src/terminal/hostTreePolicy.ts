import type { GitLandedInfo } from '../api'
import { isFallbackDirAgentTitle, isTerseFollowUpText, sanitizeDisplaySnippet } from './displaySanitizer'
import type { MuxKind } from './sessionName'
import type { TitleSource } from './tmuxRow'

// Pure standalone Host -> Directory -> Session project tree policy module
// (zero external runtime imports besides ./displaySanitizer; `import type` only).
// Guarantees deterministic total-order sorting (`recent` / `name`), Worktree
// family grouping, A2 dormant project drawer, 8-row active preview cap with
// protected items, interactive Order Latch anti-jump locking, and >100-row
// virtualized viewport windowing.

export const VIRTUAL_TREE_THRESHOLD = 100
export const LONG_IDLE_AGE_MS = 6 * 60 * 60 * 1000 // 6h
export const DORMANT_PROJECT_AGE_MS = 3 * 24 * 60 * 60 * 1000 // 72h (3 days)
export const ACTIVE_DIR_PREVIEW_LIMIT = 8

export type HostTreeFilter = 'all' | 'needs' | 'outcomes'
export type HostTreeSortMode = 'recent' | 'name'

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

export interface HostTreeOrderLatch {
  parentBucketByKey: ReadonlyMap<string, 'active' | 'idle'>
  childBucketByKey: ReadonlyMap<string, 'active' | 'idle'>
  activeFamilyOrderByHost: ReadonlyMap<number, readonly string[]>
  dormantFamilyOrderByHost: ReadonlyMap<number, readonly string[]>
  dirOrderByFamily: ReadonlyMap<string, readonly string[]>
  activeSessionOrderByDir: ReadonlyMap<string, readonly string[]>
  idleSessionOrderByDir: ReadonlyMap<string, readonly string[]>
  activeChildOrderByParent: ReadonlyMap<string, readonly string[]>
  idleChildOrderByParent: ReadonlyMap<string, readonly string[]>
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
      isDormant: boolean
      depth: 1
      collapsed: boolean
      needsCount: number
      outcomeCount: number
      runningCount: number
      totalCount: number
    }
  | {
      kind: 'dormant_group'
      id: string
      hostId: number
      depth: 1
      collapsed: boolean
      dirCount: number
      sessionCount: number
    }
  | {
      kind: 'more_sessions'
      id: string
      hostId: number
      dirPath: string
      depth: 2
      expanded: boolean
      hiddenCount: number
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
  sortMode?: HostTreeSortMode
  query?: string
  nowMs: number
  totalHosts?: number
  collapsedHosts?: ReadonlySet<string>
  collapsedDirs?: ReadonlySet<string>
  dirExpandOverrides?: ReadonlyMap<string, boolean>
  expandedDormantHosts?: ReadonlySet<string>
  collapsedDormantHosts?: ReadonlySet<string>
  expandedMoreDirs?: ReadonlySet<string>
  activeDirPreviewLimit?: number
  collapsedParents?: ReadonlySet<string>
  expandedIdleGroups?: ReadonlySet<string>
  expandedChildIdleGroups?: ReadonlySet<string>
  longIdleAgeMs?: number
  dormantProjectAgeMs?: number
  orderLatch?: HostTreeOrderLatch | null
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

export function validTimestampMs(ts: number | undefined, nowMs: number): number {
  if (!ts || !Number.isFinite(ts) || ts <= 0) return 0
  const ms = ts < 1e11 ? ts * 1000 : ts
  if (ms > nowMs + 86_400_000) return 0
  return ms
}

export function itemActivityAt(
  item: Pick<HostTreeAgentInput, 'since' | 'createdAt'>,
  nowMs: number,
): number {
  return validTimestampMs(item.since, nowMs) || validTimestampMs(item.createdAt, nowMs) || 0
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
  if (st === 'idle') {
    const sinceMs = validTimestampMs(item.since, nowMs)
    if (sinceMs > 0 && nowMs - sinceMs >= longIdleAgeMs) return true
  }
  return false
}

function isUrgentChild(child: HostTreeAgentInput): boolean {
  return Boolean(child.current || child.inSplit || child.pinned !== undefined || isTreeHardAsk(child))
}

function isChildActive(child: HostTreeAgentInput): boolean {
  if (isUrgentChild(child)) return true
  if (isTreeRunning(child) || isTreeOutcome(child)) return true
  return resolveTreeBgIndicator(child)?.kind === 'running'
}

function comparePinned(a: HostTreeAgentInput, b: HostTreeAgentInput): number {
  const aPin = a.pinned !== undefined
  const bPin = b.pinned !== undefined
  if (aPin !== bPin) return aPin ? -1 : 1
  if (aPin && bPin && a.pinned! !== b.pinned!) return a.pinned! - b.pinned!
  return 0
}

export function compareCodeUnit(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}

function compareKeyStrict(a: string, b: string): number {
  const c = a.localeCompare(b)
  return c !== 0 ? c : compareCodeUnit(a, b)
}

export function compareVisibleName(a: string, b: string): number {
  const ci = a.toLowerCase().localeCompare(b.toLowerCase())
  if (ci !== 0) return ci
  const cs = a.localeCompare(b)
  if (cs !== 0) return cs
  return compareCodeUnit(a, b)
}

function applyLatchedOrder<T>(
  items: readonly T[],
  getKey: (x: T) => string,
  latchedKeys: readonly string[] | undefined,
  naturalCompare: (a: T, b: T) => number,
): T[] {
  if (!latchedKeys || latchedKeys.length === 0) {
    return [...items].sort(naturalCompare)
  }
  const rank = new Map<string, number>()
  latchedKeys.forEach((k, idx) => rank.set(k, idx))
  const kept: T[] = []
  const added: T[] = []
  for (const it of items) {
    if (rank.has(getKey(it))) kept.push(it)
    else added.push(it)
  }
  kept.sort((a, b) => rank.get(getKey(a))! - rank.get(getKey(b))!)
  added.sort(naturalCompare)
  return [...kept, ...added]
}

function matchesSearchQuery(item: HostTreeAgentInput, q: string): boolean {
  if (!q) return true
  const hay = `${item.title} ${item.hostName} ${item.cwd ?? ''} ${item.where ?? ''} ${item.now ?? ''} ${item.mux ?? ''} ${item.sourceLabel ?? ''} ${item.program ?? ''}`.toLowerCase()
  return hay.includes(q)
}

interface ParentMeta {
  item: HostTreeAgentInput
  children: HostTreeAgentInput[]
  selfAsk: boolean
  childAskCount: number
  childRunningCount: number
  effectiveNeeds: boolean
  effectiveOutcome: boolean
  effectiveRunning: boolean
  activityAt: number
  createdAtMs: number
  resolvedTitle: string
  resolvedInlineDetail: string
  resolvedTooltip: string
}

interface DirBucket {
  dirPath: string
  dirLabel: string
  isLinkedWorktree: boolean
  worktreeBranch?: string
  worktreeMainDir?: string
  active: ParentMeta[]
  idle: ParentMeta[]
  isDormant: boolean
  activeActivityAt: number
  allActivityAt: number
  needsCount: number
  outcomeCount: number
  runningCount: number
  totalCount: number
}

interface DirFamily {
  anchorPath: string
  dirs: DirBucket[]
  hasActive: boolean
  hasUrgentActive: boolean
  visibleLabel: string
  activeActivityAt: number
  allActivityAt: number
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

function isUrgentParent(pm: ParentMeta): boolean {
  return Boolean(
    pm.item.current ||
      pm.item.inSplit ||
      pm.item.pinned !== undefined ||
      pm.effectiveNeeds ||
      pm.children.some((c) => c.current || c.inSplit || c.pinned !== undefined || isTreeHardAsk(c)),
  )
}

interface InternalTreeBuild {
  result: HostTreeResult
  latch: HostTreeOrderLatch
}

function buildHostProjectTreeInternal(
  items: readonly HostTreeAgentInput[],
  opts: BuildHostTreeOptions,
  ignoreCollapse = false,
): InternalTreeBuild {
  const q = (opts.query ?? '').trim().toLowerCase()
  const searching = q.length > 0
  const discoveryMode = searching || opts.filter !== 'all'
  const sortMode: HostTreeSortMode = opts.sortMode ?? 'recent'
  const longIdleAgeMs = opts.longIdleAgeMs ?? LONG_IDLE_AGE_MS
  const previewLimit = Math.max(1, opts.activeDirPreviewLimit ?? ACTIVE_DIR_PREVIEW_LIMIT)
  const collapsedHosts = opts.collapsedHosts ?? new Set<string>()
  const collapsedDirs = opts.collapsedDirs ?? new Set<string>()
  const dirExpandOverrides = opts.dirExpandOverrides
  const expandedDormantHosts = opts.expandedDormantHosts ?? new Set<string>()
  const collapsedDormantHosts = opts.collapsedDormantHosts ?? new Set<string>()
  const expandedMoreDirs = opts.expandedMoreDirs ?? new Set<string>()
  const collapsedParents = opts.collapsedParents ?? new Set<string>()
  const expandedIdleGroups = opts.expandedIdleGroups ?? new Set<string>()
  const expandedChildIdleGroups = opts.expandedChildIdleGroups ?? new Set<string>()
  const latch = !discoveryMode && sortMode === 'recent' ? opts.orderLatch ?? null : null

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

  // Filter counts computed over top-level parent rows (matching Focus Inbox semantics).
  let totalParents = 0
  let needsParents = 0
  let outcomeParents = 0

  const eligibleParents: ParentMeta[] = []
  for (const p of parents) {
    const rawKids = childrenByParent.get(p.key) ?? []
    const selfAsk = isTreeHardAsk(p)
    let childAskCount = 0
    let childRunningCount = 0
    for (const k of rawKids) {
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

    let keptKids = rawKids
    if (searching) {
      const parentHit = matchesSearchQuery(p, q)
      const matchingKids = rawKids.filter((k) => matchesSearchQuery(k, q))
      if (!parentHit && matchingKids.length === 0) continue
      keptKids = parentHit ? rawKids : matchingKids
    }

    const dirPath = normalizeTreeDirPath(p.cwd)
    const resolved = resolveSessionDisplayTitle(p, dirPath)
    let actAt = itemActivityAt(p, opts.nowMs)
    for (const c of keptKids) {
      const ct = itemActivityAt(c, opts.nowMs)
      if (ct > actAt) actAt = ct
    }

    eligibleParents.push({
      item: p,
      children: keptKids,
      selfAsk,
      childAskCount,
      childRunningCount,
      effectiveNeeds,
      effectiveOutcome,
      effectiveRunning,
      activityAt: actAt,
      createdAtMs: validTimestampMs(p.createdAt, opts.nowMs),
      resolvedTitle: resolved.displayTitle,
      resolvedInlineDetail: resolved.inlineDetail,
      resolvedTooltip: resolved.tooltipText,
    })
  }

  // Latch snapshot builders (always populated from the rendered ordering).
  const nextParentBucketByKey = new Map<string, 'active' | 'idle'>()
  const nextChildBucketByKey = new Map<string, 'active' | 'idle'>()
  const nextActiveFamilyOrderByHost = new Map<number, string[]>()
  const nextDormantFamilyOrderByHost = new Map<number, string[]>()
  const nextDirOrderByFamily = new Map<string, string[]>()
  const nextActiveSessionOrderByDir = new Map<string, string[]>()
  const nextIdleSessionOrderByDir = new Map<string, string[]>()
  const nextActiveChildOrderByParent = new Map<string, string[]>()
  const nextIdleChildOrderByParent = new Map<string, string[]>()

  // Group into Host -> Directory -> Sessions.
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
        isDormant: false,
        activeActivityAt: 0,
        allActivityAt: 0,
        needsCount: 0,
        outcomeCount: 0,
        runningCount: 0,
        totalCount: 0,
      }
      hb.dirs.set(dirPath, db)
    }

    // Only stamp worktree metadata from parent items owned by this directory
    // (never from child workers which may live in another worktree cwd).
    const wt = pm.item.worktreeInfo
    if (wt?.isLinked) {
      db.isLinkedWorktree = true
      const br = wt.branch?.trim()
      if (br && !db.worktreeBranch) db.worktreeBranch = br
      const md = wt.mainDir?.trim()
      if (md && !db.worktreeMainDir) db.worktreeMainDir = normalizeTreeDirPath(md)
    }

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

    const isPhysicallyIdle =
      pm.children.every((c) => isLongIdleOrExited(c, opts.nowMs, longIdleAgeMs)) &&
      isLongIdleOrExited(pm.item, opts.nowMs, longIdleAgeMs)

    let bucket: 'active' | 'idle' = isPhysicallyIdle ? 'idle' : 'active'
    if (latch && latch.parentBucketByKey.has(pm.item.key)) {
      const frozen = latch.parentBucketByKey.get(pm.item.key)!
      if (frozen === 'idle' && isUrgentParent(pm)) {
        bucket = 'active'
      } else {
        bucket = frozen
      }
    }

    nextParentBucketByKey.set(pm.item.key, bucket)
    if (bucket === 'idle') {
      db.idle.push(pm)
    } else {
      db.active.push(pm)
      if (pm.activityAt > db.activeActivityAt) db.activeActivityAt = pm.activityAt
    }
    if (pm.activityAt > db.allActivityAt) db.allActivityAt = pm.activityAt
  }

  // Stable host ordering: hostName asc, tie-break hostId asc.
  const sortedHosts = [...hostMap.values()].sort((a, b) => {
    const cmp = compareVisibleName(a.hostName, b.hostName)
    if (cmp !== 0) return cmp
    return a.hostId - b.hostId
  })

  // Basename-first directory labels within each host, falling back to
  // parent/base only when >= 2 directories on the same host collide.
  const dormantProjectAgeMs = opts.dormantProjectAgeMs ?? DORMANT_PROJECT_AGE_MS
  for (const hb of sortedHosts) {
    const baseCounts = new Map<string, number>()
    for (const db of hb.dirs.values()) {
      const hasOnlyIdle = db.active.length === 0 && db.idle.length > 0
      db.isDormant = hasOnlyIdle && (db.allActivityAt <= 0 || opts.nowMs - db.allActivityAt >= dormantProjectAgeMs)
      if (!db.isDormant && hasOnlyIdle) {
        let bestIdx = 0
        for (let i = 1; i < db.idle.length; i++) {
          const a = db.idle[i], b = db.idle[bestIdx]
          const aEx = !!a.item.exited, bEx = !!b.item.exited
          if (aEx !== bEx ? !aEx : a.activityAt !== b.activityAt ? a.activityAt > b.activityAt : a.createdAtMs !== b.createdAtMs ? a.createdAtMs > b.createdAtMs : compareKeyStrict(a.item.key, b.item.key) < 0) {
            bestIdx = i
          }
        }
        const [promoted] = db.idle.splice(bestIdx, 1)
        db.active.push(promoted)
        if (promoted.activityAt > db.activeActivityAt) db.activeActivityAt = promoted.activityAt
        if (!(latch && latch.parentBucketByKey.get(promoted.item.key) === 'idle')) {
          nextParentBucketByKey.set(promoted.item.key, 'active')
        }
      }
      const b = treeDirBaseName(db.dirPath).toLowerCase()
      baseCounts.set(b, (baseCounts.get(b) ?? 0) + 1)
    }
    for (const db of hb.dirs.values()) {
      const base = treeDirBaseName(db.dirPath)
      db.dirLabel = (baseCounts.get(base.toLowerCase()) ?? 0) > 1 ? shortTreeDirLabel(db.dirPath) : base
    }
  }

  const compareActiveParents = (a: ParentMeta, b: ParentMeta): number => {
    const pinCmp = comparePinned(a.item, b.item)
    if (pinCmp !== 0) return pinCmp
    if (sortMode === 'name') {
      const nameCmp = compareVisibleName(a.resolvedTitle, b.resolvedTitle)
      if (nameCmp !== 0) return nameCmp
      return compareKeyStrict(a.item.key, b.item.key)
    }
    if (b.activityAt !== a.activityAt) return b.activityAt - a.activityAt
    if (b.createdAtMs !== a.createdAtMs) return b.createdAtMs - a.createdAtMs
    return compareKeyStrict(a.item.key, b.item.key)
  }

  const compareIdleParents = (a: ParentMeta, b: ParentMeta): number => {
    if (b.activityAt !== a.activityAt) return b.activityAt - a.activityAt
    if (b.createdAtMs !== a.createdAtMs) return b.createdAtMs - a.createdAtMs
    return compareKeyStrict(a.item.key, b.item.key)
  }

  const makeCompareActiveChildren = (dirPath: string) => {
    const titleCache = new Map<string, string>()
    const titleOf = (c: HostTreeAgentInput): string => {
      let t = titleCache.get(c.key)
      if (t === undefined) {
        t = resolveSessionDisplayTitle(c, dirPath).displayTitle
        titleCache.set(c.key, t)
      }
      return t
    }
    return (a: HostTreeAgentInput, b: HostTreeAgentInput): number => {
      const pinCmp = comparePinned(a, b)
      if (pinCmp !== 0) return pinCmp
      if (sortMode === 'name') {
        const nameCmp = compareVisibleName(titleOf(a), titleOf(b))
        if (nameCmp !== 0) return nameCmp
        return compareKeyStrict(a.key, b.key)
      }
      const aa = itemActivityAt(a, opts.nowMs)
      const ba = itemActivityAt(b, opts.nowMs)
      if (ba !== aa) return ba - aa
      const ac = validTimestampMs(a.createdAt, opts.nowMs)
      const bc = validTimestampMs(b.createdAt, opts.nowMs)
      if (bc !== ac) return bc - ac
      return compareKeyStrict(a.key, b.key)
    }
  }

  const compareIdleChildren = (a: HostTreeAgentInput, b: HostTreeAgentInput): number => {
    const aa = itemActivityAt(a, opts.nowMs)
    const ba = itemActivityAt(b, opts.nowMs)
    if (ba !== aa) return ba - aa
    const ac = validTimestampMs(a.createdAt, opts.nowMs)
    const bc = validTimestampMs(b.createdAt, opts.nowMs)
    if (bc !== ac) return bc - ac
    return compareKeyStrict(a.key, b.key)
  }

  const effectiveHostCount = Math.max(sortedHosts.length, opts.totalHosts ?? 0)
  const singleHostMode = effectiveHostCount <= 1

  const nodes: HostTreeFlatNode[] = []

  const partitionAndOrderChildren = (pm: ParentMeta, dirPath: string) => {
    const compareActiveChild = makeCompareActiveChildren(dirPath)
    const rawActiveChildren: HostTreeAgentInput[] = []
    const rawIdleChildren: HostTreeAgentInput[] = []
    for (const child of pm.children) {
      let bucket: 'active' | 'idle' = isChildActive(child) ? 'active' : 'idle'
      if (latch && latch.childBucketByKey.has(child.key)) {
        const frozen = latch.childBucketByKey.get(child.key)!
        bucket = frozen === 'idle' && isUrgentChild(child) ? 'active' : frozen
      }
      nextChildBucketByKey.set(child.key, bucket)
      if (bucket === 'active') rawActiveChildren.push(child)
      else rawIdleChildren.push(child)
    }
    const activeChildren = applyLatchedOrder(
      rawActiveChildren,
      (c) => c.key,
      latch?.activeChildOrderByParent.get(pm.item.key),
      compareActiveChild,
    )
    const idleChildren = applyLatchedOrder(
      rawIdleChildren,
      (c) => c.key,
      latch?.idleChildOrderByParent.get(pm.item.key),
      compareIdleChildren,
    )
    nextActiveChildOrderByParent.set(
      pm.item.key,
      activeChildren.map((c) => c.key),
    )
    nextIdleChildOrderByParent.set(
      pm.item.key,
      idleChildren.map((c) => c.key),
    )
    return { activeChildren, idleChildren }
  }

  const pushParent = (pm: ParentMeta, dirPath: string) => {
    const hasChildren = pm.children.length > 0
    const childrenCollapsed = hasChildren && !discoveryMode && !ignoreCollapse && collapsedParents.has(pm.item.key)
    const isSnoozed = !pm.effectiveNeeds && (pm.item.snoozedUntil ?? 0) > opts.nowMs
    const canSnooze = !pm.effectiveNeeds && isTreeRunning(pm.item)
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
      displayTitle: pm.resolvedTitle,
      inlineDetail: pm.resolvedInlineDetail,
      tooltipText: pm.resolvedTooltip,
      item: pm.item,
    })

    if (!hasChildren) return

    const { activeChildren, idleChildren } = partitionAndOrderChildren(pm, dirPath)

    if (childrenCollapsed) return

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

    if (!discoveryMode && idleChildren.length >= 2) {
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
      const flatKids = [...activeChildren, ...idleChildren]
      flatKids.forEach((child, idx) => {
        pushChildNode(child, idx === flatKids.length - 1)
      })
    }
  }

  const resolveDirCollapsed = (dirNodeId: string, isDormant: boolean): boolean => {
    if (discoveryMode || ignoreCollapse) return false
    const stateKey = `${dirNodeId}:${isDormant ? 'dormant' : 'active'}`
    if (dirExpandOverrides && dirExpandOverrides.has(stateKey)) {
      return !dirExpandOverrides.get(stateKey)!
    }
    if (collapsedDirs.has(dirNodeId)) return true
    return isDormant
  }

  const emitDirBucket = (hb: HostBucket, db: DirBucket) => {
    const dirNodeId = `dir:${hb.hostId}:${db.dirPath}`
    const dirCollapsed = resolveDirCollapsed(dirNodeId, db.isDormant)
    const dirLatchKey = `${hb.hostId}\0${db.dirPath}`

    const sortedActive = applyLatchedOrder(
      db.active,
      (pm) => pm.item.key,
      latch?.activeSessionOrderByDir.get(dirLatchKey),
      compareActiveParents,
    )
    const sortedIdle = applyLatchedOrder(
      db.idle,
      (pm) => pm.item.key,
      latch?.idleSessionOrderByDir.get(dirLatchKey),
      compareIdleParents,
    )
    nextActiveSessionOrderByDir.set(
      dirLatchKey,
      sortedActive.map((pm) => pm.item.key),
    )
    nextIdleSessionOrderByDir.set(
      dirLatchKey,
      sortedIdle.map((pm) => pm.item.key),
    )

    if (ignoreCollapse) {
      for (const pm of sortedActive) {
        if (pm.children.length > 0) partitionAndOrderChildren(pm, db.dirPath)
      }
      for (const pm of sortedIdle) {
        if (pm.children.length > 0) partitionAndOrderChildren(pm, db.dirPath)
      }
      return
    }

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
      isDormant: db.isDormant,
      depth: 1,
      collapsed: dirCollapsed,
      needsCount: db.needsCount,
      outcomeCount: db.outcomeCount,
      runningCount: db.runningCount,
      totalCount: db.totalCount,
    })
    if (dirCollapsed) return

    if (discoveryMode) {
      for (const pm of sortedActive) pushParent(pm, db.dirPath)
      for (const pm of sortedIdle) pushParent(pm, db.dirPath)
      return
    }

    // Eliminate double-collapse: dormant directories (0 active, >=1 idle)
    // directly list their idle sessions when expanded without an inner idle_group.
    if (db.isDormant) {
      for (const pm of sortedIdle) pushParent(pm, db.dirPath)
      return
    }

    // Active directory with soft 8-row preview cap & protected-item guarantees.
    if (sortedActive.length > previewLimit) {
      const visibleKeys = new Set<string>()
      for (const pm of sortedActive) {
        if (isUrgentParent(pm)) visibleKeys.add(pm.item.key)
      }
      for (const pm of sortedActive) {
        if (visibleKeys.size >= previewLimit) break
        visibleKeys.add(pm.item.key)
      }
      const hiddenCount = sortedActive.length - visibleKeys.size
      if (hiddenCount > 0) {
        const moreId = `more:${hb.hostId}:${db.dirPath}`
        const moreExpanded = expandedMoreDirs.has(moreId)
        const toRender = moreExpanded
          ? sortedActive
          : sortedActive.filter((pm) => visibleKeys.has(pm.item.key))
        for (const pm of toRender) pushParent(pm, db.dirPath)
        nodes.push({
          kind: 'more_sessions',
          id: moreId,
          hostId: hb.hostId,
          dirPath: db.dirPath,
          depth: 2,
          expanded: moreExpanded,
          hiddenCount,
        })
      } else {
        for (const pm of sortedActive) pushParent(pm, db.dirPath)
      }
    } else {
      for (const pm of sortedActive) pushParent(pm, db.dirPath)
    }

    if (sortedIdle.length > 0) {
      const idleGroupId = `idle:${hb.hostId}:${db.dirPath}`
      const idleCollapsed = !expandedIdleGroups.has(idleGroupId)
      nodes.push({
        kind: 'idle_group',
        id: idleGroupId,
        hostId: hb.hostId,
        dirPath: db.dirPath,
        depth: 2,
        collapsed: idleCollapsed,
        count: sortedIdle.length,
      })
      if (!idleCollapsed) {
        for (const pm of sortedIdle) pushParent(pm, db.dirPath)
      }
    }
  }

  for (const hb of sortedHosts) {
    if (!singleHostMode) {
      const hostNodeId = `host:${hb.hostId}`
      const hostCollapsed = !discoveryMode && !ignoreCollapse && collapsedHosts.has(hostNodeId)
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

    // Group directories into Worktree families anchored at main repo path.
    const familyMap = new Map<string, DirBucket[]>()
    for (const db of hb.dirs.values()) {
      const normMain =
        db.isLinkedWorktree && db.worktreeMainDir ? normalizeTreeDirPath(db.worktreeMainDir) : ''
      const anchor = normMain && normMain !== db.dirPath ? normMain : db.dirPath
      let list = familyMap.get(anchor)
      if (!list) {
        list = []
        familyMap.set(anchor, list)
      }
      list.push(db)
    }

    const families: DirFamily[] = []
    for (const [anchorPath, members] of familyMap.entries()) {
      const famLatchKey = `${hb.hostId}\0${anchorPath}`
      const compareWithinFamily = (a: DirBucket, b: DirBucket): number => {
        const aMain = a.dirPath === anchorPath ? 0 : 1
        const bMain = b.dirPath === anchorPath ? 0 : 1
        if (aMain !== bMain) return aMain - bMain
        if (a.isDormant !== b.isDormant) return a.isDormant ? 1 : -1
        if (sortMode === 'recent') {
          const aa = a.isDormant ? a.allActivityAt : a.activeActivityAt
          const ba = b.isDormant ? b.allActivityAt : b.activeActivityAt
          if (ba !== aa) return ba - aa
        }
        const lblCmp = compareVisibleName(a.dirLabel, b.dirLabel)
        if (lblCmp !== 0) return lblCmp
        return compareKeyStrict(a.dirPath, b.dirPath)
      }
      const orderedDirs = applyLatchedOrder(
        members,
        (d) => d.dirPath,
        latch?.dirOrderByFamily.get(famLatchKey),
        compareWithinFamily,
      )
      nextDirOrderByFamily.set(
        famLatchKey,
        orderedDirs.map((d) => d.dirPath),
      )

      const mainDir = orderedDirs.find((d) => d.dirPath === anchorPath)
      const visibleLabel = mainDir ? mainDir.dirLabel : treeDirBaseName(anchorPath)
      let hasActive = false
      let hasUrgentActive = false
      let activeActivityAt = 0
      let allActivityAt = 0
      for (const d of orderedDirs) {
        if (!d.isDormant) {
          hasActive = true
          if (d.activeActivityAt > activeActivityAt) activeActivityAt = d.activeActivityAt
          if (d.active.some(isUrgentParent)) hasUrgentActive = true
        }
        if (d.allActivityAt > allActivityAt) allActivityAt = d.allActivityAt
      }
      families.push({
        anchorPath,
        dirs: orderedDirs,
        hasActive,
        hasUrgentActive,
        visibleLabel,
        activeActivityAt,
        allActivityAt,
      })
    }

    const compareActiveFamilies = (a: DirFamily, b: DirFamily): number => {
      if (sortMode === 'recent' && b.activeActivityAt !== a.activeActivityAt) {
        return b.activeActivityAt - a.activeActivityAt
      }
      const lblCmp = compareVisibleName(a.visibleLabel, b.visibleLabel)
      if (lblCmp !== 0) return lblCmp
      return compareKeyStrict(a.anchorPath, b.anchorPath)
    }

    const compareDormantFamilies = (a: DirFamily, b: DirFamily): number => {
      if (sortMode === 'recent' && b.allActivityAt !== a.allActivityAt) {
        return b.allActivityAt - a.allActivityAt
      }
      const lblCmp = compareVisibleName(a.visibleLabel, b.visibleLabel)
      if (lblCmp !== 0) return lblCmp
      return compareKeyStrict(a.anchorPath, b.anchorPath)
    }

    if (discoveryMode) {
      const allFamilies = [...families].sort((a, b) => {
        if (a.hasActive !== b.hasActive) return a.hasActive ? -1 : 1
        return a.hasActive ? compareActiveFamilies(a, b) : compareDormantFamilies(a, b)
      })
      for (const fam of allFamilies) {
        for (const db of fam.dirs) emitDirBucket(hb, db)
      }
      continue
    }

    const latchedActiveSet = new Set(latch?.activeFamilyOrderByHost.get(hb.hostId) ?? [])
    const latchedDormantSet = new Set(latch?.dormantFamilyOrderByHost.get(hb.hostId) ?? [])
    const rawActiveFamilies: DirFamily[] = []
    const rawDormantFamilies: DirFamily[] = []

    for (const fam of families) {
      if (latch && latchedActiveSet.has(fam.anchorPath)) {
        rawActiveFamilies.push(fam)
      } else if (latch && latchedDormantSet.has(fam.anchorPath)) {
        if (fam.hasUrgentActive) rawActiveFamilies.push(fam)
        else rawDormantFamilies.push(fam)
      } else if (fam.hasActive) {
        rawActiveFamilies.push(fam)
      } else {
        rawDormantFamilies.push(fam)
      }
    }

    const activeFamilies = applyLatchedOrder(
      rawActiveFamilies,
      (f) => f.anchorPath,
      latch?.activeFamilyOrderByHost.get(hb.hostId),
      compareActiveFamilies,
    )
    const dormantFamilies = applyLatchedOrder(
      rawDormantFamilies,
      (f) => f.anchorPath,
      latch?.dormantFamilyOrderByHost.get(hb.hostId),
      compareDormantFamilies,
    )
    nextActiveFamilyOrderByHost.set(
      hb.hostId,
      activeFamilies.map((f) => f.anchorPath),
    )
    nextDormantFamilyOrderByHost.set(
      hb.hostId,
      dormantFamilies.map((f) => f.anchorPath),
    )

    for (const fam of activeFamilies) {
      for (const db of fam.dirs) emitDirBucket(hb, db)
    }

    if (dormantFamilies.length > 0) {
      const dormantDirs = dormantFamilies.flatMap((f) => f.dirs)
      const dormantGroupId = `dormant:${hb.hostId}`
      const dormantSessionCount = dormantDirs.reduce((sum, d) => sum + d.totalCount, 0)
      const dormantCollapsed = ignoreCollapse
        ? false
        : activeFamilies.length === 0
          ? collapsedDormantHosts.has(dormantGroupId)
          : !expandedDormantHosts.has(dormantGroupId)
      if (!ignoreCollapse) {
        nodes.push({
          kind: 'dormant_group',
          id: dormantGroupId,
          hostId: hb.hostId,
          depth: 1,
          collapsed: dormantCollapsed,
          dirCount: dormantDirs.length,
          sessionCount: dormantSessionCount,
        })
      }
      if (!dormantCollapsed) {
        for (const db of dormantDirs) emitDirBucket(hb, db)
      }
    }
  }

  return {
    result: {
      nodes,
      singleHostMode,
      counts: {
        all: totalParents,
        needs: needsParents,
        outcomes: outcomeParents,
      },
    },
    latch: {
      parentBucketByKey: nextParentBucketByKey,
      childBucketByKey: nextChildBucketByKey,
      activeFamilyOrderByHost: nextActiveFamilyOrderByHost,
      dormantFamilyOrderByHost: nextDormantFamilyOrderByHost,
      dirOrderByFamily: nextDirOrderByFamily,
      activeSessionOrderByDir: nextActiveSessionOrderByDir,
      idleSessionOrderByDir: nextIdleSessionOrderByDir,
      activeChildOrderByParent: nextActiveChildOrderByParent,
      idleChildOrderByParent: nextIdleChildOrderByParent,
    },
  }
}

export function createHostTreeOrderLatch(
  items: readonly HostTreeAgentInput[],
  opts: BuildHostTreeOptions,
): HostTreeOrderLatch {
  return buildHostProjectTreeInternal(items, { ...opts, orderLatch: null }, true).latch
}

export function mergeHostTreeOrderLatch(
  prev: HostTreeOrderLatch,
  items: readonly HostTreeAgentInput[],
  opts: BuildHostTreeOptions,
): HostTreeOrderLatch {
  let hasNewKey = false
  for (const item of items) {
    if (!prev.parentBucketByKey.has(item.key) && !prev.childBucketByKey.has(item.key)) {
      hasNewKey = true
      break
    }
  }
  if (!hasNewKey) return prev
  return buildHostProjectTreeInternal(items, { ...opts, orderLatch: prev }, true).latch
}

export function buildHostProjectTree(
  items: readonly HostTreeAgentInput[],
  opts: BuildHostTreeOptions,
): HostTreeResult {
  return buildHostProjectTreeInternal(items, opts).result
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
