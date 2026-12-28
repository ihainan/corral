import { Check, ChevronDown, ChevronRight, Folder, GitBranch, MoreHorizontal, Pause, Play, Plus, Search, Server, SlidersHorizontal, X } from 'lucide-react'
import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Menu, type MenuItem } from '../components/ui'
import { t } from '../i18n'
import { AgentIcon } from './agentIcons'
import {
  VIRTUAL_TREE_THRESHOLD,
  buildHostProjectTree,
  computeVirtualTreeWindow,
  shortTreeDirLabel,
  type HostTreeAgentInput,
  type HostTreeFilter,
  type HostTreeFlatNode,
} from './hostTreePolicy'
import { formatGitLandedBadge, type GitLandedBadge } from './inboxPolicy'
import { askNewAgent } from './newAgent'

export interface HostProjectTreeProps {
  items: readonly HostTreeAgentInput[]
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
const TREE_SESSION_SUB_HEIGHT = 40
const TREE_COARSE_HEADER_HEIGHT = 40
const TREE_COARSE_SESSION_HEIGHT = 44
const TREE_COARSE_SESSION_SUB_HEIGHT = 52

const TREE_SUB_BRAND_NOISE = new Set([
  'claude',
  'claude code',
  'antigravity',
  'agy',
  'codex',
  'openai codex',
  'opencode',
  'devin',
  'pi',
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

function formatTreeSessionSub(where: string | undefined, dirPath: string, title: string, program?: string): string {
  const raw = (where ?? '').trim()
  if (!raw) return ''
  const titleNorm = title.trim().toLowerCase()
  const progNorm = (program ?? '').trim().toLowerCase()
  if (raw.toLowerCase() === titleNorm) return ''
  const dirNorm = dirPath.trim().replace(/\/+$/, '').toLowerCase()
  const dirBase = dirNorm.split('/').filter(Boolean).pop() ?? ''
  const dirShort = shortTreeDirLabel(dirPath).trim().toLowerCase()
  const isNoiseSeg = (seg: string) => {
    const s = seg.trim().replace(/\/+$/, '').toLowerCase()
    if (!s) return true
    if (s === titleNorm || (progNorm && s === progNorm)) return true
    if (TREE_SUB_BRAND_NOISE.has(s) || TREE_SUB_SHELL_NOISE.has(s)) return true
    if (/^\d+$/.test(s)) return true
    if (/^(?:term|pane|tab|ws|w|p)\d+$/i.test(s)) return true
    if (/^[a-z0-9_-]{1,2}$/i.test(s)) return true
    if (dirNorm && dirNorm !== '~' && dirNorm !== '/' && (s === dirNorm || s === dirShort || (dirBase && s === dirBase))) {
      return true
    }
    return false
  }
  const parts = raw.includes(' · ') ? raw.split(' · ') : [raw]
  const kept = parts.map((p) => p.trim()).filter((seg) => !isNoiseSeg(seg))
  return kept.join(' · ')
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
  const [scrollTop, setScrollTop] = useState(0)
  const [viewportHeight, setViewportHeight] = useState(600)
  const [nowMs, setNowMs] = useState(() => Date.now())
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
        collapsedHosts,
        collapsedDirs,
        collapsedParents,
        expandedIdleGroups,
      }),
    [items, filter, query, nowMs, collapsedHosts, collapsedDirs, collapsedParents, expandedIdleGroups],
  )

  const dirsWithChildren = useMemo(() => {
    const set = new Set<string>()
    for (const node of tree.nodes) {
      if (node.kind === 'session' && node.hasChildren) {
        set.add(`${node.hostId}\0${node.dirPath}`)
      }
    }
    return set
  }, [tree.nodes])

  const rowHeights = useMemo(() => {
    const headerH = coarsePointer ? TREE_COARSE_HEADER_HEIGHT : TREE_HEADER_HEIGHT
    const sessH = coarsePointer ? TREE_COARSE_SESSION_HEIGHT : TREE_SESSION_HEIGHT
    const sessSubH = coarsePointer ? TREE_COARSE_SESSION_SUB_HEIGHT : TREE_SESSION_SUB_HEIGHT
    return tree.nodes.map((node, idx) => {
      if (node.kind === 'dir') {
        const prev = idx > 0 ? tree.nodes[idx - 1] : null
        return headerH + (prev?.kind === 'host' ? 2 : 6)
      }
      if (node.kind !== 'session') return headerH
      const sub = formatTreeSessionSub(node.item.where, node.dirPath, node.item.title, node.item.program)
      return sub ? sessSubH : sessH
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
    <div className="wb-tree" data-testid="host-project-tree" data-virtualized={win.virtualized ? '1' : '0'}>
      <div className="wb-tree-controls">
        <div className="wb-tree-search-row">
          <div className="wb-tree-search-wrap">
            <Search size={13} aria-hidden="true" className="wb-tree-search-ico" />
            <input
              type="search"
              className="wb-tree-search"
              value={query}
              placeholder={t('tree.searchPlaceholder')}
              onChange={(e) => onQuery(e.target.value)}
            />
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
          </div>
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
                <SlidersHorizontal size={12} aria-hidden="true" />
                <span className="wb-tree-filter-trigger-label">{t('wb.filterLabel')}</span>
                {filter !== 'all' && (
                  <span className="wb-tree-filter-count">{activeFilterCount}</span>
                )}
              </button>
            )}
          />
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
            {visibleNodes.map((node) => {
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
                    {node.collapsed ? <ChevronRight size={12} aria-hidden="true" /> : <ChevronDown size={12} aria-hidden="true" />}
                    <Server size={12} aria-hidden="true" className="wb-tree-host-ico" />
                    <span className="wb-tree-label">{node.hostName}</span>
                    {node.needsCount > 0 && <span className="wb-tree-badge is-ask">{node.needsCount}</span>}
                    {node.outcomeCount > 0 && <span className="wb-tree-badge is-outcome">{node.outcomeCount}</span>}
                  </button>
                )
              }
              if (node.kind === 'dir') {
                return (
                  <button
                    key={node.id}
                    type="button"
                    role="treeitem"
                    aria-expanded={!node.collapsed}
                    className="wb-tree-row wb-tree-dir"
                    title={node.dirPath}
                    onClick={() => toggleSet(setCollapsedDirs, node.id)}
                  >
                    {node.collapsed ? <ChevronRight size={12} aria-hidden="true" /> : <ChevronDown size={12} aria-hidden="true" />}
                    <Folder size={12} aria-hidden="true" className="wb-tree-dir-ico" />
                    <span className="wb-tree-label">{node.dirLabel}</span>
                    {node.needsCount > 0 && <span className="wb-tree-badge is-ask">{node.needsCount}</span>}
                  </button>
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
                    {node.collapsed ? <ChevronRight size={12} aria-hidden="true" /> : <ChevronDown size={12} aria-hidden="true" />}
                    <span className="wb-tree-label">{t('tree.idleGroup', { n: node.count })}</span>
                  </button>
                )
              }
              const it = node.item
              const gitBadge = node.isOutcome ? formatGitLandedBadge(it.gitLanded) : null
              const statusDotCls = node.isHardAsk
                ? 'is-ask'
                : node.isOutcome
                  ? 'is-outcome'
                  : node.isRunning
                    ? 'is-running'
                    : ''
              const dirHasExpand = dirsWithChildren.has(`${node.hostId}\0${node.dirPath}`)
              const subText = formatTreeSessionSub(it.where, node.dirPath, it.title, it.program)
              const rowMenu = buildRowMenu(node)
              return (
                <div
                  key={node.id}
                  role="treeitem"
                  aria-selected={!!it.current}
                  aria-current={it.current ? 'true' : undefined}
                  className={
                    'wb-tree-row wb-tree-session' +
                    (dirHasExpand ? ' has-expand-col' : '') +
                    (subText ? ' has-sub' : '') +
                    (node.isChild ? ' is-child' : '') +
                    (it.current ? ' is-current' : '') +
                    (it.inSplit ? ' is-split' : '') +
                    (node.isSnoozed ? ' is-snoozed' : '')
                  }
                >
                  {node.hasChildren ? (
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
                  ) : dirHasExpand ? (
                    <span className="wb-tree-expand-spacer" aria-hidden="true" />
                  ) : null}
                  <button
                    type="button"
                    className="wb-tree-session-main"
                    onClick={(e) => {
                      const how = e.metaKey || e.ctrlKey ? 'tab' : e.altKey ? 'split' : undefined
                      onSelect(node.key, how)
                    }}
                  >
                    <AgentIcon program={it.program} size={13} bare />
                    <span className="wb-tree-session-text">
                      <span className="wb-tree-session-title">{it.title}</span>
                      {subText && <span className="wb-tree-session-sub">{subText}</span>}
                    </span>
                    {statusDotCls && <span className={'wb-tree-dot ' + statusDotCls} aria-hidden="true" />}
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
    </div>
  )
})
