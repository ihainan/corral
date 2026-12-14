import { useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import {
  computeComposerTipBottomPx,
  createTouchPressState,
  SEND_TIP_AUTO_DISMISS_MS,
  SEND_TIP_LONG_PRESS_MS,
  touchPressCancel,
  touchPressConsumeClick,
  touchPressDown,
  touchPressExpireSuppress,
  touchPressLongFire,
  touchPressMove,
  touchPressUp,
  type TouchPressState,
} from './composerSendTip'

// Composer action button with an instant custom tooltip (never uses the OS
// native title delay):
// - Pointer hover (mouse/trackpad) and keyboard focus reveal the tip immediately.
// - On touch/pen (e.g. phone or portrait tablet compact icon button), holding
//   for SEND_TIP_LONG_PRESS_MS opens the tip above the composer box (never
//   covering draft text) without firing send, and auto-dismisses 2s after release.
// - Drifting beyond the threshold or cancelling a touch press also suppresses
//   the trailing click so an aborted hold never sends by mistake.
export function ComposerActionBtn({
  className,
  ariaLabel,
  tip,
  disabled,
  onClick,
  children,
}: {
  className: string
  ariaLabel: string
  tip: string
  disabled?: boolean
  onClick: () => void
  children: ReactNode
}) {
  const tipId = useId()
  const [openMode, setOpenMode] = useState<'' | 'hover' | 'focus' | 'touch'>('')
  const [tipBottom, setTipBottom] = useState<number | null>(null)
  const wrapRef = useRef<HTMLSpanElement>(null)
  const pressRef = useRef<TouchPressState>(createTouchPressState())
  const longTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const dismissTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const suppressTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  const clearLongTimer = () => {
    if (longTimerRef.current !== undefined) {
      clearTimeout(longTimerRef.current)
      longTimerRef.current = undefined
    }
  }

  const clearDismissTimer = () => {
    if (dismissTimerRef.current !== undefined) {
      clearTimeout(dismissTimerRef.current)
      dismissTimerRef.current = undefined
    }
  }

  const clearSuppressTimer = () => {
    if (suppressTimerRef.current !== undefined) {
      clearTimeout(suppressTimerRef.current)
      suppressTimerRef.current = undefined
    }
  }

  const scheduleSuppressReset = () => {
    clearSuppressTimer()
    suppressTimerRef.current = setTimeout(() => {
      suppressTimerRef.current = undefined
      pressRef.current = touchPressExpireSuppress(pressRef.current)
    }, 450)
  }

  const scheduleAutoDismiss = () => {
    clearDismissTimer()
    dismissTimerRef.current = setTimeout(() => {
      dismissTimerRef.current = undefined
      setOpenMode((cur) => (cur === 'touch' ? '' : cur))
    }, SEND_TIP_AUTO_DISMISS_MS)
  }

  useEffect(() => {
    const wrap = wrapRef.current
    return () => {
      clearLongTimer()
      clearDismissTimer()
      clearSuppressTimer()
      // If this button unmounts (e.g. Queue disappears after sending) while focused,
      // move focus back to the composer input rather than letting it drop to body.
      if (wrap && typeof document !== 'undefined' && document.activeElement && wrap.contains(document.activeElement)) {
        const box = wrap.closest('.composer-box')
        const input = box?.querySelector<HTMLElement>('.composer-input')
        if (input && !input.hasAttribute('disabled')) {
          input.focus()
        } else {
          const stopBtn = box?.querySelector<HTMLElement>('.composer-send.is-stop')
          if (stopBtn && !stopBtn.hasAttribute('disabled')) stopBtn.focus()
        }
      }
    }
  }, [])

  useEffect(() => {
    if (openMode !== 'touch') {
      clearDismissTimer()
      return
    }
    const onDown = (e: PointerEvent) => {
      if (wrapRef.current?.contains(e.target as Node)) return
      setOpenMode('')
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpenMode('')
    }
    document.addEventListener('pointerdown', onDown, true)
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('pointerdown', onDown, true)
      document.removeEventListener('keydown', onKey, true)
    }
  }, [openMode])

  const shown = openMode !== '' && !!tip

  useLayoutEffect(() => {
    if (!shown || !openMode) {
      setTipBottom(null)
      return
    }
    const wrap = wrapRef.current
    if (!wrap) return
    const update = () => {
      const box = wrap.closest('.composer-box')
      const wrapRect = wrap.getBoundingClientRect()
      const boxRect = box ? box.getBoundingClientRect() : null
      setTipBottom(computeComposerTipBottomPx(wrapRect, boxRect, openMode))
    }
    update()
    const box = wrap.closest('.composer-box')
    if (!box || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(update)
    ro.observe(box)
    return () => ro.disconnect()
  }, [shown, openMode])

  const tipStyle: CSSProperties | undefined = tipBottom !== null ? { bottom: tipBottom } : undefined

  return (
    <span
      className="composer-tip-wrap"
      ref={wrapRef}
      onPointerEnter={(e) => {
        if (e.pointerType === 'touch') return
        setOpenMode('hover')
      }}
      onPointerLeave={(e) => {
        if (e.pointerType === 'touch') return
        setOpenMode((cur) => (cur === 'hover' ? '' : cur))
      }}
    >
      <button
        type="button"
        className={className}
        disabled={disabled}
        aria-label={ariaLabel}
        aria-describedby={shown ? tipId : undefined}
        onFocus={(e) => {
          if (e.currentTarget.matches(':focus-visible')) setOpenMode('focus')
        }}
        onBlur={() => setOpenMode((cur) => (cur === 'focus' ? '' : cur))}
        onPointerDown={(e) => {
          if (e.pointerType !== 'touch' && e.pointerType !== 'pen') return
          clearLongTimer()
          clearDismissTimer()
          clearSuppressTimer()
          pressRef.current = touchPressDown(e.clientX, e.clientY)
          longTimerRef.current = setTimeout(() => {
            longTimerRef.current = undefined
            const res = touchPressLongFire(pressRef.current)
            pressRef.current = res.state
            if (res.opened) setOpenMode('touch')
          }, SEND_TIP_LONG_PRESS_MS)
        }}
        onPointerMove={(e) => {
          if (e.pointerType !== 'touch' && e.pointerType !== 'pen') return
          const res = touchPressMove(pressRef.current, e.clientX, e.clientY)
          pressRef.current = res.state
          if (res.cancelledTimer) clearLongTimer()
        }}
        onPointerUp={(e) => {
          if (e.pointerType !== 'touch' && e.pointerType !== 'pen') return
          clearLongTimer()
          const res = touchPressUp(pressRef.current)
          pressRef.current = res.state
          if (res.startAutoDismiss) scheduleAutoDismiss()
          if (res.scheduleSuppressReset) scheduleSuppressReset()
        }}
        onPointerCancel={(e) => {
          if (e.pointerType !== 'touch' && e.pointerType !== 'pen') return
          clearLongTimer()
          const res = touchPressCancel(pressRef.current)
          pressRef.current = res.state
          if (res.startAutoDismiss || openMode === 'touch') scheduleAutoDismiss()
          scheduleSuppressReset()
        }}
        onContextMenu={(e) => {
          // Keep touch long-press clean instead of triggering browser context menu.
          if (openMode === 'touch' || longTimerRef.current !== undefined || pressRef.current.active) e.preventDefault()
        }}
        onClick={(e) => {
          const res = touchPressConsumeClick(pressRef.current)
          pressRef.current = res.state
          clearSuppressTimer()
          if (!res.allow) {
            e.preventDefault()
            e.stopPropagation()
            return
          }
          clearDismissTimer()
          setOpenMode('')
          onClick()
        }}
      >
        {children}
      </button>
      {shown && (
        <span id={tipId} role="tooltip" className={'composer-tip' + (openMode === 'touch' ? ' is-touch' : '')} style={tipStyle}>
          {tip}
        </span>
      )}
    </span>
  )
}
