import {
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
import { t } from '../i18n'
import { modalShown } from '../shown'
import { local } from '../storage'
import { AgentIcon } from './agentIcons'
import { matchQuery, readSessionsNow } from './agents'
import { useCachedSubscriptions } from './Conversation'
import { formatTreeShortAgo } from './hostTreePolicy'
import { InboxDetailPane, type InboxLiveBinding } from './InboxDetailPane'
import {
  INBOX_UNDO_TTL_MS,
  SHIFT_GUARD_MS,
  clampInboxListWidth,
  computeSnoozePresets,
  createShiftGuardState,
  formatLocalHHMM,
  recordRowPositions,
  resolveInboxShortcut,
  shouldBlockShiftedClick,
  type GitLandedBadge,
  type InboxAskItem,
  type InboxDeliveryItem,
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
const SPLIT_MIN_WIDTH = 860

export interface InboxWorkspaceViewProps {
  projection: InboxV2Projection
  active: boolean
  isPhone?: boolean
  singleHostMode?: boolean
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
  onOpenInWorkbench: (item: InboxQueueItem, explicitTargetKey?: string) => void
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

function formatPresetLabel(preset: InboxSnoozePreset): string {
  switch (preset.id) {
    case 'quota_reset':
      return t('inbox.snooze.quotaReset', { time: preset.timeLabel ?? formatLocalHHMM(preset.untilMs) })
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
  openedItemKey,
  onChangeOpenedItemKey,
  onPhoneDetailChange,
  resolveLiveBinding,
  onOpenInWorkbench,
  onAskResolved,
}: InboxWorkspaceViewProps) {
  const toast = useToast()
  const subs = useCachedSubscriptions(active)

  const [tab, setTab] = useState<InboxTabKind>('pending')
  const [filter, setFilter] = useState<InboxFilterKind>('all')
  const [query, setQuery] = useState('')
  const [snoozedOpen, setSnoozedOpen] = useState(false)
  const [drillOpen, setDrillOpen] = useState(false)
  const [selectedAskTargetKey, setSelectedAskTargetKey] = useState<string | null>(null)
  const [busyKeys, setBusyKeys] = useState<Set<string>>(() => new Set())
  const [markingAll, setMarkingAll] = useState(false)
  const [manualUnreadHold, setManualUnreadHold] = useState<Set<string>>(() => new Set())
  const [snoozeTriggerSeq, setSnoozeTriggerSeq] = useState(0)
  const [selectSeq, setSelectSeq] = useState(1)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [ctxMenu, setCtxMenu] = useState<{ item: InboxQueueItem; anchor: DOMRect; el: HTMLElement | null } | null>(null)

  const rootRef = useRef<HTMLDivElement>(null)
  const listScrollRef = useRef<HTMLDivElement>(null)
  const listScrollTopRef = useRef(0)
  const searchInputRef = useRef<HTMLInputElement>(null)
  const cardElsRef = useRef<Map<string, HTMLElement>>(new Map())
  const shiftGuardRef = useRef<ShiftGuardState>(createShiftGuardState())
  const voluntaryMutationRef = useRef(false)
  const undoBatchRef = useRef<ActiveUndoBatch | null>(null)
  const undoTimerRef = useRef<number | null>(null)
  const selectedKeyRef = useRef<string | null>(openedItemKey)
  selectedKeyRef.current = openedItemKey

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

  // Restore scroll position when returning from single-column / phone detail back to list.
  useLayoutEffect(() => {
    if (!showDetailOnly && listScrollRef.current && listScrollTopRef.current > 0) {
      listScrollRef.current.scrollTop = listScrollTopRef.current
    }
  }, [showDetailOnly])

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
    if (tab !== 'pending' || filter === 'deliveries') return []
    return projection.asks.filter(matchesSearch)
  }, [tab, filter, projection.asks, matchesSearch])

  const filteredPendingDeliveries = useMemo(() => {
    if (tab !== 'pending' || filter === 'asks') return []
    return projection.pendingDeliveries.filter(matchesSearch)
  }, [tab, filter, projection.pendingDeliveries, matchesSearch])

  const filteredSnoozedDeliveries = useMemo(() => {
    if (tab !== 'pending' || filter === 'asks') return []
    return projection.snoozedDeliveries.filter(matchesSearch)
  }, [tab, filter, projection.snoozedDeliveries, matchesSearch])

  const filteredRecentDeliveries = useMemo(() => {
    if (tab !== 'recent') return []
    return projection.recentDeliveries.filter(matchesSearch)
  }, [tab, projection.recentDeliveries, matchesSearch])

  const visibleItems = useMemo((): InboxQueueItem[] => {
    if (tab === 'recent') return filteredRecentDeliveries
    const out: InboxQueueItem[] = [...filteredAsks, ...filteredPendingDeliveries]
    if (snoozedOpen) out.push(...filteredSnoozedDeliveries)
    return out
  }, [tab, filteredAsks, filteredPendingDeliveries, filteredSnoozedDeliveries, filteredRecentDeliveries, snoozedOpen])

  const actionablePendingDeliveries = useMemo(
    () => filteredPendingDeliveries.filter((d) => !d.pinnedCompleted && d.state === 'pending'),
    [filteredPendingDeliveries],
  )

  // P1-10: Respect active tab precedence so `recentDeliveries` NEVER overwrites
  // a `pinnedCompleted: true` delivery locked in place under `pending`.
  const allItemsByKey = useMemo(() => {
    const map = new Map<string, InboxQueueItem>()
    const addIfAbsent = (it: InboxQueueItem) => {
      if (!map.has(it.itemKey)) map.set(it.itemKey, it)
    }
    if (tab === 'recent') {
      for (const d of projection.recentDeliveries) addIfAbsent(d)
      for (const a of projection.asks) addIfAbsent(a)
      for (const d of projection.pendingDeliveries) addIfAbsent(d)
      for (const d of projection.snoozedDeliveries) addIfAbsent(d)
    } else {
      for (const a of projection.asks) addIfAbsent(a)
      for (const d of projection.pendingDeliveries) addIfAbsent(d)
      for (const d of projection.snoozedDeliveries) addIfAbsent(d)
      for (const d of projection.recentDeliveries) addIfAbsent(d)
    }
    return map
  }, [projection, tab])

  // Auto-select first visible item on desktop split when nothing is selected or selected item disappeared.
  useEffect(() => {
    if (!active) return
    if (openedItemKey && allItemsByKey.has(openedItemKey)) return
    if (isSplitLayout) {
      const next = visibleItems[0]?.itemKey ?? null
      if (next !== openedItemKey) {
        setSelectSeq((n) => n + 1)
        onChangeOpenedItemKey(next)
      }
    } else if (openedItemKey && !allItemsByKey.has(openedItemKey)) {
      onChangeOpenedItemKey(null)
      setDrillOpen(false)
    }
  }, [active, openedItemKey, allItemsByKey, isSplitLayout, visibleItems, onChangeOpenedItemKey])

  const selectedItem = openedItemKey ? allItemsByKey.get(openedItemKey) ?? null : null
  const allItemsByKeyRef = useRef(allItemsByKey)
  allItemsByKeyRef.current = allItemsByKey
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
    for (const d of filteredPendingDeliveries) out.push({ key: d.itemKey, index: idx++, section: 'outcome' })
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

  const setItemBusy = useCallback((key: string, on: boolean) => {
    setBusyKeys((prev) => {
      const next = new Set(prev)
      if (on) next.add(key)
      else next.delete(key)
      return next
    })
  }, [])

  const selectItem = useCallback(
    (item: InboxQueueItem, explicitAskTarget?: string) => {
      if (listScrollRef.current && !showDetailOnly) {
        listScrollTopRef.current = listScrollRef.current.scrollTop
      }
      voluntaryMutationRef.current = true
      if (item.kind === 'delivery' && item.id > 0) {
        suppressAutoReadIdsRef.current.delete(item.id)
      }
      setSelectSeq((n) => n + 1)
      onChangeOpenedItemKey(item.itemKey)
      setSelectedAskTargetKey(explicitAskTarget ?? (item.kind === 'ask' ? item.askTargets[0]?.key ?? item.key : null))
      if (!isSplitLayout) setDrillOpen(true)
    },
    [isSplitLayout, onChangeOpenedItemKey, showDetailOnly],
  )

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
          if (selectedKeyRef.current !== prevKey && allItemsByKeyRef.current.has(prevKey)) {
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
    (resolvedItemKey: string, currentList: readonly InboxQueueItem[]) => {
      // Only auto-advance if the user has NOT already moved focus elsewhere.
      if (selectedKeyRef.current !== resolvedItemKey) return
      if (!isSplitLayout) {
        setDrillOpen(false)
        onChangeOpenedItemKey(null)
        return
      }
      const idx = currentList.findIndex((x) => x.itemKey === resolvedItemKey)
      const remaining = currentList.filter((x) => x.itemKey !== resolvedItemKey)
      if (remaining.length === 0) {
        onChangeOpenedItemKey(null)
        return
      }
      const next = idx >= 0 && idx < remaining.length ? remaining[idx] : remaining[remaining.length - 1]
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
      const snapVisible = visibleItems
      setItemBusy(item.itemKey, true)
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
              advanceAfterResolving(item.itemKey, snapVisible)
              toast(t('inbox.markedDoneOne'))
            },
            (err) => toast(errorText(err), true),
          )
          .finally(() => setItemBusy(item.itemKey, false))
        return
      }
      void updateInboxDeliveries({
        action: 'mark_done',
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
              readSessionsNow()
              advanceAfterResolving(item.itemKey, snapVisible)
              registerUndoToast('mark_done', res.updated, t('inbox.markedDoneOne'), prevOpened)
            }
          },
          (err) => toast(errorText(err), true),
        )
        .finally(() => setItemBusy(item.itemKey, false))
    },
    [visibleItems, setItemBusy, advanceAfterResolving, registerUndoToast, toast],
  )

  const handleMarkAllVisibleDone = useCallback(() => {
    const targets = actionablePendingDeliveries
    if (targets.length === 0 || markingAll) return
    voluntaryMutationRef.current = true
    const prevOpened = selectedKeyRef.current
    setMarkingAll(true)
    const serverItems = targets.filter((d) => !d.isLocalTransient && d.id > 0)
    const localItems = targets.filter((d) => d.isLocalTransient || d.id <= 0)
    const selectedWillClear = openedItemKey !== null && targets.some((d) => d.itemKey === openedItemKey)
    const remainingAfter = visibleItems.filter((x) => !targets.some((d) => d.itemKey === x.itemKey))

    const tasks: Promise<InboxDeliveryUpdatedEntry[]>[] = []
    if (serverItems.length > 0) {
      tasks.push(
        updateInboxDeliveries({
          action: 'mark_done',
          items: serverItems.map((d) => ({ id: d.id, expected_version: d.version })),
        }).then((res) => res.updated),
      )
    }
    if (localItems.length > 0) {
      tasks.push(
        markInboxOutcomesRead(
          localItems.map((d) => ({
            host_id: d.hostId,
            server: d.server,
            pane: d.pane,
            session: d.agentSession,
            session_id: d.sessionId,
            round: d.round,
            mark: d.turnMark || d.mark,
            read_cursor: d.readCursor,
          })),
        ).then(() => []),
      )
    }

    void Promise.all(tasks)
      .then(
        (results) => {
          const allUpdated = results.flat()
          const totalDone = allUpdated.length + localItems.length
          readSessionsNow()
          if (selectedWillClear && selectedKeyRef.current === openedItemKey) {
            if (isSplitLayout) {
              onChangeOpenedItemKey(remainingAfter[0]?.itemKey ?? null)
            } else {
              setDrillOpen(false)
              onChangeOpenedItemKey(null)
            }
          }
          if (allUpdated.length > 0) {
            registerUndoToast('mark_done', allUpdated, t('inbox.markedAllDoneToast', { n: totalDone }), prevOpened)
          } else if (totalDone > 0) {
            toast(t('inbox.markedAllDoneToast', { n: totalDone }))
          }
        },
        (err) => toast(errorText(err), true),
      )
      .finally(() => setMarkingAll(false))
  }, [
    actionablePendingDeliveries,
    markingAll,
    openedItemKey,
    visibleItems,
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
      const snapVisible = visibleItems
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
                t('inbox.snoozedUntilToast', { time: formatLocalHHMM(preset.untilMs) }),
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
    [visibleItems, setItemBusy, advanceAfterResolving, registerUndoToast, toast],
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
      const snapVisible = visibleItems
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
    [visibleItems, tab, setItemBusy, advanceAfterResolving, toast],
  )

  const handleAskResolvedLocal = useCallback(
    (resolvedTargetKey: string) => {
      onAskResolved?.(resolvedTargetKey)
      // If current ask item has another unresolved target in the same group, switch to it first.
      if (selectedItem?.kind === 'ask' && selectedItem.askTargets.length > 1) {
        const nextSibling = selectedItem.askTargets.find((tgt) => tgt.key !== resolvedTargetKey)
        if (nextSibling) {
          setSelectedAskTargetKey(nextSibling.key)
          return
        }
      }
      if (selectedItem?.kind === 'ask') {
        advanceAfterResolving(selectedItem.itemKey, visibleItems)
      }
    },
    [onAskResolved, selectedItem, advanceAfterResolving, visibleItems],
  )

  // Safe inbox keyboard navigation & triage shortcuts.
  useEffect(() => {
    if (!active || isPhone) return
    const onKeyDown = (e: KeyboardEvent) => {
      const targetEl = e.target instanceof Element ? e.target : null
      const inRoot = !targetEl || targetEl === document.body || Boolean(rootRef.current?.contains(targetEl))
      if (!inRoot) return
      const inMenu = Boolean(document.querySelector('[role="menu"]'))
      const inApprovalForm = Boolean(targetEl?.closest('.convo-ask, .convo-ask-stack, .reply-dialog'))
      const inTerminal = Boolean(targetEl?.closest('.xterm'))
      const inInput = isEditableEventTarget(e.target)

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
        canUndo: Boolean(undoBatchRef.current && Date.now() <= undoBatchRef.current.expiresAt),
      })
      if (act.action === 'ignore') return

      e.preventDefault()
      e.stopPropagation()

      switch (act.action) {
        case 'move': {
          if (visibleItems.length === 0) return
          const curIdx = selectedItem ? visibleItems.findIndex((x) => x.itemKey === selectedItem.itemKey) : -1
          const nextIdx =
            curIdx < 0
              ? act.delta > 0
                ? 0
                : visibleItems.length - 1
              : Math.max(0, Math.min(visibleItems.length - 1, curIdx + act.delta))
          const nextItem = visibleItems[nextIdx]
          if (nextItem) {
            if (nextItem.kind === 'delivery' && nextItem.id > 0) {
              suppressAutoReadIdsRef.current.delete(nextItem.id)
            }
            setSelectSeq((n) => n + 1)
            onChangeOpenedItemKey(nextItem.itemKey)
            setSelectedAskTargetKey(nextItem.kind === 'ask' ? nextItem.askTargets[0]?.key ?? nextItem.key : null)
            cardElsRef.current.get(nextItem.itemKey)?.scrollIntoView({ block: 'nearest' })
          }
          break
        }
        case 'mark_done':
          if (selectedItem?.kind === 'delivery') handleMarkDone(selectedItem)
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
            onOpenInWorkbench(selectedItem, selectedItem.kind === 'ask' ? selectedAskTargetKey ?? undefined : undefined)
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
    tab,
    selectedItem,
    visibleItems,
    query,
    showDetailOnly,
    selectedAskTargetKey,
    onChangeOpenedItemKey,
    handleMarkDone,
    handleToggleRead,
    handleReopen,
    onOpenInWorkbench,
    executeUndo,
  ])

  const buildCardMenuItems = useCallback(
    (item: InboxQueueItem): (MenuItem | null)[] => {
      const out: (MenuItem | null)[] = []
      if (item.kind === 'delivery') {
        if (item.id > 0 && !item.pinnedCompleted && item.state !== 'done') {
          out.push({
            label: item.unread ? t('inbox.action.markRead') : t('inbox.action.markUnread'),
            icon: item.unread ? <MailOpen size={14} aria-hidden="true" /> : <Mail size={14} aria-hidden="true" />,
            onSelect: () => handleToggleRead(item),
          })
        }
        if (item.id > 0 && item.canSnooze && !item.pinnedCompleted) {
          const qReset = resolveQuotaResetMs(item, subs, Date.now())
          const presets = computeSnoozePresets(Date.now(), { quotaResetMs: qReset })
          presets.forEach((preset, idx) => {
            out.push({
              label: `${t('inbox.snooze.prefix')}${formatPresetLabel(preset)}`,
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
      out.push({
        label:
          item.kind === 'delivery' && !item.liveMatch.isLive
            ? t('inbox.viewCurrentSession')
            : t('inbox.openInWorkbench'),
        icon: <ExternalLink size={14} aria-hidden="true" />,
        separator: out.length > 0,
        onSelect: () => onOpenInWorkbench(item),
      })
      return out
    },
    [subs, handleToggleRead, handleSnooze, handleUnsnooze, handleReopen, onOpenInWorkbench],
  )

  const renderCard = (item: InboxQueueItem) => {
    const isSelected = openedItemKey === item.itemKey
    const isBusy = busyKeys.has(item.itemKey)
    const isAsk = item.kind === 'ask'
    const deliv = item.kind === 'delivery' ? item : null
    const isUnread = isAsk || Boolean(deliv?.unread)
    const dirShort = formatShortDir(item.cwd)
    const showHost = !singleHostMode && !!item.hostName
    const locParts = [
      showHost ? item.hostName : '',
      item.hasMultiSourceOnHost && item.sourceLabel ? item.sourceLabel : '',
      dirShort,
    ].filter(Boolean)
    const ts = isAsk
      ? item.waitingSince || item.since
      : tab === 'recent' && deliv?.doneAt
        ? deliv.doneAt
        : deliv?.createdAt ?? 0

    const dotTone = isAsk
      ? 'is-ask'
      : deliv?.pinnedCompleted || deliv?.state === 'done'
        ? 'is-muted'
        : deliv?.outcomeKind === 'rate_limit'
          ? 'is-warn'
          : deliv?.outcomeKind === 'failed' || deliv?.outcomeKind === 'abnormal_exit'
            ? 'is-danger'
            : 'is-done'

    const hasDiff = deliv && (deliv.linesAdded !== null || deliv.linesRemoved !== null)

    return (
      <div
        key={item.itemKey}
        ref={(el) => bindCardEl(item.itemKey, el)}
        role="listitem"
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
            onClick={() => {
              if (shouldBlockShiftedClick(shiftGuardRef.current, item.itemKey, Date.now())) return
              selectItem(item)
            }}
          >
            {/* Tier 1: semantic dot + agent icon + title + inline tags */}
            <span className="inbox-card-top">
              <span className={'inbox-card-dot ' + dotTone} aria-hidden="true" />
              <span className="inbox-card-ico">
                <AgentIcon program={item.program} size={14} bare />
              </span>
              <span className="inbox-card-title">{item.title}</span>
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

            {/* Tier 2: core decision/result summary (max 2 lines, 100% non-empty) */}
            <span className="inbox-card-summary">{item.summary}</span>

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
            {ts > 0 && <span className="inbox-card-time">{formatTreeShortAgo(ts, nowMs)}</span>}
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
          </span>
        </div>
      </div>
    )
  }

  const selectedDelivery = selectedItem?.kind === 'delivery' ? selectedItem : null
  const selectedQuotaResetMs = useMemo(
    () => resolveQuotaResetMs(selectedDelivery, subs, nowMs),
    [selectedDelivery, subs, nowMs],
  )

  const pendingEmpty = filteredAsks.length === 0 && filteredPendingDeliveries.length === 0
  const recentEmpty = filteredRecentDeliveries.length === 0
  const hasSearchOrFilter = query.trim().length > 0 || (tab === 'pending' && filter !== 'all')
  const searchPlaceholderText = isPhone
    ? t('inbox.searchPlaceholder').replace(/\s*[（(]\s*\/\s*[)）]\s*$/, '')
    : t('inbox.searchPlaceholder')

  const listPane = (
    <div
      className="inbox-ws-list"
      style={isSplitLayout ? { width: `${clampedListW}px` } : undefined}
      data-testid="inbox-v2-list"
    >
      {/* Tier 1 (38px): [ Pending (N) | Recent ] + Complete all results */}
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
        {tab === 'pending' && (
          <button
            type="button"
            className="inbox-ws-clear-btn"
            disabled={markingAll || actionablePendingDeliveries.length === 0}
            title={t('inbox.markAllResultsDoneTip', { n: actionablePendingDeliveries.length })}
            onClick={handleMarkAllVisibleDone}
          >
            <CheckCheck size={13} aria-hidden="true" />
            <span>{t('inbox.markAllResultsDone')}</span>
          </button>
        )}
      </div>

      {/* Tier 2 (34px): Search ('/') + Status filter select */}
      <div className="inbox-ws-toolbar">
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
        {tab === 'pending' && (
          <div className="inbox-ws-filter-wrap">
            <select
              className="inbox-ws-filter"
              value={filter}
              aria-label={t('inbox.filterAria')}
              onChange={(e) => setFilter(e.target.value as InboxFilterKind)}
            >
              <option value="all">{t('inbox.filter.all')}</option>
              <option value="asks">{t('inbox.filter.asks')}</option>
              <option value="deliveries">{t('inbox.filter.deliveries')}</option>
            </select>
          </div>
        )}
      </div>

      {/* Queue Scroll Region */}
      <div className="inbox-ws-scroll" ref={listScrollRef} tabIndex={-1}>
        {tab === 'pending' ? (
          pendingEmpty ? (
            <div className="inbox-ws-empty">
              <Inbox size={22} strokeWidth={1.5} aria-hidden="true" className="inbox-ws-empty-ico" />
              <div className="inbox-ws-empty-title">
                {hasSearchOrFilter ? t('inbox.emptyFilteredTitle') : t('inbox.emptyTitle')}
              </div>
              <p className="inbox-ws-empty-body">
                {hasSearchOrFilter ? t('inbox.emptyFilteredBody') : t('inbox.emptyBody')}
              </p>
            </div>
          ) : (
            <>
              {filteredAsks.length > 0 && (
                <section className="inbox-sec" aria-label={t('inbox.section.asks', { n: filteredAsks.length })}>
                  <header className="inbox-sec-head">
                    <span className="inbox-sec-title is-ask">
                      {t('inbox.section.asks', { n: filteredAsks.length })}
                    </span>
                  </header>
                  <div className="inbox-cards" role="list">
                    {filteredAsks.map(renderCard)}
                  </div>
                </section>
              )}
              {filteredPendingDeliveries.length > 0 && (
                <section
                  className="inbox-sec"
                  aria-label={t('inbox.section.deliveries', { n: filteredPendingDeliveries.length })}
                >
                  <header className="inbox-sec-head">
                    <span className="inbox-sec-title">
                      {t('inbox.section.deliveries', { n: filteredPendingDeliveries.length })}
                    </span>
                  </header>
                  <div className="inbox-cards" role="list">
                    {filteredPendingDeliveries.map(renderCard)}
                  </div>
                </section>
              )}
            </>
          )
        ) : recentEmpty ? (
          <div className="inbox-ws-empty">
            <Inbox size={22} strokeWidth={1.5} aria-hidden="true" className="inbox-ws-empty-ico" />
            <div className="inbox-ws-empty-title">
              {hasSearchOrFilter ? t('inbox.emptyFilteredTitle') : t('inbox.recentEmptyTitle')}
            </div>
            <p className="inbox-ws-empty-body">
              {hasSearchOrFilter ? t('inbox.emptyFilteredBody') : t('inbox.recentEmptyBody')}
            </p>
          </div>
        ) : (
          <div className="inbox-cards" role="list">
            {filteredRecentDeliveries.map(renderCard)}
          </div>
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
                      role="listitem"
                      className={'inbox-snoozed-row' + (isSelected ? ' is-selected' : '')}
                    >
                      <button
                        type="button"
                        className="inbox-snoozed-main"
                        onClick={() => selectItem(item)}
                      >
                        <AgentIcon program={item.program} size={13} bare />
                        <span className="inbox-snoozed-name">{item.title}</span>
                        <span className="inbox-snoozed-wake">
                          {t('inbox.snoozedWakeAt', { time: formatLocalHHMM(item.snoozedUntil) })}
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
        selectSeq={selectSeq}
        showBack={!isSplitLayout}
        backLabel={isPhone ? t('inbox.backToInbox') : t('inbox.backToQueue')}
        onBack={handleBackToQueue}
        selectedAskTargetKey={selectedAskTargetKey}
        onSelectAskTargetKey={setSelectedAskTargetKey}
        resolveLiveBinding={resolveLiveBinding}
        busy={selectedItem ? busyKeys.has(selectedItem.itemKey) : false}
        quotaResetMs={selectedQuotaResetMs}
        manualUnreadHold={manualUnreadHold}
        suppressAutoRead={
          selectedItem?.kind === 'delivery' ? suppressAutoReadIdsRef.current.has(selectedItem.id) : false
        }
        snoozeMenuTriggerSeq={snoozeTriggerSeq}
        onAutoMarkRead={handleAutoMarkRead}
        onToggleRead={handleToggleRead}
        onMarkDone={handleMarkDone}
        onReopen={handleReopen}
        onSnooze={handleSnooze}
        onUnsnooze={handleUnsnooze}
        onOpenInWorkbench={onOpenInWorkbench}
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
