import { Fragment, useEffect, useRef, useState, type ReactNode } from 'react'
import { ArrowLeftRight, ArrowUpDown, BookmarkCheck, ChevronDown, Columns2, ExternalLink, Link2, ListPlus, RotateCcw, Rows2, X } from 'lucide-react'
import { t, type I18nKey } from '../i18n'
import { local, session, userStorageKey } from '../storage'
import { AgentIcon } from '../terminal/agentIcons'
import type { AgentStatusMark } from '../terminal/sideState'
import {
  deserializeWorkspace,
  flattenWorkspaceTabs,
  serializeWorkspace,
  type AgentWorkspaceState,
  type SplitDirection,
} from '../terminal/agentTabPolicy'
import { isDraftTabKey } from '../terminal/draftTabPolicy'
import { showFront, useTabDrag, useTabSlide } from '../terminal/tabDrag'
import { copyText, isCoarse, MenuLayer, useToast, type MenuItem } from '../components/ui'
import { openInNewTab } from '../components/AppLink'

// The agents' page's tabs (11-24, plans/agent-tabs.md) evolved into a VS Code-style
// editor group workspace (Phase 1: up to 2 groups, horizontal or vertical split).
// Each group maintains its own tab bar and active tab; closing a tab only stops
// showing it while its agent keeps running.

export type AgentTab = {
  id: string // (the tab's own: kept as the agent in it changes)
  key: string // (its agent's entry key: outlasts a session, as after a gateway restart)
  s: string // (the session it was last found in)
  pane?: string
  // Legacy v1 fields — stripped upon migration into editor groups.
  split?: string
  focus?: 'primary' | 'secondary'
  title?: string // (as last shown: what the tab says once its agent is gone)
  program?: string
  preview?: boolean // (true for the single preview/unpinned tab in its group; omitted for normal tabs)
}

// Kept in the browser, of one account: the workspace shared by its windows, the
// focused tab id also mirrored to sessionStorage for per-window restoration and
// command palette inspection.
const TABS_KEY = 'corral.agentTabs'
const FRONT_KEY = 'corral.agentFront'
const VIEW_KEY = 'corral.agentViewState'
const LEGACY_SPLIT_DIR_KEY = 'corral.convoSplitDir'
const LEGACY_SPLIT_PCT_KEY = 'corral.convoSplitPct'
const LEGACY_SPLIT_PCT_V_KEY = 'corral.convoSplitPctV'

export const newTabId = () => Math.random().toString(36).slice(2, 10)
export const newGroupId = () => 'g-' + Math.random().toString(36).slice(2, 8)
export const readFront = (): string | null => session.get(FRONT_KEY)
export const writeFront = (id: string | null) => (id ? session.set(FRONT_KEY, id) : session.remove(FRONT_KEY))
export const isTabsKey = (k: string | null) => k === userStorageKey(TABS_KEY)

type WindowViewState = {
  focusedGroupId?: string
  fronts?: Record<string, string | null>
}

function readWindowView(): WindowViewState | null {
  try {
    const raw = session.get(VIEW_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object') return null
    return parsed as WindowViewState
  } catch {
    return null
  }
}

export function writeWindowView(state: AgentWorkspaceState<AgentTab>) {
  const fronts: Record<string, string | null> = {}
  for (const g of state.groups) fronts[g.id] = g.front
  const next = JSON.stringify({ focusedGroupId: state.focusedGroupId, fronts })
  if (session.get(VIEW_KEY) !== next) session.set(VIEW_KEY, next)
}

// Read the persisted editor-group workspace for `user`, automatically migrating
// legacy v1 flat tabs (including per-tab `split`/`focus`, direction, and ratios).
// Returns null when nothing was ever persisted for this account.
export function readWorkspace(
  user: number,
  opts?: { ignoreWindowView?: boolean },
): { state: AgentWorkspaceState<AgentTab>; migrated: boolean } | null {
  const raw = local.get(TABS_KEY)
  if (!raw) return null
  const view = opts?.ignoreWindowView ? null : readWindowView()
  return deserializeWorkspace<AgentTab>(
    raw,
    user,
    {
      frontId: readFront(),
      splitDir: local.get(LEGACY_SPLIT_DIR_KEY),
      splitPctRow: local.get(LEGACY_SPLIT_PCT_KEY),
      splitPctCol: local.get(LEGACY_SPLIT_PCT_V_KEY),
      windowFocusedGroupId: view?.focusedGroupId ?? null,
      windowGroupFronts: view?.fronts ?? null,
    },
    newTabId,
  )
}

export function writeWorkspace(user: number, state: AgentWorkspaceState<AgentTab>): boolean {
  // Draft tabs ("新对话 ×") are ephemeral local-only tabs and must never be
  // persisted as stale remote agent tabs in localStorage.
  const filteredGroups = state.groups
    .map((g) => {
      const keptTabs = g.tabs.filter((t) => !isDraftTabKey(t.key))
      const front = keptTabs.some((t) => t.id === g.front) ? g.front : (keptTabs[0]?.id ?? null)
      return { ...g, tabs: keptTabs, front }
    })
    .filter((g, idx) => idx === 0 || g.tabs.length > 0)
  const focusedGroupId = filteredGroups.some((g) => g.id === state.focusedGroupId)
    ? state.focusedGroupId
    : (filteredGroups[0]?.id ?? state.focusedGroupId)
  const persistState: AgentWorkspaceState<AgentTab> = {
    ...state,
    groups: filteredGroups,
    focusedGroupId,
  }
  const next = JSON.stringify(serializeWorkspace(user, persistState))
  if (local.get(TABS_KEY) === next) return false
  local.set(TABS_KEY, next)
  return true
}

// Flat tab list across all groups (kept for consumers like palette.tsx).
export function readTabs(user: number): AgentTab[] | null {
  const res = readWorkspace(user)
  return res ? flattenWorkspaceTabs(res.state) : null
}

// ⌘T or group "+" button: the quick switcher opened for a new tab — what is
// picked in it next opens in one (in the requested group, if any).
let pickInTab = false
let pickInTabGroup: string | undefined
export const askPickInTab = (groupId?: string) => {
  pickInTab = true
  pickInTabGroup = groupId
}
export const takePickInTab = () => {
  const v = pickInTab
  pickInTab = false
  pickInTabGroup = undefined
  return v
}
export const takePickInTabRequest = (): { inTab: boolean; groupId?: string } => {
  const res = { inTab: pickInTab, groupId: pickInTabGroup }
  pickInTab = false
  pickInTabGroup = undefined
  return res
}
export const dropPickInTab = () => {
  pickInTab = false
  pickInTabGroup = undefined
}
export const OPEN_PICKER = 'corral-open-picker'
export type OpenPickerDetail = { groupId?: string; anchorEl?: HTMLElement | null }
export const dispatchOpenPicker = (detail?: OpenPickerDetail) => {
  if (typeof CustomEvent === 'function' && detail) {
    window.dispatchEvent(new CustomEvent<OpenPickerDetail>(OPEN_PICKER, { detail }))
  } else {
    window.dispatchEvent(new Event(OPEN_PICKER))
  }
}

// Track the count of recently closed tabs in the active AgentsChat workspace so
// Command Palette can expose or hide the "Reopen closed tab" command accurately.
let closedTabsCount = 0
export const getClosedTabsCount = (): number => closedTabsCount
export const setClosedTabsCount = (n: number): void => {
  closedTabsCount = Math.max(0, Math.trunc(n))
}

// How a pick from a list opens: in the preview tab (none said), a new pinned tab, pinned in place, or beside it.
export type PickHow = 'tab' | 'split' | 'pin'
// From a click: ⌘ or Ctrl a new tab, ⌥ or Alt beside it (as Claude Code's desktop app and Slack).
export const howOf = (e: { metaKey: boolean; ctrlKey: boolean; altKey: boolean }): PickHow | undefined => (e.metaKey || e.ctrlKey ? 'tab' : e.altKey ? 'split' : undefined)

// What a tab shows of its agent: its name, program and state, as the side list has them.
const MARK_WORD: Record<Exclude<AgentStatusMark, ''>, I18nKey> = {
  blocked: 'agentTabs.status.blocked',
  working: 'agentTabs.status.working',
  done: 'agentTabs.status.done',
  bg: 'agentTabs.status.bg',
  stale: 'agentTabs.status.stale',
  failed: 'agentTabs.status.failed',
}
const MARK_CLASS: Record<Exclude<AgentStatusMark, ''>, string> = {
  blocked: 'term-tab-wait',
  working: 'term-tab-busy',
  done: 'term-tab-done',
  bg: 'term-tab-bg',
  stale: 'term-tab-stale',
  failed: 'term-tab-failed',
}
const statusWord = (mark: AgentStatusMark, st: string, bgNote?: string) => {
  const base = mark ? t(MARK_WORD[mark]) : st === 'idle' ? t('agentTabs.status.idle') : ''
  return base && bgNote ? `${base} · ${bgNote}` : base
}
export type TabView = { tab: AgentTab; title: string; program?: string; status: string; mark: AgentStatusMark; bgNote?: string; ended: boolean; address: string }

export function AgentTabBar(p: {
  groupId: string
  groupIndex?: number
  groupCount?: number
  isFocused?: boolean
  canSplit?: boolean
  canSplitCol?: boolean
  splitDirection?: SplitDirection
  views: TabView[]
  front: string | null
  onGo: (tab: AgentTab) => void
  onPin: (tab: AgentTab) => void
  onClose: (tab: AgentTab) => void
  onCloseMany: (list: AgentTab[]) => void
  onReopenClosed?: () => void
  canReopenClosed?: boolean
  onMove: (id: string, to: number) => void
  onSplitRight?: (tab: AgentTab) => void
  onSplitDown?: (tab: AgentTab) => void
  onMoveToOther?: (tab: AgentTab) => void
  onExternalDragMove?: (info: { id: string; clientX: number; clientY: number; outsideBar: boolean }) => boolean
  onExternalDragEnd?: (info: { id: string; commit: boolean }) => boolean
  dropInsertIndex?: number | null
  onNew: (anchor?: HTMLElement) => void
  newKey?: string
  extraMenuItems?: (tab: AgentTab) => (MenuItem | null)[]
  endExtra?: ReactNode
}) {
  const toast = useToast()
  const ref = useRef<HTMLElement>(null)
  const ids = p.views.map((v) => v.tab.id)
  const groupCount = p.groupCount ?? 1
  const canSplit = !!p.canSplit
  const canSplitCol = p.canSplitCol !== false
  const { drag, onPointerDown, offset, dragged, moved, dropped } = useTabDrag(
    ref,
    ids,
    p.front ?? '',
    p.onMove,
    canSplit
      ? {
          allowSingle: groupCount > 1,
          onExternalMove: p.onExternalDragMove,
          onExternalEnd: p.onExternalDragEnd,
        }
      : undefined,
  )
  const order = ids.join()
  useTabSlide(ref, order, dropped, !!drag)
  // Tabs beyond either end: that end fades, and the list of them all is at hand (as Firefox's, JetBrains').
  const [fade, setFade] = useState('')
  const draggingRef = useRef(false)
  draggingRef.current = !!drag
  useEffect(() => {
    if (moved.current) {
      moved.current = false
      return
    }
    showFront(ref.current)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [p.front, order, groupCount])
  useEffect(() => {
    const el = ref.current
    if (!el) return
    let lastW = el.clientWidth
    let raf = 0
    const look = () => {
      const l = el.scrollLeft > 1
      const r = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
      setFade((l ? ' fade-l' : '') + (r ? ' fade-r' : ''))
    }
    const onResize = () => {
      look()
      if (el.clientWidth !== lastW) {
        lastW = el.clientWidth
        if (!draggingRef.current) {
          cancelAnimationFrame(raf)
          raf = requestAnimationFrame(() => {
            showFront(el)
            look()
          })
        }
      }
    }
    const onWheel = (e: WheelEvent) => {
      if (el.scrollWidth <= el.clientWidth + 1 || e.ctrlKey) return
      if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
        e.preventDefault()
        el.scrollLeft += e.deltaY
      }
    }
    look()
    el.addEventListener('scroll', look, { passive: true })
    el.addEventListener('wheel', onWheel, { passive: false })
    const ro = new ResizeObserver(onResize)
    ro.observe(el)
    for (const c of el.children) ro.observe(c)
    return () => {
      cancelAnimationFrame(raf)
      el.removeEventListener('scroll', look)
      el.removeEventListener('wheel', onWheel)
      ro.disconnect()
    }
  }, [order])
  const [menu, setMenu] = useState<{ id: string; anchor: DOMRect; at: 'below' | 'point' } | null>(null)
  const [all, setAll] = useState<DOMRect | null>(null)
  const allBtn = useRef<HTMLButtonElement>(null)
  const menuItems = (v: TabView): MenuItem[] => {
    const at = ids.indexOf(v.tab.id)
    const others = p.views.filter((x) => x.tab.id !== v.tab.id).map((x) => x.tab)
    const right = p.views.slice(at + 1).map((x) => x.tab)
    const url = location.origin + v.address
    const canSplitTab = p.views.length >= 2
    const splitItems: MenuItem[] = !canSplit
      ? []
      : groupCount === 1
        ? [
            {
              label: t('agentTabs.splitRight'),
              icon: <Columns2 size={16} />,
              disabled: !canSplitTab,
              title: canSplitTab ? undefined : t('agentTabs.splitNeedTwo'),
              separator: !!v.tab.preview,
              onSelect: () => p.onSplitRight?.(v.tab),
            },
            ...(canSplitCol
              ? [
                  {
                    label: t('agentTabs.splitDown'),
                    icon: <Rows2 size={16} />,
                    disabled: !canSplitTab,
                    title: canSplitTab ? undefined : t('agentTabs.splitNeedTwo'),
                    onSelect: () => p.onSplitDown?.(v.tab),
                  },
                ]
              : []),
          ]
        : [
            {
              label: t('agentTabs.moveToOther'),
              icon: p.splitDirection === 'col' ? <ArrowUpDown size={16} /> : <ArrowLeftRight size={16} />,
              separator: !!v.tab.preview,
              onSelect: () => p.onMoveToOther?.(v.tab),
            },
          ]
    const extraItems = (p.extraMenuItems?.(v.tab).filter(Boolean) as MenuItem[] | undefined) ?? []
    const separatedExtra = extraItems.map((it, idx) => (idx === 0 ? { ...it, separator: true } : it))
    return [
      ...(v.tab.preview ? [{ label: t('agentTabs.pin'), icon: <BookmarkCheck size={16} />, onSelect: () => p.onPin(v.tab) }] : []),
      ...splitItems,
      { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, separator: !!v.tab.preview || splitItems.length > 0, onSelect: () => openInNewTab(url) },
      { label: t('tabs.menu.copyLink'), icon: <Link2 size={16} />, onSelect: () => void copyText(url).then((ok) => toast(ok ? t('tabs.menu.copied') : url)) },
      { label: t('agentTabs.close'), icon: <X size={16} />, separator: true, onSelect: () => p.onClose(v.tab) },
      { label: t('agentTabs.closeOthers', { n: others.length }), icon: <span className="menu-icon-space" />, disabled: !others.length, onSelect: () => p.onCloseMany(others) },
      { label: t('agentTabs.closeRight', { n: right.length }), icon: <span className="menu-icon-space" />, disabled: !right.length, onSelect: () => p.onCloseMany(right) },
      ...(p.onReopenClosed
        ? [
            {
              label: t('tabs.reopenClosed'),
              icon: <RotateCcw size={16} />,
              disabled: !p.canReopenClosed,
              onSelect: () => p.onReopenClosed?.(),
            },
          ]
        : []),
      ...separatedExtra,
    ]
  }
  const menuView = menu && p.views.find((v) => v.tab.id === menu.id)
  const navLabel = groupCount > 1 ? t('agentTabs.groupLabel', { n: (p.groupIndex ?? 0) + 1 }) : t('tabs.agentsLabel')
  const dropIdx = p.dropInsertIndex ?? null
  return (
    <>
      <nav
        className={'term-tabs agent-tabs' + (drag && !drag.outside ? ' dragging' : '') + fade}
        aria-label={navLabel}
        data-agent-tabbar={p.groupId}
        ref={ref}
      >
        {p.views.map((v, j) => {
          const dx = offset(j)
          const front = v.tab.id === p.front
          const label = statusWord(v.mark, v.status, v.bgNote)
          const markCls = !v.ended && v.mark ? MARK_CLASS[v.mark] : ''
          const tip = [v.title, v.tab.preview ? t('agentTabs.previewTip') : '', v.ended ? t('agentTabs.ended') : label].filter(Boolean).join(' · ')
          const isHeld = drag?.id === v.tab.id
          return (
            <Fragment key={v.tab.id}>
              {dropIdx === j && <span className="agent-tab-drop-slot" aria-hidden="true" />}
              <div
                data-tab={v.tab.id}
                className={
                  'term-tab has-x' +
                  (isHeld && !drag?.outside ? ' held' : '') +
                  (isHeld && drag?.outside ? ' is-drag-outside' : '') +
                  (v.tab.preview ? ' is-preview' : '') +
                  (v.ended ? ' is-ended' : '')
                }
                data-place={j}
                style={dx ? { transform: `translateX(${dx}px)` } : undefined}
                aria-current={front ? 'page' : undefined}
                title={tip}
                onPointerDown={(e) => onPointerDown(e, v.tab.id, j)}
                onMouseDown={(e) => e.button === 1 && e.preventDefault()}
                onAuxClick={(e) => e.button === 1 && (e.preventDefault(), p.onClose(v.tab))}
                onContextMenu={(e) => {
                  e.preventDefault()
                  const byPoint = !!(e.clientX || e.clientY)
                  const r = byPoint ? new DOMRect(e.clientX, e.clientY, 0, 0) : e.currentTarget.getBoundingClientRect()
                  setMenu({ id: v.tab.id, anchor: r, at: byPoint ? 'point' : 'below' })
                }}
              >
                <button
                  type="button"
                  className="term-tab-main"
                  aria-current={front ? 'page' : undefined}
                  onClick={(e) => {
                    if (dragged()) return
                    if (!front || p.isFocused === false) return p.onGo(v.tab)
                    const pt = (e.nativeEvent as PointerEvent).pointerType
                    if (pt ? pt === 'touch' || pt === 'pen' : isCoarse()) {
                      setMenu({ id: v.tab.id, anchor: e.currentTarget.getBoundingClientRect(), at: 'below' })
                    }
                  }}
                  onKeyDown={(e) => {
                    if ((e.shiftKey && e.key === 'F10') || e.key === 'ContextMenu') {
                      e.preventDefault()
                      e.stopPropagation()
                      setMenu({ id: v.tab.id, anchor: e.currentTarget.getBoundingClientRect(), at: 'below' })
                    }
                  }}
                  onDoubleClick={() => !dragged() && v.tab.preview && p.onPin(v.tab)}
                >
                  <AgentIcon program={v.program} size={15} bare />
                  {markCls && (
                    <span className={'term-tab-count ' + markCls} role="img" aria-label={label}>
                      <span className={'term-tab-sdot is-' + v.mark} aria-hidden="true" />
                    </span>
                  )}
                  <span className="term-tab-name">{v.title}</span>
                  {v.tab.preview && <span className="sr-only"> · {t('agentTabs.preview')}</span>}
                </button>
                <button type="button" className="term-tab-x" aria-label={t('agentTabs.closeTab', { name: v.title })} title={t('agentTabs.close')} onPointerDown={(e) => e.stopPropagation()} onClick={() => p.onClose(v.tab)}>
                  <X size={14} aria-hidden="true" />
                </button>
              </div>
            </Fragment>
          )
        })}
        {dropIdx !== null && dropIdx >= p.views.length && <span className="agent-tab-drop-slot" aria-hidden="true" />}
      </nav>
      {(fade || p.views.length > 1) && (
        <button type="button" ref={allBtn} className="icon-btn term-tab-new" aria-haspopup="menu" aria-expanded={!!all} aria-label={t('agentTabs.all')} title={t('agentTabs.all')} onClick={(e) => setAll(e.currentTarget.getBoundingClientRect())}>
          <ChevronDown size={17} />
        </button>
      )}
      <button type="button" className="icon-btn term-tab-new" onClick={(e) => p.onNew(e.currentTarget)} aria-label={t('agentTabs.new')} title={p.newKey ? `${t('agentTabs.new')} (${p.newKey})` : t('agentTabs.new')}>
        <ListPlus size={17} />
      </button>
      {p.endExtra}
      {menu && menuView && (
        <MenuLayer
          label={t('tabs.menu.label', { name: menuView.title })}
          heading={menuView.title}
          anchor={menu.anchor}
          at={menu.at}
          sheet={isCoarse()}
          trigger={() => ref.current?.querySelector<HTMLElement>(`[data-tab="${menu.id}"] .term-tab-main`) ?? null}
          items={menuItems(menuView)}
          onClose={() => setMenu(null)}
        />
      )}
      {all && (
        <MenuLayer
          label={t('agentTabs.all')}
          heading={t('agentTabs.all')}
          anchor={all}
          sheet={isCoarse()}
          trigger={() => allBtn.current}
          items={p.views.map((v) => ({
            label: v.title,
            icon: <AgentIcon program={v.program} size={16} bare />,
            hint: [v.tab.preview ? t('agentTabs.preview') : '', v.ended ? t('agentTabs.ended') : statusWord(v.mark, v.status, v.bgNote)].filter(Boolean).join(' · ') || undefined,
            onSelect: () => (v.tab.id !== p.front || p.isFocused === false) && p.onGo(v.tab),
          }))}
          onClose={() => setAll(null)}
        />
      )}
    </>
  )
}
