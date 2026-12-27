import type { GitLandedInfo } from '../api'
import type { MuxKind } from './sessionName'

// Pure standalone Host -> Directory -> Session project tree policy module
// (zero runtime imports; `import type` only).
// Guarantees deterministic status-invariant ordering, child-Worker nesting
// with folded-parent approval badges, default collapse of long-idle/exited
// groups, and >100-row virtualized viewport windowing.

export const VIRTUAL_TREE_THRESHOLD = 100
export const LONG_IDLE_AGE_MS = 30 * 60 * 1000 // 30m

export type HostTreeFilter = 'all' | 'needs' | 'outcomes'

export interface HostTreeAgentInput {
  key: string
  hostId: number
  hostName: string
  cwd?: string
  title: string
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
      depth: 1
      collapsed: boolean
      needsCount: number
      outcomeCount: number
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
      parentKey?: string
      hasChildren: boolean
      childrenCollapsed: boolean
      foldedChildAskCount: number
      foldedChildRunningCount: number
      isHardAsk: boolean
      isOutcome: boolean
      isRunning: boolean
      isSnoozed: boolean
      canSnooze: boolean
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

export interface BuildHostTreeOptions {
  filter: HostTreeFilter
  query?: string
  nowMs: number
  collapsedHosts?: ReadonlySet<string>
  collapsedDirs?: ReadonlySet<string>
  collapsedParents?: ReadonlySet<string>
  expandedIdleGroups?: ReadonlySet<string>
  longIdleAgeMs?: number
}

export interface HostTreeResult {
  nodes: HostTreeFlatNode[]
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

function effectiveStatus(item: HostTreeAgentInput): HostTreeAgentInput['status'] {
  return item.liveStatus ?? item.status
}

function isTreeHardAsk(item: HostTreeAgentInput): boolean {
  if (item.lost) return false
  const st = effectiveStatus(item)
  return st === 'blocked' || !!item.exitAbnormal || !!(item.failed && item.failed.trim())
}

function isTreeRunning(item: HostTreeAgentInput): boolean {
  if (item.lost || item.exited) return false
  const st = effectiveStatus(item)
  return st === 'working' || item.bg === 'running' || item.bg === 'stale' || (item.cmdsCount ?? 0) > 0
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
  if (item.exited) return true
  const st = effectiveStatus(item)
  if (st === 'idle' && item.since && item.since > 0 && nowMs - item.since >= longIdleAgeMs) {
    return true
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
    active: ParentMeta[]
    idle: ParentMeta[]
    needsCount: number
    outcomeCount: number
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
        dirLabel: shortTreeDirLabel(dirPath),
        active: [],
        idle: [],
        needsCount: 0,
        outcomeCount: 0,
        totalCount: 0,
      }
      hb.dirs.set(dirPath, db)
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

  const nodes: HostTreeFlatNode[] = []
  const pushParent = (pm: ParentMeta, dirPath: string) => {
    const hasChildren = pm.children.length > 0
    const childrenCollapsed = hasChildren && !searching && collapsedParents.has(pm.item.key)
    const isSnoozed = !pm.effectiveNeeds && (pm.item.snoozedUntil ?? 0) > opts.nowMs
    const canSnooze = !pm.effectiveNeeds && isTreeRunning(pm.item)
    nodes.push({
      kind: 'session',
      id: `sess:${pm.item.key}`,
      key: pm.item.key,
      hostId: pm.item.hostId,
      dirPath,
      depth: 2,
      isChild: false,
      hasChildren,
      childrenCollapsed,
      foldedChildAskCount: childrenCollapsed ? pm.childAskCount : 0,
      foldedChildRunningCount: childrenCollapsed ? pm.childRunningCount : 0,
      isHardAsk: pm.effectiveNeeds,
      isOutcome: pm.effectiveOutcome,
      isRunning: pm.effectiveRunning,
      isSnoozed,
      canSnooze,
      item: pm.item,
    })
    if (hasChildren && !childrenCollapsed) {
      for (const child of pm.children) {
        const cAsk = isTreeHardAsk(child)
        const cRun = !cAsk && isTreeRunning(child)
        const cOut = !cAsk && isTreeOutcome(child)
        nodes.push({
          kind: 'session',
          id: `sess:${child.key}`,
          key: child.key,
          hostId: child.hostId,
          dirPath,
          depth: 3,
          isChild: true,
          parentKey: pm.item.key,
          hasChildren: false,
          childrenCollapsed: false,
          foldedChildAskCount: 0,
          foldedChildRunningCount: 0,
          isHardAsk: cAsk,
          isOutcome: cOut,
          isRunning: cRun,
          isSnoozed: false,
          canSnooze: false,
          item: child,
        })
      }
    }
  }

  for (const hb of sortedHosts) {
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

    const sortedDirs = [...hb.dirs.values()].sort((a, b) => {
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
        depth: 1,
        collapsed: dirCollapsed,
        needsCount: db.needsCount,
        outcomeCount: db.outcomeCount,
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
