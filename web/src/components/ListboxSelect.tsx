// Reusable accessible select dropdown with a custom listbox (ARIA Select-Only
// Combobox on desktop/tablet, bottom-sheet Dialog listbox on touch/narrow
// phones so soft keyboards and viewport edges never cover the list).
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronDown } from 'lucide-react'
import { t } from '../i18n'
import { CLOSE_MENUS, Dialog, isCoarse, leaveField, swallowNextClick, useLayer } from './ui'
import {
  computePopoverPosition,
  findFirstEnabledIndex,
  findLastEnabledIndex,
  findNextEnabledIndex,
  findTypeaheadMatch,
  type PopoverPlacement,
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

function shouldUseSheet(): boolean {
  if (typeof window === 'undefined') return false
  return isCoarse() || window.innerWidth <= 520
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
  onChange,
}: ListboxSelectProps<T>) {
  const uid = useId().replace(/[^a-zA-Z0-9_-]/g, '')
  const listId = `lb-${uid}-list`
  const optId = (idx: number) => `lb-${uid}-opt-${idx}`

  const triggerRef = useRef<HTMLButtonElement>(null)
  const [open, setOpen] = useState(false)
  const [sheet, setSheet] = useState(false)
  const [anchor, setAnchor] = useState<DOMRect | null>(null)
  const [activeIdx, setActiveIdx] = useState(-1)

  const typeBufRef = useRef('')
  const typeTimerRef = useRef<number | null>(null)

  const clearTypeahead = useCallback(() => {
    typeBufRef.current = ''
    if (typeTimerRef.current !== null) {
      window.clearTimeout(typeTimerRef.current)
      typeTimerRef.current = null
    }
  }, [])

  useEffect(() => () => clearTypeahead(), [clearTypeahead])

  const selectedIdx = options.findIndex((o) => o.value === value)
  const selectedOption = selectedIdx >= 0 ? options[selectedIdx] : null

  const close = useCallback(
    (refocus = false) => {
      setOpen(false)
      setAnchor(null)
      clearTypeahead()
      if (refocus) triggerRef.current?.focus()
    },
    [clearTypeahead],
  )

  const openMenu = useCallback(
    (initialIdx?: number) => {
      if (disabled) return
      const useSheet = shouldUseSheet()
      if (useSheet) leaveField()
      const rect = triggerRef.current?.getBoundingClientRect() ?? null
      const fallback =
        selectedIdx >= 0 && !options[selectedIdx]?.disabled
          ? selectedIdx
          : findFirstEnabledIndex(options)
      setActiveIdx(initialIdx !== undefined && initialIdx >= 0 ? initialIdx : fallback)
      setSheet(useSheet)
      setAnchor(rect)
      setOpen(true)
    },
    [disabled, options, selectedIdx],
  )

  const commit = useCallback(
    (nextVal: T) => {
      close(true)
      if (nextVal !== value) onChange(nextVal)
    },
    [close, onChange, value],
  )

  // Keep activeIdx valid if options change while open.
  useEffect(() => {
    if (!open) return
    if (activeIdx >= 0 && activeIdx < options.length && !options[activeIdx].disabled) return
    const next =
      selectedIdx >= 0 && !options[selectedIdx]?.disabled
        ? selectedIdx
        : findFirstEnabledIndex(options)
    setActiveIdx(next)
  }, [open, activeIdx, options, selectedIdx])

  useEffect(() => {
    if (!open || !sheet || activeIdx < 0) return
    document.getElementById(optId(activeIdx))?.scrollIntoView?.({ block: 'nearest' })
  }, [open, sheet, activeIdx])

  const runTypeahead = useCallback(
    (char: string, applyDirectly: boolean) => {
      const ch = char.toLowerCase()
      const prev = typeBufRef.current
      const repeatingSame = prev.length === 1 && prev === ch
      const nextBuf = repeatingSame ? ch : prev + ch
      typeBufRef.current = nextBuf
      if (typeTimerRef.current !== null) window.clearTimeout(typeTimerRef.current)
      typeTimerRef.current = window.setTimeout(() => {
        typeBufRef.current = ''
        typeTimerRef.current = null
      }, 650)

      const cur = applyDirectly ? selectedIdx : activeIdx
      let idx = findTypeaheadMatch(options, cur, nextBuf, repeatingSame || applyDirectly)
      if (idx < 0 && nextBuf.length > 1) {
        typeBufRef.current = ch
        idx = findTypeaheadMatch(options, cur, ch, true)
      }
      if (idx >= 0) {
        if (applyDirectly) {
          const opt = options[idx]
          if (opt && !opt.disabled && opt.value !== value) onChange(opt.value)
        } else {
          setActiveIdx(idx)
        }
      }
    },
    [activeIdx, onChange, options, selectedIdx, value],
  )

  const handleOpenKeyDown = useCallback(
    (e: ReactKeyboardEvent<HTMLElement>) => {
      if (e.nativeEvent.isComposing) return
      if (e.key === 'ArrowDown') {
        e.preventDefault()
        setActiveIdx((cur) => findNextEnabledIndex(options, cur, 1))
        return
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault()
        setActiveIdx((cur) => findNextEnabledIndex(options, cur, -1))
        return
      }
      if (e.key === 'Home') {
        e.preventDefault()
        setActiveIdx(findFirstEnabledIndex(options))
        return
      }
      if (e.key === 'End') {
        e.preventDefault()
        setActiveIdx(findLastEnabledIndex(options))
        return
      }
      if (e.key === 'Enter' || (e.key === ' ' && !typeBufRef.current)) {
        e.preventDefault()
        if (activeIdx >= 0 && options[activeIdx] && !options[activeIdx].disabled) {
          commit(options[activeIdx].value)
        } else {
          close(true)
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
        close(false)
        return
      }
      if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
        e.preventDefault()
        runTypeahead(e.key, false)
      }
    },
    [activeIdx, close, commit, options, runTypeahead],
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
            (opt.disabled ? ' is-disabled' : '')
          }
          onMouseDown={(e) => e.preventDefault()}
          onMouseEnter={() => !opt.disabled && setActiveIdx(idx)}
          onClick={() => !opt.disabled && commit(opt.value)}
        >
          <span className="listbox-select-opt-body">{opt.render ?? opt.text}</span>
          <span className="listbox-select-opt-check" aria-hidden="true">
            {isSelected && <Check size={15} />}
          </span>
        </div>
      )
    })

  return (
    <>
      <button
        ref={triggerRef}
        id={id}
        type="button"
        role="combobox"
        className={'input listbox-select-trigger' + (className ? ' ' + className : '')}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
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
          className="listbox-select-sheet"
          pinFocus={`#${listId}`}
        >
          <div className="handle" aria-hidden="true" />
          <div className="sheet-heading">{label}</div>
          <div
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
          <button type="button" className="btn btn-block" onClick={() => close(false)}>
            {t('common.cancel')}
          </button>
        </Dialog>
      )}

      {open && !sheet && anchor && (
        <ListboxPopover
          listId={listId}
          label={label}
          anchor={anchor}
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
  activeId,
  trigger,
  onClose,
  children,
}: {
  listId: string
  label: string
  anchor: DOMRect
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

  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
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
  }, [anchor])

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
      if (outside(e.target)) onCloseRef.current(false)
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
    document.body,
  )
}
