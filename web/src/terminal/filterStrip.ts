// Shared horizontal filter-strip controller used by AgentList (Conversation.tsx)
// for edge alpha-fade classes and keyboard-focus reveal.

export interface HorizontalFadeState {
  left: boolean
  right: boolean
}

// Determines which edges of a horizontally scrollable filter strip should show
// a soft alpha fade mask. Returns both false whenever content fits without
// overflow; otherwise shows left fade once scrolled past 1px and right fade
// until within 1px of the trailing edge.
export function computeHorizontalFade(
  scrollLeft: number,
  clientWidth: number,
  scrollWidth: number,
): HorizontalFadeState {
  if (scrollWidth <= clientWidth + 1) return { left: false, right: false }
  return {
    left: scrollLeft > 1,
    right: scrollLeft + clientWidth < scrollWidth - 1,
  }
}

export function filterFadeClassName(state: HorizontalFadeState): string {
  return (state.left ? ' fade-l' : '') + (state.right ? ' fade-r' : '')
}

// Updates `fade-l` / `fade-r` classes on a filter-strip container directly from
// its current scroll geometry, returning the computed fade state.
export function syncFilterStripFade(el: HTMLElement): HorizontalFadeState {
  const state = computeHorizontalFade(el.scrollLeft, el.clientWidth, el.scrollWidth)
  el.classList.toggle('fade-l', state.left)
  el.classList.toggle('fade-r', state.right)
  return state
}

// Reveals a focused filter chip inside its horizontal scroll strip so keyboard
// Tab / arrow navigation never leaves the focused chip under an edge fade mask
// or outside the visible bounds (paired with CSS `scroll-padding-inline`).
export function revealFocusedFilterChip(target: EventTarget | null): boolean {
  const chip = (target as HTMLElement | null)?.closest?.('.convo-host-chip') as HTMLElement | null
  if (!chip || typeof chip.scrollIntoView !== 'function') return false
  chip.scrollIntoView({ inline: 'nearest', block: 'nearest' })
  return true
}

// Attaches passive scroll, ResizeObserver (container + direct group children),
// and optional focusin reveal listeners to a `.convo-host-filters` strip.
// When `onFadeChange` is provided (e.g. React state in AgentList), fade classes
// are reported through the callback instead of mutating classList directly.
export function attachFilterStrip(
  el: HTMLElement,
  opts?: {
    onFadeChange?: (fadeClass: string, state: HorizontalFadeState) => void
    listenFocus?: boolean
  },
): () => void {
  let lastClass: string | null = null
  const update = () => {
    const state = computeHorizontalFade(el.scrollLeft, el.clientWidth, el.scrollWidth)
    const nextClass = filterFadeClassName(state)
    if (opts?.onFadeChange) {
      if (nextClass !== lastClass) {
        lastClass = nextClass
        opts.onFadeChange(nextClass, state)
      }
    } else {
      el.classList.toggle('fade-l', state.left)
      el.classList.toggle('fade-r', state.right)
    }
  }
  const onFocusIn = (ev: FocusEvent) => {
    if (revealFocusedFilterChip(ev.target)) update()
  }
  update()
  el.addEventListener('scroll', update, { passive: true })
  if (opts?.listenFocus) el.addEventListener('focusin', onFocusIn)
  const ro = new ResizeObserver(update)
  ro.observe(el)
  for (const child of el.children) ro.observe(child)
  return () => {
    el.removeEventListener('scroll', update)
    if (opts?.listenFocus) el.removeEventListener('focusin', onFocusIn)
    ro.disconnect()
  }
}
