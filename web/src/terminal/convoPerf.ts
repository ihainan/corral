// Pure helpers for conversation rendering performance bounds:
// 1. Tail windowing floor computation for long conversations
// 2. Bounded eviction of hidden <Activity> tab views (including waiting tabs)
// 3. Precise threshold scheduling for working-state quiet / quietLong hints

export const INITIAL_VISIBLE_ITEMS = 200
export const VISIBLE_ITEMS_STEP = 200
export const UNREAD_TAIL_INCLUDE_MAX = 600

export const DRAWN_MAX = 3
export const DRAWN_WAITING_EXTRA_MAX = 2

export interface RenderFloorInput {
  listLength: number
  visibleTailCount: number
  searchOpen: boolean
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
// and turn jumps while shedding ~95% of resident DOM nodes.
export function computeRenderFloor({
  listLength,
  visibleTailCount,
  searchOpen,
  unreadAt,
  allowUnreadWindow = true,
  maxFloor,
}: RenderFloorInput): number {
  if (searchOpen || listLength <= 0 || listLength <= visibleTailCount) return 0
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
