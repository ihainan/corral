import { useCallback, useEffect, useRef, useState, type CSSProperties, type TouchEvent } from 'react'
import { Bell, CheckCircle2, ChevronDown, ChevronUp, CircleAlert, X } from 'lucide-react'
import { getLang, t } from '../i18n'
import { openAlertDestination } from '../notifyopen'
import { onNavigate } from '../router'
import { resolveAlertAgentTitle } from '../terminal/agents'
import { parseStableSessionIdentity, sameStableSessionIdentity } from '../terminal/sessionName'
import { onPushAlertDismiss, onPushInPageAlert } from '../terminal/pushEvents'
import { observeMainContentAnchor, type MainContentAnchor } from './inPageAlertAnchor'
import {
  computeSwipeOffset,
  createAutoDismissTimer,
  createDismissedAlertMemory,
  dismissAlertQueueByTag,
  dismissAlertQueueItem,
  evaluateInPageAlert,
  evaluateSwipeDismiss,
  formatCardAccessibleLabel,
  formatCardText,
  formatOverflowAccessibleLabel,
  formatPillTooltip,
  INPAGE_AUTO_DISMISS_MS,
  isAlertCoveredByTargets,
  pushAlertQueue,
  reconcileRemoteSeen,
  remainingAutoDismissMs,
  shouldAutoDismissKind,
  shouldPauseAutoDismiss,
  shouldTrackHoverPause,
  syncAutoDismissTimer,
  type AutoDismissTimerState,
  type InPageAlertItem,
  type InPageAlertPayload,
  type InPageDisplayKind,
} from './inPageAlertsLogic'
import { isAlertTargetSuppressed, onSuppressedAlertTargetsChange } from './inPageAlertSuppress'
import { isModalBackdropOpen, subscribeModalBackdrop } from './ui'

export type { InPageAlertPayload }

export const INPAGE_ALERT_EVENT = 'corral:inpage-alert'
export const INPAGE_ALERT_DISMISS_EVENT = 'corral:inpage-alert-dismiss'

const LEAVE_MS = 150

function prefersReducedMotion(): boolean {
  return typeof window !== 'undefined' && !!window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
}

function canDeviceHover(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return true
  return window.matchMedia('(hover: hover)').matches
}

// shouldAcceptHandoff checks whether a sw.js in-page handoff arrived before
// its deadline; expired handoffs are ignored without showing a card or acking
// because sw.js will fall back to an OS notification.
export function shouldAcceptHandoff(deadline: unknown, now = Date.now()): boolean {
  return typeof deadline !== 'number' || now < deadline
}

// isSameAlertTarget reports whether the current browser location already shows
// the exact target of an alert (so redundant or already-opened alerts clear).
export function isSameAlertTarget(currentHref: string, targetUrl: string): boolean {
  if (!targetUrl) return false
  try {
    const cur = new URL(currentHref, 'https://corral.local')
    const tgt = new URL(targetUrl, cur.origin)
    if (cur.origin !== tgt.origin || cur.pathname !== tgt.pathname) return false
    if (tgt.pathname === '/agents') {
      const ts = tgt.searchParams.get('s')
      const tp = tgt.searchParams.get('pane')
      if (!ts) return false
      const paneMatches = tp ? cur.searchParams.get('pane') === tp : true
      if (cur.searchParams.get('s') === ts && paneMatches) return true
      const curStable = parseStableSessionIdentity(cur.searchParams)
      const tgtStable = parseStableSessionIdentity(tgt.searchParams)
      // For tmux, never deduplicate across different Corral session IDs unless
      // both URLs carry matching tmux server identity (tmux_sock / tmux_pid).
      if (tgtStable?.mux === 'tmux' && !(tgtStable.tmuxSock || tgtStable.tmuxPid)) return false
      if (sameStableSessionIdentity(curStable, tgtStable) && paneMatches) return true
      return false
    }
    return /^\/t\/[0-9a-f]+$/.test(tgt.pathname)
  } catch {
    return false
  }
}

const INPAGE_SYNC_CHANNEL = 'corral-inpage-alerts'

type InPageSyncMsg =
  | { t: 'seen'; userId: number; tag: string; seq: number }
  | { t: 'dismiss'; userId: number; tag: string; seq?: number }

function postToSw(msg: Record<string, unknown>) {
  if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) return
  if (navigator.serviceWorker.controller) {
    navigator.serviceWorker.controller.postMessage(msg)
  } else {
    void navigator.serviceWorker
      .getRegistration()
      .then((reg) => reg?.active?.postMessage(msg))
      .catch(() => {})
  }
}

function forwardDismissToSw(tag: string, seq: number) {
  if (!tag || typeof seq !== 'number' || !Number.isFinite(seq)) return
  postToSw({ t: 'alert_dismiss', tag, seq })
}

function readPageActivity(): { pageVisible: boolean; pageFocused: boolean } {
  if (typeof document === 'undefined') return { pageVisible: true, pageFocused: true }
  const pageVisible = document.visibilityState === 'visible' && !document.hidden
  const pageFocused = typeof document.hasFocus === 'function' ? document.hasFocus() : true
  return { pageVisible, pageFocused }
}

function isDocumentFocused(): boolean {
  if (typeof document === 'undefined') return false
  if (document.hidden || document.visibilityState === 'hidden') return false
  return typeof document.hasFocus === 'function' ? document.hasFocus() : true
}

function forwardSeenToSw(tag: string, seq: number) {
  if (!tag || typeof seq !== 'number' || !Number.isFinite(seq)) return
  postToSw({ t: 'inpage_seen', tag, seq })
}

function renderKindIcon(kind: InPageDisplayKind, size: number) {
  if (kind === 'done') return <CheckCircle2 size={size} strokeWidth={1.85} />
  if (kind === 'failed' || kind === 'diagnostic') return <CircleAlert size={size} strokeWidth={1.85} />
  return <Bell size={size} strokeWidth={1.85} />
}

// Neutral in-page alert card for Corral windows (top banner on phone portrait,
// top-right card on phone landscape, tablet, and desktop). "needs you",
// "stopped with an error", and "done" alerts arrive from /api/events/ws
// (`inpage_alert`) or Service Worker handoff (deduplicated by (tag, seq));
// handled/session-ended/quiet alerts dismiss matching tags and ACK sw.js
// silently without rendering.
// "needs" and "failed" alerts persist until opened, closed, or cleared by tag.
// "done" alerts auto-dismiss after 12s of visible+focused time (pausing on
// tab hide/blur, hover, focus, or expanded overflow list).
export function InPageAlerts({ userId }: { userId?: number }) {
  const [items, setItems] = useState<InPageAlertItem[]>([])
  const [leaving, setLeaving] = useState<InPageAlertItem | null>(null)
  const [menuOpen, setMenuOpen] = useState(false)
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const [modalOpen, setModalOpen] = useState(isModalBackdropOpen)
  const [pageActivity, setPageActivity] = useState(readPageActivity)
  const [anchor, setAnchor] = useState<MainContentAnchor>({ top: 0, right: 0, left: 0 })
  const [now, setNow] = useState(() => Date.now())
  const [swipeOffset, setSwipeOffset] = useState<{ x: number; y: number; active: boolean }>({ x: 0, y: 0, active: false })
  const rootRef = useRef<HTMLDivElement>(null)
  const seqRef = useRef(0)
  const leaveTimerRef = useRef<number | null>(null)
  const autoTimerRef = useRef<AutoDismissTimerState | null>(null)
  const swipeStartRef = useRef<{ x: number; y: number } | null>(null)
  const suppressClickRef = useRef(false)
  const dismissedRef = useRef(createDismissedAlertMemory())
  const seenRef = useRef(createDismissedAlertMemory({ max: 200 }))
  const syncChannelRef = useRef<BroadcastChannel | null>(null)

  const paused = shouldPauseAutoDismiss({
    hovered,
    focused,
    menuOpen,
    modalOpen,
    pageVisible: pageActivity.pageVisible,
    pageFocused: pageActivity.pageFocused,
  })

  useEffect(() => {
    const sync = () => setModalOpen(isModalBackdropOpen())
    sync()
    return subscribeModalBackdrop(sync)
  }, [])

  const clearLeaving = useCallback(() => {
    if (leaveTimerRef.current !== null) {
      window.clearTimeout(leaveTimerRef.current)
      leaveTimerRef.current = null
    }
    setLeaving(null)
  }, [])

  const startLeaving = useCallback((item: InPageAlertItem) => {
    if (prefersReducedMotion()) return
    if (leaveTimerRef.current !== null) window.clearTimeout(leaveTimerRef.current)
    setLeaving(item)
    leaveTimerRef.current = window.setTimeout(() => {
      leaveTimerRef.current = null
      setLeaving(null)
    }, LEAVE_MS)
  }, [])

  const dismiss = useCallback((id: number, animate = true) => {
    setItems((xs) => {
      const next = dismissAlertQueueItem(xs, id)
      if (animate && xs.length === 1 && next.length === 0 && xs[0].id === id) {
        startLeaving(xs[0])
      }
      return next
    })
  }, [startLeaving])

  const dismissByTag = useCallback((tag: string, seq?: number) => {
    if (!tag) return
    setItems((xs) => dismissAlertQueueByTag(xs, tag, seq))
  }, [])

  const pushAlert = useCallback((raw: InPageAlertPayload): boolean => {
    const decision = evaluateInPageAlert(raw, {
      lang: getLang(),
      isPhone: false,
      isCovered: (url, targets) =>
        isAlertCoveredByTargets(url, targets, (u) => isSameAlertTarget(location.href, u) || isAlertTargetSuppressed(u)),
      dismissed: dismissedRef.current,
      seen: seenRef.current,
    })
    if (decision.forwardSwDismiss) {
      forwardDismissToSw(decision.forwardSwDismiss.tag, decision.forwardSwDismiss.seq)
    }
    if (decision.notifySeen) {
      forwardSeenToSw(decision.notifySeen.tag, decision.notifySeen.seq)
      if (userId) {
        try {
          syncChannelRef.current?.postMessage({
            t: 'seen',
            userId,
            tag: decision.notifySeen.tag,
            seq: decision.notifySeen.seq,
          } satisfies InPageSyncMsg)
        } catch {
          /* ignore closed channel */
        }
      }
    }
    if (decision.action === 'dismiss' && decision.dismissTag) {
      dismissByTag(decision.dismissTag, decision.dismissSeq)
      if (userId) {
        try {
          syncChannelRef.current?.postMessage({
            t: 'dismiss',
            userId,
            tag: decision.dismissTag,
            seq: decision.dismissSeq,
          } satisfies InPageSyncMsg)
        } catch {
          /* ignore closed channel */
        }
      }
      return decision.ack
    }
    if (decision.action !== 'show' || !decision.item) {
      return decision.ack
    }
    const id = ++seqRef.current
    clearLeaving()
    const unifiedTask = resolveAlertAgentTitle(decision.item.url)
    const nextItem = unifiedTask ? { ...decision.item, task: unifiedTask } : decision.item
    setItems((xs) => pushAlertQueue(xs, { id, ...nextItem }))
    return decision.ack
  }, [userId, clearLeaving, dismissByTag])

  // Track page visibility and window focus for pausing "done" auto-dismiss.
  useEffect(() => {
    const syncActivity = () => {
      const next = readPageActivity()
      setPageActivity((prev) =>
        prev.pageVisible === next.pageVisible && prev.pageFocused === next.pageFocused ? prev : next,
      )
    }
    document.addEventListener('visibilitychange', syncActivity)
    window.addEventListener('focus', syncActivity)
    window.addEventListener('blur', syncActivity)
    window.addEventListener('pageshow', syncActivity)
    window.addEventListener('pagehide', syncActivity)
    syncActivity()
    return () => {
      document.removeEventListener('visibilitychange', syncActivity)
      window.removeEventListener('focus', syncActivity)
      window.removeEventListener('blur', syncActivity)
      window.removeEventListener('pageshow', syncActivity)
      window.removeEventListener('pagehide', syncActivity)
    }
  }, [])

  // Clear alerts when the signed-in account changes or signs out.
  useEffect(() => {
    clearLeaving()
    autoTimerRef.current = null
    dismissedRef.current.clear()
    seenRef.current.clear()
    setItems([])
    setMenuOpen(false)
    setHovered(false)
    setFocused(false)
  }, [userId, clearLeaving])

  useEffect(() => () => {
    if (leaveTimerRef.current !== null) window.clearTimeout(leaveTimerRef.current)
  }, [])

  useEffect(() => {
    if (items.length <= 1) setMenuOpen(false)
    if (items.length === 0) {
      setHovered(false)
      setFocused(false)
    }
  }, [items.length])

  // Auto-dismiss ONLY "done" alerts after 12s of visible+focused time; pause
  // (preserving remaining time) while hidden/blurred, hovered, focused, or
  // while the +N dropdown is open. "needs" and "failed" never auto-dismiss.
  const headItem = items[0]
  const headId = headItem?.id
  const headKind = headItem?.kind
  // (A new head under a mouse still resting on the card: no pointerenter comes
  // again, so keep the pause while the pointer is really over it.)
  useEffect(() => {
    setHovered(!!rootRef.current?.matches(':hover') && canDeviceHover())
    swipeStartRef.current = null
    setSwipeOffset({ x: 0, y: 0, active: false })
  }, [headId])
  useEffect(() => {
    if (focused && rootRef.current && !rootRef.current.contains(document.activeElement)) {
      setFocused(false)
    }
  }, [headId, menuOpen, focused])

  useEffect(() => {
    if (headId === undefined || !headKind || !shouldAutoDismissKind(headKind)) {
      autoTimerRef.current = null
      return
    }
    const now = Date.now()
    if (!autoTimerRef.current || autoTimerRef.current.id !== headId) {
      autoTimerRef.current = createAutoDismissTimer(headId, headKind, INPAGE_AUTO_DISMISS_MS)
    }
    autoTimerRef.current = syncAutoDismissTimer(autoTimerRef.current, paused, now)
    const cur = autoTimerRef.current
    if (!cur || paused) return
    const delay = remainingAutoDismissMs(cur, now) ?? 0
    const tm = window.setTimeout(() => {
      autoTimerRef.current = null
      dismiss(headId, true)
    }, delay)
    return () => {
      window.clearTimeout(tm)
      if (autoTimerRef.current && autoTimerRef.current.id === headId) {
        autoTimerRef.current = syncAutoDismissTimer(autoTimerRef.current, true, Date.now())
      }
    }
  }, [headId, headKind, paused, dismiss])

  // Track the active main content area's top-right corner only while visible.
  const visible = items.length > 0 || leaving !== null
  useEffect(() => {
    if (!visible) return
    return observeMainContentAnchor(setAnchor)
  }, [visible])

  // Tick relative timestamps ("刚刚" -> "1 分钟前" -> "2 分钟前") while alerts are visible.
  useEffect(() => {
    if (!visible) return
    setNow(Date.now())
    const tm = window.setInterval(() => setNow(Date.now()), 15_000)
    return () => window.clearInterval(tm)
  }, [visible])

  // A press anywhere else ends the focus pause. Not every surface takes focus
  // on a press (the terminal does not), so without this a card whose +N was
  // tapped once would stay paused, and never leave, until the next Tab.
  useEffect(() => {
    if (!focused) return
    const onPointerDown = (e: PointerEvent) => {
      const root = rootRef.current
      if (!root || root.contains(e.target as Node)) return
      const el = document.activeElement
      if (el instanceof HTMLElement && root.contains(el)) el.blur()
      setFocused(false)
    }
    window.addEventListener('pointerdown', onPointerDown, true)
    return () => window.removeEventListener('pointerdown', onPointerDown, true)
  }, [focused])

  // Close the +N dropdown on outside click or Escape.
  useEffect(() => {
    if (!menuOpen) return
    const onPointerDown = (e: PointerEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        setMenuOpen(false)
      }
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMenuOpen(false)
    }
    window.addEventListener('pointerdown', onPointerDown)
    window.addEventListener('keydown', onKeyDown)
    return () => {
      window.removeEventListener('pointerdown', onPointerDown)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [menuOpen])

  useEffect(() => {
    if (!userId) return
    let bc: BroadcastChannel | null = null
    if (typeof BroadcastChannel === 'function') {
      try {
        bc = new BroadcastChannel(INPAGE_SYNC_CHANNEL)
        syncChannelRef.current = bc
        bc.onmessage = (ev: MessageEvent<InPageSyncMsg>) => {
          const msg = ev.data
          if (!msg || msg.userId !== userId || typeof msg.tag !== 'string' || !msg.tag) return
          if (msg.t === 'seen' && typeof msg.seq === 'number' && Number.isFinite(msg.seq)) {
            seenRef.current.record(msg.tag, msg.seq)
            if (!isDocumentFocused()) {
              setItems((xs) => reconcileRemoteSeen(xs, msg.tag, msg.seq, false))
            }
          } else if (msg.t === 'dismiss') {
            if (typeof msg.seq === 'number' && Number.isFinite(msg.seq)) {
              dismissedRef.current.record(msg.tag, msg.seq)
            }
            dismissByTag(msg.tag, msg.seq)
          }
        }
      } catch {
        bc = null
      }
    }
    const onSwMessage = (e: MessageEvent) => {
      const d = e.data as { t?: string; alert?: InPageAlertPayload; tag?: string; seq?: number; deadline?: number } | null
      if (!d) return
      if (d.t === 'inpage-alert' && d.alert) {
        if (!shouldAcceptHandoff(d.deadline)) return
        const ack = pushAlert(d.alert)
        e.ports?.[0]?.postMessage(ack)
      } else if (d.t === 'inpage-alert-dismiss' && typeof d.tag === 'string') {
        const seq = typeof d.seq === 'number' && Number.isFinite(d.seq) ? d.seq : undefined
        if (seq !== undefined) {
          dismissedRef.current.record(d.tag, seq)
        }
        dismissByTag(d.tag, seq)
      }
    }
    const onCustomAlert = (e: Event) => {
      const detail = (e as CustomEvent<InPageAlertPayload>).detail
      if (detail) pushAlert(detail)
    }
    const onCustomDismiss = (e: Event) => {
      const detail = (e as CustomEvent<{ tag?: string; seq?: number }>).detail
      if (detail?.tag) {
        const seq = typeof detail.seq === 'number' && Number.isFinite(detail.seq) ? detail.seq : undefined
        if (seq !== undefined) {
          dismissedRef.current.record(detail.tag, seq)
        }
        dismissByTag(detail.tag, seq)
      }
    }
    const offNav = onNavigate(() => {
      setItems((xs) =>
        xs.filter((x) => !isAlertCoveredByTargets(x.url, x.targets, (u) => isSameAlertTarget(location.href, u) || isAlertTargetSuppressed(u))),
      )
    })
    const offSuppress = onSuppressedAlertTargetsChange(() => {
      setItems((xs) => xs.filter((x) => !isAlertCoveredByTargets(x.url, x.targets, (u) => isSameAlertTarget(location.href, u) || isAlertTargetSuppressed(u))))
    })
    const offPushDismiss = onPushAlertDismiss((tag, seq) => {
      const validSeq = typeof seq === 'number' && Number.isFinite(seq) ? seq : undefined
      if (validSeq !== undefined) {
        dismissedRef.current.record(tag, validSeq)
      }
      dismissByTag(tag, validSeq)
      try {
        bc?.postMessage({ t: 'dismiss', userId, tag, seq: validSeq } satisfies InPageSyncMsg)
      } catch {
        /* ignore closed channel */
      }
      // Forward handled (tag, seq) to the Service Worker so a delayed older
      // push for the same tag (seq < handled seq) cannot recreate the card.
      if (validSeq !== undefined) {
        forwardDismissToSw(tag, validSeq)
      }
    })
    const offPushAlert = onPushInPageAlert((alert) => {
      pushAlert(alert)
    })
    const sw = 'serviceWorker' in navigator ? navigator.serviceWorker : null
    sw?.addEventListener('message', onSwMessage)
    window.addEventListener(INPAGE_ALERT_EVENT, onCustomAlert)
    window.addEventListener(INPAGE_ALERT_DISMISS_EVENT, onCustomDismiss)
    return () => {
      if (bc) {
        if (syncChannelRef.current === bc) syncChannelRef.current = null
        bc.close()
      }
      sw?.removeEventListener('message', onSwMessage)
      window.removeEventListener(INPAGE_ALERT_EVENT, onCustomAlert)
      window.removeEventListener(INPAGE_ALERT_DISMISS_EVENT, onCustomDismiss)
      offNav()
      offSuppress()
      offPushDismiss()
      offPushAlert()
    }
  }, [userId, pushAlert, dismissByTag])

  const handleTouchStart = useCallback((e: TouchEvent<HTMLDivElement>) => {
    if (e.touches.length !== 1) return
    const target = e.target as HTMLElement | null
    if (target?.closest('.inpage-card-close')) return
    const touch = e.touches[0]
    swipeStartRef.current = { x: touch.clientX, y: touch.clientY }
    suppressClickRef.current = false
  }, [])

  const handleTouchMove = useCallback((e: TouchEvent<HTMLDivElement>) => {
    const start = swipeStartRef.current
    if (!start || e.touches.length !== 1) return
    const touch = e.touches[0]
    const next = computeSwipeOffset(touch.clientX - start.x, touch.clientY - start.y)
    if (next.active) {
      suppressClickRef.current = true
      setSwipeOffset(next)
    }
  }, [])

  const handleTouchEnd = useCallback(
    (e: TouchEvent<HTMLDivElement>, id: number, isLeavingCard: boolean) => {
      const start = swipeStartRef.current
      swipeStartRef.current = null
      if (!start) return
      const touch = e.changedTouches[0]
      const dir = touch ? evaluateSwipeDismiss(touch.clientX - start.x, touch.clientY - start.y) : null
      setSwipeOffset({ x: 0, y: 0, active: false })
      if (dir && !isLeavingCard) {
        suppressClickRef.current = true
        setHovered(false)
        setMenuOpen(false)
        dismiss(id, true)
        window.setTimeout(() => {
          suppressClickRef.current = false
        }, 250)
      } else if (suppressClickRef.current) {
        window.setTimeout(() => {
          suppressClickRef.current = false
        }, 250)
      }
    },
    [dismiss],
  )

  const handleTouchCancel = useCallback(() => {
    swipeStartRef.current = null
    suppressClickRef.current = false
    setSwipeOffset({ x: 0, y: 0, active: false })
  }, [])

  const head = items[0] ?? leaving
  if (!head) return null

  const isLeaving = items.length === 0 && leaving !== null
  const overflow = isLeaving ? [] : items.slice(1)
  const lang = getLang()
  const headCard = formatCardText(head.title, head.body, head.kind, lang, head.host, {
    task: head.task,
    agent: head.agent,
    parent: head.parent,
    detail: head.detail,
    at: head.at,
    now,
  })
  const headTip = formatPillTooltip(head.title, head.body, head.detail)
  const headAriaLabel = formatCardAccessibleLabel(headCard)
  const anchorStyle = {
    '--inpage-top': `${anchor.top}px`,
    '--inpage-right': `${anchor.right}px`,
    '--inpage-left': `${anchor.left}px`,
  } as CSSProperties
  const swipeStyle: CSSProperties | undefined = swipeOffset.active
    ? {
        transform: `translate3d(${swipeOffset.x}px, ${swipeOffset.y}px, 0)`,
        opacity: Math.max(0.35, 1 - (Math.abs(swipeOffset.x) + Math.abs(swipeOffset.y)) / 180),
      }
    : undefined

  return (
    <div
      ref={rootRef}
      className="inpage-alerts"
      style={anchorStyle}
      role="region"
      aria-label={t('push.inpageRegion')}
      aria-live="polite"
      onPointerEnter={(e) => {
        if (shouldTrackHoverPause(e.pointerType, canDeviceHover())) {
          setHovered(true)
        }
      }}
      onPointerLeave={() => setHovered(false)}
      onPointerCancel={() => setHovered(false)}
      onFocus={() => setFocused(true)}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
          setFocused(false)
        }
      }}
    >
      <div
        key={head.id}
        className={
          'inpage-card' +
          (headCard.detail ? ' has-detail' : '') +
          (swipeOffset.active ? ' is-swiping' : '') +
          (isLeaving ? ' is-leaving' : '')
        }
        style={swipeStyle}
        role="status"
      >
        <div
          className="inpage-card-top"
          onTouchStart={handleTouchStart}
          onTouchMove={handleTouchMove}
          onTouchEnd={(e) => handleTouchEnd(e, head.id, isLeaving)}
          onTouchCancel={handleTouchCancel}
        >
          <button
            type="button"
            className="inpage-card-main"
            aria-label={headAriaLabel}
            title={headTip}
            tabIndex={isLeaving ? -1 : undefined}
            onClick={() => {
              if (isLeaving || suppressClickRef.current) return
              setHovered(false)
              setMenuOpen(false)
              dismiss(head.id, false)
              openAlertDestination(head.url)
            }}
          >
            <span className={`inpage-ic is-${head.kind}`} aria-hidden="true">
              {renderKindIcon(head.kind, 16)}
            </span>
            <span className="inpage-card-content">
              <span className="inpage-card-title-row">
                <span className="inpage-card-task">{headCard.task}</span>
                {headCard.time && <span className="inpage-card-title-time">{headCard.time}</span>}
              </span>
              {headCard.detail && <span className="inpage-card-detail">{headCard.detail}</span>}
              <span className="inpage-card-meta">
                <span className="inpage-card-meta-info">{headCard.statusMetaLine}</span>
                {headCard.time && (
                  <>
                    <span className="inpage-card-sep" aria-hidden="true">·</span>
                    <span className="inpage-card-meta-time">{headCard.time}</span>
                  </>
                )}
                <span className="inpage-card-hover-view" aria-hidden="true">{t('push.inpageView')}</span>
              </span>
            </span>
          </button>
          <button
            type="button"
            className="inpage-card-close"
            tabIndex={isLeaving ? -1 : undefined}
            onClick={() => {
              if (isLeaving) return
              setHovered(false)
              setMenuOpen(false)
              dismiss(head.id, true)
            }}
            aria-label={t('common.close')}
            title={t('common.close')}
          >
            <span className="inpage-close-ic" aria-hidden="true">
              <X size={16} />
            </span>
          </button>
        </div>

        {overflow.length > 0 && (
          <div className="inpage-more">
            <button
              type="button"
              className="inpage-more-toggle"
              aria-expanded={menuOpen}
              aria-controls="inpage-more-list"
              onClick={() => setMenuOpen((v) => !v)}
            >
              <span className="inpage-more-label">
                {overflow.length === 1 ? t('push.inpageMoreOne') : t('push.inpageMore', { n: overflow.length })}
              </span>
              {menuOpen ? <ChevronUp size={14} aria-hidden="true" /> : <ChevronDown size={14} aria-hidden="true" />}
            </button>

            {menuOpen && (
              <div id="inpage-more-list" className="inpage-more-list" role="list">
                {overflow.map((item) => {
                  const card = formatCardText(item.title, item.body, item.kind, lang, item.host, {
                    task: item.task,
                    agent: item.agent,
                    parent: item.parent,
                    detail: item.detail,
                    at: item.at,
                    now,
                  })
                  const tip = formatPillTooltip(item.title, item.body, item.detail)
                  const itemAriaLabel = formatOverflowAccessibleLabel(card)
                  return (
                    <div key={item.id} className="inpage-more-row" role="listitem">
                      <button
                        type="button"
                        className="inpage-more-item"
                        aria-label={itemAriaLabel}
                        title={tip}
                        onClick={() => {
                          setMenuOpen(false)
                          dismiss(item.id, false)
                          openAlertDestination(item.url)
                        }}
                      >
                        <span className={`inpage-ic is-${item.kind}`} aria-hidden="true">
                          {renderKindIcon(item.kind, 16)}
                        </span>
                        <span className="inpage-more-task">{card.task}</span>
                        {card.time && <span className="inpage-more-time">{card.time}</span>}
                      </button>
                      <button
                        type="button"
                        className="inpage-more-close"
                        onClick={() => dismiss(item.id, false)}
                        aria-label={t('common.close')}
                        title={t('common.close')}
                      >
                        <X size={14} aria-hidden="true" />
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
}
