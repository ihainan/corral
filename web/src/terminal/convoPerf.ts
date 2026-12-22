// Pure helpers for conversation rendering performance bounds:
// 1. Tail windowing floor computation for long conversations
// 2. Bounded eviction of hidden <Activity> tab views (including waiting tabs)
// 3. Precise threshold scheduling for working-state quiet / quietLong hints

export const INITIAL_VISIBLE_ITEMS = 100
export const VISIBLE_ITEMS_STEP = 200
export const UNREAD_TAIL_INCLUDE_MAX = 600
export const BOTTOM_COLLAPSE_IDLE_MS = 600
export const BOTTOM_COLLAPSE_DIST_PX = 8

export const TOOL_OUTPUT_LINE_THRESHOLD = 400
export const TOOL_OUTPUT_CHAR_THRESHOLD = 24_000
export const TOOL_OUTPUT_CHUNK_LINES = 200
export const TOOL_OUTPUT_CHUNK_CHARS = 16_000

export const DRAWN_MAX = 3
export const DRAWN_WAITING_EXTRA_MAX = 2

export interface RenderFloorInput {
  listLength: number
  visibleTailCount: number
  /**
   * Deprecated for windowing: in-page search scans the full in-memory `Item[]`
   * list and expands on demand via `visibleTailCountForIndex` on `goTo`, so
   * opening search never forces a full DOM mount. Kept optional for caller
   * compatibility.
   */
  searchOpen?: boolean
  unreadAt: number
  /**
   * Whether the initial-open UNREAD_TAIL_INCLUDE_MAX (600) inclusion rule is
   * active. Set to false or supply `maxFloor` once the user is reading history
   * so tail appends never re-collapse already-mounted items.
   */
  allowUnreadWindow?: boolean
  /**
   * Upper bound on the returned floor (typically the current index of the
   * pinned starting item while reading history), ensuring tail appends never
   * push the render floor forward past items the user is already viewing.
   */
  maxFloor?: number | null
}

// Compute the first item index to mount in full inside `.convo-col`.
// Earlier items (i < renderFloor) render as empty `.convo-held` placeholders so
// `.convo-col`'s 1-to-1 child index contract stays intact for scroll anchoring
// and turn jumps while shedding ~90%+ of resident DOM nodes.
export function computeRenderFloor({
  listLength,
  visibleTailCount,
  unreadAt,
  allowUnreadWindow = true,
  maxFloor,
}: RenderFloorInput): number {
  if (listLength <= 0 || listLength <= visibleTailCount) return 0
  let floor = Math.max(0, listLength - visibleTailCount)
  if (allowUnreadWindow && unreadAt >= 0 && unreadAt < floor && listLength - unreadAt <= UNREAD_TAIL_INCLUDE_MAX) {
    floor = unreadAt
  }
  if (maxFloor !== undefined && maxFloor !== null && maxFloor >= 0) {
    floor = Math.min(floor, maxFloor)
  }
  return Math.max(0, Math.min(floor, listLength))
}

export function visibleTailCountForIndex(listLength: number, targetIndex: number, current: number, margin = 20): number {
  if (targetIndex < 0 || listLength <= 0) return current
  return Math.max(current, listLength - targetIndex + margin)
}

// If `rawFloor` lands inside a closed fold group whose FoldLine header sits at
// `headIdx < rawFloor`, shift the effective render floor back to `headIdx` so
// the single-line fold toggle button stays mounted (items inside the closed
// fold remain empty `.convo-held` placeholders, adding zero heavy DOM).
export function alignRenderFloorForClosedFold<T extends { kind: string }>(
  rawFloor: number,
  list: readonly T[],
  foldOf: ReadonlyMap<T, string>,
  foldAt: ReadonlyMap<number, { key: string }>,
  isFoldOpen: (key: string) => boolean,
): number {
  if (rawFloor <= 0 || rawFloor >= list.length) return rawFloor
  let foldKey = foldOf.get(list[rawFloor])
  if (!foldKey) {
    // Handle a note/summary item sitting inside a folded turn before the next folded step.
    for (let j = rawFloor + 1; j < list.length; j++) {
      const k = list[j].kind
      if (k === 'user' || k === 'answer' || k === 'turnFooter') break
      const fk = foldOf.get(list[j])
      if (fk) {
        foldKey = fk
        break
      }
    }
  }
  if (!foldKey || isFoldOpen(foldKey)) return rawFloor
  for (const [headIdx, entry] of foldAt) {
    if (entry.key === foldKey) {
      return headIdx < rawFloor ? headIdx : rawFloor
    }
  }
  return rawFloor
}

export interface BottomCollapseGuardInput {
  stuck: boolean
  distanceFromBottom: number
  visibleTailCount: number
  pinnedFloorKey: string | null
  hasPendingGoTo: boolean
  searchOpen: boolean
  activeSearchHitIndex: number
  listLength: number
  hasSelectionInScroll: boolean
  genTransitioning: boolean
  initialVisibleItems?: number
  maxDistancePx?: number
}

// Decide whether an expanded tail window can safely collapse back to
// INITIAL_VISIBLE_ITEMS after settling idle at the bottom. Every guard must
// pass so manual scroll anchoring, active search hits, text selections, and
// conversation switches are never disturbed.
export function shouldCollapseWindowAtBottom({
  stuck,
  distanceFromBottom,
  visibleTailCount,
  pinnedFloorKey,
  hasPendingGoTo,
  searchOpen,
  activeSearchHitIndex,
  listLength,
  hasSelectionInScroll,
  genTransitioning,
  initialVisibleItems = INITIAL_VISIBLE_ITEMS,
  maxDistancePx = BOTTOM_COLLAPSE_DIST_PX,
}: BottomCollapseGuardInput): boolean {
  if (!stuck) return false
  if (!Number.isFinite(distanceFromBottom) || distanceFromBottom >= maxDistancePx) return false
  if (visibleTailCount <= initialVisibleItems && pinnedFloorKey == null) return false
  if (hasPendingGoTo) return false
  if (
    searchOpen &&
    activeSearchHitIndex >= 0 &&
    activeSearchHitIndex < Math.max(0, listLength - initialVisibleItems)
  ) {
    return false
  }
  if (hasSelectionInScroll) return false
  if (genTransitioning) return false
  return true
}

export interface OversizedOutputSlice {
  truncated: boolean
  text: string
  totalLines: number
  shownLines: number
  remainingLines: number
  remainingChars: number
  hasMoreThan12: boolean
}

export interface OversizedOutputOpts {
  lineThreshold?: number
  charThreshold?: number
  chunkLines?: number
  chunkChars?: number
}

// Slice oversized expanded tool/shell outputs without allocating a giant
// `.split('\n')` array. When text exceeds `lineThreshold` (default 400) lines
// or `charThreshold` (default 24,000) chars, returns the first `chunkLines`
// (default 200) lines capped at `chunkChars` (default 16,000) on a clean
// newline boundary.
export function sliceOversizedOutput(
  text: string,
  opts?: OversizedOutputOpts,
): OversizedOutputSlice {
  const lineThreshold = opts?.lineThreshold ?? TOOL_OUTPUT_LINE_THRESHOLD
  const charThreshold = opts?.charThreshold ?? TOOL_OUTPUT_CHAR_THRESHOLD
  const chunkLines = opts?.chunkLines ?? TOOL_OUTPUT_CHUNK_LINES
  const chunkChars = opts?.chunkChars ?? TOOL_OUTPUT_CHUNK_CHARS
  if (!text) {
    return {
      truncated: false,
      text: '',
      totalLines: 0,
      shownLines: 0,
      remainingLines: 0,
      remainingChars: 0,
      hasMoreThan12: false,
    }
  }
  const len = text.length
  let nlCount = 0
  let pos = 0
  let cutAt = -1
  let cutLines = 0
  let stopChunk = false
  while (pos < len) {
    const nl = text.indexOf('\n', pos)
    if (nl < 0) break
    nlCount++
    if (!stopChunk) {
      if (nl <= chunkChars && nlCount <= chunkLines) {
        cutAt = nl
        cutLines = nlCount
      } else {
        stopChunk = true
      }
    }
    pos = nl + 1
  }
  const rawSegments = nlCount + 1
  const totalLines = text.charCodeAt(len - 1) === 10 ? nlCount : rawSegments
  const hasMoreThan12 = rawSegments > 12
  if (totalLines <= lineThreshold && len <= charThreshold) {
    return {
      truncated: false,
      text,
      totalLines,
      shownLines: totalLines,
      remainingLines: 0,
      remainingChars: 0,
      hasMoreThan12,
    }
  }
  let fallbackCut = Math.min(len, chunkChars)
  if (fallbackCut > 0 && fallbackCut < len) {
    const hi = text.charCodeAt(fallbackCut - 1)
    if (hi >= 0xd800 && hi <= 0xdbff) fallbackCut--
  }
  const preview = cutAt > 0 ? text.slice(0, cutAt) : text.slice(0, fallbackCut)
  const shownLines = cutAt > 0 ? cutLines : 1
  const remainingLines = Math.max(0, totalLines - shownLines)
  const remainingChars = Math.max(0, len - preview.length)
  return {
    truncated: true,
    text: preview,
    totalLines,
    shownLines,
    remainingLines,
    remainingChars,
    hasMoreThan12: true,
  }
}

export interface DrawnTabEntry {
  tabId: string
  seen: number
}

// Select hidden tab IDs to evict when kept <Activity> views exceed DRAWN_MAX.
// Visible tabs and protected tabs (e.g. tabs with in-flight file uploads) are
// never evicted. At most `waitingExtraMax` (default 2) hidden waiting tabs are
// protected (most recently seen first); older waiting tabs and non-waiting
// hidden tabs are evicted oldest-first until within budget.
export function selectDrawnTabEvictions(
  entries: readonly DrawnTabEntry[],
  visibleIds: ReadonlySet<string>,
  waitingTabIds: ReadonlySet<string>,
  maxDrawn = DRAWN_MAX,
  waitingExtraMax = DRAWN_WAITING_EXTRA_MAX,
  protectedTabIds?: ReadonlySet<string>,
): string[] {
  if (entries.length <= maxDrawn) return []
  const isProtected = (tabId: string) => visibleIds.has(tabId) || !!protectedTabIds?.has(tabId)
  const hiddenWaiting = entries
    .filter((e) => !isProtected(e.tabId) && waitingTabIds.has(e.tabId))
    .sort((a, b) => b.seen - a.seen || b.tabId.localeCompare(a.tabId))
  const nonWaiting = entries
    .filter((e) => !isProtected(e.tabId) && !waitingTabIds.has(e.tabId))
    .sort((a, b) => a.seen - b.seen || a.tabId.localeCompare(b.tabId))
  const excessWaiting = hiddenWaiting
    .slice(Math.max(0, waitingExtraMax))
    .sort((a, b) => a.seen - b.seen || a.tabId.localeCompare(b.tabId))
  const evictable = [...nonWaiting, ...excessWaiting]
  const need = entries.length - maxDrawn
  return evictable.slice(0, need).map((e) => e.tabId)
}

// Maintain the mounted terminal tabs list (oldest first, current at end),
// evicting oldest non-current tabs beyond `maxMounted` while skipping any tab
// currently protected (e.g. an active file upload).
export function selectMountedTerminalTabs(
  mounted: readonly string[],
  currentId: string | null,
  protectedIds: ReadonlySet<string>,
  maxMounted: number,
): string[] {
  const ordered = currentId ? [...mounted.filter((x) => x !== currentId), currentId] : [...mounted]
  if (ordered.length <= maxMounted) return ordered
  let over = ordered.length - maxMounted
  const keep: string[] = []
  for (const id of ordered) {
    if (over > 0 && id !== currentId && !protectedIds.has(id)) {
      over--
      continue
    }
    keep.push(id)
  }
  return keep
}

export interface QuietTimingInput {
  working: boolean
  now: number
  changedAt: number
  since: number
  failing: boolean
  quietAt: number | undefined
  hintAfterMs: number
  quietLongMs: number
}

export interface QuietTimingResult {
  quiet: boolean
  quietLong: number
  nextDelayMs: number | null
}

// Evaluate working-state quiet flags and the exact millisecond delay until the
// next visible change (crossing HINT_AFTER, crossing QUIET_LONG, or the next
// minute tick of quietLong), avoiding a 1 Hz top-level re-render timer.
export function computeQuietTiming(input: QuietTimingInput): QuietTimingResult {
  const { working, now, changedAt, since, failing, quietAt, hintAfterMs, quietLongMs } = input
  if (!working) {
    return { quiet: false, quietLong: 0, nextDelayMs: null }
  }
  const quietBase = Math.max(changedAt, since)
  const sinceBase = now - quietBase
  const quiet = sinceBase > hintAfterMs

  let quietLong = 0
  let nextDelayMs: number | null = null

  if (!quiet) {
    nextDelayMs = Math.max(10, quietBase + hintAfterMs - now + 10)
  }

  if (!failing && quietAt !== undefined) {
    const quietElapsed = now - quietAt
    if (quietElapsed >= quietLongMs) {
      const mins = Math.floor(quietElapsed / 60000)
      quietLong = mins * 60000
      const nextBoundary = quietAt + (mins + 1) * 60000
      const delay = Math.max(1000, nextBoundary - now + 10)
      nextDelayMs = nextDelayMs === null ? delay : Math.min(nextDelayMs, delay)
    } else {
      const delay = Math.max(10, quietAt + quietLongMs - now + 10)
      nextDelayMs = nextDelayMs === null ? delay : Math.min(nextDelayMs, delay)
    }
  }

  return { quiet, quietLong, nextDelayMs }
}
