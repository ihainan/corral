export type PopoverSide = 'left' | 'right'

export interface HorizontalAnchor {
  left: number
  right: number
}

export interface PlacePopoverLeftOptions {
  /** Minimum clearance from viewport edges in px (default: 8). */
  margin?: number
  /** Previously chosen alignment side while the popover stays open; kept unless it no longer fits. */
  lockedSide?: PopoverSide | null
}

export interface PopoverLeftResult {
  left: number
  side: PopoverSide
}

// Compute the horizontal `left` coordinate for a button-anchored popover so it
// expands from the side of the button toward the interior of the viewport:
// - Anchor center in the left half of the viewport: align left edges (`anchor.left`).
// - Anchor center in the right half of the viewport: align right edges (`anchor.right - width`).
// - If the chosen side would come within `margin` px of either viewport edge,
//   switch to the opposite side if that side fits cleanly.
// - If neither side fits, clamp the chosen side inside `[viewportLeft + margin, viewportRight - margin]`
//   (falling back to `viewportLeft + margin` when the popover is wider than the available viewport).
// - When `lockedSide` is supplied (e.g. content widens asynchronously while open),
//   keep that side unless it no longer fits so the popover does not jump horizontally.
export function placePopoverLeft(
  anchor: HorizontalAnchor,
  width: number,
  viewportLeft: number,
  viewportRight: number,
  options?: PlacePopoverLeftOptions,
): PopoverLeftResult {
  const margin = options?.margin ?? 8
  const minLeft = viewportLeft + margin
  const maxRight = viewportRight - margin
  const maxLeft = Math.max(minLeft, maxRight - width)
  const clamp = (x: number) => Math.min(Math.max(minLeft, x), maxLeft)

  const anchorCenter = (anchor.left + anchor.right) / 2
  const viewportCenter = (viewportLeft + viewportRight) / 2
  const naturalSide: PopoverSide = anchorCenter <= viewportCenter ? 'left' : 'right'
  const chosenSide: PopoverSide = options?.lockedSide ?? naturalSide
  const otherSide: PopoverSide = chosenSide === 'left' ? 'right' : 'left'

  const leftFor = (side: PopoverSide) => (side === 'left' ? anchor.left : anchor.right - width)
  const fits = (pos: number) => pos >= minLeft && pos + width <= maxRight

  const chosenPos = leftFor(chosenSide)
  if (fits(chosenPos)) {
    return { left: chosenPos, side: chosenSide }
  }

  const otherPos = leftFor(otherSide)
  if (fits(otherPos)) {
    return { left: otherPos, side: otherSide }
  }

  return { left: clamp(chosenPos), side: chosenSide }
}

// Decide whether a capture-phase `scroll` event on `window` should dismiss a
// floating overlay anchored to `anchor`.
//
// Only scrolls that can actually move `anchor` on screen dismiss the overlay:
// - The document / window / document scrolling element scrolled.
// - A strict ancestor of `anchor` scrolled.
//
// Scrolls inside the overlay itself (`popover`), inside `anchor` itself, or on
// any unrelated element (e.g. a sibling <input> resetting `scrollLeft` on blur,
// a background sidebar list, or a conversation pane auto-scrolling to bottom)
// do not move `anchor` and must not dismiss the overlay.
export function shouldCloseOnScroll(
  target: EventTarget | null,
  anchor: Node | null,
  popover?: Node | null,
): boolean {
  if (!target) return false
  if (popover && typeof (popover as Node).contains === 'function') {
    if (target === popover) return false
    try {
      if ((popover as Node).contains(target as Node)) return false
    } catch {
      // Non-Node EventTarget (e.g. window)
    }
  }
  const doc =
    anchor?.ownerDocument ??
    popover?.ownerDocument ??
    (typeof document !== 'undefined' ? document : null)
  const win = doc?.defaultView ?? (typeof window !== 'undefined' ? window : null)
  if (
    target === win ||
    target === doc ||
    (doc !== null &&
      (target === doc.scrollingElement ||
        target === doc.documentElement ||
        target === doc.body))
  ) {
    return true
  }
  if (anchor && target !== anchor && typeof (target as Node).contains === 'function') {
    try {
      return (target as Node).contains(anchor)
    } catch {
      return false
    }
  }
  return false
}
