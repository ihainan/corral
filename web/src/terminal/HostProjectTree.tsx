import { Check, ChevronDown, ChevronRight, Copy, Folder, GitBranch, GitFork, MoreHorizontal, Pause, Pencil, Play, Plus, Search, Server, SlidersHorizontal, SquareTerminal, X } from 'lucide-react'
import { memo, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { navigate } from '../router'
import { copyText, Menu, MenuLayer, useToast, type MenuItem } from '../components/ui'
import { t } from '../i18n'
import { AgentIcon } from './agentIcons'
import {
  VIRTUAL_TREE_THRESHOLD,
  buildHostProjectTree,
  computeVirtualTreeWindow,
  createHostTreeOrderLatch,
  formatTreeShortAgo,
  mergeHostTreeOrderLatch,
  type HostTreeAgentInput,
  type HostTreeFilter,
  type HostTreeFlatNode,
  type HostTreeOrderLatch,
  type HostTreeSortMode,
} from './hostTreePolicy'
import { formatGitLandedBadge, type GitLandedBadge } from './inboxPolicy'
import { askNewAgent } from './newAgentIntent'

export interface HostProjectTreeProps {
  items: readonly HostTreeAgentInput[]
  totalHostCount?: number
  query: string
  onQuery: (q: string) => void
  onSelect: (key: string, how?: 'tab' | 'split' | 'pin') => void
  menuOf?: (key: string) => (MenuItem | null)[]
  onSnoozeKey?: (key: string) => void
  onUnsnoozeKey?: (key: string) => void
  showNew?: boolean
  searchRowTrailing?: ReactNode
}

const TREE_HEADER_HEIGHT = 28
const TREE_SESSION_HEIGHT = 28
const TREE_COARSE_HEADER_HEIGHT = 44
const TREE_COARSE_SESSION_HEIGHT = 44
const ORDER_LATCH_RELEASE_MS = 150
const SORT_MODE_STORAGE_KEY = 'corral.tree.sortMode'

function readSavedSortMode(): HostTreeSortMode {
  try {
    const raw = typeof localStorage !== 'undefined' ? localStorage.getItem(SORT_MODE_STORAGE_KEY) : null
    return raw === 'name' ? 'name' : 'recent'
  } catch {
    return 'recent'
  }
}

function writeSavedSortMode(mode: HostTreeSortMode): void {
  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(SORT_MODE_STORAGE_KEY, mode)
    }
  } catch {
    /* ignore storage errors */
  }
}

// Module-level tree UI state preserved across Inbox <-> Projects tab switches.
const persistedTreeState = {
  filter: 'all' as HostTreeFilter,
  collapsedHosts: new Set<string>(),
  dirExpandOverrides: new Map<string, boolean>(),
  collapsedParents: new Set<string>(),
  expandedDormantHosts: new Set<string>(),
  collapsedDormantHosts: new Set<string>(),
  expandedMoreDirs: new Set<string>(),
  expandedIdleGroups: new Set<string>(),
  expandedChildIdleGroups: new Set<string>(),
}

function renderGitLabel(badge: GitLandedBadge): string {
  if (badge.kind === 'dirty') {
    return badge.count > 0 ? t('gitLanded.dirty', { n: badge.count }) : t('gitLanded.dirtyNoCount')
  }
  if (badge.kind === 'ahead') {
    return t('gitLanded.ahead', { base: badge.baseBranch, n: badge.count })
  }
  return t('gitLanded.landed', { base: badge.baseBranch })
}

export const HostProjectTree = memo(function HostProjectTree({
  items,
  totalHostCount,
  query,
  onQuery,
  onSelect,
  menuOf,
  onSnoozeKey,
  onUnsnoozeKey,
  showNew = false,
  searchRowTrailing,
}: HostProjectTreeProps) {
  const [filter, setFilterState] = useState<HostTreeFilter>(() => persistedTreeState.filter)
  const [sortMode, setSortModeState] = useState<HostTreeSortMode>(() => readSavedSortMode())
  const [collapsedHosts, setCollapsedHosts] = useState<Set<string>>(() => new Set(persistedTreeState.collapsedHosts))
  const [dirExpandOverrides, setDirExpandOverrides] = useState<Map<string, boolean>>(
    () => new Map(persistedTreeState.dirExpandOverrides),
  )
  const [collapsedParents, setCollapsedParents] = useState<Set<string>>(() => new Set(persistedTreeState.collapsedParents))
  const [expandedDormantHosts, setExpandedDormantHosts] = useState<Set<string>>(
    () => new Set(persistedTreeState.expandedDormantHosts),
  )
  const [collapsedDormantHosts, setCollapsedDormantHosts] = useState<Set<string>>(
    () => new Set(persistedTreeState.collapsedDormantHosts),
  )
  const [expandedMoreDirs, setExpandedMoreDirs] = useState<Set<string>>(
    () => new Set(persistedTreeState.expandedMoreDirs),
  )
  const [expandedIdleGroups, setExpandedIdleGroups] = useState<Set<string>>(
    () => new Set(persistedTreeState.expandedIdleGroups),
  )
  const [expandedChildIdleGroups, setExpandedChildIdleGroups] = useState<Set<string>>(
    () => new Set(persistedTreeState.expandedChildIdleGroups),
  )
  const toast = useToast()
  const [scrollTop, setScrollTop] = useState(0)
  const [viewportHeight, setViewportHeight] = useState(600)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [ctxMenu, setCtxMenu] = useState<
    | { kind: 'session'; key: string; anchor: DOMRect; el: HTMLElement | null }
    | { kind: 'dir'; id: string; anchor: DOMRect; el: HTMLElement | null }
    | { kind: 'host'; id: string; anchor: DOMRect; el: HTMLElement | null }
    | null
  >(null)
  const [finePointerInside, setFinePointerInside] = useState(false)
  const [touchPressed, setTouchPressed] = useState(false)
  const touchReleaseTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const longPressRef = useRef<{
    timer: ReturnType<typeof setTimeout> | null
    clearFiredTimer: ReturnType<typeof setTimeout> | null
    startX: number
    startY: number
    fired: boolean
  }>({ timer: null, clearFiredTimer: null, startX: 0, startY: 0, fired: false })
  const [openRowMenuKeys, setOpenRowMenuKeys] = useState<Set<string>>(() => new Set())
  const [orderLatch, setOrderLatch] = useState<HostTreeOrderLatch | null>(null)
  const releaseTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const [coarsePointer, setCoarsePointer] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(pointer: coarse), (max-width: 759.98px)').matches
      : false,
  )
  const scrollRef = useRef<HTMLDivElement>(null)

  const clearTouchReleaseTimer = useCallback(() => {
    if (touchReleaseTimerRef.current !== null) {
      clearTimeout(touchReleaseTimerRef.current)
      touchReleaseTimerRef.current = null
    }
  }, [])

  const cancelLongPress = useCallback(() => {
    if (longPressRef.current.timer !== null) {
      clearTimeout(longPressRef.current.timer)
      longPressRef.current.timer = null
    }
  }, [])

  useEffect(() => {
    return () => {
      clearTouchReleaseTimer()
      cancelLongPress()
      if (longPressRef.current.clearFiredTimer !== null) {
        clearTimeout(longPressRef.current.clearFiredTimer)
        longPressRef.current.clearFiredTimer = null
      }
    }
  }, [clearTouchReleaseTimer, cancelLongPress])

  const makeLongPressHandlers = useCallback(
    (
      openMenu: (x: number, y: number, el: HTMLElement) => void,
      ignoreTarget?: (target: EventTarget | null) => boolean,
    ) => ({
      onTouchStart: (e: React.TouchEvent<HTMLElement>) => {
        cancelLongPress()
        if (e.touches.length !== 1 || ignoreTarget?.(e.target)) return
        const touch = e.touches[0]
        const el = e.currentTarget
        const startX = touch.clientX
        const startY = touch.clientY
        longPressRef.current.startX = startX
        longPressRef.current.startY = startY
        longPressRef.current.fired = false
        longPressRef.current.timer = setTimeout(() => {
          longPressRef.current.timer = null
          if (!el.isConnected) return
          longPressRef.current.fired = true
          if (longPressRef.current.clearFiredTimer !== null) {
            clearTimeout(longPressRef.current.clearFiredTimer)
          }
          longPressRef.current.clearFiredTimer = setTimeout(() => {
            longPressRef.current.clearFiredTimer = null
            longPressRef.current.fired = false
          }, 500)
          openMenu(startX, startY, el)
        }, 500)
      },
      onTouchMove: (e: React.TouchEvent<HTMLElement>) => {
        if (longPressRef.current.timer === null || e.touches.length !== 1) return
        const touch = e.touches[0]
        const dx = touch.clientX - longPressRef.current.startX
        const dy = touch.clientY - longPressRef.current.startY
        if (Math.hypot(dx, dy) > 8) {
          cancelLongPress()
        }
      },
      onTouchEnd: () => {
        cancelLongPress()
      },
      onTouchCancel: () => {
        cancelLongPress()
      },
      onClickCapture: (e: React.MouseEvent<HTMLElement>) => {
        if (!longPressRef.current.fired) return
        longPressRef.current.fired = false
        if (longPressRef.current.clearFiredTimer !== null) {
          clearTimeout(longPressRef.current.clearFiredTimer)
          longPressRef.current.clearFiredTimer = null
        }
        e.preventDefault()
        e.stopPropagation()
      },
    }),
    [cancelLongPress],
  )

  const setFilter = useCallback((next: HostTreeFilter) => {
    persistedTreeState.filter = next
    setFilterState(next)
  }, [])

  const setSortMode = useCallback((next: HostTreeSortMode) => {
    writeSavedSortMode(next)
    setSortModeState(next)
  }, [])

  useEffect(() => {
    const id = setInterval(() => setNowMs(Date.now()), 30000)
    return () => clearInterval(id)
  }, [])

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(pointer: coarse), (max-width: 759.98px)')
    const sync = () => setCoarsePointer(mq.matches)
    sync()
    mq.addEventListener('change', sync)
    return () => mq.removeEventListener('change', sync)
  }, [])

  useEffect(() => {
    const el = scrollRef.current
    if (!el) return
    const update = () => setViewportHeight(el.clientHeight || 600)
    update()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(update)
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const discoveryMode = query.trim().length > 0 || filter !== 'all'
  const pinSig = useMemo(
    () =>
      items
        .filter((it) => it.pinned !== undefined)
        .map((it) => `${it.key}:${it.pinned}`)
        .sort()
        .join('|'),
    [items],
  )

  const liveItemKeys = useMemo(() => new Set(items.map((it) => it.key)), [items])
  const hasOpenRowMenu = useMemo(() => {
    for (const k of openRowMenuKeys) {
      if (liveItemKeys.has(k)) return true
    }
    return false
  }, [openRowMenuKeys, liveItemKeys])
  const hasLiveCtxMenu =
    ctxMenu !== null && (ctxMenu.kind !== 'session' || liveItemKeys.has(ctxMenu.key))

  const engaged = !discoveryMode && sortMode === 'recent' && (finePointerInside || touchPressed || hasOpenRowMenu || hasLiveCtxMenu)

  const latestTreeInputsRef = useRef({
    items,
    filter,
    sortMode,
    query,
    nowMs,
    totalHostCount,
    collapsedHosts,
    dirExpandOverrides,
    expandedDormantHosts,
    collapsedDormantHosts,
    expandedMoreDirs,
    collapsedParents,
    expandedIdleGroups,
    expandedChildIdleGroups,
  })
  latestTreeInputsRef.current = {
    items,
    filter,
    sortMode,
    query,
    nowMs,
    totalHostCount,
    collapsedHosts,
    dirExpandOverrides,
    expandedDormantHosts,
    collapsedDormantHosts,
    expandedMoreDirs,
    collapsedParents,
    expandedIdleGroups,
    expandedChildIdleGroups,
  }

  const clearReleaseTimer = useCallback(() => {
    if (releaseTimerRef.current !== null) {
      clearTimeout(releaseTimerRef.current)
      releaseTimerRef.current = null
    }
  }, [])

  // Immediately clear and refresh latch on sort/filter/query/pin changes.
  useEffect(() => {
    clearReleaseTimer()
    setOrderLatch(null)
  }, [sortMode, filter, query, pinSig, clearReleaseTimer])

  // Engage / release interactive hover & row-menu Order Latch (150ms release delay).
  useEffect(() => {
    if (engaged) {
      clearReleaseTimer()
      setOrderLatch((prev) => {
        if (prev) return prev
        const cur = latestTreeInputsRef.current
        return createHostTreeOrderLatch(cur.items, {
          filter: cur.filter,
          sortMode: cur.sortMode,
          query: cur.query,
          nowMs: cur.nowMs,
          totalHosts: cur.totalHostCount,
          collapsedHosts: cur.collapsedHosts,
          dirExpandOverrides: cur.dirExpandOverrides,
          expandedDormantHosts: cur.expandedDormantHosts,
          collapsedDormantHosts: cur.collapsedDormantHosts,
          expandedMoreDirs: cur.expandedMoreDirs,
          collapsedParents: cur.collapsedParents,
          expandedIdleGroups: cur.expandedIdleGroups,
          expandedChildIdleGroups: cur.expandedChildIdleGroups,
        })
      })
      return
    }
    clearReleaseTimer()
    releaseTimerRef.current = setTimeout(() => {
      releaseTimerRef.current = null
      setOrderLatch(null)
    }, ORDER_LATCH_RELEASE_MS)
  }, [engaged, sortMode, filter, query, pinSig, clearReleaseTimer])

  // Incrementally record first-seen bucket & appended order for sessions/children
  // that arrive while the Order Latch is already engaged (no-op if no new keys).
  useEffect(() => {
    if (!engaged) return
    setOrderLatch((prev) => {
      if (!prev) return prev
      const cur = latestTreeInputsRef.current
      return mergeHostTreeOrderLatch(prev, cur.items, {
        filter: cur.filter,
        sortMode: cur.sortMode,
        query: cur.query,
        nowMs: cur.nowMs,
        totalHosts: cur.totalHostCount,
        collapsedHosts: cur.collapsedHosts,
        dirExpandOverrides: cur.dirExpandOverrides,
        expandedDormantHosts: cur.expandedDormantHosts,
        collapsedDormantHosts: cur.collapsedDormantHosts,
        expandedMoreDirs: cur.expandedMoreDirs,
        collapsedParents: cur.collapsedParents,
        expandedIdleGroups: cur.expandedIdleGroups,
        expandedChildIdleGroups: cur.expandedChildIdleGroups,
      })
    })
  }, [engaged, items])

  useEffect(() => () => clearReleaseTimer(), [clearReleaseTimer])

  const tree = useMemo(
    () =>
      buildHostProjectTree(items, {
        filter,
        sortMode,
        query,
        nowMs,
        totalHosts: totalHostCount,
        collapsedHosts,
        dirExpandOverrides,
        expandedDormantHosts,
        collapsedDormantHosts,
        expandedMoreDirs,
        collapsedParents,
        expandedIdleGroups,
        expandedChildIdleGroups,
        orderLatch,
      }),
    [
      items,
      filter,
      sortMode,
      query,
      nowMs,
      totalHostCount,
      collapsedHosts,
      dirExpandOverrides,
      expandedDormantHosts,
      collapsedDormantHosts,
      expandedMoreDirs,
      collapsedParents,
      expandedIdleGroups,
      expandedChildIdleGroups,
      orderLatch,
    ],
  )

  const rowHeights = useMemo(() => {
    const headerH = coarsePointer ? TREE_COARSE_HEADER_HEIGHT : TREE_HEADER_HEIGHT
    const sessH = coarsePointer ? TREE_COARSE_SESSION_HEIGHT : TREE_SESSION_HEIGHT
    return tree.nodes.map((node, idx) => {
      if (node.kind === 'dir') {
        const prev = idx > 0 ? tree.nodes[idx - 1] : null
        if (!prev) return headerH
        return headerH + (prev.kind === 'host' || prev.kind === 'dormant_group' ? 2 : 6)
      }
      if (node.kind === 'dormant_group') {
        const prev = idx > 0 ? tree.nodes[idx - 1] : null
        if (!prev) return headerH
        return headerH + (prev.kind === 'host' ? 2 : 8)
      }
      if (node.kind === 'session' || node.kind === 'child_idle_group') return sessH
      return headerH
    })
  }, [tree.nodes, coarsePointer])

  const win = useMemo(
    () =>
      computeVirtualTreeWindow({
        totalRows: tree.nodes.length,
        scrollTop,
        viewportHeight,
        rowHeight: coarsePointer ? TREE_COARSE_SESSION_HEIGHT : TREE_SESSION_HEIGHT,
        rowHeights,
        overscan: 10,
        threshold: VIRTUAL_TREE_THRESHOLD,
      }),
    [tree.nodes.length, scrollTop, viewportHeight, coarsePointer, rowHeights],
  )

  const visibleNodes = useMemo(
    () => tree.nodes.slice(win.startIndex, win.endIndex),
    [tree.nodes, win.startIndex, win.endIndex],
  )

  const mountedSessionKeys = useMemo(() => {
    const set = new Set<string>()
    for (const node of visibleNodes) {
      if (node.kind === 'session') set.add(node.key)
    }
    return set
  }, [visibleNodes])

  // P1-1: Prune stale openRowMenuKeys whenever a row unmounts (session deleted,
  // pushed past the 8-row preview cap, or scrolled out of the virtual window).
  useEffect(() => {
    setOpenRowMenuKeys((prev) => {
      if (prev.size === 0) return prev
      let changed = false
      const next = new Set<string>()
      for (const k of prev) {
        if (mountedSessionKeys.has(k)) next.add(k)
        else changed = true
      }
      return changed ? next : prev
    })
  }, [mountedSessionKeys])

  const togglePersistedSet = useCallback(
    (
      setter: React.Dispatch<React.SetStateAction<Set<string>>>,
      cacheKey:
        | 'collapsedHosts'
        | 'collapsedParents'
        | 'expandedMoreDirs'
        | 'expandedIdleGroups'
        | 'expandedChildIdleGroups',
      id: string,
    ) => {
      if (discoveryMode && (cacheKey === 'collapsedHosts' || cacheKey === 'collapsedParents')) return
      setter((prev) => {
        const next = new Set(prev)
        if (next.has(id)) next.delete(id)
        else next.add(id)
        persistedTreeState[cacheKey] = next
        return next
      })
    },
    [discoveryMode],
  )

  const toggleDirNode = useCallback(
    (node: Extract<HostTreeFlatNode, { kind: 'dir' }>) => {
      if (discoveryMode) return
      const stateKey = `${node.id}:${node.isDormant ? 'dormant' : 'active'}`
      setDirExpandOverrides((prev) => {
        const next = new Map(prev)
        next.set(stateKey, node.collapsed)
        persistedTreeState.dirExpandOverrides = next
        return next
      })
    },
    [discoveryMode],
  )

  const toggleDormantGroup = useCallback((node: Extract<HostTreeFlatNode, { kind: 'dormant_group' }>) => {
    if (node.collapsed) {
      setExpandedDormantHosts((prev) => {
        const next = new Set(prev)
        next.add(node.id)
        persistedTreeState.expandedDormantHosts = next
        return next
      })
      setCollapsedDormantHosts((prev) => {
        if (!prev.has(node.id)) return prev
        const next = new Set(prev)
        next.delete(node.id)
        persistedTreeState.collapsedDormantHosts = next
        return next
      })
    } else {
      setExpandedDormantHosts((prev) => {
        if (!prev.has(node.id)) return prev
        const next = new Set(prev)
        next.delete(node.id)
        persistedTreeState.expandedDormantHosts = next
        return next
      })
      setCollapsedDormantHosts((prev) => {
        const next = new Set(prev)
        next.add(node.id)
        persistedTreeState.collapsedDormantHosts = next
        return next
      })
    }
  }, [])

  const handleRowMenuOpenChange = useCallback((key: string, open: boolean) => {
    setOpenRowMenuKeys((prev) => {
      if (open && prev.has(key)) return prev
      if (!open && !prev.has(key)) return prev
      const next = new Set(prev)
      if (open) next.add(key)
      else next.delete(key)
      return next
    })
  }, [])

  const buildRowMenu = useCallback(
    (node: Extract<HostTreeFlatNode, { kind: 'session' }>): (MenuItem | null)[] => {
      const extra: (MenuItem | null)[] = []
      if (!node.isChild && node.isSnoozed && onUnsnoozeKey) {
        extra.push({
          label: t('inbox.unsnooze'),
          icon: <Play size={15} />,
          onSelect: () => onUnsnoozeKey(node.key),
        })
      } else if (!node.isChild && node.canSnooze && onSnoozeKey) {
        extra.push({
          label: t('inbox.snooze2h'),
          icon: <Pause size={15} />,
          onSelect: () => onSnoozeKey(node.key),
        })
      }
      const base = menuOf ? menuOf(node.key) : []
      return [...extra, ...base]
    },
    [menuOf, onSnoozeKey, onUnsnoozeKey],
  )

  // P2-2: Resolve right-click context menu against live tree nodes & menu items;
  // auto-close immediately if the target node disappeared or its menu became empty.
  const liveCtxNode = useMemo(() => {
    if (!ctxMenu) return null
    for (const n of tree.nodes) {
      if (ctxMenu.kind === 'session' && n.kind === 'session' && n.key === ctxMenu.key) return n
      if (ctxMenu.kind === 'dir' && n.kind === 'dir' && n.id === ctxMenu.id) return n
      if (ctxMenu.kind === 'host' && n.kind === 'host' && n.id === ctxMenu.id) return n
    }
    return null
  }, [ctxMenu, tree.nodes])

  const liveCtxHeading = useMemo(() => {
    if (!liveCtxNode) return ''
    if (liveCtxNode.kind === 'session') return liveCtxNode.displayTitle
    if (liveCtxNode.kind === 'dir') return liveCtxNode.dirLabel
    if (liveCtxNode.kind === 'host') return liveCtxNode.hostName
    return ''
  }, [liveCtxNode])

  const liveCtxItems = useMemo((): MenuItem[] => {
    if (!liveCtxNode) return []
    if (liveCtxNode.kind === 'session') {
      return buildRowMenu(liveCtxNode).filter(Boolean) as MenuItem[]
    }
    if (liveCtxNode.kind === 'dir') {
      const itemsList: MenuItem[] = [
        {
          label: t('tree.newInDir', { dir: liveCtxNode.dirLabel }),
          icon: <Plus size={15} />,
          onSelect: () =>
            askNewAgent({
              hostId: liveCtxNode.hostId,
              hostName: liveCtxNode.hostName,
              dir: liveCtxNode.dirPath,
              skipCurrentDir: true,
            }),
        },
      ]
      if (!discoveryMode) {
        itemsList.push({
          label: t(liveCtxNode.collapsed ? 'common.expand' : 'common.collapse'),
          icon: liveCtxNode.collapsed ? <ChevronRight size={15} /> : <ChevronDown size={15} />,
          onSelect: () => toggleDirNode(liveCtxNode),
        })
      }
      itemsList.push({
        label: t('convo.path.copy'),
        icon: <Copy size={15} />,
        separator: true,
        onSelect: () => {
          void copyText(liveCtxNode.dirPath).then((ok) => {
            if (ok) toast(t('convo.copiedPath'))
          })
        },
      })
      if (liveCtxNode.worktreeBranch) {
        const branch = liveCtxNode.worktreeBranch
        itemsList.push({
          label: t('tree.copyBranch'),
          icon: <GitBranch size={15} />,
          onSelect: () => {
            void copyText(branch).then((ok) => {
              if (ok) toast(t('common.copied'))
            })
          },
        })
      }
      return itemsList
    }
    if (liveCtxNode.kind === 'host') {
      const itemsList: MenuItem[] = [
        {
          label: t('newAgent.title'),
          icon: <Plus size={15} />,
          onSelect: () =>
            askNewAgent({
              hostId: liveCtxNode.hostId,
              hostName: liveCtxNode.hostName,
            }),
        },
      ]
      if (!discoveryMode) {
        itemsList.push({
          label: t(liveCtxNode.collapsed ? 'common.expand' : 'common.collapse'),
          icon: liveCtxNode.collapsed ? <ChevronRight size={15} /> : <ChevronDown size={15} />,
          onSelect: () => togglePersistedSet(setCollapsedHosts, 'collapsedHosts', liveCtxNode.id),
        })
      }
      itemsList.push({
        label: t('host.editTitle'),
        icon: <Pencil size={15} />,
        separator: true,
        onSelect: () => navigate('/hosts/' + liveCtxNode.hostId + '/edit'),
      })
      return itemsList
    }
    return []
  }, [liveCtxNode, buildRowMenu, discoveryMode, toggleDirNode, togglePersistedSet, toast])

  useEffect(() => {
    if (ctxMenu && (!liveCtxNode || liveCtxItems.length === 0)) {
      setCtxMenu(null)
    }
  }, [ctxMenu, liveCtxNode, liveCtxItems.length])

  const filterMenuItems = useCallback((): MenuItem[] => {
    const filterEntries: readonly [HostTreeFilter, string, number][] = [
      ['all', t('tree.filter.all'), tree.counts.all],
      ['needs', t('tree.filter.needs'), tree.counts.needs],
      ['outcomes', t('tree.filter.outcomes'), tree.counts.outcomes],
    ]
    const sortEntries: readonly [HostTreeSortMode, string][] = [
      ['recent', t('tree.sort.recent')],
      ['name', t('tree.sort.name')],
    ]
    return [
      ...filterEntries.map(([id, label, count]) => ({
        label: count > 0 ? `${label} (${count})` : label,
        trail: filter === id ? <Check size={14} aria-hidden="true" /> : undefined,
        onSelect: () => setFilter(id),
      })),
      ...sortEntries.map(([id, label], idx) => ({
        label,
        separator: idx === 0,
        trail: sortMode === id ? <Check size={14} aria-hidden="true" /> : undefined,
        onSelect: () => setSortMode(id),
      })),
    ]
  }, [filter, sortMode, setFilter, setSortMode, tree.counts.all, tree.counts.needs, tree.counts.outcomes])

  const activeFilterCount =
    filter === 'needs' ? tree.counts.needs : filter === 'outcomes' ? tree.counts.outcomes : 0

  return (
    <div
      className={'wb-tree' + (tree.singleHostMode ? ' is-single-host' : '')}
      data-testid="host-project-tree"
      data-virtualized={win.virtualized ? '1' : '0'}
      data-single-host={tree.singleHostMode ? '1' : '0'}
      data-sort-mode={sortMode}
    >
      <div className="wb-tree-controls">
        <div className="wb-tree-search-row">
          <div className="wb-tree-search-wrap">
            <Search size={13} aria-hidden="true" className="wb-tree-search-ico" />
            <input
              type="search"
              className={'wb-tree-search' + (query ? ' has-query' : '') + (filter !== 'all' ? ' is-filtered' : '')}
              value={query}
              placeholder={t('tree.searchPlaceholder')}
              onChange={(e) => onQuery(e.target.value)}
            />
            <div className="wb-tree-search-right">
              {query && (
                <button
                  type="button"
                  className="wb-tree-search-clear"
                  aria-label={t('tree.clearSearch')}
                  onClick={() => onQuery('')}
                >
                  <X size={13} aria-hidden="true" />
                </button>
              )}
              <Menu
                label={t('wb.filterLabel')}
                heading={t('wb.filterLabel')}
                items={filterMenuItems}
                button={(open, toggle) => (
                  <button
                    type="button"
                    className={'wb-tree-filter-trigger' + (filter !== 'all' ? ' is-filtered' : '') + (open ? ' is-open' : '')}
                    aria-haspopup="menu"
                    aria-expanded={open}
                    aria-label={t('wb.filterLabel')}
                    title={t('wb.filterLabel')}
                    onClick={toggle}
                  >
                    <SlidersHorizontal size={13} aria-hidden="true" />
                    {filter !== 'all' && (
                      <span className="wb-tree-filter-count">{activeFilterCount}</span>
                    )}
                  </button>
                )}
              />
            </div>
          </div>
          {showNew && (
            <button
              type="button"
              className="icon-btn wb-tree-new-btn"
              title={t('newAgent.title')}
              aria-label={t('newAgent.title')}
              onClick={() => askNewAgent()}
            >
              <Plus size={15} aria-hidden="true" />
            </button>
          )}
          {searchRowTrailing}
        </div>
      </div>

      <div
        className="wb-tree-scroll"
        ref={scrollRef}
        onScroll={(e) => setScrollTop(e.currentTarget.scrollTop)}
        onPointerEnter={(e) => {
          if (e.pointerType === 'mouse' || e.pointerType === 'pen') {
            setFinePointerInside(true)
          }
        }}
        onPointerLeave={(e) => {
          if (e.pointerType === 'mouse' || e.pointerType === 'pen') {
            setFinePointerInside(false)
          }
        }}
        onTouchStart={() => {
          clearTouchReleaseTimer()
          setTouchPressed(true)
        }}
        onTouchEnd={() => {
          clearTouchReleaseTimer()
          touchReleaseTimerRef.current = setTimeout(() => {
            touchReleaseTimerRef.current = null
            setTouchPressed(false)
          }, 250)
        }}
        onTouchCancel={() => {
          clearTouchReleaseTimer()
          touchReleaseTimerRef.current = setTimeout(() => {
            touchReleaseTimerRef.current = null
            setTouchPressed(false)
          }, 250)
        }}
        role="tree"
        aria-label={t('wb.view.tree')}
      >
        {tree.nodes.length === 0 ? (
          <p className="wb-tree-empty">{t('tree.empty')}</p>
        ) : (
          <div style={win.virtualized ? { minHeight: win.totalHeightPx } : undefined}>
            {win.topSpacerPx > 0 && <div style={{ height: win.topSpacerPx }} aria-hidden="true" />}
            {visibleNodes.map((node, visIdx) => {
              const globalIdx = win.startIndex + visIdx
              const prevNode = globalIdx > 0 ? tree.nodes[globalIdx - 1] : null
              if (node.kind === 'host') {
                const hostLongPress = makeLongPressHandlers((x, y, el) =>
                  setCtxMenu({
                    kind: 'host',
                    id: node.id,
                    anchor: new DOMRect(x, y, 0, 0),
                    el,
                  }),
                )
                return (
                  <button
                    key={node.id}
                    type="button"
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    className="wb-tree-row wb-tree-host"
                    onClick={() => togglePersistedSet(setCollapsedHosts, 'collapsedHosts', node.id)}
                    onContextMenu={(e) => {
                      if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                      e.preventDefault()
                      setCtxMenu({
                        kind: 'host',
                        id: node.id,
                        anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                        el: e.currentTarget,
                      })
                    }}
                    {...hostLongPress}
                  >
                    <span className="wb-tree-chev" aria-hidden="true">
                      {node.collapsed ? <ChevronRight size={12} /> : <ChevronDown size={12} />}
                    </span>
                    <Server size={12} aria-hidden="true" className="wb-tree-host-ico" />
                    <span className="wb-tree-label">{node.hostName}</span>
                    {node.needsCount > 0 && <span className="wb-tree-badge is-ask">{node.needsCount}</span>}
                    {node.outcomeCount > 0 && <span className="wb-tree-badge is-outcome">{node.outcomeCount}</span>}
                  </button>
                )
              }
              if (node.kind === 'dormant_group') {
                const marginCls =
                  globalIdx === 0 ? ' is-top-row' : prevNode?.kind === 'host' ? ' is-after-host' : ''
                return (
                  <button
                    key={node.id}
                    type="button"
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    className={'wb-tree-row wb-tree-dormant-group' + marginCls}
                    onClick={() => toggleDormantGroup(node)}
                  >
                    <span className="wb-tree-chev" aria-hidden="true">
                      {node.collapsed ? <ChevronRight size={12} /> : <ChevronDown size={12} />}
                    </span>
                    <span className="wb-tree-label">{t('tree.dormantProjects', { n: node.dirCount })}</span>
                  </button>
                )
              }
              if (node.kind === 'more_sessions') {
                return (
                  <button
                    key={node.id}
                    type="button"
                    role="treeitem"
                    aria-expanded={node.expanded}
                    className="wb-tree-row wb-tree-more-group"
                    onClick={() => togglePersistedSet(setExpandedMoreDirs, 'expandedMoreDirs', node.id)}
                  >
                    <span className="wb-tree-chev" aria-hidden="true">
                      {node.expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                    </span>
                    <span className="wb-tree-label">
                      {t(node.expanded ? 'tree.showLessSessions' : 'tree.showMoreSessions', { n: node.hiddenCount })}
                    </span>
                  </button>
                )
              }
              if (node.kind === 'dir') {
                const dirMarginCls =
                  globalIdx === 0
                    ? ' is-top-row'
                    : prevNode?.kind === 'host' || prevNode?.kind === 'dormant_group'
                      ? ' is-after-host'
                      : ''
                const showBranchPill =
                  !!node.worktreeBranch && node.worktreeBranch !== node.dirLabel
                const dirTooltip = node.isLinkedWorktree
                  ? [
                      node.dirPath,
                      node.worktreeBranch ? t('tree.worktreeBranchTip', { branch: node.worktreeBranch }) : '',
                      node.worktreeMainDir ? t('tree.worktreeMainTip', { main: node.worktreeMainDir }) : '',
                    ]
                      .filter(Boolean)
                      .join('\n')
                  : node.dirPath
                const dirLongPress = makeLongPressHandlers(
                  (x, y, el) =>
                    setCtxMenu({
                      kind: 'dir',
                      id: node.id,
                      anchor: new DOMRect(x, y, 0, 0),
                      el,
                    }),
                  (target) => target instanceof Element && Boolean(target.closest('.wb-tree-dir-new')),
                )
                return (
                  <div
                    key={node.id}
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    onContextMenu={(e) => {
                      if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                      e.preventDefault()
                      setCtxMenu({
                        kind: 'dir',
                        id: node.id,
                        anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                        el: e.currentTarget,
                      })
                    }}
                    {...dirLongPress}
                    className={
                      'wb-tree-row wb-tree-dir' +
                      dirMarginCls +
                      (node.collapsed ? ' is-collapsed' : '') +
                      (node.isLinkedWorktree ? ' is-worktree' : '') +
                      (node.isDormant ? ' is-dormant' : '')
                    }
                  >
                    <button
                      type="button"
                      className="wb-tree-dir-main"
                      title={dirTooltip}
                      onClick={() => toggleDirNode(node)}
                    >
                      <span className="wb-tree-chev" aria-hidden="true">
                        {node.collapsed ? <ChevronRight size={12} /> : <ChevronDown size={12} />}
                      </span>
                      {node.isLinkedWorktree ? (
                        <GitFork size={13} aria-hidden="true" className="wb-tree-dir-ico is-worktree" />
                      ) : (
                        <Folder size={13} aria-hidden="true" className="wb-tree-dir-ico" />
                      )}
                      <span className="wb-tree-label">{node.dirLabel}</span>
                      {showBranchPill && (
                        <span className="wb-tree-dir-branch">{node.worktreeBranch}</span>
                      )}
                    </button>
                    <span className="wb-tree-dir-trail">
                      {node.collapsed && (
                        <>
                          {node.needsCount > 0 ? (
                            <span className="wb-tree-badge is-ask">{node.needsCount}</span>
                          ) : node.outcomeCount > 0 ? (
                            <span className="wb-tree-dot is-outcome" aria-hidden="true" />
                          ) : node.runningCount > 0 ? (
                            <span className="wb-tree-spinner" aria-hidden="true" />
                          ) : null}
                          <span className="wb-tree-dir-count">{node.totalCount}</span>
                        </>
                      )}
                      <button
                        type="button"
                        className="icon-btn wb-tree-dir-new"
                        title={t('tree.newInDir', { dir: node.dirLabel })}
                        aria-label={t('tree.newInDir', { dir: node.dirLabel })}
                        onClick={(e) => {
                          e.stopPropagation()
                          askNewAgent({
                            hostId: node.hostId,
                            hostName: node.hostName,
                            dir: node.dirPath,
                            skipCurrentDir: true,
                          })
                        }}
                      >
                        <Plus size={13} aria-hidden="true" />
                      </button>
                    </span>
                  </div>
                )
              }
              if (node.kind === 'idle_group') {
                return (
                  <button
                    key={node.id}
                    type="button"
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    className="wb-tree-row wb-tree-idle-group"
                    onClick={() => togglePersistedSet(setExpandedIdleGroups, 'expandedIdleGroups', node.id)}
                  >
                    <span className="wb-tree-chev" aria-hidden="true">
                      {node.collapsed ? <ChevronRight size={12} /> : <ChevronDown size={12} />}
                    </span>
                    <span className="wb-tree-label">{t('tree.idleGroup', { n: node.count })}</span>
                  </button>
                )
              }
              if (node.kind === 'child_idle_group') {
                return (
                  <button
                    key={node.id}
                    type="button"
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    className={'wb-tree-row wb-tree-child-idle-group' + (node.isLastChild ? ' is-last-child' : '')}
                    onClick={() => togglePersistedSet(setExpandedChildIdleGroups, 'expandedChildIdleGroups', node.id)}
                  >
                    <span className="wb-tree-child-idle-pill">
                      <span className="wb-tree-chev" aria-hidden="true">
                        {node.collapsed ? <ChevronRight size={11} /> : <ChevronDown size={11} />}
                      </span>
                      <span className="wb-tree-label">{t('tree.childIdleGroup', { n: node.count })}</span>
                    </span>
                  </button>
                )
              }
              const it = node.item
              const gitBadge = node.isOutcome ? formatGitLandedBadge(it.gitLanded) : null
              const bgInd =
                !node.isHardAsk && !node.isRunning && !node.isOutcome && node.bgIndicator?.kind === 'running'
                  ? node.bgIndicator
                  : null
              const hasBgRunning = node.bgIndicator?.kind === 'running' || it.bg === 'running'
              const isDead = Boolean(it.exited || it.lost)
              const bgTooltip = bgInd ? bgInd.note || t('tree.bgRunningTip', { n: bgInd.count }) : ''
              const sessionTooltip =
                bgTooltip && !node.tooltipText.includes(bgTooltip)
                  ? `${node.tooltipText} — ${bgTooltip}`
                  : node.tooltipText
              const ageText =
                !node.isHardAsk && !node.isRunning && !node.isOutcome && !bgInd
                  ? formatTreeShortAgo(it.since || it.createdAt, nowMs)
                  : ''
              const rowMenu = buildRowMenu(node)
              const hasRowMenu = rowMenu.some(Boolean)
              const sessionLongPress = makeLongPressHandlers(
                (x, y, el) => {
                  if (!hasRowMenu) return
                  setCtxMenu({
                    kind: 'session',
                    key: node.key,
                    anchor: new DOMRect(x, y, 0, 0),
                    el,
                  })
                },
                (target) =>
                  target instanceof Element && Boolean(target.closest('.wb-tree-menu, .wb-tree-expand')),
              )
              return (
                <div
                  key={node.id}
                  role="treeitem"
                  aria-selected={!!it.current}
                  aria-current={it.current ? 'true' : undefined}
                  onContextMenu={(e) => {
                    if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                    const itemsList = rowMenu.filter(Boolean) as MenuItem[]
                    if (!itemsList.length) return
                    e.preventDefault()
                    setCtxMenu({
                      kind: 'session',
                      key: node.key,
                      anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                      el: e.currentTarget,
                    })
                  }}
                  {...sessionLongPress}
                  className={
                    'wb-tree-row wb-tree-session' +
                    (node.hasChildren ? ' has-children' : '') +
                    (node.isChild ? ' is-child' : '') +
                    (node.isChild && node.isLastChild ? ' is-last-child' : '') +
                    (it.current ? ' is-current' : '') +
                    (it.inSplit ? ' is-split' : '') +
                    (node.isRunning ? ' is-running' : '') +
                    (node.isHardAsk ? ' is-ask' : '') +
                    (node.isSnoozed ? ' is-snoozed' : '') +
                    (hasBgRunning ? ' has-bg-running' : '') +
                    (isDead ? ' is-dead' : '')
                  }
                >
                  {node.hasChildren && (
                    <button
                      type="button"
                      className="wb-tree-expand"
                      aria-expanded={!node.childrenCollapsed}
                      aria-label={node.childrenCollapsed ? t('tree.expand') : t('tree.collapse')}
                      onClick={(e) => {
                        e.stopPropagation()
                        togglePersistedSet(setCollapsedParents, 'collapsedParents', node.key)
                      }}
                    >
                      {node.childrenCollapsed ? <ChevronRight size={12} aria-hidden="true" /> : <ChevronDown size={12} aria-hidden="true" />}
                    </button>
                  )}
                  <button
                    type="button"
                    className="wb-tree-session-main"
                    title={sessionTooltip}
                    onClick={(e) => {
                      const how = e.metaKey || e.ctrlKey ? 'tab' : e.altKey ? 'split' : undefined
                      onSelect(node.key, how)
                    }}
                  >
                    <span className="wb-tree-agent-ico">
                      <AgentIcon program={it.program} size={13} bare />
                    </span>
                    <span className="wb-tree-session-text">
                      <span className="wb-tree-session-title">{node.displayTitle}</span>
                      {node.inlineDetail && (
                        <span className="wb-tree-session-detail">{node.inlineDetail}</span>
                      )}
                    </span>
                    {node.foldedChildAskCount > 0 && (
                      <span className="wb-tree-child-badge is-ask">
                        {t('inbox.childAskCount', { n: node.foldedChildAskCount })}
                      </span>
                    )}
                    {node.foldedChildAskCount === 0 && node.foldedChildRunningCount > 0 && (
                      <span className="wb-tree-child-badge is-running">
                        {t('inbox.childRunningCount', { n: node.foldedChildRunningCount })}
                      </span>
                    )}
                    {gitBadge && (
                      <span className={'wb-tree-git is-' + gitBadge.tone} title={renderGitLabel(gitBadge)}>
                        <GitBranch size={11} aria-hidden="true" />
                      </span>
                    )}
                    {node.isHardAsk ? (
                      <span className="wb-tree-dot is-ask" aria-hidden="true" />
                    ) : node.isRunning ? (
                      <span className="wb-tree-spinner" aria-hidden="true" />
                    ) : node.isOutcome ? (
                      <span className="wb-tree-dot is-outcome" aria-hidden="true" />
                    ) : bgInd ? (
                      <span
                        className={'wb-tree-bg-ind is-' + bgInd.kind}
                        title={bgTooltip}
                        aria-label={bgTooltip}
                      >
                        <SquareTerminal size={12} aria-hidden="true" />
                        {bgInd.count > 1 ? <span>{bgInd.count}</span> : null}
                      </span>
                    ) : ageText ? (
                      <span className="wb-tree-age">{ageText}</span>
                    ) : null}
                  </button>
                  {rowMenu.some(Boolean) && (
                    <span className="wb-tree-menu" onClick={(e) => e.stopPropagation()}>
                      <Menu
                        label={t('common.more')}
                        items={() => rowMenu}
                        onOpenChange={(open) => handleRowMenuOpenChange(node.key, open)}
                        button={(open, toggle) => (
                          <button
                            type="button"
                            className="icon-btn wb-tree-menu-btn"
                            aria-label={t('common.more')}
                            aria-expanded={open}
                            aria-haspopup="menu"
                            onClick={toggle}
                          >
                            <MoreHorizontal size={14} aria-hidden="true" />
                          </button>
                        )}
                      />
                    </span>
                  )}
                </div>
              )
            })}
            {win.bottomSpacerPx > 0 && <div style={{ height: win.bottomSpacerPx }} aria-hidden="true" />}
          </div>
        )}
      </div>
      {ctxMenu && liveCtxNode && liveCtxItems.length > 0 && (
        <MenuLayer
          label={t('common.more')}
          heading={liveCtxHeading}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.el}
          items={liveCtxItems}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </div>
  )
})
