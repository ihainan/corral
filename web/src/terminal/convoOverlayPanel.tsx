import { useCallback, useEffect, useId, useRef, type MutableRefObject, type ReactNode } from 'react'
import { X } from 'lucide-react'
import { isHiddenInClosedDetails, useMedia } from '../components/ui'
import { t } from '../i18n'

const FOCUSABLE =
  'button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), a[href], details > summary:first-of-type:not([tabindex="-1"]), [tabindex]:not([tabindex="-1"])'

function isShown(el: Element): boolean {
  if (isHiddenInClosedDetails(el)) return false
  const r = el.getBoundingClientRect()
  return r.width > 0 && r.height > 0
}

function hasOtherHigherModal(own: HTMLElement | null): boolean {
  for (const el of document.querySelectorAll('[role="menu"], [aria-modal="true"]')) {
    if (el === own || (own && own.contains(el))) continue
    if (isShown(el)) return true
  }
  return false
}

// Shared anchored overlay (tablet/desktop) + bottom sheet (phone) surface for
// conversation header panels (My messages, Search the conversation).
export function ConvoOverlayPanel({
  title,
  ariaLabel,
  className,
  panelRef,
  initialFocusRef,
  returnFocus,
  onClose,
  children,
}: {
  title: string
  ariaLabel?: string
  className?: string
  panelRef?: MutableRefObject<HTMLDivElement | null>
  initialFocusRef?: MutableRefObject<HTMLElement | null>
  returnFocus?: () => HTMLElement | null
  onClose: () => void
  children: ReactNode
}) {
  const titleId = useId()
  const isSheet = useMedia('(max-width: 640px)')
  const boxRef = useRef<HTMLDivElement | null>(null)
  const scrimRef = useRef<HTMLDivElement | null>(null)
  const closeRef = useRef(onClose)
  closeRef.current = onClose
  const returnFocusRef = useRef(returnFocus)
  returnFocusRef.current = returnFocus
  const closedByOutsideRef = useRef(false)

  const setRef = useCallback(
    (el: HTMLDivElement | null) => {
      boxRef.current = el
      if (panelRef) panelRef.current = el
    },
    [panelRef],
  )

  useEffect(() => {
    const rawPrev = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const savedPrev =
      rawPrev &&
      rawPrev !== document.body &&
      rawPrev !== document.documentElement &&
      rawPrev.isConnected &&
      !rawPrev.closest('[role="menu"]')
        ? rawPrev
        : null
    const fallbackTarget = returnFocusRef.current?.() ?? null

    const focusInside = () => {
      const box = boxRef.current
      if (!box) return
      const target = initialFocusRef?.current ?? box.querySelector<HTMLElement>(FOCUSABLE) ?? box
      target.focus({ preventScroll: true })
    }
    focusInside()
    const raf = requestAnimationFrame(() => {
      const box = boxRef.current
      if (box && !box.contains(document.activeElement)) focusInside()
    })

    const onPointerDown = (e: PointerEvent) => {
      const n = e.target as Node | null
      if (!n) return
      if (boxRef.current?.contains(n)) return
      if (scrimRef.current?.contains(n)) return
      if (hasOtherHigherModal(boxRef.current)) return
      closedByOutsideRef.current = true
      closeRef.current()
    }

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.isComposing || e.keyCode === 229) return
      const box = boxRef.current
      if (!box) return
      if (hasOtherHigherModal(box)) return
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        closedByOutsideRef.current = false
        closeRef.current()
        return
      }
      if (e.key === 'Tab') {
        const items = [...box.querySelectorAll<HTMLElement>(FOCUSABLE)].filter((el) => isShown(el))
        if (items.length === 0) {
          e.preventDefault()
          box.focus({ preventScroll: true })
          return
        }
        const cur = document.activeElement as HTMLElement | null
        const idx = cur ? items.indexOf(cur) : -1
        const next = e.shiftKey
          ? idx <= 0
            ? items.length - 1
            : idx - 1
          : idx < 0 || idx === items.length - 1
            ? 0
            : idx + 1
        e.preventDefault()
        items[next].focus()
      }
    }

    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('keydown', onKeyDown, true)
    return () => {
      cancelAnimationFrame(raf)
      document.removeEventListener('pointerdown', onPointerDown, true)
      document.removeEventListener('keydown', onKeyDown, true)
      const active = document.activeElement
      const shouldRestore =
        !closedByOutsideRef.current || !active || active === document.body || !active.isConnected
      if (shouldRestore) {
        const back =
          (savedPrev && savedPrev.isConnected ? savedPrev : null) ??
          (returnFocusRef.current?.() ?? (fallbackTarget?.isConnected ? fallbackTarget : null))
        back?.focus({ preventScroll: true })
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  return (
    <>
      <div
        ref={scrimRef}
        className="convo-overlay-back"
        aria-hidden="true"
        onClick={(e) => {
          e.preventDefault()
          e.stopPropagation()
          closedByOutsideRef.current = false
          closeRef.current()
        }}
      />
      <div
        ref={setRef}
        className={'convo-overlay-panel' + (className ? ' ' + className : '')}
        data-placement={isSheet ? 'bottom' : 'top'}
        role="dialog"
        aria-modal="true"
        aria-labelledby={ariaLabel ? undefined : titleId}
        aria-label={ariaLabel}
        tabIndex={-1}
      >
        <div className="convo-overlay-head">
          <h2 id={titleId} className="convo-overlay-title">
            {title}
          </h2>
          <button
            type="button"
            className="icon-btn convo-overlay-close"
            onClick={() => {
              closedByOutsideRef.current = false
              closeRef.current()
            }}
            aria-label={t('common.close')}
            title={t('common.close') + ' (Esc)'}
          >
            <X size={16} aria-hidden="true" />
          </button>
        </div>
        {children}
      </div>
    </>
  )
}
