import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import { isCoarse, MenuLayer, type MenuItem } from '../components/ui'
import {
  computeComposerTipBottomPx,
  createTouchPressState,
  SEND_TIP_LONG_PRESS_MS,
  shouldIgnoreComposerClick,
  touchPressCancel,
  touchPressConsumeClick,
  touchPressDown,
  touchPressExpireSuppress,
  touchPressLongFire,
  touchPressMove,
  touchPressUp,
  type TouchPressState,
} from './composerSendTip'

// Single primary composer action button (Send / Queue / Steer / Stop):
// - Pointer hover (mouse/trackpad) and keyboard focus reveal an instant custom tooltip
//   (never uses the OS native title delay).
// - When secondary actions (`menuItems`) are provided (working with draft/upload),
//   desktop right-click, touch long-press (SEND_TIP_LONG_PRESS_MS), and keyboard
//   ContextMenu / Shift+F10 open the shared `MenuLayer` (popover on desktop, bottom
//   sheet on coarse touch). Touch long-press never opens a tooltip bubble and swallows
//   the trailing click on release; finger drift beyond SEND_TIP_MOVE_PX cancels it.
// - After `guardMode` switches between `'send'` and `'stop'` within the same conversation
//   (`guardScope`), pointer clicks are ignored for COMPOSER_MODE_SWITCH_GUARD_MS (250ms)
//   to prevent accidental clicks on the newly swapped button; keyboard activation is unaffected.
export function ComposerActionBtn({
  className,
  ariaLabel,
  tip,
  disabled,
  guardMode,
  guardScope,
  menuLabel,
  menuItems,
  onClick,
  children,
}: {
  className: string
  ariaLabel: string
  tip: string
  disabled?: boolean
  guardMode: 'send' | 'stop'
  guardScope?: string
  menuLabel?: string
  menuItems?: (MenuItem | null)[]
  onClick: () => void
  children: ReactNode
}) {
  const tipId = useId()
  const [openMode, setOpenMode] = useState<'' | 'hover' | 'focus'>('')
  const [tipBottom, setTipBottom] = useState<number | null>(null)
  const [menu, setMenu] = useState<{ anchor: DOMRect; sheet: boolean } | null>(null)
  const wrapRef = useRef<HTMLSpanElement>(null)
  const btnRef = useRef<HTMLButtonElement>(null)
  const pressRef = useRef<TouchPressState>(createTouchPressState())
  const longTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const suppressTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const releaseSwallowCleanupRef = useRef<(() => void) | null>(null)
  const pointerTriggeredRef = useRef(false)
  const keyOpenedAtRef = useRef(0)
  const prevGuardRef = useRef<{ mode: 'send' | 'stop'; scope?: string }>({ mode: guardMode, scope: guardScope })
  const switchedAtRef = useRef(0)

  const items = (menuItems ?? []).filter(Boolean) as MenuItem[]
  const hasMenu = items.length > 0 && !disabled

  const clearLongTimer = () => {
    if (longTimerRef.current !== undefined) {
      clearTimeout(longTimerRef.current)
      longTimerRef.current = undefined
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

  const clearReleaseSwallow = () => {
    releaseSwallowCleanupRef.current?.()
    releaseSwallowCleanupRef.current = null
  }

  // Swallow the single trailing synthetic click synthesized when a user lifts their
  // finger after a touch long-press opened the bottom-sheet/popover menu (which may
  // render its Cancel button or a menu item directly under the still-held finger).
  // Disarms immediately on that swallowed click, on the next pointerdown (a real new
  // tap on a menu item), or 350ms after pointerup/pointercancel.
  const armLongPressReleaseSwallow = () => {
    clearReleaseSwallow()
    let releaseTimer: ReturnType<typeof setTimeout> | undefined
    const cleanup = () => {
      if (releaseTimer !== undefined) {
        clearTimeout(releaseTimer)
        releaseTimer = undefined
      }
      document.removeEventListener('click', onClick, true)
      window.removeEventListener('pointerup', onUp, true)
      window.removeEventListener('pointercancel', onUp, true)
      window.removeEventListener('pointerdown', onNewDown, true)
      if (releaseSwallowCleanupRef.current === cleanup) releaseSwallowCleanupRef.current = null
    }
    const onClick = (ev: MouseEvent) => {
      ev.preventDefault()
      ev.stopPropagation()
      cleanup()
    }
    const onUp = () => {
      if (releaseTimer !== undefined) clearTimeout(releaseTimer)
      releaseTimer = setTimeout(cleanup, 350)
    }
    const onNewDown = () => {
      cleanup()
    }
    document.addEventListener('click', onClick, true)
    window.addEventListener('pointerup', onUp, true)
    window.addEventListener('pointercancel', onUp, true)
    window.addEventListener('pointerdown', onNewDown, true)
    releaseSwallowCleanupRef.current = cleanup
  }

  const closeMenu = useCallback(() => setMenu(null), [])
  const triggerOf = useCallback(() => btnRef.current, [])

  const openMenu = useCallback(() => {
    const btn = btnRef.current
    if (!btn || !hasMenu) return
    setOpenMode('')
    setMenu({
      anchor: btn.getBoundingClientRect(),
      sheet: isCoarse(),
    })
  }, [hasMenu])

  useLayoutEffect(() => {
    const prev = prevGuardRef.current
    if (prev.scope !== guardScope) {
      prevGuardRef.current = { mode: guardMode, scope: guardScope }
      switchedAtRef.current = 0
      return
    }
    if (prev.mode !== guardMode) {
      prevGuardRef.current = { mode: guardMode, scope: guardScope }
      switchedAtRef.current = Date.now()
    }
  }, [guardMode, guardScope])

  useEffect(() => {
    if (menu && !hasMenu) setMenu(null)
  }, [menu, hasMenu])

  useEffect(() => {
    const wrap = wrapRef.current
    return () => {
      clearLongTimer()
      clearSuppressTimer()
      clearReleaseSwallow()
      // If this button unmounts (e.g. composer hidden by an ask card) while focused,
      // move focus back to the composer input rather than letting it drop to body.
      if (wrap && typeof document !== 'undefined' && document.activeElement && wrap.contains(document.activeElement)) {
        const box = wrap.closest('.composer-box')
        const input = box?.querySelector<HTMLElement>('.composer-input')
        if (input && !input.hasAttribute('disabled')) {
          input.focus()
        }
      }
    }
  }, [])

  const shown = !menu && openMode !== '' && !!tip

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
        ref={btnRef}
        type="button"
        className={className}
        disabled={disabled}
        aria-label={ariaLabel}
        aria-describedby={shown ? tipId : undefined}
        aria-haspopup={hasMenu ? 'menu' : undefined}
        aria-expanded={hasMenu ? !!menu : undefined}
        onFocus={(e) => {
          if (e.currentTarget.matches(':focus-visible')) setOpenMode('focus')
        }}
        onBlur={() => setOpenMode((cur) => (cur === 'focus' ? '' : cur))}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            pointerTriggeredRef.current = false
          }
          if (hasMenu && (e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey))) {
            e.preventDefault()
            e.stopPropagation()
            keyOpenedAtRef.current = Date.now()
            openMenu()
          }
        }}
        onPointerDown={(e) => {
          if (e.pointerType !== 'touch' && e.pointerType !== 'pen') {
            if (e.button === 0) pointerTriggeredRef.current = true
            return
          }
          pointerTriggeredRef.current = true
          clearLongTimer()
          clearSuppressTimer()
          pressRef.current = touchPressDown(e.clientX, e.clientY)
          if (hasMenu) {
            longTimerRef.current = setTimeout(() => {
              longTimerRef.current = undefined
              const res = touchPressLongFire(pressRef.current)
              pressRef.current = res.state
              if (res.opened) {
                armLongPressReleaseSwallow()
                openMenu()
              }
            }, SEND_TIP_LONG_PRESS_MS)
          }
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
          if (res.scheduleSuppressReset) scheduleSuppressReset()
        }}
        onPointerCancel={(e) => {
          if (e.pointerType !== 'touch' && e.pointerType !== 'pen') return
          clearLongTimer()
          const res = touchPressCancel(pressRef.current)
          pressRef.current = res.state
          pointerTriggeredRef.current = false
          scheduleSuppressReset()
        }}
        onContextMenu={(e) => {
          if (hasMenu || longTimerRef.current !== undefined || pressRef.current.active || pressRef.current.longPressed) {
            e.preventDefault()
          }
          if (!hasMenu) return
          if (Date.now() - keyOpenedAtRef.current < 400) return
          if (pressRef.current.active || pressRef.current.longPressed) return
          // Anchor to the button rect so the popover opens cleanly above the button
          // (right-aligned) without covering the primary Queue/Steer label.
          openMenu()
        }}
        onClick={(e) => {
          if (menu) {
            setMenu(null)
            pointerTriggeredRef.current = false
            e.preventDefault()
            e.stopPropagation()
            return
          }
          const res = touchPressConsumeClick(pressRef.current)
          pressRef.current = res.state
          clearSuppressTimer()
          if (!res.allow) {
            pointerTriggeredRef.current = false
            e.preventDefault()
            e.stopPropagation()
            return
          }
          const isPointer = e.detail > 0 || pointerTriggeredRef.current
          pointerTriggeredRef.current = false
          if (shouldIgnoreComposerClick({ isPointer, switchedAt: switchedAtRef.current, now: Date.now() })) {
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
        <span id={tipId} role="tooltip" className="composer-tip" style={tipStyle}>
          {tip}
        </span>
      )}
      {menu && hasMenu && (
        <MenuLayer
          label={menuLabel ?? ariaLabel}
          heading={menuLabel ?? ariaLabel}
          anchor={menu.anchor}
          at="below"
          sheet={menu.sheet}
          trigger={triggerOf}
          items={items}
          onClose={closeMenu}
        />
      )}
    </span>
  )
}
