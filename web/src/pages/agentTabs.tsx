import { Fragment, useEffect, useLayoutEffect, useMemo, useRef, useState, type MouseEvent as ReactMouseEvent, type PointerEvent as ReactPointerEvent, type ReactNode, type RefObject, type WheelEvent as ReactWheelEvent } from 'react'
import { createPortal } from 'react-dom'
import { ArrowLeftRight, ArrowUpDown, BookmarkCheck, ChevronDown, Columns2, ExternalLink, Link2, MoreHorizontal, Palette, Pencil, Pin, PinOff, Plus, RotateCcw, Rows2, Search, X } from 'lucide-react'
import { authGen } from '../api'
import { t, type I18nKey } from '../i18n'
import { session } from '../storage'
import { AgentIcon } from '../terminal/agentIcons'
import type { AgentStatusMark } from '../terminal/sideState'
import {
  AGENT_TAB_COLORS,
  flattenWorkspaceTabs,
  selectBatchClosableTabIds,
  type AgentTabColor,
  type AgentWorkspaceState,
  type SplitDirection,
} from '../terminal/agentTabPolicy'
import {
  appendNewWindowParams,
  emitWorkspaceChanged,
  ensureAgentWindowOwnership,
  isAgentWindowReady,
  readCurrentWindowWorkspace,
  writeCurrentWindowWorkspace,
  type PersistedDraftTabForm,
} from '../terminal/agentWindow'
import { isDraftTabKey } from '../terminal/draftTabPolicy'
import { showFront, useTabDrag, useTabSlide } from '../terminal/tabDrag'
import { CLOSE_MENUS, copyText, isCoarse, MenuLayer, useToast, type MenuItem } from '../components/ui'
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
  pinned?: boolean // (true for desktop left-locked pinned tabs)
  customTitle?: string // (user-renamed tab title override)
  color?: AgentTabColor // (optional 6-color tag)
}

// Kept per browser window (Model A: each window owns its own winId via
// agentWindow.ts), with the focused tab id mirrored to sessionStorage for
// command palette inspection.
const FRONT_KEY = 'corral.agentFront'
const VIEW_KEY = 'corral.agentViewState'

export const newTabId = () => Math.random().toString(36).slice(2, 10)
export const newGroupId = () => 'g-' + Math.random().toString(36).slice(2, 8)
export const readFront = (): string | null => session.get(FRONT_KEY)
export const writeFront = (id: string | null) => (id ? session.set(FRONT_KEY, id) : session.remove(FRONT_KEY))

export function AgentsChatGate({ userId, children }: { userId?: number; children: ReactNode }) {
  const ready = !userId || isAgentWindowReady(userId)
  const [, setTick] = useState(0)
  useEffect(() => {
    if (!userId || isAgentWindowReady(userId)) return
    let live = true
    void ensureAgentWindowOwnership(userId, authGen()).then(() => {
      if (live) setTick((n) => n + 1)
    })
    return () => {
      live = false
    }
  }, [userId, ready])
  return ready ? <>{children}</> : null
}

export function writeWindowView(state: AgentWorkspaceState<AgentTab>) {
  const fronts: Record<string, string | null> = {}
  for (const g of state.groups) fronts[g.id] = g.front
  const next = JSON.stringify({ focusedGroupId: state.focusedGroupId, fronts })
  if (session.get(VIEW_KEY) !== next) {
    session.set(VIEW_KEY, next)
    emitWorkspaceChanged()
  }
}

// Read the persisted editor-group workspace for `user` in this window (with
// one-time legacy migration from corral.agentTabs handled by agentWindow.ts).
export function readWorkspace(
  user: number,
): { state: AgentWorkspaceState<AgentTab>; migrated: boolean; draftTabs?: Record<string, PersistedDraftTabForm> } | null {
  return readCurrentWindowWorkspace<AgentTab>(user)
}

export function writeWorkspace(
  user: number,
  state: AgentWorkspaceState<AgentTab>,
  draftTabs?: Record<string, PersistedDraftTabForm>,
): boolean {
  return writeCurrentWindowWorkspace(user, state, draftTabs)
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
const statusWord = (mark: AgentStatusMark, st: string, bgNote?: string) => {
  const base = mark ? t(MARK_WORD[mark]) : st === 'idle' ? t('agentTabs.status.idle') : ''
  return base && bgNote ? `${base} · ${bgNote}` : base
}

export type TabView = {
  tab: AgentTab
  title: string
  baseTitle?: string
  subtitle?: string
  hasCollision?: boolean
  topic?: string
  hostName?: string
  cwd?: string
  branch?: string
  program?: string
  status: string
  mark: AgentStatusMark
  bgNote?: string
  ended: boolean
  hasUnsavedDraft?: boolean
  hasDirtyDot?: boolean
  address: string
}

export function AgentTabStateGlyph({ mark }: { mark: AgentStatusMark }) {
  if (!mark) return null
  if (mark === 'working') {
    return (
      <span className="agent-tab-state-glyph">
        <span className="agent-state-spinner" aria-hidden="true" />
      </span>
    )
  }
  return (
    <span className="agent-tab-state-glyph">
      <span className={'agent-state-dot is-' + mark} aria-hidden="true" />
    </span>
  )
}

function AgentTabsScrollbar({ navRef, order }: { navRef: RefObject<HTMLElement | null>; order: string }) {
  const trackRef = useRef<HTMLDivElement>(null)
  const thumbRef = useRef<HTMLDivElement>(null)
  const hideTimerRef = useRef<number>(0)

  useEffect(() => {
    const el = navRef.current
    const track = trackRef.current
    const thumb = thumbRef.current
    if (!el || !track || !thumb) return

    const sync = () => {
      if (el.scrollWidth <= el.clientWidth + 1) {
        track.style.display = 'none'
        return
      }
      track.style.display = ''
      const trackW = track.clientWidth || el.clientWidth
      const thumbW = Math.min(trackW, Math.max(24, Math.round((el.clientWidth / el.scrollWidth) * trackW)))
      const maxScroll = Math.max(1, el.scrollWidth - el.clientWidth)
      const maxLeft = Math.max(0, trackW - thumbW)
      const left = Math.round((el.scrollLeft / maxScroll) * maxLeft)
      thumb.style.width = `${thumbW}px`
      thumb.style.transform = `translateX(${left}px)`
    }

    const onScroll = () => {
      sync()
      track.classList.add('is-scrolling')
      window.clearTimeout(hideTimerRef.current)
      hideTimerRef.current = window.setTimeout(() => {
        track.classList.remove('is-scrolling')
      }, 750)
    }

    sync()
    el.addEventListener('scroll', onScroll, { passive: true })
    const ro = new ResizeObserver(sync)
    ro.observe(el)
    ro.observe(track)
    return () => {
      window.clearTimeout(hideTimerRef.current)
      el.removeEventListener('scroll', onScroll)
      ro.disconnect()
    }
  }, [navRef, order])

  const onThumbPointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
    const el = navRef.current
    const track = trackRef.current
    const thumb = thumbRef.current
    if (!el || !track || !thumb || e.button !== 0) return
    e.stopPropagation()
    e.preventDefault()
    const startX = e.clientX
    const startScroll = el.scrollLeft
    const maxScroll = Math.max(1, el.scrollWidth - el.clientWidth)
    const maxLeft = Math.max(1, (track.clientWidth || el.clientWidth) - thumb.offsetWidth)
    track.classList.add('is-dragging')

    const onMove = (ev: PointerEvent) => {
      const dx = ev.clientX - startX
      el.scrollLeft = Math.max(0, Math.min(maxScroll, startScroll + (dx / maxLeft) * maxScroll))
    }
    const onUp = () => {
      track.classList.remove('is-dragging')
      window.removeEventListener('pointermove', onMove)
      window.removeEventListener('pointerup', onUp)
      window.removeEventListener('pointercancel', onUp)
    }
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', onUp)
    window.addEventListener('pointercancel', onUp)
  }

  const onTrackPointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
    const el = navRef.current
    const track = trackRef.current
    const thumb = thumbRef.current
    if (!el || !track || !thumb || e.target === thumb || e.button !== 0) return
    e.stopPropagation()
    e.preventDefault()
    const rect = track.getBoundingClientRect()
    const thumbW = thumb.offsetWidth || 24
    const maxLeft = Math.max(1, rect.width - thumbW)
    const desiredLeft = Math.max(0, Math.min(maxLeft, e.clientX - rect.left - thumbW / 2))
    const maxScroll = Math.max(0, el.scrollWidth - el.clientWidth)
    el.scrollLeft = (desiredLeft / maxLeft) * maxScroll
  }

  const onTrackWheel = (e: ReactWheelEvent<HTMLDivElement>) => {
    const el = navRef.current
    if (!el || el.scrollWidth <= el.clientWidth + 1 || e.ctrlKey) return
    const delta = Math.abs(e.deltaY) > Math.abs(e.deltaX) ? e.deltaY : e.deltaX
    if (delta) el.scrollLeft += delta
  }

  return (
    <div
      ref={trackRef}
      className="agent-tabs-scrollbar"
      style={{ display: 'none' }}
      onPointerDown={onTrackPointerDown}
      onWheel={onTrackWheel}
      aria-hidden="true"
    >
      <div ref={thumbRef} className="agent-tabs-scrollthumb" onPointerDown={onThumbPointerDown} />
    </div>
  )
}

function TabHoverCard({ view: v, anchor }: { view: TabView; anchor: DOMRect }) {
  const cardRef = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null)

  useLayoutEffect(() => {
    const el = cardRef.current
    if (!el) return
    const w = el.offsetWidth || 240
    const h = el.offsetHeight || 80
    const vw = window.innerWidth
    const vh = window.innerHeight
    const left = Math.max(8, Math.min(vw - w - 8, Math.round(anchor.left)))
    const belowTop = Math.round(anchor.bottom + 6)
    const top = belowTop + h + 8 <= vh ? belowTop : Math.max(8, Math.round(anchor.top - h - 6))
    setPos((prev) => (prev && prev.top === top && prev.left === left ? prev : { top, left }))
  }, [anchor, v.tab.id, v.title, v.subtitle, v.topic, v.status, v.mark, v.ended])

  const previewHint = v.tab.preview ? t('agentTabs.previewTip') : ''
  const topicText = v.topic || v.subtitle || ''
  const statusText = v.ended ? t('agentTabs.ended') : (statusWord(v.mark, v.status, v.bgNote) || t('agentTabs.status.idle'))
  const metaLine = [v.hostName, v.branch, v.cwd].filter(Boolean).join(' · ')

  return createPortal(
    <div
      ref={cardRef}
      className="agent-tab-hover-card"
      role="tooltip"
      style={pos ? { top: pos.top, left: pos.left } : { top: -9999, left: -9999 }}
    >
      <div className="agent-tab-hc-head">
        <AgentIcon program={v.program} size={14} bare />
        <span className="agent-tab-hc-title">{v.title}</span>
        {v.tab.pinned && <span className="agent-tab-hc-pin">· {t('agentTabs.pinned')}</span>}
      </div>
      {topicText && topicText !== v.title && <div className="agent-tab-hc-topic">{topicText}</div>}
      <div className={'agent-tab-hc-status' + (!v.ended && v.mark ? ' is-' + v.mark : '')}>
        {!v.ended && v.mark ? <AgentTabStateGlyph mark={v.mark} /> : null}
        <span>{statusText}</span>
      </div>
      {metaLine && <div className="agent-tab-hc-meta">{metaLine}</div>}
      {previewHint && <div className="agent-tab-hc-meta is-hint">{previewHint}</div>}
    </div>,
    document.body,
  )
}

let recentKeyboardInput = false
if (typeof window !== 'undefined') {
  window.addEventListener(
    'keydown',
    () => {
      recentKeyboardInput = true
    },
    true,
  )
  window.addEventListener(
    'pointerdown',
    () => {
      recentKeyboardInput = false
    },
    true,
  )
}
const lastInputWasKeyboard = () => recentKeyboardInput

function AgentTabsOverflowPopover(props: {
  views: TabView[]
  front: string | null
  isFocused?: boolean
  anchor: DOMRect
  trigger: () => HTMLElement | null
  onGo: (tab: AgentTab) => void
  onCloseTab: (tab: AgentTab) => void
  onOpenMenu?: (v: TabView, anchor: DOMRect) => void
  onDismiss: () => void
}) {
  const { views, front, isFocused, anchor, trigger, onGo, onCloseTab, onOpenMenu, onDismiss } = props
  const popRef = useRef<HTMLDivElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const onDismissRef = useRef(onDismiss)
  onDismissRef.current = onDismiss
  const triggerRef = useRef(trigger)
  triggerRef.current = trigger
  const [query, setQuery] = useState('')
  const [hi, setHi] = useState(0)
  const [pos, setPos] = useState<{ top: number; left: number; maxHeight: number } | null>(null)

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return views
    const tokens = q.split(/\s+/).filter(Boolean)
    return views.filter((v) => {
      const statusText = v.ended ? t('agentTabs.ended') : statusWord(v.mark, v.status, v.bgNote)
      const hay = [v.title, v.subtitle, v.topic, v.hostName, v.cwd, v.branch, v.program, statusText]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      return tokens.every((tok) => hay.includes(tok))
    })
  }, [views, query])

  useEffect(() => {
    setHi((prev) => (filtered.length === 0 ? 0 : Math.min(prev, filtered.length - 1)))
  }, [filtered.length])

  useEffect(() => {
    if (views.length === 0) onDismissRef.current()
  }, [views.length])

  useLayoutEffect(() => {
    const el = popRef.current
    if (!el) return
    const place = () => {
      const w = el.offsetWidth || 320
      const desiredH = Math.min(420, el.scrollHeight || el.offsetHeight || 260)
      const vw = window.innerWidth
      const vh = window.innerHeight
      const left = Math.max(8, Math.min(vw - w - 8, Math.round(anchor.right - w)))
      const belowTop = Math.round(anchor.bottom + 6)
      const spaceBelow = vh - belowTop - 8
      const spaceAbove = Math.round(anchor.top - 6) - 8
      const openDown = spaceBelow >= desiredH || spaceBelow >= spaceAbove
      const maxHeight = Math.max(120, Math.min(420, openDown ? spaceBelow : spaceAbove))
      const top = openDown ? belowTop : Math.max(8, Math.round(anchor.top - Math.min(desiredH, maxHeight) - 6))
      setPos((prev) =>
        prev && prev.top === top && prev.left === left && prev.maxHeight === maxHeight
          ? prev
          : { top, left, maxHeight },
      )
    }
    place()
    const ro = new ResizeObserver(place)
    ro.observe(el)
    return () => ro.disconnect()
  }, [anchor])

  useEffect(() => {
    const isCoarsePointer =
      typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(pointer: coarse)').matches
    if (!isCoarsePointer || lastInputWasKeyboard()) {
      inputRef.current?.focus()
    }
    const onDown = (e: PointerEvent) => {
      const target = e.target as Node | null
      if (popRef.current?.contains(target) || triggerRef.current()?.contains(target)) return
      onDismissRef.current()
    }
    const onCloseMenus = () => onDismissRef.current()
    const onResize = () => onDismissRef.current()
    document.addEventListener('pointerdown', onDown, true)
    window.addEventListener(CLOSE_MENUS, onCloseMenus)
    window.addEventListener('resize', onResize)
    return () => {
      document.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener(CLOSE_MENUS, onCloseMenus)
      window.removeEventListener('resize', onResize)
    }
  }, [])

  return createPortal(
    <div
      ref={popRef}
      className="agent-tabs-overflow-pop"
      role="dialog"
      aria-label={t('agentTabs.all')}
      style={pos ? { top: pos.top, left: pos.left, maxHeight: pos.maxHeight } : { top: -9999, left: -9999 }}
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          e.preventDefault()
          e.stopPropagation()
          onDismiss()
          triggerRef.current()?.focus()
        } else if (e.key === 'ArrowDown') {
          e.preventDefault()
          if (filtered.length) setHi((i) => (i + 1) % filtered.length)
        } else if (e.key === 'ArrowUp') {
          e.preventDefault()
          if (filtered.length) setHi((i) => (i - 1 + filtered.length) % filtered.length)
        } else if (e.key === 'Enter') {
          const picked = filtered[hi]
          if (!picked) return
          e.preventDefault()
          if (picked.tab.id !== front || isFocused === false) onGo(picked.tab)
          onDismiss()
        }
      }}
    >
      <div className="agent-tabs-overflow-search">
        <Search size={14} aria-hidden="true" />
        <input
          ref={inputRef}
          type="text"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value)
            setHi(0)
          }}
          placeholder={t('agentTabs.searchPlaceholder')}
          aria-label={t('agentTabs.searchPlaceholder')}
        />
      </div>
      <div className="agent-tabs-overflow-list" role="listbox" aria-label={t('agentTabs.all')}>
        {filtered.length === 0 ? (
          <div className="agent-tabs-overflow-empty">{t('agentTabs.searchEmpty')}</div>
        ) : (
          filtered.map((v, idx) => {
            const isActive = v.tab.id === front
            const subLine = [
              v.subtitle || (v.topic && v.topic !== v.title ? v.topic : ''),
              v.tab.preview ? t('agentTabs.preview') : '',
              v.ended ? t('agentTabs.ended') : statusWord(v.mark, v.status, v.bgNote),
            ]
              .filter(Boolean)
              .join(' · ')
            return (
              <div
                key={v.tab.id}
                role="option"
                aria-selected={isActive}
                className={'agent-tabs-overflow-row' + (isActive ? ' is-active' : '') + (idx === hi ? ' is-highlighted' : '')}
                onMouseEnter={() => setHi(idx)}
              >
                <button
                  type="button"
                  className="agent-tabs-overflow-main"
                  onClick={() => {
                    if (v.tab.id !== front || isFocused === false) onGo(v.tab)
                    onDismiss()
                  }}
                >
                  <AgentIcon program={v.program} size={15} bare />
                  <span className="agent-tabs-overflow-text">
                    <span className="agent-tabs-overflow-title">{v.title}</span>
                    {subLine && <span className="agent-tabs-overflow-sub">{subLine}</span>}
                  </span>
                  {v.tab.color && <span className={'agent-tab-color-dot is-' + v.tab.color} aria-hidden="true" />}
                  {v.tab.pinned && <Pin size={11} className="agent-tab-pin-ico" aria-label={t('agentTabs.pinned')} />}
                  {!v.ended && v.mark && <AgentTabStateGlyph mark={v.mark} />}
                </button>
                {onOpenMenu && (
                  <button
                    type="button"
                    className="agent-tabs-overflow-more"
                    aria-label={t('tabs.menu.label', { name: v.title })}
                    title={t('common.more')}
                    onClick={(e) => {
                      e.stopPropagation()
                      const rect = e.currentTarget.getBoundingClientRect()
                      onOpenMenu(v, rect)
                    }}
                  >
                    <MoreHorizontal size={14} aria-hidden="true" />
                  </button>
                )}
                {!v.tab.pinned && (
                  <button
                    type="button"
                    className="agent-tabs-overflow-close"
                    aria-label={t('agentTabs.closeTab', { name: v.title })}
                    title={t('agentTabs.close')}
                    onClick={(e) => {
                      e.stopPropagation()
                      onCloseTab(v.tab)
                      if (views.length <= 1) onDismiss()
                    }}
                  >
                    <X size={13} aria-hidden="true" />
                  </button>
                )}
              </div>
            )
          })
        )}
      </div>
    </div>,
    document.body,
  )
}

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
  onToggleTruePin?: (tab: AgentTab) => void
  onRename?: (tab: AgentTab, customTitle: string | null) => void
  onSetColor?: (tab: AgentTab, color: AgentTabColor | null) => void
  onClose: (tab: AgentTab) => void
  onCloseMany: (list: AgentTab[]) => void
  onReopenClosed?: () => void
  canReopenClosed?: boolean
  onMove: (id: string, to: number) => void
  onSplitRight?: (tab: AgentTab) => void
  onSplitDown?: (tab: AgentTab) => void
  onMoveToOther?: (tab: AgentTab) => void
  onMoveToNewWindow?: (tab: AgentTab) => void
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
  const pinnedCount = p.views.filter((v) => v.tab.pinned).length
  const clampRange = (from: number, len: number): [number, number] =>
    pinnedCount > 0 && pinnedCount < len
      ? from < pinnedCount
        ? [0, pinnedCount - 1]
        : [pinnedCount, len - 1]
      : [0, Math.max(0, len - 1)]
  const { drag, onPointerDown, offset, dragged, moved, dropped } = useTabDrag(
    ref,
    ids,
    p.front ?? '',
    p.onMove,
    {
      clampRange,
      ...(canSplit
        ? {
            allowSingle: groupCount > 1,
            onExternalMove: p.onExternalDragMove,
            onExternalEnd: p.onExternalDragEnd,
          }
        : {}),
    },
  )
  const order = ids.join()
  // Rapid-close width lock (preserves exact pre-close widths of tabs left of j
  // and locks incoming tabs at j+1.. to closed tab's width so × stays under cursor)
  const [widthLock, setWidthLock] = useState<{
    leftWidths: ReadonlyMap<string, number>
    targetWidth: number
    spacer: number
  } | null>(null)
  const widthLockRef = useRef(false)
  widthLockRef.current = widthLock !== null
  const clearWidthLock = () => setWidthLock(null)
  useTabSlide(ref, order, dropped, !!drag || !!widthLock)
  // Tabs beyond either end: that end fades, and the list of them all is at hand (as Firefox's, JetBrains').
  const [fade, setFade] = useState('')
  const [offscreen, setOffscreen] = useState<{ ask: number; done: number }>({ ask: 0, done: 0 })
  const [stickyPins, setStickyPins] = useState<{ active: boolean; lefts: number[] }>({ active: false, lefts: [] })
  const stickyPinsActive = stickyPins.active && !drag && pinnedCount > 0 && pinnedCount <= 3
  const stickyPinsActiveRef = useRef(stickyPinsActive)
  stickyPinsActiveRef.current = stickyPinsActive
  const draggingRef = useRef(false)
  draggingRef.current = !!drag
  const viewsRef = useRef(p.views)
  viewsRef.current = p.views
  const viewsStatusSig = p.views.map((v) => `${v.tab.id}:${v.ended ? 1 : 0}:${v.mark}`).join(',')

  const [menu, setMenu] = useState<{ id: string; anchor: DOMRect; at: 'below' | 'point' } | null>(null)
  const [all, setAll] = useState<DOMRect | null>(null)
  const allBtn = useRef<HTMLButtonElement>(null)

  // Shared zero-delay desktop hover card
  const [hover, setHover] = useState<{ id: string; anchor: DOMRect } | null>(null)
  const hoverTimerRef = useRef<number>(0)
  const hoverClosedAtRef = useRef<number>(0)
  const hoverOpenRef = useRef(false)
  hoverOpenRef.current = !!hover
  const clearHover = () => {
    window.clearTimeout(hoverTimerRef.current)
    hoverTimerRef.current = 0
    if (hoverOpenRef.current) hoverClosedAtRef.current = Date.now()
    setHover(null)
  }

  // Inline rename state
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameText, setRenameText] = useState('')
  const renameInputRef = useRef<HTMLInputElement>(null)
  const renameSettledRef = useRef(false)
  const renameOriginRef = useRef<{ hadCustom: boolean; initialText: string }>({ hadCustom: false, initialText: '' })
  const startRename = (v: TabView) => {
    clearHover()
    renameSettledRef.current = false
    const initialText = v.tab.customTitle ?? v.title
    renameOriginRef.current = { hadCustom: Boolean(v.tab.customTitle), initialText }
    setRenamingId(v.tab.id)
    setRenameText(initialText)
  }
  const commitRename = (tab: AgentTab) => {
    if (renameSettledRef.current) return
    renameSettledRef.current = true
    const nextTrimmed = renameText.trim()
    if (nextTrimmed === renameOriginRef.current.initialText.trim()) {
      setRenamingId(null)
      return
    }
    p.onRename?.(tab, nextTrimmed || null)
    setRenamingId(null)
  }
  const cancelRename = () => {
    renameSettledRef.current = true
    setRenamingId(null)
  }
  useEffect(() => {
    if (!renamingId) return
    const raf = requestAnimationFrame(() => {
      renameInputRef.current?.focus()
      renameInputRef.current?.select()
    })
    return () => cancelAnimationFrame(raf)
  }, [renamingId])

  const prevCountRef = useRef(p.views.length)
  useEffect(() => {
    if (p.views.length > prevCountRef.current) setWidthLock(null)
    prevCountRef.current = p.views.length
  }, [p.views.length])
  useEffect(() => {
    if (drag) setWidthLock(null)
  }, [drag])
  useEffect(() => {
    if (!widthLock) return
    const onResize = () => setWidthLock(null)
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [widthLock])

  useEffect(() => {
    if (drag || renamingId || menu || all) clearHover()
  }, [drag, renamingId, menu, all])
  useEffect(() => {
    const onBlur = () => clearHover()
    window.addEventListener('blur', onBlur)
    return () => {
      window.removeEventListener('blur', onBlur)
      window.clearTimeout(hoverTimerRef.current)
    }
  }, [])

  const scheduleHover = (id: string, el: HTMLElement) => {
    if (isCoarse() || draggingRef.current || renamingId || menu || all) return
    window.clearTimeout(hoverTimerRef.current)
    hoverTimerRef.current = 0
    const anchor = el.getBoundingClientRect()
    if (hoverOpenRef.current || Date.now() - hoverClosedAtRef.current < 350) {
      setHover({ id, anchor })
      return
    }
    hoverTimerRef.current = window.setTimeout(() => {
      hoverTimerRef.current = 0
      if (!el.isConnected) return
      setHover({ id, anchor: el.getBoundingClientRect() })
    }, 260)
  }

  const handleRapidClose = (_e: ReactMouseEvent<HTMLElement>, tab: AgentTab, j: number) => {
    clearHover()
    if (!isCoarse() && !tab.pinned && j < p.views.length - 1) {
      const navEl = ref.current
      const tabEl = navEl?.querySelector<HTMLElement>(`[data-tab="${tab.id}"]`)
      if (navEl && tabEl) {
        const measuredW = Math.round(tabEl.getBoundingClientRect().width)
        let nextLeftWidths: Map<string, number>
        let nextTargetWidth: number
        if (!widthLock) {
          nextLeftWidths = new Map<string, number>()
          for (let i = 0; i < j; i++) {
            const leftView = p.views[i]
            if (!leftView || leftView.tab.pinned) continue
            const leftEl = navEl.querySelector<HTMLElement>(`[data-tab="${leftView.tab.id}"]`)
            if (leftEl) {
              const lw = Math.round(leftEl.getBoundingClientRect().width)
              if (lw > 0) nextLeftWidths.set(leftView.tab.id, lw)
            }
          }
          nextTargetWidth = measuredW
        } else if (widthLock.leftWidths.has(tab.id)) {
          nextTargetWidth = widthLock.leftWidths.get(tab.id) ?? widthLock.targetWidth
          nextLeftWidths = new Map<string, number>()
          for (let k = 0; k < j; k++) {
            const lv = p.views[k]
            if (!lv || lv.tab.pinned) continue
            const prevW = widthLock.leftWidths.get(lv.tab.id)
            if (prevW && prevW > 0) nextLeftWidths.set(lv.tab.id, prevW)
          }
        } else {
          nextLeftWidths = new Map(widthLock.leftWidths)
          nextTargetWidth = widthLock.targetWidth
        }
        if (nextTargetWidth > 0) {
          const closedW = measuredW > 0 ? measuredW : nextTargetWidth
          const nextScrollWidth = navEl.scrollWidth - closedW
          const needSpacer = Math.max(0, navEl.scrollLeft + navEl.clientWidth - nextScrollWidth)
          setWidthLock({
            leftWidths: nextLeftWidths,
            targetWidth: nextTargetWidth,
            spacer: (widthLock?.spacer ?? 0) + (needSpacer > 0 ? Math.min(closedW, Math.ceil(needSpacer)) : 0),
          })
        }
      }
    }
    p.onClose(tab)
  }

  useLayoutEffect(() => {
    const el = ref.current
    if (!el || pinnedCount <= 0 || pinnedCount > 3) {
      setStickyPins((prev) => (prev.active || prev.lefts.length ? { active: false, lefts: [] } : prev))
      return
    }
    const measure = () => {
      if (window.innerWidth < 760 || el.clientWidth <= 0) {
        setStickyPins((prev) => (prev.active || prev.lefts.length ? { active: false, lefts: [] } : prev))
        return
      }
      const pinnedEls = [...el.querySelectorAll<HTMLElement>('.term-tab.is-pinned')]
      if (pinnedEls.length === 0 || pinnedEls.length > 3) {
        setStickyPins((prev) => (prev.active || prev.lefts.length ? { active: false, lefts: [] } : prev))
        return
      }
      const lefts: number[] = []
      let totalW = 0
      for (const pe of pinnedEls) {
        lefts.push(totalW)
        totalW += Math.round(pe.getBoundingClientRect().width)
      }
      const active = totalW > 0 && totalW <= el.clientWidth * 0.45
      setStickyPins((prev) => {
        if (
          prev.active === active &&
          prev.lefts.length === lefts.length &&
          prev.lefts.every((v, idx) => v === lefts[idx])
        ) {
          return prev
        }
        return active ? { active: true, lefts } : { active: false, lefts: [] }
      })
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    for (const pe of el.querySelectorAll<HTMLElement>('.term-tab.is-pinned')) ro.observe(pe)
    window.addEventListener('resize', measure)
    return () => {
      ro.disconnect()
      window.removeEventListener('resize', measure)
    }
  }, [order, pinnedCount])

  const prevShowRef = useRef({ front: p.front, len: ids.length, groupCount })
  useEffect(() => {
    const prev = prevShowRef.current
    prevShowRef.current = { front: p.front, len: ids.length, groupCount }
    if (moved.current) {
      moved.current = false
      return
    }
    if (widthLockRef.current) return
    if (p.front === prev.front && groupCount === prev.groupCount && ids.length < prev.len) return
    showFront(ref.current)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [p.front, order, groupCount])
  useEffect(() => {
    if (stickyPinsActive && !widthLockRef.current && !draggingRef.current) showFront(ref.current)
  }, [stickyPinsActive])
  useEffect(() => {
    const el = ref.current
    if (!el) return
    let lastW = el.clientWidth
    let raf = 0
    const look = () => {
      const scrolledL = el.scrollLeft > 1
      const l = !stickyPinsActiveRef.current && scrolledL
      const r = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
      setFade((l ? ' fade-l' : '') + (r ? ' fade-r' : '') + (scrolledL ? ' is-scrolled-x' : ''))
      const byId = new Map(viewsRef.current.map((v) => [v.tab.id, v]))
      let ask = 0
      let done = 0
      const navBox = el.getBoundingClientRect()
      const stickyEls = stickyPinsActiveRef.current
        ? el.querySelectorAll<HTMLElement>('.term-tab.is-pinned.is-sticky-pinned')
        : null
      const lastStickyEl = stickyEls && stickyEls.length > 0 ? stickyEls[stickyEls.length - 1] : null
      const unpinnedVisibleLeft = lastStickyEl ? lastStickyEl.getBoundingClientRect().right : navBox.left
      for (const tabEl of el.querySelectorAll<HTMLElement>('.term-tab[data-tab]')) {
        const v = byId.get(tabEl.dataset.tab ?? '')
        if (!v || v.ended) continue
        const rBox = tabEl.getBoundingClientRect()
        const visibleLeft = v.tab.pinned ? navBox.left : unpinnedVisibleLeft
        const offL = rBox.left + 8 < visibleLeft
        const offR = rBox.right - 8 > navBox.right
        if (!offL && !offR) continue
        if (v.mark === 'blocked' || v.mark === 'failed') ask++
        else if (v.mark === 'done') done++
      }
      setOffscreen((prev) => (prev.ask === ask && prev.done === done ? prev : { ask, done }))
    }
    const onScroll = () => {
      clearHover()
      look()
    }
    const onResize = () => {
      look()
      if (el.clientWidth !== lastW) {
        lastW = el.clientWidth
        if (!draggingRef.current && !widthLockRef.current) {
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
    el.addEventListener('scroll', onScroll, { passive: true })
    el.addEventListener('wheel', onWheel, { passive: false })
    const ro = new ResizeObserver(onResize)
    ro.observe(el)
    for (const c of el.children) ro.observe(c)
    return () => {
      cancelAnimationFrame(raf)
      el.removeEventListener('scroll', onScroll)
      el.removeEventListener('wheel', onWheel)
      ro.disconnect()
    }
  }, [order, viewsStatusSig, stickyPinsActive])

  const menuItems = (v: TabView): MenuItem[] => {
    const at = ids.indexOf(v.tab.id)
    const isDraft = isDraftTabKey(v.tab.key)
    const descriptors = p.views.map((x) => ({
      id: x.tab.id,
      key: x.tab.key,
      pinned: x.tab.pinned,
      ended: x.ended,
      mark: x.mark,
      status: x.status,
      hasUnsavedDraft: x.hasUnsavedDraft,
      active: x.tab.id === p.front,
    }))
    const tabsById = new Map(p.views.map((x) => [x.tab.id, x.tab]))
    const pickClosable = (mode: 'others' | 'right' | 'left' | 'idle' | 'ended') =>
      selectBatchClosableTabIds(descriptors, mode, v.tab.id)
        .map((id) => tabsById.get(id))
        .filter((x): x is AgentTab => !!x)
    const others = pickClosable('others')
    const right = pickClosable('right')
    const left = pickClosable('left')
    const idle = pickClosable('idle')
    const ended = pickClosable('ended')
    const url = location.origin + v.address
    const newWinUrl = location.origin + appendNewWindowParams(v.address)
    const canSplitTab = p.views.length >= 2

    const topItems: MenuItem[] = [
      ...(v.tab.preview ? [{ label: t('agentTabs.pin'), icon: <BookmarkCheck size={16} />, onSelect: () => p.onPin(v.tab) }] : []),
      ...(!isDraft && p.onToggleTruePin
        ? [
            {
              label: t(v.tab.pinned ? 'agentTabs.unpinTab' : 'agentTabs.pinTab'),
              icon: v.tab.pinned ? <PinOff size={16} /> : <Pin size={16} />,
              onSelect: () => p.onToggleTruePin?.(v.tab),
            },
          ]
        : []),
      ...(!isDraft && p.onRename
        ? [
            {
              label: t('agentTabs.rename'),
              icon: <Pencil size={16} />,
              onSelect: () => startRename(v),
            },
          ]
        : []),
      ...(!isDraft && p.onSetColor
        ? [
            {
              label: t('agentTabs.colorLabel'),
              icon: <Palette size={16} />,
              actions: [
                {
                  label: t('agentTabs.colorClear'),
                  icon: (
                    <span className={'agent-tab-color-swatch is-none is-clear' + (!v.tab.color ? ' is-selected' : '')}>
                      <X size={10} aria-hidden="true" />
                    </span>
                  ),
                  on: !v.tab.color,
                  onSelect: () => p.onSetColor?.(v.tab, null),
                },
                ...AGENT_TAB_COLORS.map((c) => ({
                  label: t(`agentTabs.color.${c}` as I18nKey),
                  icon: <span className={'agent-tab-color-swatch is-' + c + (v.tab.color === c ? ' is-selected' : '')} />,
                  on: v.tab.color === c,
                  onSelect: () => p.onSetColor?.(v.tab, c),
                })),
              ],
            },
          ]
        : []),
    ]

    const splitItems: MenuItem[] = !canSplit
      ? []
      : groupCount === 1
        ? [
            {
              label: t('agentTabs.splitRight'),
              icon: <Columns2 size={16} />,
              disabled: !canSplitTab,
              title: canSplitTab ? undefined : t('agentTabs.splitNeedTwo'),
              separator: topItems.length > 0,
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
              separator: topItems.length > 0,
              onSelect: () => p.onMoveToOther?.(v.tab),
            },
          ]
    const extraItems = (p.extraMenuItems?.(v.tab).filter(Boolean) as MenuItem[] | undefined) ?? []
    const separatedExtra = extraItems.map((it, idx) => (idx === 0 ? { ...it, separator: true } : it))
    return [
      ...topItems,
      ...splitItems,
      { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, separator: topItems.length > 0 || splitItems.length > 0, onSelect: () => openInNewTab(newWinUrl) },
      ...(p.onMoveToNewWindow && !isDraft
        ? [{ label: t('agentTabs.moveToNewWindow'), icon: <ArrowLeftRight size={16} />, onSelect: () => p.onMoveToNewWindow?.(v.tab) }]
        : []),
      { label: t('tabs.menu.copyLink'), icon: <Link2 size={16} />, onSelect: () => void copyText(url).then((ok) => toast(ok ? t('tabs.menu.copied') : url)) },
      { label: t('agentTabs.close'), icon: <X size={16} />, separator: true, onSelect: () => p.onClose(v.tab) },
      { label: t('agentTabs.closeOthers', { n: others.length }), icon: <span className="menu-icon-space" />, disabled: !others.length, onSelect: () => p.onCloseMany(others) },
      { label: t('agentTabs.closeRight', { n: right.length }), icon: <span className="menu-icon-space" />, disabled: !right.length, onSelect: () => p.onCloseMany(right) },
      ...(at > 0
        ? [{ label: t('agentTabs.closeLeft', { n: left.length }), icon: <span className="menu-icon-space" />, disabled: !left.length, onSelect: () => p.onCloseMany(left) }]
        : []),
      ...(idle.length > 0
        ? [{ label: t('agentTabs.closeIdle', { n: idle.length }), icon: <span className="menu-icon-space" />, onSelect: () => p.onCloseMany(idle) }]
        : []),
      ...(ended.length > 0
        ? [{ label: t('agentTabs.closeEnded', { n: ended.length }), icon: <span className="menu-icon-space" />, onSelect: () => p.onCloseMany(ended) }]
        : []),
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
  const hoverView = hover && !drag && !menu && !all && !renamingId ? p.views.find((v) => v.tab.id === hover.id) : null
  const navLabel = groupCount > 1 ? t('agentTabs.groupLabel', { n: (p.groupIndex ?? 0) + 1 }) : t('tabs.agentsLabel')
  const dropIdx = p.dropInsertIndex ?? null
  const coarse = isCoarse()
  const allAttentionNote =
    offscreen.ask > 0
      ? t('agentTabs.attentionCount', { n: offscreen.ask })
      : offscreen.done > 0
        ? t('agentTabs.unreadHidden')
        : ''
  const allLabel = allAttentionNote ? `${t('agentTabs.all')} · ${allAttentionNote}` : t('agentTabs.all')

  return (
    <>
      <div
        className={'agent-tabs-wrap' + (drag ? ' is-tab-dragging' : '')}
        onPointerLeave={() => {
          clearHover()
          clearWidthLock()
        }}
        onDoubleClick={(e) => {
          if (e.target === e.currentTarget || e.target === ref.current) p.onNew()
        }}
      >
        <nav
          className={'term-tabs agent-tabs' + (drag && !drag.outside ? ' dragging' : '') + (widthLock ? ' is-width-locked' : '') + (stickyPinsActive ? ' has-sticky-pins' : '') + fade}
          aria-label={navLabel}
          data-agent-tabbar={p.groupId}
          ref={ref}
        >
          {p.views.map((v, j) => {
            const dx = offset(j)
            const front = v.tab.id === p.front
            const isPinned = !!v.tab.pinned
            const isStickyPinned = stickyPinsActive && isPinned
            const isLastPinned = isPinned && !p.views[j + 1]?.tab.pinned
            const isBeforeActive = p.views[j + 1]?.tab.id === p.front
            const isRenaming = renamingId === v.tab.id
            const label = statusWord(v.mark, v.status, v.bgNote)
            const tip = [v.title, v.tab.preview ? t('agentTabs.previewTip') : '', v.ended ? t('agentTabs.ended') : label].filter(Boolean).join(' · ')
            const isHeld = drag?.id === v.tab.id
            const tabLockedW = widthLock && !isPinned ? (widthLock.leftWidths.get(v.tab.id) ?? widthLock.targetWidth) : null
            const tabStyle: Record<string, string | number> | undefined =
              dx || tabLockedW || isStickyPinned
                ? {
                    ...(dx ? { transform: `translateX(${dx}px)` } : {}),
                    ...(tabLockedW ? { width: tabLockedW, minWidth: tabLockedW, maxWidth: tabLockedW } : {}),
                    ...(isStickyPinned ? { left: stickyPins.lefts[j] ?? 0 } : {}),
                  }
                : undefined
            return (
              <Fragment key={v.tab.id}>
                {dropIdx === j && <span className="agent-tab-drop-slot" aria-hidden="true" />}
                <div
                  data-tab={v.tab.id}
                  className={
                    'term-tab' +
                    (!isPinned ? ' has-x' : '') +
                    (isPinned ? ' is-pinned' : '') +
                    (isStickyPinned ? ' is-sticky-pinned' : '') +
                    (isLastPinned ? ' is-last-pinned' : '') +
                    (isBeforeActive ? ' is-before-active' : '') +
                    (isHeld && !drag?.outside ? ' held' : '') +
                    (isHeld && drag?.outside ? ' is-drag-outside' : '') +
                    (v.tab.preview ? ' is-preview' : '') +
                    (v.ended ? ' is-ended' : '') +
                    (!v.ended && v.mark ? ' is-live-state is-state-' + v.mark : '') +
                    (v.hasCollision ? ' has-collision' : '')
                  }
                  data-place={j}
                  style={tabStyle}
                  aria-current={front ? 'page' : undefined}
                  title={coarse ? tip : undefined}
                  onPointerEnter={(e) => {
                    if (e.pointerType !== 'touch') scheduleHover(v.tab.id, e.currentTarget)
                  }}
                  onPointerDown={(e) => {
                    if (isRenaming) return
                    clearHover()
                    onPointerDown(e, v.tab.id, j)
                  }}
                  onMouseDown={(e) => e.button === 1 && e.preventDefault()}
                  onAuxClick={(e) => {
                    if (e.button !== 1) return
                    e.preventDefault()
                    if (!isPinned && !isRenaming) handleRapidClose(e, v.tab, j)
                  }}
                  onContextMenu={(e) => {
                    e.preventDefault()
                    clearHover()
                    const byPoint = !!(e.clientX || e.clientY)
                    const r = byPoint ? new DOMRect(e.clientX, e.clientY, 0, 0) : e.currentTarget.getBoundingClientRect()
                    setMenu({ id: v.tab.id, anchor: r, at: byPoint ? 'point' : 'below' })
                  }}
                >
                  {isRenaming ? (
                    <div className="term-tab-main">
                      <span className="agent-tab-lead">
                        <AgentIcon program={v.program} size={15} bare />
                      </span>
                      <input
                        ref={renameInputRef}
                        type="text"
                        className="agent-tab-rename-input"
                        value={renameText}
                        maxLength={80}
                        placeholder={t('agentTabs.renamePlaceholder')}
                        aria-label={t('agentTabs.rename')}
                        onChange={(e) => setRenameText(e.target.value)}
                        onPointerDown={(e) => e.stopPropagation()}
                        onMouseDown={(e) => e.stopPropagation()}
                        onClick={(e) => e.stopPropagation()}
                        onDoubleClick={(e) => e.stopPropagation()}
                        onAuxClick={(e) => e.stopPropagation()}
                        onKeyDown={(e) => {
                          e.stopPropagation()
                          if (e.key === 'Enter') {
                            e.preventDefault()
                            commitRename(v.tab)
                          } else if (e.key === 'Escape') {
                            e.preventDefault()
                            cancelRename()
                          }
                        }}
                        onBlur={() => commitRename(v.tab)}
                      />
                    </div>
                  ) : (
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
                      onDoubleClick={() => {
                        if (dragged()) return
                        if (v.tab.preview) p.onPin(v.tab)
                        else if (!isDraftTabKey(v.tab.key) && p.onRename) startRename(v)
                      }}
                    >
                      <span className="agent-tab-lead">
                        <AgentIcon program={v.program} size={15} bare />
                        {!v.ended && v.mark && (front || isPinned) && (
                          <span className={'agent-tab-lead-badge is-' + v.mark} aria-hidden="true" />
                        )}
                      </span>
                      <span className="term-tab-name">
                        <span className="agent-tab-primary">{v.title}</span>
                        {v.subtitle ? <span className="agent-tab-sub">{v.subtitle}</span> : null}
                      </span>
                      {v.hasDirtyDot && isDraftTabKey(v.tab.key) && (
                        <span className="agent-tab-dirty-dot" aria-hidden="true" />
                      )}
                      {v.tab.color && <span className={'agent-tab-color-dot is-' + v.tab.color} aria-hidden="true" />}
                      {isPinned && <Pin size={11} className="agent-tab-pin-ico" aria-label={t('agentTabs.pinned')} />}
                      {v.tab.preview && <span className="sr-only"> · {t('agentTabs.preview')}</span>}
                    </button>
                  )}
                  {!isPinned && (
                    <span className="agent-tab-trail">
                      <span
                        className="agent-tab-state"
                        role={!front && !v.ended && label ? 'img' : undefined}
                        aria-label={!front && !v.ended && label ? label : undefined}
                      >
                        {!front && !v.ended && v.mark ? <AgentTabStateGlyph mark={v.mark} /> : null}
                      </span>
                      <button
                        type="button"
                        className="term-tab-x"
                        aria-label={t('agentTabs.closeTab', { name: v.title })}
                        title={t('agentTabs.close')}
                        onPointerDown={(e) => e.stopPropagation()}
                        onClick={(e) => handleRapidClose(e, v.tab, j)}
                      >
                        <X size={14} aria-hidden="true" />
                      </button>
                    </span>
                  )}
                </div>
              </Fragment>
            )
          })}
          {dropIdx !== null && dropIdx >= p.views.length && <span className="agent-tab-drop-slot" aria-hidden="true" />}
          {widthLock && widthLock.spacer > 0 && (
            <span className="agent-tabs-lock-spacer" style={{ width: widthLock.spacer }} aria-hidden="true" />
          )}
        </nav>
        <AgentTabsScrollbar navRef={ref} order={order} />
      </div>
      <div className="agent-tabs-actions">
        {(fade || p.views.length > 1) && (
          <button
            type="button"
            ref={allBtn}
            className={'icon-btn term-tab-new agent-tabs-all-btn' + (offscreen.ask > 0 || offscreen.done > 0 ? ' has-badge' : '')}
            aria-haspopup="menu"
            aria-expanded={!!all}
            aria-label={allLabel}
            title={allLabel}
            onClick={(e) => {
              const rect = e.currentTarget.getBoundingClientRect()
              setAll((prev) => (prev ? null : rect))
            }}
          >
            <ChevronDown size={17} />
            {offscreen.ask > 0 ? (
              <span className="agent-tabs-all-badge is-ask" aria-hidden="true">{offscreen.ask}</span>
            ) : offscreen.done > 0 ? (
              <span className="agent-tabs-all-badge is-done" aria-hidden="true" />
            ) : null}
          </button>
        )}
        <button
          type="button"
          className="icon-btn term-tab-new"
          onPointerDown={clearWidthLock}
          onClick={(e) => p.onNew(e.currentTarget)}
          aria-label={t('agentTabs.new')}
          title={p.newKey ? `${t('agentTabs.new')} (${p.newKey})` : t('agentTabs.new')}
        >
          <Plus size={16} />
        </button>
        {p.endExtra}
      </div>
      {hoverView && hover && <TabHoverCard view={hoverView} anchor={hover.anchor} />}
      {menu && menuView && (
        <MenuLayer
          label={t('tabs.menu.label', { name: menuView.title })}
          heading={menuView.title}
          anchor={menu.anchor}
          at={menu.at}
          sheet={coarse}
          trigger={() => ref.current?.querySelector<HTMLElement>(`[data-tab="${menu.id}"] .term-tab-main`) ?? null}
          items={menuItems(menuView)}
          onClose={() => setMenu(null)}
        />
      )}
      {all && (
        <AgentTabsOverflowPopover
          views={p.views}
          front={p.front}
          isFocused={p.isFocused}
          anchor={all}
          trigger={() => allBtn.current}
          onGo={p.onGo}
          onCloseTab={p.onClose}
          onOpenMenu={(v, rect) => {
            setAll(null)
            setMenu({ id: v.tab.id, anchor: rect, at: 'below' })
          }}
          onDismiss={() => setAll(null)}
        />
      )}
    </>
  )
}
