// Pure keyboard navigation, typeahead, and viewport-clamped popover geometry
// for ListboxSelect.

export interface ListboxNavOption {
  text: string
  disabled?: boolean
}

export function findFirstEnabledIndex(options: readonly ListboxNavOption[]): number {
  for (let i = 0; i < options.length; i++) {
    if (!options[i].disabled) return i
  }
  return -1
}

export function findLastEnabledIndex(options: readonly ListboxNavOption[]): number {
  for (let i = options.length - 1; i >= 0; i--) {
    if (!options[i].disabled) return i
  }
  return -1
}

export function findNextEnabledIndex(
  options: readonly ListboxNavOption[],
  currentIndex: number,
  delta: 1 | -1,
): number {
  const n = options.length
  if (n === 0) return -1
  const start = currentIndex < 0 || currentIndex >= n ? (delta > 0 ? -1 : n) : currentIndex
  for (let step = 1; step <= n; step++) {
    const idx = ((start + delta * step) % n + n) % n
    if (!options[idx].disabled) return idx
  }
  return -1
}

// Typeahead search (first-letter jump & multi-character prefix match):
// - When `cycleFromCurrent` is true (e.g. pressing the same single character
//   repeatedly), search starts after `currentIndex` and wraps around.
// - Otherwise search starts at `currentIndex` (or 0 if none) so typing "ho"
//   keeps the current match "Home Services" instead of skipping past it.
export function findTypeaheadMatch(
  options: readonly ListboxNavOption[],
  currentIndex: number,
  query: string,
  cycleFromCurrent = false,
): number {
  const q = query.trim().toLowerCase()
  if (!q || options.length === 0) return -1
  const n = options.length
  const start = cycleFromCurrent
    ? (currentIndex + 1 + n) % n
    : currentIndex >= 0 && currentIndex < n
      ? currentIndex
      : 0
  for (let step = 0; step < n; step++) {
    const idx = (start + step) % n
    const opt = options[idx]
    if (opt.disabled) continue
    if (opt.text.trim().toLowerCase().startsWith(q)) return idx
  }
  return -1
}

export interface PopoverAnchor {
  top: number
  bottom: number
  left: number
  right: number
  width: number
}

export interface ViewportRect {
  top: number
  left: number
  width: number
  height: number
}

export interface PopoverPlacement {
  top: number
  left: number
  width: number
  maxHeight: number
  placement: 'below' | 'above'
}

export function computePopoverPosition(
  anchor: PopoverAnchor,
  contentHeight: number,
  viewport: ViewportRect,
  opts?: { gap?: number; margin?: number; capHeight?: number },
): PopoverPlacement {
  const gap = opts?.gap ?? 6
  const margin = opts?.margin ?? 8
  const capHeight = opts?.capHeight ?? 320

  const maxW = Math.max(120, viewport.width - margin * 2)
  const width = Math.min(Math.max(anchor.width, 180), maxW)
  const left = Math.min(
    Math.max(viewport.left + margin, anchor.left),
    viewport.left + viewport.width - width - margin,
  )

  const below = Math.max(0, viewport.top + viewport.height - anchor.bottom - margin - gap)
  const above = Math.max(0, anchor.top - viewport.top - margin - gap)
  const desired = Math.min(Math.max(contentHeight, 44), capHeight)
  const down = desired <= below || below >= above
  const avail = down ? below : above
  const maxHeight = Math.max(96, Math.min(capHeight, avail))
  const shownH = Math.min(Math.max(contentHeight, 44), maxHeight)

  const rawTop = down ? anchor.bottom + gap : anchor.top - gap - shownH
  const minTop = viewport.top + margin
  const maxTop = Math.max(minTop, viewport.top + viewport.height - shownH - margin)
  const top = Math.min(Math.max(minTop, rawTop), maxTop)

  return {
    top: Math.round(top),
    left: Math.round(left),
    width: Math.round(width),
    maxHeight: Math.round(maxHeight),
    placement: down ? 'below' : 'above',
  }
}
