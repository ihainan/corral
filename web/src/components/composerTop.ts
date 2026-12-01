import { onNavigate } from '../router'

// Live tracker for the top edge of bottom input areas (.convo-dock, .composer,
// .keybar). Writes --composer-top on :root (documentElement) via ResizeObserver
// so in-page alerts sit directly above the active composer/keybar without
// hardcoded top offsets.

const tracked = new Set<HTMLElement>()
let observer: ResizeObserver | null = null
let listening = false
let offNav: (() => void) | null = null

export function updateComposerTop() {
  if (typeof document === 'undefined' || typeof window === 'undefined') return
  const vw = window.innerWidth
  const rightZoneLeft = vw >= 760 ? vw - 384 : 0
  let top = Infinity
  for (const el of tracked) {
    if (!el.isConnected) continue
    // A tab kept in the back (.term-root.inactive) is visibility:hidden but
    // keeps its size and place: it must not decide where alerts sit.
    if (el.closest('[inert]') || window.getComputedStyle(el).visibility === 'hidden') continue
    const r = el.getBoundingClientRect()
    if (r.height <= 0 || r.width <= 0 || r.bottom <= 0) continue
    if (r.right <= rightZoneLeft) continue
    if (r.top < top) top = r.top
  }
  const root = document.documentElement
  if (Number.isFinite(top)) {
    root.style.setProperty('--composer-top', `${Math.max(0, Math.round(top))}px`)
  } else {
    root.style.removeProperty('--composer-top')
  }
}

function startListeners() {
  if (listening || typeof window === 'undefined') return
  listening = true
  window.addEventListener('resize', updateComposerTop)
  window.visualViewport?.addEventListener('resize', updateComposerTop)
  window.visualViewport?.addEventListener('scroll', updateComposerTop)
  // (On a tab switch the URL changes before React swaps which tab is shown:
  // measure again once that has been drawn.)
  offNav = onNavigate(() => {
    updateComposerTop()
    window.requestAnimationFrame(() => window.requestAnimationFrame(updateComposerTop))
  })
}

function stopListeners() {
  if (!listening || typeof window === 'undefined') return
  listening = false
  window.removeEventListener('resize', updateComposerTop)
  window.visualViewport?.removeEventListener('resize', updateComposerTop)
  window.visualViewport?.removeEventListener('scroll', updateComposerTop)
  offNav?.()
  offNav = null
}

function getObserver(): ResizeObserver | null {
  if (observer || typeof ResizeObserver === 'undefined') return observer
  observer = new ResizeObserver(updateComposerTop)
  return observer
}

// trackComposerElement observes el with ResizeObserver and keeps
// --composer-top updated until the returned cleanup function runs.
// Works both inside useEffect and as a React 19 callback ref.
export function trackComposerElement(el: HTMLElement | null): (() => void) | undefined {
  if (!el) return undefined
  tracked.add(el)
  startListeners()
  getObserver()?.observe(el)
  updateComposerTop()
  return () => {
    tracked.delete(el)
    observer?.unobserve(el)
    if (tracked.size === 0) {
      stopListeners()
    }
    updateComposerTop()
  }
}
