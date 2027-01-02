import {
  AlertTriangle,
  Check,
  CheckCheck,
  ChevronDown,
  ChevronRight,
  Clock,
  ExternalLink,
  GitBranch,
  Inbox,
  Mail,
  MailOpen,
  MoreHorizontal,
  RotateCcw,
  Search,
  Sparkles,
  X,
} from 'lucide-react'
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ApiError, errorText } from '../api'
import { Menu, MenuLayer, useToast, type MenuItem } from '../components/ui'
import { getLang, t, type I18nKey } from '../i18n'
import { modalShown } from '../shown'
import { local } from '../storage'
import { AgentIcon } from './agentIcons'
import { matchQuery, readSessionsNow } from './agents'
import { useCachedSubscriptions } from './Conversation'
import { InboxDetailPane, type InboxLiveBinding } from './InboxDetailPane'
import {
  INBOX_UNDO_TTL_MS,
  SHIFT_GUARD_MS,
  clampInboxListWidth,
  computeSnoozePresets,
  createShiftGuardState,
  formatInboxCardSourceLabel,
  formatInboxShortAgo,
  formatSnoozeUntil,
  inboxItemConversationKey,
  recordRowPositions,
  resolveInboxShortcut,
  resolveVisibleInboxSelection,
  shouldBlockShiftedClick,
  type GitLandedBadge,
  type InboxAskItem,
  type InboxDeliveryItem,
  type InboxDeliveryOutcomeKind,
  type InboxDeliveryUpdatedEntry,
  type InboxFilterKind,
  type InboxQueueItem,
  type InboxSnoozePreset,
  type InboxTabKind,
  type InboxV2Projection,
  type ShiftGuardRowSnapshot,
  type ShiftGuardState,
} from './inboxPolicy'
import { markInboxOutcomesRead, refreshInboxState, updateInboxDeliveries } from './inboxStore'
import type { SubscriptionItem } from './subscriptions'

const LIST_WIDTH_KEY = 'corral.inboxListWidth'
const DEFAULT_LIST_WIDTH = 360
const SPLIT_MIN_WIDTH = 760

export interface InboxReturnExpectedItem {
  id: number
  initialVersion: number
  initialReadAt: number
  outcomeKind: InboxDeliveryOutcomeKind
  agentSession: string
}

export interface InboxOpenWorkbenchMeta {
  expectedItems: InboxReturnExpectedItem[]
  nextItemKey: string | null
}

export interface InboxWorkspaceViewProps {
  projection: InboxV2Projection
  active: boolean
  isPhone?: boolean
  singleHostMode?: boolean
  loaded?: boolean
  loadError?: string | null
  onRetryLoad?: () => void
  tab?: InboxTabKind
  onTabChange?: (tab: InboxTabKind) => void
  filter?: InboxFilterKind
  onFilterChange?: (filter: InboxFilterKind) => void
  query?: string
  onQueryChange?: (query: string) => void
  snoozedOpen?: boolean
  onSnoozedOpenChange?: (open: boolean) => void
  initialScrollTop?: number
  onScrollTopChange?: (scrollTop: number) => void
  autoDrillSeq?: number
  onConsumeAutoDrill?: () => void
  openedItemKey: string | null
  onChangeOpenedItemKey: (key: string | null) => void
  onPhoneDetailChange?: (inDetail: boolean) => void
  resolveLiveBinding: (opts: {
    key?: string
    hostId: number
    server: string
    pane: string
    sessionId?: string
    instanceId?: string
  }) => InboxLiveBinding | null
  onOpenInWorkbench: (
    item: InboxQueueItem,
    explicitTargetKey?: string,
    meta?: InboxOpenWorkbenchMeta,
  ) => void
  onAskResolved?: (resolvedKey: string) => void
}

interface ActiveUndoBatch {
  action: 'mark_done' | 'snooze'
  entries: InboxDeliveryUpdatedEntry[]
  prevOpenedItemKey: string | null
  expiresAt: number
  dismissToast?: () => void
}

function readSavedListWidth(): number {
  try {
    const raw = local.get(LIST_WIDTH_KEY)
    const n = raw ? Number(raw) : NaN
    return Number.isFinite(n) && n >= 300 && n <= 500 ? Math.round(n) : DEFAULT_LIST_WIDTH
  } catch {
    return DEFAULT_LIST_WIDTH
  }
}

function formatShortDir(cwd: string): string {
  const s = (cwd || '').trim().replace(/\/+$/, '')
  if (!s || s === '~' || s === '/') return s || ''
  const parts = s.split('/').filter(Boolean)
  if (parts.length <= 1) return s
  return parts[parts.length - 1]
}

function providerFromProgram(program: string | undefined): string {
  const p = (program ?? '').trim().toLowerCase()
  if (!p) return ''
  if (p.includes('claude')) return 'claude'
  if (p.includes('codex')) return 'codex'
  if (p.startsWith('agy') || p.includes('antigravity')) return 'agy'
  if (p.startsWith('devin')) return 'devin'
  if (p.includes('opencode')) return 'opencode'
  return ''
}

function resolveQuotaResetMs(
  item: InboxDeliveryItem | null,
  subs: readonly SubscriptionItem[],
  nowMs: number,
): number | null {
  if (!item || subs.length === 0) return null
  const prov = providerFromProgram(item.program)
  if (!prov) return null
  const nowSec = Math.floor(nowMs / 1000)
  const matching = subs.filter((s) => s.provider === prov && !s.hidden)
  if (matching.length === 0) return null
  const hostMatched = matching.filter(
    (s) => s.host_id === item.hostId || s.hosts?.some((h) => h.host_id === item.hostId),
  )
  const pool = hostMatched.length > 0 ? hostMatched : matching
  let bestLimited = Infinity
  let bestAny = Infinity
  const inspectWin = (resetsAt: number | undefined, limited: boolean | undefined, used: number | undefined) => {
    if (!resetsAt || !Number.isFinite(resetsAt) || resetsAt <= nowSec + 60) return
    const ms = resetsAt * 1000
    if (limited || (typeof used === 'number' && used >= 95)) {
      if (ms < bestLimited) bestLimited = ms
    }
    if (ms < bestAny) bestAny = ms
  }
  for (const s of pool) {
    const q = s.quota
    if (!q?.known) continue
    inspectWin(q.five_hour?.resets_at, q.five_hour?.limited, q.five_hour?.used)
    inspectWin(q.daily?.resets_at, q.daily?.limited, q.daily?.used)
    inspectWin(q.weekly?.resets_at, q.weekly?.limited, q.weekly?.used)
    inspectWin(q.monthly?.resets_at, q.monthly?.limited, q.monthly?.used)
    if (q.credits?.resets_at) {
      inspectWin(q.credits.resets_at, q.credits.limit > 0 && q.credits.used >= q.credits.limit, undefined)
    }
    for (const g of q.groups ?? []) {
      inspectWin(g.five_hour?.resets_at, g.five_hour?.limited, g.five_hour?.used)
      inspectWin(g.weekly?.resets_at, g.weekly?.limited, g.weekly?.used)
    }
  }
  if (Number.isFinite(bestLimited)) return bestLimited
  if (Number.isFinite(bestAny)) return bestAny
  return null
}

function renderGitLandedShort(badge: GitLandedBadge): string {
  if (badge.kind === 'dirty') {
    return badge.count > 0 ? t('gitLanded.dirty', { n: badge.count }) : t('gitLanded.dirtyNoCount')
  }
  if (badge.kind === 'ahead') {
    return t('gitLanded.ahead', { base: badge.baseBranch, n: badge.count })
  }
  return t('gitLanded.landed', { base: badge.baseBranch })
}

function outcomeTagMeta(kind: InboxDeliveryOutcomeKind): { labelKey: I18nKey; tone: 'warn' | 'danger' } | null {
  switch (kind) {
    case 'rate_limit':
      return { labelKey: 'inbox.outcome.rateLimit', tone: 'warn' }
    case 'failed':
      return { labelKey: 'inbox.outcome.failed', tone: 'danger' }
    case 'abnormal_exit':
      return { labelKey: 'inbox.outcome.abnormalExit', tone: 'danger' }
    default:
      return null
  }
}

function formatPresetLabel(preset: InboxSnoozePreset, nowMs: number, lang: string): string {
  switch (preset.id) {
    case 'quota_reset':
      return t('inbox.snooze.quotaReset', { time: formatSnoozeUntil(preset.untilMs, nowMs, lang) })
    case '30m':
      return t('inbox.snooze.30m')
    case '2h':
      return t('inbox.snooze.2h')
    case 'tomorrow_9am':
      return t('inbox.snooze.tomorrow9')
  }
}

function isEditableEventTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  if (target.classList.contains('xterm-helper-textarea')) return false
  if (target.isContentEditable) return true
  if (target.tagName === 'TEXTAREA' || target.tagName === 'SELECT') return true
  if (target.tagName === 'INPUT') {
    const type = (target as HTMLInputElement).type
    return !['checkbox', 'radio', 'button', 'submit', 'range', 'color', 'file'].includes(type)
  }
  return false
}

export const InboxWorkspaceView = memo(function InboxWorkspaceView({
  projection,
  active,
  isPhone = false,
  singleHostMode = false,
  loaded = true,
  loadError = null,
  onRetryLoad,
  tab: controlledTab,
  onTabChange,
  filter: _controlledFilter,
  onFilterChange: _onFilterChange,
  query: controlledQuery,
  onQueryChange,
  snoozedOpen: controlledSnoozedOpen,
  onSnoozedOpenChange,
  initialScrollTop = 0,
  onScrollTopChange,
  autoDrillSeq = 0,
  onConsumeAutoDrill,
  openedItemKey,
  onChangeOpenedItemKey,
  onPhoneDetailChange,
  resolveLiveBinding,
  onOpenInWorkbench,
  onAskResolved,
}: InboxWorkspaceViewProps) {
  const toast = useToast()
  const subs = useCachedSubscriptions(active)
  const lang = getLang()

  const [localTab, setLocalTab] = useState<InboxTabKind>('pending')
  const [localQuery, setLocalQuery] = useState('')
  const [localSnoozedOpen, setLocalSnoozedOpen] = useState(false)

  const tab = controlledTab ?? localTab
  const setTab = useCallback(
    (next: InboxTabKind) => {
      setLocalTab(next)
      onTabChange?.(next)
    },
    [onTabChange],
  )
  const query = controlledQuery ?? localQuery
  const setQuery = useCallback(
    (next: string) => {
      setLocalQuery(next)
      onQueryChange?.(next)
    },
    [onQueryChange],
  )
  const snoozedOpen = controlledSnoozedOpen ?? localSnoozedOpen
  const setSnoozedOpen = useCallback(
    (next: boolean | ((v: boolean) => boolean)) => {
      const resolved = typeof next === 'function' ? next(controlledSnoozedOpen ?? localSnoozedOpen) : next
      setLocalSnoozedOpen(resolved)
      onSnoozedOpenChange?.(resolved)
    },
    [controlledSnoozedOpen, localSnoozedOpen, onSnoozedOpenChange],
  )

  const [drillOpen, setDrillOpen] = useState(false)
  const lastAutoDrillSeqRef = useRef(0)
  const [selectedAskTargetKey, setSelectedAskTargetKey] = useState<string | null>(null)
  const [busyKeys, setBusyKeys] = useState<Set<string>>(() => new Set())
  const [markingAll, setMarkingAll] = useState(false)
  const [manualUnreadHold, setManualUnreadHold] = useState<Set<string>>(() => new Set())
  const [snoozeTriggerSeq, setSnoozeTriggerSeq] = useState(0)
  const [replyFocusTriggerSeq, setReplyFocusTriggerSeq] = useState(0)
  const [quickReplyDrafts, setQuickReplyDrafts] = useState<ReadonlyMap<string, string>>(() => new Map())
  const [selectSeq, setSelectSeq] = useState(1)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [ctxMenu, setCtxMenu] = useState<{ item: InboxQueueItem; anchor: DOMRect; el: HTMLElement | null } | null>(null)

  const rootRef = useRef<HTMLDivElement>(null)
  const listScrollRef = useRef<HTMLDivElement>(null)
  const listScrollTopRef = useRef(initialScrollTop)
  const searchInputRef = useRef<HTMLInputElement>(null)
  const cardElsRef = useRef<Map<string, HTMLElement>>(new Map())
  const shiftGuardRef = useRef<ShiftGuardState>(createShiftGuardState())
  const voluntaryMutationRef = useRef(false)
  const undoBatchRef = useRef<ActiveUndoBatch | null>(null)
  const undoTimerRef = useRef<number | null>(null)
  const selectedKeyRef = useRef<string | null>(openedItemKey)
  selectedKeyRef.current = openedItemKey
  const selectedConvKeyRef = useRef<string | null>(null)

  // Measure container width for responsive split vs single-column drill-down.
  const [containerW, setContainerW] = useState<number>(() =>
    typeof window !== 'undefined' ? (isPhone ? window.innerWidth : Math.max(window.innerWidth - 48, 360)) : 1200,
  )
  const [desiredListW, setDesiredListW] = useState<number>(readSavedListWidth)

  useEffect(() => {
    const el = rootRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const update = () => {
      const w = Math.round(el.getBoundingClientRect().width)
      if (w > 0) setContainerW(w)
    }
    update()
    const ro = new ResizeObserver(update)
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const isSplitLayout = !isPhone && containerW >= SPLIT_MIN_WIDTH
  const clampedListW = clampInboxListWidth(desiredListW, containerW)
  const showDetailOnly = !isSplitLayout && drillOpen

  useEffect(() => {
    if (isPhone) {
      onPhoneDetailChange?.(drillOpen)
    }
    return () => {
      if (isPhone) onPhoneDetailChange?.(false)
    }
  }, [isPhone, drillOpen, onPhoneDetailChange])

  // Restore scroll position on mount, route return, or single-column/phone detail return.
  useLayoutEffect(() => {
    if (!active || showDetailOnly) return
    const targetTop = listScrollTopRef.current > 0 ? listScrollTopRef.current : initialScrollTop
    if (listScrollRef.current && targetTop > 0) {
      listScrollRef.current.scrollTop = targetTop
    }
  }, [active, showDetailOnly, initialScrollTop])

  // Refresh relative times every 30s while active.
  useEffect(() => {
    if (!active) return
    const id = window.setInterval(() => setNowMs(Date.now()), 30_000)
    return () => window.clearInterval(id)
  }, [active])

  // Clear undo timer on unmount.
  useEffect(() => {
    return () => {
      if (undoTimerRef.current !== null) window.clearTimeout(undoTimerRef.current)
    }
  }, [])

  // Drag resize grip for desktop split.
  const startGripDrag = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      if (!isSplitLayout) return
      e.preventDefault()
      const startX = e.clientX
      const startW = clampedListW
      const onMove = (ev: PointerEvent) => {
        const curContainer = rootRef.current?.getBoundingClientRect().width || containerW
        const next = clampInboxListWidth(startW + (ev.clientX - startX), curContainer)
        setDesiredListW(next)
      }
      const onUp = (ev: PointerEvent) => {
        const curContainer = rootRef.current?.getBoundingClientRect().width || containerW
        const finalW = clampInboxListWidth(startW + (ev.clientX - startX), curContainer)
        setDesiredListW(finalW)
        try {
          local.set(LIST_WIDTH_KEY, String(finalW))
        } catch {
          /* ignore */
        }
        window.removeEventListener('pointermove', onMove)
        window.removeEventListener('pointerup', onUp)
        window.removeEventListener('pointercancel', onUp)
      }
      window.addEventListener('pointermove', onMove)
      window.addEventListener('pointerup', onUp)
      window.addEventListener('pointercancel', onUp)
    },
    [isSplitLayout, clampedListW, containerW],
  )

  const matchesSearch = useCallback(
    (it: InboxQueueItem): boolean => {
      if (!query.trim()) return true
      return matchQuery(query, it.title, it.summary, it.hostName, it.cwd, it.branch, it.sourceLabel, it.program)
    },
    [query],
  )

  const filteredAsks = useMemo(() => {
    if (tab !== 'pending') return []
    return projection.asks.filter(matchesSearch)
  }, [tab, projection.asks, matchesSearch])

  const filteredPendingDeliveries = useMemo(() => {
    if (tab !== 'pending') return []
    return projection.pendingDeliveries.filter(matchesSearch)
  }, [tab, projection.pendingDeliveries, matchesSearch])

  const filteredSnoozedDeliveries = useMemo(() => {
    if (tab !== 'pending') return []
    return projection.snoozedDeliveries.filter(matchesSearch)
  }, [tab, projection.snoozedDeliveries, matchesSearch])

  const filteredRecentDeliveries = useMemo(() => {
    if (tab !== 'recent') return []
    return projection.recentDeliveries.filter(matchesSearch)
  }, [tab, projection.recentDeliveries, matchesSearch])

  // Real visible navigable queue for the active tab, search, and snoozed drawer.
  const navigableItems = useMemo((): InboxQueueItem[] => {
    if (tab === 'recent') return filteredRecentDeliveries
    const out: InboxQueueItem[] = [...filteredAsks, ...filteredPendingDeliveries]
    if (snoozedOpen) out.push(...filteredSnoozedDeliveries)
    return out
  }, [
    tab,
    filteredAsks,
    filteredPendingDeliveries,
    filteredSnoozedDeliveries,
    filteredRecentDeliveries,
    snoozedOpen,
  ])

  const navigableByKey = useMemo(() => {
    const map = new Map<string, InboxQueueItem>()
    for (const it of navigableItems) {
      if (!map.has(it.itemKey)) map.set(it.itemKey, it)
    }
    return map
  }, [navigableItems])

  const navigableConversationKeys = useMemo(() => {
    const map = new Map<string, string>()
    for (const it of navigableItems) {
      map.set(it.itemKey, inboxItemConversationKey(it))
    }
    return map
  }, [navigableItems])

  const navigableKeys = useMemo(() => navigableItems.map((it) => it.itemKey), [navigableItems])

  // Safe batch complete strictly targets persisted server records with normal completed ('done')
  // outcome only, ensuring 100% server-side `only_outcome_done: true` verification.
  const safeCompletableDeliveries = useMemo(
    () =>
      filteredPendingDeliveries.filter(
        (d) => !d.isLocalTransient && d.id > 0 && !d.pinnedCompleted && d.state === 'pending' && d.outcomeKind === 'done',
      ),
    [filteredPendingDeliveries],
  )

  // Phone return-bar "Done & next" auto-drill directly into the next item's detail view,
  // consuming the signal immediately so remounting cannot re-trigger unintended auto-drill.
  useEffect(() => {
    if (autoDrillSeq === 0) {
      lastAutoDrillSeqRef.current = 0
      return
    }
    if (!active || isSplitLayout) return
    if (autoDrillSeq > 0 && autoDrillSeq !== lastAutoDrillSeqRef.current) {
      lastAutoDrillSeqRef.current = autoDrillSeq
      if (openedItemKey && navigableKeys.includes(openedItemKey)) {
        setDrillOpen(true)
      }
      onConsumeAutoDrill?.()
    }
  }, [active, isSplitLayout, autoDrillSeq, openedItemKey, navigableKeys, onConsumeAutoDrill])

  // Strict consistency: selected item MUST belong to the currently visible navigable queue,
  // preserving selection across same-conversation delivery superseding.
  useEffect(() => {
    if (!active) return
    const dec = resolveVisibleInboxSelection({
      openedItemKey,
      navigableKeys,
      isSplitLayout,
      openedConversationKey: selectedConvKeyRef.current,
      navigableConversationKeys,
    })
    if (dec.nextKey !== openedItemKey) {
      selectedConvKeyRef.current = dec.nextKey ? navigableConversationKeys.get(dec.nextKey) ?? null : null
      setSelectSeq((n) => n + 1)
      onChangeOpenedItemKey(dec.nextKey)
    }
    if (dec.closeDrill) {
      setDrillOpen(false)
    }
  }, [active, openedItemKey, navigableKeys, navigableConversationKeys, isSplitLayout, onChangeOpenedItemKey])

  const selectedItem = openedItemKey ? navigableByKey.get(openedItemKey) ?? null : null
  if (selectedItem) {
    selectedConvKeyRef.current = inboxItemConversationKey(selectedItem)
  } else if (!openedItemKey) {
    selectedConvKeyRef.current = null
  }
  const navigableByKeyRef = useRef(navigableByKey)
  navigableByKeyRef.current = navigableByKey
  // P1-R2-04: Suppress automatic mark_read for unread deliveries restored via Undo
  // during the restored selection cycle so Undo preserves read_at === 0.
  const suppressAutoReadIdsRef = useRef<Set<number>>(new Set())

  // Clear manualUnreadHold and undo auto-read suppression when user switches away.
  const prevOpenedRef = useRef<string | null>(openedItemKey)
  useEffect(() => {
    const prev = prevOpenedRef.current
    prevOpenedRef.current = openedItemKey
    if (prev && prev !== openedItemKey) {
      if (prev.startsWith('deliv:')) {
        const prevId = Number(prev.slice(6))
        if (Number.isFinite(prevId) && prevId > 0) {
          suppressAutoReadIdsRef.current.delete(prevId)
        }
      }
      setManualUnreadHold((s) => {
        if (!s.has(prev)) return s
        const next = new Set(s)
        next.delete(prev)
        return next
      })
      setSelectedAskTargetKey(null)
    }
  }, [openedItemKey])

  // ShiftGuard snapshot tracking for pending queue rows.
  const trackedSnapshots = useMemo((): ShiftGuardRowSnapshot[] => {
    const out: ShiftGuardRowSnapshot[] = []
    let idx = 0
    for (const a of filteredAsks) out.push({ key: a.itemKey, index: idx++, section: 'ask' })
    for (const d of filteredPendingDeliveries) {
      out.push({ key: d.itemKey, index: idx++, section: 'outcome' })
    }
    return out
  }, [filteredAsks, filteredPendingDeliveries])

  useLayoutEffect(() => {
    const now = Date.now()
    const measured: ShiftGuardRowSnapshot[] = trackedSnapshots.map((row) => {
      const el = cardElsRef.current.get(row.key)
      return el ? { ...row, top: Math.round(el.getBoundingClientRect().top) } : row
    })
    const voluntary = voluntaryMutationRef.current
    voluntaryMutationRef.current = false
    shiftGuardRef.current = recordRowPositions(shiftGuardRef.current, measured, now, {
      voluntary,
      guardMs: SHIFT_GUARD_MS,
    })
  }, [trackedSnapshots])

  useEffect(() => {
    return () => {
      cardElsRef.current.clear()
    }
  }, [])

  const bindCardEl = useCallback((key: string, el: HTMLElement | null) => {
    if (el) cardElsRef.current.set(key, el)
    else cardElsRef.current.delete(key)
  }, [])

  const setItemsBusy = useCallback((keys: readonly string[], on: boolean) => {
    setBusyKeys((prev) => {
      const next = new Set(prev)
      for (const k of keys) {
        if (on) next.add(k)
        else next.delete(k)
      }
      return next
    })
  }, [])

  const setItemBusy = useCallback(
    (key: string, on: boolean) => setItemsBusy([key], on),
    [setItemsBusy],
  )

  const selectItem = useCallback(
    (item: InboxQueueItem, explicitAskTarget?: string) => {
      if (listScrollRef.current && !showDetailOnly) {
        const top = listScrollRef.current.scrollTop
        listScrollTopRef.current = top
        onScrollTopChange?.(top)
      }
      voluntaryMutationRef.current = true
      if (item.kind === 'delivery' && item.id > 0) {
        suppressAutoReadIdsRef.current.delete(item.id)
      }
      selectedConvKeyRef.current = inboxItemConversationKey(item)
      setSelectSeq((n) => n + 1)
      onChangeOpenedItemKey(item.itemKey)
      setSelectedAskTargetKey(explicitAskTarget ?? (item.kind === 'ask' ? item.askTargets[0]?.key ?? item.key : null))
      if (!isSplitLayout) setDrillOpen(true)
    },
    [isSplitLayout, onChangeOpenedItemKey, onScrollTopChange, showDetailOnly],
  )

  const handleQuickReplyDraftChange = useCallback((conversationKey: string, text: string) => {
    if (!conversationKey) return
    setQuickReplyDrafts((prev) => {
      const cur = prev.get(conversationKey) ?? ''
      if (cur === text) return prev
      const next = new Map(prev)
      if (!text) next.delete(conversationKey)
      else next.set(conversationKey, text)
      return next
    })
  }, [])

  const handleFocusSelectedCard = useCallback(() => {
    const key = selectedKeyRef.current
    if (key) {
      const cardEl = cardElsRef.current.get(key)
      if (cardEl) {
        const focusTarget =
          cardEl.querySelector<HTMLElement>('.inbox-card-main, .inbox-snoozed-main') ?? cardEl
        focusTarget.focus({ preventScroll: true })
        return
      }
    }
    listScrollRef.current?.focus()
  }, [])

  const handleBackToQueue = useCallback(() => {
    setDrillOpen(false)
  }, [])

  const clearUndoState = useCallback(() => {
    if (undoTimerRef.current !== null) {
      window.clearTimeout(undoTimerRef.current)
      undoTimerRef.current = null
    }
    undoBatchRef.current?.dismissToast?.()
    undoBatchRef.current = null
  }, [])

  const executeUndo = useCallback(async () => {
    const batch = undoBatchRef.current
    if (!batch || Date.now() > batch.expiresAt) {
      clearUndoState()
      return
    }
    clearUndoState()
    // P1-R2-04: Pre-register unread restored IDs BEFORE awaiting updateInboxDeliveries
    // so synchronous store updates & auto-select cannot fire mark_read before await resumes.
    const unreadRestoreIds = batch.entries.filter((e) => e.prev_read_at === 0).map((e) => e.id)
    for (const id of unreadRestoreIds) suppressAutoReadIdsRef.current.add(id)
    try {
      const res = await updateInboxDeliveries({
        action: 'restore',
        atomic: batch.entries.length > 1,
        items: batch.entries.map((e) => ({
          id: e.id,
          expected_version: e.version,
          restore_state: e.prev_state,
          restore_snoozed_until: e.prev_snoozed_until,
          restore_read_at: e.prev_read_at,
        })),
      })
      const restoredIds = new Set(res.updated.map((u) => u.id))
      for (const id of unreadRestoreIds) {
        if (!restoredIds.has(id)) suppressAutoReadIdsRef.current.delete(id)
      }
      if (res.updated.length === 0) {
        toast(t('inbox.undoConflict'), true)
        void refreshInboxState()
        return
      }
      if (res.skipped_conflict.length > 0 || res.skipped_not_found.length > 0) {
        toast(t('inbox.undoConflict'), true)
        void refreshInboxState()
      } else {
        toast(t('inbox.undoneToast'))
      }
      if (res.updated.length === 1) {
        const restoredKey = `deliv:${res.updated[0].id}`
        const prevKey = batch.prevOpenedItemKey
        if (prevKey && prevKey !== restoredKey) {
          // Keep/restore the card that was selected before the undone action; do not steal focus.
          if (selectedKeyRef.current !== prevKey && navigableByKeyRef.current.has(prevKey)) {
            onChangeOpenedItemKey(prevKey)
          }
        } else if (selectedKeyRef.current !== restoredKey) {
          setSelectSeq((n) => n + 1)
          onChangeOpenedItemKey(restoredKey)
        }
      }
    } catch (err) {
      for (const id of unreadRestoreIds) suppressAutoReadIdsRef.current.delete(id)
      toast(errorText(err), true)
    }
  }, [clearUndoState, toast, onChangeOpenedItemKey])

  const registerUndoToast = useCallback(
    (
      action: 'mark_done' | 'snooze',
      entries: InboxDeliveryUpdatedEntry[],
      message: string,
      prevOpenedItemKey: string | null,
    ) => {
      if (entries.length === 0) return
      clearUndoState()
      const expiresAt = Date.now() + INBOX_UNDO_TTL_MS
      const dismiss = toast(
        message,
        false,
        {
          label: t('inbox.action.undo'),
          run: () => void executeUndo(),
        },
        { durationMs: INBOX_UNDO_TTL_MS },
      )
      undoBatchRef.current = { action, entries, prevOpenedItemKey, expiresAt, dismissToast: dismiss }
      undoTimerRef.current = window.setTimeout(() => {
        undoTimerRef.current = null
        undoBatchRef.current = null
      }, INBOX_UNDO_TTL_MS)
    },
    [clearUndoState, toast, executeUndo],
  )

  const advanceAfterResolving = useCallback(
    (resolvedKeysInput: string | readonly string[], currentList: readonly InboxQueueItem[]) => {
      const resolvedKeys = typeof resolvedKeysInput === 'string' ? [resolvedKeysInput] : resolvedKeysInput
      const resolvedSet = new Set(resolvedKeys)
      // Only auto-advance if the user has NOT already moved focus elsewhere.
      if (!selectedKeyRef.current || !resolvedSet.has(selectedKeyRef.current)) return
      const idx = currentList.findIndex((x) => x.itemKey === selectedKeyRef.current)
      const remaining = currentList.filter((x) => !resolvedSet.has(x.itemKey))
      if (remaining.length === 0) {
        selectedConvKeyRef.current = null
        onChangeOpenedItemKey(null)
        if (!isSplitLayout) setDrillOpen(false)
        return
      }
      const next = idx >= 0 && idx < remaining.length ? remaining[idx] : remaining[remaining.length - 1]
      selectedConvKeyRef.current = inboxItemConversationKey(next)
      setSelectSeq((n) => n + 1)
      onChangeOpenedItemKey(next.itemKey)
    },
    [isSplitLayout, onChangeOpenedItemKey],
  )

  const handleAutoMarkRead = useCallback(
    (item: InboxDeliveryItem) => {
      if (item.id <= 0 || !item.unread || item.pinnedCompleted) return
      if (suppressAutoReadIdsRef.current.has(item.id)) return
      void updateInboxDeliveries({
        action: 'mark_read',
        items: [{ id: item.id, expected_version: item.version }],
      }).catch(() => {
        // Silent retry on next refresh
      })
    },
    [],
  )

  const handleToggleRead = useCallback(
    (item: InboxDeliveryItem) => {
      if (item.id <= 0 || item.pinnedCompleted || item.state === 'done') return
      const wantUnread = !item.unread
      if (wantUnread) {
        setManualUnreadHold((prev) => new Set(prev).add(item.itemKey))
      } else {
        setManualUnreadHold((prev) => {
          if (!prev.has(item.itemKey)) return prev
          const next = new Set(prev)
          next.delete(item.itemKey)
          return next
        })
      }
      setItemBusy(item.itemKey, true)
      void updateInboxDeliveries({
        action: wantUnread ? 'mark_unread' : 'mark_read',
        items: [{ id: item.id, expected_version: item.version }],
      })
        .then(
          (res) => {
            if (res.skipped_conflict.length > 0) void refreshInboxState()
          },
          (err) => toast(errorText(err), true),
        )
        .finally(() => setItemBusy(item.itemKey, false))
    },
    [setItemBusy, toast],
  )

  const handleMarkDone = useCallback(
    (item: InboxDeliveryItem) => {
      if (item.pinnedCompleted || item.state === 'done') return
      voluntaryMutationRef.current = true
      const prevOpened = selectedKeyRef.current
      const snapVisible = navigableItems
      const targetKey = item.itemKey
      setItemBusy(targetKey, true)

      if (item.isLocalTransient || item.id <= 0) {
        void markInboxOutcomesRead([
          {
            host_id: item.hostId,
            server: item.server,
            pane: item.pane,
            session: item.agentSession,
            session_id: item.sessionId,
            round: item.round,
            mark: item.turnMark || item.mark,
            read_cursor: item.readCursor,
          },
        ])
          .then(
            () => {
              readSessionsNow()
              advanceAfterResolving(targetKey, snapVisible)
              toast(t('inbox.markedDoneOne'))
            },
            (err) => toast(errorText(err), true),
          )
          .finally(() => setItemBusy(targetKey, false))
        return
      }

      void updateInboxDeliveries({
        action: 'mark_done',
        items: [{ id: item.id, expected_version: item.version }],
      })
        .then(
          (res) => {
            if (res.skipped_conflict.length > 0 && res.updated.length === 0) {
              toast(t('inbox.updateConflict'), true)
              void refreshInboxState()
              return
            }
            if (res.updated.length > 0) {
              readSessionsNow()
              advanceAfterResolving(targetKey, snapVisible)
              registerUndoToast('mark_done', res.updated, t('inbox.markedDoneOne'), prevOpened)
            }
          },
          (err) => toast(errorText(err), true),
        )
        .finally(() => setItemBusy(targetKey, false))
    },
    [navigableItems, setItemBusy, advanceAfterResolving, registerUndoToast, toast],
  )

  const handleQuickReplySent = useCallback(
    (item: InboxDeliveryItem) => {
      voluntaryMutationRef.current = true
      advanceAfterResolving(item.itemKey, navigableItems)
    },
    [advanceAfterResolving, navigableItems],
  )

  const handleMarkAllVisibleDone = useCallback(() => {
    const targets = safeCompletableDeliveries
    if (targets.length === 0 || markingAll) return
    voluntaryMutationRef.current = true
    const prevOpened = selectedKeyRef.current
    setMarkingAll(true)
    const targetKeySet = new Set(targets.map((d) => d.itemKey))
    const selectedWillClear = openedItemKey !== null && targetKeySet.has(openedItemKey)
    const remainingAfter = navigableItems.filter((x) => !targetKeySet.has(x.itemKey))

    void updateInboxDeliveries({
      action: 'mark_done',
      only_outcome_done: true,
      items: targets.map((d) => ({ id: d.id, expected_version: d.version })),
    })
      .then(
        (res) => {
          const allUpdated = res.updated
          const totalConflict = res.skipped_conflict.length
          const totalDone = allUpdated.length
          readSessionsNow()
          if (selectedWillClear && selectedKeyRef.current === openedItemKey && totalDone > 0) {
            if (isSplitLayout) {
              onChangeOpenedItemKey(remainingAfter[0]?.itemKey ?? null)
            } else {
              setDrillOpen(false)
              onChangeOpenedItemKey(null)
            }
          }
          if (totalConflict > 0) void refreshInboxState()
          if (totalDone === 0 && totalConflict > 0) {
            toast(t('inbox.updateConflict'), true)
            return
          }
          const msg =
            totalConflict > 0
              ? t('inbox.markedAllDonePartialToast', { n: totalDone, skipped: totalConflict })
              : t('inbox.markedAllDoneToast', { n: totalDone })
          if (allUpdated.length > 0) {
            registerUndoToast('mark_done', allUpdated, msg, prevOpened)
          }
        },
        (err) => toast(errorText(err), true),
      )
      .finally(() => setMarkingAll(false))
  }, [
    safeCompletableDeliveries,
    markingAll,
    openedItemKey,
    navigableItems,
    isSplitLayout,
    onChangeOpenedItemKey,
    registerUndoToast,
    toast,
  ])

  const handleSnooze = useCallback(
    (item: InboxDeliveryItem, preset: InboxSnoozePreset) => {
      if (item.id <= 0 || !item.canSnooze) return
      voluntaryMutationRef.current = true
      const prevOpened = selectedKeyRef.current
      const snapVisible = navigableItems
      setItemBusy(item.itemKey, true)
      void updateInboxDeliveries({
        action: 'snooze',
        items: [{ id: item.id, expected_version: item.version }],
        until_ms: preset.untilMs,
      })
        .then(
          (res) => {
            if (res.skipped_blocked.length > 0) {
              toast(t('inbox.cannotSnoozeBlocked'), true)
              return
            }
            if (res.skipped_conflict.length > 0) {
              toast(t('inbox.updateConflict'), true)
              void refreshInboxState()
              return
            }
            if (res.updated.length > 0) {
              advanceAfterResolving(item.itemKey, snapVisible)
              registerUndoToast(
                'snooze',
                res.updated,
                t('inbox.snoozedUntilToast', { time: formatSnoozeUntil(preset.untilMs, Date.now(), lang) }),
                prevOpened,
              )
            }
          },
          (err) => {
            if (err instanceof ApiError && err.code === 'cannot_snooze_blocked') {
              toast(t('inbox.cannotSnoozeBlocked'), true)
            } else {
              toast(errorText(err), true)
            }
          },
        )
        .finally(() => setItemBusy(item.itemKey, false))
    },
    [navigableItems, setItemBusy, advanceAfterResolving, registerUndoToast, toast, lang],
  )

  const handleUnsnooze = useCallback(
    (item: InboxDeliveryItem) => {
      if (item.id <= 0) return
      voluntaryMutationRef.current = true
      setItemBusy(item.itemKey, true)
      void updateInboxDeliveries({
        action: 'unsnooze',
        items: [{ id: item.id, expected_version: item.version }],
      })
        .then(
          (res) => {
            if (res.skipped_conflict.length > 0) {
              toast(t('inbox.updateConflict'), true)
              void refreshInboxState()
              return
            }
            if (res.updated.length > 0) {
              toast(t('inbox.unsnoozedToast'))
            }
          },
          (err) => toast(errorText(err), true),
        )
        .finally(() => setItemBusy(item.itemKey, false))
    },
    [setItemBusy, toast],
  )

  const handleReopen = useCallback(
    (item: InboxDeliveryItem) => {
      if (item.id <= 0) return
      voluntaryMutationRef.current = true
      const snapVisible = navigableItems
      setItemBusy(item.itemKey, true)
      void updateInboxDeliveries({
        action: 'reopen',
        items: [{ id: item.id, expected_version: item.version }],
      })
        .then(
          (res) => {
            if (res.skipped_conflict.length > 0) {
              toast(t('inbox.updateConflict'), true)
              void refreshInboxState()
              return
            }
            if (res.updated.length > 0) {
              if (tab === 'recent') {
                advanceAfterResolving(item.itemKey, snapVisible)
              }
              toast(t('inbox.reopenedToast'))
            }
          },
          (err) => toast(errorText(err), true),
        )
        .finally(() => setItemBusy(item.itemKey, false))
    },
    [navigableItems, tab, setItemBusy, advanceAfterResolving, toast],
  )

  const handleAskResolvedLocal = useCallback(
    (resolvedTargetKey: string) => {
      onAskResolved?.(resolvedTargetKey)
      if (selectedItem?.kind === 'ask' && selectedItem.askTargets.length > 1) {
        const nextSibling = selectedItem.askTargets.find((tgt) => tgt.key !== resolvedTargetKey)
        if (nextSibling) {
          setSelectedAskTargetKey(nextSibling.key)
          return
        }
      }
      if (selectedItem?.kind === 'ask') {
        advanceAfterResolving(selectedItem.itemKey, navigableItems)
      }
    },
    [onAskResolved, selectedItem, advanceAfterResolving, navigableItems],
  )

  const openInWorkbenchWithMeta = useCallback(
    (item: InboxQueueItem, explicitTargetKey?: string) => {
      const expectedItems: InboxReturnExpectedItem[] =
        item.kind === 'delivery' && !item.pinnedCompleted && item.state === 'pending' && !item.isLocalTransient && item.id > 0
          ? [
              {
                id: item.id,
                initialVersion: item.version,
                initialReadAt: item.readAt,
                outcomeKind: item.outcomeKind,
                agentSession: item.agentSession,
              },
            ]
          : []
      const curIdx = navigableItems.findIndex((x) => x.itemKey === item.itemKey)
      const remaining = navigableItems.filter((x) => x.itemKey !== item.itemKey)
      const nextCandidate =
        remaining.length === 0
          ? null
          : curIdx >= 0 && curIdx < remaining.length
            ? remaining[curIdx].itemKey
            : remaining[remaining.length - 1].itemKey
      onOpenInWorkbench(item, explicitTargetKey, {
        expectedItems,
        nextItemKey: nextCandidate,
      })
    },
    [navigableItems, onOpenInWorkbench],
  )

  // Safe inbox keyboard navigation & triage shortcuts (strictly bound to navigableItems).
  useEffect(() => {
    if (!active || isPhone) return
    const onKeyDown = (e: KeyboardEvent) => {
      const targetEl = e.target instanceof Element ? e.target : null
      const inRoot = !targetEl || targetEl === document.body || Boolean(rootRef.current?.contains(targetEl))
      if (!inRoot) return
      if (targetEl?.closest('[data-inbox-quick-reply="true"]')) return
      const inMenu = Boolean(document.querySelector('[role="menu"]'))
      const inApprovalForm = Boolean(targetEl?.closest('.convo-ask, .convo-ask-stack, .reply-dialog'))
      const inTerminal = Boolean(targetEl?.closest('.xterm'))
      const inInput = isEditableEventTarget(e.target)
      const inInteractiveControl = Boolean(
        targetEl?.closest('button, a, [role="menuitem"]') &&
          !targetEl.closest('.inbox-card-main, .inbox-snoozed-main'),
      )

      const act = resolveInboxShortcut(e, {
        active,
        modalOpen: modalShown(),
        menuOpen: inMenu,
        inInput,
        inTerminal,
        inApprovalForm,
        tab,
        selectedKind: selectedItem ? selectedItem.kind : null,
        selectedPinnedCompleted: selectedItem?.kind === 'delivery' ? selectedItem.pinnedCompleted : false,
        selectedCanSnooze: selectedItem?.kind === 'delivery' ? selectedItem.canSnooze && selectedItem.id > 0 : false,
        canOpenDetail: !isSplitLayout && !showDetailOnly && Boolean(selectedItem) && !inInteractiveControl,
        canUndo: Boolean(undoBatchRef.current && Date.now() <= undoBatchRef.current.expiresAt),
      })
      if (act.action === 'ignore') return

      e.preventDefault()
      e.stopPropagation()

      switch (act.action) {
        case 'move': {
          if (navigableItems.length === 0) return
          const curIdx = selectedItem ? navigableItems.findIndex((x) => x.itemKey === selectedItem.itemKey) : -1
          const nextIdx =
            curIdx < 0
              ? act.delta > 0
                ? 0
                : navigableItems.length - 1
              : Math.max(0, Math.min(navigableItems.length - 1, curIdx + act.delta))
          const nextItem = navigableItems[nextIdx]
          if (nextItem) {
            if (nextItem.kind === 'delivery' && nextItem.id > 0) {
              suppressAutoReadIdsRef.current.delete(nextItem.id)
            }
            setSelectSeq((n) => n + 1)
            onChangeOpenedItemKey(nextItem.itemKey)
            setSelectedAskTargetKey(nextItem.kind === 'ask' ? nextItem.askTargets[0]?.key ?? nextItem.key : null)
            const cardEl = cardElsRef.current.get(nextItem.itemKey)
            if (cardEl) {
              cardEl.scrollIntoView({ block: 'nearest' })
              if (document.activeElement !== searchInputRef.current) {
                const focusTarget =
                  cardEl.querySelector<HTMLElement>('.inbox-card-main, .inbox-snoozed-main') ??
                  cardEl
                focusTarget.focus({ preventScroll: true })
              }
            }
          }
          break
        }
        case 'open_detail':
          if (selectedItem && !isSplitLayout && !showDetailOnly) {
            selectItem(selectedItem)
          }
          break
        case 'mark_done':
          if (selectedItem?.kind === 'delivery') handleMarkDone(selectedItem)
          break
        case 'focus_reply':
          if (selectedItem?.kind === 'delivery') setReplyFocusTriggerSeq((n) => n + 1)
          break
        case 'toggle_read':
          if (selectedItem?.kind === 'delivery') handleToggleRead(selectedItem)
          break
        case 'open_snooze':
          if (selectedItem?.kind === 'delivery') setSnoozeTriggerSeq((n) => n + 1)
          break
        case 'reopen':
          if (selectedItem?.kind === 'delivery') handleReopen(selectedItem)
          break
        case 'open_workbench':
          if (selectedItem) {
            openInWorkbenchWithMeta(
              selectedItem,
              selectedItem.kind === 'ask' ? selectedAskTargetKey ?? undefined : undefined,
            )
          }
          break
        case 'focus_search':
          searchInputRef.current?.focus()
          searchInputRef.current?.select()
          break
        case 'escape':
          if (query.trim()) {
            setQuery('')
            searchInputRef.current?.blur()
            listScrollRef.current?.focus()
          } else if (showDetailOnly) {
            setDrillOpen(false)
          } else if (document.activeElement === searchInputRef.current) {
            searchInputRef.current?.blur()
            listScrollRef.current?.focus()
          }
          break
        case 'undo':
          void executeUndo()
          break
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [
    active,
    isPhone,
    isSplitLayout,
    tab,
    selectedItem,
    navigableItems,
    query,
    showDetailOnly,
    selectedAskTargetKey,
    onChangeOpenedItemKey,
    selectItem,
    handleMarkDone,
    handleToggleRead,
    handleReopen,
    openInWorkbenchWithMeta,
    executeUndo,
    setQuery,
  ])

  const hasLiveSessionFor = useCallback(
    (item: InboxQueueItem): boolean => {
      if (item.kind === 'ask') return true
      if (item.liveMatch.liveKey) return true
      return Boolean(
        resolveLiveBinding({
          key: item.liveMatch.liveKey ?? undefined,
          hostId: item.hostId,
          server: item.server,
          pane: item.liveMatch.livePane || item.pane,
          sessionId: item.liveMatch.liveSessionId || item.sessionId,
          instanceId: item.instanceId || undefined,
        }),
      )
    },
    [resolveLiveBinding],
  )

  const buildCardMenuItems = useCallback(
    (item: InboxQueueItem): (MenuItem | null)[] => {
      const out: (MenuItem | null)[] = []
      const now = Date.now()
      if (item.kind === 'delivery') {
        if (item.id > 0 && !item.pinnedCompleted && item.state !== 'done') {
          out.push({
            label: item.unread ? t('inbox.action.markRead') : t('inbox.action.markUnread'),
            icon: item.unread ? <MailOpen size={14} aria-hidden="true" /> : <Mail size={14} aria-hidden="true" />,
            onSelect: () => handleToggleRead(item),
          })
        }
        if (item.id > 0 && item.canSnooze && !item.pinnedCompleted) {
          const qReset = resolveQuotaResetMs(item, subs, now)
          const presets = computeSnoozePresets(now, { quotaResetMs: qReset })
          presets.forEach((preset, idx) => {
            out.push({
              label: `${t('inbox.snooze.prefix')}${formatPresetLabel(preset, now, lang)}`,
              icon: <Clock size={14} aria-hidden="true" />,
              separator: idx === 0 && out.length > 0,
              onSelect: () => handleSnooze(item, preset),
            })
          })
        }
        if (item.state === 'snoozed') {
          out.push({
            label: t('inbox.action.unsnooze'),
            icon: <RotateCcw size={14} aria-hidden="true" />,
            onSelect: () => handleUnsnooze(item),
          })
        }
        if (item.state === 'done' || item.pinnedCompleted) {
          out.push({
            label: t('inbox.action.reopen'),
            icon: <RotateCcw size={14} aria-hidden="true" />,
            onSelect: () => handleReopen(item),
          })
        }
      }
      if (hasLiveSessionFor(item)) {
        out.push({
          label:
            item.kind === 'delivery' && !item.liveMatch.isLive
              ? t('inbox.viewCurrentSession')
              : t('inbox.openInWorkbench'),
          icon: <ExternalLink size={14} aria-hidden="true" />,
          separator: out.length > 0,
          onSelect: () => openInWorkbenchWithMeta(item),
        })
      }
      return out
    },
    [subs, lang, hasLiveSessionFor, handleToggleRead, handleSnooze, handleUnsnooze, handleReopen, openInWorkbenchWithMeta],
  )

  const syncSelectionOnKeyboardFocus = useCallback(
    (item: InboxQueueItem, el: HTMLElement) => {
      if (openedItemKey === item.itemKey) return
      let focusVisible = false
      try {
        focusVisible = el.matches(':focus-visible')
      } catch {
        focusVisible = false
      }
      if (!focusVisible) return
      if (item.kind === 'delivery' && item.id > 0) {
        suppressAutoReadIdsRef.current.delete(item.id)
      }
      setSelectSeq((n) => n + 1)
      onChangeOpenedItemKey(item.itemKey)
      setSelectedAskTargetKey(item.kind === 'ask' ? item.askTargets[0]?.key ?? item.key : null)
    },
    [openedItemKey, onChangeOpenedItemKey],
  )

  const renderCard = (item: InboxQueueItem) => {
    const isSelected = openedItemKey === item.itemKey
    const isBusy = busyKeys.has(item.itemKey)
    const isAsk = item.kind === 'ask'
    const deliv = item.kind === 'delivery' ? item : null
    const isUnread = isAsk || Boolean(deliv && deliv.unread && !deliv.pinnedCompleted && deliv.state !== 'done')
    const dirShort = formatShortDir(item.cwd)
    const showHost = !singleHostMode && !!item.hostName
    const cardSource = item.hasMultiSourceOnHost ? formatInboxCardSourceLabel(item.sourceLabel) : ''
    const locParts = [
      showHost ? item.hostName : '',
      cardSource,
      dirShort,
    ].filter(Boolean)
    const ts = isAsk
      ? item.waitingSince || item.since
      : tab === 'recent' && deliv?.doneAt
        ? deliv.doneAt
        : deliv?.createdAt ?? 0

    // Dot semantics: ONLY indicates live ask (amber breathing) or unread delivery (primary accent).
    // Read / done / pinned deliveries never display a lingering green dot.
    const dotClass = isAsk ? 'is-ask' : isUnread ? 'is-unread' : 'is-hidden'
    const outcomeTag = deliv ? outcomeTagMeta(deliv.outcomeKind) : null
    const hasDiff = deliv && (deliv.linesAdded !== null || deliv.linesRemoved !== null)
    const menuItemsList = buildCardMenuItems(item).filter(Boolean)

    return (
      <div
        key={item.itemKey}
        ref={(el) => bindCardEl(item.itemKey, el)}
        role="listitem"
        tabIndex={-1}
        data-inbox-item-key={item.itemKey}
        className={
          'inbox-card' +
          (isAsk ? ' is-ask' : ' is-delivery') +
          (isSelected ? ' is-selected' : '') +
          (isUnread ? ' is-unread' : ' is-read') +
          (deliv?.pinnedCompleted ? ' is-pinned-done' : '')
        }
        aria-current={isSelected ? 'true' : undefined}
        onContextMenu={(e) => {
          if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
          const items = buildCardMenuItems(item).filter(Boolean) as MenuItem[]
          if (items.length === 0) return
          e.preventDefault()
          setCtxMenu({
            item,
            anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
            el: e.currentTarget,
          })
        }}
      >
        <div className="inbox-card-row">
          <button
            type="button"
            className="inbox-card-main"
            onFocus={(e) => syncSelectionOnKeyboardFocus(item, e.currentTarget)}
            onClick={() => {
              if (shouldBlockShiftedClick(shiftGuardRef.current, item.itemKey, Date.now())) return
              selectItem(item)
            }}
          >
            {/* Tier 1: semantic unread/ask dot + agent icon + title + inline tags */}
            <span className="inbox-card-top">
              <span className={'inbox-card-dot ' + dotClass} aria-hidden="true" />
              <span className="inbox-card-ico">
                <AgentIcon program={item.program} size={14} bare />
              </span>
              <span className="inbox-card-title">{item.title}</span>
              {outcomeTag && (
                <span className={'inbox-tag is-' + outcomeTag.tone}>{t(outcomeTag.labelKey)}</span>
              )}
              {isAsk && (item as InboxAskItem).isOrphanChild && (
                <span className="inbox-tag is-child">{t('inbox.orphanChildTag')}</span>
              )}
              {deliv?.pinnedCompleted && (
                <span className="inbox-tag is-muted">{t('inbox.pinnedDoneTag')}</span>
              )}
              {isAsk && (item as InboxAskItem).aggregatedChild && (
                <span className="inbox-tag is-child" title={(item as InboxAskItem).aggregatedChild!.title}>
                  <Sparkles size={10} aria-hidden="true" />
                  <span>
                    {(item as InboxAskItem).aggregatedChild!.count > 1
                      ? t('inbox.childAskShortMany', { n: (item as InboxAskItem).aggregatedChild!.count })
                      : t('inbox.childAskShortOne')}
                  </span>
                </span>
              )}
            </span>

            {/* Tier 2: core decision/result summary (omitted when empty for normal done) */}
            {item.summary && <span className="inbox-card-summary">{item.summary}</span>}

            {/* Tier 3: host · dir (+ source) + branch/git badge + optional right-aligned real diff */}
            {(locParts.length > 0 || item.branch || item.gitLandedBadge || hasDiff) && (
              <span className="inbox-card-meta">
                <span className="inbox-card-meta-left">
                  {locParts.length > 0 && (
                    <span className="inbox-card-loc" title={item.cwd || locParts.join(' · ')}>
                      {locParts.join(' · ')}
                    </span>
                  )}
                  {item.branch && (
                    <span className="inbox-card-branch" title={item.branch}>
                      <GitBranch size={11} aria-hidden="true" />
                      <span>{item.branch}</span>
                    </span>
                  )}
                  {item.gitLandedBadge && item.gitLandedBadge.kind !== 'landed' && (
                    <span className={'inbox-card-git is-' + item.gitLandedBadge.tone}>
                      {renderGitLandedShort(item.gitLandedBadge)}
                    </span>
                  )}
                </span>
                {hasDiff && (
                  <span className="inbox-card-diff">
                    <span className="inbox-diff-add">+{deliv.linesAdded ?? 0}</span>
                    <span className="inbox-diff-del">-{deliv.linesRemoved ?? 0}</span>
                  </span>
                )}
              </span>
            )}
          </button>

          {/* Fixed trailing slot: static relative time; hover/focus/touch shows unoccluded quick actions */}
          <span className="inbox-card-trail" onClick={(e) => e.stopPropagation()}>
            {ts > 0 && <span className="inbox-card-time">{formatInboxShortAgo(ts, nowMs, lang)}</span>}
            {deliv && deliv.state === 'pending' && !deliv.pinnedCompleted && (
              <button
                type="button"
                className="inbox-card-act-btn"
                disabled={isBusy}
                aria-label={t('inbox.action.markDone')}
                title={`${t('inbox.action.markDone')} (E)`}
                onClick={(e) => {
                  e.stopPropagation()
                  if (shouldBlockShiftedClick(shiftGuardRef.current, item.itemKey, Date.now())) return
                  handleMarkDone(deliv)
                }}
              >
                <Check size={13} aria-hidden="true" />
              </button>
            )}
            {deliv && deliv.state === 'done' && tab === 'recent' && (
              <button
                type="button"
                className="inbox-card-act-btn"
                disabled={isBusy}
                aria-label={t('inbox.action.reopen')}
                title={`${t('inbox.action.reopen')} (R)`}
                onClick={(e) => {
                  e.stopPropagation()
                  handleReopen(deliv)
                }}
              >
                <RotateCcw size={13} aria-hidden="true" />
              </button>
            )}
            {menuItemsList.length > 0 && (
              <span className="inbox-card-menu">
                <Menu
                  label={t('common.more')}
                  heading={item.title}
                  items={() => buildCardMenuItems(item)}
                  button={(open, toggle) => (
                    <button
                      type="button"
                      className="inbox-card-menu-btn"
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
          </span>
        </div>
      </div>
    )
  }

  const selectedDelivery = selectedItem?.kind === 'delivery' ? selectedItem : null
  const selectedConvKey = selectedItem ? inboxItemConversationKey(selectedItem) : ''
  const selectedQuickReplyDraft = selectedConvKey ? quickReplyDrafts.get(selectedConvKey) ?? '' : ''
  const selectedQuotaResetMs = useMemo(
    () => resolveQuotaResetMs(selectedDelivery, subs, nowMs),
    [selectedDelivery, subs, nowMs],
  )

  const selectedNavIdx = useMemo(
    () => (selectedItem ? navigableItems.findIndex((x) => x.itemKey === selectedItem.itemKey) : -1),
    [selectedItem, navigableItems],
  )
  const canPrevDetail = selectedNavIdx > 0
  const canNextDetail = selectedNavIdx >= 0 && selectedNavIdx < navigableItems.length - 1
  const handlePrevDetail = useCallback(() => {
    if (selectedNavIdx > 0) selectItem(navigableItems[selectedNavIdx - 1])
  }, [selectedNavIdx, navigableItems, selectItem])
  const handleNextDetail = useCallback(() => {
    if (selectedNavIdx >= 0 && selectedNavIdx < navigableItems.length - 1) {
      selectItem(navigableItems[selectedNavIdx + 1])
    }
  }, [selectedNavIdx, navigableItems, selectItem])

  const pendingEmpty = filteredAsks.length === 0 && filteredPendingDeliveries.length === 0
  const recentEmpty = filteredRecentDeliveries.length === 0
  const hasSearch = query.trim().length > 0
  const searchPlaceholderText = t('inbox.searchPlaceholder')

  const showInitialSyncState = !loaded && pendingEmpty && recentEmpty && !hasSearch
  const showSectionHeaders = filteredAsks.length > 0 && filteredPendingDeliveries.length > 0
  const allVisibleCompletable =
    safeCompletableDeliveries.length > 0 && safeCompletableDeliveries.length === navigableItems.length
  const batchCompleteLabel = allVisibleCompletable
    ? t('inbox.markAllDone')
    : t('inbox.markAllResultsDone', { n: safeCompletableDeliveries.length })
  const batchCompleteTip = allVisibleCompletable
    ? t('inbox.markAllDoneTip', { n: safeCompletableDeliveries.length })
    : t('inbox.markAllResultsDoneTip', { n: safeCompletableDeliveries.length })

  const batchCompleteBtn =
    tab === 'pending' && safeCompletableDeliveries.length > 0 ? (
      <button
        type="button"
        className={'inbox-ws-clear-btn' + (isPhone ? ' is-compact' : '')}
        disabled={markingAll}
        aria-label={batchCompleteLabel}
        title={batchCompleteTip}
        onClick={handleMarkAllVisibleDone}
      >
        <CheckCheck size={isPhone ? 15 : 13} aria-hidden="true" />
        {!isPhone && <span>{batchCompleteLabel}</span>}
      </button>
    ) : null

  const listPane = (
    <div
      className="inbox-ws-list"
      style={isSplitLayout ? { width: `${clampedListW}px` } : undefined}
      data-testid="inbox-v2-list"
    >
      {/* Unified Tier 1 Header (Desktop & Phone): [ Pending N | Recent ] + safe batch complete */}
      <div className="inbox-ws-head">
        <div className="inbox-ws-seg" role="tablist" aria-label={t('inbox.tabsAria')}>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'pending'}
            className={'inbox-ws-seg-btn' + (tab === 'pending' ? ' is-on' : '')}
            onClick={() => setTab('pending')}
          >
            <span>{t('inbox.tab.pending')}</span>
            {projection.pendingTotal > 0 && (
              <span className={'inbox-ws-seg-count' + (projection.hasUrgentAsks ? ' is-urgent' : '')}>
                {projection.pendingTotal > 99 ? '99+' : projection.pendingTotal}
              </span>
            )}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'recent'}
            className={'inbox-ws-seg-btn' + (tab === 'recent' ? ' is-on' : '')}
            onClick={() => setTab('recent')}
          >
            <span>{t('inbox.tab.recent')}</span>
          </button>
        </div>
        {batchCompleteBtn}
      </div>

      {/* Full-Width Search Toolbar */}
      <div className={'inbox-ws-toolbar' + (isPhone ? ' is-phone' : '')}>
        <div className="inbox-ws-search">
          <Search size={13} aria-hidden="true" className="inbox-ws-search-ico" />
          <input
            ref={searchInputRef}
            type="search"
            className="inbox-ws-search-input"
            value={query}
            placeholder={searchPlaceholderText}
            aria-label={searchPlaceholderText}
            onChange={(e) => setQuery(e.target.value)}
          />
          {query && (
            <button
              type="button"
              className="inbox-ws-search-clear"
              aria-label={t('common.clear')}
              onClick={() => {
                setQuery('')
                searchInputRef.current?.focus()
              }}
            >
              <X size={12} aria-hidden="true" />
            </button>
          )}
        </div>
      </div>

      {/* Queue Scroll Region */}
      <div
        className="inbox-ws-scroll"
        ref={listScrollRef}
        tabIndex={-1}
        onScroll={(e) => {
          const top = e.currentTarget.scrollTop
          listScrollTopRef.current = top
          onScrollTopChange?.(top)
        }}
      >
        {showInitialSyncState ? (
          loadError ? (
            <div className="inbox-ws-empty" role="alert">
              <AlertTriangle size={22} strokeWidth={1.6} aria-hidden="true" className="inbox-ws-empty-ico is-error" />
              <div className="inbox-ws-empty-title">{t('inbox.syncErrorTitle')}</div>
              <p className="inbox-ws-empty-body">{t('inbox.syncErrorBody')}</p>
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => {
                  if (onRetryLoad) onRetryLoad()
                  else void refreshInboxState()
                }}
              >
                <RotateCcw size={13} aria-hidden="true" />
                <span>{t('common.retry')}</span>
              </button>
            </div>
          ) : (
            <div className="inbox-ws-empty" role="status">
              <Inbox size={22} strokeWidth={1.5} aria-hidden="true" className="inbox-ws-empty-ico" />
              <div className="inbox-ws-empty-title">{t('inbox.syncingTitle')}</div>
              <p className="inbox-ws-empty-body">{t('inbox.syncingBody')}</p>
            </div>
          )
        ) : tab === 'pending' ? (
          pendingEmpty ? (
            <div className="inbox-ws-empty">
              <Inbox size={22} strokeWidth={1.5} aria-hidden="true" className="inbox-ws-empty-ico" />
              <div className="inbox-ws-empty-title">
                {hasSearch ? t('inbox.emptyFilteredTitle') : t('inbox.emptyTitle')}
              </div>
              <p className="inbox-ws-empty-body">
                {hasSearch ? t('inbox.emptyFilteredBody') : t('inbox.emptyBody')}
              </p>
            </div>
          ) : (
            <>
              {filteredAsks.length > 0 && (
                <section className="inbox-sec" aria-label={t('inbox.section.asks', { n: filteredAsks.length })}>
                  {showSectionHeaders && (
                    <header className="inbox-sec-head">
                      <span className="inbox-sec-title is-ask">
                        {t('inbox.section.asks', { n: filteredAsks.length })}
                      </span>
                    </header>
                  )}
                  <div className="inbox-cards" role="list">
                    {filteredAsks.map((a) => renderCard(a))}
                  </div>
                </section>
              )}
              {filteredPendingDeliveries.length > 0 && (
                <section
                  className="inbox-sec"
                  aria-label={t('inbox.section.deliveriesPlain')}
                >
                  {showSectionHeaders && (
                    <header className="inbox-sec-head">
                      <span className="inbox-sec-title">
                        {t('inbox.section.deliveriesPlain')}
                      </span>
                    </header>
                  )}
                  <div className="inbox-cards" role="list">
                    {filteredPendingDeliveries.map((d) => renderCard(d))}
                  </div>
                </section>
              )}
            </>
          )
        ) : recentEmpty ? (
          <div className="inbox-ws-empty">
            <Inbox size={22} strokeWidth={1.5} aria-hidden="true" className="inbox-ws-empty-ico" />
            <div className="inbox-ws-empty-title">
              {hasSearch ? t('inbox.emptyFilteredTitle') : t('inbox.recentEmptyTitle')}
            </div>
            <p className="inbox-ws-empty-body">
              {hasSearch ? t('inbox.emptyFilteredBody') : t('inbox.recentEmptyBody')}
            </p>
          </div>
        ) : (
          <>
            <div className="inbox-cards" role="list">
              {filteredRecentDeliveries.map((d) => renderCard(d))}
            </div>
            <div className="inbox-recent-hint">{t('inbox.recentRetentionHint')}</div>
          </>
        )}

        {/* Collapsible Snoozed footer bar in Pending tab */}
        {tab === 'pending' && filteredSnoozedDeliveries.length > 0 && (
          <div className="inbox-snoozed-sec">
            <button
              type="button"
              className="inbox-snoozed-toggle"
              aria-expanded={snoozedOpen}
              onClick={() => setSnoozedOpen((v) => !v)}
            >
              {snoozedOpen ? <ChevronDown size={13} aria-hidden="true" /> : <ChevronRight size={13} aria-hidden="true" />}
              <Clock size={12} aria-hidden="true" />
              <span>{t('inbox.snoozedBar', { n: filteredSnoozedDeliveries.length })}</span>
            </button>
            {snoozedOpen && (
              <div className="inbox-snoozed-list" role="list">
                {filteredSnoozedDeliveries.map((item) => {
                  const isSelected = openedItemKey === item.itemKey
                  const isBusy = busyKeys.has(item.itemKey)
                  return (
                    <div
                      key={item.itemKey}
                      ref={(el) => bindCardEl(item.itemKey, el)}
                      role="listitem"
                      tabIndex={-1}
                      data-inbox-item-key={item.itemKey}
                      className={'inbox-snoozed-row' + (isSelected ? ' is-selected' : '')}
                    >
                      <button
                        type="button"
                        className="inbox-snoozed-main"
                        onFocus={(e) => syncSelectionOnKeyboardFocus(item, e.currentTarget)}
                        onClick={() => selectItem(item)}
                      >
                        <AgentIcon program={item.program} size={13} bare />
                        <span className="inbox-snoozed-name">{item.title}</span>
                        <span className="inbox-snoozed-wake">
                          {t('inbox.snoozedWakeAt', { time: formatSnoozeUntil(item.snoozedUntil, nowMs, lang) })}
                        </span>
                      </button>
                      <button
                        type="button"
                        className="inbox-snoozed-restore"
                        disabled={isBusy}
                        onClick={() => handleUnsnooze(item)}
                      >
                        {t('inbox.action.unsnooze')}
                      </button>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  )

  const detailPane = (
    <div className="inbox-ws-detail">
      <InboxDetailPane
        item={selectedItem}
        active={active && (isSplitLayout || drillOpen)}
        isPhone={isPhone}
        selectSeq={selectSeq}
        showBack={!isSplitLayout}
        backLabel={isPhone ? t('inbox.backToInbox') : t('inbox.backToQueue')}
        onBack={handleBackToQueue}
        selectedAskTargetKey={selectedAskTargetKey}
        onSelectAskTargetKey={setSelectedAskTargetKey}
        canPrev={canPrevDetail}
        canNext={canNextDetail}
        onPrev={handlePrevDetail}
        onNext={handleNextDetail}
        navIndex={selectedNavIdx}
        navTotal={navigableItems.length}
        nowMs={nowMs}
        resolveLiveBinding={resolveLiveBinding}
        busy={selectedItem ? busyKeys.has(selectedItem.itemKey) : false}
        quotaResetMs={selectedQuotaResetMs}
        manualUnreadHold={manualUnreadHold}
        suppressAutoRead={
          selectedItem?.kind === 'delivery' ? suppressAutoReadIdsRef.current.has(selectedItem.id) : false
        }
        snoozeMenuTriggerSeq={snoozeTriggerSeq}
        replyFocusTriggerSeq={replyFocusTriggerSeq}
        quickReplyDraft={selectedQuickReplyDraft}
        onQuickReplyDraftChange={handleQuickReplyDraftChange}
        onQuickReplySent={handleQuickReplySent}
        onFocusSelectedCard={handleFocusSelectedCard}
        onAutoMarkRead={handleAutoMarkRead}
        onToggleRead={handleToggleRead}
        onMarkDone={(d) => handleMarkDone(d)}
        onReopen={handleReopen}
        onSnooze={handleSnooze}
        onUnsnooze={handleUnsnooze}
        onOpenInWorkbench={openInWorkbenchWithMeta}
        onAskResolved={handleAskResolvedLocal}
      />
    </div>
  )

  return (
    <div
      ref={rootRef}
      className={
        'inbox-ws' +
        (isSplitLayout ? ' is-split' : ' is-single') +
        (isPhone ? ' is-phone' : '')
      }
      data-testid="inbox-workspace"
    >
      {isSplitLayout ? (
        <>
          {listPane}
          <div
            className="inbox-ws-grip"
            role="separator"
            aria-orientation="vertical"
            aria-label={t('inbox.resizeList')}
            onPointerDown={startGripDrag}
          />
          {detailPane}
        </>
      ) : showDetailOnly ? (
        detailPane
      ) : (
        listPane
      )}

      {ctxMenu && (
        <MenuLayer
          label={t('common.more')}
          heading={ctxMenu.item.title}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.el}
          items={buildCardMenuItems(ctxMenu.item).filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </div>
  )
})
