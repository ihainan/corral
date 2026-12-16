import { useLayoutEffect, useRef, type RefObject } from 'react'

// Rows that keep their relative order (a row added or removed, a height
// changed) slide to their new place (0.15s, transform only, capped at the
// visible height), while any newly inserted visible row fades in after the
// slide clears so it never covers rows still sliding away.
// When the relative order of existing rows has changed, no row slides: running
// slides and fades are cancelled so every row stands at its new place in the
// same frame, and only visible rows whose relative order changed get a brief
// emphasis (opacity 0.45 -> 1 in 0.15s, never hiding them and not restarted
// while one is already running).
// Nothing is animated outside the visible area, and nothing animates during
// the first second, on a quiet change (search/sort), under reduced motion, or
// while the page is hidden.

const SETTLE_MS = 1000
const MOVE_MS = 150
const IN_MS = 150
const EMPH_MS = 150
const MIN_MOVE = 2
const EASE = 'cubic-bezier(0.2, 0, 0, 1)'

// Hold a newly inserted row invisible while existing rows slide out of its
// slot, crossing opacity 0.5 only after the 150 ms slide has landed.
const FADE_AFTER_SLIDE_MS = 220
const FADE_AFTER_SLIDE_FRAMES: Keyframe[] = [
  { opacity: 0, offset: 0 },
  { opacity: 0, offset: 0.55, easing: 'ease-out' },
  { opacity: 1, offset: 1 },
]

const still = () => window.matchMedia('(prefers-reduced-motion: reduce)').matches

// Separate ids for slide/fade vs reorder emphasis so reorders cancel running
// slides/fades without restarting an in-flight emphasis.
const FLIP = 'flip'
const EMPH = 'flip-emph'

function animsOf(el: HTMLElement, id?: string): Animation[] {
  const all = el.getAnimations()
  return id ? all.filter((a) => a.id === id) : all.filter((a) => a.id === FLIP || a.id === EMPH)
}

function hasRunning(el: HTMLElement, id: string): boolean {
  return animsOf(el, id).some((a) => a.playState === 'running')
}

function cancelActive(active: Set<HTMLElement>, id?: string) {
  for (const el of active) {
    for (const a of animsOf(el, id)) a.cancel()
    if (!id || animsOf(el).length === 0) active.delete(el)
  }
}

// Where an element is laid out: by its offsets, so neither a transform (a
// move under way) nor a scroll counts.
function laidAt(el: HTMLElement | null): number {
  let y = 0
  for (let e = el; e; e = e.offsetParent as HTMLElement | null) y += e.offsetTop
  return y
}

// Visible vertical window [top, bottom] in coordinates relative to `root`.
function visibleBand(root: HTMLElement, base: number): { top: number; bottom: number; height: number } {
  for (let e: HTMLElement | null = root; e; e = e.parentElement) {
    // (A scroller, whether it has more than it shows now or not: a list grown short is still seen through it — review2.)
    const o = getComputedStyle(e).overflowY
    if (o === 'auto' || o === 'scroll') {
      const height = Math.min(e.clientHeight, window.innerHeight)
      const top = e.scrollTop - (base - laidAt(e))
      return { top, bottom: top + height, height }
    }
  }
  const height = window.innerHeight
  const top = window.scrollY - base
  return { top, bottom: top + height, height }
}

// The vertical part of its transform now (a slide under way), else 0.
function drawnOff(el: HTMLElement): number {
  if (!animsOf(el, FLIP).length) return 0
  const m = getComputedStyle(el).transform
  if (!m || m === 'none') return 0
  try {
    return new DOMMatrixReadOnly(m).m42
  } catch {
    return 0
  }
}

export function useFlip(box: RefObject<HTMLElement | null>, quiet?: unknown) {
  const was = useRef<Map<string, number> | null>(null)
  const quietWas = useRef(quiet)
  const born = useRef(performance.now())
  const active = useRef<Set<HTMLElement>>(new Set())

  useLayoutEffect(() => {
    const root = box.current
    if (!root) {
      was.current = null
      active.current.clear()
      return
    }

    const els = root.querySelectorAll<HTMLElement>('[data-flip]')
    const base = laidAt(root)
    const n = els.length
    const before = was.current
    const asked = quietWas.current !== quiet
    quietWas.current = quiet

    const now = new Map<string, number>()
    const tos = new Float64Array(n)
    const existIdx: number[] = []
    const existFrom: number[] = []
    const newIdx: number[] = []
    let lastPar: HTMLElement | null = null
    let lastParY = 0
    let anyMoved = false
    let reordered = false
    let prevFrom = -Infinity

    for (let i = 0; i < n; i++) {
      const el = els[i]
      const par = el.offsetParent as HTMLElement | null
      if (par !== lastPar) {
        lastPar = par
        lastParY = laidAt(par)
      }
      const y = el.offsetTop + lastParY - base
      const key = el.getAttribute('data-flip')!
      tos[i] = y
      now.set(key, y)
      if (!before) continue
      const from = before.get(key)
      if (from === undefined) {
        newIdx.push(i)
        continue
      }
      existIdx.push(i)
      existFrom.push(from)
      if (from !== y) anyMoved = true
      if (from < prevFrom) reordered = true
      else prevFrom = from
    }

    was.current = now

    if (!before || !before.size || asked || still() || document.hidden || performance.now() - born.current < SETTLE_MS) {
      cancelActive(active.current)
      return
    }

    if (!anyMoved && newIdx.length === 0) return

    const view = visibleBand(root, base)
    const inView = (y: number, el: HTMLElement) => y < view.bottom && (y >= view.top || y + el.offsetHeight > view.top)

    if (reordered) {
      // Cancel all running slides and fades immediately so every row stands at
      // its new place in the same frame; keep any running emphasis intact.
      cancelActive(active.current, FLIP)

      // Mark rows whose relative order changed (pairwise inversion with any
      // earlier or later existing row) in two O(n) passes.
      const m = existIdx.length
      const maxBefore = new Float64Array(m)
      let maxV = -Infinity
      for (let k = 0; k < m; k++) {
        maxBefore[k] = maxV
        if (existFrom[k] > maxV) maxV = existFrom[k]
      }
      let minAfter = Infinity
      for (let k = m - 1; k >= 0; k--) {
        const from = existFrom[k]
        const inverted = from < maxBefore[k] || from > minAfter
        if (from < minAfter) minAfter = from
        if (!inverted) continue
        const i = existIdx[k]
        const el = els[i]
        if (!inView(tos[i], el)) continue
        if (active.current.has(el) && hasRunning(el, EMPH)) continue
        el.animate([{ opacity: 0.45 }, { opacity: 1 }], { duration: EMPH_MS, easing: 'ease-out', id: EMPH })
        active.current.add(el)
      }
      return
    }

    // Relative order is unchanged: slide visible moved rows as before f4786229,
    // and fade in any newly inserted visible row after the slide clears.
    const far = view.height
    let anySliding = false
    for (const el of active.current) {
      if (hasRunning(el, FLIP)) {
        anySliding = true
        break
      }
      if (!hasRunning(el, EMPH)) active.current.delete(el)
    }

    const toFadeMoved: HTMLElement[] = []
    for (let k = 0; k < existIdx.length; k++) {
      const i = existIdx[k]
      const from = existFrom[k]
      const to = tos[i]
      if (from === to) continue
      const el = els[i]
      const off = active.current.has(el) ? drawnOff(el) : 0
      const visualFrom = from + off
      const d = visualFrom - to
      if (active.current.has(el)) {
        for (const a of animsOf(el)) a.cancel()
        active.current.delete(el)
      }
      if (Math.abs(d) < MIN_MOVE || Math.abs(d) > far) continue
      if (!inView(to, el) && !inView(visualFrom, el)) continue
      if (el.dataset.flipFade !== undefined) {
        toFadeMoved.push(el)
        continue
      }
      el.animate([{ transform: `translateY(${d}px)` }, { transform: 'none' }], { duration: MOVE_MS, easing: EASE, id: FLIP })
      active.current.add(el)
      anySliding = true
    }

    for (const el of toFadeMoved) {
      if (anySliding) {
        el.animate(FADE_AFTER_SLIDE_FRAMES, { duration: FADE_AFTER_SLIDE_MS, id: FLIP })
      } else {
        el.animate([{ opacity: 0 }, { opacity: 1 }], { duration: IN_MS, easing: 'ease-out', id: FLIP })
      }
      active.current.add(el)
    }

    for (const i of newIdx) {
      const el = els[i]
      if (!inView(tos[i], el)) continue
      if (anySliding) {
        // Any newly inserted visible row appearing while others are sliding
        // away fades in after the slide clears — even without data-flip-in.
        el.animate(FADE_AFTER_SLIDE_FRAMES, { duration: FADE_AFTER_SLIDE_MS, id: FLIP })
        active.current.add(el)
      } else if (el.dataset.flipIn !== undefined) {
        el.animate([{ opacity: 0 }, { opacity: 1 }], { duration: IN_MS, easing: 'ease-out', id: FLIP })
        active.current.add(el)
      }
    }
  })
}
