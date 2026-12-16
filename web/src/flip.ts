import { useLayoutEffect, useRef, type RefObject } from 'react'

// Rows that keep their order relative to each other (a poll shifts a list, a
// row comes in above them) slide to where they go, so the eye can follow them;
// motion-1105. Rows whose order really changed — everything outside a longest
// increasing subsequence of old positions taken in the new order — fade in at
// their new place instead of sliding across the rows they pass, as group
// headings (data-flip-fade) already do.
// Each element under the box marked data-flip="<a key of its own>" is
// measured at every commit; one new to the box, marked data-flip-in too, fades
// in.
// Not when: the box is new (nothing to come from), or the page still coming
// in (its first second: one list read in after another is the page being
// drawn, not a change to follow); quiet changed (the person asked for a new
// order or set of rows — a search, a sort — and the change is theirs); reduced
// motion is asked for; the page is hidden; a slide is longer than the box is
// seen high (from out of sight: no sliding past it all).

const SETTLE_MS = 1000
const MOVE_MS = 150
const IN_MS = 150
const MIN_MOVE = 2
const EASE = 'cubic-bezier(0.2, 0, 0, 1)'

// When sliding and fading happen together, hold the fading rows invisible
// until the sliding rows have almost finished clearing their slots, so a
// fading row only crosses opacity 0.5 once the 150 ms slide has landed.
const FADE_AFTER_SLIDE_MS = 220
const FADE_AFTER_SLIDE_FRAMES: Keyframe[] = [
  { opacity: 0, offset: 0 },
  { opacity: 0, offset: 0.55, easing: 'ease-out' },
  { opacity: 1, offset: 1 },
]

const still = () => window.matchMedia('(prefers-reduced-motion: reduce)').matches

// (Its own animations, by their id: not the CSS transitions an element has
// of its own, a hover's colour.)
const FLIP = 'flip'
const ours = (el: HTMLElement) => el.getAnimations().filter((a) => a.id === FLIP)

export interface FlipItem {
  key: string
  from: number
  to: number
  fade?: boolean
}

export interface FlipPlan {
  slide: Set<string>
  fade: Set<string>
}

// Longest strictly increasing subsequence of `from` positions (patience
// sorting, O(n log n)). On ties, replacing with the smaller `from` keeps the
// formerly upper rows sliding down while the promoted lower rows fade in at
// the top.
function lisKeysOf(items: readonly FlipItem[]): string[] {
  const n = items.length
  if (n === 0) return []
  const tailIdx: number[] = []
  const prev = new Int32Array(n).fill(-1)
  for (let i = 0; i < n; i++) {
    const v = items[i].from
    let lo = 0
    let hi = tailIdx.length
    while (lo < hi) {
      const mid = (lo + hi) >> 1
      if (items[tailIdx[mid]].from < v) lo = mid + 1
      else hi = mid
    }
    if (lo > 0) prev[i] = tailIdx[lo - 1]
    tailIdx[lo] = i
  }
  const out: string[] = []
  for (let k = tailIdx[tailIdx.length - 1]; k !== -1; k = prev[k]) out.push(items[k].key)
  out.reverse()
  return out
}

// Decide which existing elements slide and which fade in at their new place.
// `items` must be in new layout order (top to bottom). Stationary elements
// (|from - to| < MIN_MOVE) stay visible at `to` and anchor the sequence so no
// sliding element can ever cross a stationary element or another sliding one.
export function planFlipMoves(items: readonly FlipItem[], far: number): FlipPlan {
  const slide = new Set<string>()
  const fade = new Set<string>()
  if (items.length === 0) return { slide, fade }

  const anchors: number[] = []
  let lastAnchorFrom = -Infinity
  for (let i = 0; i < items.length; i++) {
    const it = items[i]
    if (Math.abs(it.from - it.to) < MIN_MOVE && it.from > lastAnchorFrom) {
      anchors.push(i)
      lastAnchorFrom = it.from
    }
  }

  const keep = new Set<string>()
  let segStart = 0
  let loFrom = -Infinity
  for (let a = 0; a <= anchors.length; a++) {
    const segEnd = a < anchors.length ? anchors[a] : items.length
    const hiFrom = a < anchors.length ? items[anchors[a]].from : Infinity
    const cand: FlipItem[] = []
    for (let i = segStart; i < segEnd; i++) {
      const it = items[i]
      if (it.fade || Math.abs(it.from - it.to) < MIN_MOVE) continue
      if (it.from > loFrom && it.from < hiFrom) cand.push(it)
    }
    for (const k of lisKeysOf(cand)) keep.add(k)
    segStart = segEnd + 1
    loFrom = hiFrom
  }

  for (const it of items) {
    const dist = Math.abs(it.from - it.to)
    if (dist < MIN_MOVE) continue
    if (it.fade || !keep.has(it.key)) {
      fade.add(it.key)
    } else if (dist <= far) {
      slide.add(it.key)
    }
  }
  return { slide, fade }
}

// How far a move may slide: as far as the box is seen — its scroller's
// height, not its own (a long list's box is all of it, mostly out of sight).
function seenHeight(root: HTMLElement): number {
  for (let e: HTMLElement | null = root; e; e = e.parentElement) {
    // (A scroller, whether it has more than it shows now or not: a list grown short is still seen through it — review2.)
    const o = getComputedStyle(e).overflowY
    if (o === 'auto' || o === 'scroll') return Math.min(e.clientHeight, window.innerHeight)
  }
  return window.innerHeight
}

// Where an element is laid out: by its offsets, so neither a transform (a
// move under way) nor a scroll counts.
function laidAt(el: HTMLElement): number {
  let y = 0
  for (let e: HTMLElement | null = el; e; e = e.offsetParent as HTMLElement | null) y += e.offsetTop
  return y
}

// The vertical part of its transform now and whether it is still faded out
// (an interrupted move under way), else { off: 0, fading: false }.
function inFlightState(el: HTMLElement): { off: number; fading: boolean } {
  if (!ours(el).length) return { off: 0, fading: false }
  const cs = getComputedStyle(el)
  const op = parseFloat(cs.opacity)
  const fading = !Number.isNaN(op) && op <= 0.5
  const m = cs.transform
  if (!m || m === 'none') return { off: 0, fading }
  try {
    return { off: new DOMMatrixReadOnly(m).m42, fading }
  } catch {
    return { off: 0, fading }
  }
}

export function useFlip(box: RefObject<HTMLElement | null>, quiet?: unknown) {
  const was = useRef<Map<string, number> | null>(null)
  const quietWas = useRef(quiet)
  const born = useRef(performance.now())
  useLayoutEffect(() => {
    const root = box.current
    if (!root) {
      was.current = null
      return
    }
    const els = [...root.querySelectorAll<HTMLElement>('[data-flip]')]
    const base = laidAt(root)
    const now = new Map<string, number>()
    for (const el of els) now.set(el.dataset.flip!, laidAt(el) - base)
    const before = was.current
    const asked = quietWas.current !== quiet
    quietWas.current = quiet
    was.current = now
    if (!before || !before.size || asked || still() || document.hidden || performance.now() - born.current < SETTLE_MS) {
      // (A slide under way, from before this: ended, its rows where they are now — not left to
      // run on from a place that is no longer theirs, as when a search is typed mid-way.)
      for (const el of els) ours(el).forEach((a) => a.cancel())
      return
    }

    const newIn: HTMLElement[] = []
    const items: FlipItem[] = []
    const movedEls = new Map<string, { el: HTMLElement; d: number }>()
    let anyMoved = false

    for (const el of els) {
      const key = el.dataset.flip!
      const from = before.get(key)
      if (from === undefined) {
        if (el.dataset.flipIn !== undefined) newIn.push(el)
        continue
      }
      const to = now.get(key)!
      if (from === to) {
        items.push({ key, from, to, fade: el.dataset.flipFade !== undefined })
        continue
      }
      anyMoved = true
      // (Mid-way through a move already: on from where it is drawn; if still
      // invisible from a prior fade-in, keep fading rather than popping in.)
      const { off, fading } = inFlightState(el)
      const visualFrom = from + off
      const d = visualFrom - to
      items.push({ key, from: visualFrom, to, fade: el.dataset.flipFade !== undefined || fading })
      movedEls.set(key, { el, d })
    }

    if (!anyMoved && newIn.length === 0) return

    const far = anyMoved ? seenHeight(root) : 0
    const { slide, fade } = anyMoved ? planFlipMoves(items, far) : { slide: new Set<string>(), fade: new Set<string>() }
    const hasSlide = slide.size > 0

    for (const [key, { el, d }] of movedEls) {
      ours(el).forEach((a) => a.cancel())
      if (slide.has(key)) {
        el.animate([{ transform: `translateY(${d}px)` }, { transform: 'none' }], { duration: MOVE_MS, easing: EASE, id: FLIP })
      } else if (fade.has(key)) {
        if (hasSlide) {
          el.animate(FADE_AFTER_SLIDE_FRAMES, { duration: FADE_AFTER_SLIDE_MS, id: FLIP })
        } else {
          el.animate([{ opacity: 0 }, { opacity: 1 }], { duration: IN_MS, easing: 'ease-out', id: FLIP })
        }
      }
    }

    for (const el of newIn) {
      if (hasSlide) {
        el.animate(FADE_AFTER_SLIDE_FRAMES, { duration: FADE_AFTER_SLIDE_MS, id: FLIP })
      } else {
        el.animate([{ opacity: 0 }, { opacity: 1 }], { duration: IN_MS, easing: 'ease-out', id: FLIP })
      }
    }
  })
}
