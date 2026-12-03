import { useCallback, useEffect, useRef, useState, type CSSProperties } from 'react'
import { Bell, CheckCircle2, CircleAlert, X } from 'lucide-react'
import { getLang, t } from '../i18n'
import { openAlertDestination } from '../notifyopen'
import { onNavigate } from '../router'
import { onPushAlertDismiss, onPushInPageAlert } from '../terminal/pushEvents'
import { observeMainContentAnchor, type MainContentAnchor } from './inPageAlertAnchor'
import {
  createAutoDismissTimer,
  createDismissedAlertMemory,
  dismissAlertQueueByTag,
  dismissAlertQueueItem,
  evaluateInPageAlert,
  formatCardText,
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

export type { InPageAlertPayload }

export const INPAGE_ALERT_EVENT = 'corral:inpage-alert'
export const INPAGE_ALERT_DISMISS_EVENT = 'corral:inpage-alert-dismiss'

const LEAVE_MS = 140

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
      return cur.searchParams.get('s') === ts && (tp ? cur.searchParams.get('pane') === tp : true)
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
  if (kind === 'done') return <CheckCircle2 size={size} strokeWidth={2.2} />
  if (kind === 'failed') return <CircleAlert size={size} strokeWidth={2.2} />
  return <Bell size={size} strokeWidth={2.2} />
}

// Top-right main-content alert card for Corral windows (and full-width inset
// card below the top bar on narrow/phone viewports). "needs you", "stopped
// with an error", and "done" alerts appear from either /api/events/ws
// (`inpage_alert`) or Service Worker handoff (deduplicated by (tag, seq));
// handled/session-ended/quiet alerts dismiss matching tags and ACK sw.js
// silently without rendering.
// "needs" and "failed" alerts persist until opened, closed, or cleared by tag.
// "done" alerts auto-dismiss after 12s of visible+focused time (pausing on
// tab hide/blur, hover, focus, or open +N menu).
export function InPageAlerts({ userId }: { userId?: number }) {
  const [items, setItems] = useState<InPageAlertItem[]>([])
  const [leaving, setLeaving] = useState<InPageAlertItem | null>(null)
  const [menuOpen, setMenuOpen] = useState(false)
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const [pageActivity, setPageActivity] = useState(readPageActivity)
  const [anchor, setAnchor] = useState<MainContentAnchor>({ top: 0, right: 0, left: 0 })
  const [now, setNow] = useState(() => Date.now())
  const rootRef = useRef<HTMLDivElement>(null)
  const seqRef = useRef(0)
  const leaveTimerRef = useRef<number | null>(null)
  const autoTimerRef = useRef<AutoDismissTimerState | null>(null)
  const dismissedRef = useRef(createDismissedAlertMemory())
  const seenRef = useRef(createDismissedAlertMemory({ max: 200 }))
  const syncChannelRef = useRef<BroadcastChannel | null>(null)

  const paused = shouldPauseAutoDismiss({
    hovered,
    focused,
    menuOpen,
    pageVisible: pageActivity.pageVisible,
    pageFocused: pageActivity.pageFocused,
  })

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
    setItems((xs) => pushAlertQueue(xs, { id, ...decision.item! }))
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
  const anchorStyle = {
    '--inpage-top': `${anchor.top}px`,
    '--inpage-right': `${anchor.right}px`,
    '--inpage-left': `${anchor.left}px`,
  } as CSSProperties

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
      <div className="inpage-card-row">
        <div
          key={head.id}
          className={
            'inpage-card' +
            (head.kind === 'failed' ? ' is-failed' : head.kind === 'done' ? ' is-done' : ' is-needs') +
            (isLeaving ? ' is-leaving' : '')
          }
          role="status"
        >
          <button
            type="button"
            className="inpage-card-main"
            title={headTip}
            tabIndex={isLeaving ? -1 : undefined}
            onClick={() => {
              if (isLeaving) return
              setHovered(false)
              setMenuOpen(false)
              dismiss(head.id, false)
              openAlertDestination(head.url)
            }}
          >
            <span className="inpage-card-head">
              <span className="inpage-card-status">
                <span className="inpage-card-ic" aria-hidden="true">
                  {renderKindIcon(head.kind, 16)}
                </span>
                <span className="inpage-card-status-text">{headCard.status}</span>
                {headCard.time && (
                  <>
                    <span className="inpage-card-dot" aria-hidden="true">·</span>
                    <span className="inpage-card-time">{headCard.time}</span>
                  </>
                )}
              </span>
              <span className="inpage-card-view">{t('push.inpageView')}</span>
            </span>
            <span className="inpage-card-task">{headCard.task}</span>
            {headCard.metaLine && <span className="inpage-card-meta">{headCard.metaLine}</span>}
            {headCard.detail && <span className="inpage-card-detail">{headCard.detail}</span>}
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
            <X size={16} aria-hidden="true" />
          </button>
        </div>

        {overflow.length > 0 && (
          <button
            type="button"
            className="inpage-card-more"
            aria-expanded={menuOpen}
            aria-haspopup="menu"
            aria-label={t('push.inpageMore', { n: overflow.length })}
            title={t('push.inpageMore', { n: overflow.length })}
            onClick={() => setMenuOpen((v) => !v)}
          >
            +{overflow.length}
          </button>
        )}
      </div>

      {menuOpen && overflow.length > 0 && (
        <div className="inpage-card-menu" role="menu" aria-label={t('push.inpageMore', { n: overflow.length })}>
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
            return (
              <div
                key={item.id}
                className={
                  'inpage-menu-item' +
                  (item.kind === 'failed' ? ' is-failed' : item.kind === 'done' ? ' is-done' : ' is-needs')
                }
              >
                <button
                  type="button"
                  role="menuitem"
                  className="inpage-menu-item-btn"
                  title={tip}
                  onClick={() => {
                    setMenuOpen(false)
                    dismiss(item.id, false)
                    openAlertDestination(item.url)
                  }}
                >
                  <span className="inpage-menu-item-top">
                    <span className="inpage-menu-ic" aria-hidden="true">
                      {renderKindIcon(item.kind, 14)}
                    </span>
                    <span className="inpage-menu-status">{card.status}</span>
                    {card.time && (
                      <>
                        <span className="inpage-card-dot" aria-hidden="true">·</span>
                        <span className="inpage-card-time">{card.time}</span>
                      </>
                    )}
                  </span>
                  <span className="inpage-menu-item-task">{card.task}</span>
                  {card.metaLine && <span className="inpage-menu-item-meta">{card.metaLine}</span>}
                  {card.detail && <span className="inpage-menu-item-detail">{card.detail}</span>}
                </button>
                <button
                  type="button"
                  className="inpage-menu-item-close"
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
  )
}
