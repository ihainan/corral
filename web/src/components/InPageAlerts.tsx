import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Bell, X } from 'lucide-react'
import { t } from '../i18n'
import { openAlertDestination } from '../notifyopen'
import { onNavigate } from '../router'
import { updateComposerTop } from './composerTop'
import { isAlertTargetSuppressed, onSuppressedAlertTargetsChange } from './inPageAlertSuppress'

export interface InPageAlertPayload {
  title: string
  body?: string
  url?: string
  tag?: string
  quiet?: boolean
}

interface InPageAlertItem {
  id: number
  title: string
  body: string
  url: string
  tag: string
  quiet: boolean
}

export const INPAGE_ALERT_EVENT = 'corral:inpage-alert'
export const INPAGE_ALERT_DISMISS_EVENT = 'corral:inpage-alert-dismiss'

const MAX_ITEMS = 3
const AUTO_DISMISS_MS = 15000
const AUTO_DISMISS_QUIET_MS = 8000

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

// Bottom-right (desktop/tablet) in-page alert stack fed by sw.js when the user
// has a focused Corral window ("at the computer"). On phones, sw.js continues
// to deliver OS notifications directly; any in-page card shown on narrow screens
// still avoids bottom navigation and composer inputs via safe-area offsets.
export function InPageAlerts({ userId }: { userId?: number }) {
  const [items, setItems] = useState<InPageAlertItem[]>([])
  const timers = useRef(new Map<number, ReturnType<typeof setTimeout>>())
  const seqRef = useRef(0)

  const clearTimer = useCallback((id: number) => {
    const tm = timers.current.get(id)
    if (tm !== undefined) {
      clearTimeout(tm)
      timers.current.delete(id)
    }
  }, [])

  const dismiss = useCallback(
    (id: number) => {
      clearTimer(id)
      setItems((xs) => xs.filter((x) => x.id !== id))
    },
    [clearTimer],
  )

  const armTimer = useCallback(
    (id: number, quiet: boolean) => {
      clearTimer(id)
      const ms = quiet ? AUTO_DISMISS_QUIET_MS : AUTO_DISMISS_MS
      timers.current.set(
        id,
        setTimeout(() => dismiss(id), ms),
      )
    },
    [clearTimer, dismiss],
  )

  const dismissByTag = useCallback(
    (tag: string) => {
      if (!tag) return
      setItems((xs) => {
        const drop = xs.filter((x) => x.tag === tag)
        if (!drop.length) return xs
        for (const d of drop) clearTimer(d.id)
        return xs.filter((x) => x.tag !== tag)
      })
    },
    [clearTimer],
  )

  const pushAlert = useCallback(
    (raw: InPageAlertPayload): boolean => {
      const title = (raw.title || '').trim()
      if (!title) return false
      const url = typeof raw.url === 'string' && raw.url ? raw.url : '/'
      // User is already looking at this exact agent/terminal — or at its parent
      // conversation where the waiting-subagent banner already covers it: ack
      // as handled without showing a redundant card or OS banner.
      if (isSameAlertTarget(location.href, url) || isAlertTargetSuppressed(url)) return true
      const tag = typeof raw.tag === 'string' ? raw.tag : ''
      const body = typeof raw.body === 'string' ? raw.body : ''
      const quiet = !!raw.quiet
      const id = ++seqRef.current
      setItems((xs) => {
        let next = xs
        if (tag) {
          for (const old of next) {
            if (old.tag === tag) clearTimer(old.id)
          }
          next = next.filter((x) => x.tag !== tag)
        }
        if (next.length >= MAX_ITEMS) {
          const dropped = next.slice(0, next.length - MAX_ITEMS + 1)
          for (const d of dropped) clearTimer(d.id)
          next = next.slice(next.length - MAX_ITEMS + 1)
        }
        return [...next, { id, title, body, url, tag, quiet }]
      })
      armTimer(id, quiet)
      return true
    },
    [armTimer, clearTimer],
  )

  // Clear alerts when the signed-in account changes or signs out.
  useEffect(() => {
    for (const tm of timers.current.values()) clearTimeout(tm)
    timers.current.clear()
    setItems([])
  }, [userId])

  useEffect(() => {
    if (!userId) return
    const onSwMessage = (e: MessageEvent) => {
      const d = e.data as { t?: string; alert?: InPageAlertPayload; tag?: string; deadline?: number } | null
      if (!d) return
      if (d.t === 'inpage-alert' && d.alert) {
        if (!shouldAcceptHandoff(d.deadline)) return
        const ack = pushAlert(d.alert)
        e.ports?.[0]?.postMessage(ack)
      } else if (d.t === 'inpage-alert-dismiss' && typeof d.tag === 'string') {
        dismissByTag(d.tag)
      }
    }
    const onCustomAlert = (e: Event) => {
      const detail = (e as CustomEvent<InPageAlertPayload>).detail
      if (detail) pushAlert(detail)
    }
    const onCustomDismiss = (e: Event) => {
      const tag = (e as CustomEvent<{ tag?: string }>).detail?.tag
      if (tag) dismissByTag(tag)
    }
    const offNav = onNavigate(() => {
      setItems((xs) => {
        const drop = xs.filter((x) => isSameAlertTarget(location.href, x.url) || isAlertTargetSuppressed(x.url))
        if (!drop.length) return xs
        for (const d of drop) clearTimer(d.id)
        return xs.filter((x) => !isSameAlertTarget(location.href, x.url) && !isAlertTargetSuppressed(x.url))
      })
    })
    const offSuppress = onSuppressedAlertTargetsChange(() => {
      setItems((xs) => {
        const drop = xs.filter((x) => isAlertTargetSuppressed(x.url))
        if (!drop.length) return xs
        for (const d of drop) clearTimer(d.id)
        return xs.filter((x) => !isAlertTargetSuppressed(x.url))
      })
    })
    const sw = 'serviceWorker' in navigator ? navigator.serviceWorker : null
    sw?.addEventListener('message', onSwMessage)
    window.addEventListener(INPAGE_ALERT_EVENT, onCustomAlert)
    window.addEventListener(INPAGE_ALERT_DISMISS_EVENT, onCustomDismiss)
    return () => {
      sw?.removeEventListener('message', onSwMessage)
      window.removeEventListener(INPAGE_ALERT_EVENT, onCustomAlert)
      window.removeEventListener(INPAGE_ALERT_DISMISS_EVENT, onCustomDismiss)
      offNav()
      offSuppress()
    }
  }, [userId, pushAlert, dismissByTag, clearTimer])

  useEffect(() => {
    return () => {
      for (const tm of timers.current.values()) clearTimeout(tm)
      timers.current.clear()
    }
  }, [])

  useLayoutEffect(() => {
    if (items.length > 0) updateComposerTop()
  }, [items.length])

  if (!items.length) return null

  return (
    <div className="inpage-alerts" role="region" aria-label={t('push.inpageRegion')} aria-live="polite">
      {items.map((item) => {
        const lines = item.body ? item.body.split('\n') : []
        const line1 = lines[0] ?? ''
        const line2 = lines.slice(1).join(' · ')
        return (
          <div
            key={item.id}
            className="inpage-alert"
            role="status"
            onMouseEnter={() => clearTimer(item.id)}
            onMouseLeave={() => armTimer(item.id, item.quiet)}
            onFocus={() => clearTimer(item.id)}
            onBlur={() => armTimer(item.id, item.quiet)}
          >
            <span className="inpage-alert-icon" aria-hidden="true">
              <Bell size={16} strokeWidth={1.9} />
            </span>
            <div className="inpage-alert-text">
              <strong className="inpage-alert-title">{item.title}</strong>
              {line1 && <span className="inpage-alert-body">{line1}</span>}
              {line2 && <span className="inpage-alert-ctx">{line2}</span>}
            </div>
            <div className="inpage-alert-acts">
              <button
                type="button"
                className="inpage-alert-open"
                onClick={() => {
                  dismiss(item.id)
                  openAlertDestination(item.url)
                }}
              >
                {t('push.inpageOpen')}
              </button>
              <button
                type="button"
                className="inpage-alert-close"
                onClick={() => dismiss(item.id)}
                aria-label={t('common.close')}
                title={t('common.close')}
              >
                <X size={14} />
              </button>
            </div>
          </div>
        )
      })}
    </div>
  )
}
