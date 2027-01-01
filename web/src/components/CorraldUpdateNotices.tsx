import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Info, TriangleAlert, X } from 'lucide-react'
import { ApiError, errorText } from '../api'
import {
  CORRALD_NOTICES_EVENT,
  getCorraldNoticesPayload,
  markCorraldNoticesSeen,
  publishHostCorrald,
  readCachedCorrald,
  triggerCorraldNoticesCheck,
  updateHostCorrald,
  type CorraldPendingScopeChange,
  type CorraldUpdateNotice,
} from '../corraldApi'
import {
  CORRALD_SCOPE_DISMISSED_KEY,
  collapseAutoScopeNotices,
  collapsePendingScopeChanges,
  dismissScopeChangeVersion,
  filterVisibleScopeChanges,
  formatCorraldMergedUpdatedBody,
  groupCorraldUpdateNotices,
  mergeCorraldUpdatePool,
  parseDismissedScopeMap,
  regroupSurvivingCorraldNotices,
  splitCorraldUpdateNotices,
} from '../corraldLogic'
import { formatList, getLang, t } from '../i18n'
import { local } from '../storage'
import { AppLink } from './AppLink'
import { formatScopeItem } from './corraldText'
import { LazyDialogSlot, lazyRetry } from './lazyDialog'
import { onClearToasts, useToast, type ToastNotice, type ToastNoticeHandle } from './ui'

const CorraldScopeAlert = lazyRetry(() =>
  import('./CorraldDialogs').then((m) => ({ default: m.CorraldScopeAlert })),
)
const CorraldChangelogDialog = lazyRetry(() =>
  import('./CorraldDialogs').then((m) => ({ default: m.CorraldChangelogDialog })),
)

const POLL_MS = 60_000
export const SEEN_RETRY_BACKOFF_MS = [500, 1500, 4000, 10_000, 20_000] as const
export const MAX_SEEN_ATTEMPTS_PER_NOTICE = SEEN_RETRY_BACKOFF_MS.length + 1
export const CORRALD_NOTICES_CHANNEL = 'corral.corrald-notices'
export const CORRALD_CHANGELOG_OPENED_EVENT = 'corral.corraldChangelogOpened'

export interface CorraldChangelogOpenedDetail {
  hostId?: number
  version?: string
}

export function notifyCorraldChangelogOpened(detail?: CorraldChangelogOpenedDetail): void {
  if (typeof window === 'undefined') return
  window.dispatchEvent(new CustomEvent<CorraldChangelogOpenedDetail>(CORRALD_CHANGELOG_OPENED_EVENT, { detail: detail ?? {} }))
}

export interface SeenRetryEntry {
  attempts: number
  nextRetryAt: number
}

export function shouldRetryMarkSeenError(err: unknown): boolean {
  if (err instanceof ApiError) {
    if (err.code === 'aborted') return false
    return err.status === 0 || err.status === 408 || err.status === 429 || err.status >= 500
  }
  return true
}

export function planMarkSeenFlush(
  pendingIds: Iterable<number>,
  confirmedIds: ReadonlySet<number>,
  inFlightIds: ReadonlySet<number>,
  retryState: ReadonlyMap<number, SeenRetryEntry>,
  now: number,
  maxAttempts = MAX_SEEN_ATTEMPTS_PER_NOTICE,
): { ready: number[]; prune: number[]; earliestWaitAt: number | null } {
  const ready: number[] = []
  const prune: number[] = []
  let earliestWaitAt: number | null = null
  for (const id of pendingIds) {
    if (confirmedIds.has(id) || inFlightIds.has(id)) {
      prune.push(id)
      continue
    }
    const st = retryState.get(id)
    if ((st?.attempts ?? 0) >= maxAttempts) {
      prune.push(id)
      continue
    }
    const dueAt = st?.nextRetryAt ?? 0
    if (dueAt <= now) {
      ready.push(id)
    } else if (earliestWaitAt === null || dueAt < earliestWaitAt) {
      earliestWaitAt = dueAt
    }
  }
  return { ready, prune, earliestWaitAt }
}

export function applyMarkSeenFailure(
  retryState: Map<number, SeenRetryEntry>,
  batch: readonly number[],
  now: number,
  retryable: boolean,
  backoffMs: readonly number[] = SEEN_RETRY_BACKOFF_MS,
  maxAttempts = MAX_SEEN_ATTEMPTS_PER_NOTICE,
): number[] {
  const requeue: number[] = []
  for (const id of batch) {
    const attempts = retryState.get(id)?.attempts ?? 1
    const idx = Math.min(Math.max(0, attempts - 1), Math.max(0, backoffMs.length - 1))
    const delay = backoffMs[idx] ?? 0
    retryState.set(id, { attempts, nextRetryAt: now + delay })
    if (retryable && attempts < maxAttempts) {
      requeue.push(id)
    }
  }
  return requeue
}

export interface RebuiltSuccessNotice {
  version: string
  newRelease: number
  hostCount: number
  singleHostName: string | null
  ids: number[]
  notices: CorraldUpdateNotice[]
}

export function rebuildGroupedSuccessNotice(
  notices: readonly CorraldUpdateNotice[],
  confirmedIds: ReadonlySet<number>,
): RebuiltSuccessNotice | null {
  const remaining = notices.filter(
    (n) => n && typeof n.id === 'number' && !confirmedIds.has(n.id),
  )
  if (remaining.length === 0) return null
  const grouped = groupCorraldUpdateNotices(remaining)
  if (!grouped.mergedSuccess || grouped.mergedSuccess.ids.length === 0) return null
  const successIdSet = new Set(grouped.mergedSuccess.ids)
  const keptNotices = remaining.filter((n) => successIdSet.has(n.id))
  const successes = keptNotices.filter((n) => n.success)
  let latest = successes[0] ?? null
  for (let i = 1; i < successes.length; i++) {
    const cur = successes[i]
    if (
      cur.new_release > latest.new_release ||
      (cur.new_release === latest.new_release && cur.created_at > latest.created_at) ||
      (cur.new_release === latest.new_release && cur.created_at === latest.created_at && cur.id > latest.id)
    ) {
      latest = cur
    }
  }
  const single = grouped.mergedSuccess.hostCount === 1 ? latest : null
  const singleHostName = single
    ? single.host_name || (single.host_id > 0 ? `#${single.host_id}` : null)
    : null
  return {
    version: grouped.mergedSuccess.version,
    newRelease: latest?.new_release ?? 0,
    hostCount: grouped.mergedSuccess.hostCount,
    singleHostName,
    ids: grouped.mergedSuccess.ids,
    notices: keptNotices,
  }
}

// Fetches unseen corrald update notices and pending high-risk scope consent
// requests across the entire app:
//   - Standard update outcomes -> corner toast (merged success / per-host failure)
//   - Low-risk auto-extended updates -> compact top bar (collapsed when >1 host)
//   - High-risk scope changes -> compact top bar (collapsed when >1 host)
// The top bar publishes its measured height to --corrald-banner-h so every
// layout (desktop, tablet, phone, conversations, terminals, and standard pages)
// shifts down cleanly without ever covering page content.
export function CorraldUpdateNotices({ userId }: { userId?: number }) {
  const toast = useToast()
  const [changelogVersion, setChangelogVersion] = useState<string | null>(null)
  const [autoScopeNotices, setAutoScopeNotices] = useState<CorraldUpdateNotice[]>([])
  const [scopeChanges, setScopeChanges] = useState<CorraldPendingScopeChange[]>([])
  const [dismissedScopeMap, setDismissedScopeMap] = useState<Record<string, string>>(() =>
    parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)),
  )
  const [activeScope, setActiveScope] = useState<CorraldPendingScopeChange | null>(null)
  const [busyHostId, setBusyHostId] = useState<number | null>(null)
  const [bannerError, setBannerError] = useState<{ hostId: number; message: string } | null>(null)

  const bannerRef = useRef<HTMLDivElement | null>(null)
  const toastRef = useRef(toast)
  toastRef.current = toast
  const latestUserIdRef = useRef<number | undefined>(userId)
  latestUserIdRef.current = userId
  const shownStandardIdsRef = useRef<Set<number>>(new Set())
  const displayedStandardIdsRef = useRef<Set<number>>(new Set())
  const confirmedSeenIdsRef = useRef<Set<number>>(new Set())
  const inFlightSeenIdsRef = useRef<Set<number>>(new Set())
  const pendingSeenIdsRef = useRef<Set<number>>(new Set())
  const seenRetryStateRef = useRef<Map<number, SeenRetryEntry>>(new Map())
  const seenFlushScheduledRef = useRef(false)
  const seenRetryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const seenRetryDueAtRef = useRef<number | null>(null)
  const seenGenRef = useRef(0)
  const dismissedNoticeIdsRef = useRef<Set<number>>(new Set())
  const queuedToastsRef = useRef<
    Map<
      number,
      {
        kind: 'success' | 'failure'
        ids: number[]
        notices: CorraldUpdateNotice[]
        preservedSeenIds?: ReadonlySet<number>
        dismiss: ToastNoticeHandle
      }
    >
  >(new Map())
  // Track toasts already shown on screen so a newer update for the same host
  // within 24 hours replaces the visible toast instead of stacking a second one.
  const shownToastsRef = useRef<
    Map<
      number,
      {
        kind: 'success' | 'failure'
        notices: CorraldUpdateNotice[]
        dismiss: ToastNoticeHandle
      }
    >
  >(new Map())
  const queuedToastSeqRef = useRef(0)
  const channelRef = useRef<BroadcastChannel | null>(null)
  const activeControllerRef = useRef<AbortController | null>(null)
  const genRef = useRef(0)

  const broadcastSeen = useCallback((reqUser: number, ids: readonly number[]) => {
    if (!ids.length) return
    const ch = channelRef.current
    if (!ch) return
    try {
      ch.postMessage({ type: 'seen', userId: reqUser, ids: [...ids] })
    } catch {
      // Ignore closed channel errors.
    }
  }, [])

  useEffect(() => {
    const g = globalThis as { __corralNoticesDebug?: () => Record<string, unknown> }
    const reader = () => ({
      userId: latestUserIdRef.current ?? null,
      shownStandardIds: [...shownStandardIdsRef.current],
      displayedStandardIds: [...displayedStandardIdsRef.current],
      confirmedSeenIds: [...confirmedSeenIdsRef.current],
      inFlightSeenIds: [...inFlightSeenIdsRef.current],
      pendingSeenIds: [...pendingSeenIdsRef.current],
      seenFlushScheduled: seenFlushScheduledRef.current,
      seenAttempts: Object.fromEntries(
        [...seenRetryStateRef.current.entries()].map(([id, st]) => [id, st.attempts]),
      ),
      seenRetryDueAt: seenRetryDueAtRef.current,
      seenRetryScheduled: seenRetryTimerRef.current !== null,
      queuedToastCount: queuedToastsRef.current.size,
    })
    g.__corralNoticesDebug = reader
    return () => {
      if (g.__corralNoticesDebug === reader) delete g.__corralNoticesDebug
    }
  }, [])

  const clearSeenRetryTimer = useCallback(() => {
    if (seenRetryTimerRef.current !== null) {
      clearTimeout(seenRetryTimerRef.current)
      seenRetryTimerRef.current = null
    }
    seenRetryDueAtRef.current = null
  }, [])

  const flushPendingSeenRef = useRef<(reqUser: number, reqSeenGen: number) => void>(() => {})

  const syncSeenRetryTimer = useCallback(
    (reqUser: number, reqSeenGen: number, earliestWaitAt: number | null) => {
      if (earliestWaitAt === null) {
        clearSeenRetryTimer()
        return
      }
      if (
        seenRetryTimerRef.current !== null &&
        seenRetryDueAtRef.current !== null &&
        seenRetryDueAtRef.current <= earliestWaitAt
      ) {
        return
      }
      clearSeenRetryTimer()
      const delay = Math.max(0, earliestWaitAt - Date.now())
      seenRetryDueAtRef.current = earliestWaitAt
      seenRetryTimerRef.current = setTimeout(() => {
        seenRetryTimerRef.current = null
        seenRetryDueAtRef.current = null
        flushPendingSeenRef.current(reqUser, reqSeenGen)
      }, delay)
    },
    [clearSeenRetryTimer],
  )

  const flushPendingSeen = useCallback(
    (reqUser: number, reqSeenGen: number) => {
      if (seenGenRef.current !== reqSeenGen || latestUserIdRef.current !== reqUser) {
        pendingSeenIdsRef.current.clear()
        clearSeenRetryTimer()
        return
      }
      const now = Date.now()
      const plan = planMarkSeenFlush(
        pendingSeenIdsRef.current,
        confirmedSeenIdsRef.current,
        inFlightSeenIdsRef.current,
        seenRetryStateRef.current,
        now,
      )
      for (const id of plan.prune) pendingSeenIdsRef.current.delete(id)
      for (const id of plan.ready) pendingSeenIdsRef.current.delete(id)
      syncSeenRetryTimer(reqUser, reqSeenGen, plan.earliestWaitAt)
      const batch = plan.ready
      if (batch.length === 0) return
      for (const id of batch) {
        inFlightSeenIdsRef.current.add(id)
        const prev = seenRetryStateRef.current.get(id)
        seenRetryStateRef.current.set(id, { attempts: (prev?.attempts ?? 0) + 1, nextRetryAt: 0 })
      }
      void markCorraldNoticesSeen(batch)
        .then(() => {
          if (seenGenRef.current !== reqSeenGen || latestUserIdRef.current !== reqUser) return
          for (const id of batch) {
            inFlightSeenIdsRef.current.delete(id)
            confirmedSeenIdsRef.current.add(id)
            const prev = seenRetryStateRef.current.get(id)
            if (prev) seenRetryStateRef.current.set(id, { attempts: prev.attempts, nextRetryAt: 0 })
          }
          broadcastSeen(reqUser, batch)
          const nextPlan = planMarkSeenFlush(
            pendingSeenIdsRef.current,
            confirmedSeenIdsRef.current,
            inFlightSeenIdsRef.current,
            seenRetryStateRef.current,
            Date.now(),
          )
          for (const id of nextPlan.prune) pendingSeenIdsRef.current.delete(id)
          syncSeenRetryTimer(reqUser, reqSeenGen, nextPlan.earliestWaitAt)
          if (nextPlan.ready.length > 0 && !seenFlushScheduledRef.current) {
            seenFlushScheduledRef.current = true
            queueMicrotask(() => {
              seenFlushScheduledRef.current = false
              flushPendingSeenRef.current(reqUser, reqSeenGen)
            })
          }
        })
        .catch((err) => {
          if (seenGenRef.current !== reqSeenGen || latestUserIdRef.current !== reqUser) return
          for (const id of batch) inFlightSeenIdsRef.current.delete(id)
          const requeue = applyMarkSeenFailure(
            seenRetryStateRef.current,
            batch,
            Date.now(),
            shouldRetryMarkSeenError(err),
          )
          for (const id of requeue) {
            if (!confirmedSeenIdsRef.current.has(id) && !inFlightSeenIdsRef.current.has(id)) {
              pendingSeenIdsRef.current.add(id)
            }
          }
          const nextPlan = planMarkSeenFlush(
            pendingSeenIdsRef.current,
            confirmedSeenIdsRef.current,
            inFlightSeenIdsRef.current,
            seenRetryStateRef.current,
            Date.now(),
          )
          for (const id of nextPlan.prune) pendingSeenIdsRef.current.delete(id)
          syncSeenRetryTimer(reqUser, reqSeenGen, nextPlan.earliestWaitAt)
          if (nextPlan.ready.length > 0 && !seenFlushScheduledRef.current) {
            seenFlushScheduledRef.current = true
            queueMicrotask(() => {
              seenFlushScheduledRef.current = false
              flushPendingSeenRef.current(reqUser, reqSeenGen)
            })
          }
        })
    },
    [broadcastSeen, clearSeenRetryTimer, syncSeenRetryTimer],
  )
  flushPendingSeenRef.current = flushPendingSeen

  const scheduleMarkSeen = useCallback(
    (ids: number[], opts?: { markDisplayed?: boolean }) => {
      const reqUser = latestUserIdRef.current
      if (!reqUser) return
      const reqSeenGen = seenGenRef.current
      if (opts?.markDisplayed) {
        for (const id of ids) displayedStandardIdsRef.current.add(id)
      }
      for (const id of ids) {
        if (
          confirmedSeenIdsRef.current.has(id) ||
          inFlightSeenIdsRef.current.has(id) ||
          pendingSeenIdsRef.current.has(id)
        ) {
          continue
        }
        const st = seenRetryStateRef.current.get(id)
        if ((st?.attempts ?? 0) >= MAX_SEEN_ATTEMPTS_PER_NOTICE) continue
        pendingSeenIdsRef.current.add(id)
      }
      const plan = planMarkSeenFlush(
        pendingSeenIdsRef.current,
        confirmedSeenIdsRef.current,
        inFlightSeenIdsRef.current,
        seenRetryStateRef.current,
        Date.now(),
      )
      for (const id of plan.prune) pendingSeenIdsRef.current.delete(id)
      syncSeenRetryTimer(reqUser, reqSeenGen, plan.earliestWaitAt)
      if (plan.ready.length === 0 || seenFlushScheduledRef.current) return
      seenFlushScheduledRef.current = true
      queueMicrotask(() => {
        seenFlushScheduledRef.current = false
        flushPendingSeen(reqUser, reqSeenGen)
      })
    },
    [flushPendingSeen, syncSeenRetryTimer],
  )

  const resetNoticesState = useCallback(
    (nextUserId: number | undefined) => {
      genRef.current++
      seenGenRef.current++
      activeControllerRef.current?.abort()
      activeControllerRef.current = null
      clearSeenRetryTimer()
      for (const entry of queuedToastsRef.current.values()) entry.dismiss()
      queuedToastsRef.current.clear()
      for (const entry of shownToastsRef.current.values()) entry.dismiss()
      shownToastsRef.current.clear()
      shownStandardIdsRef.current.clear()
      displayedStandardIdsRef.current.clear()
      confirmedSeenIdsRef.current.clear()
      inFlightSeenIdsRef.current.clear()
      pendingSeenIdsRef.current.clear()
      seenRetryStateRef.current.clear()
      seenFlushScheduledRef.current = false
      dismissedNoticeIdsRef.current.clear()
      setChangelogVersion(null)
      setAutoScopeNotices([])
      setScopeChanges([])
      setActiveScope(null)
      setBusyHostId(null)
      setBannerError(null)
      setDismissedScopeMap(nextUserId ? parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)) : {})
    },
    [clearSeenRetryTimer],
  )

  useEffect(() => {
    return () => {
      seenGenRef.current++
      clearSeenRetryTimer()
    }
  }, [clearSeenRetryTimer])

  useLayoutEffect(() => {
    resetNoticesState(userId)
  }, [userId, resetNoticesState])

  useLayoutEffect(
    () =>
      onClearToasts(() => {
        resetNoticesState(undefined)
      }),
    [resetNoticesState],
  )

  const dismissSuccessToastsForChangelog = useCallback(
    (detail?: CorraldChangelogOpenedDetail & { qKey?: number }) => {
      const targetKey = detail?.qKey
      const hostId = detail?.hostId
      const version = detail?.version?.trim() || ''
      const matchesEntry = (key: number, entry: { kind: 'success' | 'failure'; notices: CorraldUpdateNotice[] }) => {
        if (targetKey !== undefined && key === targetKey) return true
        if (entry.kind !== 'success') return false
        if (hostId !== undefined && entry.notices.some((n) => n.host_id === hostId)) return true
        if (version && entry.notices.some((n) => n.new_version === version)) return true
        return targetKey === undefined && hostId === undefined && !version
      }
      const markMatchedSeen = (notices: readonly CorraldUpdateNotice[]) => {
        const reqUser = latestUserIdRef.current
        const ids = notices
          .filter((n) => typeof n.id === 'number' && !confirmedSeenIdsRef.current.has(n.id))
          .map((n) => n.id)
        if (!ids.length) return
        for (const id of ids) shownStandardIdsRef.current.add(id)
        if (reqUser) broadcastSeen(reqUser, ids)
        scheduleMarkSeen(ids, { markDisplayed: true })
      }
      for (const [k, entry] of [...shownToastsRef.current.entries()]) {
        if (!matchesEntry(k, entry)) continue
        shownToastsRef.current.delete(k)
        entry.dismiss()
        markMatchedSeen(entry.notices)
      }
      for (const [k, entry] of [...queuedToastsRef.current.entries()]) {
        if (!matchesEntry(k, entry)) continue
        queuedToastsRef.current.delete(k)
        entry.dismiss()
        markMatchedSeen(entry.notices)
      }
    },
    [broadcastSeen, scheduleMarkSeen],
  )

  const openCorraldChangelog = useCallback(
    (version: string, qKey?: number) => {
      dismissSuccessToastsForChangelog({ version, qKey })
      setChangelogVersion(version)
    },
    [dismissSuccessToastsForChangelog],
  )

  const buildSuccessToastNotice = useCallback(
    (
      reqUser: number,
      qKey: number,
      spec: NonNullable<ReturnType<typeof rebuildGroupedSuccessNotice>>,
    ): ToastNotice => {
      const ver = spec.version
      const successIds = spec.ids
      const hostLabel =
        spec.hostCount === 1 && spec.singleHostName
          ? t('corrald.note.updatedHost', { host: spec.singleHostName })
          : t('corrald.note.updatedHosts', { n: spec.hostCount })
      const body = formatCorraldMergedUpdatedBody(hostLabel, spec.notices, ver, spec.newRelease, getLang())
      return {
        title: t('corrald.note.updatedTitle'),
        body,
        action: {
          label: t('corrald.changelogLink'),
          run: () => openCorraldChangelog(ver, qKey),
        },
        onShown: () => {
          const entry = queuedToastsRef.current.get(qKey)
          queuedToastsRef.current.delete(qKey)
          if (entry) {
            shownToastsRef.current.set(qKey, {
              kind: entry.kind,
              notices: entry.notices,
              dismiss: entry.dismiss,
            })
          }
          const remainingIds = successIds.filter((id) => !confirmedSeenIdsRef.current.has(id))
          if (remainingIds.length === 0) return
          broadcastSeen(reqUser, remainingIds)
          scheduleMarkSeen(remainingIds, { markDisplayed: true })
        },
        onDismiss: () => {
          queuedToastsRef.current.delete(qKey)
          shownToastsRef.current.delete(qKey)
        },
      }
    },
    [broadcastSeen, openCorraldChangelog, scheduleMarkSeen],
  )

  const buildFailureToastNotice = useCallback(
    (
      reqUser: number,
      qKey: number,
      f: CorraldUpdateNotice,
      failIds: readonly number[],
    ): ToastNotice => ({
      title: t('corrald.note.updateFailedTitle', { host: f.host_name || `#${f.host_id}` }),
      body: t('corrald.err.updateFailed', {
        next: f.new_version || '?',
        prev: f.old_version || '?',
      }),
      error: true,
      onShown: () => {
        const entry = queuedToastsRef.current.get(qKey)
        queuedToastsRef.current.delete(qKey)
        if (entry) {
          shownToastsRef.current.set(qKey, {
            kind: entry.kind,
            notices: entry.notices,
            dismiss: entry.dismiss,
          })
        }
        const remainingIds = failIds.filter((id) => !confirmedSeenIdsRef.current.has(id))
        if (remainingIds.length === 0) return
        broadcastSeen(reqUser, remainingIds)
        scheduleMarkSeen(remainingIds, { markDisplayed: true })
      },
      onDismiss: () => {
        queuedToastsRef.current.delete(qKey)
        shownToastsRef.current.delete(qKey)
      },
    }),
    [broadcastSeen, scheduleMarkSeen],
  )

  const effectiveConfirmedFor = useCallback((preservedSeenIds?: ReadonlySet<number>): ReadonlySet<number> => {
    if (!preservedSeenIds || preservedSeenIds.size === 0) return confirmedSeenIdsRef.current
    const out = new Set<number>()
    for (const id of confirmedSeenIdsRef.current) {
      if (!preservedSeenIds.has(id)) out.add(id)
    }
    return out
  }, [])

  const enqueueSuccessNotice = useCallback(
    (
      reqUser: number,
      sourceNotices: readonly CorraldUpdateNotice[],
      preservedSeenIds?: ReadonlySet<number>,
    ) => {
      const spec = rebuildGroupedSuccessNotice(sourceNotices, effectiveConfirmedFor(preservedSeenIds))
      if (!spec) return
      const qKey = ++queuedToastSeqRef.current
      const dismiss = toastRef.current.notice(buildSuccessToastNotice(reqUser, qKey, spec))
      if (typeof dismiss === 'function') {
        queuedToastsRef.current.set(qKey, {
          kind: 'success',
          ids: spec.ids,
          notices: spec.notices,
          preservedSeenIds,
          dismiss,
        })
      }
    },
    [buildSuccessToastNotice, effectiveConfirmedFor],
  )

  const enqueueFailureNotice = useCallback(
    (
      reqUser: number,
      f: CorraldUpdateNotice,
      sourceNotices: readonly CorraldUpdateNotice[],
      preservedSeenIds?: ReadonlySet<number>,
    ) => {
      const excluded = effectiveConfirmedFor(preservedSeenIds)
      const remainingNotices = sourceNotices.filter(
        (n) => typeof n.id === 'number' && !excluded.has(n.id),
      )
      if (remainingNotices.length === 0) return
      const failIds = remainingNotices.map((n) => n.id)
      const qKey = ++queuedToastSeqRef.current
      const dismiss = toastRef.current.notice(buildFailureToastNotice(reqUser, qKey, f, failIds))
      if (typeof dismiss === 'function') {
        queuedToastsRef.current.set(qKey, {
          kind: 'failure',
          ids: failIds,
          notices: remainingNotices,
          preservedSeenIds,
          dismiss,
        })
      }
    },
    [buildFailureToastNotice, effectiveConfirmedFor],
  )

  const check = useCallback(async (force = false): Promise<CorraldPendingScopeChange[] | null> => {
    const reqUser = latestUserIdRef.current
    if (!reqUser) return null

    // Sync local dismissed scope map in case the host page updated it.
    setDismissedScopeMap(parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)))

    if (activeControllerRef.current) {
      if (!force) return null
      activeControllerRef.current.abort()
      activeControllerRef.current = null
    }
    const ctl = new AbortController()
    const reqGen = ++genRef.current
    activeControllerRef.current = ctl

    const isStale = () =>
      ctl.signal.aborted || genRef.current !== reqGen || latestUserIdRef.current !== reqUser

    try {
      const payload = await getCorraldNoticesPayload(ctl.signal)
      if (isStale()) return null

      const { autoScope, standard } = splitCorraldUpdateNotices(payload.notices)

      // 1. Standard update outcome notices -> unified toast stack, marked seen
      //    only once each notice actually becomes visible on screen. Do not enqueue
      //    while the tab is hidden; when the tab becomes visible it refetches so
      //    notices already seen in another tab are never shown twice.
      const isPageHidden = typeof document !== 'undefined' && document.visibilityState === 'hidden'
      if (!isPageHidden) {
        const freshStandard = standard.filter(
          (n) => !shownStandardIdsRef.current.has(n.id) && !confirmedSeenIdsRef.current.has(n.id),
        )
        if (freshStandard.length > 0) {
          const queuedList = [...queuedToastsRef.current.entries()]
          const shownList = [...shownToastsRef.current.entries()]
          const { mergedPool, preservedSeenIds, consumedQueuedIndices, consumedShownIndices } =
            mergeCorraldUpdatePool(
              queuedList.map(([, e]) => e.notices),
              shownList.map(([, e]) => e.notices),
              freshStandard,
              confirmedSeenIdsRef.current,
              { queuedPreservedSeenIds: queuedList.map(([, e]) => e.preservedSeenIds) },
            )

          for (const idx of consumedQueuedIndices) {
            const [qKey, entry] = queuedList[idx]
            queuedToastsRef.current.delete(qKey)
            entry.dismiss()
          }
          for (const idx of consumedShownIndices) {
            const [qKey, entry] = shownList[idx]
            shownToastsRef.current.delete(qKey)
            entry.dismiss()
          }

          const grouped = groupCorraldUpdateNotices(mergedPool)
          if (grouped.allIds.length > 0) {
            for (const id of grouped.allIds) shownStandardIdsRef.current.add(id)

            const byId = new Map<number, CorraldUpdateNotice>()
            for (const n of mergedPool) {
              if (typeof n.id === 'number') byId.set(n.id, n)
            }

            if (grouped.mergedSuccess && grouped.mergedSuccess.ids.length > 0) {
              const successNotices = grouped.mergedSuccess.ids
                .map((id) => byId.get(id))
                .filter((n): n is CorraldUpdateNotice => Boolean(n))
              if (successNotices.length > 0) {
                enqueueSuccessNotice(reqUser, successNotices, preservedSeenIds)
              }
            }
            for (const f of grouped.failures) {
              const coveredIds = grouped.failureIdsByNoticeId?.[f.id] ?? [f.id]
              const coveredNotices = coveredIds
                .map((id) => byId.get(id))
                .filter((n): n is CorraldUpdateNotice => Boolean(n))
              enqueueFailureNotice(reqUser, f, coveredNotices.length > 0 ? coveredNotices : [f], preservedSeenIds)
            }
          }
        }
      }

      // If a later poll still reports a notice as unseen even though this user
      // already saw it on screen (e.g., an earlier seen POST failed after retries),
      // re-submit mark-seen without spawning a duplicate toast, respecting per-notice
      // backoff and attempt caps.
      const stillUnseenDisplayed = standard
        .filter((n) => typeof n.id === 'number' && displayedStandardIdsRef.current.has(n.id))
        .map((n) => n.id)
      if (stillUnseenDisplayed.length > 0) {
        for (const id of stillUnseenDisplayed) confirmedSeenIdsRef.current.delete(id)
        scheduleMarkSeen(stillUnseenDisplayed, {})
      }

      // 2. Low-risk auto-extended notices -> remain in banner until explicitly dismissed.
      const stillUnseenDismissedAuto = autoScope
        .filter((n) => typeof n.id === 'number' && dismissedNoticeIdsRef.current.has(n.id))
        .map((n) => n.id)
      if (stillUnseenDismissedAuto.length > 0) {
        for (const id of stillUnseenDismissedAuto) confirmedSeenIdsRef.current.delete(id)
        scheduleMarkSeen(stillUnseenDismissedAuto, {})
      }
      const visibleAuto = autoScope.filter((n) => !dismissedNoticeIdsRef.current.has(n.id))
      setAutoScopeNotices(visibleAuto)

      // 3. Pending high-risk scope consent items.
      setScopeChanges(payload.scope_changes)
      setBannerError((prev) =>
        prev && payload.scope_changes.some((c) => c.host_id === prev.hostId) ? prev : null,
      )
      return payload.scope_changes
    } catch (e) {
      if (isStale()) return null
      if (e instanceof ApiError && (e.code === 'aborted' || e.status === 404)) return null
      return null
    } finally {
      if (activeControllerRef.current === ctl) {
        activeControllerRef.current = null
      }
    }
  }, [enqueueFailureNotice, enqueueSuccessNotice, scheduleMarkSeen])

  useEffect(() => {
    if (!userId) return
    void check()

    let ch: BroadcastChannel | null = null
    if (typeof BroadcastChannel !== 'undefined') {
      try {
        ch = new BroadcastChannel(CORRALD_NOTICES_CHANNEL)
        channelRef.current = ch
        ch.onmessage = (ev: MessageEvent) => {
          const msg = ev.data as { type?: string; userId?: number; ids?: unknown } | null
          if (!msg || msg.type !== 'seen' || msg.userId !== latestUserIdRef.current || !Array.isArray(msg.ids)) return
          const seenIds = msg.ids.filter((x): x is number => typeof x === 'number')
          if (!seenIds.length) return
          const seenSet = new Set(seenIds)
          for (const id of seenIds) {
            shownStandardIdsRef.current.add(id)
            confirmedSeenIdsRef.current.add(id)
            pendingSeenIdsRef.current.delete(id)
            dismissedNoticeIdsRef.current.add(id)
          }
          for (const [qKey, entry] of [...queuedToastsRef.current.entries()]) {
            const excluded = effectiveConfirmedFor(entry.preservedSeenIds)
            if (!entry.ids.some((id) => excluded.has(id))) continue
            const rebuilt = regroupSurvivingCorraldNotices(entry.notices, excluded)
            const hasSuccess = rebuilt.successNotices.length > 0
            const failCount = rebuilt.failureGroups.length
            if (!hasSuccess && failCount === 0) {
              queuedToastsRef.current.delete(qKey)
              entry.dismiss()
            } else if (hasSuccess && failCount === 0) {
              const spec = rebuildGroupedSuccessNotice(rebuilt.successNotices, excluded)
              if (!spec) {
                queuedToastsRef.current.delete(qKey)
                entry.dismiss()
              } else if (typeof entry.dismiss.update === 'function') {
                entry.kind = 'success'
                entry.ids = spec.ids
                entry.notices = spec.notices
                entry.dismiss.update(buildSuccessToastNotice(userId, qKey, spec))
              } else {
                queuedToastsRef.current.delete(qKey)
                entry.dismiss()
                enqueueSuccessNotice(userId, rebuilt.successNotices, entry.preservedSeenIds)
              }
            } else if (!hasSuccess && failCount === 1) {
              const fg = rebuilt.failureGroups[0]
              const remainingIds = fg.notices.map((n) => n.id)
              if (typeof entry.dismiss.update === 'function') {
                entry.kind = 'failure'
                entry.ids = remainingIds
                entry.notices = fg.notices
                entry.dismiss.update(buildFailureToastNotice(userId, qKey, fg.failure, remainingIds))
              } else {
                queuedToastsRef.current.delete(qKey)
                entry.dismiss()
                enqueueFailureNotice(userId, fg.failure, fg.notices, entry.preservedSeenIds)
              }
            } else {
              queuedToastsRef.current.delete(qKey)
              entry.dismiss()
              if (hasSuccess) enqueueSuccessNotice(userId, rebuilt.successNotices, entry.preservedSeenIds)
              for (const fg of rebuilt.failureGroups) {
                enqueueFailureNotice(userId, fg.failure, fg.notices, entry.preservedSeenIds)
              }
            }
          }
          setAutoScopeNotices((prev) => (prev.some((n) => seenSet.has(n.id)) ? prev.filter((n) => !seenSet.has(n.id)) : prev))
          const plan = planMarkSeenFlush(
            pendingSeenIdsRef.current,
            confirmedSeenIdsRef.current,
            inFlightSeenIdsRef.current,
            seenRetryStateRef.current,
            Date.now(),
          )
          for (const id of plan.prune) pendingSeenIdsRef.current.delete(id)
          syncSeenRetryTimer(userId, seenGenRef.current, plan.earliestWaitAt)
        }
      } catch {
        ch = null
      }
    }

    const onRefresh = () => void check(true)
    const onChangelogOpened = (e: Event) => {
      const detail = (e as CustomEvent<CorraldChangelogOpenedDetail | undefined>).detail
      dismissSuccessToastsForChangelog(detail)
    }
    const onVis = () => {
      if (document.visibilityState === 'hidden') {
        // Drop any queued standard notices that have not yet been displayed so
        // becoming visible again rechecks the server before showing them.
        for (const [qKey, entry] of [...queuedToastsRef.current.entries()]) {
          queuedToastsRef.current.delete(qKey)
          entry.dismiss()
          for (const id of entry.ids) {
            if (!displayedStandardIdsRef.current.has(id) && !confirmedSeenIdsRef.current.has(id)) {
              shownStandardIdsRef.current.delete(id)
            }
          }
        }
        return
      }
      if (document.visibilityState === 'visible') {
        void check(true)
      }
    }
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') {
        void check()
      }
    }, POLL_MS)

    window.addEventListener(CORRALD_NOTICES_EVENT, onRefresh)
    window.addEventListener(CORRALD_CHANGELOG_OPENED_EVENT, onChangelogOpened)
    document.addEventListener('visibilitychange', onVis)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener(CORRALD_NOTICES_EVENT, onRefresh)
      window.removeEventListener(CORRALD_CHANGELOG_OPENED_EVENT, onChangelogOpened)
      document.removeEventListener('visibilitychange', onVis)
      activeControllerRef.current?.abort()
      activeControllerRef.current = null
      if (channelRef.current === ch) channelRef.current = null
      try {
        ch?.close()
      } catch {
        // ignore
      }
    }
  }, [userId, check, buildFailureToastNotice, buildSuccessToastNotice, dismissSuccessToastsForChangelog, effectiveConfirmedFor, enqueueFailureNotice, enqueueSuccessNotice, syncSeenRetryTimer])

  const visibleScopeChanges = filterVisibleScopeChanges(scopeChanges, dismissedScopeMap)
  const consentBanner = collapsePendingScopeChanges(visibleScopeChanges)
  const autoBanner = collapseAutoScopeNotices(autoScopeNotices)
  const hasBanners = consentBanner !== null || autoBanner !== null

  useLayoutEffect(() => {
    const root = document.documentElement
    const clear = () => {
      root.style.removeProperty('--corrald-banner-h')
      root.classList.remove('has-corrald-banner')
    }
    if (!hasBanners) {
      clear()
      return
    }
    const el = bannerRef.current
    if (!el) {
      clear()
      return
    }
    const apply = () => {
      const h = Math.ceil(el.getBoundingClientRect().height)
      if (h > 0) {
        root.style.setProperty('--corrald-banner-h', `${h}px`)
        root.classList.add('has-corrald-banner')
      } else {
        clear()
      }
    }
    apply()
    if (typeof ResizeObserver === 'undefined') {
      return clear
    }
    const ro = new ResizeObserver(apply)
    ro.observe(el)
    return () => {
      ro.disconnect()
      clear()
    }
  }, [hasBanners, consentBanner?.kind, consentBanner?.hostCount, autoBanner?.kind, autoBanner?.hostCount])

  const dismissAutoBanner = (ids: number[]) => {
    if (!ids.length) return
    const idSet = new Set(ids)
    for (const id of ids) dismissedNoticeIdsRef.current.add(id)
    setAutoScopeNotices((prev) => prev.filter((n) => !idSet.has(n.id)))
    const reqUser = latestUserIdRef.current
    if (reqUser) broadcastSeen(reqUser, ids)
    scheduleMarkSeen(ids, {})
  }

  const dismissPendingScopeItems = (items: CorraldPendingScopeChange[]) => {
    let next = dismissedScopeMap
    for (const item of items) {
      next = dismissScopeChangeVersion(next, item.host_id, item.target_version, item.manifest_hash)
    }
    setDismissedScopeMap(next)
    local.set(CORRALD_SCOPE_DISMISSED_KEY, JSON.stringify(next))
    if (activeScope && items.some((i) => i.host_id === activeScope.host_id)) {
      setActiveScope(null)
    }
    if (bannerError && items.some((i) => i.host_id === bannerError.hostId)) {
      setBannerError(null)
    }
  }

  const agreePendingScope = async (item: CorraldPendingScopeChange) => {
    if (busyHostId !== null) return
    setBusyHostId(item.host_id)
    setActiveScope(null)
    setBannerError((prev) => (prev?.hostId === item.host_id ? null : prev))
    try {
      const body: { manifest_hash?: string; base_manifest_hash?: string } = {}
      if (item.manifest_hash) body.manifest_hash = item.manifest_hash
      if (item.base_manifest_hash) body.base_manifest_hash = item.base_manifest_hash
      const op = await updateHostCorrald(item.host_id, body)
      setScopeChanges((prev) => prev.filter((c) => c.host_id !== item.host_id))
      const cached = readCachedCorrald(item.host_id)
      if (cached?.status && op) {
        publishHostCorrald(
          item.host_id,
          { ...cached.status, state: 'updating', op, scope_change: null },
          false,
        )
      }
      triggerCorraldNoticesCheck()
    } catch (e) {
      if (e instanceof ApiError && e.code === 'op_in_progress') {
        setBannerError({ hostId: item.host_id, message: t('corrald.banner.opInProgress') })
        await check(true)
      } else {
        toastRef.current(errorText(e), true)
        const latest = await check(true)
        if (e instanceof ApiError && e.code === 'manifest_changed' && latest) {
          const refreshed = latest.find((c) => c.host_id === item.host_id && c.can_consent)
          if (refreshed) setActiveScope(refreshed)
        }
      }
    } finally {
      setBusyHostId(null)
    }
  }

  return (
    <>
      {hasBanners && (
        <div
          ref={bannerRef}
          className="corrald-global-banners"
          role="region"
          aria-label={t('corrald.banner.regionLabel')}
        >
          {consentBanner &&
            (consentBanner.kind === 'single' && consentBanner.single ? (
              (() => {
                const item = consentBanner.single
                const name = item.host_name || `#${item.host_id}`
                const isBusy = busyHostId === item.host_id
                return (
                  <div
                    key={`consent-${item.host_id}-${item.target_version}-${item.manifest_hash ?? ''}`}
                    className="corrald-banner is-consent"
                    role="status"
                  >
                    <span className="corrald-banner-ic is-warn" aria-hidden="true">
                      <TriangleAlert size={15} strokeWidth={1.75} />
                    </span>
                    <p className="corrald-banner-text">
                      {item.can_consent
                        ? t('corrald.banner.needConsent', { name })
                        : t('corrald.banner.needConsentReadOnly', { name })}
                      {bannerError?.hostId === item.host_id && (
                        <span className="corrald-banner-err" role="alert">
                          {bannerError.message}
                        </span>
                      )}
                    </p>
                    <div className="corrald-banner-acts">
                      {item.can_consent && (
                        <button
                          type="button"
                          className="corrald-banner-btn is-primary"
                          disabled={isBusy}
                          onClick={() => setActiveScope(item)}
                        >
                          {t('corrald.banner.reviewConfirm')}
                        </button>
                      )}
                      <button
                        type="button"
                        className="corrald-banner-btn"
                        disabled={isBusy}
                        onClick={() => dismissPendingScopeItems([item])}
                      >
                        {t('corrald.banner.later')}
                      </button>
                    </div>
                  </div>
                )
              })()
            ) : (
              <div key="consent-multi" className="corrald-banner is-consent" role="status">
                <span className="corrald-banner-ic is-warn" aria-hidden="true">
                  <TriangleAlert size={15} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {t('corrald.banner.needConsentMulti', { n: consentBanner.hostCount })}
                </p>
                <AppLink href="/hosts" className="corrald-banner-link">
                  {t('corrald.banner.viewHosts')}
                </AppLink>
                <div className="corrald-banner-acts">
                  <button
                    type="button"
                    className="corrald-banner-btn"
                    onClick={() => dismissPendingScopeItems(consentBanner.items)}
                  >
                    {t('corrald.banner.later')}
                  </button>
                </div>
              </div>
            ))}

          {autoBanner &&
            (autoBanner.kind === 'single' && autoBanner.hostId ? (
              <div key={`auto-host-${autoBanner.hostId}`} className="corrald-banner is-auto" role="status">
                <span className="corrald-banner-ic is-info" aria-hidden="true">
                  <Info size={15} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {t('corrald.banner.autoExtended', {
                    name: autoBanner.hostName || `#${autoBanner.hostId}`,
                    items: formatList((autoBanner.addedScope ?? []).map(formatScopeItem)),
                  })}
                </p>
                <AppLink href={`/hosts/${autoBanner.hostId}/edit`} className="corrald-banner-link">
                  {t('corrald.banner.viewHost')}
                </AppLink>
                <button
                  type="button"
                  className="corrald-banner-close"
                  aria-label={t('corrald.banner.dismiss')}
                  title={t('corrald.banner.dismiss')}
                  onClick={() => dismissAutoBanner(autoBanner.noticeIds)}
                >
                  <X size={14} strokeWidth={1.75} aria-hidden="true" />
                </button>
              </div>
            ) : (
              <div key="auto-multi" className="corrald-banner is-auto" role="status">
                <span className="corrald-banner-ic is-info" aria-hidden="true">
                  <Info size={15} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {t('corrald.banner.autoExtendedMulti', { n: autoBanner.hostCount })}
                </p>
                <AppLink href="/hosts" className="corrald-banner-link">
                  {t('corrald.banner.viewHosts')}
                </AppLink>
                <button
                  type="button"
                  className="corrald-banner-close"
                  aria-label={t('corrald.banner.dismiss')}
                  title={t('corrald.banner.dismiss')}
                  onClick={() => dismissAutoBanner(autoBanner.noticeIds)}
                >
                  <X size={14} strokeWidth={1.75} aria-hidden="true" />
                </button>
              </div>
            ))}
        </div>
      )}

      {activeScope && (
        <LazyDialogSlot
          reset={CorraldScopeAlert.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setActiveScope(null)
          }}
        >
          <CorraldScopeAlert
            hostName={activeScope.host_name || `#${activeScope.host_id}`}
            targetVersion={activeScope.target_version}
            added={activeScope.added}
            summary={activeScope.summary}
            busy={busyHostId === activeScope.host_id}
            onAgree={() => void agreePendingScope(activeScope)}
            onDismiss={() => dismissPendingScopeItems([activeScope])}
            onClose={() => setActiveScope(null)}
          />
        </LazyDialogSlot>
      )}

      {changelogVersion !== null && (
        <LazyDialogSlot
          reset={CorraldChangelogDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setChangelogVersion(null)
          }}
        >
          <CorraldChangelogDialog
            currentVersion={changelogVersion}
            onClose={() => setChangelogVersion(null)}
          />
        </LazyDialogSlot>
      )}
    </>
  )
}
