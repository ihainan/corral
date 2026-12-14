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
