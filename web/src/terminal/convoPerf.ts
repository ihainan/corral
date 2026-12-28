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
export const PREVIEW_POOL_MAX = 2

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

export interface DrawnViewSlot<TEl = unknown, TBox = unknown> {
  /** Stable React <Activity key={slotId}> identity — survives preview swaps, splits, and convoCarry upgrades. */
  slotId: string
  entryKey: string
  sid: string
  pane?: string
  /** Owning workspace tabId, or null when parked in the preview warm pool. */
  tabId: string | null
  el: TEl
  box: TBox
  seen: number
  warmPooled: boolean
}

export interface VisibleViewRequest<TEl = unknown> {
  tabId: string
  entryKey: string
  sid: string
  pane?: string
  /** True when the owning workspace tab is the italic preview tab. */
  isPreview?: boolean
  renderEl: (slotId: string) => TEl
}

export interface ReconcileViewPoolInput<TEl, TBox> {
  prev: ReadonlyMap<string, DrawnViewSlot<TEl, TBox>>
  visible: readonly VisibleViewRequest<TEl>[]
  /** Current workspace tabs (id -> { key, preview }) across all groups. */
  workspaceTabs: ReadonlyMap<string, { key: string; preview?: boolean }>
  /** Keys explicitly closed locally (must not linger in warm pool). */
  closedEntryKeys?: ReadonlySet<string>
  /** Live entry keys currently waiting for user approval (status === 'blocked'). */
  waitingEntryKeys: ReadonlySet<string>
  /** Slot IDs currently protected from eviction (active upload or voice dictation). */
  protectedSlotIds: ReadonlySet<string>
  now: number
  makeSlotId: () => string
  makeBox: () => TBox
  maxDrawn?: number
  maxPreviewPool?: number
  waitingExtraMax?: number
}

export interface ReconcileViewPoolResult<TEl, TBox> {
  next: Map<string, DrawnViewSlot<TEl, TBox>>
  /** Maps visible tabId -> assigned stable slotId. */
  visibleSlotByTabId: Map<string, string>
  /** Set of currently visible slotIds. */
  visibleSlotIds: Set<string>
  /** Boxes belonging to evicted or truly closed views (caller invokes letGoBox on each). */
  goneBoxes: TBox[]
  /** Slot IDs evicted/removed (caller clears protection tracking for these). */
  removedSlotIds: string[]
}

function parseTmuxPaneSlotKey(key: string, pane: string): { host: string; srv: string; sid: string } | null {
  const suffix = '|' + pane
  if (!pane || !key.endsWith(suffix)) return null
  const head = key.slice(0, -suffix.length)
  const first = head.indexOf('|')
  if (first <= 0) return null
  const host = head.slice(0, first)
  if (!/^\d+$/.test(host)) return null
  if (!head.startsWith('|tmux|', first)) return null
  const rest = head.slice(first + '|tmux|'.length)
  const srvSep = rest.indexOf('|')
  if (srvSep < 0) return null
  const srv = rest.slice(0, srvSep)
  const sid = rest.slice(srvSep + 1)
  if (!sid) return null
  return { host, srv, sid }
}

function isTmuxPaneSlotUpgrade(fromKey: string, toKey: string, pane: string): boolean {
  if (!pane || fromKey === toKey) return false
  const from = parseTmuxPaneSlotKey(fromKey, pane)
  const to = parseTmuxPaneSlotKey(toKey, pane)
  if (!from || !to || from.host !== to.host) return false
  if (from.sid.startsWith('name:')) {
    return !to.sid.startsWith('name:') || (from.srv !== to.srv && !!to.srv)
  }
  return from.sid === to.sid && from.srv !== to.srv && !!to.srv
}

// Reconcile the flat <Activity> view pool across visible tabs, hidden pinned
// tabs, and the small-capacity preview warm pool (PREVIEW_POOL_MAX = 2):
// 1. Reuses an existing slot by exact (entryKey, sid) whether tab-owned or
//    warm-pooled (zero remount on A <-> B preview toggling or split claim).
// 2. Supports `convoCarry` pane upgrade (pane: undefined -> '%pane' on same sid)
//    in place without duplicating or remounting the view.
// 3. Parks a preview-replaced view into the warm pool (tabId: null, warmPooled:
//    true) instead of destroying it immediately, while disposing explicitly
//    closed tabs immediately.
// 4. Enforces PREVIEW_POOL_MAX and DRAWN_MAX (with waiting extra cap) via LRU,
//    never evicting visible or protected (uploading / dictating) views.
export function reconcileDrawnViewPool<TEl, TBox>(
  input: ReconcileViewPoolInput<TEl, TBox>,
): ReconcileViewPoolResult<TEl, TBox> {
  const {
    prev,
    visible,
    workspaceTabs,
    closedEntryKeys,
    waitingEntryKeys,
    protectedSlotIds,
    now,
    makeSlotId,
    makeBox,
    maxDrawn = DRAWN_MAX,
    maxPreviewPool = PREVIEW_POOL_MAX,
    waitingExtraMax = DRAWN_WAITING_EXTRA_MAX,
  } = input

  const next = new Map<string, DrawnViewSlot<TEl, TBox>>()
  for (const [id, v] of prev) next.set(id, { ...v })

  const goneBoxes: TBox[] = []
  const removedSlotIds: string[] = []
  const visibleSlotByTabId = new Map<string, string>()
  const visibleSlotIds = new Set<string>()

  const disposeSlot = (slotId: string) => {
    const slot = next.get(slotId)
    if (!slot) return
    goneBoxes.push(slot.box)
    removedSlotIds.push(slotId)
    next.delete(slotId)
  }

  // Track which tabIds are being replaced in place (same tabId, different entryKey)
  // so their displaced view can be parked in the preview warm pool.
  const visibleTabIds = new Set(visible.map((v) => v.tabId))

  // First pass: resolve every visible tab to a unique slotId.
  for (let i = 0; i < visible.length; i++) {
    const req = visible[i]
    let matched: DrawnViewSlot<TEl, TBox> | undefined

    // 1) Current tab's own slot ALWAYS has top priority for both exact match and
    //    convoCarry unknown-pane upgrade (pane: undefined -> '%pane' on same sid),
    //    so a historical warm-pooled slot can never hijack an active/protected
    //    tab (e.g. active dictation or upload) during pane upgrade.
    for (const slot of next.values()) {
      if (visibleSlotIds.has(slot.slotId)) continue
      if (slot.tabId !== req.tabId) continue
      if (slot.entryKey === req.entryKey && slot.sid === req.sid) {
        matched = slot
        break
      }
      if (req.pane !== undefined && slot.sid === req.sid && slot.pane === undefined) {
        matched = slot
        break
      }
      if (
        req.pane !== undefined &&
        slot.sid === req.sid &&
        slot.pane === req.pane &&
        isTmuxPaneSlotUpgrade(slot.entryKey, req.entryKey, req.pane)
      ) {
        matched = slot
        break
      }
    }

    // 2) Exact (entryKey, sid) match anywhere in the pool (moved tab, split claim,
    //    or warm pool hit on A <-> B preview toggle), preferring protected/tab-owned slots.
    if (!matched) {
      for (const slot of next.values()) {
        if (visibleSlotIds.has(slot.slotId)) continue
        if (slot.entryKey === req.entryKey && slot.sid === req.sid) {
          if (
            !matched ||
            (protectedSlotIds.has(slot.slotId) && !protectedSlotIds.has(matched.slotId)) ||
            (!slot.warmPooled && matched.warmPooled)
          ) {
            matched = slot
          }
        }
      }
    }

    // 3) convoCarry unknown-pane upgrade on a warm-pooled slot when current tab did not own it.
    if (!matched && req.pane !== undefined) {
      for (const slot of next.values()) {
        if (visibleSlotIds.has(slot.slotId)) continue
        if (slot.warmPooled && slot.sid === req.sid && slot.pane === undefined) {
          matched = slot
          break
        }
      }
    }

    // If another slot currently claims req.tabId with a DIFFERENT entry (preview replacement!),
    // detach req.tabId from that displaced slot and park it in the warm pool.
    for (const slot of next.values()) {
      if (slot === matched) continue
      if (slot.tabId === req.tabId) {
        slot.tabId = null
        slot.warmPooled = true
      }
    }

    if (matched) {
      matched.entryKey = req.entryKey
      matched.sid = req.sid
      matched.pane = req.pane
      matched.tabId = req.tabId
      matched.warmPooled = false
      matched.seen = now + i
      matched.el = req.renderEl(matched.slotId)
      visibleSlotByTabId.set(req.tabId, matched.slotId)
      visibleSlotIds.add(matched.slotId)
    } else {
      const slotId = makeSlotId()
      const box = makeBox()
      const el = req.renderEl(slotId)
      next.set(slotId, {
        slotId,
        entryKey: req.entryKey,
        sid: req.sid,
        pane: req.pane,
        tabId: req.tabId,
        el,
        box,
        seen: now + i,
        warmPooled: false,
      })
      visibleSlotByTabId.set(req.tabId, slotId)
      visibleSlotIds.add(slotId)
    }
  }

  // Second pass: reconcile non-visible slots against workspaceTabs.
  const activeEntryKeys = new Set<string>()
  for (const id of visibleSlotIds) {
    const s = next.get(id)
    if (s) activeEntryKeys.add(s.entryKey)
  }
  // Track workspace tabIds already owned by a live non-warm slot so an orphaned
  // or explicitly closed slot can never steal another tab's slot regardless of Map order.
  const ownedTabIds = new Set<string>()
  for (const s of next.values()) {
    if (!s.warmPooled && s.tabId && workspaceTabs.has(s.tabId)) {
      ownedTabIds.add(s.tabId)
    }
  }

  for (const [slotId, slot] of [...next.entries()]) {
    if (visibleSlotIds.has(slotId)) continue

    // If an entry is already mounted in a visible or retained slot:
    // - Dispose unprotected pure warm-pool copies immediately.
    // - For tab-owned slots, ALWAYS verify workspaceTabs ownership: if the user
    //   explicitly closed that tab (`!workspaceTabs.has(slot.tabId)`), dispose the
    //   slot (cancelling its uploads/dictation) even if protected; only keep it if
    //   it is still a real open background workspace tab.
    if (activeEntryKeys.has(slot.entryKey)) {
      if (slot.warmPooled && slot.tabId === null) {
        if (!protectedSlotIds.has(slotId)) {
          disposeSlot(slotId)
        }
        continue
      }
      const tab = slot.tabId ? workspaceTabs.get(slot.tabId) : undefined
      if (!tab) {
        disposeSlot(slotId)
        continue
      }
      if (tab.key !== slot.entryKey) {
        if (protectedSlotIds.has(slotId)) {
          ownedTabIds.delete(slot.tabId!)
          slot.tabId = null
          slot.warmPooled = true
        } else {
          disposeSlot(slotId)
        }
      }
      continue
    }

    // If explicitly closed locally, dispose immediately.
    if (closedEntryKeys?.has(slot.entryKey)) {
      disposeSlot(slotId)
      continue
    }

    if (slot.warmPooled) {
      // If another open (hidden) workspace tab now owns this entryKey, let that tab claim it.
      let claimedTabId: string | null = null
      for (const [tid, tab] of workspaceTabs) {
        if (!visibleTabIds.has(tid) && !ownedTabIds.has(tid) && tab.key === slot.entryKey) {
          claimedTabId = tid
          break
        }
      }
      if (claimedTabId) {
        slot.tabId = claimedTabId
        slot.warmPooled = false
        ownedTabIds.add(claimedTabId)
      }
      activeEntryKeys.add(slot.entryKey)
      continue
    }

    // Slot was owned by a workspace tab.
    const tab = slot.tabId ? workspaceTabs.get(slot.tabId) : undefined
    if (!tab) {
      // Tab was explicitly closed (removed from workspace): dispose unless another
      // unowned background tab holds its entryKey.
      let adoptedTabId: string | null = null
      for (const [tid, other] of workspaceTabs) {
        if (!visibleTabIds.has(tid) && !ownedTabIds.has(tid) && other.key === slot.entryKey) {
          adoptedTabId = tid
          break
        }
      }
      if (adoptedTabId) {
        slot.tabId = adoptedTabId
        ownedTabIds.add(adoptedTabId)
        activeEntryKeys.add(slot.entryKey)
      } else {
        disposeSlot(slotId)
      }
      continue
    }

    if (tab.key !== slot.entryKey) {
      // Tab still exists in workspace, but now points to a different agent (e.g. preview replacement
      // that happened while in background): park in warm pool.
      slot.tabId = null
      slot.warmPooled = true
    }
    activeEntryKeys.add(slot.entryKey)
  }

  // Third pass: enforce warm-pool capacity cap (PREVIEW_POOL_MAX) on warm-pooled slots first.
  const warmSlots = [...next.values()].filter((s) => s.warmPooled && !visibleSlotIds.has(s.slotId))
  if (warmSlots.length > maxPreviewPool) {
    const evictableWarm = warmSlots
      .filter((s) => !protectedSlotIds.has(s.slotId))
      .sort((a, b) => a.seen - b.seen || a.slotId.localeCompare(b.slotId))
    const overWarm = warmSlots.length - maxPreviewPool
    for (let i = 0; i < Math.min(overWarm, evictableWarm.length); i++) {
      disposeSlot(evictableWarm[i].slotId)
    }
  }

  // Fourth pass: enforce global kept <Activity> budget (DRAWN_MAX + waiting extra cap).
  if (next.size > maxDrawn) {
    const waitingSlotIds = new Set<string>()
    for (const [slotId, slot] of next) {
      if (waitingEntryKeys.has(slot.entryKey)) waitingSlotIds.add(slotId)
    }
    const evictIds = selectDrawnTabEvictions(
      [...next].map(([slotId, v]) => ({ tabId: slotId, seen: v.seen })),
      visibleSlotIds,
      waitingSlotIds,
      maxDrawn,
      waitingExtraMax,
      protectedSlotIds,
    )
    for (const slotId of evictIds) disposeSlot(slotId)
  }

  return { next, visibleSlotByTabId, visibleSlotIds, goneBoxes, removedSlotIds }
}

export function clearDrawnViewPool<TEl, TBox>(pool: Map<string, DrawnViewSlot<TEl, TBox>>): TBox[] {
  const gone: TBox[] = []
  for (const v of pool.values()) gone.push(v.box)
  pool.clear()
  return gone
}

// Order kept `<Activity>` entries for React's keyed child reconciliation:
// 1. All currently visible slots precede all hidden slots so `document.querySelector`
//    always hits visible panes before hidden warm-pool views.
// 2. Existing visible slots (`committedDomOrder`) are sorted by their previous
//    committed index ascending, preserving strictly increasing `oldIndex` across
//    every visible existing fiber so React's `reconcileChildrenArray` (`lastPlacedIndex`)
//    performs ZERO `insertBefore` DOM moves on still-visible or promoted panes
//    (preventing browser scrollTop=0 resets on untouched split panes). Visual
//    placement is governed solely by `.is-slot-0` / `.is-slot-1` CSS Grid rules.
// 3. Brand-new visible slots follow existing visible slots sorted by `slotIndex`
//    (new fibers never advance `lastPlacedIndex`).
// 4. Hidden slots follow all visible slots, with existing hidden slots sorted by
//    previous committed index ascending and brand-new hidden slots in iteration order.
export function orderDrawnSlotEntries<T>(
  entries: Iterable<[string, T]>,
  visibleSlotBySlotId: ReadonlyMap<string, { slotIndex: number }>,
  committedDomOrder: readonly string[],
): [string, T][] {
  const prevIdx = new Map<string, number>()
  for (let i = 0; i < committedDomOrder.length; i++) {
    prevIdx.set(committedDomOrder[i], i)
  }

  const visExisting: Array<{ entry: [string, T]; prev: number }> = []
  const visNew: Array<{ entry: [string, T]; slotIndex: number }> = []
  const hidExisting: Array<{ entry: [string, T]; prev: number }> = []
  const hidNew: [string, T][] = []

  for (const entry of entries) {
    const id = entry[0]
    const vis = visibleSlotBySlotId.get(id)
    const pi = prevIdx.get(id)
    if (vis !== undefined) {
      if (pi !== undefined) visExisting.push({ entry, prev: pi })
      else visNew.push({ entry, slotIndex: vis.slotIndex })
    } else {
      if (pi !== undefined) hidExisting.push({ entry, prev: pi })
      else hidNew.push(entry)
    }
  }

  visExisting.sort((a, b) => a.prev - b.prev)
  visNew.sort((a, b) => a.slotIndex - b.slotIndex)
  hidExisting.sort((a, b) => a.prev - b.prev)

  const out: [string, T][] = []
  for (const x of visExisting) out.push(x.entry)
  for (const x of visNew) out.push(x.entry)
  for (const x of hidExisting) out.push(x.entry)
  for (const entry of hidNew) out.push(entry)
  return out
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
