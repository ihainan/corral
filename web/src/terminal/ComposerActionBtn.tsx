import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { SEND_TIP_LONG_PRESS_MS } from './composerSendTip'

// Composer action button with an instant custom tooltip (never uses the OS
// native title delay):
// - Pointer hover (mouse/trackpad) and keyboard focus reveal the tip immediately.
// - On touch/pen (e.g. phone or portrait tablet compact icon button), holding
//   for SEND_TIP_LONG_PRESS_MS opens the tip without firing the send action,
//   keeping it visible until the user taps outside or taps the button again.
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
  const wrapRef = useRef<HTMLSpanElement>(null)
  const timerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const startPos = useRef<{ x: number; y: number } | null>(null)
  const suppressClick = useRef(false)

  const clearLongPress = () => {
    if (timerRef.current !== undefined) {
      clearTimeout(timerRef.current)
      timerRef.current = undefined
    }
    startPos.current = null
  }

  useEffect(() => clearLongPress, [])

  useEffect(() => {
    if (openMode !== 'touch') return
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
          suppressClick.current = false
          clearLongPress()
          startPos.current = { x: e.clientX, y: e.clientY }
          timerRef.current = setTimeout(() => {
            timerRef.current = undefined
            suppressClick.current = true
            setOpenMode('touch')
          }, SEND_TIP_LONG_PRESS_MS)
        }}
        onPointerMove={(e) => {
          if (!startPos.current || timerRef.current === undefined) return
          if (Math.hypot(e.clientX - startPos.current.x, e.clientY - startPos.current.y) > 10) {
            clearLongPress()
          }
        }}
        onPointerUp={clearLongPress}
        onPointerCancel={clearLongPress}
        onContextMenu={(e) => {
          // Keep touch long-press clean instead of triggering browser context menu.
          if (openMode === 'touch' || timerRef.current !== undefined) e.preventDefault()
        }}
        onClick={(e) => {
          if (suppressClick.current) {
            suppressClick.current = false
            e.preventDefault()
            e.stopPropagation()
            return
          }
          setOpenMode('')
          onClick()
        }}
      >
        {children}
      </button>
      {shown && (
        <span id={tipId} role="tooltip" className={'composer-tip' + (openMode === 'touch' ? ' is-touch' : '')}>
          {tip}
        </span>
      )}
    </span>
  )
}
