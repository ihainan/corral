import { Check, ChevronDown, ChevronRight, Folder, GitBranch, GitFork, MoreHorizontal, Pause, Play, Plus, Search, Server, SlidersHorizontal, SquareTerminal, X } from 'lucide-react'
import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Menu, MenuLayer, type MenuItem } from '../components/ui'
import { t } from '../i18n'
import { AgentIcon } from './agentIcons'
import {
  VIRTUAL_TREE_THRESHOLD,
  buildHostProjectTree,
  computeVirtualTreeWindow,
  formatTreeShortAgo,
  type HostTreeAgentInput,
  type HostTreeFilter,
  type HostTreeFlatNode,
} from './hostTreePolicy'
import { formatGitLandedBadge, type GitLandedBadge } from './inboxPolicy'
import { askNewAgent } from './newAgent'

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
}

const TREE_HEADER_HEIGHT = 28
const TREE_SESSION_HEIGHT = 28
const TREE_COARSE_HEADER_HEIGHT = 40
const TREE_COARSE_SESSION_HEIGHT = 44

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
}: HostProjectTreeProps) {
  const [filter, setFilter] = useState<HostTreeFilter>('all')
  const [collapsedHosts, setCollapsedHosts] = useState<Set<string>>(() => new Set())
  const [collapsedDirs, setCollapsedDirs] = useState<Set<string>>(() => new Set())
  const [collapsedParents, setCollapsedParents] = useState<Set<string>>(() => new Set())
  const [expandedIdleGroups, setExpandedIdleGroups] = useState<Set<string>>(() => new Set())
  const [expandedChildIdleGroups, setExpandedChildIdleGroups] = useState<Set<string>>(() => new Set())
  const [scrollTop, setScrollTop] = useState(0)
  const [viewportHeight, setViewportHeight] = useState(600)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [ctxMenu, setCtxMenu] = useState<{ node: Extract<HostTreeFlatNode, { kind: 'session' }>; anchor: DOMRect; el: HTMLElement | null } | null>(null)
  const [coarsePointer, setCoarsePointer] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(pointer: coarse)').matches
      : false,
  )
  const scrollRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const id = setInterval(() => setNowMs(Date.now()), 30000)
    return () => clearInterval(id)
  }, [])

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(pointer: coarse)')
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

  const tree = useMemo(
    () =>
      buildHostProjectTree(items, {
        filter,
        query,
        nowMs,
        totalHosts: totalHostCount,
        collapsedHosts,
        collapsedDirs,
        collapsedParents,
        expandedIdleGroups,
        expandedChildIdleGroups,
      }),
    [items, filter, query, nowMs, totalHostCount, collapsedHosts, collapsedDirs, collapsedParents, expandedIdleGroups, expandedChildIdleGroups],
  )

  const rowHeights = useMemo(() => {
    const headerH = coarsePointer ? TREE_COARSE_HEADER_HEIGHT : TREE_HEADER_HEIGHT
    const sessH = coarsePointer ? TREE_COARSE_SESSION_HEIGHT : TREE_SESSION_HEIGHT
    return tree.nodes.map((node, idx) => {
      if (node.kind === 'dir') {
        const prev = idx > 0 ? tree.nodes[idx - 1] : null
        if (!prev) return headerH
        return headerH + (prev.kind === 'host' ? 2 : 6)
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

  const toggleSet = useCallback(
    (setter: React.Dispatch<React.SetStateAction<Set<string>>>, id: string) => {
      setter((prev) => {
        const next = new Set(prev)
        if (next.has(id)) next.delete(id)
        else next.add(id)
        return next
      })
    },
    [],
  )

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

  const filterMenuItems = useCallback((): MenuItem[] => {
    const entries: readonly [HostTreeFilter, string, number][] = [
      ['all', t('tree.filter.all'), tree.counts.all],
      ['needs', t('tree.filter.needs'), tree.counts.needs],
      ['outcomes', t('tree.filter.outcomes'), tree.counts.outcomes],
    ]
    return entries.map(([id, label, count]) => ({
      label: count > 0 ? `${label} (${count})` : label,
      trail: filter === id ? <Check size={14} aria-hidden="true" /> : undefined,
      onSelect: () => setFilter(id),
    }))
  }, [filter, tree.counts.all, tree.counts.needs, tree.counts.outcomes])

  const activeFilterCount =
    filter === 'needs' ? tree.counts.needs : filter === 'outcomes' ? tree.counts.outcomes : 0

  return (
    <div
      className={'wb-tree' + (tree.singleHostMode ? ' is-single-host' : '')}
      data-testid="host-project-tree"
      data-virtualized={win.virtualized ? '1' : '0'}
      data-single-host={tree.singleHostMode ? '1' : '0'}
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
        </div>
      </div>

      <div
        className="wb-tree-scroll"
        ref={scrollRef}
        onScroll={(e) => setScrollTop(e.currentTarget.scrollTop)}
        role="tree"
        aria-label={t('wb.view.tree')}
      >
        {tree.nodes.length === 0 ? (
          <p className="wb-tree-empty">{t('tree.empty')}</p>
        ) : (
          <div style={win.virtualized ? { minHeight: win.totalHeightPx } : undefined}>
            {win.topSpacerPx > 0 && <div style={{ height: win.topSpacerPx }} aria-hidden="true" />}
            {visibleNodes.map((node, visIdx) => {
              if (node.kind === 'host') {
                return (
                  <button
                    key={node.id}
                    type="button"
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    className="wb-tree-row wb-tree-host"
                    onClick={() => toggleSet(setCollapsedHosts, node.id)}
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
              if (node.kind === 'dir') {
                const globalIdx = win.startIndex + visIdx
                const prevNode = globalIdx > 0 ? tree.nodes[globalIdx - 1] : null
                const dirMarginCls =
                  globalIdx === 0 ? ' is-top-row' : prevNode?.kind === 'host' ? ' is-after-host' : ''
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
                return (
                  <div
                    key={node.id}
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    className={'wb-tree-row wb-tree-dir' + dirMarginCls + (node.collapsed ? ' is-collapsed' : '') + (node.isLinkedWorktree ? ' is-worktree' : '')}
                  >
                    <button
                      type="button"
                      className="wb-tree-dir-main"
                      title={dirTooltip}
                      onClick={() => toggleSet(setCollapsedDirs, node.id)}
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
                    onClick={() => toggleSet(setExpandedIdleGroups, node.id)}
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
                    onClick={() => toggleSet(setExpandedChildIdleGroups, node.id)}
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
              const bgInd = !node.isHardAsk && !node.isRunning && !node.isOutcome ? node.bgIndicator : null
              const bgTooltip = bgInd
                ? bgInd.kind === 'stale'
                  ? bgInd.note
                    ? `${t('tree.bgStaleTip')} · ${bgInd.note}`
                    : t('tree.bgStaleTip')
                  : bgInd.note || t('tree.bgRunningTip', { n: bgInd.count })
                : ''
              const sessionTooltip =
                bgTooltip && !node.tooltipText.includes(bgTooltip)
                  ? `${node.tooltipText} — ${bgTooltip}`
                  : node.tooltipText
              const ageText =
                !node.isHardAsk && !node.isRunning && !node.isOutcome && !bgInd
                  ? formatTreeShortAgo(it.since || it.createdAt, nowMs)
                  : ''
              const rowMenu = buildRowMenu(node)
              return (
                <div
                  key={node.id}
                  role="treeitem"
                  aria-selected={!!it.current}
                  aria-current={it.current ? 'true' : undefined}
                  onContextMenu={(e) => {
                    if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                    const items = rowMenu.filter(Boolean) as MenuItem[]
                    if (!items.length) return
                    e.preventDefault()
                    setCtxMenu({
                      node,
                      anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                      el: e.currentTarget,
                    })
                  }}
                  className={
                    'wb-tree-row wb-tree-session' +
                    (node.hasChildren ? ' has-children' : '') +
                    (node.isChild ? ' is-child' : '') +
                    (node.isChild && node.isLastChild ? ' is-last-child' : '') +
                    (it.current ? ' is-current' : '') +
                    (it.inSplit ? ' is-split' : '') +
                    (node.isRunning ? ' is-running' : '') +
                    (node.isHardAsk ? ' is-ask' : '') +
                    (node.isSnoozed ? ' is-snoozed' : '')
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
                        toggleSet(setCollapsedParents, node.key)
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
      {ctxMenu && (
        <MenuLayer
          label={t('common.more')}
          heading={ctxMenu.node.displayTitle}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.el}
          items={buildRowMenu(ctxMenu.node).filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </div>
  )
})
