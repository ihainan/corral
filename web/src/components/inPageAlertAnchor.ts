import { onNavigate } from '../router'

// Live anchor measurer for the top-right in-page alert capsule.
// Computes the exact top-right corner of the active main content area — below
// headers, tab bars, lineage bars, and top banners, and flush to the right edge
// of the main content region (never hardcoding header heights or dock widths).

export interface MainContentAnchor {
  top: number
  right: number
  left: number
}

export interface AnchorRect {
  top: number
  right: number
  left: number
  bottom: number
  width: number
  height: number
}

// computeTopRightAnchor resolves the top-right corner of the main content area
// from one or more visible content rects (e.g. primary/secondary .convo-body in
// split view). Picks the rightmost pane (and the topmost one when panes are
// stacked vertically) so the capsule always sits below that pane's header/bar
// and inside the main content bounds.
export function computeTopRightAnchor(rects: readonly AnchorRect[], viewportWidth: number): MainContentAnchor {
  const valid = rects.filter((r) => r.width > 0 && r.height > 0 && r.bottom > 0)
  if (!valid.length) return { top: 0, right: 0, left: 0 }

  let maxRight = -Infinity
  let minLeft = Infinity
  for (const r of valid) {
    if (r.right > maxRight) maxRight = r.right
    if (r.left < minLeft) minLeft = r.left
  }

  let bestTop = Infinity
  for (const r of valid) {
    if (r.right >= maxRight - 2 && r.top < bestTop) {
      bestTop = r.top
    }
  }

  return {
    top: Math.max(0, Math.round(Number.isFinite(bestTop) ? bestTop : 0)),
    right: Math.max(0, Math.round(viewportWidth - maxRight)),
    left: Math.max(0, Math.round(Number.isFinite(minLeft) ? minLeft : 0)),
  }
}

// Vertical clearance band occupied by the alert card (10px top gap + ~64px card +
// 10px buffer). Any header/toolbar starting inside [top, top + INPAGE_PILL_BAND_PX)
// pushes `top` strictly below that header so the card never covers header
// inputs or buttons.
export const INPAGE_PILL_BAND_PX = 84

// computeContentPageAnchor resolves the top-right anchor for standard and
// desktop-list pages (Hosts, Keys, Recordings, Users, Audit, Settings,
// HostEdit, Subscriptions, etc.). It starts strictly below every visible
// header/toolbar overlapping the capsule's top band (.desk-bar, .desk-strip,
// .sm-head, .page-head, .page-tools) and stays to the left of any open right
// inspector drawer (.desk-aside).
export function computeContentPageAnchor(
  contentRect: AnchorRect,
  headerRects: readonly AnchorRect[],
  viewportWidth: number,
  asideRect?: AnchorRect | null,
): MainContentAnchor {
  let top = Math.max(0, contentRect.top)
  const visibleHeaders = headerRects
    .filter((h) => h.width > 0 && h.height > 0 && h.bottom > 0)
    .sort((a, b) => a.top - b.top)
  for (const h of visibleHeaders) {
    if (h.top < top + INPAGE_PILL_BAND_PX && h.bottom > top) {
      top = h.bottom
    }
  }
  let rightEdge = contentRect.right
  if (
    asideRect &&
    asideRect.width > 0 &&
    asideRect.height > 0 &&
    asideRect.left > contentRect.left &&
    asideRect.left < rightEdge
  ) {
    rightEdge = asideRect.left
  }
  return {
    top: Math.max(0, Math.round(top)),
    right: Math.max(0, Math.round(viewportWidth - rightEdge)),
    left: Math.max(0, Math.round(contentRect.left)),
  }
}

function isElementVisible(el: HTMLElement | null): el is HTMLElement {
  if (!el || !el.isConnected) return false
  if (el.closest('[inert], .inactive')) return false
  const style = window.getComputedStyle(el)
  if (style.display === 'none' || style.visibility === 'hidden') return false
  const r = el.getBoundingClientRect()
  return r.width > 0 && r.height > 0 && r.bottom > 0
}

function activeTermRoot(): HTMLElement | null {
  const roots = document.querySelectorAll<HTMLElement>('.term-root:not(.inactive)')
  for (const r of roots) {
    if (isElementVisible(r)) return r
  }
  return null
}

// measureMainContentAnchor locates the currently visible main content area:
//  1. Agents Chat with an open conversation: visible .convo-panes .convo-body
//     (sits strictly below .term-bar, .convo-bar, .convo-lineage-bar, and top
//     banners, and strictly left of any open right dock/subagent panel).
//  2. Agents Chat empty state or Terminal pages: visible .term-body inside the
//     active .term-root (below .term-bar and any banners).
//  3. Standard pages (.shell > .content): content box, starting below visible
//     .page-head when on-screen (clamping to viewport top when scrolled past).
export function measureMainContentAnchor(): { anchor: MainContentAnchor; observed: HTMLElement[] } {
  if (typeof document === 'undefined' || typeof window === 'undefined') {
    return { anchor: { top: 0, right: 0, left: 0 }, observed: [] }
  }
  const vw = window.innerWidth
  const observed: HTMLElement[] = []

  const termRoot = activeTermRoot()
  if (termRoot) {
    const convoBodies = [...termRoot.querySelectorAll<HTMLElement>('.convo-panes .convo-body')].filter(isElementVisible)
    if (convoBodies.length > 0) {
      for (const b of convoBodies) observed.push(b)
      for (const extra of termRoot.querySelectorAll<HTMLElement>('.convo-bar, .convo-lineage-bar, .term-bar, .convo-side, .wb-side-slot')) {
        if (isElementVisible(extra)) observed.push(extra)
      }
      return {
        anchor: computeTopRightAnchor(
          convoBodies.map((b) => b.getBoundingClientRect()),
          vw,
        ),
        observed,
      }
    }
    const termBody =
      [...termRoot.querySelectorAll<HTMLElement>('.wb-agent-main > .term-body, :scope > .term-body')].find(isElementVisible) ??
      [...termRoot.querySelectorAll<HTMLElement>('.term-body')].find(isElementVisible)
    if (termBody) {
      observed.push(termBody)
      const bar = termRoot.querySelector<HTMLElement>('.term-bar')
      if (isElementVisible(bar)) observed.push(bar)
      return {
        anchor: computeTopRightAnchor([termBody.getBoundingClientRect()], vw),
        observed,
      }
    }
  }

  const content = [...document.querySelectorAll<HTMLElement>('.shell > .content')].find(isElementVisible)
  if (content) {
    observed.push(content)
    // Desktop Settings page (.sm-shell.is-page > .sm-main): anchor inside the
    // right-hand main column, strictly below .sm-head.
    const smMain = [...content.querySelectorAll<HTMLElement>('.sm-shell.is-page > .sm-main')].find(isElementVisible)
    if (smMain) {
      observed.push(smMain)
      const smHead = smMain.querySelector<HTMLElement>('.sm-head')
      const headers: AnchorRect[] = []
      if (isElementVisible(smHead)) {
        observed.push(smHead)
        headers.push(smHead.getBoundingClientRect())
      }
      return {
        anchor: computeContentPageAnchor(smMain.getBoundingClientRect(), headers, vw),
        observed,
      }
    }

    const headerEls = [
      ...content.querySelectorAll<HTMLElement>('.desk-bar, .desk-strip, .page-head, .page-tools'),
    ].filter(isElementVisible)
    for (const el of headerEls) observed.push(el)

    const asideEl = [...content.querySelectorAll<HTMLElement>('.desk-aside')].find(isElementVisible) ?? null
    if (asideEl) observed.push(asideEl)

    return {
      anchor: computeContentPageAnchor(
        content.getBoundingClientRect(),
        headerEls.map((el) => el.getBoundingClientRect()),
        vw,
        asideEl ? asideEl.getBoundingClientRect() : null,
      ),
      observed,
    }
  }

  return { anchor: { top: 0, right: 0, left: 0 }, observed: [] }
}

// observeMainContentAnchor tracks the active main content area's top-right
// corner via ResizeObserver + MutationObserver + resize/scroll/navigation
// while in-page alerts are shown, returning a cleanup function.
export function observeMainContentAnchor(onChange: (a: MainContentAnchor) => void): () => void {
  if (typeof window === 'undefined' || typeof document === 'undefined') return () => {}

  let last: MainContentAnchor | null = null
  let rafId = 0
  let ro: ResizeObserver | null = null
  let observedSet = new Set<HTMLElement>()

  const sync = () => {
    const { anchor, observed } = measureMainContentAnchor()
    if (!last || last.top !== anchor.top || last.right !== anchor.right || last.left !== anchor.left) {
      last = anchor
      onChange(anchor)
    }
    if (ro) {
      const nextSet = new Set(observed)
      for (const oldEl of observedSet) {
        if (!nextSet.has(oldEl)) ro.unobserve(oldEl)
      }
      for (const el of nextSet) {
        if (!observedSet.has(el)) ro.observe(el)
      }
      observedSet = nextSet
    }
  }

  const schedule = () => {
    if (rafId) return
    rafId = window.requestAnimationFrame(() => {
      rafId = 0
      sync()
    })
  }

  if (typeof ResizeObserver !== 'undefined') {
    ro = new ResizeObserver(schedule)
  }

  const mo =
    typeof MutationObserver !== 'undefined' && document.body
      ? new MutationObserver(schedule)
      : null
  mo?.observe(document.body, {
    childList: true,
    subtree: true,
    attributes: true,
    attributeFilter: ['class', 'style', 'inert'],
  })

  const onNav = onNavigate(() => {
    sync()
    schedule()
    window.requestAnimationFrame(schedule)
  })

  window.addEventListener('resize', schedule)
  window.addEventListener('scroll', schedule, { passive: true, capture: true })
  sync()

  return () => {
    if (rafId) window.cancelAnimationFrame(rafId)
    ro?.disconnect()
    mo?.disconnect()
    onNav()
    window.removeEventListener('resize', schedule)
    window.removeEventListener('scroll', schedule, true)
  }
}
