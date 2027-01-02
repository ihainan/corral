import { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type MouseEvent as ReactMouseEvent, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronLeft, ChevronRight, CircleAlert, CircleCheck, Copy, Info, X } from 'lucide-react'
import { errorText } from '../api'
import { subscribeLang, t } from '../i18n'
import { isPlainPrimaryClick } from '../linkPolicy'
import { refreshChromeColor } from '../prefs'
import { AppLink } from './AppLink'
import { placePopoverLeft, shouldCloseOnScroll, type PopoverSide } from './popoverScroll'

export const isCoarse = () =>
  typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches

const SHEET_QUERY = '(max-width: 520px)'

const isNarrowSheet = () =>
  typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia(SHEET_QUERY).matches

export const isCoarseSheet = () => isCoarse() && isNarrowSheet()

// Whether a media query matches, kept up to date (a window resized, a tablet turned).
export function useMedia(query: string): boolean {
  const [on, setOn] = useState(
    () => typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia(query).matches,
  )
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const m = window.matchMedia(query)
    const f = () => setOn(m.matches)
    f()
    m.addEventListener('change', f)
    return () => m.removeEventListener('change', f)
  }, [query])
  return on
}

// Whether the latest interaction was a key press (a hardware keyboard) rather
// than a tap or click.
let lastWasKey = false
if (typeof document !== 'undefined') {
  document.addEventListener('keydown', () => (lastWasKey = true), true)
  document.addEventListener('pointerdown', () => (lastWasKey = false), true)
}
// Whether the latest input was a key rather than a press (a hardware keyboard in use).
export const keysInUse = () => lastWasKey
const isTextEntry = (el: Element | null) => !!el && (el.tagName === 'TEXTAREA' || el.tagName === 'INPUT' || (el as HTMLElement).isContentEditable)

// A layer opened by a tap on a touch screen puts the on-screen keyboard
// away, and closing it does not bring the keyboard back: focus returns to a
// text field only when keys are in use. leaveField runs on open, restoreFocus
// on close.
export function leaveField() {
  const a = document.activeElement
  if (isCoarse() && !lastWasKey && isTextEntry(a)) (a as HTMLElement).blur()
}
export function isHiddenInClosedDetails(el: Element): boolean {
  let cur: Element | null = el
  while (cur) {
    const parent: Element | null = cur.parentElement
    if (!parent) break
    if (parent.tagName?.toUpperCase() === 'DETAILS' && !parent.hasAttribute('open')) {
      const firstSummary = Array.from(parent.children ?? []).find(
        (c) => c.tagName?.toUpperCase() === 'SUMMARY',
      )
      if (cur !== firstSummary) return true
    }
    cur = parent
  }
  return false
}

function isFocusableVisible(el: HTMLElement | null): el is HTMLElement {
  if (!el || !el.isConnected) return false
  if ((el as HTMLButtonElement).disabled) return false
  if (typeof el.closest === 'function' && el.closest('[inert], .inactive, [hidden]')) return false
  if (isHiddenInClosedDetails(el)) return false
  const boxEl = el.classList?.contains('xterm-helper-textarea') ? el.closest<HTMLElement>('.xterm') : el
  if (!boxEl || !boxEl.isConnected) return false
  if (typeof getComputedStyle === 'function') {
    const cs = getComputedStyle(boxEl)
    if (cs.display === 'none' || cs.visibility === 'hidden') return false
  }
  if (typeof boxEl.getBoundingClientRect === 'function') {
    const r = boxEl.getBoundingClientRect()
    if (r.width <= 0 || r.height <= 0) return false
  }
  return true
}

function isSupersededByOtherFocusedSplitGroup(el: HTMLElement | null): boolean {
  if (!el || typeof el.closest !== 'function') return false
  const splitOwner = el.closest<HTMLElement>('.agent-pane-view, .agent-group-bar, .agent-group-slot')
  if (!splitOwner || splitOwner.classList.contains('is-focused')) return false
  const termRoot = splitOwner.closest<HTMLElement>('.term-root:not(.inactive)')
  if (!termRoot) return false
  const focused =
    termRoot.querySelectorAll?.<HTMLElement>(
      '.agent-pane-view.is-focused, .agent-group-bar.is-focused, .agent-group-slot.is-focused',
    ) ?? []
  for (const node of focused) {
    if (isFocusableVisible(node)) return true
  }
  return false
}

export function restoreFocus(
  prev: HTMLElement | null,
  root: HTMLElement | null,
  fallback?: () => HTMLElement | null,
) {
  // Give focus back only if it was ours to give: a layer that closes
  // underneath another must not pull focus out of the one on top.
  const a = document.activeElement
  if (a && a !== document.body && a !== document.documentElement && !root?.contains(a)) return
  if (isCoarse() && !lastWasKey && isTextEntry(prev)) {
    if (a && a !== document.body) (a as HTMLElement).blur()
    return
  }
  const tryFocus = (el: HTMLElement | null): boolean => {
    if (!isFocusableVisible(el)) return false
    if (root && root.contains(el)) return false
    if (el.classList?.contains('xterm-helper-textarea')) {
      el.focus?.({ preventScroll: true })
    } else {
      el.focus?.()
    }
    return document.activeElement === el
  }
  if (!isSupersededByOtherFocusedSplitGroup(prev) && tryFocus(prev)) return
  const fb = fallback?.() ?? null
  if (tryFocus(fb)) return
  const main =
    (document.getElementById?.('main-content') as HTMLElement | null) ??
    (document.querySelector?.('main') as HTMLElement | null)
  if (
    main &&
    main.isConnected &&
    (!root || !root.contains(main)) &&
    !(typeof main.closest === 'function' && main.closest('[inert], .inactive, [hidden]'))
  ) {
    if (!main.hasAttribute('tabindex')) main.setAttribute('tabindex', '-1')
    main.focus?.()
    if (document.activeElement === main) return
  }
  // Full-screen workspace fallback (e.g. active terminal /t/:id or chat on phone
  // when the sidebar/rail opener disappeared and there is no <main> / .tabbar).
  const termRoots = document.querySelectorAll?.<HTMLElement>('.term-root:not(.inactive)') ?? []
  for (const termRoot of termRoots) {
    if (!isFocusableVisible(termRoot) || (root && root.contains(termRoot))) continue
    // In split view, visible <Activity> panes preserve committed DOM order to
    // avoid insertBefore scroll resets, so DOM order may put the unfocused pane
    // before the focused pane. Always scope restoration to the focused split
    // group first so closing a modal/palette never hijacks focus into the other pane.
    const focusedPane = termRoot.querySelector<HTMLElement>('.agent-pane-view.is-focused')
    const focusedBar = termRoot.querySelector<HTMLElement>('.agent-group-bar.is-focused')
    const focusedSlot = termRoot.querySelector<HTMLElement>('.agent-group-slot.is-focused')
    const focusedPaneVis = focusedPane && isFocusableVisible(focusedPane)
    const focusedBarVis = focusedBar && isFocusableVisible(focusedBar)
    const focusedSlotVis = focusedSlot && isFocusableVisible(focusedSlot)
    if (focusedPaneVis || focusedBarVis || focusedSlotVis) {
      if (focusedPaneVis && (!isCoarse() || lastWasKey)) {
        if (tryFocus(focusedPane.querySelector<HTMLElement>('.convo-dock .composer-input'))) return
        if (tryFocus(focusedPane.querySelector<HTMLElement>('.xterm-helper-textarea'))) return
      }
      if (focusedBarVis) {
        if (
          tryFocus(
            focusedBar.querySelector<HTMLElement>(
              '[role="tab"][aria-selected="true"], .term-tab-main[aria-current="page"], button.term-tab[aria-current="page"]',
            ),
          )
        ) {
          return
        }
        const barControls = focusedBar.querySelectorAll<HTMLElement>('button:not([disabled]), a[href]')
        for (const ctrl of barControls) {
          if (tryFocus(ctrl)) return
        }
      }
      if (focusedPaneVis) {
        const paneControls = focusedPane.querySelectorAll<HTMLElement>('button:not([disabled]), a[href]')
        for (const ctrl of paneControls) {
          if (tryFocus(ctrl)) return
        }
      }
      if (focusedSlotVis) {
        const slotControls = focusedSlot.querySelectorAll<HTMLElement>('button:not([disabled]), a[href]')
        for (const ctrl of slotControls) {
          if (tryFocus(ctrl)) return
        }
      }
    }
    if (!isCoarse() || lastWasKey) {
      if (tryFocus(termRoot.querySelector<HTMLElement>('.convo-dock .composer-input'))) return
      if (tryFocus(termRoot.querySelector<HTMLElement>('.xterm-helper-textarea'))) return
    }
    const controls = termRoot.querySelectorAll<HTMLElement>(
      '.term-bar button:not([disabled]), .term-bar a[href], .term-ended button:not([disabled])',
    )
    for (const ctrl of controls) {
      if (tryFocus(ctrl)) return
    }
    if (!termRoot.hasAttribute('tabindex')) termRoot.setAttribute('tabindex', '-1')
    termRoot.focus?.({ preventScroll: true })
    if (document.activeElement === termRoot) return
  }
}

// Open layers, innermost last. Only the top one reacts to Tab and Escape, so a
// dialog opened over a sheet does not fight it for focus.
const layers: object[] = []
export function useLayer() {
  const id = useRef({}).current
  useEffect(() => {
    layers.push(id)
    return () => {
      const i = layers.lastIndexOf(id)
      if (i >= 0) layers.splice(i, 1)
    }
  }, [id])
  return useCallback(() => layers[layers.length - 1] === id, [id])
}

// Focus handling for modal layers: focus moves in on open, Tab stays inside,
// Escape closes, and focus returns to where it was afterwards.
// pinFocus: optional selector for a single control that Tab/Shift+Tab must
// keep focus pinned to (e.g. command palette's combobox, where list items are
// navigated with Arrow keys instead of Tab).
// initialFocus: optional selector for the control to focus on open WITHOUT
// pinning Tab/Shift+Tab (so keyboard users can still Tab to footer actions).
export const FOCUSABLE_SELECTOR =
  'a[href]:not([tabindex="-1"]), button:not([disabled]):not([tabindex="-1"]), input:not([disabled]):not([tabindex="-1"]), select:not([disabled]):not([tabindex="-1"]), textarea:not([disabled]):not([tabindex="-1"]), details > summary:first-of-type:not([tabindex="-1"]), [tabindex]:not([tabindex="-1"])'

export function useFocusTrap<T extends HTMLElement>(
  onClose: () => void,
  pinFocus?: string,
  returnFocus?: () => HTMLElement | null,
  fallbackFocus?: () => HTMLElement | null,
  initialFocus?: string,
) {
  const ref = useRef<T>(null)
  const closeRef = useRef(onClose)
  closeRef.current = onClose
  const pinRef = useRef(pinFocus)
  pinRef.current = pinFocus
  const initialRef = useRef(initialFocus)
  initialRef.current = initialFocus
  const returnFocusRef = useRef(returnFocus)
  returnFocusRef.current = returnFocus
  const fallbackFocusRef = useRef(fallbackFocus)
  fallbackFocusRef.current = fallbackFocus
  const isTop = useLayer()
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    const root = ref.current
    leaveField()
    const focusables = () =>
      [
        ...(root?.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR) ?? []),
      ].filter((el) => !isHiddenInClosedDetails(el) && (el.offsetParent !== null || el === document.activeElement))
    // Fields marked data-touch-nofocus (or dialogs marked with it on their root)
    // skip auto-focusing text inputs on touch screens, where focusing them would
    // pop the soft keyboard over the content.
    const skip = isCoarse() ? ':not([data-touch-nofocus])' : ''
    const skipInputs = isCoarse() && !!root?.hasAttribute('data-touch-nofocus')
    // (Not a dialog's close in its corner: Enter there would shut it — 11-14.)
    const eligibleFocus = (el: HTMLElement) =>
      !el.classList.contains('dialog-x') &&
      !el.classList.contains('sm-close') &&
      !(isCoarse() && el.hasAttribute('data-touch-nofocus')) &&
      !(skipInputs && isTextEntry(el))
    const allFocusables = focusables()
    const first =
      (pinRef.current ? root?.querySelector<HTMLElement>(pinRef.current) : null) ??
      (initialRef.current ? root?.querySelector<HTMLElement>(initialRef.current) : null) ??
      (skipInputs ? null : root?.querySelector<HTMLElement>(`input${skip}, textarea${skip}, select${skip}`)) ??
      allFocusables.find((el) => el.getAttribute('aria-current') === 'page' && eligibleFocus(el)) ??
      allFocusables.find(eligibleFocus)
    first?.focus()
    const onKey = (e: KeyboardEvent) => {
      if (!isTop()) return
      if (e.key === 'Escape') {
        e.stopPropagation()
        closeRef.current()
        return
      }
      if (e.key !== 'Tab') return
      if (pinRef.current) {
        const pinned = root?.querySelector<HTMLElement>(pinRef.current)
        if (pinned) {
          e.preventDefault()
          if (document.activeElement !== pinned) pinned.focus()
          return
        }
      }
      const list = focusables()
      if (list.length === 0) {
        e.preventDefault()
        return
      }
      const i = list.indexOf(document.activeElement as HTMLElement)
      if (e.shiftKey && i <= 0) {
        e.preventDefault()
        list[list.length - 1].focus()
      } else if (!e.shiftKey && (i === -1 || i === list.length - 1)) {
        e.preventDefault()
        list[0].focus()
      }
    }
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('keydown', onKey, true)
      const explicit = returnFocusRef.current?.() ?? null
      const primary = isFocusableVisible(explicit) ? explicit : isFocusableVisible(prev) ? prev : null
      restoreFocus(primary, root, fallbackFocusRef.current)
    }
  }, [])
  return ref
}

// Dialog ---------------------------------------------------------------------

// seeThrough: a light backdrop, for dialogs whose effect shows behind them.
// guard: while true (something typed in it not yet saved, a request under
// way, words shown only once), a press outside it or Escape does not close
// it — only its own buttons do (ux1101 PG-03/PG-04).
// icon, tone, sub: its head (11-14) — what it is for, on a tinted square (red
// for what cannot be undone, amber for a warning), a line under the title.
// The close in its corner is its cancel: off while busy, as its cancel is.
// Prevent a pointerdown that closes a floating popover/sheet from letting the
// synthesized click land on whatever interactive element sat underneath it.
export function swallowNextClick() {
  const stop = (e: MouseEvent) => {
    e.preventDefault()
    e.stopPropagation()
    cleanup()
  }
  const timer = window.setTimeout(cleanup, 400)
  function cleanup() {
    window.clearTimeout(timer)
    document.removeEventListener('click', stop, true)
  }
  document.addEventListener('click', stop, true)
}

let openDialogs = 0
const modalOpenListeners = new Set<() => void>()

export function isModalBackdropOpen(): boolean {
  if (openDialogs > 0) return true
  return typeof document !== 'undefined' && Boolean(document.documentElement?.classList?.contains('modal-open'))
}

export function subscribeModalBackdrop(fn: () => void): () => void {
  modalOpenListeners.add(fn)
  let mo: MutationObserver | null = null
  if (typeof MutationObserver !== 'undefined' && typeof document !== 'undefined' && document.documentElement) {
    mo = new MutationObserver(() => fn())
    mo.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
  }
  return () => {
    modalOpenListeners.delete(fn)
    mo?.disconnect()
  }
}

function notifyModalOpenListeners() {
  for (const fn of [...modalOpenListeners]) fn()
}

function useModalBackdrop() {
  useEffect(() => {
    if (++openDialogs === 1) {
      document.documentElement.classList.add('modal-open')
      notifyModalOpenListeners()
    }
    return () => {
      if (--openDialogs <= 0) {
        openDialogs = 0
        document.documentElement.classList.remove('modal-open')
        refreshChromeColor()
        notifyModalOpenListeners()
      }
    }
  }, [])
}

export function Dialog(props: { title: string; onClose: () => void; onGuardedClose?: () => void; children: ReactNode; sheet?: boolean; hideTitle?: boolean; hideClose?: boolean; compact?: boolean; wide?: boolean; seeThrough?: boolean; guard?: boolean; busy?: boolean; icon?: ReactNode; tone?: 'danger' | 'warn'; sub?: ReactNode; className?: string; pinFocus?: string; initialFocus?: string; returnFocus?: () => HTMLElement | null; fallbackFocus?: () => HTMLElement | null; dialogProps?: React.HTMLAttributes<HTMLDivElement> }) {
  const dismiss = () => {
    if (props.busy) return
    if (props.guard) {
      props.onGuardedClose?.()
      return
    }
    props.onClose()
  }
  const ref = useFocusTrap<HTMLDivElement>(dismiss, props.pinFocus, props.returnFocus, props.fallbackFocus, props.initialFocus)
  const backDown = useRef(false)
  useModalBackdrop()
  useSheetDrag(ref, props.sheet !== false && !props.busy && (!props.guard || !!props.onGuardedClose), dismiss, !!props.guard)
  return createPortal(
    <div
      className={'overlay' + (props.sheet !== false ? ' sheet-mode' : '') + (props.seeThrough ? ' see-through' : '')}
      onPointerDown={(e) => {
        backDown.current = e.target === e.currentTarget
      }}
      onClick={(e) => {
        const hit = backDown.current && e.target === e.currentTarget
        backDown.current = false
        if (!hit) return
        e.preventDefault()
        e.stopPropagation()
        dismiss()
      }}
    >
      <div {...props.dialogProps} className={'dialog' + (props.wide ? ' dialog-wide' : '') + (props.compact ? ' is-confirm' : '') + (props.className ? ' ' + props.className : '')} role="dialog" aria-modal="true" aria-label={props.title} ref={ref}>
        {props.hideTitle ? null : (
          <>
            {/* (First, so the actions stay the last child; never the one focused on opening — useFocusTrap.) */}
            {!props.hideClose && (
              <button type="button" className="icon-btn dialog-x" onClick={props.onClose} disabled={props.busy} aria-label={t('common.close')} title={t('common.close')}>
                <X size={15} />
              </button>
            )}
            {props.icon || props.sub ? (
              <div className="dialog-head">
                {props.icon && <span className={'dialog-icon' + (props.tone ? ' is-' + props.tone : '')} aria-hidden="true">{props.icon}</span>}
                <div className="dialog-head-text">
                  <h2>{props.title}</h2>
                  {props.sub && <p className="dialog-sub">{props.sub}</p>}
                </div>
              </div>
            ) : (
              <h2>{props.title}</h2>
            )}
          </>
        )}
        {props.children}
      </div>
    </div>,
    document.body,
  )
}

// A bottom sheet pulled down closes (11-18: the bar on its top said it
// could be, and nothing came of it). Only where it is drawn as a sheet
// (narrow, app.css), not while it may not be closed (guard, busy); a pull
// is taken from the grab handle / header, or from where nothing above the
// finger is scrolled down, in a field nothing, and only downwards and more
// down than across — else the sheet's own scrolling (or a wide screen's,
// sideways) is left alone. Let go past 64px (or a fifth of a short sheet),
// or flicked down, it goes; else it springs back.
function useSheetDrag(ref: React.RefObject<HTMLDivElement | null>, on: boolean, onClose: () => void, springBackOnTrigger = false) {
  const closeRef = useRef(onClose)
  closeRef.current = onClose
  const springRef = useRef(springBackOnTrigger)
  springRef.current = springBackOnTrigger
  useEffect(() => {
    const el = ref.current
    if (!on || !el) return
    let y0 = 0, x0 = 0, dy = 0, state: 'idle' | 'maybe' | 'drag' | 'off' = 'idle'
    // (Where the finger was lately: how fast it moved as it let go, not on the whole.)
    let trail: { y: number; t: number }[] = []
    let timer = 0 // (the close after its slide; dropped if the hook ends first)
    const back = () => {
      el.style.transition = window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'none' : 'transform 0.18s ease-out'
      el.style.transform = ''
    }
    const scrolledAbove = (n: Node | null) => {
      for (let e = n instanceof Element ? n : n?.parentElement ?? null; e && e !== el.parentElement; e = e.parentElement) {
        if (e.scrollTop > 0) return true
        if (e === el) break
      }
      return false
    }
    const start = (ev: TouchEvent) => {
      // (A second finger mid-pull: the pull let go of, the sheet back.)
      if (state === 'drag') back()
      state = 'off'
      if (ev.touches.length !== 1 || !window.matchMedia(SHEET_QUERY).matches) return
      const tgt = ev.target as Element | null
      const fromHandle = !!tgt?.closest('.handle, .sheet-heading, .dialog-head, .dlg-head')
      if (!fromHandle && (tgt?.closest('input, textarea, select, [contenteditable="true"], .convo-panelwin-screen') || scrolledAbove(tgt))) return
      y0 = ev.touches[0].clientY; x0 = ev.touches[0].clientX; dy = 0
      trail = [{ y: y0, t: ev.timeStamp }]
      state = 'maybe'
    }
    const move = (ev: TouchEvent) => {
      if (state === 'off' || state === 'idle') return
      const d = ev.touches[0].clientY - y0, dx = Math.abs(ev.touches[0].clientX - x0)
      if (state === 'maybe') {
        if (Math.abs(d) < 6 && dx < 6) return
        if (d <= 0 || dx > d) { state = 'off'; return } // (up, or across: the sheet's own)
        state = 'drag'
        el.style.transition = 'none'
      }
      ev.preventDefault() // (the page under it not pulled too)
      dy = Math.max(0, d)
      trail.push({ y: ev.touches[0].clientY, t: ev.timeStamp })
      while (trail.length > 2 && ev.timeStamp - trail[1].t > 100) trail.shift()
      el.style.transform = `translateY(${dy}px)`
    }
    const end = (ev?: TouchEvent) => {
      if (state !== 'drag') { state = 'idle'; return }
      state = 'idle'
      const a = trail[0], b = trail[trail.length - 1]
      // (Moving as it let go: held still after, it was no flick.)
      const fast = !!ev && dy > 24 && ev.timeStamp - b.t < 60 && (b.y - a.y) / Math.max(1, b.t - a.t) > 0.5 // (px/ms)
      const dismissDist = el.offsetHeight > 0 ? Math.min(64, el.offsetHeight / 5) : 64
      if (dy > dismissDist || fast) {
        if (springRef.current) {
          back()
          closeRef.current()
          return
        }
        if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return closeRef.current()
        el.style.transition = 'transform 0.16s ease-in'
        el.style.transform = `translateY(${el.offsetHeight}px)`
        timer = window.setTimeout(() => { timer = 0; closeRef.current() }, 160)
      } else back()
    }
    el.addEventListener('touchstart', start, { passive: true })
    el.addEventListener('touchmove', move, { passive: false })
    el.addEventListener('touchend', end)
    const cancel = () => { dy = 0; end() } // (taken from it: back, not closed)
    el.addEventListener('touchcancel', cancel)
    return () => {
      el.removeEventListener('touchstart', start)
      el.removeEventListener('touchmove', move)
      el.removeEventListener('touchend', end)
      el.removeEventListener('touchcancel', cancel)
      // (Unmounted, or no longer to be closed — guard, busy — in its slide: not closed now.)
      window.clearTimeout(timer)
      el.style.transform = ''
      el.style.transition = ''
    }
  }, [ref, on])
}

// The head of a dialog whose body is a thing to look at (a file, a picture,
// a command): what it is, a line under it (where it is, how big, how it
// goes), the actions on it as icons, and the close — one row, the same in
// each (app.css, .dlg-*). Its Dialog takes className "dlg" and hideTitle.
// tile: its icon on a tinted square, as a form dialog's head (Dialog's icon).
export function DialogHead(props: { title: ReactNode; titleText?: string; oneLine?: boolean; clamp?: boolean; eyebrow?: ReactNode; sub?: ReactNode; subText?: string; icon?: ReactNode; tile?: boolean; tools?: ReactNode; onClose: () => void }) {
  return (
    <div className="dlg-head">
      {props.icon && <span className="dlg-icon" aria-hidden="true">{props.icon}</span>}
      <div className="dlg-head-text">
        {props.eyebrow && <span className="dlg-eyebrow">{props.eyebrow}</span>}
        <h2 className={'dlg-title' + (props.oneLine ? ' is-one' : props.clamp ? ' is-clamped' : '')} title={props.titleText}>{props.title}</h2>
        {props.sub && <span className="dlg-sub" title={props.subText}>{props.sub}</span>}
      </div>
      {props.tools && <div className="dlg-tools">{props.tools}</div>}
      <button type="button" className="icon-btn dlg-close" onClick={props.onClose} aria-label={t('common.close')} title={t('common.close')}>
        <X size={15} />
      </button>
    </div>
  )
}

// An action of a dialog's head: an icon, its name said on hover and to the
// screen reader.
export function HeadTool(props: { label: string; onClick: () => void; children: ReactNode; pressed?: boolean }) {
  return (
    <button type="button" className="icon-btn" onClick={props.onClick} aria-label={props.label} title={props.label} aria-pressed={props.pressed}>
      {props.children}
    </button>
  )
}

export function Confirm(props: { title: string; sub?: string; body: string; confirm: string; busyLabel?: string; danger?: boolean; returnFocus?: () => HTMLElement | null; onConfirm: () => Promise<void> | void; onClose: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const busyText = props.busyLabel ?? t('common.processing')
  // Once confirmed, the request cannot be called back: the dialog stays
  // until it is answered (closing it would look like cancelling).
  const close = () => !busy && props.onClose()
  return (
    <Dialog title={props.title} sub={props.sub} onClose={close} busy={busy} returnFocus={props.returnFocus} hideClose compact>
      <p className="lead">{props.body}</p>
      <span className="sr-only" role="status" aria-live="polite">{busy ? busyText : ''}</span>
      {error && <p className="err" role="alert">{error}</p>}
      <div className="dialog-actions">
        <button className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
        <button
          className={'btn ' + (props.danger ? 'btn-danger' : 'btn-primary')}
          disabled={busy}
          aria-busy={busy || undefined}
          onClick={async () => {
            setBusy(true)
            setError('')
            try {
              await props.onConfirm()
              props.onClose()
            } catch (e: any) {
              setError(typeof e?.human === 'string' ? e.human : errorText(e)) // (its own words where it has them; never a network error's English, "TypeError: …": ux1101 PG-31)
              setBusy(false)
            }
          }}
        >
          {busy ? busyText : props.confirm}
        </button>
      </div>
    </Dialog>
  )
}

// Alert ----------------------------------------------------------------------
// Desktop-native centered alert dialog: app icon, centered title (receives
// focus on open and on view changes so Enter does not trigger the default
// action), scrollable body, equal-width wrapping buttons pinned at the bottom.
// Stays centered on phones (never becomes a bottom sheet).

export interface AlertAction {
  label: string
  onClick: () => void
  tone?: 'primary' | 'danger' | 'default'
  disabled?: boolean
}

export function Alert(props: {
  title: string
  viewKey?: string | number
  icon?: boolean
  onClose: () => void
  canClose?: boolean
  returnFocus?: () => HTMLElement | null
  children?: ReactNode
  actions?: AlertAction[]
  live?: string
  className?: string
}) {
  const titleId = useId()
  const boxRef = useRef<HTMLDivElement>(null)
  const titleRef = useRef<HTMLHeadingElement>(null)
  const backDown = useRef(false)
  const canClose = props.canClose !== false
  const closeRef = useRef(() => {
    if (canClose) props.onClose()
  })
  closeRef.current = () => {
    if (canClose) props.onClose()
  }
  const returnFocusRef = useRef(props.returnFocus)
  returnFocusRef.current = props.returnFocus
  const isTop = useLayer()

  useModalBackdrop()

  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    const root = boxRef.current
    leaveField()
    titleRef.current?.focus()
    const focusables = () =>
      [
        ...(root?.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR) ?? []),
      ].filter((el) => !isHiddenInClosedDetails(el) && (el.offsetParent !== null || el === document.activeElement))
    const onKey = (e: KeyboardEvent) => {
      if (!isTop()) return
      if (e.key === 'Escape') {
        e.stopPropagation()
        e.preventDefault()
        closeRef.current()
        return
      }
      if (e.key !== 'Tab') return
      const list = focusables()
      if (list.length === 0) {
        e.preventDefault()
        return
      }
      const active = document.activeElement as HTMLElement | null
      const i = active ? list.indexOf(active) : -1
      if (e.shiftKey) {
        if (i <= 0) {
          e.preventDefault()
          list[list.length - 1].focus()
        }
      } else if (i === -1 || i === list.length - 1) {
        e.preventDefault()
        list[0].focus()
      }
    }
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('keydown', onKey, true)
      const explicit = returnFocusRef.current?.() ?? null
      const primary = isFocusableVisible(explicit) ? explicit : isFocusableVisible(prev) ? prev : null
      restoreFocus(primary, root)
    }
  }, [isTop])

  // Move focus to the new view's heading when switching steps inside the alert.
  const firstView = useRef(true)
  useEffect(() => {
    if (firstView.current) {
      firstView.current = false
      return
    }
    titleRef.current?.focus()
  }, [props.viewKey])

  return createPortal(
    <div
      className="alert-overlay"
      onPointerDown={(e) => {
        backDown.current = e.target === e.currentTarget
      }}
      onClick={(e) => {
        const hit = backDown.current && e.target === e.currentTarget
        backDown.current = false
        if (!hit) return
        e.preventDefault()
        e.stopPropagation()
        if (canClose) props.onClose()
      }}
    >
      <div
        ref={boxRef}
        className={'alert-box' + (props.className ? ' ' + props.className : '')}
        role="alertdialog"
        aria-modal="true"
        aria-labelledby={titleId}
      >
        <div className="alert-scroll">
          {props.icon !== false && (
            <BrandMark size={36} className="alert-icon" />
          )}
          <h4 ref={titleRef} id={titleId} className="alert-title" tabIndex={-1}>
            {props.title}
          </h4>
          {props.children}
        </div>
        {props.actions && props.actions.length > 0 && (
          <div className="alert-actions">
            {props.actions.map((a, idx) => (
              <button
                key={idx}
                type="button"
                className={
                  'alert-btn' +
                  (a.tone === 'primary' ? ' is-primary' : a.tone === 'danger' ? ' is-danger' : '')
                }
                disabled={a.disabled}
                onClick={a.onClick}
              >
                {a.label}
              </button>
            ))}
          </div>
        )}
        {props.live !== undefined && (
          <span className="sr-only" aria-live="polite" aria-atomic="true">
            {props.live}
          </span>
        )}
      </div>
    </div>,
    document.body,
  )
}

// Menu: a popover on desktop, a bottom sheet on touch screens. Rendered in a
// portal so lists and scroll containers never clip it.

export interface MenuItem {
  label: string
  labelClassName?: string
  ariaLabel?: string
  icon?: ReactNode
  onSelect?: () => void
  href?: string
  danger?: boolean
  separator?: boolean // draw a divider before this item
  keepOpen?: boolean // e.g. "retry": the menu stays open to show the result
  disabled?: boolean // shown, not to be picked now (title: why)
  title?: string
  checked?: boolean // an on/off one (a menuitemcheckbox): on or not
  hint?: string // a line under it, where all can read it (a touch screen shows no title): why it is off, say
  keys?: string[] // the page's keys that do the same, each in a box at its end (not on a touch screen: no keys there)
  trail?: ReactNode // trailing adornment at the right edge (e.g. active checkmark alongside a leading icon)
  group?: string // a small heading over it: the first of a group of items of one kind
  // Inline action buttons on the right of a single menu row (e.g. pinned order: top / up / down).
  // (text: a word instead of an icon, as a segmented control's; on: the one chosen now, of a choice of several — a
  // menuitemradio, checked or not.)
  actions?: { label: string; icon?: ReactNode; text?: string; on?: boolean; disabled?: boolean; onSelect: () => void }[]
  // Drill-down submenu items: keeps infrequent actions tucked behind a single row on desktop and touch.
  submenu?: (MenuItem | null)[]
}

// Sent on the window to close every open menu (a terminal tab sent to the back).
export const CLOSE_MENUS = 'corral:close-menus'

export function Menu(props: { label: string; heading?: string; button: (open: boolean, toggle: (e: React.MouseEvent<HTMLElement>) => void) => ReactNode; items: () => (MenuItem | null)[]; note?: string; onOpenChange?: (open: boolean) => void }) {
  const [anchor, setAnchor] = useState<DOMRect | null>(null)
  const [sheet, setSheet] = useState(false)
  const trigger = useRef<HTMLElement | null>(null)
  const close = useCallback(() => setAnchor(null), [])
  const onOpenChange = props.onOpenChange
  useEffect(() => onOpenChange?.(!!anchor), [anchor, onOpenChange])
  const toggle = (e: React.MouseEvent<HTMLElement>) => {
    if (anchor) return close()
    trigger.current = e.currentTarget
    setSheet(isCoarseSheet())
    setAnchor(e.currentTarget.getBoundingClientRect())
  }
  const triggerOf = useCallback(() => trigger.current, [])
  return (
    <>
      {props.button(!!anchor, toggle)}
      {anchor && <MenuLayer label={props.label} heading={props.heading} anchor={anchor} sheet={sheet} trigger={triggerOf} items={props.items().filter(Boolean) as MenuItem[]} note={props.note} onClose={close} />}
    </>
  )
}

// A menu open (Menu's, or one opened by its owner: a list's rows' menu, at
// a right click): below a button's rect, or from a point (at: the mouse's,
// a zero rect there); a bottom sheet instead where sheet. trigger: the
// button it belongs to, looked up when wanted (focus goes back to it; a
// press on it is not "outside"). heading: a line over its items in the bottom
// sheet, what they are of (a file's name, "switch session"): a popover shows
// beside what opened it, a sheet does not (ux1101 T22).
export function MenuLayer(props: { label: string; heading?: string; anchor: DOMRect; at?: 'below' | 'point'; sheet: boolean; trigger: () => HTMLElement | null; items: MenuItem[]; note?: string; onClose: () => void }) {
  const [sub, setSub] = useState<{ label: string; items: MenuItem[] } | null>(null)
  const onCloseRef = useRef(props.onClose)
  onCloseRef.current = props.onClose
  useEffect(() => {
    const close = () => onCloseRef.current()
    window.addEventListener(CLOSE_MENUS, close)
    return () => window.removeEventListener(CLOSE_MENUS, close)
  }, [])
  const openSub = (label: string, items: MenuItem[]) => setSub({ label, items })
  const backItem: MenuItem | null = sub
    ? {
        label: sub.label,
        icon: <ChevronLeft size={16} aria-hidden="true" />,
        keepOpen: true,
        onSelect: () => setSub(null),
      }
    : null
  const shownItems = sub ? sub.items : props.items
  const renderItems = (list: MenuItem[]) => (
    <>
      {backItem && (
        <>
          <MenuEntry item={backItem} close={props.onClose} onSub={openSub} />
          <hr />
        </>
      )}
      {list.map((it, i) => <MenuEntry key={i} item={it} close={props.onClose} onSub={openSub} />)}
    </>
  )
  const asSheet =
    props.sheet &&
    (typeof window === 'undefined' || typeof window.matchMedia !== 'function' || window.matchMedia(SHEET_QUERY).matches)
  return asSheet ? (
    <Dialog title={sub ? sub.label : props.label} onClose={props.onClose} hideTitle returnFocus={props.trigger}>
      <div className="handle" aria-hidden="true" />
      {props.heading && !sub && <div className="sheet-heading">{props.heading}</div>}
      {props.note && !sub && <div className="menu-note">{props.note}</div>}
      <div className="sheet-list" role="menu" onKeyDown={menuKeys}>
        {renderItems(shownItems)}
      </div>
      <button className="btn btn-block" onClick={props.onClose}>{t('common.cancel')}</button>
    </Dialog>
  ) : (
    <Popover anchor={props.anchor} at={props.at ?? 'below'} trigger={props.trigger} onClose={props.onClose} label={sub ? sub.label : props.label}>
      {props.note && !sub && <div className="menu-note">{props.note}</div>}
      {renderItems(shownItems)}
    </Popover>
  )
}

export function MenuEntry({ item, close, onSub }: { item: MenuItem; close: () => void; onSub?: (label: string, items: MenuItem[]) => void }) {
  const subItems = item.submenu ? (item.submenu.filter(Boolean) as MenuItem[]) : []
  const hasSub = subItems.length > 0
  const cls = 'menu-item' + (item.danger ? ' danger' : '')
  const trail = item.trail ?? (hasSub ? <ChevronRight size={15} /> : undefined)
  const labelCls = item.labelClassName ? 'menu-item-label ' + item.labelClassName : 'menu-item-label'
  const body = (
    <>
      {item.icon}
      {item.hint ? (
        <span className="menu-item-text">
          <span className={labelCls}>{item.label}</span>
          <span className="menu-hint">{item.hint}</span>
        </span>
      ) : (
        <span className={labelCls}>{item.label}</span>
      )}
      {item.keys?.length ? (
        <span className="menu-keys" aria-hidden="true">
          {item.keys.map((k) => (
            <kbd key={k}>{k}</kbd>
          ))}
        </span>
      ) : null}
      {trail ? (
        <span className="menu-trail" aria-hidden="true">
          {trail}
        </span>
      ) : null}
    </>
  )
  return (
    <>
      {item.separator && <hr />}
      {item.group && <div className="menu-group" role="presentation">{item.group}</div>}
      {item.actions?.length ? (
        <div className="menu-item menu-item-actions" role="group" aria-label={item.label}>
          {item.icon}
          <span className="menu-item-actions-label">{item.label}</span>
          <span className="menu-act-group">
            {item.actions.map((a, idx) => (
              <button
                key={idx}
                type="button"
                className={'menu-act-btn' + (a.text ? ' is-text' : '') + (a.on ? ' is-on' : '')}
                role={a.on === undefined ? 'menuitem' : 'menuitemradio'}
                aria-checked={a.on}
                disabled={a.disabled}
                aria-label={a.label}
                title={a.label}
                onClick={() => {
                  if (!item.keepOpen) close()
                  a.onSelect()
                }}
              >
                {a.icon ?? a.text}
              </button>
            ))}
          </span>
        </div>
      ) : item.href ? (
        <AppLink
          className={cls}
          role="menuitem"
          href={item.href}
          aria-label={item.ariaLabel}
          onClick={(e) => {
            close()
            if (item.onSelect && isPlainPrimaryClick(e)) {
              e.preventDefault()
              item.onSelect()
            }
          }}
        >
          {body}
        </AppLink>
      ) : (
        <button
          className={cls}
          role={item.checked === undefined ? 'menuitem' : 'menuitemcheckbox'}
          aria-checked={item.checked}
          aria-haspopup={hasSub ? 'menu' : undefined}
          aria-label={item.ariaLabel}
          disabled={item.disabled}
          title={item.title}
          onClick={() => {
            if (hasSub && onSub) {
              onSub(item.label, subItems)
              return
            }
            if (!item.keepOpen) close()
            item.onSelect?.()
          }}
        >
          {body}
        </button>
      )}
    </>
  )
}

// Arrow keys, Home and End move between menu items (the ARIA menu pattern);
// Tab leaves the menu and closes it.
// (Only items that can be chosen: a greyed one is passed over — pages-1105 4.4.)
const PICKABLE = 'button.menu-item:not(:disabled):not([aria-disabled="true"]), a.menu-item:not([aria-disabled="true"]), .menu-act-btn:not(:disabled)'
function menuKeys(e: React.KeyboardEvent<HTMLElement>) {
  const items = [...e.currentTarget.querySelectorAll<HTMLElement>(PICKABLE)]
  if (items.length === 0) return
  const i = items.indexOf(document.activeElement as HTMLElement)
  let next = -1
  if (e.key === 'ArrowDown') next = (i + 1) % items.length
  else if (e.key === 'ArrowUp') next = (i - 1 + items.length) % items.length
  else if (e.key === 'Home') next = 0
  else if (e.key === 'End') next = items.length - 1
  if (next < 0) return
  e.preventDefault()
  items[next].focus()
}

function Popover({ anchor, at, trigger, onClose, label, children }: { anchor: DOMRect; at: 'below' | 'point'; trigger: () => HTMLElement | null; onClose: () => void; label: string; children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  const isTop = useLayer()
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose
  const triggerRef = useRef(trigger)
  triggerRef.current = trigger
  const isTopRef = useRef(isTop)
  isTopRef.current = isTop
  const sideRef = useRef<PopoverSide | null>(null)
  const [pos, setPos] = useState<{ top: number; left: number; maxHeight: number } | null>(null)
  // Placed below the trigger if it fits, else above, else wherever there is
  // more room with the list scrolling inside. Re-placed when the content
  // changes size (items that load after opening).
  useLayoutEffect(() => {
    sideRef.current = null
    const el = ref.current
    if (!el) return
    const place = () => {
      const w = el.offsetWidth
      const h = el.scrollHeight
      const vv = typeof window !== 'undefined' ? window.visualViewport : null
      const vl = vv && Number.isFinite(vv.offsetLeft) ? vv.offsetLeft : 0
      const vt = vv && Number.isFinite(vv.offsetTop) ? vv.offsetTop : 0
      const vw = vv && Number.isFinite(vv.width) && vv.width > 0 ? vv.width : window.innerWidth
      const vh = vv && Number.isFinite(vv.height) && vv.height > 0 ? vv.height : window.innerHeight
      const vr = vl + vw
      const vb = vt + vh
      const gap = at === 'point' ? 2 : 6
      const below = vb - anchor.bottom - 8 - gap
      const above = anchor.top - vt - 8 - gap
      const down = h <= below || below >= above
      const maxHeight = Math.max(120, down ? below : above)
      const top = down ? anchor.bottom + gap : Math.max(vt + 8, anchor.top - gap - Math.min(h, maxHeight))
      // (From a point: its top left corner there, as a system's context menu.)
      let left: number
      if (at === 'point') {
        const minLeft = vl + 8
        const maxLeft = Math.max(minLeft, vr - w - 8)
        left = Math.min(Math.max(minLeft, anchor.left), maxLeft)
      } else {
        const placed = placePopoverLeft(anchor, w, vl, vr, { margin: 8, lockedSide: sideRef.current })
        if (w > 0) sideRef.current = placed.side
        left = placed.left
      }
      setPos((p) => (p && p.top === top && p.left === left && p.maxHeight === maxHeight ? p : { top, left, maxHeight }))
    }
    place()
    const ro = new ResizeObserver(place)
    ro.observe(el)
    const vv = typeof window !== 'undefined' ? window.visualViewport : null
    vv?.addEventListener('resize', place)
    vv?.addEventListener('scroll', place)
    return () => {
      ro.disconnect()
      vv?.removeEventListener('resize', place)
      vv?.removeEventListener('scroll', place)
    }
  }, [anchor, at])
  useEffect(() => {
    // The trigger toggles the menu itself; treating it as "outside" would
    // close on pointerdown and reopen on click.
    const outside = (t: EventTarget | null) => !ref.current?.contains(t as Node) && !triggerRef.current()?.contains(t as Node)
    const onDown = (e: PointerEvent) => {
      if (!outside(e.target)) return
      // (A press of the main button only is followed by a click to swallow: a right press makes none, and the next
      // click — a row's right click opening its own menu, say — is not this press's.)
      if (e.button === 0) swallowNextClick()
      onCloseRef.current()
    }
    const onKey = (e: KeyboardEvent) => {
      if (!isTopRef.current()) return
      if (e.key === 'Escape') {
        e.stopPropagation()
        onCloseRef.current()
        triggerRef.current()?.focus()
      } else if (e.key === 'Tab') {
        onCloseRef.current()
        triggerRef.current()?.focus()
      }
    }
    const onResize = () => onCloseRef.current()
    const onScroll = (e: Event) => {
      if (shouldCloseOnScroll(e.target, triggerRef.current(), ref.current)) onCloseRef.current()
    }
    document.addEventListener('pointerdown', onDown, true)
    document.addEventListener('keydown', onKey, true)
    window.addEventListener('resize', onResize)
    window.addEventListener('scroll', onScroll, true)
    // Focus the first pickable item once on open; subsequent parent re-renders
    // (e.g. background polling) must not yank focus back from the user's selection.
    ref.current?.querySelector<HTMLElement>(PICKABLE)?.focus()
    return () => {
      document.removeEventListener('pointerdown', onDown, true)
      document.removeEventListener('keydown', onKey, true)
      window.removeEventListener('resize', onResize)
      window.removeEventListener('scroll', onScroll, true)
    }
  }, [])
  return createPortal(
    <div ref={ref} className="menu" role="menu" aria-label={label} onKeyDown={menuKeys} style={pos ? { top: pos.top, left: pos.left, maxHeight: pos.maxHeight } : { top: -9999, left: -9999 }}>
      {children}
    </div>,
    document.body,
  )
}

// Toasts ---------------------------------------------------------------------

// A toast's button: what the user can do about it (it stays a while longer).
export interface ToastAction {
  label: string
  run: () => void
}

export interface ToastLink {
  label: string | (() => string)
  href: string | (() => string)
  onClick?: (e: ReactMouseEvent<HTMLAnchorElement>) => void
}

export interface ToastOptions {
  // Sticky toasts stay visible until the user runs the action or clicks close,
  // and are not evicted by subsequent transient toasts.
  sticky?: boolean
  // Background toasts (e.g. async push-subscription offers) are suspended
  // while a modal dialog or alert is open so they never cover modal content.
  background?: boolean
  link?: ToastLink
  durationMs?: number
  onShown?: () => void
  onDismiss?: () => void
}

// Structured notice variant (title + optional body + optional action/link +
// close button) rendered inside the same floating stack and visual language
// as all other toasts.
export interface ToastNotice {
  title: string
  body?: string
  icon?: string
  action?: ToastAction
  link?: ToastLink
  error?: boolean
  sticky?: boolean
  background?: boolean
  durationMs?: number
  onShown?: () => void
  onDismiss?: () => void
}

export type ToastNoticeHandle = (() => void) & {
  update?: (n: ToastNotice) => void
}

export type ToastFn = {
  (text: string, error?: boolean, action?: ToastAction, opts?: ToastOptions): () => void
  notice: (n: ToastNotice) => ToastNoticeHandle
  clear: () => void
}

interface ToastItem {
  id: number
  text: string
  title?: string
  notice?: boolean
  error?: boolean
  action?: ToastAction
  link?: ToastLink
  sticky?: boolean
  background?: boolean
  durationMs: number | null
  onShown?: () => void
}

export const MAX_VISIBLE_TOASTS = 3
const MAX_QUEUED_EPHEMERAL = 6
const TOAST_STACK_GAP = 8
const TOAST_OVERFLOW_PILL_H = 30

const isProtectedToast = (x: ToastItem): boolean => Boolean(x.sticky || x.error || x.action || x.link || x.notice)
export const isBackgroundToast = (x: Pick<ToastItem, 'sticky' | 'notice' | 'background'>): boolean =>
  Boolean(x.sticky || x.notice || x.background)

export interface ToastAnchorRect {
  top: number
  right: number
  bottom: number
  left: number
  width: number
  height: number
}

// Computes the toast stack anchor inside one or more visible conversation panes
// (.convo-body). In side-by-side split view, spans the horizontal union of all
// visible panes so global notices center across the whole workspace rather than
// hugging the left pane, and clears every visible top bar and composer dock.
export function computeConvoToastAnchor(
  bodyRects: readonly ToastAnchorRect[],
  barRects: readonly ToastAnchorRect[],
  dockRects: readonly ToastAnchorRect[],
  opts: { vw: number; vvTop: number; vvH: number; vvBottom: number },
): { topBottom: number; centerX: number | undefined; safeBottom: number } {
  const { vw, vvTop, vvH, vvBottom } = opts
  let minLeft = Number.POSITIVE_INFINITY
  let maxRight = Number.NEGATIVE_INFINITY
  let minTop = Number.POSITIVE_INFINITY
  for (const r of bodyRects) {
    if (r.left < minLeft) minLeft = r.left
    if (r.right > maxRight) maxRight = r.right
    if (r.top < minTop) minTop = r.top
  }
  const unionW = Number.isFinite(minLeft) && Number.isFinite(maxRight) ? Math.max(0, maxRight - minLeft) : 0
  let topBottom = Math.max(Math.round(vvTop), Number.isFinite(minTop) ? Math.round(minTop) : Math.round(vvTop))
  for (const r of barRects) {
    if (r.top < vvTop + vvH * 0.45 && r.bottom > topBottom) topBottom = Math.round(r.bottom)
  }
  const halfMax = Math.min(560, vw - 24) / 2
  const centerX =
    unionW >= 360
      ? Math.round(Math.max(halfMax + 12, Math.min(vw - halfMax - 12, minLeft + unionW / 2)))
      : undefined
  let safeBottom = Math.round(vvBottom) - 8
  for (const dr of dockRects) {
    if (dr.top > vvTop + vvH * 0.35) safeBottom = Math.min(safeBottom, Math.round(dr.top) - 8)
  }
  return { topBottom, centerX, safeBottom }
}

// Appends a new toast/notice to the unified queue. Sticky, error, actionable,
// notice, and currently visible items are never silently dropped from the queue;
// only excess unseen plain status toasts are bounded by MAX_QUEUED_EPHEMERAL.
export function appendToastItem(xs: ToastItem[], next: ToastItem, visibleIds?: ReadonlySet<number>): ToastItem[] {
  if (isProtectedToast(next)) return [...xs, next]
  const droppable = xs.filter((x) => !isProtectedToast(x) && !visibleIds?.has(x.id))
  const keepDroppable = new Set(droppable.slice(-(MAX_QUEUED_EPHEMERAL - 1)).map((x) => x.id))
  return [...xs.filter((x) => isProtectedToast(x) || visibleIds?.has(x.id) || keepDroppable.has(x.id)), next]
}

// Replaces an existing toast item's content in place without altering queue order.
export function replaceToastItem(
  xs: ToastItem[],
  id: number,
  patch: Partial<Omit<ToastItem, 'id'>>,
): ToastItem[] {
  let found = false
  const next = xs.map((x) => {
    if (x.id !== id) return x
    found = true
    return { ...x, ...patch }
  })
  return found ? next : xs
}

// Selects up to maxVisible items from the unified queue while NEVER evicting
// items that are already visible (newly arriving items wait in the queue until
// a visible slot frees up; trimming only happens if maxVisible itself shrinks).
// Waiting slots promote sticky items first (FIFO), then remaining items (FIFO).
// Output is ordered with the newest item closest to the active anchor edge.
export function selectVisibleToasts(
  xs: ToastItem[],
  place: 'top' | 'bottom',
  maxVisible = MAX_VISIBLE_TOASTS,
  currentVisibleIds: readonly number[] = [],
): ToastItem[] {
  if (xs.length === 0 || maxVisible <= 0) return []
  const currentSet = new Set(currentVisibleIds)
  let kept = xs.filter((x) => currentSet.has(x.id))
  if (kept.length > maxVisible) {
    kept = kept.slice(-maxVisible)
  }
  const keepIds = new Set(kept.map((x) => x.id))
  let slots = maxVisible - kept.length
  if (slots > 0) {
    const waiting = xs.filter((x) => !keepIds.has(x.id))
    const prioritized = [...waiting.filter((x) => x.sticky), ...waiting.filter((x) => !x.sticky)]
    for (const item of prioritized) {
      if (slots <= 0) break
      keepIds.add(item.id)
      slots--
    }
  }
  const ordered = xs.filter((x) => keepIds.has(x.id))
  return place === 'top' ? ordered.reverse() : ordered
}

const isToastTimerHeld = (): boolean =>
  Boolean((globalThis as { __corralToastHold?: boolean }).__corralToastHold)

// Clamps baseArrival (oldest -> newest) to fit inside availableH.
// Keeps as many items as fit, preferring the focused item (if any) and then
// newest-first among fitting subsets of equal size. Never collapses everything
// into the overflow chip when at least one item fits.
export function clipToastsToHeight<T extends { id: number }>(
  baseArrival: readonly T[],
  totalCount: number,
  availableH: number,
  getHeight: (item: T) => number,
  focusedId?: number | null,
): { fitted: T[]; overflowPillCount: number; collapsedAllCount: number } {
  const heightOf = (list: readonly T[]) =>
    list.reduce((sum, it, idx) => sum + getHeight(it) + (idx > 0 ? TOAST_STACK_GAP : 0), 0)
  if (baseArrival.length === 0 || !Number.isFinite(availableH)) {
    return { fitted: [...baseArrival], overflowPillCount: 0, collapsedAllCount: 0 }
  }
  if (heightOf(baseArrival) <= availableH) {
    return { fitted: [...baseArrival], overflowPillCount: 0, collapsedAllCount: 0 }
  }
  const n = baseArrival.length
  const focusedIdx = focusedId != null ? baseArrival.findIndex((it) => it.id === focusedId) : -1
  let bestIndices: number[] = []
  const isBetter = (cand: number[], best: number[]): boolean => {
    if (cand.length !== best.length) return cand.length > best.length
    if (focusedIdx >= 0) {
      const ch = cand.includes(focusedIdx)
      const bh = best.includes(focusedIdx)
      if (ch !== bh) return ch
    }
    for (let i = cand.length - 1; i >= 0; i--) {
      if (cand[i] !== best[i]) return cand[i] > best[i]
    }
    return false
  }
  const limit = 1 << n
  for (let mask = 1; mask < limit; mask++) {
    const idxs: number[] = []
    let h = 0
    for (let i = 0; i < n; i++) {
      if (mask & (1 << i)) {
        if (idxs.length > 0) h += TOAST_STACK_GAP
        h += getHeight(baseArrival[i])
        idxs.push(i)
      }
    }
    if (h <= availableH && isBetter(idxs, bestIndices)) {
      bestIndices = idxs
    }
  }
  const fitted = bestIndices.map((i) => baseArrival[i])
  if (fitted.length === 0) {
    return {
      fitted,
      overflowPillCount: 0,
      collapsedAllCount: availableH >= TOAST_OVERFLOW_PILL_H ? totalCount : 0,
    }
  }
  const hidden = Math.max(0, totalCount - fitted.length)
  const overflowPillCount =
    hidden > 0 && heightOf(fitted) + TOAST_STACK_GAP + TOAST_OVERFLOW_PILL_H <= availableH ? hidden : 0
  return { fitted, overflowPillCount, collapsedAllCount: 0 }
}

// Extends clipToastsToHeight across waiting queue items when leading candidates
// cannot all fit in availableH: keeps already-fitting leading items first, then
// promotes sticky-first FIFO waiting items that fit in the remaining height
// (up to maxVisible) so oversized unshown items never block fitting notices.
export function selectHeightFittedToasts<T extends { id: number; sticky?: boolean }>(
  allItems: readonly T[],
  baseArrival: readonly T[],
  availableH: number,
  getHeight: (item: T) => number,
  focusedId?: number | null,
  maxVisible = MAX_VISIBLE_TOASTS,
): { fitted: T[]; overflowPillCount: number; collapsedAllCount: number; promotedWaiting: boolean } {
  const baseClip = clipToastsToHeight(baseArrival, allItems.length, availableH, getHeight, focusedId)
  if (
    !Number.isFinite(availableH) ||
    baseClip.fitted.length >= maxVisible ||
    baseClip.fitted.length >= baseArrival.length ||
    allItems.length <= baseArrival.length
  ) {
    return { ...baseClip, promotedWaiting: false }
  }
  const heightOf = (list: readonly T[]) =>
    list.reduce((sum, it, idx) => sum + getHeight(it) + (idx > 0 ? TOAST_STACK_GAP : 0), 0)
  const baseIds = new Set(baseArrival.map((x) => x.id))
  const waiting = allItems.filter((x) => !baseIds.has(x.id))
  const prioritized = [...waiting.filter((x) => x.sticky), ...waiting.filter((x) => !x.sticky)]
  const chosen = [...baseClip.fitted]
  let usedH = heightOf(chosen)
  let promotedWaiting = false
  for (const item of prioritized) {
    if (chosen.length >= maxVisible) break
    const h = getHeight(item)
    const addH = h + (chosen.length > 0 ? TOAST_STACK_GAP : 0)
    if (usedH + addH <= availableH) {
      chosen.push(item)
      usedH += addH
      promotedWaiting = true
    }
  }
  if (!promotedWaiting) {
    return { ...baseClip, promotedWaiting: false }
  }
  const chosenSet = new Set(chosen.map((x) => x.id))
  const fitted = allItems.filter((x) => chosenSet.has(x.id))
  const hidden = Math.max(0, allItems.length - fitted.length)
  const overflowPillCount =
    hidden > 0 && heightOf(fitted) + TOAST_STACK_GAP + TOAST_OVERFLOW_PILL_H <= availableH ? hidden : 0
  return { fitted, overflowPillCount, collapsedAllCount: 0, promotedWaiting: true }
}

const toastClearListeners = new Set<() => void>()
export function onClearToasts(fn: () => void): () => void {
  toastClearListeners.add(fn)
  return () => {
    toastClearListeners.delete(fn)
  }
}
export function clearAllToasts(): void {
  for (const fn of [...toastClearListeners]) fn()
}

const noopToast: ToastFn = Object.assign((() => () => {}) as (text: string, error?: boolean, action?: ToastAction, opts?: ToastOptions) => () => void, {
  notice: (): ToastNoticeHandle => Object.assign(() => {}, { update: () => {} }),
  clear: () => {},
})
const ToastCtx = createContext<ToastFn>(noopToast)

interface ToastTimerEntry {
  remainingMs: number
  startedAt: number | null
  timer: ReturnType<typeof setTimeout> | null
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([])
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const [focusedToastId, setFocusedToastId] = useState<number | null>(null)
  const [held, setHeld] = useState(isToastTimerHeld)
  const [modalOpen, setModalOpen] = useState(isModalBackdropOpen)
  const [pageVisible, setPageVisible] = useState(
    () => typeof document === 'undefined' || document.visibilityState !== 'hidden',
  )
  const [heightTick, setHeightTick] = useState(0)
  const [clearFocusSeq, setClearFocusSeq] = useState(0)
  const [, setLangTick] = useState(0)
  const nextId = useRef(1)
  const toastsRef = useRef<HTMLDivElement | null>(null)
  const prevVisibleIdsRef = useRef<number[]>([])
  const renderedVisibleIdsRef = useRef<number[]>([])
  const prevRenderedVisibleIdsRef = useRef<number[]>([])
  const prevVisibleControlsKeyRef = useRef<string>('')
  const prevFocusBeforeToastRef = useRef<HTMLElement | null>(null)
  const focusedControlRoleRef = useRef<'close' | 'action' | 'link' | null>(null)
  const focusedRef = useRef(false)
  const focusedToastIdRef = useRef<number | null>(null)
  const pendingClearFocusRef = useRef<{ prev: HTMLElement | null } | null>(null)
  const itemHeightsRef = useRef<Map<number, { h: number; wKey: string }>>(new Map())
  const shownIdsRef = useRef<Set<number>>(new Set())
  const onDismissRef = useRef<Map<number, () => void>>(new Map())
  const timerStateRef = useRef<Map<number, ToastTimerEntry>>(new Map())
  const settledVisibleIdsRef = useRef<string | null>(null)
  const debugSnapRef = useRef<() => Record<string, unknown>>(() => ({}))

  useEffect(() => {
    const g = globalThis as { __corralToastDebug?: () => Record<string, unknown> }
    const reader = () => debugSnapRef.current()
    g.__corralToastDebug = reader
    return () => {
      if (g.__corralToastDebug === reader) delete g.__corralToastDebug
    }
  }, [])

  const clear = useCallback(() => {
    const root = toastsRef.current
    const active = typeof document !== 'undefined' ? document.activeElement : null
    const hadFocusInToasts =
      focusedRef.current || Boolean(root && active && typeof root.contains === 'function' && root.contains(active))
    if (hadFocusInToasts) {
      pendingClearFocusRef.current = { prev: prevFocusBeforeToastRef.current }
      setClearFocusSeq((n) => n + 1)
    } else {
      pendingClearFocusRef.current = null
    }
    for (const st of timerStateRef.current.values()) {
      if (st.timer !== null) clearTimeout(st.timer)
    }
    timerStateRef.current.clear()
    shownIdsRef.current.clear()
    onDismissRef.current.clear()
    itemHeightsRef.current.clear()
    prevVisibleIdsRef.current = []
    renderedVisibleIdsRef.current = []
    prevRenderedVisibleIdsRef.current = []
    prevFocusBeforeToastRef.current = null
    focusedControlRoleRef.current = null
    focusedRef.current = false
    focusedToastIdRef.current = null
    settledVisibleIdsRef.current = null
    setHovered(false)
    setFocused(false)
    setFocusedToastId(null)
    setItems([])
  }, [])

  useLayoutEffect(() => onClearToasts(clear), [clear])

  useEffect(() => subscribeLang(() => setLangTick((n) => n + 1)), [])

  const drop = useCallback((id: number, silent = false) => {
    const st = timerStateRef.current.get(id)
    if (st) {
      if (st.timer !== null) clearTimeout(st.timer)
      timerStateRef.current.delete(id)
    }
    shownIdsRef.current.delete(id)
    itemHeightsRef.current.delete(id)
    const onDismiss = onDismissRef.current.get(id)
    onDismissRef.current.delete(id)
    setItems((xs) => xs.filter((x) => x.id !== id))
    if (!silent) onDismiss?.()
  }, [])

  useEffect(() => {
    const syncModal = () => setModalOpen(isModalBackdropOpen())
    syncModal()
    return subscribeModalBackdrop(syncModal)
  }, [])

  useEffect(() => {
    if (typeof window === 'undefined') return
    const syncHold = () => setHeld(isToastTimerHeld())
    window.addEventListener('corral.toastHoldChange', syncHold)
    return () => window.removeEventListener('corral.toastHoldChange', syncHold)
  }, [])

  useEffect(() => {
    if (typeof document === 'undefined' || typeof document.addEventListener !== 'function') return
    const syncVis = () => setPageVisible(document.visibilityState !== 'hidden')
    syncVis()
    document.addEventListener('visibilitychange', syncVis)
    return () => document.removeEventListener('visibilitychange', syncVis)
  }, [])

  useEffect(() => {
    const timers = timerStateRef.current
    return () => {
      for (const st of timers.values()) {
        if (st.timer !== null) clearTimeout(st.timer)
      }
      timers.clear()
    }
  }, [])

  const updateNotice = useCallback((id: number, n: ToastNotice) => {
    const sticky = !!n.sticky
    const durationMs = sticky ? null : (n.durationMs ?? (n.action ? 10000 : 6000))
    if (n.onDismiss) onDismissRef.current.set(id, n.onDismiss)
    else onDismissRef.current.delete(id)
    itemHeightsRef.current.delete(id)
    setItems((xs) =>
      replaceToastItem(xs, id, {
        title: n.title,
        text: n.body ?? '',
        error: n.error,
        action: n.action,
        link: n.link,
        sticky,
        background: !!n.background,
        durationMs,
        onShown: n.onShown,
      }),
    )
  }, [])

  const push = useCallback<ToastFn>(
    Object.assign(
      (text: string, error?: boolean, action?: ToastAction, opts?: ToastOptions) => {
        const id = nextId.current++
        const sticky = !!opts?.sticky
        const durationMs = sticky ? null : (opts?.durationMs ?? (action ? 12000 : error ? 5000 : 2600))
        if (opts?.onDismiss) onDismissRef.current.set(id, opts.onDismiss)
        setItems((xs) =>
          appendToastItem(
            xs,
            { id, text, error, action, link: opts?.link, sticky, background: !!opts?.background, durationMs, onShown: opts?.onShown },
            new Set([...prevVisibleIdsRef.current, ...renderedVisibleIdsRef.current]),
          ),
        )
        return () => drop(id, true)
      },
      {
        notice: (n: ToastNotice): ToastNoticeHandle => {
          const id = nextId.current++
          const sticky = !!n.sticky
          const durationMs = sticky ? null : (n.durationMs ?? (n.action ? 10000 : 6000))
          if (n.onDismiss) onDismissRef.current.set(id, n.onDismiss)
          setItems((xs) =>
            appendToastItem(
              xs,
              {
                id,
                notice: true,
                title: n.title,
                text: n.body ?? '',
                error: n.error,
                action: n.action,
                link: n.link,
                sticky,
                background: !!n.background,
                durationMs,
                onShown: n.onShown,
              },
              new Set([...prevVisibleIdsRef.current, ...renderedVisibleIdsRef.current]),
            ),
          )
          return Object.assign(() => drop(id), {
            update: (next: ToastNotice) => updateNotice(id, next),
          })
        },
        clear,
      },
    ),
    [clear, drop, updateNotice],
  )
  const displayItems = modalOpen ? items.filter((x) => !isBackgroundToast(x)) : items
  const hasItems = displayItems.length > 0
  const [toastAnchor, setToastAnchor] = useState<{
    place: 'top' | 'bottom'
    offset: number
    left?: number
    availableH: number
    stackW: number
    narrow: boolean
  } | null>(null)
  useLayoutEffect(() => {
    if (
      !hasItems ||
      typeof window === 'undefined' ||
      typeof document === 'undefined' ||
      typeof document.querySelectorAll !== 'function'
    ) {
      setToastAnchor(null)
      return
    }
    let raf = 0
    let observedTargets: Element[] = []
    const schedule = () => {
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(measure)
    }
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(schedule) : null
    const syncObserved = (next: (Element | null | undefined)[]) => {
      if (!ro) return
      const filtered: Element[] = []
      for (const el of next) {
        if (el && el.isConnected && !filtered.includes(el)) filtered.push(el)
      }
      if (filtered.length === observedTargets.length && filtered.every((el, idx) => el === observedTargets[idx])) return
      ro.disconnect()
      observedTargets = filtered
      for (const el of filtered) ro.observe(el)
    }
    const measure = () => {
      const vv = window.visualViewport
      const zoomed = vv ? (vv.scale ?? 1) > 1.01 : false
      const vw = window.innerWidth
      const vh = window.innerHeight
      const vvTop = vv && !zoomed ? Math.max(0, vv.offsetTop) : 0
      const vvH = vv && !zoomed ? vv.height : vh
      const vvBottom = Math.min(vh, vvTop + vvH)
      const kbInset = Math.max(0, Math.round(vh - vvBottom))
      const root = document.documentElement
      const inTermMode = root?.classList?.contains('term-mode') ?? false
      const isVis = (el: Element | null): el is HTMLElement => {
        if (!el || !(el instanceof HTMLElement) || !el.isConnected) return false
        if (el.closest('[inert], .inactive')) return false
        const cs = getComputedStyle(el)
        if (cs.display === 'none' || cs.visibility === 'hidden') return false
        const r = el.getBoundingClientRect()
        return r.width > 0 && r.height > 0 && r.bottom > vvTop && r.top < vvBottom
      }
      const narrow = vw < 640
      const measuredStackW = toastsRef.current ? Math.round(toastsRef.current.getBoundingClientRect().width) : 0
      const stackW = measuredStackW > 0 ? measuredStackW : Math.round(narrow ? Math.max(0, vw - 24) : Math.min(560, Math.max(0, vw - 32)))
      const stackHalfWidth = stackW / 2
      const clearTopObstructions = (baseBottom: number, centerX: number | undefined): { topBottom: number; extras: HTMLElement[] } => {
        let topBottom = baseBottom
        const extras: HTMLElement[] = []
        const corraldBanners = [...document.querySelectorAll('.corrald-global-banners')].find(isVis)
        if (corraldBanners) {
          extras.push(corraldBanners)
          const r = corraldBanners.getBoundingClientRect()
          if (r.top < vvTop + vvH * 0.45 && r.bottom > topBottom) topBottom = Math.round(r.bottom)
        }
        const inpage = [...document.querySelectorAll('.inpage-alerts')].find(isVis)
        if (inpage) {
          extras.push(inpage)
          const r = inpage.getBoundingClientRect()
          const cx = centerX ?? vw / 2
          const sLeft = cx - stackHalfWidth
          const sRight = cx + stackHalfWidth
          const overlapsX = r.right > sLeft + 2 && r.left < sRight - 2
          if (overlapsX && r.top < vvTop + vvH * 0.5 && r.bottom > topBottom) {
            topBottom = Math.round(r.bottom)
          }
        }
        return { topBottom, extras }
      }
      const commitAnchor = (next: { place: 'top' | 'bottom'; offset: number; left?: number; availableH: number }) => {
        const full = { ...next, stackW, narrow }
        setToastAnchor((prev) =>
          prev?.place === full.place &&
          prev.offset === full.offset &&
          prev.left === full.left &&
          prev.availableH === full.availableH &&
          prev.stackW === full.stackW &&
          prev.narrow === full.narrow
            ? prev
            : full,
        )
      }
      if (!inTermMode) {
        const tabbar = [...document.querySelectorAll('.tabbar')].find(isVis)
        const status = [...document.querySelectorAll('footer.wb-status')].find(isVis)
        const deskBar = [...document.querySelectorAll('.desk-bar')].find(isVis)
        const cleared = clearTopObstructions(Math.round(vvTop), undefined)
        let topLimit = Math.max(Math.round(vvTop) + 8, cleared.topBottom + 8)
        if (deskBar) {
          const r = deskBar.getBoundingClientRect()
          if (r.top < vvTop + vvH * 0.4 && r.bottom + 8 > topLimit) topLimit = Math.round(r.bottom) + 8
        }
        let offset = Math.max(16, kbInset + 12)
        if (tabbar && vw < 760) offset = Math.max(offset, Math.round(vh - tabbar.getBoundingClientRect().top) + 12)
        if (status) offset = Math.max(offset, Math.round(vh - status.getBoundingClientRect().top) + 12)
        const safeBottom = Math.min(Math.round(vvBottom) - 8, vh - offset)
        const availableH = Math.max(0, safeBottom - topLimit)
        syncObserved([toastsRef.current, tabbar, status, deskBar, ...cleared.extras])
        commitAnchor({ place: 'bottom', offset, availableH })
        return
      }
      // Inside an active conversation: anchor below every visible top bar / chat header so the
      // stack sits inside the thread and never covers .convo-bar, .agent-tabs, or the composer.
      const convoBodies = [...document.querySelectorAll('.term-root:not(.inactive) .convo-body')].filter(isVis)
      if (convoBodies.length > 0) {
        const bars = [...document.querySelectorAll('.term-root:not(.inactive) :is(.term-bar, .agent-tabs, .convo-bar, .convo-lineage-bar, .convo-nudge)')].filter(isVis)
        const docks = [...document.querySelectorAll('.term-root:not(.inactive) .convo-dock')].filter(isVis)
        const base = computeConvoToastAnchor(
          convoBodies.map((el) => el.getBoundingClientRect()),
          bars.map((el) => el.getBoundingClientRect()),
          docks.map((el) => el.getBoundingClientRect()),
          { vw, vvTop, vvH, vvBottom },
        )
        const centerX = modalOpen ? undefined : base.centerX
        const cleared = clearTopObstructions(base.topBottom, centerX)
        const offset = cleared.topBottom + 8
        const availableH = Math.max(0, base.safeBottom - offset)
        syncObserved([
          toastsRef.current,
          ...convoBodies,
          convoBodies[0].closest('.agent-groups'),
          convoBodies[0].closest('.term-root'),
          ...bars,
          ...docks,
          ...cleared.extras,
        ])
        commitAnchor({ place: 'top', offset, left: centerX, availableH })
        return
      }
      // Phone agents list: anchor at the bottom above the tab bar and soft keyboard, and clamp
      // strictly below the top bar and filter toolbar so the stack never overflows off-screen.
      const phoneList = [...document.querySelectorAll('.term-root:not(.inactive) .agents-phone')].find(isVis)
      if (phoneList) {
        const tabbar = [...document.querySelectorAll('.tabbar')].find(isVis)
        const topBars: HTMLElement[] = []
        let topBottom = Math.round(vvTop)
        for (const bar of document.querySelectorAll('.term-root:not(.inactive) :is(.term-bar, .list-toolbar)')) {
          if (!isVis(bar)) continue
          topBars.push(bar)
          const r = bar.getBoundingClientRect()
          if (r.top < vvTop + vvH * 0.65 && r.bottom > topBottom) topBottom = Math.round(r.bottom)
        }
        const cleared = clearTopObstructions(topBottom, undefined)
        const safeTop = Math.max(Math.round(vvTop) + 8, cleared.topBottom + 8)
        let bottomClear = Math.max(65, kbInset + 16)
        if (tabbar) {
          bottomClear = Math.max(bottomClear, Math.round(vh - tabbar.getBoundingClientRect().top) + 12)
        }
        const safeBottom = Math.min(Math.round(vvBottom) - 8, vh - bottomClear)
        const availableH = Math.max(0, safeBottom - safeTop)
        syncObserved([toastsRef.current, phoneList, phoneList.closest('.term-root'), tabbar, ...topBars, ...cleared.extras])
        commitAnchor({ place: 'bottom', offset: bottomClear, availableH })
        return
      }
      // Active terminal pane: anchor below top terminal chrome so the bottom prompt/keybar stay clear.
      const termPane = [...document.querySelectorAll('.term-root:not(.inactive) :is(.term-host-el, .xterm)')].find(isVis)
      if (termPane) {
        let topBottom = Math.round(vvTop)
        for (const bar of document.querySelectorAll('.term-root:not(.inactive) :is(.term-bar, .term-tabs, .agent-tabs)')) {
          if (!isVis(bar)) continue
          const r = bar.getBoundingClientRect()
          if (r.top < vvTop + vvH * 0.35 && r.bottom > topBottom) topBottom = Math.round(r.bottom)
        }
        const cleared = clearTopObstructions(topBottom, undefined)
        const keybar = [...document.querySelectorAll('.term-root:not(.inactive) .keybar')].find(isVis)
        let safeBottom = Math.round(vvBottom) - 8
        if (keybar) {
          const kr = keybar.getBoundingClientRect()
          if (kr.top > vvTop + vvH * 0.35) safeBottom = Math.min(safeBottom, Math.round(kr.top) - 8)
        }
        const offset = Math.max(Math.round(vvTop) + 12, cleared.topBottom + 8)
        const availableH = Math.max(0, safeBottom - offset)
        syncObserved([toastsRef.current, termPane, termPane.closest('.term-root'), keybar, ...cleared.extras])
        commitAnchor({ place: 'top', offset, availableH })
        return
      }
      // Empty workbench / fallback in term-mode: sit at bottom above status bar / tab bar / keyboard.
      let bottomClear = Math.max(16, kbInset + 12)
      const status = [...document.querySelectorAll('footer.wb-status')].find(isVis)
      if (status) bottomClear = Math.max(bottomClear, Math.round(vh - status.getBoundingClientRect().top) + 12)
      const tabbar = [...document.querySelectorAll('.tabbar')].find(isVis)
      if (tabbar && vw < 760) bottomClear = Math.max(bottomClear, Math.round(vh - tabbar.getBoundingClientRect().top) + 12)
      const cleared = clearTopObstructions(Math.round(vvTop), undefined)
      const safeTop = Math.max(Math.round(vvTop) + 8, cleared.topBottom + 8)
      const safeBottom = Math.min(Math.round(vvBottom) - 8, vh - bottomClear)
      const availableH = Math.max(0, safeBottom - safeTop)
      syncObserved([toastsRef.current, status, tabbar, ...cleared.extras])
      commitAnchor({ place: 'bottom', offset: bottomClear, availableH })
    }
    measure()
    const onVis = () => {
      if (document.visibilityState !== 'hidden') schedule()
    }
    const vv = window.visualViewport
    window.addEventListener('resize', schedule)
    window.addEventListener('scroll', schedule, { passive: true, capture: true })
    document.addEventListener('visibilitychange', onVis)
    vv?.addEventListener('resize', schedule)
    vv?.addEventListener('scroll', schedule)
    const mo = new MutationObserver(schedule)
    if (document.body) mo.observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ['class', 'inert'] })
    return () => {
      cancelAnimationFrame(raf)
      window.removeEventListener('resize', schedule)
      window.removeEventListener('scroll', schedule, true)
      document.removeEventListener('visibilitychange', onVis)
      vv?.removeEventListener('resize', schedule)
      vv?.removeEventListener('scroll', schedule)
      ro?.disconnect()
      mo.disconnect()
    }
  }, [hasItems, modalOpen])

  const hasDom =
    typeof window !== 'undefined' && typeof document !== 'undefined' && typeof document.querySelectorAll === 'function'
  const anchorPlace: 'top' | 'bottom' = toastAnchor?.place ?? 'bottom'
  const baseCandidates = selectVisibleToasts(displayItems, anchorPlace, MAX_VISIBLE_TOASTS, prevVisibleIdsRef.current)
  const baseArrival = anchorPlace === 'top' ? [...baseCandidates].reverse() : baseCandidates

  // Clamp visible count to the available corridor between top obstacle and bottom obstacle/keyboard.
  // In a browser DOM, wait until toastAnchor is measured before rendering/marking items visible so
  // clipping always happens before onShown fires.
  const awaitingAnchor = hasDom && hasItems && toastAnchor === null
  const availableH = toastAnchor?.availableH ?? Number.POSITIVE_INFINITY
  const layoutWKey = toastAnchor ? `${toastAnchor.stackW}:${toastAnchor.narrow ? 1 : 0}` : ''
  const estimateItemH = (item: ToastItem): number => {
    const measured = itemHeightsRef.current.get(item.id)
    if (measured && measured.wKey === layoutWKey && measured.h > 0) return measured.h
    if (item.notice && (item.action || item.link)) return 96
    if (item.notice) return 76
    if (item.action || item.link) return 84
    return 48
  }
  const heightOfList = (list: ToastItem[]) =>
    list.reduce((sum, it, idx) => sum + estimateItemH(it) + (idx > 0 ? TOAST_STACK_GAP : 0), 0)

  // Snapshot live DOM focus inside `.toasts` BEFORE React commits DOM mutations.
  // In unfocused browser windows (including full Chromium headless / CI), calling
  // `element.focus()` updates `document.activeElement` synchronously while Blink
  // defers `focus`/`focusin` events — so `onFocus` may never have fired before a
  // resize or dismiss unmounts the focused toast. Reading `document.activeElement`
  // before commit keeps focus recovery independent of browser focus/blur timing.
  const controlRoleOf = (el: HTMLElement | null): 'close' | 'action' | 'link' | null => {
    if (!el || typeof el.closest !== 'function') return null
    if (el.closest('.toast-close')) return 'close'
    if (el.closest('.toast-action')) return 'action'
    if (el.closest('.toast-link')) return 'link'
    return null
  }
  const domFocusBeforeCommit = (() => {
    const root = toastsRef.current
    if (!root || typeof document === 'undefined' || typeof root.contains !== 'function') return null
    const active = document.activeElement as HTMLElement | null
    if (!active || !root.contains(active)) return null
    const toastEl = typeof active.closest === 'function' ? active.closest<HTMLElement>('.toast[data-toast-id]') : null
    const id = toastEl ? Number(toastEl.dataset.toastId) : null
    return { id: id && id > 0 ? id : null, role: controlRoleOf(active) }
  })()
  const effectiveFocusedToastId = domFocusBeforeCommit?.id ?? focusedToastId

  const clipped = awaitingAnchor
    ? { fitted: [] as ToastItem[], overflowPillCount: 0, collapsedAllCount: 0, promotedWaiting: false }
    : selectHeightFittedToasts(displayItems, baseArrival, availableH, estimateItemH, effectiveFocusedToastId, MAX_VISIBLE_TOASTS)
  const fittedArrival = clipped.fitted
  const overflowPillCount = clipped.overflowPillCount
  const collapsedAllCount = clipped.collapsedAllCount
  const visible = anchorPlace === 'top' ? [...fittedArrival].reverse() : fittedArrival
  const visibleIdSetForProbe = new Set(visible.map((x) => x.id))
  // Any candidate clipped out by a fallback estimate after width invalidation
  // (or on first mount in a very short window) is measured via an invisible
  // off-flow probe before paint so cards that actually fit never disappear.
  // When leading items cannot all fit and more items are waiting in the queue,
  // probe waiting items too so a shorter later notice is never starved behind
  // oversized never-shown cards.
  const probeWaiting =
    clipped.fitted.length < baseArrival.length &&
    clipped.fitted.length < MAX_VISIBLE_TOASTS &&
    displayItems.length > baseArrival.length
  const probePool = probeWaiting ? displayItems : baseArrival
  const unmeasuredToProbe =
    hasDom && !awaitingAnchor && Number.isFinite(availableH)
      ? probePool.filter((item) => {
          if (visibleIdSetForProbe.has(item.id)) return false
          const measured = itemHeightsRef.current.get(item.id)
          return !measured || measured.wKey !== layoutWKey || measured.h <= 0
        })
      : []
  const baseCandidateIdsKey = baseCandidates.map((x) => x.id).join(',')
  const visibleIdsKey = visible.map((x) => x.id).join(',')
  const visibleControlsKey = visible
    .map((x) => `${x.id}:${x.action ? 1 : 0}:${x.link ? 1 : 0}:${x.sticky || x.notice ? 1 : 0}`)
    .join(',')
  const allItemIdsKey = items.map((x) => x.id).join(',')
  const probeIdsKey = unmeasuredToProbe.map((x) => x.id).join(',')
  const timersPaused = hovered || focused || held || isToastTimerHeld()
  debugSnapRef.current = () => ({
    itemIds: items.map((x) => x.id),
    visibleIds: visible.map((x) => x.id),
    visibleIdsKey,
    shownIds: [...shownIdsRef.current],
    settledVisibleIds: settledVisibleIdsRef.current,
    heightTick,
    awaitingAnchor,
    availableH: Number.isFinite(availableH) ? availableH : null,
    layoutWKey,
    pageVisible,
    focusedToastId,
    timersPaused,
    visibilityState: typeof document !== 'undefined' ? document.visibilityState : 'visible',
    itemHeights: Object.fromEntries(itemHeightsRef.current.entries()),
  })

  // Keep prevVisibleIdsRef aligned with the unclamped queue slots so temporary
  // height clamping (including promoting a shorter waiting item while leading
  // tall items do not fit) never evicts earlier items once room returns, while
  // renderedVisibleIdsRef protects every currently displayed toast (including
  // promoted waiting items) from ephemeral queue-cap eviction.
  useLayoutEffect(() => {
    if (!modalOpen) {
      prevVisibleIdsRef.current = baseCandidates.map((x) => x.id)
    } else {
      const liveIds = new Set(items.map((x) => x.id))
      const kept = prevVisibleIdsRef.current.filter((id) => liveIds.has(id))
      for (const x of baseCandidates) {
        if (!kept.includes(x.id)) kept.push(x.id)
      }
      prevVisibleIdsRef.current = kept
    }
    renderedVisibleIdsRef.current = visible.map((x) => x.id)
    const root = toastsRef.current
    if (!root || typeof root.querySelectorAll !== 'function') {
      settledVisibleIdsRef.current = awaitingAnchor ? null : visibleIdsKey
      return
    }
    let changed = false
    let measuredProbe = false
    for (const el of root.querySelectorAll<HTMLElement>('.toasts-measure > .toast[data-toast-measure-id]')) {
      const id = Number(el.dataset.toastMeasureId)
      const h = Math.ceil(el.getBoundingClientRect().height)
      if (id > 0 && h > 0) {
        const prev = itemHeightsRef.current.get(id)
        if (!prev || prev.wKey !== layoutWKey || Math.abs(prev.h - h) > 1) {
          itemHeightsRef.current.set(id, { h, wKey: layoutWKey })
          changed = true
          measuredProbe = true
        }
      }
    }
    for (const el of root.querySelectorAll<HTMLElement>(':scope > .toast[data-toast-id]')) {
      const id = Number(el.dataset.toastId)
      const h = Math.ceil(el.getBoundingClientRect().height)
      if (id > 0 && h > 0) {
        const prev = itemHeightsRef.current.get(id)
        if (!prev || prev.wKey !== layoutWKey || Math.abs(prev.h - h) > 1) {
          itemHeightsRef.current.set(id, { h, wKey: layoutWKey })
          changed = true
        }
      }
    }
    const needsReclip =
      !awaitingAnchor &&
      (measuredProbe ||
        (Number.isFinite(availableH) &&
          fittedArrival.length > 0 &&
          heightOfList(fittedArrival) > availableH))
    settledVisibleIdsRef.current = awaitingAnchor || needsReclip ? null : visibleIdsKey
    if (changed || needsReclip) setHeightTick((n) => n + 1)
  }, [items, allItemIdsKey, probeIdsKey, baseCandidateIdsKey, visibleIdsKey, availableH, awaitingAnchor, heightTick, focusedToastId, layoutWKey])

  // Recover keyboard focus across ALL toast unmount paths (single close, timeout
  // dismiss, batch clearAllToasts/clear, session switch/logout/MFA, height change,
  // queue eviction, and same-ID .update() removing the focused action/link button):
  // move focus to the same button role on the remaining/next visible toast, or else
  // restore to prevFocusBeforeToast / a sensible focusable element outside .toasts
  // rather than dropping to document.body.
  useLayoutEffect(() => {
    const prevOrder = prevRenderedVisibleIdsRef.current
    const prevControlsKey = prevVisibleControlsKeyRef.current
    const nextOrder = visible.map((x) => x.id)
    prevRenderedVisibleIdsRef.current = nextOrder
    prevVisibleControlsKeyRef.current = visibleControlsKey
    const pendingClear = pendingClearFocusRef.current
    if (pendingClear) pendingClearFocusRef.current = null
    if (typeof document === 'undefined') return
    const root = toastsRef.current
    const active = document.activeElement
    if (root && typeof root.contains === 'function' && active && root.contains(active)) return
    const lostToBody =
      !active ||
      active === document.body ||
      active === document.documentElement ||
      !(active as HTMLElement).isConnected

    const restoreOutside = (prevEl: HTMLElement | null) => {
      restoreFocus(prevEl, root, () => {
        if (typeof document.querySelectorAll !== 'function') return null
        const candidates = document.querySelectorAll<HTMLElement>(
          'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), details > summary:first-of-type:not([tabindex="-1"]), [tabindex]:not([tabindex="-1"])',
        )
        for (const el of candidates) {
          if (root && typeof root.contains === 'function' && root.contains(el)) continue
          if (!isHiddenInClosedDetails(el) && isFocusableVisible(el)) return el
        }
        return null
      })
    }

    if (pendingClear) {
      if (lostToBody) restoreOutside(pendingClear.prev)
      return
    }

    const wasFocused = focused || focusedRef.current || domFocusBeforeCommit !== null
    if (!wasFocused) {
      focusedRef.current = false
      focusedToastIdRef.current = null
      focusedControlRoleRef.current = null
      prevFocusBeforeToastRef.current = null
      return
    }

    if (!lostToBody) {
      focusedRef.current = false
      focusedToastIdRef.current = null
      setFocused(false)
      setFocusedToastId(null)
      focusedControlRoleRef.current = null
      prevFocusBeforeToastRef.current = null
      return
    }

    // Only recover when the visible toast set or its interactive controls actually
    // changed (unmount/update), not when the user clicked empty page background.
    const layoutChanged =
      prevControlsKey !== visibleControlsKey ||
      prevOrder.length !== nextOrder.length ||
      prevOrder.some((id, idx) => id !== nextOrder[idx])
    if (!layoutChanged) {
      if (!focused) {
        focusedRef.current = false
        focusedToastIdRef.current = null
        focusedControlRoleRef.current = null
        prevFocusBeforeToastRef.current = null
      }
      return
    }

    const targetFocusedId = domFocusBeforeCommit?.id ?? focusedToastId ?? focusedToastIdRef.current
    const targetRole = domFocusBeforeCommit?.role ?? focusedControlRoleRef.current
    if (root && nextOrder.length > 0 && typeof root.querySelector === 'function') {
      const oldIdx = targetFocusedId != null ? prevOrder.indexOf(targetFocusedId) : -1
      const nextSet = new Set(nextOrder)
      const candidateIds: number[] = []
      // If the focused toast itself is still visible (e.g. .update() removed its
      // focused action/link button), keep focus on its remaining control first.
      if (targetFocusedId != null && nextSet.has(targetFocusedId)) {
        candidateIds.push(targetFocusedId)
      }
      if (oldIdx >= 0) {
        for (let i = oldIdx + 1; i < prevOrder.length; i++) {
          if (nextSet.has(prevOrder[i]) && !candidateIds.includes(prevOrder[i])) candidateIds.push(prevOrder[i])
        }
        for (let i = oldIdx - 1; i >= 0; i--) {
          if (nextSet.has(prevOrder[i]) && !candidateIds.includes(prevOrder[i])) candidateIds.push(prevOrder[i])
        }
      }
      for (const id of nextOrder) {
        if (!candidateIds.includes(id)) candidateIds.push(id)
      }
      const roleSel =
        targetRole === 'close'
          ? '.toast-close'
          : targetRole === 'action'
            ? '.toast-action'
            : targetRole === 'link'
              ? '.toast-link'
              : null
      let movedToId: number | null = null
      let movedToRole: 'close' | 'action' | 'link' | null = targetRole
      const tryFocusInCard = (sel: string): boolean => {
        for (const id of candidateIds) {
          const card = root.querySelector<HTMLElement>(`:scope > .toast[data-toast-id="${id}"]`)
          const ctrl = card?.querySelector<HTMLElement>(sel) ?? null
          if (ctrl && isFocusableVisible(ctrl)) {
            ctrl.focus({ preventScroll: true })
            if (document.activeElement === ctrl) {
              movedToId = id
              movedToRole = controlRoleOf(ctrl)
              return true
            }
          }
        }
        return false
      }
      const moved =
        (roleSel ? tryFocusInCard(roleSel) : false) ||
        tryFocusInCard('.toast-close, .toast-action, .toast-link, button:not(:disabled), a[href]')
      if (moved && movedToId !== null) {
        focusedRef.current = true
        focusedToastIdRef.current = movedToId
        focusedControlRoleRef.current = movedToRole
        setFocused(true)
        setFocusedToastId(movedToId)
        return
      }
    }
    const prevBefore = prevFocusBeforeToastRef.current
    focusedRef.current = false
    focusedToastIdRef.current = null
    setFocused(false)
    setFocusedToastId(null)
    focusedControlRoleRef.current = null
    prevFocusBeforeToastRef.current = null
    restoreOutside(prevBefore)
  }, [focused, focusedToastId, visibleIdsKey, visibleControlsKey, clearFocusSeq])

  // Start lifetime timers only when an item is actually rendered visible in a
  // foreground tab after clipping, fire onShown once on first settled foreground
  // visibility, and pause/resume remaining time on background tab, hover, focus,
  // hold hook, or temporary height clamping.
  useEffect(() => {
    const activeItemIds = new Set(items.map((x) => x.id))
    const hidden = !pageVisible || (typeof document !== 'undefined' && document.visibilityState === 'hidden')
    const clippingPending = awaitingAnchor || settledVisibleIdsRef.current !== visibleIdsKey
    const canActivate = !clippingPending && !hidden
    const visibleIdSet = canActivate ? new Set(visible.map((x) => x.id)) : new Set<number>()
    const timers = timerStateRef.current

    for (const [id, st] of [...timers.entries()]) {
      if (!activeItemIds.has(id)) {
        if (st.timer !== null) clearTimeout(st.timer)
        timers.delete(id)
      }
    }
    for (const id of [...shownIdsRef.current]) {
      if (!activeItemIds.has(id)) shownIdsRef.current.delete(id)
    }

    if (canActivate) {
      for (const item of visible) {
        if (!shownIdsRef.current.has(item.id)) {
          shownIdsRef.current.add(item.id)
          item.onShown?.()
        }
        if (item.durationMs !== null && !timers.has(item.id)) {
          timers.set(item.id, { remainingMs: item.durationMs, startedAt: null, timer: null })
        }
      }
    }

    const now = Date.now()
    for (const [id, st] of timers.entries()) {
      const shouldRun = visibleIdSet.has(id) && !timersPaused
      if (shouldRun) {
        if (st.timer === null) {
          st.startedAt = now
          const wait = Math.max(0, st.remainingMs)
          st.timer = setTimeout(() => {
            st.timer = null
            st.startedAt = null
            st.remainingMs = 0
            drop(id)
          }, wait)
        }
      } else if (st.timer !== null) {
        clearTimeout(st.timer)
        st.timer = null
        if (st.startedAt !== null) {
          st.remainingMs = Math.max(0, st.remainingMs - Math.max(0, now - st.startedAt))
          st.startedAt = null
        }
      }
    }
  }, [allItemIdsKey, visibleIdsKey, timersPaused, pageVisible, awaitingAnchor, availableH, heightTick, focusedToastId, layoutWKey, drop])

  const toastStyle: React.CSSProperties | undefined = toastAnchor
    ? toastAnchor.place === 'top'
      ? {
          top: `${toastAnchor.offset}px`,
          bottom: 'auto',
          maxHeight: Number.isFinite(toastAnchor.availableH) ? `${toastAnchor.availableH}px` : undefined,
          ...(toastAnchor.left !== undefined ? { left: `${toastAnchor.left}px` } : {}),
        }
      : {
          top: 'auto',
          bottom: `${toastAnchor.offset}px`,
          maxHeight: Number.isFinite(toastAnchor.availableH) ? `${toastAnchor.availableH}px` : undefined,
        }
    : undefined
  const overflowPill =
    collapsedAllCount > 0 ? (
      <div key="toast-collapsed" className="toast-overflow" role="status">
        {t('toast.collapsed', { n: collapsedAllCount })}
      </div>
    ) : overflowPillCount > 0 ? (
      <div key="toast-more" className="toast-overflow" role="status">
        {t('toast.more', { n: overflowPillCount })}
      </div>
    ) : null
  const renderToastCard = (i: ToastItem, probe = false) => {
    const hasActs = !!(i.link || i.action)
    const dismissible = !!(i.sticky || i.notice)
    return (
      <div
        key={probe ? `m-${i.id}` : i.id}
        data-toast-id={probe ? undefined : i.id}
        data-toast-measure-id={probe ? i.id : undefined}
        className={
          'toast' +
          (i.notice ? ' is-notice' : '') +
          (i.error ? ' error' : '') +
          (i.action ? ' has-action' : '') +
          (i.link ? ' has-link' : '') +
          (hasActs ? ' has-acts' : '') +
          (i.sticky ? ' is-sticky' : '') +
          (dismissible ? ' is-dismissible' : '')
        }
        role={probe ? undefined : i.error ? 'alert' : 'status'}
      >
        <span className="toast-ic" aria-hidden="true">
          {i.error ? <CircleAlert size={16} /> : i.action || i.sticky ? <Info size={16} /> : <CircleCheck size={16} />}
        </span>
        {i.title ? (
          <div className="toast-copy">
            <strong className="toast-title">{i.title}</strong>
            {i.text && <span className="toast-body">{i.text}</span>}
          </div>
        ) : (
          <span className="toast-msg">{i.text}</span>
        )}
        {hasActs && (
          <div className="toast-acts">
            {i.link &&
              (probe ? (
                <span className="toast-link">{typeof i.link.label === 'function' ? i.link.label() : i.link.label}</span>
              ) : (
                <AppLink
                  className="toast-link"
                  href={typeof i.link.href === 'function' ? i.link.href() : i.link.href}
                  newTab
                  onClick={
                    i.link.onClick
                      ? (e) => {
                          if (isPlainPrimaryClick(e)) {
                            e.preventDefault()
                            i.link!.onClick!(e)
                          }
                        }
                      : undefined
                  }
                >
                  {typeof i.link.label === 'function' ? i.link.label() : i.link.label}
                </AppLink>
              ))}
            {i.action && (
              <button
                type="button"
                className="toast-action"
                tabIndex={probe ? -1 : undefined}
                onClick={
                  probe
                    ? undefined
                    : () => {
                        drop(i.id)
                        i.action!.run()
                      }
                }
              >
                {i.action.label}
              </button>
            )}
          </div>
        )}
        {dismissible && (
          <button
            type="button"
            className="icon-btn toast-close"
            tabIndex={probe ? -1 : undefined}
            onClick={probe ? undefined : () => drop(i.id)}
            aria-label={t('common.close')}
            title={t('common.close')}
          >
            <X size={15} />
          </button>
        )}
      </div>
    )
  }
  return (
    <ToastCtx.Provider value={push}>
      {children}
      <div
        ref={toastsRef}
        className={'toasts' + (anchorPlace === 'top' ? ' is-top' : '')}
        data-toast-count={items.length}
        aria-live="polite"
        style={toastStyle}
        onMouseEnter={() => setHovered(true)}
        onMouseLeave={() => setHovered(false)}
        onFocus={(e) => {
          const root = toastsRef.current
          const rel = (e?.relatedTarget as HTMLElement | null) ?? null
          if (
            rel &&
            rel !== document.body &&
            rel !== document.documentElement &&
            rel.isConnected &&
            !root?.contains?.(rel)
          ) {
            prevFocusBeforeToastRef.current = rel
          }
          focusedRef.current = true
          setFocused(true)
          const target = e?.target as HTMLElement | null
          const toastEl = target?.closest?.<HTMLElement>('.toast[data-toast-id]')
          const id = toastEl ? Number(toastEl.dataset.toastId) : null
          const nextFocusedId = id && id > 0 ? id : null
          focusedToastIdRef.current = nextFocusedId
          setFocusedToastId(nextFocusedId)
          focusedControlRoleRef.current = controlRoleOf(target)
        }}
        onBlur={(e) => {
          const rel = (e?.relatedTarget as Node | null) ?? null
          if (e.currentTarget?.contains?.(rel)) return
          if (
            rel === null &&
            typeof document !== 'undefined' &&
            document.activeElement &&
            e.currentTarget?.contains?.(document.activeElement)
          ) {
            return
          }
          setFocused(false)
          setFocusedToastId(null)
          // When rel is non-null, focus genuinely moved to another element
          // outside .toasts, so clear saved recovery refs immediately. When
          // rel is null (DOM unmount of the focused button or click on empty
          // background), keep prevFocusBeforeToastRef / focusedControlRoleRef
          // / focusedToastIdRef intact until the layout effect runs.
          if (rel !== null) {
            focusedRef.current = false
            focusedToastIdRef.current = null
            focusedControlRoleRef.current = null
            prevFocusBeforeToastRef.current = null
          }
        }}
      >
        {anchorPlace === 'bottom' && overflowPill}
        {visible.map((i) => renderToastCard(i, false))}
        {anchorPlace === 'top' && overflowPill}
        {unmeasuredToProbe.length > 0 && (
          <div className="toasts-measure" aria-hidden="true">
            {unmeasuredToProbe.map((i) => renderToastCard(i, true))}
          </div>
        )}
      </div>
    </ToastCtx.Provider>
  )
}

export function useToast() {
  return useContext(ToastCtx)
}

// Copy -------------------------------------------------------------------------

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    // Fallback for contexts without the async clipboard API.
    const ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    const ok = document.execCommand('copy')
    ta.remove()
    return ok
  }
}

export function CopyButton({ text, label }: { text: string; label?: string }) {
  const [done, setDone] = useState(false)
  return (
    <button
      type="button"
      className={label ? 'btn btn-ghost' : 'icon-btn'}
      aria-label={label ?? t('common.copy')}
      title={label ?? t('common.copy')}
      onClick={async (e) => {
        e.stopPropagation()
        if (await copyText(text)) {
          setDone(true)
          setTimeout(() => setDone(false), 1500)
        }
      }}
    >
      {done ? <Check size={16} /> : <Copy size={16} />}
      {label && <span>{done ? t('common.copied') : label}</span>}
    </button>
  )
}

export function Field(props: { label: string; htmlFor?: string; optional?: boolean; hint?: ReactNode; error?: string; children: ReactNode }) {
  // The field's input is told where its hint or error is (read out with it).
  const desc = props.htmlFor && (props.error || props.hint) ? props.htmlFor + '-desc' : undefined
  const c = props.children
  const child = desc && isValidElement<{ id?: string; 'aria-describedby'?: string }>(c) && c.props.id === props.htmlFor && !c.props['aria-describedby'] ? cloneElement(c, { 'aria-describedby': desc }) : c
  return (
    <div className="field">
      <label htmlFor={props.htmlFor}>
        {props.label}
        {props.optional && <span className="opt">{t('common.optional')}</span>}
      </label>
      {child}
      {props.error ? (
        // (Read out as it appears, not only when its field is next reached: ux1101 PG-05.)
        <p className="err" role="alert" id={props.htmlFor ? props.htmlFor + '-desc' : undefined}>
          {props.error}
        </p>
      ) : props.hint ? (
        <p className="hint" id={props.htmlFor ? props.htmlFor + '-desc' : undefined}>
          {props.hint}
        </p>
      ) : null}
    </div>
  )
}

// States -----------------------------------------------------------------------

// Unified page/header back control (consistent ChevronLeft icon everywhere).
export function BackButton({
  href,
  onClick,
  label,
  title,
  className = '',
  size = 20,
}: {
  href?: string
  onClick?: (e: ReactMouseEvent<HTMLAnchorElement | HTMLButtonElement>) => void
  label?: string
  title?: string
  className?: string
  size?: number
}) {
  const aria = label ?? t('common.back')
  const cls = 'icon-btn' + (className ? ' ' + className : '')
  const ic = <ChevronLeft size={size} strokeWidth={1.75} aria-hidden="true" />
  if (href) {
    return (
      <AppLink className={cls} href={href} aria-label={aria} title={title} onClick={onClick}>
        {ic}
      </AppLink>
    )
  }
  return (
    <button type="button" className={cls} aria-label={aria} title={title} onClick={onClick}>
      {ic}
    </button>
  )
}

export function EmptyState(props: { icon: ReactNode; title: string; body?: string; action?: ReactNode }) {
  return (
    <div className="empty">
      {props.icon}
      <h2>{props.title}</h2>
      {props.body && <p>{props.body}</p>}
      {props.action}
    </div>
  )
}

export function LoadError({ onRetry, text, extra }: { onRetry: () => void; text?: string; extra?: ReactNode }) {
  return (
    <div className="inline-error" role="alert">
      <CircleAlert size={16} className="inline-error-ic" aria-hidden="true" />
      <span className="inline-error-text">{text ?? t('common.loadFailed')}</span>
      {extra}
      <button type="button" className="btn btn-sm inline-error-retry" onClick={onRetry}>
        {t('common.retry')}
      </button>
    </div>
  )
}

// Same optical sizes and ribbon layers as public/icons/icon.svg.
const BRAND_MARK_REGULAR = [
  'M 82 540 L 90 446 C 94 396 116 361 148 326 L 153 310 Q 131 316 107 329 Q 116 263 173 200 C 140 162 190 65 213 54 Q 220 50 224 59 Q 242 94 254 147 C 298 152 332 183 332 220 Q 332 245 300 253 C 247 265 251 284 203 303 L 215 286 Q 188 303 164 341 Q 146 372 134 446 L 122 540 Z M 262 140 Q 291 107 330 107 C 351 107 369 129 379 149 C 389 170 372 173 342 162 C 363 195 356 207 416 218 Q 446 223 433 250 C 414 291 402 297 353 297 Q 316 297 314 327 C 305 297 320 285 353 285 C 392 285 405 280 415 258 C 395 254 389 237 401 224 C 359 216 352 214 342 196 Q 319 149 262 140 Z M 314 207 a 10 10 0 1 0 -20 0 a 10 10 0 1 0 20 0 Z M 139 540 Q 146 477 197 446 Q 292 399 314 327 Q 390 359 396 446 Q 409 490 414 540 Z',
  'M 149 325 C 108 320 94 386 46 394 Q 65 400 78 397 L 74 411 C 121 401 134 363 157 348 Z',
  'M 143 320 C 106 301 76 362 23 332 L 39 357 L 27 371 C 80 390 108 342 146 351 Z',
  'M 150 311 C 194 329 263 343 311 312 Q 319 307 324 317 Q 330 332 330 343 C 314 376 214 387 139 347 Z',
  'M 132 309 C 123 318 119 337 124 345 Q 130 354 147 357 Q 157 359 161 347 L 168 325 Q 170 318 161 312 Q 142 303 132 309 Z',
] as const

const BRAND_MARK_SMALL = [
  'M 70 540 L 76 453 C 82 356 112 262 160 195 C 140 162 190 65 213 54 Q 220 50 224 59 Q 242 94 252 146 C 298 152 332 183 332 220 Q 332 245 300 253 C 247 265 251 284 203 303 L 215 286 Q 188 303 164 341 Q 146 372 134 446 L 122 540 Z M 272 120 Q 291 107 330 107 C 351 107 369 129 379 149 C 389 170 372 173 342 162 C 363 195 356 207 416 218 Q 446 223 433 250 C 414 291 402 297 353 297 Q 316 297 314 327 C 300 296 316 277 353 277 C 390 277 400 273 409 258 C 395 254 389 237 401 224 C 359 216 352 214 342 196 Q 319 149 272 120 Z M 319 207 a 15 15 0 1 0 -30 0 a 15 15 0 1 0 30 0 Z M 139 540 Q 146 477 197 446 Q 292 399 314 327 Q 390 359 396 446 Q 409 490 414 540 Z',
  'M 149 325 C 108 320 94 386 46 394 L 71 414 C 121 401 134 363 157 348 Z',
  'M 143 320 C 106 301 76 362 23 332 L 27 375 C 80 390 108 342 146 351 Z',
  'M 150 302 C 194 329 263 343 311 312 Q 319 307 324 317 Q 330 332 330 343 C 314 385 214 399 139 347 Z',
  'M 132 309 C 123 318 119 337 124 345 Q 130 354 147 357 Q 157 359 161 347 L 168 325 Q 170 318 161 312 Q 142 303 132 309 Z',
] as const


export function BrandMark({ size = 22, className = 'brand-mark' }: { size?: number; className?: string }) {
  const clipId = useId()
  const isSmall = size <= 32
  const mark = isSmall ? BRAND_MARK_SMALL : BRAND_MARK_REGULAR
  return (
    <svg className={className} style={{ width: size, height: size }} viewBox="0 0 512 512" width={size} height={size} aria-hidden="true">
      <defs>
        <clipPath id={clipId}>
          <rect width="512" height="512" rx="112" />
        </clipPath>
      </defs>
      <g clipPath={`url(#${clipId})`}>
        <rect width="512" height="512" rx="112" fill="#FFFFFF" />
        <g transform="translate(1 -7) scale(1.105)">
          <path fill="#16181D" fillRule="evenodd" d={mark[0]} />
          <path fill="#204588" d={mark[1]} />
          <path fill="#3769C4" d={mark[2]} />
          <path fill="#3264BE" d={mark[3]} />
          <path fill="#2754A6" d={mark[4]} />
        </g>
      </g>
      {isSmall ? (
        <rect x="9" y="9" width="494" height="494" rx="103" fill="none" stroke="#16181D" strokeOpacity="0.18" strokeWidth={18} />
      ) : (
        <rect x="6" y="6" width="500" height="500" rx="106" fill="none" stroke="#16181D" strokeOpacity="0.14" strokeWidth={12} />
      )}
    </svg>
  )
}
