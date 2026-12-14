// Reusable accessible select dropdown with a custom listbox (ARIA Select-Only
// Combobox on desktop/tablet portaled inside the active modal dialog when
// opened inside one, and a bottom-sheet Dialog listbox on touch/narrow phones
// so soft keyboards and viewport edges never cover the list).
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronDown } from 'lucide-react'
import { t } from '../i18n'
import { CLOSE_MENUS, Dialog, leaveField, swallowNextClick, useLayer, useMedia } from './ui'
import { shouldCloseOnScroll } from './popoverScroll'
import {
  computePopoverPosition,
  findFirstEnabledIndex,
  findLastEnabledIndex,
  findNextEnabledIndex,
  resolveActiveValue,
  stepTypeahead,
  TYPEAHEAD_WINDOW_MS,
  type PopoverPlacement,
  type TypeaheadState,
  type ViewportRect,
} from './listboxSelectLogic'

export interface ListboxOption<T extends string = string> {
  value: T
  /** Plain-text label used for typeahead (first-letter jump) and accessibility. */
  text: string
  /** Optional rich content rendered inside each option row (and trigger unless renderTrigger is given). */
  render?: ReactNode
  /** Optional trigger content override when different from option row rendering. */
  renderTrigger?: ReactNode
  disabled?: boolean
  title?: string
  /** Optional top divider separating this option from the options above it. */
  separator?: boolean
}

export interface ListboxSelectProps<T extends string = string> {
  id?: string
  label: string
  labelledBy?: string
  value: T
  options: readonly ListboxOption<T>[]
  placeholder?: string
  disabled?: boolean
  invalid?: boolean
  className?: string
  /** Fallback focus target if the trigger unmounts immediately after selection. */
  fallbackFocus?: () => HTMLElement | null
  onChange: (value: T) => void
}

function readViewport(): ViewportRect {
  const vv = typeof window !== 'undefined' ? window.visualViewport : null
  if (vv && (vv.scale ?? 1) <= 1.01) {
    return { top: vv.offsetTop, left: vv.offsetLeft, width: vv.width, height: vv.height }
  }
  return {
    top: 0,
    left: 0,
    width: typeof window !== 'undefined' ? window.innerWidth : 1024,
    height: typeof window !== 'undefined' ? window.innerHeight : 768,
  }
}

export function ListboxSelect<T extends string = string>({
  id,
  label,
  labelledBy,
  value,
  options,
  placeholder,
  disabled,
  invalid,
  className,
  fallbackFocus,
  onChange,
}: ListboxSelectProps<T>) {
  const uid = useId().replace(/[^a-zA-Z0-9_-]/g, '')
  const listId = `lb-${uid}-list`
  const sheetDialogId = `lb-${uid}-sheet`
  const optId = (idx: number) => `lb-${uid}-opt-${idx}`

  const coarse = useMedia('(pointer: coarse)')
  const narrow = useMedia('(max-width: 520px)')
  const useSheetMode = coarse || narrow

  const triggerRef = useRef<HTMLButtonElement>(null)
  const sheetListRef = useRef<HTMLDivElement>(null)
  const fallbackFocusRef = useRef(fallbackFocus)
  fallbackFocusRef.current = fallbackFocus

  const [open, setOpen] = useState(false)
  const [sheet, setSheet] = useState(false)
  const [anchor, setAnchor] = useState<DOMRect | null>(null)
  const [portalTarget, setPortalTarget] = useState<HTMLElement | null>(null)
  // Track highlighted option by its stable value (never its array index) so
  // live list refreshes cannot silently shift Enter onto a different option.
  const [activeValue, setActiveValue] = useState<T | null>(null)

  const typeStateRef = useRef<TypeaheadState>({ buffer: '', lastAt: 0 })
  const typeTimerRef = useRef<number | null>(null)
  // Synchronous selected value ref so rapid multi-char keystrokes before React
  // commits still match against the latest committed selection.
  const committedValueRef = useRef<T>(value)
  committedValueRef.current = value

  const clearTypeahead = useCallback(() => {
    typeStateRef.current = { buffer: '', lastAt: 0 }
    if (typeTimerRef.current !== null) {
      window.clearTimeout(typeTimerRef.current)
      typeTimerRef.current = null
    }
  }, [])

  useEffect(() => () => clearTypeahead(), [clearTypeahead])

  const selectedIdx = options.findIndex((o) => o.value === value)
  const selectedOption = selectedIdx >= 0 ? options[selectedIdx] : null

  const resolvedActiveValue = resolveActiveValue(options, activeValue)
  const activeIdx =
    resolvedActiveValue !== null
      ? options.findIndex((o) => o.value === resolvedActiveValue && !o.disabled)
      : -1

  // Clear activeValue if the previously highlighted option disappeared or became disabled.
  useEffect(() => {
    if (!open) return
    if (activeValue !== resolvedActiveValue) {
      setActiveValue(resolvedActiveValue)
    }
  }, [open, activeValue, resolvedActiveValue])

  const restoreTriggerOrFallback = useCallback(() => {
    const tryFocus = () => {
      const trig = triggerRef.current
      if (trig && trig.isConnected) {
        trig.focus()
        return
      }
      const fb = fallbackFocusRef.current?.()
      if (fb && fb.isConnected) fb.focus()
    }
    tryFocus()
    // Re-check after React commits in case selecting the sole remaining option
    // unmounted the trigger in the same update.
    queueMicrotask(() => {
      const active = typeof document !== 'undefined' ? document.activeElement : null
      const trig = triggerRef.current
      if (trig && trig.isConnected) {
        if (active !== trig) trig.focus()
        return
      }
      if (!active || active === document.body || active === document.documentElement || !active.isConnected) {
        const fb = fallbackFocusRef.current?.()
        if (fb && fb.isConnected) fb.focus()
      }
    })
  }, [])

  const close = useCallback(
    (refocus = false) => {
      setOpen(false)
      setAnchor(null)
      setPortalTarget(null)
      setActiveValue(null)
      clearTypeahead()
      if (refocus) restoreTriggerOrFallback()
    },
    [clearTypeahead, restoreTriggerOrFallback],
  )

  const openMenu = useCallback(
    (initialIdx?: number) => {
      if (disabled) return
      if (useSheetMode) leaveField()
      const trig = triggerRef.current
      const rect = trig?.getBoundingClientRect() ?? null
      const modalHost = trig?.closest<HTMLElement>('[aria-modal="true"]') ?? null
      const fallbackIdx =
        selectedIdx >= 0 && !options[selectedIdx]?.disabled
          ? selectedIdx
          : findFirstEnabledIndex(options)
      const targetIdx = initialIdx !== undefined && initialIdx >= 0 ? initialIdx : fallbackIdx
      setActiveValue(targetIdx >= 0 && options[targetIdx] && !options[targetIdx].disabled ? options[targetIdx].value : null)
      setSheet(useSheetMode)
      setAnchor(rect)
      setPortalTarget(modalHost)
      setOpen(true)
    },
    [disabled, options, selectedIdx, useSheetMode],
  )

  const commitValue = useCallback(
    (nextVal: T) => {
      if (nextVal !== committedValueRef.current) {
        committedValueRef.current = nextVal
        onChange(nextVal)
      }
    },
    [onChange],
  )

  const commit = useCallback(
    (nextVal: T) => {
      close(true)
      commitValue(nextVal)
    },
    [close, commitValue],
  )

  // Focus sheet listbox on open and scroll active option into view.
  useEffect(() => {
    if (!open || !sheet) return
    sheetListRef.current?.focus({ preventScroll: true })
  }, [open, sheet])

  useEffect(() => {
    if (!open || !sheet || activeIdx < 0) return
    document.getElementById(optId(activeIdx))?.scrollIntoView?.({ block: 'nearest' })
  }, [open, sheet, activeIdx])

  const runTypeahead = useCallback(
    (char: string, applyDirectly: boolean) => {
      const now = Date.now()
      const curIdx = applyDirectly
        ? options.findIndex((o) => o.value === committedValueRef.current)
        : activeIdx
      const { nextIndex, nextState } = stepTypeahead(
        options,
        curIdx,
        char,
        typeStateRef.current,
        now,
        TYPEAHEAD_WINDOW_MS,
      )
      typeStateRef.current = nextState
      if (typeTimerRef.current !== null) window.clearTimeout(typeTimerRef.current)
      typeTimerRef.current = window.setTimeout(() => {
        typeStateRef.current = { buffer: '', lastAt: 0 }
        typeTimerRef.current = null
      }, TYPEAHEAD_WINDOW_MS)

      if (nextIndex >= 0) {
        const opt = options[nextIndex]
        if (opt && !opt.disabled) {
          if (applyDirectly) {
            commitValue(opt.value)
          } else {
            setActiveValue(opt.value)
          }
        }
      }
    },
    [activeIdx, commitValue, options],
  )

  const handleOpenKeyDown = useCallback(
    (e: ReactKeyboardEvent<HTMLElement>) => {
      if (e.nativeEvent.isComposing) return
      if (e.key === 'ArrowDown') {
        e.preventDefault()
        const nextIdx = findNextEnabledIndex(options, activeIdx, 1)
        setActiveValue(nextIdx >= 0 ? options[nextIdx].value : null)
        return
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault()
        const nextIdx = findNextEnabledIndex(options, activeIdx, -1)
        setActiveValue(nextIdx >= 0 ? options[nextIdx].value : null)
        return
      }
      if (e.key === 'Home') {
        e.preventDefault()
        const nextIdx = findFirstEnabledIndex(options)
        setActiveValue(nextIdx >= 0 ? options[nextIdx].value : null)
        return
      }
      if (e.key === 'End') {
        e.preventDefault()
        const nextIdx = findLastEnabledIndex(options)
        setActiveValue(nextIdx >= 0 ? options[nextIdx].value : null)
        return
      }
      if (e.key === 'Enter' || (e.key === ' ' && !typeStateRef.current.buffer)) {
        e.preventDefault()
        if (activeIdx >= 0 && options[activeIdx] && !options[activeIdx].disabled) {
          commit(options[activeIdx].value)
        }
        return
      }
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        close(true)
        return
      }
      if (e.key === 'Tab') {
        // In popover mode, Tab closes the dropdown and moves focus on.
        // In modal sheet mode, let Dialog's focus trap cycle Tab to the Cancel button.
        if (!sheet) close(false)
        return
      }
      if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
        e.preventDefault()
        runTypeahead(e.key, false)
      }
    },
    [activeIdx, close, commit, options, runTypeahead, sheet],
  )

  const onTriggerKeyDown = (e: ReactKeyboardEvent<HTMLButtonElement>) => {
    if (disabled || e.nativeEvent.isComposing) return
    if (open && !sheet) {
      handleOpenKeyDown(e)
      return
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      openMenu(selectedIdx >= 0 ? selectedIdx : findFirstEnabledIndex(options))
      return
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault()
      openMenu(selectedIdx >= 0 ? selectedIdx : findLastEnabledIndex(options))
      return
    }
    if (e.key === 'Home') {
      e.preventDefault()
      const idx = findFirstEnabledIndex(options)
      if (idx >= 0) commitValue(options[idx].value)
      return
    }
    if (e.key === 'End') {
      e.preventDefault()
      const idx = findLastEnabledIndex(options)
      if (idx >= 0) commitValue(options[idx].value)
      return
    }
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      openMenu()
      return
    }
    if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault()
      runTypeahead(e.key, true)
    }
  }

  const triggerOf = useCallback(() => triggerRef.current, [])
  const fallbackOf = useCallback(() => fallbackFocusRef.current?.() ?? null, [])

  const renderOptions = (inSheet: boolean) =>
    options.map((opt, idx) => {
      const isSelected = opt.value === value
      const isActive = idx === activeIdx
      return (
        <div
          key={opt.value}
          id={optId(idx)}
          role="option"
          aria-selected={isSelected}
          aria-disabled={opt.disabled || undefined}
          title={opt.title ?? opt.text}
          className={
            'listbox-select-opt' +
            (inSheet ? ' is-sheet' : '') +
            (isActive ? ' is-active' : '') +
            (isSelected ? ' is-selected' : '') +
            (opt.disabled ? ' is-disabled' : '') +
            (opt.separator && idx > 0 ? ' has-sep' : '')
          }
          onMouseDown={(e) => e.preventDefault()}
          onMouseEnter={() => !opt.disabled && setActiveValue(opt.value)}
          onClick={() => !opt.disabled && commit(opt.value)}
        >
          <span className="listbox-select-opt-body">{opt.render ?? opt.text}</span>
          <span className="listbox-select-opt-check" aria-hidden="true">
            {isSelected && <Check size={15} />}
          </span>
        </div>
      )
    })

  const effectiveSheet = open ? sheet : useSheetMode

  return (
    <>
      <button
        ref={triggerRef}
        id={id}
        type="button"
        role="combobox"
        className={'input listbox-select-trigger' + (className ? ' ' + className : '')}
        aria-haspopup={effectiveSheet ? 'dialog' : 'listbox'}
        aria-expanded={open}
        aria-controls={open ? (sheet ? sheetDialogId : listId) : undefined}
        aria-activedescendant={open && !sheet && activeIdx >= 0 ? optId(activeIdx) : undefined}
        aria-labelledby={labelledBy}
        aria-label={labelledBy ? undefined : label}
        aria-invalid={invalid || undefined}
        disabled={disabled}
        onClick={() => (open ? close(false) : openMenu())}
        onKeyDown={onTriggerKeyDown}
      >
        <span className="listbox-select-val">
          {selectedOption ? (
            selectedOption.renderTrigger ?? selectedOption.render ?? selectedOption.text
          ) : (
            <span className="listbox-select-placeholder">{placeholder ?? ''}</span>
          )}
        </span>
        <ChevronDown size={15} className="listbox-select-caret" aria-hidden="true" />
      </button>

      {open && sheet && (
        <Dialog
          title={label}
          hideTitle
          sheet
          onClose={() => close(false)}
          returnFocus={triggerOf}
          fallbackFocus={fallbackOf}
          className="listbox-select-sheet"
          dialogProps={{ id: sheetDialogId }}
        >
          <div className="handle" aria-hidden="true" />
          <div className="sheet-heading">{label}</div>
          <div
            ref={sheetListRef}
            id={listId}
            role="listbox"
            tabIndex={0}
            aria-label={label}
            aria-activedescendant={activeIdx >= 0 ? optId(activeIdx) : undefined}
            className="listbox-select-list is-sheet"
            onKeyDown={handleOpenKeyDown}
          >
            {renderOptions(true)}
          </div>
          <button type="button" className="btn btn-block" onClick={() => close(true)}>
            {t('common.cancel')}
          </button>
        </Dialog>
      )}

      {open && !sheet && anchor && (
        <ListboxPopover
          listId={listId}
          label={label}
          anchor={anchor}
          portalTarget={portalTarget}
          activeId={activeIdx >= 0 ? optId(activeIdx) : undefined}
          trigger={triggerOf}
          onClose={(refocus) => close(refocus)}
        >
          {renderOptions(false)}
        </ListboxPopover>
      )}
    </>
  )
}

function ListboxPopover({
  listId,
  label,
  anchor,
  portalTarget,
  activeId,
  trigger,
  onClose,
  children,
}: {
  listId: string
  label: string
  anchor: DOMRect
  portalTarget: HTMLElement | null
  activeId?: string
  trigger: () => HTMLElement | null
  onClose: (refocus: boolean) => void
  children: ReactNode
}) {
  const ref = useRef<HTMLDivElement>(null)
  const isTop = useLayer()
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose
  const triggerRef = useRef(trigger)
  triggerRef.current = trigger
  const isTopRef = useRef(isTop)
  isTopRef.current = isTop

  const [pos, setPos] = useState<PopoverPlacement | null>(null)
  const [mountNode, setMountNode] = useState<HTMLElement | null>(() =>
    portalTarget && portalTarget.isConnected ? null : document.body,
  )

  // Mount inside the active modal dialog at its start (before <form> /
  // .dialog-actions) via an out-of-flow slot so assistive tech keeps the
  // listbox inside [aria-modal="true"] without disturbing sticky-footer
  // `:last-child` selectors.
  useLayoutEffect(() => {
    if (!portalTarget || !portalTarget.isConnected) {
      setMountNode(document.body)
      return
    }
    const slot = document.createElement('div')
    slot.className = 'listbox-select-portal'
    portalTarget.insertBefore(slot, portalTarget.firstChild)
    setMountNode(slot)
    return () => {
      slot.remove()
    }
  }, [portalTarget])

  useLayoutEffect(() => {
    const el = ref.current
    if (!el || !mountNode) return
    const place = () => {
      const curAnchor = triggerRef.current()?.getBoundingClientRect() ?? anchor
      const next = computePopoverPosition(curAnchor, el.scrollHeight, readViewport())
      setPos((p) =>
        p &&
        p.top === next.top &&
        p.left === next.left &&
        p.width === next.width &&
        p.maxHeight === next.maxHeight
          ? p
          : next,
      )
    }
    place()
    const ro = new ResizeObserver(place)
    ro.observe(el)
    const vv = window.visualViewport
    window.addEventListener('resize', place)
    vv?.addEventListener('resize', place)
    vv?.addEventListener('scroll', place)
    return () => {
      ro.disconnect()
      window.removeEventListener('resize', place)
      vv?.removeEventListener('resize', place)
      vv?.removeEventListener('scroll', place)
    }
  }, [anchor, mountNode])

  useEffect(() => {
    if (!activeId) return
    document.getElementById(activeId)?.scrollIntoView?.({ block: 'nearest' })
  }, [activeId])

  useEffect(() => {
    const outside = (target: EventTarget | null) =>
      !ref.current?.contains(target as Node) && !triggerRef.current()?.contains(target as Node)
    const onDown = (e: PointerEvent) => {
      if (!outside(e.target)) return
      if (e.button === 0) swallowNextClick()
      onCloseRef.current(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (!isTopRef.current()) return
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        onCloseRef.current(true)
      }
    }
    const onScroll = (e: Event) => {
      if (shouldCloseOnScroll(e.target, triggerRef.current(), ref.current)) {
        onCloseRef.current(false)
      }
    }
    const onCloseAll = () => onCloseRef.current(false)
    document.addEventListener('pointerdown', onDown, true)
    document.addEventListener('keydown', onKey, true)
    window.addEventListener('scroll', onScroll, true)
    window.addEventListener(CLOSE_MENUS, onCloseAll)
    return () => {
      document.removeEventListener('pointerdown', onDown, true)
      document.removeEventListener('keydown', onKey, true)
      window.removeEventListener('scroll', onScroll, true)
      window.removeEventListener(CLOSE_MENUS, onCloseAll)
    }
  }, [])

  if (!mountNode) return null
  return createPortal(
    <div
      ref={ref}
      id={listId}
      role="listbox"
      aria-label={label}
      className="listbox-select-pop"
      data-placement={pos?.placement}
      style={
        pos
          ? { top: pos.top, left: pos.left, width: pos.width, maxHeight: pos.maxHeight }
          : { top: -9999, left: -9999, width: Math.max(anchor.width, 180) }
      }
    >
      {children}
    </div>,
    mountNode,
  )
}
